// Metis D2 Block Editor Island
// Single delegated event surface on [data-island="editor"], zero innerHTML for user content.

import { ApiError, del, errMsg, get, getCSRFToken, post, uuidv7 } from '../js/api.js';
import { $, $$, clearChildren, copyText, el, emit, enc, focusElement, hit, readBootstrap, setCE } from '../js/dom.js';
import { bindLinkPageSearch, CALLOUT_ICONS, calloutIconSvg, createBlockDOM, DEFAULT_BLOCK_PROPS, filterMentionPopover, filterSlashItems, handleBlockMenuKeydown, handleCodeTab, handleTableCellKeydown, highlightCodeEl, loadMorePageBlocks, matchMarkdownPrefix, mountInlineDatabase, mutateTableStructure, openBlockMenu, openLinkPopover, positionPopover, readTablePropsFromDOM, reconcileSnapshotBlocks, renderRemoteLeaseDOM, showDraftBanner, stepBlockFocus, stepPopoverKeydown, updateFloatingToolbar, uploadEditorFile } from '../js/editor-blocks.js';
import { loadRetryOps, onRealtimeStatus, renderConflictCard, savePageDraft, saveRetryOps, subscribeRealtime } from '../js/realtime.js';
import { applyFormatToCurrentSelection, applyLinkToRange, applyPasteToEditable, getCaretOffset, isCaretAtEdge, parseMarkdownBlocks, readSpansFromDOM, renderSpansToElement, setCaretOffset, snapGraphemeOffset, spansLength, splitSpansAt } from '../js/spans.js';
import { showToast } from '../js/toast.js';

// Limits: undo=200, depth=4, idle=800ms, ceiling=2500ms, batch=100, hb=5000ms, leaseIdle=10000ms, toolbar=200ms, retryTTL=300000ms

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
  const blocksContainer = $('#page-blocks', root), versionPill = $('#page-version-pill'), statusBanner = $('#editor-status-banner', root);
  const conflictCard = $('#editor-conflict-card', root), liveRegion = $('#editor-live', root), slashTrigger = $('#slash-trigger', root);
  const slashPopover = $('#slash-popover', root), toolbar = $('#format-toolbar', root), linkPopover = $('#link-popover', root);
  const mentionPopover = $('#mention-popover', root), blockMenu = $('#block-menu', root);

  const pendingOps = [], undoStack = [], redoStack = [];
  let conflictBatch = [], revokedReadOnly = false, lastUndoTs = 0, lastUndoBlockId = null, offlineSince = 0;
  let flushTimer = null, ceilingTimer = null, flushing = false, flushPromise = null, toolbarTimer = null;
  let slashTargetBlockId = null, slashStartOffset = 0, slashActiveIdx = 0;
  let pendingMedia = null, pendingLink = null, mentionTargetBlockId = null, mentionStartOffset = 0, mentionActiveIdx = 0, menuTargetBlockId = null;
  let leasedBlockId = null, leasedLeaseId = '', acquiringBlockId = null, acquirePromise = null, leaseHeartbeat = null, leaseIdleTimer = null, dragBlockId = null, titleSavePromise = null;
  const selectedBlocks = new Set();
  let selectAnchorId = '', selectFocusId = '';

  const clearSel = () => {
    if (!selectedBlocks.size) return;
    for (const id of selectedBlocks) blockElById(id)?.classList.remove('is-selected');
    selectedBlocks.clear();
    selectAnchorId = selectFocusId = '';
  };
  const applySelSet = (ids) => {
    for (const id of selectedBlocks) if (!ids.has(id)) blockElById(id)?.classList.remove('is-selected');
    selectedBlocks.clear();
    for (const id of ids) { selectedBlocks.add(id); blockElById(id)?.classList.add('is-selected'); }
  };
  const selectRange = (aId, bId) => {
    const all = allBlocksInOrder().map((n) => n.dataset.blockId);
    const i1 = all.indexOf(aId), i2 = all.indexOf(bId);
    if (i1 < 0 || i2 < 0) return;
    applySelSet(new Set(all.slice(Math.min(i1, i2), Math.max(i1, i2) + 1)));
    selectFocusId = bId;
    window.getSelection()?.removeAllRanges();
  };
  const copySelectedBlocks = async () => {
    const txt = allBlocksInOrder().filter((n) => selectedBlocks.has(n.dataset.blockId)).map((n) => {
      const m = blockMap.get(n.dataset.blockId);
      return m?.type === 'code' ? (m.props?.code || '') : spansPlainText(m?.props?.text) || (n.textContent || '').trim();
    }).filter(Boolean).join('\n\n');
    if (await copyText(txt)) showToast(`Copied ${selectedBlocks.size} blocks`);
  };
  const deleteSelectedBlocks = () => {
    const ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(n.dataset.blockId));
    if (!ordered.length) return;
    const prevEl = ordered[0].previousElementSibling, nextEl = ordered[ordered.length - 1].nextElementSibling;
    const items = ordered.map((bEl) => {
      const id = bEl.dataset.blockId, mod = blockMap.get(id);
      return { blockId: id, afterId: bEl.previousElementSibling?.dataset?.blockId || null, type: mod?.type || 'paragraph', depth: mod?.depth || 0, props: cloneProps(mod?.props) };
    });
    pushUndo({ kind: 'batch-delete', items });
    for (const bEl of [...ordered].reverse()) {
      const id = bEl.dataset.blockId;
      bEl.remove(); blockMap.delete(id);
      queueOp({ op: 'delete', block_id: id });
    }
    clearSel();
    announce(`Deleted ${items.length} blocks`);
    const target = prevEl || nextEl;
    if (target) focusElement(editableEl(target) || target);
  };
  const cycleCalloutIcon = (bEl) => {
    const id = bEl?.dataset?.blockId, mod = id && blockMap.get(id), aside = bEl && $('.doc-callout', bEl), iconWrap = aside && $('.callout-icon', aside);
    if (!id || !mod || !aside || !iconWrap) return;
    const next = CALLOUT_ICONS[(CALLOUT_ICONS.indexOf(mod.props?.icon || 'info') + 1) % CALLOUT_ICONS.length];
    mod.props = { ...mod.props, icon: next };
    aside.dataset.calloutIcon = next;
    clearChildren(iconWrap);
    iconWrap.appendChild(calloutIconSvg(next));
    queueOp({ op: 'update_props', block_id: id, patch: { icon: next } });
  };
  const syncCodeCaption = (bEl) => {
    const id = bEl?.dataset?.blockId, mod = id && blockMap.get(id), inp = bEl && $('[data-code-caption]', bEl);
    if (!id || !mod || !inp) return;
    const caption = inp.value || '';
    if ((mod.props?.caption || '') === caption) return;
    mod.props = { ...mod.props, caption };
    queueOp({ op: 'update_props', block_id: id, patch: { caption } });
  };

  const announce = (msg) => { if (liveRegion) liveRegion.textContent = msg; };
  const fail = (err, msg = 'Request failed') => showToast(errMsg(err, msg));
  const isEditableNow = () => canEdit && navigator.onLine && !revokedReadOnly;
  const blockElById = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  const editableEl = (blockEl) => $('.block-editable', blockEl);
  const allBlocksInOrder = () => $$('.block[data-block-id]', blocksContainer);
  const saveTransientRetry = () => saveRetryOps(pageId, pendingOps, 300000);
  const spansPlainText = (spans) => (spans || []).map((s) => s?.v || '').join('');
  const pageUrl = `/api/v1/pages/${enc(pageId)}`;
  const snapUrl = (since = 0) => `${pageUrl}/snapshot?since=${since}`;
  const showReloadBanner = (msg = 'Updated elsewhere') => showStatusBanner(msg, 'Reload', () => location.reload());
  const cloneProps = (p) => JSON.parse(JSON.stringify(p || {}));

  const SYNC_LABELS = { synced: 'Saved', saving: 'Saving…', offline: 'Offline', conflict: 'Conflict', error: 'Not saved' };
  function setVersionPill(state) {
    if (!versionPill) return;
    versionPill.textContent = SYNC_LABELS[state] || state;
    versionPill.className = `meta-pill sync-${state}`;
    versionPill.dataset.pageVersion = String(pageVersion);
    versionPill.dataset.syncState = state;
    if (blocksContainer) blocksContainer.dataset.pageVersion = String(pageVersion);
  }

  function applyEditableControls(editable) {
    if (canEdit) setCE($('#page-title-h1'), editable);
    for (const bEl of allBlocksInOrder()) setCE(editableEl(bEl), editable && !bEl.classList.contains('is-leased'));
    for (const n of $$('.table-cell-editable, .doc-figcaption-edit', blocksContainer)) setCE(n, editable);
    for (const cb of $$('.todo-checkbox', blocksContainer)) cb.disabled = !editable;
    if (slashTrigger) slashTrigger.disabled = !editable;
  }

  const renderRemoteLease = (blockId, holder, leased) => renderRemoteLeaseDOM(blockElById(blockId), holder, leased, isEditableNow());

  function setOfflineReadOnly() {
    if (!offlineSince) offlineSince = Date.now();
    applyEditableControls(false);
    setVersionPill('offline');
    saveTransientRetry();
    savePageDraft(pageId, pendingOps);
    showDraftBanner(statusBanner, 'Offline. Read-only until the connection returns.', pendingOps);
  }

  function showStatusBanner(msg, actionLabel, onAction) {
    if (!statusBanner) return;
    clearChildren(statusBanner);
    statusBanner.appendChild(el('span', null, msg));
    if (actionLabel && onAction) statusBanner.appendChild(el('button', { className: 'btn btn-xs', type: 'button', textContent: actionLabel, onClick: onAction }));
    statusBanner.classList.remove('hidden');
  }

  const hideStatusBanner = () => statusBanner?.classList.add('hidden');
  const hideConflictCard = () => { conflictBatch = []; if (conflictCard) { clearChildren(conflictCard); conflictCard.classList.add('hidden'); } };

  function pushUndo(entry) {
    const now = Date.now();
    if (entry.coalesce && lastUndoBlockId === entry.blockId && now - lastUndoTs < 750 && undoStack.length > 0) {
      undoStack[undoStack.length - 1].after = entry.after;
      lastUndoTs = now;
      return;
    }
    undoStack.push(entry);
    if (undoStack.length > 200) undoStack.shift();
    redoStack.length = 0;
    lastUndoTs = now;
    lastUndoBlockId = entry.blockId || null;
  }

  async function applySnapshot(snap, preserveCaret = true) {
    if (!snap) return;
    const act = preserveCaret ? document.activeElement?.closest?.('.block-editable') : null;
    const savedId = act && blocksContainer.contains(act) ? (act.closest('[data-block-id]')?.dataset.blockId || '') : '';
    const savedCaret = savedId ? getCaretOffset(act) : null;
    if (typeof snap.page_version === 'number') pageVersion = snap.page_version;
    const h1 = snap.page?.title ? $('#page-title-h1') : null;
    if (h1 && document.activeElement !== h1) h1.textContent = snap.page.title;
    reconcileSnapshotBlocks(blocksContainer, blockMap, snap, canEdit, bootstrap.user_id, renderRemoteLease);
    applyEditableControls(isEditableNow());
    setVersionPill(pendingOps.length > 0 ? 'saving' : (navigator.onLine ? 'synced' : 'offline'));
    if (savedId && savedCaret) {
      const ed = editableEl(blockElById(savedId));
      if (ed && ed.getAttribute('contenteditable') !== 'false') { focusElement(ed); setCaretOffset(ed, savedCaret.anchor, savedCaret.focus); }
    }
  }

  function showConflictCard(batch) {
    conflictBatch = batch;
    if (!conflictCard) { showReloadBanner('Page changed elsewhere.'); return; }
    renderConflictCard(conflictCard,
      async () => {
        try {
          const snap = await get(snapUrl(0)), ver = new Map((snap?.blocks || []).map((b) => [b.id, b.version || 1]));
          if (typeof snap?.page_version === 'number') pageVersion = snap.page_version;
          const retry = conflictBatch.map((o) => ({ ...o, op_id: uuidv7(), ...(o.block_id && ver.has(o.block_id) ? { block_version: ver.get(o.block_id) } : {}) }));
          hideConflictCard();
          pendingOps.unshift(...retry);
          flushOps();
        } catch { showToast('Unable to retry edit'); }
      },
      async () => {
        hideConflictCard(); pendingOps.length = 0; saveTransientRetry();
        try { await applySnapshot(await get(snapUrl(0)), false); hideStatusBanner(); } catch { location.reload(); }
      },
      async () => {
        try {
          const snap = await get(snapUrl(0)), ids = new Set(conflictBatch.map((o) => o.block_id).filter(Boolean));
          return {
            mine: conflictBatch.map((o) => spansPlainText(o.text) || o.patch?.code || o.op).join('\n'),
            theirs: (snap?.blocks || []).filter((b) => !ids.size || ids.has(b.id)).map((b) => spansPlainText(b.props?.text) || b.props?.code || '').join('\n'),
          };
        } catch { showToast('Unable to load comparison'); return null; }
      }
    );
  }

  const opNeedsLease = (o) => o.op === 'update_text' || o.op === 'split' || o.op === 'merge'
    || (o.op === 'update_props' && o.patch && ('text' in o.patch || 'code' in o.patch))
    || (o.op === 'convert' && o.props && ('text' in o.props || 'code' in o.props));

  function queueOp(op) {
    if (!isEditableNow()) { if (!navigator.onLine) setOfflineReadOnly(); return; }
    const nextOp = { op_id: uuidv7(), ...op }, id = nextOp.block_id;
    const isCodePatch = (o) => o.op === 'update_props' && o.patch && 'code' in o.patch && Object.keys(o.patch).length === 1;
    let coalesced = false;
    if (id && (nextOp.op === 'update_text' || isCodePatch(nextOp))) {
      for (let i = pendingOps.length - 1; i >= 0; i--) {
        const o = pendingOps[i];
        if (o.block_id !== id && o.client_block_id !== id && o.into_id !== id) continue;
        if (o.op === 'insert' && o.client_block_id === id) {
          o.props = nextOp.op === 'update_text' ? { ...(o.props || {}), text: nextOp.text } : { ...(o.props || {}), ...nextOp.patch };
          coalesced = true;
        } else if (nextOp.op === 'update_text' && o.op === 'update_text' && o.block_id === id) {
          o.text = nextOp.text;
          coalesced = true;
        } else if (isCodePatch(nextOp) && isCodePatch(o) && o.block_id === id) {
          o.patch = { ...o.patch, ...nextOp.patch };
          coalesced = true;
        }
        break;
      }
    }
    if (!coalesced) {
      if (id && nextOp.op !== 'insert' && nextOp.op !== 'delete') {
        const mod = blockMap.get(id);
        if (mod) { nextOp.block_version = mod.version || 1; mod.version = nextOp.block_version + 1; }
        if (opNeedsLease(nextOp) && (leasedBlockId === id || leasedBlockId === nextOp.into_id) && leasedLeaseId) nextOp.lease_id = leasedLeaseId;
      }
      if (nextOp.op === 'merge' && nextOp.into_id) {
        const intoMod = blockMap.get(nextOp.into_id);
        if (intoMod) intoMod.version = (intoMod.version || 1) + 1;
      }
      pendingOps.push(nextOp);
    }
    saveTransientRetry();
    setVersionPill('saving');
    if (pendingOps.length >= 100) { flushOps(); return; }
    clearTimeout(flushTimer);
    flushTimer = setTimeout(flushOps, 1500);
    if (!ceilingTimer) ceilingTimer = setTimeout(flushOps, 10000);
  }

  async function flushOps(skipBlockId = null) {
    clearTimeout(flushTimer);
    clearTimeout(ceilingTimer);
    flushTimer = ceilingTimer = null;
    if (titleSavePromise) { try { await titleSavePromise; } catch {} }
    if (flushing && flushPromise) {
      await flushPromise;
      if (pendingOps.length > 0 && !skipBlockId) return flushOps();
      return;
    }
    if (!pendingOps.length) return;
    if (!navigator.onLine) { setOfflineReadOnly(); return; }

    const needLease = () => {
      const created = new Set();
      for (let i = 0; i < pendingOps.length; i++) {
        const o = pendingOps[i];
        if (o.op === 'insert' && o.client_block_id) created.add(o.client_block_id);
        if (o.op === 'split' && o.into_id) created.add(o.into_id);
        if (opNeedsLease(o) && !o.lease_id && o.block_id && !created.has(o.block_id) && !created.has(o.into_id)) return i;
      }
      return -1;
    };
    if (needLease() === 0) {
      const tid = pendingOps[0].block_id;
      if (skipBlockId === tid) return;
      if (leasedBlockId !== tid || !leasedLeaseId) {
        const ok = await (acquiringBlockId === tid && acquirePromise ? acquirePromise : acquireLease(tid));
        if (!ok && leasedBlockId !== tid) return;
      }
      for (const o of pendingOps) {
        if (opNeedsLease(o) && (o.block_id === tid || o.into_id === tid) && !o.lease_id && leasedLeaseId) o.lease_id = leasedLeaseId;
      }
    }
    if (!pendingOps.length) return;
    const nextNeed = needLease();
    if (nextNeed === 0) return;
    flushing = true;
    const run = (async () => {
      const batch = pendingOps.splice(0, nextNeed > 0 ? Math.min(nextNeed, 100) : 100);
      try {
        const res = await post(`${pageUrl}/ops`, { base_version: pageVersion, atomic: true, client_id: connId, ops: batch }, { headers: { 'Idempotency-Key': uuidv7() } });
        if (typeof res?.page_version === 'number') pageVersion = res.page_version;
        for (const ap of res?.applied || []) {
          const mod = blockMap.get(ap.block_id);
          if (mod && typeof ap.block_version === 'number') {
            mod.version = pendingOps.some((o) => o.block_id === ap.block_id || o.into_id === ap.block_id) ? Math.max(mod.version || 1, ap.block_version) : ap.block_version;
          }
          const bEl = blockElById(ap.block_id);
          if (bEl && typeof ap.block_version === 'number') bEl.dataset.blockVersion = String(ap.block_version);
        }
        offlineSince = 0;
        hideStatusBanner();
        hideConflictCard();
        setVersionPill(pendingOps.length ? 'saving' : 'synced');
        saveTransientRetry();
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          const code = err.body?.type || '';
          if (code.includes('lease')) {
            savePageDraft(pageId, batch);
            showDraftBanner(statusBanner, 'Block locked by another editor — draft saved.', batch, 'Reload', () => location.reload());
            applySnapshot(await get(snapUrl(0)).catch(() => null), true);
          } else { setVersionPill('conflict'); showConflictCard(batch); }
        } else if (err instanceof ApiError && (err.status === 401 || err.status === 403)) {
          revokedReadOnly = true; applyEditableControls(false); savePageDraft(pageId, batch);
          showDraftBanner(statusBanner, 'Session or permissions changed — draft saved.', batch, 'Reload', () => location.reload());
        } else if (err instanceof ApiError && err.status === 422) {
          savePageDraft(pageId, batch); setVersionPill('error');
          const msg = err.message || 'Invalid edit rejected';
          showDraftBanner(statusBanner, `${msg} — reverted to saved version.`, batch, 'Reload', () => location.reload());
          announce(msg);
          applySnapshot(await get(snapUrl(0)).catch(() => null), false);
        } else {
          if (!offlineSince) offlineSince = Date.now();
          pendingOps.unshift(...batch.slice(0, 100 - pendingOps.length)); saveTransientRetry(); savePageDraft(pageId, pendingOps);
          setVersionPill('offline');
          if (Date.now() - offlineSince >= 300000) showDraftBanner(statusBanner, 'Offline > 5 min — draft saved locally.', pendingOps, 'Retry', () => { offlineSince = 0; flushOps(); });
          else showStatusBanner('Reconnecting…');
        }
      } finally {
        flushing = false;
        flushPromise = null;
        if (pendingOps.length && navigator.onLine && !conflictBatch.length && !skipBlockId && (!offlineSince || Date.now() - offlineSince < 300000)) flushTimer = setTimeout(flushOps, 1500);
        else if (!pendingOps.length && !skipBlockId) {
          const bid = document.activeElement?.closest?.('.block-editable')?.closest?.('[data-block-id]')?.dataset?.blockId;
          if (bid && bid !== leasedBlockId && blockMap.has(bid)) acquireLease(bid);
          else if (!bid && leasedBlockId) releaseLease();
        }
      }
    })();
    return (flushPromise = run);
  }

  const dropLease = (id) => del(`${pageUrl}/leases/${enc(id)}?field=text&conn_id=${enc(connId)}`).catch(() => {});

  async function acquireLease(blockId) {
    if (!canEdit || !blockId || leasedBlockId === blockId) return true;
    if (acquiringBlockId === blockId && acquirePromise) return acquirePromise;
    acquiringBlockId = blockId;
    const p = (async () => {
      await releaseLease();
      if (flushing || pendingOps.length) await flushOps(blockId);
      if (acquiringBlockId !== blockId || pendingOps.some((o) => o.client_block_id === blockId || o.into_id === blockId)) return false;
      try {
        const res = await post(`${pageUrl}/leases`, { block_id: blockId, field: 'text', conn_id: connId });
        if (acquiringBlockId !== blockId) { dropLease(blockId); return false; }
        if (leasedBlockId && leasedBlockId !== blockId) dropLease(leasedBlockId);
        leasedBlockId = blockId;
        leasedLeaseId = res?.lease?.id || res?.id || '';
        for (const o of pendingOps) {
          if (opNeedsLease(o) && o.block_id === blockId && !o.lease_id && leasedLeaseId) o.lease_id = leasedLeaseId;
        }
        const bEl = blockElById(blockId);
        if (bEl) bEl.dataset.editorState = 'leased';
        clearInterval(leaseHeartbeat);
        leaseHeartbeat = setInterval(() => { if (leasedBlockId) post(`${pageUrl}/leases`, { block_id: leasedBlockId, field: 'text', conn_id: connId }).catch(() => {}); }, 5000);
        resetLeaseIdle();
        if (pendingOps.length && !flushing && !flushTimer) flushTimer = setTimeout(flushOps, 1500);
        return Boolean(res);
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) {
          setCE(editableEl(blockElById(blockId)), false);
          showToast(err.detail || 'Editing in another tab or by another user');
        }
        return false;
      } finally {
        if (acquirePromise === p) acquiringBlockId = acquirePromise = null;
      }
    })();
    return (acquirePromise = p);
  }

  async function releaseLease() {
    clearInterval(leaseHeartbeat);
    clearTimeout(leaseIdleTimer);
    leaseHeartbeat = leaseIdleTimer = null;
    if (!leasedBlockId) return;
    const prev = leasedBlockId;
    if (flushing || pendingOps.some((o) => o.block_id === prev || o.into_id === prev)) await flushOps();
    if (leasedBlockId !== prev) return;
    leasedBlockId = null;
    leasedLeaseId = '';
    const bEl = blockElById(prev);
    if (bEl) bEl.dataset.editorState = 'warm';
    await dropLease(prev);
  }

  const resetLeaseIdle = () => { clearTimeout(leaseIdleTimer); if (leasedBlockId) leaseIdleTimer = setTimeout(releaseLease, 10000); };

  function syncBlockTextModel(blockEl, recordUndo = true) {
    const id = blockEl.dataset.blockId, ed = editableEl(blockEl), mod = blockMap.get(id);
    if (!id || !ed || !mod) return;
    if (mod.type === 'code') {
      const prev = mod.props?.code || '', next = ed.textContent || '';
      if (prev === next) return;
      mod.props = { ...mod.props, code: next };
      if (recordUndo) pushUndo({ kind: 'props', blockId: id, before: { code: prev }, after: { code: next }, coalesce: true });
      queueOp({ op: 'update_props', block_id: id, patch: { code: next } });
      return;
    }
    const prevSpans = mod.props?.text || [], nextSpans = readSpansFromDOM(ed);
    if (JSON.stringify(prevSpans) === JSON.stringify(nextSpans)) return;
    if (recordUndo) pushUndo({ kind: 'text', blockId: id, before: prevSpans, after: nextSpans, coalesce: true });
    mod.props = { ...mod.props, text: nextSpans };
    queueOp({ op: 'update_text', block_id: id, text: nextSpans });
  }

  const createLocalBlockDOM = (id, type, props, depth = 0) => createBlockDOM(id, type, props, depth, canEdit);
  const resolveAfterId = (id) => id ? (blockElById(id)?.closest?.('[data-depth="0"]')?.dataset?.blockId || id) : (blocksContainer.lastElementChild?.dataset?.blockId || null);

  function ensureEditableBelow(blockEl, shouldFocus = true, fresh = true) {
    if (!blockEl || !canEdit) return null;
    const next = blockEl.nextElementSibling, nextEd = next?.dataset?.blockId && editableEl(next);
    const canReuse = nextEd && (!fresh || (next.dataset.blockType === 'paragraph' && spansLength(readSpansFromDOM(nextEd)) === 0));
    if (canReuse) { if (shouldFocus) { focusElement(nextEd); setCaretOffset(nextEd, 0); } return next; }
    return insertNewBlock('paragraph', blockEl.dataset.blockId, null, { silent: true, focus: shouldFocus });
  }

  function insertNewBlock(kind, afterId = null, customProps = null, opts = {}) {
    if (!canEdit) return null;
    const def = !customProps && DEFAULT_BLOCK_PROPS[kind];
    const type = def ? def[0] : kind;
    const props = customProps || (def ? def[1]() : { text: [] });
    const isPrepend = afterId === '__start__';
    const exactAfterId = isPrepend || afterId === false ? null : resolveAfterId(afterId);
    const newId = uuidv7();
    $('#page-empty-hint', blocksContainer)?.remove();

    const dom = createLocalBlockDOM(newId, type, props, 0);
    const afterEl = exactAfterId ? blockElById(exactAfterId) : null;
    if (isPrepend && blocksContainer.firstElementChild) blocksContainer.insertBefore(dom, blocksContainer.firstElementChild);
    else if (afterEl?.parentElement) afterEl.parentElement.insertBefore(dom, afterEl.nextSibling);
    else blocksContainer.appendChild(dom);
    blockMap.set(newId, { id: newId, type: type, depth: 0, version: 1, props: props });
    pushUndo({ kind: 'insert', blockId: newId, afterId: exactAfterId, type: type, props: props });
    queueOp({ op: 'insert', client_block_id: newId, after_id: exactAfterId, type: type, props: props, ...(exactAfterId ? {} : { prepend: isPrepend }) });

    const shouldFocus = opts.focus !== false;
    const ed = editableEl(dom) || $('.table-cell-editable', dom);
    if (ed && shouldFocus) { focusElement(ed); if (ed.classList.contains('block-editable')) setCaretOffset(ed, 0); }
    else if (type === 'image' || type === 'file' || type === 'divider') ensureEditableBelow(dom, shouldFocus);
    else if (type === 'database') ensureEditableBelow(dom, false);
    if (!opts.silent) showToast(`Inserted ${type} block`);
    return dom;
  }

  function convertBlock(blockEl, targetType, extraProps = {}, recordUndo = true) {
    const id = blockEl.dataset.blockId, mod = blockMap.get(id);
    if (!id || !mod) return;
    const prevType = mod.type, prevProps = cloneProps(mod.props);
    const spans = mod.props?.text || readSpansFromDOM(editableEl(blockEl) || blockEl);
    const nextProps = targetType === 'code' ? { language: 'text', code: spansPlainText(spans) } : { text: spans, ...extraProps };
    const nextDom = createLocalBlockDOM(id, targetType, nextProps, mod.depth || 0);
    blockEl.replaceWith(nextDom);
    Object.assign(mod, { type: targetType, props: nextProps });
    if (recordUndo) pushUndo({ kind: 'convert', blockId: id, before: { type: prevType, props: prevProps }, after: { type: targetType, props: nextProps } });
    queueOp({ op: 'convert', block_id: id, type: targetType, props: nextProps });
    const ed = editableEl(nextDom);
    if (ed) { focusElement(ed); setCaretOffset(ed, spansLength(spans)); }
  }

  function tryMarkdownRule(blockEl) {
    const ed = blockEl.dataset.blockType === 'paragraph' && editableEl(blockEl);
    const hit = ed && matchMarkdownPrefix(ed.textContent || '');
    if (!hit) return false;
    if (hit.target === 'divider') { insertNewBlock('divider', removeEmptyTriggerBlock(blockEl)); return true; }
    const mod = blockMap.get(blockEl.dataset.blockId);
    if (mod) mod.props = { text: hit.rest ? [{ t: 'text', v: hit.rest }] : [] };
    ed.textContent = hit.rest;
    convertBlock(blockEl, hit.target, hit.extra);
    return true;
  }

  const filterSlashMenu = (q) => { slashActiveIdx = filterSlashItems(slashPopover, q, slashTargetBlockId ? blockElById(slashTargetBlockId) : null); };

  function openSlashMenu(blockId = null, startOffset = 0) {
    if (!slashPopover) return;
    slashTargetBlockId = blockId;
    slashStartOffset = startOffset;
    slashPopover.hidden = false;
    slashTrigger?.setAttribute('aria-expanded', 'true');
    filterSlashMenu('');
    positionPopover(slashPopover, blockId ? blockElById(blockId) : slashTrigger, !blockId);
  }

  function closeSlashMenu() {
    if (!slashPopover || slashPopover.hidden) return;
    slashPopover.hidden = true;
    slashTrigger?.setAttribute('aria-expanded', 'false');
    if (slashTargetBlockId) editableEl(blockElById(slashTargetBlockId))?.removeAttribute('aria-activedescendant');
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
    const afterId = resolveAfterId(targetId || null);
    const canReplace = wasEmpty && tEl?.dataset.blockType === 'paragraph' && Number(tEl.dataset.depth || 0) === 0;

    if (isMedia) {
      pendingMedia = { type: kind, afterId: afterId, replaceId: canReplace ? targetId : null };
      const inp = $(kind === 'image' ? '#editor-image-input' : '#editor-file-input', root);
      if (inp) { inp.value = ''; inp.click(); }
      return;
    }
    if (kind === 'subpage') {
      if (canReplace && tEl) removeEmptyTriggerBlock(tEl);
      else if (tEl) queueOp({ op: 'update_text', block_id: tEl.dataset.blockId, text: blockMap.get(tEl.dataset.blockId)?.props?.text || [] });
      try {
        const [res] = await Promise.all([post('/api/v1/pages', { workspace_id: bootstrap.workspace_id, parent_page_id: pageId, title: 'Untitled' }), flushOps().then(() => releaseLease())]);
        const nid = res?.page?.id || res?.id;
        if (nid && bootstrap.workspace_slug) location.assign(`/w/${enc(bootstrap.workspace_slug)}/p/${enc(nid)}`);
      } catch (err) { fail(err); }
      return;
    }
    if (kind === 'embed-db') {
      try {
        const list = (await get(`/api/v1/collections?workspace_id=${enc(bootstrap.workspace_id || '')}`))?.collections || [];
        if (!list.length) { showToast('No existing databases to embed'); return; }
        if (mentionPopover) {
          clearChildren(mentionPopover);
          for (const c of list) {
            const b = el('button', { className: 'slash-item', role: 'option', type: 'button', textContent: c.name || 'Database' });
            b.addEventListener('click', async () => {
              mentionPopover.hidden = true;
              const dom = insertNewBlock('database', canReplace ? removeEmptyTriggerBlock(tEl) : afterId, { collection_id: c.id, view_id: c.default_view_id || '' });
              if (dom) await mountInlineDatabase($('.block-content', dom), c.id, c.default_view_id || '', pageId);
            });
            mentionPopover.appendChild(b);
          }
          mentionPopover.hidden = false;
          positionPopover(mentionPopover, tEl || slashTrigger, !tEl);
        }
      } catch (err) { fail(err); }
      return;
    }
    if (kind === 'database') {
      try {
        const res = await post('/api/v1/pages', { workspace_id: bootstrap.workspace_id, title: 'Untitled Database', kind: 'collection', template: 'blank' });
        const collId = res?.collection?.id || res?.collection_id;
        const viewId = res?.collection?.default_view_id || '';
        if (!collId) throw new Error('missing collection');
        const dom = insertNewBlock('database', canReplace ? removeEmptyTriggerBlock(tEl) : afterId, { collection_id: collId, view_id: viewId });
        if (dom) {
          await mountInlineDatabase($('.block-content', dom), collId, viewId, pageId);
          focusElement($('[data-db-add-row], .db-cell-editable', dom));
        }
      } catch (err) { fail(err); }
      return;
    }
    const conv = { paragraph: ['paragraph'], 'heading-1': ['heading', { level: 1 }], 'heading-2': ['heading', { level: 2 }], 'heading-3': ['heading', { level: 3 }], todo: ['todo', { checked: false }], callout: ['callout', { icon: 'info', tone: 'neutral' }], code: ['code'] };
    if (tEl && wasEmpty && tEl.dataset.blockType === 'paragraph' && conv[kind]) convertBlock(tEl, ...conv[kind]);
    else if ((kind === 'table' || kind === 'divider') && canReplace) insertNewBlock(kind, removeEmptyTriggerBlock(tEl));
    else insertNewBlock(kind, afterId);
  }

  const updateToolbar = () => updateFloatingToolbar(toolbar, root, canEdit);

  function closeLinkPopover(restore = false) {
    if (!linkPopover || linkPopover.hidden) return;
    linkPopover.hidden = true;
    const saved = pendingLink;
    pendingLink = null;
    if (restore && saved?.ed) { focusElement(saved.ed); setCaretOffset(saved.ed, saved.start, saved.end); }
  }
  const applyToolbarFormat = (fmt) => applyFormatToCurrentSelection(fmt, (bEl) => syncBlockTextModel(bEl, true), (info) => { pendingLink = info; if (toolbar) toolbar.hidden = true; openLinkPopover(linkPopover, info); });
  const closeMentionMenu = () => { if (mentionPopover && !mentionPopover.hidden) { mentionPopover.hidden = true; mentionTargetBlockId = null; mentionStartOffset = 0; } };
  async function openMentionMenu(blockEl, startOff, query) {
    mentionTargetBlockId = blockEl.dataset.blockId;
    mentionStartOffset = startOff;
    mentionActiveIdx = await filterMentionPopover(mentionPopover, blockEl, bootstrap.workspace_id, query);
  }

  function commitMention(itemBtn) {
    if (!itemBtn || !mentionTargetBlockId) return;
    const bEl = blockElById(mentionTargetBlockId);
    const ed = bEl ? editableEl(bEl) : null;
    const startOff = mentionStartOffset;
    closeMentionMenu();
    if (!bEl || !ed) return;
    const { anchor } = getCaretOffset(ed);
    const spans = readSpansFromDOM(ed);
    const [left] = splitSpansAt(spans, startOff);
    const [, right] = splitSpansAt(spans, Math.max(anchor, startOff));
    const merged = [...left, { t: 'mention', id: itemBtn.dataset.mentionId, v: itemBtn.dataset.mentionName }, { t: 'text', v: ' ' }, ...right];
    renderSpansToElement(ed, merged);
    focusElement(ed);
    setCaretOffset(ed, startOff + 2);
    syncBlockTextModel(bEl, true);
  }

  function stepAdjacentBlock(blockEl, dir) {
    return stepBlockFocus(blocksContainer, blockEl, dir, canEdit && !editableEl(blockEl) ? (lastEl) => ensureEditableBelow(lastEl, true) : null);
  }

  const blockLoc = (bEl) => ({ parentId: bEl.parentElement?.closest?.('[data-block-id]')?.dataset?.blockId || null, afterId: bEl.previousElementSibling?.dataset?.blockId || null });

  function indentBlock(blockEl, ed, recordUndo = true) {
    const depth = Number(blockEl.dataset.depth || 0);
    if (depth >= 4) { showToast('Maximum nesting depth is 5 levels'); return false; }
    const prev = blockEl.previousElementSibling;
    if (!prev?.dataset.blockId) return false;
    let childWrap = $('.block-children', prev);
    if (!childWrap) { childWrap = el('div', 'block-children'); $('.block-body', prev)?.appendChild(childWrap); }
    childWrap.appendChild(blockEl);
    blockEl.dataset.depth = String(depth + 1);
    const id = blockEl.dataset.blockId, mod = blockMap.get(id);
    if (mod) mod.depth = depth + 1;
    if (recordUndo) pushUndo({ kind: 'indent', blockId: id, delta: 1 });
    queueOp({ op: 'indent', block_id: id });
    if (ed) focusElement(ed);
    return true;
  }

  function outdentBlock(blockEl, ed, recordUndo = true) {
    const depth = Number(blockEl.dataset.depth || 0);
    const parentBlock = depth > 0 ? blockEl.parentElement?.closest('[data-block-id]') : null;
    if (!parentBlock?.parentElement) return false;
    parentBlock.parentElement.insertBefore(blockEl, parentBlock.nextSibling);
    blockEl.dataset.depth = String(depth - 1);
    const id = blockEl.dataset.blockId, mod = blockMap.get(id);
    if (mod) mod.depth = depth - 1;
    if (recordUndo) pushUndo({ kind: 'indent', blockId: id, delta: -1 });
    queueOp({ op: 'outdent', block_id: id });
    if (ed) focusElement(ed);
    return true;
  }

  async function uploadAndInsertMedia(file, forcedType, afterId, replaceId = null) {
    try {
      const f = (await uploadEditorFile(file, pageId))?.file;
      if (!f) throw new Error('missing file');
      const kind = forcedType || ((f.mime || file.type || '').startsWith('image/') ? 'image' : 'file');
      const props = kind === 'image' ? { file_id: f.id, alt: '', caption: '', width: f.width || 0, height: f.height || 0 } : { file_id: f.id, name: f.name || file.name, mime: f.mime || 'application/octet-stream', size_bytes: f.size_bytes || file.size };
      const replEl = replaceId && blockElById(replaceId);
      return insertNewBlock(kind, replEl && !spansLength(readSpansFromDOM(editableEl(replEl) || replEl)) ? removeEmptyTriggerBlock(replEl) : afterId, props);
    } catch (err) { showToast(err.message || 'Upload failed'); return null; }
  }

  function mergeBlocks(srcEl, intoEl, focusAt) {
    const intoEd = editableEl(intoEl), srcEd = editableEl(srcEl);
    if (!intoEd || !srcEd) return;
    const intoSpans = readSpansFromDOM(intoEd), combined = [...intoSpans, ...readSpansFromDOM(srcEd)], joinPos = focusAt ?? spansLength(intoSpans);
    const isCode = intoEl.dataset.blockType === 'code', intoId = intoEl.dataset.blockId, srcId = srcEl.dataset.blockId, intoMod = blockMap.get(intoId);
    isCode ? (intoEd.textContent = spansPlainText(combined)) : renderSpansToElement(intoEd, combined);
    if (intoMod) intoMod.props = isCode ? { ...intoMod.props, code: intoEd.textContent } : { ...intoMod.props, text: combined };
    srcEl.remove(); blockMap.delete(srcId);
    queueOp({ op: 'merge', block_id: srcId, into_id: intoId });
    focusElement(intoEd); setCaretOffset(intoEd, joinPos);
  }

  function deleteBlockAndFocus(blockEl) {
    const id = blockEl?.dataset?.blockId, mod = id && blockMap.get(id);
    if (!id) return;
    const prevEl = blockEl.previousElementSibling, nextEl = blockEl.nextElementSibling, target = prevEl || nextEl;
    if (mod) pushUndo({ kind: 'delete', blockId: id, afterId: prevEl?.dataset?.blockId || null, type: mod.type, depth: mod.depth || 0, props: cloneProps(mod.props) });
    blockEl.remove(); blockMap.delete(id);
    queueOp({ op: 'delete', block_id: id });
    if (!target) return;
    const ted = editableEl(target);
    ted ? (focusElement(ted), setCaretOffset(ted, prevEl ? spansLength(readSpansFromDOM(ted)) : 0)) : stepBlockFocus(blocksContainer, target, prevEl ? -1 : 1);
  }

  function syncTableBlock(blockEl, bumpRowIdx = -1) {
    const id = blockEl?.dataset?.blockId;
    const mod = blockMap.get(id);
    if (!id || !mod) return;
    const nextProps = readTablePropsFromDOM(blockEl, mod.props, bumpRowIdx);
    if (JSON.stringify(mod.props?.rows) === JSON.stringify(nextProps.rows)) return;
    mod.props = nextProps;
    queueOp({ op: 'update_props', block_id: id, patch: nextProps });
  }

  function syncImageMeta(blockEl) {
    const id = blockEl?.dataset?.blockId, mod = blockMap.get(id);
    if (!id || !mod) return;
    const caption = $('[data-image-caption]', blockEl)?.textContent || '', alt = $('[data-image-alt]', blockEl)?.value || '';
    $('img.doc-image', blockEl)?.setAttribute('alt', alt);
    if ((mod.props?.caption || '') === caption && (mod.props?.alt || '') === alt) return;
    mod.props = { ...mod.props, caption, alt };
    queueOp({ op: 'update_props', block_id: id, patch: { caption, alt } });
  }

  // --- Single Delegated Listeners on [data-island="editor"] ---

  root.addEventListener('focusin', (e) => {
    const blockEl = hit(e, '[data-block-id]');
    if (!blockEl || !e.target.closest('.block-editable')) return;
    if (blockEl.dataset.blockType === 'code') {
      const ed = editableEl(blockEl);
      if (ed && ed.children.length) ed.textContent = ed.textContent || '';
    }
    blockEl.dataset.editorState = 'warm';
    const bid = blockEl.dataset.blockId;
    if (pendingOps.some((o) => o.client_block_id === bid || o.into_id === bid || o.block_id === leasedBlockId)) return;
    acquireLease(bid);
  });

  root.addEventListener('focusout', (e) => {
    const blockEl = hit(e, '[data-block-id]');
    if (!blockEl || (e.relatedTarget && (blockEl.contains(e.relatedTarget) || slashPopover?.contains(e.relatedTarget)))) return;
    const cell = hit(e, '.table-cell-editable');
    if (cell) syncTableBlock(blockEl, Number(cell.dataset.cellRow ?? -1));
    else if (hit(e, '[data-image-caption], [data-image-alt]')) syncImageMeta(blockEl);
    else if (hit(e, '[data-code-caption]')) syncCodeCaption(blockEl);
    else {
      syncBlockTextModel(blockEl, true);
      if (blockEl.dataset.blockType === 'code') highlightCodeEl(editableEl(blockEl));
      if (leasedBlockId === blockEl.dataset.blockId && !blocksContainer.contains(e.relatedTarget)) {
        setTimeout(() => { if (leasedBlockId === blockEl.dataset.blockId && !blocksContainer.contains(document.activeElement) && !flushing && !pendingOps.length) releaseLease(); }, 150);
      }
    }
  });

  root.addEventListener('compositionstart', (e) => { const ed = hit(e, '.block-editable'); if (ed) ed.dataset.composing = 'true'; });
  root.addEventListener('compositionend', (e) => {
    const ed = hit(e, '.block-editable'), blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl) return;
    delete ed.dataset.composing;
    syncBlockTextModel(blockEl, true);
  });

  root.addEventListener('beforeinput', (e) => {
    if (!canEdit) { e.preventDefault(); return; }
    const ed = hit(e, '.block-editable');
    if (!ed || e.isComposing || ed.dataset.composing === 'true') return;
    const fmts = { formatBold: 'b', formatItalic: 'i', formatUnderline: 'u' };
    if (e.inputType === 'historyUndo' || e.inputType === 'historyRedo') { e.preventDefault(); runUndo(e.inputType === 'historyRedo'); }
    else if (fmts[e.inputType]) { e.preventDefault(); applyToolbarFormat(fmts[e.inputType]); }
  });

  root.addEventListener('input', (e) => {
    const blockEl = hit(e, '[data-block-id]');
    if (!blockEl) return;
    const cell = hit(e, '.table-cell-editable');
    if (cell) { syncTableBlock(blockEl, Number(cell.dataset.cellRow ?? -1)); return; }
    if (hit(e, '[data-image-caption], [data-image-alt]')) { syncImageMeta(blockEl); return; }
    if (hit(e, '[data-code-caption]')) { syncCodeCaption(blockEl); return; }
    const ed = hit(e, '.block-editable');
    if (!ed || ed.dataset.composing === 'true') return;
    resetLeaseIdle();
    const beforeCaret = (ed.textContent || '').slice(0, getCaretOffset(ed).anchor);
    const nonCode = blockEl.dataset.blockType !== 'code';
    const slashMatch = nonCode ? /(?:^|\s)\/([^\s]*)$/.exec(beforeCaret) : null;
    if (slashMatch) {
      closeMentionMenu();
      const startOff = slashMatch.index + (slashMatch[0].startsWith('/') ? 0 : 1);
      if (!slashPopover || slashPopover.hidden || slashTargetBlockId !== blockEl.dataset.blockId) openSlashMenu(blockEl.dataset.blockId, startOff);
      else slashStartOffset = startOff;
      filterSlashMenu(slashMatch[1]);
    } else {
      closeSlashMenu();
      const m = nonCode ? /(?:^|\s)@([^\s@]*)$/.exec(beforeCaret) : null;
      if (m) openMentionMenu(blockEl, m.index + (m[0].startsWith('@') ? 0 : 1), m[1]);
      else closeMentionMenu();
    }
    if (!tryMarkdownRule(blockEl)) syncBlockTextModel(blockEl, true);
  });

  root.addEventListener('paste', async (e) => {
    if (!canEdit) return;
    const dt = e.clipboardData;
    const files = dt?.files?.length ? [...dt.files] : [...(dt?.items || [])].filter((i) => i.kind === 'file').map((i) => i.getAsFile()).filter(Boolean);
    const blockEl = hit(e, '[data-block-id]');
    if (files.length) {
      e.preventDefault();
      let afterId = blockEl?.dataset?.blockId || null;
      let replId = blockEl?.dataset?.blockType === 'paragraph' ? afterId : null;
      for (const f of files) {
        const inserted = await uploadAndInsertMedia(f, null, afterId, replId);
        if (inserted?.dataset?.blockId) afterId = inserted.dataset.blockId;
        replId = null;
      }
      return;
    }
    const ed = hit(e, '.block-editable');
    if (!ed || !blockEl) return;
    e.preventDefault();
    const plain = dt?.getData('text/plain') || '';
    if (blockEl.dataset.blockType !== 'code' && plain.includes('\n')) {
      const mdBlocks = parseMarkdownBlocks(plain);
      if (mdBlocks.length > 1 || (mdBlocks.length === 1 && mdBlocks[0].type !== 'paragraph' && spansLength(readSpansFromDOM(ed)) === 0)) {
        let afterId = blockEl.dataset.blockId;
        if (blockEl.dataset.blockType === 'paragraph' && spansLength(readSpansFromDOM(ed)) === 0) afterId = removeEmptyTriggerBlock(blockEl);
        for (const mb of mdBlocks) {
          const dom = insertNewBlock(mb.type, afterId, mb.props, { silent: true });
          if (dom?.dataset?.blockId) afterId = dom.dataset.blockId;
        }
        return;
      }
    }
    if (applyPasteToEditable(ed, dt)) syncBlockTextModel(blockEl, true);
  });

  root.addEventListener('keydown', (e) => {
    if (!canEdit) return;
    const mod = e.metaKey || e.ctrlKey;
    const ed = hit(e, '.block-editable');
    const blockEl = hit(e, '[data-block-id]');

    if (linkPopover && !linkPopover.hidden && linkPopover.contains(e.target)) {
      if (e.key === 'Escape') { e.preventDefault(); closeLinkPopover(true); }
      return;
    }
    if (e.key === 'Escape' && toolbar && !toolbar.hidden) { toolbar.hidden = true; return; }
    if (handleBlockMenuKeydown(e, blockMenu)) return;

    if (stepPopoverKeydown(e, slashPopover, slashActiveIdx, (n) => { slashActiveIdx = n; }, (it) => selectSlashOption(it.dataset.insert), closeSlashMenu, ed)) return;
    if (stepPopoverKeydown(e, mentionPopover, mentionActiveIdx, (n) => { mentionActiveIdx = n; }, commitMention, closeMentionMenu, ed)) return;

    if (blockEl && hit(e, '.table-cell-editable')) {
      const tableOpts = {
        onExitBelow: () => { syncTableBlock(blockEl); ensureEditableBelow(blockEl, true); },
        onAddRow: (colIdx = 0) => {
          const tMod = blockMap.get(blockEl.dataset.blockId);
          if (!tMod) return;
          tMod.props = mutateTableStructure(blockEl, tMod, 'row', canEdit);
          queueOp({ op: 'update_props', block_id: blockEl.dataset.blockId, patch: tMod.props });
          const lastTr = $$('tr', blockEl).pop();
          const targetCell = lastTr ? ($(`[data-cell-col="${colIdx}"]`, lastTr) || $('.table-cell-editable', lastTr)) : null;
          if (targetCell) focusElement(targetCell);
        },
      };
      if (handleTableCellKeydown(e, blockEl, blocksContainer, tableOpts)) return;
    }

    const canExit = blockEl && hit(e, '[data-image-caption], [data-image-alt]');
    if (canExit) {
      if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); syncImageMeta(blockEl); ensureEditableBelow(blockEl, true); return; }
      if (!e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) { if (stepAdjacentBlock(blockEl, e.key === 'ArrowUp' ? -1 : 1)) e.preventDefault(); return; }
    }
    if (blockEl && !ed && (e.target.classList?.contains('doc-divider') || hit(e, '.doc-file-link'))) {
      if (e.key === 'Enter' && !hit(e, '.doc-file-link')) { e.preventDefault(); ensureEditableBelow(blockEl, true); return; }
      if (e.key === 'Backspace' || e.key === 'Delete') { e.preventDefault(); deleteBlockAndFocus(blockEl); return; }
      if (!e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) { if (stepAdjacentBlock(blockEl, e.key === 'ArrowUp' ? -1 : 1)) e.preventDefault(); return; }
    }

    const key = e.key.toLowerCase();
    if (selectedBlocks.size > 0) {
      if (e.key === 'Escape') { e.preventDefault(); clearSel(); return; }
      if (e.key === 'Backspace' || e.key === 'Delete') { e.preventDefault(); deleteSelectedBlocks(); return; }
      if (mod && key === 'c') { e.preventDefault(); copySelectedBlocks(); return; }
      if (e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
        e.preventDefault();
        const all = allBlocksInOrder().map((n) => n.dataset.blockId), cur = all.indexOf(selectFocusId);
        const nxt = cur + (e.key === 'ArrowUp' ? -1 : 1);
        if (nxt >= 0 && nxt < all.length) selectRange(selectAnchorId || all[cur], all[nxt]);
        return;
      }
      if (!mod && !e.shiftKey && e.key.length === 1) clearSel();
    }
    if (mod && key === 'a' && !hit(e, 'input, textarea')) {
      const len = ed ? (ed.textContent || '').length : 0;
      const caret = ed ? getCaretOffset(ed) : null;
      const allInBlock = !ed || len === 0 || (caret && Math.abs(caret.focus - caret.anchor) >= len);
      if (allInBlock) {
        const all = allBlocksInOrder().map((n) => n.dataset.blockId);
        if (all.length) { e.preventDefault(); selectAnchorId = all[0]; selectRange(all[0], all[all.length - 1]); return; }
      }
    }
    if (mod && e.shiftKey && key === 'm') { e.preventDefault(); emit('metis:open-comments'); return; }
    if (mod && key === 'z' && (ed || (blocksContainer.contains(e.target) && !hit(e, 'input, textarea, select')))) { e.preventDefault(); runUndo(e.shiftKey); return; }
    if (mod && !e.shiftKey && (key === 'b' || key === 'i' || key === 'e')) { e.preventDefault(); applyToolbarFormat(key === 'e' ? 'code' : key); return; }
    if (mod && !e.shiftKey && key === 'k') {
      if (ed && !window.getSelection()?.isCollapsed) { e.preventDefault(); e.stopPropagation(); applyToolbarFormat('link'); }
      return;
    }
    if (e.altKey && e.key === 'F10' && toolbar && !toolbar.hidden) { e.preventDefault(); focusElement($('button', toolbar)); return; }
    if (!blockEl || !ed) return;
    const id = blockEl.dataset.blockId;

    if (mod && e.altKey && (e.key === '0' || e.key === '1' || e.key === '2' || e.key === '3')) {
      e.preventDefault();
      convertBlock(blockEl, e.key === '0' ? 'paragraph' : 'heading', e.key === '0' ? {} : { level: Number(e.key) });
      return;
    }
    if (mod && !e.shiftKey && key === 'd') {
      e.preventDefault();
      const modObj = blockMap.get(id);
      if (modObj) insertNewBlock(modObj.type, id, cloneProps(modObj.props));
      return;
    }
    if (mod && e.shiftKey && e.key === 'Backspace') { e.preventDefault(); deleteBlockAndFocus(blockEl); return; }

    if (mod && e.key === 'Enter') {
      if (blockEl.dataset.blockType === 'code') {
        e.preventDefault();
        syncBlockTextModel(blockEl, true);
        ensureEditableBelow(blockEl, true);
        return;
      }
      if (blockEl.dataset.blockType === 'todo') {
        e.preventDefault();
        const cb = $('.todo-checkbox', blockEl);
        if (cb) { cb.checked = !cb.checked; cb.dispatchEvent(new Event('change', { bubbles: true })); }
        return;
      }
    }

    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      moveBlockSibling(blockEl, e.key === 'ArrowUp' ? -1 : 1);
      return;
    }

    if (!e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      const dir = e.key === 'ArrowUp' ? -1 : 1;
      if (isCaretAtEdge(ed, dir < 0 ? 'start' : 'end')) {
        if (e.shiftKey) {
          const all = allBlocksInOrder().map((n) => n.dataset.blockId), idx = all.indexOf(id), nxt = idx + dir;
          if (idx >= 0 && nxt >= 0 && nxt < all.length) { e.preventDefault(); selectAnchorId = id; selectRange(id, all[nxt]); return; }
        }
        if (stepAdjacentBlock(blockEl, dir)) e.preventDefault();
        return;
      }
    }

    if (e.key === 'Tab') {
      e.preventDefault();
      if (blockEl.dataset.blockType === 'code') {
        if (handleCodeTab(e, ed)) syncBlockTextModel(blockEl, true);
        return;
      }
      if (!e.shiftKey) indentBlock(blockEl, ed);
      else outdentBlock(blockEl, ed);
      return;
    }

    if (e.key === 'Enter' && !e.shiftKey && blockEl.dataset.blockType !== 'code') {
      e.preventDefault();
      const bType = blockEl.dataset.blockType;
      const spans = readSpansFromDOM(ed);
      const totalLen = spansLength(spans);
      if ((bType === 'todo' || bType === 'callout') && totalLen === 0) {
        if (!(bType === 'todo' && outdentBlock(blockEl, ed))) convertBlock(blockEl, 'paragraph');
        return;
      }
      const { anchor } = getCaretOffset(ed);
      const snapped = snapGraphemeOffset(ed.textContent || '', anchor, -1);
      if (bType === 'callout' && snapped >= totalLen) {
        insertNewBlock('paragraph', id, null, { silent: true });
        return;
      }
      const [left, right] = splitSpansAt(spans, snapped);
      renderSpansToElement(ed, left);
      const modObj = blockMap.get(id);
      if (modObj) modObj.props = { ...modObj.props, text: left };
      const depth = Number(blockEl.dataset.depth || 0);
      const nextType = bType === 'todo' ? 'todo' : (bType === 'callout' ? 'callout' : 'paragraph');
      const nextProps = nextType === 'todo'
        ? { checked: false, text: right }
        : (nextType === 'callout' ? { icon: modObj?.props?.icon || 'info', tone: modObj?.props?.tone || 'neutral', text: right } : { text: right });
      const newId = uuidv7();
      const dom = createLocalBlockDOM(newId, nextType, nextProps, depth);
      blockEl.parentElement.insertBefore(dom, blockEl.nextSibling);
      blockMap.set(newId, { id: newId, type: nextType, depth: depth, version: 1, props: nextProps });
      pushUndo({ kind: 'split', blockId: id, intoId: newId, before: spans, left: left, nextType: nextType, nextProps: nextProps, depth: depth, offset: snapped });
      queueOp({ op: 'split', block_id: id, offset: snapped, into_id: newId });
      const nextEd = editableEl(dom);
      if (nextEd) { focusElement(nextEd); setCaretOffset(nextEd, 0); }
      return;
    }

    if (e.key === 'Backspace') {
      const { anchor, collapsed } = getCaretOffset(ed);
      if (collapsed && anchor === 0) {
        if (blockEl.dataset.blockType !== 'paragraph') { e.preventDefault(); convertBlock(blockEl, 'paragraph'); return; }
        const prev = blockEl.previousElementSibling;
        if (prev?.dataset.blockId) {
          e.preventDefault();
          if (editableEl(prev)) mergeBlocks(blockEl, prev);
          else if (spansLength(readSpansFromDOM(ed)) === 0) { blockEl.remove(); blockMap.delete(id); queueOp({ op: 'delete', block_id: id }); stepAdjacentBlock(prev, -1); }
        }
      }
    }

    if (e.key === 'Delete') {
      const { anchor, collapsed } = getCaretOffset(ed);
      if (collapsed && anchor >= spansLength(readSpansFromDOM(ed))) {
        const next = blockEl.nextElementSibling;
        if (next?.dataset?.blockId && editableEl(next)) { e.preventDefault(); mergeBlocks(next, blockEl, anchor); }
      }
    }
  });

  root.addEventListener('change', async (e) => {
    const fileInp = hit(e, '#editor-image-input, #editor-file-input');
    if (fileInp?.files?.length && pendingMedia) {
      const ctx = pendingMedia;
      pendingMedia = null;
      await uploadAndInsertMedia(fileInp.files[0], ctx.type, ctx.afterId, ctx.replaceId);
      return;
    }

    const cb = hit(e, '.todo-checkbox');
    const blockEl = cb?.closest('[data-block-id]');
    if (!cb || !blockEl || !canEdit) return;
    cb.closest('.todo-item')?.classList.toggle('done', cb.checked);
    const id = blockEl.dataset.blockId;
    const mod = blockMap.get(id);
    if (mod) mod.props = { ...mod.props, checked: cb.checked };
    queueOp({ op: 'update_props', block_id: id, patch: { checked: cb.checked } });
  });

  root.addEventListener('click', async (e) => {
    if (selectedBlocks.size && !hit(e, '[data-block-menu-trigger]')) clearSel();
    const imgWBtn = hit(e, '[data-image-width]');
    if (imgWBtn && canEdit) {
      const bEl = imgWBtn.closest('[data-block-id]'), mod = bEl && blockMap.get(bEl.dataset.blockId), w = Number(imgWBtn.dataset.imageWidth || 0);
      if (bEl && mod && w > 0) {
        const img = $('img.doc-image', bEl);
        if (img) img.setAttribute('width', String(w));
        mod.props = { ...mod.props, width: w };
        queueOp({ op: 'update_props', block_id: bEl.dataset.blockId, patch: { width: w } });
      }
      return;
    }
    const calloutIconEl = hit(e, '.callout-icon');
    if (calloutIconEl && canEdit) { cycleCalloutIcon(calloutIconEl.closest('[data-block-id]')); return; }
    const tableBtn = hit(e, '[data-table-add-row], [data-table-add-col], [data-table-del-row], [data-table-del-col]');
    if (tableBtn && canEdit) {
      const bEl = tableBtn.closest('[data-block-id]'), mod = bEl && blockMap.get(bEl.dataset.blockId);
      const kind = tableBtn.hasAttribute('data-table-add-row') ? 'row' : tableBtn.hasAttribute('data-table-add-col') ? 'col' : tableBtn.hasAttribute('data-table-del-col') ? 'del-col' : 'del-row';
      if (bEl && mod) {
        mod.props = mutateTableStructure(bEl, mod, kind, canEdit);
        queueOp({ op: 'update_props', block_id: bEl.dataset.blockId, patch: mod.props });
      }
      return;
    }
    const copyBtn = hit(e, '[data-action="copy-code"]');
    if (copyBtn) {
      showToast((await copyText(copyBtn.closest('.code-block')?.querySelector('pre code')?.textContent || '')) ? 'Copied code block' : 'Unable to copy');
      return;
    }
    const slashOpt = hit(e, '.slash-item[data-insert]');
    if (slashOpt) { selectSlashOption(slashOpt.dataset.insert); return; }
    if (hit(e, '#slash-trigger')) { slashPopover?.hidden ? openSlashMenu(null) : closeSlashMenu(); return; }
    const fmtBtn = hit(e, '#format-toolbar [data-fmt]');
    if (fmtBtn) { applyToolbarFormat(fmtBtn.dataset.fmt); return; }
    const mentionBtn = hit(e, '[data-mention-id]');
    if (mentionBtn && mentionTargetBlockId) { commitMention(mentionBtn); return; }
    if (hit(e, '#link-remove-btn') && pendingLink) {
      const { ed, start, end } = pendingLink;
      closeLinkPopover(false);
      applyLinkToRange(ed, start, end, null, (bEl) => syncBlockTextModel(bEl, true));
      return;
    }
    if (e.target.id === 'page-empty-hint' || (e.target.classList?.contains('page-canvas') && canEdit)) {
      const last = allBlocksInOrder().pop(), lastEd = last && editableEl(last);
      if (lastEd) { focusElement(lastEd); setCaretOffset(lastEd, spansLength(readSpansFromDOM(lastEd))); }
      else insertNewBlock('paragraph', null, null, { silent: true });
      return;
    }
    const loadMoreBtn = hit(e, '#load-more-blocks');
    if (loadMoreBtn) { if (!(await loadMorePageBlocks(loadMoreBtn, pageId, blockMap, blocksContainer, canEdit))) showToast('Unable to load more blocks'); return; }
    const langEl = hit(e, '.code-lang');
    if (langEl && canEdit) {
      const bEl = langEl.closest('[data-block-id]'), mod = bEl && blockMap.get(bEl.dataset.blockId), langs = ['go', 'js', 'ts', 'sql', 'python', 'bash', 'json', 'html', 'css', 'text'];
      if (bEl && mod) {
        const next = langs[(langs.indexOf((mod.props?.language || 'text').toLowerCase()) + 1) % langs.length];
        mod.props = { ...mod.props, language: next };
        langEl.textContent = next;
        queueOp({ op: 'update_props', block_id: bEl.dataset.blockId, patch: { language: next } });
      }
      return;
    }
    const linkPick = hit(e, '[data-link-page-href]');
    if (linkPick && pendingLink) {
      const { ed, start, end } = pendingLink;
      if (applyLinkToRange(ed, start, end, linkPick.dataset.linkPageHref, (bEl) => syncBlockTextModel(bEl, true))) closeLinkPopover(false);
      return;
    }
    const menuTrigger = hit(e, '[data-block-menu-trigger]');
    if (menuTrigger && blockMenu) { menuTargetBlockId = menuTrigger.dataset.blockMenuTrigger; openBlockMenu(blockMenu, menuTrigger, root); return; }
    const baction = hit(e, '#block-menu [data-baction]');
    if (baction && menuTargetBlockId) {
      const target = blockElById(menuTargetBlockId), act = baction.dataset.baction;
      blockMenu.hidden = true;
      if (!target) return;
      const turns = { 'turn-paragraph': ['paragraph'], 'turn-heading-1': ['heading', { level: 1 }], 'turn-heading': ['heading', { level: 2 }], 'turn-heading-3': ['heading', { level: 3 }], 'turn-todo': ['todo', { checked: false }], 'turn-callout': ['callout', { icon: 'info', tone: 'neutral' }], 'turn-code': ['code'] };
      if (turns[act]) convertBlock(target, ...turns[act]);
      else if (act === 'comment') document.dispatchEvent(new CustomEvent('metis:open-comments', { detail: { blockId: menuTargetBlockId } }));
      else if (act === 'cycle-tone' && target.dataset.blockType === 'callout') {
        const mod = blockMap.get(menuTargetBlockId), tones = ['neutral', 'info', 'warning', 'success', 'danger'], nextTone = tones[(tones.indexOf(mod?.props?.tone || 'neutral') + 1) % 5], aside = $('.doc-callout', target);
        if (aside && mod) { aside.className = `doc-callout tone-${nextTone}`; mod.props = { ...mod.props, tone: nextTone }; queueOp({ op: 'update_props', block_id: menuTargetBlockId, patch: { tone: nextTone } }); }
      } else if (act === 'cycle-icon' && target.dataset.blockType === 'callout') cycleCalloutIcon(target);
      else if (act === 'move-up' || act === 'move-down') moveBlockSibling(target, act === 'move-up' ? -1 : 1);
      else if (act === 'duplicate') { const mod = blockMap.get(menuTargetBlockId); if (mod) insertNewBlock(mod.type, menuTargetBlockId, cloneProps(mod.props)); }
      else if (act === 'copy-link') copyText(`${location.origin}${location.pathname}#b-${menuTargetBlockId}`).then((ok) => ok && showToast('Block link copied'));
      else if (act === 'delete') { deleteBlockAndFocus(target); announce('Block deleted'); }
    }
  });

  root.addEventListener('dragstart', (e) => {
    const bEl = hit(e, '[data-block-id]');
    if (bEl && canEdit) { dragBlockId = bEl.dataset.blockId; e.dataTransfer?.setData('text/plain', dragBlockId); }
  });
  root.addEventListener('dragend', () => { dragBlockId = null; $$('.is-drop-before,.is-drop-after', root).forEach((n) => n.classList.remove('is-drop-before', 'is-drop-after')); });
  bindLinkPageSearch(linkPopover, bootstrap);
  root.addEventListener('submit', (e) => {
    if (e.target.id !== 'link-popover' || !pendingLink) return;
    e.preventDefault();
    const { ed, start, end } = pendingLink;
    if (applyLinkToRange(ed, start, end, $('#link-url-input', linkPopover)?.value || '', (bEl) => syncBlockTextModel(bEl, true))) closeLinkPopover(false);
  });
  root.addEventListener('dragover', (e) => {
    if (!dragBlockId && e.dataTransfer?.types?.includes('Files') && canEdit) { e.preventDefault(); return; }
    const bEl = dragBlockId && hit(e, '[data-block-id]');
    if (!bEl || bEl.dataset.blockId === dragBlockId) return;
    e.preventDefault();
    const before = e.clientY < bEl.getBoundingClientRect().top + bEl.getBoundingClientRect().height / 2;
    bEl.classList.toggle('is-drop-before', before);
    bEl.classList.toggle('is-drop-after', !before);
  });
  root.addEventListener('drop', async (e) => {
    if (!dragBlockId && e.dataTransfer?.files?.length && canEdit) {
      e.preventDefault();
      let afterId = hit(e, '[data-block-id]')?.dataset?.blockId || null;
      for (const f of [...e.dataTransfer.files]) {
        const ins = await uploadAndInsertMedia(f, null, afterId);
        if (ins?.dataset?.blockId) afterId = ins.dataset.blockId;
      }
      return;
    }
    if (!dragBlockId) return;
    const target = hit(e, '[data-block-id]'), dragged = blockElById(dragBlockId);
    $$('.is-drop-before,.is-drop-after', root).forEach((n) => n.classList.remove('is-drop-before', 'is-drop-after'));
    dragBlockId = null;
    if (!target || !dragged || target === dragged || dragged.contains(target)) return;
    e.preventDefault();
    const before = blockLoc(dragged), r = target.getBoundingClientRect();
    target.parentElement.insertBefore(dragged, e.clientY < r.top + r.height / 2 ? target : target.nextSibling);
    const after = blockLoc(dragged);
    pushUndo({ kind: 'move', blockId: dragged.dataset.blockId, before, after });
    queueOp({ op: 'move', block_id: dragged.dataset.blockId, parent_id: after.parentId, after_id: after.afterId });
  });
  function moveBlockSibling(blockEl, dir) {
    const parent = blockEl.parentElement, target = dir < 0 ? blockEl.previousElementSibling : blockEl.nextElementSibling;
    if (!parent || !target?.dataset.blockId) return;
    const before = blockLoc(blockEl);
    parent.insertBefore(dir < 0 ? blockEl : target, dir < 0 ? target : blockEl);
    const after = blockLoc(blockEl);
    pushUndo({ kind: 'move', blockId: blockEl.dataset.blockId, before, after });
    queueOp({ op: 'move', block_id: blockEl.dataset.blockId, parent_id: after.parentId, after_id: after.afterId });
    focusElement(editableEl(blockEl));
  }

  function placeBlockAt(bEl, loc) {
    let container = blocksContainer;
    if (loc.parentId) {
      const pEl = blockElById(loc.parentId);
      if (pEl) {
        container = $('.block-children', pEl) || el('div', 'block-children');
        if (!container.parentElement) $('.block-body', pEl)?.appendChild(container);
      }
    }
    const afterEl = loc.afterId && blockElById(loc.afterId);
    if (afterEl?.parentElement === container) container.insertBefore(bEl, afterEl.nextSibling);
    else container.prepend(bEl);
    const depth = loc.parentId ? Number(blockElById(loc.parentId)?.dataset.depth || 0) + 1 : 0;
    bEl.dataset.depth = String(depth);
    const mod = blockMap.get(bEl.dataset.blockId);
    if (mod) mod.depth = depth;
    queueOp({ op: 'move', block_id: bEl.dataset.blockId, parent_id: loc.parentId, after_id: loc.afterId });
    focusElement(editableEl(bEl));
  }

  function runUndo(isRedo) {
    const item = (isRedo ? redoStack : undoStack).pop();
    if (!item) return;
    (isRedo ? undoStack : redoStack).push(item);
    const target = isRedo ? item.after : item.before, bEl = blockElById(item.blockId), ed = bEl && editableEl(bEl), mod = blockMap.get(item.blockId);
    if (item.kind === 'text' && bEl && ed && mod) {
      renderSpansToElement(ed, target || []);
      mod.props = { ...mod.props, text: target || [] };
      queueOp({ op: 'update_text', block_id: item.blockId, text: target || [] });
    } else if (item.kind === 'props' && bEl && ed && mod && target) {
      ed.textContent = target.code || '';
      mod.props = { ...mod.props, ...target };
      queueOp({ op: 'update_props', block_id: item.blockId, patch: target });
    } else if (item.kind === 'convert' && bEl && target) {
      convertBlock(bEl, target.type, target.props, false);
    } else if (item.kind === 'indent' && bEl) {
      (isRedo ? item.delta : -item.delta) > 0 ? indentBlock(bEl, ed, false) : outdentBlock(bEl, ed, false);
    } else if (item.kind === 'move' && bEl && target) {
      placeBlockAt(bEl, target);
    } else if (item.kind === 'split' && bEl && ed && mod) {
      if (!isRedo) {
        blockElById(item.intoId)?.remove(); blockMap.delete(item.intoId);
        renderSpansToElement(ed, item.before); mod.props = { ...mod.props, text: item.before };
        queueOp({ op: 'merge', block_id: item.intoId, into_id: item.blockId });
        focusElement(ed); setCaretOffset(ed, item.offset);
      } else {
        renderSpansToElement(ed, item.left); mod.props = { ...mod.props, text: item.left };
        const dom = createLocalBlockDOM(item.intoId, item.nextType, item.nextProps, item.depth);
        bEl.parentElement.insertBefore(dom, bEl.nextSibling);
        blockMap.set(item.intoId, { id: item.intoId, type: item.nextType, depth: item.depth, version: 1, props: item.nextProps });
        queueOp({ op: 'split', block_id: item.blockId, offset: item.offset, into_id: item.intoId });
        focusElement(editableEl(dom));
      }
    } else if (item.kind === 'batch-delete') {
      if (isRedo) {
        for (const it of [...item.items].reverse()) { blockElById(it.blockId)?.remove(); blockMap.delete(it.blockId); queueOp({ op: 'delete', block_id: it.blockId }); }
      } else {
        for (const it of item.items) {
          const dom = createLocalBlockDOM(it.blockId, it.type || 'paragraph', it.props || { text: [] }, it.depth || 0), afterEl = it.afterId && blockElById(it.afterId);
          afterEl?.parentElement ? afterEl.parentElement.insertBefore(dom, afterEl.nextSibling) : blocksContainer.prepend(dom);
          blockMap.set(it.blockId, { id: it.blockId, type: it.type || 'paragraph', depth: it.depth || 0, version: 1, props: it.props || {} });
          queueOp({ op: 'restore', block_id: it.blockId });
        }
      }
    } else if (item.kind === 'insert' || item.kind === 'delete') {
      if (item.kind === 'delete' ? isRedo : !isRedo) { bEl?.remove(); blockMap.delete(item.blockId); queueOp({ op: 'delete', block_id: item.blockId }); }
      else {
        const dom = createLocalBlockDOM(item.blockId, item.type || 'paragraph', item.props || { text: [] }, item.depth || 0), afterEl = item.afterId && blockElById(item.afterId);
        afterEl?.parentElement ? afterEl.parentElement.insertBefore(dom, afterEl.nextSibling) : blocksContainer.prepend(dom);
        blockMap.set(item.blockId, { id: item.blockId, type: item.type || 'paragraph', depth: item.depth || 0, version: 1, props: item.props || {} });
        queueOp({ op: 'restore', block_id: item.blockId });
        focusElement(editableEl(dom));
      }
    }
  }

  $('.page-canvas-wrap')?.addEventListener('scroll', () => { if (toolbar) toolbar.hidden = true; }, { passive: true });

  document.addEventListener('selectionchange', () => { clearTimeout(toolbarTimer); toolbarTimer = setTimeout(updateToolbar, 200); });
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') { flushOps(); releaseLease(); } });
  document.addEventListener('metis:focus-first-block', () => {
    const first = allBlocksInOrder()[0];
    if (!first) { insertNewBlock('paragraph', false); return; }
    const ed = editableEl(first) || $('.table-cell-editable', first);
    if (ed) { focusElement(ed); if (ed.classList.contains('block-editable')) setCaretOffset(ed, 0); }
  });
  document.addEventListener('metis:title-saving', (e) => {
    if (e.detail?.pageId === pageId && e.detail?.promise) titleSavePromise = e.detail.promise.finally(() => { if (titleSavePromise === e.detail.promise) titleSavePromise = null; });
  });
  document.addEventListener('metis:page-version', (e) => {
    if (e.detail?.pageId === pageId && typeof e.detail?.version === 'number') {
      pageVersion = Math.max(pageVersion, e.detail.version);
      if (versionPill) versionPill.dataset.pageVersion = String(pageVersion);
      if (blocksContainer) blocksContainer.dataset.pageVersion = String(pageVersion);
    }
  });
  document.addEventListener('metis:db-view-change', (e) => {
    const det = e.detail || {}, bid = det.blockId, vid = det.viewId;
    if (!bid || !vid) return;
    const mod = blockMap.get(bid);
    if (mod) mod.props = { ...mod.props, view_id: vid };
    queueOp({ op: 'update_props', block_id: bid, patch: { view_id: vid } });
  });
  document.addEventListener('metis:db-exit', (e) => { const bEl = e.detail?.blockId ? blockElById(e.detail.blockId) : null; if (bEl && e.detail?.dir) stepAdjacentBlock(bEl, e.detail.dir); });
  window.addEventListener('pagehide', () => {
    const csrf = getCSRFToken(), hdr = csrf ? { 'X-CSRF-Token': csrf } : {};
    if (pendingOps.length && navigator.onLine) {
      fetch(`${pageUrl}/ops`, { method: 'POST', headers: { ...hdr, 'Content-Type': 'application/json', 'Idempotency-Key': uuidv7() }, body: JSON.stringify({ base_version: pageVersion, atomic: true, client_id: connId, ops: pendingOps.splice(0, 100) }), credentials: 'same-origin', keepalive: true }).catch(() => {});
    }
    if (leasedBlockId) fetch(`${pageUrl}/leases/${enc(leasedBlockId)}?field=text&conn_id=${enc(connId)}`, { method: 'DELETE', headers: hdr, credentials: 'same-origin', keepalive: true }).catch(() => {});
  });
  window.addEventListener('offline', setOfflineReadOnly);
  window.addEventListener('online', () => { offlineSince = 0; hideStatusBanner(); applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); flushOps(); });
  document.addEventListener('metis:acl-changed', (e) => {
    const f = e.detail;
    if (f?.revoked || f?.page_id === pageId) { revokedReadOnly = Boolean(f?.revoked); applyEditableControls(isEditableNow()); showReloadBanner('Permissions updated.'); }
  });
  subscribeRealtime([`page:${pageId}`], async (frame) => {
    if (frame.type === 'lease' && frame.block_id && frame.holder?.id !== bootstrap.user_id) { renderRemoteLease(frame.block_id, frame.holder, frame.state === 'granted'); return; }
    if (frame.type !== 'inv' && frame.type !== 'resync') return;
    if (frame.version && frame.version <= pageVersion && frame.type === 'inv') return;
    if (pendingOps.length || $('[data-composing="true"]', root) || (frame.type === 'inv' && (frame.version || 0) - pageVersion > 50)) { savePageDraft(pageId, pendingOps); showReloadBanner(); return; }
    try { await applySnapshot(await get(snapUrl(frame.type === 'resync' ? 0 : pageVersion)), true); } catch { showReloadBanner(); }
  }, { since: pageVersion });
  onRealtimeStatus((st) => { if (st === 'offline' && !navigator.onLine) setOfflineReadOnly(); });
  $$('.code-block pre code', blocksContainer).forEach(highlightCodeEl);
  const restoredOps = loadRetryOps(pageId);
  if (restoredOps.length) { pendingOps.push(...restoredOps); if (navigator.onLine) flushOps(); }
  if (!navigator.onLine) setOfflineReadOnly();
  else { applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); }
  document.addEventListener('click', (e) => {
    if (blockMenu && !blockMenu.hidden && !blockMenu.contains(e.target) && !hit(e, '[data-block-menu-trigger]')) blockMenu.hidden = true;
    if (slashPopover && !slashPopover.hidden && !slashPopover.contains(e.target) && !hit(e, '#slash-trigger')) closeSlashMenu();
    if (mentionPopover && !mentionPopover.hidden && !mentionPopover.contains(e.target)) closeMentionMenu();
    if (linkPopover && !linkPopover.hidden && !linkPopover.contains(e.target) && !hit(e, '#format-toolbar')) closeLinkPopover(false);
  });
}

initEditor();
