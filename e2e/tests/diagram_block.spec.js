import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';

async function signup(page, server, email = 'diagram-tester@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'Diagram Tester');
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

test.describe('Built-in Diagram Block Plugin (ADR-030)', () => {
  test('slash insert, drag-and-drop visual editing, port connect, bidirectional Mermaid sync, sequence/state, resize, FTS5, /pub PNG preview, paste, and 360px layout', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext();
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const pageId = await createPage(page, wsSlug, 'Diagram Block Spec');

      // 1. Insert Diagram block via slash menu -> click Flowchart starter.
      await page.click('#slash-trigger');
      const diaOpt = page.locator('#slash-opt-plugin-diagram');
      await expect(diaOpt).toBeVisible();
      await diaOpt.click();

      const diaBlock = page.locator('#page-blocks .block[data-block-type="diagram"]').first();
      await expect(diaBlock).toBeVisible({ timeout: 10_000 });
      await expect(diaBlock.locator('.dia-empty')).toBeVisible();
      await diaBlock.locator('[data-starter="flowchart"]').click();

      const svg = diaBlock.locator('svg.dia-svg');
      await expect(svg).toBeVisible({ timeout: 10_000 });
      await expect(diaBlock.locator('.dia-node')).toHaveCount(5);
      await expect(diaBlock.locator('.dia-edge')).toHaveCount(4);

      // 2. Add a DB node from the palette by dragging it onto the canvas.
      const dbChip = diaBlock.locator('.dia-pal-chip[data-add-shape="db"]');
      const stageBox = await diaBlock.locator('.dia-stage').boundingBox();
      const chipBox = await dbChip.boundingBox();
      expect(stageBox && chipBox).toBeTruthy();
      await page.mouse.move(chipBox.x + chipBox.width / 2, chipBox.y + chipBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(stageBox.x + stageBox.width * 0.82, stageBox.y + stageBox.height * 0.55, { steps: 6 });
      await page.mouse.up();
      await expect(diaBlock.locator('.dia-node')).toHaveCount(6);

      // 3. Drag an existing node to a new position, and connect a port to another node.
      const nodeB = diaBlock.locator('.dia-node[data-node-id="B"]');
      const bBefore = await nodeB.boundingBox();
      await page.mouse.move(bBefore.x + bBefore.width / 2, bBefore.y + bBefore.height / 2);
      await page.mouse.down();
      await page.mouse.move(bBefore.x + bBefore.width / 2 + 48, bBefore.y + bBefore.height / 2 + 12, { steps: 5 });
      await page.mouse.up();
      const bAfter = await nodeB.boundingBox();
      expect(Math.abs(bAfter.x - bBefore.x)).toBeGreaterThan(15);

      // Pan the canvas background -> must NOT trigger HTML5 dragstart on the block and must release cleanly on single mouseup.
      await page.evaluate(() => {
        window.__diaDragStarts = 0;
        document.addEventListener('dragstart', () => { window.__diaDragStarts++; }, true);
      });
      const freshStage = await diaBlock.locator('.dia-stage').boundingBox();
      const worldBefore = await diaBlock.locator('g.dia-world').getAttribute('transform');
      await page.mouse.move(freshStage.x + 18, freshStage.y + 18);
      await page.mouse.down();
      await page.mouse.move(freshStage.x + 78, freshStage.y + 52, { steps: 5 });
      await page.mouse.up();
      const panCheck = await diaBlock.evaluate((b) => ({
        dragStarts: window.__diaDragStarts,
        stillPanning: b.querySelector('.dia-stage').classList.contains('is-panning'),
        draggableRestored: b.draggable,
        worldAfter: b.querySelector('g.dia-world').getAttribute('transform'),
      }));
      expect(panCheck.dragStarts).toBe(0);
      expect(panCheck.stillPanning).toBe(false);
      expect(panCheck.draggableRestored).toBe(true);
      expect(panCheck.worldAfter).not.toBe(worldBefore);

      // Hover node D to show anchor port, drag port -> new node N1 to create a 5th edge.
      const nodeD = diaBlock.locator('.dia-node[data-node-id="D"]');
      const nodeNew = diaBlock.locator('.dia-node[data-node-id="N1"]');
      await nodeD.hover();
      const portE = nodeD.locator('circle.dia-port[data-port="e"]');
      const portBox = await portE.boundingBox();
      const newBox = await nodeNew.boundingBox();
      await page.mouse.move(portBox.x + portBox.width / 2, portBox.y + portBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(newBox.x + newBox.width / 2, newBox.y + newBox.height / 2, { steps: 6 });
      await page.mouse.up();
      await expect(diaBlock.locator('.dia-edge')).toHaveCount(5);

      // 4. Double-click new node to edit its label inline.
      await nodeNew.dblclick();
      const inlineEdit = diaBlock.locator('.dia-inline-edit');
      await expect(inlineEdit).toBeVisible();
      await inlineEdit.fill('UniqueDiagramNode77');
      await inlineEdit.press('Enter');
      await expect(nodeNew).toContainText('UniqueDiagramNode77');

      // 5. Switch to Split mode and verify bidirectional Mermaid source & syntax error banner.
      await diaBlock.locator('[data-dia-mode="split"]').click();
      const codeInput = diaBlock.locator('.dia-code-input');
      await expect(codeInput).toBeVisible();
      await expect(codeInput).toHaveValue(/UniqueDiagramNode77/);
      await expect(codeInput).toHaveValue(/D --> N1/);

      // Enter invalid Mermaid -> error banner shows line number without crashing, then restore valid source.
      const validSrc = await codeInput.inputValue();
      await codeInput.fill('flowchart TD\n  A --> ');
      await expect(diaBlock.locator('.dia-error')).toBeVisible({ timeout: 5000 });
      await expect(diaBlock.locator('.dia-error')).toContainText('Line 2');
      await codeInput.fill(validSrc);
      await expect(diaBlock.locator('.dia-error')).toBeHidden({ timeout: 5000 });

      // Switch back to Visual and resize height via handle + keyboard.
      await diaBlock.locator('[data-dia-mode="visual"]').click();
      const handle = diaBlock.locator('[data-dia-resize]');
      const hBox = await handle.boundingBox();
      await page.mouse.move(hBox.x + hBox.width / 2, hBox.y + hBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(hBox.x + hBox.width / 2, hBox.y + hBox.height / 2 - 80, { steps: 5 });
      await page.mouse.up();
      const draggedH = await diaBlock.locator('.dia-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      await handle.focus();
      await page.keyboard.press('ArrowDown');
      const kbHeight = await diaBlock.locator('.dia-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(kbHeight).toBe(draggedH + 24);

      // Add caption and wait for debounced PNG preview upload + synced state.
      const capInput = diaBlock.locator('.dia-caption-input');
      await capInput.click();
      await capInput.fill('UniqueDiaCaption88');
      await capInput.blur();
      // Wait for automatic PNG preview upload (~1.1s debounce) to persist _preview_file_id.
      await page.waitForTimeout(1600);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 6. Reload and confirm height, node label, and caption persisted.
      await page.reload({ waitUntil: 'networkidle' });
      const reloadedBlock = page.locator('#page-blocks .block[data-block-type="diagram"]').first();
      await expect(reloadedBlock.locator('svg.dia-svg')).toBeVisible({ timeout: 10_000 });
      await expect(reloadedBlock.locator('.dia-node[data-node-id="N1"]')).toContainText('UniqueDiagramNode77');
      const reloadedH = await reloadedBlock.locator('.dia-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(reloadedH).toBe(kbHeight);
      await expect(reloadedBlock.locator('.dia-caption-input')).toHaveValue('UniqueDiaCaption88');

      // 7. FTS5 search finds the page by BOTH diagram node label and caption.
      for (const token of ['UniqueDiagramNode77', 'UniqueDiaCaption88']) {
        const hits = await page.evaluate(async (q) => {
          const b = JSON.parse(document.querySelector('#page-bootstrap')?.textContent || '{}');
          const r = await fetch(`/api/v1/search?q=${encodeURIComponent(q)}&workspace_id=${encodeURIComponent(b.workspace_id || '')}`);
          return (await r.json())?.results || [];
        }, token);
        expect(hits.some((h) => h.page_id === pageId), `Expected FTS5 hit for ${token}`).toBe(true);
      }

      // 8. Publish page -> zero-JS /pub/{slug} renders signed PNG preview <img> automatically.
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

      // 9. Paste a ```mermaid fenced code block -> creates a second Diagram block automatically.
      const tailPara = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last();
      await tailPara.click();
      await page.evaluate(() => {
        const dt = new DataTransfer();
        dt.setData('text/plain', '```mermaid\nsequenceDiagram\n  participant A as Client\n  participant B as Server\n  A->>B: Hello\n  B-->>A: World\n```');
        document.activeElement.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
      });
      const seqBlock = page.locator('#page-blocks .block[data-block-type="diagram"]').nth(1);
      await expect(seqBlock.locator('svg.dia-svg')).toBeVisible({ timeout: 10_000 });
      await expect(seqBlock.locator('.dia-actor')).toHaveCount(4); // 2 top + 2 bottom boxes
      await expect(seqBlock.locator('.dia-edge')).toHaveCount(2);

      // 10. Switch second diagram to State diagram via selector -> verify start/end dots render.
      await seqBlock.locator('.dia-type-select').selectOption('state');
      await expect(seqBlock.locator('.dia-state-dot')).toHaveCount(2);

      // 11. 360px narrow mobile viewport: zero horizontal page overflow.
      await page.setViewportSize({ width: 360, height: 740 });
      await page.waitForTimeout(150);
      const overflow = await page.evaluate(() => ({
        docScroll: document.documentElement.scrollWidth,
        docClient: document.documentElement.clientWidth,
        diaRight: Math.round(document.querySelector('.dia-block').getBoundingClientRect().right),
      }));
      expect(overflow.docScroll).toBeLessThanOrEqual(overflow.docClient + 1);
      expect(overflow.diaRight).toBeLessThanOrEqual(361);

      await monitor.assertClean('diagram-block-plugin');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
