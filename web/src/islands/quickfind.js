// D4 Quick Find Modal Island (<= 5 KiB gzip, zero innerHTML).
import { get, scopeUrl } from '../js/api.js';
import { $, $$, aria, btn, clearChildren, el, enc, focusElement, hit, readBootstrap, skeletons } from '../js/dom.js';

function appendMarkedText(box, text) {
  String(text || '').split('<mark>').forEach((part, i) => {
    if (!i) { if (part) box.append(part); return; }
    const c = part.indexOf('</mark>');
    if (c < 0) box.append(part);
    else box.append(el('mark', 'kw', part.slice(0, c)), part.slice(c + 7));
  });
}

function initQuickFind() {
  const dialog = $('#quickfind-modal'), input = $('#qf-input'), resultsEl = $('#qf-results'), emptyEl = $('#qf-empty', dialog), latencyEl = $('#qf-latency'), trigger = $('#open-quickfind');
  if (!dialog || !input || !resultsEl) return;
  const bootstrap = readBootstrap(), wsSlug = dialog.dataset.wsSlug || bootstrap.workspace_slug || '';
  const initialRecent = [...resultsEl.children].map((n) => n.cloneNode(true));
  let timer = null, ctrl = null, focusedIdx = 0, lastTrigger = null;

  const syncFocus = () => {
    const items = $$('.qf-result', resultsEl);
    aria(input, 'expanded', dialog.open && items.length > 0);
    if (items.length) {
      resultsEl.hidden = false;
      resultsEl.setAttribute('role', 'listbox');
      if (emptyEl) emptyEl.hidden = true;
    } else {
      resultsEl.removeAttribute('role');
      resultsEl.hidden = !resultsEl.children.length;
      input.removeAttribute('aria-activedescendant');
      return;
    }
    focusedIdx = ((focusedIdx % items.length) + items.length) % items.length;
    items.forEach((it, i) => {
      if (!it.id) it.id = `qf-opt-${i}`;
      it.classList.toggle('focused', i === focusedIdx);
      aria(it, 'selected', i === focusedIdx);
    });
    aria(input, 'activedescendant', items[focusedIdx].id);
    items[focusedIdx]?.scrollIntoView({ block: 'nearest' });
  };
  const showEmpty = (...nodes) => {
    clearChildren(resultsEl);
    if (emptyEl) { clearChildren(emptyEl); emptyEl.append(...nodes); emptyEl.hidden = false; }
    else resultsEl.append(el('div', 'qf-empty', ...nodes));
    focusedIdx = 0; syncFocus();
  };
  const restoreRecent = () => {
    if (latencyEl) latencyEl.textContent = 'SQLite FTS5 · —';
    if (!initialRecent.length) return showEmpty('Type to search pages and blocks.');
    clearChildren(resultsEl);
    for (const n of initialRecent) resultsEl.append(n.cloneNode(true));
    focusedIdx = 0; syncFocus();
  };
  const closeDialog = () => {
    aria(input, 'expanded', false);
    input.removeAttribute('aria-activedescendant');
    if (dialog.open) dialog.close();
    if (lastTrigger) { focusElement(lastTrigger); lastTrigger = null; }
  };
  const openDialog = () => {
    if (dialog.open) { dialog.close(); return; }
    lastTrigger = document.activeElement;
    dialog.showModal(); input.focus(); input.select();
    input.value.trim() ? runSearch() : restoreRecent();
  };

  function renderResults(hits, ms) {
    if (latencyEl) latencyEl.textContent = `SQLite FTS5 · ${ms}ms`;
    if (!hits.length) return showEmpty('No matching blocks found.');
    clearChildren(resultsEl);
    resultsEl.append(el('div', { className: 'qf-group-label', role: 'presentation' }, `Results (${hits.length})`));
    hits.forEach((h, idx) => {
      const snip = h.snippet ? el('div', 'qf-result-snippet') : null;
      if (snip) appendMarkedText(snip, h.snippet);
      resultsEl.append(el('a', { className: 'qf-result', id: `qf-opt-${idx}`, href: scopeUrl(h.href || `/w/${enc(wsSlug)}/p/${enc(h.page_id)}`), role: 'option' },
        el('div', 'qf-result-main', el('div', 'qf-result-title', h.title || 'Untitled'), el('div', 'qf-result-path', h.path || ''), snip),
        el('span', 'kbd', '↵')));
    });
    focusedIdx = 0; syncFocus();
  }

  async function runSearch() {
    const q = input.value.trim();
    if (!q) { restoreRecent(); return; }
    ctrl?.abort();
    ctrl = new AbortController();
    const params = new URLSearchParams({ q, limit: '20', ...(bootstrap.workspace_id ? { workspace_id: bootstrap.workspace_id } : {}) });
    for (const c of $$('.filter-chip.active', dialog)) {
      const k = c.dataset.chip, v = c.dataset.chipValue;
      if (k === 'title') params.set('scope', 'title');
      else if ((k === 'in' || k === 'by') && v) params.set(k, v);
      else if (k === 'recent') params.set('since', '30d');
    }
    const t0 = performance.now();
    if (emptyEl) emptyEl.hidden = true;
    resultsEl.removeAttribute('role');
    resultsEl.hidden = false;
    clearChildren(resultsEl);
    resultsEl.append(skeletons(2));
    try {
      const res = await get(`/api/v1/search?${params}`, { signal: ctrl.signal });
      renderResults(res?.results || [], typeof res?.took_ms === 'number' ? res.took_ms : Math.max(1, Math.round(performance.now() - t0)));
    } catch (err) {
      if (err?.name !== 'AbortError') {
        if (latencyEl) latencyEl.textContent = 'SQLite FTS5 · —';
        showEmpty(el('span', null, 'Search unavailable. '), btn('btn-xs', 'Retry', { onClick: runSearch }));
      }
    }
  }

  trigger?.addEventListener('click', openDialog);
  document.addEventListener('keydown', (e) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); openDialog(); } });
  input.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(runSearch, 120); });
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) { closeDialog(); return; }
    const chip = hit(e, '.filter-chip[data-chip]');
    if (chip) { aria(chip, 'pressed', chip.classList.toggle('active')); runSearch(); }
  });
  dialog.addEventListener('keydown', (e) => {
    const items = $$('.qf-result', resultsEl);
    if (e.key === 'Escape') { e.preventDefault(); closeDialog(); }
    else if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && items.length) { e.preventDefault(); focusedIdx += e.key === 'ArrowDown' ? 1 : -1; syncFocus(); }
    else if (e.key === 'Enter' && items[focusedIdx] && (document.activeElement === input || hit(e, '.filter-chip'))) {
      e.preventDefault();
      const href = items[focusedIdx].getAttribute('href');
      closeDialog();
      if (href) location.assign(href);
    }
  });
  dialog.addEventListener('close', () => { if (lastTrigger) { focusElement(lastTrigger); lastTrigger = null; } });
}

initQuickFind();
