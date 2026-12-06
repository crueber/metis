import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const UPDATER_PANEL_HTML = `
      <section class="settings-section" aria-labelledby="sec-updates" id="updater-panel" data-updater-panel>
        <h2 class="settings-section-title" id="sec-updates">Updates</h2>
        <p class="settings-section-desc">Check GitHub Releases for signed Metis updates. Automatic daily checks only look up release metadata; downloads and installs require your confirmation.</p>
        <div class="settings-card">
          <div class="form-field">
            <div class="settings-inline-row">
              <span>Installed version</span>
              <span class="badge-neutral" id="updater-current-version">Loading…</span>
              <span class="badge-verified" id="updater-badge" hidden>Update available</span>
            </div>
          </div>
          <p class="settings-section-desc" id="updater-status-text" role="status" aria-live="polite">Click Check for updates to query signed releases.</p>
          <p class="settings-section-desc" id="updater-snooze-status" hidden></p>
          <p class="settings-section-desc">
            <label class="settings-inline-row" for="updater-auto-check">
              <input type="checkbox" id="updater-auto-check" checked>
              <span>Automatically check for updates once a day</span>
            </label>
          </p>
          <div class="form-notice" id="updater-notice" role="status" hidden></div>
          <div class="form-error" id="updater-error" role="alert" hidden></div>
          <pre class="code-pre" id="updater-notes" hidden></pre>
          <div class="settings-actions">
            <button class="btn btn-secondary" type="button" id="updater-check-btn">Check for updates</button>
            <button class="btn btn-primary" type="button" id="updater-install-btn" hidden>Install update</button>
            <button class="btn btn-primary" type="button" id="updater-quit-btn" hidden>Quit to finish update</button>
          </div>
        </div>
      </section>
      <script type="module" src="/static/blocks/updater/index.js"></script>
`;

function patchBootstrapStandalone(html) {
  return html.replace(
    /(<script\s+type="application\/json"\s+id="page-bootstrap">)([\s\S]*?)(<\/script>)/i,
    (_, open, jsonText, close) => {
      const boot = JSON.parse(jsonText);
      boot.is_standalone = true;
      return `${open}${JSON.stringify(boot)}${close}`;
    }
  );
}

function injectStandaloneUpdaterPanel(html) {
  const withoutSessions = html.replace(
    /<section class="settings-section" aria-labelledby="sec-sessions">[\s\S]*?<\/section>\s*(?:<section class="settings-section" aria-labelledby="sec-mfa">[\s\S]*?<\/section>)?/i,
    UPDATER_PANEL_HTML
  );
  if (withoutSessions.includes('id="updater-panel"')) {
    return withoutSessions;
  }
  return html.replace(/(<\/div>\s*<\/div>\s*<\/div>\s*<\/main>)/i, `${UPDATER_PANEL_HTML}$1`);
}

function boxesOverlap(a, b) {
  return !(
    a.x + a.width <= b.x + 0.5 ||
    b.x + b.width <= a.x + 0.5 ||
    a.y + a.height <= b.y + 0.5 ||
    b.y + b.height <= a.y + 0.5
  );
}

async function assertUpdateToastGeometry(page, viewportWidth, viewportHeight) {
  const layout = await page.evaluate(() => {
    const toast = document.getElementById('update-toast');
    const msg = toast?.querySelector('.toast-action-msg');
    const applyBtn = document.getElementById('update-toast-apply');
    const snoozeBtn = document.getElementById('update-toast-snooze');
    const rect = (el) => {
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return { x: r.x, y: r.y, width: r.width, height: r.height };
    };
    return {
      scrollWidth: document.documentElement.scrollWidth,
      toast: rect(toast),
      msg: rect(msg),
      applyBtn: rect(applyBtn),
      snoozeBtn: rect(snoozeBtn),
    };
  });

  expect(layout.scrollWidth).toBeLessThanOrEqual(viewportWidth);
  expect(layout.toast).toBeTruthy();
  expect(layout.msg).toBeTruthy();
  expect(layout.applyBtn).toBeTruthy();
  expect(layout.snoozeBtn).toBeTruthy();

  expect(layout.toast.x).toBeGreaterThanOrEqual(0);
  expect(layout.toast.y).toBeGreaterThanOrEqual(0);
  expect(layout.toast.x + layout.toast.width).toBeLessThanOrEqual(viewportWidth);
  expect(layout.toast.y + layout.toast.height).toBeLessThanOrEqual(viewportHeight);

  for (const child of [layout.msg, layout.applyBtn, layout.snoozeBtn]) {
    expect(child.width).toBeGreaterThan(0);
    expect(child.height).toBeGreaterThan(0);
    expect(child.x).toBeGreaterThanOrEqual(layout.toast.x - 0.5);
    expect(child.y).toBeGreaterThanOrEqual(layout.toast.y - 0.5);
    expect(child.x + child.width).toBeLessThanOrEqual(layout.toast.x + layout.toast.width + 0.5);
    expect(child.y + child.height).toBeLessThanOrEqual(layout.toast.y + layout.toast.height + 0.5);
  }

  expect(boxesOverlap(layout.applyBtn, layout.snoozeBtn)).toBe(false);
  expect(boxesOverlap(layout.msg, layout.applyBtn)).toBe(false);
  expect(boxesOverlap(layout.msg, layout.snoozeBtn)).toBe(false);
}

function createStandaloneUpdateController(initialOverrides = {}) {
  const release = {
    tag_name: 'v0.4.0',
    published_at: '2026-12-05T00:00:00Z',
    html_url: 'https://github.com/crueber/metis/releases/tag/v0.4.0',
    release_notes: 'Desktop stability and updater fixes.',
    asset_name: 'metis-desktop-v0.4.0-darwin-arm64.tar.gz',
    update_available: true,
    ...(initialOverrides.last_check || {}),
  };

  const state = {
    enabled: true,
    current_version: 'v0.3.0',
    kind: 'desktop',
    goos: 'darwin',
    goarch: 'arm64',
    target_path: '/Applications/Metis.app',
    is_app_bundle: true,
    writable: true,
    signing_key_configured: true,
    can_restart: true,
    auto_check_disabled: false,
    last_check: release,
    last_checked_at: '2026-12-06T08:00:00Z',
    next_check_at: '2026-12-07T08:00:00Z',
    should_notify: true,
    snoozed_until: null,
    snoozed_version: '',
    applied: null,
    ...initialOverrides,
  };

  const calls = {
    status: 0,
    check: [],
    snooze: [],
    preferences: [],
    apply: [],
    restart: [],
    quit: [],
    sequence: [],
  };

  function recompute() {
    const snoozed = Boolean(
      state.snoozed_until &&
      Date.parse(state.snoozed_until) > Date.now() &&
      (!state.snoozed_version || state.snoozed_version === state.last_check?.tag_name)
    );
    state.should_notify = Boolean(
      state.last_check?.update_available &&
      !state.applied &&
      !snoozed
    );
    if (state.auto_check_disabled) {
      state.next_check_at = null;
    } else if (!state.next_check_at) {
      state.next_check_at = new Date(Date.now() + 24 * 3600 * 1000).toISOString();
    }
    return JSON.parse(JSON.stringify(state));
  }

  async function install(context) {
    await context.route('**/w/**', async (route) => {
      const req = route.request();
      if (req.method() !== 'GET' || req.resourceType() !== 'document') {
        await route.continue();
        return;
      }
      const resp = await route.fetch();
      const ct = resp.headers()['content-type'] || '';
      if (!ct.includes('text/html')) {
        await route.fulfill({ response: resp });
        return;
      }
      let html = patchBootstrapStandalone(await resp.text());
      if (new URL(req.url()).pathname.endsWith('/settings/account')) {
        html = injectStandaloneUpdaterPanel(html);
      }
      const headers = { ...resp.headers() };
      delete headers['content-encoding'];
      delete headers['content-length'];
      await route.fulfill({ status: resp.status(), headers, body: html });
    });

    await context.route('**/api/v1/updates/**', async (route) => {
      const req = route.request();
      const pathname = new URL(req.url()).pathname;
      const bodyText = req.postData() || '{}';
      let payload = {};
      try {
        payload = JSON.parse(bodyText);
      } catch {
        payload = {};
      }
      const csrf = req.headers()['x-csrf-token'] || '';

      if (pathname === '/api/v1/updates/status' && req.method() === 'GET') {
        calls.status++;
        calls.sequence.push('status');
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify(recompute()),
        });
        return;
      }

      if (pathname === '/api/v1/updates/snooze' && req.method() === 'POST') {
        expect(csrf).not.toBe('');
        calls.snooze.push(payload);
        calls.sequence.push('snooze');
        state.snoozed_until = new Date(Date.now() + 24 * 3600 * 1000).toISOString();
        state.snoozed_version = payload.version || state.last_check?.tag_name || 'v0.4.0';
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify(recompute()),
        });
        return;
      }

      if (pathname === '/api/v1/updates/preferences' && req.method() === 'POST') {
        expect(csrf).not.toBe('');
        calls.preferences.push(payload);
        calls.sequence.push('preferences');
        state.auto_check_disabled = Boolean(payload.auto_check_disabled);
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify(recompute()),
        });
        return;
      }

      if (pathname === '/api/v1/updates/check' && req.method() === 'POST') {
        expect(csrf).not.toBe('');
        calls.check.push(payload);
        calls.sequence.push('check');
        state.snoozed_until = null;
        state.snoozed_version = '';
        state.last_checked_at = new Date().toISOString();
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify(recompute()),
        });
        return;
      }

      if (pathname === '/api/v1/updates/apply' && req.method() === 'POST') {
        expect(csrf).not.toBe('');
        calls.apply.push(payload);
        calls.sequence.push('apply');
        const applied = {
          previous_version: state.current_version,
          new_version: payload.version || state.last_check?.tag_name || 'v0.4.0',
          target_path: state.target_path,
          restart_required: true,
        };
        state.applied = applied;
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            updated: true,
            result: applied,
            status: recompute(),
          }),
        });
        return;
      }

      await route.continue();
    });

    await context.route('**/_desktop/updates/**', async (route) => {
      const req = route.request();
      const pathname = new URL(req.url()).pathname;
      const csrf = req.headers()['x-csrf-token'] || '';
      expect(csrf).not.toBe('');

      if (pathname === '/_desktop/updates/restart' && req.method() === 'POST') {
        calls.restart.push({});
        calls.sequence.push('restart');
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ restarting: true }),
        });
        return;
      }
      if (pathname === '/_desktop/updates/quit' && req.method() === 'POST') {
        calls.quit.push({});
        calls.sequence.push('quit');
        await route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ quitting: true }),
        });
        return;
      }
      await route.continue();
    });
  }

  return { state, calls, recompute, install };
}

test.describe('Desktop Updater Toast, Snooze, Preferences & Update & Restart', () => {
  let server;
  let storageState;
  let wsSlug;

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      email: 'updater-owner@example.com',
      name: 'Updater Owner',
      groups: ['metis_admin'],
    });
    storageState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('01: Hosted ModeServer disables /api/v1/updates/* with 403 and omits #updater-panel and #update-toast', async ({ browser }) => {
    const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await expect(page.locator('#update-toast')).toHaveCount(0);

      const csrf = await page.locator('meta[name="csrf-token"]').getAttribute('content');
      expect(csrf).toBeTruthy();

      monitor.allowOnce((ev) => (ev.type === 'http' && ev.status === 403 && ev.url.includes('/api/v1/updates/')) || (ev.type === 'console' && ev.text.includes('403')));

      const statusRes = await page.evaluate(async () => {
        const r = await fetch('/api/v1/updates/status', { headers: { Accept: 'application/json' } });
        return { status: r.status, body: await r.json() };
      });
      expect(statusRes.status).toBe(403);
      expect(statusRes.body.code).toBe('updates_disabled');

      for (const [endpoint, body] of [
        ['/api/v1/updates/snooze', { version: 'v0.4.0' }],
        ['/api/v1/updates/preferences', { auto_check_disabled: true }],
        ['/api/v1/updates/check', {}],
        ['/api/v1/updates/apply', { version: 'v0.4.0' }],
      ]) {
        const res = await page.evaluate(async ({ endpoint, body, csrf }) => {
          const r = await fetch(endpoint, {
            method: 'POST',
            headers: {
              Accept: 'application/json',
              'Content-Type': 'application/json',
              'X-CSRF-Token': csrf,
            },
            body: JSON.stringify(body),
          });
          return { status: r.status, body: await r.json() };
        }, { endpoint, body, csrf });
        expect(res.status).toBe(403);
        expect(res.body.code).toBe('updates_disabled');
      }

      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/account`, { waitUntil: 'networkidle' });
      await expect(page.locator('#updater-panel')).toHaveCount(0);
      await expect(page.locator('script[src*="blocks/updater/index.js"]')).toHaveCount(0);
      await expect(page.locator('#update-toast')).toHaveCount(0);

      await monitor.assertClean('hosted-mode-updates-disabled');
    } finally {
      await context.close();
    }
  });

  test('02: Standalone #update-toast renders without stealing focus, passes 1280x800 and 360x720 geometry + Alfa', async ({ browser }) => {
    // Part A: metis:update-available event fires after load at 1280x800 without stealing focus
    {
      const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
      const page = await context.newPage();
      const monitor = await attachStrictMonitors(page);
      const ctrl = createStandaloneUpdateController({ should_notify: false });
      try {
        await ctrl.install(context);
        // Override recompute behavior while keeping should_notify:false on initial status GET
        await context.route('**/api/v1/updates/status', async (route) => {
          ctrl.calls.status++;
          await route.fulfill({
            status: 200,
            contentType: 'application/json',
            body: JSON.stringify({ ...ctrl.state, should_notify: false }),
          });
        });

        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
        await expect.poll(() => ctrl.calls.status).toBeGreaterThanOrEqual(1);
        await expect(page.locator('#update-toast')).toHaveCount(0);

        await page.locator('#btn-new-page').focus();
        await expect(page.locator('#btn-new-page')).toBeFocused();

        await page.evaluate((payload) => {
          window.dispatchEvent(new CustomEvent('metis:update-available', { detail: payload }));
        }, { ...ctrl.state, should_notify: true });

        const toast = page.locator('aside#update-toast[role="region"][aria-label="Software update"]');
        await expect(toast).toBeVisible();
        await expect(toast).toContainText('Metis v0.4.0 is available');
        await expect(toast.locator('#update-toast-apply')).toHaveText('Update & Restart');
        await expect(toast.locator('#update-toast-snooze')).toHaveText('Snooze');

        // Focus must remain on the element the user had focused (never stolen by toast)
        await expect(page.locator('#btn-new-page')).toBeFocused();

        await assertUpdateToastGeometry(page, 1280, 800);
        await expectNoA11yViolations(page, 'standalone-update-toast-1280');
        await monitor.assertClean('standalone-toast-1280');
      } finally {
        await context.close();
      }
    }

    // Part B: 360x720 mobile viewport with should_notify: true on initial load
    {
      const context = await browser.newContext({ storageState, viewport: { width: 360, height: 720 } });
      const page = await context.newPage();
      const monitor = await attachStrictMonitors(page);
      const ctrl = createStandaloneUpdateController({ should_notify: true });
      try {
        await ctrl.install(context);
        await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });

        const toast = page.locator('aside#update-toast[role="region"][aria-label="Software update"]');
        await expect(toast).toBeVisible();
        await expect(toast.locator('#update-toast-apply')).toHaveText('Update & Restart');
        await expect(toast.locator('#update-toast-snooze')).toHaveText('Snooze');

        await assertUpdateToastGeometry(page, 360, 720);
        await expectNoA11yViolations(page, 'standalone-update-toast-360');
        await monitor.assertClean('standalone-toast-360');
      } finally {
        await context.close();
      }
    }
  });

  test('03: Snooze persists across reload & navigation, #updater-auto-check toggles preferences, and Update & Restart calls apply + restart', async ({ browser }) => {
    const context = await browser.newContext({ storageState, viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    const ctrl = createStandaloneUpdateController({ should_notify: true });
    try {
      await ctrl.install(context);
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });

      const toast = page.locator('aside#update-toast[role="region"][aria-label="Software update"]');
      await expect(toast).toBeVisible();

      // 1. Snooze dismisses #update-toast, calls POST /api/v1/updates/snooze, and shows #toast feedback
      await Promise.all([
        page.waitForResponse((r) => r.url().endsWith('/api/v1/updates/snooze') && r.request().method() === 'POST'),
        page.click('#update-toast-snooze'),
      ]);
      expect(ctrl.calls.snooze).toEqual([{ version: 'v0.4.0' }]);
      await expect(page.locator('#update-toast')).toHaveCount(0);
      await expect(page.locator('#toast')).toHaveClass(/show/);
      await expect(page.locator('#toast')).toHaveText('Update snoozed until next daily check');

      // 2. Snooze persists across page reload
      await page.reload({ waitUntil: 'networkidle' });
      await expect.poll(() => ctrl.calls.status).toBeGreaterThanOrEqual(2);
      await expect(page.locator('#update-toast')).toHaveCount(0);

      // 3. Navigating to /settings/account#updater-panel keeps toast dismissed, displays snooze status, and passes Alfa
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/account#updater-panel`, { waitUntil: 'networkidle' });
      await expect(page.locator('#updater-panel')).toBeVisible();
      await expect(page.locator('#updater-current-version')).toHaveText('v0.3.0');
      await expect(page.locator('#updater-snooze-status')).toBeVisible();
      await expect(page.locator('#updater-snooze-status')).toContainText('Snoozed until');
      await expect(page.locator('#update-toast')).toHaveCount(0);
      await expect(page.locator('#updater-auto-check')).toBeChecked();

      await expectNoA11yViolations(page, 'standalone-settings-updater-panel');

      // 4. Toggle #updater-auto-check -> POST /api/v1/updates/preferences & persist across reload
      await Promise.all([
        page.waitForResponse((r) => r.url().endsWith('/api/v1/updates/preferences') && r.request().method() === 'POST'),
        page.uncheck('#updater-auto-check'),
      ]);
      expect(ctrl.calls.preferences).toEqual([{ auto_check_disabled: true }]);
      await expect(page.locator('#toast')).toHaveText('Daily update checks disabled');

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#updater-auto-check')).not.toBeChecked();

      await Promise.all([
        page.waitForResponse((r) => r.url().endsWith('/api/v1/updates/preferences') && r.request().method() === 'POST'),
        page.check('#updater-auto-check'),
      ]);
      expect(ctrl.calls.preferences).toEqual([
        { auto_check_disabled: true },
        { auto_check_disabled: false },
      ]);
      await expect(page.locator('#toast')).toHaveText('Daily update checks enabled');

      // 5. Re-surface toast via Check for updates, navigate home, and execute Update & Restart
      await Promise.all([
        page.waitForResponse((r) => r.url().endsWith('/api/v1/updates/check') && r.request().method() === 'POST'),
        page.click('#updater-check-btn'),
      ]);
      await expect(page.locator('#update-toast')).toBeVisible();

      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await expect(toast).toBeVisible();
      await expect(toast.locator('#update-toast-apply')).toHaveText('Update & Restart');

      const applyPromise = page.waitForResponse((r) => r.url().endsWith('/api/v1/updates/apply') && r.request().method() === 'POST');
      const restartPromise = page.waitForResponse((r) => r.url().endsWith('/_desktop/updates/restart') && r.request().method() === 'POST');
      await page.click('#update-toast-apply');
      await applyPromise;
      await restartPromise;

      expect(ctrl.calls.apply).toEqual([{ version: 'v0.4.0' }]);
      expect(ctrl.calls.restart).toHaveLength(1);
      expect(ctrl.calls.quit).toHaveLength(0);
      const applyIdx = ctrl.calls.sequence.indexOf('apply');
      const restartIdx = ctrl.calls.sequence.indexOf('restart');
      expect(applyIdx).toBeGreaterThan(-1);
      expect(restartIdx).toBeGreaterThan(applyIdx);

      await expect(page.locator('#update-toast')).toHaveCount(0);
      await monitor.assertClean('standalone-snooze-prefs-apply-restart');
    } finally {
      await context.close();
    }
  });
});
