// Dual Realtime Client Adapter (Wails v3 Events in standalone, WebSocket metis.v1 on server).
// Zero frameworks, zero external dependencies, single connection per tab.

import { post } from './api.js';
import { clearChildren, el, readBootstrap } from './dom.js';

const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000];
const handlers = new Set(), statusHandlers = new Set(), topicSince = new Map(), activeTopics = new Set();
let initialized = false, mode = 'idle', status = navigator.onLine ? 'connecting' : 'offline';
let ws = null, connId = '', epoch = '', maxSince = 0, reconnectIdx = 0, reconnectTimer = null, connecting = false, wailsUnsub = null;

const sendWS = (obj) => { if (mode === 'ws' && ws?.readyState === WebSocket.OPEN) try { ws.send(JSON.stringify(obj)); } catch {} };

function notifyStatus(next) {
  status = next;
  for (const fn of statusHandlers) { try { fn(next, mode); } catch {} }
}

function dispatchFrame(frame) {
  if (!frame || typeof frame !== 'object') return;
  if (typeof frame.version === 'number' && frame.topic) {
    if (frame.version > (topicSince.get(frame.topic) || 0)) topicSince.set(frame.topic, frame.version);
    if (frame.version > maxSince) maxSince = frame.version;
  }
  if (frame.type === 'hello') { connId = frame.conn_id || connId; epoch = frame.epoch || epoch; sendSub(); }
  else if (frame.type === 'subscribed') {
    if (frame.epoch) epoch = frame.epoch;
    for (const [k, v] of Object.entries(frame.versions || {})) {
      if (typeof v === 'number') { topicSince.set(k, v); if (v > maxSince) maxSince = v; }
    }
  }
  for (const entry of handlers) {
    if (!entry.topics?.length || matchesEntry(entry.topics, frame)) { try { entry.fn(frame); } catch {} }
  }
}

function matchesEntry(topics, f) {
  return topics.includes('*') || (f.topic && topics.includes(f.topic)) || (f.page_id && topics.includes(`page:${f.page_id}`))
    || (f.workspace_id && (topics.includes(`tree:${f.workspace_id}`) || topics.includes(`presence:${f.workspace_id}`)))
    || ['hello', 'subscribed', 'acl.changed', 'error'].includes(f.type);
}

const sendSub = () => { if (activeTopics.size) sendWS({ type: 'sub', topics: [...activeTopics], since: maxSince, ...(epoch ? { epoch } : {}) }); };

function scheduleReconnect() {
  if (mode !== 'ws' || reconnectTimer) return;
  if (!navigator.onLine) { notifyStatus('offline'); return; }
  const delay = BACKOFF_MS[Math.min(reconnectIdx++, BACKOFF_MS.length - 1)];
  notifyStatus('connecting');
  reconnectTimer = setTimeout(() => { reconnectTimer = null; connectWebSocket(); }, delay);
}

async function connectWebSocket() {
  if (connecting || ws?.readyState === WebSocket.OPEN || typeof WebSocket === 'undefined') return;
  if (!navigator.onLine) { notifyStatus('offline'); return; }
  connecting = true;
  notifyStatus('connecting');
  try {
    const ticket = (await post('/api/v1/ws-ticket', {}))?.ticket;
    if (!ticket) throw new Error('missing ws ticket');
    const sock = new WebSocket(`${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}/api/v1/ws?ticket=${encodeURIComponent(ticket)}&since=${maxSince}`, 'metis.v1');
    ws = sock;
    sock.addEventListener('open', () => { reconnectIdx = 0; notifyStatus('connected'); sendSub(); });
    sock.addEventListener('message', (ev) => { if (typeof ev.data === 'string') { try { dispatchFrame(JSON.parse(ev.data)); } catch {} } });
    sock.addEventListener('close', () => { if (ws === sock) ws = null; scheduleReconnect(); });
    sock.addEventListener('error', () => { try { sock.close(); } catch {} });
  } catch { scheduleReconnect(); }
  finally { connecting = false; }
}

function ensureStarted() {
  if (initialized) return;
  initialized = true;
  const b = readBootstrap();
  if (!b.user_id && !b.workspace_id) return;
  if (typeof window.wails?.Events?.On === 'function') {
    mode = 'wails';
    wailsUnsub = window.wails.Events.On('metis:realtime', (ev) => dispatchFrame(ev && typeof ev === 'object' && 'data' in ev ? ev.data : ev));
    notifyStatus('connected');
    return;
  }
  if (b.is_standalone) { mode = 'wails'; notifyStatus(navigator.onLine ? 'connected' : 'offline'); return; }
  mode = 'ws';
  window.addEventListener('online', () => { clearTimeout(reconnectTimer); reconnectTimer = null; reconnectIdx = 0; connectWebSocket(); });
  window.addEventListener('offline', () => { clearTimeout(reconnectTimer); reconnectTimer = null; try { ws?.close(); } catch {} ws = null; notifyStatus('offline'); });
  connectWebSocket();
}

export function subscribeRealtime(topics, fn, opts = {}) {
  const list = (Array.isArray(topics) ? topics : [topics]).filter(Boolean);
  for (const t of list) activeTopics.add(t);
  if (typeof opts.since === 'number' && opts.since > maxSince) maxSince = opts.since;
  const entry = { topics: list, fn };
  handlers.add(entry);
  ensureStarted();
  if (list.length) sendSub();
  return () => { handlers.delete(entry); if (!handlers.size && typeof wailsUnsub === 'function') { wailsUnsub(); wailsUnsub = null; } };
}

export const sendPresence = (topic, blockId = '') => { if (topic) sendWS({ type: 'presence', topic, ...(blockId ? { block_id: blockId } : {}) }); };

export const onRealtimeStatus = (fn) => { statusHandlers.add(fn); return () => statusHandlers.delete(fn); };
export const isRealtimeConnected = () => status === 'connected';
export const saveRetryOps = (id, ops, ttl = 300000) => { try { const k = `metis:retry:${id}`; ops?.length ? sessionStorage.setItem(k, JSON.stringify({ expires: Date.now() + ttl, ops: ops.slice(0, 100) })) : sessionStorage.removeItem(k); } catch {} };
export const loadRetryOps = (id) => { try { const k = `metis:retry:${id}`, p = JSON.parse(sessionStorage.getItem(k) || 'null'); if (p?.expires > Date.now() && p.ops?.length) return p.ops.slice(0, 100); if (p) sessionStorage.removeItem(k); } catch {} return []; };
export const savePageDraft = (id, ops) => { try { if (ops?.length) sessionStorage.setItem(`metis:draft:${id}`, JSON.stringify({ ts: Date.now(), ops: ops.slice(0, 100) })); } catch {} };

export function renderConflictCard(cardEl, onKeepMine, onKeepTheirs, onLoadBoth) {
  clearChildren(cardEl);
  const box = el('div', { className: 'conflict-compare hidden' });
  cardEl.append(el('div', { className: 'conflict-card-head' },
    el('span', { textContent: 'Conflict detected — another session saved changes first.' }),
    el('div', { className: 'conflict-card-actions' },
      el('button', { className: 'btn btn-accent btn-xs', type: 'button', textContent: 'Keep mine', onClick: onKeepMine }),
      el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Keep theirs', onClick: onKeepTheirs }),
      el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: 'Open both', onClick: async () => {
        clearChildren(box);
        const pair = await onLoadBoth();
        if (!pair) return;
        box.append(
          el('div', { className: 'conflict-pane' }, el('div', { className: 'conflict-pane-title', textContent: 'Your draft' }), el('div', { textContent: pair.mine || '(pending edit)' })),
          el('div', { className: 'conflict-pane' }, el('div', { className: 'conflict-pane-title', textContent: 'Latest saved' }), el('div', { textContent: pair.theirs || '(empty)' }))
        );
        box.classList.remove('hidden');
      } }))), box);
  cardEl.classList.remove('hidden');
}

