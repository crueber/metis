// D5 Inbox Two-Pane Island (<= 4 KiB gzip, zero innerHTML).

import { ApiError, get, patch, post } from '../js/api.js';
import { $, $$, clearChildren, el, readBootstrap } from '../js/dom.js';
import { isRealtimeConnected, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

function initInbox() {
  const root = $('[data-island="inbox"]');
  const badge = $('#sidebar-inbox-badge');
  const bootstrap = readBootstrap();

  function updateBadge(count) {
    const n = Math.max(0, Number(count) || 0);
    if (badge) {
      badge.textContent = String(n);
      badge.classList.toggle('hidden', n === 0);
    }
    const tabCount = $('#inbox-tab-unread-count');
    if (tabCount) tabCount.textContent = String(n);
  }

  // Poll unread badge gently every 2s only as fallback when realtime is disconnected.
  let pollTimer = null;
  function startUnreadPoll() {
    if (!badge) return;
    clearInterval(pollTimer);
    pollTimer = setInterval(async () => {
      if (document.visibilityState !== 'visible' || isRealtimeConnected()) return;
      try {
        const res = await get('/api/v1/notifications?limit=1&filter=all');
        if (typeof res?.unread === 'number') updateBadge(res.unread);
      } catch { /* ignore transient poll errors */ }
    }, 2000);
  }
  startUnreadPoll();

  if (bootstrap.user_id) {
    subscribeRealtime([`inbox:${bootstrap.user_id}`], async (frame) => {
      if (frame.type !== 'inv' || frame.topic !== `inbox:${bootstrap.user_id}`) return;
      if (root) {
        await reloadFilter(activeFilter);
        return;
      }
      try {
        const res = await get('/api/v1/notifications?limit=1&filter=all');
        if (typeof res?.unread === 'number') updateBadge(res.unread);
      } catch { /* ignore transient error */ }
    });
  }

  if (!root) return;

  const listEl = $('#inbox-list', root);
  const previewEl = $('#inbox-preview', root);
  const wsSlug = root.dataset.wsSlug || '';
  let activeFilter = root.dataset.filter || 'all';
  let selectedId = root.dataset.selectedId || '';

  function clearPreview() {
    selectedId = '';
    root.dataset.selectedId = '';
    $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
    if (previewEl) {
      clearChildren(previewEl);
      previewEl.appendChild(el('div', { className: 'empty-card', textContent: 'Select a notification' }));
    }
  }

  function renderPreview(item) {
    if (!previewEl) return;
    clearChildren(previewEl);
    if (!item) {
      clearPreview();
      return;
    }
    previewEl.appendChild(el('div', { className: 'preview-toolbar' },
      el('div', { className: 'breadcrumbs' }, el('span', { textContent: item.breadcrumb || '' })),
      el('div', { className: 'settings-inline-row' },
        el('button', {
          className: 'btn btn-xs',
          id: 'preview-toggle-read',
          type: 'button',
          textContent: item.unread ? 'Mark as read' : 'Mark unread',
          dataset: { notifId: item.id, unread: item.unread ? 'true' : 'false' },
        }),
        item.page_href ? el('a', { className: 'btn btn-accent btn-xs', href: item.page_href, textContent: 'Open page ↗' }) : null
      )
    ));
    previewEl.appendChild(el('div', { className: 'preview-card' },
      el('div', { className: 'section-kicker', textContent: 'Referenced block' }),
      el('h2', { className: 'doc-h2', textContent: item.page_title || 'Page' }),
      el('div', { className: 'doc-callout' }, el('div', { textContent: item.block_preview || 'Original block is no longer available.' }))
    ));
    previewEl.appendChild(el('div', { className: 'preview-thread-card' },
      el('div', { className: 'section-kicker', textContent: 'Activity detail' }),
      el('div', { className: 'comment-card' },
        el('div', { className: 'comment-meta' },
          el('span', { className: 'comment-author' },
            el('span', { className: `owner-mini ${item.actor_color || 'av-l'}`, 'aria-hidden': 'true', textContent: item.actor_initials || 'U' }),
            el('span', { textContent: item.actor_name || 'Member' })
          ),
          el('span', { className: 'comment-time', textContent: item.time_label || '' })
        ),
        el('div', { className: 'comment-text', textContent: item.snippet || '' })
      )
    ));
  }

  function buildNotifRow(n) {
    const row = el('div', { className: `notif-item${n.unread ? '' : ' is-read'}${n.id === selectedId ? ' selected' : ''}`, dataset: { notifId: n.id } },
      el('a', { className: 'notif-row-link', href: `/w/${encodeURIComponent(wsSlug)}/inbox?item=${encodeURIComponent(n.id)}&filter=${encodeURIComponent(activeFilter)}` },
        el('div', { className: 'notif-top' },
          el('div', { className: 'notif-actor-row' },
            el('span', { className: 'unread-dot', 'aria-hidden': 'true' }),
            el('span', { className: 'notif-headline', textContent: n.headline || '' })
          ),
          el('span', { className: 'notif-time', textContent: n.time_label || '' })
        ),
        n.snippet ? el('div', { className: 'notif-sub', textContent: n.snippet }) : null
      )
    );
    if (n.type === 'access_request') {
      const actions = el('div', { className: 'notif-actions' });
      if (n.request_status === 'pending') {
        actions.appendChild(el('button', { className: 'btn btn-accent btn-xs', type: 'button', textContent: 'Approve', dataset: { reqAction: 'approve', reqId: n.access_request_id, notifId: n.id } }));
        actions.appendChild(el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Decline', dataset: { reqAction: 'decline', reqId: n.access_request_id, notifId: n.id } }));
      } else {
        actions.appendChild(el('span', {
          className: `status-pill ${n.request_status === 'approved' ? 'st-done' : 'st-todo'}`,
          textContent: n.request_status === 'approved' ? `Approved · ${n.desired_role || 'Can edit'}` : 'Declined',
        }));
      }
      row.appendChild(actions);
    }
    return row;
  }

  async function reloadFilter(filter) {
    activeFilter = filter;
    root.dataset.filter = filter;
    $$('.inbox-tab', root).forEach((t) => {
      const act = t.dataset.inboxFilter === filter;
      t.classList.toggle('active', act);
      t.setAttribute('aria-selected', act ? 'true' : 'false');
    });
    clearPreview();
    window.history.replaceState(null, '', `/w/${encodeURIComponent(wsSlug)}/inbox?filter=${encodeURIComponent(filter)}`);
    try {
      const res = await get(`/api/v1/notifications?filter=${encodeURIComponent(filter)}&limit=50`);
      if (typeof res?.unread === 'number') updateBadge(res.unread);
      clearChildren(listEl);
      const items = res?.items || [];
      if (items.length === 0) {
        listEl.appendChild(el('div', { className: 'empty-state', textContent: filter === 'unread' ? "You're all caught up." : 'No notifications in this view.' }));
      } else {
        for (const it of items) listEl.appendChild(buildNotifRow(it));
      }
      if (res?.next_cursor) {
        listEl.appendChild(el('div', { className: 'inbox-load-more-wrap' },
          el('button', { className: 'btn btn-secondary btn-xs', id: 'inbox-load-more', type: 'button', textContent: 'Load more', dataset: { nextCursor: res.next_cursor } })
        ));
      }
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to load inbox');
    }
  }

  root.addEventListener('click', async (e) => {
    const tab = e.target.closest?.('.inbox-tab[data-inbox-filter]');
    if (tab) {
      e.preventDefault();
      await reloadFilter(tab.dataset.inboxFilter || 'all');
      return;
    }

    const reqBtn = e.target.closest?.('[data-req-action]');
    if (reqBtn) {
      e.preventDefault();
      e.stopPropagation();
      const action = reqBtn.dataset.reqAction;
      const reqId = reqBtn.dataset.reqId;
      const notifId = reqBtn.dataset.notifId;
      if (!reqId) return;
      reqBtn.disabled = true;
      try {
        const res = await post(`/api/v1/access-requests/${encodeURIComponent(reqId)}/decide`, { decision: action });
        const box = reqBtn.closest('.notif-actions');
        if (box) {
          clearChildren(box);
          box.appendChild(el('span', {
            className: `status-pill ${action === 'approve' ? 'st-done' : 'st-todo'}`,
            textContent: action === 'approve' ? `Approved · ${res?.grant?.role || 'Can edit'}` : 'Declined',
          }));
        }
        const row = reqBtn.closest('.notif-item');
        if (row && !row.classList.contains('is-read')) {
          row.classList.add('is-read');
          if (typeof res?.unread === 'number') updateBadge(res.unread);
          else if (badge) updateBadge(Number(badge.textContent || 0) - 1);
          if (activeFilter === 'unread') {
            row.remove();
            if (selectedId === notifId) clearPreview();
          }
        }
        showToast(action === 'approve' ? 'Granted access' : 'Declined access request');
      } catch (err) {
        reqBtn.disabled = false;
        showToast(err instanceof ApiError ? err.message : 'Unable to decide access request');
      }
      return;
    }

    const readBtn = e.target.closest?.('#preview-toggle-read');
    if (readBtn) {
      const id = readBtn.dataset.notifId;
      const wasUnread = readBtn.dataset.unread === 'true';
      const nextRead = wasUnread;
      try {
        const res = await patch(`/api/v1/notifications/${encodeURIComponent(id)}`, { read: nextRead });
        const row = $(`.notif-item[data-notif-id="${CSS.escape(id)}"]`, listEl);
        if (row) row.classList.toggle('is-read', nextRead);
        readBtn.dataset.unread = nextRead ? 'false' : 'true';
        readBtn.textContent = nextRead ? 'Mark unread' : 'Mark as read';
        if (typeof res?.unread === 'number') updateBadge(res.unread);
        else if (badge) updateBadge(Number(badge.textContent || 0) + (nextRead ? -1 : 1));
        if (activeFilter === 'unread' && nextRead && row) {
          row.remove();
          clearPreview();
        }
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to update notification');
      }
      return;
    }

    const loadMore = e.target.closest?.('#inbox-load-more');
    if (loadMore) {
      const cursor = loadMore.dataset.nextCursor;
      if (!cursor) return;
      loadMore.disabled = true;
      loadMore.textContent = 'Loading…';
      try {
        const res = await get(`/api/v1/notifications?filter=${encodeURIComponent(activeFilter)}&cursor=${encodeURIComponent(cursor)}&limit=50`);
        const wrap = loadMore.closest('.inbox-load-more-wrap');
        for (const it of res?.items || []) {
          listEl.insertBefore(buildNotifRow(it), wrap);
        }
        if (res?.next_cursor) {
          loadMore.dataset.nextCursor = res.next_cursor;
          loadMore.disabled = false;
          loadMore.textContent = 'Load more';
        } else if (wrap) {
          wrap.remove();
        }
      } catch (err) {
        loadMore.disabled = false;
        loadMore.textContent = 'Load more';
        showToast(err instanceof ApiError ? err.message : 'Unable to load more');
      }
      return;
    }

    const rowLink = e.target.closest?.('.notif-row-link');
    if (rowLink) {
      e.preventDefault();
      const row = rowLink.closest('.notif-item');
      const id = row?.dataset.notifId;
      if (!id) return;
      selectedId = id;
      root.dataset.selectedId = id;
      $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
      row.classList.add('selected');
      window.history.replaceState(null, '', `/w/${encodeURIComponent(wsSlug)}/inbox?item=${encodeURIComponent(id)}&filter=${encodeURIComponent(activeFilter)}`);
      try {
        const res = await get(`/api/v1/notifications?item=${encodeURIComponent(id)}&filter=${encodeURIComponent(activeFilter)}`);
        const found = (res?.items || []).find((x) => x.id === id);
        if (found) renderPreview(found);
      } catch { /* fallback: follow link */ }
    }
  });

  const markAllForm = $('#mark-all-read-form', root);
  if (markAllForm) {
    markAllForm.addEventListener('submit', async (e) => {
      e.preventDefault();
      try {
        await post('/api/v1/notifications/read-all', {});
        $$('.notif-item', listEl).forEach((n) => n.classList.add('is-read'));
        updateBadge(0);
        if (activeFilter === 'unread') {
          clearChildren(listEl);
          listEl.appendChild(el('div', { className: 'empty-state', textContent: "You're all caught up." }));
          clearPreview();
        }
        showToast('Marked all notifications as read');
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to mark all read');
      }
    });
  }
}

initInbox();
