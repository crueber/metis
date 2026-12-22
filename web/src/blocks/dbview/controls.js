// Lazy-loaded DB view secondary controls: expanded schema editor, compound filters,
// multi-sort, footer aggregations, rich cell popovers, templates, CSV, and view CRUD (<= 24 KiB gz, zero innerHTML).

import { ApiError, del, errMsg, get, patch, post, scopeUrl } from '../../js/api.js';
import { $, $$, ask, btn as mkBtn, clearChildren, el, enc, focusElement, hit, readBootstrap } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

const ADDABLE_PROP_TYPES = [
  'text', 'number', 'select', 'status', 'multi_select', 'date', 'person', 'checkbox',
  'url', 'email', 'phone', 'files', 'relation', 'rollup', 'formula',
  'created_time', 'created_by', 'last_edited_time', 'last_edited_by',
];
const VIEW_KINDS = [
  ['table', 'Table'], ['board', 'Board'], ['list', 'List'],
  ['calendar', 'Calendar'], ['gallery', 'Gallery'], ['timeline', 'Timeline'],
];
const FILTER_OPS = [
  ['eq', 'Equals'], ['neq', 'Not equals'], ['contains', 'Contains'], ['not_contains', 'Not contains'],
  ['is_empty', 'Is empty'], ['is_not_empty', 'Is not empty'],
  ['gt', '>'], ['gte', '>='], ['lt', '<'], ['lte', '<='],
];
const REL_DATE_TOKENS = [
  ['', 'Custom / exact'], ['today', 'Today'], ['this_week', 'This week'],
  ['last_7_days', 'Last 7 days'], ['next_7_days', 'Next 7 days'], ['this_month', 'This month'],
];
const ROLLUP_AGGS = [
  'count', 'count_values', 'count_empty', 'sum', 'avg', 'min', 'max',
  'percent_checked', 'percent_empty', 'show_original',
];
const VIEW_AGGS = [
  ['none', 'None'], ['count_all', 'Count all'], ['count_values', 'Count values'],
  ['count_empty', 'Count empty'], ['sum', 'Sum'], ['avg', 'Average'],
  ['min', 'Min'], ['max', 'Max'], ['median', 'Median'], ['percent_checked', 'Percent checked'],
];
const TAG_COLORS = ['gray', 'red', 'orange', 'yellow', 'green', 'blue', 'purple', 'pink'];

const mkOpt = (value, textContent, selected = false) => el('option', { value, selected, textContent });
const parseJson = (v, fb) => {
  if (v != null && typeof v !== 'string') return v;
  if (typeof v !== 'string' || !v.trim()) return fb;
  try { return JSON.parse(v); } catch { return fb; }
};
const normalizeDateToken = (s) => {
  const t = String(s || '').trim();
  const m = /^\$(today|yesterday|tomorrow|this_week|last_7_days|next_7_days|last_30_days|next_30_days|this_month)$/i.exec(t);
  return m ? m[1].toLowerCase() : t;
};

let activePop = null;
function closePopover() {
  if (!activePop) return;
  activePop.cleanup?.();
  activePop.el?.remove();
  activePop = null;
}

function openPopover(anchorEl, title, buildBody) {
  closePopover();
  const box = el('div', { className: 'db-popover', role: 'dialog', 'aria-label': title });
  const head = el('div', 'db-popover-head',
    el('span', null, title),
    mkBtn('btn-ghost btn-xs', '×', { 'aria-label': `Close ${title}`, onClick: closePopover })
  );
  const body = el('div', 'db-popover-list');
  box.append(head, body);
  buildBody(body, closePopover);
  document.body.append(box);

  const rect = anchorEl?.getBoundingClientRect?.() || { left: 24, bottom: 80, top: 80 };
  const vw = window.innerWidth || 1024, vh = window.innerHeight || 768;
  const bw = Math.min(360, vw - 16);
  const left = Math.max(8, Math.min(vw - bw - 8, Math.round(rect.left)));
  const top = Math.max(8, Math.min(vh - Math.min(box.offsetHeight || 260, 420) - 8, Math.round(rect.bottom + 4)));
  box.style.left = `${left}px`;
  box.style.top = `${top}px`;

  const onDown = (e) => { if (!box.contains(e.target) && !anchorEl?.contains?.(e.target)) closePopover(); };
  const onKey = (e) => { if (e.key === 'Escape') closePopover(); };
  setTimeout(() => {
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey, true);
  }, 0);
  activePop = {
    el: box,
    cleanup: () => {
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
    },
  };
  return box;
}

function openModal(title, buildContent) {
  const dlg = el('dialog', { className: 'modal modal-sm', 'aria-label': title });
  const close = () => { dlg.close(); dlg.remove(); };
  dlg.addEventListener('cancel', (e) => { e.preventDefault(); close(); });
  const head = el('div', 'modal-head modal-head-simple',
    el('div', 'modal-head-top',
      el('h3', 'modal-title', title),
      mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Close', onClick: close })
    )
  );
  const content = el('div', 'modal-content');
  buildContent(content, close);
  dlg.append(head, content);
  document.body.append(dlg);
  dlg.showModal();
  return dlg;
}

function normalizeFilterGroup(fg, savedFilters) {
  if (fg && Array.isArray(fg.rules)) {
    return { op: fg.op === 'or' ? 'or' : 'and', rules: JSON.parse(JSON.stringify(fg.rules)) };
  }
  if (Array.isArray(savedFilters) && savedFilters.length) {
    return { op: 'and', rules: savedFilters.map((r) => ({ rule: { property_id: r.property_id, op: r.op || 'eq', value: r.value || '' } })) };
  }
  return { op: 'and', rules: [] };
}

function countFilterRules(fg) {
  if (!fg || !Array.isArray(fg.rules)) return 0;
  let n = 0;
  for (const node of fg.rules) {
    if (node.rule) n++;
    else if (node.group) n += countFilterRules(node.group);
  }
  return n;
}

async function openRichCell(triggerEl, rowId, prop, opts = {}) {
  if (!prop) return;
  const cell = opts.cell || null;
  const onFail = opts.fail || ((err) => showToast(err?.message || 'Action failed'));

  const commit = async (val, meta = null) => {
    if (opts.onCommit) {
      await opts.onCommit(val, meta);
      return;
    }
    const res = await patch(`/api/v1/rows/${enc(rowId)}/values`, {
      values: [{ property_id: prop.id, value: val, ...(opts.version ? { expected_version: opts.version } : {}) }],
    });
    opts.onPatched?.(res, val, meta);
    showToast('Saved property');
  };

  if (prop.type === 'multi_select') {
    const selected = new Set((cell?.tags || []).map((t) => t.id));
    openPopover(triggerEl, prop.name, (body, close) => {
      for (const o of (prop.options || [])) {
        const chk = el('input', { type: 'checkbox', checked: selected.has(o.id) });
        chk.addEventListener('change', () => { chk.checked ? selected.add(o.id) : selected.delete(o.id); });
        body.append(el('label', 'db-popover-item',
          el('span', `db-tag${o.color ? ` db-tag-${o.color}` : ''}`, o.label),
          chk
        ));
      }
      body.append(el('div', 'db-popover-foot',
        mkBtn('btn-primary btn-xs', 'Save', { onClick: async () => { close(); await commit([...selected]); } })
      ));
    });
    return;
  }

  if (prop.type === 'date') {
    const inp = triggerEl.closest('.db-date-cell')?.querySelector('input[type="date"]');
    const sVal = cell?.date_start || inp?.value || '';
    const eVal = cell?.date_end || '';
    openPopover(triggerEl, `${prop.name} range`, (body, close) => {
      const sInp = el('input', { className: 'input-compact', type: 'date', value: sVal, 'aria-label': 'Start date' });
      const eInp = el('input', { className: 'input-compact', type: 'date', value: eVal, 'aria-label': 'End date' });
      body.append(
        el('label', 'db-col-opt', el('span', null, 'Start'), sInp),
        el('label', 'db-col-opt', el('span', null, 'End'), eInp),
        el('div', 'db-popover-foot',
          mkBtn('btn-ghost btn-xs', 'Clear', { onClick: async () => { close(); await commit(null); } }),
          mkBtn('btn-primary btn-xs', 'Save', {
            onClick: async () => {
              const start = sInp.value, end = eInp.value;
              close();
              if (!start) await commit(null);
              else if (end && end >= start) await commit({ start, end });
              else await commit(start);
            },
          })
        )
      );
    });
    return;
  }

  if (prop.type === 'files') {
    let curFiles = (cell?.files || opts.files || []).map((f) => ({
      file_id: f.file_id, name: f.name, mime: f.mime || '', size_bytes: f.size_bytes || 0,
    }));
    openPopover(triggerEl, prop.name, (body, close) => {
      const listBox = el('div', 'db-popover-list');
      const renderFiles = () => {
        clearChildren(listBox);
        if (!curFiles.length) listBox.append(el('span', 'row-prop-readonly', 'No files attached.'));
        curFiles.forEach((f, idx) => {
          listBox.append(el('div', 'db-tpl-row',
            el('a', { className: 'db-file-chip', href: scopeUrl(`/f/${enc(f.file_id)}`), target: '_blank', rel: 'noopener noreferrer', textContent: f.name }),
            mkBtn('btn-ghost btn-xs', '×', {
              'aria-label': `Remove ${f.name}`,
              onClick: async () => {
                curFiles.splice(idx, 1);
                await commit(curFiles);
                renderFiles();
              },
            })
          ));
        });
      };
      const fileInp = el('input', { type: 'file', 'aria-label': `Upload to ${prop.name}` });
      fileInp.addEventListener('change', async () => {
        const f = fileInp.files?.[0];
        if (!f) return;
        const fd = new FormData();
        fd.append('file', f, f.name);
        fd.append('page_id', rowId);
        try {
          const up = await post('/api/v1/files', fd);
          if (up?.file) {
            curFiles.push({ file_id: up.file.id, name: up.file.name, mime: up.file.mime || '', size_bytes: up.file.size_bytes || 0 });
            await commit(curFiles);
            renderFiles();
          }
        } catch (err) { onFail(err); }
        fileInp.value = '';
      });
      renderFiles();
      body.append(listBox, fileInp, el('div', 'db-popover-foot', mkBtn('btn-ghost btn-xs', 'Done', { onClick: close })));
    });
    return;
  }

  if (prop.type === 'relation') {
    const targetCollID = prop.target_collection_id || opts.targetCollectionId || '';
    if (!targetCollID) { showToast('Relation target collection is not configured.'); return; }
    const linked = new Map((cell?.links || opts.links || []).map((l) => [l.page_id, l]));
    openPopover(triggerEl, prop.name, (body, close) => {
      const searchInp = el('input', { className: 'input-compact', type: 'search', placeholder: 'Search target rows…', 'aria-label': 'Search related rows' });
      const listBox = el('div', 'db-popover-list', el('span', 'row-prop-readonly', 'Loading…'));
      const load = async (q = '') => {
        try {
          const res = await get(`/api/v1/collections/${enc(targetCollID)}/rows?q=${enc(q)}&limit=30`);
          clearChildren(listBox);
          const candidates = (res?.rows || []).map((x) => x.view_row || x);
          if (!candidates.length) { listBox.append(el('span', 'row-prop-readonly', 'No matching rows.')); return; }
          for (const cand of candidates) {
            const chk = el('input', { type: 'checkbox', checked: linked.has(cand.page_id) });
            chk.addEventListener('change', () => {
              if (chk.checked) linked.set(cand.page_id, { page_id: cand.page_id, title: cand.title, row_code: cand.row_code, href: cand.href });
              else linked.delete(cand.page_id);
            });
            listBox.append(el('label', 'db-popover-item',
              el('span', null, `${cand.row_code ? `${cand.row_code} ` : ''}${cand.title}`),
              chk
            ));
          }
        } catch (err) { clearChildren(listBox); listBox.append(el('span', 'row-prop-readonly', err?.message || 'Unable to load rows')); }
      };
      let timer = null;
      searchInp.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(() => load(searchInp.value.trim()), 180); });
      body.append(searchInp, listBox, el('div', 'db-popover-foot',
        mkBtn('btn-primary btn-xs', 'Save', {
          onClick: async () => {
            const links = [...linked.values()];
            close();
            await commit([...linked.keys()], links);
          },
        })
      ));
      load('');
    });
  }
}

const dateOnly = (v) => (/^\d{4}-\d{2}-\d{2}/.test(v || '') ? v.slice(0, 10) : v || '');
const unwrapRaw = (raw) => {
  if (raw == null) return '';
  if (typeof raw !== 'string') return String(raw);
  const t = raw.trim();
  if (t === 'null') return '';
  if (t.startsWith('"') && t.endsWith('"')) { try { const p = JSON.parse(t); return p == null ? '' : String(p); } catch {} }
  return raw;
};

function hydrateCell(cell, prop) {
  const pt = prop?.type;
  if (!cell || !pt) return;
  if (pt === 'checkbox') cell.checked = cell.raw_value === 'true';
  else if (pt === 'multi_select') {
    const a = parseJson(cell.raw_value || '[]', []);
    cell.tags = (Array.isArray(a) ? a : []).map((id) => prop.options?.find((o) => o.id === id || o.label === id) || { id, label: id });
  } else if (pt === 'files') {
    const a = parseJson(cell.raw_value || '[]', []);
    cell.files = (Array.isArray(a) ? a : []).map((f) => ({ ...f, href: `/f/${enc(f.file_id)}` }));
  } else if (pt === 'date') {
    const dr = String(cell.raw_value || '').trim().startsWith('{') ? parseJson(cell.raw_value, null) : null;
    cell.date_start = dr ? dateOnly(dr.start) : dateOnly(unwrapRaw(cell.raw_value));
    cell.date_end = dr ? dateOnly(dr.end) : '';
  } else if (pt === 'url' || pt === 'email' || pt === 'phone') {
    const u = unwrapRaw(cell.raw_value);
    cell.url = u ? (pt === 'email' ? `mailto:${u}` : pt === 'phone' ? `tel:${u}` : u) : '';
  } else if (pt === 'number' && prop.number_format === 'bar') {
    const n = Number(unwrapRaw(cell.raw_value));
    cell.has_bar = Number.isFinite(n);
    cell.bar_percent = cell.has_bar ? Math.max(0, Math.min(100, Math.round((prop.bar_max > 0 ? n / prop.bar_max : (n >= 0 && n <= 1 ? n : n / 100)) * 100))) : 0;
  }
}

function mountRowProps(sec, commitWrap, fail) {
  if (!sec || sec.dataset.rpRichMounted === '1') return;
  sec.dataset.rpRichMounted = '1';
  const rowPageId = sec.dataset.rowPageId;
  for (const w of $$('[data-prop-type="files"],[data-prop-type="relation"]', sec)) {
    w.append(mkBtn('btn-ghost btn-xs db-rich-trigger', '✎', {
      'aria-label': 'Edit property',
      dataset: { dbRichRow: rowPageId, propId: w.dataset.propId, propType: w.dataset.propType },
    }));
  }
  sec.addEventListener('click', (e) => {
    const rb = e.target?.closest?.('[data-db-rich-row]');
    if (!rb) return;
    const w = rb.closest('[data-prop-id]'), pid = rb.dataset.propId, pt = rb.dataset.propType;
    const name = w?.previousElementSibling?.textContent || pt;
    const files = pt === 'files' ? $$('.db-file-chip[href]', w).map((a) => ({ file_id: (a.getAttribute('href') || '').split('/').pop().split('?')[0], name: a.textContent })) : [];
    const relList = $('.db-rel-list', w);
    const links = pt === 'relation' ? $$('.db-rel-chip', w).map((a) => ({ page_id: (a.getAttribute('href') || '').split('/').pop(), title: a.textContent, href: a.getAttribute('href') || '' })) : [];
    openRichCell(rb, rowPageId, { id: pid, name, type: pt, target_collection_id: relList?.dataset.targetCollectionId || '' }, {
      version: Number(w.dataset.propVersion || 0), files, links, fail,
      onPatched: (res, val) => {
        w.dataset.propVersion = res?.row?.values?.[pid]?.version ?? (Number(w.dataset.propVersion || 0) + 1);
        const box = pt === 'files' ? ($('.db-file-list', w) || el('div', 'db-file-list')) : ($('.db-rel-list', w) || el('div', 'db-rel-list'));
        clearChildren(box);
        if (pt === 'files') {
          for (const f of (val || [])) box.append(el('a', { className: 'db-file-chip', href: scopeUrl(`/f/${enc(f.file_id)}`), target: '_blank', rel: 'noopener noreferrer', textContent: f.name }));
        } else {
          for (const l of (res?.row?.values?.[pid]?.links || [])) box.append(l.href ? el('a', { className: 'db-rel-chip', href: l.href, textContent: l.title }) : el('span', 'db-rel-chip', l.title));
        }
        if (!box.childNodes.length) box.append(el('span', 'row-prop-readonly', '—'));
        if (!box.parentNode) w.prepend(box);
      },
    });
  });
  sec.addEventListener('change', (e) => {
    const w = e.target?.closest?.('[data-prop-id]');
    if (!w) return;
    if (w.dataset.propType === 'multi_select') {
      const vals = $$('input[type="checkbox"]:checked', w).map((c) => c.value);
      commitWrap(w, null, vals, () => { e.target.checked = !e.target.checked; });
    } else if (w.dataset.propType === 'date') {
      const [s, en] = $$('input[type="date"]', w);
      if (en) commitWrap(w, e.target, en.value ? (s?.value ? { start: s.value, end: en.value } : null) : (s?.value || null));
    }
  });
}

function initRowProperties(sec) {
  if (!sec || !sec.dataset.rowPageId) return;
  const fail = (err, msg = 'Action failed') => showToast(errMsg(err, msg));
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
  mountRowProps(sec, commitWrap, fail);
  sec.addEventListener('change', (e) => { const w = hit(e, '[data-prop-id]'); if (w && !['multi_select', 'date'].includes(w.dataset.propType) && (e.target.tagName === 'SELECT' || e.target.type === 'checkbox')) commitWrap(w, e.target); });
  sec.addEventListener('focusout', (e) => { const w = hit(e, '[data-prop-id]'); if (w && e.target.tagName === 'INPUT' && e.target.type !== 'checkbox' && e.target.type !== 'date') commitWrap(w, e.target); });
  sec.addEventListener('submit', (e) => e.preventDefault());
}

export function initDBControls(ctx) {
  const { section, model, canEdit, container, tabsWrap, colsPop, fail } = ctx;
  let schemaBar = null, schemaExtra = null, filterBar = null, filterChips = null, pagerWrap = null;
  let loadingMore = false, cachedCollections = null, recalcSeq = 0, recalcTimer = null;
  const targetPropsCache = new Map();
  const DERIVED_TYPES = new Set(['formula', 'rollup', 'last_edited_time', 'last_edited_by']);
  let filterDraft = normalizeFilterGroup(model.filter_group, ctx.getState().savedFilters);

  const headerAnchor = () => $('.db-header', section);
  const getWSID = () => readBootstrap()?.workspace_id || '';

  const formatAggLabel = (a, sFn) => {
    const fn = a?.fn || sFn || 'none';
    return a?.display ? (fn && fn !== 'none' ? `${fn.replace('_', ' ')}: ${a.display}` : a.display) : (canEdit ? 'Calculate' : '');
  };

  function patchDerivedAndAggsDOM(r) {
    if (!r) return;
    model.aggregations = r.aggregations || {};
    if (r.view && 'aggregations' in r.view) model.saved_aggregations = parseJson(r.view.aggregations, {});
    const aggs = model.aggregations || {}, sAggs = model.saved_aggregations || {};
    const tfoot = $('tfoot', container);
    if (tfoot) {
      for (const p of ctx.visProps()) {
        const aggBtn = $(`[data-db-agg="${CSS.escape(p.id)}"]`, tfoot);
        if (!aggBtn) continue;
        const txt = formatAggLabel(aggs[p.id], sAggs[p.id]);
        aggBtn.textContent = txt;
        aggBtn.setAttribute('aria-label', `${txt} (${p.name})`);
      }
    }
    const derivedProps = ctx.getProps().filter((p) => DERIVED_TYPES.has(p.type));
    if (derivedProps.length && Array.isArray(r.rows)) {
      const srvById = new Map(r.rows.map((x) => {
        const vr = x.view_row || x;
        return [vr.page_id, vr];
      }));
      const peekPanel = $('#row-peek-panel');
      for (const row of ctx.getRows()) {
        const srv = srvById.get(row.page_id);
        if (!srv?.cells) continue;
        row.cells = row.cells || [];
        const srvCells = new Map(srv.cells.map((c) => [c.property_id, c]));
        const tr = $(`tr[data-row-page-id="${CSS.escape(row.page_id)}"]`, container);
        for (const dp of derivedProps) {
          const fresh = srvCells.get(dp.id);
          if (!fresh) continue;
          const idx = row.cells.findIndex((c) => c.property_id === dp.id);
          if (idx >= 0) row.cells[idx] = fresh;
          else row.cells.push(fresh);
          const td = tr ? $(`td[data-db-col="${CSS.escape(dp.id)}"]`, tr) : null;
          if (td) td.replaceChildren(ctx.mkCellNode(row, dp, false, row.row_code));
          if (peekPanel?.dataset?.rowPageId === row.page_id) {
            const pField = $(`[data-peek-prop="${CSS.escape(dp.id)}"]`, peekPanel);
            if (pField) pField.replaceChildren(el('span', 'row-peek-label', dp.name), ctx.mkCellNode(row, dp, true));
          }
        }
      }
      if (ctx.getState().activeKind !== 'table') ctx.renderView();
    }
  }

  function syncDerivedAndAggs(debounceMs = 0) {
    if (!model.collection_id || !model.active_view_id) return Promise.resolve(null);
    const hasCalc = Object.values(model.saved_aggregations || {}).some((v) => v && v !== 'none')
      || Object.keys(model.aggregations || {}).length
      || ctx.getProps().some((p) => /rollup|formula/.test(p.type));
    if (!hasCalc) return Promise.resolve(null);
    if (recalcTimer) { clearTimeout(recalcTimer); recalcTimer = null; }
    const run = async () => {
      const st = ctx.getState();
      const seq = ++recalcSeq;
      const q = [`view=${enc(model.active_view_id)}`];
      if (st.activeFilter && st.activeFilter !== 'all') q.push(`filter=${enc(st.activeFilter)}`);
      const sq = ($('.db-search-inp', section)?.value || '').trim().toLowerCase();
      if (sq) q.push(`q=${enc(sq)}`);
      try {
        const r = await get(`/api/v1/collections/${enc(model.collection_id)}/rows?${q.join('&')}`);
        if (seq !== recalcSeq || !r) return null;
        patchDerivedAndAggsDOM(r);
        return r;
      } catch {
        return null;
      }
    };
    if (debounceMs > 0) {
      return new Promise((resolve) => {
        recalcTimer = setTimeout(() => { recalcTimer = null; run().then(resolve); }, debounceMs);
      });
    }
    return run();
  }

  async function loadWorkspaceCollections() {
    if (cachedCollections) return cachedCollections;
    try {
      const res = await get(`/api/v1/collections?workspace_id=${enc(getWSID())}`);
      cachedCollections = res?.collections || [];
    } catch { cachedCollections = []; }
    return cachedCollections;
  }

  async function loadTargetProps(collID) {
    if (!collID) return [];
    if (targetPropsCache.has(collID)) return targetPropsCache.get(collID);
    try {
      const res = await get(`/api/v1/collections/${enc(collID)}/rows?limit=1`);
      const list = res?.properties || [];
      targetPropsCache.set(collID, list);
      return list;
    } catch { return []; }
  }

  function mapStorePropToModel(sp, existing) {
    const cfg = parseJson(sp.config, {});
    return {
      ...(existing || {}),
      id: sp.id,
      name: sp.name,
      type: sp.type,
      read_only: ['created_time', 'created_by', 'last_edited_time', 'last_edited_by', 'rollup', 'formula'].includes(sp.type),
      number_format: cfg.number_format || '',
      currency: cfg.currency || '',
      bar_max: cfg.bar_max || 0,
      target_collection_id: cfg.target_collection_id || '',
      two_way: Boolean(cfg.two_way),
      synced_property_id: cfg.synced_property_id || '',
      relation_property_id: cfg.relation_property_id || '',
      target_property_id: cfg.target_property_id || '',
      aggregation: cfg.aggregation || '',
      expression: cfg.expression || '',
      options: cfg.options || existing?.options || [],
    };
  }

  async function renderSchemaExtra(type, prop = null) {
    if (!schemaExtra) return;
    clearChildren(schemaExtra);
    if (type === 'select' || type === 'status' || type === 'multi_select') {
      schemaExtra.append(el('input', {
        className: 'input-compact', name: 'options',
        value: prop ? ctx.optLabels(prop).join(', ') : '',
        placeholder: 'Options (comma-separated)', 'aria-label': 'Property options',
      }));
      return;
    }
    if (type === 'number') {
      const fmt = prop?.number_format || 'plain';
      const fmtSel = el('select', { className: 'select-compact', name: 'number_format', 'aria-label': 'Number format' },
        mkOpt('plain', 'Plain', fmt === 'plain'),
        mkOpt('currency', 'Currency', fmt === 'currency'),
        mkOpt('percent', 'Percent', fmt === 'percent'),
        mkOpt('bar', 'Bar', fmt === 'bar')
      );
      const curInp = el('input', { className: `input-compact${fmt === 'currency' ? '' : ' hidden'}`, name: 'currency', value: prop?.currency || 'USD', placeholder: 'Currency (USD)', 'aria-label': 'Currency code' });
      const barInp = el('input', { className: `input-compact${fmt === 'bar' ? '' : ' hidden'}`, name: 'bar_max', type: 'number', min: '0', step: 'any', value: prop?.bar_max ? String(prop.bar_max) : '100', placeholder: 'Bar max', 'aria-label': 'Bar max' });
      fmtSel.addEventListener('change', () => {
        curInp.classList.toggle('hidden', fmtSel.value !== 'currency');
        barInp.classList.toggle('hidden', fmtSel.value !== 'bar');
      });
      schemaExtra.append(fmtSel, curInp, barInp);
      return;
    }
    if (type === 'relation') {
      const colls = await loadWorkspaceCollections();
      const targetSel = el('select', { className: 'select-compact', name: 'target_collection_id', 'aria-label': 'Target collection', required: true },
        mkOpt('', 'Select collection…', !prop?.target_collection_id),
        ...colls.map((c) => mkOpt(c.id, c.name, prop?.target_collection_id === c.id))
      );
      const twoWay = el('label', 'db-col-opt',
        el('input', { type: 'checkbox', name: 'two_way', checked: Boolean(prop?.two_way) }),
        el('span', null, 'Two-way')
      );
      schemaExtra.append(targetSel, twoWay);
      return;
    }
    if (type === 'rollup') {
      const relProps = ctx.getProps().filter((p) => p.type === 'relation');
      const curRel = prop?.relation_property_id || relProps[0]?.id || '';
      const relSel = el('select', { className: 'select-compact', name: 'relation_property_id', 'aria-label': 'Relation property' },
        relProps.length ? relProps.map((p) => mkOpt(p.id, p.name, p.id === curRel)) : [mkOpt('', 'No relation properties', true)]
      );
      const targetPropSel = el('select', { className: 'select-compact', name: 'target_property_id', 'aria-label': 'Target property' });
      const aggSel = el('select', { className: 'select-compact', name: 'aggregation', 'aria-label': 'Rollup aggregation' },
        ROLLUP_AGGS.map((a) => mkOpt(a, a, (prop?.aggregation || 'count') === a))
      );
      const populateTargets = async () => {
        clearChildren(targetPropSel);
        const rp = relProps.find((x) => x.id === relSel.value);
        const tProps = rp?.target_collection_id ? await loadTargetProps(rp.target_collection_id) : [];
        if (!tProps.length) targetPropSel.append(mkOpt('', 'Target property…', true));
        else targetPropSel.append(...tProps.map((tp) => mkOpt(tp.id, tp.name, tp.id === prop?.target_property_id)));
      };
      relSel.addEventListener('change', populateTargets);
      schemaExtra.append(relSel, targetPropSel, aggSel);
      await populateTargets();
      return;
    }
    if (type === 'formula') {
      const exprInp = el('input', { className: 'input-compact', name: 'expression', value: prop?.expression || '', placeholder: 'prop("Score") * 2', 'aria-label': 'Formula expression', required: true });
      const outEl = el('span', 'db-formula-preview hidden');
      const prevBtn = mkBtn('btn-ghost btn-xs', 'Preview', {
        onClick: async () => {
          const expression = (exprInp.value || '').trim();
          if (!expression) return;
          outEl.classList.remove('hidden', 'is-err');
          outEl.textContent = 'Evaluating…';
          try {
            const res = await post(`/api/v1/collections/${enc(model.collection_id)}/formula-preview`, { expression });
            if (res?.valid) outEl.textContent = `= ${res.display || '""'} (${res.result_type || 'ok'})`;
            else { outEl.classList.add('is-err'); outEl.textContent = res?.error || 'Invalid formula'; }
          } catch (err) { outEl.classList.add('is-err'); outEl.textContent = err?.message || 'Preview failed'; }
        },
      });
      schemaExtra.append(exprInp, prevBtn, outEl);
    }
  }

  if (canEdit) {
    const nameInp = el('input', { className: 'input-compact', name: 'name', placeholder: 'Property name…', required: true, 'aria-label': 'Property name' });
    const typeSel = el('select', { className: 'select-compact', name: 'type', 'aria-label': 'Property type' }, ADDABLE_PROP_TYPES.map((t) => mkOpt(t, t)));
    schemaExtra = el('div', 'db-schema-extra');
    schemaBar = el('form', 'db-schema-bar hidden',
      nameInp, typeSel,
      mkBtn('btn-primary btn-xs', 'Add', { name: 'submitBtn', type: 'submit' }),
      mkBtn('btn-ghost btn-xs', 'Cancel', { onClick: () => { ctx.setState({ editingPropId: '' }); schemaBar.classList.add('hidden'); } }),
      schemaExtra
    );
    typeSel.addEventListener('change', () => {
      const cur = ctx.getProps().find((p) => p.id === ctx.getState().editingPropId) || null;
      renderSchemaExtra(typeSel.value, cur);
    });
    schemaBar.addEventListener('submit', async (e) => {
      e.preventDefault();
      const { editingPropId } = ctx.getState();
      const cur = editingPropId ? ctx.getProps().find((p) => p.id === editingPropId) : null;
      const name = (nameInp.value || '').trim();
      const type = cur?.type === 'title' ? 'title' : typeSel.value;
      const cfg = {};
      if (type === 'select' || type === 'status' || type === 'multi_select') {
        const rawOpts = (schemaBar.elements.options?.value || '').split(',').map((s) => s.trim()).filter(Boolean);
        const oldByKey = new Map((cur?.options || []).map((o) => [o.label.toLowerCase(), o]));
        if (rawOpts.length) {
          cfg.options = rawOpts.map((l, idx) => {
            const prev = oldByKey.get(l.toLowerCase());
            return {
              id: prev?.id || l.toLowerCase().replace(/[^a-z0-9]+/g, '_') || `opt_${idx + 1}`,
              label: l,
              color: prev?.color || (type === 'multi_select' ? TAG_COLORS[idx % TAG_COLORS.length] : ''),
            };
          });
        }
      } else if (type === 'number') {
        const nf = schemaBar.elements.number_format?.value || 'plain';
        cfg.number_format = nf;
        if (nf === 'currency') cfg.currency = (schemaBar.elements.currency?.value || 'USD').trim().toUpperCase();
        if (nf === 'bar') cfg.bar_max = Number(schemaBar.elements.bar_max?.value || 100) || 100;
      } else if (type === 'relation') {
        cfg.target_collection_id = schemaBar.elements.target_collection_id?.value || '';
        cfg.two_way = Boolean(schemaBar.elements.two_way?.checked);
      } else if (type === 'rollup') {
        cfg.relation_property_id = schemaBar.elements.relation_property_id?.value || '';
        cfg.target_property_id = schemaBar.elements.target_property_id?.value || '';
        cfg.aggregation = schemaBar.elements.aggregation?.value || 'count';
      } else if (type === 'formula') {
        cfg.expression = (schemaBar.elements.expression?.value || '').trim();
      }
      try {
        if (editingPropId && cur) {
          const payload = { name, config: cfg, ...(cur.type !== 'title' && cur.type !== type ? { type } : {}) };
          let res;
          try { res = await patch(`/api/v1/properties/${enc(editingPropId)}`, payload); }
          catch (err) {
            if (err instanceof ApiError && err.status === 409 && await ask('Changing type may lose incompatible values. Continue?')) {
              res = await patch(`/api/v1/properties/${enc(editingPropId)}`, { ...payload, confirm_lossy: true });
            } else throw err;
          }
          if (res?.property) {
            const idx = model.properties.findIndex((p) => p.id === editingPropId);
            if (idx >= 0) model.properties[idx] = mapStorePropToModel(res.property, cur);
          }
          showToast(`Updated ${name}`);
        } else {
          const res = await post(`/api/v1/collections/${enc(model.collection_id)}/properties`, { name, type, config: cfg });
          if (res?.property) model.properties = [...ctx.getProps(), mapStorePropToModel(res.property)];
          showToast(`Added ${name}`);
        }
        ctx.setState({ editingPropId: '' });
        schemaBar.reset();
        schemaBar.classList.add('hidden');
        if (type === 'formula' || type === 'rollup' || type === 'number' || type === 'relation') await refreshRowsFromServer();
        else ctx.renderView();
      } catch (err) { fail(err); }
    });
    headerAnchor()?.after(schemaBar);

    filterBar = el('div', { className: 'db-filter-panel hidden', dataset: { dbFilterForm: '1' } });
    (schemaBar || headerAnchor())?.after(filterBar);
  }

  filterChips = el('div', { className: 'db-tools hidden', dataset: { dbFilterChips: '1' } });
  (filterBar || schemaBar || headerAnchor())?.after(filterChips);

  pagerWrap = el('div', { className: 'add-block-wrap hidden', dataset: { dbPager: '1' } });
  section.append(pagerWrap);

  function renderFilterBuilder() {
    if (!filterBar) return;
    clearChildren(filterBar);
    const props = ctx.getProps();
    const defaultProp = props[0]?.id || '';

    const buildRuleRow = (rule, onRemove) => {
      const pSel = el('select', { className: 'select-compact', 'aria-label': 'Filter property' },
        props.map((p) => mkOpt(p.id, p.name, p.id === rule.property_id))
      );
      const opSel = el('select', { className: 'select-compact', 'aria-label': 'Filter operator' },
        FILTER_OPS.map(([v, t]) => mkOpt(v, t, v === (rule.op || 'eq')))
      );
      const valWrap = el('span', 'db-filter-row');
      const rebuildVal = () => {
        clearChildren(valWrap);
        const op = opSel.value;
        if (op === 'is_empty' || op === 'is_not_empty') return;
        const prop = props.find((p) => p.id === pSel.value) || props[0];
        const pt = prop?.type || 'text';
        const valInp = el('input', {
          className: 'input-compact',
          value: rule.value || '',
          placeholder: pt === 'date' ? 'YYYY-MM-DD or today' : 'Value…',
          'aria-label': 'Filter value',
          onInput: () => { rule.value = valInp.value; },
        });
        valWrap.append(valInp);
        if (pt === 'person' || pt === 'created_by' || pt === 'last_edited_by') {
          const meChk = el('input', { type: 'checkbox', checked: rule.value === '$me' });
          meChk.addEventListener('change', () => {
            rule.value = meChk.checked ? '$me' : '';
            valInp.value = rule.value;
          });
          valWrap.append(el('label', 'db-col-opt', meChk, el('span', null, '$me')));
        } else if (pt === 'date' || pt === 'created_time' || pt === 'last_edited_time') {
          const tokSel = el('select', {
            className: 'select-compact',
            'aria-label': 'Relative date',
            onChange: () => {
              if (tokSel.value) { rule.value = tokSel.value; valInp.value = tokSel.value; }
            },
          }, REL_DATE_TOKENS.map(([v, t]) => mkOpt(v, t, rule.value === v)));
          valWrap.append(tokSel);
        }
      };
      pSel.addEventListener('change', () => { rule.property_id = pSel.value; rebuildVal(); });
      opSel.addEventListener('change', () => { rule.op = opSel.value; rebuildVal(); });
      rebuildVal();
      return el('div', 'db-filter-row', pSel, opSel, valWrap,
        mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Remove rule', onClick: onRemove })
      );
    };

    const buildGroup = (grp, depth, onRemoveSelf) => {
      const combSel = el('select', {
        className: 'select-compact',
        'aria-label': 'Filter combinator',
        onChange: () => { grp.op = combSel.value; },
      }, mkOpt('and', 'Match ALL (AND)', grp.op !== 'or'), mkOpt('or', 'Match ANY (OR)', grp.op === 'or'));

      const head = el('div', 'db-filter-head',
        combSel,
        mkBtn('btn-ghost btn-xs', '+ Add rule', {
          onClick: () => { grp.rules.push({ rule: { property_id: defaultProp, op: 'eq', value: '' } }); renderFilterBuilder(); },
        }),
        depth < 2 ? mkBtn('btn-ghost btn-xs', `+ Add ${grp.op === 'or' ? 'AND' : 'OR'} group`, {
          onClick: () => {
            grp.rules.push({ group: { op: grp.op === 'or' ? 'and' : 'or', rules: [{ rule: { property_id: defaultProp, op: 'eq', value: '' } }] } });
            renderFilterBuilder();
          },
        }) : null,
        onRemoveSelf ? mkBtn('btn-ghost btn-xs', 'Remove group', { onClick: onRemoveSelf }) : null
      );

      const rowsBox = el('div', 'db-popover-list');
      grp.rules.forEach((node, idx) => {
        if (node.group) {
          rowsBox.append(buildGroup(node.group, depth + 1, () => { grp.rules.splice(idx, 1); renderFilterBuilder(); }));
        } else if (node.rule) {
          rowsBox.append(buildRuleRow(node.rule, () => { grp.rules.splice(idx, 1); renderFilterBuilder(); }));
        }
      });
      return el('div', depth > 1 ? 'db-filter-group' : null, head, rowsBox);
    };

    const cleanGroup = (grp) => {
      const rules = [];
      for (const node of grp.rules || []) {
        if (node.group) {
          const sub = cleanGroup(node.group);
          if (sub.rules.length) rules.push({ group: sub });
        } else if (node.rule && node.rule.property_id) {
          const op = node.rule.op || 'eq';
          const val = normalizeDateToken(node.rule.value);
          if (op === 'is_empty' || op === 'is_not_empty' || val !== '') {
            rules.push({ rule: { property_id: node.rule.property_id, op, value: val } });
          }
        }
      }
      return { op: grp.op === 'or' ? 'or' : 'and', rules };
    };

    filterBar.append(
      buildGroup(filterDraft, 1, null),
      el('div', 'db-filter-foot',
        mkBtn('btn-ghost btn-xs', 'Clear all', {
          onClick: async () => {
            filterDraft = { op: 'and', rules: [] };
            filterBar.classList.add('hidden');
            await saveFilters([]);
          },
        }),
        mkBtn('btn-ghost btn-xs', 'Done', { onClick: () => filterBar.classList.add('hidden') }),
        mkBtn('btn-primary btn-xs', 'Apply', {
          onClick: async () => {
            const cleaned = cleanGroup(filterDraft);
            filterDraft = cleaned;
            filterBar.classList.add('hidden');
            await saveFilters(cleaned.rules.length ? cleaned : []);
          },
        })
      )
    );
  }

  function syncFilterChips() {
    if (!filterChips) return;
    clearChildren(filterChips);
    const props = ctx.getProps();
    const fg = model.filter_group || (ctx.getState().savedFilters?.length ? { op: 'and', rules: ctx.getState().savedFilters.map((r) => ({ rule: r })) } : null);
    const cnt = countFilterRules(fg);
    filterChips.classList.toggle('hidden', !cnt);
    if (!cnt) return;

    const describeNode = (n) => {
      if (n.group) return `(${(n.group.rules || []).map(describeNode).join(` ${String(n.group.op || 'and').toUpperCase()} `)})`;
      const r = n.rule || {};
      const pname = props.find((p) => p.id === r.property_id)?.name || 'Property';
      return r.op === 'is_empty' || r.op === 'is_not_empty' ? `${pname} ${r.op.replace(/_/g, ' ')}` : `${pname} ${r.op} "${r.value}"`;
    };

    (fg.rules || []).forEach((node, idx) => {
      const chip = el('span', 'meta-pill',
        el('span', null, describeNode(node)),
        canEdit ? mkBtn('btn-ghost btn-xs', '×', {
          'aria-label': 'Remove filter',
          onClick: async () => {
            const nextRules = (fg.rules || []).filter((_, i) => i !== idx);
            const next = nextRules.length ? { op: fg.op || 'and', rules: nextRules } : [];
            filterDraft = normalizeFilterGroup(nextRules.length ? next : null, []);
            await saveFilters(next);
          },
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
      if (Array.isArray(r.properties)) {
        const byId = new Map(ctx.getProps().map((p) => [p.id, p]));
        model.properties = r.properties.map((sp) => mapStorePropToModel(sp, byId.get(sp.id)));
      }
      if (r.rows) model.rows = r.rows.map((x) => x.view_row || x);
      if (typeof r.total_count === 'number') model.total_count = r.total_count;
      model.has_more = Boolean(r.has_more);
      model.next_cursor = r.next_cursor || '';
      model.filter_group = r.filter_group || null;
      model.aggregations = r.aggregations || {};
      model.view_options = r.view_options || {};
      if (Array.isArray(r.templates)) model.templates = r.templates;
      if (r.board_columns) model.board_counts = Object.fromEntries(r.board_columns.map((c) => [c.label, c.count]));
      const patchSt = {
        sortDir: r.sort_dir === 'desc' ? 'desc' : 'asc',
        ...(r.sort_by ? { activeSort: r.sort_by } : {}),
        ...(r.quick_filter ? { activeFilter: r.quick_filter } : {}),
      };
      if (r.view) {
        model.cover_property_id = r.view.cover_property_id || '';
        model.saved_aggregations = parseJson(r.view.aggregations, {});
        patchSt.groupById = r.view.group_by_property_id || '';
        const parsedFilters = parseJson(r.view.filters, []);
        patchSt.savedFilters = Array.isArray(parsedFilters) ? parsedFilters : [];
        patchSt.savedSorts = parseJson(r.view.sorts, []);
        if (r.view.visible_property_ids) ctx.syncHiddenFromList(parseJson(r.view.visible_property_ids, []));
      }
      filterDraft = normalizeFilterGroup(model.filter_group, patchSt.savedFilters);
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
        if ('filters' in res.view) {
          const pf = parseJson(res.view.filters, []);
          patchSt.savedFilters = Array.isArray(pf) ? pf : [];
          model.filter_group = Array.isArray(pf) ? null : pf;
        }
        if ('sorts' in res.view) patchSt.savedSorts = parseJson(res.view.sorts, []);
        if ('group_by_property_id' in res.view) patchSt.groupById = res.view.group_by_property_id || '';
        if ('cover_property_id' in res.view) model.cover_property_id = res.view.cover_property_id || '';
        if ('aggregations' in res.view) model.saved_aggregations = parseJson(res.view.aggregations, {});
        if ('view_options' in res.view) model.view_options = parseJson(res.view.view_options, {});
        ctx.setState(patchSt);
      }
      if (refreshAfter) await refreshRowsFromServer();
    } catch (err) { fail(err); }
  }

  async function saveFilters(nextFilters) {
    if (Array.isArray(nextFilters)) {
      model.filter_group = null;
      ctx.setState({ savedFilters: nextFilters });
    } else {
      model.filter_group = nextFilters;
      ctx.setState({ savedFilters: [] });
    }
    await persistView({ filters: nextFilters }, true);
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

  async function openSchemaBar(prop = null) {
    if (!schemaBar) return;
    ctx.setState({ editingPropId: prop ? prop.id : '' });
    schemaBar.elements.name.value = prop ? prop.name : '';
    const typeSel = schemaBar.elements.type;
    let titleOpt = $('option[value="title"]', typeSel);
    if (prop?.type === 'title') {
      if (!titleOpt) typeSel.prepend(mkOpt('title', 'title', true));
      typeSel.value = 'title';
      typeSel.disabled = true;
    } else {
      titleOpt?.remove();
      typeSel.disabled = false;
      typeSel.value = prop ? prop.type : 'text';
    }
    schemaBar.elements.submitBtn.textContent = prop ? 'Save' : 'Add';
    schemaBar.classList.remove('hidden');
    await renderSchemaExtra(typeSel.value, prop);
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
    filterDraft = normalizeFilterGroup(model.filter_group, ctx.getState().savedFilters);
    if (!filterDraft.rules.length && ctx.getProps().length) {
      filterDraft.rules.push({ rule: { property_id: ctx.getProps()[0].id, op: 'eq', value: '' } });
    }
    renderFilterBuilder();
    filterBar.classList.toggle('hidden');
  }

  function openSortPopover(anchorEl) {
    const props = ctx.getProps();
    let draft = (ctx.getState().savedSorts || []).map((s) => ({ ...s }));
    if (!draft.length && props.length) draft.push({ property_id: props[0].id, dir: 'asc' });

    openPopover(anchorEl, 'Sort rows', (body, close) => {
      const renderRows = () => {
        clearChildren(body);
        draft.forEach((s, idx) => {
          body.append(el('div', 'db-sort-row',
            el('select', {
              className: 'select-compact', 'aria-label': 'Sort property',
              onChange: (e) => { s.property_id = e.target.value; },
            }, props.map((p) => mkOpt(p.id, p.name, p.id === s.property_id))),
            el('select', {
              className: 'select-compact', 'aria-label': 'Sort direction',
              onChange: (e) => { s.dir = e.target.value; },
            }, mkOpt('asc', 'Asc', s.dir !== 'desc'), mkOpt('desc', 'Desc', s.dir === 'desc')),
            mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Remove sort', onClick: () => { draft.splice(idx, 1); renderRows(); } })
          ));
        });
        body.append(el('div', 'db-popover-foot',
          draft.length < 5 ? mkBtn('btn-ghost btn-xs', '+ Add sort', {
            onClick: () => { if (props.length) { draft.push({ property_id: props[0].id, dir: 'asc' }); renderRows(); } },
          }) : null,
          mkBtn('btn-ghost btn-xs', 'Clear', {
            onClick: async () => { close(); await persistView({ sorts: [] }, true); },
          }),
          mkBtn('btn-primary btn-xs', 'Apply', {
            onClick: async () => {
              close();
              const valid = draft.filter((x) => x.property_id);
              await persistView({ sorts: valid }, true);
            },
          })
        ));
      };
      renderRows();
    });
  }

  function openAggPicker(anchorEl, prop) {
    if (!canEdit || !prop) return;
    const cur = model.saved_aggregations?.[prop.id] || model.aggregations?.[prop.id]?.fn || 'none';
    openPopover(anchorEl, `Calculate ${prop.name}`, (body, close) => {
      for (const [fn, label] of VIEW_AGGS) {
        body.append(mkBtn(`db-popover-item${cur === fn ? ' is-active' : ''}`, label, {
          onClick: async () => {
            close();
            const next = { ...(model.saved_aggregations || {}) };
            if (fn === 'none') delete next[prop.id];
            else next[prop.id] = fn;
            model.saved_aggregations = next;
            await persistView({ aggregations: next }, true);
          },
        }));
      }
    });
  }

  async function openRichCellPopover(triggerEl, rowId, propId) {
    const row = ctx.rowById?.(rowId);
    const prop = ctx.getProps().find((p) => p.id === propId);
    if (!row || !prop) return;
    const cell = ctx.cellOf(row, propId);
    await openRichCell(triggerEl, rowId, prop, {
      cell,
      fail,
      onCommit: async (val, links) => {
        const isRel = prop.type === 'relation';
        await ctx.patchProp(rowId, propId, val, undefined, isRel);
        const c = ctx.cellOf(row, propId);
        if (c && Array.isArray(links)) c.links = links;
        if (isRel) await refreshRowsFromServer();
        else ctx.renderView();
      },
    });
  }

  function openTemplatesMenu(anchorEl) {
    if (!canEdit) return;
    openPopover(anchorEl, 'Row templates', (body, close) => {
      const tpls = model.templates || [];
      if (!tpls.length) body.append(el('span', 'row-prop-readonly', 'No templates yet.'));
      for (const tpl of tpls) {
        body.append(mkBtn('db-popover-item', `${tpl.name}${tpl.is_default ? ' (Default)' : ''}`, {
          onClick: async () => {
            close();
            try {
              await post(`/api/v1/collections/${enc(model.collection_id)}/rows`, { title: tpl.name || 'Untitled', template_id: tpl.id });
              await refreshRowsFromServer();
              showToast(`Created from ${tpl.name}`);
            } catch (err) { fail(err); }
          },
        }));
      }
      body.append(el('div', 'db-popover-foot',
        mkBtn('btn-secondary btn-xs', 'Manage templates…', { onClick: () => { close(); openTemplatesModal(); } })
      ));
    });
  }

  async function openTemplatesModal() {
    openModal('Manage templates', (content) => {
      const listEl = el('div', 'db-popover-list', el('span', 'row-prop-readonly', 'Loading…'));
      const nameInp = el('input', { className: 'input-compact', placeholder: 'New template name…', required: true, 'aria-label': 'Template name' });
      const defChk = el('input', { type: 'checkbox', 'aria-label': 'Default template' });
      const form = el('form', 'db-modal-form',
        listEl,
        el('div', 'db-filter-row',
          nameInp,
          el('label', 'db-col-opt', defChk, el('span', null, 'Default')),
          mkBtn('btn-primary btn-xs', 'Create', { type: 'submit' })
        )
      );
      const reloadList = async () => {
        try {
          const res = await get(`/api/v1/collections/${enc(model.collection_id)}/templates`);
          const tpls = res?.templates || [];
          model.templates = tpls;
          clearChildren(listEl);
          if (!tpls.length) { listEl.append(el('span', 'row-prop-readonly', 'No templates yet.')); return; }
          for (const tpl of tpls) {
            listEl.append(el('div', 'db-tpl-row',
              el('span', null, `${tpl.name}${tpl.is_default ? ' • Default' : ''}`),
              el('span', 'db-filter-row',
                !tpl.is_default ? mkBtn('btn-ghost btn-xs', 'Set default', {
                  onClick: async () => { await patch(`/api/v1/collections/${enc(model.collection_id)}/templates/${enc(tpl.id)}`, { is_default: true }); reloadList(); },
                }) : null,
                mkBtn('btn-ghost btn-xs', 'Rename', {
                  onClick: async () => {
                    const n = ((await ask('Rename template', tpl.name)) || '').trim();
                    if (n) { await patch(`/api/v1/collections/${enc(model.collection_id)}/templates/${enc(tpl.id)}`, { name: n }); reloadList(); }
                  },
                }),
                mkBtn('btn-ghost btn-xs', '×', {
                  'aria-label': `Delete ${tpl.name}`,
                  onClick: async () => {
                    if (await ask(`Delete template "${tpl.name}"?`)) {
                      await del(`/api/v1/collections/${enc(model.collection_id)}/templates/${enc(tpl.id)}`);
                      reloadList();
                    }
                  },
                })
              )
            ));
          }
        } catch (err) { fail(err); }
      };
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = (nameInp.value || '').trim();
        if (!name) return;
        try {
          await post(`/api/v1/collections/${enc(model.collection_id)}/templates`, { name, is_default: defChk.checked });
          nameInp.value = '';
          defChk.checked = false;
          await reloadList();
          showToast('Saved template');
        } catch (err) { fail(err); }
      });
      content.append(form);
      reloadList();
    });
  }

  function exportCSV() {
    const vid = model.active_view_id || '';
    const href = scopeUrl(`/api/v1/collections/${enc(model.collection_id)}/export.csv${vid ? `?view=${enc(vid)}` : ''}`);
    const a = el('a', { href, download: '' });
    document.body.append(a);
    a.click();
    a.remove();
  }

  function openCSVImportModal() {
    if (!canEdit) return;
    openModal('Import CSV', (content, close) => {
      const fileInp = el('input', { type: 'file', accept: '.csv,text/csv', 'aria-label': 'Choose CSV file' });
      const textArea = el('textarea', { className: 'input-compact', placeholder: 'Title,Status,Priority\nTask A,To Do,High', 'aria-label': 'CSV content' });
      fileInp.addEventListener('change', async () => {
        const f = fileInp.files?.[0];
        if (f) textArea.value = await f.text();
      });
      const form = el('form', 'db-modal-form',
        fileInp, textArea,
        el('div', 'modal-footer modal-footer-end',
          mkBtn('btn-ghost btn-xs', 'Cancel', { onClick: close }),
          mkBtn('btn-primary btn-xs', 'Import', { type: 'submit' })
        )
      );
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const csv = (textArea.value || '').trim();
        if (!csv) { showToast('Provide CSV data to import.'); return; }
        try {
          const res = await post('/api/v1/collections/import-csv', { collection_id: model.collection_id, csv });
          close();
          await refreshRowsFromServer();
          showToast(`Imported ${res?.imported_rows ?? 0} rows`);
        } catch (err) { fail(err); }
      });
      content.append(form);
      focusElement(textArea);
    });
  }

  async function deleteProp(pid, propName) {
    if (!canEdit || !await ask(`Delete "${propName}"?`)) return;
    try {
      await del(`/api/v1/properties/${enc(pid)}`);
      model.properties = ctx.getProps().filter((p) => p.id !== pid);
      ctx.hiddenCols.delete(pid);
      const st = ctx.getState();
      const nextSt = { savedFilters: (st.savedFilters || []).filter((f) => f.property_id !== pid) };
      if (st.activeSort === pid) { nextSt.activeSort = 'id'; nextSt.sortDir = 'asc'; }
      if (st.filterCol === pid) nextSt.filterCol = '';
      if (st.groupById === pid) nextSt.groupById = '';
      if (st.editingPropId === pid) { nextSt.editingPropId = ''; schemaBar?.classList.add('hidden'); }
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
      panel.addEventListener('click', (e) => {
        const rb = e.target?.closest?.('[data-db-rich-cell]');
        if (rb && canEdit) openRichCellPopover(rb, rb.dataset.dbRichCell, rb.dataset.propId);
      });
      document.body.append(panel);
    }
    clearChildren(panel);
    panel.dataset.rowPageId = r.page_id;
    const bodyBox = el('div', 'row-peek-body', el('div', 'task-due-cell', 'Loading…'));
    panel.append(
      el('div', 'row-peek-head', el('span', 'task-id', r.row_code), el('a', { className: 'btn btn-ghost btn-xs', href: r.href, textContent: 'Open full page ↗' }), mkBtn('btn-ghost btn-xs', '×', { 'aria-label': 'Close peek panel', onClick: () => panel.remove() })),
      el('h3', 'row-peek-title', r.title),
      el('div', 'row-peek-props', ctx.getProps().map((p) => el('div', { className: 'row-peek-field', dataset: { peekProp: p.id } }, el('span', 'row-peek-label', p.name), ctx.mkCellNode(r, p, true)))),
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

  function addView() {
    if (!canEdit || !tabsWrap) return;
    openModal('New view', (content, close) => {
      const nTabs = $$('.view-tab', tabsWrap).length + 1;
      const kindSel = el('select', { className: 'select-compact', 'aria-label': 'View type' },
        VIEW_KINDS.map(([k, lbl]) => mkOpt(k, lbl, k === 'table'))
      );
      const nameInp = el('input', { className: 'input-compact', value: `Table ${nTabs}`, required: true, 'aria-label': 'View name' });
      kindSel.addEventListener('change', () => {
        const lbl = VIEW_KINDS.find(([k]) => k === kindSel.value)?.[1] || 'View';
        if (/^(Table|Board|List|Calendar|Gallery|Timeline) \d+$/.test(nameInp.value)) nameInp.value = `${lbl} ${nTabs}`;
      });
      const form = el('form', 'db-modal-form',
        el('label', 'db-col-opt', el('span', null, 'Type'), kindSel),
        el('label', 'db-col-opt', el('span', null, 'Name'), nameInp),
        el('div', 'modal-footer modal-footer-end',
          mkBtn('btn-ghost btn-xs', 'Cancel', { onClick: close }),
          mkBtn('btn-primary btn-xs', 'Create view', { type: 'submit' })
        )
      );
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = (nameInp.value || '').trim(), kind = kindSel.value;
        if (!name) return;
        try {
          const res = await post(`/api/v1/collections/${enc(model.collection_id)}/views`, { name, kind });
          if (!res?.view) return;
          close();
          const tab = el('a', {
            className: 'view-tab', href: '#', role: 'tab', 'aria-selected': 'false',
            textContent: res.view.name, dataset: { dbViewId: res.view.id, dbViewKind: res.view.kind },
          });
          tabsWrap.append(tab);
          tab.click();
          showToast(`Created ${res.view.name}`);
        } catch (err) { fail(err); }
      });
      content.append(form);
      focusElement(nameInp);
    });
  }

  function syncInlineCell(inp, raw) {
    if (!inp?.isConnected) return;
    const row = ctx.rowById(inp.dataset.rowPropInput), pid = inp.dataset.propId, pt = inp.dataset.propType;
    const prop = ctx.getProps().find((x) => x.id === pid), cell = ctx.cellOf(row, pid);
    if (cell && prop) hydrateCell(cell, prop);
    const prevEl = inp.previousElementSibling;
    if (pt === 'number' && prevEl?.classList?.contains('db-progress')) {
      prevEl.value = cell?.bar_percent || 0;
    } else if (pt === 'url' || pt === 'email' || pt === 'phone') {
      const href = cell?.url || (raw ? (pt === 'email' ? `mailto:${raw}` : pt === 'phone' ? `tel:${raw}` : raw) : '');
      const a = inp.nextElementSibling?.classList?.contains('db-link') ? inp.nextElementSibling : null;
      if (href) {
        if (a) a.href = href;
        else inp.after(el('a', { className: 'db-link', href, textContent: '↗', ...(pt === 'url' ? { target: '_blank', rel: 'noopener noreferrer' } : {}), 'aria-label': `Open ${inp.getAttribute('aria-label') || ''}` }));
      } else a?.remove();
    }
  }

  syncFilterChips();
  syncPager();

  return {
    openSchemaBar, toggleSchemaBar, toggleFilterBar, deleteProp, openRowPeek,
    renderColsMenu, renameView, deleteView, addView, persistView,
    refreshRowsFromServer, syncDerivedAndAggs, loadMoreRows, syncFilterChips, syncPager, syncInlineCell,
    openSortPopover, openAggPicker, openRichCellPopover, openTemplatesMenu,
    exportCSV, openCSVImportModal, hydrateCell,
  };
}

export default { initDBControls, openRichCell, hydrateCell, mountRowProps, initRowProperties };
