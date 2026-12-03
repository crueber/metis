import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  captureScreenshot,
  expectNoA11yViolations,
  startMetisServer,
} from './helpers.mjs';

async function waitForRecipientEmailURL(server, page, recipientEmail, urlRegex, excludeURLs = new Set()) {
  const toRe = new RegExp(`^To:\\s*.*${recipientEmail.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`, 'im');
  const deadline = Date.now() + 8000;
  while (Date.now() < deadline) {
    const emails = server.getEmails();
    for (let i = emails.length - 1; i >= 0; i--) {
      if (!toRe.test(emails[i])) continue;
      const m = emails[i].match(urlRegex);
      if (m && !excludeURLs.has(m[0])) return m[0];
    }
    await page.waitForTimeout(100);
  }
  return null;
}

async function signupVerifyAndLoginUser(server, page, { name, email, password, excludeURLs = new Set() }) {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', name);
  await page.fill('#email', email);
  await page.fill('#password', password);
  await Promise.all([
    page.waitForURL(/\/login\?verify=sent/),
    page.click('button[type="submit"]'),
  ]);

  const verifyURL = await waitForRecipientEmailURL(
    server,
    page,
    email,
    /https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\<>]+/,
    excludeURLs
  );
  expect(verifyURL, `Expected verification URL for ${email} in local SMTP emails`).toBeTruthy();
  excludeURLs.add(verifyURL);

  await page.goto(verifyURL, { waitUntil: 'networkidle' });
  await expect(page.locator('.form-notice')).toContainText(/verified/i);
  await page.goto(`${server.baseURL}/login`, { waitUntil: 'networkidle' });
  await page.fill('#email', email);
  await page.fill('#password', password);
  await Promise.all([
    page.waitForURL(/\/w\/[^/]+\/home/),
    page.click('button[type="submit"]'),
  ]);
  const wsMatch = page.url().match(/\/w\/([^/]+)\/home/);
  expect(wsMatch).toBeTruthy();
  return { wsSlug: wsMatch[1], verifyURL };
}

test.describe('Metis E2E Usability & WCAG 2.2 AA Suite', () => {
  test('J1-J8 end-to-end onboarding, editor, database, comments, search, trash & share', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext({
      viewport: { width: 1280, height: 800 },
    });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      // =========================================================================
      // J1: Auth & Onboarding
      // =========================================================================
      await test.step('J1: Signup -> console mailer verify-email -> login -> Home tokens & layout', async () => {
        await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
        await page.fill('#name', 'Alice Tester');
        await page.fill('#email', 'alice@example.com');
        await page.fill('#password', 'correct-horse-battery-staple-1');
        await Promise.all([
          page.waitForURL(/\/login\?verify=sent/),
          page.click('button[type="submit"]'),
        ]);

        const verifyURL = await waitForRecipientEmailURL(
          server,
          page,
          'alice@example.com',
          /https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\<>]+/
        );
        expect(
          verifyURL,
          `Expected SMTP email for alice@example.com to contain /verify-email?token=... URL. Server logs:\n${server.getLogs()}`
        ).toBeTruthy();

        await page.goto(verifyURL, { waitUntil: 'networkidle' });
        await expect(page.locator('.form-notice')).toContainText(/verified/i);
        await page.click('a[href="/login"]');
        await page.waitForURL(/\/login/);

        await page.fill('#email', 'alice@example.com');
        await page.fill('#password', 'correct-horse-battery-staple-1');
        await Promise.all([
          page.waitForURL(/\/w\/[^/]+\/home/),
          page.click('button[type="submit"]'),
        ]);

        const wsMatch = page.url().match(/\/w\/([^/]+)\/home/);
        expect(wsMatch).toBeTruthy();

        // Assert Editorial Paper CSS loaded, tokens, sidebar 224px, topbar 38px
        const layout = await page.evaluate(() => {
          const html = document.documentElement;
          const bodyStyle = getComputedStyle(document.body);
          const sidebar = document.querySelector('#sidebar');
          const topbar = document.querySelector('.topbar');
          const h1 = document.querySelector('.home-h1');
          const rootStyle = getComputedStyle(html);
          return {
            theme: html.dataset.theme,
            bgCanvas: rootStyle.getPropertyValue('--bg-canvas').trim(),
            accent: rootStyle.getPropertyValue('--accent').trim(),
            bodyFont: bodyStyle.fontFamily,
            bodyBg: bodyStyle.backgroundColor,
            h1Font: h1 ? getComputedStyle(h1).fontFamily : '',
            sidebarWidth: sidebar ? sidebar.getBoundingClientRect().width : 0,
            topbarHeight: topbar ? topbar.getBoundingClientRect().height : 0,
          };
        });

        expect(layout.theme).toBe('light');
        expect(layout.bgCanvas.toUpperCase()).toBe('#FAF8F5');
        expect(layout.accent.toUpperCase()).toBe('#C25934');
        expect(layout.sidebarWidth).toBe(224);
        expect(layout.topbarHeight).toBe(38);
        expect(layout.bodyFont).toMatch(/Inter|sans-serif/i);
        expect(layout.h1Font).toMatch(/Newsreader|Georgia|serif/i);

        await captureScreenshot(page, '01-home-light.png', 'Home screen (Editorial Paper Light)');
        await expectNoA11yViolations(page, 'Home');
        await monitor.assertClean('J1');
      });

      const wsSlug = page.url().match(/\/w\/([^/]+)\/home/)[1];

      // =========================================================================
      // J2: Home, Theme & Sidebar
      // =========================================================================
      await test.step('J2: Theme toggle persistence, sidebar collapse persistence, Favorites & Recents', async () => {
        // Toggle Dark theme
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');

        // Toggle back to Light for remaining baseline checks (dark editor shot captured in J4)
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');

        // Collapse Favorites sidebar section & reload
        const favSection = page.locator('[data-collapsible="favorites"]');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          favSection.locator('.nav-section-header').click(),
        ]);
        await expect(favSection).toHaveClass(/collapsed/);
        await page.reload({ waitUntil: 'networkidle' });
        await expect(favSection).toHaveClass(/collapsed/);
        // Expand again
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          favSection.locator('.nav-section-header').click(),
        ]);

        // Visit welcome page and favorite it, then check Home Recents & Favorites cards
        const welcomeLink = page.locator('#sidebar .nav-item[data-page-id]').first();
        const welcomePageId = await welcomeLink.getAttribute('data-page-id');
        await welcomeLink.click();
        await page.waitForURL(new RegExp(`/w/${wsSlug}/p/${welcomePageId}`));

        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${welcomePageId}/state`) && r.request().method() === 'PATCH'),
          page.click('#btn-favorite-page'),
        ]);
        await expect(page.locator('#btn-favorite-page')).toHaveAttribute('aria-pressed', 'true');
        // Sidebar Favorites list updates immediately without navigating away
        const sidebarFavItem = page.locator(`[data-collapsible="favorites"] .nav-item[data-page-id="${welcomePageId}"]`);
        await expect(sidebarFavItem).toBeVisible();

        // Unfavorite and verify it disappears from sidebar Favorites immediately without navigating
        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${welcomePageId}/state`) && r.request().method() === 'PATCH'),
          page.click('#btn-favorite-page'),
        ]);
        await expect(page.locator('#btn-favorite-page')).toHaveAttribute('aria-pressed', 'false');
        await expect(sidebarFavItem).toHaveCount(0);
        await expect(page.locator('[data-collapsible="favorites"] .nav-empty')).toBeVisible();

        // Re-favorite for the Home Recents & Favorites cards check below
        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${welcomePageId}/state`) && r.request().method() === 'PATCH'),
          page.click('#btn-favorite-page'),
        ]);
        await expect(sidebarFavItem).toBeVisible();

        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
        await expect(page.locator(`.recent-card[href="/w/${wsSlug}/p/${welcomePageId}"]`)).toBeVisible();
        await expect(page.locator(`.fav-link-row[href="/w/${wsSlug}/p/${welcomePageId}"]`)).toBeVisible();
        await page.locator(`.fav-link-row[href="/w/${wsSlug}/p/${welcomePageId}"]`).click();
        await page.waitForURL(new RegExp(`/w/${wsSlug}/p/${welcomePageId}`));

        await monitor.assertClean('J2');
      });

      // =========================================================================
      // J3: Page Creation, Rename & Legacy Redirect
      // =========================================================================
      let testPageId;
      await test.step('J3: Create page via sidebar (+), rename inline H1, verify persistence & /p/<old-slug> redirect', async () => {
        const beforeUrl = page.url();
        await Promise.all([
          page.waitForURL((u) => u.pathname.includes(`/w/${wsSlug}/p/`) && u.href !== beforeUrl),
          page.click('#btn-new-page'),
        ]);
        testPageId = page.url().match(/\/p\/([^/?#]+)/)[1];

        const h1 = page.locator('#page-title-h1[contenteditable]');
        await expect(h1).toBeVisible();
        const initialTitle = (await h1.textContent()).trim();
        expect(initialTitle).toBe('Untitled');

        await h1.click();
        await page.keyboard.press('Meta+a');
        await page.keyboard.press('Control+a');
        await h1.fill('Architecture Notes');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${testPageId}`) && r.request().method() === 'PATCH'),
          h1.press('Enter'),
        ]);

        await expect(page.locator('#breadcrumbs .crumb-current')).toHaveText('Architecture Notes');
        await expect(page.locator(`#sidebar .nav-item[data-page-id="${testPageId}"] .nav-label`)).toHaveText('Architecture Notes');
        await expect(page).toHaveTitle(/Architecture Notes — Metis/);

        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('#page-title-h1')).toHaveText('Architecture Notes');

        // Check legacy /p/<old-slug> redirect (slug before rename was 'untitled')
        const resp = await page.goto(`${server.baseURL}/p/untitled`, { waitUntil: 'networkidle' });
        expect(resp.status()).toBe(200);
        expect(page.url()).toContain(`/w/${wsSlug}/p/${testPageId}`);

        await monitor.assertClean('J3');
      });

      // =========================================================================
      // J4: Real Interactive Block Editing
      // =========================================================================
      await test.step('J4: Slash menu & add-block -> Heading, Paragraph, To-do, Callout, Code -> edit, check, copy, persist', async () => {
        // 1) Try opening slash menu via Add block button -> insert Paragraph first
        await page.click('#slash-trigger');
        await expect(page.locator('#slash-popover')).toBeVisible();
        await page.click('#slash-opt-paragraph');
        await page.waitForTimeout(100);

        const firstBlockEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').first();
        await firstBlockEd.click();
        // Type '/' in empty paragraph to test slash menu trigger via keyboard!
        await page.keyboard.type('/');
        await expect(page.locator('#slash-popover')).toBeVisible();
        // Filter / select Heading 2
        await page.click('#slash-opt-h2');
        await page.keyboard.type('System Overview');

        // Press Enter to create paragraph below heading
        await page.keyboard.press('Enter');
        await page.keyboard.type('Metis stores all notes locally in SQLite WAL with searchable FTS5.');

        // Insert To-do via slash trigger
        await page.click('#slash-trigger');
        await page.click('#slash-opt-todo');
        await page.keyboard.type('Verify E2E persistence');

        // Toggle To-do checkbox
        const todoCb = page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox').first();
        await todoCb.click();
        await expect(todoCb).toBeChecked();

        // Insert Callout via slash trigger
        await page.click('#slash-trigger');
        await page.click('#slash-opt-callout');
        await page.keyboard.type('Important design constraint');

        // Insert Code block via slash trigger
        await page.click('#slash-trigger');
        await page.click('#slash-opt-code');
        await page.keyboard.type('SELECT count(*) FROM block;');

        // Click Code Copy button
        const copyBtn = page.locator('#page-blocks .block[data-block-type="code"] [data-action="copy-code"]').first();
        await copyBtn.click();

        // Wait for version pill to reach 'synced'
        await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10000 });

        await captureScreenshot(page, '02-editor-light.png', 'Page Editor (Light)');
        await expectNoA11yViolations(page, 'Page Editor');

        // Also capture Warm Dark editor screenshot
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
        await captureScreenshot(page, '03-editor-dark.png', 'Page Editor (Warm Dark)');
        await expectNoA11yViolations(page, 'Page Editor (Warm Dark)');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          page.click('#toggle-theme'),
        ]);

        // Reload and assert ALL blocks, text, and checked state persisted!
        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toContainText('System Overview');
        await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]').first()).toContainText('SQLite WAL with searchable FTS5');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toContainText('Verify E2E persistence');
        await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox').first()).toBeChecked();
        await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toContainText('Important design constraint');
        await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toContainText('SELECT count(*) FROM block;');

        await monitor.assertClean('J4');
      });

      // =========================================================================
      // J5: Embedded Database Views
      // =========================================================================
      await test.step('J5: Collection / Embedded Database Views (Table/Board/List/Filter/Sort/Add Row/Edit/Row Detail)', async () => {
        // Look for any collection link in sidebar or Home Task Tracker link
        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
        const taskTrackerLink = page.locator('a:has-text("Open Task Tracker")');
        let dbPageUrl = null;
        if (await taskTrackerLink.count() > 0) {
          dbPageUrl = await taskTrackerLink.first().getAttribute('href');
        }
        expect(
          dbPageUrl,
          'No collection / Task Tracker exists in workspace and no UI/API route exists to create a collection!'
        ).toBeTruthy();

        await page.goto(`${server.baseURL}${dbPageUrl}`, { waitUntil: 'networkidle' });
        const dbSection = page.locator('[data-island="dbview"]').first();
        await expect(dbSection).toBeVisible();

        // Add row inline (+ New task) -> MET-###
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/rows') && r.request().method() === 'POST'),
          dbSection.locator('[data-db-add-row]').first().click(),
        ]);
        await expect(dbSection.locator('.task-id').first()).toContainText(/MET-\d+/);

        // Edit cell inline
        const cell = dbSection.locator('.db-cell-editable').first();
        await cell.click();
        await page.keyboard.press('Control+a');
        await cell.fill('Ship E2E test suite');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/values') && r.request().method() === 'PATCH'),
          cell.press('Enter'),
        ]);

        // Switch Table -> Board (3 status columns + counts)
        await dbSection.locator('.view-tab[data-db-view-kind="board"]').click();
        const cols = dbSection.locator('.board-col');
        await expect(cols).toHaveCount(3);
        await expect(dbSection.locator('.board-count')).toHaveCount(3);
        await captureScreenshot(page, '04-board-view.png', 'Database Board View');

        // Switch Board -> List
        await dbSection.locator('.view-tab[data-db-view-kind="list"]').click();
        await expect(dbSection.locator('.db-list')).toBeVisible();

        // Cycle Filter All -> Active -> Done -> All
        const filterBtn = dbSection.locator('[data-db-filter]');
        await expect(filterBtn).toContainText('Filter: All');
        await filterBtn.click();
        await expect(filterBtn).toContainText('Filter: Active');
        await filterBtn.click();
        await expect(filterBtn).toContainText('Filter: Done');
        await filterBtn.click();
        await expect(filterBtn).toContainText('Filter: All');

        // Cycle Sort
        const sortBtn = dbSection.locator('[data-db-sort]');
        await sortBtn.click();
        await expect(sortBtn).toContainText('Sort: Status');

        // Click row title in List view to open Row detail page
        await Promise.all([
          page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
          dbSection.locator('.db-list-row .task-title-cell').first().click(),
        ]);
        await expect(page.locator('.row-props-card')).toBeVisible();
        await page.reload({ waitUntil: 'networkidle' });
        await expect(page.locator('#page-title-h1')).toHaveText('Ship E2E test suite');

        await monitor.assertClean('J5');
      });

      // =========================================================================
      // J6: Comments & Backlinks Drawer
      // =========================================================================
      await test.step('J6: Comments drawer -> post thread -> count increments -> Resolve -> Reopen -> Backlinks tab', async () => {
        await page.goto(`${server.baseURL}/w/${wsSlug}/p/${testPageId}`, { waitUntil: 'networkidle' });
        const countEl = page.locator('#topbar-comment-count');
        const beforeCount = Number(await countEl.textContent());

        await page.click('#toggle-drawer');
        await expect(page.locator('#right-drawer')).not.toHaveClass(/hidden/);

        await page.fill('#comment-reply-input', 'Please review the SQLite WAL section.');
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
          page.click('#comment-reply-submit'),
        ]);
        await expect(countEl).toHaveText(String(beforeCount + 1));

        const resolveBtn = page.locator('[data-thread-resolve]').first();
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/threads/') && r.request().method() === 'PATCH'),
          resolveBtn.click(),
        ]);
        await expect(page.locator('.thread-group').first()).toHaveClass(/is-resolved/);
        await expect(resolveBtn).toHaveText('Reopen');
        await expect(countEl).toHaveText(String(beforeCount));

        // Switch to Backlinks tab
        await page.click('.drawer-tab[data-drawer-tab="backlinks"]');
        await expect(page.locator('#drawer-panel-backlinks')).not.toHaveClass(/hidden/);

        await monitor.assertClean('J6');
      });

      // =========================================================================
      // J7: Quick Find (Ctrl+K / Meta+K)
      // =========================================================================
      await test.step('J7: Quick Find Ctrl+K -> body-only search -> <mark> & latency -> filter chip -> ArrowDown+Enter -> Esc', async () => {
        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
        await page.keyboard.press('Control+k');
        const modal = page.locator('#quickfind-modal');
        await expect(modal).toBeVisible();

        await page.fill('#qf-input', 'FTS5');
        await expect(page.locator('#qf-results mark.kw').first()).toBeVisible();
        await expect(page.locator('#qf-latency')).toContainText(/SQLite FTS5 · \d+ms/);

        // Toggle filter chip ("Title only")
        const titleChip = page.locator('.filter-chip[data-chip="title"]');
        await titleChip.click();
        await expect(titleChip).toHaveAttribute('aria-pressed', 'true');
        await titleChip.click();
        await expect(page.locator('#qf-results mark.kw').first()).toBeVisible();

        // Esc closes without navigating
        await page.keyboard.press('Escape');
        await expect(modal).not.toBeVisible();
        expect(page.url()).toContain(`/w/${wsSlug}/home`);

        // Reopen, ArrowDown + Enter opens page
        await page.keyboard.press('Control+k');
        await page.fill('#qf-input', 'FTS5');
        await expect(page.locator('#qf-results .qf-result').first()).toBeVisible();
        await page.keyboard.press('ArrowDown');
        await Promise.all([
          page.waitForURL(new RegExp(`/w/${wsSlug}/p/${testPageId}`)),
          page.keyboard.press('Enter'),
        ]);

        // Also scan /w/<ws>/search with Alfa
        await page.goto(`${server.baseURL}/w/${wsSlug}/search?q=FTS5`, { waitUntil: 'networkidle' });
        await expectNoA11yViolations(page, 'Search');
        await monitor.assertClean('J7');
      });

      // =========================================================================
      // J8: Share & Public Page Isolation
      // =========================================================================
      await test.step('J8: Share dialog -> Publish -> clean logged-out context 200 OK & zero app chrome -> Unpublish -> 404', async () => {
        await page.goto(`${server.baseURL}/w/${wsSlug}/p/${testPageId}`, { waitUntil: 'networkidle' });
        await page.click('#open-share');
        const shareModal = page.locator('#share-modal');
        await expect(shareModal).toBeVisible();

        await shareModal.locator('[data-share-tab="publish"]').click();
        await Promise.all([
          page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${testPageId}/share`) && r.request().method() === 'PATCH'),
          shareModal.locator('#pub-toggle').click(),
        ]);
        await expect(shareModal.locator('#pub-toggle')).toHaveAttribute('aria-checked', 'true');
        const pubUrl = (await shareModal.locator('#pub-url-field').textContent()).trim();
        expect(pubUrl).toMatch(/\/pub\/.+/);

        // Open in clean logged-out browser context
        const pubContext = await browser.newContext({ viewport: { width: 1280, height: 800 } });
        const pubPage = await pubContext.newPage();
        const pubMonitor = await attachStrictMonitors(pubPage);
        try {
          const res = await pubPage.goto(pubUrl, { waitUntil: 'networkidle' });
          expect(res.status()).toBe(200);
          await expect(pubPage.locator('.public-canvas')).toContainText('Architecture Notes');
          await expect(pubPage.locator('.public-canvas')).toContainText('SQLite WAL with searchable FTS5');

          // ZERO sidebar / topbar / comments / member info / editor JS
          await expect(pubPage.locator('#sidebar')).toHaveCount(0);
          await expect(pubPage.locator('.topbar')).toHaveCount(0);
          await expect(pubPage.locator('#right-drawer')).toHaveCount(0);
          await expect(pubPage.locator('script[src*="editor.js"]')).toHaveCount(0);
          await expect(pubPage.locator('script[src*="chrome.js"]')).toHaveCount(0);

          await expectNoA11yViolations(pubPage, 'Public Page');
          await pubMonitor.assertClean('J8-public');

          // Unpublish
          await Promise.all([
            page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${testPageId}/share`) && r.request().method() === 'PATCH'),
            shareModal.locator('#pub-toggle').click(),
          ]);
          await shareModal.locator('#done-share').click();
        } finally {
          await pubContext.close();
        }

        // Fresh logged-out context (no browser HTTP cache from pre-unpublish 60s max-age) gets 404
        const pubContext2 = await browser.newContext({ viewport: { width: 1280, height: 800 } });
        const pubPage2 = await pubContext2.newPage();
        const pubMonitor2 = await attachStrictMonitors(pubPage2);
        try {
          pubMonitor2.allowOnce((ev) => ev.type === 'http' && ev.status === 404 && ev.url.includes('/pub/'));
          const res404 = await pubPage2.goto(pubUrl, { waitUntil: 'networkidle' });
          expect(res404.status()).toBe(404);
        } finally {
          await pubContext2.close();
        }
        await monitor.assertClean('J8');
      });
    } finally {
      await context.close();
      await server.stop();
    }
  });

  // =========================================================================
  // J9: Invite, recipient-scoped verification & Inbox WCAG 2.2 AA (isolated)
  // =========================================================================
  test('J9: Invite second user, verify by recipient, mention Alice & audit Inbox WCAG 2.2 AA', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    const seenVerifyURLs = new Set();

    try {
      const { wsSlug } = await signupVerifyAndLoginUser(server, page, {
        name: 'Alice Tester',
        email: 'alice@example.com',
        password: 'correct-horse-battery-staple-1',
        excludeURLs: seenVerifyURLs,
      });

      // 1) Alice invites Bob via Settings -> Members
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/members`, { waitUntil: 'networkidle' });
      await page.fill('#invite_email', 'bob@example.com');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/settings/members') && r.request().method() === 'POST'),
        page.click('form:has(#invite_email) button[type="submit"]'),
      ]);
      await expect(page.locator('.form-notice')).toBeVisible();

      const inviteURL = await waitForRecipientEmailURL(
        server,
        page,
        'bob@example.com',
        /https?:\/\/127\.0\.0\.1:\d+\/invites\/[^\s"\\<>]+/
      );
      expect(inviteURL, 'Expected invite URL for bob@example.com in local SMTP emails').toBeTruthy();

      // 2) Bob signs up, verifies using Bob's recipient-scoped email, logs in, asserts accept form, accepts invite, and @mentions Alice
      const bobContext = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const bobPage = await bobContext.newPage();
      const bobMonitor = await attachStrictMonitors(bobPage);
      try {
        await signupVerifyAndLoginUser(server, bobPage, {
          name: 'Bob Collaborator',
          email: 'bob@example.com',
          password: 'correct-horse-battery-staple-2',
          excludeURLs: seenVerifyURLs,
        });

        await bobPage.goto(inviteURL, { waitUntil: 'networkidle' });
        const acceptBtn = bobPage.locator('form[action*="/invites/"] button[type="submit"]');
        await expect(acceptBtn, 'Expected invite accept submit button (not NeedsVerify branch)').toBeVisible();
        await Promise.all([
          bobPage.waitForURL(new RegExp(`/w/${wsSlug}/`)),
          acceptBtn.click(),
        ]);

        // Bob opens the shared "Welcome to Personal" page and @mentions Alice
        await bobPage.locator('#sidebar .nav-item[data-page-id]').filter({ hasText: 'Welcome to Personal' }).first().click();
        await bobPage.waitForURL(new RegExp(`/w/${wsSlug}/p/`));
        await bobPage.click('#slash-trigger');
        await bobPage.click('#slash-opt-paragraph');
        await bobPage.keyboard.type('Ping @');
        await expect(bobPage.locator('#mention-popover')).toBeVisible();
        await bobPage.locator('#mention-popover [data-mention-id]').filter({ hasText: 'Alice' }).first().click();
        await expect(bobPage.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10000 });
        await bobMonitor.assertClean('J9-bob');
      } finally {
        await bobContext.close();
      }

      // 3) Alice opens Inbox and tests filter tabs, select item, mark read/unread, mark all read + Alfa
      await page.goto(`${server.baseURL}/w/${wsSlug}/inbox`, { waitUntil: 'networkidle' });
      await expect(page.locator('[data-inbox-filter="all"]')).toBeVisible();
      await expect(page.locator('[data-inbox-filter="unread"]')).toBeVisible();
      await expect(page.locator('[data-inbox-filter="mentions"]')).toBeVisible();

      await expect(page.locator('.notif-item').first()).toBeVisible();
      await page.locator('.notif-item .notif-row-link').first().click();
      await expect(page.locator('#preview-toggle-read')).toBeVisible();

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/notifications/') && r.request().method() === 'PATCH'),
        page.click('#preview-toggle-read'),
      ]);
      await expect(page.locator('#preview-toggle-read')).toHaveText('Mark unread');

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/notifications/') && r.request().method() === 'PATCH'),
        page.click('#preview-toggle-read'),
      ]);
      await expect(page.locator('#preview-toggle-read')).toHaveText('Mark as read');

      await page.click('[data-inbox-filter="mentions"]');
      await expect(page.locator('.notif-item').first()).toBeVisible();
      await page.click('[data-inbox-filter="unread"]');
      await expect(page.locator('.notif-item').first()).toBeVisible();
      await page.click('[data-inbox-filter="all"]');

      await captureScreenshot(page, '05-inbox.png', 'Inbox two-pane view');
      await expectNoA11yViolations(page, 'Inbox');

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/notifications/read-all') && r.request().method() === 'POST'),
        page.click('#mark-all-read-btn'),
      ]);
      await expect(page.locator('#inbox-tab-unread-count')).toHaveText('0');

      await monitor.assertClean('J9');
    } finally {
      await context.close();
      await server.stop();
    }
  });

  // =========================================================================
  // J10: Settings, Responsive (<=1024px) & WCAG 2.2 AA (isolated)
  // =========================================================================
  test('J10: Settings navigation, <=1024px responsive drawer + Esc, WCAG 2.2 AA', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const { wsSlug } = await signupVerifyAndLoginUser(server, page, {
        name: 'Alice Settings',
        email: 'alice-settings@example.com',
        password: 'correct-horse-battery-staple-3',
      });

      await page.goto(`${server.baseURL}/w/${wsSlug}/settings`, { waitUntil: 'networkidle' });
      await expect(page).toHaveURL(new RegExp(`/w/${wsSlug}/settings/account`));
      await expectNoA11yViolations(page, 'Settings Account');

      await page.click(`a[href="/w/${wsSlug}/settings/workspace"]`);
      await page.waitForURL(new RegExp(`/w/${wsSlug}/settings/workspace`));
      await expectNoA11yViolations(page, 'Settings Workspace');

      await page.click(`a[href="/w/${wsSlug}/settings/members"]`);
      await page.waitForURL(new RegExp(`/w/${wsSlug}/settings/members`));
      await expectNoA11yViolations(page, 'Settings Members');

      await expect(page.locator(`a[href="/w/${wsSlug}/settings/teamspaces"]`)).toHaveCount(0);
      await page.click(`a[href="/w/${wsSlug}/settings/mcp"]`);
      await page.waitForURL(new RegExp(`/w/${wsSlug}/settings/mcp`));
      await expectNoA11yViolations(page, 'Settings MCP');

      // Responsive <= 1024px (900x720)
      await page.setViewportSize({ width: 900, height: 720 });
      await expect(async () => {
        const sidebarBoxClosed = await page.locator('#sidebar').boundingBox();
        expect(sidebarBoxClosed.x + sidebarBoxClosed.width).toBeLessThanOrEqual(0);
      }).toPass();

      await page.click('#mobile-menu-btn');
      await expect(page.locator('#sidebar')).toHaveClass(/mobile-open/);
      await expect(async () => {
        const sidebarBoxOpen = await page.locator('#sidebar').boundingBox();
        expect(sidebarBoxOpen.x).toBeGreaterThanOrEqual(0);
      }).toPass();

      await page.keyboard.press('Escape');
      await expect(page.locator('#sidebar')).not.toHaveClass(/mobile-open/);
      await expect(async () => {
        const sidebarBoxAfterEsc = await page.locator('#sidebar').boundingBox();
        expect(sidebarBoxAfterEsc.x + sidebarBoxAfterEsc.width).toBeLessThanOrEqual(0);
      }).toPass();

      await monitor.assertClean('J10');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
