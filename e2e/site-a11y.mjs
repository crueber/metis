import { chromium } from 'playwright';
import { expectNoA11yViolations } from './tests/helpers.mjs';

const BASE = process.env.SITE_URL || 'http://127.0.0.1:8765/';
const browser = await chromium.launch();

async function audit(page, label) {
  try {
    await expectNoA11yViolations(page, label);
    console.log(`a11y ${label}: ok`);
  } catch (error) {
    console.log(`a11y ${label}: FAILED\n${error.message}`);
  }
}

const desktop = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' });
const page = await desktop.newPage();
await page.goto(BASE, { waitUntil: 'networkidle' });
await page.waitForTimeout(500);
await audit(page, 'desktop-light');

await page.locator('#theme-toggle').click();
await page.waitForTimeout(250);
await audit(page, 'desktop-dark');

await page.locator('#gallery').scrollIntoViewIfNeeded();
await page.locator('[data-shot]').first().click();
await page.waitForTimeout(300);
await audit(page, 'lightbox');
await page.keyboard.press('Escape');
await desktop.close();

const mobile = await browser.newContext({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce' });
const mp = await mobile.newPage();
await mp.goto(BASE, { waitUntil: 'networkidle' });
await mp.locator('#menu-toggle').click();
await mp.waitForTimeout(200);
await audit(mp, 'mobile-menu');
await mobile.close();

await browser.close();
