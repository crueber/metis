// Pure rich-text span serialization, rendering, splitting, marking, and paste sanitization.
// Zero frameworks, zero innerHTML for user content.

import { $$, clearChildren, el } from './dom.js';

export const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;
const MAX_PASTE_BYTES = 256 * 1024;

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
