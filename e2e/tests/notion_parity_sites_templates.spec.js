import { test, expect } from '@playwright/test';
import zlib from 'node:zlib';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

const IS_MAC = process.platform === 'darwin';
const MOD_1 = IS_MAC ? 'Meta+1' : 'Control+1';
const MOD_W = IS_MAC ? 'Meta+w' : 'Control+w';

// Pure Node uncompressed STORE ZIP builder using built-in zlib.crc32 (Node 22+/26).
function buildZipBuffer(entries) {
  const localParts = [];
  const centralParts = [];
  let offset = 0;

  for (const [rawName, rawVal] of Object.entries(entries)) {
    const nameBuf = Buffer.from(rawName, 'utf8');
    const dataBuf = Buffer.isBuffer(rawVal) ? rawVal : Buffer.from(String(rawVal), 'utf8');
    const crc = zlib.crc32(dataBuf) >>> 0;

    const lfh = Buffer.alloc(30);
    lfh.writeUInt32LE(0x04034b50, 0);
    lfh.writeUInt16LE(20, 4); // version needed
    lfh.writeUInt16LE(0x0800, 6); // UTF-8
    lfh.writeUInt16LE(0, 8); // STORE
    lfh.writeUInt16LE(0, 10);
    lfh.writeUInt16LE(0, 12);
    lfh.writeUInt32LE(crc, 14);
    lfh.writeUInt32LE(dataBuf.length, 18);
    lfh.writeUInt32LE(dataBuf.length, 22);
    lfh.writeUInt16LE(nameBuf.length, 26);
    lfh.writeUInt16LE(0, 28);

    const cdfh = Buffer.alloc(46);
    cdfh.writeUInt32LE(0x02014b50, 0);
    cdfh.writeUInt16LE(20, 4);
    cdfh.writeUInt16LE(20, 6);
    cdfh.writeUInt16LE(0x0800, 8);
    cdfh.writeUInt16LE(0, 10);
    cdfh.writeUInt16LE(0, 12);
    cdfh.writeUInt16LE(0, 14);
    cdfh.writeUInt32LE(crc, 16);
    cdfh.writeUInt32LE(dataBuf.length, 20);
    cdfh.writeUInt32LE(dataBuf.length, 24);
    cdfh.writeUInt16LE(nameBuf.length, 28);
    cdfh.writeUInt16LE(0, 30);
    cdfh.writeUInt16LE(0, 32);
    cdfh.writeUInt16LE(0, 34);
    cdfh.writeUInt16LE(0, 36);
    cdfh.writeUInt32LE(0, 38);
    cdfh.writeUInt32LE(offset, 42);

    localParts.push(lfh, nameBuf, dataBuf);
    centralParts.push(cdfh, nameBuf);
    offset += lfh.length + nameBuf.length + dataBuf.length;
  }

  const centralBuf = Buffer.concat(centralParts);
  const count = Object.keys(entries).length;
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(0, 4);
  eocd.writeUInt16LE(0, 6);
  eocd.writeUInt16LE(count, 8);
  eocd.writeUInt16LE(count, 10);
  eocd.writeUInt32LE(centralBuf.length, 12);
  eocd.writeUInt32LE(offset, 16);
  eocd.writeUInt16LE(0, 20);

  return Buffer.concat([...localParts, centralBuf, eocd]);
}

// Valid 1x1 blue PNG for upload/import tests.
const TINY_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC',
  'base64',
);

test.describe('Notion Parity 5/5: Migration, Publishing Sites, Page Templates & Desktop Multi-Tab', () => {
  let server;
  let ownerState;
  let wsSlug;
  let wsId;

  async function api(page, method, urlPath, body) {
    return page.evaluate(async ({ method: m, urlPath: u, body: b }) => {
      const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
      const headers = { Accept: 'application/json' };
      if (m !== 'GET') {
        headers['X-CSRF-Token'] = csrf;
        headers['Idempotency-Key'] = crypto.randomUUID();
      }
      if (b !== undefined) headers['Content-Type'] = 'application/json';
      const res = await fetch(u, {
        method: m,
        headers,
        body: b !== undefined ? JSON.stringify(b) : undefined,
      });
      const text = await res.text();
      let data = null;
      try {
        data = JSON.parse(text);
      } catch {
        data = text;
      }
      return { ok: res.ok, status: res.status, data };
    }, { method, urlPath, body });
  }

  test.beforeAll(async ({ browser }) => {
    server = await startMetisServer();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    wsSlug = await loginViaOIDC(page, server, {
      sub: 'sites-owner-sub',
      email: 'sites-owner@example.com',
      name: 'Sites Owner',
      groups: ['metis_admin'],
    });
    const wsRes = await api(page, 'GET', `/api/v1/workspaces`);
    const wsList = wsRes.data?.workspaces || [];
    const active = wsList.find((w) => w.slug === wsSlug) || wsList[0];
    wsId = active.id;
    ownerState = await ctx.storageState();
    await ctx.close();
  });

  test.afterAll(async () => {
    if (server) await server.stop();
  });

  test('Notion & Obsidian/Markdown ZIP importers with preview UI, CSV DB, media & links', async ({ browser }) => {
    const ctx = await browser.newContext({ storageState: ownerState, viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/workspace`, { waitUntil: 'networkidle' });
      await expect(page.locator('#sec-ws-external-import')).toBeVisible();

      const parentID = '0123456789abcdef0123456789abcdef';
      const childID = 'fedcba9876543210fedcba9876543210';
      const csvID = 'aaaa1111bbbb2222cccc3333dddd4444';

      const notionZip = buildZipBuffer({
        [`Handbook ${parentID}.md`]: `# Engineering Handbook\n\nSee [Deploy](Handbook%20${parentID}/Deploy%20${childID}.md).\n\n![Arch](Handbook%20${parentID}/arch.png)\n`,
        [`Handbook ${parentID}/Deploy ${childID}.md`]: `Always check [Tasks](Tasks%20${csvID}.csv).\n`,
        [`Handbook ${parentID}/Tasks ${csvID}.csv`]: 'Title,Status,Points\nShip Sites,Done,5\nImport Vault,Todo,3\n',
        [`Handbook ${parentID}/arch.png`]: TINY_PNG,
      });

      await page.locator('#ext-import-source').selectOption('notion');
      await page.locator('#ext-import-file').setInputFiles({
        name: 'notion-export.zip',
        mimeType: 'application/zip',
        buffer: notionZip,
      });
      await expect(page.locator('#btn-ext-import-preview')).toBeEnabled();
      await expect(page.locator('#btn-ext-import-run')).toBeEnabled();

      // Preview archive first
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/import/notion') && r.url().includes('dry_run=1')),
        page.locator('#btn-ext-import-preview').click(),
      ]);
      const previewBox = page.locator('#ext-import-preview');
      await expect(previewBox).toBeVisible();
      await expect(previewBox).toContainText('Engineering Handbook');
      await expect(previewBox).toContainText('Tasks');
      await expectNoA11yViolations(page, 'Settings-External-Import-Preview');

      // Full Notion import
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/import/notion') && !r.url().includes('dry_run=1')),
        page.locator('#btn-ext-import-run').click(),
      ]);
      await expect(page.locator('#ext-import-status')).toBeVisible();
      await expect(page.locator('#ext-import-status')).toContainText('Imported');

      // Navigate to imported Handbook page and verify UUID stripped + CSV DB & image present
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      const handbookNav = page.locator('#tree-pages a.nav-item', { hasText: 'Engineering Handbook' }).first();
      await expect(handbookNav).toBeVisible();
      await handbookNav.click();
      await expect(page.locator('#page-blocks')).toContainText('Deploy');
      await expect(page.locator('#page-blocks img')).toBeVisible();

      // Obsidian / Markdown vault import with YAML frontmatter & [[wikilinks]]
      await page.goto(`${server.baseURL}/w/${wsSlug}/settings/workspace`, { waitUntil: 'networkidle' });
      const vaultZip = buildZipBuffer({
        'Vault/TargetNote.md': '---\ntitle: Vault Target Note\nicon: "🧭"\n---\n\n> [!TIP] Obsidian\n> Inline math $a^2+b^2=c^2$.\n',
        'Vault/IndexNote.md': '---\ntitle: Vault Index Note\n---\n\nJump to [[TargetNote|Target Guide]].\n',
      });
      await page.locator('#ext-import-source').selectOption('markdown');
      await page.locator('#ext-import-file').setInputFiles({
        name: 'obsidian-vault.zip',
        mimeType: 'application/zip',
        buffer: vaultZip,
      });
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/import/markdown') && !r.url().includes('dry_run=1')),
        page.locator('#btn-ext-import-run').click(),
      ]);
      await expect(page.locator('#ext-import-status')).toContainText('Imported');

      // Open imported Index Note and verify resolved wikilink navigates to Target Note
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      const idxNav = page.locator('#tree-pages a.nav-item', { hasText: 'Vault Index Note' }).first();
      await expect(idxNav).toBeVisible();
      await idxNav.click();
      await expect(page.locator('#page-blocks')).toContainText('Target Guide');

      await monitor.assertClean('Card4-Importers');
    } finally {
      await ctx.close();
    }
  });

  test('Single-page MD/HTML & subtree ZIP exports, Diagram SVG download & Reusable Page Templates Gallery', async ({ browser }) => {
    const ctx = await browser.newContext({ storageState: ownerState, acceptDownloads: true, viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      const createRes = await api(page, 'POST', '/api/v1/pages', {
        workspace_id: wsId,
        title: 'Design Blueprint',
      });
      expect(createRes.ok).toBeTruthy();
      const pageId = createRes.data.page.id;

      // Seed paragraph & mermaid diagram plugin block
      const opRes = await api(page, 'POST', `/api/v1/pages/${pageId}/ops`, {
        base_version: createRes.data.page.version,
        atomic: true,
        ops: [
          {
            op_id: '019b0000-0000-7000-8000-000000000001',
            kind: 'insert',
            client_block_id: '019b0000-0000-7000-8000-000000000101',
            type: 'paragraph',
            props: { props_schema_version: 1, text: [{ t: 'text', v: 'Standard architecture overview paragraph.' }] },
          },
          {
            op_id: '019b0000-0000-7000-8000-000000000002',
            kind: 'insert',
            client_block_id: '019b0000-0000-7000-8000-000000000102',
            after_id: '019b0000-0000-7000-8000-000000000101',
            type: 'diagram',
            props: { props_schema_version: 1, source: 'flowchart LR\nA[Client] --> B[Metis]' },
          },
        ],
      });
      expect(opRes.ok).toBeTruthy();

      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${pageId}`, { waitUntil: 'networkidle' });
      await expect(page.locator('#page-blocks')).toContainText('Standard architecture overview');

      // 1. Export as Markdown (.md)
      await page.locator('#page-menu-btn').click();
      const [mdDl] = await Promise.all([
        page.waitForEvent('download'),
        page.locator('#page-menu [data-paction="export-md"]').click(),
      ]);
      expect(mdDl.suggestedFilename()).toMatch(/\.md$/);

      // 2. Export as HTML (.html)
      await page.locator('#page-menu-btn').click();
      const [htmlDl] = await Promise.all([
        page.waitForEvent('download'),
        page.locator('#page-menu [data-paction="export-html"]').click(),
      ]);
      expect(htmlDl.suggestedFilename()).toMatch(/\.html$/);

      // 3. Verify subtree ZIP export endpoint returns 200 application/zip
      const zipCheck = await page.evaluate(async (pid) => {
        const res = await fetch(`/api/v1/pages/${pid}/export?format=md&include_subpages=1`);
        return { status: res.status, ct: res.headers.get('content-type') || '' };
      }, pageId);
      expect(zipCheck.status).toBe(200);
      expect(zipCheck.ct).toContain('application/zip');

      // 4. Diagram SVG download button
      const svgBtn = page.locator('.block[data-block-type="diagram"] .dia-actions button[aria-label="Download SVG"]');
      await expect(svgBtn).toBeVisible({ timeout: 5000 });
      const [svgDl] = await Promise.all([
        page.waitForEvent('download'),
        svgBtn.click(),
      ]);
      expect(svgDl.suggestedFilename()).toMatch(/\.svg$/);

      // 5. Save as template -> open Template Gallery -> edit -> instantiate -> delete
      await page.locator('#page-menu-btn').click();
      await page.locator('#page-menu [data-paction="save-template"]').click();
      const saveModal = page.locator('#tpl-save-modal');
      await expect(saveModal).toBeVisible();
      await page.locator('#tpl-save-name').fill('Design Spec Template');
      await page.locator('#tpl-save-desc').fill('Reusable architecture starter');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/templates') && r.request().method() === 'POST'),
        saveModal.locator('button[type="submit"]').click(),
      ]);
      await expect(saveModal).toBeHidden();

      // Open Template Gallery from sidebar split menu (on clean Home view)
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });
      await page.locator('#btn-new-menu').click();
      await page.locator('#new-page-menu [data-open-tpl-gallery]').click();
      const gallery = page.locator('#tpl-gallery-modal');
      await expect(gallery).toBeVisible();
      await expect(gallery).toContainText('Design Spec Template');
      await expectNoA11yViolations(page, 'Template-Gallery-Modal');

      // Instantiate template
      const card = gallery.locator('.tpl-card', { hasText: 'Design Spec Template' }).first();
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        card.locator('button', { hasText: 'Use' }).click(),
      ]);
      await expect(page.locator('#page-blocks')).toContainText('Standard architecture overview paragraph.');

      // Reopen gallery and delete custom template cleanly
      await page.locator('#btn-new-menu').click();
      await page.locator('#new-page-menu [data-open-tpl-gallery]').click();
      await expect(page.locator('#tpl-gallery-modal')).toBeVisible();
      const card2 = page.locator('#tpl-gallery-modal .tpl-card', { hasText: 'Design Spec Template' }).first();
      await card2.locator('button', { hasText: 'Delete' }).click();
      const confirmDel = page.locator('dialog.modal-sm[open] button', { hasText: 'Confirm' });
      await expect(confirmDel).toBeVisible();
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/templates/') && r.request().method() === 'DELETE'),
        confirmDel.click(),
      ]);
      await expect(page.locator('#tpl-gallery-modal')).not.toContainText('Design Spec Template');
      await page.locator('#close-tpl-gallery').click();

      await monitor.assertClean('Card4-Exports-Templates');
    } finally {
      await ctx.close();
    }
  });

  test('Published Metis Site (subtrees, custom slug, OG SEO, sitemap, duplicate) & Desktop Multi-Tab Strip', async ({ browser }) => {
    const ctx = await browser.newContext({ storageState: ownerState, viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    const monitor = await attachStrictMonitors(page);
    const anonCtx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const pubPage = await anonCtx.newPage();
    const pubMon = await attachStrictMonitors(pubPage);

    try {
      await page.goto(`${server.baseURL}/w/${wsSlug}/home`, { waitUntil: 'networkidle' });

      // Create Site Root, Public Child, and Restricted Child
      const rootRes = await api(page, 'POST', '/api/v1/pages', { workspace_id: wsId, title: 'Engineering Docs' });
      const rootId = rootRes.data.page.id;
      await api(page, 'POST', `/api/v1/pages/${rootId}/ops`, {
        base_version: rootRes.data.page.version,
        atomic: true,
        ops: [{
          op_id: '019b0000-0000-7000-8000-000000000201',
          kind: 'insert',
          client_block_id: '019b0000-0000-7000-8000-000000000301',
          type: 'paragraph',
          props: { props_schema_version: 1, text: [{ t: 'text', v: 'Welcome to the public engineering knowledge portal.' }] },
        }],
      });

      const pubChildRes = await api(page, 'POST', '/api/v1/pages', {
        workspace_id: wsId,
        parent_page_id: rootId,
        title: 'API Reference',
      });
      const pubChildId = pubChildRes.data.page.id;
      await api(page, 'POST', `/api/v1/pages/${pubChildId}/ops`, {
        base_version: pubChildRes.data.page.version,
        atomic: true,
        ops: [{
          op_id: '019b0000-0000-7000-8000-000000000202',
          kind: 'insert',
          client_block_id: '019b0000-0000-7000-8000-000000000302',
          type: 'paragraph',
          props: { props_schema_version: 1, text: [{ t: 'text', v: 'API endpoint conventions and examples.' }] },
        }],
      });

      const secretRes = await api(page, 'POST', '/api/v1/pages', {
        workspace_id: wsId,
        parent_page_id: rootId,
        title: 'Secret Credentials',
      });
      expect(secretRes.ok).toBeTruthy();
      const secretId = secretRes.data.page.id;
      const restrictRes = await api(page, 'PATCH', `/api/v1/pages/${secretId}/share`, { restricted: true });
      expect(restrictRes.ok).toBeTruthy();

      // Configure Publish Settings + Custom Slug + Metis Site toggles via Share modal UI
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${rootId}`, { waitUntil: 'networkidle' });
      await page.locator('#open-share').click();
      await page.locator('[data-share-tab="publish"]').click();

      for (const tog of ['#pub-toggle', '#index-toggle', '#pub-subpages-toggle', '#pub-duplicate-toggle']) {
        await Promise.all([
          page.waitForResponse((r) => r.url().includes('/share') && r.request().method() === 'PATCH'),
          page.locator(tog).click(),
        ]);
      }
      await page.locator('#pub-custom-slug').fill('eng-site');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/share') && r.request().method() === 'PATCH'),
        page.locator('#pub-slug-save').click(),
      ]);
      await expect(page.locator('#pub-url-field')).toContainText(`/pub/${wsSlug}/eng-site`);
      await page.locator('#done-share').click();

      // Verify /robots.txt and /sitemap.xml
      const robotsResp = await pubPage.goto(`${server.baseURL}/robots.txt`);
      expect(robotsResp.status()).toBe(200);
      const robotsTxt = await pubPage.locator('body').innerText();
      expect(robotsTxt).toContain('Allow: /pub/');
      expect(robotsTxt).toContain('Sitemap:');

      const sitemapRes = await pubPage.evaluate(async () => {
        const r = await fetch('/sitemap.xml');
        return { status: r.status, xml: await r.text() };
      });
      expect(sitemapRes.status).toBe(200);
      expect(sitemapRes.xml).toContain(`/pub/${wsSlug}/eng-site`);
      expect(sitemapRes.xml).toContain(pubChildId);
      expect(sitemapRes.xml).not.toContain(secretId);

      // Anonymous visitor visits Metis Site root -> verify OG SEO, sidebar nav, child nav & 404 restricted child
      await pubPage.goto(`${server.baseURL}/pub/${wsSlug}/eng-site`, { waitUntil: 'networkidle' });
      const ogTitle = await pubPage.locator('meta[property="og:title"]').getAttribute('content');
      expect(ogTitle).toContain('Engineering Docs');
      const siteNav = pubPage.locator('#public-site-nav');
      await expect(siteNav).toBeVisible();
      await expect(siteNav).toContainText('API Reference');
      await expect(siteNav).not.toContainText('Secret Credentials');
      await expectNoA11yViolations(pubPage, 'Public-Site-Desktop');

      // Navigate into child page via public sidebar
      await siteNav.locator('a', { hasText: 'API Reference' }).click();
      await expect(pubPage).toHaveURL(new RegExp(`/pub/${wsSlug}/eng-site/${pubChildId}`));
      await expect(pubPage.locator('.public-canvas')).toContainText('API endpoint conventions');

      // Restricted child must 404
      pubMon.allowOnce((ev) => (ev.type === 'http' && ev.status === 404 && ev.url.includes(secretId)) || (ev.type === 'console' && ev.text.includes('404')));
      const secResp = await pubPage.goto(`${server.baseURL}/pub/${wsSlug}/eng-site/${secretId}`);
      expect(secResp.status()).toBe(404);

      // Mobile 360x800 drawer toggle + WCAG check + no horizontal overflow
      await pubPage.setViewportSize({ width: 360, height: 800 });
      await pubPage.goto(`${server.baseURL}/pub/${wsSlug}/eng-site`, { waitUntil: 'networkidle' });
      await pubPage.locator('#public-nav-toggle').click();
      await expect(pubPage.locator('#public-site-nav')).toBeVisible();
      const mobOverflow = await pubPage.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
      expect(mobOverflow).toBe(false);
      await expectNoA11yViolations(pubPage, 'Public-Site-Mobile');

      // Authenticated user clicks "Duplicate as template" on published site -> clones to workspace
      await page.goto(`${server.baseURL}/pub/${wsSlug}/eng-site`, { waitUntil: 'networkidle' });
      await expect(page.locator('#public-duplicate-btn')).toBeVisible();
      await Promise.all([
        page.waitForURL(new RegExp(`/w/${wsSlug}/p/`)),
        page.locator('#public-duplicate-btn').click(),
      ]);
      await expect(page.locator('#page-blocks')).toContainText('Welcome to the public engineering knowledge portal.');

      // Desktop Multi-Tab Strip (?desktop_tabs=1): New tab, Mod+Click link, Mod+1, Mod+W, persistence
      await page.goto(`${server.baseURL}/w/${wsSlug}/p/${rootId}?desktop_tabs=1`, { waitUntil: 'networkidle' });
      const strip = page.locator('#desktop-tab-strip');
      await expect(strip).toBeVisible();
      await expect(strip.locator('.dt-tab')).toHaveCount(1);

      await page.locator('#dt-new-tab').click();
      await expect(strip.locator('.dt-tab')).toHaveCount(2);

      // Mod+Click sidebar page link opens 3rd tab
      const navLink = page.locator('#tree-pages a.nav-item', { hasText: 'API Reference' }).first();
      await navLink.click({ modifiers: [IS_MAC ? 'Meta' : 'Control'] });
      await expect(strip.locator('.dt-tab')).toHaveCount(3);
      await expect(page.locator('#page-title-h1')).toContainText('API Reference');

      // Switch to tab 1 via Mod+1
      await page.keyboard.press(MOD_1);
      await expect(strip.locator('.dt-tab').first()).toHaveAttribute('aria-selected', 'true');

      // Close active tab via Mod+W
      await page.keyboard.press(MOD_W);
      await expect(strip.locator('.dt-tab')).toHaveCount(2);
      await expectNoA11yViolations(page, 'Desktop-Multi-Tab-Strip');

      await pubMon.assertClean('Card4-PublicSite');
      await monitor.assertClean('Card4-MultiTab');
    } finally {
      await anonCtx.close();
      await ctx.close();
    }
  });
});
