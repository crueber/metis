import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';
const MOD_ENTER = process.platform === 'darwin' ? 'Meta+Enter' : 'Control+Enter';
const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_SHIFT_Z = process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+Shift+z';

async function signup(page, server, email = 'lists@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'Lists Tester');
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

async function dispatchPaste(page, { html = '', plain = '' }) {
  await page.evaluate(({ h, p }) => {
    const dt = new DataTransfer();
    if (h) dt.setData('text/html', h);
    if (p) dt.setData('text/plain', p);
    (document.activeElement || document.body).dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
  }, { h: html, p: plain });
}

test.describe('Unified Multi-Item Lists (Unordered, Ordered, and To-do)', () => {
  test('shortcuts (* / - / 1. / 1) / []), single-block multi-item Enter/Tab/exit, conversion, paste, undo/redo, persistence, and /pub HTML', async ({ browser }) => {
    test.setTimeout(120_000);
    const server = await startMetisServer();
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      const pageId = await createPage(page, wsSlug, 'Unified Lists Spec');

      // 1. Unordered list via "- " (single block with nested items; empty Enter outdents then exits)
      const firstEd = page.locator('#page-blocks .block .block-editable').first();
      await firstEd.click();
      await page.keyboard.type('- Apples');
      const ulBlock = page.locator('#page-blocks .block[data-block-type="bullet_list"]').first();
      await expect(ulBlock).toBeVisible();
      await page.keyboard.press('Enter');
      await page.keyboard.type('Honeycrisp');
      await page.keyboard.press('Tab');
      await expect(ulBlock.locator('.list-item').nth(1)).toHaveAttribute('data-item-depth', '1');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Gala');
      // Enter creates empty nested item -> Enter outdents to depth 0 -> Enter exits to new paragraph block!
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter');
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]')).toHaveCount(1);
      await expect(ulBlock.locator('.list-item')).toHaveCount(3);

      // 2. Second unordered list via "* "
      await page.keyboard.type('* Star item');
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]')).toHaveCount(2);
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter');

      // 3. Ordered list via "1. " (single block, nested alpha markers, empty Enter exits)
      await page.keyboard.type('1. Step one');
      const olBlock = page.locator('#page-blocks .block[data-block-type="numbered_list"]').first();
      await expect(olBlock).toBeVisible();
      await page.keyboard.press('Enter');
      await page.keyboard.type('Sub alpha');
      await page.keyboard.press('Tab');
      await expect(olBlock.locator('.list-item .list-marker').nth(1)).toHaveText('a.');
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter'); // outdent to depth 0
      await page.keyboard.type('Step two');
      await expect(olBlock.locator('.list-item .list-marker').nth(2)).toHaveText('2.');
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter'); // exit to paragraph
      await expect(olBlock.locator('.list-item')).toHaveCount(3);

      // 4. Ordered list via "3) " (number + punctuation + space preserves start=3!)
      await page.keyboard.type('3) Third start');
      const ol2 = page.locator('#page-blocks .block[data-block-type="numbered_list"]').nth(1);
      await expect(ol2.locator('.list-item .list-marker').first()).toHaveText('3.');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Fourth');
      await expect(ol2.locator('.list-item .list-marker').nth(1)).toHaveText('4.');
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter');

      // 5. Refactored To-do list via "[] " (single block with multiple checkboxes + Tab nesting + Mod+Enter)
      await page.keyboard.type('[] Buy milk');
      const todoBlock = page.locator('#page-blocks .block[data-block-type="todo"]').first();
      await expect(todoBlock).toBeVisible();
      await page.keyboard.press('Enter');
      await page.keyboard.type('Oat milk');
      await page.keyboard.press('Tab');
      await page.keyboard.press(MOD_ENTER);
      await expect(todoBlock.locator('.todo-checkbox').nth(1)).toBeChecked();
      await expect(todoBlock.locator('.todo-item').nth(1)).toHaveAttribute('data-item-depth', '1');
      await page.keyboard.press('Enter');
      await page.keyboard.press('Enter'); // outdent
      await page.keyboard.press('Enter'); // exit to paragraph
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
      await expect(todoBlock.locator('.todo-item')).toHaveCount(2);

      // 6. Undo/Redo on list item edits (remove empty paragraph check: paste external HTML <ul> & <ol> into paragraph)
      await dispatchPaste(page, {
        html: '<ul><li>Slack One</li><li>Slack Two</li></ul><ol><li>Doc A</li><li>Doc B</li></ol>',
        plain: '- Slack One\n- Slack Two\n1. Doc A\n2. Doc B',
      });
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]')).toHaveCount(3);
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]').nth(2).locator('.list-item')).toHaveCount(2);
      await expect(page.locator('#page-blocks .block[data-block-type="numbered_list"]')).toHaveCount(3);
      await expect(page.locator('#page-blocks .block[data-block-type="numbered_list"]').nth(2).locator('.list-item')).toHaveCount(2);

      // 7. Turn bullet_list into numbered_list preserving all items & nested depth!
      const firstUlId = await ulBlock.getAttribute('data-block-id');
      await page.locator(`#b-${firstUlId} [data-block-menu-trigger]`).click({ force: true });
      await page.locator('#block-menu [data-baction="turn-numbered_list"]').click();
      await expect(page.locator(`#b-${firstUlId}`)).toHaveAttribute('data-block-type', 'numbered_list');
      await expect(page.locator(`#b-${firstUlId} .list-item`)).toHaveCount(3);
      await expect(page.locator(`#b-${firstUlId} .list-item .list-marker`).nth(1)).toHaveText('a.');
      // Undo turn-into reverts back to bullet_list!
      await page.keyboard.press(MOD_Z);
      await expect(page.locator(`#b-${firstUlId}`)).toHaveAttribute('data-block-type', 'bullet_list');
      await expect(page.locator(`#b-${firstUlId} .list-item`)).toHaveCount(3);
      // Redo and undo cleanly so first stays bullet_list.
      await page.keyboard.press(MOD_SHIFT_Z);
      await page.keyboard.press(MOD_Z);
      await expect(page.locator(`#b-${firstUlId}`)).toHaveAttribute('data-block-type', 'bullet_list');

      // 8. ArrowDown from empty (<br>) or whitespace-only block, Backspace/Delete removing empty blocks, and Shift+Arrow cross-block highlight + Delete.
      await page.click('#slash-trigger');
      await page.click('#slash-opt-paragraph');
      await page.keyboard.type('BeforeEmpty');
      await page.keyboard.press('Enter');
      await page.keyboard.type('   ');
      await page.keyboard.press('Enter');
      await page.keyboard.type('AfterEmpty');
      await page.keyboard.press('Enter');
      await page.keyboard.type('ThirdPara');

      const wsEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').nth(1);
      await wsEd.click();
      await page.keyboard.press('Home');
      await page.keyboard.press('ArrowDown');
      expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('AfterEmpty');

      // Bogus trailing <br> left by WebKit/Chromium after clearing text does not trap ArrowDown or Delete!
      await page.keyboard.press('ArrowUp');
      await wsEd.evaluate((n) => { n.textContent = ''; n.append(document.createElement('br')); const r = document.createRange(); r.setStart(n, 0); r.collapse(true); const s = getSelection(); s.removeAllRanges(); s.addRange(r); });
      await page.keyboard.press('ArrowDown');
      expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('AfterEmpty');

      // Pressing Delete on that empty (<br>) block removes it and focuses AfterEmpty!
      await page.keyboard.press('ArrowUp');
      await page.keyboard.press('Delete');
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]')).toHaveCount(3);
      expect(await page.evaluate(() => document.activeElement?.textContent?.trim() || '')).toBe('AfterEmpty');

      // Shift+ArrowDown highlights across multiple paragraphs and Delete removes all of them!
      const beforeEd = page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable').first();
      await beforeEd.click();
      await page.keyboard.press('Home');
      await page.keyboard.press('Shift+ArrowRight');
      await page.keyboard.press('Shift+ArrowDown');
      await page.keyboard.press('Shift+ArrowDown');
      await expect(page.locator('#page-blocks .block.is-selected')).toHaveCount(3);
      await page.keyboard.press('Delete');
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]')).toHaveCount(0);

      // 9. Save & reload persistence.
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]')).toHaveCount(3);
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]').first().locator('.list-item')).toHaveCount(3);
      await expect(page.locator('#page-blocks .block[data-block-type="numbered_list"]')).toHaveCount(3);
      await expect(page.locator('#page-blocks .block[data-block-type="numbered_list"]').nth(1).locator('.list-marker').first()).toHaveText('3.');
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-item')).toHaveCount(2);
      await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox').nth(1)).toBeChecked();

      // 9. Zero-JS /pub/{slug} renders semantic <ul>/<ol>/todo lists cleanly.
      const pubSlug = await page.evaluate(async (pid) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const r = await fetch(`/api/v1/pages/${pid}/share`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
          body: JSON.stringify({ published: true, allow_index: false }),
        });
        return (await r.json()).publish?.slug || '';
      }, pageId);
      const anonCtx = await browser.newContext({ javaScriptEnabled: false });
      const anonPage = await anonCtx.newPage();
      await anonPage.goto(`${server.baseURL}/pub/${pubSlug}`, { waitUntil: 'domcontentloaded' });
      await expect(anonPage.locator('ul.doc-bullet-list li')).toHaveCount(6);
      await expect(anonPage.locator('ol.doc-numbered-list li')).toHaveCount(7);
      await expect(anonPage.locator('ul.todo-list li')).toHaveCount(2);
      await anonCtx.close();

      await monitor.assertClean('unified-lists-e2e');
    } finally {
      await context.close();
      await server.stop();
    }
  });

  test('rapid consecutive Backspace and Delete across empty blocks with Wails realtime self-echo', async ({ browser }) => {
    const server = await startMetisServer();
    const context = await browser.newContext();
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);
    let snapshotCalls = 0;
    page.on('request', (req) => { if (req.url().includes('/snapshot')) snapshotCalls++; });

    // Simulate Wails v3 metis:realtime emitting own-origin inv before POST /ops returns.
    await page.addInitScript(() => {
      const listeners = [];
      window.wails = { Events: { On: (ev, fn) => { if (ev === 'metis:realtime') listeners.push(fn); } } };
      const origFetch = window.fetch;
      window.fetch = async (url, opts) => {
        const resp = await origFetch(url, opts);
        if (typeof url === 'string' && url.includes('/ops') && opts?.method === 'POST') {
          const j = await resp.clone().json().catch(() => null);
          if (j?.page_version) {
            const pid = document.querySelector('[data-island="editor"]')?.dataset.pageId;
            const body = JSON.parse(opts.body || '{}');
            for (const fn of listeners) fn({ data: { type: 'inv', topic: `page:${pid}`, version: j.page_version, parts: ['blocks'], origin_conn: body.client_id || '' } });
            await new Promise((r) => setTimeout(r, 30));
          }
        }
        return resp;
      };
    });

    try {
      const wsSlug = await signup(page, server, 'rapid-del@example.com');
      await createPage(page, wsSlug, 'Rapid Delete Test');

      // 1. Saved empty blocks + rapid Backspace x5 (including trailing <b><br></b> wrapper).
      const firstEd = page.locator('#page-blocks .block .block-editable').first();
      await firstEd.click();
      await page.keyboard.type('Anchor');
      for (let i = 0; i < 5; i++) await page.keyboard.press('Enter');
      await expect(page.locator('#page-blocks .block')).toHaveCount(6);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // Inject WebKit-style empty formatting wrapper <b><br></b> in one of the empty blocks.
      await page.locator('#page-blocks .block .block-editable').nth(3).evaluate((n) => {
        n.textContent = '';
        const b = document.createElement('b');
        b.append(document.createElement('br'));
        n.append(b);
      });

      await page.locator('#page-blocks .block .block-editable').last().click();
      for (let i = 0; i < 5; i++) await page.keyboard.press('Backspace');
      await expect(page.locator('#page-blocks .block')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block .block-editable').first()).toHaveText('Anchor');
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      expect(snapshotCalls).toBe(0);

      // 2. Rapid Delete across 5 empty blocks + Shift+ArrowDown delete then rapid Delete without eating Anchor text.
      await page.locator('#page-blocks .block .block-editable').first().click();
      await page.keyboard.press('End');
      for (let i = 0; i < 5; i++) await page.keyboard.press('Enter');
      await expect(page.locator('#page-blocks .block')).toHaveCount(6);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      await page.locator('#page-blocks .block .block-editable').nth(1).click();
      await page.keyboard.press('Shift+ArrowDown');
      await page.keyboard.press('Backspace');
      await expect(page.locator('#page-blocks .block')).toHaveCount(4);
      // Caret lands at the END of Anchor, so 3 rapid Delete presses remove the 3 remaining empty blocks cleanly.
      for (let i = 0; i < 3; i++) await page.keyboard.press('Delete');
      await expect(page.locator('#page-blocks .block')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block .block-editable').first()).toHaveText('Anchor');
      await expect(page.locator('#editor-status-banner')).toHaveClass(/hidden/);
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });

      // 3. Pressing Delete on an empty last item of a multi-item list must NOT delete the entire list.
      await page.keyboard.press('Enter');
      await page.keyboard.type('- KeepItem');
      await page.keyboard.press('Enter');
      const ul = page.locator('#page-blocks .block[data-block-type="bullet_list"]');
      await expect(ul.locator('.list-item')).toHaveCount(2);
      await page.keyboard.press('Delete');
      await expect(ul).toHaveCount(1);
      await expect(ul.locator('.list-item')).toHaveCount(2);

      // 4. Reload confirms all rapid deletions persisted cleanly with zero self-echo snapshot churn.
      await expect(page.locator('#page-version-pill')).toHaveAttribute('data-sync-state', 'synced', { timeout: 10_000 });
      expect(snapshotCalls).toBe(0);
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"] .block-editable')).toHaveText('Anchor');
      await expect(page.locator('#page-blocks .block[data-block-type="bullet_list"]')).toHaveCount(1);

      await monitor.assertClean('rapid-empty-block-delete');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
