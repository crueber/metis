import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';

async function signup(page, server, email = 'wb-tester@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'WB Tester');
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
    if (m) { verifyURL = m[0]; break; }
    await page.waitForTimeout(100);
  }
  expect(verifyURL).toBeTruthy();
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

async function createPage(page, wsSlug, title) {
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
  await page.click('#page-empty-hint');
  await expect(page.locator('#page-blocks .block').first()).toBeVisible({ timeout: 10_000 });
  return pageId;
}

test.describe('Built-in Whiteboard Block Plugin (ADR-030)', () => {
  test('slash insert, pen + stroke width, highlighter, shapes + selectable connector snapping, sticky note, pan without double-grab, expand modal, resize, FTS5, /pub PNG preview, and 360px layout', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext();
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const pageId = await createPage(page, wsSlug, 'Whiteboard Block Spec');

      // 1. Insert Whiteboard block via slash menu.
      await page.click('#slash-trigger');
      const wbOpt = page.locator('#slash-opt-plugin-whiteboard');
      await expect(wbOpt).toBeVisible();
      await wbOpt.click();

      const wbBlock = page.locator('#page-blocks .block[data-block-type="whiteboard"]').first();
      await expect(wbBlock).toBeVisible({ timeout: 10_000 });
      const canvas = wbBlock.locator('canvas.wb-canvas');
      await expect(canvas).toBeVisible({ timeout: 10_000 });
      const box = await canvas.boundingBox();
      expect(box && box.width > 200 && box.height >= 400).toBeTruthy();

      // Track any unintended HTML5 dragstart on ancestor .block during canvas drags.
      await page.evaluate(() => {
        window.__wbDragStarts = 0;
        document.addEventListener('dragstart', () => { window.__wbDragStarts++; }, true);
      });

      // 2. Pen stroke with L (7px) width + blue color.
      await wbBlock.locator('[data-wb-tool="pen"]').click();
      await wbBlock.locator('[data-wb-sw="7"]').click();
      await wbBlock.locator('[data-wb-color="blue"]').click();
      await page.mouse.move(box.x + 30, box.y + 40);
      await page.mouse.down();
      await page.mouse.move(box.x + 90, box.y + 65, { steps: 6 });
      await page.mouse.move(box.x + 140, box.y + 45, { steps: 6 });
      await page.mouse.up();

      // 3. Highlighter stroke with XL (12px) width + amber color.
      await wbBlock.locator('[data-wb-tool="hi"]').click();
      await wbBlock.locator('[data-wb-sw="12"]').click();
      await wbBlock.locator('[data-wb-color="amber"]').click();
      await page.mouse.move(box.x + 30, box.y + 85);
      await page.mouse.down();
      await page.mouse.move(box.x + 160, box.y + 85, { steps: 6 });
      await page.mouse.up();

      // 4. Draw two rectangles, then draw a snapped Arrow between them (Snap is ON by default).
      await wbBlock.locator('[data-wb-tool="rect"]').click();
      await wbBlock.locator('[data-wb-color="accent"]').click();
      await wbBlock.locator('[data-wb-toggle="fill"]').click();
      // Rect 1: (60, 140) -> (180, 220) => right anchor at (180, 180)
      await page.mouse.move(box.x + 60, box.y + 140);
      await page.mouse.down();
      await page.mouse.move(box.x + 180, box.y + 220, { steps: 5 });
      await page.mouse.up();
      // Rect 2: (300, 140) -> (420, 220) => left anchor at (300, 180)
      await page.mouse.move(box.x + 300, box.y + 140);
      await page.mouse.down();
      await page.mouse.move(box.x + 420, box.y + 220, { steps: 5 });
      await page.mouse.up();

      const snapBtn = wbBlock.locator('[data-wb-toggle="snap"]');
      await expect(snapBtn).toHaveAttribute('aria-pressed', 'true');
      await wbBlock.locator('[data-wb-tool="arrow"]').click();
      await page.mouse.move(box.x + 178, box.y + 180);
      await page.mouse.down();
      await page.mouse.move(box.x + 302, box.y + 180, { steps: 6 });
      await page.mouse.up();

      // Toggle Snap OFF and draw a free (unsnapped) Line near Rect 1's right anchor.
      await snapBtn.click();
      await expect(snapBtn).toHaveAttribute('aria-pressed', 'false');
      await wbBlock.locator('[data-wb-tool="line"]').click();
      await page.mouse.move(box.x + 178, box.y + 184);
      await page.mouse.down();
      await page.mouse.move(box.x + 250, box.y + 260, { steps: 5 });
      await page.mouse.up();

      // 5. Add a Sticky Note with searchable text.
      await wbBlock.locator('[data-wb-tool="sticky"]').click();
      await page.mouse.click(box.x + 360, box.y + 320);
      const textEdit = wbBlock.locator('.wb-text-edit');
      await expect(textEdit).toBeVisible();
      await textEdit.fill('UniqueWhiteboardSticky99');
      await textEdit.blur();
      await expect(textEdit).toBeHidden();

      // 6. Pan with Pan tool -> must release cleanly with zero HTML5 dragstart.
      await wbBlock.locator('[data-wb-tool="pan"]').click();
      await page.mouse.move(box.x + 50, box.y + 360);
      await page.mouse.down();
      await page.mouse.move(box.x + 100, box.y + 390, { steps: 5 });
      await page.mouse.up();
      const dragAudit = await wbBlock.evaluate((b) => ({
        dragStarts: window.__wbDragStarts,
        stillPanning: b.querySelector('.wb-stage').classList.contains('is-panning'),
        draggableRestored: b.draggable,
      }));
      expect(dragAudit.dragStarts).toBe(0);
      expect(dragAudit.stillPanning).toBe(false);
      expect(dragAudit.draggableRestored).toBe(true);

      // 7. Expand focus modal and close via Done button.
      const expandBtn = wbBlock.locator('[data-wb-action="expand"]');
      await expandBtn.click();
      await expect(wbBlock.locator('.wb-block')).toHaveClass(/is-expanded/);
      await expandBtn.click();
      await expect(wbBlock.locator('.wb-block')).not.toHaveClass(/is-expanded/);

      // 8. Resize height via drag + keyboard ArrowDown, and add caption.
      const handle = wbBlock.locator('[data-wb-resize]');
      const hBox = await handle.boundingBox();
      await page.mouse.move(hBox.x + hBox.width / 2, hBox.y + hBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(hBox.x + hBox.width / 2, hBox.y + hBox.height / 2 - 100, { steps: 5 });
      await page.mouse.up();
      const draggedH = await wbBlock.locator('.wb-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      await handle.focus();
      await page.keyboard.press('ArrowDown');
      const kbHeight = await wbBlock.locator('.wb-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(kbHeight).toBe(draggedH + 24);

      const capInput = wbBlock.locator('.wb-caption-input');
      await capInput.click();
      await capInput.fill('UniqueWbCaption55');
      await capInput.blur();

      // Wait for debounced PNG preview upload (~1.1s) + synced state.
      await page.waitForTimeout(1600);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 9. Reload and verify elements (pen sw=7, hi sw=12, snapped arrow with from/to, unsnapped line without from/to, sticky, height, caption).
      await page.reload({ waitUntil: 'networkidle' });
      const reloadedWb = page.locator('#page-blocks .block[data-block-type="whiteboard"]').first();
      await expect(reloadedWb.locator('canvas.wb-canvas')).toBeVisible({ timeout: 10_000 });
      const reloadedH = await reloadedWb.locator('.wb-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(reloadedH).toBe(kbHeight);
      await expect(reloadedWb.locator('.wb-caption-input')).toHaveValue('UniqueWbCaption55');

      const persisted = await page.evaluate(() => {
        const boot = JSON.parse(document.querySelector('#page-bootstrap')?.textContent || '{}');
        const blk = (boot.blocks || []).find((b) => b.type === 'whiteboard');
        return blk?.props || null;
      });
      expect(persisted).toBeTruthy();
      const els = persisted.elements || [];
      expect(els.some((e) => e.t === 'pen' && e.sw === 7 && e.c === 'blue')).toBe(true);
      expect(els.some((e) => e.t === 'hi' && e.sw === 12 && e.c === 'amber')).toBe(true);
      const snappedArrow = els.find((e) => e.t === 'arrow');
      expect(snappedArrow?.from?.id && snappedArrow?.to?.id).toBeTruthy();
      const freeLine = els.find((e) => e.t === 'line');
      expect(freeLine && !freeLine.from && !freeLine.to).toBe(true);
      expect(els.some((e) => e.t === 'sticky' && e.text === 'UniqueWhiteboardSticky99')).toBe(true);
      expect(persisted._preview_file_id).toBeTruthy();

      // 10. FTS5 search finds the page via BOTH sticky note text and caption.
      for (const token of ['UniqueWhiteboardSticky99', 'UniqueWbCaption55']) {
        const hits = await page.evaluate(async (q) => {
          const b = JSON.parse(document.querySelector('#page-bootstrap')?.textContent || '{}');
          const r = await fetch(`/api/v1/search?q=${encodeURIComponent(q)}&workspace_id=${encodeURIComponent(b.workspace_id || '')}`);
          return (await r.json())?.results || [];
        }, token);
        expect(hits.some((h) => h.page_id === pageId), `Expected FTS5 hit for ${token}`).toBe(true);
      }

      // 11. Zero-JS /pub/{slug} renders signed PNG preview <img> automatically.
      const pubSlug = await page.evaluate(async (pid) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const r = await fetch(`/api/v1/pages/${pid}/share`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ published: true, allow_index: false }),
        });
        return (await r.json()).publish?.slug || '';
      }, pageId);
      expect(pubSlug).toBeTruthy();

      const noJsCtx = await browser.newContext({ javaScriptEnabled: false });
      try {
        const pubPage = await noJsCtx.newPage();
        await pubPage.goto(`${server.baseURL}/pub/${pubSlug}`, { waitUntil: 'domcontentloaded' });
        const img = pubPage.locator('img.doc-plugin-preview').first();
        await expect(img).toBeVisible();
        const imgSrc = await img.getAttribute('src');
        expect(imgSrc).toMatch(/^\/f\/.+\?st=/);
        const pngResp = await pubPage.request.get(`${server.baseURL}${imgSrc}`);
        expect(pngResp.status()).toBe(200);
        expect(pngResp.headers()['content-type']).toContain('image/png');
      } finally {
        await noJsCtx.close();
      }

      // 12. 360px narrow mobile viewport: zero horizontal page overflow.
      await page.setViewportSize({ width: 360, height: 740 });
      await page.waitForTimeout(150);
      const overflow = await page.evaluate(() => ({
        docScroll: document.documentElement.scrollWidth,
        docClient: document.documentElement.clientWidth,
        wbRight: Math.round(document.querySelector('.wb-block').getBoundingClientRect().right),
      }));
      expect(overflow.docScroll).toBeLessThanOrEqual(overflow.docClient + 1);
      expect(overflow.wbRight).toBeLessThanOrEqual(361);

      await monitor.assertClean('whiteboard-block-plugin');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
