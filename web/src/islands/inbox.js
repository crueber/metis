// D5 Inbox Two-Pane Island (<= 4 KiB gzip, zero innerHTML).
import { errMsg, get, patch, post } from '../js/api.js';
import { $, $$, btn, clearChildren, el, enc, hit, readBootstrap, setTabActive } from '../js/dom.js';
import { subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

function initInbox() {
  const root = $('[data-island="inbox"]'), badge = $('#sidebar-inbox-badge'), bootstrap = readBootstrap(), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!root) return;
  const updateBadge = (c) => {
    const n = Math.max(0, Number(c) || 0);
    if (badge) { badge.textContent = String(n); badge.classList.toggle('hidden', n === 0); }
    const t = $('#inbox-tab-unread-count');
    if (t) t.textContent = String(n);
  };
  const fetchNotifs = (q) => get(`/api/v1/notifications?${q}`);
  if (bootstrap.user_id) {
    subscribeRealtime([`inbox:${bootstrap.user_id}`], async (f) => {
      if (f.type === 'inv' && f.topic === `inbox:${bootstrap.user_id}` && !root.dataset.selectedId) await reloadFilter(activeFilter);
    });
  }

  const listEl = $('#inbox-list', root), previewEl = $('#inbox-preview', root), wsSlug = root.dataset.wsSlug || '';
  let activeFilter = root.dataset.filter || 'all', selectedId = root.dataset.selectedId || '';
  const itemCache = new Map();

  const clearPreview = () => {
    selectedId = root.dataset.selectedId = '';
    root.classList.remove('has-selection');
    $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
    if (previewEl) { clearChildren(previewEl); previewEl.appendChild(el('div', { className: 'empty-card', textContent: 'Select a notification' })); }
  };

  const syncRowUnread = (row, isRead) => {
    if (!row) return;
    row.classList.toggle('is-read', isRead);
    const sr = $('.sr-only', row);
    if (isRead) sr?.remove();
    else if (!sr) $('.notif-actor-row', row)?.insertBefore(el('span', { className: 'sr-only', textContent: 'Unread: ' }), $('.notif-headline', row));
  };

  function renderPreview(it) {
    if (!previewEl) return;
    clearChildren(previewEl);
    if (!it) { clearPreview(); return; }
    previewEl.append(
      el('div', { className: 'preview-toolbar' },
        el('div', { className: 'breadcrumbs' }, btn('btn-ghost btn-xs inbox-back-btn', '← Back', { id: 'inbox-back-btn' }), el('span', { textContent: it.breadcrumb || '' })),
        el('div', { className: 'settings-inline-row' },
          btn('btn-xs', it.unread ? 'Mark as read' : 'Mark unread', { id: 'preview-toggle-read', dataset: { notifId: it.id, unread: String(Boolean(it.unread)) } }),
          it.page_href ? el('a', { className: 'btn btn-accent btn-xs', href: it.page_href, textContent: 'Open page ↗' }) : null)),
      el('div', { className: 'preview-card' },
        el('div', { className: 'section-kicker', textContent: 'Referenced block' }),
        el('h2', { className: 'doc-h2', textContent: it.page_title || 'Page' }),
        el('div', { className: 'doc-callout' }, el('div', { textContent: it.block_preview || 'Original block is no longer available.' }))),
      el('div', { className: 'preview-thread-card' },
        el('div', { className: 'section-kicker', textContent: 'Activity detail' }),
        el('div', { className: 'comment-card' },
          el('div', { className: 'comment-meta' },
            el('span', { className: 'comment-author' }, el('span', { className: `owner-mini ${it.actor_color || 'av-l'}`, 'aria-hidden': 'true', textContent: it.actor_initials || 'U' }), el('span', { textContent: it.actor_name || 'Member' })),
            el('span', { className: 'comment-time', textContent: it.time_label || '' })),
          el('div', { className: 'comment-text', textContent: it.snippet || '' })))
    );
  }

  const renderRow = (n) => {
    const row = el('div', { className: `notif-item${n.unread ? '' : ' is-read'}${n.id === selectedId ? ' selected' : ''}`, dataset: { notifId: n.id } },
      el('a', { className: 'notif-row-link', href: `/w/${enc(wsSlug)}/inbox?item=${enc(n.id)}&filter=${enc(activeFilter)}` },
        el('div', { className: 'notif-top' },
          el('div', { className: 'notif-actor-row' }, el('span', { className: 'unread-dot', 'aria-hidden': 'true' }), n.unread ? el('span', { className: 'sr-only', textContent: 'Unread: ' }) : null, el('span', { className: 'notif-headline', textContent: n.headline || '' })),
          el('span', { className: 'notif-time', textContent: n.time_label || '' })),
        n.snippet ? el('div', { className: 'notif-sub', textContent: n.snippet }) : null));
    if (n.type === 'access_request') {
      row.appendChild(el('div', { className: 'notif-actions' }, ...(n.request_status === 'pending'
        ? [btn('btn-accent btn-xs', 'Approve', { dataset: { reqAction: 'approve', reqId: n.access_request_id, notifId: n.id } }),
           btn('btn-xs', 'Decline', { dataset: { reqAction: 'decline', reqId: n.access_request_id, notifId: n.id } })]
        : [el('span', { className: `status-pill ${n.request_status === 'approved' ? 'st-done' : 'st-todo'}`, textContent: n.request_status === 'approved' ? `Approved · ${n.desired_role || 'Can edit'}` : 'Declined' })])));
    }
    return row;
  };

  async function reloadFilter(filter) {
    activeFilter = root.dataset.filter = filter;
    const hf = $('#mark-all-read-filter', root); if (hf) hf.value = filter;
    setTabActive($$('.inbox-tab', root), $(`.inbox-tab[data-inbox-filter="${filter}"]`, root));
    clearPreview();
    history.replaceState(null, '', `/w/${enc(wsSlug)}/inbox?filter=${enc(filter)}`);
    try {
      const res = await fetchNotifs(`filter=${enc(filter)}&limit=50`);
      if (typeof res?.unread === 'number') updateBadge(res.unread);
      clearChildren(listEl);
      const items = res?.items || [];
      if (!items.length) listEl.appendChild(el('div', { className: 'empty-state', textContent: filter === 'unread' ? "You're all caught up." : 'No notifications in this view.' }));
      else for (const it of items) { itemCache.set(it.id, it); listEl.appendChild(renderRow(it)); }
      if (res?.next_cursor) listEl.appendChild(el('div', { className: 'inbox-load-more-wrap' }, el('button', { className: 'btn btn-secondary btn-xs', id: 'inbox-load-more', type: 'button', textContent: 'Load more', dataset: { nextCursor: res.next_cursor } })));
    } catch (err) { fail(err); }
  }

  root.addEventListener('click', async (e) => {
    if (hit(e, '#inbox-back-btn')) { clearPreview(); history.replaceState(null, '', `/w/${enc(wsSlug)}/inbox?filter=${enc(activeFilter)}`); return; }
    const tab = hit(e, '.inbox-tab[data-inbox-filter]');
    if (tab) { e.preventDefault(); await reloadFilter(tab.dataset.inboxFilter || 'all'); return; }
    const reqBtn = hit(e, '[data-req-action]');
    if (reqBtn) {
      e.preventDefault(); e.stopPropagation();
      const { reqAction: action, reqId, notifId } = reqBtn.dataset, box = reqBtn.closest('.notif-actions');
      if (!reqId) return;
      $$('button', box).forEach((b) => { b.disabled = true; });
      try {
        const res = await post(`/api/v1/access-requests/${enc(reqId)}/decide`, { decision: action });
        if (box) { clearChildren(box); box.appendChild(el('span', { className: `status-pill ${action === 'approve' ? 'st-done' : 'st-todo'}`, textContent: action === 'approve' ? `Approved · ${res?.grant?.role || 'Can edit'}` : 'Declined' })); }
        const row = reqBtn.closest('.notif-item');
        if (row && !row.classList.contains('is-read')) {
          row.classList.add('is-read');
          updateBadge(typeof res?.unread === 'number' ? res.unread : Number(badge?.textContent || 0) - 1);
          if (activeFilter === 'unread') { row.remove(); if (selectedId === notifId) clearPreview(); }
        }
        showToast(action === 'approve' ? 'Granted access' : 'Declined access request');
      } catch (err) { $$('button', box).forEach((b) => { b.disabled = false; }); fail(err); }
      return;
    }
    const readBtn = hit(e, '#preview-toggle-read');
    if (readBtn) {
      const id = readBtn.dataset.notifId, nextRead = readBtn.dataset.unread === 'true';
      try {
        const res = await patch(`/api/v1/notifications/${enc(id)}`, { read: nextRead });
        const row = $(`.notif-item[data-notif-id="${CSS.escape(id)}"]`, listEl);
        syncRowUnread(row, nextRead);
        readBtn.dataset.unread = String(!nextRead);
        readBtn.textContent = nextRead ? 'Mark unread' : 'Mark as read';
        updateBadge(typeof res?.unread === 'number' ? res.unread : Number(badge?.textContent || 0) + (nextRead ? -1 : 1));
        if (activeFilter === 'unread' && nextRead && row) { row.remove(); clearPreview(); }
      } catch (err) { fail(err); }
      return;
    }
    const loadMore = hit(e, '#inbox-load-more');
    if (loadMore?.dataset.nextCursor) {
      loadMore.disabled = true; loadMore.textContent = 'Loading…';
      try {
        const res = await fetchNotifs(`filter=${enc(activeFilter)}&cursor=${enc(loadMore.dataset.nextCursor)}&limit=50`);
        const wrap = loadMore.closest('.inbox-load-more-wrap');
        for (const it of res?.items || []) { itemCache.set(it.id, it); listEl.insertBefore(renderRow(it), wrap); }
        if (res?.next_cursor) { loadMore.dataset.nextCursor = res.next_cursor; loadMore.disabled = false; loadMore.textContent = 'Load more'; }
        else wrap?.remove();
      } catch (err) { loadMore.disabled = false; loadMore.textContent = 'Load more'; fail(err); }
      return;
    }
    const rowLink = hit(e, '.notif-row-link');
    if (rowLink) {
      e.preventDefault();
      const row = rowLink.closest('.notif-item'), id = row?.dataset.notifId;
      if (!id) return;
      selectedId = root.dataset.selectedId = id;
      root.classList.add('has-selection');
      $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
      row.classList.add('selected');
      history.replaceState(null, '', `/w/${enc(wsSlug)}/inbox?item=${enc(id)}&filter=${enc(activeFilter)}`);
      try {
        const res = await fetchNotifs(`item=${enc(id)}&filter=${enc(activeFilter)}`);
        const found = res?.selected || (res?.items || []).find((x) => x.id === id) || itemCache.get(id);
        if (found) { itemCache.set(id, found); renderPreview(found); }
      } catch { if (itemCache.has(id)) renderPreview(itemCache.get(id)); }
    }
  });

  $('#mark-all-read-form', root)?.addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const res = await post('/api/v1/notifications/read-all', { filter: activeFilter });
      $$('.notif-item', listEl).forEach((n) => syncRowUnread(n, true));
      const tog = $('#preview-toggle-read', previewEl);
      if (tog) { tog.dataset.unread = 'false'; tog.textContent = 'Mark unread'; }
      updateBadge(typeof res?.unread === 'number' ? res.unread : 0);
      if (activeFilter === 'unread') { clearChildren(listEl); listEl.appendChild(el('div', { className: 'empty-state', textContent: "You're all caught up." })); clearPreview(); }
      showToast('Marked all notifications as read');
    } catch (err) { fail(err); }
  });
}

initInbox();
