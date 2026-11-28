// D3 General-Purpose Database & S10 Row Properties Island (<= 9 KiB gzip, zero innerHTML).

import { ApiError, del, errMsg, get, patch, post } from '../js/api.js';
import { $, $$, btn as mkBtn, clearChildren, el, emit, enc, focusElement, hit, selectAllText, setCE, setTabActive } from '../js/dom.js';
import { showToast } from '../js/toast.js';

const FILTER_CYCLE = ['all', 'active', 'done'], PROP_TYPES = ['text', 'number', 'select', 'status', 'date', 'person', 'checkbox'];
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
const renderPill = (s) => el('span', { className: `status-pill ${statusClassFor(s)}` }, el('span', { className: 'status-dot', 'aria-hidden': 'true' }), s || 'Uncategorized');

function initDatabaseIsland(section) {
  if (section.dataset.dbMounted === '1') return;
  section.dataset.dbMounted = '1';
  let model;
  try { model = JSON.parse($('.db-bootstrap', section)?.textContent || ''); } catch { return; }

  const canEdit = section.dataset.canEdit === 'true' && model.can_edit !== false;
  let activeKind = model.active_kind || 'table', activeFilter = model.active_filter || 'all', activeSort = model.active_sort || 'id';
  let sortDir = model.active_sort_dir === 'desc' ? 'desc' : 'asc', searchFilter = '', filterCol = '', groupById = '', editingPropId = '', dragRowId = null;
  const hiddenCols = new Set();
  const syncHiddenFromList = (vis) => {
    hiddenCols.clear();
    if (Array.isArray(vis) && vis.length) for (const p of (model.properties || [])) if (p.type !== 'title' && !vis.includes(p.id)) hiddenCols.add(p.id);
  };
  syncHiddenFromList(model.visible_property_ids);

  const container = $('[data-db-container]', section), filterBtn = $('[data-db-filter]', section), sortBtn = $('[data-db-sort]', section);
  const tools = $('.db-tools', section), titleEl = $('.db-title-group .doc-h2', section), tabsWrap = $('.view-tabs', section);
  const getProps = () => model.properties || [];
  const visProps = () => getProps().filter((p) => p.type === 'title' || !hiddenCols.has(p.id));
  const rowById = (id) => (model.rows || []).find((r) => r.page_id === id);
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
      try { await patch(`/api/v1/pages/${enc(model.page_id)}`, { title: next }); titleEl.dataset.initialTitle = model.title = next; showToast('Renamed database'); }
      catch (err) { titleEl.textContent = prev; fail(err); }
    });
  }

  let schemaBar = null, filterColSel = null, groupSel = null, colsPop = null, delViewBtn = null;
  if (tools) {
    filterColSel = el('select', { className: 'select-compact db-filter-col', 'aria-label': 'Filter column', onChange: (e) => { filterCol = e.target.value; renderView(); } });
    groupSel = el('select', { className: 'select-compact db-group-sel hidden', 'aria-label': 'Group board by', onChange: (e) => { groupById = e.target.value; renderView(); } });
    colsPop = el('div', { className: 'db-cols-pop hidden', role: 'menu', 'aria-label': 'Visible columns' });
    const colsWrap = el('span', { className: 'db-cols-wrap' }, mkBtn('btn-ghost btn-xs', 'Cols', { title: 'Toggle columns', dataset: { dbCols: '' } }), colsPop);
    tools.insertBefore(filterColSel, filterBtn || tools.firstChild);
    tools.insertBefore(el('input', { className: 'input-compact db-search-inp', type: 'search', placeholder: 'Filter…', 'aria-label': 'Filter rows', onInput: (e) => { searchFilter = (e.target.value || '').trim().toLowerCase(); renderView(); } }), filterBtn || tools.firstChild);
    tools.insertBefore(groupSel, sortBtn || tools.firstChild);
    tools.insertBefore(colsWrap, $('[data-db-add-row]', tools));
  }
  if (canEdit && tools) {
    tools.insertBefore(mkBtn('btn-ghost btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }), $('[data-db-add-row]', tools));
    schemaBar = el('form', { className: 'db-schema-bar hidden' },
      el('input', { className: 'input-compact', name: 'name', type: 'text', placeholder: 'Property name…', required: true, 'aria-label': 'Property name' }),
      el('select', { className: 'select-compact', name: 'type', 'aria-label': 'Property type' }, PROP_TYPES.map((t) => el('option', { value: t, textContent: t }))),
      el('input', { className: 'input-compact', name: 'options', type: 'text', placeholder: 'Options (comma-separated)', 'aria-label': 'Property options' }),
      el('button', { className: 'btn btn-primary btn-xs', name: 'submitBtn', type: 'submit', textContent: 'Add' }),
      mkBtn('btn-ghost btn-xs', 'Cancel', { onClick: () => { editingPropId = ''; schemaBar.classList.add('hidden'); } })
    );
    schemaBar.addEventListener('submit', async (e) => {
      e.preventDefault();
      const name = (schemaBar.elements.name.value || '').trim(), type = schemaBar.elements.type.value;
      const opts = (schemaBar.elements.options.value || '').split(',').map((s) => s.trim()).filter(Boolean);
      const cfg = (type === 'select' || type === 'status') && opts.length ? { options: opts.map((l) => ({ id: l.toLowerCase().replace(/[^a-z0-9]+/g, '_'), label: l })) } : {};
      try {
        if (editingPropId) {
          const cur = getProps().find((p) => p.id === editingPropId);
          const payload = { name, config: cfg, ...(cur && cur.type !== 'title' && cur.type !== type ? { type } : {}) };
          let res;
          try { res = await patch(`/api/v1/properties/${enc(editingPropId)}`, payload); }
          catch (err) {
            if (err instanceof ApiError && err.status === 409 && window.confirm('Changing type may lose incompatible values. Continue?')) res = await patch(`/api/v1/properties/${enc(editingPropId)}`, { ...payload, confirm_lossy: true });
            else throw err;
          }
          if (res?.property && cur) { cur.name = res.property.name; cur.type = res.property.type; if (cfg.options) cur.options = cfg.options; }
          showToast(`Updated ${name}`);
        } else {
          const res = await post(`/api/v1/collections/${enc(model.collection_id)}/properties`, { name, type, config: cfg });
          if (res?.property) model.properties = [...getProps(), { id: res.property.id, name: res.property.name, type: res.property.type, options: cfg.options || [] }];
          showToast(`Added ${name}`);
        }
        editingPropId = ''; schemaBar.reset(); schemaBar.classList.add('hidden'); renderView();
      } catch (err) { fail(err); }
    });
    $('.db-header', section)?.after(schemaBar);
  }
  if (canEdit && tabsWrap) {
    delViewBtn = mkBtn('btn-ghost btn-xs', '×', { title: 'Delete active view', 'aria-label': 'Delete active view', dataset: { dbDelView: '' } });
    tabsWrap.after(mkBtn('btn-ghost btn-xs db-add-view-btn', '+ View', { dataset: { dbAddView: '' } }), mkBtn('btn-ghost btn-xs', '✎', { title: 'Rename active view', 'aria-label': 'Rename active view', dataset: { dbRenameView: '' } }), delViewBtn);
  }

  function openSchemaBar(prop = null) {
    if (!schemaBar) return;
    editingPropId = prop ? prop.id : '';
    schemaBar.elements.name.value = prop ? prop.name : '';
    schemaBar.elements.type.value = prop && prop.type !== 'title' ? prop.type : 'text';
    schemaBar.elements.type.disabled = prop?.type === 'title';
    schemaBar.elements.options.value = prop ? optLabels(prop).join(', ') : '';
    schemaBar.elements.submitBtn.textContent = prop ? 'Save' : 'Add';
    schemaBar.classList.remove('hidden');
    focusElement(schemaBar.elements.name);
  }

  function cellValFor(row, prop) {
    if (!prop) return '';
    if (prop.type === 'title') return row.title || '';
    const c = row.cells?.find((x) => x.property_id === prop.id);
    if (prop.type === 'status') return c?.display_text || row.status || '';
    if (prop.type === 'person') {
      const id = unwrap(c?.raw_value || '') || row.owner_id || '';
      return (model.members || []).find((m) => m.id === id)?.name || c?.display_text || row.owner_name || '';
    }
    if (prop.type === 'checkbox') return c?.checked || unwrap(c?.raw_value) === 'true' ? 'Yes' : '';
    return c?.display_text || unwrap(c?.raw_value || '');
  }

  function renderMetaNode(row, prop) {
    const val = cellValFor(row, prop);
    if (!val) return null;
    if (prop.type === 'status' || prop.type === 'select') return renderPill(val);
    if (prop.type === 'checkbox') return el('span', { className: 'db-meta-pill', textContent: `✓ ${prop.name}` });
    if (prop.type === 'person') {
      const id = unwrap(row.cells?.find((c) => c.property_id === prop.id)?.raw_value || '') || row.owner_id || '';
      const mem = (model.members || []).find((m) => m.id === id);
      return el('span', { className: `owner-mini ${mem?.color || row.owner_color || 'av-l'}`, title: val, textContent: mem?.initials || val[0].toUpperCase() });
    }
    return el('span', { className: 'db-meta-pill', textContent: prop.type === 'date' ? dateOnly(val) : val });
  }

  function filteredSortedRows() {
    let list = (model.rows || []).slice();
    const sp = getStatusProp();
    if (sp && activeFilter === 'active') list = list.filter((r) => cellValFor(r, sp) !== 'Done');
    else if (sp && activeFilter === 'done') list = list.filter((r) => cellValFor(r, sp) === 'Done');
    if (searchFilter) {
      const fp = filterCol ? getProps().find((p) => p.id === filterCol) : null;
      list = list.filter((r) => (fp ? cellValFor(r, fp) : `${r.row_code || ''} ${r.title || ''} ${getProps().map((p) => cellValFor(r, p)).join(' ')}`).toLowerCase().includes(searchFilter));
    }
    const dirMul = sortDir === 'desc' ? -1 : 1, p = getProps().find((x) => x.id === activeSort || x.name.toLowerCase() === activeSort);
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
    if (filterColSel) { clearChildren(filterColSel); filterColSel.append(el('option', { value: '', selected: !filterCol, textContent: 'All fields' }), ...props.map((p) => el('option', { value: p.id, selected: filterCol === p.id, textContent: p.name }))); }
    if (groupSel) {
      const show = activeKind === 'board' && groupables.length > 1;
      groupSel.classList.toggle('hidden', !show);
      if (show) { const cur = getGroupProp()?.id || ''; clearChildren(groupSel); groupSel.append(...groupables.map((p) => el('option', { value: p.id, selected: cur === p.id, textContent: `Group: ${p.name}` }))); }
    }
    if (sortBtn) { const p = props.find((x) => x.id === activeSort || x.name.toLowerCase() === activeSort); sortBtn.textContent = `Sort: ${p ? p.name : 'ID'} ${sortDir === 'desc' ? '↓' : '↑'}`; }
    if (delViewBtn && tabsWrap) delViewBtn.classList.toggle('hidden', $$('.view-tab', tabsWrap).length <= 1);
  }

  function renderColsMenu() {
    if (!colsPop) return;
    clearChildren(colsPop);
    for (const p of getProps().filter((x) => x.type !== 'title')) {
      colsPop.appendChild(el('label', { className: 'db-col-opt' },
        el('input', { type: 'checkbox', checked: !hiddenCols.has(p.id), onChange: async (e) => {
          e.target.checked ? hiddenCols.delete(p.id) : hiddenCols.add(p.id);
          renderView();
          if (canEdit && model.active_view_id) {
            try { await patch(`/api/v1/views/${enc(model.active_view_id)}`, { visible_property_ids: visProps().map((x) => x.id) }); } catch (err) { fail(err); }
          }
        } }),
        el('span', { textContent: p.name })
      ));
    }
  }

  function mkCellNode(r, p, isPeek = false) {
    const cell = r.cells?.find((c) => c.property_id === p.id), raw = unwrap(cell?.raw_value || ''), lbl = isPeek ? p.name : `${p.name} for ${r.row_code}`, members = model.members || [];
    const mkSel = (data, opts, cur) => el('select', { className: 'select-compact', 'aria-label': lbl, dataset: data }, opts.map(([v, txt]) => el('option', { value: v, selected: cur === v, textContent: txt })));
    if (p.type === 'title') {
      return canEdit
        ? el('span', { className: 'db-cell-editable', contenteditable: 'plaintext-only', spellcheck: 'false', role: 'textbox', 'aria-label': `Edit ${r.row_code} ${p.name}`, textContent: r.title, dataset: { rowPageId: r.page_id, propId: p.id, initialValue: r.title } })
        : el('a', { href: r.href, textContent: r.title });
    }
    if (p.type === 'status' || p.type === 'select') {
      const cur = cellValFor(r, p), opts = (p.type === 'status' ? [] : [['', '—']]).concat(optLabels(p).map((o) => [o, o]));
      if (cur && !opts.some(([v]) => v === cur)) opts.push([cur, cur]);
      return canEdit ? mkSel({ rowSel: r.page_id, propId: p.id, propType: p.type, prevVal: cur }, opts, cur) : (cur ? renderPill(cur) : el('span', { className: 'task-due-cell', textContent: '—' }));
    }
    if (p.type === 'person') {
      const cur = raw || r.owner_id || '';
      return canEdit && members.length ? mkSel({ rowSel: r.page_id, propId: p.id, propType: 'person', prevVal: cur }, [['', '—'], ...members.map((m) => [m.id, m.name])], cur) : (renderMetaNode(r, p) || el('span', { className: 'task-due-cell', textContent: '—' }));
    }
    if (p.type === 'checkbox') {
      const chk = Boolean(cell?.checked || raw === 'true');
      return canEdit ? el('input', { className: 'db-cell-check', type: 'checkbox', checked: chk, 'aria-label': lbl, dataset: { rowPropCheck: r.page_id, propId: p.id } }) : el('span', { textContent: chk ? 'Yes' : 'No' });
    }
    const val = p.type === 'date' ? dateOnly(raw || (p.name.toLowerCase() === 'due' ? r.due_label : '')) : raw;
    return canEdit
      ? el('input', { className: 'db-cell-input', type: p.type === 'number' ? 'number' : (p.type === 'date' ? 'date' : 'text'), value: val, 'aria-label': lbl, dataset: { rowPropInput: r.page_id, propId: p.id, propType: p.type, prevVal: val } })
      : el('span', { className: 'task-due-cell', textContent: cell?.display_text || val || '—' });
  }

  async function openRowPeek(rowId) {
    const r = rowById(rowId);
    if (!r) return;
    let panel = $('#row-peek-panel');
    if (!panel) {
      panel = el('aside', { id: 'row-peek-panel', className: 'row-peek-panel', role: 'dialog', 'aria-label': 'Row details' });
      panel.addEventListener('focusout', (e) => handleEditFocusOut(e, true));
      panel.addEventListener('change', (e) => handleEditChange(e, true));
      document.body.appendChild(panel);
    }
    clearChildren(panel);
    const bodyBox = el('div', { className: 'row-peek-body' }, el('div', { className: 'task-due-cell', textContent: 'Loading…' }));
    panel.append(
      el('div', { className: 'row-peek-head' }, el('span', { className: 'task-id', textContent: r.row_code }), el('a', { className: 'btn btn-ghost btn-xs', href: r.href, textContent: 'Open full page ↗' }), mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Close peek panel', onClick: () => panel.remove() })),
      el('h3', { className: 'row-peek-title', textContent: r.title }),
      el('div', { className: 'row-peek-props' }, getProps().map((p) => el('div', { className: 'row-peek-field' }, el('span', { className: 'row-peek-label', textContent: p.name }), mkCellNode(r, p, true)))),
      bodyBox
    );
    try {
      const snap = await get(`/api/v1/pages/${enc(r.page_id)}/snapshot`);
      clearChildren(bodyBox);
      const blks = (snap?.blocks || []).filter((b) => (b.plain_text || '').trim());
      if (!blks.length) bodyBox.appendChild(el('p', { className: 'task-due-cell', textContent: 'No body notes yet.' }));
      else for (const b of blks.slice(0, 12)) bodyBox.appendChild(el('p', { className: 'row-peek-p', textContent: b.plain_text }));
    } catch { clearChildren(bodyBox); }
  }

  function renderView() {
    if (!container) return;
    clearChildren(container);
    syncToolbar();
    const rows = filteredSortedRows(), props = visProps();

    if (activeKind === 'board') {
      const gp = getGroupProp();
      if (!gp) {
        container.appendChild(el('div', { className: 'empty-card' }, el('span', { textContent: 'Add a Select or Status property for Board view.' }), canEdit ? mkBtn('btn-primary btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }) : null));
        return;
      }
      const labels = optLabels(gp), colKeys = [...labels];
      if (rows.some((r) => { const v = cellValFor(r, gp); return !v || !labels.includes(v); })) colKeys.push('');
      const board = el('div', { className: 'db-board' }), cardProps = props.filter((p) => p.type !== 'title' && p.id !== gp.id);
      colKeys.forEach((key, ci) => {
        const items = rows.filter((r) => { const v = cellValFor(r, gp); return key === '' ? (!v || !labels.includes(v)) : v === key; });
        const cnt = !searchFilter && model.board_counts && (model.total_rows || 0) > (model.rows || []).length && key in model.board_counts ? model.board_counts[key] : items.length;
        const colEl = el('div', { className: 'board-col', dataset: { boardStatus: key } }, el('div', { className: 'board-col-header' }, renderPill(key), el('span', { className: 'board-count', textContent: String(cnt) })));
        if (!items.length) colEl.appendChild(el('div', { className: 'board-empty', textContent: 'No items' }));
        else for (const r of items) {
          const mv = canEdit ? el('span', { className: 'board-card-move' },
            ci > 0 ? mkBtn('btn-ghost board-move-btn', '←', { 'aria-label': `Move ${r.title} to ${colKeys[ci - 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci - 1] } }) : null,
            ci < colKeys.length - 1 ? mkBtn('btn-ghost board-move-btn', '→', { 'aria-label': `Move ${r.title} to ${colKeys[ci + 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci + 1] } }) : null
          ) : null;
          colEl.appendChild(el('article', { className: 'board-card', draggable: canEdit ? 'true' : null, dataset: { rowPageId: r.page_id } },
            el('a', { className: 'board-card-title', href: r.href, textContent: r.title }),
            el('div', { className: 'board-card-foot' }, el('span', { className: 'task-id', textContent: r.row_code }), el('span', { className: 'board-card-meta' }, mkBtn('btn-ghost board-move-btn', '◧', { title: 'Peek row', 'aria-label': `Peek ${r.title}`, dataset: { dbPeek: r.page_id } }), mv, ...cardProps.map((p) => renderMetaNode(r, p)).filter(Boolean).slice(0, 3)))
          ));
        }
        board.appendChild(colEl);
      });
      container.appendChild(board);
      return;
    }

    if (activeKind === 'list') {
      if (!rows.length) { container.appendChild(el('div', { className: 'empty-card', textContent: model.rows?.length ? 'No matching rows' : 'No rows yet.' })); return; }
      const metaProps = props.filter((p) => p.type !== 'title');
      container.appendChild(el('div', { className: 'db-list' }, rows.map((r) => el('div', { className: 'db-list-row', dataset: { rowPageId: r.page_id } },
        el('div', { className: 'db-list-left' }, el('span', { className: 'task-id', textContent: r.row_code }), el('a', { className: 'task-title-cell', href: r.href, textContent: r.title })),
        el('div', { className: 'db-list-right' }, mkBtn('btn-ghost btn-xs', '◧', { title: 'Peek row', 'aria-label': `Peek ${r.title}`, dataset: { dbPeek: r.page_id } }), ...metaProps.map((p) => renderMetaNode(r, p)).filter(Boolean))
      ))));
      return;
    }

    if (!rows.length) {
      container.appendChild(el('div', { className: 'empty-card' }, el('span', { textContent: model.rows?.length ? 'No matching rows' : 'No rows yet.' }), !model.rows?.length && canEdit ? mkBtn('btn-primary btn-xs', '+ New row', { dataset: { dbAddRow: '' } }) : null));
      return;
    }

    const tbody = el('tbody');
    for (const r of rows) {
      const cells = props.map((p) => el('td', p.type === 'title' ? { className: 'task-title-cell' } : null, mkCellNode(r, p)));
      const actCell = el('td', { className: 'db-row-act' },
        mkBtn('btn-ghost btn-xs', '◧', { title: 'Peek row', 'aria-label': `Peek ${r.row_code}`, dataset: { dbPeek: r.page_id } }),
        canEdit ? mkBtn('btn-ghost btn-xs', '×', { title: 'Delete row', 'aria-label': `Delete ${r.row_code}`, dataset: { dbDelRow: r.page_id } }) : null
      );
      tbody.appendChild(el('tr', { dataset: { rowPageId: r.page_id } }, el('td', { className: 'task-id' }, el('a', { href: r.href, textContent: r.row_code })), ...cells, actCell));
    }

    container.appendChild(el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Database table' },
      el('table', { className: 'db-table' },
        el('thead', null, el('tr', null,
          el('th', null, el('button', { className: 'db-th-btn', type: 'button', textContent: 'ID', dataset: { dbSortCol: 'id' } })),
          ...props.map((p) => el('th', null, el('span', { className: 'db-th-inner' },
            el('button', { className: 'db-th-btn', type: 'button', textContent: p.name, dataset: { dbSortCol: p.id } }),
            canEdit ? el('button', { className: 'db-th-del', type: 'button', textContent: '✎', title: `Edit ${p.name}`, 'aria-label': `Edit property ${p.name}`, dataset: { dbEditProp: p.id } }) : null,
            canEdit && p.type !== 'title' ? el('button', { className: 'db-th-del', type: 'button', textContent: '×', title: `Delete ${p.name}`, 'aria-label': `Delete property ${p.name}`, dataset: { dbDelProp: p.id, propName: p.name } }) : null
          ))),
          el('th', { className: 'db-row-act' }, canEdit ? mkBtn('btn-ghost btn-xs', '+', { title: 'Add property', 'aria-label': 'Add property column', dataset: { dbToggleProp: '' } }) : null)
        )),
        tbody
      )
    ));
  }

  function syncRowCellCache(rowPageId, values, res) {
    const row = rowById(rowPageId);
    if (!row) return;
    row.cells = row.cells || [];
    const srvMap = res?.row?.values || {};
    for (const item of values) {
      let cell = row.cells.find((c) => c.property_id === item.property_id);
      if (!cell) { cell = { property_id: item.property_id, version: 0 }; row.cells.push(cell); }
      const srv = srvMap[item.property_id];
      cell.version = srv?.version ?? ((cell.version || 0) + 1);
      if (typeof item.value === 'boolean') { cell.checked = item.value; cell.raw_value = String(item.value); cell.display_text = item.value ? 'Yes' : 'No'; }
      else { cell.raw_value = item.value == null ? '' : String(item.value); cell.display_text = cell.raw_value; }
    }
  }

  async function patchProp(rowId, propId, value, onRollback) {
    const row = rowById(rowId), existing = row?.cells?.find((c) => c.property_id === propId);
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

  section.addEventListener('click', async (e) => {
    const moveBtn = hit(e, '[data-board-move]');
    if (moveBtn && canEdit) {
      moveBoardRow(moveBtn.dataset.boardMove, moveBtn.dataset.targetStatus);
      focusElement($(`.board-card[data-row-page-id="${CSS.escape(moveBtn.dataset.boardMove)}"] [data-board-move], .board-card[data-row-page-id="${CSS.escape(moveBtn.dataset.boardMove)}"] a`, container));
      return;
    }
    if (hit(e, '[data-db-toggle-prop]') && schemaBar) { !schemaBar.classList.contains('hidden') && !editingPropId ? schemaBar.classList.add('hidden') : openSchemaBar(null); return; }
    const editProp = hit(e, '[data-db-edit-prop]');
    if (editProp && canEdit) { const p = getProps().find((x) => x.id === editProp.dataset.dbEditProp); if (p) openSchemaBar(p); return; }
    const delProp = hit(e, '[data-db-del-prop]');
    if (delProp && canEdit && confirm(`Delete "${delProp.dataset.propName}"?`)) {
      const pid = delProp.dataset.dbDelProp;
      try { await patch(`/api/v1/properties/${enc(pid)}`, { delete: true }); model.properties = getProps().filter((p) => p.id !== pid); renderView(); showToast('Deleted property'); }
      catch (err) { fail(err); }
      return;
    }
    const delRow = hit(e, '[data-db-del-row]');
    if (delRow && canEdit) {
      const rid = delRow.dataset.dbDelRow;
      try { await del(`/api/v1/pages/${enc(rid)}`); model.rows = (model.rows || []).filter((r) => r.page_id !== rid); renderView(); showToast('Deleted row'); }
      catch (err) { fail(err); }
      return;
    }
    const peekBtn = hit(e, '[data-db-peek]');
    if (peekBtn) { openRowPeek(peekBtn.dataset.dbPeek); return; }
    if (hit(e, '[data-db-cols]') && colsPop) { renderColsMenu(); colsPop.classList.toggle('hidden'); return; }
    if (hit(e, '[data-db-rename-view]') && canEdit && model.active_view_id) {
      const curTab = $(`.view-tab[data-db-view-id="${CSS.escape(model.active_view_id)}"]`, tabsWrap);
      const next = (prompt('Rename view', curTab?.textContent || '') || '').trim();
      if (!next) return;
      try { await patch(`/api/v1/views/${enc(model.active_view_id)}`, { name: next }); if (curTab) curTab.textContent = next; showToast('Renamed view'); }
      catch (err) { fail(err); }
      return;
    }
    if (hit(e, '[data-db-del-view]') && canEdit && model.active_view_id) {
      const tabs = $$('.view-tab', tabsWrap);
      if (tabs.length <= 1 || !confirm('Delete this view?')) return;
      const vid = model.active_view_id, curTab = $(`.view-tab[data-db-view-id="${CSS.escape(vid)}"]`, tabsWrap);
      try { await del(`/api/v1/views/${enc(vid)}`); curTab?.remove(); $$('.view-tab', tabsWrap)[0]?.click(); showToast('Deleted view'); }
      catch (err) { fail(err); }
      return;
    }
    if (hit(e, '[data-db-add-view]') && canEdit) {
      const kinds = ['table', 'board', 'list'], k = kinds[(kinds.indexOf(activeKind) + 1) % 3], name = `${k[0].toUpperCase() + k.slice(1)} ${$$('.view-tab', tabsWrap).length + 1}`;
      try {
        const res = await post(`/api/v1/collections/${enc(model.collection_id)}/views`, { name, kind: k });
        if (res?.view) {
          const tab = el('a', { className: 'view-tab', href: '#', role: 'tab', 'aria-selected': 'false', textContent: res.view.name, dataset: { dbViewId: res.view.id, dbViewKind: res.view.kind } });
          tabsWrap.appendChild(tab); tab.click(); showToast(`Created ${res.view.name}`);
        }
      } catch (err) { fail(err); }
      return;
    }
    const sortCol = hit(e, '[data-db-sort-col]');
    if (sortCol) { const colId = sortCol.dataset.dbSortCol; sortDir = activeSort === colId && sortDir === 'asc' ? 'desc' : 'asc'; activeSort = colId; renderView(); return; }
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
          const r = await get(`/api/v1/collections/${enc(model.collection_id)}/rows?view=${enc(viewId)}`);
          if (r?.rows) model.rows = r.rows.map((x) => x.view_row || x);
          if (r?.sort_by) activeSort = r.sort_by;
          sortDir = r?.sort_dir === 'desc' ? 'desc' : 'asc';
          if (r?.quick_filter) activeFilter = r.quick_filter;
          groupById = r?.view?.group_by_property_id || groupById;
          if (r?.view?.visible_property_ids) { try { syncHiddenFromList(JSON.parse(r.view.visible_property_ids)); } catch {} }
          if (r?.board_columns) model.board_counts = Object.fromEntries(r.board_columns.map((c) => [c.label, c.count]));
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
      activeSort = cycle[(curIdx + 1) % cycle.length]; sortDir = 'asc'; renderView(); return;
    }
    if (hit(e, '[data-db-add-row]') && canEdit) {
      try {
        const res = await post(`/api/v1/collections/${enc(model.collection_id)}/rows`, { title: 'Untitled' });
        if (res?.row) {
          const cells = Object.entries(res.row.values || {}).map(([pid, cv]) => ({ property_id: pid, raw_value: cv.value || '', version: cv.version || 1 }));
          const sp = getStatusProp();
          model.rows = model.rows || [];
          model.rows.push({ page_id: res.row.page_id, row_code: res.row.row_code || 'NEW', title: res.row.title || 'Untitled', href: res.row.href || `/w/${enc(model.workspace_slug || '')}/p/${enc(res.row.page_id)}`, status: sp ? (optLabels(sp)[0] || 'To Do') : '', status_class: 'st-todo', cells, version: 1 });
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
      if (pt === 'person') { const m = (model.members || []).find((x) => x.id === v); Object.assign(row, { owner_id: v, owner_name: m?.name || '', owner_initials: m?.initials || '', owner_color: m?.color || '' }); }
      else if (pt === 'status') Object.assign(row, { status: v, status_class: statusClassFor(v) });
    };
    apply(next);
    patchProp(rid, pid, pt === 'status' ? next : (next || null), () => { sel.value = sel.dataset.prevVal = sel.dataset.currentStatus = prev; apply(prev); }).then(() => { if (syncBack) renderView(); });
  }

  section.addEventListener('focusout', (e) => handleEditFocusOut(e, false));
  section.addEventListener('change', (e) => handleEditChange(e, false));

  section.addEventListener('dragstart', (e) => { const c = hit(e, '.board-card[data-row-page-id]'); if (c && canEdit) { dragRowId = c.dataset.rowPageId; e.dataTransfer?.setData('text/plain', dragRowId); } });
  section.addEventListener('dragover', (e) => { const c = dragRowId && hit(e, '.board-col[data-board-status]'); if (c) { e.preventDefault(); clearDrag(); c.classList.add('is-drag-over'); } });
  section.addEventListener('dragleave', (e) => { const c = hit(e, '.board-col[data-board-status]'); if (c && !c.contains(e.relatedTarget)) c.classList.remove('is-drag-over'); });
  section.addEventListener('dragend', () => { dragRowId = null; clearDrag(); });
  section.addEventListener('drop', (e) => { clearDrag(); const col = dragRowId && hit(e, '.board-col[data-board-status]'), rowId = dragRowId; dragRowId = null; if (col) { e.preventDefault(); moveBoardRow(rowId, col.dataset.boardStatus); } });

  renderView();
}

function initRowPropertiesIsland(sec) {
  if (!sec || sec.dataset.canEdit !== 'true' || !sec.dataset.rowPageId) return;
  const rowPageId = sec.dataset.rowPageId;
  const snapVal = (c) => (c.type === 'checkbox' ? c.checked : c.value);
  for (const c of $$('input,select', sec)) c.dataset.prevVal = String(snapVal(c));
  async function commitWrap(wrap, ctrl) {
    const { propId, propType } = wrap.dataset, ver = Number(wrap.dataset.propVersion || 0);
    const prev = ctrl.dataset.prevVal ?? '', cur = String(snapVal(ctrl));
    if (cur === prev) return;
    const val = propType === 'checkbox' ? ctrl.checked : propType === 'number' ? (ctrl.value === '' ? null : Number(ctrl.value)) : (ctrl.value || null);
    try {
      const res = await patch(`/api/v1/rows/${enc(rowPageId)}/values`, { values: [{ property_id: propId, value: val, expected_version: ver || undefined }] });
      wrap.dataset.propVersion = String(res?.row?.values?.[propId]?.version ?? ver + 1);
      ctrl.dataset.prevVal = cur;
      $('.row-conflict-banner', sec)?.remove();
      showToast('Saved property');
    } catch (err) {
      if (propType === 'checkbox') ctrl.checked = prev === 'true';
      else ctrl.value = prev;
      if (err?.status === 409) {
        let b = $('.row-conflict-banner', sec);
        if (!b) { b = el('div', { className: 'editor-status-banner row-conflict-banner', role: 'alert' }); sec.prepend(b); }
        clearChildren(b);
        b.append(el('span', { textContent: 'Property changed elsewhere — reload to see latest values.' }), mkBtn('btn-xs', 'Reload', { onClick: () => location.reload() }));
      } else fail(err);
    }
  }
  sec.addEventListener('change', (e) => { const w = e.target.closest?.('[data-prop-id]'); if (w && (e.target.tagName === 'SELECT' || e.target.type === 'checkbox' || e.target.type === 'date')) commitWrap(w, e.target); });
  sec.addEventListener('focusout', (e) => { const w = e.target.closest?.('[data-prop-id]'); if (w && e.target.tagName === 'INPUT' && e.target.type !== 'checkbox' && e.target.type !== 'date') commitWrap(w, e.target); });
  sec.addEventListener('submit', (e) => e.preventDefault());
}

for (const sec of $$('[data-island="dbview"]')) initDatabaseIsland(sec);
for (const rp of $$('[data-island="row-properties"]')) initRowPropertiesIsland(rp);
document.addEventListener('metis:mount-dbview', (e) => { if (e.detail?.element) initDatabaseIsland(e.detail.element); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') $('#row-peek-panel')?.remove(); });
