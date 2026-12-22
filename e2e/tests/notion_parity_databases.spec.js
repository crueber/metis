import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Notion Parity 3/5: Database Parity (Properties, Relations, Rollups, Formulas, Views, Templates & CSV)', () => {
  let server;
  let storageState;
  let wsSlug;
  let wsId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'db-parity-e2e@example.com',
      name: 'Database Parity E2E',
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

  async function openContext(browser) {
    const context = await browser.newContext({
      storageState,
      viewport: { width: 1280, height: 800 },
    });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
    return { context, page, monitor };
  }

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

  test('Rich property types, 2-way relation, rollup, formula live preview, compound OR filter, multi-sort & footer aggregations', async ({ browser }) => {
    const { context, page, monitor } = await openContext(browser);
    try {
      const projRes = await api(page, 'POST', '/api/v1/collections', {
        workspace_id: wsId,
        name: 'Projects Hub',
        title: 'Projects Hub',
        row_id_prefix: 'PRJ',
      });
      expect(projRes.ok, `proj create failed: ${projRes.status}`).toBeTruthy();
      const projCollId = projRes.data.collection.id;

      const projRowA = await api(page, 'POST', `/api/v1/collections/${projCollId}/rows`, { title: 'Apollo Platform' });
      const projRowB = await api(page, 'POST', `/api/v1/collections/${projCollId}/rows`, { title: 'Borealis App' });
      expect(projRowA.ok && projRowB.ok).toBeTruthy();

      const tasksRes = await api(page, 'POST', '/api/v1/collections', {
        workspace_id: wsId,
        name: 'Engineering Tasks',
        title: 'Engineering Tasks',
        row_id_prefix: 'TSK',
      });
      expect(tasksRes.ok).toBeTruthy();
      const tasksCollId = tasksRes.data.collection.id;
      const tasksPageId = tasksRes.data.page.id;

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${tasksPageId}`, { waitUntil: 'networkidle' });
      const dbSec = page.locator('.db-section[data-island="dbview"]');
      await expect(dbSec).toBeVisible();

      // Seed first row so table header renders as we add properties
      await dbSec.locator('[data-db-add-row]').first().click();
      await expect(dbSec.locator('tbody tr')).toHaveCount(1);

      // Helper to add a property via schema bar
      const addProp = async (name, type, setupExtra) => {
        await dbSec.locator('[data-db-toggle-prop]').first().click();
        const bar = dbSec.locator('form.db-schema-bar');
        await expect(bar).toBeVisible();
        await bar.locator('input[name="name"]').fill(name);
        await bar.locator('select[name="type"]').selectOption(type);
        if (setupExtra) await setupExtra(bar);
        await bar.locator('button[name="submitBtn"]').click();
        await expect(bar).toBeHidden();
        await expect(dbSec.locator('thead')).toContainText(name);
      };

      await addProp('Tags', 'multi_select', async (bar) => {
        await bar.locator('input[name="options"]').fill('backend, urgent, ui');
      });
      await addProp('DocsURL', 'url');
      await addProp('OwnerEmail', 'email');
      await addProp('Budget', 'number', async (bar) => {
        await bar.locator('select[name="number_format"]').selectOption('currency');
        await bar.locator('input[name="currency"]').fill('USD');
      });
      await addProp('DonePct', 'number', async (bar) => {
        await bar.locator('select[name="number_format"]').selectOption('bar');
        await bar.locator('input[name="bar_max"]').fill('100');
      });
      await addProp('Project', 'relation', async (bar) => {
        const sel = bar.locator('select[name="target_collection_id"]');
        await expect(sel.locator(`option[value="${projCollId}"]`)).toBeAttached();
        await sel.selectOption(projCollId);
        await bar.locator('input[name="two_way"]').check();
      });
      await addProp('Tier', 'formula', async (bar) => {
        const expr = bar.locator('input[name="expression"]');
        await expr.fill('if(prop("Budget") > 100, "High", "Normal")');
        await bar.locator('button', { hasText: 'Preview' }).click();
        await expect(bar.locator('.db-formula-preview')).toContainText('Normal');
      });

      // Add rollup on Projects Hub summarizing linked Tasks count? Let's test formula & created_time on Tasks too!
      await addProp('CreatedAt', 'created_time');

      // Add second row via UI
      await dbSec.locator('[data-db-add-row]').click();
      await expect(dbSec.locator('tbody tr')).toHaveCount(2);

      const row1 = dbSec.locator('tbody tr').nth(0);
      const row2 = dbSec.locator('tbody tr').nth(1);

      // Edit row 1 title, budget=250, donePct=80, URL, email, tags, relation
      const r1Title = row1.locator('.db-cell-editable');
      await r1Title.click();
      await page.keyboard.press(`${process.platform === 'darwin' ? 'Meta' : 'Control'}+a`);
      await page.keyboard.type('Zero-Downtime Migration');
      await r1Title.press('Tab');

      await row1.locator('input[aria-label*="DocsURL"]').fill('https://metis.example/migration');
      await row1.locator('input[aria-label*="DocsURL"]').blur();
      await row1.locator('input[aria-label*="OwnerEmail"]').fill('ops@metis.example');
      await row1.locator('input[aria-label*="OwnerEmail"]').blur();

      const r1Budget = row1.locator('input[aria-label*="Budget"]');
      await r1Budget.fill('250');
      await r1Budget.blur();
      const r1Pct = row1.locator('input[aria-label*="DonePct"]');
      await r1Pct.fill('80');
      await r1Pct.blur();

      // Multi-select popover on row 1
      await row1.locator('button[aria-label*="Tags"]').click();
      const tagPop = page.locator('.db-popover');
      await expect(tagPop).toBeVisible();
      await tagPop.locator('label', { hasText: 'backend' }).click();
      await tagPop.locator('label', { hasText: 'urgent' }).click();
      await tagPop.locator('button', { hasText: 'Save' }).click();
      await expect(row1.locator('.db-tag')).toHaveCount(2);

      // Relation picker on row 1 -> link Apollo Platform
      await row1.locator('[data-db-rich-cell][data-prop-type="relation"]').click();
      const relPop = page.locator('.db-popover');
      await expect(relPop).toContainText('Apollo Platform');
      await relPop.locator('label', { hasText: 'Apollo Platform' }).click();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'GET'),
        relPop.locator('button', { hasText: 'Save' }).click(),
      ]);
      await expect(row1.locator('.db-rel-chip')).toContainText('Apollo Platform');

      // Row 2 title & Budget=50
      const r2Title = row2.locator('.db-cell-editable');
      await r2Title.click();
      await page.keyboard.press(`${process.platform === 'darwin' ? 'Meta' : 'Control'}+a`);
      await page.keyboard.type('Quick Copy Fix');
      await r2Title.press('Tab');
      const r2Budget = row2.locator('input[aria-label*="Budget"]');
      await r2Budget.fill('50');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/rows/') && r.url().includes('/values') && r.request().method() === 'PATCH'),
        r2Budget.blur(),
      ]);

      // Reload & verify formula, progress bar, created_time, multi_select & relation persist
      await page.reload({ waitUntil: 'networkidle' });
      await expect(dbSec.locator('tbody tr').nth(0)).toContainText('High');
      await expect(dbSec.locator('tbody tr').nth(1)).toContainText('Normal');
      await expect(dbSec.locator('tbody tr').nth(0).locator('progress.db-progress')).toHaveAttribute('value', '80');
      await expect(dbSec.locator('tbody tr').nth(0).locator('.db-tag')).toHaveCount(2);
      await expect(dbSec.locator('tbody tr').nth(0).locator('.db-rel-chip')).toContainText('Apollo Platform');

      // Table footer aggregations: Budget -> sum (300)
      await dbSec.locator('tfoot button[data-db-agg][aria-label*="Budget"]').click();
      const aggPop = page.locator('.db-popover');
      await expect(aggPop).toBeVisible();
      await aggPop.locator('button', { hasText: /^Sum$/ }).click();
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Budget"]')).toContainText('300');

      // Live recalculation on inline row edit (no reload): Budget footer Sum & formula Tier update, focus preserved
      const liveR1Budget = dbSec.locator('tbody tr').nth(0).locator('input[aria-label*="Budget"]');
      const liveR2Budget = dbSec.locator('tbody tr').nth(1).locator('input[aria-label*="Budget"]');
      await liveR2Budget.fill('150');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/rows/') && r.url().includes('/values') && r.request().method() === 'PATCH'),
        liveR1Budget.focus(),
      ]);
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Budget"]')).toContainText('400');
      await expect(dbSec.locator('tbody tr').nth(1)).toContainText('High');
      await expect(liveR1Budget).toBeFocused();

      // Revert row 2 Budget -> 50 and verify live recalculation back to 300 / Normal
      await liveR2Budget.fill('50');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/rows/') && r.url().includes('/values') && r.request().method() === 'PATCH'),
        liveR2Budget.blur(),
      ]);
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Budget"]')).toContainText('300');
      await expect(dbSec.locator('tbody tr').nth(1)).toContainText('Normal');

      // Live recalculation on row add & row delete (Title Count all: 2 -> 3 -> 2)
      await dbSec.locator('tfoot button[data-db-agg][aria-label*="Title"]').click();
      await expect(page.locator('.db-popover')).toBeVisible();
      await page.locator('.db-popover button', { hasText: /^Count all$/ }).click();
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Title"]')).toContainText('2');
      await dbSec.locator('[data-db-add-row]').click();
      await expect(dbSec.locator('tbody tr')).toHaveCount(3);
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Title"]')).toContainText('3');
      await dbSec.locator('tbody tr').nth(2).locator('[data-db-del-row]').click();
      await expect(dbSec.locator('tbody tr')).toHaveCount(2);
      await expect(dbSec.locator('tfoot button[data-db-agg][aria-label*="Title"]')).toContainText('2');

      // Compound OR filter: Budget > 200 OR Title contains Quick
      await dbSec.locator('[data-db-filter-rules]').click();
      const fPanel = dbSec.locator('.db-filter-panel');
      await expect(fPanel).toBeVisible();
      await fPanel.locator('select[aria-label="Filter combinator"]').selectOption('or');
      const rule1 = fPanel.locator('.db-filter-row').first();
      await rule1.locator('select[aria-label="Filter property"]').selectOption({ label: 'Budget' });
      await rule1.locator('select[aria-label="Filter operator"]').selectOption('gt');
      await rule1.locator('input[aria-label="Filter value"]').fill('200');
      await fPanel.locator('button', { hasText: '+ Add rule' }).first().click();
      const rule2 = fPanel.locator('.db-filter-row').filter({ has: page.locator('select[aria-label="Filter property"]') }).nth(1);
      await rule2.locator('select[aria-label="Filter property"]').selectOption({ label: 'Title' });
      await rule2.locator('select[aria-label="Filter operator"]').selectOption('contains');
      await rule2.locator('input[aria-label="Filter value"]').fill('Quick');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'GET'),
        fPanel.locator('button', { hasText: 'Apply' }).click(),
      ]);
      await expect(dbSec.locator('tbody tr')).toHaveCount(2);
      await expect(dbSec.locator('[data-db-filter-chips]')).toBeVisible();

      // Multi-sort popover
      await dbSec.locator('[data-db-multi-sort]').click();
      const sortPop = page.locator('.db-popover');
      await expect(sortPop).toBeVisible();
      await sortPop.locator('select[aria-label="Sort property"]').first().selectOption({ label: 'Budget' });
      await sortPop.locator('select[aria-label="Sort direction"]').first().selectOption('desc');
      await sortPop.locator('button', { hasText: '+ Add sort' }).click();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'GET'),
        sortPop.locator('button', { hasText: 'Apply' }).click(),
      ]);
      await expect(dbSec.locator('tbody tr').nth(0)).toContainText('Zero-Downtime Migration');

      // Check 2-way relation & rollup on Projects Hub
      const projPageId = projRes.data.page.id;
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${projPageId}`, { waitUntil: 'networkidle' });
      await expect(page.locator('tbody tr', { hasText: 'Apollo Platform' })).toContainText('Zero-Downtime Migration');

      // Add Rollup column counting linked Tasks on Projects Hub
      const projDB = page.locator('.db-section[data-island="dbview"]');
      await projDB.locator('[data-db-toggle-prop]').first().click();
      const pBar = projDB.locator('form.db-schema-bar');
      await pBar.locator('input[name="name"]').fill('Task Count');
      await pBar.locator('select[name="type"]').selectOption('rollup');
      await expect(pBar.locator('select[name="relation_property_id"] option')).not.toHaveCount(0);
      await pBar.locator('select[name="aggregation"]').selectOption('count');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'GET'),
        pBar.locator('button[name="submitBtn"]').click(),
      ]);
      await expect(projDB.locator('tbody tr', { hasText: 'Apollo Platform' })).toContainText('1');
      await expect(projDB.locator('tbody tr', { hasText: 'Borealis App' })).toContainText('0');

      await expectNoA11yViolations(page, 'Card3-Table-Rollups-WCAG');
      await monitor.assertClean('Card3-Properties-Relations-Formulas');
    } finally {
      await context.close();
    }
  });

  test('Calendar, Gallery & Timeline views, Row Templates, CSV Export/Import & Public /pub/ WCAG', async ({ browser }) => {
    const { context, page, monitor } = await openContext(browser);
    try {
      const colRes = await api(page, 'POST', '/api/v1/collections', {
        workspace_id: wsId,
        name: 'Release Roadmap',
        title: 'Release Roadmap',
        row_id_prefix: 'REL',
      });
      expect(colRes.ok).toBeTruthy();
      const collId = colRes.data.collection.id;
      const collPageId = colRes.data.page.id;

      // Seed Schedule date property + Formula injection test row via API
      const datePropRes = await api(page, 'POST', `/api/v1/collections/${collId}/properties`, {
        name: 'Schedule',
        type: 'date',
        config: {},
      });
      expect(datePropRes.ok).toBeTruthy();
      const schedPropId = datePropRes.data.property.id;

      const todayStr = new Date().toISOString().slice(0, 10);
      const endDate = new Date(Date.now() + 3 * 86400000).toISOString().slice(0, 10);
      await api(page, 'POST', `/api/v1/collections/${collId}/rows`, {
        title: '=SUM(A1) Beta Launch',
        values: { [schedPropId]: { start: todayStr, end: endDate } },
      });

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${collPageId}`, { waitUntil: 'networkidle' });
      const dbSec = page.locator('.db-section[data-island="dbview"]');

      // 1. Create Calendar view + Week/Month + add row on today
      await dbSec.locator('[data-db-add-view]').click();
      let dlg = page.locator('dialog.modal[open]');
      await expect(dlg).toBeVisible();
      await dlg.locator('select[aria-label="View type"]').selectOption('calendar');
      await dlg.locator('button[type="submit"]').click();
      await expect(dbSec.locator('.db-calendar')).toBeVisible();
      await expect(dbSec.locator(`.db-cal-day[data-cal-date="${todayStr}"]`)).toContainText('Beta Launch');
      await dbSec.locator('.db-calendar, .db-view-bar').locator('button', { hasText: 'Week' }).click();
      await dbSec.locator(`.db-cal-day[data-cal-date="${todayStr}"] .db-cal-add`).click();
      await expect(dbSec.locator('.db-cal-item')).toHaveCount(2);

      // 2. Create Gallery view
      await dbSec.locator('[data-db-add-view]').click();
      dlg = page.locator('dialog.modal[open]');
      await dlg.locator('select[aria-label="View type"]').selectOption('gallery');
      await dlg.locator('button[type="submit"]').click();
      await expect(dbSec.locator('.db-gallery-grid .db-gallery-card')).toHaveCount(2);

      // 3. Create Timeline view & verify bars + Day zoom
      await dbSec.locator('[data-db-add-view]').click();
      dlg = page.locator('dialog.modal[open]');
      await dlg.locator('select[aria-label="View type"]').selectOption('timeline');
      await dlg.locator('button[type="submit"]').click();
      await expect(dbSec.locator('.db-timeline-bar')).toHaveCount(2);
      await dbSec.locator('.db-view-bar button', { hasText: /^Day$/ }).click();
      await expect(dbSec.locator('.db-timeline-bar').first()).toBeVisible();

      // Switch back to Table view
      await dbSec.locator('.view-tab[data-db-view-kind="table"]').first().click();
      await expect(dbSec.locator('table.db-table')).toBeVisible();

      // 4. Row Templates (+ New ▾ -> Manage templates -> Create default template -> Insert row from template)
      await dbSec.locator('[data-db-templates]').click();
      const tplPop = page.locator('.db-popover');
      await tplPop.locator('button', { hasText: 'Manage templates' }).click();
      dlg = page.locator('dialog.modal[open]');
      await expect(dlg).toBeVisible();
      await dlg.locator('input[aria-label="Template name"]').fill('Hotfix Checklist');
      await dlg.locator('input[aria-label="Default template"]').check();
      await dlg.locator('button', { hasText: 'Create' }).click();
      await expect(dlg).toContainText('Hotfix Checklist');
      await dlg.locator('button[aria-label="Close"]').click();

      await dbSec.locator('[data-db-templates]').click();
      await page.locator('.db-popover button', { hasText: 'Hotfix Checklist' }).click();
      await expect(dbSec.locator('tbody tr', { hasText: 'Hotfix Checklist' })).toBeVisible();

      // 5. CSV Export (verify formula-injection escaping '=SUM(A1) Beta Launch)
      const csvText = await page.evaluate(async (cid) => {
        const res = await fetch(`/api/v1/collections/${cid}/export.csv`);
        return { ok: res.ok, text: await res.text() };
      }, collId);
      expect(csvText.ok).toBeTruthy();
      expect(csvText.text).toContain("'=SUM(A1) Beta Launch");

      // 6. CSV Import via UI modal
      await dbSec.locator('[data-db-csv-import]').click();
      dlg = page.locator('dialog.modal[open]');
      await expect(dlg).toBeVisible();
      await dlg.locator('textarea[aria-label="CSV content"]').fill('Title,Note\nCSV Alpha,Imported row one\nCSV Beta,Imported row two');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/import-csv') && r.request().method() === 'POST'),
        dlg.locator('button', { hasText: 'Import' }).click(),
      ]);
      await expect(dbSec.locator('tbody')).toContainText('CSV Alpha');
      await expect(dbSec.locator('tbody')).toContainText('CSV Beta');

      // 7. Publish & inspect /pub/* read-only Table & Calendar views (zero JS + WCAG 2.2 AA)
      const pubRes = await api(page, 'PATCH', `/api/v1/pages/${collPageId}/share`, { published: true });
      expect(pubRes.ok).toBeTruthy();
      const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      try {
        const pubPage = await anonCtx.newPage();
        await pubPage.goto(pubRes.data.publish.url, { waitUntil: 'networkidle' });
        await expect(pubPage.locator('table.db-table')).toContainText('CSV Alpha');
        expect(await pubPage.locator('script[src*="islands/dbview.js"]').count()).toBe(0);
        await expectNoA11yViolations(pubPage, 'Public-Database-Table');
        await pubPage.locator('.view-tab[data-db-view-kind="calendar"]').click();
        await expect(pubPage.locator('.db-calendar')).toBeVisible();
        await expectNoA11yViolations(pubPage, 'Public-Database-Calendar');
      } finally {
        await anonCtx.close();
      }

      await expectNoA11yViolations(page, 'Card3-Table-Light');
      await monitor.assertClean('Card3-Views-Templates-CSV-Public');
    } finally {
      await context.close();
    }
  });
});
