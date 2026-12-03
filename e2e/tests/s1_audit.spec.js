import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  startMetisServer,
} from './helpers.mjs';

async function signupAndLogin(page, server, email, name) {
  const emailsBefore = server.getEmails().length;
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', name);
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-9');
  await Promise.all([
    page.waitForURL(/\/login\?verify=sent/),
    page.click('button[type="submit"]'),
  ]);

  let verifyURL = null;
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    const chunk = server.getEmails().slice(emailsBefore).join('\n');
    const m = chunk.match(/https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\]+/);
    if (m) {
      verifyURL = m[0];
      break;
    }
    await page.waitForTimeout(100);
  }
  expect(verifyURL, `Expected verify-email link for ${email}`).toBeTruthy();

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

test.describe('S1 Audit Verification Suite', () => {
  test('FE-01 root scale, FE-A1 focus rings, FE-02 no-JS read-only, FE-03 Quick Find slug, BE-01/BE-02 realtime sync & presence', async ({ browser }) => {
    const server = await startMetisServer();
    try {
      const ctx1 = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const page1 = await ctx1.newPage();
      const mon1 = await attachStrictMonitors(page1);

      const wsSlug = await signupAndLogin(page1, server, 's1-alice@example.com', 'Alice Audit');

      // Open the default Welcome page
      const welcomeLink = page1.locator('.sidebar .nav-item', { hasText: 'Welcome to Personal' }).first();
      await expect(welcomeLink).toBeVisible();
      await Promise.all([
        page1.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        welcomeLink.click(),
      ]);
      const pageUrl = page1.url();
      await expect(page1.locator('#page-title-h1[contenteditable="plaintext-only"]')).toBeVisible();

      // 1. FE-01: Root font scale (html 16px, body 14px, H1 25px, micro 10px)
      const scales = await page1.evaluate(() => {
        const micro = document.querySelector('.nav-section-header');
        return {
          html: getComputedStyle(document.documentElement).fontSize,
          body: getComputedStyle(document.body).fontSize,
          h1: getComputedStyle(document.getElementById('page-title-h1')).fontSize,
          micro: micro ? getComputedStyle(micro).fontSize : null,
        };
      });
      expect(scales.html).toBe('16px');
      expect(scales.body).toBe('14px');
      expect(scales.h1).toBe('25px');
      if (scales.micro) expect(scales.micro).toBe('10px');

      // 2. FE-A1: Visible focus ring on keyboard-focused editable surfaces (title & block text)
      await page1.locator('#page-title-h1').focus();
      await page1.keyboard.press('Tab');
      const firstEditable = page1.locator('#page-blocks .block-editable').first();
      await expect(firstEditable).toBeVisible();
      await firstEditable.type('Seeded paragraph for S1 audit');
      await expect(page1.locator('#page-version-pill')).toHaveText('Saved', { timeout: 6000 });
      await page1.locator('#page-title-h1').focus();
      await page1.keyboard.press('Tab');
      const focusedOutline = await page1.evaluate(() => {
        const el = document.activeElement;
        if (!el) return null;
        const st = getComputedStyle(el);
        return { cls: el.className, style: st.outlineStyle, width: st.outlineWidth };
      });
      expect(focusedOutline?.cls).toContain('block-editable');
      expect(focusedOutline?.style).not.toBe('none');
      expect(focusedOutline?.width).toBe('2px');

      // 3. FE-03: Quick Find omits teamspace In: chip, Move page modal lists Workspaces
      await expect(page1.locator('#move-page-dest optgroup[label="Workspaces"]')).toHaveCount(1);
      await expect(page1.locator('#move-page-modal')).not.toContainText(/teamspace/i);
      await page1.keyboard.press('Control+k');
      const modal = page1.locator('#quickfind-modal');
      await expect(modal).toBeVisible();
      await expect(modal.locator('.filter-chip[data-chip="in"]')).toHaveCount(0);
      await page1.fill('#qf-input', 'Welcome');
      await expect(modal.locator('#qf-results .qf-result').first()).toBeVisible();
      await page1.keyboard.press('Escape');
      await expect(modal).not.toBeVisible();

      // 4. FE-02: No-JS browser context renders strictly read-only with notice & hidden add-block + hidden DB controls
      await page1.locator('#slash-trigger').click();
      await page1.locator('#slash-opt-database').click();
      await expect(page1.locator('[data-island="dbview"]').first()).toBeVisible({ timeout: 6000 });
      await expect(page1.locator('#page-version-pill')).toHaveText('Saved', { timeout: 6000 });
      const cookies = await ctx1.cookies();
      const noJsCtx = await browser.newContext({ viewport: { width: 1280, height: 800 }, javaScriptEnabled: false });
      await noJsCtx.addCookies(cookies);
      const noJsPage = await noJsCtx.newPage();
      await noJsPage.goto(pageUrl, { waitUntil: 'domcontentloaded' });
      await expect(noJsPage.locator('noscript .form-notice')).toBeVisible();
      await expect(noJsPage.locator('noscript .form-notice')).toContainText('Read-only mode');
      expect(await noJsPage.locator('[contenteditable="plaintext-only"]').count()).toBe(0);
      await expect(noJsPage.locator('#slash-trigger')).not.toBeVisible();
      await expect(noJsPage.locator('.db-tools').first()).not.toBeVisible();
      await expect(noJsPage.locator('[data-db-add-row]').first()).not.toBeVisible();
      await noJsCtx.close();

      // 5. BE-01 & BE-02: Two-browser presence & realtime snapshot sync without b-undefined
      // Invite Bob to Alice's workspace via Settings -> Members, or directly open a 2nd user context
      const inviteLogsBefore = server.getLogs().length;
      const csrf = await page1.locator('meta[name="csrf-token"]').getAttribute('content');
      const wsId = await page1.evaluate(() => JSON.parse(document.getElementById('page-bootstrap').textContent).workspace_id);
      const invResp = await page1.request.post(`${server.baseURL}/api/v1/workspaces/${wsId}/invites`, {
        headers: { 'X-CSRF-Token': csrf, 'Content-Type': 'application/json', Origin: server.baseURL },
        data: { email: 's1-bob@example.com', role: 'member' },
      });
      expect(invResp.status()).toBe(201);
      const invData = await invResp.json();
      const inviteUrl = invData.invite_url;
      expect(inviteUrl).toBeTruthy();

      const ctx2 = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const page2 = await ctx2.newPage();
      const mon2 = await attachStrictMonitors(page2);
      await signupAndLogin(page2, server, 's1-bob@example.com', 'Bob Realtime');
      await page2.goto(inviteUrl, { waitUntil: 'networkidle' });
      await Promise.all([
        page2.waitForURL(new RegExp(`/w/${wsSlug}/`)),
        page2.click('button[type="submit"]'),
      ]);
      await page2.goto(pageUrl, { waitUntil: 'networkidle' });
      await expect(page2.locator('#page-title-h1[contenteditable="plaintext-only"]')).toBeVisible();

      // BE-02: Alice sees Bob in #topbar-presence-stack within 5s
      await expect(page1.locator('#topbar-presence-stack .avatar-dot[title="Bob Realtime"]')).toBeVisible({ timeout: 5000 });

      // BE-01: Bob inserts a new paragraph via editor, Alice receives live update with ZERO #b-undefined!
      await page2.locator('#slash-trigger').click();
      await page2.locator('#slash-opt-paragraph').click();
      const bobNewBlock = page2.locator('#page-blocks .block-editable').last();
      await bobNewBlock.type('Live synced from Bob');
      await expect(page2.locator('#page-version-pill')).toHaveText('Saved', { timeout: 6000 });

      await expect(page1.locator('#page-blocks')).toContainText('Live synced from Bob', { timeout: 6000 });
      expect(await page1.locator('#b-undefined, [data-block-id="undefined"]').count()).toBe(0);

      // BE-02: Bob closes browser -> Alice's presence stack removes Bob within 10s
      await ctx2.close();
      await expect(page1.locator('#topbar-presence-stack .avatar-dot[title="Bob Realtime"]')).toHaveCount(0, { timeout: 10000 });

      await expectNoA11yViolations(page1, 'S1 Audit Page');
      await mon1.assertClean('S1 Alice');
      await ctx1.close();
      void inviteLogsBefore;
      void mon2;
    } finally {
      await server.stop();
    }
  });
});
