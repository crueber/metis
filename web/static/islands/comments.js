// D4 Comments & Backlinks Drawer Island (<= 5 KiB gzip, zero innerHTML).

import { ApiError, patch, post } from '../js/api.js';
import { $, $$, el, focusElement } from '../js/dom.js';
import { showToast } from '../js/toast.js';

function initCommentsDrawer() {
  const drawer = $('#right-drawer');
  const toggleBtn = $('#toggle-drawer');
  if (!drawer) return;

  function setDrawerOpen(open) {
    drawer.classList.toggle('hidden', !open);
    if (toggleBtn) {
      toggleBtn.classList.toggle('active', open);
      toggleBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
    }
  }

  if (toggleBtn) {
    toggleBtn.addEventListener('click', () => {
      setDrawerOpen(drawer.classList.contains('hidden'));
    });
  }

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !drawer.classList.contains('hidden') && window.innerWidth <= 1080) {
      setDrawerOpen(false);
      if (toggleBtn) focusElement(toggleBtn);
    }
  });

  function updateOpenCount(delta) {
    for (const counter of [$('#topbar-comment-count'), $('#drawer-open-count')]) {
      if (!counter) continue;
      const cur = Math.max(0, Number(counter.textContent || 0) + delta);
      counter.textContent = String(cur);
    }
  }

  function syncSendDisabled() {
    const input = $('#comment-reply-input', drawer);
    const submit = $('#comment-reply-submit', drawer);
    if (input && submit) {
      submit.disabled = input.value.trim().length === 0;
    }
  }

  drawer.addEventListener('input', (e) => {
    if (e.target.id === 'comment-reply-input') {
      syncSendDisabled();
    }
  });

  drawer.addEventListener('click', async (e) => {
    if (e.target.closest?.('#close-drawer')) {
      setDrawerOpen(false);
      if (toggleBtn) focusElement(toggleBtn);
      return;
    }

    const tab = e.target.closest?.('.drawer-tab[data-drawer-tab]');
    if (tab) {
      const target = tab.dataset.drawerTab;
      $$('.drawer-tab', drawer).forEach((t) => {
        const act = t === tab;
        t.classList.toggle('active', act);
        t.setAttribute('aria-selected', act ? 'true' : 'false');
      });
      const isComments = target !== 'backlinks';
      $('#drawer-panel-comments', drawer)?.classList.toggle('hidden', !isComments);
      $('#drawer-reply-footer', drawer)?.classList.toggle('hidden', !isComments);
      $('#drawer-panel-backlinks', drawer)?.classList.toggle('hidden', isComments);
      return;
    }

    const resolveBtn = e.target.closest?.('[data-thread-resolve]');
    if (resolveBtn) {
      const threadId = resolveBtn.dataset.threadResolve;
      const group = resolveBtn.closest('.thread-group');
      if (!threadId || !group) return;
      const wasResolved = group.classList.contains('is-resolved');
      const nextStatus = wasResolved ? 'open' : 'resolved';

      resolveBtn.disabled = true;
      try {
        await patch(`/api/v1/threads/${encodeURIComponent(threadId)}`, { status: nextStatus });
        const isResolved = nextStatus === 'resolved';
        group.classList.toggle('is-resolved', isResolved);
        group.dataset.threadStatus = nextStatus;
        resolveBtn.textContent = isResolved ? 'Reopen' : 'Resolve';
        resolveBtn.classList.toggle('btn-accent', isResolved);
        updateOpenCount(isResolved ? -1 : 1);
        showToast(isResolved ? 'Discussion resolved' : 'Discussion reopened');
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to update thread');
      } finally {
        resolveBtn.disabled = false;
      }
    }
  });

  drawer.addEventListener('submit', async (e) => {
    if (e.target.id !== 'comment-reply-form') return;
    e.preventDefault();
    const shell = $('.drawer-shell', drawer);
    const pageId = shell?.dataset.pageId;
    const input = $('#comment-reply-input', drawer);
    const submit = $('#comment-reply-submit', drawer);
    const text = (input?.value || '').trim();
    if (!pageId || !text) return;

    if (submit) submit.disabled = true;
    const clientOpId = `${Date.now()}-${Math.random().toString(16).slice(2)}`;
    try {
      const openThread = $('.thread-group[data-thread-status="open"]', drawer);
      let commentData;
      if (openThread) {
        const tid = openThread.dataset.threadId;
        const res = await post(`/api/v1/threads/${encodeURIComponent(tid)}/comments`, {
          body: [{ t: 'text', v: text }],
          client_op_id: clientOpId,
        });
        commentData = res?.comment;
        const list = $('.comment-thread', openThread);
        if (list) {
          list.appendChild(buildCommentCard(commentData, text));
        }
      } else {
        const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/threads`, {
          body: [{ t: 'text', v: text }],
          client_op_id: clientOpId,
        });
        const tid = res?.thread?.id || 'new';
        let stack = $('#comment-thread-list', drawer);
        if (!stack) {
          const panel = $('#drawer-panel-comments', drawer);
          $('#comments-empty-state', drawer)?.remove();
          stack = el('div', { className: 'thread-stack', id: 'comment-thread-list' });
          panel?.appendChild(stack);
        }
        const group = el('article', { className: 'thread-group', dataset: { threadId: tid, threadStatus: 'open' } },
          el('div', { className: 'anchor-banner' },
            el('span', { textContent: 'Page discussion' }),
            el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Resolve', dataset: { threadResolve: tid } })
          ),
          el('div', { className: 'comment-thread' }, buildCommentCard(res?.comment, text))
        );
        stack.appendChild(group);
        updateOpenCount(1);
      }

      if (input) input.value = '';
      syncSendDisabled();
      showToast('Reply posted');
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to post comment');
      syncSendDisabled();
    }
  });

  function buildCommentCard(c, fallbackText) {
    const author = c?.author_name || 'You';
    return el('div', { className: 'comment-card', dataset: { commentId: c?.id || '' } },
      el('div', { className: 'comment-meta' },
        el('span', { className: 'comment-author' },
          el('span', { className: `owner-mini ${c?.author_color || 'av-l'}`, 'aria-hidden': 'true', textContent: author.slice(0, 1).toUpperCase() }),
          el('span', { textContent: author })
        ),
        el('span', { className: 'comment-time', textContent: 'Just now' })
      ),
      el('div', { className: 'comment-text', textContent: c?.body_text || fallbackText })
    );
  }

  syncSendDisabled();
}

initCommentsDrawer();
