// Metis D2 Block Editor Island — lean hot path with lazy clipboard, menus, find, and math modules.

import { del, errMsg, get, post, uuidv7 } from '../js/api.js';
import { getBlock, getManifest, isPluginElement, registerManifests, resolveBlockDefault } from '../js/block-registry.js';
import { highlightCodeEl, isListType, ownContent, readListPropsFromDOM, registerCoreBlocks, syncBlockVisualAttrs } from '../js/core-blocks.js';
import { $, $$, aria, clearChildren, emit, enc, focusElement, hit, readBootstrap } from '../js/dom.js';
import { adjacentSurvivingBlocks, applyEditableControlsDOM, applyInlineMarkdownOnType, buildConvertedProps, commitMarkdownRule, createBlockDOM, createRemoteLeaseManager, decorateColumnResizers, flushPagehideKeepalive, focusAfterBlockDelete, handleCodeTab, handleListKeydown, handleTableCellKeydown, insertBlocksBatchDOM, insertFileOrPlugin, mergeBlocksDOM, mountBlockDOM, mountEditorPlugin, mountInlineDatabase, moveBlockSiblingDOM, mutateTableStructure, nextBlockSibling, observePluginTheme, openSelectionComment, prevBlockSibling, prunePendingForDelete, reconcileSnapshotBlocks, refreshTOCs, renderBlockPresence, runEditorUndo, shiftDepthDOM, shouldCrossBlockArrow, showDraftBanner, startImageResize, stepBlockFocus, syncBlockDOM, syncCodeCaptionDOM, syncImageMetaDOM, syncTableBlockDOM, unmountSubtree, updateFloatingToolbar, uploadMediaProps, uploadPluginBlob } from '../js/editor-blocks.js';
import { getTabConnId, loadRetryOps, onRealtimeStatus, savePageDraft, saveRetryOps, setPresenceBlock, subscribeRealtime } from '../js/realtime.js';
import { applyColorToRange, applyFormatToCurrentSelection, applyLinkToRange, blockModelFor, getCaretOffset, readSpansFromDOM, renderSpansToElement, setCaretOffset, snapGraphemeOffset, spansLength, splitSpansAt } from '../js/spans.js';
import { showToast } from '../js/toast.js';

const OUTER_SEL = 'input,textarea,select,[data-editable-title],#right-drawer,.modal,.db-section,#link-popover,#quickfind,#find-replace-bar';

export function mountEditor() {
  const nav = (window.__metisNav ??= {});
  const root = $('[data-island="editor"]');
  if (!root || nav.editor?.el === root) return;
  nav.editor?.destroy();
  const ac = new AbortController(), opt = { signal: ac.signal };
  const bootstrap = readBootstrap();
  const pageId = root.dataset.pageId || bootstrap.page_id;
  const canEdit = root.dataset.canEdit === 'true' && bootstrap.can_edit !== false, isStand = !!bootstrap.is_standalone, canComment = root.dataset.canComment === 'true' || !!$('#comment-reply-form'), pageTopic = `page:${pageId}`;
  if (!pageId) return;

  registerCoreBlocks();
  registerManifests(bootstrap.plugins);

  const connId = getTabConnId(), blockMap = new Map();
  for (const b of bootstrap.blocks || []) blockMap.set(b.id, { ...b, props: b.props || {} });

  let pageVersion = Number(root.dataset.pageVersion || bootstrap.page_version || 1);
  const blocksContainer = $('#page-blocks', root), versionPill = $('#page-version-pill'), statusBanner = $('#editor-status-banner', root);
  const conflictCard = $('#editor-conflict-card', root), liveRegion = $('#editor-live', root), slashTrigger = $('#slash-trigger', root);
  const slashPopover = $('#slash-popover', root), toolbar = $('#format-toolbar', root), linkPopover = $('#link-popover', root);
  const mentionPopover = $('#mention-popover', root), blockMenu = $('#block-menu', root);

  const pendingOps = [], undoStack = [], redoStack = [], selectedBlocks = new Set();
  let conflictBatch = [], revokedReadOnly = false, lastUndoTs = 0, lastUndoBlockId = null, offlineSince = 0;
  let flushTimer = null, ceilingTimer = null, flushing = false, flushPromise = null, toolbarTimer = null, pendingResync = false, lastToolbarEd = null;
  let slashTargetBlockId = null, slashStartOffset = 0, slashEndOffset = 0, slashEd = null, slashActiveIdx = 0;
  let pendingMedia = null, pendingLink = null, mentionTargetBlockId = null, mentionStartOffset = 0, mentionActiveIdx = 0, menuTargetBlockId = null;
  let leasedBlockId = null, leasedLeaseId = '', acquiringBlockId = null, acquirePromise = null, leaseHeartbeat = null, leaseIdleTimer = null, leaseRetryCount = 0, dragBlockId = null, titleSavePromise = null;
  let selectAnchorId = '', selectFocusId = '', dragSelecting = false, suppressClickClear = false;
  let clipP, menuP, mathP, findP, clipMod = null, menusMod = null;

  const loadClip = () => (clipP ||= import('/static/blocks/editor/clipboard.js').then((m) => (clipMod = m.default || m)));
  const loadMenus = () => (menuP ||= import('/static/blocks/editor/menus.js').then((m) => { menusMod = m.default || m; if (linkPopover) menusMod.bindLinkPageSearch(linkPopover, bootstrap); return menusMod; }));
  const loadMath = () => (mathP ||= import('/static/blocks/math/index.js').then((m) => m.default || m));
  const loadFind = () => (findP ||= import('/static/blocks/editor/find.js').then((m) => m.default || m));

  const bid = (n) => n?.dataset?.blockId, btype = (n) => n?.dataset?.blockType || '';
  const isForeignInput = (t) => !!(t?.closest?.(`${OUTER_SEL},.table-cell-editable,[data-image-caption],[data-image-alt],[data-code-caption],.doc-plugin,.eq-editor-box`));
  const isOuterBlocked = (t) => !!(selectedBlocks.size ? t?.closest?.(OUTER_SEL) : isForeignInput(t));
  const blockElById = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  const editableEl = (bEl) => $('.block-editable', ownContent(bEl));
  const allBlocksInOrder = () => $$('.block[data-block-id]', blocksContainer);
  const allBlockIds = () => allBlocksInOrder().map(bid);
  const blockLoc = (bEl) => ({ parentId: bid(bEl.parentElement?.closest?.('[data-block-id]')) || null, afterId: bid(prevBlockSibling(bEl)) || null });
  const cloneProps = (p) => JSON.parse(JSON.stringify(p || {}));
  const announce = (msg) => { if (liveRegion) liveRegion.textContent = msg; };
  const fail = (err, msg = 'Request failed') => showToast(errMsg(err, msg));
  const reload = () => location.reload();
  const isEditableNow = () => canEdit && navigator.onLine && !revokedReadOnly;
  const saveTransientRetry = () => saveRetryOps(pageId, pendingOps);
  const pageUrl = `/api/v1/pages/${enc(pageId)}`, snapUrl = (since = 0) => `${pageUrl}/snapshot?since=${since}`;
  const showStatusBanner = (msg, actionLabel, onAction) => showDraftBanner(statusBanner, msg, null, actionLabel, onAction);
  const showReloadBanner = (msg = 'Updated elsewhere') => showStatusBanner(msg, 'Reload', reload);
  const showDraftReload = (msg, batch) => { savePageDraft(pageId, batch); showDraftBanner(statusBanner, msg, batch, 'Reload', reload); };
  const hideStatusBanner = () => statusBanner?.classList.add('hidden');
  const hideConflictCard = () => { conflictBatch = []; if (conflictCard) { clearChildren(conflictCard); conflictCard.classList.add('hidden'); } };
  const pendingIds = () => (pendingOps.length ? new Set(pendingOps.flatMap((o) => [o.block_id, o.client_block_id, o.into_id].filter(Boolean))) : null);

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
  const hasCrossSel = () => {
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || !sel.rangeCount) return false;
    const r = sel.getRangeAt(0), blk = (n) => (n?.nodeType === 1 ? n : n?.parentElement)?.closest?.('.block[data-block-id]');
    const b1 = blk(r.startContainer), b2 = blk(r.endContainer);
    return !!(b1 && b2 && b1 !== b2 && blocksContainer.contains(b1) && blocksContainer.contains(b2));
  };
  const copyBlocks = (clipData = null, isCut = false) => {
    const hasSel = selectedBlocks.size > 0;
    if (!hasSel && !hasCrossSel()) return false;
    const run = (c) => {
      let ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n))), models = null;
      if (ordered.length) models = ordered.map((n) => blockModelFor(n, blockMap));
      else { const nat = c.getNativeCrossBlocks(blocksContainer, blockMap); if (!nat) return; ordered = nat.ordered; models = nat.blocks; }
      const payload = c.serializeBlocksToClipboard(models, bootstrap.workspace_id);
      const verb = isCut && canEdit ? 'Cut' : 'Copied', cnt = ordered.length;
      const p = c.writeBlockClip(payload, c === clipMod ? clipData : null);
      if (isCut && canEdit) { if (!selectedBlocks.size) applySelSet(new Set(ordered.map(bid))); deleteSelectedBlocks(false); }
      p.then((ok) => { if (ok) showToast(`${verb} ${cnt} ${cnt === 1 ? 'block' : 'blocks'}`); });
    };
    clipMod ? run(clipMod) : loadClip().then(run);
    return true;
  };
  const removeAll = (list, byId = false) => { for (const x of [...list].reverse()) byId ? removeBlock(blockElById(x.blockId), x.blockId) : removeBlock(x); };
  const afterOrReplace = (aId, rId) => { const r = rId && blockElById(rId); return r && !spansLength(readSpansFromDOM(editableEl(r) || r)) ? removeEmptyTriggerBlock(r) : aId; };
  const deleteSelectedBlocks = (notify = true) => {
    const ordered = allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n)));
    if (!ordered.length) return [];
    const [prevEl, nextEl] = adjacentSurvivingBlocks(blocksContainer, ordered);
    const items = ordered.map(snapshotBlockItem);
    pushUndo({ kind: 'batch-delete', items });
    removeAll(ordered);
    clearSel();
    if (notify) announce(`Deleted ${items.length} blocks`);
    focusAfterBlockDelete(blocksContainer, prevEl, nextEl, -1, slashTrigger || $('#page-title-h1'));
    refreshTOCs(blocksContainer);
    return items;
  };
  const clearLeaseTimers = () => { clearInterval(leaseHeartbeat); clearTimeout(leaseIdleTimer); leaseHeartbeat = leaseIdleTimer = null; };
  const clearHeld = (drop = false) => {
    clearLeaseTimers();
    const prev = leasedBlockId, lid = leasedLeaseId;
    leasedBlockId = null; leasedLeaseId = '';
    const elNode = prev && blockElById(prev);
    if (elNode) elNode.dataset.editorState = 'warm';
    if (drop && prev) return dropLease(prev, lid);
  };
  const removeBlock = (bEl, id = bid(bEl)) => {
    unmountSubtree(bEl, blockMap);
    if (id) {
      if (leasedBlockId === id) clearHeld();
      if (acquiringBlockId === id) acquiringBlockId = null;
      remoteLeases.clear(id);
      blockMap.delete(id);
      prunePendingForDelete(pendingOps, id);
      queueOp({ op: 'delete', block_id: id });
    }
    bEl?.remove();
    refreshTOCs(blocksContainer);
  };
  const registerBlock = (id, type, props, depth = 0) => blockMap.set(id, { id, type, depth, version: 1, props });
  const insertSplit = (refEl, nid, ntp, npr, ndp) => {
    const dom = createLocalBlockDOM(nid, ntp, npr, ndp);
    refEl.parentElement.insertBefore(dom, refEl.nextSibling);
    registerBlock(nid, ntp, npr, ndp);
    focusEditable(dom);
    if (ntp === 'heading') refreshTOCs(blocksContainer);
  };
  const pluginCtx = () => ({ pageId, workspaceId: bootstrap.workspace_id, blockMap, isEditableNow, pushUndo, queueOp, exit: stepAdjacentBlock, toast: showToast, announce });
  const mountPluginEl = (bEl, type, props) => mountEditorPlugin(bEl, type, props, pluginCtx());
  const focusEditable = (dom) => { const e = editableEl(dom) || $('.table-cell-editable', dom); if (e) { focusElement(e); if (e.classList.contains('block-editable')) setCaretOffset(e, 0); } return e; };
  const patchBlock = (id, patch) => { const m = blockMap.get(id); if (m) m.props = { ...m.props, ...patch }; queueOp({ op: 'update_props', block_id: id, patch }); };

  const SYNC_LABELS = { synced: 'Saved', saving: 'Saving…', offline: 'Offline', conflict: 'Conflict', error: 'Not saved' };
  function setVersionPill(state) {
    if (!versionPill) return;
    versionPill.textContent = SYNC_LABELS[state] || state;
    versionPill.className = `meta-pill sync-${state}`;
    versionPill.dataset.pageVersion = pageVersion;
    versionPill.dataset.syncState = state;
    if (blocksContainer) blocksContainer.dataset.pageVersion = pageVersion;
  }

  const editCtx = { container: blocksContainer, blockMap, canEdit, pageId, uuid: uuidv7, queueOp, pushUndo, toast: showToast, ensureBelow: ensureEditableBelow, mountPlugin: mountPluginEl };
  const applyEditableControls = (editable) => applyEditableControlsDOM(editCtx, editable, slashTrigger);
  const remoteLeases = createRemoteLeaseManager(blockElById, isEditableNow);
  const renderRemoteLease = remoteLeases.render;

  function setOfflineReadOnly() {
    if (!offlineSince) offlineSince = Date.now();
    applyEditableControls(false); setVersionPill('offline'); saveTransientRetry(); savePageDraft(pageId, pendingOps);
    showDraftBanner(statusBanner, 'Offline. Read-only until the connection returns.', pendingOps);
  }
  function pushUndo(entry) {
    const now = Date.now();
    if (entry.coalesce && lastUndoBlockId === entry.blockId && now - lastUndoTs < 750 && undoStack.length && undoStack[undoStack.length - 1].kind === entry.kind) {
      undoStack[undoStack.length - 1].after = entry.after; lastUndoTs = now; return;
    }
    undoStack.push(entry);
    if (undoStack.length > 200) undoStack.shift();
    redoStack.length = 0; lastUndoTs = now; lastUndoBlockId = entry.blockId || null;
  }

  async function applySnapshot(snap, preserveCaret = true, skipIds = null) {
    if (!snap) return;
    const act = preserveCaret ? document.activeElement?.closest?.('.block-editable') : null;
    const savedId = act && blocksContainer.contains(act) ? (bid(act.closest('[data-block-id]')) || '') : '';
    const savedCaret = savedId && !skipIds?.has(savedId) ? getCaretOffset(act) : null;
    if (typeof snap.page_version === 'number') pageVersion = snap.page_version;
    if (snap.page) emit('metis:page-meta', snap.page);
    reconcileSnapshotBlocks(blocksContainer, blockMap, snap, canEdit, bootstrap.user_id, renderRemoteLease, mountPluginEl, skipIds);
    applyEditableControls(isEditableNow());
    setVersionPill(pendingOps.length ? 'saving' : (navigator.onLine ? 'synced' : 'offline'));
    if (savedId && savedCaret) {
      const ed = editableEl(blockElById(savedId));
      if (ed && ed.getAttribute('contenteditable') !== 'false') { focusElement(ed); setCaretOffset(ed, savedCaret.anchor, savedCaret.focus); }
    }
  }

  const showConflictCard = (batch) => {
    conflictBatch = batch;
    import('/static/blocks/editor/conflict.js').then((m) => {
      conflictBatch = m.default.showEditorConflictCard(conflictCard, batch, {
        snapUrl, getBatch: () => conflictBatch, setPageVersion: (v) => { pageVersion = v; },
        hideConflictCard, retryOps: (r) => { pendingOps.unshift(...r); flushOps(); },
        clearOps: () => { pendingOps.length = 0; saveTransientRetry(); },
        applySnapshot, hideStatusBanner, showReloadBanner, reload, showToast,
      });
    }).catch(() => showReloadBanner('Page changed elsewhere.'));
  };

  const opNeedsLease = (o) => !isStand && (o.op === 'update_text' || o.op === 'split' || o.op === 'merge'
    || (o.op === 'update_props' && o.patch && ('text' in o.patch || 'code' in o.patch))
    || (o.op === 'convert' && o.props && ('text' in o.props || 'code' in o.props)));
  const opTid = (o) => (o.op === 'merge' ? o.into_id : o.block_id);

  function queueOp(op) {
    if (!isEditableNow()) { if (!navigator.onLine) setOfflineReadOnly(); return; }
    const nextOp = { op_id: uuidv7(), ...op }, id = nextOp.block_id;
    const isCoalescePatch = (o) => o.op === 'update_props' && o.patch && o.coalesce !== false;
    const canCoal = isCoalescePatch(nextOp); delete nextOp.coalesce;
    let coalesced = false;
    if (id && (nextOp.op === 'update_text' || canCoal)) {
      for (let i = pendingOps.length - 1; i >= 0; i--) {
        const o = pendingOps[i];
        if (o.block_id !== id && o.client_block_id !== id && o.into_id !== id) continue;
        if (o.op === 'insert' && o.client_block_id === id) { o.props = nextOp.op === 'update_text' ? { ...(o.props || {}), text: nextOp.text } : { ...(o.props || {}), ...nextOp.patch }; coalesced = true; }
        else if (nextOp.op === 'update_text' && o.op === 'update_text' && o.block_id === id) { o.text = nextOp.text; coalesced = true; }
        else if (canCoal && isCoalescePatch(o) && o.block_id === id) { o.patch = { ...o.patch, ...nextOp.patch }; coalesced = true; }
        break;
      }
    }
    if (!coalesced) {
      if (id && nextOp.op !== 'insert' && nextOp.op !== 'delete') {
        const mod = blockMap.get(id);
        if (mod) { nextOp.block_version = mod.version || 1; mod.version = nextOp.block_version + 1; }
      }
      if (nextOp.op === 'merge' && nextOp.into_id) { const intoMod = blockMap.get(nextOp.into_id); if (intoMod) intoMod.version = (intoMod.version || 1) + 1; }
      pendingOps.push(nextOp);
    }
    saveTransientRetry(); setVersionPill('saving');
    if (pendingOps.length >= 100) { flushOps(); return; }
    clearTimeout(flushTimer);
    flushTimer = setTimeout(flushOps, 1500);
    if (!ceilingTimer) ceilingTimer = setTimeout(flushOps, 10000);
  }

  async function flushOps(skipBlockId = null) {
    clearTimeout(flushTimer); clearTimeout(ceilingTimer); flushTimer = ceilingTimer = null;
    if (titleSavePromise) { try { await titleSavePromise; } catch {} }
    const waitFlush = async () => { await flushPromise; if (pendingOps.length) return skipBlockId ? (flushTimer ||= setTimeout(flushOps, 1500)) : flushOps(); };
    if (flushing && flushPromise) return waitFlush();
    if (!pendingOps.length) return;
    if (!navigator.onLine) { setOfflineReadOnly(); return; }
    const needLease = () => {
      const c = new Set();
      for (let i = 0; i < pendingOps.length; i++) {
        const o = pendingOps[i], tid = opTid(o);
        if (o.op === 'insert' && o.client_block_id) c.add(o.client_block_id);
        if (opNeedsLease(o) && tid && !c.has(tid) && !(o.op === 'merge' && c.has(o.block_id)) && (leasedBlockId !== tid || !leasedLeaseId)) return i;
        if (o.op === 'split' && o.into_id) c.add(o.into_id);
      }
      return -1;
    };
    if (needLease() === 0) {
      const tid = opTid(pendingOps[0]);
      if (skipBlockId === tid) return;
      if (leasedBlockId !== tid || !leasedLeaseId) {
        const ok = await (acquiringBlockId === tid && acquirePromise ? acquirePromise : acquireLease(tid, true));
        if (!ok && (leasedBlockId !== tid || !leasedLeaseId)) return;
      }
    }
    if (flushing && flushPromise) return waitFlush();
    if (!pendingOps.length) return;
    const nextNeed = needLease(); if (nextNeed === 0) return;
    flushing = true; let flushOk = false, retryNow = false;
    const run = (async () => {
      const batch = pendingOps.splice(0, nextNeed > 0 ? Math.min(nextNeed, 100) : 100);
      const sendBatch = !leasedBlockId || !leasedLeaseId ? batch : batch.map((o) => (opNeedsLease(o) && (o.block_id === leasedBlockId || (o.op === 'merge' && o.into_id === leasedBlockId)) ? { ...o, lease_id: leasedLeaseId } : o));
      try {
        const res = await post(`${pageUrl}/ops`, { base_version: pageVersion, atomic: true, client_id: connId, ops: sendBatch }, { headers: { 'Idempotency-Key': uuidv7() } });
        if (res?.queued) { offlineSince = 0; hideStatusBanner(); hideConflictCard(); setVersionPill('offline'); if (versionPill) versionPill.textContent = 'Queued offline'; saveTransientRetry(); emit('metis:remote-outbox-change', res); return; }
        flushOk = true; leaseRetryCount = 0;
        if (typeof res?.page_version === 'number') pageVersion = res.page_version;
        for (const ap of res?.applied || []) {
          const mod = blockMap.get(ap.block_id);
          if (mod && typeof ap.block_version === 'number') mod.version = pendingOps.some((o) => o.block_id === ap.block_id || o.into_id === ap.block_id) ? Math.max(mod.version || 1, ap.block_version) : ap.block_version;
          const bEl = blockElById(ap.block_id); if (bEl && typeof ap.block_version === 'number') bEl.dataset.blockVersion = ap.block_version;
        }
        if ((res?.applied || []).some((a) => a.merged)) get(snapUrl()).then((s) => applySnapshot(s, true)).catch(() => {});
        offlineSince = 0; hideStatusBanner(); hideConflictCard(); setVersionPill(pendingOps.length ? 'saving' : 'synced'); saveTransientRetry();
      } catch (err) {
        const st = err?.status || 0, errType = err?.body?.type || '';
        if (st === 409 && errType.endsWith('lease_required') && leaseRetryCount < 1) { leaseRetryCount++; clearHeld(); pendingOps.unshift(...batch); saveTransientRetry(); retryNow = true; }
        else if (st === 409) {
          leaseRetryCount = 0;
          if (errType.includes('lease')) { clearHeld(); setVersionPill('conflict'); showDraftReload('Block locked by another editor — draft saved.', batch); applySnapshot(await get(snapUrl()).catch(() => null), true); }
          else { setVersionPill('conflict'); showConflictCard(batch); }
        } else if (st === 401 || st === 403) { revokedReadOnly = true; applyEditableControls(false); showDraftReload('Session or permissions changed — draft saved.', batch); }
        else if (st === 422) { setVersionPill('error'); const msg = err.message || 'Invalid edit rejected'; showDraftReload(`${msg} — reverted to saved version.`, batch); announce(msg); applySnapshot(await get(snapUrl()).catch(() => null), false); }
        else {
          if (!offlineSince) offlineSince = Date.now();
          pendingOps.unshift(...batch.slice(0, 100 - pendingOps.length)); saveTransientRetry(); savePageDraft(pageId, pendingOps); setVersionPill('offline');
          if (Date.now() - offlineSince >= 300000) showDraftBanner(statusBanner, 'Offline > 5 min — draft saved locally.', pendingOps, 'Retry', () => { offlineSince = 0; flushOps(); });
          else showStatusBanner('Reconnecting…');
        }
      } finally {
        flushing = false; flushPromise = null;
        if (retryNow && navigator.onLine) await flushOps(skipBlockId);
        else if (pendingOps.length && navigator.onLine && !conflictBatch.length && (!offlineSince || Date.now() - offlineSince < 300000)) flushTimer = setTimeout(flushOps, flushOk && nextNeed > 0 ? 30 : 1500);
        else if (!pendingOps.length && !skipBlockId) {
          const abid = bid(document.activeElement?.closest?.('.block-editable')?.closest?.('[data-block-id]'));
          if (abid && (abid !== leasedBlockId || !leasedLeaseId) && blockMap.has(abid) && !hasPendingLife(abid)) acquireLease(abid);
          else if (!abid && leasedBlockId) releaseLease();
        }
        if (pendingResync && !conflictBatch.length && navigator.onLine && !flushing) { pendingResync = false; get(snapUrl(pageVersion)).then((s) => applySnapshot(s, true, pendingIds())).catch(() => {}); }
      }
    })();
    return (flushPromise = run);
  }

  const hasPendingLife = (id) => pendingOps.some((o) => o.client_block_id === id || (o.op === 'split' && o.into_id === id) || ((o.op === 'restore' || o.op === 'delete') && o.block_id === id));
  const dropLease = (id, lid = '') => del(`${pageUrl}/leases/${enc(id)}?field=text&conn_id=${enc(connId)}${lid ? `&lease_id=${enc(lid)}` : ''}`, { keepalive: true }).catch(() => {});
  const leasePost = (id) => post(`${pageUrl}/leases`, { block_id: id, field: 'text', conn_id: connId });

  async function acquireLease(blockId, fromFlush = false) {
    if (isStand || !canEdit || !blockId || (leasedBlockId === blockId && leasedLeaseId)) return true;
    if (acquiringBlockId === blockId && acquirePromise) return acquirePromise;
    acquiringBlockId = blockId;
    const p = (async () => {
      await releaseLease(fromFlush);
      if (acquiringBlockId !== blockId) return false;
      if (!fromFlush && (flushing || pendingOps.length)) { await flushOps(blockId); if (acquiringBlockId !== blockId) return false; }
      if (!blockMap.has(blockId) || hasPendingLife(blockId)) return false;
      try {
        const res = await leasePost(blockId), lid = res?.lease?.id || res?.id || '';
        if (acquiringBlockId !== blockId) { dropLease(blockId, lid); return false; }
        if (leasedBlockId && leasedBlockId !== blockId) dropLease(leasedBlockId, leasedLeaseId);
        leasedBlockId = blockId; leasedLeaseId = lid;
        let hbFail = 0; const bEl = blockElById(blockId); if (bEl) bEl.dataset.editorState = 'leased';
        clearInterval(leaseHeartbeat);
        leaseHeartbeat = setInterval(() => {
          const t = leasedBlockId;
          if (t) leasePost(t).then((r) => { if (leasedBlockId === t) { leasedLeaseId = r?.lease?.id || r?.id || leasedLeaseId; hbFail = 0; } }, (e) => { if (leasedBlockId === t && (e?.status === 404 || e?.status === 409 || ++hbFail >= 3)) clearHeld(); });
        }, 5000);
        resetLeaseIdle();
        if (pendingOps.length && !flushing && !flushTimer && !fromFlush) flushTimer = setTimeout(flushOps, 1500);
        return !!res;
      } catch (err) {
        if (err?.status === 409) { renderRemoteLease(blockId, { id: '', name: 'Another tab or editor' }, true); showToast(err.detail || 'Editing in another tab or by another user'); }
        return false;
      } finally { if (acquirePromise === p) acquiringBlockId = acquirePromise = null; }
    })();
    return (acquirePromise = p);
  }
  async function releaseLease(skipFlush = false) {
    clearLeaseTimers();
    if (!leasedBlockId) return;
    const prev = leasedBlockId;
    if (!skipFlush && (flushing || pendingOps.some((o) => o.block_id === prev || o.into_id === prev))) await flushOps();
    if (leasedBlockId === prev) await clearHeld(true);
  }
  const resetLeaseIdle = () => { clearTimeout(leaseIdleTimer); if (leasedBlockId) leaseIdleTimer = setTimeout(releaseLease, 10000); };

  const syncListBlock = (bEl, nextProps, recordUndo = true, coalesce = true) => syncBlockDOM(bEl, editCtx, recordUndo, nextProps, coalesce);
  const syncBlockTextModel = (bEl, recordUndo = true) => syncBlockDOM(bEl, editCtx, recordUndo);
  const createLocalBlockDOM = (id, type, props, depth = 0) => createBlockDOM(id, type, props, depth, canEdit);
  const resolveAfterId = (id) => id ? (bid(blockElById(id)?.closest?.('[data-depth="0"]')) || id) : (bid(blocksContainer.lastElementChild) || null);
  const insertBlocksBatch = (blocks, baseLoc) => insertBlocksBatchDOM(blocks, baseLoc, editCtx);

  function ensureEditableBelow(bEl, shouldFocus = true, fresh = true) {
    if (!bEl || !canEdit) return null;
    const next = nextBlockSibling(bEl), nextEd = bid(next) && editableEl(next);
    if (nextEd && (!fresh || (btype(next) === 'paragraph' && !spansLength(readSpansFromDOM(nextEd))))) {
      if (shouldFocus) { focusElement(nextEd); setCaretOffset(nextEd, 0); }
      return next;
    }
    const loc = blockLoc(bEl);
    return insertNewBlock('paragraph', bid(bEl), null, { silent: true, focus: shouldFocus, parentId: loc.parentId, depth: Number(bEl.dataset.depth || 0) });
  }

  function insertNewBlock(kind, afterId = null, customProps = null, opts = {}) {
    if (!canEdit) return null;
    const def = !customProps && resolveBlockDefault(kind), type = def ? def.type : kind, props = customProps || (def ? def.props : { text: [] });
    const pId = opts.parentId ?? null, depth = opts.depth ?? 0, isPrepend = afterId === '__start__';
    const exactAfterId = isPrepend || afterId === false ? null : (pId ? afterId : resolveAfterId(afterId));
    const newId = uuidv7(); $('#page-empty-hint', blocksContainer)?.remove();
    const dom = createLocalBlockDOM(newId, type, props, depth);
    mountBlockDOM(blocksContainer, dom, pId, isPrepend ? '__start__' : exactAfterId);
    registerBlock(newId, type, props, depth);
    pushUndo({ kind: 'insert', blockId: newId, parentId: pId, afterId: exactAfterId, type, depth, props });
    queueOp({ op: 'insert', client_block_id: newId, ...(pId ? { parent_id: pId } : {}), after_id: exactAfterId, type, props, ...(exactAfterId ? {} : { prepend: isPrepend }) });
    const shouldFocus = opts.focus !== false, isPlug = !!$('.doc-plugin', dom);
    if (isPlug) mountPluginEl(dom, type, props);
    if (!(shouldFocus && focusEditable(dom))) {
      if (isPlug ? getManifest(type)?.trailing_paragraph !== false : (type === 'database' || getBlock(type)?.trailingParagraph)) ensureEditableBelow(dom, !isPlug && type !== 'database' && type !== 'equation' && shouldFocus);
    }
    if (type === 'heading' || type === 'toc') refreshTOCs(blocksContainer);
    if (!opts.silent) showToast(`Inserted ${type} block`);
    return dom;
  }

  function setToggleOpen(bEl, open, persist = true) {
    const id = bid(bEl), mod = id && blockMap.get(id);
    if (mod) mod.props = { ...mod.props, open: !!open };
    syncBlockVisualAttrs(bEl, { ...(mod?.props || {}), open: !!open }, btype(bEl));
    if (persist && canEdit && id) patchBlock(id, { open: !!open });
  }

  function insertChildParagraph(parentEl) {
    if (!canEdit || !parentEl) return null;
    const pId = bid(parentEl), pD = Number(parentEl.dataset.depth || 0);
    if (pD >= 4) { showToast('Maximum nesting depth is 5 levels'); return null; }
    if (btype(parentEl) === 'toggle' || parentEl.hasAttribute('data-open')) setToggleOpen(parentEl, true, true);
    return insertNewBlock('paragraph', '__start__', { text: [] }, { silent: true, parentId: pId, depth: pD + 1 });
  }

  const mCtx = {
    root, container: blocksContainer, blockMap, canEdit, blockMenu, mentionPopover, blockElById, blockLoc, registerBlock,
    queueOp, pushUndo, patchBlock, removeBlock, removeEmptyTriggerBlock, resolveAfterId, focusEditable,
    syncBlockTextModel, syncListBlock, allBlocks: allBlocksInOrder, clrDrop: () => clrDrop(),
    setToggleOpen, emitMove: (bEl, before) => emitMove(bEl, before), moveBlockSibling: (b, d) => moveBlockSibling(b, d), insertNewBlock, insertChildParagraph,
    convertBlock, deleteBlockAndFocus, patchImgW: (id, p) => patchImgW(id, p), mutateTableStructure, loadMath, toast: showToast,
    announce, hasPendingLink: () => !!pendingLink, commitLink: (u) => commitLink(u),
  };
  const insertColumnLayout = (n, afterId, replaceEl = null) => loadMenus().then((m) => m.insertColumnLayout(n, afterId, replaceEl, mCtx));
  const openEquation = (bEl) => loadMenus().then((m) => m.handleOpenEquation(bEl, loadMath, mCtx));

  function convertBlock(blockEl, targetType, extraProps = {}, recordUndo = true) {
    const id = bid(blockEl), mod = blockMap.get(id); if (!id || !mod) return;
    const prevType = mod.type, prevProps = cloneProps(mod.props), ed = editableEl(blockEl);
    const spans = ed ? readSpansFromDOM(ed) : (mod.props?.text || []);
    const { nextProps, opProps } = buildConvertedProps(prevType, prevProps, targetType, extraProps, spans, blockEl);
    const ch = blockEl.querySelector(':scope>.block-body>.block-children');
    unmountSubtree(blockEl, blockMap);
    const nextDom = createLocalBlockDOM(id, targetType, nextProps, mod.depth || 0);
    if (ch) nextDom.querySelector(':scope>.block-body')?.append(ch);
    blockEl.replaceWith(nextDom);
    Object.assign(mod, { type: targetType, props: nextProps });
    if (recordUndo) pushUndo({ kind: 'convert', blockId: id, before: { type: prevType, props: prevProps }, after: { type: targetType, props: nextProps } });
    queueOp({ op: 'convert', block_id: id, type: targetType, props: opProps });
    if ($('.doc-plugin', nextDom)) mountPluginEl(nextDom, targetType, nextProps);
    const nextEd = editableEl(nextDom);
    if (nextEd) { focusElement(nextEd); setCaretOffset(nextEd, spansLength(isListType(targetType) ? (nextProps.items?.[0]?.text || []) : (nextProps.text || []))); }
    refreshTOCs(blocksContainer);
  }

  const tryMarkdownRule = (blockEl) => commitMarkdownRule(blockEl, syncBlockTextModel, convertBlock, (b) => insertNewBlock('divider', removeEmptyTriggerBlock(b)));
  const filterSlashMenu = (q) => { if (menusMod) slashActiveIdx = menusMod.filterSlashItems(slashPopover, q, slashTargetBlockId ? blockElById(slashTargetBlockId) : null); };
  const openSlashMenu = (blockId = null, startOffset = 0) => {
    if (!slashPopover) return;
    slashTargetBlockId = blockId; slashStartOffset = startOffset;
    const show = (m) => { if (!blockId || slashTargetBlockId === blockId) m.syncOpenSlash(slashPopover, blockId ? blockElById(blockId) : null, slashEd, slashTrigger, (i, s, e) => { slashActiveIdx = i; slashStartOffset = s; slashEndOffset = e; }); };
    menusMod ? show(menusMod) : loadMenus().then(show);
  };
  function closeSlashMenu(restore = false) {
    if (!slashPopover || (slashPopover.hidden && !slashTargetBlockId)) return;
    const wasTrig = !slashTargetBlockId && slashPopover.contains(document.activeElement);
    slashPopover.hidden = true; aria(slashTrigger, 'expanded', false);
    (slashEd || (slashTargetBlockId && editableEl(blockElById(slashTargetBlockId))))?.removeAttribute('aria-activedescendant');
    slashTargetBlockId = slashEd = null; slashStartOffset = slashEndOffset = 0;
    if (restore && wasTrig) focusElement(slashTrigger);
  }
  function removeEmptyTriggerBlock(tEl) { const prevId = bid(prevBlockSibling(tEl)) || '__start__'; removeBlock(tEl, bid(tEl)); return prevId; }
  const selectSlashOption = (kind) => loadMenus().then((m) => m.runSlashSelect(kind, {
    ...mCtx, slashTrigger, slashEd, targetId: slashTargetBlockId, slashStartOffset, slashEndOffset, closeSlashMenu, pageId,
    workspaceId: bootstrap.workspace_id, workspaceSlug: bootstrap.workspace_slug, setPendingMedia: (v) => { pendingMedia = v; },
    flushBeforeNav: () => flushOps().then(() => releaseLease(true)), fail, insertColumnLayout, openEquation,
  }));

  const updateToolbar = () => updateFloatingToolbar(toolbar, root, canEdit, canComment);
  function closeLinkPopover(restore = false) {
    if (!linkPopover || linkPopover.hidden) return;
    linkPopover.hidden = true; const saved = pendingLink; pendingLink = null;
    if (restore && saved?.ed) { focusElement(saved.ed); setCaretOffset(saved.ed, saved.start, saved.end); }
  }
  const syncEdited = (bEl, ed) => (ed?.classList?.contains('table-cell-editable') ? syncTableBlock(bEl, Number(ed.dataset.cellRow ?? -1)) : syncBlockTextModel(bEl, true));
  const applyToolbarFormat = (fmt) => applyFormatToCurrentSelection(fmt, syncEdited, (info) => {
    if (toolbar) toolbar.hidden = true;
    if (info.kind === 'color') loadMenus().then((m) => m.openColorPicker(mentionPopover, info.rect, (val) => applyColorToRange(info.ed, info.start, info.end, val, syncEdited)));
    else { pendingLink = info; loadMenus().then((m) => m.openLinkPopover(linkPopover, info)); }
  });
  const closeMentionMenu = () => { menusMod?.cancelMentionSearch(); if (mentionPopover && !mentionPopover.hidden) { mentionPopover.hidden = true; mentionPopover.setAttribute('role', 'listbox'); mentionTargetBlockId = null; mentionStartOffset = 0; } };
  async function openMentionMenu(bEl, startOff, query) {
    mentionTargetBlockId = bid(bEl); mentionStartOffset = startOff;
    const m = await loadMenus();
    mentionActiveIdx = await m.filterMentionPopover(mentionPopover, bEl, bootstrap.workspace_id, query, bootstrap.workspace_slug);
  }
  const commitMention = (itemBtn) => {
    const bEl = mentionTargetBlockId && blockElById(mentionTargetBlockId), startOff = mentionStartOffset;
    closeMentionMenu();
    menusMod?.commitMentionDOM(itemBtn, bEl, startOff, syncBlockTextModel);
  };
  const stepAdjacentBlock = (bEl, dir) => stepBlockFocus(blocksContainer, bEl, dir, canEdit && !editableEl(bEl) ? (lastEl) => ensureEditableBelow(lastEl, true) : null);
  const shiftDepth = (bEl, ed, delta, recordUndo = true) => shiftDepthDOM(bEl, ed, delta, recordUndo, editCtx);
  const handleFileInsert = (file, afterId, replaceId = null) => insertFileOrPlugin(file, afterId, replaceId, {
    pageId,
    insertClaimed: (claimed, aId, rId) => { const res = insertBlocksBatch(claimed, { parentId: null, afterId: afterOrReplace(aId, rId), depth: 0 }); pushUndo({ kind: 'batch-insert', items: res.items }); return res.lastDom; },
    uploadFallback: (f, aId, rId) => uploadAndInsertMedia(f, null, aId, rId),
  });
  async function uploadAndInsertMedia(file, forcedType, afterId, replaceId = null) {
    try { const { kind, props } = await uploadMediaProps(file, forcedType, pageId); return insertNewBlock(kind, afterOrReplace(afterId, replaceId), props); }
    catch (err) { showToast(err.message || 'Upload failed'); return null; }
  }
  const setText = (id, edEl, sp) => { renderSpansToElement(edEl, sp); const m = blockMap.get(id); if (m) m.props = { ...m.props, text: sp }; queueOp({ op: 'update_text', block_id: id, text: sp }); if (m?.type === 'heading') refreshTOCs(blocksContainer); };
  const patchImgW = (id, p) => { const w = blockMap.get(id)?.props?.width || 0; if (w !== p.width) pushUndo({ kind: 'props', blockId: id, before: { width: w }, after: p }); patchBlock(id, p); };
  const listCtx = {
    canEdit, getProps: (b) => blockMap.get(bid(b))?.props || {}, commitList: (b, np, col) => syncListBlock(b, np, true, col),
    stepAdjacent: stepAdjacentBlock, convertToParagraph: (b) => convertBlock(b, 'paragraph'), ensureBelow: ensureEditableBelow,
    insertAfter: (tp, aId, pr) => insertNewBlock(tp, aId, pr, { silent: true, focus: false }),
    insertBeforeParagraph: (b, sp) => insertNewBlock('paragraph', bid(prevBlockSibling(b)) || '__start__', { text: sp }, { silent: true }),
  };
  const mergeBlocks = (srcEl, intoEl, focusAt) => mergeBlocksDOM(srcEl, intoEl, focusAt, blockMap, removeBlock, queueOp);
  function deleteBlockAndFocus(bEl, preferDir = -1) {
    const id = bid(bEl), mod = id && blockMap.get(id); if (!id) return;
    const [prevEl, nextEl] = adjacentSurvivingBlocks(blocksContainer, bEl), loc = blockLoc(bEl);
    if (mod) pushUndo({ kind: 'delete', blockId: id, parentId: loc.parentId, afterId: loc.afterId, type: mod.type, depth: mod.depth || 0, props: cloneProps(mod.props) });
    removeBlock(bEl, id); focusAfterBlockDelete(blocksContainer, prevEl, nextEl, preferDir);
  }
  const syncTableBlock = (bEl, bumpRowIdx = -1) => syncTableBlockDOM(bEl, blockMap.get(bid(bEl)), bumpRowIdx, patchBlock, pushUndo);
  const syncImageMeta = (bEl) => syncImageMetaDOM(bEl, blockMap.get(bid(bEl)), patchBlock);
  const commitLink = (url) => { const { ed, start, end } = pendingLink; if (applyLinkToRange(ed, start, end, url, syncEdited)) closeLinkPopover(false); };
  const emitMove = (bEl, before) => { const after = blockLoc(bEl), id = bid(bEl); pushUndo({ kind: 'move', blockId: id, before, after }); queueOp({ op: 'move', block_id: id, parent_id: after.parentId, after_id: after.afterId }); };
  const moveBlockSibling = (bEl, dir) => moveBlockSiblingDOM(bEl, dir, blockLoc, emitMove);

  const openFind = () => loadMenus().then((m) => m.handleEditorFind(loadFind, mCtx));

  const onRoot = (ev, fn) => root.addEventListener(ev, fn), onDoc = (ev, fn) => document.addEventListener(ev, fn, opt), onWin = (ev, fn) => window.addEventListener(ev, fn, opt);
  const clrDrop = () => $$('.is-drop-before,.is-drop-after,.is-drop-left,.is-drop-right,.is-drop-inside', root).forEach((n) => n.classList.remove('is-drop-before', 'is-drop-after', 'is-drop-left', 'is-drop-right', 'is-drop-inside'));
  const syncMetaCtl = (e, bEl) => {
    const cell = hit(e, '.table-cell-editable');
    if (cell) syncTableBlock(bEl, Number(cell.dataset.cellRow ?? -1));
    else if (hit(e, '[data-image-caption], [data-image-alt]')) syncImageMeta(bEl);
    else if (hit(e, '[data-code-caption]')) syncCodeCaptionDOM(bEl, blockMap.get(bid(bEl)), patchBlock);
    else return false;
    return true;
  };

  onRoot('focusin', (e) => {
    if (isPluginElement(e.target)) return;
    const bEl = hit(e, '[data-block-id]');
    if (!bEl || !hit(e, '.block-editable')) return;
    setPresenceBlock(pageTopic, bid(bEl));
    if (canEdit && !clipMod) loadClip();
    if (canEdit && !menusMod) loadMenus();
    if (btype(bEl) === 'code') { const ed = editableEl(bEl); if (ed && ed.children.length) ed.textContent = ed.textContent || ''; }
    bEl.dataset.editorState = 'warm';
  });
  onRoot('focusout', (e) => {
    if (isPluginElement(e.target)) return;
    const bEl = hit(e, '[data-block-id]');
    if (!bEl || bEl.dataset.rebuilding || (e.relatedTarget && (bEl.contains(e.relatedTarget) || slashPopover?.contains(e.relatedTarget)))) return;
    if (syncMetaCtl(e, bEl)) return;
    syncBlockTextModel(bEl, true);
    if (btype(bEl) === 'code') highlightCodeEl(editableEl(bEl));
    if (!blocksContainer.contains(e.relatedTarget)) {
      setPresenceBlock(pageTopic, '');
      if (leasedBlockId === bid(bEl)) setTimeout(() => { if (leasedBlockId === bid(bEl) && !blocksContainer.contains(document.activeElement) && !flushing && !pendingOps.length) releaseLease(); }, 150);
    }
  });
  onRoot('compositionstart', (e) => { const ed = hit(e, '.block-editable'); if (ed) ed.dataset.composing = 'true'; });
  onRoot('compositionend', (e) => { const ed = hit(e, '.block-editable'), bEl = ed?.closest('[data-block-id]'); if (!ed || !bEl) return; delete ed.dataset.composing; syncBlockTextModel(bEl, true); });
  onRoot('beforeinput', (e) => {
    if (isPluginElement(e.target)) return;
    if (!canEdit) { e.preventDefault(); return; }
    const ed = hit(e, '.block-editable,.table-cell-editable'); if (!ed || e.isComposing || ed.dataset.composing === 'true') return;
    const bid2 = !isStand && bid(hit(e, '[data-block-id]'));
    if (bid2 && (leasedBlockId !== bid2 || !leasedLeaseId) && !hasPendingLife(bid2) && !pendingOps.some((o) => o.block_id === leasedBlockId || o.into_id === leasedBlockId)) acquireLease(bid2);
    const fmts = { formatBold: 'b', formatItalic: 'i', formatUnderline: 'u' };
    if (e.inputType === 'historyUndo' || e.inputType === 'historyRedo') { e.preventDefault(); runUndo(e.inputType === 'historyRedo'); }
    else if (fmts[e.inputType]) { e.preventDefault(); applyToolbarFormat(fmts[e.inputType]); }
  });
  onRoot('input', (e) => {
    if (isPluginElement(e.target)) return;
    const bEl = hit(e, '[data-block-id]'); if (!bEl || syncMetaCtl(e, bEl)) return;
    const ed = hit(e, '.block-editable'); if (!ed || ed.dataset.composing === 'true') return;
    resetLeaseIdle();
    const caret = getCaretOffset(ed).anchor, nonCode = btype(bEl) !== 'code';
    const beforeCaret = nonCode ? splitSpansAt(readSpansFromDOM(ed), caret)[0].map((s) => (s.t === 'mention' || s.t === 'math' ? '\uFFFC' : (s.v || ''))).join('') : '';
    const slashMatch = nonCode ? /(?:^|\s)\/([^\s]*)$/.exec(beforeCaret) : null;
    if (slashMatch) {
      closeMentionMenu();
      const startOff = slashMatch.index + (slashMatch[0].startsWith('/') ? 0 : 1);
      if (!slashPopover || slashPopover.hidden || slashTargetBlockId !== bid(bEl)) openSlashMenu(bid(bEl), startOff);
      else slashStartOffset = startOff;
      slashEd = ed; slashEndOffset = caret; filterSlashMenu(slashMatch[1]);
    } else {
      closeSlashMenu();
      const m = nonCode ? /(?:^|\s)@([^\s@]*)$/.exec(beforeCaret) : null;
      if (m) openMentionMenu(bEl, m.index + (m[0].startsWith('@') ? 0 : 1), m[1]); else closeMentionMenu();
    }
    if (nonCode) {
      const mdHit = applyInlineMarkdownOnType(ed, e.inputType || '');
      if (mdHit?.isMath) loadMath().then((mm) => $$('.math-inline', ed).forEach((elM) => { if (elM.dataset.math === mdHit.expr) { clearChildren(elM); elM.append(mm.renderMathDOM(mdHit.expr, false)); } }));
    }
    if (!tryMarkdownRule(bEl)) syncBlockTextModel(bEl, true);
  });

  onDoc('copy', (e) => { if (!isOuterBlocked(e.target) && copyBlocks(e.clipboardData, false)) e.preventDefault(); });
  onDoc('cut', (e) => { if (!isOuterBlocked(e.target) && copyBlocks(e.clipboardData, true)) e.preventDefault(); });
  onDoc('paste', async (e) => {
    if (!canEdit || (selectedBlocks.size ? e.target?.closest?.(OUTER_SEL) : (isForeignInput(e.target) || !root.contains(e.target)))) return;
    const dt = e.clipboardData, bEl = hit(e, '[data-block-id]');
    const files = dt?.files?.length ? [...dt.files] : [...(dt?.items || [])].filter((i) => i.kind === 'file').map((i) => i.getAsFile()).filter(Boolean);
    if (files.length) {
      e.preventDefault();
      let afterId = bid(bEl) || null, replId = btype(bEl) === 'paragraph' ? afterId : null;
      for (const f of files) { const ins = await handleFileInsert(f, afterId, replId); if (bid(ins)) afterId = bid(ins); replId = null; }
      return;
    }
    const clip = { plain: dt?.getData('text/plain') || '', html: dt?.getData('text/html') || '' }, ed = hit(e, '.block-editable');
    if (clip.plain || clip.html || (ed && bEl)) e.preventDefault(); else return;
    const c = await loadClip();
    await c.handlePasteIntoEditor(clip, bEl, ed, {
      workspaceId: bootstrap.workspace_id, uploadFile: (b, n) => uploadPluginBlob(b, n, pageId),
      insertBlocksBatch, pushUndo, setText, hasSelection: () => selectedBlocks.size > 0,
      getSelectedBlocks: () => allBlocksInOrder().filter((n) => selectedBlocks.has(bid(n))),
      blockLoc, snapshotBlockItem, removeAll, clearSel, removeBlock, announce, isListType, syncBlockTextModel,
      lastBlockId: () => bid(blocksContainer.lastElementChild) || null,
    });
  });

  onDoc('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    const mod = e.metaKey || e.ctrlKey, key = e.key.toLowerCase();
    if ((canEdit || canComment) && toolbar && !toolbar.hidden && !e.target?.closest?.(OUTER_SEL) && (root.contains(e.target) || e.target === document.body)) {
      if (e.altKey && e.key === 'F10') { e.preventDefault(); lastToolbarEd = hit(e, '.block-editable,.table-cell-editable') || (e.target !== document.body ? e.target : null); focusElement($('button:not(.hidden)', toolbar)); return; }
      if (e.key === 'Escape') { toolbar.hidden = true; if (toolbar.contains(e.target) && lastToolbarEd) focusElement(lastToolbarEd); lastToolbarEd = null; return; }
    }
    if (mod && !e.shiftKey && !e.altKey && key === 'f' && (root.contains(e.target) || e.target === document.body)) { e.preventDefault(); openFind(); return; }
    if (isOuterBlocked(e.target)) return;
    const ed = hit(e, '.block-editable');
    if (selectedBlocks.size > 0) {
      if (e.key === 'Escape') { e.preventDefault(); clearSel(); return; }
      if (canEdit && (e.key === 'Backspace' || e.key === 'Delete')) { e.preventDefault(); deleteSelectedBlocks(); return; }
      if (mod && (key === 'c' || (key === 'x' && canEdit))) { e.preventDefault(); copyBlocks(null, key === 'x'); return; }
      if (e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown' || e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
        e.preventDefault(); const all = allBlockIds(), cur = all.indexOf(selectFocusId), nxt = cur + (e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 1);
        if (nxt >= 0 && nxt < all.length) selectRange(selectAnchorId || all[cur], all[nxt]); return;
      }
      if (!mod && !e.shiftKey && e.key.length === 1) clearSel();
    } else if (canEdit && (e.key === 'Backspace' || e.key === 'Delete') && hasCrossSel()) {
      e.preventDefault(); loadClip().then((c) => { const nat = c.getNativeCrossBlocks(blocksContainer, blockMap); if (nat) { applySelSet(new Set(nat.ordered.map(bid))); deleteSelectedBlocks(); } }); return;
    }
    if (mod && key === 'a' && (ed || (!e.target?.isContentEditable && (root.contains(e.target) || e.target === document.body)))) {
      const len = ed ? (ed.textContent || '').length : 0, c = ed && getCaretOffset(ed);
      if (!ed || !len || (c && Math.abs(c.focus - c.anchor) >= len)) { const all = allBlockIds(); if (all.length) { e.preventDefault(); selectAnchorId = all[0]; selectRange(all[0], all[all.length - 1]); return; } }
    }
    if (canEdit && mod && key === 'z' && !root.contains(e.target) && e.target === document.body) { e.preventDefault(); runUndo(e.shiftKey); }
  });

  onRoot('keydown', (e) => {
    if ((!canEdit && !canComment) || e.isComposing || e.keyCode === 229) return;
    const mod = e.metaKey || e.ctrlKey, key = e.key.toLowerCase(), ed = hit(e, '.block-editable'), bEl = hit(e, '[data-block-id]');
    if (mod && e.shiftKey && key === 'm') { e.preventDefault(); emit('metis:open-comments', bEl ? { blockId: bid(bEl) } : undefined); return; }
    if (!canEdit) return;
    if (linkPopover && !linkPopover.hidden && linkPopover.contains(e.target)) { if (e.key === 'Escape') { e.preventDefault(); closeLinkPopover(true); } return; }
    if (menusMod?.handleBlockMenuKeydown(e, blockMenu)) return;
    if (selectedBlocks.size) return;
    if (isPluginElement(e.target)) { if (mod && key === 'z' && !hit(e, 'input, textarea, select')) { e.preventDefault(); runUndo(e.shiftKey); } return; }
    if (!menusMod && slashTargetBlockId && e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); const tId = slashTargetBlockId, tEd = slashEd; loadMenus().then((m) => m.pendingSlashEnter(slashPopover, blockElById(tId), tEd, slashTrigger, (k, s, end) => { slashTargetBlockId = tId; slashEd = tEd; slashStartOffset = s; slashEndOffset = end; selectSlashOption(k); })); return; }
    if (menusMod?.stepPopoverKeydown(e, slashPopover, slashActiveIdx, (n) => { slashActiveIdx = n; }, (it) => selectSlashOption(it.dataset.insert), closeSlashMenu, ed)) return;
    if (menusMod?.stepPopoverKeydown(e, mentionPopover, mentionActiveIdx, (n) => { mentionActiveIdx = n; }, commitMention, closeMentionMenu, ed)) return;

    if (bEl && hit(e, '.table-cell-editable')) {
      if (handleTableCellKeydown(e, bEl, blocksContainer, {
        onExitBelow: () => { syncTableBlock(bEl); ensureEditableBelow(bEl, true); },
        onAddRow: (colIdx = 0) => {
          const tMod = blockMap.get(bid(bEl)); if (!tMod) return;
          const before = cloneProps(tMod.props);
          tMod.props = mutateTableStructure(bEl, tMod, 'row', canEdit);
          pushUndo({ kind: 'table-props', blockId: bid(bEl), before, after: cloneProps(tMod.props) });
          queueOp({ op: 'update_props', block_id: bid(bEl), patch: tMod.props });
          const lastTr = $$('tr', bEl).pop(), tc = lastTr && ($(`[data-cell-col="${colIdx}"]`, lastTr) || $('.table-cell-editable', lastTr));
          if (tc) focusElement(tc);
        },
      })) return;
    }
    if (bEl && e.target.classList?.contains('doc-equation') && (e.key === 'Enter' || e.key === ' ')) { e.preventDefault(); openEquation(bEl); return; }
    const stepArrow = (n) => !e.altKey && !mod && (e.key === 'ArrowUp' || e.key === 'ArrowDown') && stepAdjacentBlock(n, e.key === 'ArrowUp' ? -1 : 1) && (e.preventDefault(), true);
    if (bEl && hit(e, '[data-image-caption], [data-image-alt]')) { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); syncImageMeta(bEl); ensureEditableBelow(bEl, true); return; } if (stepArrow(bEl)) return; }
    if (bEl && !ed && (e.target.classList?.contains('doc-divider') || hit(e, '.doc-file-link'))) {
      if (e.key === 'Enter' && !hit(e, '.doc-file-link')) { e.preventDefault(); ensureEditableBelow(bEl, true); return; }
      if (e.key === 'Backspace' || e.key === 'Delete') { e.preventDefault(); deleteBlockAndFocus(bEl); return; }
      if (stepArrow(bEl)) return;
    }
    if (mod && key === 'z' && (ed || ((blocksContainer.contains(e.target) || e.target === slashTrigger) && !hit(e, 'input, textarea, select')))) { e.preventDefault(); runUndo(e.shiftKey); return; }
    if (mod && !e.shiftKey && (key === 'b' || key === 'i' || key === 'u' || key === 'e')) { e.preventDefault(); applyToolbarFormat(key === 'e' ? 'code' : key); return; }
    if (mod && !e.shiftKey && key === 'k' && (ed || hit(e, '.table-cell-editable')) && !window.getSelection()?.isCollapsed) { e.preventDefault(); e.stopPropagation(); applyToolbarFormat('link'); return; }
    if (!bEl || !ed) return;
    const id = bid(bEl), bt = btype(bEl);
    if (mod && e.altKey && '0123'.includes(e.key)) { e.preventDefault(); convertBlock(bEl, e.key === '0' ? 'paragraph' : 'heading', e.key === '0' ? {} : { level: Number(e.key) }); return; }
    if (mod && !e.shiftKey && key === 'd') { e.preventDefault(); const m = blockMap.get(id); if (m) insertNewBlock(m.type, id, cloneProps(m.props), { parentId: blockLoc(bEl).parentId, depth: Number(bEl.dataset.depth || 0) }); return; }
    if (mod && e.shiftKey && e.key === 'Backspace') { e.preventDefault(); deleteBlockAndFocus(bEl); return; }
    if (isListType(bt) && handleListKeydown(e, bEl, ed, listCtx)) return;
    if (mod && e.key === 'Enter' && bt === 'code') { e.preventDefault(); syncBlockTextModel(bEl, true); ensureEditableBelow(bEl, true); return; }
    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) { e.preventDefault(); moveBlockSibling(bEl, e.key === 'ArrowUp' ? -1 : 1); return; }
    const arrowDir = shouldCrossBlockArrow(e, ed);
    if (arrowDir) {
      if (e.shiftKey) { const all = allBlockIds(), idx = all.indexOf(id), nxt = idx + arrowDir; if (idx >= 0 && nxt >= 0 && nxt < all.length) { e.preventDefault(); e.stopPropagation(); selectAnchorId = id; selectRange(id, all[nxt]); return; } }
      if (stepAdjacentBlock(bEl, arrowDir)) e.preventDefault(); return;
    }
    if (e.key === 'Tab') { e.preventDefault(); if (bt === 'code') { if (handleCodeTab(e, ed)) syncBlockTextModel(bEl, true); return; } shiftDepth(bEl, ed, e.shiftKey ? -1 : 1); return; }
    if (e.key === 'Enter' && !e.shiftKey && bt !== 'code') {
      e.preventDefault();
      const spans = readSpansFromDOM(ed), totalLen = spansLength(spans);
      if ((bt === 'callout' || bt === 'blockquote' || bt === 'toggle') && !totalLen) { convertBlock(bEl, 'paragraph'); return; }
      const { anchor } = getCaretOffset(ed), snapped = $('[data-mention], .math-inline', ed) ? anchor : snapGraphemeOffset(ed.textContent || '', anchor, -1);
      if ((bt === 'toggle' || bEl.hasAttribute('data-open')) && bEl.dataset.open === 'true' && snapped >= totalLen) { insertChildParagraph(bEl); return; }
      if (bt === 'callout' && snapped >= totalLen) { ensureEditableBelow(bEl, true, true); return; }
      const [left, right] = splitSpansAt(spans, snapped); renderSpansToElement(ed, left);
      const modObj = blockMap.get(id); if (modObj) modObj.props = { ...modObj.props, text: left };
      const depth = Number(bEl.dataset.depth || 0), nextType = (bt === 'callout' || bt === 'blockquote') ? bt : 'paragraph';
      const nextProps = nextType === 'callout' ? { icon: modObj?.props?.icon || '', tone: modObj?.props?.tone || 'neutral', text: right } : nextType === 'blockquote' ? { ...(modObj?.props?.color ? { color: modObj.props.color } : {}), ...(modObj?.props?.bg ? { bg: modObj.props.bg } : {}), text: right } : { text: right };
      const newId = uuidv7(); insertSplit(bEl, newId, nextType, nextProps, depth);
      pushUndo({ kind: 'split', blockId: id, intoId: newId, before: spans, left, nextType, nextProps, depth, offset: snapped });
      queueOp({ op: 'split', block_id: id, offset: snapped, into_id: newId });
      return;
    }
    if (e.key === 'Backspace') {
      const { anchor, collapsed } = getCaretOffset(ed);
      if (collapsed && anchor === 0) {
        if (bt !== 'paragraph') { e.preventDefault(); convertBlock(bEl, 'paragraph'); return; }
        const prev = prevBlockSibling(bEl), isEmpty = !spansLength(readSpansFromDOM(ed));
        if (isEmpty && allBlocksInOrder().length > 1) { e.preventDefault(); deleteBlockAndFocus(bEl, -1); }
        else if (bid(prev) && editableEl(prev) && !isListType(btype(prev))) { e.preventDefault(); mergeBlocks(bEl, prev); }
      }
    }
    if (e.key === 'Delete') {
      const { anchor, collapsed } = getCaretOffset(ed), len = spansLength(readSpansFromDOM(ed));
      if (collapsed && anchor >= len) {
        if (!len && (!isListType(bt) || $$('.block-editable', ownContent(bEl)).length < 2) && allBlocksInOrder().length > 1) { e.preventDefault(); deleteBlockAndFocus(bEl, 1); return; }
        const next = nextBlockSibling(bEl);
        if (bid(next) && editableEl(next) && !isListType(btype(next))) { e.preventDefault(); mergeBlocks(next, bEl, anchor); }
      }
    }
  });

  onRoot('change', async (e) => {
    const fileInp = hit(e, '#editor-image-input, #editor-file-input');
    if (fileInp?.files?.length && pendingMedia) { const ctx = pendingMedia; pendingMedia = null; await uploadAndInsertMedia(fileInp.files[0], ctx.type, ctx.afterId, ctx.replaceId); return; }
    const cb = hit(e, '.todo-checkbox'), bEl = cb?.closest('[data-block-id]');
    if (!cb || !bEl || !canEdit) return;
    cb.closest('.todo-item')?.classList.toggle('done', cb.checked);
    syncListBlock(bEl, readListPropsFromDOM(bEl, 'todo', blockMap.get(bid(bEl))?.props), true, false);
  });

  onRoot('click', async (e) => {
    if (suppressClickClear) { suppressClickClear = false; return; }
    if (selectedBlocks.size && !hit(e, '[data-block-menu-trigger]')) clearSel();
    const togBtn = hit(e, '[data-toggle-btn]');
    if (togBtn) { const bEl = togBtn.closest('[data-block-id]'); if (bEl) setToggleOpen(bEl, bEl.dataset.open !== 'true', true); return; }
    const slashOpt = hit(e, '.slash-item[data-insert]');
    if (slashOpt) { selectSlashOption(slashOpt.dataset.insert); return; }
    if (hit(e, '#slash-trigger')) { slashPopover?.hidden ? openSlashMenu(null) : closeSlashMenu(); return; }
    const fmtBtn = hit(e, '#format-toolbar [data-fmt]');
    if (fmtBtn) { const f = fmtBtn.dataset.fmt; f === 'comment' ? openSelectionComment(blocksContainer) : applyToolbarFormat(f); return; }
    const mentionBtn = hit(e, '[data-mention-kind]');
    if (mentionBtn && mentionTargetBlockId) { commitMention(mentionBtn); return; }
    if (hit(e, '#link-remove-btn') && pendingLink) { commitLink(null); return; }
    if (e.target.id === 'page-empty-hint' || (e.target.classList?.contains('page-canvas') && canEdit)) {
      const last = allBlocksInOrder().pop(), lastEd = last && editableEl(last);
      if (lastEd) { focusElement(lastEd); setCaretOffset(lastEd, spansLength(readSpansFromDOM(lastEd))); } else insertNewBlock('paragraph', null, null, { silent: true });
      return;
    }
    const loadMoreBtn = hit(e, '#load-more-blocks');
    if (loadMoreBtn) { if (!(await (await loadMenus()).loadMorePageBlocks(loadMoreBtn, pageId, blockMap, blocksContainer, canEdit, mountPluginEl))) showToast('Unable to load more blocks'); return; }
    const menuTrigger = hit(e, '[data-block-menu-trigger]');
    if (menuTrigger && blockMenu) {
      menuTargetBlockId = menuTrigger.dataset.blockMenuTrigger;
      const bEl = blockElById(menuTargetBlockId);
      loadMenus().then((m) => m.openBlockMenu(blockMenu, menuTrigger, bEl, blockMap.get(menuTargetBlockId)));
      return;
    }
    const baction = hit(e, '#block-menu [data-baction]');
    if (baction && menuTargetBlockId) {
      (await loadMenus()).handleBlockAction(baction.dataset.baction, menuTargetBlockId, mCtx);
      return;
    }
    if (hit(e, '.math-inline') && canEdit && hit(e, '.block-editable')) { e.preventDefault(); e.stopPropagation(); }
    if (hit(e, '[data-col-resize],[data-image-width],.callout-icon,.table-actions button,.math-inline,.doc-equation,[data-action="copy-code"],.code-lang,[data-link-page-href]')) {
      (await loadMenus()).handleSecondaryClick(e, mCtx);
    }
  });

  onRoot('pointerdown', (e) => {
    if (isPluginElement(e.target) && !e.shiftKey) {
      const bEl = hit(e, '.block[data-block-id]');
      if (bEl?.draggable) { bEl.draggable = false; for (const ev of ['pointerup', 'pointercancel']) window.addEventListener(ev, () => { bEl.draggable = true; }, { once: true, capture: true }); }
      return;
    }
    const h = canEdit && hit(e, '[data-img-resize]');
    if (h && startImageResize(e, h.closest('[data-block-id]'), patchImgW)) return;
    if (clipMod) {
      clipMod.startPointerBlockSelect(e, blocksContainer, {
        getAnchor: () => selectAnchorId, hasSel: () => selectedBlocks.size > 0, setDragging: (v) => { dragSelecting = v; },
        select: (a, b, done) => { selectAnchorId = a; selectRange(a, b); if (done) { suppressClickClear = true; announce(`${selectedBlocks.size} blocks selected`); } },
        onDone: () => { suppressClickClear = true; setTimeout(() => { suppressClickClear = false; }, 0); announce(`${selectedBlocks.size} blocks selected`); },
      });
    } else if (canEdit) loadClip();
  });

  onRoot('dragstart', (e) => { if (dragSelecting) { e.preventDefault(); return; } const bEl = hit(e, '[data-block-id]'); if (bEl && canEdit) { dragBlockId = bid(bEl); e.dataTransfer?.setData('text/plain', dragBlockId); if (!menusMod) loadMenus(); } });
  onRoot('dragend', () => { dragBlockId = null; clrDrop(); });
  onRoot('submit', (e) => { if (e.target.id === 'link-popover' && pendingLink) { e.preventDefault(); commitLink($('#link-url-input', linkPopover)?.value || ''); } });
  onRoot('dragover', (e) => {
    if (menusMod) { menusMod.handleEditorDragOver(e, dragBlockId, mCtx); return; }
    if ((dragBlockId || (e.dataTransfer?.types?.includes('Files') && canEdit))) e.preventDefault();
  });
  onRoot('drop', async (e) => {
    if (!dragBlockId && e.dataTransfer?.files?.length && canEdit) {
      e.preventDefault(); let afterId = bid(hit(e, '[data-block-id]')) || null;
      for (const f of [...e.dataTransfer.files]) { const ins = await handleFileInsert(f, afterId); if (bid(ins)) afterId = bid(ins); }
      return;
    }
    if (!dragBlockId) return;
    const id = dragBlockId; dragBlockId = null;
    (await loadMenus()).handleEditorDrop(e, id, mCtx);
  });

  const runUndo = (isRedo) => runEditorUndo(isRedo, { undoStack, redoStack, blockElById, blockMap, container: blocksContainer, editCtx, isEditableNow, setText, queueOp, convertBlock, insertSplit, removeAll });

  $('.page-canvas-wrap')?.addEventListener('scroll', () => { if (toolbar) toolbar.hidden = true; }, { passive: true });
  onDoc('selectionchange', () => { clearTimeout(toolbarTimer); toolbarTimer = setTimeout(updateToolbar, 200); });
  onDoc('visibilitychange', () => { if (document.visibilityState === 'hidden') flushOps().then(() => releaseLease(true)); });
  onDoc('metis:focus-first-block', () => { const first = allBlocksInOrder()[0]; if (!first) insertNewBlock('paragraph', false); else focusEditable(first); });
  onDoc('metis:title-saving', (e) => { if (e.detail?.pageId === pageId && e.detail?.promise) titleSavePromise = e.detail.promise.finally(() => { if (titleSavePromise === e.detail.promise) titleSavePromise = null; }); });
  onDoc('metis:page-version', (e) => { if (e.detail?.pageId === pageId && typeof e.detail?.version === 'number') { pageVersion = Math.max(pageVersion, e.detail.version); if (versionPill) versionPill.dataset.pageVersion = pageVersion; if (blocksContainer) blocksContainer.dataset.pageVersion = pageVersion; } });
  onDoc('metis:db-view-change', (e) => { const det = e.detail || {}; if (det.blockId && det.viewId) patchBlock(det.blockId, { view_id: det.viewId }); });
  onDoc('metis:db-exit', (e) => { const bEl = e.detail?.blockId ? blockElById(e.detail.blockId) : null; if (bEl && e.detail?.dir) stepAdjacentBlock(bEl, e.detail.dir); });
  onWin('pagehide', () => flushPagehideKeepalive(pageUrl, pageVersion, connId, pendingOps, leasedBlockId, leasedLeaseId));
  onWin('offline', setOfflineReadOnly);
  onWin('online', () => { offlineSince = 0; hideStatusBanner(); applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); flushOps(); });
  onDoc('metis:acl-changed', (e) => { const f = e.detail; if (f?.revoked || f?.page_id === pageId) { revokedReadOnly = !!f?.revoked; applyEditableControls(isEditableNow()); showReloadBanner('Permissions updated.'); } });

  const unsubRT = subscribeRealtime([pageTopic], async (frame) => {
    if (frame.type === 'presence' && Array.isArray(frame.users)) { renderBlockPresence(blocksContainer, frame.users, bootstrap.user_id); return; }
    if (frame.type === 'lease' && frame.block_id) {
      const sameOrigin = frame.origin_conn && frame.origin_conn === connId, sameUserGranted = !frame.origin_conn && frame.state === 'granted' && frame.holder?.id === bootstrap.user_id;
      if (!sameOrigin && !sameUserGranted) renderRemoteLease(frame.block_id, frame.holder, frame.state === 'granted', frame.expires_at || '');
      return;
    }
    if (!frame) { savePageDraft(pageId, pendingOps); return showReloadBanner(); }
    if (frame.type !== 'inv' && frame.type !== 'resync') return;
    if (frame.type === 'inv' && (frame.origin_conn === connId || (frame.version && frame.version <= pageVersion))) return;
    if (frame.type === 'inv' && (frame.version || 0) - pageVersion > 50) { savePageDraft(pageId, pendingOps); return showReloadBanner(); }
    if (flushing) { pendingResync = true; return; }
    try { const snap = await get(snapUrl(frame.type === 'resync' ? 0 : pageVersion)); if (flushing) { pendingResync = true; return; } await applySnapshot(snap, true, pendingIds()); } catch { showReloadBanner(); }
  });
  const unsubSt = onRealtimeStatus((st) => { if (st === 'offline' && !navigator.onLine) setOfflineReadOnly(); });
  $$('.code-block pre code', blocksContainer).forEach(highlightCodeEl);
  decorateColumnResizers(blocksContainer, canEdit);
  for (const bEl of allBlocksInOrder()) if ($('.doc-plugin', bEl)) mountPluginEl(bEl, btype(bEl), blockMap.get(bid(bEl))?.props || {});
  const stopTheme = observePluginTheme(blocksContainer, blockMap, isEditableNow);
  const restoredOps = loadRetryOps(pageId);
  if (restoredOps.length) { pendingOps.push(...restoredOps); if (navigator.onLine) flushOps(); }
  if (!navigator.onLine) setOfflineReadOnly(); else { applyEditableControls(isEditableNow()); setVersionPill(pendingOps.length ? 'saving' : 'synced'); }
  onDoc('click', (e) => {
    if (blockMenu && !blockMenu.hidden && !blockMenu.contains(e.target) && !hit(e, '[data-block-menu-trigger]')) menusMod?.closeBlockMenu(blockMenu, e);
    if (slashPopover && !slashPopover.hidden && !slashPopover.contains(e.target) && !hit(e, '#slash-trigger')) closeSlashMenu();
    if (mentionPopover && !mentionPopover.hidden && !mentionPopover.contains(e.target) && !hit(e, '#format-toolbar') && !hit(e, '.callout-icon') && !hit(e, '#block-menu')) closeMentionMenu();
    if (linkPopover && !linkPopover.hidden && !linkPopover.contains(e.target) && !hit(e, '#format-toolbar')) closeLinkPopover(false);
  });
  nav.editor = {
    el: root,
    flush: async () => { while (pendingOps.length && navigator.onLine && !conflictBatch.length) { const before = pendingOps.length; await flushOps(); if (pendingOps.length >= before) break; } await releaseLease(true); },
    destroy: () => {
      nav.editor = null; ac.abort(); [flushTimer, ceilingTimer, toolbarTimer].forEach(clearTimeout);
      $('#find-replace-bar', root)?._findCtrl?.close?.();
      remoteLeases.destroy(); clearHeld(true); setPresenceBlock(pageTopic, ''); unsubRT(); unsubSt(); stopTheme();
      allBlocksInOrder().forEach((b) => unmountSubtree(b, blockMap));
    },
  };
}

mountEditor();
export default mountEditor;
