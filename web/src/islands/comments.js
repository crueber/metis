// D4 Comments & Backlinks Drawer Island (<= 5 KiB gzip, zero innerHTML).

import { errMsg, patch, post } from '../js/api.js';
import { $, $$, el, focusElement, setTabActive } from '../js/dom.js';
import { showToast } from '../js/toast.js';

function initCommentsDrawer() {
  const drawer = $('#right-drawer'), toggleBtn = $('#toggle-drawer'), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!drawer) return;
  let targetThreadId = '', pendingBlockId = '';

  const setDrawerOpen = (open) => {
    drawer.classList.toggle('hidden', !open);
    if (toggleBtn) { toggleBtn.classList.toggle('active', open); toggleBtn.setAttribute('aria-expanded', String(open)); }
  };
  toggleBtn?.addEventListener('click', () => setDrawerOpen(drawer.classList.contains('hidden')));

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !drawer.classList.contains('hidden') && (window.innerWidth <= 1080 || drawer.contains(document.activeElement))) {
      setDrawerOpen(false);
      if (toggleBtn) focusElement(toggleBtn);
    }
  });

  document.addEventListener('metis:open-comments', (e) => {
    setDrawerOpen(true);
    $('.drawer-tab[data-drawer-tab="comments"]', drawer)?.click();
    pendingBlockId = e.detail?.blockId || '';
    if (pendingBlockId) targetThreadId = '';
    const input = $('#comment-reply-input', drawer);
    if (input) { input.placeholder = pendingBlockId ? 'Comment on selected block…' : 'Reply or start thread...'; focusElement(input); }
  });

  const updateOpenCount = (delta) => {
    for (const c of [$('#topbar-comment-count'), $('#drawer-open-count')]) if (c) c.textContent = String(Math.max(0, Number(c.textContent || 0) + delta));
  };
  const syncSendDisabled = () => {
    const inp = $('#comment-reply-input', drawer), sub = $('#comment-reply-submit', drawer);
    if (inp && sub) sub.disabled = !inp.value.trim();
  };
  drawer.addEventListener('input', (e) => { if (e.target.id === 'comment-reply-input') syncSendDisabled(); });

  drawer.addEventListener('click', async (e) => {
    if (e.target.closest?.('#close-drawer')) { setDrawerOpen(false); if (toggleBtn) focusElement(toggleBtn); return; }
    const tab = e.target.closest?.('.drawer-tab[data-drawer-tab]');
    if (tab) {
      setTabActive($$('.drawer-tab', drawer), tab);
      const isC = tab.dataset.drawerTab !== 'backlinks';
      $('#drawer-panel-comments', drawer)?.classList.toggle('hidden', !isC);
      $('#drawer-reply-footer', drawer)?.classList.toggle('hidden', !isC);
      $('#drawer-panel-backlinks', drawer)?.classList.toggle('hidden', isC);
      return;
    }
    const replyBtn = e.target.closest?.('[data-thread-reply]');
    if (replyBtn) {
      targetThreadId = replyBtn.dataset.threadReply || '';
      pendingBlockId = '';
      const inp = $('#comment-reply-input', drawer);
      if (inp) { inp.placeholder = 'Reply to thread…'; focusElement(inp); }
      return;
    }
    const editBtn = e.target.closest?.('[data-comment-edit]');
    if (editBtn) {
      const card = editBtn.closest('.comment-card'), txtEl = $('.comment-text', card), cid = editBtn.dataset.commentEdit;
      if (!card || !txtEl || !cid) return;
      if (txtEl.isContentEditable) {
        txtEl.contentEditable = 'false';
        editBtn.textContent = 'Edit';
        const next = (txtEl.textContent || '').trim();
        if (!next) return;
        try {
          await patch(`/api/v1/comments/${encodeURIComponent(cid)}`, { text: next });
          const tm = $('.comment-time', card);
          if (tm && !tm.textContent.includes('edited')) tm.textContent += ' · edited';
          showToast('Comment updated');
        } catch (err) { fail(err); }
      } else {
        txtEl.contentEditable = 'plaintext-only';
        editBtn.textContent = 'Save';
        focusElement(txtEl);
      }
      return;
    }
    const delBtn = e.target.closest?.('[data-comment-delete]');
    if (delBtn) {
      const card = delBtn.closest('.comment-card'), cid = delBtn.dataset.commentDelete;
      if (!card || !cid) return;
      try {
        await patch(`/api/v1/comments/${encodeURIComponent(cid)}`, { delete: true });
        const txtEl = $('.comment-text', card);
        if (txtEl) { txtEl.textContent = 'Comment deleted'; txtEl.classList.add('is-muted'); }
        $('.comment-actions', card)?.remove();
        showToast('Comment deleted');
      } catch (err) { fail(err); }
      return;
    }
    const resolveBtn = e.target.closest?.('[data-thread-resolve]');
    if (resolveBtn) {
      const tid = resolveBtn.dataset.threadResolve, group = resolveBtn.closest('.thread-group');
      if (!tid || !group) return;
      const next = group.classList.contains('is-resolved') ? 'open' : 'resolved';
      resolveBtn.disabled = true;
      try {
        await patch(`/api/v1/threads/${encodeURIComponent(tid)}`, { status: next });
        const isRes = next === 'resolved';
        group.classList.toggle('is-resolved', isRes);
        group.dataset.threadStatus = next;
        resolveBtn.textContent = isRes ? 'Reopen' : 'Resolve';
        resolveBtn.classList.toggle('btn-accent', isRes);
        updateOpenCount(isRes ? -1 : 1);
        showToast(isRes ? 'Discussion resolved' : 'Discussion reopened');
      } catch (err) { fail(err); }
      finally { resolveBtn.disabled = false; }
    }
  });

  drawer.addEventListener('submit', async (e) => {
    if (e.target.id !== 'comment-reply-form') return;
    e.preventDefault();
    const pageId = $('.drawer-shell', drawer)?.dataset.pageId, input = $('#comment-reply-input', drawer), submit = $('#comment-reply-submit', drawer);
    const text = (input?.value || '').trim();
    if (!pageId || !text) return;
    if (submit) submit.disabled = true;
    const clientOpId = `${Date.now()}-${Math.random().toString(16).slice(2)}`;
    try {
      const openThread = pendingBlockId ? null : (targetThreadId ? $(`.thread-group[data-thread-id="${CSS.escape(targetThreadId)}"][data-thread-status="open"]`, drawer) : $('.thread-group[data-thread-status="open"]', drawer));
      if (openThread) {
        const res = await post(`/api/v1/threads/${encodeURIComponent(openThread.dataset.threadId)}/comments`, { body: [{ t: 'text', v: text }], client_op_id: clientOpId });
        $('.comment-thread', openThread)?.appendChild(buildCommentCard(res?.comment, text));
      } else {
        const payload = { body: [{ t: 'text', v: text }], client_op_id: clientOpId, ...(pendingBlockId ? { block_id: pendingBlockId } : {}) };
        const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/threads`, payload);
        const tid = res?.thread?.id || 'new';
        let stack = $('#comment-thread-list', drawer);
        if (!stack) { $('#comments-empty-state', drawer)?.remove(); stack = el('div', { className: 'thread-stack', id: 'comment-thread-list' }); $('#drawer-panel-comments', drawer)?.appendChild(stack); }
        const anchorNode = pendingBlockId ? el('a', { className: 'text-link', href: `#b-${pendingBlockId}`, textContent: `Anchored on block ${pendingBlockId.slice(-6)}` }) : el('span', { textContent: 'Page discussion' });
        stack.appendChild(el('article', { className: 'thread-group', dataset: { threadId: tid, threadStatus: 'open' } },
          el('div', { className: 'anchor-banner' }, anchorNode, el('span', { className: 'settings-inline-row' },
            el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: 'Reply', dataset: { threadReply: tid } }),
            el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Resolve', dataset: { threadResolve: tid } })
          )),
          el('div', { className: 'comment-thread' }, buildCommentCard(res?.comment, text))
        ));
        updateOpenCount(1);
        pendingBlockId = '';
        targetThreadId = tid;
      }
      if (input) { input.value = ''; input.placeholder = 'Reply or start thread...'; }
      syncSendDisabled();
      showToast('Reply posted');
    } catch (err) { fail(err); syncSendDisabled(); }
  });

  function buildCommentCard(c, fallbackText) {
    const author = c?.author_name || 'You', cid = c?.id || '';
    return el('div', { className: 'comment-card', dataset: { commentId: cid } },
      el('div', { className: 'comment-meta' },
        el('span', { className: 'comment-author' }, el('span', { className: `owner-mini ${c?.author_color || 'av-l'}`, 'aria-hidden': 'true', textContent: author.slice(0, 2).toUpperCase() }), el('span', { textContent: author })),
        el('span', { className: 'comment-time', textContent: 'Just now' })
      ),
      el('div', { className: 'comment-text', textContent: c?.body_text || fallbackText }),
      cid ? el('div', { className: 'comment-actions' },
        el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: 'Edit', dataset: { commentEdit: cid } }),
        el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: 'Delete', dataset: { commentDelete: cid } })
      ) : null
    );
  }
  syncSendDisabled();
}

initCommentsDrawer();
