import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { Audit, Outcome } from '@siteimprove/alfa-act';
import { Rules } from '@siteimprove/alfa-rules';
import { Playwright } from '@siteimprove/alfa-playwright';
import { expect } from '@playwright/test';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
export const REPO_ROOT = path.resolve(__dirname, '..', '..');
export const METIS_BIN = process.env.METIS_BIN || path.join(REPO_ROOT, 'dist', 'metis');
export const SCREENSHOT_DIR = process.env.METIS_E2E_SCREENSHOT_DIR || path.join(REPO_ROOT, 'reports', 'e2e-screenshots');

fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });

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

async function startLocalSMTP() {
  const emails = [];
  const srv = net.createServer((sock) => {
    let inData = false;
    let buf = '';
    let dataBuf = '';
    sock.write('220 localhost ESMTP\r\n');
    sock.on('data', (chunk) => {
      buf += chunk.toString('utf8');
      while (true) {
        if (inData) {
          const endIdx = buf.indexOf('\r\n.\r\n');
          if (endIdx < 0) return;
          dataBuf += buf.slice(0, endIdx);
          emails.push(dataBuf);
          dataBuf = '';
          inData = false;
          buf = buf.slice(endIdx + 5);
          sock.write('250 OK\r\n');
          continue;
        }
        const nl = buf.indexOf('\r\n');
        if (nl < 0) return;
        const line = buf.slice(0, nl);
        buf = buf.slice(nl + 2);
        const upper = line.toUpperCase();
        if (upper.startsWith('EHLO') || upper.startsWith('HELO')) sock.write('250-localhost\r\n250 OK\r\n');
        else if (upper.startsWith('MAIL FROM') || upper.startsWith('RCPT TO') || upper.startsWith('RSET')) sock.write('250 OK\r\n');
        else if (upper === 'DATA') { inData = true; sock.write('354 End data with <CR><LF>.<CR><LF>\r\n'); }
        else if (upper === 'QUIT') { sock.write('221 Bye\r\n'); sock.end(); }
        else sock.write('250 OK\r\n');
      }
    });
  });
  await new Promise((resolve, reject) => {
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', resolve);
  });
  const addr = srv.address();
  return {
    port: typeof addr === 'object' && addr ? addr.port : 0,
    getEmails: () => [...emails],
    close: () => new Promise((resolve) => srv.close(() => resolve())),
  };
}

async function startMockOIDC() {
  const { publicKey, privateKey } = crypto.generateKeyPairSync('rsa', { modulusLength: 2048 });
  const jwk = {
    ...publicKey.export({ format: 'jwk' }),
    kid: 'e2e-key-1',
    use: 'sig',
    alg: 'RS256',
  };
  let currentUser = {
    sub: 'e2e-owner',
    email: 'smoke-owner@example.com',
    name: 'Smoke Owner',
    groups: ['metis_admin'],
  };
  const codes = new Map();
  let issuer = '';

  const signJWT = (payload) => {
    const headerB64 = Buffer.from(JSON.stringify({ alg: 'RS256', typ: 'JWT', kid: 'e2e-key-1' })).toString('base64url');
    const payloadB64 = Buffer.from(JSON.stringify(payload)).toString('base64url');
    const signingInput = `${headerB64}.${payloadB64}`;
    const sigB64 = crypto.sign('RSA-SHA256', Buffer.from(signingInput), privateKey).toString('base64url');
    return `${signingInput}.${sigB64}`;
  };

  const srv = http.createServer((req, res) => {
    const urlObj = new URL(req.url || '/', issuer);
    if (req.method === 'GET' && urlObj.pathname === '/.well-known/openid-configuration') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({
        issuer,
        authorization_endpoint: `${issuer}/authorize`,
        token_endpoint: `${issuer}/token`,
        jwks_uri: `${issuer}/jwks`,
        userinfo_endpoint: `${issuer}/userinfo`,
        response_types_supported: ['code'],
        subject_types_supported: ['public'],
        id_token_signing_alg_values_supported: ['RS256'],
      }));
      return;
    }
    if (req.method === 'GET' && urlObj.pathname === '/jwks') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ keys: [jwk] }));
      return;
    }
    if (req.method === 'GET' && urlObj.pathname === '/authorize') {
      const redirectURI = urlObj.searchParams.get('redirect_uri');
      const state = urlObj.searchParams.get('state') || '';
      const nonce = urlObj.searchParams.get('nonce') || '';
      const code = crypto.randomBytes(16).toString('hex');
      codes.set(code, { nonce, user: { ...currentUser } });
      const dest = new URL(redirectURI);
      dest.searchParams.set('code', code);
      dest.searchParams.set('state', state);
      res.writeHead(302, { Location: dest.toString() });
      res.end();
      return;
    }
    if (req.method === 'POST' && urlObj.pathname === '/token') {
      let body = '';
      req.on('data', (chunk) => { body += chunk.toString('utf8'); });
      req.on('end', () => {
        const params = new URLSearchParams(body);
        const code = params.get('code') || '';
        const entry = codes.get(code) || { nonce: '', user: { ...currentUser } };
        codes.delete(code);
        const now = Math.floor(Date.now() / 1000);
        const idToken = signJWT({
          iss: issuer,
          sub: entry.user.sub,
          aud: 'metis-e2e',
          exp: now + 3600,
          iat: now,
          nonce: entry.nonce,
          email: entry.user.email,
          email_verified: true,
          name: entry.user.name,
          groups: entry.user.groups,
        });
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          access_token: code,
          token_type: 'Bearer',
          expires_in: 3600,
          id_token: idToken,
        }));
      });
      return;
    }
    if (req.method === 'GET' && urlObj.pathname === '/userinfo') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({
        sub: currentUser.sub,
        email: currentUser.email,
        email_verified: true,
        name: currentUser.name,
        groups: currentUser.groups,
      }));
      return;
    }
    res.writeHead(404);
    res.end();
  });

  await new Promise((resolve, reject) => {
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', resolve);
  });
  const addr = srv.address();
  const port = typeof addr === 'object' && addr ? addr.port : 0;
  issuer = `http://127.0.0.1:${port}`;
  return {
    issuer,
    setUser(u) {
      currentUser = { ...currentUser, ...u };
    },
    close: () => new Promise((resolve) => srv.close(() => resolve())),
  };
}

export async function loginViaOIDC(page, server, user = {}) {
  const email = user.email || 'smoke-owner@example.com';
  server.oidc.setUser({
    sub: user.sub || `sub-${email}`,
    email,
    name: user.name || 'Smoke Owner',
    groups: user.groups || ['metis_admin'],
  });
  await page.goto(`${server.baseURL}/login`, { waitUntil: 'networkidle' });
  await Promise.all([
    page.waitForURL(/\/w\/[^/]+\/home/),
    page.click('a[href^="/auth/oidc/login"]'),
  ]);
  return page.url().match(/\/w\/([^/]+)\/home/)[1];
}

export async function startMetisServer(opts = {}) {
  if (!fs.existsSync(METIS_BIN)) {
    throw new Error(`Compiled binary not found at ${METIS_BIN}`);
  }
  const smtp = await startLocalSMTP();
  const oidc = await startMockOIDC();
  const port = await getFreePort();
  const adminPort = await getFreePort();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'metis-e2e-'));
  if (typeof opts.prepareDataDir === 'function') await opts.prepareDataDir(tmpDir);
  const baseURL = `http://127.0.0.1:${port}`;
  const logs = [];

  const child = spawn(METIS_BIN, ['serve'], {
    cwd: REPO_ROOT,
    env: {
      ...process.env,
      METIS_DEV: '1',
      METIS_MAILER: 'smtp',
      METIS_SMTP_ADDR: `127.0.0.1:${smtp.port}`,
      METIS_SMTP_FROM: 'metis@localhost.test',
      METIS_MODE: 'server',
      METIS_ADDR: `127.0.0.1:${port}`,
      METIS_ADMIN_ADDR: `127.0.0.1:${adminPort}`,
      METIS_BASE_URL: baseURL,
      METIS_DATA_DIR: tmpDir,
      METIS_DB_URL: path.join(tmpDir, 'metis.db'),
      METIS_OIDC_ISSUER: oidc.issuer,
      METIS_OIDC_CLIENT_ID: 'metis-e2e',
      METIS_OIDC_CLIENT_SECRET: 'metis-e2e-secret',
      METIS_OIDC_SCOPES: 'openid profile email groups',
      METIS_OIDC_GROUPS_CLAIM: 'groups',
      METIS_OIDC_GROUP_ADMIN: 'metis_admin',
      METIS_OIDC_GROUP_USER: 'metis_user',
      METIS_OIDC_GROUP_GUEST: 'metis_guest',
      METIS_LOG_LEVEL: 'debug',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  const appendLog = (chunk) => {
    const text = chunk.toString('utf8');
    logs.push(text);
  };
  child.stdout.on('data', appendLog);
  child.stderr.on('data', appendLog);

  const deadline = Date.now() + 15_000;
  let ready = false;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) {
      throw new Error(`metis exited prematurely (${child.exitCode}):\n${logs.join('')}`);
    }
    try {
      const res = await fetch(`${baseURL}/readyz`);
      if (res.ok) {
        ready = true;
        break;
      }
    } catch {
      // waiting for listener
    }
    await new Promise((r) => setTimeout(r, 100));
  }
  if (!ready) {
    child.kill('SIGKILL');
    throw new Error(`metis server failed readiness check within 15s:\n${logs.join('')}`);
  }

  return {
    baseURL,
    port,
    adminPort,
    tmpDir,
    oidc,
    getLogs: () => logs.join(''),
    getEmails: () => smtp.getEmails(),
    async stop() {
      if (child.exitCode === null) {
        child.kill('SIGTERM');
        await new Promise((resolve) => {
          const t = setTimeout(() => {
            child.kill('SIGKILL');
            resolve();
          }, 3000);
          child.once('exit', () => {
            clearTimeout(t);
            resolve();
          });
        });
      }
      await oidc.close();
      await smtp.close();
      fs.rmSync(tmpDir, { recursive: true, force: true });
    },
  };
}

export async function attachStrictMonitors(page) {
  const pageErrors = [];
  const consoleErrors = [];
  const httpErrors = [];
  const allowedRules = [];

  await page.addInitScript(() => {
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push({
        violatedDirective: e.violatedDirective,
        effectiveDirective: e.effectiveDirective,
        blockedURI: e.blockedURI,
        sourceFile: e.sourceFile,
        lineNumber: e.lineNumber,
      });
    });
  });

  page.on('pageerror', (err) => {
    pageErrors.push(String(err && err.stack ? err.stack : err));
  });

  page.on('console', (msg) => {
    if (msg.type() === 'error') {
      const text = msg.text();
      const matched = allowedRules.some((fn) => fn({ type: 'console', text }));
      if (!matched) {
        consoleErrors.push(text);
      }
    }
  });

  page.on('response', (res) => {
    const status = res.status();
    if (status >= 400) {
      const url = res.url();
      const matched = allowedRules.some((fn) => fn({ type: 'http', status, url }));
      if (!matched) {
        httpErrors.push(`${status} ${res.request().method()} ${url}`);
      }
    }
  });

  return {
    allowOnce(predicate) {
      allowedRules.push(predicate);
    },
    async assertClean(contextLabel = 'page') {
      let cspViolations = [];
      try {
        cspViolations = await page.evaluate(() => window.__cspViolations || []);
      } catch {
        // Ignore if page has no document yet
      }
      expect(pageErrors, `[${contextLabel}] Uncaught pageerrors`).toEqual([]);
      expect(cspViolations, `[${contextLabel}] CSP violations`).toEqual([]);
      expect(httpErrors, `[${contextLabel}] Unexpected HTTP 4xx/5xx responses`).toEqual([]);
      expect(consoleErrors, `[${contextLabel}] Console errors`).toEqual([]);
    },
  };
}

// WCAG 2.2 level A/AA rules from Alfa's stable rule set. A rule is included when at
// least one of its WCAG criteria is level A or AA in WCAG 2.2; rules tied only to AAA
// criteria (or to non-WCAG requirements such as ACT techniques) are excluded.
const WCAG_22_AA_RULES = [...Rules.values()].filter((rule) =>
  rule.requirements.some(
    (requirement) =>
      requirement.type === 'criterion' &&
      requirement.level
        .toArray()
        .some(
          ([level, versions]) =>
            (level === 'A' || level === 'AA') && versions.includes('2.2')
        )
  )
);

/**
 * Audits the current page against WCAG 2.2 A/AA with Siteimprove Alfa (MIT) and fails
 * the test with a readable summary when any rule fails.
 */
export async function expectNoA11yViolations(page, label) {
  if (WCAG_22_AA_RULES.length === 0) {
    throw new Error(
      'No WCAG 2.2 A/AA rules resolved from @siteimprove/alfa-rules; refusing to run an empty audit'
    );
  }
  const root = await page.evaluateHandle(() => document);
  let alfaPage;
  try {
    alfaPage = await Playwright.toPage(root);
  } finally {
    await root.dispose();
  }
  const outcomes = await Audit.of(alfaPage, WCAG_22_AA_RULES).evaluate();

  const violations = [];
  for (const outcome of outcomes) {
    if (!Outcome.isFailed(outcome)) continue;
    const messages = [];
    for (const [, expectation] of outcome.expectations) {
      if (expectation.isErr()) messages.push(expectation.getErr().message);
    }
    const criteria = [
      ...new Set(
        outcome.rule.requirements
          .filter((requirement) => requirement.type === 'criterion')
          .map((criterion) => criterion.chapter)
      ),
    ];
    violations.push({
      rule: outcome.rule.uri.split('/').pop(),
      ruleUri: outcome.rule.uri,
      wcag: criteria,
      target: outcome.target ? outcome.target.path() : '(document)',
      messages,
    });
  }

  expect(
    violations,
    `[alfa ${label}] WCAG 2.2 AA violations:\n${JSON.stringify(violations, null, 2)}`
  ).toEqual([]);
}

export async function captureScreenshot(page, filename, description) {
  const fullPath = path.join(SCREENSHOT_DIR, filename);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.screenshot({ path: fullPath, fullPage: false });
  console.log(`Screenshot: ${fullPath} | ${description}`);
  return fullPath;
}
