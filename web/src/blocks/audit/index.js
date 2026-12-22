// Lazy Audit Log viewer & hash-chain verification controller for Settings -> Audit Log.
import { errMsg, get, scopeUrl } from '../../js/api.js';
import { $, $$, clearChildren, el, enc, readBootstrap } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

function ensureDrawerStyle() {
  if (!$('link[href*="blocks/drawer/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/drawer/style.css') }));
  }
}

function fieldVal(ev, ...keys) {
  for (const k of keys) {
    if (ev && ev[k] !== undefined && ev[k] !== null && ev[k] !== '') return ev[k];
  }
  return '';
}

function formatTS(raw) {
  if (!raw) return '—';
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return String(raw);
  return d.toISOString().replace('T', ' ').slice(0, 19) + 'Z';
}

function buildAuditRow(ev) {
  const ts = fieldVal(ev, 'created_at', 'CreatedAt');
  const timeLbl = fieldVal(ev, 'time_label', 'TimeLabel') || formatTS(ts);
  const actor = fieldVal(ev, 'actor_name', 'ActorName', 'actor_id', 'ActorID', 'actor_kind', 'ActorKind') || 'system';
  const action = fieldVal(ev, 'action', 'Action');
  const tType = fieldVal(ev, 'target_type', 'TargetType');
  const tId = fieldVal(ev, 'target_id', 'TargetID');
  const outcome = fieldVal(ev, 'outcome', 'Outcome') || 'allow';
  const ip = fieldVal(ev, 'ip', 'IP') || '—';
  const tgtCell = tType
    ? el('td', null, tId ? `${tType} · ` : tType, tId ? el('code', null, tId) : null)
    : el('td', null, tId ? el('code', null, tId) : '—');
  return el('tr', null,
    el('td', { title: ts || timeLbl }, String(timeLbl)),
    el('td', null, String(actor)),
    el('td', null, el('code', null, String(action))),
    tgtCell,
    el('td', null, el('span', 'badge-neutral', String(outcome))),
    el('td', null, String(ip))
  );
}

export function initAuditLog() {
  const root = $('[data-island="audit-log"]');
  if (!root || root.dataset.auditBound === '1') return;
  root.dataset.auditBound = '1';
  ensureDrawerStyle();

  const bootstrap = readBootstrap();
  const wsId = root.dataset.wsId || root.dataset.workspaceId || bootstrap.workspace_id || '';
  if (!wsId) return;

  const badge = $('[data-audit-chain-badge], #audit-chain-badge, .audit-chain-badge', root);
  const tbody = $('[data-audit-tbody], #audit-table-body, .audit-table tbody', root);
  const moreBtn = $('[data-audit-load-more], #audit-load-more, [data-audit-more]', root);
  const form = $('#audit-filter-form, #audit-filters-form, .audit-filter-form, .audit-filters', root);
  const getInput = (name, fallbackSel) => $(`[name="${name}"]`, root) || $(fallbackSel, root);
  const actionEl = getInput('action', '#audit-filter-action');
  const actorEl = getInput('actor_id', '#audit-filter-actor');
  const sinceEl = getInput('since', '#audit-filter-since');
  const untilEl = getInput('until', '#audit-filter-until');

  let nextCursor = root.dataset.nextCursor || moreBtn?.dataset.cursor || '';
  let reqSeq = 0;

  const activeParams = (cursor = '') => {
    const p = new URLSearchParams();
    const pairs = [
      ['action', actionEl?.value],
      ['actor_id', actorEl?.value],
      ['since', sinceEl?.value],
      ['until', untilEl?.value],
      ['cursor', cursor],
    ];
    for (const [k, v] of pairs) {
      const s = String(v || '').trim();
      if (s) p.set(k, s);
    }
    return p;
  };

  const syncExportLinks = () => {
    const p = activeParams();
    for (const link of $$('[data-audit-export], a[href*="/audit"]', root)) {
      if (!link.dataset.auditExport && !link.getAttribute('href')?.includes('/api/v1/workspaces/')) continue;
      const fmt = link.dataset.auditExport || new URL(link.getAttribute('href') || '', location.href).searchParams.get('format') || 'csv';
      const q = new URLSearchParams(p);
      q.set('format', fmt);
      q.set('download', '1');
      link.href = scopeUrl(`/api/v1/workspaces/${enc(wsId)}/audit?${q.toString()}`);
    }
  };

  const updateChainBadge = (res) => {
    if (!badge) return;
    const valid = res?.chain?.ok ?? res?.chain_valid ?? res?.chain?.valid ?? res?.integrity_ok;
    if (typeof valid !== 'boolean') return;
    badge.className = `audit-chain-badge ${valid ? 'is-ok' : 'is-error'}`;
    const count = res?.chain?.checked ?? res?.chain_count ?? res?.chain?.count;
    const head = res?.chain?.head_hash || '';
    clearChildren(badge);
    badge.append(
      el('span', null, valid ? 'Hash chain verified' : 'Hash chain mismatch'),
      typeof count === 'number' ? el('span', 'audit-chain-meta', `${count} events${head ? ` · head ${head}` : ''}`) : null
    );
  };

  const load = async (append = false) => {
    const seq = ++reqSeq;
    const p = activeParams(append ? nextCursor : '');
    if (moreBtn) moreBtn.disabled = true;
    try {
      const q = p.toString();
      const res = await get(`/api/v1/workspaces/${enc(wsId)}/audit${q ? `?${q}` : ''}`);
      if (seq !== reqSeq) return;
      updateChainBadge(res);
      const items = res?.items || res?.events || [];
      if (tbody) {
        if (!append) clearChildren(tbody);
        if (!append && !items.length) {
          tbody.append(el('tr', null, el('td', { colSpan: '6', className: 'settings-muted' }, 'No matching audit events.')));
        } else {
          for (const ev of items) tbody.append(buildAuditRow(ev));
        }
      }
      nextCursor = res?.next_cursor || '';
      if (moreBtn) {
        moreBtn.hidden = !(res?.has_more && nextCursor);
        moreBtn.classList.toggle('hidden', !(res?.has_more && nextCursor));
        moreBtn.disabled = false;
      }
    } catch (err) {
      if (moreBtn) moreBtn.disabled = false;
      showToast(errMsg(err, 'Unable to load audit log'));
    }
  };

  const onFilterChange = () => {
    nextCursor = '';
    syncExportLinks();
    load(false);
  };

  form?.addEventListener('submit', (e) => { e.preventDefault(); onFilterChange(); });
  for (const inp of [actionEl, actorEl, sinceEl, untilEl]) {
    inp?.addEventListener('change', onFilterChange);
  }
  moreBtn?.addEventListener('click', () => { if (nextCursor) load(true); });

  syncExportLinks();
  if (!tbody?.children.length || root.dataset.autoload === '1') load(false);
}

export default initAuditLog;
