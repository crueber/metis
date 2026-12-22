import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Notion Parity 4/5: Collaboration, Rich Comments, Diff History, Audit UI & Sync', () => {
  let server;
  let ownerState;
  let memberState;
  let wsSlug;
  let wsId;

  async function api(page, method, urlPath, body) {
    return page.evaluate(async ({ method: m, urlPath: u, body: b }) => {
      const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
      const headers = { Accept: 'application/json' };
      if (m !== 'GET') {
        headers['X-CSRF-Token'] = csrf;
        headers['Idempotency-Key'] = crypto.randomUUID();
      }
      if (b !== undefined) headers['Content-Type'] = 'application/json';
      const res = await fetch(u, {
        method: m,
        headers,
        body: b !== undefined ? JSON.stringify(b) : undefined,
      });
      const text = await res.text();
      let data = null;
      try {
        data = JSON.parse(text);
      } catch {
        data = text;
      }
      return { ok: res.ok, status: res.status, data };
    }, { method, urlPath, body });
  }

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();

    const ownerCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const ownerPage = await ownerCtx.newPage();
    wsSlug = await loginViaOIDC(ownerPage, server, {
      sub: 'collab-alice-sub',
      email: 'alice-collab@example.com',
      name: 'Alice Owner',
      groups: ['metis_admin'],
    });
    const sharedRes = await api(ownerPage, 'POST', '/api/v1/workspaces', {
      name: 'Collab Squad',
      kind: 'shared',
    });
    if (sharedRes.ok && sharedRes.data?.workspace?.slug) {
      wsSlug = sharedRes.data.workspace.slug;
      wsId = sharedRes.data.workspace.id;
      await ownerPage.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
    } else {
      wsId = await ownerPage.evaluate(() => {
        const b = document.getElementById('page-bootstrap');
        return b ? JSON.parse(b.textContent || '{}').workspace_id : '';
      });
    }
    if (!wsId) throw new Error('workspace_id missing from #page-bootstrap');

    const invRes = await api(ownerPage, 'POST', `/api/v1/workspaces/${wsId}/invites`, {
      email: 'bob-collab@example.com',
      role: 'member',
    });
    expect(invRes.ok).toBeTruthy();
    const inviteUrl = invRes.data.invite_url;
    expect(inviteUrl).toBeTruthy();
    ownerState = await ownerCtx.storageState();
    await ownerCtx.close();

    const memberCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const memberPage = await memberCtx.newPage();
    await loginViaOIDC(memberPage, server, {
      sub: 'collab-bob-sub',
      email: 'bob-collab@example.com',
      name: 'Bob Editor',
      groups: ['metis_user'],
    });
    await memberPage.goto(inviteUrl, { waitUntil: 'networkidle' });
    await Promise.all([
      memberPage.waitForURL(new RegExp(`/w/${wsSlug}/`)),
      memberPage.locator('button[type="submit"]').click(),
    ]);
    await memberPage.waitForLoadState('networkidle');
    memberState = await memberCtx.storageState();
    await memberCtx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('Multi-user block presence, OT merge & conflict diff, inline selection comments, @mentions, & emoji reactions', async ({ browser }) => {
    const ctxA = await browser.newContext({ storageState: ownerState, viewport: { width: 1280, height: 800 } });
    const ctxB = await browser.newContext({ storageState: memberState, viewport: { width: 1280, height: 800 } });
    const pageA = await ctxA.newPage();
    const pageB = await ctxB.newPage();
    const monA = await attachStrictMonitors(pageA);
    const monB = await attachStrictMonitors(pageB);

    try {
      await pageA.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      const createRes = await api(pageA, 'POST', `/api/v1/pages`, {
        workspace_id: wsId,
        title: 'Realtime Collab Spec',
      });
      expect(createRes.ok).toBeTruthy();
      const pageId = createRes.data.page.id;
      const pageUrl = `${server.baseURL}/w/${wsSlug}/p/${pageId}`;

      // Seed paragraph blocks
      const b1Id = '019a0000-0000-7000-8000-000000000101';
      const opsRes = await api(pageA, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: 1,
        atomic: true,
        client_id: '019a0000-0000-7000-8000-000000000901',
        ops: [
          {
            op_id: '019a0000-0000-7000-8000-000000000902',
            kind: 'insert_block',
            block_id: b1Id,
            parent_id: null,
            after_id: null,
            type: 'paragraph',
            props: { text: [{ t: 'text', v: 'Launch checklist includes schema safety and accessibility checks.' }] },
          },
        ],
      });
      expect(opsRes.ok, `seed ops failed: ${opsRes.status} ${JSON.stringify(opsRes.data)}`).toBeTruthy();

      await Promise.all([
        pageA.goto(pageUrl, { waitUntil: 'networkidle' }),
        pageB.goto(pageUrl, { waitUntil: 'networkidle' }),
      ]);

      // 1. Live block-level presence: Bob focuses b1 -> Alice sees Bob's block peer badge
      const bobEditable = pageB.locator(`#b-${b1Id} .block-editable`);
      await bobEditable.click();
      await expect(pageA.locator('#topbar-presence-stack .avatar-dot[title="Bob Editor"]')).toBeVisible({ timeout: 6000 });
      await expect(pageA.locator(`#b-${b1Id} .block-peer-badge`)).toContainText('Bob', { timeout: 6000 });

      // Bob blurs block -> block peer badge clears on Alice
      await pageB.locator('#page-title-h1').click();
      await expect(pageA.locator(`#b-${b1Id} .block-peer-badge`)).toHaveCount(0, { timeout: 6000 });

      // 2. Non-overlapping 3-way OT merge on /ops vs overlapping 409 conflict
      const snapRes = await api(pageA, 'GET', `/api/v1/pages/${pageId}/snapshot`);
      expect(snapRes.ok).toBeTruthy();
      const blk = snapRes.data.blocks.find((b) => b.id === b1Id);
      const baseVer = blk.version;

      // User A acquires lease, edits prefix concurrently, releases lease
      const l1 = await api(pageA, 'POST', `/api/v1/pages/${pageId}/leases`, {
        block_id: b1Id,
        field: 'text',
        conn_id: 'alice-ot-conn',
      });
      expect(l1.ok).toBeTruthy();
      const editARes = await api(pageA, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: snapRes.data.page.version,
        atomic: true,
        conn_id: 'alice-ot-conn',
        ops: [{
          op_id: '019a0000-0000-7000-8000-000000000904',
          kind: 'update_text',
          block_id: b1Id,
          block_version: baseVer,
          text: [{ t: 'text', v: 'Urgent launch checklist includes schema safety and accessibility checks.' }],
        }],
      });
      expect(editARes.ok).toBeTruthy();
      await api(pageA, 'DELETE', `/api/v1/pages/${pageId}/leases/${b1Id}?field=text&conn_id=alice-ot-conn`);

      // User B acquires lease and edits disjoint suffix referencing stale baseVer -> auto-merges!
      const l2 = await api(pageB, 'POST', `/api/v1/pages/${pageId}/leases`, {
        block_id: b1Id,
        field: 'text',
        conn_id: 'bob-ot-conn',
      });
      expect(l2.ok).toBeTruthy();
      const editBRes = await api(pageB, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: snapRes.data.page.version,
        atomic: true,
        conn_id: 'bob-ot-conn',
        ops: [{
          op_id: '019a0000-0000-7000-8000-000000000906',
          kind: 'update_text',
          block_id: b1Id,
          block_version: baseVer,
          text: [{ t: 'text', v: 'Launch checklist includes schema safety, backups and accessibility checks.' }],
        }],
      });
      expect(editBRes.ok).toBeTruthy();
      expect(editBRes.data.applied[0].merged).toBeTruthy();

      // Expect merged text on Alice via realtime WS
      await expect(pageA.locator(`#b-${b1Id} .block-editable`)).toContainText('Urgent launch checklist includes schema safety, backups', { timeout: 6000 });

      // Overlapping edit referencing stale baseVer -> expected 409 conflict
      monB.allowOnce((ev) => (ev.type === 'http' && ev.status === 409 && ev.url.includes('/ops')) || (ev.type === 'console' && ev.text.includes('409')));
      const conflictRes = await api(pageB, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: snapRes.data.page.version,
        atomic: true,
        conn_id: 'bob-ot-conn',
        ops: [{
          op_id: '019a0000-0000-7000-8000-000000000908',
          kind: 'update_text',
          block_id: b1Id,
          block_version: baseVer,
          text: [{ t: 'text', v: 'Different launch checklist entirely.' }],
        }],
      });
      expect(conflictRes.status).toBe(409);
      await api(pageB, 'DELETE', `/api/v1/pages/${pageId}/leases/${b1Id}?field=text&conn_id=bob-ot-conn`);

      // 3. Inline text-selection comment via #format-toolbar Comment button + @mention + reaction
      await pageA.evaluate((bid) => {
        const ed = document.querySelector(`#b-${bid} .block-editable`);
        if (!ed || !ed.firstChild) return;
        const txt = ed.firstChild;
        const idx = txt.textContent.indexOf('schema safety');
        const range = document.createRange();
        range.setStart(txt, idx);
        range.setEnd(txt, idx + 'schema safety'.length);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        document.dispatchEvent(new Event('selectionchange'));
      }, b1Id);

      const commentFmtBtn = pageA.locator('#format-toolbar [data-fmt="comment"]');
      await expect(commentFmtBtn).toBeVisible({ timeout: 5000 });
      await commentFmtBtn.click();

      const drawer = pageA.locator('#right-drawer');
      await expect(drawer).toBeVisible();
      await expect(pageA.locator('#comment-anchor-preview')).toContainText('schema safety');

      // Use rich toolbar + @mention autocomplete in composer
      const input = pageA.locator('#comment-reply-input');
      await input.click();
      await pageA.keyboard.type('Verify with @Bob');
      const mentionMenu = pageA.locator('#comment-mention-menu');
      await expect(mentionMenu).toBeVisible({ timeout: 5000 });
      await mentionMenu.locator('.comment-mention-item', { hasText: 'Bob Editor' }).click();
      await pageA.keyboard.type('before deploy.');

      await Promise.all([
        pageA.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
        pageA.locator('#comment-reply-submit').click(),
      ]);

      await expect(pageA.locator('#comment-thread-list')).toContainText('schema safety');
      await expect(pageA.locator('#comment-thread-list')).toContainText('Bob Editor');
      await expect(pageA.locator(`#b-${b1Id} .block-comment-badge`)).toBeVisible({ timeout: 5000 });

      // Live sync to Bob + Bob adds emoji reaction 👍 + Alice receives live
      await pageB.locator('#toggle-drawer').click();
      await expect(pageB.locator('#comment-thread-list')).toContainText('schema safety', { timeout: 6000 });
      const pickerBtn = pageB.locator('#comment-thread-list .reaction-add-btn').first();
      await pickerBtn.click();
      const reactPop = pageB.locator('.reaction-picker');
      await expect(reactPop).toBeVisible();
      await Promise.all([
        pageB.waitForResponse((r) => r.url().includes('/reactions') && r.request().method() === 'POST'),
        reactPop.locator('button', { hasText: '👍' }).click(),
      ]);
      await expect(pageB.locator('#comment-thread-list .reaction-pill', { hasText: '👍' })).toContainText('1');
      await expect(pageA.locator('#comment-thread-list .reaction-pill', { hasText: '👍' })).toContainText('1', { timeout: 6000 });

      // Check Bob's Inbox received the @mention notification
      await pageB.goto(`${server.baseURL}/w/${wsSlug}/inbox`, { waitUntil: 'networkidle' });
      await expect(pageB.locator('.inbox-list, #main-content')).toContainText('Realtime Collab Spec');

      await expectNoA11yViolations(pageA, 'Card5-Collab-Page-Drawer-WCAG');
      await monA.assertClean('Card5-Alice');
      await monB.assertClean('Card5-Bob');
    } finally {
      await ctxA.close();
      await ctxB.close();
    }
  });

  test('Version History visual diff & metadata restore, Audit Log UI/CSV export & Member 403', async ({ browser }) => {
    const ctxOwner = await browser.newContext({ storageState: ownerState, viewport: { width: 1280, height: 800 } });
    const ctxMember = await browser.newContext({ storageState: memberState, viewport: { width: 1280, height: 800 } });
    const page = await ctxOwner.newPage();
    const memberPage = await ctxMember.newPage();
    const monOwner = await attachStrictMonitors(page);
    const monMember = await attachStrictMonitors(memberPage);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      const createRes = await api(page, 'POST', `/api/v1/pages`, {
        workspace_id: wsId,
        title: 'Release Runbook v1',
      });
      expect(createRes.ok).toBeTruthy();
      const pageId = createRes.data.page.id;
      const bId = '019a0000-0000-7000-8000-000000000201';

      // Commit block v2 as Member (separate actor session), then edit block v3 + rename title v4 as Owner
      await memberPage.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      let res = await api(memberPage, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: 1,
        atomic: true,
        client_id: '019a0000-0000-7000-8000-000000000911',
        ops: [{
          op_id: '019a0000-0000-7000-8000-000000000912',
          kind: 'insert_block',
          block_id: bId,
          parent_id: null,
          after_id: null,
          type: 'paragraph',
          props: { text: [{ t: 'text', v: 'Step one: verify database backups cleanly.' }] },
        }],
      });
      expect(res.ok).toBeTruthy();

      await api(page, 'POST', `/api/v1/pages/${pageId}/leases`, {
        block_id: bId,
        field: 'text',
        conn_id: 'hist-conn',
      });
      res = await api(page, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: res.data.page_version,
        atomic: true,
        conn_id: 'hist-conn',
        ops: [{
          op_id: '019a0000-0000-7000-8000-000000000914',
          kind: 'update_text',
          block_id: bId,
          block_version: 1,
          text: [{ t: 'text', v: 'Step one: verify encrypted off-host backups.' }],
        }],
      });
      expect(res.ok).toBeTruthy();
      await api(page, 'DELETE', `/api/v1/pages/${pageId}/leases/${bId}?field=text&conn_id=hist-conn`);

      const renameRes = await api(page, 'PATCH', `/api/v1/pages/${pageId}`, {
        title: 'Release Runbook v2',
      });
      expect(renameRes.ok).toBeTruthy();

      // Open page and launch Version History drawer
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pageId}`, { waitUntil: 'networkidle' });
      await page.locator('#page-menu-btn').click();
      await page.locator('[data-paction="history"]').click();

      const histList = page.locator('#page-history-list');
      await expect(histList).toBeVisible();
      await expect(histList.locator('.history-card').first()).toBeVisible();

      // Preview diff on latest card
      await histList.locator('[data-history-compare]').first().click();
      const diffBox = histList.locator('.history-diff').first();
      await expect(diffBox).toBeVisible({ timeout: 5000 });
      await expect(diffBox).toContainText('Title');

      // Toggle Compare vs Current / Previous
      await diffBox.locator('button', { hasText: 'vs Current' }).click();
      await expect(diffBox).toBeVisible();

      // Restore version 2 -> restores earlier title & block text
      const restoreBtn = histList.locator('[data-history-restore="2"]').first();
      await expect(restoreBtn).toBeVisible();
      await restoreBtn.click();
      const confirmBtn = page.locator('dialog.modal-sm[open] button', { hasText: 'Confirm' });
      await expect(confirmBtn).toBeVisible();
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        confirmBtn.click(),
      ]);
      await expect(page.locator('#page-title-h1')).toContainText('Release Runbook v1');
      await expect(page.locator(`#b-${bId}`)).toContainText('database backups');

      // Settings -> Audit Log (Owner access, Verified chain badge, action filter & CSV export)
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/audit`, { waitUntil: 'networkidle' });
      await expect(page.locator('.audit-chain-badge')).toContainText(/verified/i);
      await expect(page.locator('.audit-table tbody tr').first()).toBeVisible();

      const actionSel = page.locator('#audit-filter-form select[name="action"]');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/audit') && r.url().includes('action=page_version_restore')),
        actionSel.selectOption('page_version_restore'),
      ]);
      await expect(page.locator('.audit-table tbody')).toContainText('page_version_restore');
      await expect(page.locator('.audit-table tbody tr')).toHaveCount(1);

      const csvRes = await api(page, 'GET', `/api/v1/workspaces/${wsId}/audit?format=csv&download=1`);
      expect(csvRes.ok).toBeTruthy();
      expect(String(csvRes.data)).toContain('page_version_restore');

      await expectNoA11yViolations(page, 'Card5-Settings-Audit-WCAG');

      // Member (User) is denied 403 on Settings Audit UI and API
      await memberPage.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      monMember.allowOnce((ev) => (ev.type === 'http' && ev.status === 403 && ev.url.includes('/audit')) || (ev.type === 'console' && ev.text.includes('403')));
      const deniedRes = await memberPage.request.get(`${server.baseURL}/api/v1/workspaces/${wsId}/audit`);
      expect(deniedRes.status()).toBe(403);

      await monOwner.assertClean('Card5-History-Audit-Owner');
      await monMember.assertClean('Card5-Audit-Member-403');
    } finally {
      await ctxOwner.close();
      await ctxMember.close();
    }
  });
});
