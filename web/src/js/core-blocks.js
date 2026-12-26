// Built-in Core Blocks registered onto Metis's unified BlockPlugin interface (ADR-030).
import { scopeUrl } from './api.js';
import { registerBlock } from './block-registry.js';
import { $, $$, btn, clearChildren, el, focusElement } from './dom.js';
import { VALID_COLORS, normalizeTableRows, readSpansFromDOM, renderSpansToElement, setCaretOffset, spansLength, spansPlainText } from './spans.js';

export const LIST_TYPES = new Set(['bullet_list', 'numbered_list', 'todo']);
export const isListType = (t) => LIST_TYPES.has(t);
export const ownContent = (b) => b?.querySelector(':scope>.block-body>.block-content') || $('.block-content', b) || b;

export function colWidthBucket(w) {
  const n = Number(w) || 0;
  if (n <= 0) return '';
  if (n <= 29) return '25';
  if (n <= 41) return '33';
  if (n <= 58) return '50';
  if (n <= 70) return '66';
  return '75';
}

export function syncBlockVisualAttrs(blockEl, props = {}, type = blockEl?.dataset?.blockType) {
  if (!blockEl) return;
  const setOrDel = (attr, val) => (val ? blockEl.setAttribute(attr, val) : blockEl.removeAttribute(attr));
  setOrDel('data-color', props?.color && VALID_COLORS.has(props.color) ? props.color : '');
  setOrDel('data-bg', props?.bg && VALID_COLORS.has(props.bg) ? props.bg : '');
  if (type === 'toggle' || (type === 'heading' && props?.toggleable)) {
    const open = !!props?.open;
    blockEl.setAttribute('data-open', open ? 'true' : 'false');
    const tb = blockEl.querySelector(':scope>.block-body>.block-content [data-toggle-btn]');
    tb?.setAttribute('aria-expanded', open ? 'true' : 'false');
    tb?.parentElement?.classList.toggle('is-open', open);
    const ch = blockEl.querySelector(':scope>.block-body>.block-children');
    if (ch) ch.hidden = !open;
  } else blockEl.removeAttribute('data-open');
  if (type === 'column') setOrDel('data-col-w', colWidthBucket(props?.width));
  else blockEl.removeAttribute('data-col-w');
}

export function normalizeListItems(type, props) {
  if (Array.isArray(props?.items) && props.items.length) {
    return props.items.map((it) => ({
      text: Array.isArray(it?.text) ? it.text : [],
      depth: Math.max(0, Math.min(4, Number(it?.depth) | 0)),
      ...(type === 'todo' ? { checked: !!it?.checked } : {}),
    }));
  }
  const base = { text: Array.isArray(props?.text) ? props.text : [], depth: 0 };
  return [type === 'todo' ? { ...base, checked: !!props?.checked } : base];
}

export const makeListProps = (type, items, start = 1) => (
  type === 'numbered_list' ? { start: Math.max(1, Number(start) || 1), items }
    : (type === 'todo' ? { checked: !!items[0]?.checked, items } : { items })
);

function formatOrderedMarker(depth, n) {
  const mode = depth % 3;
  if (mode === 1) {
    let v = n, s = '';
    while (v > 0) { v--; s = String.fromCharCode(97 + (v % 26)) + s; v = Math.floor(v / 26); }
    return `${s}.`;
  }
  if (mode === 2) {
    let v = n, s = '';
    for (const [sym, val] of [['m', 1000], ['cm', 900], ['d', 500], ['cd', 400], ['c', 100], ['xc', 90], ['l', 50], ['xl', 40], ['x', 10], ['ix', 9], ['v', 5], ['iv', 4], ['i', 1]]) {
      while (v >= val) { s += sym; v -= val; }
    }
    return `${s}.`;
  }
  return `${n}.`;
}

function computeOrderedMarkers(items, start = 1) {
  const counters = [0, 0, 0, 0, 0];
  return items.map((it) => {
    const d = Math.max(0, Math.min(4, Number(it.depth) | 0));
    for (let k = d + 1; k < 5; k++) counters[k] = 0;
    counters[d] = counters[d] === 0 ? (d === 0 && start > 1 ? start : 1) : counters[d] + 1;
    return formatOrderedMarker(d, counters[d]);
  });
}

export function renderListContent(content, type, props, { id, canEdit }) {
  const items = normalizeListItems(type, props), isTodo = type === 'todo', start = Math.max(1, Number(props?.start) || 1);
  const markers = type === 'numbered_list' ? computeOrderedMarkers(items, start) : null;
  const tag = type === 'numbered_list' ? 'ol' : 'ul';
  const cls = isTodo ? 'todo-list doc-list' : (type === 'numbered_list' ? 'doc-list doc-numbered-list' : 'doc-list doc-bullet-list');
  const label = isTodo ? 'To-do item' : (type === 'numbered_list' ? 'Numbered list item' : 'Bulleted list item');
  const listEl = el(tag, { className: cls, ...(tag === 'ul' ? { role: 'list' } : (start > 1 ? { start } : {})) });
  items.forEach((it, idx) => {
    const li = el('li', {
      className: isTodo ? `todo-item list-item${it.checked ? ' done' : ''}` : 'list-item',
      dataset: { itemIndex: idx, itemDepth: it.depth || 0 },
    });
    const tid = isTodo ? `todo-txt-${id}-${idx}` : null;
    const span = el('span', { ...(tid ? { id: tid } : {}), className: `${isTodo ? 'todo-text ' : ''}list-item-text block-editable`, ...edAttrs(canEdit, label) });
    renderSpansToElement(span, it.text || []);
    li.append(isTodo
      ? el('input', { type: 'checkbox', className: 'todo-checkbox', 'aria-labelledby': tid, checked: !!it.checked, disabled: !canEdit })
      : el('span', { className: 'list-marker', 'aria-hidden': 'true' }, markers ? markers[idx] : ''), span);
    listEl.append(li);
  });
  content.append(listEl);
}

export function readListPropsFromDOM(blockEl, type, prevProps = {}) {
  const items = $$('.todo-item, .list-item', ownContent(blockEl)).map((li) => {
    const ed = $('.block-editable', li);
    const depth = Math.max(0, Math.min(4, Number(li.dataset.itemDepth || 0)));
    const text = ed ? readSpansFromDOM(ed) : [];
    return type === 'todo' ? { text, checked: !!$('.todo-checkbox', li)?.checked, depth } : { text, depth };
  });
  return makeListProps(type, items.length ? items : normalizeListItems(type, {}), prevProps?.start);
}

export function rebuildListBlockDOM(blockEl, type, props, canEdit) {
  const content = ownContent(blockEl);
  if (!content) return;
  blockEl.dataset.rebuilding = '1';
  try {
    clearChildren(content);
    renderListContent(content, type, props, { id: blockEl.dataset.blockId || '', canEdit });
  } finally {
    delete blockEl.dataset.rebuilding;
  }
}

function serializeListBlock(type, props) {
  const items = normalizeListItems(type, props), start = Math.max(1, Number(props?.start) || 1);
  const markers = type === 'numbered_list' ? computeOrderedMarkers(items, start) : null;
  const tag = type === 'numbered_list' ? 'ol' : 'ul';
  const root = el(tag, tag === 'ol' && start > 1 ? { start } : null);
  const stack = [{ depth: -1, list: root }];
  for (let i = 0; i < items.length; i++) {
    const it = items[i], d = it.depth || 0;
    while (stack.length > 1 && stack[stack.length - 1].depth >= d) stack.pop();
    while (stack[stack.length - 1].depth < d - 1) {
      const sub = el(tag);
      (stack[stack.length - 1].list.lastElementChild || stack[stack.length - 1].list).append(sub);
      stack.push({ depth: stack[stack.length - 1].depth + 1, list: sub });
    }
    if (d > stack[stack.length - 1].depth && stack[stack.length - 1].list.lastElementChild) {
      const sub = el(tag);
      stack[stack.length - 1].list.lastElementChild.append(sub);
      stack.push({ depth: d, list: sub });
    }
    const li = el('li');
    renderSpansToElement(li, it.text || []);
    if (type === 'todo') li.prepend(el('input', { type: 'checkbox', ...(it.checked ? { checked: '' } : {}) }));
    stack[stack.length - 1].list.append(li);
  }
  const plain = items.map((it, i) => {
    const pad = '  '.repeat(it.depth || 0);
    const pfx = type === 'todo' ? `- [${it.checked ? 'x' : ' '}] ` : (type === 'numbered_list' ? `${markers[i]} ` : '- ');
    return `${pad}${pfx}${spansPlainText(it.text)}`;
  }).join('\n');
  return { node: root, plain };
}

export function svgIcon(ds, size = 14) {
  const ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg');
  for (const [k, v] of Object.entries({ width: size, height: size, viewBox: '0 0 16 16', fill: 'none', stroke: 'currentColor', 'stroke-width': 1.5, 'stroke-linecap': 'round', 'aria-hidden': 'true' })) s.setAttribute(k, v);
  for (const d of ds) { const p = document.createElementNS(ns, 'path'); p.setAttribute('d', d); s.append(p); }
  return s;
}

const CALLOUT_D = {
  info: 'M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2Zm0 5.25v3.5M8 5.25h.01',
  tip: 'M6 12.5h4M6.5 14h3M5 7a3 3 0 1 1 6 0c0 1.4-.9 2.2-1.2 3.2H6.2C5.9 9.2 5 8.4 5 7Z',
  warning: 'M8 2.5 14 13H2L8 2.5ZM8 6.5v3M8 11.25h.01',
  note: 'M4 2.5h8v11l-4-2.5-4 2.5v-11Z',
  check: 'M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2Zm-2.5 6 1.8 1.8 3.2-3.6',
  alert: 'M5.5 2h5L14 5.5v5L10.5 14h-5L2 10.5v-5L5.5 2ZM8 5v3.5M8 10.75h.01',
};
export const CALLOUT_ICONS = Object.keys(CALLOUT_D);
const TONE_IC = { neutral: 'note', warning: 'warning', success: 'check', danger: 'alert', accent: 'tip' };
export const calloutIconSvg = (name) => svgIcon([CALLOUT_D[name] || CALLOUT_D.info]);

const CODE_TOK_RE = /(\/\/[^\n]*|#[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b(?:func|return|const|let|var|if|else|for|import|export|type|struct|async|await|function|SELECT|FROM|WHERE|true|false|null|nil)\b|\b\d+\b)/g;

export function highlightCodeEl(codeEl) {
  if (!codeEl || document.activeElement === codeEl) return;
  const raw = codeEl.textContent || '';
  if (!raw || raw.length > 16000) return;
  const frag = document.createDocumentFragment();
  let last = 0, m;
  CODE_TOK_RE.lastIndex = 0;
  while ((m = CODE_TOK_RE.exec(raw))) {
    if (m.index > last) frag.append(raw.slice(last, m.index));
    const t = m[0];
    frag.append(el('span', t[0] === '/' || t[0] === '#' ? 'tok-cmt' : t[0] === '"' || t[0] === "'" ? 'tok-str' : /\d/.test(t[0]) ? 'tok-num' : 'tok-kw', t));
    last = m.index + t.length;
  }
  if (last < raw.length) frag.append(raw.slice(last));
  codeEl.replaceChildren(frag);
}

function formatByteSize(n) {
  let v = Number(n) || 0, u = 0;
  while (v >= 1024 && u < 3) { v /= 1024; u++; }
  return `${u ? v.toFixed(1) : v} ${'B,KB,MB,GB'.split(',')[u]}`;
}

const DEFAULT_TABLE_ROWS = [[[{ t: 'text', v: 'Column 1' }], [{ t: 'text', v: 'Column 2' }]], [[{ t: 'text', v: '' }], [{ t: 'text', v: '' }]]];

function buildTableCell(tag, rowIdx, colIdx, spans, canEdit, isHeader) {
  const cell = el(tag, {
    ...(isHeader ? { scope: 'col' } : {}),
    ...(canEdit ? { className: 'table-cell-editable', contenteditable: 'plaintext-only', spellcheck: 'false', dataset: { cellRow: rowIdx, cellCol: colIdx } } : {}),
  });
  renderSpansToElement(cell, spans || []);
  return cell;
}

export function buildStaticTableWrap(props, canEdit) {
  const rows = Array.isArray(props?.rows) && props.rows.length ? props.rows : DEFAULT_TABLE_ROWS;
  const hasHeader = props?.header !== false;
  const table = el('table', 'db-table doc-static-table', el('caption', 'sr-only', 'Table'));
  if (hasHeader && rows.length > 0) {
    table.append(el('thead', null, el('tr', null, rows[0].map((c, ci) => buildTableCell('th', 0, ci, c, canEdit, true)))));
  }
  const tbody = el('tbody');
  for (let ri = hasHeader ? 1 : 0; ri < rows.length; ri++) {
    tbody.append(el('tr', { dataset: { rowIndex: ri } }, rows[ri].map((c, ci) => buildTableCell('td', ri, ci, c, canEdit, false))));
  }
  table.append(tbody);
  const wrap = el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Table' }, table);
  if (!canEdit) return [wrap];
  return [wrap, el('div', 'table-actions',
    [['+ Row', 'tableAddRow'], ['+ Column', 'tableAddCol'], ['- Row', 'tableDelRow'], ['- Column', 'tableDelCol']].map(([t, k]) => btn('btn-ghost btn-xs', t, { dataset: { [k]: '' } })),
    btn('btn-ghost btn-xs', 'Header row', { 'aria-pressed': String(hasHeader), dataset: { tableToggleHeader: '' } }))];
}

const edAttrs = (canEdit, label, field = 'text') => ({
  contenteditable: canEdit ? 'plaintext-only' : 'false',
  spellcheck: 'false',
  role: 'textbox',
  'aria-multiline': 'true',
  'aria-label': label,
  dataset: { field },
});

function toggleCaretSvg() {
  const ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg');
  s.setAttribute('class', 'toggle-caret'); s.setAttribute('width', '10'); s.setAttribute('height', '10');
  s.setAttribute('viewBox', '0 0 12 12'); s.setAttribute('fill', 'currentColor'); s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS(ns, 'path'); p.setAttribute('d', 'M4 2.5 8.5 6 4 9.5Z'); s.append(p);
  return s;
}

const toggleBtnEl = (id, open, label) => el('button', {
  className: 'toggle-btn',
  type: 'button',
  'aria-expanded': open ? 'true' : 'false',
  'aria-label': label,
  dataset: { toggleBtn: id },
}, toggleCaretSvg());

const isSafeHttp = (u) => /^https?:\/\//i.test(String(u || ''));

function buildBookmarkEl(props) {
  const url = isSafeHttp(props?.url) ? String(props.url) : '';
  const meta = el('div', 'doc-bookmark-meta',
    el('div', 'doc-bookmark-title', props?.title || url || 'Bookmark'),
    props?.description ? el('div', 'doc-bookmark-desc', props.description) : null,
    el('div', 'doc-bookmark-url', props?.site_name ? `${props.site_name} · ${url}` : url));
  return el('a', { className: 'doc-bookmark', href: url || null, target: '_blank', rel: 'noopener noreferrer nofollow ugc' }, meta);
}

function buildEquationEl(props, canEdit) {
  const expr = String(props?.expression || '');
  const box = el('div', {
    className: 'doc-equation',
    role: 'region',
    'aria-label': 'Equation',
    dataset: { math: expr },
    ...(canEdit ? { tabindex: '0', title: 'Click or press Enter to edit equation' } : {}),
  }, expr ? el('span', 'm-expr m-display', expr) : el('span', 'doc-eq-empty', 'Empty equation — click to add LaTeX'));
  return box;
}

const withSpans = (tag, spans) => { const n = el(tag); renderSpansToElement(n, spans || []); return n; };

const putCaret = (ed, dir) => {
  if (!ed) return false;
  focusElement(ed);
  setCaretOffset(ed, dir < 0 ? spansLength(readSpansFromDOM(ed)) : 0);
  return true;
};

const edIn = (b) => $('.block-editable', ownContent(b));
const focusSel = (sel) => (b) => { const t = $(sel, ownContent(b)); return t ? (focusElement(t), true) : false; };
const focusTextBlock = (blockEl, dir) => putCaret(edIn(blockEl), dir);
const replaceContent = (b, ...nodes) => { const c = ownContent(b); if (c) { clearChildren(c); c.append(...nodes); } return c; };
const reconcileText = (blockEl, props) => {
  const ed = edIn(blockEl);
  if (ed) renderSpansToElement(ed, props?.text || []);
  syncBlockVisualAttrs(blockEl, props, blockEl.dataset.blockType);
};

let coreRegistered = false;

export function registerCoreBlocks() {
  if (coreRegistered) return;
  coreRegistered = true;

  registerBlock({
    type: 'paragraph',
    schemaVersion: 1,
    isText: true,
    defaultProps: () => ({ text: [] }),
    render: (content, props, { canEdit }) => {
      const p = el('p', { className: 'doc-paragraph block-editable', ...edAttrs(canEdit, 'Paragraph') });
      renderSpansToElement(p, props.text || []);
      content.append(p);
    },
    reconcile: reconcileText,
    focus: focusTextBlock,
    serialize: (p) => ({ node: withSpans('p', p.text), plain: spansPlainText(p.text) }),
  });

  const renderHeading = (content, props, { id, canEdit }) => {
    const lvl = props.level === 1 ? 1 : props.level === 3 ? 3 : 2;
    const h = el(lvl === 3 ? 'h3' : 'h2', { className: `doc-h${lvl} block-editable`, ...edAttrs(canEdit, `Heading ${lvl}`), dataset: { field: 'text', headingLevel: lvl } });
    renderSpansToElement(h, props.text || []);
    if (props.toggleable) content.append(el('div', `doc-heading-toggle${props.open ? ' is-open' : ''}`, toggleBtnEl(id, !!props.open, 'Toggle heading section'), h));
    else content.append(h);
  };

  registerBlock({
    type: 'heading',
    schemaVersion: 1,
    isText: true,
    variants: {
      'heading-1': () => ({ level: 1, text: [] }),
      'heading-2': () => ({ level: 2, text: [] }),
      'heading-3': () => ({ level: 3, text: [] }),
      'toggle-h1': () => ({ level: 1, text: [], toggleable: true, open: true }),
      'toggle-h2': () => ({ level: 2, text: [], toggleable: true, open: true }),
      'toggle-h3': () => ({ level: 3, text: [], toggleable: true, open: true }),
    },
    defaultProps: () => ({ level: 2, text: [] }),
    render: renderHeading,
    reconcile: (blockEl, props, meta) => {
      const c = ownContent(blockEl), wasTog = !!$('.doc-heading-toggle', c);
      if (wasTog !== !!props?.toggleable) {
        if (replaceContent(blockEl)) renderHeading(c, props || {}, { id: blockEl.dataset.blockId || '', canEdit: !meta?.readOnly });
      } else reconcileText(blockEl, props);
      syncBlockVisualAttrs(blockEl, props, 'heading');
    },
    focus: focusTextBlock,
    serialize: (p) => {
      const lvl = p.level === 1 ? 1 : p.level === 3 ? 3 : 2;
      return { node: withSpans(`h${lvl}`, p.text), plain: `${'#'.repeat(lvl)} ${spansPlainText(p.text)}` };
    },
  });

  registerBlock({
    type: 'toggle',
    schemaVersion: 1,
    isText: true,
    defaultProps: () => ({ text: [], open: true }),
    render: (content, props, { id, canEdit }) => {
      const title = el('div', { className: 'toggle-title block-editable', ...edAttrs(canEdit, 'Toggle') });
      renderSpansToElement(title, props.text || []);
      content.append(el('div', `doc-toggle${props.open ? ' is-open' : ''}`, toggleBtnEl(id, !!props.open, 'Toggle section'), title));
    },
    reconcile: reconcileText,
    focus: focusTextBlock,
    serialize: (p) => ({ node: el('details', p.open ? { open: '' } : null, withSpans('summary', p.text)), plain: spansPlainText(p.text) }),
  });

  registerBlock({
    type: 'blockquote',
    schemaVersion: 1,
    isText: true,
    defaultProps: () => ({ text: [] }),
    render: (content, props, { canEdit }) => {
      const bq = el('blockquote', { className: 'doc-blockquote block-editable', ...edAttrs(canEdit, 'Quote') });
      renderSpansToElement(bq, props.text || []);
      content.append(bq);
    },
    reconcile: reconcileText,
    focus: focusTextBlock,
    serialize: (p) => ({ node: withSpans('blockquote', p.text), plain: `> ${spansPlainText(p.text)}` }),
  });

  registerBlock({
    type: 'column_list',
    schemaVersion: 1,
    defaultProps: () => ({}),
    render: (content) => content.append(el('div', { className: 'doc-column-list-hdr', 'aria-label': 'Columns' })),
    serialize: () => ({ node: null, plain: '' }),
  });

  registerBlock({
    type: 'column',
    schemaVersion: 1,
    defaultProps: () => ({ width: 0 }),
    render: (content) => content.append(el('div', { className: 'doc-column-hdr', 'aria-label': 'Column' })),
    reconcile: (blockEl, props) => syncBlockVisualAttrs(blockEl, props, 'column'),
    serialize: () => ({ node: null, plain: '' }),
  });

  registerBlock({
    type: 'equation',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({ expression: '' }),
    render: (content, props, { canEdit }) => content.append(buildEquationEl(props, canEdit)),
    reconcile: (b, p, m) => replaceContent(b, buildEquationEl(p, !m?.readOnly)),
    focus: focusSel('.doc-equation'),
    serialize: (p) => { const s = `$$${p.expression || ''}$$`; return { node: el('p', null, s), plain: s }; },
  });

  registerBlock({
    type: 'toc',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({}),
    render: (content) => content.append(el('nav', { className: 'doc-toc', 'aria-label': 'Table of contents' }, el('div', 'doc-toc-title', 'Table of Contents'), el('p', 'doc-toc-empty', 'Add headings to populate the table of contents.'))),
    serialize: () => ({ node: null, plain: '' }),
  });

  registerBlock({
    type: 'bookmark',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({ url: '' }),
    render: (content, props) => content.append(buildBookmarkEl(props)),
    reconcile: (b, p) => replaceContent(b, buildBookmarkEl(p)),
    focus: focusSel('.doc-bookmark'),
    serialize: (p) => ({ node: isSafeHttp(p.url) ? el('a', { href: p.url }, p.title || p.url) : null, plain: p.url || '' }),
  });

  const registerListType = (type) => {
    registerBlock({
      type,
      schemaVersion: 1,
      isText: true,
      isList: true,
      defaultProps: () => (type === 'numbered_list'
        ? { start: 1, items: [{ text: [], depth: 0 }] }
        : (type === 'todo' ? { checked: false, items: [{ checked: false, text: [], depth: 0 }] } : { items: [{ text: [], depth: 0 }] })),
      render: (content, props, ctx) => renderListContent(content, type, props, ctx),
      reconcile: (blockEl, props, meta) => {
        const next = makeListProps(type, normalizeListItems(type, props), props?.start);
        if (JSON.stringify(readListPropsFromDOM(blockEl, type, props)) !== JSON.stringify(next)) rebuildListBlockDOM(blockEl, type, next, !meta?.readOnly);
      },
      readProps: (blockEl, prev) => readListPropsFromDOM(blockEl, type, prev),
      focus: (blockEl, dir) => {
        const eds = $$('.block-editable', ownContent(blockEl));
        return putCaret(eds[dir < 0 ? eds.length - 1 : 0], dir);
      },
      serialize: (p) => serializeListBlock(type, p),
    });
  };
  registerListType('bullet_list');
  registerListType('numbered_list');
  registerListType('todo');

  registerBlock({
    type: 'callout',
    schemaVersion: 1,
    isText: true,
    defaultProps: () => ({ icon: '', tone: 'neutral', text: [] }),
    render: (content, props, { canEdit }) => {
      const tone = props.tone || 'neutral', ic = props.icon || TONE_IC[tone] || 'info';
      const icon = el('span', { className: 'callout-icon', 'aria-hidden': 'true', title: canEdit ? 'Callout icon' : null }, calloutIconSvg(ic));
      const body = el('div', { className: 'callout-body block-editable', ...edAttrs(canEdit, 'Callout') });
      renderSpansToElement(body, props.text || []);
      content.append(el('aside', { className: `doc-callout tone-${tone}`, dataset: { calloutIcon: ic }, role: 'note' }, icon, body));
    },
    reconcile: reconcileText,
    focus: focusTextBlock,
    serialize: (p) => ({ node: withSpans('aside', p.text), plain: `> ${spansPlainText(p.text)}` }),
  });

  registerBlock({
    type: 'code',
    schemaVersion: 1,
    isText: true,
    defaultProps: () => ({ language: 'go', code: '' }),
    render: (content, props, { canEdit }) => {
      const langTxt = props.language || 'text';
      const codeEl = el('code', { className: 'block-editable', ...edAttrs(canEdit, 'Code block', 'code'), dataset: { field: 'code', lang: langTxt }, textContent: props.code || '' });
      const langNode = canEdit ? el('button', { className: 'code-lang', type: 'button', 'aria-label': `${langTxt}, change code language`, textContent: langTxt }) : el('span', 'code-lang', langTxt);
      const capNode = canEdit ? el('input', { className: 'input-compact code-caption-inp', value: props.caption || '', placeholder: 'Caption…', 'aria-label': 'Code caption', dataset: { codeCaption: '' } }) : (props.caption ? el('span', 'code-caption', props.caption) : null);
      content.append(el('div', 'code-block', el('div', 'code-header', el('span', 'code-header-left', langNode, capNode), btn('btn-xs', 'Copy', { dataset: { action: 'copy-code' } })), el('pre', 'code-pre', codeEl)));
      highlightCodeEl(codeEl);
    },
    reconcile: (blockEl, props) => { const ed = edIn(blockEl); if (ed) ed.textContent = props?.code || ''; },
    focus: focusTextBlock,
    serialize: (p) => { const lang = p.language || 'text', code = p.code || ''; return { node: el('pre', null, el('code', null, code)), plain: `\`\`\`${lang}\n${code}\n\`\`\`` }; },
  });

  registerBlock({
    type: 'divider',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({}),
    render: (content) => content.append(el('hr', { className: 'doc-divider', role: 'separator' })),
    focus: (blockEl) => { const hr = $('.doc-divider', ownContent(blockEl)); if (!hr) return false; hr.setAttribute('tabindex', '-1'); focusElement(hr); return true; },
    serialize: () => ({ node: el('hr'), plain: '---' }),
  });

  registerBlock({
    type: 'image',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({ file_id: '' }),
    render: (content, props, { canEdit }) => {
      const fig = el('figure', 'doc-figure');
      if (props.file_id) {
        const f = scopeUrl(`/f/${props.file_id}`), prev = `${f}?size=preview`;
        const img = el('img', { className: 'doc-image', src: prev, srcset: `${f}?size=thumb 400w, ${prev} 1280w`, sizes: '(max-width: 760px) 100vw, 720px', alt: props.alt || '', width: props.width || null, height: props.height || null, loading: 'lazy' });
        if (canEdit) {
          fig.append(
            el('span', 'doc-img-wrap', img, el('button', { className: 'img-resize-handle', type: 'button', 'aria-label': 'Resize image', dataset: { imgResize: '' } })),
            el('figcaption', { className: 'doc-figcaption doc-figcaption-edit', ...edAttrs(true, 'Image caption'), textContent: props.caption || '', dataset: { imageCaption: '', placeholder: 'Add caption...' } }),
            el('div', 'doc-image-meta',
              el('input', { className: 'input-compact doc-image-alt', value: props.alt || '', placeholder: 'Alt text...', 'aria-label': 'Image alt text', dataset: { imageAlt: '' } }),
              el('span', { className: 'img-size-group', role: 'group', 'aria-label': 'Image width' }, [['S', 240], ['M', 420], ['L', 580], ['Full', 720]].map(([l, w]) => btn('btn-ghost btn-xs', l, { dataset: { imageWidth: w } }))))
          );
        } else {
          fig.append(img);
          if (props.caption) fig.append(el('figcaption', 'doc-figcaption', props.caption));
        }
      } else fig.append(el('div', 'doc-media-empty', 'No image attached'));
      content.append(fig);
    },
    focus: focusSel('[data-image-caption]'),
    serialize: (p) => { const lbl = p.caption || p.alt || ''; return { node: lbl ? el('p', null, lbl) : null, plain: lbl }; },
  });

  registerBlock({
    type: 'file',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({ file_id: '' }),
    render: (content, props) => {
      const box = el('div', 'doc-file');
      if (props.file_id) {
        box.append(el('a', { className: 'doc-file-link', href: scopeUrl(`/f/${props.file_id}`), download: props.name || 'file' },
          svgIcon(['M4 2.5h5.5L12.5 5.5v8h-8.5z', 'M9.5 2.5v3h3'], 13),
          el('span', 'doc-file-name', props.name || 'Attachment'),
          el('span', 'doc-file-meta', formatByteSize(props.size_bytes))));
      } else box.append(el('span', 'doc-file-empty', 'Missing file attachment'));
      content.append(box);
    },
    focus: focusSel('.doc-file-link'),
    serialize: (p) => { const lbl = p.name || ''; return { node: lbl ? el('p', null, lbl) : null, plain: lbl }; },
  });

  registerBlock({
    type: 'database',
    schemaVersion: 1,
    trailingParagraph: true,
    defaultProps: () => ({ collection_id: '', view_id: '' }),
    render: (content, props) => {
      content.append(el('div', { className: 'empty-card', textContent: 'Loading database…', dataset: { collectionId: props.collection_id || '', viewId: props.view_id || '' } }));
    },
    focus: (blockEl, dir) => {
      const db = $('[data-island="dbview"]', ownContent(blockEl));
      if (!db) return false;
      const cells = $$('.db-cell-editable', db);
      const t = cells.length ? cells[dir < 0 ? cells.length - 1 : 0] : $('[data-db-add-row], .view-tab', db);
      if (!t) return false;
      focusElement(t);
      return true;
    },
    serialize: () => ({ node: null, plain: '' }),
  });

  registerBlock({
    type: 'table',
    schemaVersion: 1,
    defaultProps: () => ({ header: true, rows: JSON.parse(JSON.stringify(DEFAULT_TABLE_ROWS)) }),
    render: (content, props, { canEdit }) => {
      for (const part of buildStaticTableWrap(props, canEdit)) content.append(part);
    },
    reconcile: (b, p, m) => replaceContent(b, ...buildStaticTableWrap(p, !m?.readOnly)),
    focus: (blockEl, dir) => {
      const cells = $$('.table-cell-editable', ownContent(blockEl));
      if (!cells.length) return false;
      focusElement(cells[dir < 0 ? cells.length - 1 : 0]);
      return true;
    },
    serialize: (p) => {
      const rows = normalizeTableRows(p.rows), hdr = p.header !== false;
      if (!rows.length) return { node: null, plain: '' };
      const node = el('table', null, rows.map((r, ri) => el('tr', null, r.map((c) => withSpans(hdr && ri === 0 ? 'th' : 'td', c)))));
      const md = rows.map((r) => `| ${r.map((c) => spansPlainText(c).replace(/\|/g, '\\|').replace(/\n/g, ' ')).join(' | ')} |`);
      if (hdr) md.splice(1, 0, `| ${rows[0].map(() => '---').join(' | ')} |`);
      return { node, plain: md.join('\n') };
    },
  });
}
