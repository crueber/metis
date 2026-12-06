import { chromium } from 'playwright';

const BASE = process.env.SITE_URL || 'http://127.0.0.1:8765/';
const browser = await chromium.launch();

async function audit(name, viewport) {
  const context = await browser.newContext({ viewport, deviceScaleFactor: 1, reducedMotion: 'reduce' });
  const page = await context.newPage();
  const errors = [];
  const badResponses = [];
  page.on('console', (msg) => { if (msg.type() === 'error') errors.push(msg.text()); });
  page.on('pageerror', (err) => errors.push(err.message));
  page.on('response', (res) => { if (res.status() >= 400) badResponses.push(`${res.status()} ${res.url()}`); });

  await page.goto(BASE, { waitUntil: 'networkidle' });
  await page.waitForTimeout(800);
  await page.screenshot({ path: `../reports/site-${name}-hero.png` });

  // Load lazy screenshots and reveal everything before evaluating.
  const height = await page.evaluate(() => document.documentElement.scrollHeight);
  for (let y = 0; y < height; y += Math.floor(viewport.height * 0.8)) {
    await page.evaluate((top) => window.scrollTo(0, top), y);
    await page.waitForTimeout(80);
  }
  await page.waitForTimeout(500);

  const broken = await page.evaluate(() => Array.from(document.images)
    .filter((img) => !img.complete || img.naturalWidth === 0)
    .map((img) => img.currentSrc || img.src));
  const overflow = await page.evaluate(() => ({
    scroll: document.documentElement.scrollWidth,
    client: document.documentElement.clientWidth,
  }));

  const hideFixed = await page.addStyleTag({ content: '.masthead, .skip-link { display: none !important; }' });
  for (const id of ['product', 'use-cases', 'gallery', 'self-host', 'agents', 'download']) {
    const section = page.locator(`#${id}`);
    await section.scrollIntoViewIfNeeded();
    await page.waitForTimeout(500);
    await section.screenshot({ path: `../reports/site-${name}-${id}.png` });
  }

  console.log(JSON.stringify({ name, errors, badResponses, broken, overflow }, null, 2));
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

await audit('desktop', { width: 1440, height: 900 });
await audit('mobile', { width: 390, height: 844 });
await browser.close();
