import { execFile, spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';
import { chromium } from '@playwright/test';
import { SCREENSHOT_DIR, startMetisServer } from './tests/helpers.mjs';

const execFileAsync = promisify(execFile);
const OBSCURA_BIN = process.env.OBSCURA_BIN || path.join(os.homedir(), '.local', 'bin', 'obscura');

async function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

async function runObscuraCheck() {
  const report = {
    obscuraVersion: null,
    cliFetchLogin: null,
    cliFetchOAuthMeta: null,
    cdpConnect: null,
  };

  const { stdout: verOut } = await execFileAsync(OBSCURA_BIN, ['--version']);
  report.obscuraVersion = verOut.trim();

  const server = await startMetisServer();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'metis-obscura-'));
  let obscuraServeProc = null;

  try {
    // 1) Obscura CLI fetch + screenshot against /login (OIDC sign-in page)
    const loginShot = path.join(SCREENSHOT_DIR, 'obscura-login.png');
    const loginRes = await execFileAsync(OBSCURA_BIN, [
      '--allow-private-network',
      'fetch',
      `${server.baseURL}/login`,
      '--dump',
      'text',
      '--eval',
      'JSON.stringify({title: document.title, theme: document.documentElement.dataset.theme, hasOIDCLogin: !!document.querySelector("a[href*=\\"/auth/oidc/login\\"]")})',
      '--screenshot',
      loginShot,
    ], { timeout: 25_000 });
    const loginStat = fs.existsSync(loginShot) ? fs.statSync(loginShot) : null;
    let loginEval = {};
    try {
      const parsed = JSON.parse(loginRes.stdout);
      loginEval = typeof parsed.evaluation === 'string' ? JSON.parse(parsed.evaluation) : (parsed.evaluation || {});
    } catch {
      loginEval = {};
    }
    report.cliFetchLogin = {
      ok: Boolean(loginStat && loginStat.size > 1000 && loginEval.hasOIDCLogin === true),
      screenshotPath: loginShot,
      screenshotBytes: loginStat ? loginStat.size : 0,
      stdoutSnippet: loginRes.stdout.trim().slice(0, 300),
    };
    console.log(`Screenshot: ${loginShot} | Obscura CLI render of /login`);

    // 2) Obscura CLI fetch against /.well-known/oauth-authorization-server
    const oauthMetaRes = await execFileAsync(OBSCURA_BIN, [
      '--allow-private-network',
      'fetch',
      `${server.baseURL}/.well-known/oauth-authorization-server`,
      '--dump',
      'original',
    ], { timeout: 25_000 });
    let oauthMeta = null;
    try {
      oauthMeta = JSON.parse(oauthMetaRes.stdout.trim());
    } catch {
      oauthMeta = null;
    }
    report.cliFetchOAuthMeta = {
      ok: Boolean(oauthMeta && oauthMeta.authorization_endpoint && oauthMeta.token_endpoint && oauthMeta.registration_endpoint),
      issuer: oauthMeta ? oauthMeta.issuer : null,
    };

    // 3) Obscura CDP server (`obscura serve --allow-private-network`) + Playwright `connectOverCDP`
    const cdpPort = await getFreePort();
    const readyFile = path.join(tmpDir, 'obscura-ready.txt');
    const serveLogs = [];
    obscuraServeProc = spawn(
      OBSCURA_BIN,
      [
        'serve',
        '--allow-private-network',
        '--port',
        String(cdpPort),
        '--ready-file',
        readyFile,
      ],
      { stdio: ['ignore', 'pipe', 'pipe'] }
    );
    obscuraServeProc.stdout.on('data', (c) => serveLogs.push(c.toString('utf8')));
    obscuraServeProc.stderr.on('data', (c) => serveLogs.push(c.toString('utf8')));

    const deadline = Date.now() + 15_000;
    while (Date.now() < deadline && !fs.existsSync(readyFile)) {
      if (obscuraServeProc.exitCode !== null) {
        throw new Error(`obscura serve exited early (${obscuraServeProc.exitCode}): ${serveLogs.join('')}`);
      }
      await new Promise((r) => setTimeout(r, 100));
    }
    if (!fs.existsSync(readyFile)) {
      throw new Error(`obscura serve did not write ready-file within 15s: ${serveLogs.join('')}`);
    }

    const cdpUrl = `http://127.0.0.1:${cdpPort}`;
    try {
      const browser = await chromium.connectOverCDP(cdpUrl, { timeout: 15_000 });
      try {
        const contexts = browser.contexts();
        const ctx = contexts.length > 0 ? contexts[0] : await browser.newContext();
        const page = ctx.pages().length > 0 ? ctx.pages()[0] : await ctx.newPage();
        await page.goto(`${server.baseURL}/login`, { waitUntil: 'load', timeout: 15_000 });
        const info = await page.evaluate(() => ({
          title: document.title,
          theme: document.documentElement.dataset.theme,
          bgCanvas: getComputedStyle(document.documentElement).getPropertyValue('--bg-canvas').trim(),
          oidcLinks: document.querySelectorAll('a[href*="/auth/oidc/login"]').length,
        }));
        const cdpShot = path.join(SCREENSHOT_DIR, 'obscura-cdp-login.png');
        await page.screenshot({ path: cdpShot });
        const shotStat = fs.statSync(cdpShot);
        report.cdpConnect = {
          ok: true,
          cdpUrl,
          info,
          screenshotPath: cdpShot,
          screenshotBytes: shotStat.size,
        };
        console.log(`Screenshot: ${cdpShot} | Obscura CDP Playwright render of /login`);
      } finally {
        await browser.close();
      }
    } catch (cdpErr) {
      report.cdpConnect = {
        ok: false,
        cdpUrl,
        error: String(cdpErr && cdpErr.message ? cdpErr.message : cdpErr),
      };
    }
  } finally {
    if (obscuraServeProc && obscuraServeProc.exitCode === null) {
      obscuraServeProc.kill('SIGTERM');
    }
    fs.rmSync(tmpDir, { recursive: true, force: true });
    await server.stop();
  }

  console.log('OBSCURA_REPORT=' + JSON.stringify(report, null, 2));
  if (!report.cliFetchLogin?.ok || !report.cliFetchOAuthMeta?.ok) {
    process.exitCode = 1;
  }
}

runObscuraCheck().catch((err) => {
  console.error(err);
  process.exit(1);
});
