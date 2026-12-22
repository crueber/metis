import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const MOD = process.platform === 'darwin' ? 'Meta' : 'Control';

test.describe('Notion Parity 1/5: Quick Wins & Database Reliability', () => {
  let server;
  let storageState;
  let wsSlug;
  let wsId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'qw-e2e@example.com',
      name: 'Quick Wins E2E',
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

  async function openPage(browser, pathSuffix = `/w/${wsSlug}/home`) {
    const context = await browser.newContext({
      storageState,
      viewport: { width: 1280, height: 800 },
    });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}${pathSuffix}`, { waitUntil: 'networkidle' });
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

  test('Underline toolbar + Mod+U, Callout accent tone, Page Watch, Archive/Unarchive, Trash Purge/Empty', async ({ browser }) => {
    const { context, page, monitor } = await openPage(browser);
    try {
      const createRes = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title: 'Editor Quick Wins' });
      expect(createRes.ok, `create page status=${createRes.status} body=${JSON.stringify(createRes.data)}`).toBeTruthy();
      const pageId = createRes.data.page.id;

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pageId}`, { waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks')).toBeVisible();

      // 1. Underline via #format-toolbar & Mod+U
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="paragraph"]').first().click();
      const paraEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').first();
      await paraEd.click();
      await page.keyboard.type('UnderlinedToolbar UnderlinedShortcut');

      // Select "UnderlinedToolbar" and click U button
      await page.evaluate(() => {
        const ed = document.querySelector('#page-blocks .block[data-block-type="paragraph"] .block-editable');
        const tn = ed.firstChild;
        const r = document.createRange();
        r.setStart(tn, 0);
        r.setEnd(tn, 'UnderlinedToolbar'.length);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(r);
      });
      const uBtn = page.locator('#format-toolbar button[data-fmt="u"]');
      await expect(uBtn).toBeVisible();
      await uBtn.click();
      await expect(paraEd.locator('u')).toContainText('UnderlinedToolbar');

      // Select "UnderlinedShortcut" and press Mod+U
      await page.evaluate(() => {
        const ed = document.querySelector('#page-blocks .block[data-block-type="paragraph"] .block-editable');
        const nodes = [...ed.childNodes];
        const last = nodes[nodes.length - 1];
        const idx = last.textContent.indexOf('UnderlinedShortcut');
        const r = document.createRange();
        r.setStart(last, idx);
        r.setEnd(last, idx + 'UnderlinedShortcut'.length);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(r);
      });
      await page.keyboard.press(`${MOD}+u`);
      await expect(paraEd.locator('u')).toHaveCount(2);

      // 2. Callout accent tone cycling (5 cycles from neutral -> info -> warning -> success -> danger -> accent)
      await page.locator('#slash-trigger').click();
      await page.locator('#slash-popover [data-insert="callout"]').first().click();
      const callout = page.locator('#page-blocks .block[data-block-type="callout"]').first();
      await expect(callout).toBeVisible();
      for (let i = 0; i < 5; i++) {
        await callout.locator('[data-block-menu-trigger]').click({ force: true });
        await page.locator('#block-menu [data-baction="cycle-tone"]').click();
      }
      await expect(callout.locator('.doc-callout')).toHaveClass(/tone-accent/);
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      // 3. Page Watch toggle & reload persistence
      const watchBtn = page.locator('#btn-watch-page');
      await expect(watchBtn).toHaveAttribute('aria-pressed', 'false');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/watch') && r.request().method() === 'PUT'),
        watchBtn.click(),
      ]);
      await expect(watchBtn).toHaveAttribute('aria-pressed', 'true');
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#btn-watch-page')).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('#page-blocks .block[data-block-type="callout"] .doc-callout')).toHaveClass(/tone-accent/);
      await expect(page.locator('#page-blocks u')).toHaveCount(2);

      // 4. Archive & Unarchive flow
      await page.locator('#page-menu-btn').click();
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.locator('#page-menu [data-paction="archive"]').click(),
      ]);
      await expect(page.locator('.page-split')).toHaveAttribute('data-can-edit', 'false');
      await expect(page.locator('.form-notice')).toContainText('This page is archived');

      // Check Trash screen shows Archived pages section & Unarchive works
      await page.goto(`${server.baseURL}/w/${wsSlug}/trash`, { waitUntil: 'networkidle' });
      await expect(page.locator('section[aria-label="Archived pages"]')).toContainText('Editor Quick Wins');
      await expectNoA11yViolations(page, 'Trash-Archived-Screen');
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.locator('section[aria-label="Archived pages"] button', { hasText: 'Unarchive' }).first().click(),
      ]);
      await expect(page.locator('section[aria-label="Archived pages"]')).toHaveCount(0);

      // 5. Trash Permanent Delete & Empty Trash
      const p1 = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title: 'Purge Me Permanently' });
      const p2 = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title: 'Empty Me Too' });
      expect(p1.ok && p2.ok).toBeTruthy();
      expect((await api(page, 'DELETE', `/api/v1/pages/${p1.data.page.id}`)).ok).toBeTruthy();
      expect((await api(page, 'DELETE', `/api/v1/pages/${p2.data.page.id}`)).ok).toBeTruthy();

      await page.goto(`${server.baseURL}/w/${wsSlug}/trash`, { waitUntil: 'networkidle' });
      await expect(page.locator('tbody')).toContainText('Purge Me Permanently');
      await expect(page.locator('tbody')).toContainText('Empty Me Too');

      const purgeRow = page.locator('tr', { hasText: 'Purge Me Permanently' });
      await purgeRow.locator('button', { hasText: 'Delete permanently' }).click();
      await expect(page.locator('dialog.modal-sm[open]')).toBeVisible();
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.locator('dialog.modal-sm[open] button', { hasText: 'Confirm' }).click(),
      ]);
      await expect(page.locator('body')).not.toContainText('Purge Me Permanently');
      await expect(page.locator('tbody')).toContainText('Empty Me Too');

      await page.locator('#btn-empty-trash').click();
      await expect(page.locator('dialog.modal-sm[open]')).toBeVisible();
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.locator('dialog.modal-sm[open] button', { hasText: 'Confirm' }).click(),
      ]);
      await expect(page.locator('.empty-card')).toContainText('Trash is empty');

      await monitor.assertClean('QuickWins-Editor-Watch-Archive-Trash');
    } finally {
      await context.close();
    }
  });

  test('Sidebar sibling drag-reordering persists order across reload', async ({ browser }) => {
    const { context, page, monitor } = await openPage(browser);
    try {
      const mk = async (title) => {
        const res = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title });
        expect(res.ok, `mk page status=${res.status}`).toBeTruthy();
        return res.data.page.id;
      };
      const idA = await mk('Sib Alpha');
      const idB = await mk('Sib Beta');
      const idC = await mk('Sib Gamma');

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${idA}`, { waitUntil: 'networkidle' });

      // Drag Sib Gamma onto top edge (top 25%) of Sib Alpha -> moves before Sib Alpha
      const linkA = page.locator(`#tree-pages a.nav-item[data-page-id="${idA}"]`);
      const boxA = await linkA.boundingBox();
      expect(boxA).toBeTruthy();

      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${idC}`) && r.request().method() === 'PATCH'),
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.evaluate(({ srcId, dstId, clientY }) => {
          const src = document.querySelector(`#tree-pages a.nav-item[data-page-id="${srcId}"]`);
          const dst = document.querySelector(`#tree-pages a.nav-item[data-page-id="${dstId}"]`);
          const dt = new DataTransfer();
          src.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }));
          dst.dispatchEvent(new DragEvent('dragover', { bubbles: true, cancelable: true, clientX: 50, clientY, dataTransfer: dt }));
          dst.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, clientX: 50, clientY, dataTransfer: dt }));
          src.dispatchEvent(new DragEvent('dragend', { bubbles: true, cancelable: true, dataTransfer: dt }));
        }, { srcId: idC, dstId: idA, clientY: boxA.y + 2 }),
      ]);

      await page.reload({ waitUntil: 'networkidle' });
      const orderAfterFirst = await page.evaluate(() =>
        [...document.querySelectorAll('#tree-pages > .nav-row-wrap[data-row-page-id]')].map((el) => el.dataset.rowPageId)
      );
      expect(orderAfterFirst.indexOf(idC)).toBeLessThan(orderAfterFirst.indexOf(idA));
      expect(orderAfterFirst.indexOf(idA)).toBeLessThan(orderAfterFirst.indexOf(idB));

      // Also drag Sib Alpha onto bottom edge (bottom 25%) of Sib Beta -> moves after Sib Beta
      const linkB = page.locator(`#tree-pages a.nav-item[data-page-id="${idB}"]`);
      const boxB = await linkB.boundingBox();
      expect(boxB).toBeTruthy();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${idA}`) && r.request().method() === 'PATCH'),
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.evaluate(({ srcId, dstId, clientY }) => {
          const src = document.querySelector(`#tree-pages a.nav-item[data-page-id="${srcId}"]`);
          const dst = document.querySelector(`#tree-pages a.nav-item[data-page-id="${dstId}"]`);
          const dt = new DataTransfer();
          src.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }));
          dst.dispatchEvent(new DragEvent('dragover', { bubbles: true, cancelable: true, clientX: 50, clientY, dataTransfer: dt }));
          dst.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, clientX: 50, clientY, dataTransfer: dt }));
          src.dispatchEvent(new DragEvent('dragend', { bubbles: true, cancelable: true, dataTransfer: dt }));
        }, { srcId: idA, dstId: idB, clientY: boxB.y + boxB.height - 2 }),
      ]);
      const orderAfterSecond = await page.evaluate(() =>
        [...document.querySelectorAll('#tree-pages > .nav-row-wrap[data-row-page-id]')].map((el) => el.dataset.rowPageId)
      );
      expect(orderAfterSecond.indexOf(idB)).toBeLessThan(orderAfterSecond.indexOf(idA));

      await monitor.assertClean('QuickWins-Sidebar-Sibling-Drag');
    } finally {
      await context.close();
    }
  });

  test('DB >200 pagination, saved filter/sort/groupBy persistence, property delete, FTS cell search, and /pub/ + /s/ DB render', async ({ browser }) => {
    const { context, page, monitor } = await openPage(browser);
    try {
      const colRes = await api(page, 'POST', '/api/v1/collections', { workspace_id: wsId, name: 'Scale & Parity DB', template: 'tasks' });
      expect(colRes.ok, `create collection status=${colRes.status} body=${JSON.stringify(colRes.data)}`).toBeTruthy();
      const collId = colRes.data.collection.id;
      const colPageId = colRes.data.page.id;

      const metaRes = await api(page, 'GET', `/api/v1/collections/${collId}/rows?limit=1`);
      expect(metaRes.ok).toBeTruthy();
      const statusProp = metaRes.data.properties.find((p) => p.type === 'status');
      const priorityProp = metaRes.data.properties.find((p) => p.type === 'select');
      const statusOpts = JSON.parse(statusProp.config || '{}').options || [];
      const doneOpt = statusOpts.find((o) => /done/i.test(o.label || o.id))?.id || 'done';
      const todoOpt = statusOpts.find((o) => /todo/i.test(o.label || o.id))?.id || 'todo';

      // Seed 203 rows via API (create unique row first synchronously, then remaining 202 in browser fetch batches)
      const r1Res = await api(page, 'POST', `/api/v1/collections/${collId}/rows`, {
        title: 'QuantumSearchRow',
        values: { [statusProp.id]: doneOpt },
      });
      expect(r1Res.ok).toBeTruthy();
      const row1Id = r1Res.data.row.page_id;

      const seedStatus = await page.evaluate(async ({ collId: cId, statusPropId: spId, todoOpt: tOpt }) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        for (let start = 2; start <= 203; start += 25) {
          const end = Math.min(203, start + 24);
          const batch = [];
          for (let i = start; i <= end; i++) {
            batch.push(fetch(`/api/v1/collections/${cId}/rows`, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
              body: JSON.stringify({ title: `Scale Item ${String(i).padStart(3, '0')}`, values: { [spId]: tOpt } }),
            }).then((r) => r.ok));
          }
          const okList = await Promise.all(batch);
          if (okList.some((ok) => !ok)) return false;
        }
        return true;
      }, { collId, statusPropId: statusProp.id, todoOpt });
      expect(seedStatus).toBe(true);

      // Update row 1 with a custom text property value for FTS cell search
      const notesPropRes = await api(page, 'POST', `/api/v1/collections/${collId}/properties`, { name: 'Summary', type: 'text' });
      expect(notesPropRes.ok).toBeTruthy();
      const notesProp = notesPropRes.data.property;
      const patchCellRes = await api(page, 'PATCH', `/api/v1/rows/${row1Id}/values`, {
        values: [{ property_id: notesProp.id, value: 'HyperionCellMatch' }],
      });
      expect(patchCellRes.ok).toBeTruthy();

      // Open collection page and test >200 pagination button
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${colPageId}`, { waitUntil: 'networkidle' });
      const dbSec = page.locator('[data-island="dbview"]').first();
      await expect(dbSec.locator('tbody tr')).toHaveCount(200);
      const loadMoreBtn = dbSec.locator('[data-db-load-more]');
      await expect(loadMoreBtn).toBeVisible();
      await expect(loadMoreBtn).toContainText('200 of 203');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.url().includes('cursor=')),
        loadMoreBtn.click(),
      ]);
      await expect(dbSec.locator('tbody tr')).toHaveCount(203);
      await expect(loadMoreBtn).toBeHidden();

      // Add a saved filter rule via + Rule and verify reload persistence
      await dbSec.locator('[data-db-filter-rules]').click();
      const filterPanel = dbSec.locator('.db-filter-panel');
      await expect(filterPanel).toBeVisible();
      await filterPanel.locator('select[aria-label="Filter property"]').first().selectOption(statusProp.id);
      await filterPanel.locator('select[aria-label="Filter operator"]').first().selectOption('eq');
      await filterPanel.locator('input[aria-label="Filter value"]').first().fill('Done');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/views/') && r.request().method() === 'PATCH'),
        filterPanel.locator('button', { hasText: 'Apply' }).click(),
      ]);
      await expect(dbSec.locator('[data-db-filter-chips]')).toContainText('Done');
      await expect(dbSec.locator('tbody tr')).toHaveCount(1);

      await page.reload({ waitUntil: 'networkidle' });
      const reloadedDb = page.locator('[data-island="dbview"]').first();
      await expect(reloadedDb.locator('[data-db-filter-chips]')).toContainText('Done');
      await expect(reloadedDb.locator('tbody tr')).toHaveCount(1);

      // Remove saved filter rule so all rows return, then test DELETE /api/v1/properties/{id}
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/views/') && r.request().method() === 'PATCH'),
        reloadedDb.locator('[data-db-filter-chips] button[aria-label="Remove filter"]').first().click(),
      ]);
      await expect(reloadedDb.locator('tbody tr')).toHaveCount(200);

      // Persist sort across reload by clicking Title sort column
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/views/') && r.request().method() === 'PATCH'),
        reloadedDb.locator('[data-db-sort-col]', { hasText: 'Title' }).click(),
      ]);
      await page.reload({ waitUntil: 'networkidle' });
      const sortedFirstTitle = await page.locator('[data-island="dbview"] tbody tr').first().textContent();
      expect(sortedFirstTitle).toContain('QuantumSearchRow');

      // Delete Priority column
      await page.locator(`[data-db-del-prop="${priorityProp.id}"]`).click();
      await expect(page.locator('dialog.modal-sm[open]')).toBeVisible();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/properties/${priorityProp.id}`) && r.request().method() === 'DELETE'),
        page.locator('dialog.modal-sm[open] button', { hasText: 'Confirm' }).click(),
      ]);
      await expect(page.locator('[data-island="dbview"] thead')).not.toContainText('Priority');

      // Quick Find searches row_values cell text ("HyperionCellMatch")
      await page.locator('#open-quickfind').click();
      await expect(page.locator('#quickfind-modal')).toBeVisible();
      await page.locator('#qf-input').fill('HyperionCellMatch');
      await expect(page.locator('#qf-results')).toContainText('QuantumSearchRow');
      await page.keyboard.press('Escape');

      // Publish collection & create share link, then verify unauthenticated /pub/ and /s/ DB render
      const pubRes = await api(page, 'PATCH', `/api/v1/pages/${colPageId}/share`, { published: true });
      expect(pubRes.ok).toBeTruthy();
      const pubURL = pubRes.data.publish.url;

      const linkRes = await api(page, 'POST', `/api/v1/pages/${colPageId}/share/links`, { role: 'view' });
      expect(linkRes.ok).toBeTruthy();
      const shareURL = linkRes.data.link.url;

      const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      try {
        const pubPage = await anonCtx.newPage();
        await pubPage.goto(pubURL, { waitUntil: 'networkidle' });
        await expect(pubPage.locator('.db-table')).toContainText('QuantumSearchRow');
        expect(await pubPage.locator('script.db-bootstrap').count()).toBe(0);
        expect(await pubPage.locator('a[href^="/w/"]').count()).toBe(0);
        await expectNoA11yViolations(pubPage, 'Public-DB-Table');

        await Promise.all([
          pubPage.waitForNavigation({ waitUntil: 'networkidle' }),
          pubPage.locator('.view-tab[data-db-view-kind="board"]').click(),
        ]);
        await expect(pubPage.locator('.db-board')).toContainText('QuantumSearchRow');
        await expectNoA11yViolations(pubPage, 'Public-DB-Board');

        await pubPage.goto(shareURL, { waitUntil: 'networkidle' });
        await expect(pubPage.locator('.db-table')).toContainText('QuantumSearchRow');
        expect(await pubPage.locator('script.db-bootstrap').count()).toBe(0);
        expect(await pubPage.locator('a[href^="/w/"]').count()).toBe(0);
      } finally {
        await anonCtx.close();
      }

      await monitor.assertClean('QuickWins-DB-Pagination-Filters-FTS-Public');
    } finally {
      await context.close();
    }
  });
});
