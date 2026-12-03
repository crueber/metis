// Dual Realtime Client Adapter (Wails v3 Events in standalone, WebSocket metis.v1 on server).
// Zero frameworks, zero external dependencies, single connection per tab.

import { post, remotePrefix } from './api.js';
import { btn, clearChildren, el, enc, readBootstrap } from './dom.js';

const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000];
const handlers = new Set(), statusHandlers = new Set(), activeTopics = new Set();
let initialized = false, mode = 'idle';
let ws = null, rdesk = null, epoch = '', maxSince = 0, reconnectIdx = 0, reconnectTimer = null, connecting = false;

const sendMsg = (o) => {
  if (rdesk) rdesk(o);
  else if (mode === 'ws' && ws?.readyState === WebSocket.OPEN) try { ws.send(JSON.stringify(o)); } catch {}
};

function notifyStatus(next) {
  for (const fn of statusHandlers) { try { fn(next, mode); } catch {} }
}

function dispatchFrame(frame) {
  if (!frame || typeof frame !== 'object') return;
  if (typeof frame.seq === 'number' && frame.seq > maxSince) maxSince = frame.seq;
  if (frame.type === 'hello') { epoch = frame.epoch || epoch; sendSub(); }
  else if (frame.type === 'subscribed' && frame.epoch) epoch = frame.epoch;
  for (const entry of handlers) {
    if (!entry.topics?.length || matchesEntry(entry.topics, frame)) { try { entry.fn(frame); } catch {} }
  }
}

function matchesEntry(topics, f) {
  return topics.includes('*') || (f.topic && topics.includes(f.topic)) || (f.page_id && topics.includes(`page:${f.page_id}`))
    || (f.workspace_id && (topics.includes(`tree:${f.workspace_id}`) || topics.includes(`presence:${f.workspace_id}`)))
    || ['hello', 'subscribed', 'acl.changed', 'resync', 'error'].includes(f.type);
}

const sendSub = () => { if (activeTopics.size) sendMsg({ type: 'sub', topics: [...activeTopics], since: maxSince, ...(epoch ? { epoch } : {}) }); };

function scheduleReconnect() {
  if (mode !== 'ws' || reconnectTimer) return;
  if (!navigator.onLine) { notifyStatus('offline'); return; }
  notifyStatus('connecting');
  reconnectTimer = setTimeout(() => { reconnectTimer = null; connectWebSocket(); }, BACKOFF_MS[Math.min(reconnectIdx++, 4)]);
}

async function connectWebSocket() {
  if (connecting || ws?.readyState === WebSocket.OPEN || typeof WebSocket === 'undefined') return;
  if (!navigator.onLine) { notifyStatus('offline'); return; }
  connecting = true;
  notifyStatus('connecting');
  try {
    const q = remotePrefix ? `workspace_id=${enc(readBootstrap().workspace_id || '')}` : `ticket=${enc((await post('/api/v1/ws-ticket', {}))?.ticket || '')}`;
    if (!remotePrefix && q === 'ticket=') throw 0;
    const sock = ws = new WebSocket(`${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}${remotePrefix}/api/v1/ws?${q}&since=${maxSince}`, 'metis.v1');
    sock.onopen = () => { reconnectIdx = 0; notifyStatus('connected'); };
    sock.onmessage = (ev) => { if (typeof ev.data === 'string') try { dispatchFrame(JSON.parse(ev.data)); } catch {} };
    sock.onclose = () => { if (ws === sock) ws = null; scheduleReconnect(); };
    sock.onerror = () => { try { sock.close(); } catch {} };
  } catch { scheduleReconnect(); }
  finally { connecting = false; }
}

function ensureStarted() {
  if (initialized) return;
  initialized = true;
  const b = readBootstrap();
  if (!b.user_id && !b.workspace_id) return;
  if (window.wails?.Events?.On) {
    mode = 'wails';
    if (remotePrefix) {
      import('/static/blocks/federation/index.js').then((m) => { rdesk = m.default.initRemoteRealtime(dispatchFrame, notifyStatus, sendSub); sendSub(); }).catch(() => notifyStatus('offline'));
    } else {
      window.wails.Events.On('metis:realtime', (ev) => dispatchFrame(ev?.data ?? ev));
      notifyStatus('connected');
    }
    return;
  }
  if (b.is_standalone) { mode = 'wails'; notifyStatus(navigator.onLine ? 'connected' : 'offline'); return; }
  mode = 'ws';
  window.addEventListener('online', () => { clearTimeout(reconnectTimer); reconnectTimer = null; reconnectIdx = 0; connectWebSocket(); });
  window.addEventListener('offline', () => { clearTimeout(reconnectTimer); reconnectTimer = null; try { ws?.close(); } catch {} ws = null; notifyStatus('offline'); });
  connectWebSocket();
}

export function subscribeRealtime(topics, fn) {
  const list = (Array.isArray(topics) ? topics : [topics]).filter(Boolean);
  let added = false;
  for (const t of list) { if (!activeTopics.has(t)) { activeTopics.add(t); added = true; } }
  handlers.add({ topics: list, fn });
  ensureStarted();
  if (added) sendSub();
}

export const sendPresence = (topic, blockId = '') => { if (topic) sendMsg({ type: 'presence', topic, ...(blockId ? { block_id: blockId } : {}) }); };

const ss = sessionStorage, capOps = (o) => o.slice(0, 100);
export const onRealtimeStatus = (fn) => { statusHandlers.add(fn); };
export const saveRetryOps = (id, ops, ttl = 300000) => { try { const k = `metis:retry:${id}`; ops?.length ? ss.setItem(k, JSON.stringify({ expires: Date.now() + ttl, ops: capOps(ops) })) : ss.removeItem(k); } catch {} };
export const loadRetryOps = (id) => { try { const k = `metis:retry:${id}`, p = JSON.parse(ss.getItem(k) || 'null'); if (p?.expires > Date.now() && p.ops?.length) return capOps(p.ops); if (p) ss.removeItem(k); } catch {} return []; };
export const savePageDraft = (id, ops) => { try { if (ops?.length) ss.setItem(`metis:draft:${id}`, JSON.stringify({ ts: Date.now(), ops: capOps(ops) })); } catch {} };

export function renderConflictCard(cardEl, onKeepMine, onKeepTheirs, onLoadBoth) {
  clearChildren(cardEl);
  const box = el('div', 'conflict-compare hidden');
  cardEl.append(el('div', 'conflict-card-head',
    el('span', null, 'Conflict detected — another session saved changes first.'),
    el('div', 'conflict-card-actions',
      btn('btn-accent btn-xs', 'Keep mine', { onClick: onKeepMine }),
      btn('btn-xs', 'Keep theirs', { onClick: onKeepTheirs }),
      btn('btn-ghost btn-xs', 'Open both', { onClick: async () => {
        clearChildren(box);
        const pair = await onLoadBoth();
        if (!pair) return;
        box.append(
          el('div', 'conflict-pane', el('div', 'conflict-pane-title', 'Your draft'), el('div', null, pair.mine || '(pending edit)')),
          el('div', 'conflict-pane', el('div', 'conflict-pane-title', 'Latest saved'), el('div', null, pair.theirs || '(empty)'))
        );
        box.classList.remove('hidden');
      } }))), box);
  cardEl.classList.remove('hidden');
}

