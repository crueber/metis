// D4 Comments & Backlinks Drawer Island (<= 5 KiB gzip, zero innerHTML).

import { errMsg, get, patch, post } from '../js/api.js';
import { $, $$, btn, clearChildren, el, enc, focusElement, hit, setCE, setTabActive } from '../js/dom.js';
import { showToast } from '../js/toast.js';

function initCommentsDrawer() {
  const drawer = $('#right-drawer'), toggleBtn = $('#toggle-drawer'), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!drawer) return;
  let targetThreadId = '', pendingBlockId = '';

  const setDrawerOpen = (open) => {
    drawer.classList.toggle('hidden', !open);
    document.body.classList.toggle('drawer-open', open);
    if (toggleBtn) { toggleBtn.classList.toggle('active', open); toggleBtn.setAttribute('aria-expanded', String(open)); }
  };
  const selectTab = (name) => {
    const tab = $(`.drawer-tab[data-drawer-tab="${CSS.escape(name)}"]`, drawer);
    if (tab) setTabActive($$('.drawer-tab', drawer), tab);
    $('#drawer-panel-comments', drawer)?.classList.toggle('hidden', name !== 'comments');
    $('#drawer-reply-footer', drawer)?.classList.toggle('hidden', name !== 'comments');
    $('#drawer-panel-backlinks', drawer)?.classList.toggle('hidden', name !== 'backlinks');
    $('#drawer-panel-history', drawer)?.classList.toggle('hidden', name !== 'history');
    if (name === 'history') loadHistory();
  };
  async function loadHistory() {
    const panel = $('#drawer-panel-history', drawer), pageId = $('.drawer-shell', drawer)?.dataset.pageId;
    if (!panel || !pageId) return;
    clearChildren(panel);
    panel.appendChild(el('div', { className: 'empty-card', textContent: 'Loading version history…' }));
    try {
      const res = await get(`/api/v1/pages/${enc(pageId)}/history`);
      const list = res?.sessions || [];
      clearChildren(panel);
      if (!list.length) { panel.appendChild(el('div', { className: 'empty-card', textContent: 'No revision history yet.' })); return; }
      const wrap = el('div', { className: 'history-list', id: 'page-history-list' });
      for (const s of list) {
        const edits = `${s.op_count} ${s.op_count === 1 ? 'edit' : 'edits'} · ${s.block_count} ${s.block_count === 1 ? 'block' : 'blocks'}`;
        wrap.appendChild(el('article', { className: 'history-card', dataset: { historyVersion: String(s.end_page_version) } },
          el('div', { className: 'history-head' },
            el('span', { className: 'history-ver', textContent: `v${s.version}` }),
            s.is_current ? el('span', { className: 'meta-pill sync-synced', textContent: 'Current' }) : null,
            el('span', { className: 'comment-time', textContent: s.time_label || '' })
          ),
          el('div', { className: 'history-meta' },
            el('span', { className: 'comment-author' },
              el('span', { className: 'owner-mini av-l', 'aria-hidden': 'true', textContent: s.actor_initials || '?' }),
              el('span', { textContent: s.actor_name || 'Member' })
            ),
            el('span', { className: 'history-summary', textContent: edits })
          ),
          el('div', { className: 'history-actions' },
            btn('btn-ghost btn-xs', 'Preview', { dataset: { historyPreview: String(s.end_page_version) } }),
            res.can_edit && !s.is_current ? btn('btn-xs', 'Restore', { dataset: { historyRestore: String(s.end_page_version) } }) : null
          )
        ));
      }
      panel.appendChild(wrap);
    } catch (err) {
      clearChildren(panel);
      panel.appendChild(el('div', { className: 'empty-card', textContent: errMsg(err, 'Unable to load history') }));
    }
  }
  toggleBtn?.addEventListener('click', () => setDrawerOpen(drawer.classList.contains('hidden')));

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !drawer.classList.contains('hidden') && (window.innerWidth <= 1080 || drawer.contains(document.activeElement))) {
      setDrawerOpen(false);
      if (toggleBtn) focusElement(toggleBtn);
    }
  });

  document.addEventListener('metis:open-comments', (e) => {
    setDrawerOpen(true);
    selectTab('comments');
    pendingBlockId = e.detail?.blockId || '';
    if (pendingBlockId) targetThreadId = '';
    const input = $('#comment-reply-input', drawer);
    if (input) { input.placeholder = pendingBlockId ? 'Comment on selected block…' : 'Reply or start thread...'; focusElement(input); }
  });
  document.addEventListener('metis:open-history', () => { setDrawerOpen(true); selectTab('history'); });

  const updateOpenCount = (delta) => {
    for (const c of [$('#topbar-comment-count'), $('#drawer-open-count')]) if (c) c.textContent = String(Math.max(0, Number(c.textContent || 0) + delta));
  };
  const syncSendDisabled = () => {
    const inp = $('#comment-reply-input', drawer), sub = $('#comment-reply-submit', drawer);
    if (inp && sub) sub.disabled = !inp.value.trim();
  };
  drawer.addEventListener('input', (e) => { if (e.target.id === 'comment-reply-input') syncSendDisabled(); });

  drawer.addEventListener('click', async (e) => {
    if (hit(e, '#close-drawer')) { setDrawerOpen(false); if (toggleBtn) focusElement(toggleBtn); return; }
    const tab = hit(e, '.drawer-tab[data-drawer-tab]');
    if (tab) { selectTab(tab.dataset.drawerTab || 'comments'); return; }
    const prevBtn = hit(e, '[data-history-preview]');
    if (prevBtn) {
      const card = prevBtn.closest('.history-card'), pageId = $('.drawer-shell', drawer)?.dataset.pageId, ver = prevBtn.dataset.historyPreview;
      if (!card || !pageId || !ver) return;
      const existing = $('.history-preview', card);
      if (existing) { existing.remove(); prevBtn.textContent = 'Preview'; return; }
      prevBtn.disabled = true;
      try {
        const snap = await get(`/api/v1/pages/${enc(pageId)}/history/${enc(ver)}`);
        const box = el('div', { className: 'history-preview' });
        const blocks = snap?.blocks || [];
        if (!blocks.length) box.appendChild(el('div', { className: 'history-preview-line is-muted', textContent: '(Empty page)' }));
        else for (const b of blocks.slice(0, 30)) box.appendChild(el('div', { className: 'history-preview-line', textContent: b.plain_text || `[${b.type}]` }));
        card.appendChild(box);
        prevBtn.textContent = 'Hide preview';
      } catch (err) { fail(err); }
      finally { prevBtn.disabled = false; }
      return;
    }
    const resBtn = hit(e, '[data-history-restore]');
    if (resBtn) {
      const pageId = $('.drawer-shell', drawer)?.dataset.pageId, ver = resBtn.dataset.historyRestore;
      if (!pageId || !ver || !confirm('Restore this version? A new revision will be saved.')) return;
      resBtn.disabled = true;
      try {
        await post(`/api/v1/pages/${enc(pageId)}/history/${enc(ver)}/restore`, {});
        showToast('Version restored');
        location.reload();
      } catch (err) { fail(err); resBtn.disabled = false; }
      return;
    }
    const replyBtn = hit(e, '[data-thread-reply]');
    if (replyBtn) {
      targetThreadId = replyBtn.dataset.threadReply || '';
      pendingBlockId = '';
      const inp = $('#comment-reply-input', drawer);
      if (inp) { inp.placeholder = 'Reply to thread…'; focusElement(inp); }
      return;
    }
    const editBtn = hit(e, '[data-comment-edit]');
    if (editBtn) {
      const card = editBtn.closest('.comment-card'), txtEl = $('.comment-text', card), cid = editBtn.dataset.commentEdit;
      if (!card || !txtEl || !cid) return;
      if (txtEl.isContentEditable) {
        setCE(txtEl, false);
        editBtn.textContent = 'Edit';
        const next = (txtEl.textContent || '').trim();
        if (!next) return;
        try {
          await patch(`/api/v1/comments/${enc(cid)}`, { text: next });
          const tm = $('.comment-time', card);
          if (tm && !tm.textContent.includes('edited')) tm.textContent += ' · edited';
          showToast('Comment updated');
        } catch (err) { fail(err); }
      } else {
        setCE(txtEl, true);
        editBtn.textContent = 'Save';
        focusElement(txtEl);
      }
      return;
    }
    const delBtn = hit(e, '[data-comment-delete]');
    if (delBtn) {
      const card = delBtn.closest('.comment-card'), cid = delBtn.dataset.commentDelete;
      if (!card || !cid) return;
      try {
        await patch(`/api/v1/comments/${enc(cid)}`, { delete: true });
        const txtEl = $('.comment-text', card);
        if (txtEl) { txtEl.textContent = 'Comment deleted'; txtEl.classList.add('is-muted'); }
        $('.comment-actions', card)?.remove();
        showToast('Comment deleted');
      } catch (err) { fail(err); }
      return;
    }
    const resolveBtn = hit(e, '[data-thread-resolve]');
    if (resolveBtn) {
      const tid = resolveBtn.dataset.threadResolve, group = resolveBtn.closest('.thread-group');
      if (!tid || !group) return;
      const next = group.classList.contains('is-resolved') ? 'open' : 'resolved';
      resolveBtn.disabled = true;
      try {
        await patch(`/api/v1/threads/${enc(tid)}`, { status: next });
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
        const res = await post(`/api/v1/threads/${enc(openThread.dataset.threadId)}/comments`, { body: [{ t: 'text', v: text }], client_op_id: clientOpId });
        $('.comment-thread', openThread)?.appendChild(buildCommentCard(res?.comment, text));
      } else {
        const payload = { body: [{ t: 'text', v: text }], client_op_id: clientOpId, ...(pendingBlockId ? { block_id: pendingBlockId } : {}) };
        const res = await post(`/api/v1/pages/${enc(pageId)}/threads`, payload);
        const tid = res?.thread?.id || 'new';
        let stack = $('#comment-thread-list', drawer);
        if (!stack) { $('#comments-empty-state', drawer)?.remove(); stack = el('div', { className: 'thread-stack', id: 'comment-thread-list' }); $('#drawer-panel-comments', drawer)?.appendChild(stack); }
        const anchorNode = pendingBlockId ? el('a', { className: 'text-link', href: `#b-${pendingBlockId}`, textContent: `Anchored on block ${pendingBlockId.slice(-6)}` }) : el('span', { textContent: 'Page discussion' });
        stack.appendChild(el('article', { className: 'thread-group', dataset: { threadId: tid, threadStatus: 'open' } },
          el('div', { className: 'anchor-banner' }, anchorNode, el('span', { className: 'settings-inline-row' },
            btn('btn-ghost btn-xs', 'Reply', { dataset: { threadReply: tid } }),
            btn('btn-xs', 'Resolve', { dataset: { threadResolve: tid } })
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
        btn('btn-ghost btn-xs', 'Edit', { dataset: { commentEdit: cid } }),
        btn('btn-ghost btn-xs', 'Delete', { dataset: { commentDelete: cid } })
      ) : null
    );
  }
  syncSendDisabled();
}

initCommentsDrawer();
