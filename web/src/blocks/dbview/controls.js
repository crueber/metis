// Lazy-loaded DB view secondary controls: schema editor, row peek, column menu,
// saved filter rule builder, view CRUD/persistence, and >200-row cursor pagination.

import { ApiError, del, get, patch, post } from '../../js/api.js';
import { $, $$, ask, btn as mkBtn, clearChildren, el, enc, focusElement, hit } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

const PROP_TYPES = ['text', 'number', 'select', 'status', 'date', 'person', 'checkbox'];
const OP_LABELS = { eq: '=', neq: '≠', contains: '~' };
const mkOpt = (value, textContent, selected = false) => el('option', { value, selected, textContent });

export function initDBControls(ctx) {
  const { section, model, canEdit, tabsWrap, colsPop, fail } = ctx;
  let schemaBar = null, filterBar = null, filterChips = null, pagerWrap = null;
  let loadingMore = false;

  const parseJsonArr = (v) => {
    if (Array.isArray(v)) return v;
    if (typeof v !== 'string' || !v.trim()) return [];
    try { const p = JSON.parse(v); return Array.isArray(p) ? p : []; } catch { return []; }
  };

  const getRules = () => ctx.getState().savedFilters || [];
  const headerAnchor = () => $('.db-header', section);

  if (canEdit) {
    schemaBar = el('form', 'db-schema-bar hidden',
      el('input', { className: 'input-compact', name: 'name', placeholder: 'Property name…', required: true, 'aria-label': 'Property name' }),
      el('select', { className: 'select-compact', name: 'type', 'aria-label': 'Property type' }, PROP_TYPES.map((t) => mkOpt(t, t))),
      el('input', { className: 'input-compact', name: 'options', placeholder: 'Options (comma-separated)', 'aria-label': 'Property options' }),
      mkBtn('btn-primary btn-xs', 'Add', { name: 'submitBtn', type: 'submit' }),
      mkBtn('btn-ghost btn-xs', 'Cancel', { onClick: () => { ctx.setState({ editingPropId: '' }); schemaBar.classList.add('hidden'); } })
    );
    schemaBar.addEventListener('submit', async (e) => {
      e.preventDefault();
      const { editingPropId } = ctx.getState();
      const name = (schemaBar.elements.name.value || '').trim(), type = schemaBar.elements.type.value;
      const opts = (schemaBar.elements.options.value || '').split(',').map((s) => s.trim()).filter(Boolean);
      const cfg = (type === 'select' || type === 'status') && opts.length ? { options: opts.map((l) => ({ id: l.toLowerCase().replace(/[^a-z0-9]+/g, '_'), label: l })) } : {};
      try {
        if (editingPropId) {
          const cur = ctx.getProps().find((p) => p.id === editingPropId);
          const payload = { name, config: cfg, ...(cur && cur.type !== 'title' && cur.type !== type ? { type } : {}) };
          let res;
          try { res = await patch(`/api/v1/properties/${enc(editingPropId)}`, payload); }
          catch (err) {
            if (err instanceof ApiError && err.status === 409 && await ask('Changing type may lose incompatible values. Continue?')) res = await patch(`/api/v1/properties/${enc(editingPropId)}`, { ...payload, confirm_lossy: true });
            else throw err;
          }
          if (res?.property && cur) { cur.name = res.property.name; cur.type = res.property.type; if (cfg.options) cur.options = cfg.options; }
          showToast(`Updated ${name}`);
        } else {
          const res = await post(`/api/v1/collections/${enc(model.collection_id)}/properties`, { name, type, config: cfg });
          if (res?.property) model.properties = [...ctx.getProps(), { id: res.property.id, name: res.property.name, type: res.property.type, options: cfg.options || [] }];
          showToast(`Added ${name}`);
        }
        ctx.setState({ editingPropId: '' });
        schemaBar.reset();
        schemaBar.classList.add('hidden');
        ctx.renderView();
      } catch (err) { fail(err); }
    });
    headerAnchor()?.after(schemaBar);

    filterBar = el('form', { className: 'db-schema-bar hidden', dataset: { dbFilterForm: '1' } },
      el('select', { className: 'select-compact', name: 'property_id', 'aria-label': 'Saved filter property' }),
      el('select', { className: 'select-compact', name: 'op', 'aria-label': 'Saved filter operator' },
        mkOpt('eq', 'Equals'), mkOpt('neq', 'Not equals'), mkOpt('contains', 'Contains')
      ),
      el('input', { className: 'input-compact', name: 'value', placeholder: 'Filter value…', required: true, 'aria-label': 'Saved filter value' }),
      mkBtn('btn-primary btn-xs', 'Add rule', { type: 'submit' }),
      mkBtn('btn-ghost btn-xs', 'Done', { onClick: () => filterBar.classList.add('hidden') })
    );
    filterBar.addEventListener('submit', async (e) => {
      e.preventDefault();
      const pid = filterBar.elements.property_id.value, op = filterBar.elements.op.value, val = (filterBar.elements.value.value || '').trim();
      if (!pid || !val) return;
      const next = [...getRules(), { property_id: pid, op, value: val }];
      filterBar.elements.value.value = '';
      filterBar.classList.add('hidden');
      await saveFilters(next);
    });
    (schemaBar || headerAnchor())?.after(filterBar);
  }

  filterChips = el('div', { className: 'db-tools hidden', dataset: { dbFilterChips: '1' } });
  (filterBar || schemaBar || headerAnchor())?.after(filterChips);

  pagerWrap = el('div', { className: 'add-block-wrap hidden', dataset: { dbPager: '1' } });
  section.append(pagerWrap);

  function syncFilterBarOptions() {
    if (!filterBar) return;
    const sel = filterBar.elements.property_id;
    const prev = sel.value;
    clearChildren(sel);
    const props = ctx.getProps();
    sel.append(...props.map((p) => mkOpt(p.id, p.name, p.id === prev)));
  }

  function syncFilterChips() {
    if (!filterChips) return;
    clearChildren(filterChips);
    const rules = getRules();
    filterChips.classList.toggle('hidden', !rules.length);
    if (!rules.length) return;
    const props = ctx.getProps();
    rules.forEach((rule, idx) => {
      const pname = props.find((p) => p.id === rule.property_id)?.name || 'Property';
      const chip = el('span', 'meta-pill',
        el('span', null, `${pname} ${OP_LABELS[rule.op] || rule.op} "${rule.value}"`),
        canEdit ? mkBtn('btn-ghost btn-xs', '×', {
          'aria-label': `Remove filter ${pname}`,
          dataset: { dbRmRule: String(idx) },
          onClick: () => saveFilters(getRules().filter((_, i) => i !== idx)),
        }) : null
      );
      filterChips.append(chip);
    });
  }

  function syncPager() {
    if (!pagerWrap) return;
    clearChildren(pagerWrap);
    const show = Boolean(model.has_more && model.next_cursor);
    pagerWrap.classList.toggle('hidden', !show);
    if (!show) return;
    const loaded = (model.rows || []).length, total = model.total_count || loaded;
    const label = loadingMore ? 'Loading more rows…' : `Load more rows (${loaded} of ${total})`;
    pagerWrap.append(mkBtn('btn-secondary btn-xs', label, { disabled: loadingMore, dataset: { dbLoadMore: '1' } }));
  }

  async function refreshRowsFromServer(viewParam) {
    if (!model.collection_id) return null;
    const st = ctx.getState();
    const vid = viewParam || model.active_view_id;
    if (!vid) return null;
    const q = [`view=${enc(vid)}`];
    if (st.activeFilter && st.activeFilter !== 'all') q.push(`filter=${enc(st.activeFilter)}`);
    const r = await get(`/api/v1/collections/${enc(model.collection_id)}/rows?${q.join('&')}`);
    if (r) {
      if (r.rows) model.rows = r.rows.map((x) => x.view_row || x);
      if (typeof r.total_count === 'number') model.total_count = r.total_count;
      model.has_more = Boolean(r.has_more);
      model.next_cursor = r.next_cursor || '';
      if (r.board_columns) model.board_counts = Object.fromEntries(r.board_columns.map((c) => [c.label, c.count]));
      const patchSt = {
        sortDir: r.sort_dir === 'desc' ? 'desc' : 'asc',
        ...(r.sort_by ? { activeSort: r.sort_by } : {}),
        ...(r.quick_filter ? { activeFilter: r.quick_filter } : {}),
      };
      if (r.view) {
        patchSt.groupById = r.view.group_by_property_id || '';
        patchSt.savedFilters = parseJsonArr(r.view.filters);
        patchSt.savedSorts = parseJsonArr(r.view.sorts);
        if (r.view.visible_property_ids) ctx.syncHiddenFromList(parseJsonArr(r.view.visible_property_ids));
      }
      ctx.setState(patchSt);
      ctx.renderView();
    }
    return r;
  }

  async function persistView(patchBody, refreshAfter = false) {
    if (!canEdit || !model.active_view_id) return;
    try {
      const res = await patch(`/api/v1/views/${enc(model.active_view_id)}`, patchBody);
      if (res?.view) {
        const patchSt = {};
        if ('filters' in res.view) patchSt.savedFilters = parseJsonArr(res.view.filters);
        if ('sorts' in res.view) patchSt.savedSorts = parseJsonArr(res.view.sorts);
        if ('group_by_property_id' in res.view) patchSt.groupById = res.view.group_by_property_id || '';
        ctx.setState(patchSt);
      }
      if (refreshAfter) await refreshRowsFromServer();
    } catch (err) { fail(err); }
  }

  async function saveFilters(nextRules) {
    ctx.setState({ savedFilters: nextRules });
    await persistView({ filters: nextRules }, true);
    ctx.renderView();
  }

  async function loadMoreRows() {
    if (loadingMore || !model.has_more || !model.next_cursor || !model.collection_id) return;
    loadingMore = true;
    syncPager();
    try {
      const st = ctx.getState();
      const q = [`view=${enc(model.active_view_id)}`, `cursor=${enc(model.next_cursor)}`];
      if (st.activeFilter && st.activeFilter !== 'all') q.push(`filter=${enc(st.activeFilter)}`);
      if (st.activeSort && st.activeSort !== 'id') q.push(`sort=${enc(st.activeSort)}`, `dir=${enc(st.sortDir || 'asc')}`);
      const r = await get(`/api/v1/collections/${enc(model.collection_id)}/rows?${q.join('&')}`);
      if (r?.rows) {
        const seen = new Set((model.rows || []).map((x) => x.page_id));
        const added = r.rows.map((x) => x.view_row || x).filter((x) => !seen.has(x.page_id));
        model.rows = [...(model.rows || []), ...added];
      }
      model.has_more = Boolean(r?.has_more);
      model.next_cursor = r?.next_cursor || '';
      if (typeof r?.total_count === 'number') model.total_count = r.total_count;
      ctx.renderView();
    } catch (err) { fail(err); }
    finally { loadingMore = false; syncPager(); }
  }

  function openSchemaBar(prop = null) {
    if (!schemaBar) return;
    ctx.setState({ editingPropId: prop ? prop.id : '' });
    schemaBar.elements.name.value = prop ? prop.name : '';
    schemaBar.elements.type.value = prop && prop.type !== 'title' ? prop.type : 'text';
    schemaBar.elements.type.disabled = prop?.type === 'title';
    schemaBar.elements.options.value = prop ? ctx.optLabels(prop).join(', ') : '';
    schemaBar.elements.submitBtn.textContent = prop ? 'Save' : 'Add';
    schemaBar.classList.remove('hidden');
    focusElement(schemaBar.elements.name);
  }

  function toggleSchemaBar() {
    if (!schemaBar) return;
    const { editingPropId } = ctx.getState();
    if (!schemaBar.classList.contains('hidden') && !editingPropId) schemaBar.classList.add('hidden');
    else openSchemaBar(null);
  }

  function toggleFilterBar() {
    if (!filterBar) return;
    syncFilterBarOptions();
    filterBar.classList.toggle('hidden');
    if (!filterBar.classList.contains('hidden')) focusElement(filterBar.elements.value);
  }

  async function deleteProp(pid, propName) {
    if (!canEdit || !await ask(`Delete "${propName}"?`)) return;
    try {
      await del(`/api/v1/properties/${enc(pid)}`);
      model.properties = ctx.getProps().filter((p) => p.id !== pid);
      ctx.hiddenCols.delete(pid);
      const st = ctx.getState();
      const nextSt = {
        savedFilters: (st.savedFilters || []).filter((f) => f.property_id !== pid),
      };
      if (st.activeSort === pid) { nextSt.activeSort = 'id'; nextSt.sortDir = 'asc'; }
      if (st.filterCol === pid) nextSt.filterCol = '';
      if (st.groupById === pid) nextSt.groupById = '';
      if (st.editingPropId === pid) {
        nextSt.editingPropId = '';
        schemaBar?.classList.add('hidden');
      }
      ctx.setState(nextSt);
      ctx.renderView();
      showToast('Deleted property');
    } catch (err) { fail(err); }
  }

  async function openRowPeek(rowId) {
    const r = ctx.rowById(rowId);
    if (!r) return;
    let panel = $('#row-peek-panel');
    if (!panel) {
      panel = el('aside', { id: 'row-peek-panel', className: 'row-peek-panel', role: 'dialog', 'aria-label': 'Row details' });
      panel.addEventListener('focusout', (e) => ctx.handleEditFocusOut(e, true));
      panel.addEventListener('change', (e) => ctx.handleEditChange(e, true));
      document.body.append(panel);
    }
    clearChildren(panel);
    const bodyBox = el('div', 'row-peek-body', el('div', 'task-due-cell', 'Loading…'));
    panel.append(
      el('div', 'row-peek-head', el('span', 'task-id', r.row_code), el('a', { className: 'btn btn-ghost btn-xs', href: r.href, textContent: 'Open full page ↗' }), mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Close peek panel', onClick: () => panel.remove() })),
      el('h3', 'row-peek-title', r.title),
      el('div', 'row-peek-props', ctx.getProps().map((p) => el('div', 'row-peek-field', el('span', 'row-peek-label', p.name), ctx.mkCellNode(r, p, true)))),
      bodyBox
    );
    try {
      const snap = await get(`/api/v1/pages/${enc(r.page_id)}/snapshot`);
      clearChildren(bodyBox);
      const blks = (snap?.blocks || []).filter((b) => (b.plain_text || '').trim());
      if (!blks.length) bodyBox.append(el('p', 'task-due-cell', 'No body notes yet.'));
      else for (const b of blks.slice(0, 12)) bodyBox.append(el('p', 'row-peek-p', b.plain_text));
    } catch { clearChildren(bodyBox); }
  }

  function renderColsMenu() {
    if (!colsPop) return;
    clearChildren(colsPop);
    for (const p of ctx.getProps().filter((x) => x.type !== 'title')) {
      colsPop.append(el('label', 'db-col-opt',
        el('input', { type: 'checkbox', checked: !ctx.hiddenCols.has(p.id), onChange: async (e) => {
          e.target.checked ? ctx.hiddenCols.delete(p.id) : ctx.hiddenCols.add(p.id);
          ctx.renderView();
          if (canEdit && model.active_view_id) {
            try { await patch(`/api/v1/views/${enc(model.active_view_id)}`, { visible_property_ids: ctx.visProps().map((x) => x.id) }); } catch (err) { fail(err); }
          }
        } }),
        el('span', null, p.name)
      ));
    }
  }

  async function renameView() {
    if (!canEdit || !model.active_view_id || !tabsWrap) return;
    const curTab = $(`.view-tab[data-db-view-id="${CSS.escape(model.active_view_id)}"]`, tabsWrap);
    const next = ((await ask('Rename view', curTab?.textContent || '')) || '').trim();
    if (!next) return;
    try {
      await patch(`/api/v1/views/${enc(model.active_view_id)}`, { name: next });
      if (curTab) curTab.textContent = next;
      showToast('Renamed view');
    } catch (err) { fail(err); }
  }

  async function deleteView() {
    if (!canEdit || !model.active_view_id || !tabsWrap) return;
    if ($$('.view-tab', tabsWrap).length <= 1 || !await ask('Delete this view?')) return;
    const vid = model.active_view_id, curTab = $(`.view-tab[data-db-view-id="${CSS.escape(vid)}"]`, tabsWrap);
    try {
      await del(`/api/v1/views/${enc(vid)}`);
      curTab?.remove();
      $$('.view-tab', tabsWrap)[0]?.click();
      showToast('Deleted view');
    } catch (err) { fail(err); }
  }

  async function addView() {
    if (!canEdit || !tabsWrap) return;
    const kinds = ['table', 'board', 'list'], { activeKind } = ctx.getState();
    const k = kinds[(kinds.indexOf(activeKind) + 1) % 3], name = `${k[0].toUpperCase() + k.slice(1)} ${$$('.view-tab', tabsWrap).length + 1}`;
    try {
      const res = await post(`/api/v1/collections/${enc(model.collection_id)}/views`, { name, kind: k });
      if (!res?.view) return;
      const tab = el('a', { className: 'view-tab', href: '#', role: 'tab', 'aria-selected': 'false', textContent: res.view.name, dataset: { dbViewId: res.view.id, dbViewKind: res.view.kind } });
      tabsWrap.append(tab);
      tab.click();
      showToast(`Created ${res.view.name}`);
    } catch (err) { fail(err); }
  }

  syncFilterChips();
  syncPager();

  return {
    openSchemaBar, toggleSchemaBar, toggleFilterBar, deleteProp, openRowPeek,
    renderColsMenu, renameView, deleteView, addView, persistView,
    refreshRowsFromServer, loadMoreRows, syncFilterChips, syncPager,
  };
}

export default { initDBControls };
