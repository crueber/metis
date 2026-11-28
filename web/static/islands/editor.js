// Metis D2 Block Editor Island
// Single delegated event surface on [data-island="editor"], zero innerHTML for user content.

import { ApiError, del, get, getCSRFToken, post, uuidv7 } from '../js/api.js';
import { $, $$, clearChildren, el, focusElement, readBootstrap } from '../js/dom.js';
import { createBlockDOM, filterSlashItems, handleTableCellKeydown, matchMarkdownPrefix, mountInlineDatabase, mutateTableStructure, openMentionPopover, positionPopover, readTablePropsFromDOM, stepBlockFocus, updateFloatingToolbar, uploadEditorFile } from '../js/editor-blocks.js';
import { loadRetryOps, onRealtimeStatus, renderConflictCard, savePageDraft, saveRetryOps, subscribeRealtime } from '../js/realtime.js';
import { ALLOWED_SCHEMES, applyFormatToCurrentSelection, getCaretOffset, isCaretAtEdge, normalizePasteText, parseHTMLToSpans, readSpansFromDOM, renderSpansToElement, setCaretOffset, snapGraphemeOffset, spansLength, splitSpansAt } from '../js/spans.js';
import { showToast } from '../js/toast.js';

const MAX_UNDO = 200;
const MAX_DEPTH = 4;
const BATCH_IDLE_MS = 800;
const BATCH_CEILING_MS = 2500;
const MAX_OPS_PER_BATCH = 100;
const LEASE_HEARTBEAT_MS = 5000;
const LEASE_IDLE_MS = 10000;
const TOOLBAR_DELAY_MS = 200;
const OFFLINE_RETRY_TTL_MS = 5 * 60 * 1000;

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
  let flushPromise = null;
  let toolbarTimer = null;
  let slashTargetBlockId = null;
  let slashStartOffset = 0;
  let slashActiveIdx = 0;
  let pendingMedia = null;
  let mentionTargetBlockId = null;
  let menuTargetBlockId = null;
  let leasedBlockId = null;
  let leasedLeaseId = '';
  let acquiringBlockId = null;
  let acquirePromise = null;
  let leaseHeartbeat = null;
  let leaseIdleTimer = null;
  let dragBlockId = null;
  let titleSavePromise = null;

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

  async function flushOps(skipBlockId = null) {
    clearTimeout(flushTimer);
    clearTimeout(ceilingTimer);
    flushTimer = null;
    ceilingTimer = null;
    if (titleSavePromise) {
      try { await titleSavePromise; } catch { /* ignore */ }
    }
    if (flushing && flushPromise) {
      await flushPromise;
      if (pendingOps.length > 0 && !skipBlockId) return flushOps();
      return;
    }
    if (pendingOps.length === 0) return;
    if (!navigator.onLine) {
      setOfflineReadOnly();
      return;
    }

    const createdInBatch = new Set();
    let needIdx = -1;
    for (let i = 0; i < pendingOps.length; i++) {
      const o = pendingOps[i];
      if (o.op === 'insert' && o.client_block_id) createdInBatch.add(o.client_block_id);
      if (o.op === 'split' && o.into_id) createdInBatch.add(o.into_id);
      if ((o.op === 'update_text' || o.op === 'split') && !o.lease_id && o.block_id && !createdInBatch.has(o.block_id)) {
        needIdx = i;
        break;
      }
    }
    if (needIdx === 0) {
      const targetId = pendingOps[0].block_id;
      if (skipBlockId === targetId) return;
      if (leasedBlockId !== targetId || !leasedLeaseId) {
        const ok = await (acquiringBlockId === targetId && acquirePromise ? acquirePromise : acquireLease(targetId));
        if (!ok && (!leasedBlockId || leasedBlockId !== targetId)) return;
      }
      for (const o of pendingOps) {
        if ((o.op === 'update_text' || o.op === 'split') && o.block_id === targetId && !o.lease_id && leasedLeaseId) {
          o.lease_id = leasedLeaseId;
        }
      }
    }
    if (pendingOps.length === 0) return;

    const scanCreated = new Set();
    let nextNeedIdx = -1;
    for (let i = 0; i < pendingOps.length; i++) {
      const o = pendingOps[i];
      if (o.op === 'insert' && o.client_block_id) scanCreated.add(o.client_block_id);
      if (o.op === 'split' && o.into_id) scanCreated.add(o.into_id);
      if ((o.op === 'update_text' || o.op === 'split') && !o.lease_id && o.block_id && !scanCreated.has(o.block_id)) {
        nextNeedIdx = i;
        break;
      }
    }
    if (nextNeedIdx === 0) return;
    const spliceCount = nextNeedIdx > 0 ? Math.min(nextNeedIdx, MAX_OPS_PER_BATCH) : MAX_OPS_PER_BATCH;
    flushing = true;
    const run = (async () => {
    const batch = pendingOps.splice(0, spliceCount);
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
          mod.version = pendingOps.some((o) => o.block_id === ap.block_id || o.into_id === ap.block_id)
            ? Math.max(mod.version || 1, ap.block_version)
            : ap.block_version;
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
      flushPromise = null;
      if (pendingOps.length > 0 && navigator.onLine && conflictBatch.length === 0 && !skipBlockId) {
        flushTimer = setTimeout(flushOps, BATCH_IDLE_MS);
      } else if (pendingOps.length === 0 && !skipBlockId) {
        const activeEd = document.activeElement?.closest?.('.block-editable');
        const activeBid = activeEd?.closest?.('[data-block-id]')?.dataset?.blockId;
        if (activeBid && activeBid !== leasedBlockId && blockMap.has(activeBid)) {
          acquireLease(activeBid);
        }
      }
    }
    })();
    flushPromise = run;
    return run;
  }

  async function acquireLease(blockId) {
    if (!canEdit || !blockId || leasedBlockId === blockId) return true;
    if (acquiringBlockId === blockId && acquirePromise) return acquirePromise;
    acquiringBlockId = blockId;
    const p = (async () => {
      await releaseLease();
      if (flushing || pendingOps.length > 0) await flushOps(blockId);
      if (pendingOps.some((o) => o.client_block_id === blockId || o.into_id === blockId)) return false;
      try {
        const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/leases`, {
          block_id: blockId,
          field: 'text',
          conn_id: connId,
        });
        leasedBlockId = blockId;
        leasedLeaseId = res?.lease?.id || res?.id || '';
        for (const o of pendingOps) {
          if ((o.op === 'update_text' || o.op === 'split') && o.block_id === blockId && !o.lease_id && leasedLeaseId) {
            o.lease_id = leasedLeaseId;
          }
        }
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
        if (pendingOps.length > 0 && !flushing && !flushTimer) flushTimer = setTimeout(flushOps, BATCH_IDLE_MS);
        return Boolean(res);
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          const bEl = blockElById(blockId);
          const ed = bEl ? editableEl(bEl) : null;
          if (ed) ed.setAttribute('contenteditable', 'false');
          showToast(err.detail || 'Editing in another tab or by another user');
        }
        return false;
      } finally {
        if (acquirePromise === p) {
          acquiringBlockId = null;
          acquirePromise = null;
        }
      }
    })();
    acquirePromise = p;
    return p;
  }

  async function releaseLease() {
    clearInterval(leaseHeartbeat);
    clearTimeout(leaseIdleTimer);
    leaseHeartbeat = null;
    leaseIdleTimer = null;
    if (!leasedBlockId) return;
    const prev = leasedBlockId;
    if (flushing || pendingOps.some((o) => o.block_id === prev || o.into_id === prev)) {
      await flushOps();
    }
    if (leasedBlockId !== prev) return;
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
    return createBlockDOM(id, type, props, depth, canEdit);
  }

  function resolveAfterId(explicitAfterId) {
    if (explicitAfterId) {
      const b = blockElById(explicitAfterId);
      const rootBlock = b?.closest?.('[data-depth="0"]') || b;
      return rootBlock?.dataset?.blockId || explicitAfterId;
    }
    const last = blocksContainer.lastElementChild;
    return last?.dataset?.blockId || null;
  }

  function insertNewBlock(kind, afterId = null, customProps = null) {
    if (!canEdit) return null;
    let type = kind;
    let props = customProps || { text: [] };
    if (!customProps) {
      if (kind === 'heading-2') { type = 'heading'; props = { level: 2, text: [] }; }
      else if (kind === 'heading-3') { type = 'heading'; props = { level: 3, text: [] }; }
      else if (kind === 'todo') { props = { checked: false, text: [] }; }
      else if (kind === 'callout') { props = { icon: 'info', tone: 'neutral', text: [] }; }
      else if (kind === 'code') { props = { language: 'go', code: '' }; }
      else if (kind === 'divider') { props = {}; }
      else if (kind === 'table') { props = { header: true, rows: [[[{ t: 'text', v: 'Column 1' }], [{ t: 'text', v: 'Column 2' }]], [[{ t: 'text', v: '' }], [{ t: 'text', v: '' }]]] }; }
    }

    const isPrepend = afterId === '__start__';
    const exactAfterId = isPrepend || afterId === false ? null : resolveAfterId(afterId);
    const newId = uuidv7();
    $('#page-empty-hint', blocksContainer)?.remove();

    const dom = createLocalBlockDOM(newId, type, props, 0);
    const afterEl = exactAfterId ? blockElById(exactAfterId) : null;
    if (isPrepend && blocksContainer.firstElementChild) {
      blocksContainer.insertBefore(dom, blocksContainer.firstElementChild);
    } else if (afterEl && afterEl.parentElement) {
      afterEl.parentElement.insertBefore(dom, afterEl.nextSibling);
    } else {
      blocksContainer.appendChild(dom);
    }
    blockMap.set(newId, { id: newId, type, depth: 0, version: 1, props });
    pushUndo({ kind: 'insert', blockId: newId, afterId: exactAfterId, type, props });
    queueOp({ op: 'insert', client_block_id: newId, after_id: exactAfterId, type, props, ...(exactAfterId ? {} : { prepend: isPrepend }) });

    const ed = editableEl(dom) || $('.table-cell-editable', dom);
    if (ed) {
      focusElement(ed);
      if (ed.classList.contains('block-editable')) setCaretOffset(ed, 0);
    }
    showToast(`Inserted ${type} block`);
    return dom;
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
    const hit = matchMarkdownPrefix(ed.textContent || '');
    if (!hit) return false;
    const mod = blockMap.get(blockEl.dataset.blockId);
    if (mod) mod.props = { text: hit.rest ? [{ t: 'text', v: hit.rest }] : [] };
    ed.textContent = hit.rest;
    convertBlock(blockEl, hit.target, hit.extra);
    return true;
  }

  function filterSlashMenu(query) {
    slashActiveIdx = filterSlashItems(slashPopover, query, slashTargetBlockId ? blockElById(slashTargetBlockId) : null);
  }

  function openSlashMenu(blockId = null, startOffset = 0) {
    if (!slashPopover) return;
    slashTargetBlockId = blockId;
    slashStartOffset = startOffset;
    slashPopover.hidden = false;
    if (slashTrigger) slashTrigger.setAttribute('aria-expanded', 'true');
    filterSlashMenu('');
    const anchor = blockId ? blockElById(blockId) : slashTrigger;
    if (anchor) positionPopover(slashPopover, anchor, !blockId);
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
    slashStartOffset = 0;
  }

  function stripSlashQuery(tEl, syncEmpty = false) {
    const ed = tEl ? editableEl(tEl) : null;
    if (!ed) return false;
    const { anchor } = getCaretOffset(ed);
    const spans = readSpansFromDOM(ed);
    const [left] = splitSpansAt(spans, slashStartOffset);
    const [, right] = splitSpansAt(spans, anchor);
    const cleaned = [...left, ...right];
    renderSpansToElement(ed, cleaned);
    setCaretOffset(ed, slashStartOffset);
    const mod = blockMap.get(tEl.dataset.blockId);
    if (mod) {
      mod.props = { ...mod.props, text: cleaned };
      if (spansLength(cleaned) > 0 || syncEmpty) queueOp({ op: 'update_text', block_id: tEl.dataset.blockId, text: cleaned });
    }
    return spansLength(cleaned) === 0;
  }

  function removeEmptyTriggerBlock(tEl) {
    const prevId = tEl.previousElementSibling?.dataset?.blockId || '__start__';
    const tid = tEl.dataset.blockId;
    tEl.remove();
    blockMap.delete(tid);
    if (leasedBlockId === tid) { leasedBlockId = null; leasedLeaseId = ''; }
    queueOp({ op: 'delete', block_id: tid });
    return prevId;
  }

  async function selectSlashOption(kind) {
    const targetId = slashTargetBlockId;
    const tEl = targetId ? blockElById(targetId) : null;
    const isMedia = kind === 'image' || kind === 'file';
    const wasEmpty = tEl ? stripSlashQuery(tEl, isMedia) : false;
    closeSlashMenu();
    const afterId = targetId ? resolveAfterId(targetId) : resolveAfterId(null);

    if (isMedia) {
      const canReplace = wasEmpty && tEl && tEl.dataset.blockType === 'paragraph' && Number(tEl.dataset.depth || 0) === 0;
      pendingMedia = { type: kind, afterId, replaceId: canReplace ? targetId : null };
      const inp = $(kind === 'image' ? '#editor-image-input' : '#editor-file-input', root);
      if (inp) { inp.value = ''; inp.click(); }
      return;
    }

    if (kind === 'database') {
      try {
        const res = await post('/api/v1/pages', { workspace_id: bootstrap.workspace_id, title: 'Task Tracker', kind: 'collection' });
        const collId = res?.collection?.id || res?.collection_id;
        const viewId = res?.collection?.default_view_id || '';
        if (!collId) throw new Error('missing collection');
        const insertAt = (wasEmpty && tEl && tEl.dataset.blockType === 'paragraph' && Number(tEl.dataset.depth || 0) === 0)
          ? removeEmptyTriggerBlock(tEl)
          : afterId;
        const dom = insertNewBlock('database', insertAt, { collection_id: collId, view_id: viewId });
        if (dom) await mountInlineDatabase($('.block-content', dom), collId, viewId, pageId);
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to create database');
      }
      return;
    }

    const convertible = ['paragraph', 'heading-2', 'heading-3', 'todo', 'callout', 'code', 'divider'];
    if (tEl && wasEmpty && tEl.dataset.blockType === 'paragraph' && convertible.includes(kind)) {
      const targetType = kind.startsWith('heading') ? 'heading' : kind;
      const extra = kind === 'heading-3' ? { level: 3 } : kind === 'heading-2' ? { level: 2 } : kind === 'todo' ? { checked: false } : kind === 'callout' ? { icon: 'info', tone: 'neutral' } : {};
      convertBlock(tEl, targetType, extra);
    } else if (kind === 'table' && tEl && wasEmpty && tEl.dataset.blockType === 'paragraph' && Number(tEl.dataset.depth || 0) === 0) {
      insertNewBlock('table', removeEmptyTriggerBlock(tEl));
    } else {
      insertNewBlock(kind, afterId);
    }
  }

  const updateToolbar = () => updateFloatingToolbar(toolbar, root, canEdit);

  function applyToolbarFormat(fmt) {
    applyFormatToCurrentSelection(fmt, (blockEl) => syncBlockTextModel(blockEl, true));
  }

  function openMentionMenu(blockEl) {
    mentionTargetBlockId = blockEl.dataset.blockId;
    openMentionPopover(mentionPopover, blockEl, bootstrap.workspace_id);
  }

  function allBlocksInOrder() {
    return $$('.block[data-block-id]', blocksContainer);
  }

  function stepAdjacentBlock(blockEl, dir) {
    return stepBlockFocus(blocksContainer, blockEl, dir);
  }

  function syncTableBlock(blockEl) {
    const id = blockEl?.dataset?.blockId;
    const mod = blockMap.get(id);
    if (!id || !mod) return;
    const nextProps = readTablePropsFromDOM(blockEl, mod.props);
    if (JSON.stringify(mod.props?.rows) === JSON.stringify(nextProps.rows)) return;
    mod.props = nextProps;
    queueOp({ op: 'update_props', block_id: id, patch: nextProps });
  }

  function syncImageMeta(blockEl) {
    const id = blockEl?.dataset?.blockId;
    const mod = blockMap.get(id);
    if (!id || !mod) return;
    const caption = $('[data-image-caption]', blockEl)?.textContent || '';
    const alt = $('[data-image-alt]', blockEl)?.value || '';
    if ((mod.props?.caption || '') === caption && (mod.props?.alt || '') === alt) return;
    mod.props = { ...mod.props, caption, alt };
    queueOp({ op: 'update_props', block_id: id, patch: { caption, alt } });
  }

  // --- Single Delegated Listeners on [data-island="editor"] ---

  root.addEventListener('focusin', (e) => {
    const blockEl = e.target.closest?.('[data-block-id]');
    if (!blockEl || !e.target.closest('.block-editable')) return;
    blockEl.dataset.editorState = 'warm';
    const bid = blockEl.dataset.blockId;
    if (pendingOps.some((o) => o.client_block_id === bid || o.into_id === bid || o.block_id === leasedBlockId)) return;
    acquireLease(bid);
  });

  root.addEventListener('focusout', (e) => {
    const blockEl = e.target.closest?.('[data-block-id]');
    if (!blockEl) return;
    if (e.relatedTarget && (blockEl.contains(e.relatedTarget) || slashPopover?.contains(e.relatedTarget))) return;
    if (e.target.closest?.('.table-cell-editable')) {
      syncTableBlock(blockEl);
      return;
    }
    if (e.target.closest?.('[data-image-caption], [data-image-alt]')) {
      syncImageMeta(blockEl);
      return;
    }
    syncBlockTextModel(blockEl, true);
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
    const blockEl = e.target.closest?.('[data-block-id]');
    if (!blockEl) return;
    if (e.target.closest?.('.table-cell-editable')) {
      syncTableBlock(blockEl);
      return;
    }
    if (e.target.closest?.('[data-image-caption], [data-image-alt]')) {
      syncImageMeta(blockEl);
      return;
    }
    const ed = e.target.closest?.('.block-editable');
    if (!ed || ed.dataset.composing === 'true') return;
    resetLeaseIdle();

    const txt = ed.textContent || '';
    const { anchor } = getCaretOffset(ed);
    const beforeCaret = txt.slice(0, anchor);
    const slashMatch = blockEl.dataset.blockType !== 'code' ? /(?:^|\s)\/([^\s]*)$/.exec(beforeCaret) : null;
    if (slashMatch) {
      const startOff = slashMatch.index + (slashMatch[0].startsWith('/') ? 0 : 1);
      if (!slashPopover || slashPopover.hidden || slashTargetBlockId !== blockEl.dataset.blockId) {
        openSlashMenu(blockEl.dataset.blockId, startOff);
      } else {
        slashStartOffset = startOff;
      }
      filterSlashMenu(slashMatch[1]);
    } else {
      closeSlashMenu();
      if (txt.endsWith('@')) openMentionMenu(blockEl);
      else if (mentionPopover) mentionPopover.hidden = true;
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
        if (items.length > 0) {
          slashActiveIdx = (slashActiveIdx + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
          items.forEach((it, idx) => {
            const act = idx === slashActiveIdx;
            it.classList.toggle('active', act);
            it.setAttribute('aria-selected', act ? 'true' : 'false');
          });
          items[slashActiveIdx].scrollIntoView({ block: 'nearest' });
          if (ed) ed.setAttribute('aria-activedescendant', items[slashActiveIdx].id);
        }
        return;
      }
      if (e.key === 'Enter' && items[slashActiveIdx]) {
        e.preventDefault();
        selectSlashOption(items[slashActiveIdx].dataset.insert);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        closeSlashMenu();
        return;
      }
    }

    if (blockEl && e.target.closest?.('.table-cell-editable')) {
      if (handleTableCellKeydown(e, blockEl, blocksContainer)) return;
    }

    if (blockEl && e.target.closest?.('[data-image-caption], [data-image-alt]')) {
      if (!e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
        if (stepAdjacentBlock(blockEl, e.key === 'ArrowUp' ? -1 : 1)) e.preventDefault();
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
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'k') {
      const sel = window.getSelection();
      if (ed && sel && !sel.isCollapsed) {
        e.preventDefault();
        e.stopPropagation();
        applyToolbarFormat('link');
      }
      return;
    }
    if (e.altKey && e.key === 'F10' && toolbar && !toolbar.hidden) {
      e.preventDefault();
      const firstBtn = $('button', toolbar);
      if (firstBtn) focusElement(firstBtn);
      return;
    }

    if (!blockEl || !ed) return;
    const id = blockEl.dataset.blockId;

    if (mod && e.altKey && (e.key === '0' || e.key === '2' || e.key === '3')) {
      e.preventDefault();
      if (e.key === '0') convertBlock(blockEl, 'paragraph');
      else convertBlock(blockEl, 'heading', { level: Number(e.key) });
      return;
    }
    if (mod && !e.shiftKey && e.key.toLowerCase() === 'd') {
      e.preventDefault();
      const modObj = blockMap.get(id);
      if (modObj) insertNewBlock(modObj.type, id, structuredClone ? structuredClone(modObj.props) : JSON.parse(JSON.stringify(modObj.props || {})));
      return;
    }
    if (mod && e.shiftKey && e.key === 'Backspace') {
      e.preventDefault();
      const prevEl = blockEl.previousElementSibling;
      const nextEl = blockEl.nextElementSibling;
      blockEl.remove();
      blockMap.delete(id);
      queueOp({ op: 'delete', block_id: id });
      const target = prevEl || nextEl;
      const ted = target ? editableEl(target) : null;
      if (ted) focusElement(ted);
      else if (target) stepAdjacentBlock(target, prevEl ? -1 : 1);
      return;
    }

    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      moveBlockSibling(blockEl, e.key === 'ArrowUp' ? -1 : 1);
      return;
    }

    if (!e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      const dir = e.key === 'ArrowUp' ? -1 : 1;
      if (isCaretAtEdge(ed, dir < 0 ? 'start' : 'end')) {
        if (stepAdjacentBlock(blockEl, dir)) e.preventDefault();
        return;
      }
    }

    if (e.key === 'Tab') {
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
      const spans = readSpansFromDOM(ed);
      if (blockEl.dataset.blockType === 'todo' && spansLength(spans) === 0) {
        const depth = Number(blockEl.dataset.depth || 0);
        if (depth > 0) {
          const parentBlock = blockEl.parentElement?.closest('[data-block-id]');
          if (parentBlock && parentBlock.parentElement) {
            parentBlock.parentElement.insertBefore(blockEl, parentBlock.nextSibling);
            blockEl.dataset.depth = String(depth - 1);
            queueOp({ op: 'outdent', block_id: id });
            focusElement(ed);
          }
        } else {
          convertBlock(blockEl, 'paragraph');
        }
        return;
      }
      const { anchor } = getCaretOffset(ed);
      const snapped = snapGraphemeOffset(ed.textContent || '', anchor, -1);
      const [left, right] = splitSpansAt(spans, snapped);
      renderSpansToElement(ed, left);
      const modObj = blockMap.get(id);
      if (modObj) modObj.props = { ...modObj.props, text: left };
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
        if (prev && prev.dataset.blockId) {
          e.preventDefault();
          const prevEd = editableEl(prev);
          if (prevEd) {
            const prevSpans = readSpansFromDOM(prevEd);
            const curSpans = readSpansFromDOM(ed);
            const joinPos = spansLength(prevSpans);
            const combined = [...prevSpans, ...curSpans];
            renderSpansToElement(prevEd, combined);
            const prevMod = blockMap.get(prev.dataset.blockId);
            if (prevMod) prevMod.props = { ...prevMod.props, text: combined };
            blockEl.remove();
            blockMap.delete(id);
            queueOp({ op: 'merge', block_id: id, into_id: prev.dataset.blockId });
            focusElement(prevEd);
            setCaretOffset(prevEd, joinPos);
          } else if (spansLength(readSpansFromDOM(ed)) === 0) {
            blockEl.remove();
            blockMap.delete(id);
            queueOp({ op: 'delete', block_id: id });
            stepAdjacentBlock(prev, -1);
          }
        }
      }
    }

    if (e.key === 'Delete') {
      const { anchor, collapsed } = getCaretOffset(ed);
      const curSpans = readSpansFromDOM(ed);
      if (collapsed && anchor >= spansLength(curSpans)) {
        const next = blockEl.nextElementSibling;
        const nextEd = next?.dataset?.blockId ? editableEl(next) : null;
        if (next && nextEd) {
          e.preventDefault();
          const nextSpans = readSpansFromDOM(nextEd);
          const combined = [...curSpans, ...nextSpans];
          renderSpansToElement(ed, combined);
          const curMod = blockMap.get(id);
          if (curMod) curMod.props = { ...curMod.props, text: combined };
          next.remove();
          blockMap.delete(next.dataset.blockId);
          queueOp({ op: 'merge', block_id: next.dataset.blockId, into_id: id });
          setCaretOffset(ed, anchor);
        }
      }
    }
  });

  root.addEventListener('change', async (e) => {
    const fileInp = e.target.closest?.('#editor-image-input, #editor-file-input');
    if (fileInp && fileInp.files?.length && pendingMedia) {
      const ctx = pendingMedia;
      pendingMedia = null;
      try {
        const res = await uploadEditorFile(fileInp.files[0], pageId);
        const f = res?.file;
        if (!f) throw new Error('missing file metadata');
        const props = ctx.type === 'image'
          ? { file_id: f.id, alt: '', caption: '', width: f.width || 0, height: f.height || 0 }
          : { file_id: f.id, name: f.name || fileInp.files[0].name, mime: f.mime || 'application/octet-stream', size_bytes: f.size_bytes || fileInp.files[0].size };
        let insertAt = ctx.afterId;
        const replEl = ctx.replaceId ? blockElById(ctx.replaceId) : null;
        if (replEl && spansLength(readSpansFromDOM(editableEl(replEl) || replEl)) === 0) {
          insertAt = removeEmptyTriggerBlock(replEl);
        }
        insertNewBlock(ctx.type, insertAt, props);
      } catch (err) {
        showToast(err.message || 'Upload failed');
      }
      return;
    }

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
    const tableBtn = e.target.closest?.('[data-table-add-row], [data-table-add-col], [data-table-del-row]');
    if (tableBtn && canEdit) {
      const blockEl = tableBtn.closest('[data-block-id]');
      const mod = blockEl ? blockMap.get(blockEl.dataset.blockId) : null;
      if (blockEl && mod) {
        const kind = tableBtn.hasAttribute('data-table-add-row')
          ? 'row'
          : (tableBtn.hasAttribute('data-table-add-col') ? 'col' : 'del-row');
        mod.props = mutateTableStructure(blockEl, mod, kind, canEdit);
        queueOp({ op: 'update_props', block_id: blockEl.dataset.blockId, patch: mod.props });
      }
      return;
    }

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
      selectSlashOption(slashOpt.dataset.insert);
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
    } else if (item.kind === 'insert') {
      if (!isRedo) {
        const bEl = blockElById(item.blockId);
        if (bEl) bEl.remove();
        blockMap.delete(item.blockId);
        queueOp({ op: 'delete', block_id: item.blockId });
      } else {
        insertNewBlock(item.type || 'paragraph', item.afterId, item.props || { text: [] });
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

  document.addEventListener('metis:focus-first-block', () => {
    const first = allBlocksInOrder()[0];
    if (!first) {
      insertNewBlock('paragraph', false);
      return;
    }
    const ed = editableEl(first) || $('.table-cell-editable', first);
    if (ed) {
      focusElement(ed);
      if (ed.classList.contains('block-editable')) setCaretOffset(ed, 0);
    }
  });

  document.addEventListener('metis:title-saving', (e) => {
    if (e.detail?.pageId === pageId && e.detail?.promise) {
      titleSavePromise = e.detail.promise.finally(() => {
        if (titleSavePromise === e.detail.promise) titleSavePromise = null;
      });
    }
  });

  document.addEventListener('metis:page-version', (e) => {
    if (e.detail?.pageId === pageId && typeof e.detail?.version === 'number') {
      pageVersion = Math.max(pageVersion, e.detail.version);
    }
  });

  document.addEventListener('metis:db-view-change', (e) => {
    const { blockId, viewId } = e.detail || {};
    if (!blockId || !viewId) return;
    const mod = blockMap.get(blockId);
    if (mod) mod.props = { ...mod.props, view_id: viewId };
    queueOp({ op: 'update_props', block_id: blockId, patch: { view_id: viewId } });
  });

  window.addEventListener('pagehide', () => {
    const csrf = getCSRFToken();
    const hdr = csrf ? { 'X-CSRF-Token': csrf } : {};
    if (pendingOps.length > 0 && navigator.onLine) {
      const batch = pendingOps.splice(0, MAX_OPS_PER_BATCH);
      fetch(`/api/v1/pages/${encodeURIComponent(pageId)}/ops`, {
        method: 'POST',
        headers: { ...hdr, 'Content-Type': 'application/json', 'Idempotency-Key': uuidv7() },
        body: JSON.stringify({ base_version: pageVersion, atomic: true, client_id: connId, ops: batch }),
        credentials: 'same-origin',
        keepalive: true,
      }).catch(() => {});
    }
    if (!leasedBlockId) return;
    fetch(`/api/v1/pages/${encodeURIComponent(pageId)}/leases/${encodeURIComponent(leasedBlockId)}?field=text&conn_id=${encodeURIComponent(connId)}`, {
      method: 'DELETE',
      headers: hdr,
      credentials: 'same-origin',
      keepalive: true,
    }).catch(() => {});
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
