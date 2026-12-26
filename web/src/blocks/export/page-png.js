// Metis Whole-Page PNG Exporter (lazy-loaded ES module, zero external dependencies).
// Composites the live page DOM (title + all core & plugin blocks) onto a HiDPI 2D <canvas>
// in the active light/dark theme without SVG foreignObject tainting.
import { get, post as apiPost, scopeUrl } from '../../js/api.js';
import { $, $$, aria, btn, clearChildren, el, focusElement, on, readBootstrap, setTabActive } from '../../js/dom.js';
import { spansPlainText } from '../../js/spans.js';
import { showToast as defaultShowToast } from '../../js/toast.js';

const PAGE_W = 860;
const PAD_X = 56;
const PAD_Y = 48;
const CONTENT_W = PAGE_W - PAD_X * 2;
const MAX_CANVAS_H = 14000;

const COLOR_SET = new Set(['muted', 'red', 'orange', 'yellow', 'green', 'blue', 'purple', 'pink']);

function readTheme() {
  const cs = getComputedStyle(document.documentElement);
  const g = (v, fb) => cs.getPropertyValue(v).trim() || fb;
  const dark = document.documentElement.dataset.themeTone === 'dark' || document.documentElement.dataset.theme === 'dark';
  return {
    dark,
    bg: g('--bg-canvas', dark ? '#191816' : '#FAF8F5'),
    card: g('--bg-card', dark ? '#22201D' : '#FCFBF9'),
    elevated: g('--bg-elevated', dark ? '#24221F' : '#FFFFFF'),
    sidebar: g('--bg-sidebar', dark ? '#201E1B' : '#F2EFEA'),
    codeBg: g('--bg-code', dark ? '#211F1C' : '#F4F1EC'),
    calloutBg: g('--bg-callout', dark ? '#26211D' : '#F7F1EB'),
    border: g('--border', dark ? '#322F2A' : '#E4DFD7'),
    borderStrong: g('--border-strong', dark ? '#433E37' : '#D5CEC3'),
    ink: g('--ink-primary', dark ? '#EDE8E0' : '#1F1E1C'),
    muted: g('--ink-secondary', dark ? '#A39D93' : '#6B665E'),
    accent: g('--accent', dark ? '#D46A43' : '#C25934'),
    accentInk: g('--accent-ink', dark ? '#E08260' : '#A84A28'),
    accentTint: g('--accent-tint', dark ? '#35231C' : '#F6E6DF'),
    accentBorder: g('--accent-border', dark ? '#5C3729' : '#E7C3B5'),
    sage: g('--sage', dark ? '#6EA889' : '#3F6E56'),
    sageTint: g('--sage-tint', dark ? '#1E2E26' : '#E5EFE9'),
    amber: g('--amber', dark ? '#D2A35B' : '#8C6226'),
    amberTint: g('--amber-tint', dark ? '#31281B' : '#F5ECE0'),
    txtColors: {
      muted: g('--tok-txt-muted', dark ? '#B6AFA5' : '#575049'),
      red: g('--tok-txt-red', dark ? '#F29494' : '#9E2A2B'),
      orange: g('--tok-txt-orange', dark ? '#F2AD73' : '#9A4812'),
      yellow: g('--tok-txt-yellow', dark ? '#E6CA67' : '#75560A'),
      green: g('--tok-txt-green', dark ? '#79CFA3' : '#1D6443'),
      blue: g('--tok-txt-blue', dark ? '#85B8E8' : '#1D4E78'),
      purple: g('--tok-txt-purple', dark ? '#BEA6EB' : '#5A4585'),
      pink: g('--tok-txt-pink', dark ? '#EB95BE' : '#92335E'),
    },
    bgColors: {
      muted: g('--tok-bg-muted', dark ? 'rgba(182,175,165,0.16)' : 'rgba(87,80,73,0.13)'),
      red: g('--tok-bg-red', dark ? 'rgba(235,100,100,0.2)' : 'rgba(185,56,56,0.14)'),
      orange: g('--tok-bg-orange', dark ? 'rgba(235,145,72,0.2)' : 'rgba(184,92,26,0.15)'),
      yellow: g('--tok-bg-yellow', dark ? 'rgba(215,178,52,0.2)' : 'rgba(186,140,22,0.18)'),
      green: g('--tok-bg-green', dark ? 'rgba(74,182,128,0.2)' : 'rgba(34,112,77,0.15)'),
      blue: g('--tok-bg-blue', dark ? 'rgba(92,158,222,0.22)' : 'rgba(29,78,120,0.14)'),
      purple: g('--tok-bg-purple', dark ? 'rgba(164,134,222,0.22)' : 'rgba(99,73,146,0.15)'),
      pink: g('--tok-bg-pink', dark ? 'rgba(218,110,162,0.22)' : 'rgba(164,54,102,0.15)'),
    },
    sans: 'Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif',
    serif: 'Newsreader, Georgia, "Times New Roman", serif',
    mono: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
  };
}

function drawRoundRect(ctx, x, y, w, h, r) {
  const rad = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.arcTo(x + w, y, x + w, y + h, rad);
  ctx.arcTo(x + w, y + h, x, y + h, rad);
  ctx.arcTo(x, y + h, x, y, rad);
  ctx.arcTo(x, y, x + w, y, rad);
  ctx.closePath();
}

function blobToImage(blob) {
  return new Promise((resolve) => {
    if (!blob) { resolve(null); return; }
    const fr = new FileReader();
    fr.onload = () => {
      const img = new Image();
      img.onload = () => resolve(img);
      img.onerror = () => resolve(null);
      img.src = String(fr.result || '');
    };
    fr.onerror = () => resolve(null);
    fr.readAsDataURL(blob);
  });
}

function loadImageEl(src) {
  return new Promise((resolve) => {
    if (!src) { resolve(null); return; }
    const img = new Image();
    img.onload = () => resolve(img);
    img.onerror = () => resolve(null);
    img.src = src;
  });
}

// Extract styled inline runs from a live editable or rendered DOM element.
function collectRuns(root, inherit = {}) {
  const runs = [];
  if (!root) return runs;
  const walk = (n, st) => {
    if (n.nodeType === 3) {
      const text = (n.nodeValue || '').replace(/\u00A0/g, ' ');
      if (text) runs.push({ text, ...st });
      return;
    }
    if (n.nodeType !== 1) return;
    const tag = n.tagName.toLowerCase();
    if (tag === 'br') { runs.push({ text: '\n', ...st }); return; }
    const next = { ...st };
    if (tag === 'strong' || tag === 'b') next.bold = true;
    else if (tag === 'em' || tag === 'i') next.italic = true;
    else if (tag === 'u') next.underline = true;
    else if (tag === 's' || tag === 'del' || tag === 'strike') next.strike = true;
    else if (tag === 'code') next.code = true;
    else if (tag === 'a') next.link = true;
    else if (n.classList?.contains('mention-chip')) next.mention = true;
    for (const cls of n.classList || []) {
      if (cls.startsWith('txt-') && COLOR_SET.has(cls.slice(4))) next.color = cls.slice(4);
      else if (cls.startsWith('bg-') && COLOR_SET.has(cls.slice(3))) next.bg = cls.slice(3);
    }
    for (const ch of n.childNodes) walk(ch, next);
  };
  walk(root, inherit);
  return runs;
}

function fontForRun(run, baseSize, family, theme) {
  if (run.code) return `${Math.max(11, baseSize - 1.5)}px ${theme.mono}`;
  const weight = run.bold ? '600 ' : '';
  const style = run.italic ? 'italic ' : '';
  return `${style}${weight}${baseSize}px ${family}`;
}

// Word-wrap styled runs into lines of drawable tokens.
function layoutRuns(ctx, runs, maxW, baseSize, family, theme) {
  const lines = [[]];
  let curW = 0;

  const pushBreak = () => { lines.push([]); curW = 0; };

  for (const run of runs) {
    const segs = run.text.split('\n');
    segs.forEach((seg, si) => {
      if (si > 0) pushBreak();
      if (!seg) return;
      ctx.font = fontForRun(run, baseSize, family, theme);
      const tokens = seg.match(/\S+|\s+/g) || [];
      for (const tok of tokens) {
        const isSpace = /^\s+$/.test(tok);
        if (isSpace && lines[lines.length - 1].length === 0) continue;
        const pad = run.code || run.mention ? 8 : 0;
        const tw = ctx.measureText(tok).width + pad;
        if (curW + tw > maxW && lines[lines.length - 1].length > 0 && !isSpace) {
          pushBreak();
        }
        // Hard-wrap an overly long single token
        if (tw > maxW && !isSpace) {
          let chunk = '';
          for (const ch of tok) {
            if (chunk && ctx.measureText(chunk + ch).width + pad > maxW) {
              lines[lines.length - 1].push({ ...run, text: chunk, w: ctx.measureText(chunk).width + pad });
              pushBreak();
              chunk = ch;
            } else {
              chunk += ch;
            }
          }
          if (chunk) {
            const cw = ctx.measureText(chunk).width + pad;
            lines[lines.length - 1].push({ ...run, text: chunk, w: cw });
            curW += cw;
          }
        } else {
          lines[lines.length - 1].push({ ...run, text: tok, w: tw });
          curW += tw;
        }
      }
    });
  }
  return lines;
}

function drawLines(ctx, lines, x, y, baseSize, lineH, family, theme, defaultColor) {
  ctx.textAlign = 'left';
  ctx.textBaseline = 'middle';
  let cy = y + lineH / 2;
  for (const line of lines) {
    let cx = x;
    for (const tok of line) {
      ctx.font = fontForRun(tok, baseSize, family, theme);
      if (tok.code || tok.mention) {
        drawRoundRect(ctx, cx, cy - baseSize * 0.62, tok.w, baseSize * 1.24, 4);
        ctx.fillStyle = tok.mention ? theme.accentTint : theme.codeBg;
        ctx.fill();
        ctx.fillStyle = tok.mention ? theme.accentInk : (tok.color ? theme.txtColors[tok.color] : theme.ink);
        ctx.fillText(tok.text, cx + 4, cy);
      } else {
        if (tok.bg && theme.bgColors[tok.bg]) {
          drawRoundRect(ctx, cx - 1, cy - baseSize * 0.62, tok.w + 2, baseSize * 1.24, 3);
          ctx.fillStyle = theme.bgColors[tok.bg];
          ctx.fill();
        }
        const fg = tok.color && theme.txtColors[tok.color]
          ? theme.txtColors[tok.color]
          : (tok.link ? theme.accentInk : (defaultColor || theme.ink));
        ctx.fillStyle = fg;
        ctx.fillText(tok.text, cx, cy);
      }
      if (tok.link || tok.underline) {
        ctx.strokeStyle = tok.color && theme.txtColors[tok.color]
          ? theme.txtColors[tok.color]
          : (tok.link ? theme.accentInk : (defaultColor || theme.ink));
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(cx, cy + baseSize * 0.52);
        ctx.lineTo(cx + tok.w, cy + baseSize * 0.52);
        ctx.stroke();
      }
      if (tok.strike) {
        ctx.strokeStyle = defaultColor || theme.muted;
        ctx.lineWidth = 1.2;
        ctx.beginPath();
        ctx.moveTo(cx, cy);
        ctx.lineTo(cx + tok.w, cy);
        ctx.stroke();
      }
      cx += tok.w;
    }
    cy += lineH;
  }
  return lines.length * lineH;
}

function wrapPlainLines(ctx, text, maxW) {
  const out = [];
  for (const raw of String(text || '').split('\n')) {
    if (!raw) { out.push(''); continue; }
    let line = '';
    for (const ch of raw) {
      if (line && ctx.measureText(line + ch).width > maxW) {
        out.push(line);
        line = ch;
      } else {
        line += ch;
      }
    }
    out.push(line);
  }
  return out;
}

function getInputText(el) {
  if (!el) return '';
  return ('value' in el ? el.value : el.textContent || '').trim();
}

async function ensureAllBlocksLoaded() {
  const stack = document.querySelector('#page-blocks');
  if (!stack || !document.querySelector('#load-more-blocks')) return [];
  let guard = 0;
  while (guard++ < 100) {
    const curBtn = document.querySelector('#load-more-blocks');
    if (!curBtn) return [];
    const before = stack.querySelectorAll('.block[data-block-id]').length;
    curBtn.click();
    if (curBtn.disabled) {
      const deadline = Date.now() + 15000;
      while (curBtn.isConnected && curBtn.disabled && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 40));
      }
      if (!curBtn.isConnected) continue;
      if (stack.querySelectorAll('.block[data-block-id]').length > before) continue;
    }
    break;
  }
  const pageId = stack.dataset.pageId || document.querySelector('[data-page-id]')?.dataset?.pageId;
  if (!pageId) return [];
  const extra = [];
  let offset = stack.querySelectorAll('.block[data-block-id]').length;
  while (guard++ < 120) {
    try {
      const snap = await get(`/api/v1/pages/${encodeURIComponent(pageId)}/snapshot?limit=200&offset=${offset}`);
      const batch = snap?.blocks || [];
      if (!batch.length) break;
      extra.push(...batch);
      offset += batch.length;
      if (!snap?.has_more) break;
    } catch { break; }
  }
  return extra;
}

async function snapshotBlockToExportItem(b) {
  const type = b.type || 'paragraph', depth = Math.max(0, Math.min(4, Number(b.depth) || 0)), p = b.props || {};
  if (type === 'heading') return { type, depth, level: p.level === 1 ? 1 : p.level === 3 ? 3 : 2, runs: [{ text: spansPlainText(p.text || []) }] };
  if (type === 'paragraph') return { type, depth, runs: [{ text: spansPlainText(p.text || []) }] };
  if (type === 'toggle') return { type, depth, open: !!p.open, runs: [{ text: spansPlainText(p.text || []) }] };
  if (type === 'blockquote') return { type, depth, runs: [{ text: spansPlainText(p.text || []), italic: true }] };
  if (type === 'equation') return { type, depth, expr: String(p.expression || '').trim() };
  if (type === 'toc') return { type, depth, entries: [] };
  if (type === 'bookmark') return { type, depth, title: String(p.title || p.url || 'Bookmark').trim(), desc: String(p.description || '').trim(), url: String(p.url || '').trim(), site: String(p.site_name || '').trim() };
  if (type === 'column_list') {
    if (!Array.isArray(b.children) || !b.children.length) return null;
    const columns = [];
    for (const col of b.children) {
      const colItems = [];
      for (const ch of col?.children || []) {
        const it = await snapshotBlockToExportItem(ch);
        if (it) colItems.push(it);
      }
      columns.push({ widthPct: Number(col?.props?.width) || 0, items: colItems });
    }
    return columns.length ? { type, depth, columns } : null;
  }
  if (type === 'column') return null;
  if (type === 'bullet_list' || type === 'numbered_list' || type === 'todo') {
    const src = Array.isArray(p.items) && p.items.length ? p.items : [{ text: p.text || [], checked: !!p.checked, depth: 0 }];
    const rows = src.map((it, idx) => ({ depth: Math.max(0, Math.min(4, Number(it?.depth) || 0)), checked: !!it?.checked, marker: type === 'numbered_list' ? `${idx + 1}.` : '', runs: [{ text: spansPlainText(it?.text || []) }] }));
    return { type, depth, rows };
  }
  if (type === 'callout') return { type, depth, tone: p.tone || 'neutral', icon: 'ℹ', runs: [{ text: spansPlainText(p.text || []) }] };
  if (type === 'code') return { type, depth, lang: p.language || 'text', caption: p.caption || '', code: p.code || '' };
  if (type === 'divider') return { type, depth };
  if (type === 'table') {
    const rows = (p.rows || []).map((r, ri) => (r || []).map((c) => ({ isHeader: p.header !== false && ri === 0, text: spansPlainText(c || []) }))).filter((r) => r.length > 0);
    return rows.length ? { type, depth, rows } : null;
  }
  if (type === 'image' && p.file_id) return { type, depth, img: await loadImageEl(scopeUrl(`/f/${p.file_id}`)), caption: p.caption || '' };
  if (type === 'file') return { type, depth, name: p.name || 'Attachment', meta: '' };
  if (p._preview_file_id) return { type: 'plugin_img', depth, pluginType: type, img: await loadImageEl(scopeUrl(`/f/${p._preview_file_id}`)), caption: p.caption || '' };
  const fb = p._markdown || p._search_text || (Array.isArray(p.text) ? spansPlainText(p.text) : '');
  return fb ? { type: 'paragraph', depth, runs: [{ text: fb }] } : null;
}

function extractDatabaseItem(rootEl, depth = 0) {
  const title = (rootEl.querySelector('.db-title-group .doc-h2, .db-title, .db-head-title')?.textContent || 'Database').trim();
  const headers = [...rootEl.querySelectorAll('.db-table thead th')].map((th) => (th.textContent || '').trim()).filter(Boolean);
  const rows = [...rootEl.querySelectorAll('.db-table tbody tr')].slice(0, 12).map((tr) =>
    [...tr.querySelectorAll('td')].map((td) => (td.textContent || '').trim())
  );
  return { type: 'database', depth, title, headers, rows };
}

async function convertSnapshotBlocks(snapBlocks) {
  if (!snapBlocks.length) return [];
  const byParent = new Map();
  const ids = new Set(snapBlocks.map((b) => b.id).filter(Boolean));
  for (const b of snapBlocks) {
    const pid = b.parent_id && ids.has(b.parent_id) ? b.parent_id : '';
    if (!byParent.has(pid)) byParent.set(pid, []);
    byParent.get(pid).push(b);
  }
  const out = [];
  const walk = async (list, depthOffset) => {
    for (const b of list) {
      if (b.type === 'column_list') {
        const colNodes = byParent.get(b.id) || [];
        const columns = [];
        for (const col of colNodes) {
          const colItems = [];
          const colWalk = async (nodes) => {
            for (const ch of nodes) {
              const it = await snapshotBlockToExportItem(ch);
              if (it) colItems.push(it);
              if (byParent.has(ch.id)) await colWalk(byParent.get(ch.id));
            }
          };
          await colWalk(byParent.get(col.id) || []);
          columns.push({ widthPct: Number(col.props?.width) || 0, items: colItems });
        }
        if (columns.length) out.push({ type: 'column_list', depth: Math.max(0, Math.min(4, Math.max(Number(b.depth) || 0, depthOffset))), columns });
        continue;
      }
      const it = await snapshotBlockToExportItem(b);
      if (it) {
        it.depth = Math.max(0, Math.min(4, Math.max(it.depth || 0, depthOffset)));
        out.push(it);
      }
      const kids = byParent.get(b.id);
      if (kids?.length) await walk(kids, Math.min(4, (it ? it.depth + 1 : depthOffset)));
    }
  };
  await walk(byParent.get('') || [], 0);
  return out;
}

async function collectBlockEl(bEl, out, depthOffset) {
  const type = bEl.dataset.blockType || 'paragraph';
  const depth = Math.max(0, Math.min(4, Math.max(Number(bEl.dataset.depth) || 0, depthOffset)));
  const content = bEl.querySelector(':scope > .block-body > .block-content') || bEl;
  const childrenWrap = bEl.querySelector(':scope > .block-body > .block-children');
  const pushChildren = async (nextDepth) => {
    if (childrenWrap && !childrenWrap.hidden) {
      await collectBlockEls(childrenWrap, out, nextDepth);
    }
  };

  if (type === 'column_list') {
    const colEls = childrenWrap ? [...childrenWrap.querySelectorAll(':scope > .block[data-block-id]')] : [];
    const columns = [];
    for (const colEl of colEls) {
      const colWrap = colEl.querySelector(':scope > .block-body > .block-children');
      const colItems = [];
      if (colWrap && !colWrap.hidden) await collectBlockEls(colWrap, colItems, 0);
      else if (colEl.dataset.blockType !== 'column') await collectBlockEl(colEl, colItems, 0);
      columns.push({ widthPct: Number(colEl.dataset.colW) || 0, items: colItems });
    }
    if (columns.length) out.push({ type: 'column_list', depth, columns });
    return;
  }

  if (type === 'column') {
    await pushChildren(depth);
    return;
  }

  if (type === 'heading') {
    const hEl = content.querySelector('h1, h2, h3, [data-heading-level], [data-level], .block-editable');
    const level = Number(hEl?.dataset?.headingLevel || hEl?.dataset?.level)
      || (hEl?.classList?.contains('doc-h1') || hEl?.tagName === 'H1' ? 1
        : (hEl?.classList?.contains('doc-h3') || hEl?.tagName === 'H3' ? 3 : 2));
    out.push({ type, depth, level, runs: collectRuns(hEl) });
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'paragraph') {
    const ed = content.querySelector('.doc-paragraph, .block-editable');
    out.push({ type, depth, runs: collectRuns(ed) });
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'toggle') {
    const open = bEl.dataset.open === 'true' || content.querySelector('.toggle-btn')?.getAttribute('aria-expanded') === 'true';
    const ed = content.querySelector('.toggle-title, .block-editable');
    out.push({ type, depth, open, runs: collectRuns(ed) });
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'blockquote') {
    const ed = content.querySelector('.doc-blockquote, .block-editable');
    out.push({ type, depth, runs: collectRuns(ed, { italic: true }) });
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'equation') {
    const eqEl = content.querySelector('.doc-equation');
    const expr = eqEl?.dataset?.math != null
      ? String(eqEl.dataset.math).trim()
      : (eqEl?.querySelector('.doc-eq-empty') ? '' : (eqEl?.textContent || '').trim());
    out.push({ type, depth, expr });
    return;
  }

  if (type === 'toc') {
    const entries = [...content.querySelectorAll('.doc-toc-item')].map((li) => ({
      level: li.classList.contains('doc-toc-l3') ? 3 : (li.classList.contains('doc-toc-l2') ? 2 : 1),
      text: (li.querySelector('.doc-toc-link')?.textContent || li.textContent || '').trim(),
    })).filter((e) => e.text);
    out.push({ type, depth, entries });
    return;
  }

  if (type === 'bookmark') {
    const bm = content.querySelector('.doc-bookmark');
    const url = (bm?.getAttribute('href') || content.querySelector('.doc-bookmark-url')?.textContent || '').trim();
    const title = (content.querySelector('.doc-bookmark-title')?.textContent || url || 'Bookmark').trim();
    const desc = (content.querySelector('.doc-bookmark-desc')?.textContent || '').trim();
    const urlLine = (content.querySelector('.doc-bookmark-url')?.textContent || url).trim();
    out.push({ type, depth, title, desc, url, urlLine });
    return;
  }

  if (type === 'bullet_list' || type === 'numbered_list' || type === 'todo') {
    const rowEls = [...content.querySelectorAll('li.list-item, li.todo-item, .doc-list-item')];
    if (rowEls.length) {
      const rows = rowEls.map((li) => ({
        depth: Math.max(0, Math.min(4, Number(li.dataset.itemDepth) || 0)),
        checked: !!li.querySelector('input[type="checkbox"]')?.checked,
        marker: (li.querySelector('span.list-marker, .doc-list-marker')?.textContent || '').trim(),
        runs: collectRuns(li.querySelector('.list-item-text, .todo-text, .block-editable')),
      }));
      out.push({ type, depth, rows });
    } else {
      const cb = content.querySelector('input[type="checkbox"]');
      const ed = content.querySelector('.todo-text, .list-item-text, .block-editable');
      out.push({ type: 'todo', depth, rows: [{ depth: 0, checked: !!cb?.checked, marker: '', runs: collectRuns(ed) }] });
    }
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'callout') {
    const aside = content.querySelector('.doc-callout');
    const tone = [...(aside?.classList || [])].find((c) => c.startsWith('tone-'))?.slice(5) || 'neutral';
    const iconMap = { info: 'ℹ', tip: '💡', warning: '⚠', note: '📝', check: '✓' };
    const icon = (content.querySelector('.callout-icon')?.textContent || '').trim() || iconMap[aside?.dataset?.calloutIcon] || 'ℹ';
    const runs = collectRuns(content.querySelector('.callout-body, .block-editable'));
    out.push({ type, depth, tone, icon, runs });
    await pushChildren(depth + 1);
    return;
  }

  if (type === 'code') {
    const lang = (content.querySelector('.code-lang')?.textContent || 'text').trim();
    const caption = getInputText(content.querySelector('.code-caption-inp, .code-caption'));
    const code = content.querySelector('pre code, code.block-editable')?.textContent || '';
    out.push({ type, depth, lang, caption, code });
    return;
  }

  if (type === 'divider') {
    out.push({ type, depth });
    return;
  }

  if (type === 'table') {
    const rows = [...content.querySelectorAll('table tr')].map((tr) =>
      [...tr.querySelectorAll('th, td')].map((cell) => ({
        isHeader: cell.tagName.toLowerCase() === 'th',
        text: (cell.textContent || '').trim(),
      }))
    ).filter((r) => r.length > 0);
    if (rows.length) out.push({ type, depth, rows });
    return;
  }

  if (type === 'image') {
    const imgEl = content.querySelector('img.doc-image');
    let img = null;
    if (imgEl?.complete && imgEl.naturalWidth > 0) img = imgEl;
    else if (imgEl?.src) img = await loadImageEl(imgEl.src);
    const caption = getInputText(content.querySelector('.doc-figcaption'));
    out.push({ type, depth, img, caption });
    return;
  }

  if (type === 'file') {
    const name = (content.querySelector('.doc-file-name')?.textContent || 'Attachment').trim();
    const meta = (content.querySelector('.doc-file-meta')?.textContent || '').trim();
    out.push({ type, depth, name, meta });
    return;
  }

  if (type === 'database') {
    out.push(extractDatabaseItem(content, depth));
    return;
  }

  const pluginWrap = content.querySelector('.doc-plugin > div');
  if (typeof pluginWrap?._exportPNG === 'function') {
    try {
      const blob = await pluginWrap._exportPNG();
      const img = await blobToImage(blob);
      const caption = getInputText(content.querySelector('.dia-caption-input, .dia-caption-text, .wb-caption-input, .wb-caption-text'));
      out.push({ type: 'plugin_img', depth, pluginType: type, img, caption });
      return;
    } catch {
      // Fall through to generic plugin card.
    }
  }

  if (type === 'pdf') {
    const name = (content.querySelector('.pdf-name')?.textContent || 'PDF Document').trim();
    const size = (content.querySelector('.pdf-size')?.textContent || '').trim();
    const caption = getInputText(content.querySelector('.pdf-caption-input, .pdf-caption-text'));
    out.push({ type: 'pdf', depth, name, size, caption });
    return;
  }

  const previewImg = content.querySelector('.doc-plugin img.doc-plugin-preview');
  if (previewImg?.src) {
    const img = (previewImg.complete && previewImg.naturalWidth > 0) ? previewImg : await loadImageEl(previewImg.src);
    out.push({ type: 'plugin_img', depth, pluginType: type, img, caption: '' });
    return;
  }

  const fallbackEd = content.querySelector('.block-editable');
  if (fallbackEd) {
    const runs = collectRuns(fallbackEd);
    if (runs.some((r) => r.text.trim())) {
      out.push({ type: 'paragraph', depth, runs });
      await pushChildren(depth + 1);
      return;
    }
  }

  const fallback = (content.querySelector('.doc-plugin')?.textContent || '').trim();
  if (fallback) out.push({ type: 'paragraph', depth, runs: [{ text: fallback }] });
  await pushChildren(depth + 1);
}

async function collectBlockEls(container, out, depthOffset) {
  for (const bEl of container.querySelectorAll(':scope > .block[data-block-id]')) {
    await collectBlockEl(bEl, out, depthOffset);
  }
}

async function prepareBlocks() {
  const extraSnap = await ensureAllBlocksLoaded();
  const items = [];
  const stack = document.querySelector('#page-blocks');
  if (stack) await collectBlockEls(stack, items, 0);
  if (extraSnap.length) items.push(...(await convertSnapshotBlocks(extraSnap)));
  const pageDb = document.querySelector('.page-canvas > .db-section');
  if (pageDb) items.push(extractDatabaseItem(pageDb, 0));
  return items;
}

function collectHeadingEntries(items, out = []) {
  for (const it of items || []) {
    if (it.type === 'heading') {
      const text = (it.runs || []).map((r) => r.text).join('').trim();
      if (text) out.push({ level: it.level || 2, text });
    } else if (it.type === 'column_list') {
      for (const col of it.columns || []) collectHeadingEntries(col.items, out);
    }
  }
  return out;
}

function renderItemList(ctx, theme, items, baseX, availW, startY, dryRun, allItems, colDepth = 0) {
  let y = startY;
  for (const it of items) {
    const indent = (it.depth || 0) * (colDepth > 0 ? 12 : 22);
    const x = baseX + indent;
    const w = Math.max(120, availW - indent);

    if (it.type === 'column_list') {
      const cols = it.columns || [];
      if (!cols.length) continue;
      const gap = 14;
      const canFlex = colDepth < 2 && cols.length > 1 && (w - gap * (cols.length - 1)) / cols.length >= 150;
      if (canFlex) {
        const innerTotal = w - gap * (cols.length - 1);
        const hasWeights = cols.every((c) => Number(c.widthPct) > 0);
        const sumW = hasWeights ? cols.reduce((a, c) => a + Number(c.widthPct), 0) : cols.length;
        let cx = x;
        let maxY = y;
        for (const col of cols) {
          const cw = innerTotal * ((hasWeights ? Number(col.widthPct) : 1) / sumW);
          const endY = renderItemList(ctx, theme, col.items || [], cx, cw, y, dryRun, allItems, colDepth + 1);
          if (endY > maxY) maxY = endY;
          cx += cw + gap;
        }
        y = maxY + 10;
      } else {
        for (const col of cols) {
          y = renderItemList(ctx, theme, col.items || [], x, w, y, dryRun, allItems, colDepth + 1);
        }
      }
      continue;
    }

    if (it.type === 'heading') {
      const fs = it.level === 1 ? 22 : it.level === 3 ? 15 : 18;
      const lh = Math.round(fs * 1.35);
      const fam = it.level === 1 ? theme.serif : theme.sans;
      y += it.level === 1 ? 10 : 6;
      const runs = it.runs.length ? it.runs.map((r) => ({ ...r, bold: true })) : [{ text: ' ', bold: true }];
      const lines = layoutRuns(ctx, runs, w, fs, fam, theme);
      if (!dryRun) drawLines(ctx, lines, x, y, fs, lh, fam, theme, theme.ink);
      y += lines.length * lh + 8;
      continue;
    }

    if (it.type === 'paragraph') {
      if (!it.runs.length || !it.runs.some((r) => r.text.trim())) {
        y += 14;
        continue;
      }
      const lines = layoutRuns(ctx, it.runs, w, 14, theme.sans, theme);
      if (!dryRun) drawLines(ctx, lines, x, y, 14, 21.5, theme.sans, theme, theme.ink);
      y += lines.length * 21.5 + 8;
      continue;
    }

    if (it.type === 'toggle') {
      const runs = it.runs?.length ? it.runs : [{ text: ' ' }];
      const lines = layoutRuns(ctx, runs, Math.max(100, w - 18), 14, theme.sans, theme);
      if (!dryRun) {
        ctx.font = `500 13px ${theme.sans}`;
        ctx.fillStyle = theme.muted;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText(it.open ? '▾' : '▸', x + 2, y + 10.75);
        drawLines(ctx, lines, x + 18, y, 14, 21.5, theme.sans, theme, theme.ink);
      }
      y += Math.max(1, lines.length) * 21.5 + 8;
      continue;
    }

    if (it.type === 'blockquote') {
      const runs = (it.runs?.length ? it.runs : [{ text: ' ' }]).map((r) => ({ ...r, italic: true }));
      const lines = layoutRuns(ctx, runs, Math.max(100, w - 14), 14, theme.sans, theme);
      const bh = Math.max(24, lines.length * 21.5 + 6);
      if (!dryRun) {
        ctx.fillStyle = theme.accent;
        ctx.fillRect(x + 2, y + 2, 3, bh - 4);
        drawLines(ctx, lines, x + 14, y + 3, 14, 21.5, theme.sans, theme, theme.ink);
      }
      y += bh + 8;
      continue;
    }

    if (it.type === 'equation') {
      const label = '[Equation] ';
      ctx.font = `13px ${theme.mono}`;
      const bodyLines = wrapPlainLines(ctx, label + (it.expr || '(empty)'), Math.max(100, w - 28));
      const boxH = Math.max(40, bodyLines.length * 19 + 20);
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.card;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.font = `13px ${theme.mono}`;
        ctx.fillStyle = theme.ink;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        bodyLines.forEach((ln, li) => ctx.fillText(ln, x + 14, y + 19 + li * 19));
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'toc') {
      const entries = it.entries?.length ? it.entries : collectHeadingEntries(allItems);
      ctx.font = `13px ${theme.sans}`;
      const rowH = 20;
      const bodyH = entries.length ? entries.length * rowH : 20;
      const boxH = 34 + bodyH + 10;
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.elevated;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.font = `700 10.5px ${theme.sans}`;
        ctx.fillStyle = theme.muted;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText('TABLE OF CONTENTS', x + 14, y + 17);
        let ry = y + 34;
        if (entries.length) {
          ctx.font = `13px ${theme.sans}`;
          ctx.fillStyle = theme.accentInk;
          for (const e of entries) {
            const pad = e.level === 3 ? 28 : (e.level === 2 ? 14 : 0);
            const clipped = wrapPlainLines(ctx, e.text, Math.max(80, w - 28 - pad))[0] || e.text;
            ctx.fillText(clipped, x + 14 + pad, ry + 10);
            ry += rowH;
          }
        } else {
          ctx.font = `12.5px ${theme.sans}`;
          ctx.fillStyle = theme.muted;
          ctx.fillText('Add headings to populate the table of contents.', x + 14, ry + 10);
        }
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'bookmark') {
      const head = it.title + (it.url && it.url !== it.title ? ` — ${it.url}` : '');
      const headLines = layoutRuns(ctx, [{ text: head, bold: true }], Math.max(100, w - 28), 13.5, theme.sans, theme);
      ctx.font = `12px ${theme.sans}`;
      const descLines = it.desc ? wrapPlainLines(ctx, it.desc, Math.max(100, w - 28)).slice(0, 2) : [];
      const boxH = 20 + headLines.length * 19 + (descLines.length ? descLines.length * 17 + 4 : 0);
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.elevated;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        drawLines(ctx, headLines, x + 14, y + 10, 13.5, 19, theme.sans, theme, theme.accentInk);
        if (descLines.length) {
          ctx.font = `12px ${theme.sans}`;
          ctx.fillStyle = theme.muted;
          ctx.textAlign = 'left';
          ctx.textBaseline = 'middle';
          descLines.forEach((ln, li) => ctx.fillText(ln, x + 14, y + 14 + headLines.length * 19 + 8 + li * 17));
        }
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'bullet_list' || it.type === 'numbered_list' || it.type === 'todo') {
      const bullets = ['•', '◦', '▪'];
      for (const row of it.rows || []) {
        const subIndent = (row.depth || 0) * 20;
        const rx = x + subIndent;
        const mark = row.marker || bullets[(row.depth || 0) % bullets.length];
        ctx.font = `500 13px ${theme.sans}`;
        const markW = it.type === 'todo' ? 22 : Math.max(22, Math.ceil(ctx.measureText(mark).width) + 10);
        const textX = rx + markW;
        const rw = Math.max(100, w - subIndent - markW);
        const rowRuns = (row.runs || []).map((r) => (it.type === 'todo' && row.checked ? { ...r, strike: true } : r));
        const lines = layoutRuns(ctx, rowRuns.length ? rowRuns : [{ text: ' ' }], rw, 14, theme.sans, theme);
        if (!dryRun) {
          if (it.type === 'todo') {
            drawRoundRect(ctx, rx + 2, y + 4, 13, 13, 3);
            if (row.checked) {
              ctx.fillStyle = theme.accent;
              ctx.fill();
              ctx.strokeStyle = theme.elevated;
              ctx.lineWidth = 1.8;
              ctx.beginPath();
              ctx.moveTo(rx + 5, y + 10.5);
              ctx.lineTo(rx + 7.5, y + 13);
              ctx.lineTo(rx + 12.2, y + 7.5);
              ctx.stroke();
            } else {
              ctx.strokeStyle = theme.borderStrong;
              ctx.lineWidth = 1.4;
              ctx.stroke();
            }
          } else {
            ctx.font = `500 13px ${theme.sans}`;
            ctx.fillStyle = theme.muted;
            ctx.textAlign = 'left';
            ctx.textBaseline = 'middle';
            ctx.fillText(mark, rx + 2, y + 10.5);
          }
          drawLines(ctx, lines, textX, y, 14, 21, theme.sans, theme, it.type === 'todo' && row.checked ? theme.muted : theme.ink);
        }
        y += lines.length * 21 + 4;
      }
      y += 6;
      continue;
    }

    if (it.type === 'callout') {
      const innerW = Math.max(100, w - 52);
      const lines = layoutRuns(ctx, it.runs.length ? it.runs : [{ text: ' ' }], innerW, 13.5, theme.sans, theme);
      const boxH = Math.max(42, lines.length * 20.5 + 22);
      if (!dryRun) {
        const bgMap = { warning: theme.amberTint, success: theme.sageTint, danger: theme.accentTint, info: theme.calloutBg, neutral: theme.sidebar, accent: theme.accentTint };
        const bdMap = { warning: theme.amber, success: theme.sage, danger: theme.accent, info: theme.accentBorder, neutral: theme.borderStrong, accent: theme.accent };
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = bgMap[it.tone] || theme.calloutBg;
        ctx.fill();
        ctx.strokeStyle = bdMap[it.tone] || theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.font = `15px ${theme.sans}`;
        ctx.fillStyle = theme.ink;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'top';
        ctx.fillText(it.icon || 'ℹ', x + 14, y + 12);
        drawLines(ctx, lines, x + 38, y + 11, 13.5, 20.5, theme.sans, theme, theme.ink);
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'code') {
      ctx.font = `12px ${theme.mono}`;
      const codeLines = wrapPlainLines(ctx, it.code || '', Math.max(100, w - 28));
      const headH = 28;
      const bodyH = Math.max(24, codeLines.length * 18 + 18);
      const boxH = headH + bodyH;
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.codeBg;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.beginPath();
        ctx.moveTo(x, y + headH);
        ctx.lineTo(x + w, y + headH);
        ctx.stroke();
        ctx.font = `600 11px ${theme.mono}`;
        ctx.fillStyle = theme.muted;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText(it.lang || 'code', x + 12, y + headH / 2);
        if (it.caption) {
          ctx.font = `11.5px ${theme.sans}`;
          ctx.fillText(it.caption, x + 76, y + headH / 2);
        }
        ctx.font = `12px ${theme.mono}`;
        ctx.fillStyle = theme.ink;
        codeLines.forEach((ln, idx) => ctx.fillText(ln, x + 14, y + headH + 16 + idx * 18));
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'divider') {
      if (!dryRun) {
        ctx.strokeStyle = theme.borderStrong;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(x, y + 10);
        ctx.lineTo(x + w, y + 10);
        ctx.stroke();
      }
      y += 22;
      continue;
    }

    if (it.type === 'table') {
      const colCount = Math.max(1, ...it.rows.map((r) => r.length));
      const colW = w / colCount;
      ctx.font = `13px ${theme.sans}`;
      const rowHeights = it.rows.map((r) => {
        const maxLines = Math.max(1, ...r.map((c) => wrapPlainLines(ctx, c.text, Math.max(36, colW - 16)).length));
        return maxLines * 18 + 14;
      });
      const totalH = rowHeights.reduce((a, b) => a + b, 0);
      if (!dryRun) {
        let ry = y;
        it.rows.forEach((r, ri) => {
          const rh = rowHeights[ri];
          const isHead = r.some((c) => c.isHeader);
          if (isHead) {
            ctx.fillStyle = theme.sidebar;
            ctx.fillRect(x, ry, w, rh);
          }
          r.forEach((cell, ci) => {
            const cx = x + ci * colW;
            ctx.strokeStyle = theme.border;
            ctx.lineWidth = 1;
            ctx.strokeRect(cx, ry, colW, rh);
            ctx.font = `${cell.isHeader ? '600 ' : ''}13px ${theme.sans}`;
            ctx.fillStyle = theme.ink;
            ctx.textAlign = 'left';
            ctx.textBaseline = 'middle';
            const cls = wrapPlainLines(ctx, cell.text, Math.max(36, colW - 16));
            cls.forEach((ln, li) => ctx.fillText(ln, cx + 8, ry + 15 + li * 18));
          });
          ry += rh;
        });
      }
      y += totalH + 14;
      continue;
    }

    if (it.type === 'image' || it.type === 'plugin_img') {
      if (it.img && it.img.naturalWidth > 0) {
        const scale = Math.min(1, w / it.img.naturalWidth, 900 / it.img.naturalHeight);
        const dw = Math.round(it.img.naturalWidth * scale);
        const dh = Math.round(it.img.naturalHeight * scale);
        const ix = x + Math.round((w - dw) / 2);
        if (!dryRun) {
          drawRoundRect(ctx, ix, y, dw, dh, 6);
          ctx.save();
          ctx.clip();
          ctx.drawImage(it.img, ix, y, dw, dh);
          ctx.restore();
          ctx.strokeStyle = theme.border;
          ctx.lineWidth = 1;
          drawRoundRect(ctx, ix, y, dw, dh, 6);
          ctx.stroke();
        }
        y += dh + 6;
      }
      if (it.caption) {
        ctx.font = `12px ${theme.sans}`;
        if (!dryRun) {
          ctx.fillStyle = theme.muted;
          ctx.textAlign = 'center';
          ctx.textBaseline = 'top';
          ctx.fillText(it.caption, x + w / 2, y);
        }
        y += 20;
      }
      y += 10;
      continue;
    }

    if (it.type === 'pdf' || it.type === 'file') {
      const boxH = it.caption ? 58 : 42;
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.card;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        const badge = it.type === 'pdf' ? 'PDF' : 'FILE';
        drawRoundRect(ctx, x + 12, y + 11, 34, 20, 4);
        ctx.fillStyle = theme.accentTint;
        ctx.fill();
        ctx.strokeStyle = theme.accentBorder;
        ctx.stroke();
        ctx.font = `600 10px ${theme.sans}`;
        ctx.fillStyle = theme.accentInk;
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        ctx.fillText(badge, x + 29, y + 21);
        ctx.font = `500 13px ${theme.sans}`;
        ctx.fillStyle = theme.ink;
        ctx.textAlign = 'left';
        const sub = it.size || it.meta || '';
        ctx.fillText(it.name + (sub ? `  (${sub})` : ''), x + 56, y + 21);
        if (it.caption) {
          ctx.font = `12px ${theme.sans}`;
          ctx.fillStyle = theme.muted;
          ctx.fillText(it.caption, x + 12, y + 44);
        }
      }
      y += boxH + 12;
      continue;
    }

    if (it.type === 'database') {
      const headH = 30;
      const colCount = Math.max(1, it.headers.length || (it.rows[0]?.length || 1));
      const colW = w / colCount;
      const bodyH = (it.headers.length ? 28 : 0) + it.rows.length * 26 + 8;
      const boxH = Math.max(56, headH + bodyH);
      if (!dryRun) {
        drawRoundRect(ctx, x, y, w, boxH, 6);
        ctx.fillStyle = theme.card;
        ctx.fill();
        ctx.strokeStyle = theme.border;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.font = `600 12.5px ${theme.sans}`;
        ctx.fillStyle = theme.ink;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText(it.title || 'Database', x + 12, y + headH / 2);
        let ry = y + headH;
        if (it.headers.length) {
          ctx.fillStyle = theme.sidebar;
          ctx.fillRect(x + 1, ry, w - 2, 28);
          ctx.font = `600 11.5px ${theme.sans}`;
          ctx.fillStyle = theme.muted;
          it.headers.forEach((h, ci) => ctx.fillText(h.slice(0, 22), x + 10 + ci * colW, ry + 14));
          ry += 28;
        }
        ctx.font = `12px ${theme.sans}`;
        ctx.fillStyle = theme.ink;
        for (const r of it.rows) {
          ctx.strokeStyle = theme.border;
          ctx.beginPath();
          ctx.moveTo(x, ry);
          ctx.lineTo(x + w, ry);
          ctx.stroke();
          r.forEach((val, ci) => ctx.fillText(val.slice(0, 24), x + 10 + ci * colW, ry + 13));
          ry += 26;
        }
      }
      y += boxH + 12;
    }
  }
  return y;
}

function renderDocument(ctx, theme, title, icon, items, dryRun) {
  let y = PAD_Y;

  // Page header (icon + title)
  const titleText = [icon, title || 'Untitled'].filter(Boolean).join('  ');
  const titleLines = layoutRuns(ctx, [{ text: titleText, bold: true }], CONTENT_W, 26, theme.serif, theme);
  if (!dryRun) drawLines(ctx, titleLines, PAD_X, y, 26, 34, theme.serif, theme, theme.ink);
  y += titleLines.length * 34 + 14;

  if (!dryRun) {
    ctx.strokeStyle = theme.border;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(PAD_X, y);
    ctx.lineTo(PAD_X + CONTENT_W, y);
    ctx.stroke();
  }
  y += 22;

  y = renderItemList(ctx, theme, items, PAD_X, CONTENT_W, y, dryRun, items, 0);
  return y + PAD_Y;
}

function sanitizeFilename(raw) {
  const clean = String(raw || 'page').replace(/[^A-Za-z0-9 _.-]/g, '').trim().replace(/\s+/g, '-').slice(0, 80);
  return (clean || 'page') + '.png';
}

async function renderCurrentPagePNGBlob() {
  const theme = readTheme();
  const title = (document.querySelector('#page-title-h1')?.textContent || document.title.replace(/\s+[—-]\s+Metis$/, '') || 'Untitled').trim();
  const icon = (document.querySelector('#page-icon-btn')?.textContent || '').trim();
  const items = await prepareBlocks();

  const probe = document.createElement('canvas');
  const pCtx = probe.getContext('2d');
  if (!pCtx) throw new Error('Canvas 2D unavailable');
  const rawH = Math.max(240, Math.ceil(renderDocument(pCtx, theme, title, icon, items, true)));
  const tiled = rawH > MAX_CANVAS_H;
  const dpr = rawH > 6800 ? 1 : 2;
  const blobs = [];

  for (let offsetY = 0; offsetY < rawH; offsetY += MAX_CANVAS_H) {
    const sliceH = Math.min(MAX_CANVAS_H, rawH - offsetY);
    const canvas = document.createElement('canvas');
    canvas.width = PAGE_W * dpr;
    canvas.height = sliceH * dpr;
    const ctx = canvas.getContext('2d');
    if (!ctx) throw new Error('Canvas 2D unavailable');
    ctx.scale(dpr, dpr);
    ctx.fillStyle = theme.bg;
    ctx.fillRect(0, 0, PAGE_W, sliceH);
    ctx.save();
    ctx.translate(0, -offsetY);
    renderDocument(ctx, theme, title, icon, items, false);
    ctx.restore();
    const b = await new Promise((resolve, reject) => {
      canvas.toBlob((out) => (out ? resolve(out) : reject(new Error('PNG export failed'))), 'image/png');
    });
    blobs.push(b);
  }
  return { blob: blobs[0], blobs, filename: sanitizeFilename(title), width: PAGE_W, height: rawH, tiled, truncated: false };
}

async function deliverPNGBlob(blob, filename) {
  if (location.protocol === 'wails:') {
    const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
    const resp = await fetch(`/_desktop/open-png?filename=${encodeURIComponent(filename)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'image/png', ...(csrf ? { 'X-CSRF-Token': csrf } : {}) },
      body: blob,
      credentials: 'same-origin',
    });
    if (!resp.ok) throw new Error(`Desktop PNG export failed (${resp.status})`);
    return true;
  }
  const u = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = u;
  a.download = filename;
  a.hidden = true;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(u), 2000);
  return false;
}

async function exportCurrentPagePNG({ showToast } = {}) {
  const { blob, blobs, filename, height, tiled } = await renderCurrentPagePNGBlob();
  let copied = false;
  if (!tiled && typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
    try {
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      copied = true;
    } catch {}
  }

  if (tiled) {
    const stem = filename.replace(/\.png$/i, '');
    for (let i = 0; i < blobs.length; i++) {
      await deliverPNGBlob(blobs[i], `${stem}-part-${i + 1}.png`);
    }
    showToast?.(`Page height (${height}px) exceeded ${MAX_CANVAS_H}px; exported ${blobs.length} PNG tiles`);
    return;
  }

  try {
    const isDesk = await deliverPNGBlob(blob, filename);
    if (isDesk) showToast?.(copied ? `Opened ${filename} & copied PNG` : `Opened ${filename}`);
    else showToast?.(copied ? `Downloaded ${filename} & copied PNG` : `Downloaded ${filename}`);
  } catch (err) {
    if (copied) { showToast?.('Copied page PNG to clipboard'); return; }
    throw err;
  }
}

export function initShareModal({ modal, openBtn, getLastTrigger, clearTrigger, bootstrap, pg, isOn, enc, patch, post, del, fail, showToast, copyMsg }) {
  if (!$('link[href*="blocks/federation/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/federation/style.css') }));
  }
  const pageId = modal.dataset.pageId || bootstrap.page_id, pageApi = pageId ? pg(pageId) : '';
  const closeModal = () => {
    if (modal.open) modal.close();
    const trig = getLastTrigger();
    if (trig) { focusElement(trig); clearTrigger(); }
  };
  on(modal, 'click', '#close-share,#done-share', closeModal);
  modal.addEventListener('click', (e) => { if (e.target === modal) closeModal(); });
  on(modal, 'click', '.modal-tab[data-share-tab]', (_e, tab) => {
    setTabActive($$('.modal-tab', modal), tab);
    const isShare = tab.dataset.shareTab !== 'publish';
    $('#share-tab-share', modal)?.classList.toggle('hidden', !isShare);
    $('#share-tab-publish', modal)?.classList.toggle('hidden', isShare);
  });
  $('#share-invite-form', modal)?.addEventListener('submit', async (e) => {
    e.preventDefault();
    const input = $('#share-invite-email', modal), email = (input?.value || '').trim(), role = $('#share-invite-role', modal)?.value || 'edit';
    if (!email || !pageApi) return;
    try {
      const res = await post(`${pageApi}/invite`, { email, role });
      $('#share-access-list', modal)?.append(el('div', 'access-row',
        el('div', 'access-person',
          el('span', { className: 'avatar-pill av-h', 'aria-hidden': 'true', textContent: email[0].toUpperCase() }),
          el('div', null, el('div', 'access-name', res?.grant ? email : `${email} (Invited)`), el('div', 'access-sub', 'Invited just now'))
        ),
        el('span', 'badge-neutral', role)
      ));
      if (input) input.value = '';
      showToast(`Invited ${email}`);
    } catch (err) { fail(err); }
  });
  on(modal, 'change', '[data-grant-select]', async (_e, sel) => {
    const gid = sel.dataset.grantSelect, prev = sel.dataset.currentRole || sel.value, next = sel.value;
    if (!gid || !pageApi) return;
    sel.disabled = true;
    try {
      await patch(`${pageApi}/share/grants/${enc(gid)}`, { role: next === '__remove__' ? null : next });
      if (next === '__remove__') { sel.closest('.access-row')?.remove(); showToast('Removed access'); }
      else { sel.dataset.currentRole = next; showToast('Updated access'); }
    } catch (err) { sel.value = prev; fail(err); }
    finally { sel.disabled = false; }
  });
  const generalSel = $('#share-general-role', modal);
  const generalSub = $('#share-general-sub', modal);
  const accessList = $('#share-access-list', modal);
  const canSharePage = modal.dataset.canShare === 'true';

  const avatarCls = (c) => {
    const v = String(c || '').trim().toLowerCase();
    if (v === 'av-e' || v === 'slate' || v === 'blue') return 'av-e';
    if (v === 'av-h' || v === 'sage' || v === 'green') return 'av-h';
    if (v === 'av-m' || v === 'plum' || v === 'purple') return 'av-m';
    return 'av-l';
  };

  const renderGrantsList = (grants) => {
    if (!accessList) return;
    clearChildren(accessList);
    const list = Array.isArray(grants) ? grants : [];
    if (!list.length) {
      accessList.append(el('div', 'access-sub', 'No individual overrides. Workspace managers and Owners always have access.'));
      return;
    }
    for (const g of list) {
      const sel = el('select', {
        className: 'select-compact',
        ariaLabel: `${g.display_name || g.email || 'Member'} access level`,
        dataset: { grantSelect: g.grant_id, currentRole: g.role },
        disabled: !canSharePage || Boolean(g.is_self),
      });
      for (const [val, lbl] of [['full', 'Full access'], ['edit', 'Can edit'], ['comment', 'Can comment'], ['view', 'Can view']]) {
        const opt = el('option', { value: val, textContent: lbl });
        if (g.role === val) opt.selected = true;
        sel.append(opt);
      }
      if (canSharePage && !g.is_self) {
        sel.append(el('option', { value: '__remove__', textContent: 'Remove access' }));
      }
      accessList.append(el('div', { className: 'access-row', dataset: { grantId: g.grant_id } },
        el('div', 'access-person',
          el('span', { className: `avatar-pill ${avatarCls(g.avatar_color)}`, 'aria-hidden': 'true', textContent: g.initials || '?' }),
          el('div', null,
            el('div', 'access-name', `${g.display_name || g.email || ''}${g.is_self ? ' (You)' : ''}`),
            el('div', 'access-sub', g.email || '')
          )
        ),
        sel
      ));
    }
  };

  const updateGeneralSubcopy = (effRole, isDefault, inheritedRestricted, editProtected) => {
    if (!generalSub) return;
    let text = 'Only people listed above and workspace managers can open.';
    if (inheritedRestricted) text = 'Restricted by a parent page. Manage access on the parent page.';
    else if (effRole === 'view') text = 'All workspace members can view. Managers and Owners keep full access.';
    else if (effRole === 'comment') text = 'All workspace members can view and comment. Guests stay view-only.';
    else if (effRole === 'edit') {
      text = isDefault
        ? 'Workspace default: all members can edit. Guests stay view-only.'
        : 'All workspace members can edit content. Guests stay view-only.';
    }
    if (editProtected) text += ' Edit protection is on — non-manager edits are paused until unlocked.';
    generalSub.textContent = text;
  };

  const applyGeneralRoleState = (res, fallbackRole) => {
    if (!generalSel) return;
    const eff = res?.effective_general_role != null ? String(res.effective_general_role) : String(fallbackRole || '');
    const isDef = Boolean(res?.general_role_is_default);
    const inhRestr = Boolean(res?.inherited_restricted);
    const editProt = res?.edit_protected != null ? Boolean(res.edit_protected) : (generalSel.dataset.editProtected === 'true');
    generalSel.dataset.currentRole = eff;
    generalSel.dataset.generalRoleIsDefault = isDef ? 'true' : 'false';
    generalSel.dataset.inheritedRestricted = inhRestr ? 'true' : 'false';
    generalSel.dataset.editProtected = editProt ? 'true' : 'false';
    const editOpt = generalSel.querySelector('option[value="edit"]');
    if (editOpt) editOpt.textContent = isDef ? 'Can edit (workspace default)' : 'Can edit';
    generalSel.value = eff;
    updateGeneralSubcopy(eff, isDef, inhRestr, editProt);
    if (Array.isArray(res?.grants)) renderGrantsList(res.grants);
  };

  const showGeneralUndoBar = (wsName, prevRole) => {
    $('#share-general-undo', modal)?.remove();
    const box = generalSel?.closest('.general-access-box');
    if (!box) return;
    const undoBtn = el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: 'Undo' });
    const bar = el('div', { id: 'share-general-undo', className: 'form-notice', role: 'status' },
      el('span', null, `Updated: everyone at ${wsName} can now edit. `),
      undoBtn
    );
    undoBtn.addEventListener('click', async () => {
      undoBtn.disabled = true;
      try {
        const res = await patch(`${pageApi}/share`, { general_role: prevRole || null });
        applyGeneralRoleState(res, prevRole);
        bar.remove();
        showToast('Restricted to invited people and managers');
      } catch (err) {
        undoBtn.disabled = false;
        fail(err);
      }
    });
    box.insertAdjacentElement('afterend', bar);
  };

  generalSel?.addEventListener('change', async () => {
    if (!pageApi || generalSel.dataset.inheritedRestricted === 'true') return;
    const prev = generalSel.dataset.currentRole || '';
    const next = generalSel.value;
    const hadExplicitGrants = Boolean(accessList?.querySelector('.access-row'));
    const wsName = generalSel.dataset.workspaceName || 'this workspace';
    $('#share-general-undo', modal)?.remove();
    generalSel.disabled = true;
    try {
      const res = await patch(`${pageApi}/share`, { general_role: next || null });
      applyGeneralRoleState(res, next);
      if (!next) {
        showToast('Restricted to invited people and managers');
      } else {
        showToast(`Updated: everyone at ${wsName} can now ${next}`);
        if (prev === '' && next === 'edit' && hadExplicitGrants) {
          showGeneralUndoBar(wsName, prev);
        }
      }
    } catch (err) {
      generalSel.value = prev;
      fail(err);
    } finally {
      if (canSharePage && generalSel.dataset.inheritedRestricted !== 'true') {
        generalSel.disabled = false;
      }
    }
  });
  const pubToggle = $('#pub-toggle', modal);
  const indexToggle = $('#index-toggle', modal);
  const subpagesToggle = $('#pub-subpages-toggle', modal);
  const duplicateToggle = $('#pub-duplicate-toggle', modal);
  const customSlugInput = $('#pub-custom-slug', modal);
  const customSlugSave = $('#pub-slug-save', modal);
  const pubBox = $('#pub-url-box', modal);
  const pubField = $('#pub-url-field', modal);
  const copyPubBtn = $('#copy-pub-url', modal);

  const syncPublishUI = (pub, fallbackPubChecked) => {
    const isPub = pub?.published != null ? Boolean(pub.published) : Boolean(fallbackPubChecked);
    if (pubToggle) aria(pubToggle, 'checked', isPub);
    if (indexToggle && pub?.allow_index != null) aria(indexToggle, 'checked', Boolean(pub.allow_index));
    if (subpagesToggle && pub?.include_subpages != null) aria(subpagesToggle, 'checked', Boolean(pub.include_subpages));
    if (duplicateToggle && pub?.allow_duplicate != null) aria(duplicateToggle, 'checked', Boolean(pub.allow_duplicate));
    if (customSlugInput && isPub && pub?.custom_slug != null) {
      customSlugInput.value = String(pub.custom_slug || '');
    }
    pubBox?.classList.toggle('is-suppressed', !isPub);
    if (copyPubBtn) copyPubBtn.disabled = !isPub;
    if (pubField) {
      pubField.textContent = isPub
        ? (pub?.url || pubField.textContent || 'Published')
        : 'Not published';
    }
  };

  const readPublishPayload = (overrides = {}) => {
    const payload = {
      published: isOn(pubToggle, 'aria-checked'),
      allow_index: isOn(indexToggle, 'aria-checked'),
      ...(subpagesToggle ? { include_subpages: isOn(subpagesToggle, 'aria-checked') } : {}),
      ...(duplicateToggle ? { allow_duplicate: isOn(duplicateToggle, 'aria-checked') } : {}),
      ...overrides,
    };
    if (overrides.custom_slug === undefined && payload.published && !isOn(pubToggle, 'aria-checked') && customSlugInput) {
      const pendingSlug = customSlugInput.value.trim();
      if (pendingSlug) payload.custom_slug = pendingSlug;
    }
    return payload;
  };

  const savePublish = async (overrides = {}) => {
    const payload = readPublishPayload(overrides);
    const res = await patch(`${pageApi}/share`, payload);
    syncPublishUI(res?.publish, payload.published);
    return res;
  };

  const bindSwitch = (b, field, onMsg) => b?.addEventListener('click', async () => {
    const prev = isOn(b, 'aria-checked'), next = !prev;
    aria(b, 'checked', next);
    try {
      await savePublish({ [field]: next });
      if (onMsg) showToast(onMsg(next));
    } catch (err) {
      aria(b, 'checked', prev);
      fail(err);
    }
  });
  bindSwitch(pubToggle, 'published', (n) => (n ? 'Page published' : 'Page unpublished'));
  bindSwitch(indexToggle, 'allow_index');
  bindSwitch(subpagesToggle, 'include_subpages', (n) => (n ? 'Subpages included in public site' : 'Subpages excluded from public site'));
  bindSwitch(duplicateToggle, 'allow_duplicate', (n) => (n ? 'Visitors can duplicate as template' : 'Duplicate as template disabled'));

  const applyCustomSlug = async () => {
    if (!pageApi || !customSlugInput) return;
    const slugVal = customSlugInput.value.trim();
    if (customSlugSave) customSlugSave.disabled = true;
    try {
      const wasPublished = isOn(pubToggle, 'aria-checked');
      const res = await savePublish({
        published: wasPublished ? true : undefined,
        custom_slug: slugVal,
      });
      if (res?.publish?.published) {
        showToast(slugVal ? 'Custom URL slug applied' : 'Reverted to opaque publish ID');
      } else {
        showToast(slugVal ? 'Slug validated — publish page to activate link' : 'Custom slug cleared');
      }
    } catch (err) {
      fail(err);
    } finally {
      if (customSlugSave) customSlugSave.disabled = false;
    }
  };
  customSlugSave?.addEventListener('click', applyCustomSlug);
  customSlugInput?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      applyCustomSlug();
    }
  });
  $('#create-share-link-btn', modal)?.addEventListener('click', async () => {
    if (!pageApi) return;
    const role = $('#share-link-role', modal)?.value || 'view';
    const expires_in_hours = Number($('#share-link-expiry', modal)?.value || 168);
    const pwInp = $('#share-link-password', modal), password = (pwInp?.value || '').trim();
    try {
      const res = await post(`${pageApi}/share/links`, { role, expires_in_hours, ...(password ? { password } : {}) }), lid = res?.link?.id || '';
      if (pwInp) pwInp.value = '';
      if (res?.link?.url) $('#share-links-list', modal)?.append(el('div', { className: 'access-row', dataset: { linkId: lid } },
        el('span', 'pub-url-field', res.link.url),
        el('span', 'badge-neutral', role),
        btn('btn-danger btn-xs', 'Revoke', { dataset: { revokeLink: lid } })
      ));
      showToast('Link created');
    } catch (err) { fail(err); }
  });
  on(modal, 'click', '[data-revoke-link]', (_e, b) => {
    const lid = b.dataset.revokeLink;
    if (lid) del(`/api/v1/share-links/${enc(lid)}`).then(() => { b.closest('.access-row')?.remove(); showToast('Link revoked'); }).catch(fail);
  });
  const copyUrl = async (url, labelEl) => {
    if (await copyMsg(url) && labelEl) { labelEl.textContent = 'Copied!'; setTimeout(() => { labelEl.textContent = 'Copy link'; }, 1500); }
  };
  const copyCanonicalBtn = $('#copy-share-link', modal);
  copyCanonicalBtn?.addEventListener('click', () => copyUrl(copyCanonicalBtn.dataset.canonicalUrl || location.href, $('#copy-share-label', modal)));
  copyPubBtn?.addEventListener('click', () => copyUrl(pubField?.textContent || ''));
  if (!openBtn.dataset.boundShare) openBtn.dataset.boundShare = '1';
}

function parseContentDispositionFilename(hdr) {
  const s = String(hdr || '');
  const star = /filename\*=UTF-8''([^;\r\n]+)/i.exec(s);
  if (star?.[1]) {
    try {
      const dec = decodeURIComponent(star[1].trim()).replace(/[/\\]/g, '_');
      if (dec) return dec;
    } catch {}
  }
  const plain = /filename="?([^";\r\n]+)"?/i.exec(s);
  if (plain?.[1]) {
    const clean = plain[1].trim().replace(/[/\\]/g, '_');
    if (clean) return clean;
  }
  return '';
}

export async function exportPageDocument(pageId, format = 'md', includeSubpages = false, deps = {}) {
  const boot = deps.bootstrap || readBootstrap();
  const pid = String(pageId || boot.page_id || '').trim();
  if (!pid) return null;
  const fmt = String(format || 'md').toLowerCase() === 'html' ? 'html' : 'md';
  const inc = Boolean(includeSubpages);
  const encFn = deps.enc || encodeURIComponent;
  const scopeFn = deps.scopeUrl || scopeUrl;
  const postFn = deps.post || apiPost;
  const toastFn = deps.showToast || defaultShowToast;
  const desk = deps.isDesk != null
    ? Boolean(deps.isDesk)
    : Boolean(boot.is_standalone || location.protocol === 'wails:' || location.hostname === 'wails.localhost');
  const titleHint = (document.querySelector('#page-title-h1')?.textContent || 'page').trim();
  const stem = sanitizeFilename(titleHint).replace(/\.png$/i, '') || 'page';
  const fallbackFilename = `${stem}.${inc ? 'zip' : fmt}`;
  const url = scopeFn(`/api/v1/pages/${encFn(pid)}/export?format=${encFn(fmt)}&include_subpages=${inc ? '1' : '0'}`);

  if (desk) {
    const u = new URL(url, location.href);
    const out = await postFn('/_desktop/open-file', { path: u.pathname + u.search, filename: fallbackFilename, save: true });
    toastFn?.(out?.cancelled ? 'Export cancelled' : `Saved ${out?.name || fallbackFilename}`);
    return out;
  }

  const resp = await fetch(url, { credentials: 'same-origin' });
  if (!resp.ok) {
    const errBody = (resp.headers.get('Content-Type') || '').toLowerCase().includes('json')
      ? await resp.json().catch(() => null)
      : null;
    throw new Error(errBody?.detail || errBody?.title || `Export failed (${resp.status})`);
  }
  const blob = await resp.blob();
  const dlName = parseContentDispositionFilename(resp.headers.get('Content-Disposition')) || fallbackFilename;
  const objUrl = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = objUrl;
  a.download = dlName;
  a.hidden = true;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(objUrl), 2000);
  toastFn?.(`Downloaded ${dlName}`);
  return { downloaded: true, name: dlName };
}

export function exportCurrentPageDocument(format = 'md', includeSubpages = false, deps = {}) {
  const boot = deps.bootstrap || readBootstrap();
  return exportPageDocument(boot.page_id, format, includeSubpages, deps);
}

export async function exportWorkspace({ btn, bootstrap, isDesk, post, enc, scopeUrl: scopeFn, showToast, fail }) {
  const wsId = btn.dataset.workspaceId || bootstrap.workspace_id;
  if (!wsId) return;
  btn.disabled = true;
  try {
    const res = await post(`/api/v1/workspaces/${enc(wsId)}/export`, {});
    const dl = (scopeFn || scopeUrl)(res?.export?.download_url || res?.download_url);
    if (!dl) throw new Error('Missing export URL');
    if (isDesk) {
      const u = new URL(dl, location.href);
      const out = await post('/_desktop/open-file', { path: u.pathname + u.search, filename: `metis-export-${bootstrap.workspace_slug || 'workspace'}.zip`, save: true });
      showToast(out?.cancelled ? 'Export cancelled' : 'Export saved');
    } else location.assign(dl);
  } catch (err) { fail(err); }
  finally { btn.disabled = false; }
}

export default {
  renderCurrentPagePNGBlob,
  exportCurrentPagePNG,
  exportPageDocument,
  exportCurrentPageDocument,
  initShareModal,
  exportWorkspace,
};
