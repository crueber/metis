// D3 Embedded Database & Row Properties Island (<= 9 KiB gzip, zero innerHTML).

import { ApiError, patch, post } from '../js/api.js';
import { $, $$, clearChildren, el, focusElement } from '../js/dom.js';
import { showToast } from '../js/toast.js';

const FILTER_CYCLE = ['all', 'active', 'done'];
const SORT_CYCLE = ['id', 'status', 'priority'];
const STATUS_ORDER = { 'To Do': 0, 'In Progress': 1, Done: 2 };
const BOARD_COLUMNS = [
  { key: 'To Do', cls: 'st-todo' },
  { key: 'In Progress', cls: 'st-progress' },
  { key: 'Done', cls: 'st-done' },
];

function statusClassFor(status) {
  if (status === 'In Progress') return 'st-progress';
  if (status === 'Done') return 'st-done';
  return 'st-todo';
}

function capitalizeFilter(f) {
  if (f === 'active') return 'Active';
  if (f === 'done') return 'Done';
  return 'All';
}

function capitalizeSort(s) {
  if (s === 'status') return 'Status';
  if (s === 'priority') return 'Priority';
  return 'ID';
}

function unwrapCellValue(raw) {
  if (raw == null) return '';
  if (typeof raw !== 'string') return String(raw);
  const trimmed = raw.trim();
  if (trimmed === 'null') return '';
  if (trimmed.startsWith('"') && trimmed.endsWith('"')) {
    try {
      const parsed = JSON.parse(trimmed);
      return parsed == null ? '' : String(parsed);
    } catch { /* fall through */ }
  }
  return raw;
}

function filterAndSortRows(rows, filter, sort) {
  let list = (rows || []).slice();
  if (filter === 'active') list = list.filter((r) => r.status !== 'Done');
  else if (filter === 'done') list = list.filter((r) => r.status === 'Done');

  if (sort === 'status') {
    list.sort((a, b) => (STATUS_ORDER[a.status] ?? 9) - (STATUS_ORDER[b.status] ?? 9) || a.row_code.localeCompare(b.row_code));
  } else if (sort === 'priority') {
    list.sort((a, b) => (a.priority || 'ZZ').localeCompare(b.priority || 'ZZ') || a.row_code.localeCompare(b.row_code));
  } else {
    list.sort((a, b) => (a.row_code || '').localeCompare(b.row_code || ''));
  }
  return list;
}

function renderStatusPill(status) {
  const label = status || 'To Do';
  return el('span', { className: `status-pill ${statusClassFor(label)}` },
    el('span', { className: 'status-dot', 'aria-hidden': 'true' }),
    label
  );
}

function renderPriorityTag(prio) {
  if (!prio) return el('span', { className: 'task-due-cell', textContent: '—' });
  const isP0 = prio === 'P0' || prio === 'High';
  return el('span', { className: `prio-tag${isP0 ? ' prio-p0' : ''}`, textContent: prio });
}

function initDatabaseIsland(section) {
  if (section.dataset.dbMounted === '1') return;
  section.dataset.dbMounted = '1';
  const bootEl = $('.db-bootstrap', section);
  if (!bootEl) return;

  let model;
  try {
    model = JSON.parse(bootEl.textContent || '{}');
  } catch {
    return;
  }

  const canEdit = section.dataset.canEdit === 'true' && model.can_edit !== false;
  let activeKind = model.active_kind || 'table';
  let activeFilter = model.active_filter || 'all';
  let activeSort = model.active_sort || 'id';
  let dragRowId = null;

  const container = $('[data-db-container]', section);
  const filterBtn = $('[data-db-filter]', section);
  const sortBtn = $('[data-db-sort]', section);

  function renderView() {
    if (!container) return;
    clearChildren(container);
    const rows = filterAndSortRows(model.rows, activeFilter, activeSort);

    if (activeKind === 'board') {
      const board = el('div', { className: 'db-board' });
      for (const col of BOARD_COLUMNS) {
        const items = rows.filter((r) => (r.status || 'To Do') === col.key);
        const colEl = el('div', { className: 'board-col', dataset: { boardStatus: col.key } },
          el('div', { className: 'board-col-header' },
            renderStatusPill(col.key),
            el('span', { className: 'board-count', textContent: String(items.length) })
          )
        );
        if (items.length === 0) {
          colEl.appendChild(el('div', { className: 'board-empty', textContent: 'No items' }));
        } else {
          for (const r of items) {
            const footRight = el('span', { className: 'board-card-meta' },
              r.priority ? renderPriorityTag(r.priority) : null,
              r.owner_initials ? el('span', { className: `owner-mini ${r.owner_color || 'av-l'}`, title: r.owner_name || '', textContent: r.owner_initials }) : null
            );
            colEl.appendChild(el('article', {
              className: 'board-card',
              draggable: canEdit ? 'true' : null,
              dataset: { rowPageId: r.page_id },
            },
              el('a', { className: 'board-card-title', href: r.href, textContent: r.title }),
              el('div', { className: 'board-card-foot' },
                el('span', { className: 'task-id', textContent: r.row_code }),
                footRight
              )
            ));
          }
        }
        board.appendChild(colEl);
      }
      container.appendChild(board);
      return;
    }

    if (activeKind === 'list') {
      if (rows.length === 0) {
        container.appendChild(el('div', { className: 'empty-card', textContent: model.rows?.length ? 'No items' : 'No tasks yet' }));
        return;
      }
      const listEl = el('div', { className: 'db-list' });
      for (const r of rows) {
        listEl.appendChild(el('div', { className: 'db-list-row', dataset: { rowPageId: r.page_id } },
          el('div', { className: 'db-list-left' },
            el('span', { className: 'task-id', textContent: r.row_code }),
            el('a', { className: 'task-title-cell', href: r.href, textContent: r.title })
          ),
          el('div', { className: 'db-list-right' },
            r.priority ? renderPriorityTag(r.priority) : null,
            renderStatusPill(r.status),
            r.owner_initials ? el('span', { className: `owner-mini ${r.owner_color || 'av-l'}`, title: r.owner_name || '', textContent: r.owner_initials }) : null
          )
        ));
      }
      container.appendChild(listEl);
      return;
    }

    // Table view
    if (rows.length === 0) {
      const emptyBox = el('div', { className: 'empty-card' },
        el('span', { textContent: model.rows?.length ? 'No items' : 'No tasks yet.' }),
        !model.rows?.length && canEdit
          ? el('button', { className: 'btn btn-primary btn-xs', type: 'button', textContent: 'New task', dataset: { dbAddRow: '' } })
          : null
      );
      container.appendChild(emptyBox);
      return;
    }
    const tbody = el('tbody');
    const prioProp = (model.properties || []).find((p) => p.type === 'select' || (p.name || '').toLowerCase() === 'priority');
    const dueProp = (model.properties || []).find((p) => p.type === 'date' || (p.name || '').toLowerCase() === 'due');
    const prioOpts = prioProp?.options?.length
      ? ['', ...prioProp.options.map((o) => o.label || o.name || o.id)]
      : ['', 'P0', 'P1', 'P2'];
    const extraProps = (model.properties || []).filter((p) => !['title', 'status', 'person'].includes(p.type) && p.id !== prioProp?.id && p.id !== dueProp?.id);

    for (const r of rows) {
      const titleCell = canEdit
        ? el('td', { className: 'task-title-cell' },
            el('span', {
              className: 'db-cell-editable',
              contenteditable: 'plaintext-only',
              spellcheck: 'false',
              role: 'textbox',
              'aria-label': `Edit ${r.row_code} title`,
              textContent: r.title,
              dataset: { rowPageId: r.page_id, initialValue: r.title },
            }))
        : el('td', { className: 'task-title-cell' }, el('a', { href: r.href, textContent: r.title }));

      const statusCell = canEdit
        ? el('td', null,
            el('select', { className: 'select-compact', 'aria-label': `Status for ${r.row_code}`, dataset: { rowStatusSelect: r.page_id, currentStatus: r.status || 'To Do' } },
              BOARD_COLUMNS.map((c) => el('option', { value: c.key, selected: (r.status || 'To Do') === c.key, textContent: c.key }))
            ))
        : el('td', null, renderStatusPill(r.status));

      const curPrio = unwrapCellValue(r.priority || '');
      const rowPrioOpts = curPrio && !prioOpts.includes(curPrio) ? [...prioOpts, curPrio] : prioOpts;
      const prioCell = canEdit && prioProp
        ? el('td', null,
            el('select', { className: 'select-compact', 'aria-label': `Priority for ${r.row_code}`, dataset: { rowPropSelect: r.page_id, propId: prioProp.id, prevVal: curPrio } },
              rowPrioOpts.map((opt) => el('option', { value: opt, selected: curPrio === opt, textContent: opt || '—' }))
            ))
        : el('td', null, renderPriorityTag(curPrio));

      const dueExisting = dueProp ? r.cells?.find((c) => c.property_id === dueProp.id) : null;
      const dueVal = unwrapCellValue(dueExisting?.raw_value || '');
      const dueCell = canEdit && dueProp
        ? el('td', null, el('input', { className: 'db-cell-input', type: 'date', value: dueVal, 'aria-label': `Due date for ${r.row_code}`, dataset: { rowPropInput: r.page_id, propId: dueProp.id, propType: 'date', prevVal: dueVal } }))
        : (canEdit ? el('td', { className: 'task-due-cell', textContent: r.due_label || '—' }) : null);

      const extraCells = extraProps.map((ep) => {
        const cell = r.cells?.find((c) => c.property_id === ep.id);
        const val = unwrapCellValue(cell?.raw_value || '');
        if (!canEdit) return el('td', { textContent: cell?.display_text || '—' });
        if (ep.type === 'checkbox') {
          return el('td', null, el('input', { className: 'db-cell-check', type: 'checkbox', checked: Boolean(cell?.checked || val === 'true'), 'aria-label': `${ep.name} for ${r.row_code}`, dataset: { rowPropCheck: r.page_id, propId: ep.id } }));
        }
        if (ep.type === 'select') {
          const baseOpts = ep.options?.length ? ['', ...ep.options.map((o) => o.label || o.name || o.id)] : [''];
          const opts = val && !baseOpts.includes(val) ? [...baseOpts, val] : baseOpts;
          return el('td', null, el('select', {
            className: 'select-compact',
            'aria-label': `${ep.name} for ${r.row_code}`,
            dataset: { rowPropSelect: r.page_id, propId: ep.id, prevVal: val },
          }, opts.map((opt) => el('option', { value: opt, selected: val === opt, textContent: opt || '—' }))));
        }
        return el('td', null, el('input', {
          className: 'db-cell-input',
          type: ep.type === 'number' ? 'number' : (ep.type === 'date' ? 'date' : 'text'),
          value: val,
          'aria-label': `${ep.name} for ${r.row_code}`,
          dataset: { rowPropInput: r.page_id, propId: ep.id, propType: ep.type, prevVal: val },
        }));
      });

      const tr = el('tr', { dataset: { rowPageId: r.page_id } },
        el('td', { className: 'task-id' }, el('a', { href: r.href, textContent: r.row_code })),
        titleCell,
        statusCell,
        el('td', null, r.owner_name
          ? el('span', { className: 'owner-chip' },
              el('span', { className: `owner-mini ${r.owner_color || 'av-l'}`, 'aria-hidden': 'true', textContent: r.owner_initials }),
              el('span', { textContent: r.owner_name }))
          : el('span', { className: 'task-due-cell', textContent: '—' })),
        prioCell,
        dueCell,
        ...extraCells
      );
      tbody.appendChild(tr);
    }

    container.appendChild(el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Database table' },
      el('table', { className: 'db-table' },
        el('thead', null, el('tr', null,
          el('th', { textContent: 'ID' }),
          el('th', { textContent: 'Task' }),
          el('th', { textContent: 'Status' }),
          el('th', { textContent: 'Owner' }),
          el('th', { textContent: 'Priority' }),
          canEdit ? el('th', { textContent: 'Due' }) : null,
          ...extraProps.map((ep) => el('th', { textContent: ep.name }))
        )),
        tbody
      )
    ));
  }

  function syncRowCellCache(rowPageId, values, res) {
    const row = (model.rows || []).find((r) => r.page_id === rowPageId);
    if (!row) return;
    row.cells = row.cells || [];
    const updatedMap = new Map((res?.values || []).map((v) => [v.property_id, v]));
    for (const item of values) {
      let cell = row.cells.find((c) => c.property_id === item.property_id);
      if (!cell) {
        cell = { property_id: item.property_id, version: 0 };
        row.cells.push(cell);
      }
      const srv = updatedMap.get(item.property_id);
      cell.version = srv?.version ?? ((cell.version || 0) + 1);
      if (typeof item.value === 'boolean') {
        cell.checked = item.value;
        cell.raw_value = item.value ? 'true' : 'false';
        cell.display_text = item.value ? 'Yes' : 'No';
      } else {
        cell.raw_value = item.value == null ? '' : String(item.value);
        cell.display_text = cell.raw_value;
      }
    }
  }

  async function patchRowValues(rowPageId, values, onRollback) {
    try {
      const res = await patch(`/api/v1/rows/${encodeURIComponent(rowPageId)}/values`, { values });
      syncRowCellCache(rowPageId, values, res);
      showToast('Updated row');
    } catch (err) {
      if (onRollback) onRollback();
      showToast(err instanceof ApiError && err.status === 409 ? 'This row changed. Reload to see the latest.' : (err instanceof ApiError ? err.message : 'Unable to update row'));
    }
  }

  section.addEventListener('click', async (e) => {
    const tab = e.target.closest?.('.view-tab[data-db-view-kind]');
    if (tab) {
      e.preventDefault();
      activeKind = tab.dataset.dbViewKind || 'table';
      const viewId = tab.dataset.dbViewId || '';
      if (viewId) model.active_view_id = viewId;
      $$('.view-tab', section).forEach((t) => {
        const isAct = t === tab;
        t.classList.toggle('active', isAct);
        t.setAttribute('aria-selected', isAct ? 'true' : 'false');
      });
      renderView();
      const embedBlock = section.closest?.('[data-block-id]');
      if (embedBlock && viewId) {
        document.dispatchEvent(new CustomEvent('metis:db-view-change', { detail: { blockId: embedBlock.dataset.blockId, viewId } }));
      }
      return;
    }

    if (e.target.closest?.('[data-db-filter]')) {
      activeFilter = FILTER_CYCLE[(FILTER_CYCLE.indexOf(activeFilter) + 1) % FILTER_CYCLE.length];
      if (filterBtn) filterBtn.textContent = `Filter: ${capitalizeFilter(activeFilter)}`;
      renderView();
      return;
    }

    if (e.target.closest?.('[data-db-sort]')) {
      activeSort = SORT_CYCLE[(SORT_CYCLE.indexOf(activeSort) + 1) % SORT_CYCLE.length];
      if (sortBtn) sortBtn.textContent = `Sort: ${capitalizeSort(activeSort)}`;
      renderView();
      return;
    }

    if (e.target.closest?.('[data-db-add-row]') && canEdit) {
      const title = 'Untitled task';
      try {
        const res = await post(`/api/v1/collections/${encodeURIComponent(model.collection_id)}/rows`, { title });
        if (res?.row) {
          model.rows = model.rows || [];
          model.rows.push({
            page_id: res.row.page_id,
            row_code: res.row.row_code || 'NEW',
            title: res.row.title || title,
            href: res.row.href || `/w/${encodeURIComponent(model.workspace_slug || '')}/p/${encodeURIComponent(res.row.page_id)}`,
            status: 'To Do',
            status_class: 'st-todo',
            version: 1,
          });
          renderView();
          const created = $(`[data-row-page-id="${CSS.escape(res.row.page_id)}"] .db-cell-editable`, container);
          if (created) focusElement(created);
          showToast(`Added ${res.row.row_code || 'row'}`);
        }
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to add row');
      }
    }
  });

  section.addEventListener('keydown', (e) => {
    const cell = e.target.closest?.('.db-cell-editable');
    if (cell) {
      if (e.key === 'Enter') {
        e.preventDefault();
        cell.blur();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cell.textContent = cell.dataset.initialValue || '';
        cell.blur();
      }
      return;
    }
    const inp = e.target.closest?.('[data-row-prop-input]');
    if (inp) {
      if (e.key === 'Enter') {
        e.preventDefault();
        inp.blur();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        inp.value = inp.dataset.prevVal || '';
        inp.blur();
      }
    }
  });

  section.addEventListener('focusout', (e) => {
    const inp = e.target.closest?.('[data-row-prop-input]');
    if (inp && canEdit) {
      const rowId = inp.dataset.rowPropInput;
      const propId = inp.dataset.propId;
      const prev = inp.dataset.prevVal || '';
      const raw = inp.value;
      if (raw === prev) return;
      const val = inp.dataset.propType === 'number' ? (raw === '' ? null : Number(raw)) : (raw || null);
      const row = (model.rows || []).find((r) => r.page_id === rowId);
      const existing = row?.cells?.find((c) => c.property_id === propId);
      inp.dataset.prevVal = raw;
      patchRowValues(rowId, [{ property_id: propId, value: val, expected_version: existing?.version }], () => {
        inp.value = prev;
        inp.dataset.prevVal = prev;
      });
      return;
    }
    const cell = e.target.closest?.('.db-cell-editable');
    if (!cell || !canEdit) return;
    const nextVal = (cell.textContent || '').trim() || 'Untitled';
    const prevVal = cell.dataset.initialValue || '';
    cell.textContent = nextVal;
    if (nextVal === prevVal) return;

    const rowId = cell.dataset.rowPageId;
    const titleProp = (model.properties || []).find((p) => p.type === 'title');
    if (!rowId || !titleProp) return;
    const row = (model.rows || []).find((r) => r.page_id === rowId);
    const existing = row?.cells?.find((c) => c.property_id === titleProp.id);

    cell.dataset.initialValue = nextVal;
    if (row) row.title = nextVal;
    patchRowValues(rowId, [{ property_id: titleProp.id, value: nextVal, expected_version: existing?.version }], () => {
      cell.textContent = prevVal;
      cell.dataset.initialValue = prevVal;
      if (row) row.title = prevVal;
    });
  });

  section.addEventListener('change', (e) => {
    const propSel = e.target.closest?.('[data-row-prop-select]');
    if (propSel && canEdit) {
      const rowId = propSel.dataset.rowPropSelect;
      const propId = propSel.dataset.propId;
      const prev = propSel.dataset.prevVal || '';
      const next = propSel.value;
      const row = (model.rows || []).find((r) => r.page_id === rowId);
      const existing = row?.cells?.find((c) => c.property_id === propId);
      propSel.dataset.prevVal = next;
      if (row) { row.priority = next; row.priority_class = next === 'P0' || next === 'High' ? 'prio-p0' : ''; }
      patchRowValues(rowId, [{ property_id: propId, value: next || null, expected_version: existing?.version }], () => {
        propSel.value = prev;
        propSel.dataset.prevVal = prev;
        if (row) row.priority = prev;
      });
      return;
    }
    const propChk = e.target.closest?.('[data-row-prop-check]');
    if (propChk && canEdit) {
      const rowId = propChk.dataset.rowPropCheck;
      const propId = propChk.dataset.propId;
      const row = (model.rows || []).find((r) => r.page_id === rowId);
      const existing = row?.cells?.find((c) => c.property_id === propId);
      const next = propChk.checked;
      patchRowValues(rowId, [{ property_id: propId, value: next, expected_version: existing?.version }], () => {
        propChk.checked = !next;
      });
      return;
    }
    const sel = e.target.closest?.('[data-row-status-select]');
    if (!sel || !canEdit) return;
    const rowId = sel.dataset.rowStatusSelect;
    const prev = sel.dataset.currentStatus || 'To Do';
    const next = sel.value;
    const statusProp = (model.properties || []).find((p) => p.type === 'status');
    const row = (model.rows || []).find((r) => r.page_id === rowId);
    if (!statusProp || !rowId) return;
    const existing = row?.cells?.find((c) => c.property_id === statusProp.id);

    sel.dataset.currentStatus = next;
    if (row) { row.status = next; row.status_class = statusClassFor(next); }
    patchRowValues(rowId, [{ property_id: statusProp.id, value: next, expected_version: existing?.version }], () => {
      sel.value = prev;
      sel.dataset.currentStatus = prev;
      if (row) { row.status = prev; row.status_class = statusClassFor(prev); }
    });
  });

  section.addEventListener('dragstart', (e) => {
    const card = e.target.closest?.('.board-card[data-row-page-id]');
    if (!card || !canEdit) return;
    dragRowId = card.dataset.rowPageId;
    e.dataTransfer?.setData('text/plain', dragRowId);
  });

  section.addEventListener('dragover', (e) => {
    if (!dragRowId) return;
    const col = e.target.closest?.('.board-col[data-board-status]');
    if (col) {
      e.preventDefault();
      $$('.board-col.is-drag-over', section).forEach((c) => { if (c !== col) c.classList.remove('is-drag-over'); });
      col.classList.add('is-drag-over');
    }
  });

  section.addEventListener('dragleave', (e) => {
    const col = e.target.closest?.('.board-col[data-board-status]');
    if (col && !col.contains(e.relatedTarget)) col.classList.remove('is-drag-over');
  });

  section.addEventListener('dragend', () => {
    dragRowId = null;
    $$('.board-col.is-drag-over', section).forEach((c) => c.classList.remove('is-drag-over'));
  });

  section.addEventListener('drop', (e) => {
    $$('.board-col.is-drag-over', section).forEach((c) => c.classList.remove('is-drag-over'));
    if (!dragRowId) return;
    const col = e.target.closest?.('.board-col[data-board-status]');
    const rowId = dragRowId;
    dragRowId = null;
    if (!col) return;
    e.preventDefault();
    const nextStatus = col.dataset.boardStatus;
    const row = (model.rows || []).find((r) => r.page_id === rowId);
    const statusProp = (model.properties || []).find((p) => p.type === 'status');
    if (!row || !statusProp || row.status === nextStatus) return;
    const prevStatus = row.status;
    const existing = row.cells?.find((c) => c.property_id === statusProp.id);
    row.status = nextStatus;
    row.status_class = statusClassFor(nextStatus);
    renderView();
    patchRowValues(rowId, [{ property_id: statusProp.id, value: nextStatus, expected_version: existing?.version }], () => {
      row.status = prevStatus;
      row.status_class = statusClassFor(prevStatus);
      renderView();
    });
  });

  renderView();
}

for (const sec of $$('[data-island="dbview"]')) {
  initDatabaseIsland(sec);
}

document.addEventListener('metis:mount-dbview', (e) => {
  if (e.detail?.element) initDatabaseIsland(e.detail.element);
});
