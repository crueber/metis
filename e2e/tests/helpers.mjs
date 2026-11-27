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
export const METIS_BIN = path.join(REPO_ROOT, 'dist', 'metis');
export const SCREENSHOT_DIR = '/Users/crueber/.gemini/antigravity-cli/brain/9e0b00fa-a13f-479e-9eaf-2b97546744a1/screenshots';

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

export async function startMetisServer() {
  if (!fs.existsSync(METIS_BIN)) {
    throw new Error(`Compiled binary not found at ${METIS_BIN}`);
  }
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
      METIS_MAILER: 'console',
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
      expect(consoleErrors, `[${contextLabel}] Console errors`).toEqual([]);
      expect(httpErrors, `[${contextLabel}] Unexpected HTTP 4xx/5xx responses`).toEqual([]);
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
