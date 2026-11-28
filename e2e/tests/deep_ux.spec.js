import zlib from 'node:zlib';
import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  captureScreenshot,
  runAxeAudit,
  startMetisServer,
} from './helpers.mjs';

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c ^= buf[i];
    for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (0xedb88320 & -(c & 1));
  }
  return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type, data) {
  const typeBuf = Buffer.from(type, 'ascii');
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
  return Buffer.concat([len, typeBuf, data, crcBuf]);
}

function makeValidTestPNG(width = 160, height = 72) {
  const sig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // RGB
  const raw = Buffer.alloc(height * (1 + width * 3));
  for (let y = 0; y < height; y++) {
    const rowStart = y * (1 + width * 3);
    raw[rowStart] = 0; // filter none
    for (let x = 0; x < width; x++) {
      const p = rowStart + 1 + x * 3;
      const border = x < 4 || y < 4 || x >= width - 4 || y >= height - 4;
      raw[p] = border ? 0xc2 : 0xf4;
      raw[p + 1] = border ? 0x59 : 0xec;
      raw[p + 2] = border ? 0x34 : 0xe4;
    }
  }
  const idat = zlib.deflateSync(raw);
  return Buffer.concat([sig, pngChunk('IHDR', ihdr), pngChunk('IDAT', idat), pngChunk('IEND', Buffer.alloc(0))]);
}

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';
const MOD_B = process.platform === 'darwin' ? 'Meta+b' : 'Control+b';
const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';

function parsePageVersion(text) {
  const m = String(text || '').match(/v(\d+)/);
  return m ? Number(m[1]) : 0;
}

async function signupAndLogin(page, server, email = 'dogfood@example.com', name = 'Dogfood User') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', name);
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-9');
  await Promise.all([
    page.waitForURL(/\/login\?verify=sent/),
    page.click('button[type="submit"]'),
  ]);

  let verifyURL = null;
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    const m = server.getLogs().match(/https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\]+/);
    if (m) {
      verifyURL = m[0];
      break;
    }
    await page.waitForTimeout(100);
  }
  expect(verifyURL, 'Expected console mailer /verify-email link').toBeTruthy();

  await page.goto(verifyURL, { waitUntil: 'networkidle' });
  await page.click('a[href="/login"]');
  await page.waitForURL(/\/login/);
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-9');
  await Promise.all([
    page.waitForURL(/\/w\/[^/]+\/home/),
    page.click('button[type="submit"]'),
  ]);
  return page.url().match(/\/w\/([^/]+)\/home/)[1];
}

async function createFreshPage(page, wsSlug, title) {
  const beforeUrl = page.url();
  await Promise.all([
    page.waitForURL((u) => u.pathname.includes(`/w/${wsSlug}/p/`) && u.href !== beforeUrl),
    page.click('#btn-new-page'),
  ]);
  const pageId = page.url().match(/\/p\/([^/?#]+)/)[1];
  const h1 = page.locator('#page-title-h1[contenteditable]');
  await expect(h1).toBeVisible();
  await h1.click();
  await page.keyboard.press(SELECT_ALL);
  await h1.fill(title);
  await Promise.all([
    page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${pageId}`) && r.request().method() === 'PATCH'),
    h1.blur(),
  ]);
  await expect(page.locator('#page-title-h1')).toHaveText(title);
  return pageId;
}

test.describe('Metis Deep UX Dogfood Torture Suite (#123)', () => {
  test('Debounced batching, Slash filter/groups, Media, Keyboard nav, Table & Embedded DB persistence', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext({
      viewport: { width: 1280, height: 800 },
    });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signupAndLogin(page, server);

      // =========================================================================
      // 1. Debounced Enter batching (NO version spam on rapid Enters)
      // =========================================================================
      await test.step('1. Debounced Enter batching: 4 rapid lines/Enters coalesce into <=2 version bumps & persist in order', async () => {
        await createFreshPage(page, wsSlug, 'Batching Test');

        const startVer = parsePageVersion(await page.locator('#page-version-pill').textContent());

        // Start from H1 -> Enter moves into first block
        const h1 = page.locator('#page-title-h1');
        await h1.click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');

        // Type 4 rapid lines separated by Enter (well within 800ms debounce)
        await page.keyboard.type('Line One');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Two');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Three');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Four');

        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });
        const endVer = parsePageVersion(await page.locator('#page-version-pill').textContent());
        const delta = endVer - startVer;
        expect(
          delta,
          `Expected <=2 version bumps for 4 rapid Enters (start=v${startVer}, end=v${endVer}, delta=${delta})`
        ).toBeLessThanOrEqual(2);
        expect(delta, 'Expected at least 1 version bump after typing').toBeGreaterThanOrEqual(1);

        // Reload and assert all 4 lines persisted in exact order
        await page.reload({ waitUntil: 'networkidle' });
        const texts = await page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').allTextContents();
        const nonEmpty = texts.map((t) => t.trim()).filter(Boolean);
        expect(nonEmpty.slice(0, 4)).toEqual(['Line One', 'Line Two', 'Line Three', 'Line Four']);

        await monitor.assertClean('DeepUX-1-Batching');
      });

      // =========================================================================
      // 2. Full keyboard-only navigation (H1 <-> blocks, ArrowUp/Down, Backspace merge, Alt+Up/Down, Tab/Shift+Tab)
      // =========================================================================
      await test.step('2. Full keyboard-only navigation: H1 <-> blocks, ArrowUp/Down, Backspace merge, Alt+Up/Down, Tab/Shift+Tab', async () => {
        await createFreshPage(page, wsSlug, 'Keyboard Nav Test');

        const h1 = page.locator('#page-title-h1');
        await h1.click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');

        // Confirm focus moved out of H1 into first block
        const focusedAfterH1Enter = await page.evaluate(() => Boolean(document.activeElement?.closest('#page-blocks .block-editable')));
        expect(focusedAfterH1Enter, 'Pressing Enter in H1 should focus first block').toBe(true);

        await page.keyboard.type('Alpha');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Beta');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Gamma');

        // ArrowUp all the way back to H1
        await page.keyboard.press('Home');
        await page.keyboard.press('ArrowUp'); // Beta
        let activeText = await page.evaluate(() => document.activeElement?.textContent?.trim() || '');
        expect(activeText, 'ArrowUp from Gamma should reach Beta').toBe('Beta');

        await page.keyboard.press('Home');
        await page.keyboard.press('ArrowUp'); // Alpha
        activeText = await page.evaluate(() => document.activeElement?.textContent?.trim() || '');
        expect(activeText, 'ArrowUp from Beta should reach Alpha').toBe('Alpha');

        await page.keyboard.press('Home');
        await page.keyboard.press('ArrowUp'); // H1
        const activeId = await page.evaluate(() => document.activeElement?.id || '');
        expect(activeId, 'ArrowUp at start of first block should return focus to #page-title-h1').toBe('page-title-h1');

        // ArrowDown from H1 all the way down to Gamma
        await page.keyboard.press('ArrowDown'); // Alpha
        expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('Alpha');
        await page.keyboard.press('End');
        await page.keyboard.press('ArrowDown'); // Beta
        expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('Beta');
        await page.keyboard.press('End');
        await page.keyboard.press('ArrowDown'); // Gamma
        expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('Gamma');

        // Backspace at offset 0 of Gamma merges into Beta -> "BetaGamma"
        await page.keyboard.press('Home');
        await page.keyboard.press('Backspace');
        await expect(page.locator('#page-blocks .block')).toHaveCount(2);
        let blockTexts = await page.locator('#page-blocks .block .block-editable').allTextContents();
        expect(blockTexts.map((t) => t.trim())).toEqual(['Alpha', 'BetaGamma']);

        // Alt+ArrowUp moves focused block (BetaGamma) above Alpha
        await page.keyboard.press('Alt+ArrowUp');
        blockTexts = await page.locator('#page-blocks .block .block-editable').allTextContents();
        expect(blockTexts.map((t) => t.trim())).toEqual(['BetaGamma', 'Alpha']);

        // Alt+ArrowDown moves it back below Alpha
        await page.keyboard.press('Alt+ArrowDown');
        blockTexts = await page.locator('#page-blocks .block .block-editable').allTextContents();
        expect(blockTexts.map((t) => t.trim())).toEqual(['Alpha', 'BetaGamma']);

        // Tab indents BetaGamma (depth 0 -> 1), Shift+Tab outdents (1 -> 0)
        await page.keyboard.press('Tab');
        await expect(page.locator('#page-blocks .block').nth(1)).toHaveAttribute('data-depth', '1');
        await page.keyboard.press('Shift+Tab');
        await expect(page.locator('#page-blocks .block').nth(1)).toHaveAttribute('data-depth', '0');

        // Markdown input rules: Enter -> '## ' -> Heading 2, Enter -> '[] ' -> To-do, Enter -> '---' -> Divider
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('## Markdown Heading');
        await expect(page.locator('#page-blocks .block[data-block-type="heading"]').first()).toContainText('Markdown Heading');

        await page.keyboard.press('Enter');
        await page.keyboard.type('[] Keyboard Todo');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]').first()).toContainText('Keyboard Todo');

        // Formatting (Mod+B) + Undo (Mod+Z) check on Alpha paragraph (including SELECT_ALL element-node range!)
        const alphaEd = page.locator('#page-blocks .block .block-editable').first();
        await alphaEd.click();
        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.press(MOD_B);
        await expect(alphaEd.locator('b, strong')).toContainText('Alpha');
        await page.keyboard.press(MOD_Z);
        await expect(alphaEd.locator('b, strong')).toHaveCount(0);

        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });
        await page.reload({ waitUntil: 'networkidle' });
        const persistedTexts = await page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').allTextContents();
        expect(persistedTexts.map((t) => t.trim()).filter(Boolean)).toEqual(['Alpha', 'BetaGamma']);
        await expect(page.locator('#page-blocks .block[data-block-type="heading"]').first()).toContainText('Markdown Heading');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]').first()).toContainText('Keyboard Todo');

        await monitor.assertClean('DeepUX-2-KeyboardNav');
      });

      // =========================================================================
      // 3. Slash menu live filter + highlight + ALL 3 groups + Media + Table + Embedded DB on one rich doc page
      // =========================================================================
      let richPageId;
      await test.step('3. Slash menu live filter (/co), highlight, ALL 3 groups (Basic/Media/Advanced)', async () => {
        richPageId = await createFreshPage(page, wsSlug, 'Full Feature Doc');

        // Enter from H1 into first paragraph
        await page.locator('#page-title-h1').click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');

        // Type '/' and verify ALL 3 groups & all 11 items exist in #slash-popover
        await page.keyboard.type('/');
        const popover = page.locator('#slash-popover');
        await expect(popover).toBeVisible();

        const requiredIds = [
          '#slash-opt-paragraph',
          '#slash-opt-h2',
          '#slash-opt-h3',
          '#slash-opt-todo',
          '#slash-opt-callout',
          '#slash-opt-code',
          '#slash-opt-divider',
          '#slash-opt-image',
          '#slash-opt-file',
          '#slash-opt-table',
          '#slash-opt-database',
        ];
        for (const sel of requiredIds) {
          await expect(page.locator(sel), `Slash menu missing ${sel}`).toBeVisible();
        }
        await expect(page.locator('#slash-popover [data-slash-group="basic"]')).toBeVisible();
        await expect(page.locator('#slash-popover [data-slash-group="media"]')).toBeVisible();
        await expect(page.locator('#slash-popover [data-slash-group="advanced"]')).toBeVisible();

        // Live-filter by typing 'co' after '/' -> '/co' should filter to Code block and highlight it!
        await page.keyboard.type('co');
        await expect(page.locator('#slash-opt-code')).toBeVisible();
        await expect(page.locator('#slash-opt-code')).toHaveClass(/active/);
        await expect(page.locator('#slash-opt-code')).toHaveAttribute('aria-selected', 'true');
        await expect(page.locator('#slash-opt-paragraph')).toBeHidden();
        await expect(page.locator('#slash-opt-image')).toBeHidden();

        // Press Enter -> inserts Code block and strips '/co'
        await page.keyboard.press('Enter');
        await expect(popover).toBeHidden();
        const codeEd = page.locator('#page-blocks .block[data-block-type="code"] .block-editable').first();
        await expect(codeEd).toBeVisible();
        expect((await codeEd.textContent()).trim()).not.toContain('/co');
        await page.keyboard.type('SELECT 42 AS answer;');

        // Replace with clean starting blocks for the rich document test: add 2 paragraphs first
        // Let's create a fresh clean page for exact index verification of Table & DB
        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });
        await monitor.assertClean('DeepUX-3-SlashFilter');
      });

      // =========================================================================
      // 4. Static Table placement, zero weird indent, cell editing & persistence
      // =========================================================================
      await test.step('4. Static Table at index 2 (after 2 paragraphs), flush left alignment, Tab editing, +Row/+Col, reload persistence', async () => {
        richPageId = await createFreshPage(page, wsSlug, 'Rich Workspace Spec');

        await page.locator('#page-title-h1').click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Paragraph Alpha before table.');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Paragraph Beta right above table.');
        await page.keyboard.press('Enter');

        // Type '/ta' to filter to Table (label prefix "Table" must rank #1 over alias "task") and press Enter!
        await page.keyboard.type('/ta');
        await expect(page.locator('#slash-popover')).toBeVisible();
        await expect(page.locator('#slash-opt-table')).toBeVisible();
        await expect(page.locator('#slash-opt-table')).toHaveClass(/active/);
        await page.keyboard.press('Enter');

        const tableBlock = page.locator('#page-blocks .block[data-block-type="table"]').first();
        await expect(tableBlock).toBeVisible();

        // Assert exact DOM index == 2 (right after the 2 paragraphs, NOT prepended to 0!)
        const beforeReloadGeometry = await page.evaluate(() => {
          const blocks = Array.from(document.querySelectorAll('#page-blocks > .block[data-block-id]'));
          const idx = blocks.findIndex((b) => b.dataset.blockType === 'table');
          const pRect = blocks[0]?.querySelector('.block-content')?.getBoundingClientRect();
          const tRect = blocks[idx]?.querySelector('.db-table-wrap')?.getBoundingClientRect();
          return {
            total: blocks.length,
            types: blocks.map((b) => b.dataset.blockType),
            tableIdx: idx,
            tableDepth: blocks[idx]?.dataset.depth,
            pLeft: pRect ? pRect.left : -1,
            tLeft: tRect ? tRect.left : -1,
            pWidth: pRect ? pRect.width : 0,
            tWidth: tRect ? tRect.width : 0,
          };
        });
        expect(beforeReloadGeometry.tableIdx, `Table should be at index 2 (empty slash trigger paragraph replaced), got types=${JSON.stringify(beforeReloadGeometry.types)}`).toBe(2);
        expect(beforeReloadGeometry.tableDepth).toBe('0');
        expect(
          Math.abs(beforeReloadGeometry.tLeft - beforeReloadGeometry.pLeft),
          `Table left (${beforeReloadGeometry.tLeft}) should align flush with paragraph left (${beforeReloadGeometry.pLeft}) — no weird indent!`
        ).toBeLessThanOrEqual(8);

        // Edit table cells with Tab navigation
        const header0 = tableBlock.locator('.table-cell-editable').nth(0);
        await header0.click();
        await page.keyboard.press(SELECT_ALL);
        await header0.fill('Component');
        await page.keyboard.press('Tab'); // header 1
        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.type('Owner');
        await page.keyboard.press('Tab'); // row 1 col 0
        await page.keyboard.type('SQLite WAL');
        await page.keyboard.press('Tab'); // row 1 col 1
        await page.keyboard.type('Core');

        // Add row, delete row, add row again & add column
        await tableBlock.locator('[data-table-add-row]').click();
        await expect(tableBlock.locator('tbody tr')).toHaveCount(2);
        await tableBlock.locator('[data-table-del-row]').click();
        await expect(tableBlock.locator('tbody tr')).toHaveCount(1);
        await tableBlock.locator('[data-table-add-row]').click();
        await tableBlock.locator('[data-table-add-col]').click();
        await expect(tableBlock.locator('thead th')).toHaveCount(3);
        await expect(tableBlock.locator('tbody tr')).toHaveCount(2);

        // Edit newly added row 2 col 0
        const newRowCell = tableBlock.locator('tbody tr').nth(1).locator('td').nth(0);
        await newRowCell.click();
        await page.keyboard.type('Wails Desktop');
        await newRowCell.blur();

        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });

        // HARD RELOAD -> Table MUST stay at index 2 and keep all cells/rows/cols!
        await page.reload({ waitUntil: 'networkidle' });
        const afterReload = await page.evaluate(() => {
          const blocks = Array.from(document.querySelectorAll('#page-blocks > .block[data-block-id]'));
          const idx = blocks.findIndex((b) => b.dataset.blockType === 'table');
          const pRect = blocks[0]?.querySelector('.block-content')?.getBoundingClientRect();
          const tRect = blocks[idx]?.querySelector('.db-table-wrap')?.getBoundingClientRect();
          return {
            types: blocks.map((b) => b.dataset.blockType),
            tableIdx: idx,
            pLeft: pRect ? pRect.left : -1,
            tLeft: tRect ? tRect.left : -1,
          };
        });
        expect(afterReload.tableIdx, `Table floated after reload! types=${JSON.stringify(afterReload.types)}`).toBe(2);
        expect(Math.abs(afterReload.tLeft - afterReload.pLeft)).toBeLessThanOrEqual(8);

        const reloadedTable = page.locator('#page-blocks .block[data-block-type="table"]').first();
        await expect(reloadedTable.locator('thead th')).toHaveCount(3);
        await expect(reloadedTable.locator('tbody tr')).toHaveCount(2);
        await expect(reloadedTable).toContainText('Component');
        await expect(reloadedTable).toContainText('Owner');
        await expect(reloadedTable).toContainText('SQLite WAL');
        await expect(reloadedTable).toContainText('Wails Desktop');

        await monitor.assertClean('DeepUX-4-Table');
      });

      // =========================================================================
      // 5. Image & File blocks via slash menu (upload, naturalWidth > 0, alt/caption, download 200, reload persistence)
      // =========================================================================
      await test.step('5. Image & File blocks: upload PNG & TXT via slash menu, verify render/download & reload persistence', async () => {
        // Upload Image via slash menu (#slash-trigger -> #slash-opt-image)
        const [imgUploadResp] = await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/files') && r.request().method() === 'POST'),
          (async () => {
            await page.click('#slash-trigger');
            await expect(page.locator('#slash-opt-image')).toBeVisible();
            const fileChooserPromise = page.waitForEvent('filechooser');
            await page.click('#slash-opt-image');
            const chooser = await fileChooserPromise;
            await chooser.setFiles({
              name: 'diagram.png',
              mimeType: 'image/png',
              buffer: makeValidTestPNG(),
            });
          })(),
        ]);
        expect(imgUploadResp.status()).toBeLessThan(300);

        const imgBlock = page.locator('#page-blocks .block[data-block-type="image"]').first();
        await expect(imgBlock).toBeVisible();
        const imgEl = imgBlock.locator('img.doc-image');
        await expect(imgEl).toBeVisible();
        await expect.poll(async () => imgEl.evaluate((el) => el.complete && el.naturalWidth > 0)).toBe(true);

        // Edit caption & alt text
        const cap = imgBlock.locator('[data-image-caption]');
        await cap.click();
        await cap.fill('Architecture overview figure');
        await cap.blur();
        const altInput = imgBlock.locator('[data-image-alt]');
        await altInput.fill('Terracotta sample diagram');
        await altInput.blur();

        // Upload File (.txt) via slash menu (#slash-trigger -> #slash-opt-file)
        const [fileUploadResp] = await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/files') && r.request().method() === 'POST'),
          (async () => {
            await page.click('#slash-trigger');
            await expect(page.locator('#slash-opt-file')).toBeVisible();
            const fileChooserPromise = page.waitForEvent('filechooser');
            await page.click('#slash-opt-file');
            const chooser = await fileChooserPromise;
            await chooser.setFiles({
              name: 'notes.txt',
              mimeType: 'text/plain',
              buffer: Buffer.from('Metis offline-first architecture notes.\n', 'utf8'),
            });
          })(),
        ]);
        expect(fileUploadResp.status()).toBeLessThan(300);

        const fileBlock = page.locator('#page-blocks .block[data-block-type="file"]').first();
        await expect(fileBlock).toBeVisible();
        const fileLink = fileBlock.locator('a.doc-file-link');
        await expect(fileLink).toContainText('notes.txt');
        const fileHref = await fileLink.getAttribute('href');
        expect(fileHref).toMatch(/^\/f\//);

        // Verify download endpoint returns 200 OK with exact content
        const dlResp = await page.request.get(`${server.baseURL}${fileHref}`);
        expect(dlResp.status()).toBe(200);
        expect(await dlResp.text()).toContain('Metis offline-first architecture notes.');

        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });

        // Reload and verify Image + alt + caption + File card all persisted
        await page.reload({ waitUntil: 'networkidle' });
        const reloadedImg = page.locator('#page-blocks .block[data-block-type="image"] img.doc-image').first();
        await expect(reloadedImg).toBeVisible();
        await expect.poll(async () => reloadedImg.evaluate((el) => el.complete && el.naturalWidth > 0)).toBe(true);
        await expect(reloadedImg).toHaveAttribute('alt', 'Terracotta sample diagram');
        await expect(page.locator('#page-blocks .block[data-block-type="image"] [data-image-caption]').first()).toContainText('Architecture overview figure');
        await expect(page.locator('#page-blocks .block[data-block-type="file"] a.doc-file-link').first()).toContainText('notes.txt');

        await monitor.assertClean('DeepUX-5-Media');
      });

      // =========================================================================
      // 6. Embedded Database persistence & full data workflow (no nav away, persists across nav + hard reload!)
      // =========================================================================
      await test.step('6. Embedded Database inline creation, 2 rows, inline edits, Board drag to In Progress, List, nav away + back + hard reload', async () => {
        const docUrlBefore = page.url();

        await page.click('#slash-trigger');
        await expect(page.locator('#slash-opt-database')).toBeVisible();
        await page.click('#slash-opt-database');

        // Must NOT navigate away!
        expect(page.url()).toBe(docUrlBefore);

        const dbBlock = page.locator('#page-blocks .block[data-block-type="database"]').first();
        await expect(dbBlock).toBeVisible({ timeout: 10_000 });
        const dbSection = dbBlock.locator('[data-island="dbview"]');
        await expect(dbSection).toBeVisible({ timeout: 10_000 });

        // Add 2 rows inline
        for (const title of ['Ship Debounced Batching', 'Polish Table Alignment']) {
          await Promise.all([
            page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'POST'),
            dbSection.locator('[data-db-add-row]').first().click(),
          ]);
          const lastEditable = dbSection.locator('.db-cell-editable').last();
          await lastEditable.click();
          await page.keyboard.press(SELECT_ALL);
          await lastEditable.fill(title);
          await Promise.all([
            page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
            lastEditable.press('Enter'),
          ]);
        }

        // Also edit Priority select and Due date inline on row 1
        const prioSel = dbSection.locator('[data-row-prop-select]').first();
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          prioSel.selectOption({ label: 'High' }),
        ]);
        const dueInp = dbSection.locator('[data-row-prop-input][type="date"]').first();
        await dueInp.fill('2026-12-15');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          dueInp.blur(),
        ]);

        await expect(dbSection).toContainText('Ship Debounced Batching');
        await expect(dbSection).toContainText('Polish Table Alignment');

        // Switch Table -> Board
        await dbSection.locator('.view-tab[data-db-view-kind="board"]').click();
        await expect(dbSection.locator('.db-board')).toBeVisible();
        await expect(dbSection.locator('.board-col')).toHaveCount(3);

        // Drag first card ("Ship Debounced Batching") to "In Progress" column
        const card = dbSection.locator('.board-card', { hasText: 'Ship Debounced Batching' }).first();
        const inProgressCol = dbSection.locator('.board-col[data-board-status="In Progress"]');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          card.dragTo(inProgressCol),
        ]);
        await expect(inProgressCol.locator('.board-count')).toHaveText('1');
        await expect(inProgressCol).toContainText('Ship Debounced Batching');

        // Switch to List
        await dbSection.locator('.view-tab[data-db-view-kind="list"]').click();
        await expect(dbSection.locator('.db-list')).toBeVisible();
        await expect(dbSection.locator('.db-list-row')).toHaveCount(2);

        // Wait for page ops (including database block insert + view_id update) to reach synced
        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });

        // Record block order before navigating away
        const orderBeforeNav = await page.evaluate(() =>
          Array.from(document.querySelectorAll('#page-blocks > .block[data-block-id]')).map((b) => b.dataset.blockType)
        );
        const dbIndexBefore = orderBeforeNav.indexOf('database');
        expect(dbIndexBefore).toBeGreaterThan(2);

        // Navigate away to Home, navigate BACK to the doc page, AND HARD RELOAD!
        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
        await page.goto(`${server.baseURL}/w/${wsSlug}/p/${richPageId}`, { waitUntil: 'networkidle' });
        await page.reload({ waitUntil: 'networkidle' });

        // Assert embedded Database is STILL there at the exact same position with BOTH rows and "In Progress"!
        const orderAfterNav = await page.evaluate(() =>
          Array.from(document.querySelectorAll('#page-blocks > .block[data-block-id]')).map((b) => b.dataset.blockType)
        );
        expect(orderAfterNav).toEqual(orderBeforeNav);

        const reloadedDb = page.locator('#page-blocks .block[data-block-type="database"] [data-island="dbview"]').first();
        await expect(reloadedDb).toBeVisible();
        // Assert persisted active view ("List") survived navigation + hard reload!
        await expect(reloadedDb.locator('.db-list')).toBeVisible();
        await expect(reloadedDb).toContainText('Ship Debounced Batching');
        await expect(reloadedDb).toContainText('Polish Table Alignment');
        await expect(reloadedDb).toContainText('In Progress');
        await expect(reloadedDb).toContainText('High');

        // Switch to Table view and verify Due date also persisted, then wait for synced before screenshots
        await reloadedDb.locator('.view-tab[data-db-view-kind="table"]').click();
        await expect(reloadedDb.locator('.db-table')).toBeVisible();
        await expect(reloadedDb.locator('[data-row-prop-input][type="date"]').first()).toHaveValue('2026-12-15');
        await expect(page.locator('#page-version-pill')).toContainText('synced', { timeout: 10_000 });

        // =========================================================================
        // 7. Light & Warm Dark screenshots + WCAG 2.2 AA audit on the full rich doc page
        // =========================================================================
        await captureScreenshot(page, '06-deep-ux-light.png', 'Rich Doc Page (Light: Text+Table+Image+File+Embedded DB)');
        await runAxeAudit(page, 'Rich Doc Page (Light)');

        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
        await captureScreenshot(page, '07-deep-ux-dark.png', 'Rich Doc Page (Warm Dark: Text+Table+Image+File+Embedded DB)');
        await runAxeAudit(page, 'Rich Doc Page (Warm Dark)');

        // Scroll down to capture Table + Image + File + Embedded Database clearly too
        await reloadedDb.scrollIntoViewIfNeeded();
        await captureScreenshot(page, '08-deep-ux-db-dark.png', 'Rich Doc Page scrolled to Embedded Database (Warm Dark)');

        await monitor.assertClean('DeepUX-6-7-EmbeddedDB-A11y');
      });
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
