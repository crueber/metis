import fs from 'node:fs';
import path from 'node:path';
import { chromium } from 'playwright';

const BASE = process.env.SITE_URL || 'http://127.0.0.1:8765/';
const ROOT_URL = BASE.endsWith('/') ? BASE : `${BASE}/`;
const SERVER_URL = new URL('server/', ROOT_URL).toString();
const RELEASE_API_PREFIX = 'https://api.github.com/repos/crueber/metis/releases/';

fs.mkdirSync('../reports', { recursive: true });

const browser = await chromium.launch();
let failed = false;

function fail(message) {
  failed = true;
  console.error(`QA FAIL: ${message}`);
}

function scanSiteForbiddenTerms(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      scanSiteForbiddenTerms(full);
      continue;
    }
    if (!/\.(html|css|js|xml|txt|md)$/i.test(entry.name)) continue;
    const text = fs.readFileSync(full, 'utf8');
    if (/forgejo|packden/i.test(text)) {
      fail(`[site-scan] forbidden forge reference found in ${full}`);
    }
  }
}

scanSiteForbiddenTerms('../site');

function attachListeners(page) {
  const errors = [];
  const badResponses = [];
  page.on('console', (msg) => {
    if (msg.type() !== 'error') return;
    const loc = msg.location()?.url || '';
    if (loc.startsWith(RELEASE_API_PREFIX)) return;
    errors.push(msg.text());
  });
  page.on('pageerror', (err) => errors.push(err.message));
  page.on('response', (res) => {
    if (res.status() < 400) return;
    if (res.url().startsWith(RELEASE_API_PREFIX)) return;
    badResponses.push(`${res.status()} ${res.url()}`);
  });
  return { errors, badResponses };
}

async function scrollFullPage(page, viewport) {
  const height = await page.evaluate(() => document.documentElement.scrollHeight);
  for (let y = 0; y < height; y += Math.floor(viewport.height * 0.8)) {
    await page.evaluate((top) => window.scrollTo(0, top), y);
    await page.waitForTimeout(80);
  }
  await page.waitForTimeout(500);
}

async function collectImageAndOverflow(page) {
  return page.evaluate(() => {
    const imgs = Array.from(document.images);
    return {
      totalImages: imgs.length,
      broken: imgs
        .filter((img) => Boolean(img.getAttribute('src')) && (!img.complete || img.naturalWidth === 0))
        .map((img) => img.currentSrc || img.src),
      shots: imgs
        .filter((img) => /shots\//.test(img.currentSrc || img.src))
        .map((img) => ({
          src: img.currentSrc || img.src,
          naturalWidth: img.naturalWidth,
        })),
      overflow: {
        scroll: document.documentElement.scrollWidth,
        client: document.documentElement.clientWidth,
      },
    };
  });
}

function assertPageClean(label, { errors, badResponses, broken, overflow }) {
  if (errors.length) fail(`[${label}] console/page errors: ${JSON.stringify(errors)}`);
  if (badResponses.length) fail(`[${label}] >=400 responses: ${JSON.stringify(badResponses)}`);
  if (broken.length) fail(`[${label}] broken images: ${JSON.stringify(broken)}`);
  if (overflow.scroll > overflow.client) {
    fail(`[${label}] horizontal overflow: scrollWidth=${overflow.scroll} > clientWidth=${overflow.client}`);
  }
}

async function auditHome(name, viewport) {
  const context = await browser.newContext({ viewport, deviceScaleFactor: 1, reducedMotion: 'reduce' });
  const page = await context.newPage();
  const { errors, badResponses } = attachListeners(page);

  await page.goto(ROOT_URL, { waitUntil: 'networkidle' });
  await page.waitForTimeout(800);
  await page.screenshot({ path: `../reports/site-${name}-hero.png` });

  // Load lazy screenshots and reveal everything before evaluating.
  await scrollFullPage(page, viewport);
  const { broken, overflow } = await collectImageAndOverflow(page);

  const hideFixed = await page.addStyleTag({ content: '.masthead, .skip-link { display: none !important; }' });
  for (const id of ['product', 'use-cases', 'gallery', 'self-host', 'agents', 'download']) {
    const section = page.locator(`#${id}`);
    await section.scrollIntoViewIfNeeded();
    await page.waitForTimeout(500);
    await section.screenshot({ path: `../reports/site-${name}-${id}.png` });
  }

  console.log(JSON.stringify({ page: 'home', name, errors, badResponses, broken, overflow }, null, 2));
  assertPageClean(`home-${name}`, { errors, badResponses, broken, overflow });
  await hideFixed.evaluate((element) => element.remove());

  if (name === 'desktop') {
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.locator('#theme-toggle').click();
    await page.waitForTimeout(300);
    await page.screenshot({ path: '../reports/site-dark-hero.png' });
    await page.locator('#product').scrollIntoViewIfNeeded();
    await page.waitForTimeout(300);
    await page.locator('#product').screenshot({ path: '../reports/site-dark-product.png' });

    await page.locator('#gallery').scrollIntoViewIfNeeded();
    await page.locator('[data-shot]').first().click();
    await page.waitForTimeout(400);
    await page.screenshot({ path: '../reports/site-lightbox.png' });
    await page.keyboard.press('Escape');

    await page.locator('[data-filter="collaborate"]').click();
    await page.waitForTimeout(200);
    const visible = await page.locator('[data-shot]:not(.is-hidden)').count();
    console.log('collaborate shots visible:', visible);
    if (visible < 1) fail('[home-desktop] expected collaborate filter to show >= 1 shot');
    await page.locator('[data-filter="all"]').click();
  }

  if (name === 'mobile') {
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.locator('#menu-toggle').click();
    await page.waitForTimeout(250);
    await page.screenshot({ path: '../reports/site-mobile-menu.png' });
    await page.locator('#menu-toggle').click();

    await page.locator('#gallery').scrollIntoViewIfNeeded();
    await page.locator('[data-shot]').first().click();
    await page.waitForTimeout(400);
    await page.screenshot({ path: '../reports/site-mobile-lightbox.png' });
  }

  await context.close();
}

async function verifyDeployTabs(page) {
  const tabs = page.locator('#deploy [role="tab"]');
  const count = await tabs.count();
  if (count < 2) {
    fail(`[server-desktop] expected >= 2 tabs in #deploy, found ${count}`);
    return;
  }

  const readState = async () => page.evaluate(() => {
    const tabEls = Array.from(document.querySelectorAll('#deploy [role="tab"]'));
    return tabEls.map((tab) => {
      const panelId = tab.getAttribute('aria-controls');
      const panel = panelId ? document.getElementById(panelId) : null;
      return {
        id: tab.id || tab.textContent?.trim(),
        selected: tab.getAttribute('aria-selected'),
        panelId,
        panelExists: Boolean(panel),
        panelHidden: panel ? panel.hidden : null,
      };
    });
  });

  for (let i = 0; i < count; i += 1) {
    await tabs.nth(i).click();
    const state = await readState();
    state.forEach((entry, idx) => {
      const expectedSelected = idx === i ? 'true' : 'false';
      const expectedHidden = idx !== i;
      if (entry.selected !== expectedSelected) {
        fail(`[server-desktop] tab ${entry.id} aria-selected=${entry.selected}, expected ${expectedSelected}`);
      }
      if (!entry.panelExists) {
        fail(`[server-desktop] tab ${entry.id} missing panel #${entry.panelId}`);
      } else if (entry.panelHidden !== expectedHidden) {
        fail(`[server-desktop] panel #${entry.panelId} hidden=${entry.panelHidden}, expected ${expectedHidden}`);
      }
    });
  }

  // Keyboard navigation check (ArrowRight wraps back to first tab)
  await tabs.nth(count - 1).focus();
  await page.keyboard.press('ArrowRight');
  const afterKey = await readState();
  if (afterKey[0].selected !== 'true' || afterKey[0].panelHidden !== false) {
    fail(`[server-desktop] ArrowRight keyboard tab switch failed: ${JSON.stringify(afterKey)}`);
  }
}

async function auditServer(name, viewport) {
  const context = await browser.newContext({ viewport, deviceScaleFactor: 1, reducedMotion: 'reduce' });
  const page = await context.newPage();
  const { errors, badResponses } = attachListeners(page);

  await page.goto(SERVER_URL, { waitUntil: 'networkidle' });
  await page.waitForTimeout(800);

  const title = await page.title();
  if (!title || title.includes('local-first workspace for your machine')) {
    fail(`[server-${name}] document.title was overwritten or empty: ${JSON.stringify(title)}`);
  }

  if (name === 'desktop') {
    await page.screenshot({ path: '../reports/site-server-light.png' });
  } else {
    await page.screenshot({ path: '../reports/site-server-mobile.png' });
  }

  await scrollFullPage(page, viewport);
  const { totalImages, broken, shots, overflow } = await collectImageAndOverflow(page);

  console.log(JSON.stringify({
    page: 'server',
    name,
    title,
    totalImages,
    shotsLoaded: shots.length,
    errors,
    badResponses,
    broken,
    overflow,
  }, null, 2));
  assertPageClean(`server-${name}`, { errors, badResponses, broken, overflow });

  if (totalImages === 0) {
    fail(`[server-${name}] expected at least one image on /server/`);
  }
  for (const expectedShot of ['share-dark', 'workspace-switcher-dark']) {
    const match = shots.find((shot) => shot.src.includes(expectedShot));
    if (!match || match.naturalWidth <= 0) {
      fail(`[server-${name}] expected relative image ${expectedShot} to load with naturalWidth > 0`);
    }
  }

  if (name === 'desktop') {
    await verifyDeployTabs(page);

    await page.evaluate(() => window.scrollTo(0, 0));
    await page.locator('#theme-toggle').click();
    await page.waitForTimeout(300);
    const theme = await page.evaluate(() => document.documentElement.getAttribute('data-theme'));
    if (theme !== 'dark') {
      fail(`[server-desktop] expected dark theme after toggle, got ${theme}`);
    }
    await page.screenshot({ path: '../reports/site-server-dark.png' });

    const hideFixed = await page.addStyleTag({ content: '.masthead, .skip-link { display: none !important; }' });
    for (const id of ['compare', 'capabilities', 'deploy', 'operations']) {
      const section = page.locator(`#${id}`);
      await section.scrollIntoViewIfNeeded();
      await page.waitForTimeout(300);
      await section.screenshot({ path: `../reports/site-server-${id}.png` });
    }
    await page.locator('footer').scrollIntoViewIfNeeded();
    await page.waitForTimeout(200);
    await page.locator('footer').screenshot({ path: '../reports/site-server-footer.png' });
    await hideFixed.evaluate((el) => el.remove());
  }

  await context.close();
}

await auditHome('desktop', { width: 1440, height: 900 });
await auditHome('mobile', { width: 390, height: 844 });
await auditServer('desktop', { width: 1440, height: 900 });
await auditServer('mobile', { width: 390, height: 844 });
await browser.close();

if (failed) process.exitCode = 1;
