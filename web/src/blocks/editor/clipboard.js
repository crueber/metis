// Lazy clipboard serialization, paste sanitization, Markdown/HTML parsing, and cross-block selection.
import { isKnownBlockType, matchPasteTarget, resolvePluginPaste, serializeBlockWithRegistry } from '../../js/block-registry.js';
import { $, $$, copyText, el } from '../../js/dom.js';
import { ALLOWED_SCHEMES, blockModelFor, cleanSpans, getCaretOffset, normalizeTableRows, readSpansFromDOM, renderSpansToElement, setCaretOffset, sliceSpans, spansLength, spansPlainText, splitSpansAt } from '../../js/spans.js';
import { showToast } from '../../js/toast.js';

const MAX_PASTE_BYTES = 256 * 1024;
const CLIP_KEY = 'metis_clip_v1';
const BLOCK_TAGS = new Set(['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'p', 'ul', 'ol', 'li', 'pre', 'blockquote', 'aside', 'hr', 'table', 'div', 'section', 'article', 'main', 'header', 'figure']);

export function normalizePasteText(raw) {
  const s = String(raw || '');
  if (s.length > MAX_PASTE_BYTES) showToast('Pasted content truncated to 256 KB');
  return s.replace(/\r\n?/g, '\n').replace(/\u00a0/g, ' ').replace(/[\u200b-\u200d\ufeff]/g, '').slice(0, MAX_PASTE_BYTES);
}

export function parseHTMLDoc(html) {
  const doc = new DOMParser().parseFromString(String(html || '').slice(0, MAX_PASTE_BYTES), 'text/html');
  $$('script,style,iframe,object,embed,svg,link,meta,noscript', doc.body).forEach((b) => b.remove());
  return doc;
}

export function parseHTMLToSpans(html) {
  const doc = parseHTMLDoc(html);
  $$('img', doc.body).forEach((b) => b.remove());
  return readSpansFromDOM(doc.body);
}

const INLINE_MD_RE = /\[([^\]\n]+)\]\(([^)\s]+)\)|`([^`\n]+)`|\$([^\s$][^$\n]{0,510}?[^\s$]|\S)\$|\*\*([^*\n]+)\*\*|~~([^~\n]+)~~|\*([^*\s][^*\n]*?[^*\s]|[^*\s])\*/g;

export function parseInlineMarkdownSpans(text) {
  const src = String(text || '');
  if (!src) return [];
  const out = [];
  const pushText = (v) => {
    if (!v) return;
    const prev = out[out.length - 1];
    if (prev?.t === 'text' && !prev.m?.length && !prev.c && !prev.bg) prev.v += v;
    else out.push({ t: 'text', v });
  };
  let last = 0, m;
  INLINE_MD_RE.lastIndex = 0;
  while ((m = INLINE_MD_RE.exec(src))) {
    if (m.index > last) pushText(src.slice(last, m.index));
    if (m[1] !== undefined) {
      if (ALLOWED_SCHEMES.test(m[2])) out.push({ t: 'link', href: m[2], v: m[1] });
      else pushText(m[0]);
    } else if (m[3] !== undefined) {
      out.push({ t: 'code', v: m[3] });
    } else if (m[4] !== undefined) {
      if (m[4].length <= 512) out.push({ t: 'math', v: m[4] });
      else pushText(m[0]);
    } else if (m[5] !== undefined) {
      out.push({ t: 'text', v: m[5], m: ['b'] });
    } else if (m[6] !== undefined) {
      out.push({ t: 'text', v: m[6], m: ['s'] });
    } else if (m[7] !== undefined) {
      out.push({ t: 'text', v: m[7], m: ['i'] });
    }
    last = m.index + m[0].length;
  }
  if (last < src.length) pushText(src.slice(last));
  return out;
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

export async function resolveSlots(slots, helpers) {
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

export async function parseHTMLToBlocks(html, workspaceId = '', helpers = {}) {
  const doc = parseHTMLDoc(html);
  $$('.block-handle,.table-actions,.code-header,.doc-image-meta,.lease-pill,.toggle-btn,.col-resize-handle', doc.body).forEach((n) => n.remove());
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
    else if (tag === 'aside' || ch.classList?.contains('doc-callout')) { const sp = cleanSpans(readSpansFromDOM(ch), false); if (spansPlainText(sp).trim()) dst.push({ type: 'callout', depth: d, props: { icon: 'info', tone: 'neutral', text: sp } }); }
    else if (tag === 'blockquote') { const sp = cleanSpans(readSpansFromDOM(ch), false); if (spansPlainText(sp).trim()) dst.push({ type: 'blockquote', depth: d, props: { text: sp } }); }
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
  const lines = normalizePasteText(raw).split('\n'), out = [], mdSp = (v) => parseInlineMarkdownSpans(v);
  const splitPipe = (s) => s.trim().replace(/^\||\|$/g, '').split('|').map((c) => mdSp(c.trim()));
  for (let i = 0; i < lines.length; i++) {
    const ln = lines[i], tr = ln.trim();
    if (tr.startsWith('```')) {
      const lang = tr.slice(3).trim() || 'text', code = [];
      while (++i < lines.length && !lines[i].trim().startsWith('```')) code.push(lines[i]);
      const body = code.join('\n'), hits = matchPasteTarget('code_fence', lang);
      if (hits.length) out.push({ deferred: true, depth: 0, candidates: hits, input: { kind: 'code_fence', language: lang, text: body }, fallback: () => [{ type: 'code', props: { language: lang, code: body } }] });
      else out.push({ type: 'code', props: { language: lang, code: body } });
    } else if (/^\$\$(.+)\$\$$/.test(tr)) {
      out.push({ type: 'equation', props: { expression: tr.slice(2, -2).trim() } });
    } else if (tr === '$$') {
      const eq = [];
      while (++i < lines.length && lines[i].trim() !== '$$') eq.push(lines[i]);
      out.push({ type: 'equation', props: { expression: eq.join('\n').trim() } });
    } else if (/^---+$/.test(tr)) out.push({ type: 'divider', props: {} });
    else if (/^\|.+\|$/.test(tr) && i + 1 < lines.length && /^\|[\s:|-]+\|$/.test(lines[i + 1].trim())) {
      const tRows = [splitPipe(tr)]; i += 1;
      while (i + 1 < lines.length && /^\|.+\|$/.test(lines[i + 1].trim())) tRows.push(splitPipe(lines[++i]));
      const norm = normalizeTableRows(tRows);
      if (norm.length) out.push({ type: 'table', props: { header: true, rows: norm, row_versions: norm.map(() => 1) } });
    } else if (/^#{1,3}\s+/.test(ln)) out.push({ type: 'heading', props: { level: ln.startsWith('### ') ? 3 : ln.startsWith('## ') ? 2 : 1, text: mdSp(ln.replace(/^#{1,3}\s+/, '')) } });
    else if (/^\s*[-*]\s+\[([ xX])\]\s*/.test(ln)) {
      const items = [];
      for (; i < lines.length && /^\s*[-*]\s+\[([ xX])\]\s*/.test(lines[i]); i++) {
        const m = /^(\s*)[-*]\s+\[([ xX])\]\s*(.*)$/.exec(lines[i]);
        items.push({ checked: m[2].toLowerCase() === 'x', text: mdSp(m[3]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'todo', props: { checked: !!items[0]?.checked, items } });
    } else if (/^\s*[-*]\s+/.test(ln)) {
      const items = [];
      for (; i < lines.length && /^\s*[-*]\s+/.test(lines[i]) && !/^\s*[-*]\s+\[[ xX]\]/.test(lines[i]); i++) {
        const m = /^(\s*)[-*]\s+(.*)$/.exec(lines[i]);
        items.push({ text: mdSp(m[2]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'bullet_list', props: { items } });
    } else if (/^\s*\d+[.)]\s+/.test(ln)) {
      const items = [];
      let start = 1;
      for (; i < lines.length && /^\s*\d+[.)]\s+/.test(lines[i]); i++) {
        const m = /^(\s*)(\d+)[.)]\s+(.*)$/.exec(lines[i]);
        if (!items.length) start = Math.max(1, Math.min(9999, Number(m[2]) || 1));
        items.push({ text: mdSp(m[3]), depth: Math.min(4, Math.floor(m[1].length / 2)) });
      }
      i -= 1;
      out.push({ type: 'numbered_list', props: { start, items } });
    } else if (/^>\s+/.test(ln)) out.push({ type: 'blockquote', props: { text: mdSp(ln.replace(/^>\s+/, '')) } });
    else if (tr) {
      const hits = matchPasteTarget('markdown', ln);
      if (hits.length) out.push({ deferred: true, depth: 0, candidates: hits, input: { kind: 'markdown', text: ln }, fallback: () => [{ type: 'paragraph', props: { text: mdSp(ln) } }] });
      else out.push({ type: 'paragraph', props: { text: mdSp(ln) } });
    }
  }
  return out;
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
  if (html && /<(strong|b|em|i|u|s|del|strike|code|a|span)\b/i.test(html)) ins = parseHTMLToSpans(html);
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
  if (e.button !== 0 || e.target?.closest?.('.block-handle,button,input,textarea,select,a,.db-section,#slash-popover,#format-toolbar,#link-popover,#mention-popover,#block-menu,[data-editable-title],.doc-equation,.col-resize-handle')) return;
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

export async function handlePasteIntoEditor(clip, blockEl, ed, ctx) {
  const parsed = await parseClipboardBlocks(clip, ctx.workspaceId, { uploadFile: ctx.uploadFile });
  const asBlocks = parsed.blocks.length ? parsed.blocks : (clip.plain ? [{ type: 'paragraph', depth: 0, props: { text: [{ t: 'text', v: clip.plain }] } }] : []);
  const commit = (blks, loc, del = [], trimmed = null) => {
    const res = ctx.insertBlocksBatch(blks, loc);
    ctx.pushUndo(del.length || trimmed ? { kind: 'batch-replace', deleted: del, inserted: res.items, ...(trimmed ? { trimmed } : {}) } : { kind: 'batch-insert', items: res.items });
    return res;
  };
  const trimEd = (id, edEl, before, left) => { ctx.setText(id, edEl, left); return { blockId: id, before, after: left }; };
  if (ctx.hasSelection()) {
    if (!asBlocks.length) return;
    const ordered = ctx.getSelectedBlocks(), firstLoc = ctx.blockLoc(ordered[0]);
    const deleted = ordered.map(ctx.snapshotBlockItem), baseD = Number(ordered[0].dataset.depth || 0);
    ctx.removeAll(ordered);
    ctx.clearSel();
    const res = commit(asBlocks, { parentId: firstLoc.parentId, afterId: firstLoc.afterId || '__start__', depth: baseD }, deleted);
    ctx.announce(`Pasted ${res.items.length} ${res.items.length === 1 ? 'block' : 'blocks'}`);
    return;
  }
  if (ed && blockEl) {
    const bt = blockEl.dataset.blockType || '';
    if (bt !== 'code' && parsed.blocks.length) {
      const spans = readSpansFromDOM(ed), totalLen = spansLength(spans);
      const { anchor, focus } = getCaretOffset(ed), start = Math.min(anchor, focus), end = Math.max(anchor, focus);
      const isEmpty = bt === 'paragraph' && !totalLen, isAll = totalLen > 0 && !start && end >= totalLen;
      if (parsed.blocks.length > 1 || parsed.blocks[0].type !== 'paragraph' || (parsed.isMetis && (isEmpty || isAll))) {
        const loc = ctx.blockLoc(blockEl), baseD = Number(blockEl.dataset.depth || 0), id = blockEl.dataset.blockId;
        const putLoc = (a) => ({ parentId: loc.parentId, afterId: a, depth: baseD });
        if (ctx.isListType(bt)) commit(parsed.blocks, putLoc(id));
        else if (isEmpty || isAll) { const del = [ctx.snapshotBlockItem(blockEl)]; ctx.removeBlock(blockEl, id); commit(parsed.blocks, putLoc(loc.afterId || '__start__'), del); }
        else if (!start && !end) commit(parsed.blocks, putLoc(loc.afterId || '__start__'));
        else if (end >= totalLen) commit(parsed.blocks, putLoc(id), [], start < end ? trimEd(id, ed, spans, sliceSpans(spans, start, end)[0]) : null);
        else { const [left, , right] = sliceSpans(spans, start, end); commit([...parsed.blocks, { type: 'paragraph', depth: 0, props: { text: right } }], putLoc(id), [], trimEd(id, ed, spans, left)); }
        return;
      }
    }
    if (applyPasteToEditable(ed, clip)) ctx.syncBlockTextModel(blockEl, true);
    return;
  }
  if (!asBlocks.length) return;
  const loc = blockEl ? { parentId: ctx.blockLoc(blockEl).parentId, afterId: blockEl.dataset.blockId, depth: Number(blockEl.dataset.depth || 0) } : { parentId: null, afterId: ctx.lastBlockId(), depth: 0 };
  commit(asBlocks, loc);
}

export default {
  normalizePasteText,
  parseHTMLDoc,
  parseHTMLToSpans,
  parseInlineMarkdownSpans,
  writeBlockClip,
  serializeBlocksToClipboard,
  resolveSlots,
  parseHTMLToBlocks,
  parseMarkdownBlocks,
  parseClipboardBlocks,
  applyPasteToEditable,
  getNativeCrossBlocks,
  startPointerBlockSelect,
  handlePasteIntoEditor,
};
