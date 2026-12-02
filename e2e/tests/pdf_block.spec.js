import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';

function makeSamplePDF(label = 'Hello Metis PDF') {
  const body = `BT /F1 18 Tf 72 720 Td (${label}) Tj ET`;
  const pdf = [
    '%PDF-1.4',
    '1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj',
    '2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj',
    '3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >> endobj',
    `4 0 obj << /Length ${body.length} >> stream`,
    body,
    'endstream endobj',
    '5 0 obj << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> endobj',
    'xref',
    '0 6',
    '0000000000 65535 f ',
    '0000000009 00000 n ',
    '0000000058 00000 n ',
    '0000000115 00000 n ',
    '0000000241 00000 n ',
    '0000000335 00000 n ',
    'trailer << /Size 6 /Root 1 0 R >>',
    'startxref',
    '405',
    '%%EOF',
  ].join('\n');
  return Buffer.from(pdf, 'utf8');
}

async function signup(page, server, email = 'pdf-tester@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'PDF Tester');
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

test.describe('Built-in PDF Block Plugin (ADR-030)', () => {
  test('slash insert, inline fit-width PDF render, drag + keyboard height resize, caption, replace, file drop, /pub fallback, and 360px layout', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext();
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const pageId = await createPage(page, wsSlug, 'PDF Block Spec');

      // 1. Insert PDF block via slash menu under Media group.
      await page.click('#slash-trigger');
      const pdfOpt = page.locator('#slash-opt-plugin-pdf');
      await expect(pdfOpt).toBeVisible();
      await pdfOpt.click();

      const pdfBlock = page.locator('#page-blocks .block[data-block-type="pdf"]').first();
      await expect(pdfBlock).toBeVisible({ timeout: 10_000 });
      await expect(pdfBlock.locator('.pdf-empty')).toBeVisible();

      // 2. Upload a real PDF via the block's file picker -> inline iframe renders at full width & default 520px height.
      await pdfBlock.locator('.pdf-file-input').setInputFiles({
        name: 'architecture-brief.pdf',
        mimeType: 'application/pdf',
        buffer: makeSamplePDF('Architecture Brief'),
      });
      const iframe = pdfBlock.locator('iframe.pdf-frame');
      await expect(iframe).toBeVisible({ timeout: 10_000 });
      await expect(iframe).toHaveAttribute('src', /^\/f\/[^?]+\?inline=1#view=FitH$/);
      await expect(pdfBlock.locator('.pdf-name')).toHaveText('architecture-brief.pdf');
      // Verify the inline PDF endpoint responds 200 with Content-Disposition: inline and PDF bytes.
      const inlinePath = (await iframe.getAttribute('src')).split('#')[0];
      const inlineResp = await page.request.get(`${server.baseURL}${inlinePath}`);
      expect(inlineResp.status()).toBe(200);
      expect(inlineResp.headers()['content-type']).toContain('application/pdf');
      expect(inlineResp.headers()['content-disposition']).toContain('inline');

      const fitCheck = await pdfBlock.evaluate((b) => {
        const blockRect = b.querySelector('.pdf-block').getBoundingClientRect();
        const frameRect = b.querySelector('iframe.pdf-frame').getBoundingClientRect();
        const vpRect = b.querySelector('.pdf-viewport').getBoundingClientRect();
        return {
          widthDiff: Math.abs(blockRect.width - frameRect.width),
          vpHeight: Math.round(vpRect.height),
        };
      });
      expect(fitCheck.widthDiff).toBeLessThanOrEqual(4);
      expect(fitCheck.vpHeight).toBe(520);

      // 3. Resize height via pointer drag on the bottom handle.
      const handle = pdfBlock.locator('[data-pdf-resize]');
      await expect(handle).toBeVisible();
      const box = await handle.boundingBox();
      expect(box).toBeTruthy();
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await page.mouse.down();
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2 - 140, { steps: 6 });
      await page.mouse.up();

      const draggedH = await pdfBlock.locator('.pdf-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(draggedH).toBeGreaterThanOrEqual(360);
      expect(draggedH).toBeLessThanOrEqual(400);

      // 4. Keyboard resize on the handle (+24px via ArrowDown) and caption edit.
      await handle.focus();
      await page.keyboard.press('ArrowDown');
      const kbHeight = await pdfBlock.locator('.pdf-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(kbHeight).toBe(draggedH + 24);
      await expect(handle).toHaveAttribute('aria-valuenow', String(kbHeight));

      const capInput = pdfBlock.locator('.pdf-caption-input');
      await capInput.click();
      await capInput.fill('UniquePdfCaptionToken42');
      await capInput.blur();

      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 5. Reload and verify inline PDF, custom resized height, and caption all persisted cleanly.
      await page.reload({ waitUntil: 'networkidle' });
      const reloadedPdf = page.locator('#page-blocks .block[data-block-type="pdf"]').first();
      await expect(reloadedPdf.locator('iframe.pdf-frame')).toHaveAttribute('src', /^\/f\/[^?]+\?inline=1#view=FitH$/, { timeout: 10_000 });
      const reloadedH = await reloadedPdf.locator('.pdf-viewport').evaluate((n) => Math.round(n.getBoundingClientRect().height));
      expect(reloadedH).toBe(kbHeight);
      await expect(reloadedPdf.locator('.pdf-caption-input')).toHaveValue('UniquePdfCaptionToken42');

      // 6. Replace the PDF with a second file -> filename & blob src update cleanly.
      const prevSrc = await reloadedPdf.locator('iframe.pdf-frame').getAttribute('src');
      await reloadedPdf.locator('.pdf-file-input').setInputFiles({
        name: 'updated-spec.pdf',
        mimeType: 'application/pdf',
        buffer: makeSamplePDF('Updated Spec v2'),
      });
      await expect(reloadedPdf.locator('.pdf-name')).toHaveText('updated-spec.pdf', { timeout: 10_000 });
      await expect.poll(() => reloadedPdf.locator('iframe.pdf-frame').getAttribute('src')).not.toBe(prevSrc);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 7. Paste a .pdf file directly onto the trailing paragraph -> manifest.paste claims it and creates a second pdf block below.
      await page.evaluate((pdfB64) => {
        const bytes = Uint8Array.from(atob(pdfB64), (c) => c.charCodeAt(0));
        const file = new File([bytes], 'pasted-deck.pdf', { type: 'application/pdf' });
        const dt = new DataTransfer();
        dt.items.add(file);
        const paras = document.querySelectorAll('#page-blocks .block[data-block-type="paragraph"] .block-editable');
        const target = paras[paras.length - 1] || document.querySelector('#page-blocks');
        target.focus?.();
        const ev = new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt });
        target.dispatchEvent(ev);
      }, makeSamplePDF('Pasted Deck').toString('base64'));
      await expect(page.locator('#page-blocks .block[data-block-type="pdf"]')).toHaveCount(2, { timeout: 10_000 });
      await expect(page.locator('#page-blocks .block[data-block-type="pdf"]').nth(1).locator('.pdf-name')).toHaveText('pasted-deck.pdf');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 8. FTS5 search finds the PDF block via _search_text (filename + caption).
      const searchHits = await page.evaluate(async () => {
        const b = JSON.parse(document.querySelector('#page-bootstrap')?.textContent || '{}');
        const r = await fetch(`/api/v1/search?q=UniquePdfCaptionToken42&workspace_id=${encodeURIComponent(b.workspace_id || '')}`);
        return (await r.json())?.results || [];
      });
      expect(searchHits.some((h) => h.page_id === pageId)).toBe(true);

      // 9. Zero-JS /pub/{slug} renders signed downloadable PDF links cleanly.
      const pubSlug = await page.evaluate(async (pid) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const r = await fetch(`/api/v1/pages/${pid}/share`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ published: true, allow_index: false }),
        });
        return (await r.json()).publish?.slug || '';
      }, pageId);
      const anonCtx = await browser.newContext({ javaScriptEnabled: false });
      const anonPage = await anonCtx.newPage();
      await anonPage.goto(`${server.baseURL}/pub/${pubSlug}`, { waitUntil: 'domcontentloaded' });
      const pubLinks = anonPage.locator('.doc-plugin[data-plugin-type="pdf"] a.doc-plugin-file');
      await expect(pubLinks).toHaveCount(2);
      const firstHref = await pubLinks.first().getAttribute('href');
      expect(firstHref).toMatch(/^\/f\/[^?]+\?st=/);
      const dlResp = await anonCtx.request.get(`${server.baseURL}${firstHref}`);
      expect(dlResp.status()).toBe(200);
      expect(dlResp.headers()['content-type']).toContain('application/pdf');
      expect(dlResp.headers()['content-disposition']).toContain('attachment');
      await anonCtx.close();

      // 10. 360px smallest supported viewport has zero horizontal overflow.
      await page.setViewportSize({ width: 360, height: 740 });
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(overflow).toBeLessThanOrEqual(1);

      await monitor.assertClean('pdf-block-plugin');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
