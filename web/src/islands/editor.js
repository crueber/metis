// Metis D2 Block Editor Island
// Single delegated event surface on [data-island="editor"], zero innerHTML for user content.

import { ApiError, del, errMsg, get, getCSRFToken, post, uuidv7 } from '../js/api.js';
import { getBlock, getManifest, isPluginElement, loadBlock, registerManifests, resolveBlockDefault, unmountBlockInstance, updateBlockInstance } from '../js/block-registry.js';
import { highlightCodeEl, isListType, makeListProps, normalizeListItems, readListPropsFromDOM, registerCoreBlocks } from '../js/core-blocks.js';
import { $, $$, aria, clearChildren, copyText, el, emit, enc, focusElement, hit, readBootstrap, setCE } from '../js/dom.js';
import { adjacentSurvivingBlocks, bindLinkPageSearch, buildConvertedProps, commitMarkdownRule, commitMentionDOM, createBlockDOM, cycleCalloutToneDOM, cycleCodeLangDOM, filterMentionPopover, filterSlashItems, focusAfterBlockDelete, handleBlockMenuKeydown, handleCodeTab, handleListKeydown, handleTableCellKeydown, insertBlocksBatchDOM, insertFileOrPlugin, loadMorePageBlocks, mergeBlocksDOM, mountBlockDOM, mountEditorPlugin, mountInlineDatabase, moveBlockSiblingDOM, mutateTableStructure, observePluginTheme, openBlockMenu, openLinkPopover, pickCalloutIconDOM, placeBlockAtDOM, positionPopover, prunePendingForDelete, reconcileSnapshotBlocks, renderRemoteLeaseDOM, restoreBlockItemsDOM, shouldCrossBlockArrow, showDraftBanner, showPickerPopover, startImageResize, stepBlockFocus, stepPopoverKeydown, stripSlashQueryDOM, syncCodeCaptionDOM, syncImageMetaDOM, syncTableBlockDOM, updateFloatingToolbar, uploadMediaProps, uploadPluginBlob } from '../js/editor-blocks.js';
import { loadRetryOps, onRealtimeStatus, renderConflictCard, savePageDraft, saveRetryOps, subscribeRealtime } from '../js/realtime.js';
import { applyFormatToCurrentSelection, applyLinkToRange, applyPasteToEditable, blockModelFor, getCaretOffset, getNativeCrossBlocks, parseClipboardBlocks, readSpansFromDOM, renderSpansToElement, serializeBlocksToClipboard, setCaretOffset, sliceSpans, snapGraphemeOffset, spansLength, spansPlainText, splitSpansAt, startPointerBlockSelect, writeBlockClip } from '../js/spans.js';
import { showToast } from '../js/toast.js';

// Limits: undo=200, depth=4, idle=800ms, ceiling=2500ms, batch=100, hb=5000ms, leaseIdle=10000ms, toolbar=200ms, retryTTL=300000ms

function initEditor() {
  const root = $('[data-island="editor"]');
  if (!root) return;

  const bootstrap = readBootstrap();
  const pageId = root.dataset.pageId || bootstrap.page_id;
  const canEdit = root.dataset.canEdit === 'true' && bootstrap.can_edit !== false;
  if (!pageId) return;

  registerCoreBlocks();
  registerManifests(bootstrap.plugins);

  const connId = uuidv7();
  const blockMap = new Map();
    for (const b of bootstrap.blocks || []) blockMap.set(b.id, { ...b, props: b.props || {} });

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
  let selectAnchorId = '', selectFocusId = '', dragSelecting = false, suppressClickClear = false;

  const OUTER_SEL = 'input,textarea,select,[data-editable-title],#right-drawer,.modal,.db-section,#link-popover,#quickfind';
  const isForeignInput = (t) => !!(t?.closest?.(`${OUTER_SEL},.table-cell-editable,[data-image-caption],[data-image-alt],[data-code-caption],.doc-plugin`));
  const applySelSet = (ids) => {
    for (const id of selectedBlocks) if (!ids.has(id)) { const n = blockElById(id); n?.classList.remove('is-selected'); n?.removeAttribute('data-selected'); }
    selectedBlocks.clear();
    for (const id of ids) { selectedBlocks.add(id); const n = blockElById(id); if (n) { n.classList.add('is-selected'); n.dataset.selected = 'true'; } }
  };
  const clearSel = () => { if (selectedBlocks.size) { applySelSet(new Set()); selectAnchorId = selectFocusId = ''; } };
  const selectRange = (aId, bId) => {
    const all = allBlockIds(), i1 = all.indexOf(aId), i2 = all.indexOf(bId);
    if (i1 < 0 || i2 < 0) return;
    applySelSet(new Set(all.slice(Math.min(i1, i2), Math.max(i1, i2) + 1)));
    selectFocusId = bId;
    window.getSelection()?.removeAllRanges();
  };
  const snapshotBlockItem = (bEl) => {
    const id = bid(bEl), mod = blockModelFor(bEl, blockMap), loc = blockLoc(bEl);
    return { blockId: id, parentId: loc.parentId, afterId: loc.afterId, type: mod.type, depth: mod.depth, props: cloneProps(mod.props) };
  };
  const copyBlocks = (clipData = null, isCut = false) => {
    let ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n))), models = null;
    if (ordered.length) models = ordered.map((n) => blockModelFor(n, blockMap));
    else {
      const nat = getNativeCrossBlocks(blocksContainer, blockMap);
      if (!nat) return false;
      ordered = nat.ordered; models = nat.blocks;
    }
    const payload = serializeBlocksToClipboard(models, bootstrap.workspace_id);
    const verb = isCut && canEdit ? 'Cut' : 'Copied', cnt = ordered.length;
    const p = writeBlockClip(payload, clipData);
    if (isCut && canEdit) {
      if (!selectedBlocks.size) applySelSet(new Set(ordered.map(bid)));
      deleteSelectedBlocks(false);
    }
    p.then((ok) => { if (ok) showToast(`${verb} ${cnt} ${cnt === 1 ? 'block' : 'blocks'}`); });
    return true;
  };
  const deleteSelectedBlocks = (notify = true) => {
    const ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n)));
    if (!ordered.length) return [];
    const [prevEl, nextEl] = adjacentSurvivingBlocks(blocksContainer, ordered);
    const items = ordered.map(snapshotBlockItem);
    pushUndo({ kind: 'batch-delete', items });
    for (const bEl of [...ordered].reverse()) removeBlock(bEl);
    clearSel();
    if (notify) announce(`Deleted ${items.length} blocks`);
    focusAfterBlockDelete(blocksContainer, prevEl, nextEl, -1, slashTrigger || $('#page-title-h1'));
    return items;
  };
  const bid = (n) => n?.dataset?.blockId, btype = (n) => n?.dataset?.blockType || '';
  const clearLeaseTimers = () => { clearInterval(leaseHeartbeat); clearTimeout(leaseIdleTimer); leaseHeartbeat = leaseIdleTimer = null; };
  const removeBlock = (bEl, id = bid(bEl)) => {
    unmountBlockInstance(bEl);
    if (id) {
      if (leasedBlockId === id) { clearLeaseTimers(); leasedBlockId = null; leasedLeaseId = ''; }
      if (acquiringBlockId === id) acquiringBlockId = null;
      blockMap.delete(id);
      prunePendingForDelete(pendingOps, id);
      queueOp({ op: 'delete', block_id: id });
    }
    bEl?.remove();
  };
  const registerBlock = (id, type, props, depth = 0) => blockMap.set(id, { id, type, depth, version: 1, props });
  const pasteHelpers = { uploadFile: (b, n) => uploadPluginBlob(b, n, pageId) };
  const pluginCtx = () => ({ pageId, workspaceId: bootstrap.workspace_id, blockMap, isEditableNow, pushUndo, queueOp, exit: stepAdjacentBlock, toast: showToast, announce });
  const mountPluginEl = (bEl, type, props) => mountEditorPlugin(bEl, type, props, pluginCtx());
  const focusEditable = (dom) => { const e = editableEl(dom) || $('.table-cell-editable', dom); if (e) { focusElement(e); if (e.classList.contains('block-editable')) setCaretOffset(e, 0); } return e; };
  const patchBlock = (id, patch) => { const m = blockMap.get(id); if (m) m.props = { ...m.props, ...patch }; queueOp({ op: 'update_props', block_id: id, patch }); };
  const showPicker = (anchor, items, render, onPick, up = false) => showPickerPopover(mentionPopover, anchor, items, render, onPick, up);
  const pickCalloutIcon = (bEl, anchor) => pickCalloutIconDOM(mentionPopover, bEl, anchor, patchBlock);
  const syncCodeCaption = (bEl) => syncCodeCaptionDOM(bEl, blockMap.get(bid(bEl)), patchBlock);

  const announce = (msg) => { if (liveRegion) liveRegion.textContent = msg; };
  const fail = (err, msg = 'Request failed') => showToast(errMsg(err, msg));
  const reload = () => location.reload();
  const isEditableNow = () => canEdit && navigator.onLine && !revokedReadOnly;
  const blockElById = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  const editableEl = (blockEl) => $('.block-editable', blockEl);
  const allBlocksInOrder = () => $$('.block[data-block-id]', blocksContainer);
  const allBlockIds = () => allBlocksInOrder().map(bid);
  const saveTransientRetry = () => saveRetryOps(pageId, pendingOps, 300000);
  const pageUrl = `/api/v1/pages/${enc(pageId)}`;
  const snapUrl = (since = 0) => `${pageUrl}/snapshot?since=${since}`;
  const showReloadBanner = (msg = 'Updated elsewhere') => showStatusBanner(msg, 'Reload', reload);
  const showDraftReload = (msg, batch) => { savePageDraft(pageId, batch); showDraftBanner(statusBanner, msg, batch, 'Reload', reload); };
  const cloneProps = (p) => JSON.parse(JSON.stringify(p || {}));

  const SYNC_LABELS = { synced: 'Saved', saving: 'Saving…', offline: 'Offline', conflict: 'Conflict', error: 'Not saved' };
  function setVersionPill(state) {
    if (!versionPill) return;
    versionPill.textContent = SYNC_LABELS[state] || state;
    versionPill.className = `meta-pill sync-${state}`;
    versionPill.dataset.pageVersion = pageVersion;
    versionPill.dataset.syncState = state;
    if (blocksContainer) blocksContainer.dataset.pageVersion = pageVersion;
  }

  function applyEditableControls(editable) {
    if (canEdit) setCE($('#page-title-h1'), editable);
    for (const bEl of allBlocksInOrder()) {
      for (const ed of $$('.block-editable', bEl)) setCE(ed, editable && !bEl.classList.contains('is-leased'));
      if ($('.doc-plugin', bEl)) updateBlockInstance(bEl, blockMap.get(bid(bEl))?.props || {}, { readOnly: !editable });
    }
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

  const showStatusBanner = (msg, actionLabel, onAction) => showDraftBanner(statusBanner, msg, null, actionLabel, onAction);

  const hideStatusBanner = () => statusBanner?.classList.add('hidden');
  const hideConflictCard = () => { conflictBatch = []; if (conflictCard) { clearChildren(conflictCard); conflictCard.classList.add('hidden'); } };

  function pushUndo(entry) {
    const now = Date.now();
    if (entry.coalesce && lastUndoBlockId === entry.blockId && now - lastUndoTs < 750 && undoStack.length > 0 && undoStack[undoStack.length - 1].kind === entry.kind) {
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
    reconcileSnapshotBlocks(blocksContainer, blockMap, snap, canEdit, bootstrap.user_id, renderRemoteLease, mountPluginEl);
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
          const snap = await get(snapUrl()), ver = new Map((snap?.blocks || []).map((b) => [b.id, b.version || 1]));
          if (typeof snap?.page_version === 'number') pageVersion = snap.page_version;
          const retry = conflictBatch.map((o) => ({ ...o, op_id: uuidv7(), ...(o.block_id && ver.has(o.block_id) ? { block_version: ver.get(o.block_id) } : {}) }));
          hideConflictCard();
          pendingOps.unshift(...retry);
          flushOps();
        } catch { showToast('Unable to retry edit'); }
      },
      async () => {
        hideConflictCard(); pendingOps.length = 0; saveTransientRetry();
        try { await applySnapshot(await get(snapUrl()), false); hideStatusBanner(); } catch { reload(); }
      },
      async () => {
        try {
          const snap = await get(snapUrl()), ids = new Set(conflictBatch.map((o) => o.block_id).filter(Boolean));
          return {
            mine: conflictBatch.map((o) => spansPlainText(o.text) || o.patch?.code || o.op).join('\n'),
            theirs: (snap?.blocks || []).filter((b) => !ids.size || ids.has(b.id)).map((b) => spansPlainText(b.props?.text) || b.props?.code || '').join('\n'),
          };
        } catch { showToast('Unable to load comparison'); return null; }
      }
    );
  }

  const opNeedsLease = (o) => o.op === 'update_text' || o.op === 'split' || o.op === 'merge'
    || (o.op === 'update_props' && o.patch && ('text' in o.patch || 'code' in o.patch));

  function queueOp(op) {
    if (!isEditableNow()) { if (!navigator.onLine) setOfflineReadOnly(); return; }
    const nextOp = { op_id: uuidv7(), ...op }, id = nextOp.block_id;
    const isCoalescePatch = (o) => o.op === 'update_props' && o.patch && (('code' in o.patch && Object.keys(o.patch).length === 1) || 'items' in o.patch);
    let coalesced = false;
    if (id && (nextOp.op === 'update_text' || isCoalescePatch(nextOp))) {
      for (let i = pendingOps.length - 1; i >= 0; i--) {
        const o = pendingOps[i];
        if (o.block_id !== id && o.client_block_id !== id && o.into_id !== id) continue;
        if (o.op === 'insert' && o.client_block_id === id) {
          o.props = nextOp.op === 'update_text' ? { ...(o.props || {}), text: nextOp.text } : { ...(o.props || {}), ...nextOp.patch };
          coalesced = true;
        } else if (nextOp.op === 'update_text' && o.op === 'update_text' && o.block_id === id) {
          o.text = nextOp.text;
          coalesced = true;
        } else if (isCoalescePatch(nextOp) && isCoalescePatch(o) && o.block_id === id) {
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
      if (pendingOps.length > 0) return skipBlockId ? (flushTimer || (flushTimer = setTimeout(flushOps, 1500))) : flushOps();
      return;
    }
    if (!pendingOps.length) return;
    if (!navigator.onLine) { setOfflineReadOnly(); return; }

    const needLease = () => {
      const created = new Set();
      for (let i = 0; i < pendingOps.length; i++) {
        const o = pendingOps[i];
        if (o.op === 'insert' && o.client_block_id) created.add(o.client_block_id);
        if (opNeedsLease(o) && !o.lease_id && o.block_id && !created.has(o.block_id) && !created.has(o.into_id)) return i;
        if (o.op === 'split' && o.into_id) created.add(o.into_id);
      }
      return -1;
    };
    if (needLease() === 0) {
      const o0 = pendingOps[0], tid = o0.op === 'merge' ? o0.into_id : o0.block_id;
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
    let flushOk = false;
    const run = (async () => {
      const batch = pendingOps.splice(0, nextNeed > 0 ? Math.min(nextNeed, 100) : 100);
      try {
        const res = await post(`${pageUrl}/ops`, { base_version: pageVersion, atomic: true, client_id: connId, ops: batch }, { headers: { 'Idempotency-Key': uuidv7() } });
        flushOk = true;
        if (typeof res?.page_version === 'number') pageVersion = res.page_version;
        for (const ap of res?.applied || []) {
          const mod = blockMap.get(ap.block_id);
          if (mod && typeof ap.block_version === 'number') {
            mod.version = pendingOps.some((o) => o.block_id === ap.block_id || o.into_id === ap.block_id) ? Math.max(mod.version || 1, ap.block_version) : ap.block_version;
          }
          const bEl = blockElById(ap.block_id);
          if (bEl && typeof ap.block_version === 'number') bEl.dataset.blockVersion = ap.block_version;
        }
        offlineSince = 0;
        hideStatusBanner();
        hideConflictCard();
        setVersionPill(pendingOps.length ? 'saving' : 'synced');
        saveTransientRetry();
      } catch (err) {
        const st = err instanceof ApiError ? err.status : 0;
        if (st === 409) {
          if ((err.body?.type || '').includes('lease')) {
            showDraftReload('Block locked by another editor — draft saved.', batch);
            applySnapshot(await get(snapUrl()).catch(() => null), true);
          } else { setVersionPill('conflict'); showConflictCard(batch); }
        } else if (st === 401 || st === 403) {
          revokedReadOnly = true; applyEditableControls(false);
          showDraftReload('Session or permissions changed — draft saved.', batch);
        } else if (st === 422) {
          setVersionPill('error');
          const msg = err.message || 'Invalid edit rejected';
          showDraftReload(`${msg} — reverted to saved version.`, batch);
          announce(msg);
          applySnapshot(await get(snapUrl()).catch(() => null), false);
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
        if (pendingOps.length && navigator.onLine && !conflictBatch.length && (!offlineSince || Date.now() - offlineSince < 300000)) flushTimer = setTimeout(flushOps, flushOk && nextNeed > 0 ? 30 : 1500);
        else if (!pendingOps.length && !skipBlockId) {
          const bid = document.activeElement?.closest?.('.block-editable')?.closest?.('[data-block-id]')?.dataset?.blockId;
          if (bid && bid !== leasedBlockId && blockMap.has(bid)) acquireLease(bid);
          else if (!bid && leasedBlockId) releaseLease();
        }
      }
    })();
    return (flushPromise = run);
  }

  const hasPendingLife = (id) => pendingOps.some((o) => o.client_block_id === id || o.into_id === id || ((o.op === 'restore' || o.op === 'delete') && o.block_id === id));
  const dropLease = (id) => del(`${pageUrl}/leases/${enc(id)}?field=text&conn_id=${enc(connId)}`, { keepalive: true }).catch(() => {});
  const leasePost = (id) => post(`${pageUrl}/leases`, { block_id: id, field: 'text', conn_id: connId });

  async function acquireLease(blockId) {
    if (!canEdit || !blockId || leasedBlockId === blockId) return true;
    if (acquiringBlockId === blockId && acquirePromise) return acquirePromise;
    acquiringBlockId = blockId;
    const p = (async () => {
      await releaseLease();
      if (flushing || pendingOps.length) await flushOps(blockId);
      if (acquiringBlockId !== blockId || !blockMap.has(blockId) || hasPendingLife(blockId)) return false;
      try {
        const res = await leasePost(blockId);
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
        leaseHeartbeat = setInterval(() => { if (leasedBlockId) leasePost(leasedBlockId).catch(() => {}); }, 5000);
        resetLeaseIdle();
        if (pendingOps.length && !flushing && !flushTimer) flushTimer = setTimeout(flushOps, 1500);
        return !!res;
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
    clearLeaseTimers();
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

  function syncListBlock(blockEl, nextProps, recordUndo = true, coalesce = true) {
    const id = bid(blockEl), mod = blockMap.get(id);
    if (!id || !mod) return;
    const before = makeListProps(mod.type, normalizeListItems(mod.type, mod.props), mod.props?.start), after = cloneProps(nextProps);
    if (JSON.stringify(before) === JSON.stringify(after)) return;
    mod.props = after;
    if (recordUndo) pushUndo({ kind: 'list-items', blockId: id, before, after, coalesce });
    queueOp({ op: 'update_props', block_id: id, patch: after });
  }

  function syncBlockTextModel(blockEl, recordUndo = true) {
    const id = bid(blockEl), ed = editableEl(blockEl), mod = blockMap.get(id);
    if (!id || !ed || !mod) return;
    if (isListType(mod.type)) { syncListBlock(blockEl, readListPropsFromDOM(blockEl, mod.type, mod.props), recordUndo, true); return; }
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
  const resolveAfterId = (id) => id ? (bid(blockElById(id)?.closest?.('[data-depth="0"]')) || id) : (bid(blocksContainer.lastElementChild) || null);

  function ensureEditableBelow(blockEl, shouldFocus = true, fresh = true) {
    if (!blockEl || !canEdit) return null;
    const next = blockEl.nextElementSibling, nextEd = bid(next) && editableEl(next);
    const canReuse = nextEd && (!fresh || (btype(next) === 'paragraph' && spansLength(readSpansFromDOM(nextEd)) === 0));
    if (canReuse) { if (shouldFocus) { focusElement(nextEd); setCaretOffset(nextEd, 0); } return next; }
    return insertNewBlock('paragraph', bid(blockEl), null, { silent: true, focus: shouldFocus });
  }

  function insertNewBlock(kind, afterId = null, customProps = null, opts = {}) {
    if (!canEdit) return null;
    const def = !customProps && resolveBlockDefault(kind);
    const type = def ? def.type : kind;
    const props = customProps || (def ? def.props : { text: [] });
    const isPrepend = afterId === '__start__';
    const exactAfterId = isPrepend || afterId === false ? null : resolveAfterId(afterId);
    const newId = uuidv7();
    $('#page-empty-hint', blocksContainer)?.remove();

    const dom = createLocalBlockDOM(newId, type, props, 0);
    const afterEl = exactAfterId ? blockElById(exactAfterId) : null;
    if (isPrepend && blocksContainer.firstElementChild) blocksContainer.insertBefore(dom, blocksContainer.firstElementChild);
    else if (afterEl?.parentElement) afterEl.parentElement.insertBefore(dom, afterEl.nextSibling);
    else blocksContainer.append(dom);
    registerBlock(newId, type, props);
    pushUndo({ kind: 'insert', blockId: newId, afterId: exactAfterId, type, props });
    queueOp({ op: 'insert', client_block_id: newId, after_id: exactAfterId, type, props, ...(exactAfterId ? {} : { prepend: isPrepend }) });

    const shouldFocus = opts.focus !== false;
    const isPlug = !!$('.doc-plugin', dom);
    if (isPlug) mountPluginEl(dom, type, props);
    if (shouldFocus && focusEditable(dom)) {}
    else if (isPlug) { if (getManifest(type)?.trailing_paragraph !== false) ensureEditableBelow(dom, false); }
    else if (type === 'database') ensureEditableBelow(dom, false);
    else if (getBlock(type)?.trailingParagraph) ensureEditableBelow(dom, shouldFocus);
    if (!opts.silent) showToast(`Inserted ${type} block`);
    return dom;
  }

  const mountBlock = (dom, parentId, afterId) => mountBlockDOM(blocksContainer, dom, parentId, afterId);
  const batchCtx = () => ({ container: blocksContainer, blockMap, canEdit, pageId, uuid: uuidv7, queueOp, ensureBelow: ensureEditableBelow, mountPlugin: mountPluginEl });
  const insertBlocksBatch = (blocks, baseLoc) => insertBlocksBatchDOM(blocks, baseLoc, batchCtx());

  function convertBlock(blockEl, targetType, extraProps = {}, recordUndo = true) {
    const id = blockEl.dataset.blockId, mod = blockMap.get(id);
    if (!id || !mod) return;
    const prevType = mod.type, prevProps = cloneProps(mod.props), ed = editableEl(blockEl);
    const spans = ed ? readSpansFromDOM(ed) : (mod.props?.text || []);
    const { nextProps, opProps } = buildConvertedProps(prevType, prevProps, targetType, extraProps, spans, blockEl);
    unmountBlockInstance(blockEl);
    const nextDom = createLocalBlockDOM(id, targetType, nextProps, mod.depth || 0);
    blockEl.replaceWith(nextDom);
    Object.assign(mod, { type: targetType, props: nextProps });
    if (recordUndo) pushUndo({ kind: 'convert', blockId: id, before: { type: prevType, props: prevProps }, after: { type: targetType, props: nextProps } });
    queueOp({ op: 'convert', block_id: id, type: targetType, props: opProps });
    if ($('.doc-plugin', nextDom)) mountPluginEl(nextDom, targetType, nextProps);
    const nextEd = editableEl(nextDom);
    if (nextEd) { focusElement(nextEd); setCaretOffset(nextEd, spansLength(isListType(targetType) ? (nextProps.items?.[0]?.text || []) : (nextProps.text || []))); }
  }

  const tryMarkdownRule = (blockEl) => commitMarkdownRule(blockEl, syncBlockTextModel, convertBlock, (b) => insertNewBlock('divider', removeEmptyTriggerBlock(b)));

  const filterSlashMenu = (q) => { slashActiveIdx = filterSlashItems(slashPopover, q, slashTargetBlockId ? blockElById(slashTargetBlockId) : null); };

  function openSlashMenu(blockId = null, startOffset = 0) {
    if (!slashPopover) return;
    slashTargetBlockId = blockId;
    slashStartOffset = startOffset;
    slashPopover.hidden = false;
    aria(slashTrigger, 'expanded', true);
    filterSlashMenu('');
    positionPopover(slashPopover, blockId ? blockElById(blockId) : slashTrigger, !blockId);
  }

  function closeSlashMenu() {
    if (!slashPopover || slashPopover.hidden) return;
    slashPopover.hidden = true;
    aria(slashTrigger, 'expanded', false);
    if (slashTargetBlockId) editableEl(blockElById(slashTargetBlockId))?.removeAttribute('aria-activedescendant');
    slashTargetBlockId = null;
    slashStartOffset = 0;
  }

  const stripSlashQuery = (tEl, syncEmpty = false) => stripSlashQueryDOM(tEl, slashStartOffset, blockMap, syncEmpty, queueOp);

  function removeEmptyTriggerBlock(tEl) {
    const prevId = tEl.previousElementSibling?.dataset?.blockId || '__start__', tid = tEl.dataset.blockId;
    if (leasedBlockId === tid) { leasedBlockId = null; leasedLeaseId = ''; }
    removeBlock(tEl, tid);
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
    const insertDb = async (cid, vid = '') => {
      const dom = insertNewBlock('database', canReplace ? removeEmptyTriggerBlock(tEl) : afterId, { collection_id: cid, view_id: vid });
      if (dom) await mountInlineDatabase($('.block-content', dom), cid, vid, pageId);
      return dom;
    };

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
        showPicker(tEl || slashTrigger, list, (c) => [c.name || 'Database'], (c) => insertDb(c.id, c.default_view_id || ''), !tEl);
      } catch (err) { fail(err); }
      return;
    }
    if (kind === 'database') {
      try {
        const res = await post('/api/v1/pages', { workspace_id: bootstrap.workspace_id, title: 'Untitled Database', kind: 'collection', template: 'blank' });
        const collId = res?.collection?.id || res?.collection_id;
        if (!collId) throw new Error('missing collection');
        const dom = await insertDb(collId, res?.collection?.default_view_id || '');
        if (dom) focusElement($('[data-db-add-row], .db-cell-editable', dom));
      } catch (err) { fail(err); }
      return;
    }
    const man = getManifest(kind);
    if (man) {
      const def = await loadBlock(man.type);
      const initProps = def?.defaultProps ? def.defaultProps() : {};
      insertNewBlock(man.type, canReplace ? removeEmptyTriggerBlock(tEl) : afterId, initProps);
      return;
    }
    const spec = kind !== 'table' && kind !== 'divider' && resolveBlockDefault(kind);
    if (tEl && wasEmpty && tEl.dataset.blockType === 'paragraph' && spec) convertBlock(tEl, spec.type, spec.props);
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
    const bEl = mentionTargetBlockId && blockElById(mentionTargetBlockId), startOff = mentionStartOffset;
    closeMentionMenu();
    commitMentionDOM(itemBtn, bEl, startOff, syncBlockTextModel);
  }

  function stepAdjacentBlock(blockEl, dir) {
    return stepBlockFocus(blocksContainer, blockEl, dir, canEdit && !editableEl(blockEl) ? (lastEl) => ensureEditableBelow(lastEl, true) : null);
  }

  const blockLoc = (bEl) => ({ parentId: bid(bEl.parentElement?.closest?.('[data-block-id]')) || null, afterId: bid(bEl.previousElementSibling) || null });

  function shiftDepth(blockEl, ed, delta, recordUndo = true) {
    const depth = Number(blockEl.dataset.depth || 0), next = depth + delta;
    if (delta > 0) {
      if (depth >= 4) { showToast('Maximum nesting depth is 5 levels'); return false; }
      const prev = blockEl.previousElementSibling;
      if (!bid(prev)) return false;
      mountBlock(blockEl, bid(prev), null);
    } else {
      const parentBlock = depth > 0 ? blockEl.parentElement?.closest('[data-block-id]') : null;
      if (!parentBlock?.parentElement) return false;
      parentBlock.parentElement.insertBefore(blockEl, parentBlock.nextSibling);
    }
    blockEl.dataset.depth = next;
    const id = bid(blockEl), mod = blockMap.get(id);
    if (mod) mod.depth = next;
    if (recordUndo) pushUndo({ kind: 'indent', blockId: id, delta });
    queueOp({ op: delta > 0 ? 'indent' : 'outdent', block_id: id });
    if (ed) focusElement(ed);
    return true;
  }

  const handleFileInsert = (file, afterId, replaceId = null) => insertFileOrPlugin(file, afterId, replaceId, {
    pageId,
    insertClaimed: (claimed, aId, rId) => {
      const replEl = rId && blockElById(rId);
      const useAfter = replEl && !spansLength(readSpansFromDOM(editableEl(replEl) || replEl)) ? removeEmptyTriggerBlock(replEl) : aId;
      const res = insertBlocksBatch(claimed, { parentId: null, afterId: useAfter, depth: 0 });
      pushUndo({ kind: 'batch-insert', items: res.items });
      return res.lastDom;
    },
    uploadFallback: (f, aId, rId) => uploadAndInsertMedia(f, null, aId, rId),
  });

  async function uploadAndInsertMedia(file, forcedType, afterId, replaceId = null) {
    try {
      const { kind, props } = await uploadMediaProps(file, forcedType, pageId);
      const replEl = replaceId && blockElById(replaceId);
      return insertNewBlock(kind, replEl && !spansLength(readSpansFromDOM(editableEl(replEl) || replEl)) ? removeEmptyTriggerBlock(replEl) : afterId, props);
    } catch (err) { showToast(err.message || 'Upload failed'); return null; }
  }

  const mergeBlocks = (srcEl, intoEl, focusAt) => mergeBlocksDOM(srcEl, intoEl, focusAt, blockMap, removeBlock, queueOp);

  function deleteBlockAndFocus(blockEl, preferDir = -1) {
    const id = bid(blockEl), mod = id && blockMap.get(id);
    if (!id) return;
    const [prevEl, nextEl] = adjacentSurvivingBlocks(blocksContainer, blockEl);
    if (mod) pushUndo({ kind: 'delete', blockId: id, afterId: bid(blockEl.previousElementSibling) || null, type: mod.type, depth: mod.depth || 0, props: cloneProps(mod.props) });
    removeBlock(blockEl, id);
    focusAfterBlockDelete(blocksContainer, prevEl, nextEl, preferDir);
  }

  const syncTableBlock = (blockEl, bumpRowIdx = -1) => syncTableBlockDOM(blockEl, blockMap.get(bid(blockEl)), bumpRowIdx, patchBlock);

  const syncImageMeta = (blockEl) => syncImageMetaDOM(blockEl, blockMap.get(bid(blockEl)), patchBlock);

  const onRoot = (ev, fn) => root.addEventListener(ev, fn), onDoc = (ev, fn) => document.addEventListener(ev, fn), clrDrop = () => $$('.is-drop-before,.is-drop-after', root).forEach((n) => n.classList.remove('is-drop-before', 'is-drop-after'));
  const commitLink = (url) => {
    const { ed, start, end } = pendingLink;
    if (applyLinkToRange(ed, start, end, url, (bEl) => syncBlockTextModel(bEl, true))) closeLinkPopover(false);
  };
  const emitMove = (bEl, before) => {
    const after = blockLoc(bEl), id = bid(bEl);
    pushUndo({ kind: 'move', blockId: id, before, after });
    queueOp({ op: 'move', block_id: id, parent_id: after.parentId, after_id: after.afterId });
  };

  onRoot('focusin', (e) => {
    if (isPluginElement(e.target)) return;
    const blockEl = hit(e, '[data-block-id]');
    if (!blockEl || !e.target.closest('.block-editable')) return;
    if (blockEl.dataset.blockType === 'code') {
      const ed = editableEl(blockEl);
      if (ed && ed.children.length) ed.textContent = ed.textContent || '';
    }
    blockEl.dataset.editorState = 'warm';
    const id = bid(blockEl);
    if (hasPendingLife(id) || pendingOps.some((o) => o.block_id === leasedBlockId)) return;
    acquireLease(id);
  });

  onRoot('focusout', (e) => {
    if (isPluginElement(e.target)) return;
    const blockEl = hit(e, '[data-block-id]');
    if (!blockEl || blockEl.dataset.rebuilding || (e.relatedTarget && (blockEl.contains(e.relatedTarget) || slashPopover?.contains(e.relatedTarget)))) return;
    const cell = hit(e, '.table-cell-editable');
    if (cell) syncTableBlock(blockEl, Number(cell.dataset.cellRow ?? -1));
    else if (hit(e, '[data-image-caption], [data-image-alt]')) syncImageMeta(blockEl);
    else if (hit(e, '[data-code-caption]')) syncCodeCaption(blockEl);
    else {
      syncBlockTextModel(blockEl, true);
      if (blockEl.dataset.blockType === 'code') highlightCodeEl(editableEl(blockEl));
      if (leasedBlockId === bid(blockEl) && !blocksContainer.contains(e.relatedTarget)) {
        setTimeout(() => { if (leasedBlockId === bid(blockEl) && !blocksContainer.contains(document.activeElement) && !flushing && !pendingOps.length) releaseLease(); }, 150);
      }
    }
  });

  onRoot('compositionstart', (e) => { const ed = hit(e, '.block-editable'); if (ed) ed.dataset.composing = 'true'; });
  onRoot('compositionend', (e) => {
    const ed = hit(e, '.block-editable'), blockEl = ed?.closest('[data-block-id]');
    if (!ed || !blockEl) return;
    delete ed.dataset.composing;
    syncBlockTextModel(blockEl, true);
  });

  onRoot('beforeinput', (e) => {
    if (isPluginElement(e.target)) return;
    if (!canEdit) { e.preventDefault(); return; }
    const ed = hit(e, '.block-editable');
    if (!ed || e.isComposing || ed.dataset.composing === 'true') return;
    const fmts = { formatBold: 'b', formatItalic: 'i', formatUnderline: 'u' };
    if (e.inputType === 'historyUndo' || e.inputType === 'historyRedo') { e.preventDefault(); runUndo(e.inputType === 'historyRedo'); }
    else if (fmts[e.inputType]) { e.preventDefault(); applyToolbarFormat(fmts[e.inputType]); }
  });

  onRoot('input', (e) => {
    if (isPluginElement(e.target)) return;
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
      if (!slashPopover || slashPopover.hidden || slashTargetBlockId !== bid(blockEl)) openSlashMenu(bid(blockEl), startOff);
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

  const isOuterBlocked = (t) => !!(selectedBlocks.size ? t?.closest?.(OUTER_SEL) : isForeignInput(t));
  onDoc('copy', (e) => { if (!isOuterBlocked(e.target) && copyBlocks(e.clipboardData, false)) e.preventDefault(); });
  onDoc('cut', (e) => { if (!isOuterBlocked(e.target) && copyBlocks(e.clipboardData, true)) e.preventDefault(); });

  onDoc('paste', async (e) => {
    if (!canEdit) return;
    if (selectedBlocks.size ? e.target?.closest?.(OUTER_SEL) : (isForeignInput(e.target) || !root.contains(e.target))) return;
    const dt = e.clipboardData, blockEl = hit(e, '[data-block-id]');
    const files = dt?.files?.length ? [...dt.files] : [...(dt?.items || [])].filter((i) => i.kind === 'file').map((i) => i.getAsFile()).filter(Boolean);
    if (files.length) {
      e.preventDefault();
      let afterId = bid(blockEl) || null, replId = blockEl?.dataset?.blockType === 'paragraph' ? afterId : null;
      for (const f of files) { const ins = await handleFileInsert(f, afterId, replId); if (bid(ins)) afterId = bid(ins); replId = null; }
      return;
    }
    const clip = { plain: dt?.getData('text/plain') || '', html: dt?.getData('text/html') || '' };
    const ed = hit(e, '.block-editable');
    if (clip.plain || clip.html || (ed && blockEl)) e.preventDefault();
    const parsed = await parseClipboardBlocks(clip, bootstrap.workspace_id, pasteHelpers);
    const asBlocks = parsed.blocks.length ? parsed.blocks : (clip.plain ? [{ type: 'paragraph', depth: 0, props: { text: [{ t: 'text', v: clip.plain }] } }] : []);
    const commit = (blks, loc, del = [], trimmed = null) => {
      const res = insertBlocksBatch(blks, loc);
      pushUndo(del.length || trimmed ? { kind: 'batch-replace', deleted: del, inserted: res.items, ...(trimmed ? { trimmed } : {}) } : { kind: 'batch-insert', items: res.items });
      return res;
    };
    const trimEd = (id, edEl, before, left) => {
      renderSpansToElement(edEl, left);
      const m = blockMap.get(id); if (m) m.props = { ...m.props, text: left };
      queueOp({ op: 'update_text', block_id: id, text: left });
      return { blockId: id, before, after: left };
    };
    if (selectedBlocks.size) {
      if (!asBlocks.length) return;
      const ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n))), firstLoc = blockLoc(ordered[0]);
      const deleted = ordered.map(snapshotBlockItem), baseD = Number(ordered[0].dataset.depth || 0);
      for (const bEl of [...ordered].reverse()) removeBlock(bEl);
      clearSel();
      const res = commit(asBlocks, { parentId: firstLoc.parentId, afterId: firstLoc.afterId || '__start__', depth: baseD }, deleted);
      announce(`Pasted ${res.items.length} ${res.items.length === 1 ? 'block' : 'blocks'}`);
      return;
    }
    if (ed && blockEl) {
      if (btype(blockEl) !== 'code' && parsed.blocks.length) {
        const spans = readSpansFromDOM(ed), totalLen = spansLength(spans);
        const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
        const isEmpty = btype(blockEl) === 'paragraph' && !totalLen, isAll = totalLen > 0 && !start && end >= totalLen;
        if (parsed.blocks.length > 1 || parsed.blocks[0].type !== 'paragraph' || (parsed.isMetis && (isEmpty || isAll))) {
          const loc = blockLoc(blockEl), baseD = Number(blockEl.dataset.depth || 0), id = bid(blockEl);
          if (isListType(btype(blockEl))) commit(parsed.blocks, { parentId: loc.parentId, afterId: id, depth: baseD });
          else if (isEmpty || isAll) { const del = [snapshotBlockItem(blockEl)]; removeBlock(blockEl, id); commit(parsed.blocks, { parentId: loc.parentId, afterId: loc.afterId || '__start__', depth: baseD }, del); }
          else if (!start && !end) commit(parsed.blocks, { parentId: loc.parentId, afterId: loc.afterId || '__start__', depth: baseD });
          else if (end >= totalLen) commit(parsed.blocks, { parentId: loc.parentId, afterId: id, depth: baseD }, [], start < end ? trimEd(id, ed, spans, sliceSpans(spans, start, end)[0]) : null);
          else { const [left, , right] = sliceSpans(spans, start, end); commit([...parsed.blocks, { type: 'paragraph', depth: 0, props: { text: right } }], { parentId: loc.parentId, afterId: id, depth: baseD }, [], trimEd(id, ed, spans, left)); }
          return;
        }
      }
      if (applyPasteToEditable(ed, clip)) syncBlockTextModel(blockEl, true);
      return;
    }
    if (!asBlocks.length) return;
    const loc = blockEl ? { parentId: blockLoc(blockEl).parentId, afterId: bid(blockEl), depth: Number(blockEl.dataset.depth || 0) } : { parentId: null, afterId: bid(blocksContainer.lastElementChild) || null, depth: 0 };
    commit(asBlocks, loc);
  });

  onDoc('keydown', (e) => {
    if (isOuterBlocked(e.target)) return;
    const mod = e.metaKey || e.ctrlKey, key = e.key.toLowerCase(), ed = hit(e, '.block-editable');
    if (selectedBlocks.size > 0) {
      if (e.key === 'Escape') { e.preventDefault(); clearSel(); return; }
      if (canEdit && (e.key === 'Backspace' || e.key === 'Delete')) { e.preventDefault(); deleteSelectedBlocks(); return; }
      if (mod && (key === 'c' || (key === 'x' && canEdit))) { e.preventDefault(); copyBlocks(null, key === 'x'); return; }
      if (e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown' || e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
        e.preventDefault();
        const all = allBlockIds(), cur = all.indexOf(selectFocusId), nxt = cur + (e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 1);
        if (nxt >= 0 && nxt < all.length) selectRange(selectAnchorId || all[cur], all[nxt]);
        return;
      }
      if (!mod && !e.shiftKey && e.key.length === 1) clearSel();
    } else if (canEdit && (e.key === 'Backspace' || e.key === 'Delete')) {
      const nat = getNativeCrossBlocks(blocksContainer, blockMap);
      if (nat) { e.preventDefault(); applySelSet(new Set(nat.ordered.map(bid))); deleteSelectedBlocks(); return; }
    }
    if (mod && key === 'a' && (ed || (!e.target?.isContentEditable && (root.contains(e.target) || e.target === document.body)))) {
      const len = ed ? (ed.textContent || '').length : 0, c = ed && getCaretOffset(ed);
      if (!ed || !len || (c && Math.abs(c.focus - c.anchor) >= len)) {
        const all = allBlockIds();
        if (all.length) { e.preventDefault(); selectAnchorId = all[0]; selectRange(all[0], all[all.length - 1]); return; }
      }
    }
    if (canEdit && mod && key === 'z' && !root.contains(e.target) && e.target === document.body) { e.preventDefault(); runUndo(e.shiftKey); }
  });

  onRoot('keydown', (e) => {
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
    if (selectedBlocks.size) return;
    if (isPluginElement(e.target)) {
      if (mod && e.key.toLowerCase() === 'z' && !hit(e, 'input, textarea, select')) { e.preventDefault(); runUndo(e.shiftKey); }
      return;
    }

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
    if (mod && e.shiftKey && key === 'm') { e.preventDefault(); emit('metis:open-comments'); return; }
    if (mod && key === 'z' && (ed || ((blocksContainer.contains(e.target) || e.target === slashTrigger) && !hit(e, 'input, textarea, select')))) { e.preventDefault(); runUndo(e.shiftKey); return; }
    if (mod && !e.shiftKey && (key === 'b' || key === 'i' || key === 'e')) { e.preventDefault(); applyToolbarFormat(key === 'e' ? 'code' : key); return; }
    if (mod && !e.shiftKey && key === 'k') {
      if (ed && !window.getSelection()?.isCollapsed) { e.preventDefault(); e.stopPropagation(); applyToolbarFormat('link'); }
      return;
    }
    if (e.altKey && e.key === 'F10' && toolbar && !toolbar.hidden) { e.preventDefault(); focusElement($('button', toolbar)); return; }
    if (!blockEl || !ed) return;
    const id = bid(blockEl), bt = btype(blockEl);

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

    const listCtx = {
      canEdit,
      getProps: () => blockMap.get(id)?.props || {},
      commitList: (b, np, col) => syncListBlock(b, np, true, col),
      stepAdjacent: stepAdjacentBlock,
      convertToParagraph: (b) => convertBlock(b, 'paragraph'),
      ensureBelow: ensureEditableBelow,
      insertAfter: (tp, aId, pr) => insertNewBlock(tp, aId, pr, { silent: true, focus: false }),
      insertBeforeParagraph: (b, sp) => insertNewBlock('paragraph', bid(b.previousElementSibling) || '__start__', { text: sp }, { silent: true }),
    };
    if (isListType(bt) && handleListKeydown(e, blockEl, ed, listCtx)) return;

    if (mod && e.key === 'Enter' && bt === 'code') {
      e.preventDefault();
      syncBlockTextModel(blockEl, true);
      ensureEditableBelow(blockEl, true);
      return;
    }

    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      moveBlockSibling(blockEl, e.key === 'ArrowUp' ? -1 : 1);
      return;
    }

    const arrowDir = shouldCrossBlockArrow(e, ed);
    if (arrowDir) {
      if (e.shiftKey) {
        const all = allBlockIds(), idx = all.indexOf(id), nxt = idx + arrowDir;
        if (idx >= 0 && nxt >= 0 && nxt < all.length) { e.preventDefault(); e.stopPropagation(); selectAnchorId = id; selectRange(id, all[nxt]); return; }
      }
      if (stepAdjacentBlock(blockEl, arrowDir)) e.preventDefault();
      return;
    }

    if (e.key === 'Tab') {
      e.preventDefault();
      if (bt === 'code') {
        if (handleCodeTab(e, ed)) syncBlockTextModel(blockEl, true);
        return;
      }
      shiftDepth(blockEl, ed, e.shiftKey ? -1 : 1);
      return;
    }

    if (e.key === 'Enter' && !e.shiftKey && bt !== 'code') {
      e.preventDefault();
      const spans = readSpansFromDOM(ed), totalLen = spansLength(spans);
      if (bt === 'callout' && totalLen === 0) { convertBlock(blockEl, 'paragraph'); return; }
      const { anchor } = getCaretOffset(ed);
      const snapped = snapGraphemeOffset(ed.textContent || '', anchor, -1);
      if (bt === 'callout' && snapped >= totalLen) {
        insertNewBlock('paragraph', id, null, { silent: true });
        return;
      }
      const [left, right] = splitSpansAt(spans, snapped);
      renderSpansToElement(ed, left);
      const modObj = blockMap.get(id);
      if (modObj) modObj.props = { ...modObj.props, text: left };
      const depth = Number(blockEl.dataset.depth || 0);
      const nextType = bt === 'callout' ? bt : 'paragraph';
      const nextProps = nextType === 'callout' ? { icon: modObj?.props?.icon || 'info', tone: modObj?.props?.tone || 'neutral', text: right } : { text: right };
      const newId = uuidv7();
      const dom = createLocalBlockDOM(newId, nextType, nextProps, depth);
      blockEl.parentElement.insertBefore(dom, blockEl.nextSibling);
      registerBlock(newId, nextType, nextProps, depth);
      pushUndo({ kind: 'split', blockId: id, intoId: newId, before: spans, left, nextType, nextProps, depth, offset: snapped });
      queueOp({ op: 'split', block_id: id, offset: snapped, into_id: newId });
      const nextEd = editableEl(dom);
      if (nextEd) { focusElement(nextEd); setCaretOffset(nextEd, 0); }
      return;
    }

    if (e.key === 'Backspace') {
      const { anchor, collapsed } = getCaretOffset(ed);
      if (collapsed && anchor === 0) {
        if (bt !== 'paragraph') { e.preventDefault(); convertBlock(blockEl, 'paragraph'); return; }
        const prev = blockEl.previousElementSibling, isEmpty = !spansLength(readSpansFromDOM(ed));
        const canMerge = bid(prev) && editableEl(prev) && !isListType(btype(prev));
        if (isEmpty && allBlocksInOrder().length > 1) { e.preventDefault(); deleteBlockAndFocus(blockEl, -1); }
        else if (canMerge) { e.preventDefault(); mergeBlocks(blockEl, prev); }
      }
    }

    if (e.key === 'Delete') {
      const { anchor, collapsed } = getCaretOffset(ed), len = spansLength(readSpansFromDOM(ed));
      if (collapsed && anchor >= len) {
        if (!len && (!isListType(bt) || $$('.block-editable', blockEl).length < 2) && allBlocksInOrder().length > 1) { e.preventDefault(); deleteBlockAndFocus(blockEl, 1); return; }
        const next = blockEl.nextElementSibling;
        if (next?.dataset?.blockId && editableEl(next) && !isListType(btype(next))) { e.preventDefault(); mergeBlocks(next, blockEl, anchor); }
      }
    }
  });

  onRoot('change', async (e) => {
    const fileInp = hit(e, '#editor-image-input, #editor-file-input');
    if (fileInp?.files?.length && pendingMedia) {
      const ctx = pendingMedia;
      pendingMedia = null;
      await uploadAndInsertMedia(fileInp.files[0], ctx.type, ctx.afterId, ctx.replaceId);
      return;
    }

    const cb = hit(e, '.todo-checkbox'), blockEl = cb?.closest('[data-block-id]');
    if (!cb || !blockEl || !canEdit) return;
    cb.closest('.todo-item')?.classList.toggle('done', cb.checked);
    syncListBlock(blockEl, readListPropsFromDOM(blockEl, 'todo', blockMap.get(bid(blockEl))?.props), true, false);
  });

  onRoot('click', async (e) => {
    if (suppressClickClear) { suppressClickClear = false; return; }
    if (selectedBlocks.size && !hit(e, '[data-block-menu-trigger]')) clearSel();
    const imgWBtn = hit(e, '[data-image-width]');
    if (imgWBtn && canEdit) {
      const bEl = imgWBtn.closest('[data-block-id]'), w = Number(imgWBtn.dataset.imageWidth || 0), id = bid(bEl);
      if (id && blockMap.has(id) && w > 0) {
        $('img.doc-image', bEl)?.setAttribute('width', w);
        patchBlock(id, { width: w });
      }
      return;
    }
    const calloutIconEl = hit(e, '.callout-icon');
    if (calloutIconEl && canEdit) { e.stopPropagation(); pickCalloutIcon(calloutIconEl.closest('[data-block-id]'), calloutIconEl); return; }
    const tableBtn = hit(e, '[data-table-add-row], [data-table-add-col], [data-table-del-row], [data-table-del-col]');
    if (tableBtn && canEdit) {
      const bEl = tableBtn.closest('[data-block-id]'), id = bid(bEl), mod = id && blockMap.get(id);
      const kind = tableBtn.hasAttribute('data-table-add-row') ? 'row' : tableBtn.hasAttribute('data-table-add-col') ? 'col' : tableBtn.hasAttribute('data-table-del-col') ? 'del-col' : 'del-row';
      if (mod) {
        mod.props = mutateTableStructure(bEl, mod, kind, canEdit);
        queueOp({ op: 'update_props', block_id: id, patch: mod.props });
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
    if (hit(e, '#link-remove-btn') && pendingLink) { commitLink(null); return; }
    if (e.target.id === 'page-empty-hint' || (e.target.classList?.contains('page-canvas') && canEdit)) {
      const last = allBlocksInOrder().pop(), lastEd = last && editableEl(last);
      if (lastEd) { focusElement(lastEd); setCaretOffset(lastEd, spansLength(readSpansFromDOM(lastEd))); }
      else insertNewBlock('paragraph', null, null, { silent: true });
      return;
    }
    const loadMoreBtn = hit(e, '#load-more-blocks');
    if (loadMoreBtn) { if (!(await loadMorePageBlocks(loadMoreBtn, pageId, blockMap, blocksContainer, canEdit, mountPluginEl))) showToast('Unable to load more blocks'); return; }
    const langEl = hit(e, '.code-lang');
    if (langEl && canEdit) { const bEl = langEl.closest('[data-block-id]'); cycleCodeLangDOM(langEl, bEl, bEl && blockMap.get(bid(bEl)), patchBlock); return; }
    const linkPick = hit(e, '[data-link-page-href]');
    if (linkPick && pendingLink) { commitLink(linkPick.dataset.linkPageHref); return; }
    const menuTrigger = hit(e, '[data-block-menu-trigger]');
    if (menuTrigger && blockMenu) { menuTargetBlockId = menuTrigger.dataset.blockMenuTrigger; openBlockMenu(blockMenu, menuTrigger); return; }
    const baction = hit(e, '#block-menu [data-baction]');
    if (baction && menuTargetBlockId) {
      const target = blockElById(menuTargetBlockId), act = baction.dataset.baction;
      blockMenu.hidden = true;
      if (!target) return;
      const tk = act.startsWith('turn-') ? (act === 'turn-heading' ? 'heading-2' : act.slice(5)) : '', spec = tk && resolveBlockDefault(tk);
      if (spec) convertBlock(target, spec.type, spec.props);
      else if (act === 'comment') emit('metis:open-comments', { blockId: menuTargetBlockId });
      else if (act === 'cycle-tone' && target.dataset.blockType === 'callout') cycleCalloutToneDOM(target, blockMap.get(menuTargetBlockId), patchBlock);
      else if (act === 'cycle-icon' && target.dataset.blockType === 'callout') pickCalloutIcon(target);
      else if (act === 'move-up' || act === 'move-down') moveBlockSibling(target, act === 'move-up' ? -1 : 1);
      else if (act === 'duplicate') { const mod = blockMap.get(menuTargetBlockId); if (mod) insertNewBlock(mod.type, menuTargetBlockId, cloneProps(mod.props)); }
      else if (act === 'copy-link') copyText(`${location.origin}${location.pathname}#b-${menuTargetBlockId}`).then((ok) => ok && showToast('Block link copied'));
      else if (act === 'delete') { deleteBlockAndFocus(target); announce('Block deleted'); }
    }
  });

  onRoot('pointerdown', (e) => {
    if (isPluginElement(e.target) && !e.shiftKey) {
      const bEl = hit(e, '.block[data-block-id]');
      if (bEl?.draggable) {
        bEl.draggable = false;
        const restore = () => { bEl.draggable = true; };
        window.addEventListener('pointerup', restore, { once: true, capture: true });
        window.addEventListener('pointercancel', restore, { once: true, capture: true });
      }
      return;
    }
    const h = canEdit && hit(e, '[data-img-resize]');
    if (h && startImageResize(e, h.closest('[data-block-id]'), patchBlock)) return;
    startPointerBlockSelect(e, blocksContainer, {
      getAnchor: () => selectAnchorId,
      hasSel: () => selectedBlocks.size > 0,
      setDragging: (v) => { dragSelecting = v; },
      select: (a, b, done) => { selectAnchorId = a; selectRange(a, b); if (done) { suppressClickClear = true; announce(`${selectedBlocks.size} blocks selected`); } },
      onDone: () => { suppressClickClear = true; setTimeout(() => { suppressClickClear = false; }, 0); announce(`${selectedBlocks.size} blocks selected`); },
    });
  });

  onRoot('dragstart', (e) => {
    if (dragSelecting) { e.preventDefault(); return; }
    const bEl = hit(e, '[data-block-id]');
    if (bEl && canEdit) { dragBlockId = bid(bEl); e.dataTransfer?.setData('text/plain', dragBlockId); }
  });
  onRoot('dragend', () => { dragBlockId = null; clrDrop(); });
  bindLinkPageSearch(linkPopover, bootstrap);
  onRoot('submit', (e) => {
    if (e.target.id !== 'link-popover' || !pendingLink) return;
    e.preventDefault();
    commitLink($('#link-url-input', linkPopover)?.value || '');
  });
  onRoot('dragover', (e) => {
    if (!dragBlockId && e.dataTransfer?.types?.includes('Files') && canEdit) { e.preventDefault(); return; }
    const bEl = dragBlockId && hit(e, '[data-block-id]');
    if (!bEl || bid(bEl) === dragBlockId) return;
    e.preventDefault();
    const r = bEl.getBoundingClientRect(), before = e.clientY < r.top + r.height / 2;
    bEl.classList.toggle('is-drop-before', before);
    bEl.classList.toggle('is-drop-after', !before);
  });
  onRoot('drop', async (e) => {
    if (!dragBlockId && e.dataTransfer?.files?.length && canEdit) {
      e.preventDefault();
      let afterId = bid(hit(e, '[data-block-id]')) || null;
      for (const f of [...e.dataTransfer.files]) {
        const ins = await handleFileInsert(f, afterId);
        if (bid(ins)) afterId = bid(ins);
      }
      return;
    }
    if (!dragBlockId) return;
    const target = hit(e, '[data-block-id]'), dragged = blockElById(dragBlockId);
    clrDrop();
    dragBlockId = null;
    if (!target || !dragged || target === dragged || dragged.contains(target)) return;
    e.preventDefault();
    const before = blockLoc(dragged), r = target.getBoundingClientRect();
    target.parentElement.insertBefore(dragged, e.clientY < r.top + r.height / 2 ? target : target.nextSibling);
    emitMove(dragged, before);
  });
  const moveBlockSibling = (blockEl, dir) => moveBlockSiblingDOM(blockEl, dir, blockLoc, emitMove);

  const placeBlockAt = (bEl, loc) => placeBlockAtDOM(blocksContainer, bEl, loc, blockMap, queueOp);

  const restoreBlockItems = (list) => restoreBlockItemsDOM(list, batchCtx());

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
    } else if ((item.kind === 'plugin-props' || item.kind === 'list-items') && bEl && mod && target) {
      mod.props = cloneProps(target);
      updateBlockInstance(bEl, mod.props, { readOnly: !isEditableNow() });
      queueOp({ op: 'update_props', block_id: item.blockId, patch: mod.props });
    } else if (item.kind === 'convert' && bEl && target) {
      convertBlock(bEl, target.type, target.props, false);
    } else if (item.kind === 'indent' && bEl) {
      shiftDepth(bEl, ed, isRedo ? item.delta : -item.delta, false);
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
        registerBlock(item.intoId, item.nextType, item.nextProps, item.depth);
        queueOp({ op: 'split', block_id: item.blockId, offset: item.offset, into_id: item.intoId });
        focusElement(editableEl(dom));
      }
    } else if (item.kind === 'batch-replace') {
      const rem = isRedo ? item.deleted : item.inserted, add = isRedo ? item.inserted : item.deleted;
      for (const it of [...rem].reverse()) removeBlock(blockElById(it.blockId), it.blockId);
      if (item.trimmed) {
        const tb = blockElById(item.trimmed.blockId), ted = tb && editableEl(tb), tm = blockMap.get(item.trimmed.blockId);
        const sp = isRedo ? item.trimmed.after : item.trimmed.before;
        if (ted && tm) { renderSpansToElement(ted, sp); tm.props = { ...tm.props, text: sp }; queueOp({ op: 'update_text', block_id: item.trimmed.blockId, text: sp }); }
      }
      const lastDom = restoreBlockItems(add);
      if (lastDom) focusElement(editableEl(lastDom));
    } else if (item.kind === 'batch-delete' || item.kind === 'batch-insert' || item.kind === 'insert' || item.kind === 'delete') {
      const list = item.items || [item], isIns = item.kind === 'insert' || item.kind === 'batch-insert';
      if (isIns ? !isRedo : isRedo) {
        for (const it of [...list].reverse()) removeBlock(blockElById(it.blockId), it.blockId);
      } else {
        const lastDom = restoreBlockItems(list);
        if (item.kind !== 'batch-delete' && lastDom) focusElement(editableEl(lastDom));
      }
    }
  }

  $('.page-canvas-wrap')?.addEventListener('scroll', () => { if (toolbar) toolbar.hidden = true; }, { passive: true });

  onDoc('selectionchange', () => { clearTimeout(toolbarTimer); toolbarTimer = setTimeout(updateToolbar, 200); });
  onDoc('visibilitychange', () => { if (document.visibilityState === 'hidden') { flushOps(); releaseLease(); } });
  onDoc('metis:focus-first-block', () => {
    const first = allBlocksInOrder()[0];
    if (!first) insertNewBlock('paragraph', false);
    else focusEditable(first);
  });
  onDoc('metis:title-saving', (e) => {
    if (e.detail?.pageId === pageId && e.detail?.promise) titleSavePromise = e.detail.promise.finally(() => { if (titleSavePromise === e.detail.promise) titleSavePromise = null; });
  });
  onDoc('metis:page-version', (e) => {
    if (e.detail?.pageId === pageId && typeof e.detail?.version === 'number') {
      pageVersion = Math.max(pageVersion, e.detail.version);
      if (versionPill) versionPill.dataset.pageVersion = pageVersion;
      if (blocksContainer) blocksContainer.dataset.pageVersion = pageVersion;
    }
  });
  onDoc('metis:db-view-change', (e) => {
    const det = e.detail || {};
    if (det.blockId && det.viewId) patchBlock(det.blockId, { view_id: det.viewId });
  });
  onDoc('metis:db-exit', (e) => { const bEl = e.detail?.blockId ? blockElById(e.detail.blockId) : null; if (bEl && e.detail?.dir) stepAdjacentBlock(bEl, e.detail.dir); });
  window.addEventListener('pagehide', () => {
    const csrf = getCSRFToken(), hdr = csrf ? { 'X-CSRF-Token': csrf } : {};
    const keep = (u, method, headers, body) => fetch(u, { method, headers, body, credentials: 'same-origin', keepalive: true }).catch(() => {});
    if (pendingOps.length && navigator.onLine) keep(`${pageUrl}/ops`, 'POST', { ...hdr, 'Content-Type': 'application/json', 'Idempotency-Key': uuidv7() }, JSON.stringify({ base_version: pageVersion, atomic: true, client_id: connId, ops: pendingOps.splice(0, 100) }));
    if (leasedBlockId) keep(`${pageUrl}/leases/${enc(leasedBlockId)}?field=text&conn_id=${enc(connId)}`, 'DELETE', hdr);
  });
  window.addEventListener('offline', setOfflineReadOnly);
  window.addEventListener('online', () => { offlineSince = 0; hideStatusBanner(); applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); flushOps(); });
  onDoc('metis:acl-changed', (e) => {
    const f = e.detail;
    if (f?.revoked || f?.page_id === pageId) { revokedReadOnly = !!f?.revoked; applyEditableControls(isEditableNow()); showReloadBanner('Permissions updated.'); }
  });
  subscribeRealtime([`page:${pageId}`], async (frame) => {
    if (frame.type === 'lease' && frame.block_id && frame.holder?.id !== bootstrap.user_id) { renderRemoteLease(frame.block_id, frame.holder, frame.state === 'granted'); return; }
    if (frame.type !== 'inv' && frame.type !== 'resync') return;
    if (frame.type === 'inv' && (frame.origin_conn === connId || (frame.version && frame.version <= pageVersion))) return;
    const stale = () => flushing || pendingOps.length;
    if (stale() || $('[data-composing="true"]', root) || (frame.type === 'inv' && (frame.version || 0) - pageVersion > 50)) { savePageDraft(pageId, pendingOps); showReloadBanner(); return; }
    try {
      const snap = await get(snapUrl(frame.type === 'resync' ? 0 : pageVersion));
      if (stale()) { savePageDraft(pageId, pendingOps); showReloadBanner(); return; }
      await applySnapshot(snap, true);
    } catch { showReloadBanner(); }
  });
  onRealtimeStatus((st) => { if (st === 'offline' && !navigator.onLine) setOfflineReadOnly(); });
  $$('.code-block pre code', blocksContainer).forEach(highlightCodeEl);
  for (const bEl of allBlocksInOrder()) if ($('.doc-plugin', bEl)) mountPluginEl(bEl, btype(bEl), blockMap.get(bid(bEl))?.props || {});
  observePluginTheme(blocksContainer, blockMap, isEditableNow);
  const restoredOps = loadRetryOps(pageId);
  if (restoredOps.length) { pendingOps.push(...restoredOps); if (navigator.onLine) flushOps(); }
  if (!navigator.onLine) setOfflineReadOnly();
  else { applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); }
  onDoc('click', (e) => {
    if (blockMenu && !blockMenu.hidden && !blockMenu.contains(e.target) && !hit(e, '[data-block-menu-trigger]')) blockMenu.hidden = true;
    if (slashPopover && !slashPopover.hidden && !slashPopover.contains(e.target) && !hit(e, '#slash-trigger')) closeSlashMenu();
    if (mentionPopover && !mentionPopover.hidden && !mentionPopover.contains(e.target)) closeMentionMenu();
    if (linkPopover && !linkPopover.hidden && !linkPopover.contains(e.target) && !hit(e, '#format-toolbar')) closeLinkPopover(false);
  });
}

initEditor();
