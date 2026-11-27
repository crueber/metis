// Metis API fetch wrapper: CSRF header, RFC7807 Problem parsing, and transient retry.

const RETRYABLE_STATUSES = new Set([408, 425, 429, 500, 502, 503, 504]);
const NON_RETRYABLE_STATUSES = new Set([400, 401, 403, 404, 409, 410, 413, 422]);

export class ApiError extends Error {
  constructor({ status, code, title, detail, retryable, errors, requestId, retryAfter }) {
    super(detail || title || `HTTP ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = code || 'error';
    this.title = title || 'Request failed';
    this.detail = detail || '';
    this.retryable = Boolean(retryable);
    this.errors = Array.isArray(errors) ? errors : [];
    this.requestId = requestId || '';
    this.retryAfter = retryAfter || 0;
  }
}

export function getCSRFToken() {
  const meta = document.querySelector('meta[name="csrf-token"]');
  if (meta && meta.content) {
    return meta.content;
  }
  const cookies = document.cookie ? document.cookie.split(';') : [];
  for (const part of cookies) {
    const idx = part.indexOf('=');
    if (idx === -1) continue;
    const key = part.slice(0, idx).trim();
    if (key === '__Host-metis_csrf' || key === 'metis_csrf') {
      try {
        return decodeURIComponent(part.slice(idx + 1).trim());
      } catch {
        return part.slice(idx + 1).trim();
      }
    }
  }
  return '';
}

function parseRetryAfter(headerVal) {
  if (!headerVal) return 0;
  const secs = Number(headerVal);
  if (!Number.isNaN(secs) && secs > 0) {
    return secs * 1000;
  }
  const dateMs = Date.parse(headerVal);
  if (!Number.isNaN(dateMs)) {
    return Math.max(0, dateMs - Date.now());
  }
  return 0;
}

export async function request(method, url, body = undefined, opts = {}) {
  const upperMethod = String(method || 'GET').toUpperCase();
  const headers = new Headers(opts.headers || {});
  headers.set('Accept', 'application/json');

  const isSafe = upperMethod === 'GET' || upperMethod === 'HEAD' || upperMethod === 'OPTIONS';
  if (!isSafe) {
    const csrf = getCSRFToken();
    if (csrf && !headers.has('X-CSRF-Token')) {
      headers.set('X-CSRF-Token', csrf);
    }
  }

  let fetchBody;
  if (body !== undefined && body !== null) {
    if (body instanceof FormData || typeof body === 'string') {
      fetchBody = body;
    } else {
      if (!headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
      }
      fetchBody = JSON.stringify(body);
    }
  }

  const response = await fetch(url, {
    method: upperMethod,
    headers,
    body: fetchBody,
    credentials: 'same-origin',
    signal: opts.signal,
  });

  if (response.status === 204) {
    return null;
  }

  const contentType = (response.headers.get('Content-Type') || '').toLowerCase();
  const isJSON = contentType.includes('application/json') || contentType.includes('application/problem+json');
  let parsed = null;
  if (isJSON) {
    try {
      parsed = await response.json();
    } catch {
      parsed = null;
    }
  }

  if (!response.ok) {
    const retryAfter = parseRetryAfter(response.headers.get('Retry-After'));
    if (parsed && typeof parsed === 'object') {
      throw new ApiError({
        status: response.status,
        code: parsed.code,
        title: parsed.title || response.statusText,
        detail: parsed.detail,
        retryable: parsed.retryable ?? RETRYABLE_STATUSES.has(response.status),
        errors: parsed.errors,
        requestId: parsed.request_id || response.headers.get('X-Request-Id') || '',
        retryAfter,
      });
    }
    throw new ApiError({
      status: response.status,
      code: 'http_error',
      title: response.statusText || 'Request failed',
      detail: '',
      retryable: RETRYABLE_STATUSES.has(response.status),
      requestId: response.headers.get('X-Request-Id') || '',
      retryAfter,
    });
  }

  return parsed;
}

export async function withRetry(fn, opts = {}) {
  const maxAttempts = opts.maxAttempts ?? 3;
  const baseDelayMs = opts.baseDelayMs ?? 250;
  const maxDelayMs = opts.maxDelayMs ?? 8000;

  let lastError;
  for (let attempt = 0; attempt < maxAttempts; attempt++) {
    try {
      return await fn();
    } catch (err) {
      lastError = err;
      if (attempt === maxAttempts - 1) break;
      if (err instanceof ApiError) {
        if (NON_RETRYABLE_STATUSES.has(err.status)) break;
        if (!RETRYABLE_STATUSES.has(err.status) && !err.retryable) break;
      }
      const exp = Math.min(maxDelayMs, baseDelayMs * Math.pow(2, attempt));
      const jitter = Math.floor(Math.random() * exp);
      const waitMs = err instanceof ApiError && err.retryAfter > 0 ? Math.min(maxDelayMs, err.retryAfter) : jitter;
      await new Promise((resolve) => setTimeout(resolve, waitMs));
    }
  }
  throw lastError;
}

export const get = (url, opts) => request('GET', url, undefined, opts);
export const post = (url, body, opts) => request('POST', url, body, opts);
export const patch = (url, body, opts) => request('PATCH', url, body, opts);
export const del = (url, opts) => request('DELETE', url, undefined, opts);

export function uuidv7() {
  const bytes = new Uint8Array(16);
  if (globalThis.crypto && crypto.getRandomValues) {
    crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256);
  }
  const now = BigInt(Date.now());
  bytes[0] = Number((now >> 40n) & 0xffn);
  bytes[1] = Number((now >> 32n) & 0xffn);
  bytes[2] = Number((now >> 24n) & 0xffn);
  bytes[3] = Number((now >> 16n) & 0xffn);
  bytes[4] = Number((now >> 8n) & 0xffn);
  bytes[5] = Number(now & 0xffn);
  bytes[6] = (bytes[6] & 0x0f) | 0x70;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
