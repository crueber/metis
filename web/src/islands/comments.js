// D4 Comments & Backlinks Drawer Island (<= 5 KiB gzip, zero innerHTML).

import { errMsg, get, patch, post, uuidv7 } from '../js/api.js';
import { $, $$, aria, ask, avatarClass, btn, el, enc, focusElement, hit, setCE, setTabActive } from '../js/dom.js';
import { subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

export function mountComments() {
  const nav = (window.__metisNav ??= {});
  const drawer = $('#right-drawer'), toggleBtn = $('#toggle-drawer'), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!drawer || nav.comments?.el === drawer) return;
  nav.comments?.destroy();
  const ac = new AbortController(), opt = { signal: ac.signal };
  let targetThreadId = '', pendingBlockId = '', liveMod = null;
  const loadLive = () => (liveMod ??= import('/static/blocks/drawer/live.js').then((m) => m.default).catch((e) => { liveMod = null; throw e; }));

  const setDrawerOpen = (open) => {
    drawer.classList.toggle('hidden', !open);
    document.body.classList.toggle('drawer-open', open);
    if (toggleBtn) { toggleBtn.classList.toggle('active', open); aria(toggleBtn, 'expanded', open); }
    if (open) autoSizeReply($('#comment-reply-input', drawer));
  };
  const getPageId = () => $('.drawer-shell', drawer)?.dataset.pageId;
  const selectTab = (name) => {
    const tab = $(`.drawer-tab[data-drawer-tab="${CSS.escape(name)}"]`, drawer);
    if (tab) setTabActive($$('.drawer-tab', drawer), tab);
    for (const t of ['comments', 'backlinks', 'history']) $(`#drawer-panel-${t}`, drawer)?.classList.toggle('hidden', name !== t);
    $('#drawer-reply-footer', drawer)?.classList.toggle('hidden', name !== 'comments');
    if (name === 'comments') autoSizeReply($('#comment-reply-input', drawer));
    if (name === 'history') loadLive().then((m) => m.loadHistory(drawer, getPageId())).catch(fail);
  };
  toggleBtn?.addEventListener('click', () => setDrawerOpen(drawer.classList.contains('hidden')));

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !drawer.classList.contains('hidden') && (window.innerWidth <= 1080 || drawer.contains(document.activeElement))) {
      setDrawerOpen(false);
      if (toggleBtn) focusElement(toggleBtn);
    }
  }, opt);

  document.addEventListener('metis:open-comments', (e) => {
    setDrawerOpen(true);
    selectTab('comments');
    pendingBlockId = e.detail?.blockId || '';
    if (pendingBlockId) targetThreadId = '';
    const input = $('#comment-reply-input', drawer);
    if (input) { input.placeholder = pendingBlockId ? 'Comment on selected block…' : 'Reply or start thread...'; focusElement(input); }
  }, opt);
  document.addEventListener('metis:open-history', () => { setDrawerOpen(true); selectTab('history'); }, opt);

  const updateOpenCount = (delta) => {
    for (const c of [$('#topbar-comment-count'), $('#drawer-open-count')]) if (c) c.textContent = Math.max(0, Number(c.textContent || 0) + delta);
  };
  const syncThreadCount = (group) => {
    const n = group ? $$('.comment-card:not(.is-deleted)', group).length : 0;
    const cntEl = group && $('[data-thread-count]', group);
    if (cntEl) cntEl.textContent = `${n} ${n === 1 ? 'comment' : 'comments'}`;
    return n;
  };
  const autoSizeReply = (inp) => {
    if (!inp) return;
    const maxH = Math.max(88, Math.floor((drawer.clientHeight || window.innerHeight || 600) / 3));
    inp.style.height = 'auto';
    const h = Math.max(30, Math.min(inp.scrollHeight, maxH));
    inp.style.height = `${h}px`;
    inp.style.overflowY = inp.scrollHeight > maxH ? 'auto' : 'hidden';
  };
  const syncSendDisabled = () => {
    const inp = $('#comment-reply-input', drawer), sub = $('#comment-reply-submit', drawer);
    if (inp && sub) sub.disabled = !inp.value.trim();
  };
  drawer.addEventListener('input', (e) => {
    if (e.target.id === 'comment-reply-input') {
      autoSizeReply(e.target);
      syncSendDisabled();
    }
  });
  drawer.addEventListener('keydown', (e) => {
    if (e.target.id === 'comment-reply-input' && e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      e.target.form?.requestSubmit();
    }
  });
  window.addEventListener('resize', () => {
    if (!drawer.classList.contains('hidden')) autoSizeReply($('#comment-reply-input', drawer));
  }, opt);

  drawer.addEventListener('click', async (e) => {
    if (hit(e, '#close-drawer')) { setDrawerOpen(false); if (toggleBtn) focusElement(toggleBtn); return; }
    const tab = hit(e, '.drawer-tab[data-drawer-tab]');
    if (tab) { selectTab(tab.dataset.drawerTab || 'comments'); return; }
    const prevBtn = hit(e, '[data-history-preview]');
    if (prevBtn) {
      const card = prevBtn.closest('.history-card'), pageId = getPageId(), ver = prevBtn.dataset.historyPreview;
      if (!card || !pageId || !ver) return;
      const existing = $('.history-preview', card);
      if (existing) { existing.remove(); prevBtn.textContent = 'Preview'; return; }
      prevBtn.disabled = true;
      try {
        const snap = await get(`/api/v1/pages/${enc(pageId)}/history/${enc(ver)}`);
        const box = el('div', 'history-preview');
        const blocks = snap?.blocks || [];
        if (!blocks.length) box.append(el('div', 'history-preview-line is-muted', '(Empty page)'));
        else for (const b of blocks.slice(0, 30)) box.append(el('div', 'history-preview-line', b.plain_text || `[${b.type}]`));
        card.append(box);
        prevBtn.textContent = 'Hide preview';
      } catch (err) { fail(err); }
      finally { prevBtn.disabled = false; }
      return;
    }
    const resBtn = hit(e, '[data-history-restore]');
    if (resBtn) {
      const pageId = getPageId(), ver = resBtn.dataset.historyRestore;
      if (!pageId || !ver || !await ask('Restore this version? A new revision will be saved.')) return;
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
      const card = delBtn.closest('.comment-card'), cid = delBtn.dataset.commentDelete, group = card?.closest('.thread-group');
      if (!card || !cid) return;
      try {
        await patch(`/api/v1/comments/${enc(cid)}`, { delete: true });
        card.classList.add('is-deleted');
        const txtEl = $('.comment-text', card);
        if (txtEl) { txtEl.textContent = 'Comment deleted'; txtEl.classList.add('is-muted'); }
        $('.comment-actions', card)?.remove();
        syncThreadCount(group);
        if (group?.dataset.threadStatus === 'open') updateOpenCount(-1);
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
        const isRes = next === 'resolved', cnt = syncThreadCount(group);
        group.classList.toggle('is-resolved', isRes);
        group.dataset.threadStatus = next;
        resolveBtn.textContent = isRes ? 'Reopen' : 'Resolve';
        resolveBtn.classList.toggle('btn-accent', isRes);
        updateOpenCount(isRes ? -cnt : cnt);
        showToast(isRes ? 'Discussion resolved' : 'Discussion reopened');
      } catch (err) { fail(err); }
      finally { resolveBtn.disabled = false; }
    }
  });

  drawer.addEventListener('submit', async (e) => {
    if (e.target.id !== 'comment-reply-form') return;
    e.preventDefault();
    const pageId = getPageId(), input = $('#comment-reply-input', drawer), submit = $('#comment-reply-submit', drawer);
    const text = (input?.value || '').trim();
    if (!pageId || !text) return;
    if (submit) submit.disabled = true;
    const clientOpId = uuidv7();
    try {
      const openThread = pendingBlockId ? null : (targetThreadId ? $(`.thread-group[data-thread-id="${CSS.escape(targetThreadId)}"][data-thread-status="open"]`, drawer) : $('.thread-group[data-thread-status="open"]', drawer));
      if (openThread) {
        const res = await post(`/api/v1/threads/${enc(openThread.dataset.threadId)}/comments`, { body: [{ t: 'text', v: text }], client_op_id: clientOpId });
        $('.comment-thread', openThread)?.append(buildCommentCard(res?.comment, text));
        syncThreadCount(openThread);
        if (!res?.replayed) updateOpenCount(1);
      } else {
        const payload = { body: [{ t: 'text', v: text }], client_op_id: clientOpId, ...(pendingBlockId ? { block_id: pendingBlockId } : {}) };
        const res = await post(`/api/v1/pages/${enc(pageId)}/threads`, payload);
        const tid = res?.thread?.id || 'new';
        let stack = $('#comment-thread-list', drawer);
        if (!stack) { $('#comments-empty-state', drawer)?.remove(); stack = el('div', { className: 'thread-stack', id: 'comment-thread-list' }); $('#drawer-panel-comments', drawer)?.append(stack); }
        const anchorNode = el('span', null, pendingBlockId ? el('a', { className: 'text-link', href: `#b-${pendingBlockId}`, textContent: `Anchored on block ${pendingBlockId.slice(-6)}` }) : 'Page discussion', ' · ', el('span', { className: 'thread-reply-count', dataset: { threadCount: '' }, textContent: '1 comment' }));
        stack.append(el('article', { className: 'thread-group', dataset: { threadId: tid, threadStatus: 'open' } },
          el('div', 'anchor-banner', anchorNode, el('span', 'settings-inline-row',
            btn('btn-ghost btn-xs', 'Reply', { dataset: { threadReply: tid } }),
            btn('btn-xs', 'Resolve', { dataset: { threadResolve: tid } })
          )),
          el('div', 'comment-thread', buildCommentCard(res?.comment, text))
        ));
        updateOpenCount(1);
        pendingBlockId = '';
        targetThreadId = tid;
      }
      if (input) { input.value = ''; input.placeholder = 'Reply or start thread...'; autoSizeReply(input); }
      syncSendDisabled();
      showToast('Reply posted');
    } catch (err) { fail(err); syncSendDisabled(); }
  });

  function buildCommentCard(c, fallbackText) {
    const author = c?.author_name || 'You', cid = c?.id || '';
    return el('div', { className: 'comment-card', dataset: { commentId: cid } },
      el('div', 'comment-meta',
        el('span', 'comment-author', el('span', { className: `owner-mini ${avatarClass(c?.author_color)}`, 'aria-hidden': 'true', textContent: author.slice(0, 2).toUpperCase() }), el('span', null, author)),
        el('span', 'comment-time', 'Just now')
      ),
      el('div', 'comment-text', c?.body_text || fallbackText),
      cid ? el('div', 'comment-actions',
        btn('btn-ghost btn-xs', 'Edit', { dataset: { commentEdit: cid } }),
        btn('btn-ghost btn-xs', 'Delete', { dataset: { commentDelete: cid } })
      ) : null
    );
  }
  const initPageId = getPageId();
  const unsubRT = initPageId ? subscribeRealtime([`page:${initPageId}`], (f) => {
    if (!ac.signal.aborted && ((f.type === 'inv' && f.parts?.includes('comments')) || f.type === 'resync')) loadLive().then((m) => !ac.signal.aborted && m.syncCommentsDrawer(drawer, initPageId)).catch(() => {});
  }) : null;
  syncSendDisabled();
  nav.comments = {
    el: drawer,
    destroy: () => {
      nav.comments = null;
      ac.abort();
      unsubRT?.();
      document.body.classList.remove('drawer-open');
    },
  };
}

mountComments();
export default mountComments;
