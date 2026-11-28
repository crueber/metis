// Pure rich-text span serialization, rendering, splitting, marking, and paste sanitization.
import { $$, clearChildren, el, focusElement } from './dom.js';
import { showToast } from './toast.js';

export const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;
const MAX_PASTE_BYTES = 256 * 1024;
const graphemeSeg = typeof Intl !== 'undefined' && Intl.Segmenter ? new Intl.Segmenter(undefined, { granularity: 'grapheme' }) : null;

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
      else if (ch.nodeType === 1) sub += ch.hasAttribute('data-mention') ? 1 : spansLength(readSpansFromDOM(ch));
    }
    return sub;
  };
  const measure = (target, off) => {
    if (target === root) return measureBefore(root, off);
    let total = 0, node;
    const w = document.createTreeWalker(root, 5);
    while ((node = w.nextNode())) {
      if (node.nodeType === 1) {
        if (node.hasAttribute('data-mention')) {
          if (node === target || node.contains(target)) return total + (off > 0 ? 1 : 0);
          total += 1;
          while (w.nextNode() && node.contains(w.currentNode)) {}
          continue;
        }
        if (node === target) return total + measureBefore(node, off);
        continue;
      }
      if (node === target) return total + Math.min(off, node.nodeValue.length);
      total += node.nodeValue.length;
    }
    return total;
  };
  const a = measure(range.startContainer, range.startOffset);
  return { anchor: a, focus: range.collapsed ? a : measure(range.endContainer, range.endOffset), collapsed: range.collapsed };
}

export function setCaretOffset(root, startOffset, endOffset = startOffset) {
  const locate = (target) => {
    let rem = Math.max(0, target), last = null, node;
    const w = document.createTreeWalker(root, 4);
    while ((node = w.nextNode())) {
      if (node.parentElement?.closest('[data-mention]')) {
        if (rem <= 1) return { node: node.parentElement, offset: rem > 0 ? 1 : 0, isMention: true };
        rem -= 1;
        continue;
      }
      last = node;
      if (rem <= node.nodeValue.length) return { node, offset: rem };
      rem -= node.nodeValue.length;
    }
    return last ? { node: last, offset: last.nodeValue.length } : { node: root, offset: 0 };
  };
  const s = locate(startOffset), e = startOffset === endOffset ? s : locate(endOffset), r = document.createRange();
  s.isMention ? (s.offset > 0 ? r.setStartAfter(s.node) : r.setStartBefore(s.node)) : r.setStart(s.node, s.offset);
  e.isMention ? (e.offset > 0 ? r.setEndAfter(e.node) : r.setEndBefore(e.node)) : r.setEnd(e.node, e.offset);
  const sel = window.getSelection();
  if (sel) { sel.removeAllRanges(); sel.addRange(r); }
}

export function isCaretAtEdge(ed, edge) {
  const sel = window.getSelection();
  if (!sel || !sel.isCollapsed || !sel.rangeCount) return false;
  const { anchor } = getCaretOffset(ed);
  if (ed.dataset.field === 'code') {
    const t = ed.textContent || '';
    return edge === 'start' ? !t.slice(0, anchor).includes('\n') : !t.slice(anchor).includes('\n');
  }
  const len = spansLength(readSpansFromDOM(ed));
  if ((edge === 'start' && anchor === 0) || (edge === 'end' && anchor >= len)) return true;
  const rects = sel.getRangeAt(0).getClientRects();
  if (!rects.length) return false;
  const cr = rects[0], er = ed.getBoundingClientRect();
  return edge === 'start' ? cr.top - er.top <= 6 : er.bottom - cr.bottom <= 6;
}

export function focusElementAtEnd(t) {
  if (!t) return;
  focusElement(t);
  const sel = window.getSelection();
  if (sel) { const r = document.createRange(); r.selectNodeContents(t); r.collapse(false); sel.removeAllRanges(); sel.addRange(r); }
}

export function readSpansFromDOM(root) {
  const spans = [], tagMarks = { b: 'b', strong: 'b', i: 'i', em: 'i', s: 's', del: 's', u: 'u' };
  const walk = (node, marks) => {
    for (const ch of node.childNodes) {
      if (ch.nodeType === 3) { if (ch.nodeValue) spans.push(marks.length ? { t: 'text', v: ch.nodeValue, m: [...marks] } : { t: 'text', v: ch.nodeValue }); continue; }
      if (ch.nodeType !== 1) continue;
      const tag = ch.tagName.toLowerCase();
      if (ch.hasAttribute('data-mention')) { const id = ch.dataset.userId || '', v = ch.textContent || '@user'; spans.push(id ? { t: 'mention', id, v } : { t: 'text', v }); }
      else if (tag === 'code') { if (ch.textContent) spans.push({ t: 'code', v: ch.textContent }); }
      else if (tag === 'a') { const href = ch.getAttribute('href') || '', v = ch.textContent || ''; if (v) spans.push(ALLOWED_SCHEMES.test(href) ? (marks.length ? { t: 'link', href, v, m: [...marks] } : { t: 'link', href, v }) : { t: 'text', v }); }
      else if (tagMarks[tag]) walk(ch, [...marks, tagMarks[tag]]);
      else if (tag === 'br') spans.push({ t: 'text', v: '\n' });
      else walk(ch, marks);
    }
  };
  walk(root, []);
  return spans;
}

export function renderSpansToElement(target, spans) {
  clearChildren(target);
  for (const s of spans || []) {
    if (!s?.v) continue;
    if (s.t === 'code') { target.appendChild(el('code', { textContent: s.v })); continue; }
    if (s.t === 'mention') { target.appendChild(el('span', { 'data-mention': '', 'data-user-id': s.id || '', contenteditable: 'false', textContent: s.v })); continue; }
    let node = document.createTextNode(s.v);
    for (const m of [...(s.m || [])].reverse()) if ('bisu'.includes(m)) node = el(m, null, node);
    if (s.t === 'link' && s.href && ALLOWED_SCHEMES.test(s.href)) node = el('a', { href: s.href, rel: 'noopener noreferrer nofollow ugc' }, node);
    target.appendChild(node);
  }
}

export const spansLength = (spans) => (spans || []).reduce((n, s) => n + (s.t === 'mention' ? 1 : (s.v?.length || 0)), 0);

export function splitSpansAt(spans, offset) {
  const left = [], right = [];
  let pos = 0;
  for (const s of spans || []) {
    const len = s.t === 'mention' ? 1 : (s.v?.length || 0);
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

export function applyMarkToRange(spans, start, end, mark) {
  if (end <= start) return spans;
  const [before, rest] = splitSpansAt(spans, start), [mid, after] = splitSpansAt(rest, end - start);
  const allHave = mid.length > 0 && mid.every((s) => (s.t === 'text' || s.t === 'link') && (s.m || []).includes(mark));
  return [...before, ...mid.map((s) => {
    if (s.t !== 'text' && s.t !== 'link') return s;
    const set = new Set(s.m || []);
    allHave ? set.delete(mark) : set.add(mark);
    const m = ['b', 'i', 's', 'u'].filter((x) => set.has(x));
    return m.length ? { ...s, m } : { t: s.t, v: s.v, ...(s.href ? { href: s.href } : {}) };
  }), ...after];
}

export function normalizePasteText(raw) {
  if (raw.length > MAX_PASTE_BYTES) showToast('Pasted content truncated to 256 KB');
  return raw.replace(/\r\n?/g, '\n').replace(/\u00a0/g, ' ').replace(/[\u200b-\u200d\ufeff]/g, '').slice(0, MAX_PASTE_BYTES);
}

export function parseHTMLToSpans(html) {
  const doc = new DOMParser().parseFromString(html.slice(0, MAX_PASTE_BYTES), 'text/html');
  $$('script,style,iframe,object,embed,img,svg,link,meta', doc.body).forEach((b) => b.remove());
  return readSpansFromDOM(doc.body);
}

export function parseMarkdownBlocks(raw) {
  const lines = normalizePasteText(raw).split('\n'), out = [], txt = (v) => (v ? [{ t: 'text', v }] : []);
  for (let i = 0; i < lines.length; i++) {
    const ln = lines[i], tr = ln.trim();
    if (tr.startsWith('```')) {
      const lang = tr.slice(3).trim() || 'text', code = [];
      while (++i < lines.length && !lines[i].trim().startsWith('```')) code.push(lines[i]);
      out.push({ type: 'code', props: { language: lang, code: code.join('\n') } });
    } else if (/^---+$/.test(tr)) out.push({ type: 'divider', props: {} });
    else if (/^#{1,3}\s+/.test(ln)) out.push({ type: 'heading', props: { level: ln.startsWith('### ') ? 3 : ln.startsWith('## ') ? 2 : 1, text: txt(ln.replace(/^#{1,3}\s+/, '')) } });
    else if (/^[-*]\s+\[([ xX])\]\s*/.test(ln)) {
      const m = /^[-*]\s+\[([ xX])\]\s*(.*)$/.exec(ln);
      out.push({ type: 'todo', props: { checked: m[1].toLowerCase() === 'x', text: txt(m[2]) } });
    } else if (/^>\s+/.test(ln)) out.push({ type: 'callout', props: { icon: 'info', tone: 'neutral', text: txt(ln.replace(/^>\s+/, '')) } });
    else if (tr) out.push({ type: 'paragraph', props: { text: txt(ln) } });
  }
  return out;
}

export function applyPasteToEditable(ed, dt) {
  if (!ed || !dt) return false;
  const plain = dt.getData('text/plain'), html = dt.getData('text/html');
  const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
  let ins;
  if (html && /<(strong|b|em|i|s|del|strike|code|a)\b/i.test(html)) ins = parseHTMLToSpans(html);
  else if (plain) {
    const clean = normalizePasteText(plain), tr = clean.trim();
    ins = ALLOWED_SCHEMES.test(tr) && !/\s/.test(tr) ? [{ t: 'link', href: tr, v: tr }] : [{ t: 'text', v: clean }];
  } else if (html) ins = parseHTMLToSpans(html);
  else return false;
  const cur = readSpansFromDOM(ed), [left] = splitSpansAt(cur, start), [, right] = splitSpansAt(cur, end);
  renderSpansToElement(ed, [...left, ...ins, ...right]);
  setCaretOffset(ed, start + spansLength(ins));
  return true;
}

export function applyLinkToRange(ed, start, end, href, onAfter) {
  const bEl = ed?.closest?.('[data-block-id]');
  if (!ed || !bEl || end <= start) return false;
  const spans = readSpansFromDOM(ed), [before, rest] = splitSpansAt(spans, start), [mid, after] = splitSpansAt(rest, end - start);
  if (href === null) {
    renderSpansToElement(ed, [...before, ...mid.map((s) => (s.t === 'link' ? (s.m?.length ? { t: 'text', v: s.v, m: s.m } : { t: 'text', v: s.v }) : s)), ...after]);
  } else {
    const tr = String(href || '').trim();
    if (!ALLOWED_SCHEMES.test(tr)) { showToast('Link must start with https://, mailto:, or /w/'); return false; }
    if (mid.some((s) => s.t === 'mention')) { showToast('Cannot apply link over a mention'); return false; }
    renderSpansToElement(ed, [...before, { t: 'link', href: tr, v: mid.map((s) => s.v || '').join('') }, ...after]);
  }
  focusElement(ed); setCaretOffset(ed, start, end);
  onAfter?.(bEl);
  return true;
}

export function applyFormatToCurrentSelection(fmt, onAfter, onRequestLink) {
  const sel = window.getSelection();
  if (!sel?.rangeCount) return;
  const range = sel.getRangeAt(0), sn = range.startContainer.nodeType === 1 ? range.startContainer : range.startContainer.parentElement;
  const ed = sn?.closest?.('.block-editable'), bEl = ed?.closest('[data-block-id]');
  if (!ed || !bEl) return;
  const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
  if (end <= start) return;
  const spans = readSpansFromDOM(ed);
  if (fmt === 'link') {
    const [, rest] = splitSpansAt(spans, start), [mid] = splitSpansAt(rest, end - start);
    onRequestLink?.({ blockEl: bEl, ed, start, end, currentHref: mid.find((s) => s.t === 'link')?.href || '', rect: range.getBoundingClientRect() });
    return;
  }
  let nextSpans;
  if (fmt === 'code') {
    const [before, rest] = splitSpansAt(spans, start), [mid, after] = splitSpansAt(rest, end - start);
    if (mid.some((s) => s.t === 'mention')) { showToast('Cannot apply code over a mention'); return; }
    const allCode = mid.length > 0 && mid.every((s) => s.t === 'code');
    nextSpans = [...before, { t: allCode ? 'text' : 'code', v: mid.map((s) => s.v || '').join('') }, ...after];
  } else nextSpans = applyMarkToRange(spans, start, end, fmt);
  renderSpansToElement(ed, nextSpans);
  setCaretOffset(ed, start, end);
  onAfter(bEl);
}
