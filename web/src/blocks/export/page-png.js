// Metis Whole-Page PNG Exporter (lazy-loaded ES module, zero external dependencies).
// Composites the live page DOM (title + all core & plugin blocks) onto a HiDPI 2D <canvas>
// in the active light/dark theme without SVG foreignObject tainting.

const PAGE_W = 860;
const PAD_X = 56;
const PAD_Y = 48;
const CONTENT_W = PAGE_W - PAD_X * 2;
const MAX_CANVAS_H = 14000;

function readTheme() {
  const cs = getComputedStyle(document.documentElement);
  const g = (v, fb) => cs.getPropertyValue(v).trim() || fb;
  const dark = document.documentElement.dataset.theme === 'dark';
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
    else if (tag === 's' || tag === 'del' || tag === 'strike') next.strike = true;
    else if (tag === 'code') next.code = true;
    else if (tag === 'a') next.link = true;
    else if (n.classList?.contains('mention-chip')) next.mention = true;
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
        ctx.fillStyle = tok.mention ? theme.accentInk : theme.ink;
        ctx.fillText(tok.text, cx + 4, cy);
      } else {
        ctx.fillStyle = tok.link ? theme.accentInk : (defaultColor || theme.ink);
        ctx.fillText(tok.text, cx, cy);
      }
      if (tok.link) {
        ctx.strokeStyle = theme.accentInk;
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

async function prepareBlocks() {
  const items = [];
  const blockEls = [...document.querySelectorAll('#page-blocks .block[data-block-id]')];
  for (const bEl of blockEls) {
    const type = bEl.dataset.blockType || 'paragraph';
    const depth = Math.max(0, Math.min(4, Number(bEl.dataset.depth) || 0));

    if (type === 'heading') {
      const ed = bEl.querySelector('.block-editable');
      const level = Number(bEl.querySelector('[data-level]')?.dataset.level)
        || (bEl.querySelector('h1') ? 1 : bEl.querySelector('h3') ? 3 : 2);
      items.push({ type, depth, level, runs: collectRuns(ed) });
      continue;
    }

    if (type === 'paragraph') {
      const ed = bEl.querySelector('.block-editable');
      const runs = collectRuns(ed);
      items.push({ type, depth, runs });
      continue;
    }

    if (type === 'bullet_list' || type === 'numbered_list' || type === 'todo') {
      const rowEls = [...bEl.querySelectorAll('.doc-list-item')];
      if (rowEls.length) {
        const rows = rowEls.map((li) => ({
          depth: Math.max(0, Math.min(4, Number(li.dataset.itemDepth) || 0)),
          checked: !!li.querySelector('input[type="checkbox"]')?.checked,
          marker: (li.querySelector('.doc-list-marker')?.textContent || '').trim(),
          runs: collectRuns(li.querySelector('.block-editable')),
        }));
        items.push({ type, depth, rows });
      } else {
        // Legacy single-item todo fallback
        const cb = bEl.querySelector('input[type="checkbox"]');
        const ed = bEl.querySelector('.block-editable');
        items.push({ type: 'todo', depth, rows: [{ depth: 0, checked: !!cb?.checked, marker: '', runs: collectRuns(ed) }] });
      }
      continue;
    }

    if (type === 'callout') {
      const aside = bEl.querySelector('.doc-callout');
      const tone = [...(aside?.classList || [])].find((c) => c.startsWith('tone-'))?.slice(5) || 'neutral';
      const icon = (bEl.querySelector('.callout-icon')?.textContent || 'ℹ').trim();
      const runs = collectRuns(bEl.querySelector('.callout-body'));
      items.push({ type, depth, tone, icon, runs });
      continue;
    }

    if (type === 'code') {
      const lang = (bEl.querySelector('.code-lang')?.textContent || 'text').trim();
      const caption = getInputText(bEl.querySelector('.code-caption-inp, .code-caption'));
      const code = bEl.querySelector('code.block-editable')?.textContent || '';
      items.push({ type, depth, lang, caption, code });
      continue;
    }

    if (type === 'divider') {
      items.push({ type, depth });
      continue;
    }

    if (type === 'table') {
      const rows = [...bEl.querySelectorAll('table tr')].map((tr) =>
        [...tr.querySelectorAll('th, td')].map((cell) => ({
          isHeader: cell.tagName.toLowerCase() === 'th',
          text: (cell.textContent || '').trim(),
        }))
      ).filter((r) => r.length > 0);
      if (rows.length) items.push({ type, depth, rows });
      continue;
    }

    if (type === 'image') {
      const imgEl = bEl.querySelector('img.doc-image');
      let img = null;
      if (imgEl?.complete && imgEl.naturalWidth > 0) img = imgEl;
      else if (imgEl?.src) img = await loadImageEl(imgEl.src);
      const caption = getInputText(bEl.querySelector('.doc-figcaption'));
      items.push({ type, depth, img, caption });
      continue;
    }

    if (type === 'file') {
      const name = (bEl.querySelector('.doc-file-name')?.textContent || 'Attachment').trim();
      const meta = (bEl.querySelector('.doc-file-meta')?.textContent || '').trim();
      items.push({ type, depth, name, meta });
      continue;
    }

    if (type === 'database') {
      const title = (bEl.querySelector('.db-title, .db-head-title')?.textContent || 'Database').trim();
      const headers = [...bEl.querySelectorAll('.db-table thead th')].map((th) => (th.textContent || '').trim()).filter(Boolean);
      const rows = [...bEl.querySelectorAll('.db-table tbody tr')].slice(0, 12).map((tr) =>
        [...tr.querySelectorAll('td')].map((td) => (td.textContent || '').trim())
      );
      items.push({ type, depth, title, headers, rows });
      continue;
    }

    // Plugin blocks (diagram, whiteboard, pdf, or any custom plugin with _exportPNG or preview)
    const pluginWrap = bEl.querySelector('.doc-plugin > div');
    if (typeof pluginWrap?._exportPNG === 'function') {
      try {
        const blob = await pluginWrap._exportPNG();
        const img = await blobToImage(blob);
        const caption = getInputText(bEl.querySelector('.dia-caption-input, .dia-caption-text, .wb-caption-input, .wb-caption-text'));
        items.push({ type: 'plugin_img', depth, pluginType: type, img, caption });
        continue;
      } catch {
        // Fall through to generic plugin card.
      }
    }

    if (type === 'pdf') {
      const name = (bEl.querySelector('.pdf-name')?.textContent || 'PDF Document').trim();
      const size = (bEl.querySelector('.pdf-size')?.textContent || '').trim();
      const caption = getInputText(bEl.querySelector('.pdf-caption-input, .pdf-caption-text'));
      items.push({ type: 'pdf', depth, name, size, caption });
      continue;
    }

    const previewImg = bEl.querySelector('.doc-plugin img.doc-plugin-preview');
    if (previewImg?.src) {
      const img = (previewImg.complete && previewImg.naturalWidth > 0) ? previewImg : await loadImageEl(previewImg.src);
      items.push({ type: 'plugin_img', depth, pluginType: type, img, caption: '' });
      continue;
    }

    const fallback = (bEl.querySelector('.doc-plugin')?.textContent || '').trim();
    if (fallback) items.push({ type: 'paragraph', depth, runs: [{ text: fallback }] });
  }
  return items;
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

  for (const it of items) {
    const indent = (it.depth || 0) * 22;
    const x = PAD_X + indent;
    const w = Math.max(200, CONTENT_W - indent);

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

    if (it.type === 'bullet_list' || it.type === 'numbered_list' || it.type === 'todo') {
      const bullets = ['•', '◦', '▪'];
      for (const row of it.rows || []) {
        const subIndent = (row.depth || 0) * 20;
        const rx = x + subIndent;
        const textX = rx + 22;
        const rw = Math.max(160, w - subIndent - 22);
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
            const mark = row.marker || bullets[(row.depth || 0) % bullets.length];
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
      const innerW = Math.max(180, w - 52);
      const lines = layoutRuns(ctx, it.runs.length ? it.runs : [{ text: ' ' }], innerW, 13.5, theme.sans, theme);
      const boxH = Math.max(42, lines.length * 20.5 + 22);
      if (!dryRun) {
        const bgMap = { warning: theme.amberTint, success: theme.sageTint, danger: theme.accentTint, info: theme.calloutBg, neutral: theme.sidebar };
        const bdMap = { warning: theme.amber, success: theme.sage, danger: theme.accent, info: theme.accentBorder, neutral: theme.borderStrong };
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
      const codeLines = wrapPlainLines(ctx, it.code || '', Math.max(160, w - 28));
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
  const totalH = Math.min(MAX_CANVAS_H, Math.max(240, Math.ceil(renderDocument(pCtx, theme, title, icon, items, true))));

  const dpr = totalH > 6800 ? 1 : 2;
  const canvas = document.createElement('canvas');
  canvas.width = PAGE_W * dpr;
  canvas.height = totalH * dpr;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('Canvas 2D unavailable');
  ctx.scale(dpr, dpr);
  ctx.fillStyle = theme.bg;
  ctx.fillRect(0, 0, PAGE_W, totalH);
  renderDocument(ctx, theme, title, icon, items, false);

  const blob = await new Promise((resolve, reject) => {
    canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('PNG export failed'))), 'image/png');
  });
  return { blob, filename: sanitizeFilename(title), width: PAGE_W, height: totalH };
}

async function exportCurrentPagePNG({ showToast } = {}) {
  const { blob, filename } = await renderCurrentPagePNGBlob();
  let copied = false;
  if (typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
    try {
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      copied = true;
    } catch {}
  }

  if (location.protocol === 'wails:') {
    const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
    const resp = await fetch(`/_desktop/open-png?filename=${encodeURIComponent(filename)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'image/png', ...(csrf ? { 'X-CSRF-Token': csrf } : {}) },
      body: blob,
      credentials: 'same-origin',
    });
    if (!resp.ok) {
      if (copied) { showToast?.('Copied page PNG to clipboard'); return; }
      throw new Error(`Desktop PNG export failed (${resp.status})`);
    }
    showToast?.(copied ? `Opened ${filename} & copied PNG` : `Opened ${filename}`);
    return;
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
  showToast?.(copied ? `Downloaded ${filename} & copied PNG` : `Downloaded ${filename}`);
}

export default { renderCurrentPagePNGBlob, exportCurrentPagePNG };
