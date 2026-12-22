// Pure rich-text span serialization, rendering, splitting, marking, and paste sanitization.
import { isKnownBlockType, matchPasteTarget, readBlockPropsWithRegistry, resolvePluginPaste, serializeBlockWithRegistry } from './block-registry.js';
import { $, $$, clearChildren, copyText, el, focusElement } from './dom.js';
import { showToast } from './toast.js';

const ALLOWED_SCHEMES = /^(https:\/\/|mailto:|\/w\/)/i;
const MAX_PASTE_BYTES = 256 * 1024;
const CLIP_KEY = 'metis_clip_v1';
const BLOCK_TAGS = new Set(['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'p', 'ul', 'ol', 'li', 'pre', 'blockquote', 'aside', 'hr', 'table', 'div', 'section', 'article', 'main', 'header', 'figure']);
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
  const f = range.collapsed ? a : measure(range.endContainer, range.endOffset);
  const act = range.collapsed ? a : (sel.focusNode && root.contains(sel.focusNode) ? measure(sel.focusNode, sel.focusOffset) : f);
  return { anchor: a, focus: f, active: act, collapsed: range.collapsed };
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

export function readSpansFromDOM(root) {
  const spans = [], tagMarks = { b: 'b', strong: 'b', i: 'i', em: 'i', s: 's', del: 's', u: 'u' };
  const isTrailBr = (n) => { for (let c = n; c && c !== root; c = c.parentNode) if (c.nextSibling) return false; return true; };
  const walk = (node, marks) => {
    for (const ch of node.childNodes) {
      if (ch.nodeType === 3) { if (ch.nodeValue) spans.push(marks.length ? { t: 'text', v: ch.nodeValue, m: [...marks] } : { t: 'text', v: ch.nodeValue }); continue; }
      if (ch.nodeType !== 1) continue;
      const tag = ch.tagName.toLowerCase();
      if (ch.hasAttribute('data-mention')) { const id = ch.dataset.userId || '', v = ch.textContent || '@user'; spans.push(id ? { t: 'mention', id, v } : { t: 'text', v }); }
      else if (tag === 'code') { if (ch.textContent) spans.push({ t: 'code', v: ch.textContent }); }
      else if (tag === 'a') { const href = ch.getAttribute('href') || '', v = ch.textContent || ''; if (v) spans.push(ALLOWED_SCHEMES.test(href) ? (marks.length ? { t: 'link', href, v, m: [...marks] } : { t: 'link', href, v }) : { t: 'text', v }); }
      else if (tagMarks[tag]) walk(ch, [...marks, tagMarks[tag]]);
      else if (tag === 'br') { if (!isTrailBr(ch)) spans.push({ t: 'text', v: '\n' }); }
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
    if (s.t === 'code') { target.append(el('code', null, s.v)); continue; }
    if (s.t === 'mention') { target.append(el('span', { 'data-mention': '', 'data-user-id': s.id || '', contenteditable: 'false', textContent: s.v })); continue; }
    let node = document.createTextNode(s.v);
    for (const m of [...(s.m || [])].reverse()) if ('bisu'.includes(m)) node = el(m, null, node);
    if (s.t === 'link' && s.href && ALLOWED_SCHEMES.test(s.href)) node = el('a', { href: s.href, rel: 'noopener noreferrer nofollow ugc' }, node);
    target.append(node);
  }
}

export const spansLength = (spans) => (spans || []).reduce((n, s) => n + (s.t === 'mention' ? 1 : (s.v?.length || 0)), 0);
export const spansPlainText = (spans) => (spans || []).map((s) => s?.v || '').join('');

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
    return m.length ? { ...s, m } : { t: s.t, v: s.v, ...(s.href ? { href: s.href } : {}) };
  }), ...after];
}

function normalizePasteText(raw) {
  if (raw.length > MAX_PASTE_BYTES) showToast('Pasted content truncated to 256 KB');
  return raw.replace(/\r\n?/g, '\n').replace(/\u00a0/g, ' ').replace(/[\u200b-\u200d\ufeff]/g, '').slice(0, MAX_PASTE_BYTES);
}

function parseHTMLDoc(html) {
  const doc = new DOMParser().parseFromString(html.slice(0, MAX_PASTE_BYTES), 'text/html');
  $$('script,style,iframe,object,embed,svg,link,meta,noscript', doc.body).forEach((b) => b.remove());
  return doc;
}

function parseHTMLToSpans(html) {
  const doc = parseHTMLDoc(html);
  $$('img', doc.body).forEach((b) => b.remove());
  return readSpansFromDOM(doc.body);
}

const cleanSpans = (spans, keepM) => (spans || []).map((s) => (!keepM && s?.t === 'mention' ? { t: 'text', v: s.v || '' } : s));
const withSpans = (tag, spans) => { const n = el(tag); renderSpansToElement(n, spans || []); return n; };

export function normalizeTableRows(rawRows) {
  const rows = (rawRows || []).filter((r) => r?.length).slice(0, 500);
  if (!rows.length) return [];
  const cols = Math.min(50, Math.max(...rows.map((r) => r.length)));
  return rows.map((r) => Array.from({ length: cols }, (_, i) => r[i] || []));
}

export async function writeBlockClip(payload, clipData = null) {
  try { sessionStorage.setItem(CLIP_KEY, JSON.stringify(payload)); } catch {}
  if (clipData) { clipData.setData('text/html', payload.html); clipData.setData('text/plain', payload.plain); return true; }
  try {
    if (navigator.clipboard?.write && typeof ClipboardItem !== 'undefined') {
      await navigator.clipboard.write([new ClipboardItem({ 'text/html': new Blob([payload.html], { type: 'text/html' }), 'text/plain': new Blob([payload.plain], { type: 'text/plain' }) })]);
      return true;
    }
  } catch {}
  let ok = false;
  const onCp = (ev) => { ev.preventDefault(); ev.clipboardData?.setData('text/html', payload.html); ev.clipboardData?.setData('text/plain', payload.plain); ok = true; };
  document.addEventListener('copy', onCp, { capture: true, once: true });
  const ta = el('textarea', { className: 'sr-only', textContent: payload.plain || ' ' });
  document.body.append(ta); ta.select();
  try { document.execCommand('copy'); } catch {}
  ta.remove();
  document.removeEventListener('copy', onCp, { capture: true });
  return ok || copyText(payload.plain);
}

export function serializeBlocksToClipboard(blocks, workspaceId = '') {
  const list = blocks || [], minD = list.length ? Math.min(...list.map((b) => Number(b.depth) || 0)) : 0;
  const norm = [], plain = [], wrap = el('div');
  for (const b of list) {
    const t = b.type || 'paragraph', p = b.props || {}, d = Math.max(0, Math.min(4, (Number(b.depth) || 0) - minD));
    norm.push({ t, d, p });
    const ser = serializeBlockWithRegistry(t, p);
    if (ser?.node) wrap.append(ser.node);
    else if (ser?.html) { const tmp = parseHTMLDoc(ser.html); wrap.append(...tmp.body.childNodes); }
    if (ser?.plain) plain.push(ser.plain);
  }
  wrap.dataset.metisBlocks = JSON.stringify({ w: workspaceId || '', b: norm });
  return { html: wrap.outerHTML, plain: plain.filter((s) => s !== '').join('\n\n') };
}

async function resolveSlots(slots, helpers) {
  const out = [];
  for (const s of slots) {
    if (s.deferred) {
      const claimed = await resolvePluginPaste(s.candidates, s.input, helpers);
      if (claimed?.length) {
        for (const c of claimed) out.push({ ...c, depth: Math.min(4, (s.depth || 0) + (c.depth || 0)) });
      } else if (s.fallback) out.push(...s.fallback());
    } else out.push(s);
  }
  return out;
}

async function parseHTMLToBlocks(html, workspaceId = '', helpers = {}) {
  const doc = parseHTMLDoc(html);
  $$('.block-handle,.table-actions,.code-header,.doc-image-meta,.lease-pill', doc.body).forEach((n) => n.remove());
  const mr = $('[data-metis-blocks]', doc.body), slots = [];
  if (mr) {
    try {
      const data = JSON.parse(mr.dataset.metisBlocks || '{}'), sameWs = !!(workspaceId && data.w === workspaceId);
      for (const it of Array.isArray(data.b) ? data.b : []) {
        if (!it?.t || typeof it.t !== 'string') continue;
        const depth = Math.max(0, Math.min(4, Number(it.d) | 0)), p = it.p && typeof it.p === 'object' ? { ...it.p } : {};
        delete p.props_schema_version;
        if (Array.isArray(p.text)) p.text = cleanSpans(p.text, sameWs);
        if (Array.isArray(p.items)) p.items = p.items.map((x) => ({ ...x, text: cleanSpans(x?.text || [], sameWs), depth: Math.max(0, Math.min(4, Number(x?.depth) | 0)) }));
        if (it.t === 'table') { const rows = normalizeTableRows(p.rows).map((r) => r.map((c) => cleanSpans(c, sameWs))); if (!rows.length) continue; p.rows = rows; p.row_versions = rows.map(() => 1); }
        if (!sameWs) {
          delete p._preview_file_id; delete p._file_ids; delete p.preview_hash;
          if (typeof p._markdown === 'string' && /\]\(\/f\/[^)]+\)/.test(p._markdown)) p._markdown = p._search_text || it.t;
          if (it.t === 'image' || it.t === 'file' || it.t === 'database') {
            const lbl = p.caption || p.alt || p.name || '';
            if (lbl) slots.push({ type: 'paragraph', depth, props: { text: [{ t: 'text', v: lbl }] } });
            continue;
          }
        }
        if (isKnownBlockType(it.t) || p._markdown || p._search_text) slots.push({ type: it.t, depth, props: p });
      }
      return { isMetis: true, blocks: slots };
    } catch {}
  }
  $$('img', doc.body).forEach((b) => b.remove());
  const pushP = (sp, d, dst = slots) => { if (spansLength(sp) && spansPlainText(sp).trim()) dst.push({ type: 'paragraph', depth: d, props: { text: sp } }); };
  const parseCoreEl = (ch, d, dst) => {
    const tag = ch.tagName.toLowerCase();
    if (/^h[1-6]$/.test(tag)) { const sp = cleanSpans(readSpansFromDOM(ch), false); if (spansPlainText(sp).trim()) dst.push({ type: 'heading', depth: d, props: { level: tag === 'h1' ? 1 : tag === 'h2' ? 2 : 3, text: sp } }); }
    else if (tag === 'hr') dst.push({ type: 'divider', depth: d, props: {} });
    else if (tag === 'pre') { const cn = $('code', ch) || ch, m = /language-([a-z0-9_+-]+)/i.exec(cn.className || ch.className || ''); dst.push({ type: 'code', depth: d, props: { language: (m?.[1] || 'text').slice(0, 32), code: (cn.textContent || '').replace(/\n$/, '') } }); }
    else if (tag === 'blockquote' || tag === 'aside') { const sp = cleanSpans(readSpansFromDOM(ch), false); if (spansPlainText(sp).trim()) dst.push({ type: 'callout', depth: d, props: { icon: 'info', tone: 'neutral', text: sp } }); }
    else if (tag === 'table') { const rows = normalizeTableRows($$('tr', ch).map((tr) => $$('th,td', tr).map((c) => cleanSpans(readSpansFromDOM(c), false)))); if (rows.length) dst.push({ type: 'table', depth: d, props: { header: !!$('thead,th', ch), rows, row_versions: rows.map(() => 1) } }); }
    else if (tag === 'ul' || tag === 'ol') {
      const items = [];
      let hasCb = false;
      const collectList = (listEl, ld) => {
        for (const li of listEl.children) {
          if (li.tagName.toLowerCase() !== 'li') continue;
          const cl = li.cloneNode(true); $$(':scope>ul,:scope>ol', cl).forEach((n) => n.remove());
          const cb = $('input[type="checkbox"]', cl), chk = cb ? (cb.checked || cb.hasAttribute('checked')) : null;
          if (chk !== null) hasCb = true;
          cb?.remove();
          const sp = cleanSpans(readSpansFromDOM(cl), false);
          if (spansLength(sp) || chk !== null) items.push({ text: sp, depth: Math.min(4, ld), ...(chk !== null ? { checked: chk } : {}) });
          for (const sub of $$(':scope>ul,:scope>ol', li)) collectList(sub, ld + 1);
        }
      };
      collectList(ch, 0);
      if (items.length) {
        if (hasCb) dst.push({ type: 'todo', depth: d, props: { checked: !!items[0].checked, items: items.map((x) => ({ checked: !!x.checked, text: x.text, depth: x.depth })) } });
        else if (tag === 'ol') dst.push({ type: 'numbered_list', depth: d, props: { start: Math.max(1, Number(ch.getAttribute('start')) || 1), items } });
        else dst.push({ type: 'bullet_list', depth: d, props: { items } });
      }
    } else if (tag === 'p') pushP(cleanSpans(readSpansFromDOM(ch), false), d, dst);
    else ([...ch.children].some((c) => BLOCK_TAGS.has(c.tagName.toLowerCase())) ? walk(ch, d, dst) : pushP(cleanSpans(readSpansFromDOM(ch), false), d, dst));
  };
  const walk = (parent, d, dst = slots) => {
    let buf = [];
    const flush = () => { if (buf.length) { pushP(buf, d, dst); buf = []; } };
    for (const ch of parent.childNodes) {
      if (ch.nodeType === 3) { if (ch.nodeValue.trim()) buf.push({ t: 'text', v: ch.nodeValue }); continue; }
      if (ch.nodeType !== 1) continue;
      const hits = matchPasteTarget('html', ch);
      if (hits.length) {
        flush();
        dst.push({ deferred: true, depth: d, candidates: hits, input: { kind: 'html', node: ch, text: ch.textContent || '' }, fallback: () => { const fb = []; parseCoreEl(ch, d, fb); return fb; } });
        continue;
      }
      const tag = ch.tagName.toLowerCase();
      if (!BLOCK_TAGS.has(tag)) { buf.push(...cleanSpans(readSpansFromDOM(el('span', null, ch.cloneNode(true))), false)); continue; }
      flush();
      parseCoreEl(ch, d, dst);
    }
    flush();
  };
  walk(doc.body, 0);
  const blocks = await resolveSlots(slots, { ...helpers, readSpans: (n) => cleanSpans(readSpansFromDOM(n), false) });
  return { isMetis: false, blocks };
}

export function parseMarkdownBlocks(raw) {
  const lines = normalizePasteText(raw).split('\n'), out = [], txt = (v) => (v ? [{ t: 'text', v }] : []);
  const splitPipe = (s) => s.trim().replace(/^\||\|$/g, '').split('|').map((c) => txt(c.trim()));
  for (let i = 0; i < lines.length; i++) {
    const ln = lines[i], tr = ln.trim();
    if (tr.startsWith('```')) {
      const lang = tr.slice(3).trim() || 'text', code = [];
      while (++i < lines.length && !lines[i].trim().startsWith('```')) code.push(lines[i]);
      const body = code.join('\n'), hits = matchPasteTarget('code_fence', lang);
      if (hits.length) out.push({ deferred: true, depth: 0, candidates: hits, input: { kind: 'code_fence', language: lang, text: body }, fallback: () => [{ type: 'code', props: { language: lang, code: body } }] });
      else out.push({ type: 'code', props: { language: lang, code: body } });
    } else if (/^---+$/.test(tr)) out.push({ type: 'divider', props: {} });
    else if (/^\|.+\|$/.test(tr) && i + 1 < lines.length && /^\|[\s:|-]+\|$/.test(lines[i + 1].trim())) {
      const tRows = [splitPipe(tr)]; i += 1;
      while (i + 1 < lines.length && /^\|.+\|$/.test(lines[i + 1].trim())) tRows.push(splitPipe(lines[++i]));
      const norm = normalizeTableRows(tRows);
      if (norm.length) out.push({ type: 'table', props: { header: true, rows: norm, row_versions: norm.map(() => 1) } });
    } else if (/^#{1,3}\s+/.test(ln)) out.push({ type: 'heading', props: { level: ln.startsWith('### ') ? 3 : ln.startsWith('## ') ? 2 : 1, text: txt(ln.replace(/^#{1,3}\s+/, '')) } });
    else if (/^\s*[-*]\s+\[([ xX])\]\s*/.test(ln)) {
      const items = [];
      for (; i < lines.length && /^\s*[-*]\s+\[([ xX])\]\s*/.test(lines[i]); i++) {
        const m = /^(\s*)[-*]\s+\[([ xX])\]\s*(.*)$/.exec(lines[i]);
        items.push({ checked: m[2].toLowerCase() === 'x', text: txt(m[3]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'todo', props: { checked: !!items[0]?.checked, items } });
    } else if (/^\s*[-*]\s+/.test(ln)) {
      const items = [];
      for (; i < lines.length && /^\s*[-*]\s+/.test(lines[i]) && !/^\s*[-*]\s+\[[ xX]\]/.test(lines[i]); i++) {
        const m = /^(\s*)[-*]\s+(.*)$/.exec(lines[i]);
        items.push({ text: txt(m[2]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'bullet_list', props: { items } });
    } else if (/^\s*\d+[.)]\s+/.test(ln)) {
      const items = [];
      let start = 1;
      for (; i < lines.length && /^\s*\d+[.)]\s+/.test(lines[i]); i++) {
        const m = /^(\s*)(\d+)[.)]\s+(.*)$/.exec(lines[i]);
        if (!items.length) start = Math.max(1, Math.min(9999, Number(m[2]) || 1));
        items.push({ text: txt(m[3]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'numbered_list', props: { start, items } });
    } else if (/^>\s+/.test(ln)) out.push({ type: 'callout', props: { icon: 'info', tone: 'neutral', text: txt(ln.replace(/^>\s+/, '')) } });
    else if (tr) {
      const hits = matchPasteTarget('markdown', ln);
      if (hits.length) out.push({ deferred: true, depth: 0, candidates: hits, input: { kind: 'markdown', text: ln }, fallback: () => [{ type: 'paragraph', props: { text: txt(ln) } }] });
      else out.push({ type: 'paragraph', props: { text: txt(ln) } });
    }
  }
  return out;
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

export function getNativeCrossBlocks(blocksContainer, blockMap) {
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed || !sel.rangeCount) return null;
  const r = sel.getRangeAt(0), blk = (n) => (n?.nodeType === 1 ? n : n?.parentElement)?.closest?.('.block[data-block-id]');
  const b1 = blk(r.startContainer), b2 = blk(r.endContainer);
  if (!b1 || !b2 || b1 === b2 || !blocksContainer.contains(b1) || !blocksContainer.contains(b2)) return null;
  const all = $$('.block[data-block-id]', blocksContainer), i1 = all.indexOf(b1), i2 = all.indexOf(b2);
  if (i1 < 0 || i2 < 0) return null;
  const ordered = all.slice(Math.min(i1, i2), Math.max(i1, i2) + 1);
  const offIn = (ed, node, off) => { const rr = document.createRange(); rr.setStart(ed, 0); rr.setEnd(node, off); return rr.toString().length; };
  const blocks = ordered.map((n, idx) => {
    const mod = blockModelFor(n, blockMap), ed = $('.block-editable', n);
    if (ed && mod.type !== 'code' && (idx === 0 || idx === ordered.length - 1)) {
      const sp = mod.props?.text || [];
      if (idx === 0 && ed.contains(r.startContainer)) return { ...mod, props: { ...mod.props, text: splitSpansAt(sp, offIn(ed, r.startContainer, r.startOffset))[1] } };
      if (idx === ordered.length - 1 && ed.contains(r.endContainer)) return { ...mod, props: { ...mod.props, text: splitSpansAt(sp, offIn(ed, r.endContainer, r.endOffset))[0] } };
    }
    return mod;
  });
  return { ordered, blocks };
}

export function startPointerBlockSelect(e, blocksContainer, opts) {
  if (e.button !== 0 || e.target?.closest?.('.block-handle,button,input,textarea,select,a,.db-section,#slash-popover,#format-toolbar,#link-popover,#mention-popover,#block-menu,[data-editable-title]')) return;
  const blockAtY = (y) => {
    const list = $$('.block[data-block-id]', blocksContainer);
    for (const n of list) if (y <= n.getBoundingClientRect().bottom + 4) return n;
    return list[list.length - 1] || null;
  };
  const startEl = e.target?.closest?.('.block[data-block-id]') || (e.target?.closest?.('#page-blocks,.page-canvas') ? blockAtY(e.clientY) : null);
  const startId = startEl?.dataset?.blockId;
  if (!startId) return;
  if (e.shiftKey) {
    const anchor = opts.getAnchor() || document.activeElement?.closest?.('[data-block-id]')?.dataset?.blockId || startId;
    if (anchor !== startId || opts.hasSel()) { e.preventDefault(); opts.select(anchor, startId, true); return; }
  }
  const disabled = [];
  for (let cur = startEl; cur && cur !== blocksContainer; cur = cur.parentElement) {
    if (cur.classList?.contains('block') && cur.draggable) { cur.draggable = false; disabled.push(cur); }
  }
  opts.setDragging(true);
  let moved = false;
  const onMove = (ev) => {
    const overId = (document.elementFromPoint(ev.clientX, ev.clientY)?.closest?.('.block[data-block-id]') || blockAtY(ev.clientY))?.dataset?.blockId;
    if (!overId || (!moved && overId === startId)) return;
    if (!moved) { moved = true; document.activeElement?.closest?.('.block-editable')?.blur?.(); }
    opts.select(startId, overId, false);
  };
  const onUp = () => {
    for (const n of disabled) n.draggable = true;
    for (const ev of ['pointermove', 'pointerup', 'pointercancel']) window.removeEventListener(ev, ev === 'pointermove' ? onMove : onUp);
    opts.setDragging(false);
    if (moved) opts.onDone();
  };
  window.addEventListener('pointermove', onMove);
  window.addEventListener('pointerup', onUp);
  window.addEventListener('pointercancel', onUp);
}

const readClip = (dt) => (dt?.getData ? { plain: dt.getData('text/plain') || '', html: dt.getData('text/html') || '' } : { plain: dt?.plain || '', html: dt?.html || '' });

export async function parseClipboardBlocks(dt, workspaceId = '', helpers = {}) {
  const { plain, html } = readClip(dt);
  if (html.includes('data-metis-blocks')) return parseHTMLToBlocks(html, workspaceId, helpers);
  let cached = null;
  try { cached = JSON.parse(sessionStorage.getItem(CLIP_KEY) || 'null'); } catch {}
  if (cached?.html && plain && normalizePasteText(plain) === normalizePasteText(cached.plain || '')) return parseHTMLToBlocks(cached.html, workspaceId, helpers);
  const tr = plain.trim();
  if (tr && !tr.includes('\n') && !/\s/.test(tr)) {
    const urlHits = matchPasteTarget('url', tr);
    if (urlHits.length) {
      const claimed = await resolvePluginPaste(urlHits, { kind: 'url', text: tr }, helpers);
      if (claimed?.length) return { isMetis: false, blocks: claimed };
    }
  }
  if (html) {
    const hasBlockTag = /<(h[1-6]|p|ul|ol|li|pre|blockquote|aside|hr|table|div|section|article)\b/i.test(html);
    if (hasBlockTag || [...parseHTMLDoc(html).body.querySelectorAll('*')].some((n) => matchPasteTarget('html', n).length)) {
      const res = await parseHTMLToBlocks(html, '', helpers);
      if (res.blocks.length > 1 || (res.blocks.length === 1 && res.blocks[0].type !== 'paragraph')) return res;
    }
  }
  if (plain.includes('\n')) {
    const md = await resolveSlots(parseMarkdownBlocks(plain), { ...helpers, readSpans: (n) => cleanSpans(readSpansFromDOM(n), false) });
    if (md.length) return { isMetis: false, blocks: md };
  } else if (tr) {
    const mdHits = matchPasteTarget('markdown', tr);
    if (mdHits.length) {
      const claimed = await resolvePluginPaste(mdHits, { kind: 'markdown', text: tr }, { ...helpers, readSpans: (n) => cleanSpans(readSpansFromDOM(n), false) });
      if (claimed?.length) return { isMetis: false, blocks: claimed };
    }
  }
  return { isMetis: false, blocks: [] };
}

export function applyPasteToEditable(ed, dt) {
  if (!ed || !dt) return false;
  const { plain, html } = readClip(dt);
  const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
  let ins;
  if (html && /<(strong|b|em|i|u|s|del|strike|code|a)\b/i.test(html)) ins = parseHTMLToSpans(html);
  else if (plain) {
    const clean = normalizePasteText(plain), tr = clean.trim();
    ins = ALLOWED_SCHEMES.test(tr) && !/\s/.test(tr) ? [{ t: 'link', href: tr, v: tr }] : [{ t: 'text', v: clean }];
  } else if (html) ins = parseHTMLToSpans(html);
  else return false;
  const [left, , right] = sliceSpans(readSpansFromDOM(ed), start, end);
  renderSpansToElement(ed, [...left, ...ins, ...right]);
  setCaretOffset(ed, start + spansLength(ins));
  return true;
}

export function applyLinkToRange(ed, start, end, href, onAfter) {
  const bEl = ed?.closest?.('[data-block-id]');
  if (!ed || !bEl || end <= start) return false;
  const [before, mid, after] = sliceSpans(readSpansFromDOM(ed), start, end);
  if (href === null) {
    renderSpansToElement(ed, [...before, ...mid.map((s) => (s.t === 'link' ? (s.m?.length ? { t: 'text', v: s.v, m: s.m } : { t: 'text', v: s.v }) : s)), ...after]);
  } else {
    const tr = String(href || '').trim();
    if (!ALLOWED_SCHEMES.test(tr)) { showToast('Link must start with https://, mailto:, or /w/'); return false; }
    if (mid.some((s) => s.t === 'mention')) { showToast('Cannot apply link over a mention'); return false; }
    renderSpansToElement(ed, [...before, { t: 'link', href: tr, v: spansPlainText(mid) }, ...after]);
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
  const spans = readSpansFromDOM(ed), [before, mid, after] = sliceSpans(spans, start, end);
  if (fmt === 'link') {
    onRequestLink?.({ blockEl: bEl, ed, start, end, currentHref: mid.find((s) => s.t === 'link')?.href || '', rect: range.getBoundingClientRect() });
    return;
  }
  let nextSpans;
  if (fmt === 'code') {
    if (mid.some((s) => s.t === 'mention')) { showToast('Cannot apply code over a mention'); return; }
    const allCode = mid.length > 0 && mid.every((s) => s.t === 'code');
    nextSpans = [...before, { t: allCode ? 'text' : 'code', v: spansPlainText(mid) }, ...after];
  } else nextSpans = applyMarkToRange(spans, start, end, fmt);
  renderSpansToElement(ed, nextSpans);
  setCaretOffset(ed, start, end);
  onAfter(bEl);
}
