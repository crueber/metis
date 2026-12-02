import zlib from 'node:zlib';
import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  captureScreenshot,
  expectNoA11yViolations,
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
const MOD_K = process.platform === 'darwin' ? 'Meta+k' : 'Control+k';
const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_ENTER = process.platform === 'darwin' ? 'Meta+Enter' : 'Control+Enter';
const MOD_SHIFT_M = process.platform === 'darwin' ? 'Meta+Shift+m' : 'Control+Shift+m';

async function readPageVersion(page) {
  const attr = await page.locator('#page-version-pill').getAttribute('data-page-version');
  return Number(attr || 0);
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
    const m = server.getEmails().join('\n').match(/https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\]+/);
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

        const startVer = await readPageVersion(page);

        // Start from H1 -> Enter moves into first block
        const h1 = page.locator('#page-title-h1');
        await h1.click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');

        // Type 4 rapid lines separated by Enter (well within 1500ms debounce)
        await page.keyboard.type('Line One');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Two');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Three');
        await page.keyboard.press('Enter');
        await page.keyboard.type('Line Four');

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
        const endVer = await readPageVersion(page);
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
        await page.keyboard.press('Tab');

        // Confirm pressing Tab in H1 focuses first block (no mouse click needed!)
        const focusedAfterH1Tab = await page.evaluate(() => Boolean(document.activeElement?.closest('#page-blocks .block-editable')));
        expect(focusedAfterH1Tab, 'Pressing Tab in H1 should focus first block').toBe(true);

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

        // Markdown input rules (H1/H2/Todo) + Todo Enter continuation + Empty Todo exit + Divider auto-focus + Inline Link + Live @ Mention + Code Tab/Exit
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('# Markdown H1');
        await expect(page.locator('#page-blocks .block[data-block-type="heading"] h2.doc-h1').first()).toContainText('Markdown H1');

        await page.keyboard.press('Enter');
        await page.keyboard.type('## Markdown Heading');
        await expect(page.locator('#page-blocks .block[data-block-type="heading"] h2.doc-h2').first()).toContainText('Markdown Heading');

        await page.keyboard.press('Enter');
        await page.keyboard.type('[] Keyboard Todo One');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]').first()).toContainText('Keyboard Todo One');

        // Press Enter in non-empty todo -> MUST add a SECOND todo item inside the SAME block!
        await page.keyboard.press('Enter');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-item')).toHaveCount(2);
        await page.keyboard.type('Keyboard Todo Two');
        // Mod+Enter toggles the focused todo item checkbox!
        await page.keyboard.press(MOD_ENTER);
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox').nth(1)).toBeChecked();

        // Press Enter -> third empty todo item -> press Enter again -> exits checklist to paragraph!
        await page.keyboard.press('Enter');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-item')).toHaveCount(3);
        await page.keyboard.press('Enter');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-item')).toHaveCount(2);

        // Type '---' -> inserts divider (no 422!) and auto-focuses a paragraph below!
        await page.keyboard.type('---');
        await expect(page.locator('#page-blocks .block[data-block-type="divider"]')).toHaveCount(1);
        await page.keyboard.type('After divider without mouse ');

        // Live @ mention filtering & keyboard selection!
        await page.keyboard.type('@dog');
        const mentionPop = page.locator('#mention-popover');
        await expect(mentionPop).toBeVisible();
        await expect(mentionPop.locator('.slash-item.active')).toContainText('@Dogfood User');
        await page.keyboard.press('Enter');
        await expect(mentionPop).toBeHidden();
        await expect(page.locator('#page-blocks [data-mention]').first()).toContainText('@Dogfood User');

        // Formatting (Mod+B) + Undo (Mod+Z) + Inline Link Popover (Mod+K, ZERO window.prompt!)
        const alphaEd = page.locator('#page-blocks .block .block-editable').first();
        await alphaEd.click();
        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.press(MOD_B);
        await expect(alphaEd.locator('b, strong')).toContainText('Alpha');
        await page.keyboard.press(MOD_Z);
        await expect(alphaEd.locator('b, strong')).toHaveCount(0);

        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.press(MOD_K);
        const linkPop = page.locator('#link-popover');
        await expect(linkPop).toBeVisible();
        await page.locator('#link-url-input').fill('https://example.com/metis');
        await page.keyboard.press('Enter');
        await expect(linkPop).toBeHidden();
        await expect(alphaEd.locator('a[href="https://example.com/metis"]')).toContainText('Alpha');

        // Comments drawer Mod+Shift+M + Esc on desktop (1280px)
        await page.keyboard.press(MOD_SHIFT_M);
        await expect(page.locator('#right-drawer')).not.toHaveClass(/hidden/);
        await page.keyboard.press('Escape');
        await expect(page.locator('#right-drawer')).toHaveClass(/hidden/);

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
        await page.reload({ waitUntil: 'networkidle' });
        const persistedTexts = await page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').allTextContents();
        expect(persistedTexts.map((t) => t.trim()).filter(Boolean)).toEqual(['Alpha', 'BetaGamma', 'After divider without mouse @Dogfood User']);
        await expect(page.locator('#page-blocks .block[data-block-type="heading"] h2.doc-h1').first()).toContainText('Markdown H1');
        await expect(page.locator('#page-blocks .block[data-block-type="heading"] h2.doc-h2').first()).toContainText('Markdown Heading');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-item')).toHaveCount(2);
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox').nth(1)).toBeChecked();
        await expect(page.locator('#page-blocks .block[data-block-type="divider"]')).toHaveCount(1);
        await expect(page.locator('#page-blocks a[href="https://example.com/metis"]').first()).toContainText('Alpha');

        // Heading keyboard shortcuts MUST preserve live block text immediately AND block menu omits Turn-into clutter
        const betaBlock = page.locator('#page-blocks .block').filter({ hasText: 'BetaGamma' }).first();
        const betaId = await betaBlock.getAttribute('data-block-id');
        const MOD_ALT = process.platform === 'darwin' ? 'Meta+Alt' : 'Control+Alt';
        for (const [k, sel] of [
          ['1', 'h2.doc-h1'],
          ['2', 'h2.doc-h2'],
          ['3', 'h3.doc-h3'],
          ['0', 'p.doc-paragraph'],
        ]) {
          await page.locator(`#b-${betaId} .block-editable`).first().click();
          await page.keyboard.press(`${MOD_ALT}+${k}`);
          await expect(page.locator(`#b-${betaId} ${sel}`)).toContainText('BetaGamma');
        }
        await page.locator(`#b-${betaId} [data-block-menu-trigger]`).click({ force: true });
        await expect(page.locator('#block-menu [data-baction^="turn-"]')).toHaveCount(0);
        await expect(page.locator('#block-menu')).toBeVisible();
        await page.keyboard.press('Escape');
        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

        // Verify /subpage cleans up "/sub" on the parent page before navigating AND auto-focuses H1 on the new subpage
        const parentUrl = page.url();
        await page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last().click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('/sub');
        await expect(page.locator('#slash-popover')).toBeVisible();
        await Promise.all([
          page.waitForURL((u) => u.toString() !== parentUrl),
          page.keyboard.press('Enter'),
        ]);
        await expect(page.locator('#page-title-h1')).toBeFocused();
        await page.keyboard.type('Child Page');
        await page.keyboard.press('Tab');
        expect(await page.evaluate(() => Boolean(document.activeElement?.closest('#page-blocks .block-editable')))).toBe(true);
        await page.goto(parentUrl, { waitUntil: 'networkidle' });
        await expect(page.locator('#page-blocks')).not.toContainText('/sub');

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
          '#slash-opt-h1',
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
        // Tab in code block inserts 2 spaces (does NOT indent block), Mod+Enter exits to paragraph below!
        await page.keyboard.press('Enter');
        await page.keyboard.press('Tab');
        await page.keyboard.type('RETURN 1;');
        await expect(codeEd).toContainText('  RETURN 1;');
        await page.keyboard.press(MOD_ENTER);
        await page.keyboard.type('Exited code block cleanly');
        await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]').last()).toContainText('Exited code block cleanly');

        // Replace with clean starting blocks for the rich document test: add 2 paragraphs first
        // Let's create a fresh clean page for exact index verification of Table & DB
        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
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

        // Edit table cells with Tab navigation (and Tab on last cell auto-appends a new row!)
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
        await page.keyboard.press('Tab'); // last cell Tab -> auto-appends row 2 and focuses col 0!
        await expect(tableBlock.locator('tbody tr')).toHaveCount(2);
        await page.keyboard.type('Wails Desktop');

        // Test + Row / - Row / + Column / - Column buttons
        await tableBlock.locator('[data-table-add-row]').click();
        await expect(tableBlock.locator('tbody tr')).toHaveCount(3);
        await tableBlock.locator('[data-table-del-row]').click();
        await expect(tableBlock.locator('tbody tr')).toHaveCount(2);
        await tableBlock.locator('[data-table-add-col]').click();
        await expect(tableBlock.locator('thead th')).toHaveCount(3);
        await tableBlock.locator('[data-table-add-col]').click();
        await expect(tableBlock.locator('thead th')).toHaveCount(4);
        await tableBlock.locator('[data-table-del-col]').click();
        await expect(tableBlock.locator('thead th')).toHaveCount(3);

        // Escape inside a table cell exits cleanly to an editable paragraph below!
        const newRowCell = tableBlock.locator('tbody tr').nth(1).locator('td').nth(0);
        await newRowCell.click();
        await page.keyboard.press('Escape');
        await page.keyboard.type('Below table via Escape');
        await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]').last()).toContainText('Below table via Escape');

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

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
        // CRITICAL UX CHECK: Insert image BETWEEN existing blocks via '/img' -> MUST open a NEW empty paragraph below the image, NOT drop focus into the pre-existing block below!
        const firstPara = page.locator('#page-blocks > .block[data-block-type="paragraph"] .block-editable').first();
        await firstPara.click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('/img');
        await expect(page.locator('#slash-opt-image')).toBeVisible();
        const [midImgResp] = await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/files') && r.request().method() === 'POST'),
          (async () => {
            const chooserPromise = page.waitForEvent('filechooser');
            await page.keyboard.press('Enter');
            const chooser = await chooserPromise;
            await chooser.setFiles({
              name: 'mid-diagram.png',
              mimeType: 'image/png',
              buffer: makeValidTestPNG(),
            });
          })(),
        ]);
        expect(midImgResp.status()).toBeLessThan(300);

        const activeBelowMidImg = await page.evaluate(() => {
          const ae = document.activeElement;
          const b = ae?.closest?.('.block[data-block-id]');
          const prev = b?.previousElementSibling;
          const next = b?.nextElementSibling;
          return {
            isPara: b?.dataset?.blockType === 'paragraph',
            text: ae?.textContent || '',
            prevType: prev?.dataset?.blockType || '',
            nextText: next?.textContent?.trim() || '',
          };
        });
        expect(activeBelowMidImg.isPara, 'Focus after mid-doc image insert must land in a paragraph').toBe(true);
        expect(activeBelowMidImg.prevType, 'Focused paragraph must be immediately below the newly inserted image').toBe('image');
        expect(activeBelowMidImg.text, 'Focused paragraph below image must be a BRAND NEW empty field, not the pre-existing block!').toBe('');
        expect(activeBelowMidImg.nextText, 'Pre-existing block below must remain intact below the new paragraph').toContain('Paragraph Beta right above table.');
        await page.keyboard.type('Fresh line directly below mid-doc image');

        const imgBlock = page.locator('#page-blocks .block[data-block-type="image"]').first();
        await expect(imgBlock).toBeVisible();
        const imgEl = imgBlock.locator('img.doc-image');
        await expect(imgEl).toBeVisible();
        await expect.poll(async () => imgEl.evaluate((el) => el.complete && el.naturalWidth > 0)).toBe(true);

        // Edit caption -> pressing Enter in caption opens a NEW empty paragraph (not dumping into 'Fresh line...'!)
        const cap = imgBlock.locator('[data-image-caption]');
        await cap.click();
        await cap.fill('Architecture overview figure');
        await page.keyboard.press('Enter');
        const activeAfterCap = await page.evaluate(() => ({
          isPara: document.activeElement?.closest?.('.block[data-block-id]')?.dataset?.blockType === 'paragraph',
          text: document.activeElement?.textContent || '',
        }));
        expect(activeAfterCap.isPara).toBe(true);
        expect(activeAfterCap.text, 'Pressing Enter in image caption should open a fresh empty paragraph rather than dropping into non-empty text').toBe('');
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

        // Clicking the uploaded file link must trigger an actual download in browser mode (and /f/{id} returns 200 OK)
        const [download] = await Promise.all([
          page.waitForEvent('download'),
          fileLink.click(),
        ]);
        expect(download.suggestedFilename()).toBe('notes.txt');
        const dlResp = await page.request.get(`${server.baseURL}${fileHref}`);
        expect(dlResp.status()).toBe(200);
        expect(await dlResp.text()).toContain('Metis offline-first architecture notes.');

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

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

        // Blank general-purpose Database (NOT a hardcoded Task Tracker!)
        const dbTitle = dbSection.locator('.db-title-group .doc-h2');
        await expect(dbTitle).toHaveText('Untitled Database');
        await dbTitle.click();
        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.type('Architecture Inventory');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/pages/') && r.request().method() === 'PATCH'),
          page.keyboard.press('Enter'),
        ]);

        // Add 2 rows inline — clicking + New row auto-selects "Untitled" so typing immediately replaces it!
        for (const [idx, title] of ['SQLite WAL Engine', 'Wails Asset Bridge'].entries()) {
          await Promise.all([
            page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'POST'),
            dbSection.locator('[data-db-add-row]').first().click(),
          ]);
          const rowTitle = dbSection.locator('tbody tr').nth(idx).locator('.db-cell-editable').first();
          await expect(rowTitle).toBeFocused({ timeout: 5000 });
          await page.keyboard.type(title);
          await Promise.all([
            page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
            page.keyboard.press('Enter'),
          ]);
        }

        // Verify blank starter columns (Name, Category, Notes) and edit Category + Notes inline
        await expect(dbSection.locator('thead')).toContainText('Name');
        await expect(dbSection.locator('thead')).toContainText('Category');
        await expect(dbSection.locator('thead')).toContainText('Notes');
        const catSel = dbSection.locator('[data-row-sel]').first();
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          catSel.selectOption({ label: 'General' }),
        ]);
        const notesInp = dbSection.locator('[data-row-prop-input][type="text"]').first();
        await notesInp.fill('Single writer WAL');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          notesInp.blur(),
        ]);

        // Rename "Notes" column to "Summary" via column edit button
        await dbSection.locator('[data-db-edit-prop]').last().click();
        const editBar = dbSection.locator('.db-schema-bar');
        await expect(editBar).toBeVisible();
        await editBar.locator('input[name="name"]').fill('Summary');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/properties/') && r.request().method() === 'PATCH'),
          editBar.locator('button[type="submit"]').click(),
        ]);
        await expect(dbSection.locator('thead')).toContainText('Summary');

        // Add custom Date property via + Property and fill value
        await dbSection.locator('[data-db-toggle-prop]').first().click();
        await editBar.locator('input[name="name"]').fill('Reviewed On');
        await editBar.locator('select[name="type"]').selectOption('date');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/properties') && r.request().method() === 'POST'),
          editBar.locator('button[type="submit"]').click(),
        ]);
        const dueInp = dbSection.locator('[data-row-prop-input][type="date"]').first();
        await dueInp.fill('2026-12-15');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          dueInp.blur(),
        ]);

        await expect(dbSection).toContainText('SQLite WAL Engine');
        await expect(dbSection).toContainText('Wails Asset Bridge');

        // Switch Table -> Board (grouped dynamically by Category: General / Reference / Archive) and move row 1 to Reference!
        await dbSection.locator('.view-tab[data-db-view-kind="board"]').click();
        await expect(dbSection.locator('.db-board')).toBeVisible();
        const card = dbSection.locator('.board-card', { hasText: 'SQLite WAL Engine' }).first();
        const refCol = dbSection.locator('.board-col[data-board-status="Reference"]');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          card.locator('[data-board-move][data-target-status="Reference"]').click(),
        ]);
        await expect(refCol.locator('.board-count')).toHaveText('1');
        await expect(refCol).toContainText('SQLite WAL Engine');

        // Switch to List
        await dbSection.locator('.view-tab[data-db-view-kind="list"]').click();
        await expect(dbSection.locator('.db-list')).toBeVisible();
        await expect(dbSection.locator('.db-list-row')).toHaveCount(2);

        // Wait for page ops (including database block insert + view_id update) to reach synced
        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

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

        // Assert embedded Database is STILL there at the exact same position with BOTH rows, custom title, and "Reference"!
        const orderAfterNav = await page.evaluate(() =>
          Array.from(document.querySelectorAll('#page-blocks > .block[data-block-id]')).map((b) => b.dataset.blockType)
        );
        expect(orderAfterNav).toEqual(orderBeforeNav);

        const reloadedDb = page.locator('#page-blocks .block[data-block-type="database"] [data-island="dbview"]').first();
        await expect(reloadedDb).toBeVisible();
        await expect(reloadedDb.locator('.db-title-group .doc-h2')).toHaveText('Architecture Inventory');
        // Assert persisted active view ("List") survived navigation + hard reload!
        await expect(reloadedDb.locator('.db-list')).toBeVisible();
        await expect(reloadedDb).toContainText('SQLite WAL Engine');
        await expect(reloadedDb).toContainText('Wails Asset Bridge');
        await expect(reloadedDb).toContainText('Reference');

        // Switch to Table view and verify Summary column + Reviewed On date persisted
        await reloadedDb.locator('.view-tab[data-db-view-kind="table"]').click();
        await expect(reloadedDb.locator('.db-table')).toBeVisible();
        await expect(reloadedDb.locator('thead')).toContainText('Summary');
        await expect(reloadedDb.locator('[data-row-prop-input][type="date"]').first()).toHaveValue('2026-12-15');

        // Schema CRUD: add a custom "Estimate" number property via + Property, fill value, and verify persistence
        await reloadedDb.locator('[data-db-toggle-prop]').first().click();
        const schemaBar = reloadedDb.locator('.db-schema-bar');
        await expect(schemaBar).toBeVisible();
        await schemaBar.locator('input[name="name"]').fill('Estimate');
        await schemaBar.locator('select[name="type"]').selectOption('number');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/properties') && r.request().method() === 'POST'),
          schemaBar.locator('button[type="submit"]').click(),
        ]);
        await expect(reloadedDb.locator('thead')).toContainText('Estimate');
        const numInp = reloadedDb.locator('[data-row-prop-input][type="number"]').first();
        await numInp.fill('5');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          numInp.blur(),
        ]);

        // Clipboard image paste -> uploads PNG, inserts 2nd image block + fresh paragraph below!
        const lastPara = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last();
        await lastPara.click();
        const pngB64 = makeValidTestPNG(80, 40).toString('base64');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/files') && r.request().method() === 'POST'),
          lastPara.evaluate((ed, b64) => {
            const bin = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
            const dt = new DataTransfer();
            dt.items.add(new File([bin], 'clipboard-shot.png', { type: 'image/png' }));
            ed.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
          }, pngB64),
        ]);
        await expect(page.locator('#page-blocks .block[data-block-type="image"]')).toHaveCount(2);
        // Focus must land in a fresh editable paragraph right below the pasted image
        await page.keyboard.type('After pasted image');
        await expect(page.locator('#page-blocks')).toContainText('After pasted image');

        // Delete that paragraph via Mod+Shift+Backspace, then restore it with Mod+Z!
        const MOD_SHIFT_BS = process.platform === 'darwin' ? 'Meta+Shift+Backspace' : 'Control+Shift+Backspace';
        await page.keyboard.press(MOD_SHIFT_BS);
        await expect(page.locator('#page-blocks')).not.toContainText('After pasted image');
        await page.keyboard.press(MOD_Z);
        await expect(page.locator('#page-blocks')).toContainText('After pasted image');

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('#page-blocks .block[data-block-type="image"]')).toHaveCount(2);
        await expect(page.locator('#page-blocks')).toContainText('After pasted image');
        const reloadedDb2 = page.locator('#page-blocks .block[data-block-type="database"] [data-island="dbview"]').first();
        await expect(reloadedDb2.locator('thead')).toContainText('Estimate');
        await expect(reloadedDb2.locator('[data-row-prop-input][type="number"]').first()).toHaveValue('5');

        // =========================================================================
        // 7. Light & Warm Dark screenshots + WCAG 2.2 AA audit on the full rich doc page
        // =========================================================================
        await captureScreenshot(page, '06-deep-ux-light.png', 'Rich Doc Page (Light: Text+Table+Image+File+Embedded DB)');
        await expectNoA11yViolations(page, 'Rich Doc Page (Light)');

        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
        await captureScreenshot(page, '07-deep-ux-dark.png', 'Rich Doc Page (Warm Dark: Text+Table+Image+File+Embedded DB)');
        await expectNoA11yViolations(page, 'Rich Doc Page (Warm Dark)');

        // Scroll down to capture Table + Image + File + Embedded Database clearly too
        await reloadedDb2.scrollIntoViewIfNeeded();
        await captureScreenshot(page, '08-deep-ux-db-dark.png', 'Rich Doc Page scrolled to Embedded Database (Warm Dark)');

        await monitor.assertClean('DeepUX-6-7-EmbeddedDB-A11y');
      });

      // =========================================================================
      // 8. Delete page uses styled in-app <dialog> modal (never native confirm())
      // =========================================================================
      await test.step('8. Delete page opens custom <dialog> modal, supports Cancel & Confirm, moves page to Trash', async () => {
        const delTitle = 'Trash Modal Regression';
        await createFreshPage(page, wsSlug, delTitle);
        const delUrl = page.url();

        // Open page menu -> Delete page -> Cancel keeps user on page
        await page.click('#page-menu-btn');
        await page.click('#page-menu [data-paction="delete"]');
        const dlg = page.locator('dialog.modal.modal-sm[open]');
        await expect(dlg).toBeVisible();
        await expect(dlg.locator('.confirm-msg')).toHaveText('Move this page to trash?');
        await captureScreenshot(page, '09-delete-page-modal-dark.png', 'Delete page custom dialog modal (Warm Dark)');
        await dlg.getByRole('button', { name: 'Cancel' }).click();
        await expect(dlg).toBeHidden();
        expect(page.url()).toBe(delUrl);

        // Open page menu -> Delete page -> Confirm redirects to Home & moves page to Trash
        await page.click('#page-menu-btn');
        await page.click('#page-menu [data-paction="delete"]');
        await expect(dlg).toBeVisible();
        await Promise.all([
          page.waitForURL(new RegExp(`/w/${wsSlug}/home`)),
          dlg.getByRole('button', { name: 'Confirm' }).click(),
        ]);

        await page.goto(`${server.baseURL}/w/${wsSlug}/trash`, { waitUntil: 'networkidle' });
        await expect(page.locator('main')).toContainText(delTitle);

        await monitor.assertClean('DeepUX-8-DeletePageModal');
      });

      // =========================================================================
      // 9. U7 Editor power polish: callout icon picker, image drag resize, empty-page batch-delete + Mod+Z
      // =========================================================================
      await test.step('9. U7 Callout icon picker, image drag resize handle, and batch-delete empty-page focus + undo', async () => {
        await createFreshPage(page, wsSlug, 'U7 Power Polish');
        await page.locator('#page-title-h1').click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        await page.keyboard.type('> Callout picker test');
        const calloutAside = page.locator('#page-blocks .block[data-block-type="callout"] .doc-callout').first();
        await expect(calloutAside).toBeVisible();
        await expect(calloutAside).toHaveAttribute('data-callout-icon', 'info');

        // Click callout icon -> opens picker with all 5 icons -> pick 'warning'
        await calloutAside.locator('.callout-icon').click();
        const picker = page.locator('#mention-popover');
        await expect(picker).toBeVisible();
        await expect(picker.locator('.slash-item')).toHaveCount(5);
        await picker.locator('.slash-item', { hasText: 'warning' }).click();
        await expect(picker).toBeHidden();
        await expect(calloutAside).toHaveAttribute('data-callout-icon', 'warning');

        // Paste a tiny image and drag its [data-img-resize] handle
        await calloutAside.locator('.callout-body').click();
        await page.keyboard.press('End');
        await page.keyboard.press('Enter');
        const paraEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last();
        const pngB64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/files') && r.request().method() === 'POST'),
          paraEd.evaluate((ed, b64) => {
            const bin = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
            const dt = new DataTransfer();
            dt.items.add(new File([bin], 'resize-test.png', { type: 'image/png' }));
            ed.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
          }, pngB64),
        ]);
        const imgEl = page.locator('#page-blocks .block[data-block-type="image"] img.doc-image').first();
        const handle = page.locator('#page-blocks .block[data-block-type="image"] [data-img-resize]').first();
        await expect(imgEl).toBeVisible();
        await expect(handle).toBeVisible();
        // Drag resize handle horizontally using pointer events
        const hb = await handle.boundingBox();
        expect(hb).toBeTruthy();
        await page.mouse.move(hb.x + hb.width / 2, hb.y + hb.height / 2);
        await page.mouse.down();
        await page.mouse.move(hb.x + hb.width / 2 + 120, hb.y + hb.height / 2, { steps: 4 });
        await page.mouse.up();
        const resizedW = Number(await imgEl.getAttribute('width'));
        expect(resizedW).toBeGreaterThanOrEqual(160);
        expect(resizedW).toBeLessThanOrEqual(720);

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('#page-blocks .block[data-block-type="callout"] .doc-callout').first()).toHaveAttribute('data-callout-icon', 'warning');
        await expect(page.locator('#page-blocks .block[data-block-type="image"] img.doc-image').first()).toHaveAttribute('width', String(resizedW));

        // Batch-select all blocks (Mod+A twice from editable) -> Backspace empties page -> focus lands on #slash-trigger -> Mod+Z restores all blocks!
        const firstEd = page.locator('#page-blocks .block .block-editable').first();
        await firstEd.click();
        await page.keyboard.press(SELECT_ALL);
        await page.keyboard.press(SELECT_ALL);
        await expect(page.locator('#page-blocks .block.is-selected').first()).toBeVisible();
        await page.keyboard.press('Backspace');
        await expect(page.locator('#page-blocks .block')).toHaveCount(0);
        await expect(page.locator('#slash-trigger')).toBeFocused();
        await page.keyboard.press(MOD_Z);
        await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toHaveCount(1);
        await expect(page.locator('#page-blocks .block[data-block-type="image"]')).toHaveCount(1);

        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

        // Verify #block-menu stays inside the viewport when triggered near the bottom AND scrolls with .page-canvas-wrap
        const lastBlock = page.locator('#page-blocks .block[data-block-id]').last();
        await page.evaluate(() => {
          const wrap = document.querySelector('.page-canvas-wrap');
          const blocks = document.querySelector('#page-blocks');
          if (wrap && blocks) {
            blocks.style.paddingTop = '620px';
            blocks.style.paddingBottom = '600px';
            wrap.scrollTop = 100;
          }
        });
        await lastBlock.locator('[data-block-menu-trigger]').click({ force: true });
        const menuEl = page.locator('#block-menu');
        await expect(menuEl).toBeVisible();
        const mBox1 = await menuEl.boundingBox();
        expect(mBox1).toBeTruthy();
        expect(mBox1.y).toBeGreaterThanOrEqual(40);
        expect(mBox1.y + mBox1.height).toBeLessThanOrEqual(800);
        // Scroll .page-canvas-wrap down by 120px -> menu must scroll UP by ~120px with the page
        await page.evaluate(() => { document.querySelector('.page-canvas-wrap').scrollTop += 120; });
        const mBox2 = await menuEl.boundingBox();
        expect(mBox1.y - mBox2.y).toBeGreaterThan(80);
        await page.keyboard.press('Escape');
        await expect(menuEl).toBeHidden();

        await monitor.assertClean('DeepUX-9-U7Polish');
      });
    } catch (err) {
      const errLines = server.getLogs().split('\n').filter((l) => /ERROR|500|409|ops|lease/i.test(l)).slice(-20).join('\n');
      if (errLines) console.error('=== SERVER LOGS ===\n' + errLines);
      throw err;
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
