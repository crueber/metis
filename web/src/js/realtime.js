// Dual Realtime Client Adapter (Wails v3 Events in standalone, WebSocket metis.v1 on server).
// Zero frameworks, zero external dependencies, single connection per tab.

import { post, remotePrefix, uuidv7 } from './api.js';
import { enc, readBootstrap } from './dom.js';

const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000], ss = sessionStorage;
const handlers = new Set(), statusHandlers = new Set(), activeTopics = new Set();
let initialized = false, mode = 'idle', tabConnId = '';
let ws = null, rdesk = null, epoch = '', maxSince = 0, reconnectIdx = 0, reconnectTimer = null, connecting = false, subTimer = null, rt = null, lastSubKey = '';

export function getTabConnId() {
  if (!tabConnId) try { tabConnId = ss.getItem('metis:tab-conn-id') || (ss.setItem('metis:tab-conn-id', tabConnId = uuidv7()), tabConnId); } catch { tabConnId ||= uuidv7(); }
  return tabConnId;
}

const sendMsg = (o) => {
  if (rdesk) rdesk(o);
  else if (mode === 'ws' && ws?.readyState === WebSocket.OPEN) try { ws.send(JSON.stringify(o)); } catch {}
};

function notifyStatus(next) {
  for (const fn of statusHandlers) { try { fn(next, mode); } catch {} }
}

function dispatchFrame(frame) {
  if (!frame || typeof frame !== 'object') return;
  if (typeof frame.seq === 'number' && frame.seq > maxSince && frame.type !== 'hello' && frame.type !== 'subscribed') maxSince = frame.seq;
  if (frame.type === 'hello') { if (!rdesk) { lastSubKey = ''; sendSub(true); } epoch = frame.epoch || epoch; }
  else if (frame.type === 'subscribed') { clearTimeout(rt); rt = null; if (frame.epoch) epoch = frame.epoch; if (frame.denied?.length) console.warn('ws denied', frame.denied); }
  else if (frame.retryable) { lastSubKey = ''; if (!rt) rt = setTimeout(sendSub, 2100); }
  for (const entry of handlers) {
    if (!entry.topics?.length || matchesEntry(entry.topics, frame)) { try { entry.fn(frame); } catch {} }
  }
}

function matchesEntry(topics, f) {
  return topics.includes('*') || (f.topic && topics.includes(f.topic)) || (f.page_id && topics.includes(`page:${f.page_id}`))
    || (f.workspace_id && (topics.includes(`tree:${f.workspace_id}`) || topics.includes(`presence:${f.workspace_id}`)))
    || ['hello', 'subscribed', 'acl.changed', 'resync', 'error'].includes(f.type);
}

const sendSub = (force = false) => {
  clearTimeout(subTimer);
  clearTimeout(rt);
  subTimer = rt = null;
  if (!activeTopics.size) return;
  const k = [...activeTopics].sort().join();
  if (!force && k === lastSubKey) return;
  lastSubKey = k;
  sendMsg({ type: 'sub', topics: [...activeTopics], since: maxSince, ...(epoch ? { epoch } : {}), client_id: getTabConnId() });
};
const refreshSub = (op) => {
  const prev = [...activeTopics].sort().join();
  op();
  activeTopics.clear();
  for (const e of handlers) for (const t of e.topics) activeTopics.add(t);
  if (!rt && [...activeTopics].sort().join() !== prev && (rdesk || ws?.readyState === WebSocket.OPEN)) { clearTimeout(subTimer); subTimer = setTimeout(sendSub, 120); }
};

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
    const wsId = readBootstrap().workspace_id || '';
    let q = `workspace_id=${enc(wsId)}`;
    if (!remotePrefix) {
      const tr = await post('/api/v1/ws-ticket', wsId ? { workspace_id: wsId } : {});
      if (!tr?.ticket || (wsId && tr.workspace_id && tr.workspace_id !== wsId)) throw 0;
      q = `ticket=${enc(tr.ticket)}`;
    }
    const sock = ws = new WebSocket(`${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}${remotePrefix}/api/v1/ws?${q}&since=${maxSince}`, 'metis.v1');
    sock.onopen = () => { reconnectIdx = 0; notifyStatus('connected'); };
    sock.onmessage = (ev) => { if (typeof ev.data === 'string') try { dispatchFrame(JSON.parse(ev.data)); } catch {} };
    sock.onclose = () => { if (ws === sock) ws = null; scheduleReconnect(); };
    sock.onerror = () => { try { sock.close(); } catch {} };
  } catch { scheduleReconnect(); }
  finally { connecting = false; }
}

function getWailsEvents() {
  if (window.wails?.Events?.On) return Promise.resolve(window.wails.Events);
  if (location.protocol !== 'wails:') return Promise.resolve(null);
  return import('/wails/runtime.js').then((m) => m?.Events || window.wails?.Events || null).catch(() => null);
}

function ensureStarted() {
  if (initialized) return;
  initialized = true;
  const b = readBootstrap();
  if (!b.user_id && !b.workspace_id) return;
  if (window.wails?.Events?.On || location.protocol === 'wails:') {
    mode = 'wails';
    getWailsEvents().then((events) => {
      if (!events?.On) { notifyStatus(remotePrefix || !navigator.onLine ? 'offline' : 'connected'); return; }
      if (remotePrefix) {
        import('/static/blocks/federation/index.js').then((m) => { rdesk = m.default.initRemoteRealtime(dispatchFrame, notifyStatus, () => { lastSubKey = ''; sendSub(true); }, events); lastSubKey = ''; sendSub(true); }).catch(() => notifyStatus('offline'));
      } else {
        events.On('metis:realtime', (ev) => dispatchFrame(ev?.data ?? ev));
        notifyStatus('connected');
      }
    });
    return;
  }
  if (b.is_standalone) { mode = 'wails'; notifyStatus(navigator.onLine ? 'connected' : 'offline'); return; }
  mode = 'ws';
  window.addEventListener('online', () => { clearTimeout(reconnectTimer); reconnectTimer = null; reconnectIdx = 0; connectWebSocket(); });
  window.addEventListener('offline', () => { clearTimeout(reconnectTimer); reconnectTimer = null; try { ws?.close(); } catch {} ws = null; notifyStatus('offline'); });
  connectWebSocket();
}

export function subscribeRealtime(topics, fn) {
  const entry = { topics: (Array.isArray(topics) ? topics : [topics]).filter(Boolean), fn };
  refreshSub(() => handlers.add(entry));
  ensureStarted();
  return () => refreshSub(() => handlers.delete(entry));
}

const presenceBlocks = new Map();
export const getPresenceBlock = (topic) => presenceBlocks.get(topic) || '';
export const sendPresence = (topic, blockId) => {
  if (!topic) return;
  if (blockId !== undefined) blockId ? presenceBlocks.set(topic, blockId) : presenceBlocks.delete(topic);
  const b = getPresenceBlock(topic);
  sendMsg({ type: 'presence', topic, ...(b ? { block_id: b } : {}) });
};
export const setPresenceBlock = (topic, blockId = '') => {
  if (!topic || getPresenceBlock(topic) === (blockId || '')) return;
  sendPresence(topic, blockId || '');
};

const capOps = (o) => o.slice(0, 100);
export const onRealtimeStatus = (fn) => { statusHandlers.add(fn); return () => statusHandlers.delete(fn); };
export const saveRetryOps = (id, ops, ttl = 300000) => { try { const k = `metis:retry:${id}`; ops?.length ? ss.setItem(k, JSON.stringify({ expires: Date.now() + ttl, ops: capOps(ops) })) : ss.removeItem(k); } catch {} };
export const loadRetryOps = (id) => { try { const k = `metis:retry:${id}`, p = JSON.parse(ss.getItem(k) || 'null'); if (p?.expires > Date.now() && p.ops?.length) { const ops = capOps(p.ops); for (const o of ops) delete o.lease_id; return ops; } if (p) ss.removeItem(k); } catch {} return []; };
export const savePageDraft = (id, ops) => { try { if (ops?.length) ss.setItem(`metis:draft:${id}`, JSON.stringify({ ts: Date.now(), ops: capOps(ops) })); } catch {} };

