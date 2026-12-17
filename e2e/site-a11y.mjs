import { chromium } from 'playwright';
import { expectNoA11yViolations } from './tests/helpers.mjs';

const BASE = process.env.SITE_URL || 'http://127.0.0.1:8765/';
const ROOT_URL = BASE.endsWith('/') ? BASE : `${BASE}/`;
const SERVER_URL = new URL('server/', ROOT_URL).toString();
const browser = await chromium.launch();
let failed = false;

async function audit(page, label) {
  try {
    await expectNoA11yViolations(page, label);
    console.log(`a11y ${label}: ok`);
  } catch (error) {
    failed = true;
    console.log(`a11y ${label}: FAILED\n${error.message}`);
  }
}

// Home page (/)
const homeDesktop = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' });
const homePage = await homeDesktop.newPage();
await homePage.goto(ROOT_URL, { waitUntil: 'networkidle' });
await homePage.waitForTimeout(500);
await audit(homePage, 'home-desktop-light');

await homePage.locator('#theme-toggle').click();
await homePage.waitForTimeout(250);
await audit(homePage, 'home-desktop-dark');

await homePage.locator('#gallery').scrollIntoViewIfNeeded();
await homePage.locator('[data-shot]').first().click();
await homePage.waitForTimeout(300);
await audit(homePage, 'home-lightbox');
await homePage.keyboard.press('Escape');
await homeDesktop.close();

const homeMobile = await browser.newContext({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce' });
const homeMobilePage = await homeMobile.newPage();
await homeMobilePage.goto(ROOT_URL, { waitUntil: 'networkidle' });
await homeMobilePage.locator('#menu-toggle').click();
await homeMobilePage.waitForTimeout(200);
await audit(homeMobilePage, 'home-mobile-menu');
await homeMobile.close();

// Server page (/server/)
const serverDesktop = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' });
const serverPage = await serverDesktop.newPage();
await serverPage.goto(SERVER_URL, { waitUntil: 'networkidle' });
await serverPage.waitForTimeout(500);
await audit(serverPage, 'server-desktop-light');

await serverPage.locator('#theme-toggle').click();
await serverPage.waitForTimeout(250);
await audit(serverPage, 'server-desktop-dark');
await serverDesktop.close();

const serverMobile = await browser.newContext({ viewport: { width: 390, height: 844 }, reducedMotion: 'reduce' });
const serverMobilePage = await serverMobile.newPage();
await serverMobilePage.goto(SERVER_URL, { waitUntil: 'networkidle' });
await serverMobilePage.locator('#menu-toggle').click();
await serverMobilePage.waitForTimeout(200);
await audit(serverMobilePage, 'server-mobile-menu');
await serverMobile.close();

await browser.close();
if (failed) process.exitCode = 1;
