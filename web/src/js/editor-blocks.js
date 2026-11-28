// Pure DOM builders & block helpers for Metis D2/D3/D-UX editor (zero innerHTML for user content).

import { get, getCSRFToken } from './api.js';
import { $, $$, btn, clearChildren, copyText, el, emit, enc, focusElement, hit, setCE } from './dom.js';
import { focusElementAtEnd, getCaretOffset, readSpansFromDOM, renderSpansToElement, setCaretOffset, spansLength, splitSpansAt } from './spans.js';

function svgIcon(paths, size = 14) {
  const ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg');
  for (const [k, v] of Object.entries({ width: size, height: size, viewBox: '0 0 16 16', fill: 'none', stroke: 'currentColor', 'stroke-width': 1.5, 'stroke-linecap': 'round', 'aria-hidden': 'true' })) s.setAttribute(k, v);
  for (const [tag, attrs] of paths) {
    const p = document.createElementNS(ns, tag);
    for (const [k, v] of Object.entries(attrs)) p.setAttribute(k, v);
    s.appendChild(p);
  }
  return s;
}

const CALLOUT_D = {
  info: 'M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2Zm0 5.25v3.5M8 5.25h.01',
  tip: 'M6 12.5h4M6.5 14h3M5 7a3 3 0 1 1 6 0c0 1.4-.9 2.2-1.2 3.2H6.2C5.9 9.2 5 8.4 5 7Z',
  warning: 'M8 2.5 14 13H2L8 2.5ZM8 6.5v3M8 11.25h.01',
  note: 'M4 2.5h8v11l-4-2.5-4 2.5v-11Z',
  check: 'M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2Zm-2.5 6 1.8 1.8 3.2-3.6',
};
export const CALLOUT_ICONS = Object.keys(CALLOUT_D);
export const calloutIconSvg = (name) => svgIcon([['path', { d: CALLOUT_D[name] || CALLOUT_D.info }]], 14);

const CODE_TOK_RE = /(\/\/[^\n]*|#[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b(?:func|return|const|let|var|if|else|for|import|export|type|struct|async|await|function|SELECT|FROM|WHERE|true|false|null|nil)\b|\b\d+\b)/g;

export function highlightCodeEl(codeEl) {
  if (!codeEl || document.activeElement === codeEl) return;
  const raw = codeEl.textContent || '';
  if (!raw || raw.length > 16000) return;
  const frag = document.createDocumentFragment();
  let last = 0, m;
  CODE_TOK_RE.lastIndex = 0;
  while ((m = CODE_TOK_RE.exec(raw))) {
    if (m.index > last) frag.appendChild(document.createTextNode(raw.slice(last, m.index)));
    const t = m[0];
    frag.appendChild(el('span', { className: t[0] === '/' || t[0] === '#' ? 'tok-cmt' : t[0] === '"' || t[0] === "'" ? 'tok-str' : /\d/.test(t[0]) ? 'tok-num' : 'tok-kw', textContent: t }));
    last = m.index + t.length;
  }
  if (last < raw.length) frag.appendChild(document.createTextNode(raw.slice(last)));
  clearChildren(codeEl);
  codeEl.appendChild(frag);
}

export function formatByteSize(n) {
  let v = Number(n) || 0, u = 0;
  while (v >= 1024 && u < 3) { v /= 1024; u++; }
  return `${u ? v.toFixed(1) : v} ${'B,KB,MB,GB'.split(',')[u]}`;
}

export async function uploadEditorFile(file, pageId) {
  if (file.size > 26214400) throw new Error('File exceeds 25 MiB limit');
  const fd = new FormData(), csrf = getCSRFToken();
  fd.append('file', file, file.name || (file.type?.startsWith('image/') ? `pasted-image.${file.type.split('/')[1] || 'png'}` : 'pasted-file.bin'));
  fd.append('page_id', pageId);
  const resp = await fetch('/api/v1/files', { method: 'POST', headers: csrf ? { 'X-CSRF-Token': csrf } : {}, body: fd, credentials: 'same-origin' });
  if (!resp.ok) { const e = await resp.json().catch(() => null); throw new Error(e?.detail || e?.title || 'Upload failed'); }
  return resp.json();
}

function buildTableCell(tag, rowIdx, colIdx, spans, canEdit, isHeader) {
  const cell = el(tag, {
    ...(isHeader ? { scope: 'col' } : {}),
    ...(canEdit ? {
      className: 'table-cell-editable',
      contenteditable: 'plaintext-only',
      spellcheck: 'false',
      role: 'textbox',
      'aria-multiline': 'false',
      'aria-label': isHeader ? 'Table header cell' : 'Table cell',
      dataset: { cellRow: String(rowIdx), cellCol: String(colIdx) },
    } : {}),
  });
  renderSpansToElement(cell, spans || []);
  return cell;
}

const DEFAULT_TABLE_ROWS = [[[{ t: 'text', v: 'Column 1' }], [{ t: 'text', v: 'Column 2' }]], [[{ t: 'text', v: '' }], [{ t: 'text', v: '' }]]];

export const DEFAULT_BLOCK_PROPS = {
  'heading-1': ['heading', () => ({ level: 1, text: [] })],
  'heading-2': ['heading', () => ({ level: 2, text: [] })],
  'heading-3': ['heading', () => ({ level: 3, text: [] })],
  todo: ['todo', () => ({ checked: false, text: [] })],
  callout: ['callout', () => ({ icon: 'info', tone: 'neutral', text: [] })],
  code: ['code', () => ({ language: 'go', code: '' })],
  divider: ['divider', () => ({})],
  table: ['table', () => ({ header: true, rows: JSON.parse(JSON.stringify(DEFAULT_TABLE_ROWS)) })],
};

export function buildStaticTableWrap(props, canEdit) {
  const rows = Array.isArray(props?.rows) && props.rows.length ? props.rows : DEFAULT_TABLE_ROWS;
  const hasHeader = props?.header !== false;
  const table = el('table', 'db-table doc-static-table',
    el('caption', 'sr-only', 'Table')
  );
  if (hasHeader && rows.length > 0) {
    table.appendChild(el('thead', null, el('tr', null,
      rows[0].map((c, ci) => buildTableCell('th', 0, ci, c, canEdit, true))
    )));
  }
  const tbody = el('tbody');
  for (let ri = hasHeader ? 1 : 0; ri < rows.length; ri++) {
    tbody.appendChild(el('tr', { dataset: { rowIndex: String(ri) } },
      rows[ri].map((c, ci) => buildTableCell('td', ri, ci, c, canEdit, false))
    ));
  }
  table.appendChild(tbody);
  const wrap = el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Table' }, table);
  if (!canEdit) return [wrap];
  return [wrap, el('div', 'table-actions',
    [['+ Row', 'tableAddRow'], ['+ Column', 'tableAddCol'], ['- Row', 'tableDelRow'], ['- Column', 'tableDelCol']]
      .map(([txt, key]) => btn('btn-ghost btn-xs', txt, { dataset: { [key]: '' } }))
  )];
}

const edAttrs = (canEdit, label, field = 'text') => ({
  contenteditable: canEdit ? 'plaintext-only' : 'false',
  spellcheck: 'false',
  role: 'textbox',
  'aria-multiline': 'true',
  'aria-label': label,
  dataset: { field },
});

export function createBlockDOM(id, type, props = {}, depth = 0, canEdit = true) {
  const node = el('div', {
    className: 'block',
    id: `b-${id}`,
    draggable: canEdit ? 'true' : null,
    dataset: { blockId: id, blockType: type, blockVersion: '1', depth: String(depth), editorState: 'warm' },
  });
  if (canEdit) {
    node.appendChild(el('button', { className: 'block-handle', type: 'button', 'aria-label': 'Block menu', dataset: { blockMenuTrigger: id }, textContent: '⋮⋮' }));
  }
  const content = el('div', 'block-content');
  if (type === 'divider') {
    content.appendChild(el('hr', { className: 'doc-divider', role: 'separator' }));
  } else if (type === 'todo') {
    const tid = `todo-txt-${id}`;
    const cb = el('input', { type: 'checkbox', className: 'todo-checkbox', 'aria-labelledby': tid, checked: Boolean(props.checked), disabled: !canEdit });
    const span = el('span', { id: tid, className: 'todo-text block-editable', ...edAttrs(canEdit, 'To-do item') });
    renderSpansToElement(span, props.text || []);
    content.appendChild(el('ul', { className: 'todo-list', role: 'list' }, el('li', { className: `todo-item${props.checked ? ' done' : ''}` }, cb, span)));
  } else if (type === 'callout') {
    const ic = props.icon || 'info';
    const icon = el('span', { className: 'callout-icon', 'aria-hidden': 'true', title: canEdit ? 'Click to cycle callout icon' : null }, calloutIconSvg(ic));
    const body = el('div', { className: 'callout-body block-editable', ...edAttrs(canEdit, 'Callout') });
    renderSpansToElement(body, props.text || []);
    content.appendChild(el('aside', { className: `doc-callout tone-${props.tone || 'neutral'}`, dataset: { calloutIcon: ic }, role: 'note' }, icon, body));
  } else if (type === 'code') {
    const langTxt = props.language || 'text';
    const codeEl = el('code', { className: 'block-editable', ...edAttrs(canEdit, 'Code block', 'code'), dataset: { field: 'code', lang: langTxt }, textContent: props.code || '' });
    const langNode = canEdit ? el('button', { className: 'code-lang', type: 'button', 'aria-label': `${langTxt}, change code language`, textContent: langTxt }) : el('span', 'code-lang', langTxt);
    const capNode = canEdit ? el('input', { className: 'input-compact code-caption-inp', type: 'text', value: props.caption || '', placeholder: 'Caption…', 'aria-label': 'Code caption', dataset: { codeCaption: '' } }) : (props.caption ? el('span', 'code-caption', props.caption) : null);
    content.appendChild(el('div', 'code-block',
      el('div', 'code-header', el('span', 'code-header-left', langNode, capNode), btn('btn-xs', 'Copy', { dataset: { action: 'copy-code' } })),
      el('pre', 'code-pre', codeEl)));
    highlightCodeEl(codeEl);
  } else if (type === 'heading') {
    const lvl = props.level === 1 ? 1 : props.level === 3 ? 3 : 2;
    const h = el(lvl === 3 ? 'h3' : 'h2', { className: `doc-h${lvl} block-editable`, contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', 'aria-label': `Heading ${lvl}`, dataset: { field: 'text' } });
    renderSpansToElement(h, props.text || []);
    content.appendChild(h);
  } else if (type === 'image') {
    const fig = el('figure', 'doc-figure');
    if (props.file_id) {
      fig.appendChild(el('img', { className: 'doc-image', src: `/f/${props.file_id}`, alt: props.alt || '', width: props.width || null, height: props.height || null, loading: 'lazy' }));
      if (canEdit) {
        fig.appendChild(el('figcaption', { className: 'doc-figcaption doc-figcaption-edit', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-label': 'Image caption', textContent: props.caption || '', dataset: { imageCaption: '', placeholder: 'Add caption...' } }));
        fig.appendChild(el('div', 'doc-image-meta',
          el('input', { className: 'input-compact doc-image-alt', type: 'text', value: props.alt || '', placeholder: 'Alt text...', 'aria-label': 'Image alt text', dataset: { imageAlt: '' } }),
          el('span', { className: 'img-size-group', role: 'group', 'aria-label': 'Image width' },
            [['S', 240], ['M', 420], ['L', 580], ['Full', 720]].map(([l, w]) => btn('btn-ghost btn-xs', l, { dataset: { imageWidth: String(w) } })))));
      } else if (props.caption) {
        fig.appendChild(el('figcaption', 'doc-figcaption', props.caption));
      }
    } else {
      fig.appendChild(el('div', 'doc-media-empty', 'No image attached'));
    }
    content.appendChild(fig);
  } else if (type === 'file') {
    const box = el('div', 'doc-file');
    if (props.file_id) {
      box.appendChild(el('a', { className: 'doc-file-link', href: `/f/${props.file_id}`, download: props.name || 'file' },
        svgIcon([['path', { d: 'M4 2.5h5.5L12.5 5.5v8h-8.5z' }], ['path', { d: 'M9.5 2.5v3h3' }]], 13),
        el('span', 'doc-file-name', props.name || 'Attachment'),
        el('span', 'doc-file-meta', formatByteSize(props.size_bytes))
      ));
    } else {
      box.appendChild(el('span', 'doc-file-empty', 'Missing file attachment'));
    }
    content.appendChild(box);
  } else if (type === 'table') {
    for (const part of buildStaticTableWrap(props, canEdit)) content.appendChild(part);
  } else if (type === 'database') {
    content.appendChild(el('div', { className: 'empty-card', textContent: 'Loading database…', dataset: { collectionId: props.collection_id || '', viewId: props.view_id || '' } }));
  } else {
    const p = el('p', { className: 'doc-paragraph block-editable', ...edAttrs(canEdit, 'Paragraph') });
    renderSpansToElement(p, props.text || []);
    content.appendChild(p);
  }
  node.appendChild(el('div', 'block-body', content));
  return node;
}

export function readTablePropsFromDOM(blockEl, prevProps = {}, bumpRowIdx = -1) {
  const rows = [];
  for (const tr of $$('tr', blockEl)) {
    const rowCells = [];
    for (const cell of $$('th, td', tr)) rowCells.push(readSpansFromDOM(cell));
    if (rowCells.length > 0) rows.push(rowCells);
  }
  const prevVers = Array.isArray(prevProps?.row_versions) ? prevProps.row_versions : [];
  const row_versions = rows.map((_, i) => (Number(prevVers[i]) || 1) + (i === bumpRowIdx ? 1 : 0));
  return { header: prevProps?.header !== false, rows, row_versions };
}

export function mutateTableStructure(blockEl, mod, kind, canEdit) {
  const nextProps = readTablePropsFromDOM(blockEl, mod?.props);
  const cols = nextProps.rows[0]?.length || 2;
  if (kind === 'row') {
    nextProps.rows.push(Array.from({ length: cols }, () => []));
    nextProps.row_versions.push(1);
  } else if (kind === 'col') {
    nextProps.rows.forEach((r, idx) => {
      r.push(idx === 0 && nextProps.header ? [{ t: 'text', v: `Column ${cols + 1}` }] : []);
    });
  } else if (kind === 'del-row') {
    const minRows = nextProps.header ? 2 : 1;
    if (nextProps.rows.length > minRows) { nextProps.rows.pop(); nextProps.row_versions.pop(); }
  } else if (kind === 'del-col') {
    if (cols > 1) nextProps.rows.forEach((r) => { if (r.length > 1) r.pop(); });
  }
  const content = $('.block-content', blockEl);
  if (content) {
    clearChildren(content);
    for (const part of buildStaticTableWrap(nextProps, canEdit)) content.appendChild(part);
  }
  return nextProps;
}

export function handleTableCellKeydown(e, blockEl, blocksContainer, opts = {}) {
  const cell = hit(e, '.table-cell-editable');
  if (!cell) return false;
  const cells = $$('.table-cell-editable', blockEl), idx = cells.indexOf(cell);
  if (idx === -1) return false;
  if (e.key === 'Escape' || ((e.metaKey || e.ctrlKey) && e.key === 'Enter')) { e.preventDefault(); opts.onExitBelow?.(); return true; }
  if (e.key === 'Tab') {
    const next = cells[idx + (e.shiftKey ? -1 : 1)];
    if (next) { e.preventDefault(); focusElement(next); return true; }
    if (!e.shiftKey && opts.onAddRow) { e.preventDefault(); opts.onAddRow(0); return true; }
    return false;
  }
  if ((e.key === 'Enter' && !e.shiftKey) || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    const tr = cell.closest('tr'), col = Number(cell.dataset.cellCol || 0), rows = $$('tr', blockEl), delta = e.key === 'ArrowUp' ? -1 : 1;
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

export function positionPopover(pop, anchor, preferUp = false) {
  if (!pop || !anchor) return;
  const pR = (pop.offsetParent || document.body).getBoundingClientRect(), aR = anchor.getBoundingClientRect(), h = Math.min(pop.offsetHeight || 280, 310), below = window.innerHeight - aR.bottom;
  pop.style.top = `${(preferUp && aR.top > h + 12) || (below < h + 12 && aR.top > below) ? aR.top - pR.top - h - 4 : aR.bottom - pR.top + 4}px`;
  pop.style.left = `${Math.max(0, aR.left - pR.left)}px`;
}

export function filterSlashItems(pop, query, targetBlockEl) {
  if (!pop) return 0;
  const q = (query || '').trim().toLowerCase(), groups = new Set(), visible = [];
  let bestIdx = 0, bestRank = 99;
  for (const it of $$('.slash-item', pop)) {
    const label = (it.dataset.label || '').toLowerCase(), group = (it.dataset.group || '').toLowerCase(), aliases = (it.dataset.aliases || '').toLowerCase();
    const show = !q || `${label} ${group} ${aliases} ${(it.textContent || '').toLowerCase()}`.includes(q);
    it.hidden = !show; it.classList.remove('active'); it.setAttribute('aria-selected', 'false');
    if (!show) continue;
    const rank = !q ? 0 : label.startsWith(q) ? 0 : label.includes(q) ? 1 : aliases.split(/\s+/).some((t) => t.startsWith(q)) ? 2 : group.startsWith(q) ? 3 : 4;
    if (rank < bestRank) { bestRank = rank; bestIdx = visible.length; }
    visible.push(it);
    if (it.dataset.group) groups.add(it.dataset.group);
  }
  for (const h of $$('.slash-header[data-slash-group]', pop)) h.hidden = !groups.has(h.dataset.slashGroup);
  $('#slash-empty', pop)?.classList.toggle('hidden', visible.length > 0);
  const best = visible[bestIdx];
  if (best) { best.classList.add('active'); best.setAttribute('aria-selected', 'true'); }
  const ed = targetBlockEl ? $('.block-editable', targetBlockEl) : null;
  if (ed) best ? ed.setAttribute('aria-activedescendant', best.id) : ed.removeAttribute('aria-activedescendant');
  return bestIdx;
}

export async function mountInlineDatabase(contentEl, collId, viewId, pageId) {
  const resp = await fetch(`/api/v1/collections/${enc(collId)}/fragment?view_id=${enc(viewId || '')}&page_id=${enc(pageId || '')}`, { headers: { Accept: 'text/html' }, credentials: 'same-origin' });
  if (!resp.ok) throw new Error('Unable to load embedded database');
  const parsed = new DOMParser().parseFromString(await resp.text(), 'text/html').querySelector('section[data-island="dbview"]');
  if (!parsed) throw new Error('Invalid database fragment');
  const sec = document.importNode(parsed, true);
  clearChildren(contentEl);
  contentEl.appendChild(sec);
  await import('../islands/dbview.js');
  emit('metis:mount-dbview', { element: sec });
}

export function matchMarkdownPrefix(txt) {
  for (const [p, target, extra] of [
    ['### ', 'heading', { level: 3 }], ['## ', 'heading', { level: 2 }], ['# ', 'heading', { level: 1 }],
    ['[] ', 'todo', { checked: false }], ['- ', 'todo', { checked: false }],
    ['> ', 'callout', { icon: 'info', tone: 'neutral' }], ['---', 'divider', {}], ['```', 'code', { language: 'text' }],
  ]) if (txt === p || (p.endsWith(' ') && txt.startsWith(p))) return { target, extra, rest: txt.slice(p.length) };
  return null;
}

export function updateFloatingToolbar(toolbar, root, canEdit) {
  if (!toolbar || !canEdit) return;
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed || !sel.rangeCount) { toolbar.hidden = true; return; }
  const r = sel.getRangeAt(0), a = r.commonAncestorContainer, ed = (a.nodeType === 1 ? a : a.parentElement)?.closest('.block-editable');
  const rect = ed && root.contains(ed) && ed.dataset.field !== 'code' ? r.getBoundingClientRect() : null;
  if (!rect || (!rect.width && !rect.height)) { toolbar.hidden = true; return; }
  const { anchor, focus } = getCaretOffset(ed), s = Math.min(anchor, focus), e = Math.max(anchor, focus);
  const [, rest] = splitSpansAt(readSpansFromDOM(ed), s), [mid] = splitSpansAt(rest, e - s);
  for (const b of $$('[data-fmt]', toolbar)) {
    const f = b.dataset.fmt;
    const on = mid.length > 0 && (f === 'code' || f === 'link' ? mid.every((x) => x.t === f) : mid.every((x) => (x.m || []).includes(f)));
    b.setAttribute('aria-pressed', String(on));
  }
  toolbar.hidden = false;
  toolbar.style.top = `${Math.max(8, rect.top - 34)}px`;
  toolbar.style.left = `${Math.max(8, Math.min(window.innerWidth - 220, rect.left))}px`;
}

export function showDraftBanner(banner, msg, ops, actionLabel, onAction) {
  if (!banner) return;
  clearChildren(banner);
  const txt = (ops || []).map((o) => (o.text || []).map((s) => s?.v || '').join('') || o.patch?.code || '').filter(Boolean).join('\n');
  banner.append(el('span', null, msg),
    el('span', 'settings-inline-row',
      txt ? btn('btn-xs', 'Copy draft', { onClick: () => copyText(txt) }) : null,
      actionLabel && onAction ? btn('btn-xs', actionLabel, { onClick: onAction }) : null));
  banner.classList.remove('hidden');
}

const mentionCache = new Map();

export function stepPopoverKeydown(e, popover, activeIdx, onIdx, onSelect, onClose, ed) {
  if (!popover || popover.hidden) return false;
  const items = $$('.slash-item', popover).filter((i) => !i.hidden);
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    if (items.length) {
      const next = (activeIdx + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      onIdx(next);
      items.forEach((it, i) => { it.classList.toggle('active', i === next); it.setAttribute('aria-selected', i === next ? 'true' : 'false'); });
      items[next].scrollIntoView({ block: 'nearest' });
      if (ed && items[next].id) ed.setAttribute('aria-activedescendant', items[next].id);
    }
    return true;
  }
  if (e.key === 'Enter' && items[activeIdx]) { e.preventDefault(); onSelect(items[activeIdx]); return true; }
  if (e.key === 'Escape') { e.preventDefault(); onClose(); return true; }
  return false;
}

export async function filterMentionPopover(mentionPopover, blockEl, workspaceId, query = '') {
  if (!mentionPopover || !blockEl) return 0;
  const k = workspaceId || '_';
  if (!mentionCache.has(k)) {
    mentionCache.set(k, get(`/api/v1/search?type=person&limit=20&workspace_id=${enc(workspaceId || '')}`)
      .then((r) => (mentionCache.set(k, r?.results || []), mentionCache.get(k)))
      .catch((e) => { mentionCache.delete(k); throw e; }));
  }
  let items;
  try { items = await mentionCache.get(k); } catch { mentionPopover.hidden = true; return 0; }
  const q = query.trim().toLowerCase();
  const matched = items.filter((i) => !q || (i.name || i.title || '').toLowerCase().includes(q)).slice(0, 8);
  clearChildren(mentionPopover);
  mentionPopover.hidden = false;
  positionPopover(mentionPopover, blockEl, false);
  if (!matched.length) { mentionPopover.appendChild(el('div', 'nav-empty', 'No matching members')); return 0; }
  matched.forEach((item, idx) => {
    const name = item.name || item.title || 'Member';
    mentionPopover.appendChild(el('button', { className: `slash-item${idx === 0 ? ' active' : ''}`, id: `mention-opt-${idx}`, role: 'option', 'aria-selected': idx === 0 ? 'true' : 'false', type: 'button', textContent: `@${name}`, dataset: { mentionId: item.user_id || item.id || '', mentionName: `@${name}` } }));
  });
  return 0;
}

export function openLinkPopover(pop, info) {
  if (!pop || !info) return;
  const inp = $('#link-url-input', pop), r = info.rect;
  pop.hidden = false;
  if (r && (r.width || r.height)) { pop.style.top = `${Math.max(8, r.top - 40)}px`; pop.style.left = `${Math.max(8, Math.min(window.innerWidth - 310, r.left))}px`; }
  $('#link-remove-btn', pop)?.classList.toggle('hidden', !info.currentHref);
  if (inp) { inp.value = info.currentHref || 'https://'; focusElement(inp); inp.select(); }
}

export function openBlockMenu(menu, trigger, root) {
  if (!menu || !trigger || !root) return;
  const r = trigger.getBoundingClientRect(), rr = root.getBoundingClientRect();
  menu.hidden = false;
  menu.style.top = `${r.bottom - rr.top + 4}px`;
  menu.style.left = `${Math.max(8, r.left - rr.left)}px`;
  focusElement($('[role="menuitem"]', menu));
}

export function handleBlockMenuKeydown(e, menu) {
  if (!menu || menu.hidden || !menu.contains(e.target)) return false;
  const items = $$('[role="menuitem"]', menu), idx = items.indexOf(e.target);
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); if (items.length) focusElement(items[(idx + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]); return true; }
  if (e.key === 'Escape') { e.preventDefault(); menu.hidden = true; return true; }
  return false;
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

export function reconcileSnapshotBlocks(blocksContainer, blockMap, snap, canEdit, userId, renderLease) {
  const byId = (id) => $(`[data-block-id="${CSS.escape(id)}"]`, blocksContainer);
  for (const id of snap.deleted_block_ids || []) { blockMap.delete(id); byId(id)?.remove(); }
  for (const b of snap.blocks || []) {
    if (!b?.id) continue;
    const props = b.props || {};
    blockMap.set(b.id, { ...b, props });
    const ex = byId(b.id);
    if (ex) {
      ex.dataset.blockVersion = String(b.version || 1);
      ex.dataset.depth = String(b.depth || 0);
      if (ex.dataset.blockType !== b.type) ex.replaceWith(createBlockDOM(b.id, b.type, props, b.depth || 0, canEdit));
      else {
        const ed = $('.block-editable', ex);
        if (ed && b.type === 'code') ed.textContent = props.code || '';
        else if (ed) renderSpansToElement(ed, props.text || []);
        const cb = $('.todo-checkbox', ex);
        if (cb) { cb.checked = Boolean(props.checked); cb.closest('.todo-item')?.classList.toggle('done', Boolean(props.checked)); }
      }
    } else {
      $('#page-empty-hint', blocksContainer)?.remove();
      blocksContainer.appendChild(createBlockDOM(b.id, b.type, props, b.depth || 0, canEdit));
    }
  }
  const leaseMap = new Map((snap.leases || []).filter((l) => l.block_id && l.holder_id !== userId).map((l) => [l.block_id, l]));
  for (const bEl of $$('.block[data-block-id]', blocksContainer)) {
    const l = leaseMap.get(bEl.dataset.blockId);
    renderLease(bEl.dataset.blockId, l ? { id: l.holder_id, name: l.holder_name } : null, Boolean(l));
  }
}

export function bindLinkPageSearch(linkPopover, bootstrap) {
  let timer = null;
  $('#link-url-input', linkPopover)?.addEventListener('input', (e) => {
    const q = (e.target.value || '').trim(), box = $('#link-page-results', linkPopover);
    if (!box) return;
    clearTimeout(timer);
    if (!q || /^(https?:|mailto:|\/)/i.test(q)) { box.classList.add('hidden'); return; }
    timer = setTimeout(async () => {
      try {
        const res = await get(`/api/v1/search?q=${enc(q)}&limit=5&workspace_id=${enc(bootstrap.workspace_id || '')}`);
        clearChildren(box);
        for (const h of res?.results || []) box.appendChild(el('button', { className: 'ws-menu-item', type: 'button', role: 'option', textContent: h.title || 'Untitled', dataset: { linkPageHref: h.href || `/w/${bootstrap.workspace_slug}/p/${h.page_id}` } }));
        box.classList.toggle('hidden', !box.children.length);
      } catch {}
    }, 180);
  });
}

export async function loadMorePageBlocks(btn, pageId, blockMap, blocksContainer, canEdit) {
  btn.disabled = true;
  try {
    const snap = await get(`/api/v1/pages/${enc(pageId)}/snapshot?limit=200&offset=${blockMap.size}`);
    for (const b of snap?.blocks || []) {
      if (!b?.id || blockMap.has(b.id)) continue;
      blockMap.set(b.id, { ...b, props: b.props || {} });
      blocksContainer.appendChild(createBlockDOM(b.id, b.type, b.props || {}, b.depth || 0, canEdit));
    }
    if (!snap?.has_more) btn.parentElement?.remove();
    return true;
  } catch { return false; }
  finally { btn.disabled = false; }
}

export function renderRemoteLeaseDOM(bEl, holder, leased, editableNow) {
  if (!bEl) return;
  $('.lease-pill', bEl)?.remove();
  bEl.classList.toggle('is-leased', leased);
  setCE($('.block-editable', bEl), !leased && editableNow);
  if (leased && holder) {
    const body = $('.block-body', bEl) || bEl;
    body.insertBefore(el('div', 'lease-pill', el('span', { className: 'lease-dot', 'aria-hidden': 'true' }), el('span', { textContent: `${holder.name || 'Someone'} is editing` })), body.firstChild);
  }
}

export function stepBlockFocus(blocksContainer, blockEl, dir, onReachEnd) {
  const list = $$('.block[data-block-id]', blocksContainer);
  let idx = list.indexOf(blockEl);
  while (true) {
    idx += dir;
    if (idx < 0) { focusElementAtEnd($('#page-title-h1')); return true; }
    if (idx >= list.length) return dir > 0 && onReachEnd ? (onReachEnd(blockEl), true) : false;
    const t = list[idx];
    const ed = $('.block-editable', t);
    if (ed) { focusElement(ed); setCaretOffset(ed, dir < 0 ? spansLength(readSpansFromDOM(ed)) : 0); return true; }
    const cells = $$('.table-cell-editable', t);
    if (cells.length) { focusElement(cells[dir < 0 ? cells.length - 1 : 0]); return true; }
    const db = $('[data-island="dbview"]', t);
    const dbCells = db ? $$('.db-cell-editable', db) : [];
    const target = $('[data-image-caption], .doc-file-link', t) || (dbCells.length ? dbCells[dir < 0 ? dbCells.length - 1 : 0] : (db ? $('[data-db-add-row], .view-tab', db) : null));
    if (target) { focusElement(target); return true; }
    const hr = $('.doc-divider', t);
    if (hr) { hr.setAttribute('tabindex', '-1'); focusElement(hr); return true; }
  }
}
