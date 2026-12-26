// D5 Inbox Two-Pane Island (eager bootstrap + lazy renderer, zero innerHTML).
import { errMsg, get, patch, post, scopeUrl } from '../js/api.js';
import { $, $$, btn, clearChildren, el, enc, hit, readBootstrap, setTabActive, skeletons } from '../js/dom.js';
import { getTabConnId, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

export function mountInbox() {
  const nav = (window.__metisNav ??= {}), root = $('[data-island="inbox"]'), badge = $('#sidebar-inbox-badge'), bootstrap = readBootstrap(), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!root || nav.inbox?.el === root) return;
  nav.inbox?.destroy();
  let alive = true, uiPromise = null, reloadSeq = 0;
  const connId = getTabConnId();
  const withConn = (u) => `${u}${u.includes('?') ? '&' : '?'}conn_id=${enc(connId)}`;
  const connHdr = { headers: { 'X-Metis-Conn-Id': connId } };
  const ui = () => (uiPromise ??= import('/static/blocks/inbox/render.js'));
  ui().catch(() => {});
  const setUnread = (r, fb) => {
    const n = Math.max(0, Number(typeof r?.unread === 'number' ? r.unread : fb) || 0);
    if (badge) { badge.textContent = n; badge.classList.toggle('hidden', !n); }
    const t = $('#inbox-tab-unread-count');
    if (t) t.textContent = n;
  };
  const wsQ = bootstrap.workspace_id ? `workspace_id=${enc(bootstrap.workspace_id)}` : '';
  const withWs = (u) => (wsQ ? `${u}${u.includes('?') ? '&' : '?'}${wsQ}` : u);
  const fetchNotifs = (q) => get(withWs(`/api/v1/notifications?${q}`));
  const unsubRT = bootstrap.user_id ? subscribeRealtime([`inbox:${bootstrap.user_id}`], async (f) => {
    if (f.origin_conn && f.origin_conn === connId) return;
    if (alive && f.topic === `inbox:${bootstrap.user_id}` && (f.type === 'inv' || f.type === 'page_edited')) await reloadFilter(activeFilter, true);
  }) : null;

  const listEl = $('#inbox-list', root), previewEl = $('#inbox-preview', root), wsSlug = root.dataset.wsSlug || '';
  const inboxUrl = (q) => scopeUrl(`/w/${enc(wsSlug)}/inbox?${q}`);
  const rowHref = (id) => inboxUrl(`item=${enc(id)}&filter=${enc(activeFilter)}`);
  let activeFilter = root.dataset.filter || 'all', selectedId = root.dataset.selectedId || '';
  const setSel = (id) => { selectedId = root.dataset.selectedId = id; };
  const itemCache = new Map();

  async function selectRow(row) {
    const id = row?.dataset?.notifId;
    if (!id) return;
    setSel(id);
    root.classList.add('has-selection');
    $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
    row.classList.add('selected');
    history.replaceState(null, '', rowHref(id));
    const m = await ui();
    try {
      const res = await fetchNotifs(`item=${enc(id)}&filter=${enc(activeFilter)}`);
      const found = res?.selected || (res?.items || []).find((x) => x.id === id) || itemCache.get(id);
      if (found) { itemCache.set(id, found); m.renderPreview(previewEl, found, () => m.clearPreview(root, listEl, previewEl, setSel)); }
    } catch { if (itemCache.has(id)) m.renderPreview(previewEl, itemCache.get(id), () => m.clearPreview(root, listEl, previewEl, setSel)); }
  }

  async function advanceAfterRemove(row) {
    const m = await ui();
    const sib = row.nextElementSibling?.classList?.contains('notif-item') ? row.nextElementSibling : (row.previousElementSibling?.classList?.contains('notif-item') ? row.previousElementSibling : null);
    row.remove();
    if (sib) { await selectRow(sib); return; }
    m.clearPreview(root, listEl, previewEl, setSel);
    if (!$('.notif-item', listEl)) { clearChildren(listEl); listEl.append(m.caughtUp(() => reloadFilter('all'))); }
  }

  async function reloadFilter(filter, keepSel = false) {
    const seq = ++reloadSeq, prevSel = keepSel ? selectedId : '';
    activeFilter = root.dataset.filter = filter;
    const hf = $('#mark-all-read-filter', root); if (hf) hf.value = filter;
    setTabActive($$('.inbox-tab', root), $(`.inbox-tab[data-inbox-filter="${filter}"]`, root));
    const m = await ui();
    if (!alive || seq !== reloadSeq) return;
    if (!prevSel) { m.clearPreview(root, listEl, previewEl, setSel); history.replaceState(null, '', inboxUrl(`filter=${enc(filter)}`)); }
    clearChildren(listEl);
    listEl?.append(skeletons(4));
    try {
      const res = await fetchNotifs(`filter=${enc(filter)}&limit=50`);
      if (!alive || seq !== reloadSeq) return;
      if (typeof res?.unread === 'number') setUnread(res);
      clearChildren(listEl);
      const items = res?.items || [];
      if (!items.length) {
        m.clearPreview(root, listEl, previewEl, setSel);
        listEl.append(filter === 'unread' ? m.caughtUp(() => reloadFilter('all')) : el('div', 'empty-state', 'No notifications in this view.'));
      } else {
        const keep = keepSel && prevSel && selectedId === prevSel && items.some((x) => x.id === prevSel);
        if (keep) setSel(prevSel);
        else if (selectedId === prevSel) setSel('');
        for (const it of items) { itemCache.set(it.id, it); listEl.append(m.renderRow(it, selectedId, rowHref)); }
      }
      if (res?.next_cursor) listEl.append(el('div', 'inbox-load-more-wrap', btn('btn-secondary btn-xs', 'Load more', { id: 'inbox-load-more', dataset: { nextCursor: res.next_cursor } })));
    } catch (err) {
      if (!alive || seq !== reloadSeq) return;
      clearChildren(listEl);
      listEl?.append(el('div', 'empty-state', el('span', null, `${errMsg(err, 'Unable to load notifications')} `), btn('btn-xs', 'Retry', { onClick: () => reloadFilter(filter, keepSel) })));
      if (!keepSel) fail(err);
    }
  }

  root.addEventListener('click', async (e) => {
    if (hit(e, '#inbox-back-btn')) { const m = await ui(); m.clearPreview(root, listEl, previewEl, setSel); history.replaceState(null, '', inboxUrl(`filter=${enc(activeFilter)}`)); return; }
    const tab = hit(e, '.inbox-tab[data-inbox-filter]');
    if (tab) { e.preventDefault(); await reloadFilter(tab.dataset.inboxFilter || 'all'); return; }
    const reqBtn = hit(e, '[data-req-action]');
    if (reqBtn) {
      e.preventDefault(); e.stopPropagation();
      const { reqAction: action, reqId, notifId } = reqBtn.dataset, box = reqBtn.closest('.notif-actions'), m = await ui();
      if (!reqId) return;
      $$('button', box).forEach((b) => { b.disabled = true; });
      try {
        const res = await post(withConn(`/api/v1/access-requests/${enc(reqId)}/decide`), { decision: action }, connHdr);
        const role = res?.grant?.role || itemCache.get(notifId)?.desired_role;
        const row = notifId ? $(`.notif-item[data-notif-id="${CSS.escape(notifId)}"]`, listEl) : reqBtn.closest('.notif-item');
        for (const bx of [box, row && $('.notif-actions', row), selectedId === notifId && $('.notif-actions', previewEl)]) {
          if (bx) { clearChildren(bx); bx.append(m.reqPill(action === 'approve', role)); }
        }
        if (itemCache.has(notifId)) Object.assign(itemCache.get(notifId), { request_status: action === 'approve' ? 'approved' : 'declined', desired_role: role, unread: false });
        if (row && !row.classList.contains('is-read')) {
          m.syncRowUnread(row, true);
          setUnread(res, Number(badge?.textContent || 0) - 1);
          if (activeFilter === 'unread') await advanceAfterRemove(row);
        }
        showToast(action === 'approve' ? 'Granted access' : 'Declined access request');
      } catch (err) { $$('button', box).forEach((b) => { b.disabled = false; }); fail(err); }
      return;
    }
    const readBtn = hit(e, '#preview-toggle-read');
    if (readBtn) {
      const id = readBtn.dataset.notifId, nextRead = readBtn.dataset.unread === 'true', m = await ui();
      try {
        const res = await patch(withConn(withWs(`/api/v1/notifications/${enc(id)}`)), { read: nextRead }, connHdr);
        const row = $(`.notif-item[data-notif-id="${CSS.escape(id)}"]`, listEl);
        if (itemCache.has(id)) itemCache.get(id).unread = !nextRead;
        m.syncRowUnread(row, nextRead);
        readBtn.dataset.unread = !nextRead;
        readBtn.textContent = nextRead ? 'Mark unread' : 'Mark as read';
        setUnread(res, Number(badge?.textContent || 0) + (nextRead ? -1 : 1));
        if (activeFilter === 'unread' && nextRead && row) await advanceAfterRemove(row);
        if (nextRead) m.undoToast('Marked as read', async () => {
          try {
            const ur = await patch(withConn(withWs(`/api/v1/notifications/${enc(id)}`)), { read: false }, connHdr);
            if (itemCache.has(id)) itemCache.get(id).unread = true;
            setUnread(ur, Number(badge?.textContent || 0) + 1);
            if (activeFilter === 'unread') await reloadFilter('unread', true);
            else {
              m.syncRowUnread($(`.notif-item[data-notif-id="${CSS.escape(id)}"]`, listEl), false);
              if (selectedId === id) { const tb = $('#preview-toggle-read', previewEl); if (tb) { tb.dataset.unread = 'true'; tb.textContent = 'Mark as read'; } }
            }
          } catch (err) { fail(err); }
        });
      } catch (err) { fail(err); }
      return;
    }
    const loadMore = hit(e, '#inbox-load-more');
    if (loadMore?.dataset.nextCursor) {
      loadMore.disabled = true; loadMore.textContent = 'Loading…';
      const m = await ui();
      try {
        const res = await fetchNotifs(`filter=${enc(activeFilter)}&cursor=${enc(loadMore.dataset.nextCursor)}&limit=50`);
        const wrap = loadMore.closest('.inbox-load-more-wrap');
        for (const it of res?.items || []) { itemCache.set(it.id, it); listEl.insertBefore(m.renderRow(it, selectedId, rowHref), wrap); }
        if (res?.next_cursor) { loadMore.dataset.nextCursor = res.next_cursor; loadMore.disabled = false; loadMore.textContent = 'Load more'; }
        else wrap?.remove();
      } catch (err) { loadMore.disabled = false; loadMore.textContent = 'Load more'; fail(err); }
      return;
    }
    const rowLink = hit(e, '.notif-row-link');
    if (rowLink) { e.preventDefault(); await selectRow(rowLink.closest('.notif-item')); }
  });

  $('#mark-all-read-form', root)?.addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const m = await ui(), res = await post(withConn(withWs('/api/v1/notifications/read-all')), { filter: activeFilter }, connHdr);
      $$('.notif-item', listEl).forEach((n) => m.syncRowUnread(n, true));
      const tog = $('#preview-toggle-read', previewEl);
      if (tog) { tog.dataset.unread = 'false'; tog.textContent = 'Mark unread'; }
      setUnread(res, 0);
      if (activeFilter === 'unread') { clearChildren(listEl); listEl.append(m.caughtUp(() => reloadFilter('all'))); m.clearPreview(root, listEl, previewEl, setSel); }
      showToast('Marked all notifications as read');
    } catch (err) { fail(err); }
  });
  nav.inbox = { el: root, destroy: () => { nav.inbox = null; alive = false; unsubRT?.(); } };
}

mountInbox();
export default mountInbox;
