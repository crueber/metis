// Lazy in-page Find & Replace bar using safe DOM APIs and CSS Custom Highlight API.
import { $, $$, btn, clearChildren, el, focusElement } from '../../js/dom.js';

const TEXT_BLOCK_TYPES = new Set([
  'paragraph',
  'heading',
  'toggle',
  'blockquote',
  'callout',
  'code',
  'todo',
  'bullet_list',
  'numbered_list',
]);
const HIGHLIGHT_NAME = 'metis-find';
const MAX_HIGHLIGHT_RANGES = 500;

const escapeRegExp = (s) => String(s).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const supportsHighlight = () => typeof CSS !== 'undefined' && !!CSS.highlights && typeof Highlight !== 'undefined';

function clearHighlights(root) {
  for (const node of $$('.block.is-find-match', root || document)) {
    node.classList.remove('is-find-match');
  }
  if (supportsHighlight()) {
    try { CSS.highlights.delete(HIGHLIGHT_NAME); } catch {}
  }
}

function collectEditableNodes(blockEl) {
  if (!blockEl) return [];
  const eds = $$(':scope > .block-body > .block-content .block-editable, :scope > .block-body > .block-content pre code', blockEl);
  if (eds.length) return eds;
  return $$(':scope > .block-body > .block-content .doc-paragraph, :scope > .block-body > .block-content .toggle-title, :scope > .block-body > .block-content .doc-blockquote, :scope > .block-body > .block-content .callout-body, :scope > .block-body > .block-content .list-item-text, :scope > .block-body > .block-content .todo-text, :scope > .block-body > .block-content h1, :scope > .block-body > .block-content h2, :scope > .block-body > .block-content h3', blockEl);
}

function applyCSSHighlights(query, blockEls) {
  if (!supportsHighlight() || !query) return;
  const re = new RegExp(escapeRegExp(query), 'gi');
  const ranges = [];
  const seen = new Set();
  for (const bEl of blockEls) {
    if (!bEl || seen.has(bEl)) continue;
    seen.add(bEl);
    for (const ed of collectEditableNodes(bEl)) {
      const walker = document.createTreeWalker(ed, NodeFilter.SHOW_TEXT);
      let node;
      while ((node = walker.nextNode())) {
        const text = node.nodeValue || '';
        re.lastIndex = 0;
        let m;
        while ((m = re.exec(text)) !== null) {
          if (!m[0].length) break;
          try {
            const r = document.createRange();
            r.setStart(node, m.index);
            r.setEnd(node, m.index + m[0].length);
            ranges.push(r);
          } catch {}
          if (ranges.length >= MAX_HIGHLIGHT_RANGES) break;
        }
        if (ranges.length >= MAX_HIGHLIGHT_RANGES) break;
      }
      if (ranges.length >= MAX_HIGHLIGHT_RANGES) break;
    }
    if (ranges.length >= MAX_HIGHLIGHT_RANGES) break;
  }
  try {
    if (ranges.length) CSS.highlights.set(HIGHLIGHT_NAME, new Highlight(...ranges));
    else CSS.highlights.delete(HIGHLIGHT_NAME);
  } catch {}
}

export function openFindBar(ctx = {}) {
  const root = ctx.root || document.body;
  const host = root || document.body;
  const existing = document.getElementById('find-replace-bar');
  const bar = existing || el('div', {
    className: 'find-replace-bar',
    id: 'find-replace-bar',
    role: 'region',
    'aria-label': 'Find and replace',
  });

  if (existing && bar._findCtrl && !bar.hidden) {
    bar._findCtrl.updateCtx(ctx);
    bar._findCtrl.focus();
    return bar._findCtrl;
  }

  const prevFocus = bar.contains(document.activeElement) ? bar._findPrevFocus : document.activeElement;
  bar._findPrevFocus = prevFocus;

  if (bar._findCtrl?.dispose) bar._findCtrl.dispose();

  let activeCtx = ctx;
  let matches = [];
  let activeIdx = -1;
  let lastQuery = '';
  let replacing = false;

  const findInput = el('input', {
    className: 'input-compact',
    id: 'find-input',
    type: 'search',
    placeholder: 'Find in page…',
    'aria-label': 'Find text',
    autocomplete: 'off',
  });
  const countEl = el('span', { className: 'find-count', 'aria-live': 'polite', textContent: '0 / 0' });
  const prevBtn = btn('btn-ghost btn-xs', '↑', { 'aria-label': 'Previous match', title: 'Previous match (Shift+Enter)' });
  const nextBtn = btn('btn-ghost btn-xs', '↓', { 'aria-label': 'Next match', title: 'Next match (Enter)' });
  const replaceInput = activeCtx.canEdit
    ? el('input', {
      className: 'input-compact',
      id: 'replace-input',
      type: 'text',
      placeholder: 'Replace with…',
      'aria-label': 'Replace text',
      autocomplete: 'off',
    })
    : null;
  const replaceBtn = activeCtx.canEdit ? btn('btn-xs', 'Replace') : null;
  const replaceAllBtn = activeCtx.canEdit ? btn('btn-xs', 'Replace all') : null;
  const closeBtn = btn('btn-ghost btn-xs', '×', { 'aria-label': 'Close find bar', title: 'Close (Escape)' });

  const resolveBlockEl = (m) => {
    if (m?.el?.isConnected) return m.el;
    if (!m?.blockId) return null;
    return $(`.block[data-block-id="${CSS.escape(m.blockId)}"]`, activeCtx.root || document);
  };

  const syncUI = (shouldScroll = false) => {
    const total = matches.length;
    countEl.textContent = total ? `${activeIdx + 1} / ${total}` : '0 / 0';
    prevBtn.disabled = !total;
    nextBtn.disabled = !total;
    if (replaceBtn) replaceBtn.disabled = !total || replacing;
    if (replaceAllBtn) replaceAllBtn.disabled = !total || replacing;

    clearHighlights(activeCtx.root || document);
    if (!total) return;

    const matchEls = matches.map(resolveBlockEl).filter(Boolean);
    applyCSSHighlights(lastQuery, matchEls);

    const active = matches[activeIdx];
    const activeEl = resolveBlockEl(active);
    if (activeEl) {
      activeEl.classList.add('is-find-match');
      if (shouldScroll) activeEl.scrollIntoView({ block: 'nearest' });
    }
  };

  const runSearch = (keepIdx = false) => {
    const query = findInput.value;
    lastQuery = query;
    const prevIdx = activeIdx;
    matches = [];
    activeIdx = -1;

    if (query) {
      const re = new RegExp(escapeRegExp(query), 'gi');
      const rawBlocks = typeof activeCtx.getTextBlocks === 'function' ? (activeCtx.getTextBlocks() || []) : [];
      rawBlocks.forEach((tb, entryIdx) => {
        if (!tb) return;
        const type = tb.type || '';
        if (type && !TEXT_BLOCK_TYPES.has(type)) return;
        const blockId = tb.blockId ?? tb.id ?? tb.el?.dataset?.blockId ?? '';
        const text = String(tb.text ?? '');
        if (!text) return;
        re.lastIndex = 0;
        let m;
        while ((m = re.exec(text)) !== null) {
          if (!m[0].length) break;
          matches.push({
            entryIdx,
            blockId,
            type,
            text,
            start: m.index,
            end: m.index + m[0].length,
            el: tb.el || null,
          });
        }
      });
      if (matches.length) {
        activeIdx = keepIdx && prevIdx >= 0 ? Math.min(prevIdx, matches.length - 1) : 0;
      }
    }
    syncUI(!keepIdx || matches.length > 0);
  };

  const step = (delta) => {
    if (!matches.length) return;
    activeIdx = (activeIdx + delta + matches.length) % matches.length;
    syncUI(true);
  };

  const doReplace = async (replaceAll) => {
    if (!activeCtx.canEdit || typeof activeCtx.applyReplace !== 'function' || !matches.length || !lastQuery || replacing) return;
    const replacement = replaceInput ? replaceInput.value : '';
    let ops = [];
    if (replaceAll) {
      const re = new RegExp(escapeRegExp(lastQuery), 'gi');
      const byEntry = new Map();
      for (const m of matches) {
        if (!byEntry.has(m.entryIdx)) byEntry.set(m.entryIdx, m);
      }
      for (const m of byEntry.values()) {
        const newText = m.text.replace(re, () => replacement);
        if (newText !== m.text) {
          ops.push({
            blockId: m.blockId,
            oldText: m.text,
            newText,
            query: lastQuery,
            replacement,
            replaceAll: true,
          });
        }
      }
    } else {
      const m = matches[activeIdx];
      if (!m) return;
      const newText = m.text.slice(0, m.start) + replacement + m.text.slice(m.end);
      ops = [{
        blockId: m.blockId,
        oldText: m.text,
        newText,
        query: lastQuery,
        replacement,
        replaceAll: false,
      }];
    }
    if (!ops.length) return;
    replacing = true;
    syncUI(false);
    try {
      await activeCtx.applyReplace(ops);
    } finally {
      replacing = false;
      runSearch(true);
    }
  };

  const close = () => {
    bar.hidden = true;
    clearHighlights(activeCtx.root || document);
    const target = bar._findPrevFocus;
    if (target?.isConnected && !bar.contains(target)) focusElement(target);
    else focusElement($('#page-blocks', activeCtx.root || document) || $('#page-blocks'));
  };

  const onInput = () => runSearch(false);
  const onKeydown = (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      close();
    } else if (e.key === 'Enter' && (e.target === findInput || e.target === replaceInput)) {
      e.preventDefault();
      step(e.shiftKey ? -1 : 1);
    }
  };

  findInput.addEventListener('input', onInput);
  bar.addEventListener('keydown', onKeydown);
  prevBtn.addEventListener('click', () => step(-1));
  nextBtn.addEventListener('click', () => step(1));
  replaceBtn?.addEventListener('click', () => { doReplace(false); });
  replaceAllBtn?.addEventListener('click', () => { doReplace(true); });
  closeBtn.addEventListener('click', close);

  clearChildren(bar);
  bar.append(findInput, countEl, prevBtn, nextBtn);
  if (replaceInput && replaceBtn && replaceAllBtn) bar.append(replaceInput, replaceBtn, replaceAllBtn);
  bar.append(closeBtn);
  bar.hidden = false;

  if (!bar.isConnected) host.append(bar);

  const ctrl = {
    bar,
    close,
    refresh: () => runSearch(true),
    focus: () => {
      focusElement(findInput);
      findInput.select?.();
    },
    updateCtx: (nextCtx) => {
      activeCtx = nextCtx || activeCtx;
      runSearch(true);
    },
    dispose: () => {
      bar.removeEventListener('keydown', onKeydown);
      findInput.removeEventListener('input', onInput);
    },
  };
  bar._findCtrl = ctrl;

  runSearch(false);
  ctrl.focus();
  return ctrl;
}

export default { openFindBar };
