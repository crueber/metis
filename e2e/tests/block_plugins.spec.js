import fs from 'node:fs';
import path from 'node:path';
import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';
const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_SHIFT_Z = process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+Shift+z';

const PLUGIN_MANIFEST = {
  api_version: 1,
  type: 'test.note-card',
  name: 'Note Card',
  description: 'Zero-Go frontend note card plugin',
  group: 'advanced',
  aliases: ['card', 'sticky'],
  entry: 'index.js',
  style: 'style.css',
  paste: {
    priority: 20,
    html_selectors: ['[data-note-card]'],
    code_fences: ['notecard'],
  },
};

const PLUGIN_CSS = `
.test-note-card { border: 1px solid var(--border); border-radius: 6px; padding: 8px 10px; display: flex; gap: 8px; align-items: center; }
.test-note-card-input { flex: 1; font: inherit; padding: 4px 6px; }
`;

const PLUGIN_JS = `
export default {
  type: 'test.note-card',
  schemaVersion: 1,
  defaultProps: () => ({ _schema_version: 1, body: 'Initial Card', _search_text: 'Initial Card', _markdown: '> Note Card: Initial Card' }),
  mount(ctx) {
    const wrap = document.createElement('div');
    wrap.className = 'test-note-card';
    const badge = document.createElement('span');
    badge.className = 'test-note-card-badge';
    badge.textContent = 'CARD';
    const inp = document.createElement('input');
    inp.type = 'text';
    inp.className = 'test-note-card-input';
    inp.setAttribute('aria-label', 'Note Card text');
    inp.value = ctx.props.body || '';
    inp.disabled = !!ctx.readOnly;
    inp.addEventListener('change', () => {
      const val = inp.value;
      ctx.commit(
        { _schema_version: 1, body: val },
        { searchText: val, markdown: '> Note Card: ' + val }
      );
    });
    wrap.append(badge, inp);
    ctx.el.append(wrap);
    return {
      update(nextProps, meta) {
        if (inp.value !== (nextProps.body || '')) inp.value = nextProps.body || '';
        inp.disabled = !!meta.readOnly;
      },
      focus() {
        inp.focus();
        return true;
      },
      destroy() {},
    };
  },
  serialize(props) {
    const body = props.body || '';
    const d = document.createElement('div');
    d.setAttribute('data-note-card', '1');
    d.textContent = body;
    return { node: d, plain: '> Note Card: ' + body };
  },
  fromPaste(input) {
    const txt = (input.text || '').trim();
    if (!txt) return null;
    return {
      type: 'test.note-card',
      props: {
        _schema_version: 1,
        body: txt,
        _search_text: txt,
        _markdown: '> Note Card: ' + txt,
      },
    };
  },
};
`;

async function signup(page, server, email = 'plugine2e@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'Plugin Tester');
  await page.fill('#email', email);
  await page.fill('#password', 'correct-horse-battery-staple-9');
  await Promise.all([
    page.waitForURL(/\/login\?verify=sent/),
    page.click('button[type="submit"]'),
  ]);
  let verifyURL = null;
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline) {
    const m = server.getEmails().join('\n').match(/https?:\/\/127\.0\.0\.1:\d+\/verify-email\?token=[^\s"\\]+/);
    if (m) { verifyURL = m[0]; break; }
    await page.waitForTimeout(100);
  }
  expect(verifyURL).toBeTruthy();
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

async function createPage(page, wsSlug, title) {
  const beforeUrl = page.url();
  await Promise.all([
    page.waitForURL((u) => u.pathname.includes(`/w/${wsSlug}/p/`) && u.href !== beforeUrl),
    page.click('#btn-new-page'),
  ]);
  const pageId = page.url().match(/\/p\/([^/?#]+)/)[1];
  const h1 = page.locator('#page-title-h1[contenteditable]');
  await expect(h1).toBeVisible();
  await h1.click();
  await page.keyboard.press(SELECT_ALL);
  await h1.fill(title);
  await Promise.all([
    page.waitForResponse((r) => r.url().includes(`/api/v1/pages/${pageId}`) && r.request().method() === 'PATCH'),
    h1.blur(),
  ]);
  await page.click('#page-empty-hint');
  await expect(page.locator('#page-blocks .block').first()).toBeVisible({ timeout: 10_000 });
  return pageId;
}

async function dispatchCopy(page) {
  return page.evaluate(() => {
    const dt = new DataTransfer();
    const ev = new ClipboardEvent('copy', { clipboardData: dt, bubbles: true, cancelable: true });
    document.dispatchEvent(ev);
    return { defaultPrevented: ev.defaultPrevented, html: dt.getData('text/html'), plain: dt.getData('text/plain') };
  });
}

async function dispatchPaste(page, { html = '', plain = '' }, selector = null) {
  await page.evaluate(({ h, p, sel }) => {
    const dt = new DataTransfer();
    if (h) dt.setData('text/html', h);
    if (p) dt.setData('text/plain', p);
    const target = sel ? document.querySelector(sel) : (document.activeElement || document.body);
    target.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { h: html, p: plain, sel: selector });
}

test.describe('Frontend Block Plugin Interface (ADR-030)', () => {
  test('zero-Go disk plugin slash insert, lazy mount, commit/undo/reload/search, mixed paste, copy/paste, and zero-JS /pub fallback', async ({ browser }) => {
    test.setTimeout(120_000);
    const server = await startMetisServer({
      prepareDataDir(tmpDir) {
        const dir = path.join(tmpDir, 'plugins', 'test-note-card');
        fs.mkdirSync(dir, { recursive: true });
        fs.writeFileSync(path.join(dir, 'manifest.json'), JSON.stringify(PLUGIN_MANIFEST, null, 2));
        fs.writeFileSync(path.join(dir, 'style.css'), PLUGIN_CSS);
        fs.writeFileSync(path.join(dir, 'index.js'), PLUGIN_JS);
      },
    });
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const pageId = await createPage(page, wsSlug, 'Plugin E2E Page');

      // 1. Insert zero-Go plugin via / slash menu and verify lazy mount + stylesheet load.
      const firstEd = page.locator('#page-blocks .block .block-editable').first();
      await firstEd.click();
      await page.keyboard.type('/card');
      const opt = page.locator('#slash-popover .slash-item[data-insert="test.note-card"]');
      await expect(opt).toBeVisible();
      await opt.click();

      const cardInput = page.locator('.block[data-block-type="test.note-card"] .test-note-card-input').first();
      await expect(cardInput).toBeVisible({ timeout: 10_000 });
      await expect(cardInput).toHaveValue('Initial Card');

      // 2. Edit inside plugin, commit via ctx.commit(), test Undo/Redo, persist across reload, and verify FTS5 search.
      await cardInput.fill('SavedPluginValue99');
      await cardInput.dispatchEvent('change');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // Blur input and undo/redo plugin props via Mod+Z / Mod+Shift+Z.
      await cardInput.blur();
      await page.locator('.block[data-block-type="test.note-card"] .test-note-card-badge').first().click();
      await page.keyboard.press(MOD_Z);
      await expect(cardInput).toHaveValue('Initial Card');
      await page.keyboard.press(MOD_SHIFT_Z);
      await expect(cardInput).toHaveValue('SavedPluginValue99');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // Reload and confirm plugin re-mounts from persisted props.
      await page.reload({ waitUntil: 'networkidle' });
      const reloadedInput = page.locator('.block[data-block-type="test.note-card"] .test-note-card-input').first();
      await expect(reloadedInput).toBeVisible({ timeout: 10_000 });
      await expect(reloadedInput).toHaveValue('SavedPluginValue99');

      // Verify FTS5 search finds the plugin block via _search_text.
      const searchRes = await page.evaluate(async () => {
        const r = await fetch('/api/v1/search?q=SavedPluginValue99');
        return r.json();
      });
      expect(JSON.stringify(searchRes)).toContain('Plugin E2E Page');

      // 3. Mixed external HTML paste (Slack/Word-style: heading + plugin node + paragraph).
      const trailingEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last();
      await trailingEd.click();
      await dispatchPaste(page, {
        html: '<h2>From Slack</h2><div data-note-card="1">Slack Note Card</div><p>After Slack</p>',
        plain: 'From Slack\nSlack Note Card\nAfter Slack',
      });
      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="test.note-card"]')).toHaveCount(2);
      await expect(page.locator('.block[data-block-type="test.note-card"] .test-note-card-input').nth(1)).toHaveValue('Slack Note Card');
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]').last()).toContainText('After Slack');

      // 4. Markdown code-fence paste claiming plugin block (` ```notecard `).
      await page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').last().click();
      await page.keyboard.press('Enter');
      await dispatchPaste(page, {
        plain: '```notecard\nFrom Markdown Fence\n```',
      });
      await expect(page.locator('#page-blocks .block[data-block-type="test.note-card"]')).toHaveCount(3);
      await expect(page.locator('.block[data-block-type="test.note-card"] .test-note-card-input').nth(2)).toHaveValue('From Markdown Fence');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 5. Multi-section copy & paste preserves plugin block alongside core blocks.
      const allBlocks = page.locator('#page-blocks .block');
      await allBlocks.nth(1).locator('.block-editable').click();
      await page.keyboard.down('Shift');
      await allBlocks.nth(3).click({ position: { x: 4, y: 4 } });
      await page.keyboard.up('Shift');
      const clip = await dispatchCopy(page);
      expect(clip.defaultPrevented).toBe(true);
      expect(clip.html).toContain('data-metis-blocks');
      expect(clip.html).toContain('data-note-card');

      const destId = await createPage(page, wsSlug, 'Plugin Paste Destination');
      expect(destId).not.toBe(pageId);
      await page.locator('#page-blocks .block .block-editable').first().click();
      await dispatchPaste(page, clip);
      await expect(page.locator('.block[data-block-type="test.note-card"] .test-note-card-input').first()).toHaveValue('Slack Note Card');
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 6. Publish destination page and verify zero-JS /pub/{slug} renders static _markdown fallback.
      const pubSlug = await page.evaluate(async (pid) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const r = await fetch(`/api/v1/pages/${pid}/share`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ published: true, allow_index: false }),
        });
        const j = await r.json();
        return j.publish?.slug || '';
      }, destId);
      expect(pubSlug).toBeTruthy();

      const anonCtx = await browser.newContext({ javaScriptEnabled: false });
      const anonPage = await anonCtx.newPage();
      await anonPage.goto(`${server.baseURL}/pub/${pubSlug}`, { waitUntil: 'domcontentloaded' });
      await expect(anonPage.locator('.doc-plugin .doc-plugin-fallback')).toContainText('Note Card: Slack Note Card');
      await anonCtx.close();

      await monitor.assertClean('block-plugins-e2e');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
