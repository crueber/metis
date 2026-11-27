// D4 Quick Find Modal Island (<= 5 KiB gzip, zero innerHTML).

import { get } from '../js/api.js';
import { $, $$, clearChildren, el, focusElement, readBootstrap } from '../js/dom.js';

function appendMarkedText(container, text) {
  let rest = String(text || '');
  while (rest.length > 0) {
    const open = rest.indexOf('<mark>');
    if (open === -1) {
      container.appendChild(document.createTextNode(rest));
      break;
    }
    if (open > 0) {
      container.appendChild(document.createTextNode(rest.slice(0, open)));
    }
    const after = rest.slice(open + 6);
    const close = after.indexOf('</mark>');
    if (close === -1) {
      container.appendChild(document.createTextNode(after));
      break;
    }
    container.appendChild(el('mark', { className: 'kw', textContent: after.slice(0, close) }));
    rest = after.slice(close + 7);
  }
}

function initQuickFind() {
  const dialog = $('#quickfind-modal');
  const input = $('#qf-input');
  const resultsEl = $('#qf-results');
  const latencyEl = $('#qf-latency');
  const trigger = $('#open-quickfind');
  if (!dialog || !input || !resultsEl) return;

  const bootstrap = readBootstrap();
  const wsSlug = dialog.dataset.wsSlug || bootstrap.workspace_slug || '';
  const initialRecentHTML = Array.from(resultsEl.children).map((n) => n.cloneNode(true));

  let debounceTimer = null;
  let activeController = null;
  let focusedIdx = 0;
  let lastTrigger = null;

  function openDialog() {
    if (dialog.open) {
      dialog.close();
      return;
    }
    lastTrigger = document.activeElement;
    dialog.showModal();
    input.focus();
    input.select();
    if (!input.value.trim()) {
      restoreRecent();
    } else {
      runSearch();
    }
  }

  function closeDialog() {
    if (dialog.open) dialog.close();
    if (lastTrigger) {
      focusElement(lastTrigger);
      lastTrigger = null;
    }
  }

  function restoreRecent() {
    clearChildren(resultsEl);
    for (const node of initialRecentHTML) {
      resultsEl.appendChild(node.cloneNode(true));
    }
    if (latencyEl) latencyEl.textContent = 'SQLite FTS5 · —';
    focusedIdx = 0;
    syncFocusHighlight();
  }

  function syncFocusHighlight() {
    const items = $$('.qf-result', resultsEl);
    if (items.length === 0) return;
    focusedIdx = ((focusedIdx % items.length) + items.length) % items.length;
    items.forEach((item, idx) => {
      item.classList.toggle('focused', idx === focusedIdx);
      item.setAttribute('aria-selected', idx === focusedIdx ? 'true' : 'false');
    });
  }

  function renderResults(hits, totalMs) {
    clearChildren(resultsEl);
    resultsEl.appendChild(el('div', { className: 'qf-group-label', textContent: `Results (${hits.length})` }));
    if (hits.length === 0) {
      resultsEl.appendChild(el('div', { className: 'qf-empty', textContent: 'No matching blocks found.' }));
    } else {
      for (const h of hits) {
        const snippetNode = h.snippet ? el('div', { className: 'qf-result-snippet' }) : null;
        if (snippetNode) appendMarkedText(snippetNode, h.snippet);
        resultsEl.appendChild(el('a', {
          className: 'qf-result',
          href: h.href || `/w/${encodeURIComponent(wsSlug)}/p/${encodeURIComponent(h.page_id)}`,
          role: 'option',
        },
          el('div', { className: 'qf-result-main' },
            el('div', { className: 'qf-result-title', textContent: h.title || 'Untitled' }),
            el('div', { className: 'qf-result-path', textContent: h.path || '' }),
            snippetNode
          ),
          el('span', { className: 'kbd', textContent: '↵' })
        ));
      }
    }
    if (latencyEl) latencyEl.textContent = `SQLite FTS5 · ${totalMs}ms`;
    focusedIdx = 0;
    syncFocusHighlight();
  }

  async function runSearch() {
    const q = input.value.trim();
    if (!q) {
      restoreRecent();
      return;
    }

    if (activeController) activeController.abort();
    activeController = new AbortController();

    const params = new URLSearchParams({ q, limit: '20' });
    if (bootstrap.workspace_id) params.set('workspace_id', bootstrap.workspace_id);
    for (const chip of $$('.filter-chip.active', dialog)) {
      const kind = chip.dataset.chip;
      if (kind === 'title') params.set('scope', 'title');
      else if (kind === 'in' && chip.dataset.chipValue) params.set('in', chip.dataset.chipValue);
      else if (kind === 'by' && chip.dataset.chipValue) params.set('by', chip.dataset.chipValue);
      else if (kind === 'recent') params.set('since', '30d');
    }

    const t0 = performance.now();
    try {
      const res = await get(`/api/v1/search?${params.toString()}`, { signal: activeController.signal });
      const hits = res?.results || [];
      const elapsed = Math.max(1, Math.round(performance.now() - t0));
      renderResults(hits, elapsed);
    } catch (err) {
      if (err?.name === 'AbortError') return;
      if (latencyEl) latencyEl.textContent = 'SQLite FTS5 · —';
    }
  }

  if (trigger) {
    trigger.addEventListener('click', openDialog);
  }

  document.addEventListener('keydown', (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      openDialog();
    }
  });

  input.addEventListener('input', () => {
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(runSearch, 120);
  });

  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) {
      closeDialog();
      return;
    }
    const chip = e.target.closest?.('.filter-chip[data-chip]');
    if (chip) {
      const next = !chip.classList.contains('active');
      chip.classList.toggle('active', next);
      chip.setAttribute('aria-pressed', next ? 'true' : 'false');
      runSearch();
    }
  });

  dialog.addEventListener('keydown', (e) => {
    const items = $$('.qf-result', resultsEl);
    if (e.key === 'Escape') {
      e.preventDefault();
      closeDialog();
    } else if (e.key === 'ArrowDown' && items.length > 0) {
      e.preventDefault();
      focusedIdx = (focusedIdx + 1) % items.length;
      syncFocusHighlight();
    } else if (e.key === 'ArrowUp' && items.length > 0) {
      e.preventDefault();
      focusedIdx = (focusedIdx - 1 + items.length) % items.length;
      syncFocusHighlight();
    } else if (e.key === 'Enter' && document.activeElement === input && items[focusedIdx]) {
      e.preventDefault();
      const href = items[focusedIdx].getAttribute('href');
      closeDialog();
      if (href) window.location.assign(href);
    }
  });

  dialog.addEventListener('close', () => {
    if (lastTrigger) {
      focusElement(lastTrigger);
      lastTrigger = null;
    }
  });
}

initQuickFind();
