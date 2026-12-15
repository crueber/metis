import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Block Editor Lease Resilience & Soft Navigation', () => {
  let server;
  let storageState;
  let wsSlug;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'lease-owner@example.com',
      name: 'Lease Owner',
      groups: ['metis_admin'],
    });
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('multi-block edits, rapid A->B->A switching, Backspace merge, soft-nav, and reload keep same-tab leases healthy', async ({ browser }) => {
    test.setTimeout(90_000);
    const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        page.click('#btn-new-page'),
      ]);
      const pageId = page.url().match(/\/p\/([^/?#]+)/)[1];

      // Create three pre-existing paragraph blocks, flush, and reload so all blocks exist server-side.
      await page.click('#slash-trigger');
      await page.click('#slash-opt-paragraph');
      const firstEd = page.locator('#page-blocks .block .block-editable').first();
      await firstEd.click();
      await page.keyboard.type('First block');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Second block');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Third block');
      await expect(page.locator('#page-blocks .block[data-block-id]')).toHaveCount(3);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      await page.reload({ waitUntil: 'networkidle' });
      const blocks = page.locator('#page-blocks .block[data-block-id]');
      await expect(blocks).toHaveCount(3);

      const ed0 = blocks.nth(0).locator('.block-editable');
      const ed1 = blocks.nth(1).locator('.block-editable');
      const ed2 = blocks.nth(2).locator('.block-editable');

      // Rapidly switch A -> B -> A and edit all three pre-existing blocks without deadlocking.
      await ed0.click();
      await page.keyboard.press('End');
      await page.keyboard.type(' A1');
      await ed1.click();
      await page.keyboard.press('End');
      await page.keyboard.type(' B1');
      await ed0.click();
      await page.keyboard.press('End');
      await page.keyboard.type(' A2');
      await ed2.click();
      await page.keyboard.press('End');
      await page.keyboard.type(' C1');

      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);

      // Merge block 2 ("Second block B1") into block 1 via Backspace at offset 0.
      await ed1.click();
      await page.keyboard.press('Home');
      await page.keyboard.press('Backspace');
      await expect(blocks).toHaveCount(2);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);

      // Edit immediately, then soft-navigate away to Home and soft-navigate back and edit immediately.
      await blocks.nth(0).locator('.block-editable').click();
      await page.keyboard.press('End');
      await page.keyboard.type(' PreNav');
      await page.click(`#sidebar a.nav-item[href="/w/${wsSlug}/home"]`);
      await page.waitForURL(new RegExp(`/w/${wsSlug}/home`));

      await page.click(`#tree-pages a.nav-item[data-page-id="${pageId}"]`);
      await page.waitForURL(new RegExp(`/w/${wsSlug}/p/${pageId}`));
      await expect(blocks).toHaveCount(2);

      await blocks.nth(0).locator('.block-editable').click();
      await page.keyboard.press('End');
      await page.keyboard.type(' PostSoftNav');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);

      // Full reload and edit immediately using the persisted tab connId.
      await page.reload({ waitUntil: 'networkidle' });
      await expect(blocks).toHaveCount(2);
      await blocks.nth(1).locator('.block-editable').click();
      await page.keyboard.press('End');
      await page.keyboard.type(' PostReload');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);

      // Final reload to verify all edits and merge persisted cleanly.
      await page.reload({ waitUntil: 'networkidle' });
      await expect(blocks).toHaveCount(2);
      await expect(blocks.nth(0)).toContainText('First block');
      await expect(blocks.nth(0)).toContainText('Second block');
      await expect(blocks.nth(0)).toContainText('PreNav');
      await expect(blocks.nth(0)).toContainText('PostSoftNav');
      await expect(blocks.nth(1)).toContainText('Third block C1 PostReload');
      await expect(page.locator('#editor-status-banner')).not.toContainText('Block locked by another editor');

      await monitor.assertClean('lease_resilience');
    } finally {
      await context.close();
    }
  });
});
