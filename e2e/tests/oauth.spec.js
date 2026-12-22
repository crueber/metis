import crypto from 'node:crypto';
import http from 'node:http';
import { test, expect } from '@playwright/test';
import {
  attachStrictMonitors,
  expectNoA11yViolations,
  loginViaOIDC,
  startMetisServer,
} from './helpers.mjs';

function pkcePair() {
  const verifier = crypto.randomBytes(32).toString('base64url');
  const challenge = crypto.createHash('sha256').update(verifier).digest('base64url');
  return { verifier, challenge };
}

test.describe('Hosted OAuth 2.1 Consent Flow', () => {
  let server;
  let callbackServer;
  let callbackPort;
  let lastCallbackURL = '';

  test.beforeAll(async () => {
    server = await startMetisServer();
    callbackServer = http.createServer((req, res) => {
      lastCallbackURL = `http://127.0.0.1:${callbackPort}${req.url || '/'}`;
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end('<!doctype html><html lang="en"><head><meta charset="utf-8"><title>OAuth Callback</title></head><body><h1>Callback Received</h1></body></html>');
    });
    await new Promise((resolve, reject) => {
      callbackServer.on('error', reject);
      callbackServer.listen(0, '127.0.0.1', resolve);
    });
    const addr = callbackServer.address();
    callbackPort = typeof addr === 'object' && addr ? addr.port : 0;
  });

  test.afterAll(async () => {
    if (callbackServer) {
      await new Promise((resolve) => callbackServer.close(() => resolve()));
    }
    if (server) await server.stop();
  });

  test('Desktop loopback OAuth consent approve & deny succeed without 403 CSRF or CSP form-action blocks', async ({ browser }) => {
    const redirectURI = `http://127.0.0.1:${callbackPort}/oauth/callback`;
    const regRes = await fetch(`${server.baseURL}/oauth/register`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        client_name: 'Metis Desktop Test',
        redirect_uris: [redirectURI],
        grant_types: ['authorization_code', 'refresh_token'],
        token_endpoint_auth_method: 'none',
      }),
    });
    expect(regRes.status).toBe(201);
    const dcr = await regRes.json();
    expect(dcr.client_id).toBeTruthy();

    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    const monitor = await attachStrictMonitors(page);

    try {
      await loginViaOIDC(page, server, {
        email: 'oauth-e2e@example.com',
        name: 'OAuth E2E User',
        groups: ['metis_admin'],
      });

      const approvePKCE = pkcePair();
      const approveState = 'st-e2e-approve-1';
      const authorizeParams = new URLSearchParams({
        response_type: 'code',
        client_id: dcr.client_id,
        redirect_uri: redirectURI,
        scope: 'mcp metis:read metis:write',
        state: approveState,
        code_challenge: approvePKCE.challenge,
        code_challenge_method: 'S256',
      });

      const consentResp = await page.goto(`${server.baseURL}/oauth/authorize?${authorizeParams.toString()}`, {
        waitUntil: 'networkidle',
      });
      expect(consentResp.status()).toBe(200);
      const consentHeaders = consentResp.headers();
      expect(consentHeaders['referrer-policy']).toBe('strict-origin-when-cross-origin');
      expect(consentHeaders['content-security-policy']).toContain(`form-action 'self' http://127.0.0.1:${callbackPort}`);

      await expect(page.locator('button[name="decision"][value="approve"]')).toBeVisible();
      await expectNoA11yViolations(page, 'oauth-consent');

      lastCallbackURL = '';
      await Promise.all([
        page.waitForURL((u) => u.origin === `http://127.0.0.1:${callbackPort}` && u.pathname === '/oauth/callback'),
        page.click('button[name="decision"][value="approve"]'),
      ]);

      const approvedURL = new URL(page.url());
      expect(approvedURL.searchParams.get('state')).toBe(approveState);
      const code = approvedURL.searchParams.get('code');
      expect(code).toBeTruthy();
      expect(lastCallbackURL).toContain(`code=${encodeURIComponent(code)}`);

      const tokRes = await fetch(`${server.baseURL}/oauth/token`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: new URLSearchParams({
          grant_type: 'authorization_code',
          code,
          redirect_uri: redirectURI,
          client_id: dcr.client_id,
          code_verifier: approvePKCE.verifier,
        }).toString(),
      });
      expect(tokRes.status).toBe(200);
      const tokData = await tokRes.json();
      expect(tokData.access_token).toMatch(/^mts_at_/);
      expect(tokData.refresh_token).toMatch(/^mts_rt_/);

      // Deny path also completes redirect cleanly with error=access_denied
      const denyPKCE = pkcePair();
      const denyState = 'st-e2e-deny-2';
      const denyParams = new URLSearchParams({
        response_type: 'code',
        client_id: dcr.client_id,
        redirect_uri: redirectURI,
        scope: 'mcp metis:read',
        state: denyState,
        code_challenge: denyPKCE.challenge,
        code_challenge_method: 'S256',
      });
      const denyResp = await page.goto(`${server.baseURL}/oauth/authorize?${denyParams.toString()}`, {
        waitUntil: 'networkidle',
      });
      expect(denyResp.status()).toBe(200);

      await Promise.all([
        page.waitForURL((u) => u.origin === `http://127.0.0.1:${callbackPort}` && u.pathname === '/oauth/callback'),
        page.click('button[name="decision"][value="deny"]'),
      ]);
      const deniedURL = new URL(page.url());
      expect(deniedURL.searchParams.get('error')).toBe('access_denied');
      expect(deniedURL.searchParams.get('state')).toBe(denyState);

      await monitor.assertClean('oauth-consent-e2e');
    } finally {
      await context.close();
    }
  });
});
