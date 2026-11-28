// Pure rich-text span serialization, rendering, splitting, marking, and paste sanitization.
// Zero frameworks, zero innerHTML for user content.

import { $$, clearChildren, el, focusElement } from './dom.js';
import { showToast } from './toast.js';

export const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;
const MAX_PASTE_BYTES = 256 * 1024;

const graphemeSeg = typeof Intl !== 'undefined' && Intl.Segmenter
  ? new Intl.Segmenter(undefined, { granularity: 'grapheme' })
  : null;

export function snapGraphemeOffset(text, offset, dir = -1) {
  if (!graphemeSeg || offset <= 0 || offset >= text.length) return Math.max(0, Math.min(text.length, offset));
  let prev = 0;
  for (const seg of graphemeSeg.segment(text)) {
    const start = seg.index;
    const end = start + seg.segment.length;
    if (offset >= start && offset < end) return dir > 0 ? end : start;
    prev = end;
  }
  return prev;
}

export function getCaretOffset(root) {
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0) return { anchor: 0, focus: 0, collapsed: true };
  const range = sel.getRangeAt(0);
  if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) {
    return { anchor: 0, focus: 0, collapsed: true };
  }
  const measureChildrenBefore = (elem, count) => {
    let sub = 0;
    const limit = Math.min(count, elem.childNodes.length);
    for (let i = 0; i < limit; i++) {
      const ch = elem.childNodes[i];
      if (ch.nodeType === Node.TEXT_NODE) sub += ch.nodeValue.length;
      else if (ch.nodeType === Node.ELEMENT_NODE) {
        sub += ch.hasAttribute('data-mention') ? 1 : spansLength(readSpansFromDOM(ch));
      }
    }
    return sub;
  };
  const measure = (targetNode, targetOffset) => {
    if (targetNode === root) return measureChildrenBefore(root, targetOffset);
    let total = 0;
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    let node;
    while ((node = walker.nextNode())) {
      if (node.nodeType === Node.ELEMENT_NODE) {
        if (node.hasAttribute('data-mention')) {
          if (node === targetNode || node.contains(targetNode)) return total + (targetOffset > 0 ? 1 : 0);
          total += 1;
          while (walker.nextNode() && node.contains(walker.currentNode)) { /* skip */ }
          continue;
        }
        if (node === targetNode) return total + measureChildrenBefore(node, targetOffset);
        continue;
      }
      if (node === targetNode) return total + Math.min(targetOffset, node.nodeValue.length);
      total += node.nodeValue.length;
    }
    return total;
  };
  const a = measure(range.startContainer, range.startOffset);
  const f = range.collapsed ? a : measure(range.endContainer, range.endOffset);
  return { anchor: a, focus: f, collapsed: range.collapsed };
}

export function setCaretOffset(root, startOffset, endOffset = startOffset) {
  const locate = (target) => {
    let remaining = Math.max(0, target);
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    let lastText = null;
    let node;
    while ((node = walker.nextNode())) {
      if (node.parentElement && node.parentElement.closest('[data-mention]')) {
        if (remaining <= 1) return { node: node.parentElement, offset: remaining > 0 ? 1 : 0, isMention: true };
        remaining -= 1;
        continue;
      }
      lastText = node;
      const len = node.nodeValue.length;
      if (remaining <= len) return { node, offset: remaining };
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
  } else range.setStart(s.node, s.offset);
  if (e.isMention) {
    if (e.offset > 0) range.setEndAfter(e.node); else range.setEndBefore(e.node);
  } else range.setEnd(e.node, e.offset);
  const sel = window.getSelection();
  if (sel) { sel.removeAllRanges(); sel.addRange(range); }
}

export function isCaretAtEdge(ed, edge) {
  const sel = window.getSelection();
  if (!sel || !sel.isCollapsed || sel.rangeCount === 0) return false;
  const { anchor } = getCaretOffset(ed);
  const len = spansLength(readSpansFromDOM(ed));
  if (edge === 'start' && anchor === 0) return true;
  if (edge === 'end' && anchor >= len) return true;
  const rects = sel.getRangeAt(0).getClientRects();
  if (!rects.length) return false;
  const cr = rects[0];
  const er = ed.getBoundingClientRect();
  return edge === 'start' ? cr.top - er.top <= 6 : er.bottom - cr.bottom <= 6;
}

export function focusElementAtEnd(elTarget) {
  if (!elTarget) return;
  focusElement(elTarget);
  const sel = window.getSelection();
  if (sel) {
    const r = document.createRange();
    r.selectNodeContents(elTarget);
    r.collapse(false);
    sel.removeAllRanges();
    sel.addRange(r);
  }
}

export function readSpansFromDOM(root) {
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

export function renderSpansToElement(target, spans) {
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

export function spansLength(spans) {
  let len = 0;
  for (const s of spans || []) {
    len += s.t === 'mention' ? 1 : (s.v ? s.v.length : 0);
  }
  return len;
}

export function splitSpansAt(spans, offset) {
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

export function applyMarkToRange(spans, start, end, mark) {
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

export function normalizePasteText(raw) {
  return raw
    .replace(/\r\n?/g, '\n')
    .replace(/\u00a0/g, ' ')
    .replace(/[\u200b-\u200d\ufeff]/g, '')
    .slice(0, MAX_PASTE_BYTES);
}

export function parseHTMLToSpans(html) {
  const doc = new DOMParser().parseFromString(html.slice(0, MAX_PASTE_BYTES), 'text/html');
  for (const bad of $$('script,style,iframe,object,embed,img,svg,link,meta', doc.body)) {
    bad.remove();
  }
  return readSpansFromDOM(doc.body);
}

export function applyFormatToCurrentSelection(fmt, onAfter) {
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0) return;
  const range = sel.getRangeAt(0);
  const startNode = range.startContainer.nodeType === Node.ELEMENT_NODE ? range.startContainer : range.startContainer.parentElement;
  const ed = startNode?.closest?.('.block-editable');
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
    nextSpans = [...before, { t: 'link', href: href.trim(), v: mid.map((s) => s.v || '').join('') }, ...after];
  } else if (fmt === 'code') {
    const [before, rest] = splitSpansAt(spans, start);
    const [mid, after] = splitSpansAt(rest, end - start);
    nextSpans = [...before, { t: 'code', v: mid.map((s) => s.v || '').join('') }, ...after];
  } else {
    nextSpans = applyMarkToRange(spans, start, end, fmt);
  }
  renderSpansToElement(ed, nextSpans);
  setCaretOffset(ed, start, end);
  onAfter(blockEl);
}
