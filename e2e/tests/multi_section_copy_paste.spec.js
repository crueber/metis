import { test, expect } from '@playwright/test';
import { attachStrictMonitors, startMetisServer } from './helpers.mjs';

const SELECT_ALL = process.platform === 'darwin' ? 'Meta+a' : 'Control+a';
const MOD_B = process.platform === 'darwin' ? 'Meta+b' : 'Control+b';
const MOD_C = process.platform === 'darwin' ? 'Meta+c' : 'Control+c';
const MOD_X = process.platform === 'darwin' ? 'Meta+x' : 'Control+x';
const MOD_Z = process.platform === 'darwin' ? 'Meta+z' : 'Control+z';
const MOD_SHIFT_Z = process.platform === 'darwin' ? 'Meta+Shift+z' : 'Control+Shift+z';

async function signup(page, server, email = 'copypaste@example.com') {
  await page.goto(`${server.baseURL}/signup`, { waitUntil: 'networkidle' });
  await page.fill('#name', 'Copy Paste Tester');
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
  await expect(page.locator('#page-title-h1')).toHaveText(title);
  await page.click('#page-empty-hint');
  await expect(page.locator('#page-blocks .block').first()).toBeVisible({ timeout: 10_000 });
}

async function dispatchCopy(page, type = 'copy') {
  return page.evaluate((evType) => {
    const dt = new DataTransfer();
    const ev = new ClipboardEvent(evType, { clipboardData: dt, bubbles: true, cancelable: true });
    document.dispatchEvent(ev);
    return {
      defaultPrevented: ev.defaultPrevented,
      html: dt.getData('text/html'),
      plain: dt.getData('text/plain'),
    };
  }, type);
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

test.describe('Multi-Section Copy & Paste', () => {
  test('mouse drag-select, shift+click, rich cross-page copy/paste, cut+replace, nested depth, mid-block split, external HTML, and undo/redo', async ({ browser }) => {
    test.setTimeout(120_000);
    const server = await startMetisServer();
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      const wsSlug = await signup(page, server);
      await createPage(page, wsSlug, 'Source Sections');

      // Build rich multi-section content: Heading 2, bold Paragraph, checked To-do, Callout, Code block, Divider, Table, Heading 2
      const firstEd = page.locator('#page-blocks .block .block-editable').first();
      await firstEd.click();
      await page.keyboard.type('## Section One');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Intro with ');
      await page.keyboard.type('bold');
      for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowLeft');
      await page.keyboard.press(MOD_B);
      await page.keyboard.press('ArrowRight');
      await page.keyboard.type(' text');
      await page.keyboard.press('Enter');
      await page.keyboard.type('[] Ship multi-section paste');
      await page.locator('#page-blocks .todo-checkbox').first().check();
      await page.locator('#page-blocks .todo-text').first().click();
      await page.keyboard.press('End');
      await page.keyboard.press('Enter');
      // Empty todo -> Enter converts to paragraph
      await page.keyboard.press('Enter');
      await page.keyboard.type('> Important callout note');
      await page.keyboard.press('Enter');
      await page.keyboard.type('```');
      await page.keyboard.type('fmt.Println("metis")');
      await page.keyboard.press(process.platform === 'darwin' ? 'Meta+Enter' : 'Control+Enter');
      await page.keyboard.type('---');
      await page.keyboard.type('## Section Two');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Closing paragraph');

      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      // 1. Mouse drag-selection across Section One heading down through Section Two heading
      const h2First = page.locator('#page-blocks .block[data-block-type="heading"]').first();
      const h2Second = page.locator('#page-blocks .block[data-block-type="heading"]').nth(1);
      const b1 = await h2First.boundingBox();
      const b2 = await h2Second.boundingBox();
      expect(b1 && b2).toBeTruthy();

      await page.mouse.move(b1.x + 20, b1.y + b1.height / 2);
      await page.mouse.down();
      await page.mouse.move(b2.x + 20, b2.y + b2.height / 2, { steps: 10 });
      await page.mouse.up();

      const selCount = await page.locator('#page-blocks .block.is-selected[data-selected="true"]').count();
      expect(selCount).toBe(7); // H2, P, Todo, Callout, Code, Divider, H2

      // Copy via native copy event (verifies both structured HTML & clean Markdown plain text)
      const copied = await dispatchCopy(page, 'copy');
      expect(copied.defaultPrevented).toBe(true);
      expect(copied.html).toContain('data-metis-blocks');
      expect(copied.plain).toContain('## Section One');
      expect(copied.plain).toContain('- [x] Ship multi-section paste');
      expect(copied.plain).toContain('> Important callout note');
      expect(copied.plain).toContain('fmt.Println("metis")');
      expect(copied.plain).toContain('---');
      expect(copied.plain).toContain('## Section Two');

      // Also verify Mod+C keyboard shortcut does not fail or clear selection
      await page.keyboard.press(MOD_C);
      expect(await page.locator('#page-blocks .block.is-selected').count()).toBe(7);

      // 2. Navigate to a NEW page and paste all 7 blocks across sections -> verify exact fidelity + reload persistence
      await createPage(page, wsSlug, 'Destination Page');
      await dispatchPaste(page, copied, '#page-blocks .block .block-editable');

      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toHaveCount(2);
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"] b')).toContainText('bold');
      await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox')).toBeChecked();
      await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toContainText('Important callout note');
      await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toContainText('fmt.Println("metis")');
      await expect(page.locator('#page-blocks .block[data-block-type="divider"]')).toHaveCount(1);
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toHaveCount(2);
      await expect(page.locator('#page-blocks .block[data-block-type="paragraph"] b')).toContainText('bold');
      await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox')).toBeChecked();
      await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toContainText('Important callout note');
      await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toContainText('fmt.Println("metis")');
      await expect(page.locator('#page-blocks .block[data-block-type="divider"]')).toHaveCount(1);

      // 3. Shift+Click range selection + Cut + Paste over selected blocks + atomic Undo/Redo
      const destH1 = page.locator('#page-blocks .block[data-block-type="heading"]').first();
      const destTodo = page.locator('#page-blocks .block[data-block-type="todo"]').first();
      await destH1.locator('.block-editable').click();
      await destTodo.click({ modifiers: ['Shift'] });
      await expect(page.locator('#page-blocks .block.is-selected')).toHaveCount(3);

      const cutData = await dispatchCopy(page, 'cut');
      expect(cutData.defaultPrevented).toBe(true);
      expect(cutData.plain).toContain('## Section One');
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(0);

      // Select Callout + Code via Shift+Click and paste cut blocks to replace them
      const destCallout = page.locator('#page-blocks .block[data-block-type="callout"]').first();
      const destCode = page.locator('#page-blocks .block[data-block-type="code"]').first();
      await destCallout.locator('.block-editable').click();
      await destCode.click({ modifiers: ['Shift'] });
      await expect(page.locator('#page-blocks .block.is-selected')).toHaveCount(2);

      await dispatchPaste(page, cutData);
      await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toHaveCount(0);
      await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toHaveCount(0);
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toHaveCount(2);

      // Single Mod+Z atomically undoes the entire replace!
      await page.keyboard.press(MOD_Z);
      await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(0);

      // Redo re-applies it!
      await page.keyboard.press(MOD_SHIFT_Z);
      await expect(page.locator('#page-blocks .block[data-block-type="callout"]')).toHaveCount(0);
      await expect(page.locator('#page-blocks .block[data-block-type="todo"]')).toHaveCount(1);
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      // 4. Nested blocks copy/paste + mid-block split paste + external HTML paste
      await createPage(page, wsSlug, 'Nested And HTML');
      const p1 = page.locator('#page-blocks .block .block-editable').first();
      await p1.click();
      await page.keyboard.type('Parent item');
      await page.keyboard.press('Enter');
      await page.keyboard.type('Child item');
      await page.keyboard.press('Tab');
      await expect(page.locator('#page-blocks .block[data-depth="1"]')).toHaveCount(1);

      // Select parent + child and copy/paste below
      const parentBlk = page.locator('#page-blocks .block[data-depth="0"]').first();
      const childBlk = page.locator('#page-blocks .block[data-depth="1"]').first();
      await parentBlk.locator('> .block-body > .block-content .block-editable').click();
      await childBlk.click({ modifiers: ['Shift'] });
      const nestedClip = await dispatchCopy(page, 'copy');
      await page.keyboard.press('Escape');

      // Add a paragraph "Hello world", place caret after "Hello", and paste nested blocks -> splits cleanly!
      await page.click('#slash-trigger');
      await page.click('#slash-opt-paragraph');
      await page.keyboard.type('Hello world');
      for (let i = 0; i < 6; i++) await page.keyboard.press('ArrowLeft');
      await dispatchPaste(page, nestedClip);

      await expect(page.locator('#page-blocks .block[data-depth="1"]')).toHaveCount(2);
      await expect(page.locator('#page-blocks')).toContainText('Hello');
      await expect(page.locator('#page-blocks')).toContainText('world');
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      // Reload verifies nested pasted child persisted under its pasted parent
      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-depth="1"]')).toHaveCount(2);

      // 5. External multi-block HTML paste (sanitizes <script>, preserves headings, bold, links, todo, code, table)
      await page.click('#slash-trigger');
      await page.click('#slash-opt-paragraph');
      const extHTML = '<h2>External Heading</h2><p>Rich <b>bold</b> and <a href="https://example.com">link</a></p><ul><li><input type="checkbox" checked>Done task</li></ul><pre><code class="language-go">x := 42</code></pre><table><thead><tr><th>K</th><th>V</th></tr></thead><tbody><tr><td>a</td><td>b</td></tr></tbody></table><script>window.__xss=1</script>';
      await dispatchPaste(page, { html: extHTML, plain: 'External Heading\nRich bold and link' });

      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toContainText('External Heading');
      await expect(page.locator('#page-blocks a[href="https://example.com"]')).toHaveText('link');
      await expect(page.locator('#page-blocks .block[data-block-type="todo"] .todo-checkbox')).toBeChecked();
      await expect(page.locator('#page-blocks .block[data-block-type="code"]')).toContainText('x := 42');
      await expect(page.locator('#page-blocks .block[data-block-type="table"]')).toContainText('K');
      expect(await page.evaluate(() => Boolean(window.__xss))).toBe(false);
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      await page.reload({ waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks .block[data-block-type="heading"]')).toContainText('External Heading');
      await expect(page.locator('#page-blocks .block[data-block-type="table"]')).toContainText('K');

      // 6. Copy Heading + Table together across sections and paste into a 360px mobile viewport
      const extH = page.locator('#page-blocks .block[data-block-type="heading"]').last();
      const extTbl = page.locator('#page-blocks .block[data-block-type="table"]').last();
      await extH.locator('.block-editable').click();
      await extTbl.click({ modifiers: ['Shift'] });
      const tblClip = await dispatchCopy(page, 'copy');
      expect(tblClip.plain).toContain('| K | V |');
      expect(tblClip.plain).toContain('| a | b |');
      await page.keyboard.press('Escape');

      // 7. Mod+X keyboard cut works when blocks are selected
      const lastTwoA = page.locator('#page-blocks .block[data-block-type="code"]').last();
      const lastTwoB = page.locator('#page-blocks .block[data-block-type="table"]').last();
      await lastTwoA.locator('.block-editable').click();
      await lastTwoB.click({ modifiers: ['Shift'] });
      await page.keyboard.press(MOD_X);
      await expect(page.locator('#page-blocks .block[data-block-type="table"]')).toHaveCount(0);
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      // 8. Verify 360px mobile viewport paste of Heading + Table
      await page.setViewportSize({ width: 360, height: 740 });
      await page.locator('#page-blocks .block .block-editable').last().click();
      await page.keyboard.press('End');
      await dispatchPaste(page, tblClip);
      await expect(page.locator('#page-blocks .block[data-block-type="table"]')).toHaveCount(1);
      await expect(page.locator('#page-blocks .block[data-block-type="table"]')).toContainText('K');
      await expect(page.locator('#page-version-pill')).toHaveText('Saved', { timeout: 10_000 });

      await monitor.assertClean('MultiSectionCopyPaste');
    } finally {
      await context.close();
      await server.stop();
    }
  });
});
