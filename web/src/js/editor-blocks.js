// Hot-path DOM builders, list/table editors, markdown rules, sync, and block helpers (zero innerHTML for user content).

import { getCSRFToken, post, scopeUrl, uuidv7 } from './api.js';
import { focusBlockEdge, getBlock, getManifest, matchPasteTarget, mountBlockInstance, resolvePluginPaste, unmountBlockInstance, updateBlockInstance } from './block-registry.js';
import { buildStaticTableWrap, isListType, makeListProps, normalizeListItems, ownContent, readListPropsFromDOM, rebuildListBlockDOM, svgIcon, syncBlockVisualAttrs } from './core-blocks.js';
import { $, $$, aria, avatarClass, btn, clearChildren, copyText, el, emit, enc, focusElement, hit, setCE } from './dom.js';
import { ALLOWED_SCHEMES, focusElementAtEnd, getCaretOffset, isCaretAtEdge, readSpansFromDOM, renderSpansToElement, setCaretOffset, sliceSpans, snapGraphemeOffset, spansLength, spansPlainText, splitSpansAt } from './spans.js';

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
const isIME = (e) => !!(e.isComposing || e.keyCode === 229);

export const CONTAINER_TYPES = new Set(['toggle', 'callout', 'blockquote', 'bullet_list', 'numbered_list', 'todo', 'column']);
export const isContainerBlock = (bEl, mod = null) => {
  const bt = bEl?.dataset?.blockType || mod?.type || '';
  return CONTAINER_TYPES.has(bt) || (bt === 'heading' && (!!mod?.props?.toggleable || !!bEl?.hasAttribute('data-open')));
};

export const prevBlockSibling = (n) => { for (let c = n?.previousElementSibling; c; c = c.previousElementSibling) if (c.dataset?.blockId) return c; return null; };
export const nextBlockSibling = (n) => { for (let c = n?.nextElementSibling; c; c = c.nextElementSibling) if (c.dataset?.blockId) return c; return null; };

export function unmountSubtree(bEl, blockMap) {
  if (!bEl) return;
  for (const ch of $$('.block[data-block-id]', bEl)) {
    unmountBlockInstance(ch);
    blockMap?.delete(ch.dataset.blockId);
  }
  unmountBlockInstance(bEl);
}

export function startImageResize(e, bEl, onPatch) {
  const img = bEl && $('img.doc-image', ownContent(bEl)), h = hit(e, '[data-img-resize]');
  if (!img || !h) return false;
  e.preventDefault();
  const x0 = e.clientX, w0 = img.getBoundingClientRect().width || 420, prev = img.getAttribute('width'), pid = e.pointerId, ta = h.style.touchAction;
  let w = w0 | 0;
  h.style.touchAction = 'none';
  const bind = (on) => {
    try { h[`${on ? 'set' : 'release'}PointerCapture`]?.(pid); } catch {}
    ['pointermove', 'pointerup', 'pointercancel'].forEach((t, i) => document[`${on ? 'add' : 'remove'}EventListener`](t, i ? end : move));
  };
  const move = (ev) => { if (ev.pointerId === pid) { w = clamp(w0 + ev.clientX - x0, 160, 720) | 0; img.setAttribute('width', w); } };
  const end = (ev) => {
    if (ev.pointerId !== pid) return;
    h.style.touchAction = ta;
    bind(0);
    if (ev.type === 'pointercancel') prev ? img.setAttribute('width', prev) : img.removeAttribute('width');
    else if (w !== (w0 | 0)) onPatch(bEl.dataset.blockId, { width: w });
  };
  bind(1);
  return true;
}

export function syncImageMetaDOM(bEl, mod, onPatch) {
  const id = bEl?.dataset?.blockId, root = ownContent(bEl);
  if (!id || !mod) return;
  const cap = $('[data-image-caption]', root)?.textContent || '', altTxt = $('[data-image-alt]', root)?.value || '';
  $('img.doc-image', root)?.setAttribute('alt', altTxt);
  if ((mod.props?.caption || '') !== cap || (mod.props?.alt || '') !== altTxt) onPatch(id, { caption: cap, alt: altTxt });
}

export function syncCodeCaptionDOM(bEl, mod, onPatch) {
  const id = bEl?.dataset?.blockId, inp = bEl && $('[data-code-caption]', ownContent(bEl));
  if (id && mod && inp && (mod.props?.caption || '') !== (inp.value || '')) onPatch(id, { caption: inp.value || '' });
}

export function syncTableBlockDOM(bEl, mod, bumpRowIdx, onPatch, pushUndo) {
  const id = bEl?.dataset?.blockId;
  if (!id || !mod) return;
  const before = JSON.parse(JSON.stringify(mod.props || {})), nextProps = readTablePropsFromDOM(bEl, mod.props, bumpRowIdx);
  if (JSON.stringify(before.rows) === JSON.stringify(nextProps.rows)) return;
  pushUndo?.({ kind: 'table-props', blockId: id, before, after: JSON.parse(JSON.stringify(nextProps)), coalesce: true });
  onPatch(id, nextProps);
}

export async function uploadMediaProps(file, forcedType, pageId) {
  const f = (await uploadEditorFile(file, pageId))?.file;
  if (!f) throw new Error('missing file');
  const kind = forcedType || ((f.mime || file.type || '').startsWith('image/') ? 'image' : 'file');
  const props = kind === 'image' ? { file_id: f.id, alt: '', caption: '', width: f.width || 0, height: f.height || 0 } : { file_id: f.id, name: f.name || file.name, mime: f.mime || 'application/octet-stream', size_bytes: f.size_bytes || file.size };
  return { kind, props };
}

export async function uploadEditorFile(file, pageId) {
  if (file.size > 26214400) throw new Error('File exceeds 25 MiB limit');
  const fd = new FormData();
  fd.append('file', file, file.name || (file.type?.startsWith('image/') ? `pasted-image.${file.type.split('/')[1] || 'png'}` : 'pasted-file.bin'));
  fd.append('page_id', pageId);
  return post('/api/v1/files', fd);
}

export async function uploadPluginBlob(blob, name, pageId) {
  const f = blob instanceof File ? blob : new File([blob], name || 'asset.bin', { type: blob?.type || 'application/octet-stream' });
  const res = (await uploadEditorFile(f, pageId))?.file;
  if (!res) throw new Error('upload failed');
  return { id: res.id, url: scopeUrl(`/f/${res.id}`), size_bytes: res.size_bytes || f.size };
}

export function mountEditorPlugin(bEl, type, props, ctx) {
  const id = bEl?.dataset?.blockId;
  if (!id || !$('.doc-plugin', bEl)) return;
  const upload = (blob, name) => uploadPluginBlob(blob, name, ctx.pageId);
  mountBlockInstance(bEl, type || bEl.dataset.blockType, props ?? ctx.blockMap.get(id)?.props ?? {}, {
    blockId: id,
    pageId: ctx.pageId,
    workspaceId: ctx.workspaceId,
    readOnly: !ctx.isEditableNow(),
    commit: (patch, opts = {}) => {
      if (!ctx.isEditableNow()) return;
      const mod = ctx.blockMap.get(id);
      if (!mod) return;
      const fp = { ...(patch || {}) };
      for (const [k, p] of [['searchText', '_search_text'], ['markdown', '_markdown'], ['previewFileId', '_preview_file_id'], ['fileIds', '_file_ids']]) if (opts[k] !== undefined) fp[p] = opts[k];
      const before = JSON.parse(JSON.stringify(mod.props || {})), after = { ...mod.props, ...fp };
      if (JSON.stringify(before) === JSON.stringify(after)) return;
      mod.props = after;
      if (opts.undo !== false) ctx.pushUndo({ kind: 'plugin-props', blockId: id, before, after, coalesce: !!opts.coalesce });
      ctx.queueOp({ op: 'update_props', block_id: id, patch: fp });
    },
    files: { upload, url: (fid) => scopeUrl(`/f/${fid}`) },
    exit: (dir) => ctx.exit(bEl, dir === 'up' ? -1 : 1),
    toast: ctx.toast,
    announce: ctx.announce,
  });
}

export function flushPagehideKeepalive(pageUrl, pageVersion, connId, pendingOps, leasedBlockId, leasedLeaseId = '') {
  const csrf = getCSRFToken(), keep = (u, method, body) => fetch(scopeUrl(u), { method, headers: { ...(csrf ? { 'X-CSRF-Token': csrf } : {}), ...(body ? { 'Content-Type': 'application/json', 'Idempotency-Key': uuidv7() } : {}) }, body, credentials: 'same-origin', keepalive: true }).catch(() => {});
  if (pendingOps.length && navigator.onLine) {
    const batch = pendingOps.splice(0, 100).map((o) => (leasedLeaseId && leasedBlockId && (o.block_id === leasedBlockId || (o.op === 'merge' && o.into_id === leasedBlockId)) ? { ...o, lease_id: leasedLeaseId } : o));
    keep(`${pageUrl}/ops`, 'POST', JSON.stringify({ base_version: pageVersion, atomic: true, client_id: connId, ops: batch }));
  } else if (leasedBlockId) {
    keep(`${pageUrl}/leases/${enc(leasedBlockId)}?field=text&conn_id=${enc(connId)}${leasedLeaseId ? `&lease_id=${enc(leasedLeaseId)}` : ''}`, 'DELETE');
  }
}

export function observePluginTheme(blocksContainer, blockMap, isEditableNow) {
  const mo = new MutationObserver(() => {
    const ro = !isEditableNow();
    for (const bEl of $$('.block[data-block-id]', blocksContainer)) {
      if ($('.doc-plugin', bEl)) updateBlockInstance(bEl, blockMap.get(bEl.dataset.blockId)?.props || {}, { readOnly: ro });
    }
  });
  mo.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
  return () => mo.disconnect();
}

export async function insertFileOrPlugin(file, afterId, replaceId, ctx) {
  const hits = matchPasteTarget('file', file);
  if (hits.length) {
    const claimed = await resolvePluginPaste(hits, { kind: 'file', file }, { uploadFile: (b, n) => uploadPluginBlob(b, n, ctx.pageId) });
    if (claimed?.length) return ctx.insertClaimed(claimed, afterId, replaceId);
  }
  return ctx.uploadFallback(file, afterId, replaceId);
}

export function createBlockDOM(id, type, props = {}, depth = 0, canEdit = true) {
  const node = el('div', {
    className: 'block',
    id: `b-${id}`,
    draggable: canEdit ? 'true' : null,
    dataset: { blockId: id, blockType: type, blockVersion: 1, depth, editorState: 'warm' },
  });
  if (canEdit) {
    node.append(el('button', { className: 'block-handle', type: 'button', 'aria-label': 'Block menu', dataset: { blockMenuTrigger: id } }, svgIcon(['M5.5 4h.01M10.5 4h.01M5.5 8h.01M10.5 8h.01M5.5 12h.01M10.5 12h.01'], 12)));
  }
  const content = el('div', 'block-content');
  const def = getBlock(type);
  if (def?.render) def.render(content, props, { id, canEdit, depth });
  else {
    const mount = el('div', { className: 'doc-plugin', dataset: { pluginType: type, blockId: id, canEdit: canEdit ? 'true' : 'false' } });
    const fb = props._markdown || props._search_text || '';
    if (props._preview_file_id) mount.append(el('img', { className: 'doc-plugin-preview', src: scopeUrl(`/f/${props._preview_file_id}`), alt: fb || type, loading: 'lazy' }));
    else if (fb) mount.append(el('pre', 'doc-plugin-fallback', fb));
    else mount.append(el('div', 'doc-plugin-placeholder', `Loading ${type}…`));
    content.append(mount);
  }
  node.append(el('div', 'block-body', content));
  syncBlockVisualAttrs(node, props, type);
  return node;
}

export function readTablePropsFromDOM(blockEl, prevProps = {}, bumpRowIdx = -1) {
  const rows = $$('tr', ownContent(blockEl)).map((tr) => $$('th, td', tr).map(readSpansFromDOM)).filter((r) => r.length > 0);
  const prevVers = Array.isArray(prevProps?.row_versions) ? prevProps.row_versions : [];
  return { header: prevProps?.header !== false, rows, row_versions: rows.map((_, i) => (Number(prevVers[i]) || 1) + (i === bumpRowIdx ? 1 : 0)) };
}

export function mutateTableStructure(blockEl, mod, kind, canEdit) {
  const nextProps = readTablePropsFromDOM(blockEl, mod?.props);
  const cols = nextProps.rows[0]?.length || 2;
  if (kind === 'row') {
    nextProps.rows.push(Array.from({ length: cols }, () => []));
    nextProps.row_versions.push(1);
  } else if (kind === 'col') {
    nextProps.rows.forEach((r, idx) => { r.push(idx === 0 && nextProps.header ? [{ t: 'text', v: `Column ${cols + 1}` }] : []); });
  } else if (kind === 'del-row') {
    if (nextProps.rows.length > (nextProps.header ? 2 : 1)) { nextProps.rows.pop(); nextProps.row_versions.pop(); }
  } else if (kind === 'del-col' && cols > 1) {
    nextProps.rows.forEach((r) => { if (r.length > 1) r.pop(); });
  } else if (kind === 'toggle-header') {
    nextProps.header = !nextProps.header;
  }
  const content = ownContent(blockEl);
  if (content) { clearChildren(content); for (const part of buildStaticTableWrap(nextProps, canEdit)) content.append(part); }
  return nextProps;
}

export function handleTableCellKeydown(e, blockEl, blocksContainer, opts = {}) {
  if (isIME(e)) return false;
  const cell = hit(e, '.table-cell-editable'), root = ownContent(blockEl);
  if (!cell || cell.closest('[data-block-id]') !== blockEl) return false;
  const cells = $$('.table-cell-editable', root), idx = cells.indexOf(cell);
  if (idx === -1) return false;
  if (e.key === 'Escape' || ((e.metaKey || e.ctrlKey) && e.key === 'Enter')) { e.preventDefault(); opts.onExitBelow?.(); return true; }
  if (e.key === 'Tab') {
    const next = cells[idx + (e.shiftKey ? -1 : 1)];
    if (next) { e.preventDefault(); focusElement(next); return true; }
    if (!e.shiftKey && opts.onAddRow) { e.preventDefault(); opts.onAddRow(0); return true; }
    return false;
  }
  if ((e.key === 'Enter' && !e.shiftKey) || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    const tr = cell.closest('tr'), col = Number(cell.dataset.cellCol || 0), rows = $$('tr', root), delta = e.key === 'ArrowUp' ? -1 : 1;
    const nextTr = rows[rows.indexOf(tr) + delta], target = nextTr && $(`[data-cell-col="${col}"]`, nextTr);
    if (target) { e.preventDefault(); focusElement(target); return true; }
    if (e.key !== 'Enter' && blocksContainer && stepBlockFocus(blocksContainer, blockEl, delta, delta > 0 ? opts.onExitBelow : null)) { e.preventDefault(); return true; }
    if (e.key === 'Enter') {
      e.preventDefault();
      if ($$('.table-cell-editable', tr).every((c) => !(c.textContent || '').trim()) || !opts.onAddRow) opts.onExitBelow?.();
      else opts.onAddRow(col);
      return true;
    }
  }
  return false;
}

export async function mountInlineDatabase(contentEl, collId, viewId, pageId) {
  const resp = await fetch(scopeUrl(`/api/v1/collections/${enc(collId)}/fragment?view_id=${enc(viewId || '')}&page_id=${enc(pageId || '')}`), { headers: { Accept: 'text/html' }, credentials: 'same-origin' });
  if (!resp.ok) throw new Error('Unable to load embedded database');
  const parsed = new DOMParser().parseFromString(await resp.text(), 'text/html').querySelector('section[data-island="dbview"]');
  if (!parsed) throw new Error('Invalid database fragment');
  const sec = document.importNode(parsed, true);
  clearChildren(contentEl);
  contentEl.append(sec);
  await import('../islands/dbview.js');
  emit('metis:mount-dbview', { element: sec });
}

export function commitMarkdownRule(blockEl, onSync, onConvert, onDivider) {
  const ed = blockEl.dataset.blockType === 'paragraph' && $('.block-editable', ownContent(blockEl));
  const m = ed && matchMarkdownPrefix(ed.textContent || '');
  if (!m) return false;
  if (m.target === 'divider') { onDivider(blockEl); return true; }
  ed.textContent = m.rest;
  onSync(blockEl, true);
  onConvert(blockEl, m.target, m.extra);
  return true;
}

export function matchMarkdownPrefix(raw) {
  const txt = (raw || '').replace(/\u00A0/g, ' ');
  const ol = /^(\d+)[.)\]:-]\s(.*)$/.exec(txt);
  if (ol) return { target: 'numbered_list', extra: { start: Math.max(1, Math.min(9999, Number(ol[1]) || 1)) }, rest: ol[2] };
  for (const [p, target, extra] of [
    ['### ', 'heading', { level: 3 }], ['## ', 'heading', { level: 2 }], ['# ', 'heading', { level: 1 }],
    ['- [x] ', 'todo', { checked: true }], ['- [X] ', 'todo', { checked: true }], ['- [ ] ', 'todo', { checked: false }],
    ['[x] ', 'todo', { checked: true }], ['[X] ', 'todo', { checked: true }], ['[ ] ', 'todo', { checked: false }], ['[] ', 'todo', { checked: false }],
    ['- ', 'bullet_list', {}], ['* ', 'bullet_list', {}],
    ['> ', 'blockquote', {}], ['---', 'divider', {}], ['```', 'code', { language: 'text' }],
  ]) if (txt === p || (p.endsWith(' ') && txt.startsWith(p))) return { target, extra, rest: txt.slice(p.length) };
  return null;
}

const INLINE_RULES = [
  [/\[([^\]\n]+)\]\(([^)\s]+)\)$/, (m) => (ALLOWED_SCHEMES.test(m[2]) ? { t: 'link', href: m[2], v: m[1] } : null)],
  [/\*\*([^*\s][^*\n]*?[^*\s]|[^*\s])\*\*$/, (m) => ({ t: 'text', v: m[1], m: ['b'] })],
  [/~~([^~\s][^~\n]*?[^~\s]|[^~\s])~~$/, (m) => ({ t: 'text', v: m[1], m: ['s'] })],
  [/(?:^|[^*])\*([^*\s][^*\n]*?[^*\s]|[^*\s])\*$/, (m) => ({ t: 'text', v: m[1], m: ['i'] }), true],
  [/`([^`\n]+)`$/, (m) => ({ t: 'code', v: m[1] })],
  [/\$([^\s$][^$\n]{0,510}?[^\s$]|\S)\$$/, (m) => ({ t: 'math', v: m[1] })],
];

export function applyInlineMarkdownOnType(ed, inputType = '') {
  if (!ed || inputType.startsWith('delete') || inputType.startsWith('history')) return null;
  const { anchor, collapsed } = getCaretOffset(ed);
  if (!collapsed || anchor < 3) return null;
  const spans = readSpansFromDOM(ed), [before, after] = splitSpansAt(spans, anchor);
  const last = before[before.length - 1];
  if (!last || last.t !== 'text' || last.m?.length || last.c || last.bg) return null;
  const trailSpace = last.v.endsWith(' ') ? ' ' : '';
  if (!trailSpace) return null;
  const body = last.v.slice(0, -1);
  if (!body) return null;
  for (const [re, build, trimLead] of INLINE_RULES) {
    const m = re.exec(body);
    if (!m) continue;
    const rawMatch = trimLead && m[0][0] !== '*' ? m[0].slice(1) : m[0];
    const sp = build(m);
    if (!sp) continue;
    const prefix = body.slice(0, body.length - rawMatch.length);
    const ins = [
      ...(prefix ? [{ t: 'text', v: prefix }] : []),
      sp,
      ...(trailSpace ? [{ t: 'text', v: trailSpace }] : []),
    ];
    const nextSpans = [...before.slice(0, -1), ...ins, ...after];
    const nextCaret = anchor - rawMatch.length + (sp.t === 'math' ? 1 : sp.v.length);
    renderSpansToElement(ed, nextSpans);
    setCaretOffset(ed, nextCaret);
    return { isMath: sp.t === 'math', expr: sp.t === 'math' ? sp.v : '' };
  }
  return null;
}

export function buildConvertedProps(fromType, fromProps, targetType, extraProps, liveSpans, blockEl) {
  const { text, code, items: extraItems, ...meta } = extraProps || {};
  const srcItems = isListType(fromType) ? (blockEl ? readListPropsFromDOM(blockEl, fromType, fromProps).items : normalizeListItems(fromType, fromProps)) : null;
  if (isListType(targetType)) {
    let items;
    if (Array.isArray(extraItems) && extraItems.some((it) => spansLength(it?.text || []) > 0)) items = extraItems;
    else if (srcItems) items = normalizeListItems(targetType, { items: srcItems });
    else items = normalizeListItems(targetType, { text: text?.length ? text : (liveSpans || []), checked: !!meta.checked });
    const nextProps = makeListProps(targetType, items, meta.start);
    return { nextProps, opProps: targetType === 'numbered_list' ? { start: nextProps.start } : (targetType === 'todo' ? { checked: nextProps.checked } : {}) };
  }
  let spans = text?.length ? text : (liveSpans || []);
  if (srcItems && !text?.length) {
    spans = [];
    srcItems.forEach((it, i) => { if (i > 0) spans.push({ t: 'text', v: '\n' }); spans.push(...(it.text || [])); });
  }
  const nextProps = targetType === 'code' ? { language: meta.language || 'text', code: code || spansPlainText(spans) } : { ...meta, text: spans };
  return { nextProps, opProps: meta };
}

export function handleListKeydown(e, blockEl, ed, ctx) {
  if (isIME(e)) return false;
  const type = blockEl?.dataset?.blockType, root = ownContent(blockEl);
  if (!isListType(type) || !ed || ed.closest('[data-block-id]') !== blockEl) return false;
  const li = ed.closest('.todo-item, .list-item'), lis = $$('.todo-item, .list-item', root), idx = lis.indexOf(li);
  if (!li || idx < 0) return false;
  const mod = e.metaKey || e.ctrlKey, readProps = () => readListPropsFromDOM(blockEl, type, ctx.getProps(blockEl));
  const focusItem = (i, caretPos = 0) => {
    const eds = $$('.block-editable', root), target = eds[clamp(i, 0, eds.length - 1)];
    if (!target) return;
    focusElement(target);
    setCaretOffset(target, caretPos < 0 ? spansLength(readSpansFromDOM(target)) : caretPos);
  };
  const apply = (nextProps, focusIdx, caretPos = 0) => {
    rebuildListBlockDOM(blockEl, type, nextProps, ctx.canEdit);
    ctx.commitList(blockEl, nextProps, false);
    if (focusIdx !== null) focusItem(focusIdx, caretPos);
  };
  if (mod && e.key === 'Enter' && type === 'todo') {
    e.preventDefault();
    const cb = $('.todo-checkbox', li);
    if (cb) { cb.checked = !cb.checked; cb.dispatchEvent(new Event('change', { bubbles: true })); }
    return true;
  }
  if (e.key === 'Tab') {
    e.preventDefault();
    const props = readProps(), curD = props.items[idx]?.depth || 0, pos = getCaretOffset(ed).anchor;
    if (!props.items[idx]) return false;
    if (e.shiftKey) { if (curD > 0) { props.items[idx].depth = curD - 1; apply(props, idx, pos); } }
    else { const maxD = idx > 0 ? Math.min(4, (props.items[idx - 1].depth || 0) + 1) : 0; if (curD < maxD) { props.items[idx].depth = curD + 1; apply(props, idx, pos); } }
    return true;
  }
  if (!e.altKey && !mod && !e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
    const dir = e.key === 'ArrowUp' ? -1 : 1;
    if (isCaretAtEdge(ed, dir < 0 ? 'start' : 'end')) {
      if (lis[idx + dir]) { e.preventDefault(); focusItem(idx + dir, dir < 0 ? -1 : 0); return true; }
      if (ctx.stepAdjacent(blockEl, dir)) { e.preventDefault(); return true; }
    }
    return false;
  }
  if (e.key === 'Enter' && !e.shiftKey && !mod) {
    e.preventDefault();
    const props = readProps(), item = props.items[idx];
    if (!item) return false;
    if (spansLength(item.text) === 0) {
      if ((item.depth || 0) > 0) { item.depth -= 1; apply(props, idx, 0); return true; }
      if (props.items.length === 1) { ctx.convertToParagraph(blockEl); return true; }
      const before = props.items.slice(0, idx), after = props.items.slice(idx + 1);
      if (before.length) {
        apply(makeListProps(type, before, props.start), null);
        const pDom = ctx.ensureBelow(blockEl, true, true);
        if (after.length && pDom) { ctx.insertAfter(type, pDom.dataset.blockId, makeListProps(type, after, 1)); focusElement($('.block-editable', ownContent(pDom))); }
      } else {
        apply(makeListProps(type, after, props.start), null);
        ctx.insertBeforeParagraph(blockEl, []);
      }
      return true;
    }
    const { anchor } = getCaretOffset(ed), snapped = $('[data-mention], .math-inline', ed) ? anchor : snapGraphemeOffset(ed.textContent || '', anchor, -1);
    const [left, right] = splitSpansAt(item.text, snapped);
    props.items[idx].text = left;
    props.items.splice(idx + 1, 0, { text: right, depth: item.depth || 0, ...(type === 'todo' ? { checked: false } : {}) });
    apply(props, idx + 1, 0);
    return true;
  }
  if (e.key === 'Backspace') {
    const { anchor, collapsed } = getCaretOffset(ed);
    if (!collapsed || anchor !== 0) return false;
    e.preventDefault();
    const props = readProps();
    if (!props.items[idx]) return false;
    if ((props.items[idx].depth || 0) > 0) { props.items[idx].depth -= 1; apply(props, idx, 0); return true; }
    if (idx > 0) {
      const prev = props.items[idx - 1], joinPos = spansLength(prev.text);
      prev.text = [...prev.text, ...props.items[idx].text];
      props.items.splice(idx, 1);
      apply(props, idx - 1, joinPos);
      return true;
    }
    if (props.items.length === 1) { ctx.convertToParagraph(blockEl); return true; }
    const firstText = props.items[0].text;
    props.items.shift();
    if (type === 'todo') props.checked = !!props.items[0].checked;
    apply(props, null);
    ctx.insertBeforeParagraph(blockEl, firstText);
    return true;
  }
  if (e.key === 'Delete') {
    const { anchor, collapsed } = getCaretOffset(ed), len = spansLength(readSpansFromDOM(ed));
    if (!collapsed || anchor < len || idx >= lis.length - 1) return false;
    const props = readProps();
    if (!props.items[idx] || !props.items[idx + 1]) return false;
    e.preventDefault();
    props.items[idx].text = [...props.items[idx].text, ...props.items[idx + 1].text];
    props.items.splice(idx + 1, 1);
    apply(props, idx, len);
    return true;
  }
  return false;
}

const COMMENT_TARGET_SEL = '.block-editable,.table-cell-editable,[data-field="text"],.doc-static-table td,.doc-static-table th';
function findSelectionTarget(node, canEdit) {
  const elNode = node?.nodeType === 1 ? node : node?.parentElement;
  if (!elNode || (!canEdit && elNode.closest('.code-block,.code-pre'))) return null;
  const ed = elNode.closest(canEdit ? '.block-editable,.table-cell-editable' : COMMENT_TARGET_SEL);
  return ed && ed.dataset?.field !== 'code' ? ed : null;
}

export function updateFloatingToolbar(toolbar, root, canEdit, canComment = false) {
  if (!toolbar || (!canEdit && !canComment)) return;
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed || !sel.rangeCount) { toolbar.hidden = true; return; }
  const r = sel.getRangeAt(0), ed = findSelectionTarget(r.commonAncestorContainer, canEdit);
  const rect = ed && root.contains(ed) ? r.getBoundingClientRect() : null;
  if (!rect || (!rect.width && !rect.height)) { toolbar.hidden = true; return; }
  const { anchor, focus } = canEdit ? getCaretOffset(ed) : { anchor: 0, focus: 0 }, s = Math.min(anchor, focus), e = Math.max(anchor, focus);
  const [, mid] = canEdit ? sliceSpans(readSpansFromDOM(ed), s, e) : [null, []];
  for (const b of $$('[data-fmt]', toolbar)) {
    const f = b.dataset.fmt;
    if (f === 'comment') { b.classList.toggle('hidden', !canComment); continue; }
    b.classList.toggle('hidden', !canEdit);
    if (canEdit) {
      const on = mid.length > 0 && (f === 'color' ? mid.some((x) => x.c || x.bg) : (f === 'code' || f === 'link' ? mid.every((x) => x.t === f) : mid.every((x) => (x.m || []).includes(f))));
      aria(b, 'pressed', on);
    }
  }
  toolbar.hidden = false;
  toolbar.style.top = `${Math.max(8, rect.top - 34)}px`;
  toolbar.style.left = `${Math.max(8, Math.min(window.innerWidth - 240, rect.left))}px`;
}

export function renderBlockPresence(root, peers, myUserId) {
  if (!root) return;
  for (const n of $$('.block-peer-badge', root)) n.remove();
  const byBlock = new Map();
  for (const u of peers || []) {
    if (!u?.id || u.id === myUserId || !u.block_id) continue;
    if (!byBlock.has(u.block_id)) byBlock.set(u.block_id, []);
    byBlock.get(u.block_id).push(u);
  }
  for (const [bid, list] of byBlock) {
    const bEl = $(`[data-block-id="${CSS.escape(bid)}"]`, root);
    const body = bEl && ($('.block-body', bEl) || bEl);
    if (!body) continue;
    const u = list[0], name = (u.name || 'Member').trim();
    body.append(el('span', { className: `block-peer-badge ${avatarClass(u.color)}`, 'aria-hidden': 'true', title: list.map((x) => x.name || 'Member').join(', ') }, list.length > 1 ? `${name} +${list.length - 1}` : name));
  }
}

export function openSelectionComment(root) {
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed || !sel.rangeCount) return;
  const r = sel.getRangeAt(0), ed = findSelectionTarget(r.commonAncestorContainer, false);
  const bEl = ed?.closest?.('[data-block-id]');
  if (!ed || !bEl || (root && !root.contains(bEl))) return;
  const rawSel = sel.toString(), quote = [...rawSel.trim()].slice(0, 240).join('');
  if (!quote) return;
  const preR = document.createRange(), endR = document.createRange();
  preR.setStart(ed, 0); preR.setEnd(r.startContainer, r.startOffset);
  endR.setStart(ed, 0); endR.setEnd(r.endContainer, r.endOffset);
  const preTxt = preR.toString(), upToEnd = endR.toString(), full = ed.textContent || '';
  const lead = rawSel.length - rawSel.trimStart().length, trail = rawSel.length - rawSel.trimEnd().length;
  const start = [...preTxt].length + [...rawSel.slice(0, lead)].length;
  const end = Math.max(start, [...upToEnd].length - [...rawSel.slice(rawSel.length - trail)].length);
  emit('metis:open-comments', { blockId: bEl.dataset.blockId, anchor: { quote, start, end, prefix: [...preTxt].slice(-64).join(''), suffix: [...full.slice(upToEnd.length)].slice(0, 64).join('') } });
}

export function showDraftBanner(banner, msg, ops, actionLabel, onAction) {
  if (!banner) return;
  clearChildren(banner);
  const txt = (ops || []).map((o) => spansPlainText(o.text) || o.patch?.code || '').filter(Boolean).join('\n');
  banner.append(el('span', null, msg),
    txt || (actionLabel && onAction) ? el('span', 'settings-inline-row',
      txt ? btn('btn-xs', 'Copy draft', { onClick: () => copyText(txt) }) : null,
      actionLabel && onAction ? btn('btn-xs', actionLabel, { onClick: onAction }) : null) : null);
  banner.classList.remove('hidden');
}

export function applyEditableControlsDOM(ctx, editable, slashTrigger) {
  if (ctx.canEdit) setCE($('#page-title-h1'), editable);
  for (const bEl of $$('.block[data-block-id]', ctx.container)) {
    const c = ownContent(bEl);
    for (const ed of $$('.block-editable', c)) setCE(ed, editable && !bEl.classList.contains('is-leased'));
    if ($('.doc-plugin', c)) updateBlockInstance(bEl, ctx.blockMap.get(bEl.dataset.blockId)?.props || {}, { readOnly: !editable });
  }
  for (const n of $$('.table-cell-editable, .doc-figcaption-edit', ctx.container)) setCE(n, editable);
  for (const cb of $$('.todo-checkbox', ctx.container)) cb.disabled = !editable;
  if (slashTrigger) slashTrigger.disabled = !editable;
}

export function syncBlockDOM(blockEl, ctx, recordUndo = true, nextProps = null, coalesce = true) {
  const id = blockEl?.dataset?.blockId, mod = id && ctx.blockMap.get(id);
  if (!mod) return;
  if (nextProps || isListType(mod.type)) {
    const tp = mod.type, props = nextProps || readListPropsFromDOM(blockEl, tp, mod.props);
    const before = makeListProps(tp, normalizeListItems(tp, mod.props), mod.props?.start), after = JSON.parse(JSON.stringify(props || {}));
    if (JSON.stringify(before) === JSON.stringify(after)) return;
    mod.props = after;
    if (recordUndo) ctx.pushUndo({ kind: 'list-items', blockId: id, before, after, coalesce });
    ctx.queueOp({ op: 'update_props', block_id: id, patch: after });
    return;
  }
  const ed = $('.block-editable', ownContent(blockEl));
  if (!ed) return;
  if (mod.type === 'code') {
    const prev = mod.props?.code || '', next = ed.textContent || '';
    if (prev === next) return;
    mod.props = { ...mod.props, code: next };
    if (recordUndo) ctx.pushUndo({ kind: 'props', blockId: id, before: { code: prev }, after: { code: next }, coalesce: true });
    ctx.queueOp({ op: 'update_props', block_id: id, patch: { code: next } });
    return;
  }
  const prevSpans = mod.props?.text || [], nextSpans = readSpansFromDOM(ed);
  if (JSON.stringify(prevSpans) === JSON.stringify(nextSpans)) return;
  if (recordUndo) ctx.pushUndo({ kind: 'text', blockId: id, before: prevSpans, after: nextSpans, coalesce: true });
  mod.props = { ...mod.props, text: nextSpans };
  ctx.queueOp({ op: 'update_text', block_id: id, text: nextSpans });
  if (mod.type === 'heading') refreshTOCs(ctx.container);
}

export function shiftDepthDOM(blockEl, ed, delta, recordUndo, ctx) {
  const bt = blockEl.dataset.blockType;
  if (bt === 'column' || bt === 'column_list') return false;
  const depth = Number(blockEl.dataset.depth || 0), next = depth + delta;
  if (delta > 0) {
    const prevSib = prevBlockSibling(blockEl), pid = prevSib?.dataset?.blockId;
    if (!pid || prevSib.dataset.blockType === 'column_list') return false;
    let maxRel = 0;
    for (const ch of $$('.block[data-block-id]', blockEl)) maxRel = Math.max(maxRel, Number(ch.dataset.depth || 0) - depth);
    if (next + maxRel > 4) { ctx.toast('Maximum nesting depth is 5 levels'); return false; }
    mountBlockDOM(ctx.container, blockEl, pid, null);
  } else {
    const parentBlock = depth > 0 ? blockEl.parentElement?.closest('[data-block-id]') : null;
    if (!parentBlock?.parentElement || parentBlock.dataset.blockType === 'column') return false;
    parentBlock.parentElement.insertBefore(blockEl, parentBlock.nextSibling);
  }
  for (const n of [blockEl, ...$$('.block[data-block-id]', blockEl)]) {
    const d = Number(n.dataset.depth || 0) + delta;
    n.dataset.depth = d;
    const m = ctx.blockMap.get(n.dataset.blockId);
    if (m) m.depth = d;
  }
  const id = blockEl.dataset.blockId;
  if (recordUndo) ctx.pushUndo({ kind: 'indent', blockId: id, delta });
  ctx.queueOp({ op: delta > 0 ? 'indent' : 'outdent', block_id: id });
  if (ed) focusElement(ed);
  return true;
}

export function createRemoteLeaseManager(blockElById, isEditableNow) {
  const timers = new Map();
  const clear = (id) => { clearTimeout(timers.get(id)); timers.delete(id); };
  const render = (id, holder, leased, exp = '') => {
    if (!id) return;
    clear(id);
    renderRemoteLeaseDOM(blockElById(id), holder, leased, isEditableNow());
    if (leased) {
      const t = exp ? Date.parse(exp) : NaN;
      timers.set(id, setTimeout(() => render(id, null, false), Number.isFinite(t) ? clamp(t - Date.now() + 1500, 2000, 20000) : 16500));
    }
  };
  return { render, clear, destroy: () => { timers.forEach(clearTimeout); timers.clear(); } };
}

export function handleCodeTab(e, ed) {
  const { anchor, focus } = getCaretOffset(ed);
  const s = Math.min(anchor, focus), end = Math.max(anchor, focus), txt = ed.textContent || '';
  if (e.shiftKey) {
    const ls = txt.lastIndexOf('\n', Math.max(0, s - 1)) + 1;
    const cut = txt.slice(ls, ls + 2) === '  ' ? 2 : (txt[ls] === ' ' ? 1 : 0);
    if (!cut) return false;
    ed.textContent = txt.slice(0, ls) + txt.slice(ls + cut);
    setCaretOffset(ed, Math.max(ls, s - cut));
  } else {
    ed.textContent = `${txt.slice(0, s)}  ${txt.slice(end)}`;
    setCaretOffset(ed, s + 2);
  }
  return true;
}

export function refreshTOCs(blocksContainer) {
  if (!blocksContainer) return;
  const tocs = $$('.doc-toc', blocksContainer);
  if (!tocs.length) return;
  const headings = $$('.block[data-block-type="heading"]', blocksContainer).map((h) => {
    const c = ownContent(h), ed = $('.block-editable', c);
    const lvl = ed?.classList.contains('doc-h1') ? 1 : (ed?.classList.contains('doc-h3') ? 3 : 2);
    return { id: h.dataset.blockId, lvl, text: (ed?.textContent || '').trim() || 'Untitled' };
  });
  for (const toc of tocs) {
    clearChildren(toc);
    toc.append(el('div', 'doc-toc-title', 'Table of Contents'));
    if (!headings.length) { toc.append(el('p', 'doc-toc-empty', 'Add headings to populate the table of contents.')); continue; }
    toc.append(el('ul', 'doc-toc-list', headings.map((h) => el('li', `doc-toc-item doc-toc-l${h.lvl}`, el('a', { className: 'doc-toc-link', href: `#b-${h.id}`, textContent: h.text })))));
  }
}

export function decorateColumnResizers(blocksContainer, canEdit) {
  if (!blocksContainer) return;
  for (const list of $$('.block[data-block-type="column_list"] > .block-body > .block-children', blocksContainer)) {
    $$(':scope > .col-resize-handle', list).forEach((h) => h.remove());
    if (!canEdit) continue;
    const cols = $$(':scope > .block[data-block-type="column"]', list);
    for (let i = 0; i < cols.length - 1; i++) {
      list.insertBefore(el('button', { className: 'col-resize-handle', type: 'button', 'aria-label': 'Resize columns', title: 'Click to cycle column widths', dataset: { colResize: '' } }), cols[i + 1]);
    }
  }
}

const appendSnapBlock = (b, blockMap, blocksContainer, canEdit, onMountPlugin) => {
  const props = b.props || {};
  blockMap.set(b.id, { ...b, props });
  const dom = createBlockDOM(b.id, b.type, props, b.depth || 0, canEdit);
  mountBlockDOM(blocksContainer, dom, b.parent_id || null, null);
  if ($('.doc-plugin', ownContent(dom))) onMountPlugin?.(dom, b.type, props);
};

export function reconcileSnapshotBlocks(blocksContainer, blockMap, snap, canEdit, userId, renderLease, onMountPlugin, skipIds = null) {
  const byId = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  for (const id of snap.deleted_block_ids || []) {
    const old = byId(id);
    if (skipIds?.has(id) || old?.querySelector('[data-composing="true"]')) continue;
    blockMap.delete(id);
    if (old) { unmountSubtree(old, blockMap); old.remove(); }
  }
  for (const b of snap.blocks || []) {
    if (!b?.id) continue;
    const props = b.props || {}, ex = byId(b.id);
    if (skipIds?.has(b.id) || ex?.querySelector('[data-composing="true"]')) continue;
    if (ex) {
      blockMap.set(b.id, { ...b, props });
      ex.dataset.blockVersion = b.version || 1;
      ex.dataset.depth = b.depth || 0;
      if (ex.dataset.blockType !== b.type) {
        const ch = ex.querySelector(':scope>.block-body>.block-children');
        unmountSubtree(ex, blockMap);
        const dom = createBlockDOM(b.id, b.type, props, b.depth || 0, canEdit);
        if (ch) dom.querySelector(':scope>.block-body')?.append(ch);
        ex.replaceWith(dom);
        if ($('.doc-plugin', ownContent(dom))) onMountPlugin?.(dom, b.type, props);
      } else {
        updateBlockInstance(ex, props, { readOnly: !canEdit });
        syncBlockVisualAttrs(ex, props, b.type);
      }
    } else {
      $('#page-empty-hint', blocksContainer)?.remove();
      appendSnapBlock(b, blockMap, blocksContainer, canEdit, onMountPlugin);
    }
  }
  decorateColumnResizers(blocksContainer, canEdit);
  refreshTOCs(blocksContainer);
  const leaseMap = new Map((snap.leases || []).filter((l) => l.block_id && l.holder_id !== userId).map((l) => [l.block_id, l]));
  for (const bEl of $$('.block[data-block-id]', blocksContainer)) {
    const l = leaseMap.get(bEl.dataset.blockId);
    renderLease(bEl.dataset.blockId, l ? { id: l.holder_id, name: l.holder_name } : null, !!l, l?.expires_at || '');
  }
}

export function renderRemoteLeaseDOM(bEl, holder, leased, editableNow) {
  if (!bEl) return;
  const body = $('.block-body', bEl) || bEl;
  $('.lease-pill', ownContent(bEl))?.remove();
  $('.lease-pill', body)?.remove();
  bEl.classList.toggle('is-leased', leased);
  for (const ed of $$('.block-editable', ownContent(bEl))) setCE(ed, !leased && editableNow);
  if (leased && holder) {
    body.insertBefore(el('div', 'lease-pill', el('span', { className: 'lease-dot', 'aria-hidden': 'true' }), el('span', null, `${holder.name || 'Someone'} is editing`)), body.firstChild);
  }
}

export function placeBlockAtDOM(blocksContainer, bEl, loc, blockMap, queueOp) {
  mountBlockDOM(blocksContainer, bEl, loc.parentId, loc.afterId || '__start__');
  const pEl = loc.parentId && $(`[data-block-id="${CSS.escape(loc.parentId)}"]`, blocksContainer);
  const depth = pEl ? Number(pEl.dataset.depth || 0) + 1 : 0, id = bEl.dataset.blockId;
  bEl.dataset.depth = depth;
  const mod = blockMap.get(id);
  if (mod) mod.depth = depth;
  queueOp({ op: 'move', block_id: id, parent_id: loc.parentId, after_id: loc.afterId });
  focusElement($('.block-editable', ownContent(bEl)));
}

export function moveBlockSiblingDOM(blockEl, dir, getLoc, emitMove) {
  const parent = blockEl.parentElement, target = dir < 0 ? prevBlockSibling(blockEl) : nextBlockSibling(blockEl);
  if (!parent || !target?.dataset?.blockId) return;
  const before = getLoc(blockEl);
  parent.insertBefore(dir < 0 ? blockEl : target, dir < 0 ? target : blockEl);
  emitMove(blockEl, before);
  focusElement($('.block-editable', ownContent(blockEl)));
}

export function mountBlockDOM(blocksContainer, dom, parentId, afterId) {
  const byId = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  let container = blocksContainer;
  if (parentId) {
    const pEl = byId(parentId);
    if (pEl) {
      const body = pEl.querySelector(':scope>.block-body') || pEl;
      container = body.querySelector(':scope>.block-children') || el('div', 'block-children');
      if (!container.parentElement) body.append(container);
    }
  }
  const afterEl = afterId && afterId !== '__start__' ? byId(afterId) : null;
  if (afterId === '__start__') container.prepend(dom);
  else if (afterEl?.parentElement === container) container.insertBefore(dom, afterEl.nextSibling);
  else container.append(dom);
}

const hydrateBlock = (dom, tp, pr, ctx) => {
  if (tp === 'database' && pr.collection_id) mountInlineDatabase(ownContent(dom), pr.collection_id, pr.view_id || '', ctx.pageId).catch(() => {});
  else if ($('.doc-plugin', ownContent(dom))) ctx.mountPlugin?.(dom, tp, pr);
};

export function insertBlocksBatchDOM(blocks, baseLoc, ctx) {
  if (!ctx.canEdit || !blocks?.length) return { items: [], lastDom: null };
  $('#page-empty-hint', ctx.container)?.remove();
  const baseP = baseLoc?.parentId || null, baseD = Math.max(0, Number(baseLoc?.depth || 0));
  const pStack = [baseP], aStack = [baseLoc?.afterId ?? null], items = [];
  let prevRel = 0, lastDom = null;
  for (const mb of blocks) {
    const rel = clamp(Number(mb.depth) || 0, 0, Math.min(4 - baseD, prevRel + 1));
    const pId = rel === 0 ? baseP : pStack[rel - 1];
    const aId = aStack[rel] ?? null, isPrepend = aId === '__start__', exactAfter = isPrepend ? null : aId;
    const newId = ctx.uuid(), absD = baseD + rel, props = JSON.parse(JSON.stringify(mb.props || { text: [] }));
    const dom = createBlockDOM(newId, mb.type, props, absD, ctx.canEdit);
    mountBlockDOM(ctx.container, dom, pId, aId);
    ctx.blockMap.set(newId, { id: newId, type: mb.type, depth: absD, version: 1, props });
    ctx.queueOp({ op: 'insert', client_block_id: newId, ...(pId ? { parent_id: pId } : {}), after_id: exactAfter, type: mb.type, props, ...(exactAfter ? {} : { prepend: isPrepend }) });
    hydrateBlock(dom, mb.type, props, ctx);
    pStack[rel] = newId; aStack[rel] = newId; aStack[rel + 1] = null; prevRel = rel; lastDom = dom;
    items.push({ blockId: newId, parentId: pId, afterId: exactAfter, prepend: isPrepend, type: mb.type, depth: absD, props });
  }
  decorateColumnResizers(ctx.container, ctx.canEdit);
  refreshTOCs(ctx.container);
  if (lastDom) {
    const ed = $('.block-editable', ownContent(lastDom)) || $('.table-cell-editable', ownContent(lastDom));
    if (ed) { focusElement(ed); if (ed.classList.contains('block-editable')) setCaretOffset(ed, spansLength(readSpansFromDOM(ed))); }
    else {
      const tp = lastDom.dataset.blockType, isPlug = !!$('.doc-plugin', ownContent(lastDom));
      if (isPlug ? getManifest(tp)?.trailing_paragraph !== false : (getBlock(tp)?.trailingParagraph !== false)) ctx.ensureBelow(lastDom, !isPlug);
    }
  }
  return { items, lastDom };
}

export function restoreBlockItemsDOM(list, ctx) {
  let lastDom = null;
  for (const it of list) {
    const tp = it.type || 'paragraph', dp = it.depth || 0, pr = it.props || { text: [] };
    const dom = createBlockDOM(it.blockId, tp, pr, dp, ctx.canEdit);
    mountBlockDOM(ctx.container, dom, it.parentId, it.afterId || (it.prepend === false ? null : '__start__'));
    ctx.blockMap.set(it.blockId, { id: it.blockId, type: tp, depth: dp, version: 1, props: pr });
    ctx.queueOp({ op: 'restore', block_id: it.blockId });
    hydrateBlock(dom, tp, pr, ctx);
    lastDom = dom;
  }
  decorateColumnResizers(ctx.container, ctx.canEdit);
  refreshTOCs(ctx.container);
  return lastDom;
}

export function shouldCrossBlockArrow(e, ed) {
  if (e.altKey || e.metaKey || e.ctrlKey) return 0;
  if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
    const dir = e.key === 'ArrowUp' ? -1 : 1;
    return isCaretAtEdge(ed, dir < 0 ? 'start' : 'end', e.shiftKey) ? dir : 0;
  }
  if (e.shiftKey && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
    const dir = e.key === 'ArrowLeft' ? -1 : 1, { active } = getCaretOffset(ed), len = spansLength(readSpansFromDOM(ed));
    if (!len || (dir < 0 ? active === 0 : active >= len)) return dir;
  }
  return 0;
}

export function mergeBlocksDOM(srcEl, intoEl, focusAt, blockMap, removeBlock, queueOp) {
  const intoEd = $('.block-editable', ownContent(intoEl)), srcEd = $('.block-editable', ownContent(srcEl));
  if (!intoEd || !srcEd) return;
  const intoSpans = readSpansFromDOM(intoEd), srcSpans = readSpansFromDOM(srcEd), joinPos = focusAt ?? spansLength(intoSpans), srcId = srcEl.dataset.blockId;
  if (!spansLength(srcSpans)) removeBlock(srcEl, srcId);
  else {
    const combined = [...intoSpans, ...srcSpans], isCode = intoEl.dataset.blockType === 'code', intoId = intoEl.dataset.blockId, intoMod = blockMap.get(intoId);
    isCode ? (intoEd.textContent = spansPlainText(combined)) : renderSpansToElement(intoEd, combined);
    if (intoMod) intoMod.props = isCode ? { ...intoMod.props, code: intoEd.textContent } : { ...intoMod.props, text: combined };
    unmountSubtree(srcEl, blockMap);
    srcEl.remove(); blockMap.delete(srcId);
    queueOp({ op: 'merge', block_id: srcId, into_id: intoId });
  }
  focusElement(intoEd); setCaretOffset(intoEd, joinPos);
}

export function prunePendingForDelete(pendingOps, id) {
  for (let i = pendingOps.length - 1; i >= 0; i--) {
    const o = pendingOps[i];
    if (o.block_id !== id && o.client_block_id !== id && o.into_id !== id) continue;
    if (o.block_id === id && !o.lease_id && (o.op === 'update_text' || o.op === 'update_props')) { pendingOps.splice(i, 1); continue; }
    break;
  }
}

export function adjacentSurvivingBlocks(blocksContainer, removed) {
  const all = $$('.block[data-block-id]', blocksContainer), list = Array.isArray(removed) ? removed : [removed];
  const inside = (n) => list.some((r) => r === n || r.contains(n));
  const fi = all.indexOf(list[0]), li = all.indexOf(list[list.length - 1]);
  const prevEl = fi > 0 ? all.slice(0, fi).reverse().find((n) => !inside(n)) || null : null;
  const nextEl = li >= 0 ? all.slice(li + 1).find((n) => !inside(n)) || null : null;
  return [prevEl, nextEl];
}

export function focusAfterBlockDelete(blocksContainer, prevEl, nextEl, preferDir = -1, fallbackEl = null) {
  const target = preferDir > 0 ? (nextEl || prevEl) : (prevEl || nextEl);
  if (!target) { if (fallbackEl) focusElement(fallbackEl); return; }
  const dir = target === prevEl ? -1 : 1;
  if (!focusBlockEdge(target, dir)) stepBlockFocus(blocksContainer, target, dir);
}

export function stepBlockFocus(blocksContainer, blockEl, dir, onReachEnd) {
  const list = $$('.block[data-block-id]', blocksContainer);
  let idx = list.indexOf(blockEl);
  while (true) {
    idx += dir;
    if (idx < 0) { focusElementAtEnd($('#page-title-h1')); return true; }
    if (idx >= list.length) return dir > 0 && onReachEnd ? (onReachEnd(blockEl), true) : false;
    if (focusBlockEdge(list[idx], dir)) return true;
  }
}

export function runEditorUndo(isRedo, ctx) {
  const item = (isRedo ? ctx.redoStack : ctx.undoStack).pop();
  if (!item) return;
  (isRedo ? ctx.undoStack : ctx.redoStack).push(item);
  const target = isRedo ? item.after : item.before, bEl = ctx.blockElById(item.blockId);
  const ed = bEl && $('.block-editable', ownContent(bEl)), mod = ctx.blockMap.get(item.blockId);
  if (item.kind === 'text' && bEl && ed && mod) ctx.setText(item.blockId, ed, target || []);
  else if (item.kind === 'props' && bEl && mod && target) {
    if ('code' in target && ed) ed.textContent = target.code || '';
    else if ('width' in target) { const im = $('img.doc-image', ownContent(bEl)); if (im) target.width ? im.setAttribute('width', target.width) : im.removeAttribute('width'); }
    mod.props = { ...mod.props, ...target };
    if ('expression' in target) getBlock('equation')?.reconcile(bEl, mod.props, { readOnly: !ctx.isEditableNow() });
    syncBlockVisualAttrs(bEl, mod.props, bEl.dataset.blockType);
    ctx.queueOp({ op: 'update_props', block_id: item.blockId, patch: target });
  } else if ((item.kind === 'plugin-props' || item.kind === 'list-items' || item.kind === 'table-props') && bEl && mod && target) {
    const actCell = item.kind === 'table-props' && bEl.contains(document.activeElement) ? document.activeElement.closest('.table-cell-editable') : null;
    const ar = actCell?.dataset.cellRow, ac = actCell?.dataset.cellCol;
    mod.props = JSON.parse(JSON.stringify(target || {}));
    updateBlockInstance(bEl, mod.props, { readOnly: !ctx.isEditableNow() });
    if (actCell) {
      const tc = $(`[data-cell-row="${ar}"][data-cell-col="${ac}"]`, bEl) || $('.table-cell-editable', bEl);
      if (tc) focusElement(tc);
    }
    ctx.queueOp({ op: 'update_props', block_id: item.blockId, patch: mod.props });
  } else if (item.kind === 'convert' && bEl && target) ctx.convertBlock(bEl, target.type, target.props, false);
  else if (item.kind === 'indent' && bEl) shiftDepthDOM(bEl, ed, isRedo ? item.delta : -item.delta, false, ctx.editCtx);
  else if (item.kind === 'move' && bEl && target) placeBlockAtDOM(ctx.container, bEl, target, ctx.blockMap, ctx.queueOp);
  else if (item.kind === 'split' && bEl && ed && mod) {
    if (!isRedo) {
      const into = ctx.blockElById(item.intoId);
      if (into) { unmountSubtree(into, ctx.blockMap); into.remove(); }
      ctx.blockMap.delete(item.intoId);
      renderSpansToElement(ed, item.before);
      mod.props = { ...mod.props, text: item.before };
      ctx.queueOp({ op: 'merge', block_id: item.intoId, into_id: item.blockId });
      focusElement(ed); setCaretOffset(ed, item.offset);
    } else {
      renderSpansToElement(ed, item.left);
      mod.props = { ...mod.props, text: item.left };
      ctx.insertSplit(bEl, item.intoId, item.nextType, item.nextProps, item.depth);
      ctx.queueOp({ op: 'split', block_id: item.blockId, offset: item.offset, into_id: item.intoId });
    }
  } else if (item.kind === 'batch-replace') {
    ctx.removeAll(isRedo ? item.deleted : item.inserted, true);
    if (item.trimmed) {
      const tb = ctx.blockElById(item.trimmed.blockId), ted = tb && $('.block-editable', ownContent(tb));
      if (ted) ctx.setText(item.trimmed.blockId, ted, isRedo ? item.trimmed.after : item.trimmed.before);
    }
    const lastDom = restoreBlockItemsDOM(isRedo ? item.inserted : item.deleted, ctx.editCtx);
    if (lastDom) focusElement($('.block-editable', ownContent(lastDom)));
  } else if (item.kind === 'fn') {
    (isRedo ? item.redo : item.undo)?.();
  } else if (['batch-delete', 'batch-insert', 'insert', 'delete'].includes(item.kind)) {
    const list = item.items || [item], isIns = item.kind === 'insert' || item.kind === 'batch-insert';
    if (isIns ? !isRedo : isRedo) ctx.removeAll(list, true);
    else {
      const lastDom = restoreBlockItemsDOM(list, ctx.editCtx);
      if (item.kind !== 'batch-delete' && lastDom) focusElement($('.block-editable', ownContent(lastDom)));
    }
  }
  refreshTOCs(ctx.container);
}
