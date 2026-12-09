import { chromium } from 'playwright';
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, '..');
const pageURL = `file://${path.join(root, 'scripts', 'site', 'og-card.html')}`;
const out = path.join(root, 'site', 'assets', 'og.png');
const socialPreviewOut = path.join(root, 'docs', 'social-preview.png');

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1200, height: 630 }, deviceScaleFactor: 2 });
await page.goto(pageURL, { waitUntil: 'networkidle' });
await page.screenshot({ path: out });
await browser.close();

execFileSync('sips', ['-z', '630', '1200', out, '--out', out], { stdio: 'ignore' });
fs.copyFileSync(out, socialPreviewOut);
console.log(`wrote ${path.relative(root, out)} and ${path.relative(root, socialPreviewOut)}`);
