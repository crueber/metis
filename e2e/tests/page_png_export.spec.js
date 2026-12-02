import { test, expect } from '@playwright/test';
import fs from 'node:fs/promises';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';

async function signup(page, server, email = 'page-png@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'PNG Exporter');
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

test.describe('Whole-Page PNG Export', () => {
  test('exports a multi-block page (text, diagram, whiteboard) to a valid HiDPI PNG via Page Actions menu', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext({ acceptDownloads: true });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const beforeUrl = page.url();
      await Promise.all([
        page.waitForURL((u) => u.pathname.includes(`/w/${wsSlug}/p/`) && u.href !== beforeUrl),
        page.click('#btn-new-page'),
      ]);
      const pageId = page.url().match(/\/p\/([^/?#]+)/)[1];

      // Set page title
      const h1 = page.locator('#page-title-h1[contenteditable]');
      await h1.click();
      await page.keyboard.press(SELECT_ALL);
      await h1.fill('Page PNG Export Spec');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${pageId}`) && r.request().method() === 'PATCH'),
        h1.blur(),
      ]);

      // Add a paragraph
      await page.click('#page-empty-hint');
      const firstPara = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').first();
      await expect(firstPara).toBeVisible();
      await firstPara.click();
      await page.keyboard.type('Summary text with architecture overview.');

      // Add a Diagram block (Flowchart)
      await page.click('#slash-trigger');
      await page.locator('#slash-opt-plugin-diagram').click();
      const diaBlock = page.locator('#page-blocks .block[data-block-type="diagram"]').first();
      await diaBlock.locator('[data-starter="flowchart"]').click();
      await expect(diaBlock.locator('svg.dia-svg')).toBeVisible({ timeout: 10_000 });

      // Add a Whiteboard block and draw a rectangle on it
      await page.click('#slash-trigger');
      await page.locator('#slash-opt-plugin-whiteboard').click();
      const wbBlock = page.locator('#page-blocks .block[data-block-type="whiteboard"]').first();
      const canvas = wbBlock.locator('canvas.wb-canvas');
      await expect(canvas).toBeVisible({ timeout: 10_000 });
      await wbBlock.locator('[data-wb-tool="rect"]').click();
      const wbBox = await canvas.boundingBox();
      await page.mouse.move(wbBox.x + 40, wbBox.y + 40);
      await page.mouse.down();
      await page.mouse.move(wbBox.x + 220, wbBox.y + 140, { steps: 5 });
      await page.mouse.up();

      // Trigger "Export as PNG" from the Page Actions menu
      await page.click('#page-menu-btn');
      const exportBtn = page.locator('#page-menu [data-paction="export-png"]');
      await expect(exportBtn).toBeVisible();

      const [download] = await Promise.all([
        page.waitForEvent('download', { timeout: 15_000 }),
        exportBtn.click(),
      ]);

      expect(download.suggestedFilename()).toBe('Page-PNG-Export-Spec.png');
      const dlPath = await download.path();
      expect(dlPath).toBeTruthy();
      const bytes = await fs.readFile(dlPath);

      // Verify PNG magic signature (89 50 4E 47 0D 0A 1A 0A) and IHDR dimensions (2x HiDPI width = 1720)
      expect(bytes.length).toBeGreaterThan(8000);
      expect(bytes.subarray(0, 8)).toEqual(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]));
      const pngWidth = bytes.readUInt32BE(16);
      const pngHeight = bytes.readUInt32BE(20);
      expect(pngWidth).toBe(1720);
      expect(pngHeight).toBeGreaterThan(800);

      await monitor.assertClean('page-png-export');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
