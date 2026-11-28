import { spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import AxeBuilder from '@axe-core/playwright';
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

export async function startMetisServer() {
  if (!fs.existsSync(METIS_BIN)) {
    throw new Error(`Compiled binary not found at ${METIS_BIN}`);
  }
  const smtp = await startLocalSMTP();
  const port = await getFreePort();
  const adminPort = await getFreePort();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'metis-e2e-'));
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

export async function runAxeAudit(page, label) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'])
    .analyze();

  const severe = results.violations.filter(
    (v) => v.impact === 'critical' || v.impact === 'serious'
  );
  if (severe.length > 0) {
    const summary = severe.map((v) => ({
      id: v.id,
      impact: v.impact,
      description: v.description,
      helpUrl: v.helpUrl,
      nodes: v.nodes.map((n) => ({
        target: n.target,
        failureSummary: n.failureSummary,
      })),
    }));
    expect(severe, `[axe ${label}] Critical/serious WCAG 2.2 AA violations:\n${JSON.stringify(summary, null, 2)}`).toEqual([]);
  }
}

export async function captureScreenshot(page, filename, description) {
  const fullPath = path.join(SCREENSHOT_DIR, filename);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.screenshot({ path: fullPath, fullPage: false });
  console.log(`Screenshot: ${fullPath} | ${description}`);
  return fullPath;
}
