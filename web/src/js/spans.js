// Hot-path rich-text span serialization, rendering, splitting, and inline formatting.
import { readBlockPropsWithRegistry } from './block-registry.js';
import { $, clearChildren, el, focusElement } from './dom.js';
import { showToast } from './toast.js';

export const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;
export const COLOR_LIST = ['muted', 'red', 'orange', 'yellow', 'green', 'blue', 'purple', 'pink'];
export const VALID_COLORS = new Set(COLOR_LIST);

const graphemeSeg = typeof Intl !== 'undefined' && Intl.Segmenter ? new Intl.Segmenter(undefined, { granularity: 'grapheme' }) : null;
const isAtomicEl = (n) => n?.nodeType === 1 && (n.hasAttribute('data-mention') || n.classList?.contains('math-inline'));
const isAtomicSpan = (s) => s?.t === 'mention' || s?.t === 'math';
const spanLen = (s) => (isAtomicSpan(s) ? 1 : (s?.v?.length || 0));

export function snapGraphemeOffset(text, offset, dir = -1) {
  if (!graphemeSeg || offset <= 0 || offset >= text.length) return Math.max(0, Math.min(text.length, offset));
  let prev = 0;
  for (const seg of graphemeSeg.segment(text)) {
    const s = seg.index, e = s + seg.segment.length;
    if (offset >= s && offset < e) return dir > 0 ? e : s;
    prev = e;
  }
  return prev;
}

function skipSubtree(w, container) {
  while (w.nextNode()) if (!container.contains(w.currentNode)) return true;
  return false;
}

export function getCaretOffset(root) {
  const sel = window.getSelection();
  if (!sel?.rangeCount) return { anchor: 0, focus: 0, collapsed: true };
  const range = sel.getRangeAt(0);
  if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) return { anchor: 0, focus: 0, collapsed: true };
  const measureBefore = (elem, count) => {
    let sub = 0;
    for (let i = 0; i < Math.min(count, elem.childNodes.length); i++) {
      const ch = elem.childNodes[i];
      if (ch.nodeType === 3) sub += ch.nodeValue.length;
      else if (ch.nodeType === 1) sub += isAtomicEl(ch) ? 1 : spansLength(readSpansFromDOM(ch));
    }
    return sub;
  };
  const measure = (target, off) => {
    if (target === root) return measureBefore(root, off);
    let total = 0;
    const w = document.createTreeWalker(root, 5);
    let node = w.nextNode();
    while (node) {
      if (node.nodeType === 1) {
        if (isAtomicEl(node)) {
          if (node === target || node.contains(target)) return total + (off > 0 ? 1 : 0);
          total += 1;
          node = skipSubtree(w, node) ? w.currentNode : null;
          continue;
        }
        if (node === target) return total + measureBefore(node, off);
      } else {
        if (node === target) return total + Math.min(off, node.nodeValue.length);
        total += node.nodeValue.length;
      }
      node = w.nextNode();
    }
    return total;
  };
  const a = measure(range.startContainer, range.startOffset);
  const f = range.collapsed ? a : measure(range.endContainer, range.endOffset);
  const act = range.collapsed ? a : (sel.focusNode && root.contains(sel.focusNode) ? measure(sel.focusNode, sel.focusOffset) : f);
  return { anchor: a, focus: f, active: act, collapsed: range.collapsed };
}

export function setCaretOffset(root, startOffset, endOffset = startOffset) {
  const locate = (target) => {
    let rem = Math.max(0, target), last = null;
    const w = document.createTreeWalker(root, 5);
    let node = w.nextNode();
    while (node) {
      if (node.nodeType === 1) {
        if (isAtomicEl(node)) {
          if (rem <= 1) return { node, offset: rem > 0 ? 1 : 0, atomic: true };
          rem -= 1;
          last = { node, offset: 1, atomic: true };
          node = skipSubtree(w, node) ? w.currentNode : null;
          continue;
        }
      } else {
        last = { node, offset: node.nodeValue.length };
        if (rem <= node.nodeValue.length) return { node, offset: rem };
        rem -= node.nodeValue.length;
      }
      node = w.nextNode();
    }
    return last || { node: root, offset: 0 };
  };
  const s = locate(startOffset), e = startOffset === endOffset ? s : locate(endOffset), r = document.createRange();
  s.atomic ? (s.offset > 0 ? r.setStartAfter(s.node) : r.setStartBefore(s.node)) : r.setStart(s.node, s.offset);
  e.atomic ? (e.offset > 0 ? r.setEndAfter(e.node) : r.setEndBefore(e.node)) : r.setEnd(e.node, e.offset);
  const sel = window.getSelection();
  if (sel) { sel.removeAllRanges(); sel.addRange(r); }
}

export function isCaretAtEdge(ed, edge, allowSel = false) {
  const sel = window.getSelection();
  if (!sel || !sel.rangeCount || (!allowSel && !sel.isCollapsed)) return false;
  const { anchor, active } = getCaretOffset(ed), pos = sel.isCollapsed ? anchor : active;
  if (ed.dataset.field === 'code') {
    const t = ed.textContent || '';
    return edge === 'start' ? !t.slice(0, pos).includes('\n') : !t.slice(pos).includes('\n');
  }
  const sp = readSpansFromDOM(ed), len = spansLength(sp);
  if (!len || !spansPlainText(sp).trim()) return true;
  if ((edge === 'start' && pos === 0) || (edge === 'end' && pos >= len)) return true;
  const cs = getComputedStyle(ed), er = ed.getBoundingClientRect();
  const lh = parseFloat(cs.lineHeight) || (parseFloat(cs.fontSize) || 15) * 1.5;
  const pt = parseFloat(cs.paddingTop) || 0, pb = parseFloat(cs.paddingBottom) || 0;
  if (er.height - pt - pb <= lh * 1.55) return !allowSel || !sel.isCollapsed;
  const r = sel.getRangeAt(0), cr = r.getClientRects()[0] || r.getBoundingClientRect();
  if (!cr || (!cr.width && !cr.height && !cr.top)) return true;
  return edge === 'start' ? (cr.top - er.top - pt) <= lh * 0.6 : (er.bottom - pb - cr.bottom) <= lh * 0.6;
}

export function focusElementAtEnd(t) {
  if (!t) return;
  focusElement(t);
  const sel = window.getSelection();
  if (sel) { const r = document.createRange(); r.selectNodeContents(t); r.collapse(false); sel.removeAllRanges(); sel.addRange(r); }
}

const sameArr = (a, b) => (a?.length || 0) === (b?.length || 0) && (a || []).every((x, i) => x === b[i]);

function buildTextSpan(t, v, m, c, bg, href) {
  const sp = { t, v };
  if (href) sp.href = href;
  if (m?.length) sp.m = m;
  if (c && VALID_COLORS.has(c)) sp.c = c;
  if (bg && VALID_COLORS.has(bg)) sp.bg = bg;
  return sp;
}

function readColorClasses(elNode, curC, curBG) {
  let c = curC, bg = curBG;
  for (const cls of elNode.classList || []) {
    if (cls.startsWith('txt-') && VALID_COLORS.has(cls.slice(4))) c = cls.slice(4);
    else if (cls.startsWith('bg-') && VALID_COLORS.has(cls.slice(3))) bg = cls.slice(3);
  }
  return [c, bg];
}

export function readSpansFromDOM(root) {
  const spans = [], tagMarks = { b: 'b', strong: 'b', i: 'i', em: 'i', s: 's', del: 's', u: 'u' };
  const isTrailBr = (n) => { for (let c = n; c && c !== root; c = c.parentNode) if (c.nextSibling) return false; return true; };
  const pushText = (v, m, c, bg) => {
    if (!v) return;
    const prev = spans[spans.length - 1];
    if (prev?.t === 'text' && sameArr(prev.m, m) && (prev.c || '') === (c || '') && (prev.bg || '') === (bg || '')) {
      prev.v += v;
      return;
    }
    const nm = m.length ? ['b', 'i', 's', 'u'].filter((x) => m.includes(x)) : [];
    spans.push(buildTextSpan('text', v, nm, c, bg));
  };
  const walk = (node, marks, c, bg) => {
    for (const ch of node.childNodes) {
      if (ch.nodeType === 3) { pushText(ch.nodeValue, marks, c, bg); continue; }
      if (ch.nodeType !== 1) continue;
      const tag = ch.tagName.toLowerCase();
      if (ch.hasAttribute('data-mention')) {
        const mk = ch.dataset.mention, v = ch.textContent || '';
        if (mk === 'page' && ch.dataset.pageId) {
          const href = ch.getAttribute('href') || '';
          spans.push({ t: 'mention', k: 'page', id: ch.dataset.pageId, ...(href && ALLOWED_SCHEMES.test(href) ? { href } : {}), v: v || 'Page' });
        } else if (mk === 'date') {
          const dv = ch.dataset.date || v;
          if (dv) spans.push({ t: 'mention', k: 'date', v: dv });
        } else if (ch.dataset.userId) {
          spans.push({ t: 'mention', id: ch.dataset.userId, v: v || '@user' });
        } else if (v) pushText(v, marks, c, bg);
      } else if (ch.classList?.contains('math-inline')) {
        const expr = ch.dataset.math || ch.textContent || '';
        if (expr) spans.push({ t: 'math', v: expr });
      } else if (tag === 'code') {
        if (ch.textContent) spans.push({ t: 'code', v: ch.textContent });
      } else if (tag === 'a') {
        const href = ch.getAttribute('href') || '', v = ch.textContent || '';
        const [nc, nbg] = readColorClasses(ch, c, bg);
        const nm = marks.length ? ['b', 'i', 's', 'u'].filter((x) => marks.includes(x)) : [];
        if (v) spans.push(ALLOWED_SCHEMES.test(href) ? buildTextSpan('link', v, nm, nc, nbg, href) : buildTextSpan('text', v, nm, nc, nbg));
      } else if (tag === 'br') {
        if (!isTrailBr(ch)) pushText('\n', marks, c, bg);
      } else {
        const [nc, nbg] = readColorClasses(ch, c, bg);
        const nm = tagMarks[tag] && !marks.includes(tagMarks[tag]) ? [...marks, tagMarks[tag]] : marks;
        walk(ch, nm, nc, nbg);
      }
    }
  };
  walk(root, [], '', '');
  return spans;
}

export function renderSpansToElement(target, spans) {
  clearChildren(target);
  for (const s of spans || []) {
    if (!s?.v) continue;
    if (s.t === 'code') { target.append(el('code', null, s.v)); continue; }
    if (s.t === 'math') {
      target.append(el('span', { className: 'math-inline', contenteditable: 'false', dataset: { math: s.v } }, el('span', 'm-expr', s.v)));
      continue;
    }
    if (s.t === 'mention') {
      if (s.k === 'page') {
        const attrs = { className: 'mention-chip mention-page', contenteditable: 'false', dataset: { mention: 'page', pageId: s.id || '' }, textContent: s.v };
        target.append(s.href && ALLOWED_SCHEMES.test(s.href) ? el('a', { ...attrs, href: s.href }) : el('span', attrs));
      } else if (s.k === 'date') {
        target.append(el('span', { className: 'mention-chip mention-date', contenteditable: 'false', dataset: { mention: 'date', date: s.v }, textContent: s.v }));
      } else {
        target.append(el('span', { contenteditable: 'false', dataset: { mention: '', userId: s.id || '' }, textContent: s.v }));
      }
      continue;
    }
    let node = document.createTextNode(s.v);
    for (const m of [...(s.m || [])].reverse()) if ('bisu'.includes(m)) node = el(m, null, node);
    const cls = [s.c && VALID_COLORS.has(s.c) ? `txt-${s.c}` : '', s.bg && VALID_COLORS.has(s.bg) ? `bg-${s.bg}` : ''].filter(Boolean).join(' ');
    if (cls) node = el('span', cls, node);
    if (s.t === 'link' && s.href && ALLOWED_SCHEMES.test(s.href)) node = el('a', { href: s.href, rel: 'noopener noreferrer nofollow ugc' }, node);
    target.append(node);
  }
}

export const spansLength = (spans) => (spans || []).reduce((n, s) => n + spanLen(s), 0);
export const spansPlainText = (spans) => (spans || []).map((s) => (!s?.v ? '' : s.t === 'math' ? `$${s.v}$` : s.v)).join('');
export const cleanSpans = (spans, keepM) => (spans || []).map((s) => (!keepM && s?.t === 'mention' && s.k !== 'date' ? { t: 'text', v: s.v || '' } : s));

export function splitSpansAt(spans, offset) {
  const left = [], right = [];
  let pos = 0;
  for (const s of spans || []) {
    const len = spanLen(s);
    if (pos + len <= offset) left.push(s);
    else if (pos >= offset) right.push(s);
    else if (s.t === 'text' || s.t === 'code' || s.t === 'link') {
      const cut = offset - pos, a = s.v.slice(0, cut), b = s.v.slice(cut);
      if (a) left.push({ ...s, v: a });
      if (b) right.push({ ...s, v: b });
    } else left.push(s);
    pos += len;
  }
  return [left, right];
}

export const sliceSpans = (spans, start, end) => {
  const [before, rest] = splitSpansAt(spans, start), [mid, after] = splitSpansAt(rest, end - start);
  return [before, mid, after];
};

function applyMarkToRange(spans, start, end, mark) {
  if (end <= start) return spans;
  const [before, mid, after] = sliceSpans(spans, start, end);
  const allHave = mid.length > 0 && mid.every((s) => (s.t === 'text' || s.t === 'link') && (s.m || []).includes(mark));
  return [...before, ...mid.map((s) => {
    if (s.t !== 'text' && s.t !== 'link') return s;
    const set = new Set(s.m || []);
    allHave ? set.delete(mark) : set.add(mark);
    const m = ['b', 'i', 's', 'u'].filter((x) => set.has(x));
    return buildTextSpan(s.t, s.v, m, s.c, s.bg, s.href);
  }), ...after];
}

export function applyColorToRange(ed, start, end, val, onAfter) {
  const bEl = ed?.closest?.('[data-block-id]');
  if (!ed || !bEl || end <= start || !val) return false;
  const [before, mid, after] = sliceSpans(readSpansFromDOM(ed), start, end);
  const next = mid.map((s) => {
    if (s.t !== 'text' && s.t !== 'link') return s;
    const c = 'c' in val ? (VALID_COLORS.has(val.c) ? val.c : '') : (s.c || '');
    const bg = 'bg' in val ? (VALID_COLORS.has(val.bg) ? val.bg : '') : (s.bg || '');
    return buildTextSpan(s.t, s.v, s.m, c, bg, s.href);
  });
  renderSpansToElement(ed, [...before, ...next, ...after]);
  focusElement(ed);
  setCaretOffset(ed, start, end);
  onAfter?.(bEl, ed);
  return true;
}

export function normalizeTableRows(rawRows) {
  const rows = (rawRows || []).filter((r) => r?.length).slice(0, 500);
  if (!rows.length) return [];
  const cols = Math.min(50, Math.max(...rows.map((r) => r.length)));
  return rows.map((r) => Array.from({ length: cols }, (_, i) => r[i] || []));
}

export function blockModelFor(bEl, blockMap) {
  const id = bEl?.dataset?.blockId, m = id && blockMap.get(id), ed = $('.block-editable', bEl);
  const depth = Number(bEl?.dataset?.depth || m?.depth || 0);
  if (m) {
    const regProps = readBlockPropsWithRegistry(bEl, m.type, m.props);
    if (regProps) return { id, type: m.type, depth, props: regProps };
    const props = ed ? (m.type === 'code' ? { ...m.props, code: ed.textContent || '' } : { ...m.props, text: readSpansFromDOM(ed) }) : (m.props || {});
    return { id, type: m.type, depth, props };
  }
  return { id, type: bEl?.dataset?.blockType || 'paragraph', depth, props: ed ? { text: readSpansFromDOM(ed) } : { text: [{ t: 'text', v: (bEl?.textContent || '').trim() }] } };
}

export function applyLinkToRange(ed, start, end, href, onAfter) {
  const bEl = ed?.closest?.('[data-block-id]');
  if (!ed || !bEl || end <= start) return false;
  const [before, mid, after] = sliceSpans(readSpansFromDOM(ed), start, end);
  if (href === null) {
    renderSpansToElement(ed, [...before, ...mid.map((s) => (s.t === 'link' ? buildTextSpan('text', s.v, s.m, s.c, s.bg) : s)), ...after]);
  } else {
    const tr = String(href || '').trim();
    if (!ALLOWED_SCHEMES.test(tr)) { showToast('Link must start with https://, mailto:, or /w/'); return false; }
    if (mid.some(isAtomicSpan)) { showToast('Cannot apply link over a mention or equation'); return false; }
    renderSpansToElement(ed, [...before, { t: 'link', href: tr, v: spansPlainText(mid) }, ...after]);
  }
  focusElement(ed); setCaretOffset(ed, start, end);
  onAfter?.(bEl, ed);
  return true;
}

export function applyFormatToCurrentSelection(fmt, onAfter, onRequestLink, val = null) {
  const sel = window.getSelection();
  if (!sel?.rangeCount) return;
  const range = sel.getRangeAt(0), sn = range.startContainer.nodeType === 1 ? range.startContainer : range.startContainer.parentElement;
  const ed = sn?.closest?.('.block-editable,.table-cell-editable'), bEl = ed?.closest('[data-block-id]');
  if (!ed || !bEl) return;
  const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
  if (end <= start) return;
  if (fmt === 'color') {
    if (val) applyColorToRange(ed, start, end, val, onAfter);
    else onRequestLink?.({ kind: 'color', blockEl: bEl, ed, start, end, rect: range.getBoundingClientRect() });
    return;
  }
  const spans = readSpansFromDOM(ed), [before, mid, after] = sliceSpans(spans, start, end);
  if (fmt === 'link') {
    onRequestLink?.({ blockEl: bEl, ed, start, end, currentHref: mid.find((s) => s.t === 'link')?.href || '', rect: range.getBoundingClientRect() });
    return;
  }
  let nextSpans;
  if (fmt === 'code') {
    if (mid.some(isAtomicSpan)) { showToast('Cannot apply code over a mention or equation'); return; }
    const allCode = mid.length > 0 && mid.every((s) => s.t === 'code');
    nextSpans = [...before, { t: allCode ? 'text' : 'code', v: spansPlainText(mid) }, ...after];
  } else nextSpans = applyMarkToRange(spans, start, end, fmt);
  renderSpansToElement(ed, nextSpans);
  setCaretOffset(ed, start, end);
  onAfter(bEl, ed);
}
