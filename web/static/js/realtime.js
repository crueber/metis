// Dual Realtime Client Adapter (Wails v3 Events in standalone, WebSocket metis.v1 on server).
// Zero frameworks, zero external dependencies, single connection per tab.

import { post } from './api.js';
import { clearChildren, el, readBootstrap } from './dom.js';

const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000];
const handlers = new Set();
const statusHandlers = new Set();
const topicSince = new Map();
const activeTopics = new Set();

let initialized = false;
let mode = 'idle'; // 'idle' | 'wails' | 'ws'
let status = typeof navigator !== 'undefined' && !navigator.onLine ? 'offline' : 'connecting';
let ws = null;
let connId = '';
let epoch = '';
let maxSince = 0;
let reconnectIdx = 0;
let reconnectTimer = null;
let connecting = false;
let wailsUnsub = null;

function notifyStatus(next) {
  status = next;
  for (const fn of statusHandlers) {
    try { fn(next, mode); } catch { /* ignore listener error */ }
  }
}

function dispatchFrame(frame) {
  if (!frame || typeof frame !== 'object') return;
  if (typeof frame.version === 'number' && frame.topic) {
    const prev = topicSince.get(frame.topic) || 0;
    if (frame.version > prev) topicSince.set(frame.topic, frame.version);
    if (frame.version > maxSince) maxSince = frame.version;
  }
  if (frame.type === 'hello') {
    connId = frame.conn_id || connId;
    epoch = frame.epoch || epoch;
    sendSub();
  } else if (frame.type === 'subscribed') {
    if (frame.epoch) epoch = frame.epoch;
    if (frame.versions && typeof frame.versions === 'object') {
      for (const [k, v] of Object.entries(frame.versions)) {
        if (typeof v === 'number') {
          topicSince.set(k, v);
          if (v > maxSince) maxSince = v;
        }
      }
    }
  }
  for (const entry of handlers) {
    if (!entry.topics || entry.topics.length === 0 || matchesEntry(entry.topics, frame)) {
      try { entry.fn(frame); } catch { /* ignore handler error */ }
    }
  }
}

function matchesEntry(topics, frame) {
  if (topics.includes('*')) return true;
  if (frame.topic && topics.includes(frame.topic)) return true;
  if (frame.page_id && topics.includes(`page:${frame.page_id}`)) return true;
  if (frame.workspace_id && (topics.includes(`tree:${frame.workspace_id}`) || topics.includes(`presence:${frame.workspace_id}`))) return true;
  if (frame.type === 'hello' || frame.type === 'subscribed' || frame.type === 'acl.changed' || frame.type === 'error') return true;
  return false;
}

function sendSub() {
  if (mode !== 'ws' || !ws || ws.readyState !== WebSocket.OPEN || activeTopics.size === 0) return;
  const payload = {
    type: 'sub',
    topics: Array.from(activeTopics),
    since: maxSince,
  };
  if (epoch) payload.epoch = epoch;
  try {
    ws.send(JSON.stringify(payload));
  } catch { /* ignore send during close */ }
}

function scheduleReconnect() {
  if (mode !== 'ws' || reconnectTimer) return;
  if (typeof navigator !== 'undefined' && !navigator.onLine) {
    notifyStatus('offline');
    return;
  }
  const delay = BACKOFF_MS[Math.min(reconnectIdx, BACKOFF_MS.length - 1)];
  reconnectIdx += 1;
  notifyStatus('connecting');
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    connectWebSocket();
  }, delay);
}

async function connectWebSocket() {
  if (connecting || (ws && ws.readyState === WebSocket.OPEN)) return;
  if (typeof navigator !== 'undefined' && !navigator.onLine) {
    notifyStatus('offline');
    return;
  }
  if (typeof WebSocket === 'undefined') return;
  connecting = true;
  notifyStatus('connecting');
  try {
    const ticketRes = await post('/api/v1/ws-ticket', {});
    const ticket = ticketRes?.ticket;
    if (!ticket) throw new Error('missing ws ticket');
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const url = `${proto}//${window.location.host}/api/v1/ws?ticket=${encodeURIComponent(ticket)}&since=${encodeURIComponent(String(maxSince))}`;
    const sock = new WebSocket(url, 'metis.v1');
    ws = sock;
    sock.addEventListener('open', () => {
      reconnectIdx = 0;
      notifyStatus('connected');
      sendSub();
    });
    sock.addEventListener('message', (ev) => {
      if (typeof ev.data !== 'string') return;
      try {
        dispatchFrame(JSON.parse(ev.data));
      } catch { /* ignore malformed frame */ }
    });
    sock.addEventListener('close', () => {
      if (ws === sock) ws = null;
      scheduleReconnect();
    });
    sock.addEventListener('error', () => {
      try { sock.close(); } catch { /* ignore */ }
    });
  } catch {
    scheduleReconnect();
  } finally {
    connecting = false;
  }
}

function ensureStarted() {
  if (initialized) return;
  initialized = true;
  const bootstrap = readBootstrap();
  if (!bootstrap.user_id && !bootstrap.workspace_id) return;

  if (typeof window !== 'undefined' && typeof window.wails?.Events?.On === 'function') {
    mode = 'wails';
    wailsUnsub = window.wails.Events.On('metis:realtime', (ev) => {
      const frame = ev && typeof ev === 'object' && 'data' in ev ? ev.data : ev;
      dispatchFrame(frame);
    });
    notifyStatus('connected');
    return;
  }

  if (bootstrap.is_standalone) {
    mode = 'wails';
    notifyStatus(typeof navigator !== 'undefined' && !navigator.onLine ? 'offline' : 'connected');
    return;
  }

  mode = 'ws';
  window.addEventListener('online', () => {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
    reconnectIdx = 0;
    connectWebSocket();
  });
  window.addEventListener('offline', () => {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
    if (ws) {
      try { ws.close(); } catch { /* ignore */ }
      ws = null;
    }
    notifyStatus('offline');
  });
  connectWebSocket();
}

export function subscribeRealtime(topics, fn, opts = {}) {
  const list = Array.isArray(topics) ? topics.filter(Boolean) : [topics].filter(Boolean);
  for (const t of list) activeTopics.add(t);
  if (typeof opts.since === 'number' && opts.since > maxSince) {
    maxSince = opts.since;
  }
  const entry = { topics: list, fn };
  handlers.add(entry);
  ensureStarted();
  if (list.length > 0) sendSub();

  return () => {
    handlers.delete(entry);
    if (handlers.size === 0 && typeof wailsUnsub === 'function') {
      wailsUnsub();
      wailsUnsub = null;
    }
  };
}

export function onRealtimeStatus(fn) {
  statusHandlers.add(fn);
  return () => statusHandlers.delete(fn);
}

export function isRealtimeConnected() {
  return status === 'connected';
}

export function getRealtimeConnId() {
  return connId;
}

export function getRealtimeMode() {
  return mode;
}

export function saveRetryOps(pageId, ops, ttlMs = 300000) {
  try {
    const key = `metis:retry:${pageId}`;
    if (!ops || ops.length === 0) {
      sessionStorage.removeItem(key);
      return;
    }
    sessionStorage.setItem(key, JSON.stringify({ expires: Date.now() + ttlMs, ops: ops.slice(0, 100) }));
  } catch { /* ignore storage quota */ }
}

export function loadRetryOps(pageId) {
  try {
    const key = `metis:retry:${pageId}`;
    const parsed = JSON.parse(sessionStorage.getItem(key) || 'null');
    if (parsed?.expires > Date.now() && Array.isArray(parsed.ops) && parsed.ops.length > 0) {
      return parsed.ops.slice(0, 100);
    }
    if (parsed) sessionStorage.removeItem(key);
  } catch { /* ignore storage read */ }
  return [];
}

export function savePageDraft(pageId, ops) {
  try {
    if (!ops || ops.length === 0) return;
    sessionStorage.setItem(`metis:draft:${pageId}`, JSON.stringify({ ts: Date.now(), ops: ops.slice(0, 100) }));
  } catch { /* ignore storage quota */ }
}

export function renderConflictCard(cardEl, onKeepMine, onKeepTheirs, onLoadBoth) {
  clearChildren(cardEl);
  const compareBox = el('div', { className: 'conflict-compare hidden' });
  cardEl.appendChild(el('div', { className: 'conflict-card-head' },
    el('span', { textContent: 'Conflict detected — another session saved changes first.' }),
    el('div', { className: 'conflict-card-actions' },
      el('button', { className: 'btn btn-accent btn-xs', type: 'button', textContent: 'Keep mine', onClick: onKeepMine }),
      el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Keep theirs', onClick: onKeepTheirs }),
      el('button', {
        className: 'btn btn-ghost btn-xs',
        type: 'button',
        textContent: 'Open both',
        onClick: async () => {
          clearChildren(compareBox);
          const pair = await onLoadBoth();
          if (!pair) return;
          compareBox.appendChild(el('div', { className: 'conflict-pane' }, el('div', { className: 'conflict-pane-title', textContent: 'Your draft' }), el('div', { textContent: pair.mine || '(pending edit)' })));
          compareBox.appendChild(el('div', { className: 'conflict-pane' }, el('div', { className: 'conflict-pane-title', textContent: 'Latest saved' }), el('div', { textContent: pair.theirs || '(empty)' })));
          compareBox.classList.remove('hidden');
        },
      })
    )
  ));
  cardEl.appendChild(compareBox);
  cardEl.classList.remove('hidden');
}

