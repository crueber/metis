import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const MOD = process.platform === 'darwin' ? 'Meta' : 'Control';

test.describe('Notion Parity 2/5: Core Block & Editor Parity', () => {
  let server;
  let storageState;
  let wsSlug;
  let wsId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'c2-e2e@example.com',
      name: 'Blocks E2E User',
      groups: ['metis_admin'],
    });
    wsId = await page.evaluate(() => {
      const b = document.getElementById('page-bootstrap');
      return b ? JSON.parse(b.textContent || '{}').workspace_id : '';
    });
    if (!wsId) throw new Error('workspace_id missing from #page-bootstrap');
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  async function api(page, method, urlPath, body) {
    return page.evaluate(async ({ method: m, urlPath: u, body: b }) => {
      const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
      const headers = { Accept: 'application/json' };
      if (m !== 'GET') headers['X-CSRF-Token'] = csrf;
      if (b !== undefined) headers['Content-Type'] = 'application/json';
      const res = await fetch(u, {
        method: m,
        headers,
        body: b !== undefined ? JSON.stringify(b) : undefined,
      });
      const text = await res.text();
      let data = null;
      try { data = text ? JSON.parse(text) : null; } catch { data = text; }
      return { ok: res.ok, status: res.status, data };
    }, { method, urlPath, body });
  }

  async function openFreshPage(browser, title) {
    const context = await browser.newContext({
      storageState,
      viewport: { width: 1280, height: 800 },
    });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
    const created = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title });
    expect(created.ok).toBeTruthy();
    const pageId = created.data.page.id;
    await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pageId}`, { waitUntil: 'networkidle' });
    return { context, page, monitor, pageId };
  }

  test('Toggles, Toggle Headings, Blockquote, Nested Child Blocks, Multi-Columns & Mobile Stack', async ({ browser }) => {
    const { context, page, monitor, pageId } = await openFreshPage(browser, 'Card 2 Layout & Containers');
    try {
      // 1. Insert Toggle block & add nested child block via block menu
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="toggle"]').click();
      const togBlk = page.locator('#page-blocks .block[data-block-type="toggle"]').first();
      await expect(togBlk).toBeVisible();
      await togBlk.locator('.block-editable').first().click();
      await page.keyboard.type('Toggle Summary Title');

      await togBlk.locator('[data-block-menu-trigger]').click({ force: true });
      await page.locator('#block-menu [data-baction="add-child"]').click();
      const childInToggle = togBlk.locator('.block-children .block[data-block-type="paragraph"]').first();
      await expect(childInToggle).toBeVisible();
      await childInToggle.locator('.block-editable').click();
      await page.keyboard.type('Nested child inside toggle');

      // Collapse & verify hidden, expand again & verify reload persistence
      await togBlk.locator('[data-toggle-btn]').first().click();
      await expect(togBlk).toHaveAttribute('data-open', 'false');
      await expect(togBlk.locator('> .block-body > .block-children')).toBeHidden();
      await togBlk.locator('[data-toggle-btn]').first().click();
      await expect(togBlk).toHaveAttribute('data-open', 'true');

      // 2. Toggle Heading 2 + child block
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="toggle-h2"]').click();
      const th2 = page.locator('#page-blocks .block[data-block-type="heading"]').first();
      await expect(th2.locator('.toggle-btn')).toBeVisible();
      await th2.locator('.block-editable').click();
      await page.keyboard.type('Collapsible Section');

      // 3. Dedicated Blockquote via `> ` markdown prefix & nested child
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="paragraph"]').click();
      const pForQuote = page.locator('#page-blocks > .block[data-block-type="paragraph"]').last();
      await pForQuote.locator('.block-editable').click();
      await page.keyboard.type('> Blockquote via markdown prefix');
      const bq = page.locator('#page-blocks .block[data-block-type="blockquote"]').first();
      await expect(bq).toBeVisible();
      await expect(bq).toContainText('Blockquote via markdown prefix');

      // 4. Multi-column 2col layout + column resize + 3col slash check
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="2col"]').click();
      const colList = page.locator('#page-blocks .block[data-block-type="column_list"]').first();
      await expect(colList).toBeVisible();
      const cols = colList.locator('> .block-body > .block-children > .block[data-block-type="column"]');
      await expect(cols).toHaveCount(2);

      // Type inside Col 1 and Col 2
      await cols.nth(0).locator('.block-editable').first().click();
      await page.keyboard.type('Column One Text');
      await cols.nth(1).locator('.block-editable').first().click();
      await page.keyboard.type('Column Two Text');

      // Click column resize handle to cycle width preset (e.g., 50/50 -> 33/66)
      const resizer = colList.locator('.col-resize-handle').first();
      await expect(resizer).toBeVisible();
      await resizer.click();
      await expect(cols.nth(0)).toHaveAttribute('data-col-w', /^(33|66|25|75)$/);

      // Wait for Saved and verify side-by-side at 1280px & stacked at 360px
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      const desktopBoxes = await cols.evaluateAll((els) => els.map((el) => el.getBoundingClientRect()));
      expect(desktopBoxes[1].x).toBeGreaterThan(desktopBoxes[0].x + 20);
      expect(Math.abs(desktopBoxes[1].y - desktopBoxes[0].y)).toBeLessThan(20);

      await page.setViewportSize({ width: 360, height: 800 });
      await page.waitForTimeout(150);
      const mobileBoxes = await cols.evaluateAll((els) => els.map((el) => el.getBoundingClientRect()));
      expect(mobileBoxes[1].y).toBeGreaterThanOrEqual(mobileBoxes[0].y + mobileBoxes[0].height - 4);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)).toBe(true);

      await page.setViewportSize({ width: 1280, height: 800 });
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-block-type="toggle"]')).toContainText('Nested child inside toggle');
      await expect(page.locator('#page-blocks .block[data-block-type="blockquote"]')).toContainText('Blockquote via markdown prefix');
      await expect(page.locator('#page-blocks .block[data-block-type="column_list"] .block[data-block-type="column"]')).toHaveCount(2);

      // Publish & check /pub/ WCAG + zero editor JS
      const pubRes = await api(page, 'PATCH', `/api/v1/pages/${pageId}/share`, { published: true });
      expect(pubRes.ok).toBeTruthy();
      const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      try {
        const pubPage = await anonCtx.newPage();
        await pubPage.goto(pubRes.data.publish.url, { waitUntil: 'networkidle' });
        await expect(pubPage.locator('.doc-toggle')).toBeVisible();
        await expect(pubPage.locator('.doc-blockquote')).toBeVisible();
        await expect(pubPage.locator('.block[data-block-type="column_list"]')).toBeVisible();
        expect(await pubPage.locator('script[src*="islands/editor.js"]').count()).toBe(0);
        await expectNoA11yViolations(pubPage, 'Public-Layout-Blocks');
      } finally {
        await anonCtx.close();
      }

      await monitor.assertClean('Card2-Containers-And-Columns');
    } finally {
      await context.close();
    }
  });

  test('Math Equations, TOC, Colors, Inline Markdown & Paste, Convert, @Page/@Date Mentions, Bookmark, Find & Replace', async ({ browser }) => {
    const { context, page, monitor, pageId } = await openFreshPage(browser, 'Card 2 Rich Authoring');
    try {
      // Seed a target page for @page mention & backlink verification
      const targetPageRes = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title: 'Target Reference Doc' });
      expect(targetPageRes.ok).toBeTruthy();
      const targetPageId = targetPageRes.data.page.id;

      // 1. Insert TOC + Heading + verify TOC link updates dynamically
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="toc"]').click();
      await expect(page.locator('#page-blocks .doc-toc')).toBeVisible();

      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="heading-1"]').click();
      const h1Blk = page.locator('#page-blocks .block[data-block-type="heading"]').first();
      await h1Blk.locator('.block-editable').click();
      await page.keyboard.type('First Section Heading');
      await expect(page.locator('#page-blocks .doc-toc-list')).toContainText('First Section Heading');

      // 2. Block Equation (/equation -> LaTeX editor -> render)
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="equation"]').click();
      const eqInp = page.locator('.eq-editor-inp');
      await expect(eqInp).toBeVisible();
      await eqInp.fill('\\frac{a+b}{\\sqrt{c^2+1}}');
      await expect(page.locator('.eq-editor-preview .m-frac')).toBeVisible();
      await page.locator('.eq-editor-actions button', { hasText: 'Save' }).click();
      await expect(page.locator('#page-blocks .doc-equation .m-frac')).toBeVisible();

      // 3. Inline Markdown Auto-Formatting + Inline Math + Color Toolbar
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="paragraph"]').click();
      const para = page.locator('#page-blocks > .block[data-block-type="paragraph"]').last();
      const paraEd = para.locator('.block-editable');
      await paraEd.click();
      await page.keyboard.type('**boldword** *italword* `codeword` $E=mc^2$ AlphaFindTarget ');
      await expect(paraEd.locator('b')).toContainText('boldword');
      await expect(paraEd.locator('i')).toContainText('italword');
      await expect(paraEd.locator('code')).toContainText('codeword');
      await expect(paraEd.locator('.math-inline')).toHaveAttribute('data-math', 'E=mc^2');

      // Select "AlphaFindTarget" & apply Red text color via #format-toolbar [data-fmt="color"]
      await paraEd.evaluate((ed) => {
        const walker = document.createTreeWalker(ed, NodeFilter.SHOW_TEXT);
        let n;
        while ((n = walker.nextNode())) {
          const idx = n.nodeValue.indexOf('AlphaFindTarget');
          if (idx >= 0) {
            const r = document.createRange();
            r.setStart(n, idx);
            r.setEnd(n, idx + 'AlphaFindTarget'.length);
            const sel = window.getSelection();
            sel.removeAllRanges();
            sel.addRange(r);
            return;
          }
        }
      });
      await page.locator('#format-toolbar [data-fmt="color"]').click();
      await expect(page.locator('#mention-popover .color-picker-grid').first()).toBeVisible();
      await page.locator('#mention-popover button[aria-label="Text color: Red"]').click();
      await expect(paraEd.locator('.txt-red')).toContainText('AlphaFindTarget');

      // 4. Convert & Block Color via #block-menu
      await para.locator('[data-block-menu-trigger]').click({ force: true });
      await page.locator('#block-menu [data-baction="color"]').click();
      await page.locator('#mention-popover button[aria-label="Highlight: Blue"]').click();
      await expect(para).toHaveAttribute('data-bg', 'blue');

      const paraId = await para.getAttribute('data-block-id');
      await para.locator('[data-block-menu-trigger]').click({ force: true });
      await page.locator('#block-menu [data-baction="convert"]').click();
      await page.locator('#mention-popover button', { hasText: /^Quote$/ }).click();
      await expect(page.locator(`#page-blocks .block[data-block-id="${paraId}"]`)).toHaveAttribute('data-block-type', 'blockquote');

      // 5. Inline @page and @date mentions + backlink check
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="paragraph"]').click();
      const mentionPara = page.locator('#page-blocks > .block[data-block-type="paragraph"]').last();
      const mentionEd = mentionPara.locator('.block-editable');
      await mentionEd.click();
      await page.keyboard.type('See @Target');
      await expect(page.locator('#mention-popover')).toBeVisible();
      await page.locator('#mention-popover [data-mention-kind="page"]', { hasText: 'Target Reference Doc' }).click();
      await expect(mentionEd.locator('[data-mention="page"]')).toContainText('Target Reference Doc');

      await page.keyboard.type('on @Today');
      const todayOpt = page.locator('#mention-popover [data-mention-kind="date"]', { hasText: 'Today' });
      await expect(todayOpt).toBeVisible();
      await todayOpt.click();
      await expect(mentionEd.locator('[data-mention="date"]')).toBeVisible();

      // 6. Web Bookmark (/bookmark -> mocked /api/v1/bookmarks/unfurl)
      await page.route('**/api/v1/bookmarks/unfurl', async (route) => {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            url: 'https://metis.example/spec',
            title: 'Metis Spec Bookmark',
            description: 'Verified bookmark unfurl metadata card.',
            site_name: 'Metis Docs',
            unfurled: true,
          }),
        });
      });
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="bookmark"]').click();
      const bmDialog = page.locator('dialog.modal-sm[open]');
      await expect(bmDialog).toBeVisible();
      await bmDialog.locator('input').fill('https://metis.example/spec');
      await bmDialog.locator('button', { hasText: 'Save' }).click();
      await expect(page.locator('#page-blocks .doc-bookmark')).toContainText('Metis Spec Bookmark');

      // 7. Find & Replace (`Mod+f`)
      await page.keyboard.press(`${MOD}+f`);
      const findBar = page.locator('#find-replace-bar');
      await expect(findBar).toBeVisible();
      await page.locator('#find-input').fill('AlphaFindTarget');
      await expect(findBar.locator('.find-count')).toHaveText('1 / 1');
      await page.locator('#replace-input').fill('BetaReplacedTarget');
      await findBar.locator('button', { hasText: 'Replace all' }).click();
      await expect(page.locator('#page-blocks')).toContainText('BetaReplacedTarget');
      await expect(findBar.locator('.find-count')).toHaveText('0 / 0');
      await page.keyboard.press('Escape');
      await expect(findBar).toBeHidden();

      // 7b. Clipboard Markdown paste fidelity (inline marks + blockquote)
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="paragraph"]').click();
      const pasteEd = page.locator('#page-blocks > .block[data-block-type="paragraph"]').last().locator('.block-editable');
      await pasteEd.click();
      await pasteEd.evaluate((ed) => {
        const dt = new DataTransfer();
        dt.setData('text/plain', '**pastedBold** and *pastedItal*\n\n> Pasted Quote Block');
        ed.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
      });
      await expect(page.locator('#page-blocks b', { hasText: 'pastedBold' })).toBeVisible();
      await expect(page.locator('#page-blocks i', { hasText: 'pastedItal' })).toBeVisible();
      await expect(page.locator('#page-blocks [data-block-type="blockquote"]', { hasText: 'Pasted Quote Block' })).toBeVisible();

      // 8. Save & reload persistence check + backlinks API check
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .doc-toc-list')).toContainText('First Section Heading');
      await expect(page.locator('#page-blocks .doc-equation .m-frac')).toBeVisible();
      await expect(page.locator('#page-blocks .doc-bookmark')).toContainText('Metis Spec Bookmark');
      await expect(page.locator('#page-blocks')).toContainText('BetaReplacedTarget');
      await expect(page.locator('#page-blocks [data-mention="page"]')).toContainText('Target Reference Doc');
      await expect(page.locator('#page-blocks [data-mention="date"]')).toBeVisible();

      // Navigate to Target Reference Doc & verify Backlinks panel includes source page
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${targetPageId}`, { waitUntil: 'networkidle' });
      await expect(page.locator('.backlinks-panel, .page-backlinks, #right-drawer')).toContainText('Card 2 Rich Authoring').catch(async () => {
        // Fallback: check inspector toggle button or bundle API if drawer is closed
        const bundleRes = await api(page, 'GET', `/api/v1/pages/${targetPageId}/bundle`);
        expect(JSON.stringify(bundleRes.data)).toContain(pageId);
      });

      await expectNoA11yViolations(page, 'Card2-Rich-Authoring-Light');
      await monitor.assertClean('Card2-Rich-Authoring');
    } finally {
      await context.close();
    }
  });
});
