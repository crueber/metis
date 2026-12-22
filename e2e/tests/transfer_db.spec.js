import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Cross-Workspace & Embedded Database Transfer', () => {
  let server;
  let storageState;
  let srcSlug;
  let dstWS;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    srcSlug = await loginViaOIDC(page, server, {
      email: 'db-xfer-owner@example.com',
      name: 'DB Transfer Owner',
      groups: ['metis_admin'],
    });

    await page.goto(`${server.baseURL}/w/${srcSlug}/home`, { waitUntil: 'networkidle' });
    const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
    const created = await page.evaluate(async (tok) => {
      const res = await fetch('/api/v1/workspaces', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': tok },
        body: JSON.stringify({ name: 'Shared Engineering', kind: 'shared' }),
      });
      return { status: res.status, data: await res.json() };
    }, csrf);
    expect(created.status).toBe(201);
    dstWS = created.data.workspace;
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('Moving a page with an embedded /database brings the collection and rows along', async ({ browser }) => {
    const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await page.goto(`${server.baseURL}/w/${srcSlug}/home`, { waitUntil: 'networkidle' });
      const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
      const wsRes = await page.evaluate(async () => (await fetch('/api/v1/workspaces')).json());
      const srcWS = (wsRes.workspaces || []).find((w) => w.slug === srcSlug);
      expect(srcWS?.id).toBeTruthy();

      const pgRes = await page.evaluate(async ({ tok, wsId }) => {
        const res = await fetch('/api/v1/pages', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': tok },
          body: JSON.stringify({ workspace_id: wsId, title: 'DB Move Spec' }),
        });
        return res.json();
      }, { tok: csrf, wsId: srcWS.id });
      const pageID = pgRes?.page?.id;
      expect(pageID).toBeTruthy();

      await page.goto(`${server.baseURL}/w/${srcSlug}/p/${pageID}`, { waitUntil: 'networkidle' });

      // Insert an embedded database via /database (host page created at workspace root, outside doc subtree)
      await page.click('#slash-trigger');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/fragment')),
        page.click('#slash-opt-database'),
      ]);
      const db = page.locator('[data-island="dbview"]').last();
      await expect(db).toBeVisible();

      // Add a row and give it a recognizable title
      const [rowResp] = await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'POST'),
        db.locator('[data-db-add-row]').first().click(),
      ]);
      expect(rowResp.status()).toBe(201);
      const rowTitle = db.locator('tbody tr').last().locator('.db-cell-editable').first();
      await expect(rowTitle).toBeVisible();
      await rowTitle.click();
      await rowTitle.fill('Carried Over Task');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/') && (r.request().method() === 'PATCH' || r.request().method() === 'POST')),
        rowTitle.blur(),
      ]);

      // Open Move / Copy modal and move to Shared Engineering workspace (flushes pending editor ops before moving)
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="move"]');
      await expect(page.locator('#move-page-modal')).toBeVisible();
      await page.selectOption('#move-page-dest', `ws:${dstWS.id}`);

      await Promise.all([
        page.waitForURL(new RegExp(`/w/${dstWS.slug}/p/`)),
        page.click('#move-page-submit'),
      ]);
      await page.waitForLoadState('networkidle');

      // Destination page renders a live embedded database island with the carried-over row (never "Embedded collection (" placeholder)
      const movedDB = page.locator('[data-island="dbview"]').first();
      await expect(movedDB).toBeVisible();
      await expect(page.locator('body')).not.toContainText('Embedded collection (');
      await expect(movedDB.locator('tbody tr').first().locator('.db-cell-editable').first()).toHaveText('Carried Over Task');

      await expectNoA11yViolations(page, 'moved-embedded-db');
      await monitor.assertClean('transfer-embedded-db');
    } finally {
      await context.close();
    }
  });
});
