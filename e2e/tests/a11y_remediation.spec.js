import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

test.describe('Accessibility Remediation Regression Suite', () => {
  let server;
  let storageState;
  let wsSlug;
  let wsId;
  let basePageId;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'a11y-owner@example.com',
      name: 'A11y Owner',
      groups: ['metis_admin'],
    });
    const created = await page.evaluate(async () => {
      const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
      const boot = JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}');
      const r = await fetch('/api/v1/pages', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
        body: JSON.stringify({ workspace_id: boot.workspace_id, title: 'A11y Remediation Base Page' }),
      });
      const data = await r.json();
      return { wsId: boot.workspace_id, pageId: data.page.id };
    });
    wsId = created.wsId;
    basePageId = created.pageId;
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  async function openAuthedPage(browser, pathSuffix = `/w/${wsSlug}/p/${basePageId}`, viewport = { width: 1280, height: 800 }) {
    const context = await browser.newContext({ storageState, viewport });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    await page.goto(`${server.baseURL}${pathSuffix}`, { waitUntil: 'networkidle' });
    return { context, page, monitor };
  }

  async function createPageViaAPI(page, title, parentPageId = null, targetWsId = wsId) {
    return page.evaluate(async ({ title, parentPageId, targetWsId }) => {
      const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
      const r = await fetch('/api/v1/pages', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
        body: JSON.stringify({
          workspace_id: targetWsId,
          title,
          ...(parentPageId ? { parent_page_id: parentPageId } : {}),
        }),
      });
      return (await r.json()).page;
    }, { title, parentPageId, targetWsId });
  }

  test('01: Skip link appears on first Tab and focuses #main-content on Enter', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await page.keyboard.press('Tab');
      const skipLink = page.locator('.skip-link');
      await expect(skipLink).toBeFocused();
      await expect(skipLink).toBeVisible();
      const box = await skipLink.boundingBox();
      expect(box && box.width > 40 && box.height >= 24 && box.y >= 0).toBe(true);

      await page.keyboard.press('Enter');
      await expect.poll(() => page.evaluate(() => document.activeElement?.id)).toBe('main-content');
      await monitor.assertClean('01-skip-link');
    } finally {
      await context.close();
    }
  });

  test('02: Mobile drawer inert, Tab isolation, modal semantics, and focus return', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${basePageId}`, { width: 390, height: 844 });
    try {
      const closedState = await page.evaluate(() => {
        const sb = document.getElementById('sidebar');
        return {
          inert: sb?.inert,
          ariaHidden: sb?.getAttribute('aria-hidden'),
          role: sb?.getAttribute('role'),
        };
      });
      expect(closedState.inert).toBe(true);
      expect(closedState.ariaHidden).toBe('true');

      for (let i = 0; i < 6; i++) {
        await page.keyboard.press('Tab');
        const insideSidebar = await page.evaluate(() => {
          const sb = document.getElementById('sidebar');
          return Boolean(sb && document.activeElement && sb.contains(document.activeElement));
        });
        expect(insideSidebar).toBe(false);
      }

      await page.click('#mobile-menu-btn');
      await expect(page.locator('#sidebar')).toHaveClass(/mobile-open/);
      const openState = await page.evaluate(() => {
        const sb = document.getElementById('sidebar');
        const mc = document.querySelector('.main-column');
        return {
          inert: sb?.inert,
          ariaHidden: sb?.getAttribute('aria-hidden'),
          role: sb?.getAttribute('role'),
          ariaModal: sb?.getAttribute('aria-modal'),
          mainColumnInert: mc?.inert,
          activeInSidebar: Boolean(sb && document.activeElement && sb.contains(document.activeElement)),
        };
      });
      expect(openState.inert).toBe(false);
      expect(openState.ariaHidden).toBeNull();
      expect(openState.role).toBe('dialog');
      expect(openState.ariaModal).toBe('true');
      expect(openState.mainColumnInert).toBe(true);
      expect(openState.activeInSidebar).toBe(true);

      await page.click('#sidebar-close-btn');
      await expect(page.locator('#sidebar')).not.toHaveClass(/mobile-open/);
      const afterClose = await page.evaluate(() => {
        const sb = document.getElementById('sidebar');
        const mc = document.querySelector('.main-column');
        return {
          inert: sb?.inert,
          ariaHidden: sb?.getAttribute('aria-hidden'),
          mainColumnInert: mc?.inert,
          activeId: document.activeElement?.id,
        };
      });
      expect(afterClose.inert).toBe(true);
      expect(afterClose.ariaHidden).toBe('true');
      expect(afterClose.mainColumnInert).toBe(false);
      expect(afterClose.activeId).toBe('mobile-menu-btn');

      await monitor.assertClean('02-mobile-drawer');
    } finally {
      await context.close();
    }
  });

  test('03: Scrollable dialogs at 200% text (32px root) in 640x400 viewport', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${basePageId}`, { width: 640, height: 400 });
    try {
      await page.evaluate(() => {
        document.documentElement.style.fontSize = '32px';
      });

      const verifyScrollableFooterAndClose = async (modalSel, btnSelectors, closeBtnSel) => {
        const modal = page.locator(modalSel);
        await expect(modal).toBeVisible();
        const metrics = await modal.evaluate((d) => ({
          scrollHeight: d.scrollHeight,
          clientHeight: d.clientHeight,
          rectH: d.getBoundingClientRect().height,
        }));
        expect(metrics.scrollHeight).toBeGreaterThanOrEqual(metrics.clientHeight);
        expect(metrics.rectH).toBeLessThanOrEqual(400);

        for (const sel of btnSelectors) {
          const btn = page.locator(sel);
          await btn.scrollIntoViewIfNeeded();
          await expect(btn).toBeVisible();
          const box = await btn.boundingBox();
          expect(box).toBeTruthy();
          expect(box.y).toBeGreaterThanOrEqual(0);
          expect(box.y + box.height).toBeLessThanOrEqual(401);
        }

        await page.locator(closeBtnSel).scrollIntoViewIfNeeded();
        await page.locator(closeBtnSel).click();
        await expect(modal).toBeHidden();
      };

      // 1. Share modal
      await page.click('#open-share');
      await verifyScrollableFooterAndClose('#share-modal', ['#copy-share-link', '#done-share'], '#done-share');

      // 2. Move / Copy modal
      await page.click('#page-menu-btn');
      await page.click('#page-menu [data-paction="move"]');
      await verifyScrollableFooterAndClose('#move-page-modal', ['#cancel-move-page', '#move-page-submit'], '#cancel-move-page');

      // 3. New Workspace modal
      await page.click('#mobile-menu-btn');
      await expect(page.locator('#sidebar')).toHaveClass(/mobile-open/);
      await page.click('#ws-switcher');
      await page.click('#btn-new-workspace');
      await verifyScrollableFooterAndClose('#new-ws-modal', ['#cancel-new-ws', '#new-ws-form button[type="submit"]'], '#cancel-new-ws');

      await monitor.assertClean('03-scrollable-dialogs');
    } finally {
      await context.close();
    }
  });

  test('04: 24x24px target sizes across controls & 320px topbar no-overlap', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/p/${basePageId}`, { width: 1280, height: 800 });
    try {
      const targetPage = await createPageViaAPI(page, 'Target Size Audit Page');
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${targetPage.id}`, { waitUntil: 'networkidle' });

      // Insert todo, code, database, and whiteboard blocks so all target classes are present
      await page.click('#slash-trigger');
      await page.click('#slash-opt-todo');
      await page.locator('.block[data-block-type="todo"] .block-editable').first().type('Target checkbox');

      await page.click('#slash-trigger');
      await page.click('#slash-opt-code');
      await page.locator('.block[data-block-type="code"] .block-editable').first().type('const ok = true;');

      await page.click('#slash-trigger');
      await page.click('#slash-opt-database');
      await expect(page.locator('[data-island="dbview"] .view-tab').first()).toBeVisible({ timeout: 10_000 });

      await page.click('#slash-trigger');
      await page.click('#slash-opt-plugin-whiteboard');
      await expect(page.locator('.wb-block .wb-swatch').first()).toBeVisible({ timeout: 10_000 });

      // Check 24x24px minimum size (or >=24px center-to-center spacing if <24px)
      const targetAudit = await page.evaluate(() => {
        const selectors = [
          '.btn-xs',
          '.micro-toggle',
          '.view-tab',
          '.todo-checkbox',
          'button.code-lang',
          '.wb-swatch',
          '.wb-block .btn-xs',
        ];
        const allInteractive = [...document.querySelectorAll('a[href],button,input,select,textarea,[tabindex]:not([tabindex="-1"])')]
          .filter((el) => {
            const r = el.getBoundingClientRect();
            return r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden';
          });
        const failures = [];
        const checkedCounts = {};
        for (const sel of selectors) {
          const nodes = [...document.querySelectorAll(sel)].filter((el) => {
            const r = el.getBoundingClientRect();
            return r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden';
          });
          checkedCounts[sel] = nodes.length;
          for (const el of nodes) {
            const r = el.getBoundingClientRect();
            if (r.width >= 23.9 && r.height >= 23.9) continue;
            // Check center-to-center spacing against all other visible interactive targets
            const cx = r.left + r.width / 2;
            const cy = r.top + r.height / 2;
            let tooClose = false;
            for (const other of allInteractive) {
              if (other === el || el.contains(other) || other.contains(el)) continue;
              const or = other.getBoundingClientRect();
              const ocx = or.left + or.width / 2;
              const ocy = or.top + or.height / 2;
              const dist = Math.hypot(cx - ocx, cy - ocy);
              if (dist < 24) {
                tooClose = true;
                break;
              }
            }
            if (tooClose) {
              failures.push({
                sel,
                tag: el.tagName,
                cls: el.className,
                text: (el.textContent || '').trim(),
                width: r.width,
                height: r.height,
              });
            }
          }
        }
        return { checkedCounts, failures };
      });
      for (const [sel, cnt] of Object.entries(targetAudit.checkedCounts)) {
        expect(cnt, `Expected visible targets for ${sel}`).toBeGreaterThan(0);
      }
      expect(targetAudit.failures, `Undersized overlapping targets: ${JSON.stringify(targetAudit.failures)}`).toEqual([]);

      // Check 320x640 topbar no-overlap
      await page.setViewportSize({ width: 320, height: 640 });
      const topbarAudit = await page.evaluate(() => {
        const mob = document.getElementById('mobile-menu-btn');
        const tw = document.getElementById('toggle-width');
        const mr = mob?.getBoundingClientRect();
        const tr = tw?.getBoundingClientRect();
        const controls = [...document.querySelectorAll('.topbar button, .topbar a[href]')].filter((el) => {
          const r = el.getBoundingClientRect();
          return r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden';
        });
        const overlaps = [];
        for (let i = 0; i < controls.length; i++) {
          for (let j = i + 1; j < controls.length; j++) {
            const a = controls[i].getBoundingClientRect();
            const b = controls[j].getBoundingClientRect();
            const ix = Math.min(a.right, b.right) - Math.max(a.left, b.left);
            const iy = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
            if (ix > 0.5 && iy > 0.5) {
              overlaps.push({
                a: controls[i].id || controls[i].className,
                b: controls[j].id || controls[j].className,
                ix,
                iy,
              });
            }
          }
        }
        return {
          hasMob: Boolean(mr && mr.width > 0),
          hasToggleWidth: Boolean(tr && tr.width > 0),
          overlaps,
        };
      });
      expect(topbarAudit.hasMob).toBe(true);
      expect(topbarAudit.hasToggleWidth).toBe(true);
      expect(topbarAudit.overlaps).toEqual([]);

      await monitor.assertClean('04-target-sizes-320px');
    } finally {
      await context.close();
    }
  });

  test('05: .pub-url-box.is-suppressed opacity=1 and >= 4.5:1 contrast', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await page.click('#open-share');
      await expect(page.locator('#share-modal')).toBeVisible();
      await page.click('#share-modal [data-share-tab="publish"]');

      const pubBox = page.locator('#pub-url-box');
      await expect(pubBox).toHaveClass(/is-suppressed/);
      await expect(page.locator('#pub-url-field')).toHaveText('Not published');

      const contrast = await page.evaluate(() => {
        const parseRGBA = (str) => {
          const m = /rgba?\(([^)]+)\)/.exec(str || '');
          if (!m) return null;
          const parts = m[1].split(',').map((s) => Number(s.trim()));
          return { r: parts[0], g: parts[1], b: parts[2], a: parts.length > 3 ? parts[3] : 1 };
        };
        const compositeOver = (fg, bg) => ({
          r: fg.r * fg.a + bg.r * (1 - fg.a),
          g: fg.g * fg.a + bg.g * (1 - fg.a),
          b: fg.b * fg.a + bg.b * (1 - fg.a),
          a: 1,
        });
        const relLum = ({ r, g, b }) => {
          const ch = [r, g, b].map((v) => {
            const s = v / 255;
            return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
          });
          return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
        };

        const field = document.getElementById('pub-url-field');
        const box = document.getElementById('pub-url-box');
        const fieldStyle = getComputedStyle(field);
        const boxStyle = getComputedStyle(box);

        // Resolve effective background behind field
        const layers = [];
        let cur = field;
        while (cur && cur.nodeType === 1) {
          const bg = parseRGBA(getComputedStyle(cur).backgroundColor);
          if (bg && bg.a > 0) layers.push(bg);
          cur = cur.parentElement;
        }
        let bg = { r: 255, g: 255, b: 255, a: 1 };
        for (let i = layers.length - 1; i >= 0; i--) {
          bg = compositeOver(layers[i], bg);
        }
        const fg = parseRGBA(fieldStyle.color);
        const fgComp = fg ? compositeOver(fg, bg) : null;
        const l1 = Math.max(relLum(fgComp), relLum(bg));
        const l2 = Math.min(relLum(fgComp), relLum(bg));
        const ratio = (l1 + 0.05) / (l2 + 0.05);

        return {
          boxOpacity: boxStyle.opacity,
          fieldOpacity: fieldStyle.opacity,
          color: fieldStyle.color,
          bgColor: fieldStyle.backgroundColor,
          ratio,
        };
      });

      expect(contrast.boxOpacity).toBe('1');
      expect(contrast.fieldOpacity).toBe('1');
      expect(contrast.ratio).toBeGreaterThanOrEqual(4.5);

      await expectNoA11yViolations(page, '05-share-publish-suppressed');
      await monitor.assertClean('05-pub-url-contrast');
    } finally {
      await context.close();
    }
  });

  test('06: Menus ARIA form role="none" & keyboard ArrowDown/ArrowUp/Home/End/Escape', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      // Check form[role="none"] wrapping menuitem inside #page-menu and #ws-menu
      const ariaFormAudit = await page.evaluate(() => {
        const bad = [];
        for (const menuSel of ['#page-menu', '#ws-menu']) {
          const menu = document.querySelector(menuSel);
          for (const form of menu?.querySelectorAll('form') || []) {
            if (form.querySelector('[role^="menuitem"]') && form.getAttribute('role') !== 'none' && form.getAttribute('role') !== 'presentation') {
              bad.push({ menuSel, action: form.getAttribute('action'), role: form.getAttribute('role') });
            }
          }
        }
        const pinFormRole = document.querySelector('#page-menu form[action$="/home/pin"]')?.getAttribute('role');
        return { bad, pinFormRole };
      });
      expect(ariaFormAudit.bad).toEqual([]);
      expect(ariaFormAudit.pinFormRole).toBe('none');

      const menus = [
        { trigger: '#page-menu-btn', menu: '#page-menu' },
        { trigger: '#ws-switcher', menu: '#ws-menu' },
        { trigger: '#btn-new-menu', menu: '#new-page-menu' },
        { trigger: '#toggle-density', menu: '#density-menu' },
      ];

      for (const { trigger, menu } of menus) {
        const trigLoc = page.locator(trigger);
        const menuLoc = page.locator(menu);
        await trigLoc.focus();
        await page.keyboard.press('ArrowDown');
        await expect(menuLoc).toBeVisible();

        const itemCount = await menuLoc.evaluate((m) =>
          [...m.querySelectorAll('[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])')]
            .filter((n) => !n.hidden).length
        );
        expect(itemCount, `Expected enabled menuitems in ${menu}`).toBeGreaterThan(1);

        const activeIndex = () => menuLoc.evaluate((m) => {
          const items = [...m.querySelectorAll('[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])')]
            .filter((n) => !n.hidden);
          return items.indexOf(document.activeElement);
        });

        expect(await activeIndex()).toBe(0);
        await page.keyboard.press('ArrowDown');
        expect(await activeIndex()).toBe(1);
        await page.keyboard.press('ArrowUp');
        expect(await activeIndex()).toBe(0);
        await page.keyboard.press('End');
        expect(await activeIndex()).toBe(itemCount - 1);
        await page.keyboard.press('Home');
        expect(await activeIndex()).toBe(0);

        await page.keyboard.press('Escape');
        await expect(menuLoc).toBeHidden();
        await expect(trigLoc).toBeFocused();
      }

      await monitor.assertClean('06-menus-aria-keyboard');
    } finally {
      await context.close();
    }
  });

  test('07: Sidebar context menu Shift+F10, arrow navigation, and Escape focus return', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const navLink = page.locator(`#tree-pages a.nav-item[data-page-id="${basePageId}"]`);
      await expect(navLink).toBeVisible();
      await navLink.focus();
      await expect(navLink).toBeFocused();

      await page.keyboard.press('Shift+F10');
      const ctxMenu = page.locator('#page-ctx-menu');
      await expect(ctxMenu).toBeVisible();

      const firstItem = ctxMenu.locator('[role="menuitem"]').first();
      await expect(firstItem).toBeFocused();

      const count = await ctxMenu.locator('[role="menuitem"]').count();
      expect(count).toBeGreaterThan(1);

      await page.keyboard.press('ArrowDown');
      await expect(ctxMenu.locator('[role="menuitem"]').nth(1)).toBeFocused();
      await page.keyboard.press('End');
      await expect(ctxMenu.locator('[role="menuitem"]').last()).toBeFocused();
      await page.keyboard.press('Home');
      await expect(firstItem).toBeFocused();

      await page.keyboard.press('Escape');
      await expect(ctxMenu).toBeHidden();
      await expect(navLink).toBeFocused();

      await monitor.assertClean('07-sidebar-ctx-menu-kbd');
    } finally {
      await context.close();
    }
  });

  test('08: Dialog opener focus return from #ws-menu -> New workspace and #page-menu -> Delete ask()', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      // 1. New workspace modal from #ws-menu
      await page.locator('#ws-switcher').focus();
      await page.keyboard.press('ArrowDown');
      await expect(page.locator('#ws-menu')).toBeVisible();
      await page.click('#btn-new-workspace');
      await expect(page.locator('#new-ws-modal')).toBeVisible();
      await page.keyboard.press('Escape');
      await expect(page.locator('#new-ws-modal')).toBeHidden();
      await expect(page.locator('#ws-switcher')).toBeFocused();

      // 2. Delete confirmation ask() dialog from #page-menu
      await page.locator('#page-menu-btn').focus();
      await page.keyboard.press('ArrowDown');
      await expect(page.locator('#page-menu')).toBeVisible();
      await page.click('#page-menu [data-paction="delete"]');
      const askDlg = page.locator('dialog.modal-sm', { hasText: 'Move this page to trash?' });
      await expect(askDlg).toBeVisible();
      await askDlg.locator('button', { hasText: 'Cancel' }).click();
      await expect(askDlg).toHaveCount(0);

      const focusedElId = await page.evaluate(() => ({
        tag: document.activeElement?.tagName,
        id: document.activeElement?.id,
      }));
      expect(focusedElId.tag).not.toBe('BODY');
      expect(focusedElId.id).toBe('page-menu-btn');

      await monitor.assertClean('08-dialog-opener-focus-return');
    } finally {
      await context.close();
    }
  });

  test('09: Quick Find listbox ARIA when empty/no-results vs populated', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      await page.click('#open-quickfind');
      const modal = page.locator('#quickfind-modal');
      const input = page.locator('#qf-input');
      const results = page.locator('#qf-results');
      const empty = page.locator('#qf-empty');
      await expect(modal).toBeVisible();

      // 1. No-results state
      await input.fill('zzz-unmatched-query-9999');
      await expect(empty).toBeVisible();
      await expect(empty).toContainText('No matching blocks found.');
      await expect(empty).toHaveAttribute('role', 'status');

      const emptyStateAria = await page.evaluate(() => {
        const resEl = document.getElementById('qf-results');
        const empEl = document.getElementById('qf-empty');
        return {
          resultsRole: resEl?.getAttribute('role'),
          resultsOptionsCount: resEl?.querySelectorAll('[role="option"]').length || 0,
          emptyInsideListbox: Boolean(empEl?.closest('[role="listbox"]')),
          inputExpanded: document.getElementById('qf-input')?.getAttribute('aria-expanded'),
        };
      });
      expect(emptyStateAria.resultsRole).toBeNull();
      expect(emptyStateAria.resultsOptionsCount).toBe(0);
      expect(emptyStateAria.emptyInsideListbox).toBe(false);
      expect(emptyStateAria.inputExpanded).toBe('false');

      // 2. Populated state
      await input.fill('A11y Remediation Base Page');
      await expect(results.locator('.qf-result[role="option"]').first()).toBeVisible();
      await expect(empty).toBeHidden();
      await expect(results).toHaveAttribute('role', 'listbox');
      await expect(results.locator('.qf-group-label').first()).toHaveAttribute('role', 'presentation');
      await expect(input).toHaveAttribute('aria-expanded', 'true');

      await page.keyboard.press('Escape');
      await expect(modal).toBeHidden();
      await monitor.assertClean('09-quickfind-listbox-aria');
    } finally {
      await context.close();
    }
  });

  test('10: Add-block (#slash-trigger) ArrowDown/End/Home navigation and Escape focus return', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const trig = page.locator('#slash-trigger');
      const popover = page.locator('#slash-popover');
      await trig.focus();
      await page.keyboard.press('Enter');
      await expect(popover).toBeVisible();

      const activeIdx = () => popover.evaluate((p) => {
        const items = [...p.querySelectorAll('.slash-item')].filter((n) => !n.hidden);
        return {
          total: items.length,
          focusedIdx: items.indexOf(document.activeElement),
          activeIdx: items.findIndex((n) => n.classList.contains('active')),
        };
      });

      const st0 = await activeIdx();
      expect(st0.total).toBeGreaterThan(3);
      expect(st0.focusedIdx).toBe(0);
      expect(st0.activeIdx).toBe(0);

      await page.keyboard.press('ArrowDown');
      const st1 = await activeIdx();
      expect(st1.focusedIdx).toBe(1);
      expect(st1.activeIdx).toBe(1);

      await page.keyboard.press('End');
      const stEnd = await activeIdx();
      expect(stEnd.focusedIdx).toBe(stEnd.total - 1);
      expect(stEnd.activeIdx).toBe(stEnd.total - 1);

      await page.keyboard.press('Home');
      const stHome = await activeIdx();
      expect(stHome.focusedIdx).toBe(0);
      expect(stHome.activeIdx).toBe(0);

      await page.keyboard.press('Escape');
      await expect(popover).toBeHidden();
      await expect(trig).toBeFocused();

      await monitor.assertClean('10-slash-trigger-kbd');
    } finally {
      await context.close();
    }
  });

  test('11: Database caption, distinct duplicate/untitled row action labels, and comment avatar class', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const dbPage = await createPageViaAPI(page, 'DB & Comment A11y Page');
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${dbPage.id}`, { waitUntil: 'networkidle' });

      // Insert inline database
      await page.click('#slash-trigger');
      await page.click('#slash-opt-database');
      const dbSection = page.locator('[data-island="dbview"]').first();
      await expect(dbSection).toBeVisible({ timeout: 10_000 });

      // Add two untitled/duplicate rows
      await dbSection.locator('[data-db-add-row]').first().click();
      await expect(dbSection.locator('.db-table tbody tr')).toHaveCount(1);
      await dbSection.locator('[data-db-add-row]').first().click();
      await expect(dbSection.locator('.db-table tbody tr')).toHaveCount(2);

      // Verify .db-table > caption accessible name & distinct Peek/Delete labels across duplicate/untitled rows
      const dbAudit = await dbSection.evaluate((sec) => {
        const cap = sec.querySelector('.db-table > caption');
        const peekLabels = [...sec.querySelectorAll('[data-db-peek]')].map((b) => b.getAttribute('aria-label') || '');
        const delLabels = [...sec.querySelectorAll('[data-db-del-row]')].map((b) => b.getAttribute('aria-label') || '');
        return {
          captionText: (cap?.textContent || '').trim(),
          peekLabels,
          delLabels,
        };
      });
      expect(dbAudit.captionText.length).toBeGreaterThan(0);
      expect(dbAudit.peekLabels.length).toBe(2);
      expect(new Set(dbAudit.peekLabels).size).toBe(2);
      expect(dbAudit.delLabels.length).toBe(2);
      expect(new Set(dbAudit.delLabels).size).toBe(2);

      // Post a live comment and verify newly rendered .owner-mini has av-* class and non-transparent background
      await page.click('#toggle-drawer');
      await expect(page.locator('#right-drawer')).toBeVisible();
      await page.fill('#comment-reply-input', 'Verifying avatar class on live comment');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/threads') && r.request().method() === 'POST'),
        page.click('#comment-reply-submit'),
      ]);
      const avatar = page.locator('#comment-thread-list .comment-card .owner-mini').last();
      await expect(avatar).toBeVisible();
      const avInfo = await avatar.evaluate((el) => ({
        className: el.className,
        styleAttr: el.getAttribute('style') || '',
        bg: getComputedStyle(el).backgroundColor,
      }));
      expect(avInfo.className).toMatch(/\bav-(l|e|h|m)\b/);
      expect(avInfo.className).not.toContain('#');
      expect(avInfo.styleAttr).not.toContain('#');
      expect(avInfo.bg).not.toBe('rgba(0, 0, 0, 0)');
      expect(avInfo.bg).not.toBe('transparent');

      await expectNoA11yViolations(page, '11-db-and-comments');
      await monitor.assertClean('11-db-caption-avatar');
    } finally {
      await context.close();
    }
  });

  test('12: Whiteboard keyboard authoring, Diagram stage, Emoji picker ARIA, Cover picker focus trap', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      const pg = await createPageViaAPI(page, 'Interactive Plugins & Pickers Page');
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pg.id}`, { waitUntil: 'networkidle' });

      // 1. Whiteboard keyboard authoring
      await page.click('#slash-trigger');
      await page.click('#slash-opt-plugin-whiteboard');
      const wbStage = page.locator('.wb-block .wb-stage').first();
      await expect(wbStage).toBeVisible({ timeout: 10_000 });
      await expect(wbStage).toHaveAttribute('role', 'application');
      await expect(wbStage).toHaveAttribute('aria-roledescription', 'interactive whiteboard');

      const wbSummary = page.locator('.wb-block .wb-a11y-summary').first();
      await expect(wbSummary).toContainText('Whiteboard is empty.');
      await wbStage.focus();
      await page.keyboard.press('n');
      await expect(wbSummary).toContainText('1 item on whiteboard.');
      await expect(wbSummary).toContainText('Sticky note');

      const beforeMove = await wbSummary.textContent();
      await page.keyboard.press('ArrowRight');
      await expect.poll(() => wbSummary.textContent()).not.toBe(beforeMove);

      // 2. Diagram stage
      await page.click('#slash-trigger');
      await page.click('#slash-opt-plugin-diagram');
      const diaBlock = page.locator('.dia-block').first();
      await expect(diaBlock.locator('.dia-empty')).toBeVisible({ timeout: 10_000 });
      await diaBlock.locator('[data-starter="flowchart"]').click();
      const diaStage = diaBlock.locator('.dia-stage');
      await expect(diaStage).toBeVisible({ timeout: 10_000 });
      await expect(diaStage).toHaveAttribute('role', 'application');
      await expect(diaStage).toHaveAttribute('aria-roledescription', 'interactive diagram');
      const diaSummary = diaBlock.locator('.dia-a11y-summary');
      await expect(diaSummary).not.toBeEmpty();
      await diaStage.focus();
      await page.keyboard.press(']');
      await expect(diaBlock.locator('.dia-live')).toContainText('Selected');

      // 3. Emoji picker grid/labels/tabs
      await page.click('#page-icon-btn');
      const iconPicker = page.locator('#page-icon-picker');
      await expect(iconPicker).toBeVisible();

      const emojiAudit = await iconPicker.evaluate((pop) => {
        const gridRoleCount = pop.querySelectorAll('[role="grid"]').length;
        const groups = pop.querySelectorAll('.emoji-grid[role="group"]').length;
        const body = pop.querySelector('.emoji-body');
        const activeTab = pop.querySelector('.emoji-tab.is-active[role="tab"]');
        const pickBtns = [...pop.querySelectorAll('button[data-pick-icon]')];
        const badLabels = pickBtns.filter((b) => {
          const g = b.dataset.pickIcon || '';
          const lbl = b.getAttribute('aria-label') || '';
          return !g || !lbl.startsWith(g);
        }).map((b) => ({ glyph: b.dataset.pickIcon, label: b.getAttribute('aria-label') }));
        return {
          gridRoleCount,
          groups,
          bodyRole: body?.getAttribute('role'),
          bodyId: body?.id,
          tabControls: activeTab?.getAttribute('aria-controls'),
          pickCount: pickBtns.length,
          badLabels,
        };
      });
      expect(emojiAudit.gridRoleCount).toBe(0);
      expect(emojiAudit.groups).toBeGreaterThan(0);
      expect(emojiAudit.bodyRole).toBe('tabpanel');
      expect(emojiAudit.tabControls).toBe(emojiAudit.bodyId);
      expect(emojiAudit.pickCount).toBeGreaterThan(10);
      expect(emojiAudit.badLabels).toEqual([]);

      await iconPicker.locator('.emoji-tab.is-active').focus();
      await page.keyboard.press('ArrowRight');
      await expect(iconPicker.locator('.emoji-tab.is-active')).toHaveAttribute('data-emoji-cat', 'places');
      await page.keyboard.press('Escape');
      await expect(iconPicker).toBeHidden();
      await expect(page.locator('#page-icon-btn')).toBeFocused();

      // 4. Cover picker focus trap
      await page.click('#btn-page-cover');
      const coverPicker = page.locator('#cover-picker');
      await expect(coverPicker).toBeVisible();
      for (let i = 0; i < 14; i++) {
        await page.keyboard.press('Tab');
        const inside = await page.evaluate(() => {
          const cp = document.getElementById('cover-picker');
          return Boolean(cp && document.activeElement && cp.contains(document.activeElement));
        });
        expect(inside, `Tab #${i + 1} escaped #cover-picker`).toBe(true);
      }
      await page.keyboard.press('Shift+Tab');
      const insideAfterShift = await page.evaluate(() => {
        const cp = document.getElementById('cover-picker');
        return Boolean(cp && document.activeElement && cp.contains(document.activeElement));
      });
      expect(insideAfterShift).toBe(true);
      await page.keyboard.press('Escape');
      await expect(coverPicker).toBeHidden();
      await expect(page.locator('#btn-page-cover')).toBeFocused();

      await monitor.assertClean('12-plugins-and-pickers');
    } finally {
      await context.close();
    }
  });

  test('13: A11y polish (404 lang/title, Account autocomplete="name", presence ul, theme toggle label)', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser);
    try {
      // 1. 404 route HTML lang & title
      monitor.allowOnce((ev) => ev.type === 'http' && ev.status === 404 && ev.url.includes('/no-such-route'));
      monitor.allowOnce((ev) => ev.type === 'console' && ev.text.includes('404'));
      const resp404 = await page.goto(`${server.baseURL}/no-such-route`, { waitUntil: 'networkidle' });
      expect(resp404.status()).toBe(404);
      const htmlInfo = await page.evaluate(() => ({
        lang: document.documentElement.getAttribute('lang'),
        title: (document.title || '').trim(),
      }));
      expect(htmlInfo.lang).toBe('en');
      expect(htmlInfo.title.length).toBeGreaterThan(0);
      await expectNoA11yViolations(page, '13-404-page');

      // 2. Settings Account #display_name autocomplete="name"
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/account`, { waitUntil: 'networkidle' });
      await expect(page.locator('#display_name')).toHaveAttribute('autocomplete', 'name');
      await expectNoA11yViolations(page, '13-settings-account');

      // 3. #topbar-presence-stack is UL & theme toggle keeps stable label with toggling aria-pressed
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${basePageId}`, { waitUntil: 'networkidle' });
      const stackTag = await page.evaluate(() => document.getElementById('topbar-presence-stack')?.tagName);
      expect(stackTag).toBe('UL');

      const themeBtn = page.locator('#toggle-theme');
      const initialLabel = await themeBtn.getAttribute('aria-label');
      const initialPressed = await themeBtn.getAttribute('aria-pressed');
      expect(initialLabel).toBe('Dark theme');

      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        themeBtn.click(),
      ]);
      await expect(themeBtn).toHaveAttribute('aria-label', initialLabel);
      await expect(themeBtn).toHaveAttribute('aria-pressed', initialPressed === 'true' ? 'false' : 'true');

      // Restore original theme
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/v1/me/preferences') && r.request().method() === 'PATCH'),
        themeBtn.click(),
      ]);
      await expect(themeBtn).toHaveAttribute('aria-label', initialLabel);
      await expect(themeBtn).toHaveAttribute('aria-pressed', initialPressed);

      await monitor.assertClean('13-a11y-polish');
    } finally {
      await context.close();
    }
  });

  test('14: Windowed (>200 pages) soft-nav merges #soft-nav-ancestors and marks deep target active without reload', async ({ browser }) => {
    const { context, page, monitor } = await openAuthedPage(browser, `/w/${wsSlug}/home`);
    try {
      const setup = await page.evaluate(async () => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const postJSON = async (u, body) => {
          const r = await fetch(u, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify(body),
          });
          if (!r.ok) throw new Error(`POST ${u} -> ${r.status}`);
          return r.json();
        };
        const patchJSON = async (u, body) => {
          const r = await fetch(u, {
            method: 'PATCH',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
            body: JSON.stringify(body),
          });
          if (!r.ok) throw new Error(`PATCH ${u} -> ${r.status}`);
          return r.json();
        };

        const ws = (await postJSON('/api/v1/workspaces', { name: 'Windowed SoftNav WS' })).workspace;

        // Create 110 root pages in parallel batches so total > 200 and later roots fall outside the 100-root window
        const firstRoots = [];
        for (let start = 1; start <= 110; start += 22) {
          const batch = [];
          for (let i = start; i < start + 22 && i <= 110; i++) {
            batch.push(postJSON('/api/v1/pages', {
              workspace_id: ws.id,
              title: `Window Root ${String(i).padStart(3, '0')}`,
            }));
          }
          const res = await Promise.all(batch);
          for (const item of res) firstRoots.push(item.page);
        }
        const entryRoot = firstRoots[0];

        // Create Deep Root (#111) -> Deep Child -> 105 children so total > 215 pages and Deep Root + Deep Target are outside initial window
        const deepRoot = (await postJSON('/api/v1/pages', { workspace_id: ws.id, title: 'Deep Ancestor Root' })).page;
        const deepChild = (await postJSON('/api/v1/pages', { workspace_id: ws.id, parent_page_id: deepRoot.id, title: 'Deep Ancestor Child' })).page;
        let deepTarget = null;
        for (let start = 1; start <= 105; start += 21) {
          const batch = [];
          for (let i = start; i < start + 21 && i <= 105; i++) {
            batch.push(postJSON('/api/v1/pages', {
              workspace_id: ws.id,
              parent_page_id: deepChild.id,
              title: `Deep Leaf ${String(i).padStart(3, '0')}`,
            }));
          }
          const res = await Promise.all(batch);
          deepTarget = res[res.length - 1].page;
        }

        // Favorite deepTarget so it appears in #nav-favorites on entryRoot for a real link click soft-nav
        await patchJSON(`/api/v1/pages/${encodeURIComponent(deepTarget.id)}/state`, { favorited: true });

        return {
          wsSlug: ws.slug,
          entryRootId: entryRoot.id,
          deepRootId: deepRoot.id,
          deepChildId: deepChild.id,
          deepTargetId: deepTarget.id,
          deepTargetTitle: deepTarget.title,
        };
      });

      await page.goto(`${server.baseURL}/w/${setup.wsSlug}/p/${setup.entryRootId}`, { waitUntil: 'networkidle' });
      await expect(page.locator('#tree-pages')).toHaveAttribute('data-windowed', '1');
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.entryRootId}"]`)).toBeVisible();
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.deepTargetId}"]`)).toHaveCount(0);
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.deepRootId}"]`)).toHaveCount(0);

      const favLink = page.locator(`#nav-favorites a.nav-item[data-page-id="${setup.deepTargetId}"]`);
      await expect(favLink).toBeVisible();

      await page.evaluate(() => { window.__metisSoftNavAlive = 'yes'; });
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${setup.wsSlug}/p/${setup.deepTargetId}`)),
        favLink.click(),
      ]);
      await expect(page.locator('#page-title-h1')).toHaveText(setup.deepTargetTitle);
      expect(await page.evaluate(() => window.__metisSoftNavAlive)).toBe('yes');

      // Verify #tree-pages merged #soft-nav-ancestors, preserved entryRoot, and marked deepTarget active with aria-current="page"
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.entryRootId}"]`)).toBeVisible();
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.deepRootId}"]`)).toBeVisible();
      await expect(page.locator(`#tree-pages a.nav-item[data-page-id="${setup.deepChildId}"]`)).toBeVisible();
      const activeDeepLink = page.locator(`#tree-pages a.nav-item[data-page-id="${setup.deepTargetId}"]`);
      await expect(activeDeepLink).toBeVisible();
      await expect(activeDeepLink).toHaveClass(/active/);
      await expect(activeDeepLink).toHaveAttribute('aria-current', 'page');

      await monitor.assertClean('14-windowed-soft-nav-ancestors');
    } finally {
      await context.close();
    }
  });
});
