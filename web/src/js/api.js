// Metis API fetch wrapper: CSRF header, RFC7807 Problem parsing, and transient retry.
const RETRY = new Set([408, 425, 429, 500, 502, 503, 504]);

export class ApiError extends Error {
  constructor(o) {
    super(o.detail || o.title || `HTTP ${o.status}`);
    Object.assign(this, { name: 'ApiError', code: 'error', title: 'Request failed', detail: '', errors: [], requestId: '', retryAfter: 0 }, o, { retryable: Boolean(o.retryable) });
  }
}

export function getCSRFToken() {
  const m = document.querySelector('meta[name="csrf-token"]')?.content;
  if (m) return m;
  for (const part of (document.cookie || '').split(';')) {
    const i = part.indexOf('='), k = i > 0 ? part.slice(0, i).trim() : '';
    if (k === '__Host-metis_csrf' || k === 'metis_csrf') {
      const v = part.slice(i + 1).trim();
      try { return decodeURIComponent(v); } catch { return v; }
    }
  }
  return '';
}

export async function request(method, url, body, opts = {}) {
  const m = String(method || 'GET').toUpperCase(), headers = new Headers(opts.headers || {});
  headers.set('Accept', 'application/json');
  if (!/^(GET|HEAD|OPTIONS)$/.test(m) && !headers.has('X-CSRF-Token')) { const c = getCSRFToken(); if (c) headers.set('X-CSRF-Token', c); }
  let fetchBody;
  if (body != null) {
    if (body instanceof FormData || typeof body === 'string') fetchBody = body;
    else { if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/json'); fetchBody = JSON.stringify(body); }
  }
  const resp = await fetch(url, { method: m, headers, body: fetchBody, credentials: 'same-origin', signal: opts.signal });
  if (resp.status === 204) return null;
  const p = ((resp.headers.get('Content-Type') || '').toLowerCase().includes('json') ? await resp.json().catch(() => null) : null) || {};
  if (!resp.ok) {
    const ra = resp.headers.get('Retry-After'), n = Number(ra), retryAfter = !ra ? 0 : n > 0 ? n * 1000 : Math.max(0, (Date.parse(ra) || 0) - Date.now());
    throw new ApiError({ status: resp.status, code: p.code || 'http_error', title: p.title || resp.statusText, detail: p.detail || '', retryable: p.retryable ?? RETRY.has(resp.status), errors: p.errors, requestId: p.request_id || resp.headers.get('X-Request-Id') || '', retryAfter, body: p });
  }
  return p;
}

export async function withRetry(fn, { maxAttempts = 3, baseDelayMs = 250, maxDelayMs = 8000 } = {}) {
  let last;
  for (let i = 0; i < maxAttempts; i++) {
    try { return await fn(); } catch (err) {
      last = err;
      if (i === maxAttempts - 1 || (err instanceof ApiError && !RETRY.has(err.status) && !err.retryable)) break;
      const ms = err instanceof ApiError && err.retryAfter > 0 ? Math.min(maxDelayMs, err.retryAfter) : Math.floor(Math.random() * Math.min(maxDelayMs, baseDelayMs * (2 ** i)));
      await new Promise((r) => setTimeout(r, ms));
    }
  }
  throw last;
}

export const get = (u, o) => request('GET', u, undefined, o);
export const post = (u, b, o) => request('POST', u, b, o);
export const patch = (u, b, o) => request('PATCH', u, b, o);
export const del = (u, o) => request('DELETE', u, undefined, o);
export const errMsg = (e, fb) => (e instanceof ApiError ? e.message : fb);

export function uuidv7() {
  const b = crypto.getRandomValues(new Uint8Array(16)), now = BigInt(Date.now());
  for (let i = 0; i < 6; i++) b[i] = Number((now >> BigInt((5 - i) * 8)) & 0xffn);
  b[6] = (b[6] & 0x0f) | 0x70; b[8] = (b[8] & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}
