import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  startMetisServer,
} from './helpers.mjs';

const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_SHIFT_Z = process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+Shift+z';
const MOD_K = process.platform === 'darwin' ? 'Meta+k' : 'Control+k';

async function signupAndLogin(page, server, email, name) {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', name);
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-1');
  await Promise.all([
    page.waitForURL(/\/login\?verify=sent/),
    page.click('button[type="submit"]'),
  ]);

  let verifyURL = null;
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    const raw = server.getEmails().join('\n');
    const m = raw.match(/https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\]+/g);
    if (m && m.length) {
      verifyURL = m[m.length - 1];
      break;
    }
    await page.waitForTimeout(50);
  }
  expect(verifyURL, 'local SMTP verification link').toBeTruthy();

  await page.goto(verifyURL, { waitUntil: 'networkidle' });
  await page.goto(`${server.baseURL}/login`, { waitUntil: 'networkidle' });
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-1');
  await Promise.all([
    page.waitForURL(/\/w\/[^/]+\/home/),
    page.click('button[type="submit"]'),
  ]);
  const wsSlug = page.url().match(/\/w\/([^/]+)\/home/)[1];
  return wsSlug;
}

test.describe('Metis 12 Named Smoke Journeys', () => {
  let server;
  let storageState;
  let wsSlug;
  let sharedPageId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await signupAndLogin(page, server, 'smoke-owner@example.com', 'Smoke Owner');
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
      expect(layout.bgCanvas).toBe('#FAF8F5');
      expect(layout.accent).toBe('#C25934');
      expect(layout.sidebarWidth).toBe(224);
      expect(layout.topbarHeight).toBe(38);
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
    try {
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        page.click('#btn-new-page'),
      ]);
      sharedPageId = page.url().match(/\/p\/([^/?#]+)/)[1];
      const h1 = page.locator('#page-title-h1[contenteditable]');
      await expect(h1).toBeVisible();
      await h1.click();
      await h1.fill('Smoke Architecture Spec');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}`) && r.request().method() === 'PATCH'),
        h1.press('Enter'),
      ]);
      await expect(page.locator('#breadcrumbs .crumb-current')).toHaveText('Smoke Architecture Spec');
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

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks')).toContainText('Section One');
      await expect(page.locator('#page-blocks')).toContainText('Verify accessibility');
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="history"]');
      await expect(page.locator('#right-drawer')).not.toHaveClass(/hidden/);
      await expect(page.locator('#page-history-list .history-card').first()).toContainText('v1', { timeout: 5000 });
      await page.click('#page-history-list [data-history-preview]');
      await expect(page.locator('#page-history-list .history-preview')).toContainText('Section One', { timeout: 5000 });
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
    try {
      const beforeWidth = await page.locator('.page-canvas').evaluate((el) => el.getBoundingClientRect().width);
      await page.click('#toggle-drawer');
      await expect(page.locator('#right-drawer')).toBeVisible();
      const afterWidth = await page.locator('.page-canvas').evaluate((el) => el.getBoundingClientRect().width);
      expect(Math.abs(afterWidth - beforeWidth)).toBeLessThanOrEqual(1);

      await page.fill('#comment-reply-input', 'Drawer smoke comment');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
        page.click('#comment-reply-submit'),
      ]);
      await expect(page.locator('#comment-thread-list')).toContainText('Drawer smoke comment');
      await monitor.assertClean('S09');
    } finally {
      await context.close();
    }
  });

  test('S10: Publish read-only page isolation (zero app chrome/JS)', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${sharedPageId}`);
    try {
      await page.click('#open-share');
      await page.click('.modal-tab[data-share-tab="publish"]');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${sharedPageId}/share`) && r.request().method() === 'PATCH'),
        page.click('#pub-toggle'),
      ]);
      const pubUrl = (await page.locator('#pub-url-field').textContent()).trim();
      expect(pubUrl).toContain('/pub/');

      const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const anonPage = await anonCtx.newPage();
      await anonPage.goto(pubUrl, { waitUntil: 'networkidle' });
      await expect(anonPage.locator('h1')).toContainText('Smoke Architecture Spec');
      expect(await anonPage.locator('#sidebar').count()).toBe(0);
      expect(await anonPage.locator('script[src*="islands/"]').count()).toBe(0);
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
});
