// D3 General-Purpose Database & S10 Row Properties Island (<= 9 KiB gzip, zero innerHTML).

import { ApiError, del, errMsg, get, patch, post, scopeUrl } from '../js/api.js';
import { $, $$, btn as mkBtn, clearChildren, el, emit, enc, focusElement, hit, selectAllText, setCE, setTabActive } from '../js/dom.js';
import { showToast } from '../js/toast.js';

const FILTER_CYCLE = ['all', 'active', 'done'];
const avClass = (c) => { const k = (c || '').trim().toLowerCase(); return /^av-[lehm]$/.test(k) ? k : { slate: 'av-e', blue: 'av-e', '#5e6b8a': 'av-e', '#5b6068': 'av-e', sage: 'av-h', green: 'av-h', '#4b755f': 'av-h', plum: 'av-m', purple: 'av-m', '#8b5e73': 'av-m' }[k] || 'av-l'; };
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

function initDatabaseIsland(section) {
  if (section.dataset.dbMounted === '1') return;
  section.dataset.dbMounted = '1';
  let model;
  try { model = JSON.parse($('.db-bootstrap', section)?.textContent || ''); } catch { return; }

  const canEdit = section.dataset.canEdit === 'true' && model.can_edit !== false;
  let activeKind = model.active_kind || 'table', activeFilter = model.active_filter || 'all', activeSort = model.active_sort || 'id';
  let sortDir = model.active_sort_dir === 'desc' ? 'desc' : 'asc', searchFilter = '', filterCol = '', groupById = model.group_by_property_id || '', editingPropId = '', dragRowId = null;
  let savedFilters = Array.isArray(model.saved_filters) ? model.saved_filters : [];
  let savedSorts = Array.isArray(model.saved_sorts) ? model.saved_sorts : [];
  if ((!model.active_sort || model.active_sort === 'id') && savedSorts.length && savedSorts[0].property_id) {
    activeSort = savedSorts[0].property_id;
    sortDir = savedSorts[0].dir === 'desc' ? 'desc' : 'asc';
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
  const getGroupProp = () => { const g = getGroupables(); return (groupById && g.find((p) => p.id === groupById)) || getStatusProp() || g[0] || null; };
  const optLabels = (p) => (p?.options || []).map((o) => o.label || o.name || o.id);
  const clearDrag = () => $$('.board-col.is-drag-over', section).forEach((c) => c.classList.remove('is-drag-over'));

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

  let filterColSel = null, groupSel = null, colsPop = null, delViewBtn = null, ctrlInst = null, ctrlPromise = null;
  const ensureControls = () => {
    if (ctrlInst) return Promise.resolve(ctrlInst);
    if (!ctrlPromise) {
      ctrlPromise = import('/static/blocks/dbview/controls.js').then((m) => {
        ctrlInst = m.default.initDBControls({
          section, model, canEdit, container, tools, tabsWrap, colsPop, filterBtn, sortBtn, fail, hiddenCols,
          syncHiddenFromList, getProps, getRows, visProps, rowById, cellOf, optLabels, mkCellNode,
          handleEditFocusOut, handleEditChange, renderView,
          getState: () => ({ activeKind, activeFilter, activeSort, sortDir, filterCol, groupById, savedFilters, savedSorts, editingPropId }),
          setState: (p) => {
            if ('activeKind' in p) activeKind = p.activeKind;
            if ('activeFilter' in p) activeFilter = p.activeFilter;
            if ('activeSort' in p) activeSort = p.activeSort;
            if ('sortDir' in p) sortDir = p.sortDir;
            if ('filterCol' in p) filterCol = p.filterCol;
            if ('groupById' in p) groupById = p.groupById;
            if ('savedFilters' in p) savedFilters = p.savedFilters;
            if ('savedSorts' in p) savedSorts = p.savedSorts;
            if ('editingPropId' in p) editingPropId = p.editingPropId;
          },
        });
        return ctrlInst;
      }).catch((err) => { ctrlPromise = null; fail(err); return null; });
    }
    return ctrlPromise;
  };

  if (tools) {
    filterColSel = el('select', { className: 'select-compact db-filter-col', 'aria-label': 'Filter column', onChange: (e) => { filterCol = e.target.value; renderView(); } });
    groupSel = el('select', {
      className: 'select-compact db-group-sel hidden',
      'aria-label': 'Group board by',
      onChange: (e) => {
        groupById = e.target.value;
        renderView();
        if (canEdit && model.active_view_id) ensureControls().then((c) => c?.persistView(groupById ? { group_by_property_id: groupById } : { clear_group_by: true }));
      },
    });
    colsPop = el('div', { className: 'db-cols-pop hidden', role: 'menu', 'aria-label': 'Visible columns' });
    const colsWrap = el('span', 'db-cols-wrap', mkBtn('btn-ghost btn-xs', 'Cols', { title: 'Toggle columns', dataset: { dbCols: '' } }), colsPop);
    tools.insertBefore(filterColSel, filterBtn || tools.firstChild);
    tools.insertBefore(el('input', { className: 'input-compact db-search-inp', type: 'search', placeholder: 'Filter…', 'aria-label': 'Filter rows', onInput: (e) => { searchFilter = (e.target.value || '').trim().toLowerCase(); renderView(); } }), filterBtn || tools.firstChild);
    if (canEdit) tools.insertBefore(mkBtn('btn-ghost btn-xs', '+ Rule', { title: 'Add saved filter rule', dataset: { dbFilterRules: '' } }), sortBtn || tools.firstChild);
    tools.insertBefore(groupSel, sortBtn || tools.firstChild);
    tools.insertBefore(colsWrap, $('[data-db-add-row]', tools));
  }
  if (canEdit && tools) tools.insertBefore(mkBtn('btn-ghost btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }), $('[data-db-add-row]', tools));
  if (canEdit && tabsWrap) {
    delViewBtn = mkBtn('btn-ghost btn-xs', '×', { title: 'Delete active view', 'aria-label': 'Delete active view', dataset: { dbDelView: '' } });
    tabsWrap.after(mkBtn('btn-ghost btn-xs db-add-view-btn', '+ View', { dataset: { dbAddView: '' } }), mkBtn('btn-ghost btn-xs', '✎', { title: 'Rename active view', 'aria-label': 'Rename active view', dataset: { dbRenameView: '' } }), delViewBtn);
  }

  function cellValFor(row, prop) {
    if (!prop) return '';
    if (prop.type === 'title') return row.title || '';
    const c = cellOf(row, prop.id);
    if (prop.type === 'status') return c?.display_text || row.status || '';
    if (prop.type === 'person') {
      const id = unwrap(c?.raw_value || '') || row.owner_id || '';
      return memberOf(id)?.name || c?.display_text || row.owner_name || '';
    }
    if (prop.type === 'checkbox') return c?.checked || unwrap(c?.raw_value) === 'true' ? 'Yes' : '';
    return c?.display_text || unwrap(c?.raw_value || '');
  }

  function renderMetaNode(row, prop) {
    const val = cellValFor(row, prop);
    if (!val) return null;
    if (prop.type === 'status' || prop.type === 'select') return renderPill(val);
    if (prop.type === 'checkbox') return el('span', 'db-meta-pill', `✓ ${prop.name}`);
    if (prop.type === 'person') {
      const mem = memberOf(unwrap(cellOf(row, prop.id)?.raw_value || '') || row.owner_id || '');
      return el('span', { className: `owner-mini ${avClass(mem?.color || row.owner_color)}`, title: val, textContent: mem?.initials || val[0].toUpperCase() });
    }
    return el('span', 'db-meta-pill', prop.type === 'date' ? dateOnly(val) : val);
  }

  function filteredSortedRows() {
    let list = getRows().slice();
    const sp = getStatusProp(), props = getProps();
    for (const rule of savedFilters) {
      const fp = props.find((p) => p.id === rule.property_id);
      if (!fp) continue;
      const target = String(rule.value || '').trim().toLowerCase();
      list = list.filter((r) => {
        const disp = cellValFor(r, fp).toLowerCase(), raw = unwrap(cellOf(r, fp.id)?.raw_value || '').toLowerCase();
        if (rule.op === 'neq') return disp !== target && raw !== target;
        if (rule.op === 'contains') return disp.includes(target) || raw.includes(target);
        return disp === target || raw === target;
      });
    }
    if (sp && activeFilter === 'active') list = list.filter((r) => cellValFor(r, sp) !== 'Done');
    else if (sp && activeFilter === 'done') list = list.filter((r) => cellValFor(r, sp) === 'Done');
    if (searchFilter) {
      const fp = filterCol ? props.find((p) => p.id === filterCol) : null;
      list = list.filter((r) => (fp ? cellValFor(r, fp) : `${r.row_code || ''} ${r.title || ''} ${props.map((p) => cellValFor(r, p)).join(' ')}`).toLowerCase().includes(searchFilter));
    }
    const dirMul = sortDir === 'desc' ? -1 : 1, p = props.find((x) => x.id === activeSort || x.name.toLowerCase() === activeSort);
    const rank = (v) => { const o = p.options || [], i = o.findIndex((x) => (x.id || '').toLowerCase() === v || (x.label || '').toLowerCase() === v); return i < 0 ? o.length + 1 : i; };
    return list.sort((a, b) => {
      if (activeSort === 'id' || !p) return (rowNumOf(a.row_code) - rowNumOf(b.row_code) || (a.row_code || '').localeCompare(b.row_code || '')) * dirMul;
      const va = cellValFor(a, p), vb = cellValFor(b, p);
      if (!va || !vb) return !va && !vb ? rowNumOf(a.row_code) - rowNumOf(b.row_code) : va ? -1 : 1;
      const cmp = p.type === 'status' ? rank(va.toLowerCase()) - rank(vb.toLowerCase()) : p.type === 'number' ? (Number(va) || 0) - (Number(vb) || 0) : va.localeCompare(vb);
      return cmp * dirMul || rowNumOf(a.row_code) - rowNumOf(b.row_code);
    });
  }

  function syncToolbar() {
    const props = getProps(), sp = getStatusProp(), groupables = getGroupables();
    if (filterBtn) { filterBtn.classList.toggle('hidden', !sp); filterBtn.textContent = `Filter: ${activeFilter === 'active' ? 'Active' : activeFilter === 'done' ? 'Done' : 'All'}`; }
    if (filterColSel) { clearChildren(filterColSel); filterColSel.append(mkOpt('', 'All fields', !filterCol), ...props.map((p) => mkOpt(p.id, p.name, filterCol === p.id))); }
    if (groupSel) {
      const show = activeKind === 'board' && groupables.length > 1;
      groupSel.classList.toggle('hidden', !show);
      if (show) { const cur = getGroupProp()?.id || ''; clearChildren(groupSel); groupSel.append(...groupables.map((p) => mkOpt(p.id, `Group: ${p.name}`, cur === p.id))); }
    }
    if (sortBtn) { const p = props.find((x) => x.id === activeSort || x.name.toLowerCase() === activeSort); sortBtn.textContent = `Sort: ${p ? p.name : 'ID'} ${sortDir === 'desc' ? '↓' : '↑'}`; }
    if (delViewBtn && tabsWrap) delViewBtn.classList.toggle('hidden', $$('.view-tab', tabsWrap).length <= 1);
  }

  function mkCellNode(r, p, isPeek = false, rowLbl = r.row_code) {
    const cell = cellOf(r, p.id), raw = unwrap(cell?.raw_value || ''), lbl = isPeek ? p.name : `${p.name} for ${rowLbl}`, members = model.members || [];
    const mkSel = (data, opts, cur) => el('select', { className: 'select-compact', 'aria-label': lbl, dataset: data }, opts.map(([v, txt]) => mkOpt(v, txt, cur === v)));
    if (p.type === 'title') {
      return canEdit
        ? el('span', { className: 'db-cell-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-label': `Edit ${rowLbl} ${p.name}`, textContent: r.title, dataset: { rowPageId: r.page_id, propId: p.id, initialValue: r.title } })
        : el('a', { href: r.href, textContent: r.title });
    }
    if (p.type === 'status' || p.type === 'select') {
      const cur = cellValFor(r, p), opts = (p.type === 'status' ? [] : [['', '—']]).concat(optLabels(p).map((o) => [o, o]));
      if (cur && !opts.some(([v]) => v === cur)) opts.push([cur, cur]);
      return canEdit ? mkSel({ rowSel: r.page_id, propId: p.id, propType: p.type, prevVal: cur }, opts, cur) : (cur ? renderPill(cur) : el('span', 'task-due-cell', '—'));
    }
    if (p.type === 'person') {
      const cur = raw || r.owner_id || '';
      return canEdit && members.length ? mkSel({ rowSel: r.page_id, propId: p.id, propType: 'person', prevVal: cur }, [['', '—'], ...members.map((m) => [m.id, m.name])], cur) : (renderMetaNode(r, p) || el('span', 'task-due-cell', '—'));
    }
    if (p.type === 'checkbox') {
      const chk = !!(cell?.checked || raw === 'true');
      return canEdit ? el('input', { className: 'db-cell-check', type: 'checkbox', checked: chk, 'aria-label': lbl, dataset: { rowPropCheck: r.page_id, propId: p.id } }) : el('span', null, chk ? 'Yes' : 'No');
    }
    const val = p.type === 'date' ? dateOnly(raw || (p.name.toLowerCase() === 'due' ? r.due_label : '')) : raw;
    return canEdit
      ? el('input', { className: 'db-cell-input', type: p.type === 'number' ? 'number' : (p.type === 'date' ? 'date' : 'text'), value: val, 'aria-label': lbl, dataset: { rowPropInput: r.page_id, propId: p.id, propType: p.type, prevVal: val } })
      : el('span', 'task-due-cell', cell?.display_text || val || '—');
  }

  function renderView() {
    if (!container) return;
    clearChildren(container);
    syncToolbar();
    const rows = filteredSortedRows(), props = visProps(), lbls = rowLabels(rows);
    const finishRender = () => { ctrlInst?.syncFilterChips(); ctrlInst?.syncPager(); };

    if (activeKind === 'board') {
      const gp = getGroupProp();
      if (!gp) {
        container.append(el('div', 'empty-card', el('span', null, 'Add a Select or Status property for Board view.'), canEdit ? mkBtn('btn-primary btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }) : null));
        return finishRender();
      }
      const labels = optLabels(gp), colKeys = [...labels];
      if (rows.some((r) => { const v = cellValFor(r, gp); return !v || !labels.includes(v); })) colKeys.push('');
      const board = el('div', 'db-board'), cardProps = props.filter((p) => p.type !== 'title' && p.id !== gp.id);
      colKeys.forEach((key, ci) => {
        const items = rows.filter((r) => { const v = cellValFor(r, gp); return key === '' ? (!v || !labels.includes(v)) : v === key; });
        const cnt = !searchFilter && !savedFilters.length && model.board_counts && (model.total_count || 0) > (model.rows || []).length && key in model.board_counts ? model.board_counts[key] : items.length;
        const colEl = el('div', { className: 'board-col', dataset: { boardStatus: key } }, el('div', 'board-col-header', renderPill(key), el('span', 'board-count', String(cnt))));
        if (!items.length) colEl.append(el('div', 'board-empty', 'No items'));
        else for (const r of items) {
          const rl = lbls.get(r.page_id);
          const mv = canEdit ? el('span', 'board-card-move',
            ci > 0 ? mkBtn('btn-ghost board-move-btn', '←', { 'aria-label': `Move ${rl} to ${colKeys[ci - 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci - 1] } }) : null,
            ci < colKeys.length - 1 ? mkBtn('btn-ghost board-move-btn', '→', { 'aria-label': `Move ${rl} to ${colKeys[ci + 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci + 1] } }) : null
          ) : null;
          colEl.append(el('article', { className: 'board-card', draggable: canEdit ? 'true' : null, dataset: { rowPageId: r.page_id } },
            el('a', { className: 'board-card-title', href: r.href, textContent: r.title }),
            el('div', 'board-card-foot', el('span', 'task-id', r.row_code), el('span', 'board-card-meta', peekBtnFor(r, rl, 'btn-ghost board-move-btn'), mv, ...cardProps.map((p) => renderMetaNode(r, p)).filter(Boolean).slice(0, 3)))
          ));
        }
        board.append(colEl);
      });
      container.append(board);
      return finishRender();
    }

    const emptyMsg = getRows().length ? 'No matching rows' : 'No rows yet.';
    if (activeKind === 'list') {
      if (!rows.length) { container.append(el('div', 'empty-card', emptyMsg)); return finishRender(); }
      const metaProps = props.filter((p) => p.type !== 'title');
      container.append(el('div', 'db-list', rows.map((r) => el('div', { className: 'db-list-row', dataset: { rowPageId: r.page_id } },
        el('div', 'db-list-left', el('span', 'task-id', r.row_code), el('a', { className: 'task-title-cell', href: r.href, textContent: r.title })),
        el('div', 'db-list-right', peekBtnFor(r, lbls.get(r.page_id)), ...metaProps.map((p) => renderMetaNode(r, p)).filter(Boolean))
      ))));
      return finishRender();
    }

    if (!rows.length) {
      container.append(el('div', 'empty-card', el('span', null, emptyMsg), !getRows().length && canEdit ? mkBtn('btn-primary btn-xs', '+ New row', { dataset: { dbAddRow: '' } }) : null));
      return finishRender();
    }

    const tbody = el('tbody'), thBtn = (className, textContent, o) => el('button', { className, type: 'button', textContent, ...o });
    for (const r of rows) {
      const rl = lbls.get(r.page_id);
      const cells = props.map((p) => el('td', p.type === 'title' ? 'task-title-cell' : null, mkCellNode(r, p, false, rl)));
      const actCell = el('td', 'db-row-act',
        peekBtnFor(r, rl),
        canEdit ? mkBtn('btn-ghost btn-xs', '×', { title: 'Delete row', 'aria-label': `Delete ${rl}`, dataset: { dbDelRow: r.page_id } }) : null
      );
      tbody.append(el('tr', { dataset: { rowPageId: r.page_id } }, el('td', 'task-id', el('a', { href: r.href, textContent: r.row_code })), ...cells, actCell));
    }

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
        tbody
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
      const srv = srvMap[item.property_id];
      cell.version = srv?.version ?? ((cell.version || 0) + 1);
      if (typeof item.value === 'boolean') { cell.checked = item.value; cell.raw_value = String(item.value); cell.display_text = item.value ? 'Yes' : 'No'; }
      else { cell.raw_value = item.value == null ? '' : String(item.value); cell.display_text = cell.raw_value; }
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

  function moveBoardRow(rowId, nextVal) {
    const row = rowById(rowId), gp = getGroupProp();
    if (!row || !gp) return;
    const prevVal = cellValFor(row, gp);
    if (prevVal === nextVal) return;
    const setLocal = (v) => {
      row.cells = row.cells || [];
      let c = row.cells.find((x) => x.property_id === gp.id);
      if (!c) { c = { property_id: gp.id, version: 0 }; row.cells.push(c); }
      c.raw_value = c.display_text = v || '';
      if (gp.type === 'status') { row.status = v; row.status_class = statusClassFor(v); }
    };
    const bumpCounts = (from, to) => {
      if (!model.board_counts) return;
      if (from in model.board_counts) model.board_counts[from] = Math.max(0, model.board_counts[from] - 1);
      if (to in model.board_counts) model.board_counts[to] = (model.board_counts[to] || 0) + 1;
    };
    setLocal(nextVal);
    bumpCounts(prevVal, nextVal);
    renderView();
    patchProp(rowId, gp.id, nextVal || null, () => { setLocal(prevVal); bumpCounts(nextVal, prevVal); renderView(); });
  }

  const exitDatabaseBlock = (dir) => { const b = section.closest?.('[data-block-id]'); if (b) emit('metis:db-exit', { blockId: b.dataset.blockId, dir }); };
  const applySortPersist = () => {
    if (!canEdit || !model.active_view_id) return;
    const sorts = activeSort === 'id' ? [] : [{ property_id: activeSort, dir: sortDir }];
    savedSorts = sorts;
    ensureControls().then((c) => c?.persistView({ sorts }, Boolean(model.has_more)));
  };

  section.addEventListener('click', async (e) => {
    const moveBtn = hit(e, '[data-board-move]');
    if (moveBtn && canEdit) {
      const mid = moveBtn.dataset.boardMove, sel = `.board-card[data-row-page-id="${CSS.escape(mid)}"]`;
      moveBoardRow(mid, moveBtn.dataset.targetStatus);
      focusElement($(`${sel} [data-board-move], ${sel} a`, container));
      return;
    }
    if (hit(e, '[data-db-toggle-prop]')) return ensureControls().then((c) => c?.toggleSchemaBar());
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
    if (hit(e, '[data-db-filter-rules]')) return ensureControls().then((c) => c?.toggleFilterBar());
    if (hit(e, '[data-db-load-more]')) return ensureControls().then((c) => c?.loadMoreRows());
    if (hit(e, '[data-db-rename-view]')) return ensureControls().then((c) => c?.renameView());
    if (hit(e, '[data-db-del-view]')) return ensureControls().then((c) => c?.deleteView());
    if (hit(e, '[data-db-add-view]')) return ensureControls().then((c) => c?.addView());
    const sortCol = hit(e, '[data-db-sort-col]');
    if (sortCol) { const colId = sortCol.dataset.dbSortCol; sortDir = activeSort === colId && sortDir === 'asc' ? 'desc' : 'asc'; activeSort = colId; renderView(); applySortPersist(); return; }
    const tab = hit(e, '.view-tab[data-db-view-kind]');
    if (tab) {
      e.preventDefault();
      activeKind = tab.dataset.dbViewKind || 'table';
      const viewId = tab.dataset.dbViewId || '', b = section.closest?.('[data-block-id]');
      if (viewId) model.active_view_id = viewId;
      setTabActive($$('.view-tab[data-db-view-kind]', section), tab);
      if (tab.href && !b) try { history.replaceState(null, '', tab.href); } catch {}
      if (viewId && model.collection_id) {
        try {
          const c = await ensureControls();
          await c?.refreshRowsFromServer(viewId);
        } catch {}
      }
      renderView();
      if (b && viewId) emit('metis:db-view-change', { blockId: b.dataset.blockId, viewId });
      return;
    }
    if (hit(e, '[data-db-filter]')) { activeFilter = FILTER_CYCLE[(FILTER_CYCLE.indexOf(activeFilter) + 1) % 3]; renderView(); return; }
    if (hit(e, '[data-db-sort]')) {
      const cycle = ['id', ...getProps().filter((p) => p.type !== 'title').map((p) => p.id)];
      const curIdx = cycle.findIndex((id) => id === activeSort || getProps().find((p) => p.id === id)?.name.toLowerCase() === activeSort);
      activeSort = cycle[(curIdx + 1) % cycle.length]; sortDir = 'asc'; renderView(); applySortPersist(); return;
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
      const prev = inp.dataset.prevVal || '', raw = inp.value;
      if (raw === prev) return;
      inp.dataset.prevVal = raw;
      patchProp(inp.dataset.rowPropInput, inp.dataset.propId, inp.dataset.propType === 'number' ? (raw === '' ? null : Number(raw)) : (raw || null), () => { inp.value = inp.dataset.prevVal = prev; }).then(() => { if (syncBack) renderView(); });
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

  section.addEventListener('dragstart', (e) => { const c = hit(e, '.board-card[data-row-page-id]'); if (c && canEdit) { dragRowId = c.dataset.rowPageId; e.dataTransfer?.setData('text/plain', dragRowId); } });
  section.addEventListener('dragover', (e) => { const c = dragRowId && hit(e, '.board-col[data-board-status]'); if (c) { e.preventDefault(); clearDrag(); c.classList.add('is-drag-over'); } });
  section.addEventListener('dragleave', (e) => { const c = hit(e, '.board-col[data-board-status]'); if (c && !c.contains(e.relatedTarget)) c.classList.remove('is-drag-over'); });
  section.addEventListener('dragend', () => { dragRowId = null; clearDrag(); });
  section.addEventListener('drop', (e) => { clearDrag(); const col = dragRowId && hit(e, '.board-col[data-board-status]'), rowId = dragRowId; dragRowId = null; if (col) { e.preventDefault(); moveBoardRow(rowId, col.dataset.boardStatus); } });

  renderView();
  if (savedFilters.length > 0 || model.has_more) ensureControls();
}

function initRowPropertiesIsland(sec) {
  if (!sec || sec.dataset.rpMounted === '1' || sec.dataset.canEdit !== 'true' || !sec.dataset.rowPageId) return;
  sec.dataset.rpMounted = '1';
  const rowPageId = sec.dataset.rowPageId;
  const snapVal = (c) => (c.type === 'checkbox' ? c.checked : c.value);
  for (const c of $$('input,select', sec)) c.dataset.prevVal = snapVal(c);
  async function commitWrap(wrap, ctrl) {
    const pid = wrap.dataset.propId, pt = wrap.dataset.propType, ver = Number(wrap.dataset.propVersion || 0);
    const prev = ctrl.dataset.prevVal ?? '', cur = String(snapVal(ctrl));
    if (cur === prev) return;
    const val = pt === 'checkbox' ? ctrl.checked : pt === 'number' ? (ctrl.value === '' ? null : Number(ctrl.value)) : (ctrl.value || null);
    try {
      const res = await patch(`/api/v1/rows/${enc(rowPageId)}/values`, { values: [{ property_id: pid, value: val, expected_version: ver || undefined }] });
      wrap.dataset.propVersion = res?.row?.values?.[pid]?.version ?? ver + 1;
      ctrl.dataset.prevVal = cur;
      $('.row-conflict-banner', sec)?.remove();
      showToast('Saved property');
    } catch (err) {
      if (pt === 'checkbox') ctrl.checked = prev === 'true';
      else ctrl.value = prev;
      if (err?.status === 409) {
        let b = $('.row-conflict-banner', sec);
        if (!b) { b = el('div', { className: 'editor-status-banner row-conflict-banner', role: 'alert' }); sec.prepend(b); }
        clearChildren(b);
        b.append(el('span', null, 'Property changed elsewhere — reload to see latest values.'), mkBtn('btn-xs', 'Reload', { onClick: () => location.reload() }));
      } else fail(err);
    }
  }
  sec.addEventListener('change', (e) => { const w = hit(e, '[data-prop-id]'); if (w && (e.target.tagName === 'SELECT' || e.target.type === 'checkbox' || e.target.type === 'date')) commitWrap(w, e.target); });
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
