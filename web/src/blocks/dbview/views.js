// Lazy-loaded DB parity views: Calendar, Gallery, and Timeline (<= 24 KiB gzip, zero innerHTML).

import { post, scopeUrl } from '../../js/api.js';
import { btn as mkBtn, clearChildren, el, enc, focusElement, hit } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const WEEKDAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const viewStates = new WeakMap();
const avClass = (c) => { const k = (c || '').trim().toLowerCase(); return /^av-[lehm]$/.test(k) ? k : { slate: 'av-e', blue: 'av-e', '#5e6b8a': 'av-e', '#5b6068': 'av-e', sage: 'av-h', green: 'av-h', '#4b755f': 'av-h', plum: 'av-m', purple: 'av-m', '#8b5e73': 'av-m' }[k] || 'av-l'; };
const statusClassFor = (s) => (/progress|doing|reference|medium/i.test(s || '') ? 'st-progress' : /^(done|archive|complete)$/i.test(s || '') ? 'st-done' : 'st-todo');

function renderMetaNode(ctx, row, prop) {
  const val = ctx.cellValFor(row, prop);
  if (!val) return null;
  const c = ctx.cellOf(row, prop.id);
  if (prop.type === 'status' || prop.type === 'select') return ctx.renderPill(val);
  if (prop.type === 'multi_select') return el('div', 'db-tags', (c?.tags || []).map((t) => el('span', `db-tag${t.color ? ` db-tag-${t.color}` : ''}`, t.label)));
  if (prop.type === 'checkbox') return el('span', 'db-meta-pill', `✓ ${prop.name}`);
  if (prop.type === 'person') {
    const rawId = String(c?.raw_value || '').replace(/^"|"$/g, '') || row.owner_id || '';
    const mem = (ctx.model.members || []).find((m) => m.id === rawId);
    return el('span', { className: `owner-mini ${avClass(mem?.color || row.owner_color)}`, title: val, textContent: mem?.initials || val[0].toUpperCase() });
  }
  if (c?.has_bar) return el('div', 'db-bar-wrap', el('progress', { className: 'db-progress', value: c.bar_percent || 0, max: 100 }), el('span', 'db-bar-label', val));
  if (c?.url) return el('a', { className: 'db-link', href: c.url, textContent: val, ...(prop.type === 'url' ? { target: '_blank', rel: 'noopener noreferrer' } : {}) });
  return el('span', 'db-meta-pill', val);
}

export function renderBoardView(ctx) {
  const { model, canEdit, container, rows } = ctx;
  const props = ctx.visProps(), gp = ctx.getGroupProp();
  if (!gp) {
    container.append(el('div', 'empty-card', el('span', null, 'Add a Select or Status property for Board view.'), canEdit ? mkBtn('btn-primary btn-xs', '+ Property', { dataset: { dbToggleProp: '' } }) : null));
    return;
  }
  const labels = ctx.optLabels(gp), colKeys = [...labels], lbls = ctx.rowLabels(rows);
  if (rows.some((r) => { const v = ctx.cellValFor(r, gp); return !v || !labels.includes(v); })) colKeys.push('');
  const board = el('div', 'db-board'), cardProps = props.filter((p) => p.type !== 'title' && p.id !== gp.id);
  let dragRowId = null;
  const clearDrag = () => board.querySelectorAll('.board-col.is-drag-over').forEach((c) => c.classList.remove('is-drag-over'));
  const moveRow = (rowId, nextVal) => {
    const row = ctx.rowById(rowId);
    if (!row) return;
    const prevVal = ctx.cellValFor(row, gp);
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
    setLocal(nextVal); bumpCounts(prevVal, nextVal); ctx.renderView();
    ctx.patchProp(rowId, gp.id, nextVal || null, () => { setLocal(prevVal); bumpCounts(nextVal, prevVal); ctx.renderView(); });
  };

  colKeys.forEach((key, ci) => {
    const items = rows.filter((r) => { const v = ctx.cellValFor(r, gp); return key === '' ? (!v || !labels.includes(v)) : v === key; });
    const cnt = ctx.noFilters && model.board_counts && (model.total_count || 0) > (model.rows || []).length && key in model.board_counts ? model.board_counts[key] : items.length;
    const colEl = el('div', { className: 'board-col', dataset: { boardStatus: key } }, el('div', 'board-col-header', ctx.renderPill(key), el('span', 'board-count', String(cnt))));
    if (!items.length) colEl.append(el('div', 'board-empty', 'No items'));
    else for (const r of items) {
      const rl = lbls.get(r.page_id);
      const mv = canEdit ? el('span', 'board-card-move',
        ci > 0 ? mkBtn('btn-ghost board-move-btn', '←', { 'aria-label': `Move ${rl} to ${colKeys[ci - 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci - 1] } }) : null,
        ci < colKeys.length - 1 ? mkBtn('btn-ghost board-move-btn', '→', { 'aria-label': `Move ${rl} to ${colKeys[ci + 1] || 'Uncategorized'}`, dataset: { boardMove: r.page_id, targetStatus: colKeys[ci + 1] } }) : null
      ) : null;
      colEl.append(el('article', { className: 'board-card', draggable: canEdit ? 'true' : null, dataset: { rowPageId: r.page_id } },
        el('a', { className: 'board-card-title', href: r.href, textContent: r.title }),
        el('div', 'board-card-foot', el('span', 'task-id', r.row_code), el('span', 'board-card-meta', ctx.peekBtnFor(r, rl, 'btn-ghost board-move-btn'), mv, ...cardProps.map((p) => renderMetaNode(ctx, r, p)).filter(Boolean).slice(0, 3)))
      ));
    }
    board.append(colEl);
  });

  if (canEdit) {
    board.addEventListener('click', (e) => {
      const mb = hit(e, '[data-board-move]');
      if (!mb) return;
      const mid = mb.dataset.boardMove;
      moveRow(mid, mb.dataset.targetStatus);
      focusElement(container.querySelector(`.board-card[data-row-page-id="${CSS.escape(mid)}"] [data-board-move], .board-card[data-row-page-id="${CSS.escape(mid)}"] a`));
    });
    board.addEventListener('dragstart', (e) => { const c = hit(e, '.board-card[data-row-page-id]'); if (c) { dragRowId = c.dataset.rowPageId; e.dataTransfer?.setData('text/plain', dragRowId); } });
    board.addEventListener('dragover', (e) => { const c = dragRowId && hit(e, '.board-col[data-board-status]'); if (c) { e.preventDefault(); clearDrag(); c.classList.add('is-drag-over'); } });
    board.addEventListener('dragleave', (e) => { const c = hit(e, '.board-col[data-board-status]'); if (c && !c.contains(e.relatedTarget)) c.classList.remove('is-drag-over'); });
    board.addEventListener('dragend', () => { dragRowId = null; clearDrag(); });
    board.addEventListener('drop', (e) => { clearDrag(); const col = dragRowId && hit(e, '.board-col[data-board-status]'), rid = dragRowId; dragRowId = null; if (col) { e.preventDefault(); moveRow(rid, col.dataset.boardStatus); } });
  }
  container.append(board);
}

export function renderListView(ctx) {
  const { container, rows } = ctx;
  if (!rows.length) {
    container.append(el('div', 'empty-card', (ctx.model.rows || []).length ? 'No matching rows' : 'No rows yet.'));
    return;
  }
  const lbls = ctx.rowLabels(rows), metaProps = ctx.visProps().filter((p) => p.type !== 'title');
  container.append(el('div', 'db-list', rows.map((r) => el('div', { className: 'db-list-row', dataset: { rowPageId: r.page_id } },
    el('div', 'db-list-left', el('span', 'task-id', r.row_code), el('a', { className: 'task-title-cell', href: r.href, textContent: r.title })),
    el('div', 'db-list-right', ctx.peekBtnFor(r, lbls.get(r.page_id)), ...metaProps.map((p) => renderMetaNode(ctx, r, p)).filter(Boolean))
  ))));
}

const parseDay = (s) => {
  const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(s || ''));
  return m ? Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : NaN;
};
const fmtDay = (ms) => new Date(ms).toISOString().slice(0, 10);
const addDays = (s, n) => fmtDay(parseDay(s) + n * 86400000);
const diffDays = (a, b) => Math.round((parseDay(b) - parseDay(a)) / 86400000);
const todayDay = () => {
  const d = new Date();
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
};
const mkOpt = (value, textContent, selected = false) => el('option', { value, selected, textContent });

function getStateFor(ctx) {
  let st = viewStates.get(ctx.model);
  if (!st) {
    const opts = ctx.model.view_options || {};
    st = {
      calMode: opts.calendar_mode === 'week' ? 'week' : 'month',
      calAnchor: todayDay(),
      expandedCalWeeks: new Set(),
      tlZoom: ['day', 'week', 'month'].includes(opts.timeline_zoom) ? opts.timeline_zoom : 'week',
      tlAnchor: todayDay(),
    };
    viewStates.set(ctx.model, st);
  }
  return st;
}

function getDateProps(props) {
  return props.filter((p) => p.type === 'date' || p.type === 'created_time' || p.type === 'last_edited_time');
}

function resolveDateProp(ctx) {
  const dateProps = getDateProps(ctx.getProps());
  const wanted = ctx.model.view_options?.date_property_id || '';
  if (wanted) {
    const match = dateProps.find((p) => p.id === wanted);
    if (match) return match;
  }
  const withData = dateProps.find((p) => p.type === 'date' && (ctx.rows || []).some((r) => rowDates(ctx, r, p).start));
  return withData || dateProps.find((p) => p.type === 'date') || dateProps[0] || null;
}

function rowDates(ctx, row, prop) {
  if (!prop) return { start: '', end: '' };
  const c = ctx.cellOf(row, prop.id);
  let start = c?.date_start || '';
  let end = c?.date_end || '';
  if (!start && c?.raw_value) {
    const raw = String(c.raw_value).trim();
    if (raw.startsWith('{')) {
      try {
        const dr = JSON.parse(raw);
        if (dr?.start) start = dr.start.slice(0, 10);
        if (dr?.end) end = dr.end.slice(0, 10);
      } catch {}
    } else {
      const unq = raw.replace(/^"|"$/g, '');
      if (/^\d{4}-\d{2}-\d{2}/.test(unq)) start = unq.slice(0, 10);
    }
  }
  if (end && start && end < start) end = start;
  return { start, end };
}

function setLocalDateCell(ctx, row, prop, nextVal) {
  row.cells = row.cells || [];
  let c = ctx.cellOf(row, prop.id);
  if (!c) { c = { property_id: prop.id, property_name: prop.name, property_type: prop.type, version: 0 }; row.cells.push(c); }
  if (nextVal && typeof nextVal === 'object') {
    c.date_start = nextVal.start;
    c.date_end = nextVal.end || '';
    c.raw_value = JSON.stringify(nextVal);
    c.display_text = c.date_end && c.date_end !== c.date_start ? `${c.date_start} → ${c.date_end}` : c.date_start;
  } else {
    c.date_start = nextVal || '';
    c.date_end = '';
    c.raw_value = nextVal ? JSON.stringify(nextVal) : '';
    c.display_text = c.date_start;
  }
}

function mkDatePropSelector(ctx, dateProps, activeProp, onSelect) {
  if (!dateProps.length) return null;
  return el('select', {
    className: 'select-compact',
    'aria-label': 'Date property',
    onChange: (e) => onSelect(e.target.value),
  }, dateProps.map((p) => mkOpt(p.id, `Date: ${p.name}`, activeProp?.id === p.id)));
}

export function renderCalendarView(ctx) {
  const { model, canEdit, container, rows } = ctx;
  const st = getStateFor(ctx);
  const dateProps = getDateProps(ctx.getProps());
  const dateProp = resolveDateProp(ctx);
  const editable = canEdit && dateProp && !dateProp.read_only;
  const lbls = ctx.rowLabels(rows);
  const today = todayDay();

  const shiftAnchor = (dir) => {
    const ms = parseDay(st.calAnchor);
    const d = new Date(ms);
    if (st.calMode === 'week') {
      st.calAnchor = addDays(st.calAnchor, dir * 7);
    } else {
      d.setUTCDate(1);
      d.setUTCMonth(d.getUTCMonth() + dir);
      st.calAnchor = fmtDay(d.getTime());
    }
    ctx.renderView();
  };

  const anchorMs = parseDay(st.calAnchor) || parseDay(today);
  const anchorD = new Date(anchorMs);
  const curMonth = anchorD.getUTCMonth();
  const curYear = anchorD.getUTCFullYear();

  let gridStart, gridEnd, headingTxt;
  if (st.calMode === 'week') {
    const dow = anchorD.getUTCDay();
    gridStart = fmtDay(anchorMs - dow * 86400000);
    gridEnd = addDays(gridStart, 6);
    const sd = new Date(parseDay(gridStart)), ed = new Date(parseDay(gridEnd));
    headingTxt = `${MONTHS[sd.getUTCMonth()]} ${sd.getUTCDate()} – ${MONTHS[ed.getUTCMonth()]} ${ed.getUTCDate()}, ${ed.getUTCFullYear()}`;
  } else {
    const firstMs = Date.UTC(curYear, curMonth, 1);
    const lastMs = Date.UTC(curYear, curMonth + 1, 0);
    const firstDow = new Date(firstMs).getUTCDay();
    const lastDow = new Date(lastMs).getUTCDay();
    gridStart = fmtDay(firstMs - firstDow * 86400000);
    gridEnd = fmtDay(lastMs + (6 - lastDow) * 86400000);
    headingTxt = `${MONTHS[curMonth]} ${curYear}`;
  }

  const bar = el('div', 'db-view-bar',
    el('div', 'db-view-nav',
      mkBtn('btn-ghost btn-xs', '<', { 'aria-label': 'Previous period', onClick: () => shiftAnchor(-1) }),
      mkBtn('btn-ghost btn-xs', 'Today', { onClick: () => { st.calAnchor = today; ctx.renderView(); } }),
      mkBtn('btn-ghost btn-xs', '>', { 'aria-label': 'Next period', onClick: () => shiftAnchor(1) }),
      el('span', 'db-view-label', headingTxt)
    ),
    el('div', 'db-view-nav',
      el('div', { className: 'view-tabs', role: 'group', 'aria-label': 'Calendar mode' },
        mkBtn(`view-tab${st.calMode === 'month' ? ' active' : ''}`, 'Month', { onClick: () => { st.calMode = 'month'; model.view_options = { ...(model.view_options || {}), calendar_mode: 'month' }; ctx.persistViewOptions(model.view_options); ctx.renderView(); } }),
        mkBtn(`view-tab${st.calMode === 'week' ? ' active' : ''}`, 'Week', { onClick: () => { st.calMode = 'week'; model.view_options = { ...(model.view_options || {}), calendar_mode: 'week' }; ctx.persistViewOptions(model.view_options); ctx.renderView(); } })
      ),
      mkDatePropSelector(ctx, dateProps, dateProp, (pid) => {
        model.view_options = { ...(model.view_options || {}), date_property_id: pid };
        ctx.persistViewOptions(model.view_options);
        ctx.renderView();
      })
    )
  );

  const singleByDay = new Map();
  const multiItems = [];
  const undated = [];
  for (const r of rows) {
    const { start, end } = rowDates(ctx, r, dateProp);
    if (!start) { undated.push(r); continue; }
    if (end && end > start) {
      multiItems.push({ row: r, start, end, spanDays: diffDays(start, end) + 1 });
    } else {
      if (!singleByDay.has(start)) singleByDay.set(start, []);
      singleByDay.get(start).push({ row: r, start, end: start });
    }
  }
  multiItems.sort((a, b) => (b.spanDays - a.spanDays) || a.start.localeCompare(b.start) || (a.row.row_code || '').localeCompare(b.row.row_code || ''));

  let dragRowId = null;
  const clearCalDrag = () => container.querySelectorAll('.db-cal-day.is-drag-over').forEach((n) => n.classList.remove('is-drag-over'));
  const bindDrag = (elNode, rowId) => {
    if (!editable) return;
    elNode.addEventListener('dragstart', (e) => {
      dragRowId = rowId;
      e.dataTransfer?.setData('text/plain', rowId);
    });
    elNode.addEventListener('dragend', () => { dragRowId = null; clearCalDrag(); });
  };

  const grid = el('div', 'db-cal-grid');
  const totalDays = diffDays(gridStart, gridEnd) + 1;
  const MAX_CAL_TRACKS = 3;

  for (let w = 0; w < totalDays; w += 7) {
    const weekStart = addDays(gridStart, w);
    const weekEnd = addDays(weekStart, 6);
    const weekDaysWrap = el('div', 'db-cal-week-days');
    const weekTracksWrap = el('div', 'db-cal-week-tracks');

    // Longest-first track packing for multi-day events overlapping [weekStart, weekEnd].
    const segs = [];
    const occupied = []; // occupied[track] = [[cStart, cEnd], ...]
    for (const item of multiItems) {
      if (item.start > weekEnd || item.end < weekStart) continue;
      const segStart = item.start > weekStart ? item.start : weekStart;
      const segEnd = item.end < weekEnd ? item.end : weekEnd;
      const colStart = diffDays(weekStart, segStart) + 1;
      const colSpan = diffDays(segStart, segEnd) + 1;
      const colEnd = colStart + colSpan - 1;
      let trackIdx = 0;
      while (true) {
        const list = occupied[trackIdx] || [];
        if (!list.some(([a, b]) => !(colEnd < a || colStart > b))) break;
        trackIdx++;
      }
      if (!occupied[trackIdx]) occupied[trackIdx] = [];
      occupied[trackIdx].push([colStart, colEnd]);
      segs.push({
        item,
        colStart,
        colSpan,
        trackIdx,
        clipLeft: item.start < weekStart,
        clipRight: item.end > weekEnd,
      });
    }

    const totalTracks = occupied.length;
    const expanded = st.expandedCalWeeks?.has(weekStart);
    const hasOverflow = !expanded && totalTracks > MAX_CAL_TRACKS;
    const visibleTracks = expanded ? totalTracks : Math.min(totalTracks, MAX_CAL_TRACKS);
    const trackSlots = visibleTracks + (hasOverflow ? 1 : 0);

    for (const seg of segs) {
      if (!expanded && seg.trackIdx >= MAX_CAL_TRACKS) continue;
      const r = seg.item.row, rl = lbls.get(r.page_id);
      const barEl = el('article', {
        className: `db-cal-span-bar ${r.status_class || 'st-todo'}${seg.clipLeft ? ' is-cont-left' : ''}${seg.clipRight ? ' is-cont-right' : ''}`,
        draggable: editable ? 'true' : null,
        title: `${r.title} (${seg.item.start} → ${seg.item.end})`,
        dataset: { rowPageId: r.page_id },
      },
        el('span', 'task-id', r.row_code),
        el('a', { className: 'db-cal-title', href: r.href, textContent: r.title }),
        ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs')
      );
      barEl.style.gridColumn = `${seg.colStart} / span ${seg.colSpan}`;
      barEl.style.gridRow = String(seg.trackIdx + 1);
      bindDrag(barEl, r.page_id);
      weekTracksWrap.append(barEl);
    }

    if (hasOverflow) {
      const hiddenCount = segs.filter((s) => s.trackIdx >= MAX_CAL_TRACKS).length;
      const moreBtn = mkBtn('btn-ghost btn-xs db-cal-more', `+${hiddenCount} more`, {
        onClick: () => { st.expandedCalWeeks.add(weekStart); ctx.renderView(); },
      });
      moreBtn.style.gridColumn = '1 / -1';
      moreBtn.style.gridRow = String(MAX_CAL_TRACKS + 1);
      weekTracksWrap.append(moreBtn);
    }

    for (let d = 0; d < 7 && (w + d) < totalDays; d++) {
      const dayStr = addDays(gridStart, w + d);
      const dObj = new Date(parseDay(dayStr));
      const isOutside = st.calMode === 'month' && dObj.getUTCMonth() !== curMonth;
      const isToday = dayStr === today;
      const dayNum = dObj.getUTCDate();
      const dayHeadTxt = dayNum === 1 || st.calMode === 'week' ? `${WEEKDAYS[dObj.getUTCDay()]} ${MONTHS[dObj.getUTCMonth()]} ${dayNum}` : String(dayNum);

      const dayItems = el('div', 'db-cal-items');
      // Mobile fallback chips for multi-day items active on this day (<= 640px).
      for (const item of multiItems) {
        if (dayStr < item.start || dayStr > item.end) continue;
        const r = item.row, rl = lbls.get(r.page_id);
        const dayIdx = diffDays(item.start, dayStr) + 1;
        const chip = el('article', {
          className: 'db-cal-item is-mobile-multiday',
          draggable: editable ? 'true' : null,
          dataset: { rowPageId: r.page_id },
        },
          el('span', 'task-id', r.row_code),
          el('a', { className: 'db-cal-title', href: r.href, textContent: r.title }),
          el('span', 'db-bar-label', `Day ${dayIdx} of ${item.spanDays} → ${item.end.slice(5)}`),
          r.status ? ctx.renderPill(r.status) : null,
          ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs')
        );
        bindDrag(chip, r.page_id);
        dayItems.append(chip);
      }

      for (const item of (singleByDay.get(dayStr) || [])) {
        const r = item.row, rl = lbls.get(r.page_id);
        const card = el('article', {
          className: 'db-cal-item',
          draggable: editable ? 'true' : null,
          dataset: { rowPageId: r.page_id },
        },
          el('span', 'task-id', r.row_code),
          el('a', { className: 'db-cal-title', href: r.href, textContent: r.title }),
          r.status ? ctx.renderPill(r.status) : null,
          ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs')
        );
        bindDrag(card, r.page_id);
        dayItems.append(card);
      }

      const addBtn = editable ? mkBtn('btn-ghost btn-xs db-cal-add', '+', {
        title: `Add row on ${dayStr}`,
        'aria-label': `Add row on ${dayStr}`,
        onClick: async () => {
          try {
            const res = await post(`/api/v1/collections/${enc(model.collection_id)}/rows`, {
              title: 'Untitled',
              values: { [dateProp.id]: dayStr },
              use_default_template: true,
            });
            if (res?.row) {
              const sp = ctx.getProps().find((p) => p.type === 'status');
              const sv = sp && res.row.values?.[sp.id];
              const sk = (sv?.sort_text || String(sv?.value || '').replace(/^"|"$/g, '')).toLowerCase();
              const statusLbl = sp ? ((sp.options || []).find((o) => o.id.toLowerCase() === sk || o.label.toLowerCase() === sk)?.label || ctx.optLabels(sp)[0] || 'To Do') : '';
              const cells = Object.entries(res.row.values || {}).map(([pid, cv]) => ({ property_id: pid, raw_value: cv.value || '', version: cv.version || 1 }));
              const newRow = {
                page_id: res.row.page_id,
                row_code: res.row.row_code || 'NEW',
                title: res.row.title || 'Untitled',
                href: scopeUrl(res.row.href || `/w/${enc(model.workspace_slug || '')}/p/${enc(res.row.page_id)}`),
                status: statusLbl,
                status_class: statusClassFor(statusLbl),
                cells,
                version: res.row.version || 1,
              };
              model.rows = [...(model.rows || []), newRow];
              ctx.syncRowCellCache(newRow.page_id, [{ property_id: dateProp.id, value: dayStr }], res);
              setLocalDateCell(ctx, newRow, dateProp, dayStr);
              ctx.renderView();
              ctx.syncCalc?.();
              showToast(`Added ${newRow.row_code}`);
            }
          } catch (err) { ctx.fail(err); }
        },
      }) : null;

      const dayCell = el('section', {
        className: `db-cal-day${isOutside ? ' is-outside' : ''}${isToday ? ' is-today' : ''}`,
        'aria-label': dayStr,
        dataset: { calDate: dayStr },
      },
        el('h3', 'db-cal-day-head', el('span', null, dayHeadTxt), addBtn),
        dayItems
      );

      if (editable) {
        dayCell.addEventListener('dragover', (e) => {
          if (!dragRowId) return;
          e.preventDefault();
          clearCalDrag();
          dayCell.classList.add('is-drag-over');
        });
        dayCell.addEventListener('dragleave', (e) => {
          if (!dayCell.contains(e.relatedTarget)) dayCell.classList.remove('is-drag-over');
        });
        dayCell.addEventListener('drop', (e) => {
          clearCalDrag();
          const rid = dragRowId;
          dragRowId = null;
          if (!rid) return;
          e.preventDefault();
          const r = ctx.rowById(rid);
          if (!r) return;
          const prev = rowDates(ctx, r, dateProp);
          if (prev.start === dayStr) return;
          const span = prev.start && prev.end ? Math.max(0, diffDays(prev.start, prev.end)) : 0;
          const nextVal = span > 0 ? { start: dayStr, end: addDays(dayStr, span) } : dayStr;
          const prevVal = prev.start ? (prev.end && prev.end !== prev.start ? { start: prev.start, end: prev.end } : prev.start) : null;
          setLocalDateCell(ctx, r, dateProp, nextVal);
          ctx.renderView();
          ctx.patchProp(rid, dateProp.id, nextVal, () => {
            setLocalDateCell(ctx, r, dateProp, prevVal);
            ctx.renderView();
          });
        });
      }
      weekDaysWrap.append(dayCell);
    }

    const weekRow = el('div', 'db-cal-week', weekDaysWrap, trackSlots ? weekTracksWrap : null);
    if (trackSlots) weekRow.style.setProperty('--cal-tracks', String(trackSlots));
    grid.append(weekRow);
  }

  const calWrap = el('div', 'db-calendar',
    el('div', 'db-cal-weekdays', WEEKDAYS.map((w) => el('div', 'db-cal-weekday', w))),
    grid
  );
  if (undated.length) {
    calWrap.append(el('div', 'db-cal-undated',
      el('span', 'row-prop-readonly', `Undated (${undated.length}):`),
      ...undated.slice(0, 12).map((r) => el('span', 'db-cal-item',
        el('a', { className: 'db-cal-title', href: r.href, textContent: r.title }),
        ctx.peekBtnFor(r, lbls.get(r.page_id), 'btn-ghost btn-xs')
      ))
    ));
  }
  container.append(bar, calWrap);
}

export function renderGalleryView(ctx) {
  const { model, canEdit, container, rows } = ctx;
  const props = ctx.getProps();
  const fileProps = props.filter((p) => p.type === 'files');
  const coverSource = model.cover_property_id || model.view_options?.cover_source || '';
  const lbls = ctx.rowLabels(rows);
  const metaProps = ctx.visProps().filter((p) => p.type !== 'title');

  const bar = el('div', 'db-view-bar',
    el('span', 'db-view-label', `${rows.length} ${rows.length === 1 ? 'card' : 'cards'}`),
    canEdit ? el('select', {
      className: 'select-compact',
      'aria-label': 'Cover source',
      onChange: (e) => {
        const v = e.target.value;
        if (v === '' || v === 'page_cover') {
          model.cover_property_id = '';
          model.view_options = { ...(model.view_options || {}), cover_source: v };
          ctx.persistCoverProperty('', model.view_options);
        } else {
          model.cover_property_id = v;
          model.view_options = { ...(model.view_options || {}), cover_source: '' };
          ctx.persistCoverProperty(v, model.view_options);
        }
        ctx.renderView();
      },
    },
      mkOpt('', 'Cover: None', coverSource === ''),
      mkOpt('page_cover', 'Cover: Page cover', coverSource === 'page_cover'),
      ...fileProps.map((p) => mkOpt(p.id, `Cover: ${p.name}`, coverSource === p.id))
    ) : null
  );

  if (!rows.length) {
    container.append(bar, el('div', 'empty-card', 'No rows yet.'));
    return;
  }

  const resolveCover = (r) => {
    if (!coverSource) return '';
    if (coverSource === 'page_cover') return r.cover_url ? scopeUrl(r.cover_url) : '';
    const files = ctx.cellOf(r, coverSource)?.files || [];
    const img = files.find((f) => String(f.mime || '').startsWith('image/')) || files[0];
    if (img?.file_id) return scopeUrl(`/f/${enc(img.file_id)}?size=thumb`);
    return r.cover_url ? scopeUrl(r.cover_url) : '';
  };

  const grid = el('div', 'db-gallery-grid');
  for (const r of rows) {
    const cover = resolveCover(r);
    const showCoverBox = Boolean(coverSource);
    const rl = lbls.get(r.page_id);
    const card = el('article', { className: 'db-gallery-card', dataset: { rowPageId: r.page_id } },
      showCoverBox ? el('div', { className: 'db-gallery-cover', 'aria-hidden': cover ? null : 'true' },
        cover ? el('img', { className: 'db-gallery-cover-img', src: cover, alt: r.title, loading: 'lazy' }) : null
      ) : null,
      el('div', 'db-gallery-body',
        el('div', 'db-gallery-title',
          el('a', { href: r.href, textContent: r.title }),
          ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs')
        ),
        el('div', 'db-gallery-meta',
          el('span', 'task-id', r.row_code),
          ...metaProps.map((p) => renderMetaNode(ctx, r, p)).filter(Boolean).slice(0, 4)
        )
      )
    );
    grid.append(card);
  }
  container.append(bar, grid);
}

export function renderTimelineView(ctx) {
  const { model, canEdit, container, rows } = ctx;
  const st = getStateFor(ctx);
  const dateProps = getDateProps(ctx.getProps());
  const dateProp = resolveDateProp(ctx);
  const editable = canEdit && dateProp && !dateProp.read_only;
  const lbls = ctx.rowLabels(rows);
  const today = todayDay();

  const zoomCfg = {
    day: { span: 21, px: 38, step: 1 },
    week: { span: 56, px: 16, step: 7 },
    month: { span: 120, px: 8, step: 30 },
  }[st.tlZoom] || { span: 56, px: 16, step: 7 };

  const scheduled = [], unscheduled = [];
  for (const r of rows) {
    const { start, end } = rowDates(ctx, r, dateProp);
    if (start) scheduled.push({ row: r, start, end: end || start });
    else unscheduled.push(r);
  }
  scheduled.sort((a, b) => a.start.localeCompare(b.start));
  if (!st.tlInited) {
    st.tlInited = true;
    if (scheduled.length) {
      const minS = scheduled[0].start, maxE = scheduled[scheduled.length - 1].end;
      if (today < minS || today > maxE) st.tlAnchor = minS;
    }
  }

  const winStart = addDays(st.tlAnchor, -Math.floor(zoomCfg.span / 3));
  const totalDays = zoomCfg.span;
  const trackW = totalDays * zoomCfg.px;

  const shiftTL = (dir) => {
    st.tlAnchor = addDays(st.tlAnchor, dir * Math.max(7, Math.floor(zoomCfg.span / 3)));
    ctx.renderView();
  };
  const setZoom = (z) => {
    st.tlZoom = z;
    model.view_options = { ...(model.view_options || {}), timeline_zoom: z };
    ctx.persistViewOptions(model.view_options);
    ctx.renderView();
  };

  const bar = el('div', 'db-view-bar',
    el('div', 'db-view-nav',
      mkBtn('btn-ghost btn-xs', '<', { 'aria-label': 'Earlier', onClick: () => shiftTL(-1) }),
      mkBtn('btn-ghost btn-xs', 'Today', { onClick: () => { st.tlAnchor = today; ctx.renderView(); } }),
      mkBtn('btn-ghost btn-xs', '>', { 'aria-label': 'Later', onClick: () => shiftTL(1) }),
      el('span', 'db-view-label', `${winStart} – ${addDays(winStart, totalDays - 1)}`)
    ),
    el('div', 'db-view-nav',
      el('div', { className: 'view-tabs', role: 'group', 'aria-label': 'Timeline zoom' },
        ['day', 'week', 'month'].map((z) => mkBtn(`view-tab${st.tlZoom === z ? ' active' : ''}`, z[0].toUpperCase() + z.slice(1), { onClick: () => setZoom(z) }))
      ),
      mkDatePropSelector(ctx, dateProps, dateProp, (pid) => {
        model.view_options = { ...(model.view_options || {}), date_property_id: pid };
        ctx.persistViewOptions(model.view_options);
        ctx.renderView();
      })
    )
  );

  const ticksEl = el('div', 'db-timeline-ticks');
  ticksEl.style.width = `${trackW}px`;
  for (let d = 0; d < totalDays; d += zoomCfg.step) {
    const daysInTick = Math.min(zoomCfg.step, totalDays - d);
    const dayStr = addDays(winStart, d);
    const dt = new Date(parseDay(dayStr));
    const txt = st.tlZoom === 'month' ? `${MONTHS[dt.getUTCMonth()]} ${dt.getUTCFullYear()}` : `${MONTHS[dt.getUTCMonth()]} ${dt.getUTCDate()}`;
    const tick = el('div', 'db-timeline-tick', txt);
    tick.style.width = `${daysInTick * zoomCfg.px}px`;
    ticksEl.append(tick);
  }

  const tlEl = el('div', 'db-timeline',
    el('div', 'db-timeline-head', el('div', 'db-timeline-label', 'Row'), ticksEl)
  );

  for (const item of scheduled) {
    const r = item.row, rl = lbls.get(r.page_id);
    const offsetDays = diffDays(winStart, item.start);
    const durDays = Math.max(1, diffDays(item.start, item.end) + 1);
    const track = el('div', 'db-timeline-track');
    track.style.width = `${trackW}px`;

    const barEl = el('div', {
      className: `db-timeline-bar ${r.status_class || 'st-todo'}`,
      title: `${r.title} (${item.start}${item.end !== item.start ? ` → ${item.end}` : ''})`,
    },
      el('span', 'db-timeline-bar-txt', `${r.title}`),
      editable ? el('span', { className: 'db-timeline-handle', title: 'Drag to resize end date', 'aria-label': `Resize ${rl}` }) : null
    );
    barEl.style.left = `${offsetDays * zoomCfg.px}px`;
    barEl.style.width = `${Math.max(18, durDays * zoomCfg.px)}px`;

    if (editable) {
      const startDrag = (e, mode) => {
        if (e.button !== 0) return;
        e.preventDefault();
        const startX = e.clientX;
        let curDelta = 0;
        const onMove = (me) => {
          curDelta = Math.round((me.clientX - startX) / zoomCfg.px);
          if (mode === 'resize') {
            const nextDur = Math.max(1, durDays + curDelta);
            barEl.style.width = `${Math.max(18, nextDur * zoomCfg.px)}px`;
          } else {
            barEl.style.left = `${(offsetDays + curDelta) * zoomCfg.px}px`;
          }
        };
        const onUp = () => {
          window.removeEventListener('pointermove', onMove);
          window.removeEventListener('pointerup', onUp);
          if (!curDelta) return;
          const prevStart = item.start, prevEnd = item.end;
          let nextStart = prevStart, nextEnd = prevEnd;
          if (mode === 'resize') {
            const nextDur = Math.max(1, durDays + curDelta);
            nextEnd = addDays(prevStart, nextDur - 1);
          } else {
            nextStart = addDays(prevStart, curDelta);
            nextEnd = addDays(prevEnd, curDelta);
          }
          const nextVal = nextEnd !== nextStart ? { start: nextStart, end: nextEnd } : nextStart;
          const prevVal = prevEnd !== prevStart ? { start: prevStart, end: prevEnd } : prevStart;
          setLocalDateCell(ctx, r, dateProp, nextVal);
          ctx.renderView();
          ctx.patchProp(r.page_id, dateProp.id, nextVal, () => {
            setLocalDateCell(ctx, r, dateProp, prevVal);
            ctx.renderView();
          });
        };
        window.addEventListener('pointermove', onMove);
        window.addEventListener('pointerup', onUp);
      };
      barEl.addEventListener('pointerdown', (e) => {
        const isResize = Boolean(e.target.closest('.db-timeline-handle'));
        startDrag(e, isResize ? 'resize' : 'move');
      });
    }

    track.append(barEl);
    tlEl.append(el('div', { className: 'db-timeline-track-row', dataset: { rowPageId: r.page_id } },
      el('div', 'db-timeline-label',
        el('span', 'task-id', r.row_code),
        el('a', { href: r.href, textContent: r.title }),
        ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs')
      ),
      track
    ));
  }

  if (!scheduled.length) {
    tlEl.append(el('div', 'db-timeline-row', el('span', 'row-prop-readonly', 'No scheduled rows yet.')));
  }

  container.append(bar, el('div', 'db-timeline-wrap', tlEl));

  if (unscheduled.length) {
    const unschedBox = el('div', 'db-timeline-unscheduled',
      el('div', 'db-timeline-row', el('strong', null, `Unscheduled (${unscheduled.length})`)),
      ...unscheduled.map((r) => {
        const rl = lbls.get(r.page_id);
        return el('div', { className: 'db-timeline-row', dataset: { rowPageId: r.page_id } },
          el('div', 'db-timeline-title', el('span', 'task-id', r.row_code), el('a', { href: r.href, textContent: r.title })),
          ctx.peekBtnFor(r, rl, 'btn-ghost btn-xs'),
          editable ? mkBtn('btn-ghost btn-xs', 'Schedule', {
            onClick: () => {
              setLocalDateCell(ctx, r, dateProp, today);
              ctx.renderView();
              ctx.patchProp(r.page_id, dateProp.id, today, () => {
                setLocalDateCell(ctx, r, dateProp, null);
                ctx.renderView();
              });
            },
          }) : null
        );
      })
    );
    container.append(unschedBox);
  }
}

export function renderExtraView(ctx) {
  clearChildren(ctx.container);
  if (ctx.activeKind === 'board') return renderBoardView(ctx);
  if (ctx.activeKind === 'list') return renderListView(ctx);
  if (ctx.activeKind === 'calendar') return renderCalendarView(ctx);
  if (ctx.activeKind === 'gallery') return renderGalleryView(ctx);
  if (ctx.activeKind === 'timeline') return renderTimelineView(ctx);
}

export default { renderExtraView, renderBoardView, renderListView, renderCalendarView, renderGalleryView, renderTimelineView };
