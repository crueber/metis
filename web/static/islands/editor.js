// Metis D2 Block Editor Island
// Single delegated event surface on [data-island="editor"], zero innerHTML for user content.

import { ApiError, del, get, post } from '../js/api.js';
import { $, $$, clearChildren, el, focusElement, readBootstrap } from '../js/dom.js';
import { loadRetryOps, onRealtimeStatus, renderConflictCard, savePageDraft, saveRetryOps, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

const MAX_UNDO = 200;
const MAX_DEPTH = 4;
const MAX_PASTE_BYTES = 256 * 1024;
const BATCH_IDLE_MS = 250;
const BATCH_CEILING_MS = 2000;
const MAX_OPS_PER_BATCH = 100;
const LEASE_HEARTBEAT_MS = 5000;
const LEASE_IDLE_MS = 10000;
const TOOLBAR_DELAY_MS = 200;
const OFFLINE_RETRY_TTL_MS = 5 * 60 * 1000;
const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;

function uuidv7() {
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

const graphemeSeg = typeof Intl !== 'undefined' && Intl.Segmenter
  ? new Intl.Segmenter(undefined, { granularity: 'grapheme' })
  : null;

function snapGraphemeOffset(text, offset, dir = -1) {
  if (!graphemeSeg || offset <= 0 || offset >= text.length) return Math.max(0, Math.min(text.length, offset));
  let prev = 0;
  for (const seg of graphemeSeg.segment(text)) {
    const start = seg.index;
    const end = start + seg.segment.length;
    if (offset >= start && offset < end) {
      return dir > 0 ? end : start;
    }
    prev = end;
  }
  return prev;
}

function getCaretOffset(root) {
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0) return { anchor: 0, focus: 0, collapsed: true };
  const range = sel.getRangeAt(0);
  if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) {
    return { anchor: 0, focus: 0, collapsed: true };
  }
  const measure = (targetNode, targetOffset) => {
    let total = 0;
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    let node;
    while ((node = walker.nextNode())) {
      if (node.nodeType === Node.ELEMENT_NODE) {
        if (node.hasAttribute('data-mention')) {
          if (node === targetNode || node.contains(targetNode)) {
            return total + (targetOffset > 0 ? 1 : 0);
          }
          total += 1;
          // Skip children of atomic mention element
          while (walker.nextNode() && node.contains(walker.currentNode)) { /* skip */ }
        }
        continue;
      }
      if (node === targetNode) {
        return total + Math.min(targetOffset, node.nodeValue.length);
      }
      total += node.nodeValue.length;
    }
    return total;
  };
  const a = measure(range.startContainer, range.startOffset);
  const f = range.collapsed ? a : measure(range.endContainer, range.endOffset);
  return { anchor: a, focus: f, collapsed: range.collapsed };
}

function setCaretOffset(root, startOffset, endOffset = startOffset) {
  const locate = (target) => {
    let remaining = Math.max(0, target);
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let lastText = null;
    let node;
    while ((node = walker.nextNode())) {
      if (node.parentElement && node.parentElement.closest('[data-mention]')) {
        if (remaining <= 1) {
          return { node: node.parentElement, offset: remaining > 0 ? 1 : 0, isMention: true };
        }
        remaining -= 1;
        continue;
      }
      lastText = node;
      const len = node.nodeValue.length;
      if (remaining <= len) {
        return { node, offset: remaining };
      }
      remaining -= len;
    }
    if (lastText) return { node: lastText, offset: lastText.nodeValue.length };
    return { node: root, offset: 0 };
  };

  const s = locate(startOffset);
  const e = startOffset === endOffset ? s : locate(endOffset);
  const range = document.createRange();
  if (s.isMention) {
    if (s.offset > 0) range.setStartAfter(s.node); else range.setStartBefore(s.node);
  } else {
    range.setStart(s.node, s.offset);
  }
  if (e.isMention) {
    if (e.offset > 0) range.setEndAfter(e.node); else range.setEndBefore(e.node);
  } else {
    range.setEnd(e.node, e.offset);
  }
  const sel = window.getSelection();
  if (sel) {
    sel.removeAllRanges();
    sel.addRange(range);
  }
}

function readSpansFromDOM(root) {
  const spans = [];
  const walk = (node, marks) => {
    for (const child of node.childNodes) {
      if (child.nodeType === Node.TEXT_NODE) {
        if (child.nodeValue) {
          spans.push(marks.length ? { t: 'text', v: child.nodeValue, m: [...marks] } : { t: 'text', v: child.nodeValue });
        }
        continue;
      }
      if (child.nodeType !== Node.ELEMENT_NODE) continue;
      const tag = child.tagName.toLowerCase();
      if (child.hasAttribute('data-mention')) {
        const id = child.dataset.userId || '';
        const v = child.textContent || '@user';
        if (id) spans.push({ t: 'mention', id, v });
        else spans.push({ t: 'text', v });
      } else if (tag === 'code') {
        if (child.textContent) spans.push({ t: 'code', v: child.textContent });
      } else if (tag === 'a') {
        const href = child.getAttribute('href') || '';
        const v = child.textContent || '';
        if (v && ALLOWED_SCHEMES.test(href)) {
          spans.push(marks.length ? { t: 'link', href, v, m: [...marks] } : { t: 'link', href, v });
        } else if (v) {
          spans.push({ t: 'text', v });
        }
      } else if (tag === 'b' || tag === 'strong') {
        walk(child, [...marks, 'b']);
      } else if (tag === 'i' || tag === 'em') {
        walk(child, [...marks, 'i']);
      } else if (tag === 's' || tag === 'del') {
        walk(child, [...marks, 's']);
      } else if (tag === 'u') {
        walk(child, [...marks, 'u']);
      } else if (tag === 'br') {
        spans.push({ t: 'text', v: '\n' });
      } else {
        walk(child, marks);
      }
    }
  };
  walk(root, []);
  return spans;
}

function renderSpansToElement(target, spans) {
  clearChildren(target);
  for (const s of spans || []) {
    if (!s || !s.v) continue;
    if (s.t === 'code') {
      target.appendChild(el('code', { textContent: s.v }));
      continue;
    }
    if (s.t === 'mention') {
      target.appendChild(el('span', { 'data-mention': '', 'data-user-id': s.id || '', contenteditable: 'false', textContent: s.v }));
      continue;
    }
    let node = document.createTextNode(s.v);
    for (const m of [...(s.m || [])].reverse()) {
      if (m === 'b' || m === 'i' || m === 's' || m === 'u') {
        node = el(m, null, node);
      }
    }
    if (s.t === 'link' && s.href && ALLOWED_SCHEMES.test(s.href)) {
      node = el('a', { href: s.href, rel: 'noopener noreferrer nofollow ugc' }, node);
    }
    target.appendChild(node);
  }
}

function spansLength(spans) {
  let len = 0;
  for (const s of spans || []) {
    len += s.t === 'mention' ? 1 : (s.v ? s.v.length : 0);
  }
  return len;
}

function splitSpansAt(spans, offset) {
  const left = [];
  const right = [];
  let pos = 0;
  for (const s of spans || []) {
    const slen = s.t === 'mention' ? 1 : (s.v ? s.v.length : 0);
    if (pos + slen <= offset) {
      left.push(s);
    } else if (pos >= offset) {
      right.push(s);
    } else if (s.t === 'text' || s.t === 'code' || s.t === 'link') {
      const cut = offset - pos;
      const a = s.v.slice(0, cut);
      const b = s.v.slice(cut);
      if (a) left.push({ ...s, v: a });
      if (b) right.push({ ...s, v: b });
    } else {
      left.push(s);
    }
    pos += slen;
  }
  return [left, right];
}

function applyMarkToRange(spans, start, end, mark) {
  if (end <= start) return spans;
  const [before, rest] = splitSpansAt(spans, start);
  const [mid, after] = splitSpansAt(rest, end - start);
  const allHave = mid.length > 0 && mid.every((s) => s.t === 'text' && (s.m || []).includes(mark));
  const nextMid = mid.map((s) => {
    if (s.t !== 'text' && s.t !== 'link') return s;
    const set = new Set(s.m || []);
    if (allHave) set.delete(mark); else set.add(mark);
    const m = ['b', 'i', 's', 'u'].filter((x) => set.has(x));
    return m.length ? { ...s, m } : { t: s.t, v: s.v, ...(s.href ? { href: s.href } : {}) };
  });
  return [...before, ...nextMid, ...after];
}

function normalizePasteText(raw) {
  return raw
    .replace(/\r\n?/g, '\n')
    .replace(/\u00a0/g, ' ')
    .replace(/[\u200b-\u200d\ufeff]/g, '')
    .slice(0, MAX_PASTE_BYTES);
}

function parseHTMLToSpans(html) {
  const doc = new DOMParser().parseFromString(html.slice(0, MAX_PASTE_BYTES), 'text/html');
  for (const bad of $$('script,style,iframe,object,embed,img,svg,link,meta', doc.body)) {
    bad.remove();
  }
  return readSpansFromDOM(doc.body);
}

function initEditor() {
  const root = $('[data-island="editor"]');
  if (!root) return;

  const bootstrap = readBootstrap();
  const pageId = root.dataset.pageId || bootstrap.page_id;
  const canEdit = root.dataset.canEdit === 'true' && bootstrap.can_edit !== false;
  if (!pageId) return;

  const connId = uuidv7();
  const blockMap = new Map();
  for (const b of bootstrap.blocks || []) {
    blockMap.set(b.id, { ...b, props: b.props || {} });
  }

  let pageVersion = Number(root.dataset.pageVersion || bootstrap.page_version || 1);
  const blocksContainer = $('#page-blocks', root);
  const versionPill = $('#page-version-pill');
  const statusBanner = $('#editor-status-banner', root);
  const conflictCard = $('#editor-conflict-card', root);
  const liveRegion = $('#editor-live', root);
  const slashTrigger = $('#slash-trigger', root);
  const slashPopover = $('#slash-popover', root);
  const toolbar = $('#format-toolbar', root);
  const mentionPopover = $('#mention-popover', root);
  const blockMenu = $('#block-menu', root);

  const pendingOps = [];
  const undoStack = [];
  const redoStack = [];
  const activeLeases = new Map();
  let conflictBatch = [];
  let revokedReadOnly = false;
  let lastUndoTs = 0;
  let lastUndoBlockId = null;
  let flushTimer = null;
  let ceilingTimer = null;
  let flushing = false;
  let toolbarTimer = null;
  let slashTargetBlockId = null;
  let slashActiveIdx = 0;
  let mentionTargetBlockId = null;
  let menuTargetBlockId = null;
  let leasedBlockId = null;
  let leasedLeaseId = '';
  let leaseHeartbeat = null;
  let leaseIdleTimer = null;
  let dragBlockId = null;

  for (const l of bootstrap.leases || []) {
    if (l.block_id) activeLeases.set(l.block_id, l);
  }

  function announce(msg) {
    if (liveRegion) liveRegion.textContent = msg;
  }

  function isEditableNow() {
    return canEdit && navigator.onLine && !revokedReadOnly;
  }

  function setVersionPill(state) {
    if (!versionPill) return;
    versionPill.textContent = `v${pageVersion} · ${state}`;
    versionPill.classList.remove('sync-synced', 'sync-saving', 'sync-offline', 'sync-conflict');
    versionPill.classList.add(`sync-${state}`);
  }

  function applyEditableControls(editable) {
    const titleH1 = $('#page-title-h1');
    if (titleH1 && canEdit) {
      titleH1.setAttribute('contenteditable', editable ? 'plaintext-only' : 'false');
    }
    for (const bEl of $$('.block[data-block-id]', blocksContainer)) {
      const ed = editableEl(bEl);
      if (ed) {
        const leased = bEl.classList.contains('is-leased');
        ed.setAttribute('contenteditable', editable && !leased ? 'plaintext-only' : 'false');
      }
    }
    for (const cb of $$('.todo-checkbox', blocksContainer)) {
      cb.disabled = !editable;
    }
    if (slashTrigger) slashTrigger.disabled = !editable;
  }

  function renderRemoteLease(blockId, holder, leased) {
    const bEl = blockElById(blockId);
    if (!bEl) return;
    const oldPill = $('.lease-pill', bEl);
    if (oldPill) oldPill.remove();
    bEl.classList.toggle('is-leased', leased);
    const ed = editableEl(bEl);
    if (ed) {
      ed.setAttribute('contenteditable', leased || !isEditableNow() ? 'false' : 'plaintext-only');
    }
    if (leased && holder) {
      const body = $('.block-body', bEl) || bEl;
      body.insertBefore(
        el('div', { className: 'lease-pill' },
          el('span', { className: 'lease-dot', 'aria-hidden': 'true' }),
          el('span', { textContent: `${holder.name || 'Someone'} is editing` })
        ),
        body.firstChild
      );
    }
  }

  const snapUrl = (since = 0) => `/api/v1/pages/${encodeURIComponent(pageId)}/snapshot?since=${since}`;
  const showReloadBanner = (msg = 'Updated elsewhere') => showStatusBanner(msg, 'Reload', () => window.location.reload());

  function setOfflineReadOnly() {
    applyEditableControls(false);
    setVersionPill('offline');
    showStatusBanner('Offline. Read-only until the connection returns.');
    saveTransientRetry();
  }

  function showStatusBanner(msg, actionLabel, onAction) {
    if (!statusBanner) return;
    clearChildren(statusBanner);
    statusBanner.appendChild(el('span', { textContent: msg }));
    if (actionLabel && onAction) {
      statusBanner.appendChild(el('button', { className: 'btn btn-xs', type: 'button', textContent: actionLabel, onClick: onAction }));
    }
    statusBanner.classList.remove('hidden');
  }

  function hideStatusBanner() {
    if (statusBanner) statusBanner.classList.add('hidden');
  }

  function hideConflictCard() {
    conflictBatch = [];
    if (conflictCard) {
      clearChildren(conflictCard);
      conflictCard.classList.add('hidden');
    }
  }

  function blockElById(id) {
    return $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  }

  function editableEl(blockEl) {
    return $('.block-editable', blockEl);
  }

  function pushUndo(entry) {
    const now = Date.now();
    if (entry.coalesce && lastUndoBlockId === entry.blockId && now - lastUndoTs < 750 && undoStack.length > 0) {
      const top = undoStack[undoStack.length - 1];
      top.after = entry.after;
      lastUndoTs = now;
      return;
    }
    undoStack.push(entry);
    if (undoStack.length > MAX_UNDO) undoStack.shift();
    redoStack.length = 0;
    lastUndoTs = now;
    lastUndoBlockId = entry.blockId || null;
  }

  function saveTransientRetry() {
    saveRetryOps(pageId, pendingOps, OFFLINE_RETRY_TTL_MS);
  }

  function spansPlainText(spans) {
    return (spans || []).map((s) => s?.v || '').join('');
  }

  async function applySnapshot(snap, preserveCaret = true) {
    if (!snap) return;
    let savedBlockId = '';
    let savedCaret = null;
    if (preserveCaret) {
      const active = document.activeElement?.closest?.('.block-editable');
      const activeBlock = active?.closest?.('[data-block-id]');
      if (active && activeBlock && blocksContainer.contains(active)) {
        savedBlockId = activeBlock.dataset.blockId || '';
        savedCaret = getCaretOffset(active);
      }
    }

    if (typeof snap.page_version === 'number') pageVersion = snap.page_version;
    if (snap.page?.title) {
      const h1 = $('#page-title-h1');
      if (h1 && document.activeElement !== h1) h1.textContent = snap.page.title;
    }

    for (const delId of snap.deleted_block_ids || []) {
      blockMap.delete(delId);
      blockElById(delId)?.remove();
    }

    for (const b of snap.blocks || []) {
      const props = b.props || {};
      blockMap.set(b.id, { ...b, props });
      const existing = blockElById(b.id);
      if (existing) {
        existing.dataset.blockVersion = String(b.version || 1);
        existing.dataset.depth = String(b.depth || 0);
        if (existing.dataset.blockType !== b.type) {
          existing.replaceWith(createLocalBlockDOM(b.id, b.type, props, b.depth || 0));
        } else {
          const ed = editableEl(existing);
          if (ed && b.type === 'code') ed.textContent = props.code || '';
          else if (ed) renderSpansToElement(ed, props.text || []);
          const cb = $('.todo-checkbox', existing);
          if (cb) {
            cb.checked = Boolean(props.checked);
            cb.closest('.todo-item')?.classList.toggle('done', Boolean(props.checked));
          }
        }
      } else {
        $('#page-empty-hint', blocksContainer)?.remove();
        blocksContainer.appendChild(createLocalBlockDOM(b.id, b.type, props, b.depth || 0));
      }
    }

    const leaseByBlock = new Map();
    for (const l of snap.leases || []) {
      if (l.block_id && l.holder_id !== bootstrap.user_id) leaseByBlock.set(l.block_id, l);
    }
    for (const bEl of $$('.block[data-block-id]', blocksContainer)) {
      const l = leaseByBlock.get(bEl.dataset.blockId);
      renderRemoteLease(bEl.dataset.blockId, l ? { id: l.holder_id, name: l.holder_name } : null, Boolean(l));
    }

    applyEditableControls(isEditableNow());
    setVersionPill(pendingOps.length > 0 ? 'saving' : (navigator.onLine ? 'synced' : 'offline'));

    if (savedBlockId && savedCaret) {
      const restored = blockElById(savedBlockId);
      const ed = restored ? editableEl(restored) : null;
      if (ed && ed.getAttribute('contenteditable') !== 'false') {
        focusElement(ed);
        setCaretOffset(ed, savedCaret.anchor, savedCaret.focus);
      }
    }
  }

  async function showConflictCard(batch) {
    conflictBatch = batch;
    if (!conflictCard) {
      showReloadBanner('This page changed elsewhere. Reload to get the latest version.');
      return;
    }
    renderConflictCard(
      conflictCard,
      async () => {
        try {
          const snap = await get(snapUrl(0));
          if (typeof snap?.page_version === 'number') pageVersion = snap.page_version;
          const ver = new Map((snap?.blocks || []).map((b) => [b.id, b.version || 1]));
          const retry = conflictBatch.map((o) => ({ ...o, op_id: uuidv7(), ...(o.block_id && ver.has(o.block_id) ? { block_version: ver.get(o.block_id) } : {}) }));
          hideConflictCard();
          pendingOps.unshift(...retry);
          flushOps();
        } catch {
          showToast('Unable to retry edit');
        }
      },
      async () => {
        hideConflictCard();
        pendingOps.length = 0;
        saveTransientRetry();
        try {
          await applySnapshot(await get(snapUrl(0)), false);
          hideStatusBanner();
        } catch {
          window.location.reload();
        }
      },
      async () => {
        try {
          const snap = await get(snapUrl(0));
          const mine = conflictBatch.map((o) => spansPlainText(o.text) || o.patch?.code || o.op).join('\n');
          const ids = new Set(conflictBatch.map((o) => o.block_id).filter(Boolean));
          const theirs = (snap?.blocks || []).filter((b) => ids.size === 0 || ids.has(b.id)).map((b) => spansPlainText(b.props?.text) || b.props?.code || '').join('\n');
          return { mine, theirs };
        } catch {
          showToast('Unable to load comparison');
          return null;
        }
      }
    );
  }

  function queueOp(op) {
    if (!isEditableNow()) {
      if (!navigator.onLine) setOfflineReadOnly();
      return;
    }
    const nextOp = { op_id: uuidv7(), ...op };
    if (nextOp.block_id && nextOp.op !== 'insert' && nextOp.op !== 'delete') {
      const mod = blockMap.get(nextOp.block_id);
      if (mod) {
        nextOp.block_version = mod.version || 1;
        mod.version = nextOp.block_version + 1;
      }
      if ((nextOp.op === 'update_text' || nextOp.op === 'split') && leasedBlockId === nextOp.block_id && leasedLeaseId) {
        nextOp.lease_id = leasedLeaseId;
      }
    }
    if (nextOp.op === 'merge' && nextOp.into_id) {
      const intoMod = blockMap.get(nextOp.into_id);
      if (intoMod) intoMod.version = (intoMod.version || 1) + 1;
    }
    pendingOps.push(nextOp);
    setVersionPill('saving');
    if (pendingOps.length >= MAX_OPS_PER_BATCH) {
      flushOps();
      return;
    }
    clearTimeout(flushTimer);
    flushTimer = setTimeout(flushOps, BATCH_IDLE_MS);
    if (!ceilingTimer) {
      ceilingTimer = setTimeout(flushOps, BATCH_CEILING_MS);
    }
  }

  async function flushOps() {
    clearTimeout(flushTimer);
    clearTimeout(ceilingTimer);
    flushTimer = null;
    ceilingTimer = null;
    if (flushing || pendingOps.length === 0) return;
    if (!navigator.onLine) {
      setOfflineReadOnly();
      return;
    }

    flushing = true;
    const batch = pendingOps.splice(0, MAX_OPS_PER_BATCH);
    const idempotencyKey = uuidv7();
    try {
      const res = await post(
        `/api/v1/pages/${encodeURIComponent(pageId)}/ops`,
        { base_version: pageVersion, atomic: true, client_id: connId, ops: batch },
        { headers: { 'Idempotency-Key': idempotencyKey } }
      );
      if (res && typeof res.page_version === 'number') {
        pageVersion = res.page_version;
      }
      for (const ap of res?.applied || []) {
        const mod = blockMap.get(ap.block_id);
        if (mod && typeof ap.block_version === 'number') {
          mod.version = ap.block_version;
        }
        const bEl = blockElById(ap.block_id);
        if (bEl && typeof ap.block_version === 'number') {
          bEl.dataset.blockVersion = String(ap.block_version);
        }
      }
      hideStatusBanner();
      hideConflictCard();
      setVersionPill(pendingOps.length > 0 ? 'saving' : 'synced');
      saveTransientRetry();
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setVersionPill('conflict');
        showConflictCard(batch);
      } else if (err instanceof ApiError && err.status === 422) {
        setVersionPill('synced');
        showToast(err.message || 'Invalid edit rejected');
      } else {
        // Transient network / 5xx: retain up to 100 ops in memory/sessionStorage for <= 5 min
        pendingOps.unshift(...batch.slice(0, MAX_OPS_PER_BATCH - pendingOps.length));
        saveTransientRetry();
        setVersionPill('offline');
        showToast('Connection interrupted — retrying');
      }
    } finally {
      flushing = false;
      if (pendingOps.length > 0 && navigator.onLine && conflictBatch.length === 0) {
        flushTimer = setTimeout(flushOps, BATCH_IDLE_MS);
      }
    }
  }

  async function acquireLease(blockId) {
    if (!canEdit || !blockId || leasedBlockId === blockId) return true;
    await releaseLease();
    try {
      const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/leases`, {
        block_id: blockId,
        field: 'text',
        conn_id: connId,
      });
      leasedBlockId = blockId;
      leasedLeaseId = res?.lease?.id || res?.id || '';
      const bEl = blockElById(blockId);
      if (bEl) bEl.dataset.editorState = 'leased';
      clearInterval(leaseHeartbeat);
      leaseHeartbeat = setInterval(() => {
        if (leasedBlockId) {
          post(`/api/v1/pages/${encodeURIComponent(pageId)}/leases`, {
            block_id: leasedBlockId,
            field: 'text',
            conn_id: connId,
          }).catch(() => {});
        }
      }, LEASE_HEARTBEAT_MS);
      resetLeaseIdle();
      return Boolean(res);
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        const bEl = blockElById(blockId);
        const ed = bEl ? editableEl(bEl) : null;
        if (ed) ed.setAttribute('contenteditable', 'false');
        showToast(err.detail || 'Editing in another tab or by another user');
      }
      return false;
    }
  }

  async function releaseLease() {
    clearInterval(leaseHeartbeat);
    clearTimeout(leaseIdleTimer);
    leaseHeartbeat = null;
    leaseIdleTimer = null;
    if (!leasedBlockId) return;
    const prev = leasedBlockId;
    leasedBlockId = null;
    leasedLeaseId = '';
    const bEl = blockElById(prev);
    if (bEl) bEl.dataset.editorState = 'warm';
    try {
      await del(`/api/v1/pages/${encodeURIComponent(pageId)}/leases/${encodeURIComponent(prev)}?field=text&conn_id=${encodeURIComponent(connId)}`);
    } catch { /* ignore release failure on unload */ }
  }

  function resetLeaseIdle() {
    clearTimeout(leaseIdleTimer);
    if (leasedBlockId) {
      leaseIdleTimer = setTimeout(() => { releaseLease(); }, LEASE_IDLE_MS);
    }
  }

  function syncBlockTextModel(blockEl, recordUndo = true) {
    const id = blockEl.dataset.blockId;
    const ed = editableEl(blockEl);
    const mod = blockMap.get(id);
    if (!id || !ed || !mod) return;

    const prevSpans = mod.props?.text || [];
    const nextSpans = mod.type === 'code' ? null : readSpansFromDOM(ed);
    if (mod.type === 'code') {
      const prevCode = mod.props?.code || '';
      const nextCode = ed.textContent || '';
      if (prevCode === nextCode) return;
      mod.props = { ...mod.props, code: nextCode };
      if (recordUndo) {
        pushUndo({ kind: 'props', blockId: id, before: { code: prevCode }, after: { code: nextCode }, coalesce: true });
      }
      queueOp({ op: 'update_props', block_id: id, patch: { code: nextCode } });
      return;
    }

    if (JSON.stringify(prevSpans) === JSON.stringify(nextSpans)) return;
    if (recordUndo) {
      pushUndo({ kind: 'text', blockId: id, before: prevSpans, after: nextSpans, coalesce: true });
    }
    mod.props = { ...mod.props, text: nextSpans };
    queueOp({ op: 'update_text', block_id: id, text: nextSpans });
  }

  function createLocalBlockDOM(id, type, props, depth = 0) {
    const node = el('div', {
      className: 'block',
      id: `b-${id}`,
      draggable: canEdit ? 'true' : null,
      dataset: { blockId: id, blockType: type, blockVersion: '1', depth: String(depth), editorState: 'warm' },
    });
    if (canEdit) {
      node.appendChild(el('button', {
        className: 'block-handle',
        type: 'button',
        'aria-label': 'Block menu',
        dataset: { blockMenuTrigger: id },
        textContent: '⋮⋮',
      }));
    }
    const content = el('div', { className: 'block-content' });
    if (type === 'divider') {
      content.appendChild(el('hr', { className: 'doc-divider', role: 'separator' }));
    } else if (type === 'todo') {
      const cb = el('input', { type: 'checkbox', className: 'todo-checkbox', 'aria-label': 'Toggle to-do', checked: Boolean(props.checked) });
      const span = el('span', { className: 'todo-text block-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'To-do item', dataset: { field: 'text' } });
      renderSpansToElement(span, props.text || []);
      content.appendChild(el('ul', { className: 'todo-list', role: 'list' }, el('li', { className: 'todo-item' }, cb, span)));
    } else if (type === 'callout') {
      const body = el('div', { className: 'callout-body block-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Callout', dataset: { field: 'text' } });
      renderSpansToElement(body, props.text || []);
      content.appendChild(el('aside', { className: 'doc-callout tone-neutral', role: 'note' }, body));
    } else if (type === 'code') {
      const codeEl = el('code', { className: 'block-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Code block', dataset: { field: 'code' }, textContent: props.code || '' });
      content.appendChild(el('div', { className: 'code-block' },
        el('div', { className: 'code-header' }, el('span', { className: 'code-lang', textContent: props.language || 'text' }), el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Copy', dataset: { action: 'copy-code' } })),
        el('pre', { className: 'code-pre' }, codeEl)));
    } else if (type === 'heading') {
      const tag = props.level === 3 ? 'h3' : 'h2';
      const cls = props.level === 3 ? 'doc-h3 block-editable' : 'doc-h2 block-editable';
      const h = el(tag, { className: cls, contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': `Heading ${props.level || 2}`, dataset: { field: 'text' } });
      renderSpansToElement(h, props.text || []);
      content.appendChild(h);
    } else {
      const p = el('p', { className: 'doc-paragraph block-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Paragraph', dataset: { field: 'text' } });
      renderSpansToElement(p, props.text || []);
      content.appendChild(p);
    }
    node.appendChild(el('div', { className: 'block-body' }, content));
    return node;
  }

  function insertNewBlock(kind, afterId = null) {
    if (!canEdit) return;
    let type = kind;
    let props = { text: [] };
    if (kind === 'heading-2') { type = 'heading'; props = { level: 2, text: [] }; }
    else if (kind === 'heading-3') { type = 'heading'; props = { level: 3, text: [] }; }
    else if (kind === 'todo') { props = { checked: false, text: [] }; }
    else if (kind === 'callout') { props = { icon: 'info', tone: 'neutral', text: [] }; }
    else if (kind === 'code') { props = { language: 'go', code: '' }; }
    else if (kind === 'divider') { props = {}; }
    else if (kind === 'table') { props = { header: true, rows: [[[{ t: 'text', v: 'Column 1' }], [{ t: 'text', v: 'Column 2' }]], [[{ t: 'text', v: '' }], [{ t: 'text', v: '' }]]] }; }

    const newId = uuidv7();
    const emptyHint = $('#page-empty-hint', blocksContainer);
    if (emptyHint) emptyHint.remove();

    const dom = createLocalBlockDOM(newId, type, props, 0);
    const afterEl = afterId ? blockElById(afterId) : null;
    if (afterEl && afterEl.parentElement) {
      afterEl.parentElement.insertBefore(dom, afterEl.nextSibling);
    } else {
      blocksContainer.appendChild(dom);
    }
    blockMap.set(newId, { id: newId, type, depth: 0, version: 1, props });
    pushUndo({ kind: 'insert', blockId: newId, afterId });
    queueOp({ op: 'insert', client_block_id: newId, after_id: afterId, type, props });

    const ed = editableEl(dom);
    if (ed) {
      focusElement(ed);
      setCaretOffset(ed, 0);
    }
    showToast(`Inserted ${type} block`);
  }

  function convertBlock(blockEl, targetType, extraProps = {}) {
    const id = blockEl.dataset.blockId;
    const mod = blockMap.get(id);
    if (!id || !mod) return;
    const spans = mod.props?.text || readSpansFromDOM(editableEl(blockEl) || blockEl);
    const nextProps = targetType === 'code'
      ? { language: 'text', code: spans.map((s) => s.v || '').join('') }
      : targetType === 'divider'
        ? {}
        : { text: spans, ...extraProps };
    const nextDom = createLocalBlockDOM(id, targetType, nextProps, mod.depth || 0);
    blockEl.replaceWith(nextDom);
    mod.type = targetType;
    mod.props = nextProps;
    queueOp({ op: 'convert', block_id: id, type: targetType, props: nextProps });
    const ed = editableEl(nextDom);
    if (ed) {
      focusElement(ed);
      setCaretOffset(ed, spansLength(spans));
    }
  }

  function tryMarkdownRule(blockEl) {
    if (blockEl.dataset.blockType !== 'paragraph') return false;
    const ed = editableEl(blockEl);
    if (!ed) return false;
    const txt = ed.textContent || '';
    const rules = [
      ['### ', 'heading', { level: 3 }],
      ['## ', 'heading', { level: 2 }],
      ['# ', 'heading', { level: 2 }],
      ['[] ', 'todo', { checked: false }],
      ['- ', 'todo', { checked: false }],
      ['> ', 'callout', { icon: 'info', tone: 'neutral' }],
      ['---', 'divider', {}],
      ['```', 'code', { language: 'text' }],
    ];
    for (const [prefix, target, extra] of rules) {
      if (txt === prefix || (prefix.endsWith(' ') && txt.startsWith(prefix))) {
        const rest = txt.slice(prefix.length);
        const mod = blockMap.get(blockEl.dataset.blockId);
        if (mod) mod.props = { text: rest ? [{ t: 'text', v: rest }] : [] };
        ed.textContent = rest;
        convertBlock(blockEl, target, extra);
        return true;
      }
    }
    return false;
  }

  function openSlashMenu(blockId = null) {
    if (!slashPopover) return;
    slashTargetBlockId = blockId;
    slashPopover.hidden = false;
    if (slashTrigger) slashTrigger.setAttribute('aria-expanded', 'true');
    const items = $$('.slash-item', slashPopover);
    slashActiveIdx = 0;
    items.forEach((it, idx) => {
      it.hidden = false;
      it.setAttribute('aria-selected', idx === 0 ? 'true' : 'false');
    });
    if (items[0] && slashTargetBlockId) {
      const bEl = blockElById(slashTargetBlockId);
      const ed = bEl ? editableEl(bEl) : null;
      if (ed) ed.setAttribute('aria-activedescendant', items[0].id);
    }
  }

  function closeSlashMenu() {
    if (!slashPopover || slashPopover.hidden) return;
    slashPopover.hidden = true;
    if (slashTrigger) slashTrigger.setAttribute('aria-expanded', 'false');
    if (slashTargetBlockId) {
      const bEl = blockElById(slashTargetBlockId);
      const ed = bEl ? editableEl(bEl) : null;
      if (ed) ed.removeAttribute('aria-activedescendant');
    }
    slashTargetBlockId = null;
  }

  function updateToolbar() {
    if (!toolbar || !canEdit) return;
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
      toolbar.hidden = true;
      return;
    }
    const range = sel.getRangeAt(0);
    const ed = range.commonAncestorContainer.nodeType === Node.ELEMENT_NODE
      ? range.commonAncestorContainer.closest('.block-editable')
      : range.commonAncestorContainer.parentElement?.closest('.block-editable');
    if (!ed || !root.contains(ed) || ed.dataset.field === 'code') {
      toolbar.hidden = true;
      return;
    }
    const rect = range.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      toolbar.hidden = true;
      return;
    }
    toolbar.hidden = false;
    toolbar.style.top = `${Math.max(8, rect.top - 34)}px`;
    toolbar.style.left = `${Math.max(8, Math.min(window.innerWidth - 220, rect.left))}px`;
  }

  function applyToolbarFormat(fmt) {
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) return;
    const range = sel.getRangeAt(0);
    const ed = range.startContainer.parentElement?.closest('.block-editable');
    const blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl) return;

    const { anchor, focus } = getCaretOffset(ed);
    const start = Math.min(anchor, focus);
    const end = Math.max(anchor, focus);
    if (end <= start) return;

    const spans = readSpansFromDOM(ed);
    let nextSpans = spans;
    if (fmt === 'link') {
      const href = window.prompt('Link URL (https://, mailto:, or /w/...):', 'https://');
      if (!href || !ALLOWED_SCHEMES.test(href.trim())) {
        if (href !== null) showToast('Link must start with https://, mailto:, or /w/');
        return;
      }
      const [before, rest] = splitSpansAt(spans, start);
      const [mid, after] = splitSpansAt(rest, end - start);
      if (mid.some((s) => s.t === 'mention')) {
        showToast('Cannot apply link over a mention');
        return;
      }
      const label = mid.map((s) => s.v || '').join('');
      nextSpans = [...before, { t: 'link', href: href.trim(), v: label }, ...after];
    } else if (fmt === 'code') {
      const [before, rest] = splitSpansAt(spans, start);
      const [mid, after] = splitSpansAt(rest, end - start);
      const txt = mid.map((s) => s.v || '').join('');
      nextSpans = [...before, { t: 'code', v: txt }, ...after];
    } else {
      nextSpans = applyMarkToRange(spans, start, end, fmt);
    }

    renderSpansToElement(ed, nextSpans);
    setCaretOffset(ed, start, end);
    syncBlockTextModel(blockEl, true);
  }

  async function openMentionMenu(blockEl) {
    if (!mentionPopover) return;
    mentionTargetBlockId = blockEl.dataset.blockId;
    clearChildren(mentionPopover);
    mentionPopover.hidden = false;
    const rect = blockEl.getBoundingClientRect();
    mentionPopover.style.top = `${rect.bottom - root.getBoundingClientRect().top + 4}px`;
    mentionPopover.style.left = '36px';
    try {
      const res = await get(`/api/v1/search?type=person&limit=5&workspace_id=${encodeURIComponent(bootstrap.workspace_id || '')}`);
      const items = res?.results || [];
      if (items.length === 0) {
        mentionPopover.appendChild(el('div', { className: 'nav-empty', textContent: 'No matching members' }));
        return;
      }
      for (const item of items) {
        const uid = item.user_id || item.id || '';
        const name = item.name || item.title || 'Member';
        mentionPopover.appendChild(el('button', {
          className: 'slash-item',
          role: 'option',
          type: 'button',
          textContent: `@${name}`,
          dataset: { mentionId: uid, mentionName: `@${name}` },
        }));
      }
    } catch {
      mentionPopover.hidden = true;
    }
  }

  // --- Single Delegated Listeners on [data-island="editor"] ---

  root.addEventListener('focusin', (e) => {
    const blockEl = e.target.closest?.('[data-block-id]');
    if (!blockEl || !e.target.closest('.block-editable')) return;
    blockEl.dataset.editorState = 'warm';
    acquireLease(blockEl.dataset.blockId);
  });

  root.addEventListener('focusout', (e) => {
    const blockEl = e.target.closest?.('[data-block-id]');
    if (!blockEl) return;
    if (e.relatedTarget && blockEl.contains(e.relatedTarget)) return;
    syncBlockTextModel(blockEl, true);
    flushOps();
    if (leasedBlockId === blockEl.dataset.blockId) {
      releaseLease();
    }
  });

  root.addEventListener('compositionstart', (e) => {
    const ed = e.target.closest?.('.block-editable');
    if (ed) ed.dataset.composing = 'true';
  });

  root.addEventListener('compositionend', (e) => {
    const ed = e.target.closest?.('.block-editable');
    const blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl) return;
    delete ed.dataset.composing;
    syncBlockTextModel(blockEl, true);
  });

  root.addEventListener('beforeinput', (e) => {
    if (!canEdit) { e.preventDefault(); return; }
    const ed = e.target.closest?.('.block-editable');
    if (!ed) return;
    if (e.isComposing || ed.dataset.composing === 'true') return;

    if (e.inputType === 'historyUndo') {
      e.preventDefault();
      runUndo(false);
    } else if (e.inputType === 'historyRedo') {
      e.preventDefault();
      runUndo(true);
    } else if (e.inputType === 'formatBold') {
      e.preventDefault();
      applyToolbarFormat('b');
    } else if (e.inputType === 'formatItalic') {
      e.preventDefault();
      applyToolbarFormat('i');
    } else if (e.inputType === 'formatUnderline') {
      e.preventDefault();
      applyToolbarFormat('u');
    }
  });

  root.addEventListener('input', (e) => {
    const ed = e.target.closest?.('.block-editable');
    const blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl || ed.dataset.composing === 'true') return;
    resetLeaseIdle();

    const txt = ed.textContent || '';
    if (txt === '/' && blockEl.dataset.blockType === 'paragraph') {
      openSlashMenu(blockEl.dataset.blockId);
    } else if (txt.endsWith('@')) {
      openMentionMenu(blockEl);
    } else {
      closeSlashMenu();
      if (mentionPopover) mentionPopover.hidden = true;
    }

    if (!tryMarkdownRule(blockEl)) {
      syncBlockTextModel(blockEl, true);
    }
  });

  root.addEventListener('paste', (e) => {
    const ed = e.target.closest?.('.block-editable');
    const blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl || !canEdit) return;
    e.preventDefault();

    const dt = e.clipboardData;
    if (!dt) return;
    const plain = dt.getData('text/plain');
    const html = dt.getData('text/html');
    const { anchor, focus } = getCaretOffset(ed);
    const start = Math.min(anchor, focus);
    const end = Math.max(anchor, focus);

    let insertSpans;
    if (plain) {
      const clean = normalizePasteText(plain);
      insertSpans = ALLOWED_SCHEMES.test(clean.trim()) && !/\s/.test(clean.trim())
        ? [{ t: 'link', href: clean.trim(), v: clean.trim() }]
        : [{ t: 'text', v: clean }];
    } else if (html) {
      insertSpans = parseHTMLToSpans(html);
    } else {
      return;
    }

    const current = readSpansFromDOM(ed);
    const [left] = splitSpansAt(current, start);
    const [, right] = splitSpansAt(current, end);
    const merged = [...left, ...insertSpans, ...right];
    renderSpansToElement(ed, merged);
    setCaretOffset(ed, start + spansLength(insertSpans));
    syncBlockTextModel(blockEl, true);
  });

  root.addEventListener('keydown', (e) => {
    if (!canEdit) return;
    const mod = e.metaKey || e.ctrlKey;
    const ed = e.target.closest?.('.block-editable');
    const blockEl = e.target.closest?.('[data-block-id]');

    if (slashPopover && !slashPopover.hidden) {
      const items = $$('.slash-item', slashPopover).filter((i) => !i.hidden);
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        slashActiveIdx = (slashActiveIdx + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
        items.forEach((it, idx) => it.setAttribute('aria-selected', idx === slashActiveIdx ? 'true' : 'false'));
        return;
      }
      if (e.key === 'Enter' && items[slashActiveIdx]) {
        e.preventDefault();
        const kind = items[slashActiveIdx].dataset.insert;
        const targetId = slashTargetBlockId;
        closeSlashMenu();
        if (targetId) {
          const tEl = blockElById(targetId);
          if (tEl && editableEl(tEl)) editableEl(tEl).textContent = '';
          const targetType = kind.startsWith('heading') ? 'heading' : kind;
          const extra = kind === 'heading-3' ? { level: 3 } : kind === 'heading-2' ? { level: 2 } : kind === 'todo' ? { checked: false } : kind === 'callout' ? { icon: 'info', tone: 'neutral' } : {};
          convertBlock(tEl, targetType, extra);
        } else {
          insertNewBlock(kind);
        }
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        closeSlashMenu();
        return;
      }
    }

    if (mod && e.key.toLowerCase() === 'z') {
      e.preventDefault();
      runUndo(e.shiftKey);
      return;
    }
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'b') { e.preventDefault(); applyToolbarFormat('b'); return; }
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'i') { e.preventDefault(); applyToolbarFormat('i'); return; }
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'e') { e.preventDefault(); applyToolbarFormat('code'); return; }
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'k') { e.preventDefault(); applyToolbarFormat('link'); return; }
    if (e.altKey && e.key === 'F10' && toolbar && !toolbar.hidden) {
      e.preventDefault();
      const firstBtn = $('button', toolbar);
      if (firstBtn) focusElement(firstBtn);
      return;
    }

    if (!blockEl || !ed) return;
    const id = blockEl.dataset.blockId;

    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      moveBlockSibling(blockEl, e.key === 'ArrowUp' ? -1 : 1);
      return;
    }

    if (e.key === 'Tab') {
      if (ed.classList.contains('table-cell-editable')) return;
      e.preventDefault();
      const depth = Number(blockEl.dataset.depth || 0);
      if (!e.shiftKey) {
        if (depth >= MAX_DEPTH) {
          showToast('Maximum nesting depth is 5 levels');
          return;
        }
        const prev = blockEl.previousElementSibling;
        if (!prev || !prev.dataset.blockId) return;
        let childWrap = $('.block-children', prev);
        if (!childWrap) {
          childWrap = el('div', { className: 'block-children' });
          $('.block-body', prev)?.appendChild(childWrap);
        }
        childWrap.appendChild(blockEl);
        blockEl.dataset.depth = String(depth + 1);
        queueOp({ op: 'indent', block_id: id });
        focusElement(ed);
      } else if (depth > 0) {
        const parentBlock = blockEl.parentElement?.closest('[data-block-id]');
        if (parentBlock && parentBlock.parentElement) {
          parentBlock.parentElement.insertBefore(blockEl, parentBlock.nextSibling);
          blockEl.dataset.depth = String(depth - 1);
          queueOp({ op: 'outdent', block_id: id });
          focusElement(ed);
        }
      }
      return;
    }

    if (e.key === 'Enter' && !e.shiftKey && blockEl.dataset.blockType !== 'code') {
      e.preventDefault();
      const { anchor } = getCaretOffset(ed);
      const snapped = snapGraphemeOffset(ed.textContent || '', anchor, -1);
      const spans = readSpansFromDOM(ed);
      const [left, right] = splitSpansAt(spans, snapped);
      renderSpansToElement(ed, left);
      const mod = blockMap.get(id);
      if (mod) mod.props = { ...mod.props, text: left };
      const newId = uuidv7();
      const dom = createLocalBlockDOM(newId, 'paragraph', { text: right }, Number(blockEl.dataset.depth || 0));
      blockEl.parentElement.insertBefore(dom, blockEl.nextSibling);
      blockMap.set(newId, { id: newId, type: 'paragraph', depth: Number(blockEl.dataset.depth || 0), version: 1, props: { text: right } });
      queueOp({ op: 'split', block_id: id, offset: snapped, into_id: newId });
      const nextEd = editableEl(dom);
      if (nextEd) {
        focusElement(nextEd);
        setCaretOffset(nextEd, 0);
      }
      return;
    }

    if (e.key === 'Backspace') {
      const { anchor, collapsed } = getCaretOffset(ed);
      if (collapsed && anchor === 0) {
        if (blockEl.dataset.blockType !== 'paragraph') {
          e.preventDefault();
          convertBlock(blockEl, 'paragraph');
          return;
        }
        const prev = blockEl.previousElementSibling;
        if (prev && prev.dataset.blockId && editableEl(prev)) {
          e.preventDefault();
          const prevEd = editableEl(prev);
          const prevSpans = readSpansFromDOM(prevEd);
          const curSpans = readSpansFromDOM(ed);
          const joinPos = spansLength(prevSpans);
          const combined = [...prevSpans, ...curSpans];
          renderSpansToElement(prevEd, combined);
          blockEl.remove();
          blockMap.delete(id);
          queueOp({ op: 'merge', block_id: id, into_id: prev.dataset.blockId });
          focusElement(prevEd);
          setCaretOffset(prevEd, joinPos);
        }
      }
    }
  });

  root.addEventListener('change', (e) => {
    const cb = e.target.closest?.('.todo-checkbox');
    const blockEl = cb?.closest('[data-block-id]');
    if (!cb || !blockEl || !canEdit) return;
    cb.closest('.todo-item')?.classList.toggle('done', cb.checked);
    const id = blockEl.dataset.blockId;
    const mod = blockMap.get(id);
    if (mod) mod.props = { ...mod.props, checked: cb.checked };
    queueOp({ op: 'update_props', block_id: id, patch: { checked: cb.checked } });
  });

  root.addEventListener('click', async (e) => {
    const copyBtn = e.target.closest?.('[data-action="copy-code"]');
    if (copyBtn) {
      const code = copyBtn.closest('.code-block')?.querySelector('pre code')?.textContent || '';
      try {
        await navigator.clipboard.writeText(code);
        showToast('Copied code block');
      } catch {
        showToast('Unable to copy');
      }
      return;
    }

    const slashOpt = e.target.closest?.('.slash-item[data-insert]');
    if (slashOpt) {
      const kind = slashOpt.dataset.insert;
      const targetId = slashTargetBlockId;
      closeSlashMenu();
      if (targetId) {
        const tEl = blockElById(targetId);
        if (tEl && editableEl(tEl)) editableEl(tEl).textContent = '';
        const targetType = kind.startsWith('heading') ? 'heading' : kind;
        const extra = kind === 'heading-3' ? { level: 3 } : kind === 'heading-2' ? { level: 2 } : kind === 'todo' ? { checked: false } : kind === 'callout' ? { icon: 'info', tone: 'neutral' } : {};
        convertBlock(tEl, targetType, extra);
      } else {
        insertNewBlock(kind);
      }
      return;
    }

    if (e.target.closest?.('#slash-trigger')) {
      if (slashPopover?.hidden) openSlashMenu(null);
      else closeSlashMenu();
      return;
    }

    const fmtBtn = e.target.closest?.('#format-toolbar [data-fmt]');
    if (fmtBtn) {
      applyToolbarFormat(fmtBtn.dataset.fmt);
      return;
    }

    const mentionBtn = e.target.closest?.('[data-mention-id]');
    if (mentionBtn && mentionTargetBlockId) {
      const bEl = blockElById(mentionTargetBlockId);
      const ed = bEl ? editableEl(bEl) : null;
      if (bEl && ed) {
        const spans = readSpansFromDOM(ed);
        spans.push({ t: 'mention', id: mentionBtn.dataset.mentionId, v: mentionBtn.dataset.mentionName });
        spans.push({ t: 'text', v: ' ' });
        renderSpansToElement(ed, spans);
        syncBlockTextModel(bEl, true);
      }
      if (mentionPopover) mentionPopover.hidden = true;
      return;
    }

    const menuTrigger = e.target.closest?.('[data-block-menu-trigger]');
    if (menuTrigger && blockMenu) {
      menuTargetBlockId = menuTrigger.dataset.blockMenuTrigger;
      const rect = menuTrigger.getBoundingClientRect();
      const rootRect = root.getBoundingClientRect();
      blockMenu.hidden = false;
      blockMenu.style.top = `${rect.bottom - rootRect.top + 4}px`;
      blockMenu.style.left = `${Math.max(8, rect.left - rootRect.left)}px`;
      return;
    }

    const baction = e.target.closest?.('#block-menu [data-baction]');
    if (baction && menuTargetBlockId) {
      const target = blockElById(menuTargetBlockId);
      const act = baction.dataset.baction;
      blockMenu.hidden = true;
      if (!target) return;
      if (act === 'turn-paragraph') convertBlock(target, 'paragraph');
      else if (act === 'turn-heading') convertBlock(target, 'heading', { level: 2 });
      else if (act === 'turn-todo') convertBlock(target, 'todo', { checked: false });
      else if (act === 'turn-callout') convertBlock(target, 'callout', { icon: 'info', tone: 'neutral' });
      else if (act === 'move-up') moveBlockSibling(target, -1);
      else if (act === 'move-down') moveBlockSibling(target, 1);
      else if (act === 'duplicate') {
        const mod = blockMap.get(menuTargetBlockId);
        if (mod) insertNewBlock(mod.type, menuTargetBlockId);
      } else if (act === 'copy-link') {
        const url = `${window.location.origin}${window.location.pathname}#b-${menuTargetBlockId}`;
        navigator.clipboard?.writeText(url).catch(() => {});
        showToast('Block link copied');
      } else if (act === 'delete') {
        target.remove();
        blockMap.delete(menuTargetBlockId);
        queueOp({ op: 'delete', block_id: menuTargetBlockId });
        announce('Block deleted');
      }
    }
  });

  root.addEventListener('dragstart', (e) => {
    const bEl = e.target.closest?.('[data-block-id]');
    if (!bEl || !canEdit) return;
    dragBlockId = bEl.dataset.blockId;
    e.dataTransfer?.setData('text/plain', dragBlockId);
  });

  root.addEventListener('dragover', (e) => {
    if (!dragBlockId) return;
    const bEl = e.target.closest?.('[data-block-id]');
    if (!bEl || bEl.dataset.blockId === dragBlockId) return;
    e.preventDefault();
    const rect = bEl.getBoundingClientRect();
    const before = e.clientY < rect.top + rect.height / 2;
    bEl.classList.toggle('is-drop-before', before);
    bEl.classList.toggle('is-drop-after', !before);
  });

  root.addEventListener('drop', (e) => {
    if (!dragBlockId) return;
    const target = e.target.closest?.('[data-block-id]');
    $$('.is-drop-before,.is-drop-after', root).forEach((n) => n.classList.remove('is-drop-before', 'is-drop-after'));
    const dragged = blockElById(dragBlockId);
    dragBlockId = null;
    if (!target || !dragged || target === dragged) return;
    e.preventDefault();
    const rect = target.getBoundingClientRect();
    const before = e.clientY < rect.top + rect.height / 2;
    target.parentElement.insertBefore(dragged, before ? target : target.nextSibling);
    const afterEl = dragged.previousElementSibling;
    queueOp({ op: 'move', block_id: dragged.dataset.blockId, after_id: afterEl?.dataset?.blockId || null });
  });

  function moveBlockSibling(blockEl, dir) {
    const parent = blockEl.parentElement;
    if (!parent) return;
    const target = dir < 0 ? blockEl.previousElementSibling : blockEl.nextElementSibling;
    if (!target || !target.dataset.blockId) return;
    if (dir < 0) parent.insertBefore(blockEl, target);
    else parent.insertBefore(target, blockEl);
    const prev = blockEl.previousElementSibling;
    queueOp({ op: 'move', block_id: blockEl.dataset.blockId, after_id: prev?.dataset?.blockId || null });
    const ed = editableEl(blockEl);
    if (ed) focusElement(ed);
  }

  function runUndo(isRedo) {
    const src = isRedo ? redoStack : undoStack;
    const dst = isRedo ? undoStack : redoStack;
    const item = src.pop();
    if (!item) return;
    dst.push(item);

    const target = isRedo ? item.after : item.before;
    if (item.kind === 'text') {
      const bEl = blockElById(item.blockId);
      const ed = bEl ? editableEl(bEl) : null;
      const mod = blockMap.get(item.blockId);
      if (bEl && ed && mod) {
        renderSpansToElement(ed, target || []);
        mod.props = { ...mod.props, text: target || [] };
        queueOp({ op: 'update_text', block_id: item.blockId, text: target || [] });
      }
    } else if (item.kind === 'props') {
      const bEl = blockElById(item.blockId);
      const ed = bEl ? editableEl(bEl) : null;
      const mod = blockMap.get(item.blockId);
      if (bEl && ed && mod && target) {
        ed.textContent = target.code || '';
        mod.props = { ...mod.props, ...target };
        queueOp({ op: 'update_props', block_id: item.blockId, patch: target });
      }
    }
  }

  document.addEventListener('selectionchange', () => {
    clearTimeout(toolbarTimer);
    toolbarTimer = setTimeout(updateToolbar, TOOLBAR_DELAY_MS);
  });

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') {
      flushOps();
      releaseLease();
    }
  });

  window.addEventListener('offline', setOfflineReadOnly);

  window.addEventListener('online', () => {
    hideStatusBanner();
    applyEditableControls(isEditableNow());
    setVersionPill(pendingOps.length > 0 ? 'saving' : 'synced');
    flushOps();
  });

  document.addEventListener('metis:acl-changed', (e) => {
    const frame = e.detail;
    if (frame?.revoked || (frame?.page_id && frame.page_id === pageId)) {
      revokedReadOnly = Boolean(frame?.revoked);
      applyEditableControls(isEditableNow());
      showReloadBanner('Permissions updated.');
    }
  });

  subscribeRealtime([`page:${pageId}`], async (frame) => {
    if (frame.type === 'lease' && frame.block_id && frame.holder?.id !== bootstrap.user_id) {
      renderRemoteLease(frame.block_id, frame.holder, frame.state === 'granted');
      return;
    }
    if (frame.type === 'inv' || frame.type === 'resync') {
      if (frame.version && frame.version <= pageVersion && frame.type === 'inv') return;
      const gap = (frame.version || 0) - pageVersion;
      const dirty = pendingOps.length > 0 || Boolean($('[data-composing="true"]', root));
      if (dirty || (frame.type === 'inv' && gap > 50)) {
        savePageDraft(pageId, pendingOps);
        showReloadBanner('Updated elsewhere');
        return;
      }
      try {
        await applySnapshot(await get(snapUrl(frame.type === 'resync' ? 0 : pageVersion)), true);
      } catch {
        showReloadBanner('Updated elsewhere');
      }
    }
  }, { since: pageVersion });

  onRealtimeStatus((st) => {
    if (st === 'offline' && !navigator.onLine) setOfflineReadOnly();
  });

  const restoredOps = loadRetryOps(pageId);
  if (restoredOps.length > 0) {
    pendingOps.push(...restoredOps);
    if (navigator.onLine) flushOps();
  }

  if (!navigator.onLine) setOfflineReadOnly();
  else setVersionPill(pendingOps.length > 0 ? 'saving' : 'synced');

  document.addEventListener('click', (e) => {
    if (blockMenu && !blockMenu.hidden && !blockMenu.contains(e.target) && !e.target.closest?.('[data-block-menu-trigger]')) {
      blockMenu.hidden = true;
    }
    if (slashPopover && !slashPopover.hidden && !slashPopover.contains(e.target) && !e.target.closest?.('#slash-trigger')) {
      closeSlashMenu();
    }
  });
}

initEditor();
