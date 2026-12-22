import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Curated Multi-Theme System', () => {
  let server;
  let storageState;
  let wsSlug;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'themes-owner@example.com',
      name: 'Theme Explorer',
      groups: ['metis_admin'],
    });
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('Sidebar menu & Settings swatches persist curated themes and pass WCAG 2.2 AA', async ({ browser }) => {
    const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });

      const pickFromMenu = async (themeId, expectedTone) => {
        await page.locator('#toggle-theme-menu').click();
        const menu = page.locator('#theme-menu');
        await expect(menu).toBeVisible();
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
          menu.locator(`[data-pick-theme="${themeId}"]`).click(),
        ]);
        await expect(page.locator('html')).toHaveAttribute('data-theme', themeId);
        await expect(page.locator('html')).toHaveAttribute('data-theme-tone', expectedTone);
      };

      // Switch through papyrus, twilight, and blackout via sidebar menu + verify persistence on reload
      await pickFromMenu('papyrus', 'light');
      const papyrusBg = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--bg-canvas').trim());
      expect(papyrusBg.toLowerCase()).toBe('#ebe0c6');

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'papyrus');
      await expect(page.locator('html')).toHaveAttribute('data-theme-tone', 'light');

      // Quick toggle from a light custom theme jumps cleanly to dark tone
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        page.locator('#toggle-theme').click(),
      ]);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
      await expect(page.locator('html')).toHaveAttribute('data-theme-tone', 'dark');

      await pickFromMenu('twilight', 'dark');
      await pickFromMenu('blackout', 'dark');
      const blackoutBg = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--bg-canvas').trim());
      expect(blackoutBg.toLowerCase()).toBe('#000000');

      // Settings -> Account swatch grid & select live preview + form submit
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/account`, { waitUntil: 'networkidle' });
      await expect(page.locator('#pref_theme')).toHaveValue('blackout');
      await expectNoA11yViolations(page, 'Settings-Account-Blackout');

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        page.locator('.theme-swatch-card[data-pick-theme="papyrus"]').click(),
      ]);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'papyrus');
      await expect(page.locator('#pref_theme')).toHaveValue('papyrus');
      await expectNoA11yViolations(page, 'Settings-Account-Papyrus');

      // Test form save via select with a dark theme ('ash')
      await page.locator('#pref_theme').selectOption('ash');
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'ash');
      await Promise.all([
        page.waitForNavigation({ waitUntil: 'networkidle' }),
        page.locator('form[action*="/settings/appearance"] button[type="submit"]').click(),
      ]);
      await expect(page.locator('html')).toHaveAttribute('data-theme', 'ash');
      await expect(page.locator('html')).toHaveAttribute('data-theme-tone', 'dark');

      // Audit WCAG 2.2 AA on workspace home across representative curated themes
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      for (const [th, tone] of [
        ['dusk', 'light'],
        ['sage', 'light'],
        ['rose', 'light'],
        ['twilight', 'dark'],
        ['forest', 'dark'],
        ['midnight', 'dark'],
        ['blackout', 'dark'],
        ['papyrus', 'light'],
      ]) {
        await pickFromMenu(th, tone);
        await expectNoA11yViolations(page, `Home-Theme-${th}`);
      }

      await monitor.assertClean('Themes-WCAG-And-Persistence');
    } finally {
      await context.close();
    }
  });
});
