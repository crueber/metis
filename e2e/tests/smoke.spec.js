import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_SHIFT_Z = process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+Shift+z';
const MOD_K = process.platform === 'darwin' ? 'Meta+k' : 'Control+k';

test.describe('Metis 12 Named Smoke Journeys', () => {
  let server;
  let storageState;
  let wsSlug;
  let sharedPageId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'smoke-owner@example.com',
      name: 'Smoke Owner',
      groups: ['metis_admin'],
    });
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  async function openAuthedPage(browser, pathSuffix = `/w/${wsSlug}/home`, viewport = { width: 1280, height: 800 }) {
    const context = await browser.newContext({ storageState, viewport });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}${pathSuffix}`, { waitUntil: 'networkidle' });
    return { context, page, monitor };
  }

  test('S01: Signup, login, and Editorial Paper Home tokens & layout', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const layout = await page.evaluate(() => {
        const html = document.documentElement;
        const root = getComputedStyle(html);
        return {
          rootFontPx: parseFloat(root.fontSize),
          bgCanvas: root.getPropertyValue('--bg-canvas').trim().toUpperCase(),
          accent: root.getPropertyValue('--accent').trim().toUpperCase(),
          sidebarWidth: document.querySelector('#sidebar')?.getBoundingClientRect().width || 0,
          topbarHeight: document.querySelector('.topbar')?.getBoundingClientRect().height || 0,
        };
      });
      expect(layout.rootFontPx).toBe(16);
      expect(layout.bgCanvas).toBe('#F7F3EB');
      expect(layout.accent).toBe('#1D4E78');
      expect(layout.sidebarWidth).toBe(240);
      expect(layout.topbarHeight).toBe(44);
      await expectNoA11yViolations(page, 'S01-Home');
      await monitor.assertClean('S01');
    } finally {
      await context.close();
    }
  });

  test('S02: Theme toggle and System theme persistence across reload', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        page.click('#toggle-theme'),
      ]);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        page.click('#toggle-theme'),
      ]);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
      await monitor.assertClean('S02');
    } finally {
      await context.close();
    }
  });

  test('S03: Page creation, inline H1 rename, and legacy /p/slug redirect', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    const page2 = await context.newPage();
    try {
      const wsSubscribed = new Promise((resolve) => {
        page2.on('websocket', (ws) => {
          ws.on('framereceived', (ev) => {
            if (String(ev.payload || '').includes('"subscribed"')) resolve();
          });
        });
      });
      await page2.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await wsSubscribed;

      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        page.click('#btn-new-page'),
      ]);
      sharedPageId = page.url().match(/\/p\/([^/?#]+)/)[1];
      await expect(page2.locator(`#tree-pages a.nav-item[data-page-id="${sharedPageId}"]`)).toBeVisible();
      const h1 = page.locator('#page-title-h1[contenteditable]');
      await expect(h1).toBeVisible();
      await h1.click();
      await h1.fill('Smoke Architecture Spec');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}`) && r.request().method() === 'PATCH'),
        h1.press('Enter'),
      ]);
      await expect(page.locator('#breadcrumbs .crumb-current')).toHaveText('Smoke Architecture Spec');
      await expect(page2.locator(`#tree-pages a.nav-item[data-page-id="${sharedPageId}"] .nav-label`)).toHaveText('Smoke Architecture Spec');
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-title-h1')).toHaveText('Smoke Architecture Spec');
      await page.click('#page-menu-btn');
      const menu = page.locator('#page-menu');
      await expect(menu).toBeVisible();
      const menuBox = await menu.boundingBox();
      const lastItemBox = await menu.locator('.ws-menu-item').last().boundingBox();
      expect(menuBox.height).toBeGreaterThan(80);
      expect(lastItemBox.y + lastItemBox.height).toBeLessThanOrEqual(menuBox.y + menuBox.height + 1);
      await page.keyboard.press('Escape');
      await expect(menu).not.toBeVisible();
      await monitor.assertClean('S03');
    } finally {
      await page2.close();
      await context.close();
    }
  });

  test('S04: Block editing (H1, paragraph, todo, code) & persistence', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#slash-trigger');
      await page.click('#slash-opt-h1');
      const h1Block = page.locator('.block[data-block-type="heading"] .block-editable').last();
      await expect(h1Block).toBeVisible();
      // Verify single <h1> landmark (heading-1 block renders as <h2 class="doc-h1">)
      expect(await page.locator('h1').count()).toBe(1);
      await h1Block.type('Section One');
      await page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}/ops`));

      await page.click('#slash-trigger');
      await page.click('#slash-opt-todo');
      const todoEd = page.locator('.block[data-block-type="todo"] .block-editable').last();
      await todoEd.type('Verify accessibility');
      await page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}/ops`));

      // Verify SSR and client-created block drag handles render matching 12x12 SVG icons (never fallback text)
      const handles = await page.evaluate(() => [...document.querySelectorAll('#page-blocks .block-handle')].map((h) => {
        const s = h.querySelector('svg');
        return {
          hasSvg: !!s,
          w: s?.getAttribute('width') || '',
          h: s?.getAttribute('height') || '',
          text: (h.textContent || '').trim(),
        };
      }));
      expect(handles.length).toBeGreaterThanOrEqual(2);
      for (const h of handles) {
        expect(h).toEqual({ hasSvg: true, w: '12', h: '12', text: '' });
      }

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks')).toContainText('Section One');
      await expect(page.locator('#page-blocks')).toContainText('Verify accessibility');
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="history"]');
      await expect(page.locator('#right-drawer')).not.toHaveClass(/hidden/);
      await expect(page.locator('#page-history-list .history-card').first()).toContainText(/v\d+/, { timeout: 5000 });
      await expect(page.locator('#page-history-list .history-card').first()).toContainText('Current', { timeout: 5000 });
      await page.locator('#page-history-list .history-card').first().locator('[data-history-compare]').click();
      await expect(page.locator('#page-history-list .history-diff')).toContainText('Verify accessibility', { timeout: 5000 });
      await expectNoA11yViolations(page, 'S04-Editor');
      await page.click('#close-drawer');
      await monitor.assertClean('S04');
    } finally {
      await context.close();
    }
  });

  test('S05: Structural undo/redo (split & indent) without hijacking title Cmd+Z', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#slash-trigger');
      await page.click('#slash-opt-paragraph');
      const pEd = page.locator('.block[data-block-type="paragraph"] .block-editable').last();
      await pEd.type('AlphaBeta');
      const beforeCount = await page.locator('#page-blocks .block[data-block-id]').count();
      await page.keyboard.press('Enter');
      await expect(page.locator('#page-blocks .block[data-block-id]')).toHaveCount(beforeCount + 1);
      await page.keyboard.press(MOD_Z);
      await expect(page.locator('#page-blocks .block[data-block-id]')).toHaveCount(beforeCount);
      await page.keyboard.press(MOD_SHIFT_Z);
      await expect(page.locator('#page-blocks .block[data-block-id]')).toHaveCount(beforeCount + 1);
      await monitor.assertClean('S05');
    } finally {
      await context.close();
    }
  });

  test('S06: Static table row/column mutation & persistence', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#slash-trigger');
      await page.click('#slash-opt-table');
      const tbl = page.locator('.block[data-block-type="table"]').last();
      await expect(tbl).toBeVisible();
      await tbl.locator('[data-table-add-col]').click();
      await expect(tbl.locator('thead th')).toHaveCount(3);
      await tbl.locator('[data-table-del-col]').click();
      await expect(tbl.locator('thead th')).toHaveCount(2);
      await page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}/ops`));
      await monitor.assertClean('S06');
    } finally {
      await context.close();
    }
  });

  test('S07: Embedded database table/board/list views & row creation', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#slash-trigger');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/fragment')),
        page.click('#slash-opt-database'),
      ]);
      const db = page.locator('[data-island="dbview"]').last();
      await expect(db).toBeVisible();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'POST'),
        db.locator('[data-db-add-row]').first().click(),
      ]);
      await db.locator('.view-tab[data-db-view-kind="board"]').click();
      await expect(db.locator('.db-board')).toBeVisible();
      await db.locator('.view-tab[data-db-view-kind="list"]').click();
      await expect(db.locator('.db-list')).toBeVisible();
      await monitor.assertClean('S07');
    } finally {
      await context.close();
    }
  });

  test('S08: Quick Find combobox ARIA, search, and full FTS5 search screen', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await page.keyboard.press(MOD_K);
      const input = page.locator('#qf-input');
      await expect(input).toBeVisible();
      await expect(input).toHaveAttribute('role', 'combobox');
      await expect(input).toHaveAttribute('aria-controls', 'qf-results');
      await input.fill('Smoke Architecture');
      await expect(page.locator('#qf-results .qf-result').first()).toContainText('Smoke Architecture Spec');
      await page.keyboard.press('Escape');

      await page.goto(`${server.baseURL}/w/${wsSlug}/search?q=Smoke`, { waitUntil: 'networkidle' });
      await expect(page.locator('.search-result-card').first()).toContainText('Smoke Architecture Spec');
      await monitor.assertClean('S08');
    } finally {
      await context.close();
    }
  });

  test('S09: Comments drawer without measure reflow & comment creation', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    const page2 = await context.newPage();
    try {
      const wsSubscribed = new Promise((resolve) => {
        page2.on('websocket', (ws) => {
          ws.on('framereceived', (ev) => {
            if (String(ev.payload || '').includes('"subscribed"')) resolve();
          });
        });
      });
      await page2.goto(`${server.baseURL}/w/${wsSlug}/p/${sharedPageId}`, { waitUntil: 'networkidle' });
      await wsSubscribed;
      await page2.click('#toggle-drawer');
      await expect(page2.locator('#right-drawer')).toBeVisible();
      await expect(page2.locator('#topbar-comment-count')).toHaveText('0');

      const beforeWidth = await page.locator('.page-canvas').evaluate((el) => el.getBoundingClientRect().width);
      await page.click('#toggle-drawer');
      await expect(page.locator('#right-drawer')).toBeVisible();
      const afterWidth = await page.locator('.page-canvas').evaluate((el) => el.getBoundingClientRect().width);
      expect(Math.abs(afterWidth - beforeWidth)).toBeLessThanOrEqual(1);

      const layout = await page.evaluate(() => {
        const inp = document.getElementById('comment-reply-input').getBoundingClientRect();
        const sub = document.getElementById('comment-reply-submit').getBoundingClientRect();
        const hist = document.querySelector('.drawer-tab[data-drawer-tab="history"]').getBoundingClientRect();
        const cls = document.getElementById('close-drawer').getBoundingClientRect();
        const drawer = document.getElementById('right-drawer').getBoundingClientRect();
        return { inpH: inp.height, subH: sub.height, histRight: hist.right, clsLeft: cls.left, drawerH: drawer.height };
      });
      expect(Math.abs(layout.inpH - layout.subH)).toBeLessThanOrEqual(1);
      expect(layout.histRight).toBeLessThanOrEqual(layout.clsLeft + 1);

      await page.fill('#comment-reply-input', Array.from({ length: 24 }, (_, i) => `Line ${i + 1}`).join('\n'));
      const grownH = await page.locator('#comment-reply-input').evaluate((el) => el.getBoundingClientRect().height);
      expect(grownH).toBeGreaterThan(layout.inpH);
      expect(grownH).toBeLessThanOrEqual(Math.floor(layout.drawerH / 3) + 2);

      await page.fill('#comment-reply-input', 'Drawer smoke comment');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
        page.click('#comment-reply-submit'),
      ]);
      await expect(page.locator('#comment-thread-list')).toContainText('Drawer smoke comment');
      await expect(page2.locator('#comment-thread-list')).toContainText('Drawer smoke comment');
      await expect(page2.locator('#topbar-comment-count')).toHaveText('1');
      await expect(page2.locator('#drawer-open-count')).toHaveText('1');

      await page.fill('#comment-reply-input', 'Drawer live reply');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/comments') && r.request().method() === 'POST'),
        page.click('#comment-reply-submit'),
      ]);
      await expect(page.locator('#comment-thread-list')).toContainText('Drawer live reply');
      await expect(page2.locator('#comment-thread-list')).toContainText('Drawer live reply');
      await expect(page2.locator('#topbar-comment-count')).toHaveText('2');
      await expect(page2.locator('#drawer-open-count')).toHaveText('2');

      const resetH = await page.locator('#comment-reply-input').evaluate((el) => el.getBoundingClientRect().height);
      expect(Math.abs(resetH - layout.inpH)).toBeLessThanOrEqual(1);
      await monitor.assertClean('S09');
    } finally {
      await page2.close();
      await context.close();
    }
  });

  test('S10: Publish read-only page isolation (zero app chrome/JS)', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#open-share');
      await page.click('.modal-tab[data-share-tab="publish"]');
      const pubToggle = page.locator('#pub-toggle');
      if ((await pubToggle.getAttribute('aria-checked')) !== 'true') {
        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}/share`) && r.request().method() === 'PATCH'),
          pubToggle.click(),
        ]);
      }
      await expect(page.locator('#pub-url-field')).toContainText('/pub/');
      const pubUrl = (await page.locator('#pub-url-field').textContent()).trim();

      const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const anonPage = await anonCtx.newPage();
      await anonPage.goto(pubUrl, { waitUntil: 'networkidle' });
      await expect(anonPage.locator('h1')).toContainText('Smoke Architecture Spec');
      expect(await anonPage.locator('#sidebar').count()).toBe(0);
      expect(await anonPage.locator('script[src*="islands/"]').count()).toBe(0);

      const lightBtn = anonPage.locator('#public-theme-light');
      const darkBtn = anonPage.locator('#public-theme-dark');
      await expect(lightBtn).toBeVisible();
      await expect(darkBtn).toBeVisible();
      const switchBox = await anonPage.locator('.public-theme-switch').boundingBox();
      expect(switchBox).not.toBeNull();
      expect(switchBox.x + switchBox.width).toBeGreaterThan(1280 / 2);
      expect(switchBox.y).toBeLessThan(80);

      await darkBtn.click();
      await expect(anonPage.locator('html')).toHaveAttribute('data-theme', 'dark');
      await expect(darkBtn).toHaveAttribute('aria-pressed', 'true');
      await expect(lightBtn).toHaveAttribute('aria-pressed', 'false');
      expect(await anonPage.evaluate(() => localStorage.getItem('metis:pub-theme'))).toBe('dark');
      await expectNoA11yViolations(anonPage, 'S10-Public-Dark');

      await anonPage.reload({ waitUntil: 'networkidle' });
      await expect(anonPage.locator('html')).toHaveAttribute('data-theme', 'dark');
      await expect(darkBtn).toHaveAttribute('aria-pressed', 'true');

      await lightBtn.focus();
      await anonPage.keyboard.press('Enter');
      await expect(anonPage.locator('html')).toHaveAttribute('data-theme', 'light');
      await expect(lightBtn).toHaveAttribute('aria-pressed', 'true');
      expect(await anonPage.evaluate(() => localStorage.getItem('metis:pub-theme'))).toBe('light');
      await expectNoA11yViolations(anonPage, 'S10-Public-Light');

      await anonPage.reload({ waitUntil: 'networkidle' });
      await expect(anonPage.locator('html')).toHaveAttribute('data-theme', 'light');

      await anonPage.setViewportSize({ width: 360, height: 640 });
      await expect(lightBtn).toBeVisible();
      await expect(darkBtn).toBeVisible();
      const pubOverflow = await anonPage.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);
      expect(pubOverflow).toBe(true);
      await anonCtx.close();
      await monitor.assertClean('S10');
    } finally {
      await context.close();
    }
  });

  test('S11: Inbox tabs, keyboard navigation, and <=1024px layout', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/inbox`, { width: 900, height: 700 });
    try {
      const allTab = page.locator('.inbox-tab[data-inbox-filter="all"]');
      await allTab.focus();
      await page.keyboard.press('ArrowRight');
      await expect(page.locator('.inbox-tab[data-inbox-filter="unread"]')).toHaveAttribute('aria-selected', 'true');
      await expectNoA11yViolations(page, 'S11-Inbox');
      await monitor.assertClean('S11');
    } finally {
      await context.close();
    }
  });

  test('S12: Settings account/appearance System theme & WCAG 2.2 AA audit', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/settings/account`);
    try {
      await page.selectOption('#pref_theme', 'system');
      await Promise.all([
        page.waitForURL(/notice=appearance_saved/),
        page.click('button:has-text("Save appearance")'),
      ]);
      await expect(page.locator('#pref_theme')).toHaveValue('system');
      await expectNoA11yViolations(page, 'S12-Settings');
      await monitor.assertClean('S12');
    } finally {
      await context.close();
    }
  });

  test('S13: Multi-workspace Private+Shared live page tree & comment sync without session switch', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    const page2 = await context.newPage();
    try {
      // Create a Shared workspace while keeping session active workspace at default Private.
      const createdWS = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const resp = await fetch('/api/v1/workspaces', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ name: 'Shared Team', kind: 'shared' }),
        });
        return { ok: resp.ok, body: await resp.json() };
      });
      expect(createdWS.ok).toBe(true);
      const sharedWsId = createdWS.body.workspace.id;
      const sharedSlug = createdWS.body.workspace.slug;

      // Playwright emits 'websocket' only for newly created sockets, but soft navigation now
      // reuses the open connection. Buffer 'subscribed' frames per page so later waits can
      // observe acks that arrive on an already-open socket.
      const subFrames = new Map();
      const watchPageWS = (targetPage) => {
        if (subFrames.has(targetPage)) return subFrames.get(targetPage);
        const frames = [];
        subFrames.set(targetPage, frames);
        targetPage.on('websocket', (ws) => {
          ws.on('framereceived', (ev) => {
            const raw = String(ev.payload || '');
            if (!raw.includes('"subscribed"')) return;
            try {
              const f = JSON.parse(raw);
              if (f.type === 'subscribed') frames.push(f);
            } catch {}
          });
        });
        return frames;
      };

      const waitSubFrame = async (targetPage, requiredTopics) => {
        const frames = watchPageWS(targetPage);
        const deadline = Date.now() + 6000;
        for (;;) {
          const frame = frames.find((f) => Array.isArray(f.topics) && requiredTopics.every((t) => f.topics.includes(t)));
          if (frame) {
            if (Array.isArray(frame.denied) && frame.denied.length) {
              throw new Error(`Unexpected denied topics: ${frame.denied.join(',')}`);
            }
            return;
          }
          if (Date.now() >= deadline) {
            throw new Error(`Timed out waiting for WS subscribed frame on ${targetPage.url()} with topics [${requiredTopics.join(', ')}]; saw ${JSON.stringify(frames.map((f) => f.topics))}`);
          }
          await new Promise((resolve) => setTimeout(resolve, 50));
        }
      };

      const subTab1 = waitSubFrame(page, [`tree:${sharedWsId}`]);
      const subTab2 = waitSubFrame(page2, [`tree:${sharedWsId}`]);
      await Promise.all([
        page.goto(`${server.baseURL}/w/${sharedSlug}/home`, { waitUntil: 'networkidle' }),
        page2.goto(`${server.baseURL}/w/${sharedSlug}/home`, { waitUntil: 'networkidle' }),
      ]);
      await Promise.all([subTab1, subTab2]);

      // Create new page in Shared Team from Tab 1 -> must appear live in Tab 2 sidebar without reload.
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${sharedSlug}/p/`)),
        page.click('#btn-new-page'),
      ]);
      const sharedNewPageId = page.url().match(/\/p\/([^/?#]+)/)[1];
      await expect(page2.locator(`#tree-pages a.nav-item[data-page-id="${sharedNewPageId}"]`)).toBeVisible();

      // Open the newly synced page in Tab 2 via sidebar link, open drawer in both tabs, post comment in Tab 1 -> live sync in Tab 2.
      const subPageTab2 = waitSubFrame(page2, [`tree:${sharedWsId}`, `page:${sharedNewPageId}`]);
      await page2.click(`#tree-pages a.nav-item[data-page-id="${sharedNewPageId}"]`);
      await page2.waitForURL(new RegExp(`/w/${sharedSlug}/p/${sharedNewPageId}`));
      await subPageTab2;

      await page.click('#toggle-drawer');
      await page2.click('#toggle-drawer');
      await expect(page2.locator('#right-drawer')).toBeVisible();

      await page.fill('#comment-reply-input', 'Shared WS live comment');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
        page.click('#comment-reply-submit'),
      ]);
      await expect(page2.locator('#comment-thread-list')).toContainText('Shared WS live comment');
      await expect(page2.locator('#topbar-comment-count')).toHaveText('1');
      await expect(page2.locator('#drawer-open-count')).toHaveText('1');

      // Focus Tab 2's title without typing unsaved edits, rename & set icon from Tab 1 -> Tab 2 header must sync live.
      await page2.locator('#page-title-h1').focus();
      const patchMeta = async (payload) => {
        const res = await page.evaluate(async ({ id, body }) => {
          const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
          const r = await fetch(`/api/v1/pages/${id}`, {
            method: 'PATCH',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify(body),
          });
          return r.ok;
        }, { id: sharedNewPageId, body: payload });
        expect(res).toBe(true);
      };
      await patchMeta({ title: 'Renamed Shared Live', icon: '🚀' });
      await expect(page2.locator(`#tree-pages a.nav-item[data-page-id="${sharedNewPageId}"]`)).toContainText('Renamed Shared Live');
      await expect(page2.locator('#page-title-h1')).toHaveText('Renamed Shared Live');
      await expect(page2.locator('#page-title-h1')).toHaveAttribute('data-initial-title', 'Renamed Shared Live');
      await expect(page2.locator('#breadcrumbs .crumb-current')).toHaveText('Renamed Shared Live');
      await expect(page2).toHaveTitle('Renamed Shared Live — Metis');
      await expect(page2.locator('#page-icon-btn')).toContainText('🚀');
      await patchMeta({ icon: '' });
      await expect(page2.locator('#page-icon-btn svg')).toBeVisible();
      await monitor.assertClean('S13');
    } finally {
      await page2.close();
      await context.close();
    }
  });

  test('S14: Sidebar subpage collapse, count pill, keyboard fold, a11y, and scroll persistence', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/home`, { width: 1280, height: 520 });
    try {
      const setup = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const wsRes = await fetch('/api/v1/workspaces', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ name: 'Book Sidebar WS', kind: 'private' }),
        });
        const wsJson = await wsRes.json();
        const wsId = wsJson.workspace.id;
        const wsSlugNew = wsJson.workspace.slug;
        const mk = async (title, parentId = null) => {
          const r = await fetch('/api/v1/pages', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify({ workspace_id: wsId, title, ...(parentId ? { parent_page_id: parentId } : {}) }),
          });
          return (await r.json()).page;
        };
        const parent = await mk('Book Root');
        const c1 = await mk('Chapter 1', parent.id);
        const c2 = await mk('Chapter 2', parent.id);
        let firstApp = null;
        let lower = c2;
        for (let i = 1; i <= 18; i++) {
          lower = await mk(`Appendix ${i}`);
          if (i === 1) firstApp = lower;
        }
        return { wsSlugNew, parentId: parent.id, childId: c1.id, app1Id: firstApp.id, lowerId: lower.id };
      });

      await page.goto(`${server.baseURL}/w/${setup.wsSlugNew}/p/${setup.childId}`, { waitUntil: 'networkidle' });
      const toggle = page.locator(`#tree-pages button.nav-expand[data-lazy-expand="${setup.parentId}"]`);
      const childLink = page.locator(`#tree-pages a.nav-item[data-page-id="${setup.childId}"]`);
      const countPill = page.locator(`#tree-pages [data-row-page-id="${setup.parentId}"] .nav-sub-count`);

      await expect(toggle).toHaveAttribute('aria-expanded', 'true');
      await expect(childLink).toBeVisible();
      await expect(countPill).toBeHidden();

      // Verify WCAG 2.5.8 24x24px hit target size
      const box = await toggle.boundingBox();
      expect(box.width).toBeGreaterThanOrEqual(24);
      expect(box.height).toBeGreaterThanOrEqual(24);

      // Collapse via sibling toggle -> children hide, count pill shows "2", and active-descendant indicator marks parent
      await toggle.click();
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(childLink).toBeHidden();
      await expect(countPill).toBeVisible();
      await expect(countPill).toHaveText('2');
      await expect(page.locator(`#tree-pages [data-row-page-id="${setup.parentId}"]`)).toHaveClass(/has-active-descendant/);

      // Blur focus before axe audit so the count pill sits at full opacity
      await toggle.evaluate((el) => el.blur());
      await expectNoA11yViolations(page, '#sidebar');

      // Reload -> persisted collapsed state stays collapsed
      await page.reload({ waitUntil: 'networkidle' });
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(childLink).toBeHidden();
      await expect(countPill).toHaveText('2');

      // Keyboard ArrowRight expands & enters child; ArrowLeft returns to parent & collapses; ArrowDown/Up crawl without loading
      const parentLink = page.locator(`#tree-pages a.nav-item[data-page-id="${setup.parentId}"]`);
      const urlBeforeCrawl = page.url();
      await parentLink.focus();
      await page.keyboard.press('ArrowRight');
      await expect(toggle).toHaveAttribute('aria-expanded', 'true');
      await expect(childLink).toBeVisible();
      await expect(countPill).toBeHidden();

      await page.keyboard.press('ArrowRight');
      await expect(childLink).toBeFocused();
      await page.keyboard.press('ArrowLeft');
      await expect(parentLink).toBeFocused();
      await page.keyboard.press('ArrowLeft');
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(childLink).toBeHidden();

      // ArrowDown onto Appendix 1 without navigating, ArrowUp back, ArrowDown back to Appendix 1, then Enter to open & focus content
      const app1Link = page.locator(`#tree-pages a.nav-item[data-page-id="${setup.app1Id}"]`);
      await page.keyboard.press('ArrowDown');
      await expect(app1Link).toBeFocused();
      expect(page.url()).toBe(urlBeforeCrawl);
      await page.keyboard.press('ArrowUp');
      await expect(parentLink).toBeFocused();
      await page.keyboard.press('ArrowDown');
      await expect(app1Link).toBeFocused();

      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.wsSlugNew}/p/${setup.app1Id}`)),
        page.keyboard.press('Enter'),
      ]);
      await page.waitForLoadState('networkidle');
      const focusedInsideContent = await page.evaluate(() => {
        const ae = document.activeElement;
        return Boolean(ae && document.getElementById('main-content')?.contains(ae));
      });
      expect(focusedInsideContent).toBe(true);

      // Re-open childId via ArrowRight/ArrowLeft + Collapse All + Enter-on-active-page focuses content without reload
      await app1Link.focus();
      await page.keyboard.press('Enter');
      await expect.poll(() => page.evaluate(() => Boolean(document.getElementById('main-content')?.contains(document.activeElement)))).toBe(true);

      await parentLink.focus();
      await page.keyboard.press('ArrowRight');
      await expect(childLink).toBeVisible();
      await page.click('#sidebar [data-tree-collapse-all="1"]');
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(childLink).toBeHidden();

      // Clicking a collapsed parent page opens it AND automatically expands its child nodes
      await page.evaluate(() => { window.__metisSoftNavProbe = 'alive'; });
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.wsSlugNew}/p/${setup.parentId}`)),
        parentLink.click(),
      ]);
      await page.waitForLoadState('networkidle');
      await expect.poll(() => page.evaluate(() => window.__metisSoftNavProbe)).toBe('alive');
      await expect(toggle).toHaveAttribute('aria-expanded', 'true');
      await expect(childLink).toBeVisible();
      await page.click('#sidebar [data-tree-collapse-all="1"]');
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(childLink).toBeHidden();

      // Scroll sidebar down and click a lower page -> scroll position must survive full-page navigation
      const scrolledTop = await page.evaluate(async (lowerId) => {
        const sc = document.querySelector('#sidebar .sidebar-scroll');
        sc.scrollTop = sc.scrollHeight;
        await new Promise((r) => setTimeout(r, 150));
        return { top: sc.scrollTop, targetSel: `#tree-pages a.nav-item[data-page-id="${lowerId}"]` };
      }, setup.lowerId);
      expect(scrolledTop.top).toBeGreaterThan(20);

      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.wsSlugNew}/p/${setup.lowerId}`)),
        page.click(scrolledTop.targetSel),
      ]);
      await page.waitForLoadState('networkidle');
      const restoredTop = await page.evaluate(() => document.querySelector('#sidebar .sidebar-scroll')?.scrollTop || 0);
      expect(restoredTop).toBeGreaterThan(20);

      // Live remote/other-page rename while sidebar is windowed (>200-page mode) and scrolled
      // must keep expanded parent branches open, update child titles, and preserve scrollTop.
      await page.click(`#tree-pages [data-lazy-expand="${setup.parentId}"]`);
      await expect(page.locator(`#tree-pages [data-lazy-expand="${setup.parentId}"]`)).toHaveAttribute('aria-expanded', 'true');
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.childId}"]`)).toBeVisible();

      const preSyncScroll = await page.evaluate(() => {
        document.getElementById('tree-pages').dataset.windowed = '1';
        const sc = document.querySelector('#sidebar .sidebar-scroll');
        sc.scrollTop = sc.scrollHeight;
        return sc.scrollTop;
      });
      expect(preSyncScroll).toBeGreaterThan(20);

      await page.evaluate(async ({ targetId }) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        await fetch(`/api/v1/pages/${encodeURIComponent(targetId)}`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ title: 'Appendix 1 Live Rename' }),
        });
      }, { targetId: setup.app1Id });

      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.app1Id}"]`)).toContainText('Appendix 1 Live Rename');
      await expect(page.locator(`#tree-pages [data-lazy-expand="${setup.parentId}"]`)).toHaveAttribute('aria-expanded', 'true');
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.childId}"]`)).toBeVisible();
      const postRootSyncScroll = await page.evaluate(() => document.querySelector('#sidebar .sidebar-scroll')?.scrollTop || 0);
      expect(Math.abs(postRootSyncScroll - preSyncScroll)).toBeLessThanOrEqual(4);

      await page.evaluate(async ({ childId }) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        await fetch(`/api/v1/pages/${encodeURIComponent(childId)}`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ title: 'Chapter 1.1 Live Rename' }),
        });
      }, { childId: setup.childId });

      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.childId}"]`)).toContainText('Chapter 1.1 Live Rename');
      await expect(page.locator(`#tree-pages [data-lazy-expand="${setup.parentId}"]`)).toHaveAttribute('aria-expanded', 'true');
      const postChildSyncScroll = await page.evaluate(() => document.querySelector('#sidebar .sidebar-scroll')?.scrollTop || 0);
      expect(Math.abs(postChildSyncScroll - preSyncScroll)).toBeLessThanOrEqual(4);

      await monitor.assertClean('S14');
    } finally {
      await context.close();
    }
  });

  test('S15: Move and Copy modal supports Copy scopes and sidebar context menu Move across workspaces', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const setup = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const postJSON = async (u, body) => {
          const r = await fetch(u, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify(body),
          });
          return r.json();
        };
        const ws1 = (await postJSON('/api/v1/workspaces', { name: 'Xfer Src WS' })).workspace;
        const ws2 = (await postJSON('/api/v1/workspaces', { name: 'Xfer Dst WS' })).workspace;
        const book = (await postJSON('/api/v1/pages', { workspace_id: ws1.id, title: 'Transfer Manual' })).page;
        const chap = (await postJSON('/api/v1/pages', { workspace_id: ws1.id, parent_page_id: book.id, title: 'Chapter Alpha' })).page;
        return { ws1Id: ws1.id, ws1Slug: ws1.slug, ws2Id: ws2.id, ws2Slug: ws2.slug, bookId: book.id, chapId: chap.id };
      });

      await page.goto(`${server.baseURL}/w/${setup.ws1Slug}/p/${setup.bookId}`, { waitUntil: 'networkidle' });

      // 1. Copy "This page only" into Dest WS via topbar menu -> 0 subpages copied.
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="move"]');
      await expect(page.locator('#move-page-modal')).toBeVisible();
      await expect(page.locator('#move-mode-move')).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('#move-copy-scope')).toBeHidden();

      await page.click('#move-mode-copy');
      await expect(page.locator('#move-copy-scope')).toBeVisible();
      await page.check('#move-scope-single');
      await page.selectOption('#move-page-dest', `ws:${setup.ws2Id}`);
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.ws2Slug}/p/`)),
        page.click('#move-page-submit'),
      ]);
      await page.waitForLoadState('networkidle');
      const singleCopyId = page.url().split('/p/')[1];
      expect(singleCopyId).not.toBe(setup.bookId);
      await expect(page.locator(`#tree-pages [data-row-page-id="${singleCopyId}"] button.nav-expand`)).toHaveCount(0);

      // 2. Copy "This page and all subpages" into Dest WS -> child copied.
      await page.goto(`${server.baseURL}/w/${setup.ws1Slug}/p/${setup.bookId}`, { waitUntil: 'networkidle' });
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="move"]');
      await page.click('#move-mode-copy');
      await expect(page.locator('#move-scope-subtree')).toBeChecked();
      await page.selectOption('#move-page-dest', `ws:${setup.ws2Id}`);
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.ws2Slug}/p/`)),
        page.click('#move-page-submit'),
      ]);
      await page.waitForLoadState('networkidle');
      const treeCopyId = page.url().split('/p/')[1];
      expect(treeCopyId).not.toBe(singleCopyId);
      await expect(page.locator(`#tree-pages [data-row-page-id="${treeCopyId}"] button.nav-expand`)).toHaveCount(1);

      // 3. Right-click sidebar highlights targeted row, shows its title, keeps current page,
      // and "Move / Copy…" in Move mode moves entire subtree into Dest WS.
      await page.goto(`${server.baseURL}/w/${setup.ws1Slug}/p/${setup.bookId}`, { waitUntil: 'networkidle' });
      const chapRow = page.locator(`#tree-pages [data-row-page-id="${setup.chapId}"]`);
      await page.locator(`#tree-pages a.nav-item[data-page-id="${setup.chapId}"]`).click({ button: 'right' });
      await expect(page.locator('#page-ctx-menu')).toBeVisible();
      expect(page.url()).toContain(`/p/${setup.bookId}`);
      await expect(chapRow).toHaveAttribute('data-ctx-target', '1');
      await expect(chapRow).toHaveClass(/nav-drop-over/);
      await expect(page.locator('#page-ctx-menu .new-menu-label')).toContainText('Chapter Alpha');
      await expectNoA11yViolations(page, '#page-ctx-menu');
      await page.keyboard.press('Escape');
      await expect(page.locator('#page-ctx-menu')).toBeHidden();
      await expect(chapRow).not.toHaveAttribute('data-ctx-target', '1');
      await expect(chapRow).not.toHaveClass(/nav-drop-over/);

      await page.locator(`#tree-pages a.nav-item[data-page-id="${setup.bookId}"]`).click({ button: 'right' });
      await page.locator('#page-ctx-menu button.ws-menu-item', { hasText: 'Move / Copy…' }).click();
      await expect(page.locator('#move-page-modal')).toBeVisible();
      await expect(page.locator('#move-mode-move')).toHaveAttribute('aria-pressed', 'true');
      await page.selectOption('#move-page-dest', `ws:${setup.ws2Id}`);
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.ws2Slug}/p/${setup.bookId}`)),
        page.click('#move-page-submit'),
      ]);
      await page.waitForLoadState('networkidle');
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.chapId}"]`)).toBeVisible();

      await monitor.assertClean('S15');
    } finally {
      await context.close();
    }
  });

  test('S16: Editorial Masthead page covers (colors, light patterns, uploaded PNG, reposition, and /pub/)', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    const pubContext = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    try {
      const pgId = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const wsId = JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').workspace_id;
        const r = await fetch('/api/v1/pages', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ workspace_id: wsId, title: 'Masthead Showcase' }),
        });
        return (await r.json()).page.id;
      });

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pgId}`, { waitUntil: 'networkidle' });
      const hdr = page.locator('#page-header');
      await expect(hdr).not.toHaveClass(/page-masthead/);
      await expect(page.locator('#btn-page-cover')).toContainText('Add cover');

      // 1. Add dark color cover ("prussian") and audit contrast.
      await page.click('#btn-page-cover');
      await expect(page.locator('#cover-picker')).toBeVisible();
      await page.click('#cover-picker .cover-swatch[data-kind="color"][data-val="prussian"]');
      await expect(hdr).toHaveClass(/page-masthead/);
      await expect(hdr).not.toHaveClass(/is-light/);
      await expect(hdr).toHaveAttribute('data-cover-value', 'prussian');
      await expectNoA11yViolations(page, '#page-header');

      // 1b. Switch to Warm Ochre while picker stays open: earlier color swatches must retain
      // distinct preview backgrounds (no header cascade bleed) and zero ::after scrim overlay.
      await page.click('#cover-picker .cover-swatch[data-kind="color"][data-val="ochre"]');
      await expect(hdr).toHaveAttribute('data-cover-value', 'ochre');
      const swatchAudit = await page.evaluate(() => {
        const bgOf = (val) => getComputedStyle(document.querySelector(`#cover-picker .cover-swatch[data-val="${val}"] > .masthead-bg`)).backgroundImage;
        const afterOf = (sel) => getComputedStyle(document.querySelector(sel), '::after').content;
        const headerBg = getComputedStyle(document.getElementById('page-cover-bg')).backgroundImage;
        return {
          ochreBg: bgOf('ochre'),
          prussianBg: bgOf('prussian'),
          terracottaBg: bgOf('terracotta'),
          sageBg: bgOf('sage'),
          swatchAfter: afterOf('#cover-picker .cover-swatch[data-val="prussian"] > .masthead-bg'),
          headerAfter: afterOf('#page-cover-bg'),
          headerBg,
        };
      });
      expect(swatchAudit.headerBg).toBe(swatchAudit.ochreBg);
      expect(swatchAudit.prussianBg).not.toBe(swatchAudit.ochreBg);
      expect(swatchAudit.terracottaBg).not.toBe(swatchAudit.ochreBg);
      expect(swatchAudit.sageBg).not.toBe(swatchAudit.ochreBg);
      expect(swatchAudit.swatchAfter).toBe('none');
      expect(swatchAudit.headerAfter).not.toBe('none');

      // 2. Switch to light paper pattern ("linen") and verify is-light class + contrast.
      await page.click('#cover-picker [data-tab="patterns"]');
      await page.click('#cover-picker .cover-swatch[data-kind="pattern"][data-val="linen"]');
      await expect(hdr).toHaveClass(/page-masthead/);
      await expect(hdr).toHaveClass(/is-light/);
      await expect(hdr).toHaveAttribute('data-cover-value', 'linen');
      await expectNoA11yViolations(page, '#page-header');

      // 3. Upload local PNG cover and adjust vertical focal position -> verify reload persistence.
      await page.click('#cover-picker [data-tab="upload"]');
      const pngBytes = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');
      await page.setInputFiles('#cover-upload-file', { name: 'cover.png', mimeType: 'image/png', buffer: pngBytes });
      await expect(hdr).toHaveAttribute('data-cover-kind', 'image');
      await expect(page.locator('#page-cover-img')).toBeVisible();
      await expect.poll(() => page.evaluate(() => {
        const im = document.getElementById('page-cover-img');
        return Boolean(im && im.complete && im.naturalWidth > 0);
      })).toBe(true);

      await page.click('#btn-cover-repos');
      await expect(page.locator('#cover-repos-bar')).toBeVisible();
      await page.fill('#cover-focal-range', '25');
      await page.dispatchEvent('#cover-focal-range', 'input');
      await page.click('#btn-cover-repos-done');

      await page.reload({ waitUntil: 'networkidle' });
      await expect(hdr).toHaveAttribute('data-cover-kind', 'image');
      await expect(hdr).toHaveAttribute('data-cover-focal', '25');
      await expect.poll(() => page.evaluate(() => {
        const im = document.getElementById('page-cover-img');
        return Boolean(im && im.complete && im.naturalWidth > 0);
      })).toBe(true);

      // 4. Publish page and verify chrome-free /pub/ renders the Editorial Masthead with signed image.
      const pubUrl = await page.evaluate(async (id) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const r = await fetch(`/api/v1/pages/${encodeURIComponent(id)}/share`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ published: true }),
        });
        return (await r.json()).publish.url;
      }, pgId);
      const pubPage = await pubContext.newPage();
      await pubPage.goto(pubUrl, { waitUntil: 'networkidle' });
      await expect(pubPage.locator('header.page-header.page-masthead')).toHaveAttribute('data-cover-kind', 'image');
      await expect.poll(() => pubPage.evaluate(() => {
        const im = document.querySelector('img.masthead-img');
        return Boolean(im && im.complete && im.naturalWidth > 0);
      })).toBe(true);

      // 5. Remove cover and verify persistence across reload.
      await page.click('#btn-cover-remove');
      await expect(hdr).not.toHaveClass(/page-masthead/);
      await page.reload({ waitUntil: 'networkidle' });
      await expect(hdr).not.toHaveClass(/page-masthead/);

      await monitor.assertClean('S16');
    } finally {
      await pubContext.close();
      await context.close();
    }
  });

  test('S17: Full page icon emoji picker prioritizes Objects & Places, search, selection, and clear', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const pgId = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const wsId = JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').workspace_id;
        const r = await fetch('/api/v1/pages', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ workspace_id: wsId, title: 'Emoji Picker Page' }),
        });
        return (await r.json()).page.id;
      });

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pgId}`, { waitUntil: 'networkidle' });
      await page.click('#page-icon-btn');

      const picker = page.locator('#page-icon-picker');
      await expect(picker).toBeVisible();
      await expect(picker.locator('.emoji-tab.is-active')).toHaveAttribute('data-emoji-cat', 'objects');

      const tabLayout = await page.evaluate(() => {
        const tabs = document.querySelector('#page-icon-picker .emoji-tabs');
        const activeTab = document.querySelector('#page-icon-picker .emoji-tab.is-active');
        const tabsRect = tabs.getBoundingClientRect();
        const tabRect = activeTab.getBoundingClientRect();
        return {
          tabsHeight: tabsRect.height,
          tabHeight: tabRect.height,
          scrollHeight: tabs.scrollHeight,
          clientHeight: tabs.clientHeight,
          tabTop: tabRect.top,
          tabsTop: tabsRect.top,
          tabBottom: tabRect.bottom,
          tabsBottom: tabsRect.bottom,
        };
      });
      expect(tabLayout.tabsHeight).toBeGreaterThanOrEqual(36);
      expect(tabLayout.tabHeight).toBeGreaterThanOrEqual(30);
      expect(tabLayout.scrollHeight).toBeLessThanOrEqual(tabLayout.clientHeight + 1);
      expect(tabLayout.tabTop).toBeGreaterThanOrEqual(tabLayout.tabsTop);
      expect(tabLayout.tabBottom).toBeLessThanOrEqual(tabLayout.tabsBottom + 1);

      await picker.locator('.emoji-search').fill('castle');
      const castleBtn = picker.locator('button[data-pick-icon="🏰"]');
      await expect(castleBtn).toBeVisible();
      await castleBtn.click();

      await expect(picker).toBeHidden();
      await expect(page.locator('#page-icon-btn')).toContainText('🏰');
      await expect(page.locator(`#sidebar [data-row-page-id="${pgId}"] .nav-icon`)).toContainText('🏰');

      // Reopen, clear icon, and confirm default SVG icon returns.
      await page.click('#page-icon-btn');
      await expect(picker).toBeVisible();
      await picker.locator('.emoji-clear').click();
      await expect(page.locator('#page-icon-btn svg')).toBeVisible();
      await expect(page.locator(`#sidebar [data-row-page-id="${pgId}"] .nav-icon svg`)).toBeVisible();

      await monitor.assertClean('S17');
    } finally {
      await context.close();
    }
  });

  test('S18: Unified grouped workspace switcher lists local workspaces directly, omits URL row, and uses gear icon', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await page.route('**/api/v1/remotes?probe=1', async (route) => {
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            remotes: [
              {
                id: 'rm_packden',
                name: 'Packden',
                server_url: 'https://metis.packden.us',
                workspaces: [
                  { id: 'rws_priv', slug: 'personal', name: 'Personal', kind: 'private', can_write: true },
                  { id: 'rws_shr', slug: 'shared', name: 'Shared', kind: 'shared', can_write: true },
                ],
              },
            ],
          }),
        });
      });

      await page.click('#ws-switcher');
      const menu = page.locator('#ws-menu');
      await expect(menu).toBeVisible();
      await expect(menu.locator('#remote-ws-list .ws-group-head')).toBeVisible();

      await expect(menu.locator('#ws-local-list .ws-group-title')).toHaveText('This device');
      await expect(menu.locator('#ws-local-list .ws-menu-item')).not.toHaveCount(0);
      await expect(menu.locator('#ws-local-list .ws-mini-av').first()).toBeVisible();

      await expect(menu.locator('#remote-ws-list .ws-group-title')).toHaveText('Packden');
      await expect(menu.locator('#remote-ws-list .ws-group-gear')).toHaveAttribute('href', /\/settings\/servers$/);
      await expect(menu.locator('#remote-ws-list .ws-group-gear svg')).toBeVisible();
      await expect(menu.locator('#remote-ws-list a.ws-menu-item')).toHaveCount(2);

      const menuText = await menu.innerText();
      expect(menuText).not.toContain('metis.packden.us');
      expect(menuText).not.toContain('Local workspace');
      expect(menuText).not.toContain('Disconnect');

      // Close the workspace menu before the page-wide audit: while it is open it overlays
      // sidebar rows, and Alfa then treats those occluded (non-interactive) rows as
      // undersized targets, depending on how many workspaces earlier tests created.
      await page.keyboard.press('Escape');
      await expect(menu).toBeHidden();
      await expectNoA11yViolations(page, '#sidebar');
      await monitor.assertClean('S18');
    } finally {
      await context.close();
    }
  });
});
