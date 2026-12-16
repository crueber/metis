import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const MOD_SLASH = process.platform === 'darwin' ? 'Meta+/' : 'Control+/';
const MOD_N = process.platform === 'darwin' ? 'Meta+n' : 'Control+n';
const MOD_SHIFT_N = process.platform === 'darwin' ? 'Meta+Shift+n' : 'Control+Shift+n';

test.describe('Keyboard Shortcuts & Cheat Sheet Modal', () => {
  let server;
  let storageState;
  let wsSlug;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'shortcuts-owner@example.com',
      name: 'Shortcuts Owner',
      groups: ['metis_admin'],
    });
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  async function openAuthedPage(browser, pathSuffix = `/w/${wsSlug}/home`, opts = {}) {
    const context = await browser.newContext({
      storageState,
      viewport: { width: 1280, height: 800 },
    });
    if (opts.platform) {
      const plat = opts.platform;
      await context.addInitScript((p) => {
        Object.defineProperty(navigator, 'platform', { get: () => p, configurable: true });
      }, plat);
    }
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}${pathSuffix}`, { waitUntil: 'networkidle' });
    await expect(page.locator('html')).toHaveAttribute('data-shortcuts-init', '1');
    return { context, page, monitor };
  }

  test('Mod+/, #btn-shortcuts, Escape focus restore, WCAG 2.2 AA, and metis:shortcut event', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const qfTrigger = page.locator('#open-quickfind');
      await qfTrigger.focus();
      await page.keyboard.press(MOD_SLASH);

      const modal = page.locator('#shortcuts-modal');
      await expect(modal).toBeVisible();
      await expect(modal).toContainText('Navigation & Pages');
      await expect(modal).toContainText('Blocks & Editing');
      await expect(modal).toContainText('Formatting');
      await expect(modal).toContainText('Lists, Code & Tables');
      await expect(modal).toContainText('Comments & Drawers');
      await expect(modal).toContainText('Diagrams & Whiteboards');

      await expectNoA11yViolations(page, 'Shortcuts-Modal');

      await page.keyboard.press('Escape');
      await expect(modal).toBeHidden();
      await expect(qfTrigger).toBeFocused();

      const btn = page.locator('#btn-shortcuts');
      await btn.click();
      await expect(modal).toBeVisible();

      await page.keyboard.press(MOD_SLASH);
      await expect(modal).toBeHidden();
      await expect(btn).toBeFocused();

      await page.evaluate(() => {
        window.dispatchEvent(new CustomEvent('metis:shortcut', { detail: { action: 'shortcuts' } }));
      });
      await expect(modal).toBeVisible();

      await page.click('#close-shortcuts-modal');
      await expect(modal).toBeHidden();

      await monitor.assertClean('Shortcuts-Modal');
    } finally {
      await context.close();
    }
  });

  test('OS-specific keybind rendering for MacIntel vs Linux x86_64 and Win32', async ({ browser }) => {
    const macCtx = await openAuthedPage(browser, `/w/${wsSlug}/home`, { platform: 'MacIntel' });
    try {
      const { page, monitor } = macCtx;
      await expect(page.locator('#open-quickfind .kbd')).toHaveText('⌘K');
      await expect(page.locator('#btn-shortcuts')).toHaveAttribute('title', 'Keyboard shortcuts (⌘/)');
      await page.click('#btn-shortcuts');
      const modal = page.locator('#shortcuts-modal');
      await expect(modal).toBeVisible();
      await expect(modal.locator('.shortcuts-os')).toHaveText('macOS');
      const txt = await modal.innerText();
      expect(txt).toContain('⌘');
      expect(txt).toContain('⇧');
      expect(txt).toContain('⌘/');
      await monitor.assertClean('Shortcuts-Mac');
    } finally {
      await macCtx.context.close();
    }

    for (const nonMacPlatform of ['Linux x86_64', 'Win32']) {
      const linCtx = await openAuthedPage(browser, `/w/${wsSlug}/home`, { platform: nonMacPlatform });
      try {
        const { page, monitor } = linCtx;
        await expect(page.locator('#open-quickfind .kbd')).toHaveText('Ctrl+K');
        await expect(page.locator('#btn-shortcuts')).toHaveAttribute('title', 'Keyboard shortcuts (Ctrl+/)');
        await page.click('#btn-shortcuts');
        const modal = page.locator('#shortcuts-modal');
        await expect(modal).toBeVisible();
        await expect(modal.locator('.shortcuts-os')).toHaveText('Windows / Linux');
        const txt = await modal.innerText();
        expect(txt).toContain('Ctrl');
        expect(txt).toContain('Shift');
        expect(txt).toContain('Ctrl/');
        await monitor.assertClean(`Shortcuts-${nonMacPlatform}`);
      } finally {
        await linCtx.context.close();
      }
    }
  });

  test('Mod+N creates current-level sibling and Mod+Shift+N creates top-level page', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const setup = await page.evaluate(async () => {
        const boot = JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}');
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const postJSON = async (u, body) => {
          const r = await fetch(u, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify(body),
          });
          if (!r.ok) throw new Error(`POST ${u} failed: ${r.status}`);
          return r.json();
        };
        const parent = (await postJSON('/api/v1/pages', { workspace_id: boot.workspace_id, title: 'Shortcut Parent' })).page;
        const child = (await postJSON('/api/v1/pages', {
          workspace_id: boot.workspace_id,
          parent_page_id: parent.id,
          title: 'Shortcut Child',
        })).page;
        return { parentId: parent.id, childId: child.id };
      });

      const childUrl = `${server.baseURL}/w/${wsSlug}/p/${setup.childId}`;
      await page.goto(childUrl, { waitUntil: 'networkidle' });
      await expect(page.locator('html')).toHaveAttribute('data-shortcuts-init', '1');

      const bootParentId = await page.evaluate(() => {
        return JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').page_parent_id || '';
      });
      expect(bootParentId).toBe(setup.parentId);

      // Focus page canvas/editor and press Mod+N -> sibling under parentId.
      const editable = page.locator('#page-blocks .block-editable, #page-title-h1').first();
      await editable.click();
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/(?!${setup.childId})`)),
        page.keyboard.press(MOD_N),
      ]);
      const siblingId = page.url().match(/\/p\/([^/?#]+)/)[1];
      const siblingParentId = await page.evaluate(() => {
        return JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').page_parent_id || '';
      });
      expect(siblingParentId).toBe(setup.parentId);
      await expect(page.locator(`#nav-branch-${setup.parentId} a.nav-item[data-page-id="${siblingId}"]`)).toBeVisible();

      // Navigate back to child page, press Mod+Shift+N -> top-level page.
      await page.goto(childUrl, { waitUntil: 'networkidle' });
      await expect(page.locator('html')).toHaveAttribute('data-shortcuts-init', '1');
      await page.locator('#page-blocks .block-editable, #page-title-h1').first().click();
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/(?!${setup.childId})`)),
        page.keyboard.press(MOD_SHIFT_N),
      ]);
      const rootId = page.url().match(/\/p\/([^/?#]+)/)[1];
      const rootParentId = await page.evaluate(() => {
        return JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').page_parent_id || '';
      });
      expect(rootParentId).toBe('');
      await expect(page.locator(`#tree-pages > .nav-row-wrap a.nav-item[data-page-id="${rootId}"]`)).toBeVisible();

      // On Home, Mod+N creates a top-level page.
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await expect(page.locator('html')).toHaveAttribute('data-shortcuts-init', '1');
      await page.locator('#main-content').focus();
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        page.keyboard.press(MOD_N),
      ]);
      const homeNewId = page.url().match(/\/p\/([^/?#]+)/)[1];
      const homeNewParentId = await page.evaluate(() => {
        return JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}').page_parent_id || '';
      });
      expect(homeNewParentId).toBe('');
      await expect(page.locator(`#tree-pages > .nav-row-wrap a.nav-item[data-page-id="${homeNewId}"]`)).toBeVisible();

      await monitor.assertClean('Shortcuts-NewPage');
    } finally {
      await context.close();
    }
  });
});
