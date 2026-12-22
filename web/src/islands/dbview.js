// D3 General-Purpose Database & S10 Row Properties Island (<= 9 KiB gzip, zero innerHTML).

import { ApiError, del, errMsg, patch, post, scopeUrl } from '../js/api.js';
import { $, $$, avatarClass as avClass, btn as mkBtn, clearChildren, el, emit, enc, focusElement, hit, selectAllText, setCE, setTabActive } from '../js/dom.js';
import { showToast } from '../js/toast.js';

const FILTER_CYCLE = ['all', 'active', 'done'];
const isROType = (t) => /^(created_|last_edited_|rollup|formula)/.test(t);
const isLinkType = (t) => t === 'url' || t === 'email' || t === 'phone';
const statusClassFor = (s) => (/progress|doing|reference|medium/i.test(s || '') ? 'st-progress' : /^(done|archive|complete)$/i.test(s || '') ? 'st-done' : 'st-todo');
const rowNumOf = (c) => Number(/(\d+)$/.exec(c || '')?.[1] || 0), fail = (err, msg = 'Action failed') => showToast(errMsg(err, msg));

function unwrap(raw) {
  if (raw == null) return '';
  if (typeof raw !== 'string') return String(raw);
  const t = raw.trim();
  if (t === 'null') return '';
  if (t.startsWith('"') && t.endsWith('"')) { try { const p = JSON.parse(t); return p == null ? '' : String(p); } catch {} }
  return raw;
}

const dateOnly = (v) => (/^\d{4}-\d{2}-\d{2}/.test(v || '') ? v.slice(0, 10) : v || '');
const renderPill = (s) => el('span', `status-pill ${statusClassFor(s)}`, el('span', { className: 'status-dot', 'aria-hidden': 'true' }), s || 'Uncategorized');
const mkOpt = (value, textContent, selected = false) => el('option', { value, selected, textContent });
const linkHref = (pt, raw, cell) => cell?.url || (raw ? (pt === 'email' ? `mailto:${raw}` : pt === 'phone' ? `tel:${raw}` : raw) : '');
const mkAnchor = (cls, href, text, ext = false, extra = null) => el('a', { className: cls, href, textContent: text, ...(ext ? { target: '_blank', rel: 'noopener noreferrer' } : {}), ...extra });
const mkBar = (pct, right) => el('div', 'db-bar-wrap', el('progress', { className: 'db-progress', value: pct || 0, max: 100 }), right);

function initDatabaseIsland(section) {
  if (section.dataset.dbMounted === '1') return;
  section.dataset.dbMounted = '1';
  let model;
  try { model = JSON.parse($('.db-bootstrap', section)?.textContent || ''); } catch { return; }

  const canEdit = section.dataset.canEdit === 'true' && model.can_edit !== false;
  let searchFilter = '';
  const st = {
    activeKind: model.active_kind || 'table',
    activeFilter: model.active_filter || 'all',
    activeSort: model.active_sort || 'id',
    sortDir: model.active_sort_dir === 'desc' ? 'desc' : 'asc',
    filterCol: '',
    groupById: model.group_by_property_id || '',
    editingPropId: '',
    savedFilters: Array.isArray(model.saved_filters) ? model.saved_filters : [],
    savedSorts: Array.isArray(model.saved_sorts) ? model.saved_sorts : [],
  };
  if ((!model.active_sort || model.active_sort === 'id') && st.savedSorts.length && st.savedSorts[0].property_id) {
    st.activeSort = st.savedSorts[0].property_id;
    st.sortDir = st.savedSorts[0].dir === 'desc' ? 'desc' : 'asc';
  }
  const hiddenCols = new Set();
  const syncHiddenFromList = (vis) => {
    hiddenCols.clear();
    if (vis?.length) for (const p of (model.properties || [])) if (p.type !== 'title' && !vis.includes(p.id)) hiddenCols.add(p.id);
  };
  syncHiddenFromList(model.visible_property_ids);

  const container = $('[data-db-container]', section), filterBtn = $('[data-db-filter]', section), sortBtn = $('[data-db-sort]', section);
  const tools = $('.db-tools', section), titleEl = $('.db-title-group .doc-h2', section), tabsWrap = $('.view-tabs', section);
  const getProps = () => model.properties || [], getRows = () => model.rows || [], memberOf = (id) => (model.members || []).find((m) => m.id === id);
  const visProps = () => getProps().filter((p) => p.type === 'title' || !hiddenCols.has(p.id));
  const rowById = (id) => getRows().find((r) => r.page_id === id);
  const cellOf = (r, pid) => r?.cells?.find((c) => c.property_id === pid);
  const dbLabel = () => (model.title || titleEl?.textContent || section.getAttribute('aria-label') || '').trim() || 'Database items';
  const rowLabels = (list) => {
    const cnt = new Map(), seen = new Map(), raw = list.map((r, i) => {
      const t = (r.title || '').trim(), c = (r.row_code || '').trim(), s = !t || /^untitled$/i.test(t) ? `untitled item ${i + 1}${c ? ` (${c})` : ''}` : c ? `${t} (${c})` : t;
      cnt.set(s, (cnt.get(s) || 0) + 1);
      return s;
    });
    return new Map(list.map((r, i) => { const s = raw[i], k = (seen.get(s) || 0) + 1; seen.set(s, k); return [r.page_id, cnt.get(s) > 1 ? `${s} #${k}` : s]; }));
  };
  const peekBtnFor = (r, lbl, cls = 'btn-ghost btn-xs') => mkBtn(cls, '◧', { title: 'Peek row', 'aria-label': `Peek ${lbl}`, dataset: { dbPeek: r.page_id } });
  const getStatusProp = () => getProps().find((p) => p.type === 'status');
  const getGroupables = () => getProps().filter((p) => p.type === 'status' || p.type === 'select');
  const getGroupProp = () => { const g = getGroupables(); return (st.groupById && g.find((p) => p.id === st.groupById)) || getStatusProp() || g[0] || null; };
  const optLabels = (p) => (p?.options || []).map((o) => o.label || o.name || o.id);

  if (canEdit && titleEl && model.page_id) {
    setCE(titleEl, true);
    titleEl.spellcheck = false;
    titleEl.dataset.initialTitle = titleEl.textContent || 'Untitled Database';
    titleEl.setAttribute('aria-label', 'Database title');
    titleEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') { e.preventDefault(); titleEl.blur(); }
      else if (e.key === 'Escape') { e.preventDefault(); titleEl.textContent = titleEl.dataset.initialTitle; titleEl.blur(); }
    });
    titleEl.addEventListener('blur', async () => {
      const next = (titleEl.textContent || '').trim() || 'Untitled Database', prev = titleEl.dataset.initialTitle || '';
      titleEl.textContent = next;
      if (next === prev) return;
      try { await patch(`/api/v1/pages/${enc(model.page_id)}`, { title: next }); titleEl.dataset.initialTitle = model.title = next; const cap = $('.db-table caption', container); if (cap) cap.textContent = next; showToast('Renamed database'); }
      catch (err) { titleEl.textContent = prev; fail(err); }
    });
  }

  let filterColSel = null, groupSel = null, colsPop = null, delViewBtn = null;
  let ctrlInst = null, ctrlPromise = null, viewsInst = null, viewsPromise = null;
  const ensureControls = () => ctrlInst ? Promise.resolve(ctrlInst) : (ctrlPromise ??= import('/static/blocks/dbview/controls.js').then((m) => (ctrlInst = m.default.initDBControls({
    section, model, canEdit, container, tools, tabsWrap, colsPop, filterBtn, sortBtn, fail, hiddenCols,
    syncHiddenFromList, getProps, getRows, visProps, rowById, cellOf, optLabels, mkCellNode, patchProp, syncRowCellCache,
    handleEditFocusOut, handleEditChange, renderView,
    getState: () => st,
    setState: (p) => Object.assign(st, p),
  }))).catch((err) => { ctrlPromise = null; fail(err); return null; }));

  const ensureViews = () => viewsInst ? Promise.resolve(viewsInst) : (viewsPromise ??= import('/static/blocks/dbview/views.js').then((m) => (viewsInst = m.default)).catch((err) => { viewsPromise = null; fail(err); return null; }));

  if (tools) {
    filterColSel = el('select', { className: 'select-compact db-filter-col', 'aria-label': 'Filter column', onChange: (e) => { st.filterCol = e.target.value; renderView(); } });
    groupSel = el('select', {
      className: 'select-compact db-group-sel hidden', 'aria-label': 'Group board by',
      onChange: (e) => { st.groupById = e.target.value; renderView(); if (canEdit && model.active_view_id) ensureControls().then((c) => c?.persistView(st.groupById ? { group_by_property_id: st.groupById } : { clear_group_by: true })); },
    });
    colsPop = el('div', { className: 'db-cols-pop hidden', role: 'menu', 'aria-label': 'Visible columns' });
    const colsWrap = el('span', 'db-cols-wrap', mkBtn('btn-ghost btn-xs', 'Cols', { title: 'Toggle columns', dataset: { dbCols: '' } }), colsPop);
    const addBtn = $('[data-db-add-row]', tools), ins = (n, ref = addBtn) => tools.insertBefore(n, ref);
    ins(filterColSel, filterBtn || tools.firstChild);
    ins(el('input', { className: 'input-compact db-search-inp', type: 'search', placeholder: 'Filter…', 'aria-label': 'Filter rows', onInput: (e) => { searchFilter = (e.target.value || '').trim().toLowerCase(); renderView(); } }), filterBtn || tools.firstChild);
    if (canEdit) ins(mkBtn('btn-ghost btn-xs', '+ Rule', { title: 'Filter builder', dataset: { dbFilterRules: '' } }), sortBtn || tools.firstChild);
    ins(groupSel, sortBtn || tools.firstChild);
    if (canEdit) ins(mkBtn('btn-ghost btn-xs', '⇅', { title: 'Multi-sort', 'aria-label': 'Multi-column sort', dataset: { dbMultiSort: '' } }));
    ins(colsWrap);
    ins(mkBtn('btn-ghost btn-xs', 'CSV ↓', { title: 'Export CSV', dataset: { dbCsvExport: '' } }));
    if (canEdit) {
      ins(mkBtn('btn-ghost btn-xs', 'CSV ↑', { title: 'Import CSV', dataset: { dbCsvImport: '' } }));
      ins(mkBtn('btn-ghost btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }));
      if (addBtn) { const sp = el('span', 'db-split-add'); addBtn.before(sp); sp.append(addBtn, mkBtn('btn-primary btn-xs db-split-caret', '▾', { 'aria-label': 'Templates', dataset: { dbTemplates: '' } })); }
    }
  }
  if (canEdit && tabsWrap) {
    delViewBtn = mkBtn('btn-ghost btn-xs', '×', { title: 'Delete active view', 'aria-label': 'Delete active view', dataset: { dbDelView: '' } });
    tabsWrap.after(mkBtn('btn-ghost btn-xs db-add-view-btn', '+ View', { dataset: { dbAddView: '' } }), mkBtn('btn-ghost btn-xs', '✎', { title: 'Rename active view', 'aria-label': 'Rename active view', dataset: { dbRenameView: '' } }), delViewBtn);
  }

  function cellValFor(row, prop) {
    if (!prop) return '';
    if (prop.type === 'title') return row.title || '';
    const c = cellOf(row, prop.id);
    if (prop.type === 'status') return c?.display_text || row.status || '';
    if (prop.type === 'person') return memberOf(unwrap(c?.raw_value || '') || row.owner_id || '')?.name || c?.display_text || row.owner_name || '';
    if (prop.type === 'checkbox') return c?.checked || unwrap(c?.raw_value) === 'true' ? 'Yes' : '';
    if (prop.type === 'multi_select') return c?.tags?.map((t) => t.label).join(', ') || c?.display_text || '';
    if (prop.type === 'files') return c?.files?.map((f) => f.name).join(', ') || c?.display_text || '';
    if (prop.type === 'relation') return c?.links?.map((l) => l.title).join(', ') || c?.display_text || '';
    if (prop.type === 'date') return c?.date_start ? (c.date_end && c.date_end !== c.date_start ? `${c.date_start} → ${c.date_end}` : c.date_start) : (c?.display_text || dateOnly(unwrap(c?.raw_value || '')));
    return c?.display_text || unwrap(c?.raw_value || '');
  }

  function filteredSortedRows() {
    let list = getRows().slice();
    const sp = getStatusProp(), props = getProps();
    if (sp && st.activeFilter === 'active') list = list.filter((r) => cellValFor(r, sp) !== 'Done');
    else if (sp && st.activeFilter === 'done') list = list.filter((r) => cellValFor(r, sp) === 'Done');
    if (searchFilter) {
      const fp = st.filterCol ? props.find((p) => p.id === st.filterCol) : null;
      list = list.filter((r) => (fp ? cellValFor(r, fp) : `${r.row_code || ''} ${r.title || ''} ${props.map((p) => cellValFor(r, p)).join(' ')}`).toLowerCase().includes(searchFilter));
    }
    if (st.savedSorts.length > 1 && st.activeSort === (st.savedSorts[0]?.property_id || '')) return list;
    const dm = st.sortDir === 'desc' ? -1 : 1, p = props.find((x) => x.id === st.activeSort || x.name.toLowerCase() === st.activeSort);
    const rank = (v) => { const o = p.options || [], i = o.findIndex((x) => (x.id || '').toLowerCase() === v || (x.label || '').toLowerCase() === v); return i < 0 ? o.length + 1 : i; };
    return list.sort((a, b) => {
      if (st.activeSort === 'id' || !p) return (rowNumOf(a.row_code) - rowNumOf(b.row_code) || (a.row_code || '').localeCompare(b.row_code || '')) * dm;
      const va = cellValFor(a, p), vb = cellValFor(b, p);
      if (!va || !vb) return !va && !vb ? rowNumOf(a.row_code) - rowNumOf(b.row_code) : va ? -1 : 1;
      const cmp = p.type === 'status' ? rank(va.toLowerCase()) - rank(vb.toLowerCase()) : p.type === 'number' ? (Number(unwrap(cellOf(a, p.id)?.raw_value) || va) || 0) - (Number(unwrap(cellOf(b, p.id)?.raw_value) || vb) || 0) : va.localeCompare(vb);
      return cmp * dm || rowNumOf(a.row_code) - rowNumOf(b.row_code);
    });
  }

  function syncToolbar() {
    const props = getProps(), sp = getStatusProp(), groupables = getGroupables();
    if (filterBtn) { filterBtn.classList.toggle('hidden', !sp); filterBtn.textContent = `Filter: ${st.activeFilter === 'active' ? 'Active' : st.activeFilter === 'done' ? 'Done' : 'All'}`; }
    if (filterColSel) { clearChildren(filterColSel); filterColSel.append(mkOpt('', 'All fields', !st.filterCol), ...props.map((p) => mkOpt(p.id, p.name, st.filterCol === p.id))); }
    if (groupSel) {
      const show = st.activeKind === 'board' && groupables.length > 1;
      groupSel.classList.toggle('hidden', !show);
      if (show) { const cur = getGroupProp()?.id || ''; clearChildren(groupSel); groupSel.append(...groupables.map((p) => mkOpt(p.id, `Group: ${p.name}`, cur === p.id))); }
    }
    if (sortBtn) { const p = props.find((x) => x.id === st.activeSort || x.name.toLowerCase() === st.activeSort); sortBtn.textContent = `Sort: ${p ? p.name : 'ID'} ${st.sortDir === 'desc' ? '↓' : '↑'}`; }
    if (delViewBtn && tabsWrap) delViewBtn.classList.toggle('hidden', $$('.view-tab', tabsWrap).length <= 1);
  }

  function mkCellNode(r, p, isPeek = false, rowLbl = r.row_code) {
    const cell = cellOf(r, p.id), raw = unwrap(cell?.raw_value || ''), lbl = isPeek ? p.name : `${p.name} for ${rowLbl}`, members = model.members || [];
    const isRO = !canEdit || p.read_only || isROType(p.type);
    const mkSel = (data, opts, cur) => el('select', { className: 'select-compact', 'aria-label': lbl, dataset: data }, opts.map(([v, txt]) => mkOpt(v, txt, cur === v)));
    const richBtn = (txt, cls = 'btn-ghost btn-xs db-rich-trigger') => mkBtn(cls, txt, { 'aria-label': `${txt[0] === '+' ? 'Add ' + txt.slice(2) : 'Edit'} ${lbl}`, dataset: { dbRichCell: r.page_id, propId: p.id, propType: p.type } });
    if (p.type === 'title') {
      return canEdit
        ? el('span', { className: 'db-cell-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-label': `Edit ${rowLbl} ${p.name}`, textContent: r.title, dataset: { rowPageId: r.page_id, propId: p.id, initialValue: r.title } })
        : mkAnchor('', r.href, r.title);
    }
    if (p.type === 'multi_select') {
      const tags = cell?.tags?.length ? cell.tags.map((t) => el('span', `db-tag${t.color ? ` db-tag-${t.color}` : ''}`, t.label)) : [el('span', 'row-prop-readonly', '—')];
      return !isRO ? el('button', { type: 'button', className: 'db-rich-btn', 'aria-label': cell?.tags?.length ? `${cell.tags.map((t) => t.label).join(' ')} — Edit ${lbl}` : `Edit ${lbl}`, dataset: { dbRichCell: r.page_id, propId: p.id, propType: 'multi_select' } }, tags) : el('div', 'db-tags', tags);
    }
    if (p.type === 'relation' || p.type === 'files') {
      const isF = p.type === 'files';
      const chips = isF
        ? (cell?.files || []).map((f) => f.href ? mkAnchor('db-file-chip', scopeUrl(f.href), f.name, true) : el('span', 'db-file-chip', f.name))
        : (cell?.links || []).map((l) => l.href ? mkAnchor('db-rel-chip', l.href, l.title) : el('span', 'db-rel-chip', l.title));
      return el('div', isF ? 'db-file-list' : 'db-rel-list', chips.length ? chips : (isRO ? el('span', 'row-prop-readonly', '—') : null), !isRO ? richBtn(chips.length ? '✎' : (isF ? '+ File' : '+ Link')) : null);
    }
    if (isLinkType(p.type)) {
      const href = linkHref(p.type, raw, cell);
      if (isRO) return href ? mkAnchor('db-link', href, cell?.display_text || raw, p.type === 'url') : el('span', 'task-due-cell', '—');
      return el('div', 'db-link-cell',
        el('input', { className: 'db-cell-input', type: p.type === 'url' ? 'url' : p.type, value: raw, placeholder: p.type === 'url' ? 'https://…' : '', 'aria-label': lbl, dataset: { rowPropInput: r.page_id, propId: p.id, propType: p.type, prevVal: raw } }),
        href ? mkAnchor('db-link', href, '↗', p.type === 'url', { 'aria-label': `Open ${lbl}` }) : null
      );
    }
    if (p.type === 'status' || p.type === 'select') {
      const cur = cellValFor(r, p), opts = (p.type === 'status' ? [] : [['', '—']]).concat(optLabels(p).map((o) => [o, o]));
      if (cur && !opts.some(([v]) => v === cur)) opts.push([cur, cur]);
      return !isRO ? mkSel({ rowSel: r.page_id, propId: p.id, propType: p.type, prevVal: cur }, opts, cur) : (cur ? renderPill(cur) : el('span', 'task-due-cell', '—'));
    }
    if (p.type === 'person') {
      const cur = raw || r.owner_id || '', mem = memberOf(cur);
      if (!isRO && members.length) return mkSel({ rowSel: r.page_id, propId: p.id, propType: 'person', prevVal: cur }, [['', '—'], ...members.map((m) => [m.id, m.name])], cur);
      const txt = cellValFor(r, p);
      return txt ? el('span', { className: `owner-mini ${avClass(mem?.color || r.owner_color)}`, title: txt, textContent: mem?.initials || txt[0].toUpperCase() }) : el('span', 'task-due-cell', '—');
    }
    if (p.type === 'checkbox') {
      const chk = !!(cell?.checked || raw === 'true');
      return !isRO ? el('input', { className: 'db-cell-check', type: 'checkbox', checked: chk, 'aria-label': lbl, dataset: { rowPropCheck: r.page_id, propId: p.id } }) : el('span', null, chk ? 'Yes' : 'No');
    }
    if (isRO) return cell?.has_bar ? mkBar(cell.bar_percent, el('span', 'db-bar-label', cell.display_text || raw || '0')) : el('span', 'row-prop-readonly', cell?.display_text || raw || '—');
    if (p.type === 'date') {
      const val = cell?.date_start || dateOnly(raw || (p.name.toLowerCase() === 'due' ? r.due_label : ''));
      return el('div', 'db-date-cell',
        el('input', { className: 'db-cell-input', type: 'date', value: val, 'aria-label': lbl, dataset: { rowPropInput: r.page_id, propId: p.id, propType: 'date', prevVal: val } }),
        cell?.date_end && cell.date_end !== val ? el('span', 'db-bar-label', `→ ${cell.date_end}`) : null,
        richBtn('↔', 'btn-ghost btn-xs db-rich-trigger')
      );
    }
    const inp = el('input', { className: 'db-cell-input', type: p.type === 'number' ? 'number' : 'text', ...(p.type === 'number' ? { step: 'any' } : {}), value: raw, 'aria-label': lbl, dataset: { rowPropInput: r.page_id, propId: p.id, propType: p.type, prevVal: raw } });
    return p.type === 'number' && (p.number_format === 'bar' || cell?.has_bar) ? mkBar(cell?.bar_percent, inp) : inp;
  }

  function renderView() {
    if (!container) return;
    syncToolbar();
    const rows = filteredSortedRows(), props = visProps(), lbls = rowLabels(rows);
    const finishRender = () => { ctrlInst?.syncFilterChips(); ctrlInst?.syncPager(); };

    if (st.activeKind !== 'table') {
      ensureViews().then((v) => v?.renderExtraView({
        activeKind: st.activeKind, model, canEdit, container, rows, getProps, visProps, rowById, cellOf, cellValFor, optLabels,
        getGroupProp, noFilters: !searchFilter && !st.savedFilters.length && !model.filter_group,
        renderPill, rowLabels, peekBtnFor, patchProp, syncRowCellCache, renderView, fail,
        persistViewOptions: (vo) => canEdit && model.active_view_id && ensureControls().then((c) => c?.persistView({ view_options: vo })),
        persistCoverProperty: (cp, vo) => canEdit && model.active_view_id && ensureControls().then((c) => c?.persistView(cp ? { cover_property_id: cp, view_options: vo } : { clear_cover_property: true, view_options: vo })),
      }));
      return finishRender();
    }

    clearChildren(container);
    if (!rows.length) {
      container.append(el('div', 'empty-card', el('span', null, getRows().length ? 'No matching rows' : 'No rows yet.'), !getRows().length && canEdit ? mkBtn('btn-primary btn-xs', '+ New row', { dataset: { dbAddRow: '' } }) : null));
      return finishRender();
    }

    const tbody = el('tbody'), thBtn = (className, textContent, o) => el('button', { className, type: 'button', textContent, ...o });
    for (const r of rows) {
      const rl = lbls.get(r.page_id);
      tbody.append(el('tr', { dataset: { rowPageId: r.page_id } },
        el('td', 'task-id', mkAnchor('', r.href, r.row_code)),
        ...props.map((p) => el('td', p.type === 'title' ? 'task-title-cell' : null, mkCellNode(r, p, false, rl))),
        el('td', 'db-row-act', peekBtnFor(r, rl), canEdit ? mkBtn('btn-ghost btn-xs', '×', { title: 'Delete row', 'aria-label': `Delete ${rl}`, dataset: { dbDelRow: r.page_id } }) : null)
      ));
    }
    const aggs = model.aggregations || {}, sAggs = model.saved_aggregations || {};
    const tfoot = (canEdit || Object.keys(aggs).length) ? el('tfoot', null, el('tr', 'db-agg-row',
      el('th', { scope: 'row' }, 'Summary'),
      ...props.map((p) => {
        const a = aggs[p.id], fn = a?.fn || sAggs[p.id] || 'none';
        const txt = a?.display ? (fn && fn !== 'none' ? `${fn.replace('_', ' ')}: ${a.display}` : a.display) : (canEdit ? 'Calculate' : '');
        return el('td', null, canEdit ? mkBtn('btn-ghost btn-xs db-agg-btn', txt, { 'aria-label': `${txt} (${p.name})`, dataset: { dbAgg: p.id } }) : (txt ? el('span', null, txt) : null));
      }),
      el('td')
    )) : null;

    container.append(el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Database table' },
      el('table', 'db-table',
        el('caption', 'sr-only', dbLabel()),
        el('thead', null, el('tr', null,
          el('th', null, thBtn('db-th-btn', 'ID', { dataset: { dbSortCol: 'id' } })),
          ...props.map((p) => el('th', null, el('span', 'db-th-inner',
            thBtn('db-th-btn', p.name, { dataset: { dbSortCol: p.id } }),
            canEdit ? thBtn('db-th-del', '✎', { title: `Edit ${p.name}`, 'aria-label': `Edit property ${p.name}`, dataset: { dbEditProp: p.id } }) : null,
            canEdit && p.type !== 'title' ? thBtn('db-th-del', '×', { title: `Delete ${p.name}`, 'aria-label': `Delete property ${p.name}`, dataset: { dbDelProp: p.id, propName: p.name } }) : null
          ))),
          el('th', 'db-row-act', canEdit ? mkBtn('btn-ghost btn-xs', '+', { title: 'Add property', 'aria-label': 'Add property column', dataset: { dbToggleProp: '' } }) : null)
        )),
        tbody, tfoot
      )
    ));
    finishRender();
  }

  function syncRowCellCache(rowPageId, values, res) {
    const row = rowById(rowPageId);
    if (!row) return;
    row.cells = row.cells || [];
    const srvMap = res?.row?.values || {};
    for (const item of values) {
      let cell = cellOf(row, item.property_id);
      if (!cell) { cell = { property_id: item.property_id, version: 0 }; row.cells.push(cell); }
      const srv = srvMap[item.property_id], prop = getProps().find((x) => x.id === item.property_id);
      cell.version = srv?.version ?? ((cell.version || 0) + 1);
      if (srv) {
        const rv = srv.raw_value ?? srv.value ?? '';
        cell.raw_value = rv;
        cell.display_text = srv.display ?? (item.value == null ? '' : typeof item.value === 'string' ? item.value : rv);
        if (srv.links !== undefined) cell.links = srv.links;
      }
      else if (typeof item.value === 'boolean') { cell.checked = item.value; cell.raw_value = String(item.value); cell.display_text = item.value ? 'Yes' : 'No'; }
      else { cell.raw_value = item.value == null ? '' : (typeof item.value === 'string' ? item.value : JSON.stringify(item.value)); cell.display_text = typeof item.value === 'string' ? item.value : cell.raw_value; }
      if (ctrlInst?.hydrateCell) ctrlInst.hydrateCell(cell, prop);
      else if (prop?.type === 'checkbox') cell.checked = cell.raw_value === 'true';
    }
  }

  async function patchProp(rowId, propId, value, onRollback) {
    const row = rowById(rowId), existing = cellOf(row, propId);
    const values = [{ property_id: propId, value, expected_version: existing?.version }];
    try {
      const res = await patch(`/api/v1/rows/${enc(rowId)}/values`, { values });
      syncRowCellCache(rowId, values, res);
      showToast('Updated row');
    } catch (err) {
      onRollback?.();
      showToast(err instanceof ApiError && err.status === 409 ? 'Row changed — reload.' : errMsg(err, 'Update failed'));
    }
    return row;
  }

  const exitDatabaseBlock = (dir) => { const b = section.closest?.('[data-block-id]'); if (b) emit('metis:db-exit', { blockId: b.dataset.blockId, dir }); };
  const applySortPersist = () => {
    if (!canEdit || !model.active_view_id) return;
    const sorts = st.activeSort === 'id' ? [] : [{ property_id: st.activeSort, dir: st.sortDir }];
    st.savedSorts = sorts;
    ensureControls().then((c) => c?.persistView({ sorts }, Boolean(model.has_more)));
  };

  const CTRL_BTNS = [
    ['[data-db-multi-sort]', 'openSortPopover', 1], ['[data-db-templates]', 'openTemplatesMenu', 1],
    ['[data-db-csv-export]', 'exportCSV'], ['[data-db-csv-import]', 'openCSVImportModal'],
    ['[data-db-toggle-prop]', 'toggleSchemaBar'], ['[data-db-filter-rules]', 'toggleFilterBar'],
    ['[data-db-load-more]', 'loadMoreRows'], ['[data-db-rename-view]', 'renameView'],
    ['[data-db-del-view]', 'deleteView'], ['[data-db-add-view]', 'addView'],
  ];

  section.addEventListener('click', async (e) => {
    const richBtn = hit(e, '[data-db-rich-cell]');
    if (richBtn && canEdit) return ensureControls().then((c) => c?.openRichCellPopover(richBtn, richBtn.dataset.dbRichCell, richBtn.dataset.propId));
    const aggBtn = hit(e, '[data-db-agg]');
    if (aggBtn && canEdit) { const p = getProps().find((x) => x.id === aggBtn.dataset.dbAgg); if (p) return ensureControls().then((c) => c?.openAggPicker(aggBtn, p)); }
    for (const [sel, fn, passEl] of CTRL_BTNS) {
      const h = hit(e, sel);
      if (h) return ensureControls().then((c) => c?.[fn](passEl ? h : undefined));
    }
    const editProp = hit(e, '[data-db-edit-prop]');
    if (editProp && canEdit) { const p = getProps().find((x) => x.id === editProp.dataset.dbEditProp); if (p) return ensureControls().then((c) => c?.openSchemaBar(p)); }
    const delProp = hit(e, '[data-db-del-prop]');
    if (delProp && canEdit) return ensureControls().then((c) => c?.deleteProp(delProp.dataset.dbDelProp, delProp.dataset.propName));
    const delRow = hit(e, '[data-db-del-row]');
    if (delRow && canEdit) {
      const rid = delRow.dataset.dbDelRow;
      return del(`/api/v1/pages/${enc(rid)}`).then(() => { model.rows = (model.rows || []).filter((r) => r.page_id !== rid); renderView(); showToast('Deleted row'); }).catch(fail);
    }
    const peekBtn = hit(e, '[data-db-peek]');
    if (peekBtn) return ensureControls().then((c) => c?.openRowPeek(peekBtn.dataset.dbPeek));
    if (hit(e, '[data-db-cols]') && colsPop) return ensureControls().then((c) => { c?.renderColsMenu(); colsPop.classList.toggle('hidden'); });
    const sortCol = hit(e, '[data-db-sort-col]');
    if (sortCol) { const colId = sortCol.dataset.dbSortCol; st.sortDir = st.activeSort === colId && st.sortDir === 'asc' ? 'desc' : 'asc'; st.activeSort = colId; renderView(); applySortPersist(); return; }
    const tab = hit(e, '.view-tab[data-db-view-kind]');
    if (tab) {
      e.preventDefault();
      st.activeKind = tab.dataset.dbViewKind || 'table';
      const viewId = tab.dataset.dbViewId || '', b = section.closest?.('[data-block-id]');
      if (viewId) model.active_view_id = viewId;
      setTabActive($$('.view-tab[data-db-view-kind]', section), tab);
      if (tab.href && !b) try { history.replaceState(null, '', tab.href); } catch {}
      if (viewId && model.collection_id) { try { const c = await ensureControls(); await c?.refreshRowsFromServer(viewId); } catch {} }
      renderView();
      if (b && viewId) emit('metis:db-view-change', { blockId: b.dataset.blockId, viewId });
      return;
    }
    if (hit(e, '[data-db-filter]')) { st.activeFilter = FILTER_CYCLE[(FILTER_CYCLE.indexOf(st.activeFilter) + 1) % 3]; renderView(); return; }
    if (hit(e, '[data-db-sort]')) {
      const cycle = ['id', ...getProps().filter((p) => p.type !== 'title').map((p) => p.id)];
      const curIdx = cycle.findIndex((id) => id === st.activeSort || getProps().find((p) => p.id === id)?.name.toLowerCase() === st.activeSort);
      st.activeSort = cycle[(curIdx + 1) % cycle.length]; st.sortDir = 'asc'; renderView(); applySortPersist(); return;
    }
    if (hit(e, '[data-db-add-row]') && canEdit) {
      try {
        const res = await post(`/api/v1/collections/${enc(model.collection_id)}/rows`, { title: 'Untitled' });
        if (res?.row) {
          const cells = Object.entries(res.row.values || {}).map(([pid, cv]) => ({ property_id: pid, raw_value: cv.value || '', version: cv.version || 1 }));
          const sp = getStatusProp();
          model.rows = model.rows || [];
          model.rows.push({ page_id: res.row.page_id, row_code: res.row.row_code || 'NEW', title: res.row.title || 'Untitled', href: scopeUrl(res.row.href || `/w/${enc(model.workspace_slug || '')}/p/${enc(res.row.page_id)}`), status: sp ? (optLabels(sp)[0] || 'To Do') : '', status_class: 'st-todo', cells, version: 1 });
          renderView();
          const created = $(`[data-row-page-id="${CSS.escape(res.row.page_id)}"] .db-cell-editable`, container);
          if (created) selectAllText(created);
          showToast(`Added ${res.row.row_code || 'row'}`);
        }
      } catch (err) { fail(err); }
    }
  });

  section.addEventListener('keydown', (e) => {
    const cell = hit(e, '.db-cell-editable');
    if (cell) {
      const cells = $$('.db-cell-editable', container), idx = cells.indexOf(cell);
      if (e.key === 'Enter') { e.preventDefault(); const next = cells[idx + 1] || $('[data-db-add-row]', section); next ? focusElement(next) : cell.blur(); }
      else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); const d = e.key === 'ArrowUp' ? -1 : 1; cells[idx + d] ? focusElement(cells[idx + d]) : exitDatabaseBlock(d); }
      else if (e.key === 'Escape') { e.preventDefault(); cell.textContent !== (cell.dataset.initialValue || '') ? (cell.textContent = cell.dataset.initialValue || '') : exitDatabaseBlock(1); }
      return;
    }
    const inp = hit(e, '[data-row-prop-input]');
    if (inp && (e.key === 'Enter' || e.key === 'Escape')) { e.preventDefault(); if (e.key === 'Escape') inp.value = inp.dataset.prevVal || ''; inp.blur(); }
  });

  function handleEditFocusOut(e, syncBack = false) {
    const inp = hit(e, '[data-row-prop-input]');
    if (inp && canEdit) {
      const prev = inp.dataset.prevVal || '', raw = inp.value, pt = inp.dataset.propType;
      if (raw === prev) return;
      inp.dataset.prevVal = raw;
      patchProp(inp.dataset.rowPropInput, inp.dataset.propId, pt === 'number' ? (raw === '' ? null : +raw) : (raw || null), () => { inp.value = inp.dataset.prevVal = prev; })
        .then(() => {
          if (syncBack) return renderView();
          if (pt === 'number' || isLinkType(pt)) ensureControls().then((c) => c?.syncInlineCell(inp, raw));
        });
      return;
    }
    const cell = hit(e, '.db-cell-editable');
    if (!cell || !canEdit) return;
    const nextVal = (cell.textContent || '').trim() || 'Untitled', prevVal = cell.dataset.initialValue || '';
    cell.textContent = nextVal;
    if (nextVal === prevVal) return;
    const rowId = cell.dataset.rowPageId, propId = cell.dataset.propId || getProps().find((p) => p.type === 'title')?.id;
    if (!rowId || !propId) return;
    cell.dataset.initialValue = nextVal;
    const row = rowById(rowId);
    if (row) row.title = nextVal;
    patchProp(rowId, propId, nextVal, () => { cell.textContent = cell.dataset.initialValue = prevVal; if (row) row.title = prevVal; }).then(() => { if (syncBack) renderView(); });
  }

  function handleEditChange(e, syncBack = false) {
    const chk = hit(e, '[data-row-prop-check]');
    if (chk && canEdit) { const next = chk.checked; patchProp(chk.dataset.rowPropCheck, chk.dataset.propId, next, () => { chk.checked = !next; }).then(() => { if (syncBack) renderView(); }); return; }
    const sel = hit(e, '[data-row-sel],[data-row-status-select]');
    if (!sel || !canEdit) return;
    const rid = sel.dataset.rowSel || sel.dataset.rowStatusSelect, pt = sel.dataset.propType || 'status', pid = sel.dataset.propId || (pt === 'status' ? getStatusProp()?.id : '');
    if (!rid || !pid) return;
    const prev = sel.dataset.prevVal ?? sel.dataset.currentStatus ?? '', next = sel.value, row = rowById(rid);
    sel.dataset.prevVal = sel.dataset.currentStatus = next;
    const apply = (v) => {
      if (!row) return;
      if (pt === 'person') { const m = memberOf(v); Object.assign(row, { owner_id: v, owner_name: m?.name || '', owner_initials: m?.initials || '', owner_color: m ? avClass(m.color) : '' }); }
      else if (pt === 'status') Object.assign(row, { status: v, status_class: statusClassFor(v) });
    };
    apply(next);
    patchProp(rid, pid, pt === 'status' ? next : (next || null), () => { sel.value = sel.dataset.prevVal = sel.dataset.currentStatus = prev; apply(prev); }).then(() => { if (syncBack) renderView(); });
  }

  section.addEventListener('focusout', (e) => handleEditFocusOut(e));
  section.addEventListener('change', (e) => handleEditChange(e));

  renderView();
  if (st.savedFilters.length > 0 || model.filter_group || model.has_more || st.savedSorts.length > 1) ensureControls();
}

function initRowPropertiesIsland(sec) {
  if (!sec || sec.dataset.rpMounted === '1' || sec.dataset.canEdit !== 'true' || !sec.dataset.rowPageId) return;
  sec.dataset.rpMounted = '1';
  const rowPageId = sec.dataset.rowPageId, snapVal = (c) => (c.type === 'checkbox' ? c.checked : c.value);
  for (const c of $$('input,select', sec)) c.dataset.prevVal = snapVal(c);
  async function commitWrap(wrap, ctrl, valOverride, revert) {
    const pid = wrap.dataset.propId, pt = wrap.dataset.propType, ver = Number(wrap.dataset.propVersion || 0);
    const prev = ctrl?.dataset.prevVal ?? '', cur = ctrl ? String(snapVal(ctrl)) : '';
    if (ctrl && valOverride === undefined && cur === prev) return;
    const val = valOverride !== undefined ? valOverride : (pt === 'checkbox' ? ctrl.checked : pt === 'number' ? (ctrl.value === '' ? null : Number(ctrl.value)) : (ctrl.value || null));
    try {
      const res = await patch(`/api/v1/rows/${enc(rowPageId)}/values`, { values: [{ property_id: pid, value: val, expected_version: ver || undefined }] });
      wrap.dataset.propVersion = res?.row?.values?.[pid]?.version ?? ver + 1;
      if (ctrl) ctrl.dataset.prevVal = cur;
      $('.row-conflict-banner', sec)?.remove();
      showToast('Saved property');
    } catch (err) {
      if (revert) revert();
      else if (ctrl) { if (pt === 'checkbox') ctrl.checked = prev === 'true'; else ctrl.value = prev; }
      if (err?.status === 409) {
        const b = $('.row-conflict-banner', sec) || sec.prepend(el('div', { className: 'editor-status-banner row-conflict-banner', role: 'alert' })) || $('.row-conflict-banner', sec);
        if (b) { clearChildren(b); b.append(el('span', null, 'Property changed elsewhere — reload.'), mkBtn('btn-xs', 'Reload', { onClick: () => location.reload() })); }
      } else fail(err);
    }
  }
  if ($('[data-prop-type="files"],[data-prop-type="relation"],[data-prop-type="multi_select"],[data-prop-type="date"]', sec)) {
    import('/static/blocks/dbview/controls.js').then((m) => m.default?.mountRowProps?.(sec, commitWrap, fail)).catch(() => {});
  }
  sec.addEventListener('change', (e) => { const w = hit(e, '[data-prop-id]'); if (w && !['multi_select', 'date'].includes(w.dataset.propType) && (e.target.tagName === 'SELECT' || e.target.type === 'checkbox')) commitWrap(w, e.target); });
  sec.addEventListener('focusout', (e) => { const w = hit(e, '[data-prop-id]'); if (w && e.target.tagName === 'INPUT' && e.target.type !== 'checkbox' && e.target.type !== 'date') commitWrap(w, e.target); });
  sec.addEventListener('submit', (e) => e.preventDefault());
}

export function mountDBView() {
  for (const sec of $$('[data-island="dbview"]')) initDatabaseIsland(sec);
  for (const rp of $$('[data-island="row-properties"]')) initRowPropertiesIsland(rp);
  const nav = (window.__metisNav ??= {});
  nav.dbview ??= mountDBView;
}

mountDBView();
export default mountDBView;
