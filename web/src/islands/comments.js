// D4 Comments & Backlinks Drawer Island (<= 5 KiB gzip, zero innerHTML).

import { del, errMsg, get, patch, post, uuidv7 } from '../js/api.js';
import { $, $$, aria, ask, avatarClass, btn, clearChildren, el, enc, focusElement, hit, setCE, setTabActive } from '../js/dom.js';
import { subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

export function mountComments() {
  const nav = (window.__metisNav ??= {});
  const drawer = $('#right-drawer'), toggleBtn = $('#toggle-drawer'), fail = (e) => showToast(errMsg(e, 'Request failed'));
  if (!drawer || nav.comments?.el === drawer) return;
  nav.comments?.destroy();
  const ac = new AbortController(), opt = { signal: ac.signal };
  let targetThreadId = '', pendingBlockId = '', pendingAnchor = null, liveMod = null, liveLoading = null;
  const loadLive = () => (liveMod ? Promise.resolve(liveMod) : (liveLoading ??= import('/static/blocks/drawer/live.js').then((m) => (liveMod = m.default)).catch((e) => { liveLoading = null; throw e; })));

  const getPageId = () => $('.drawer-shell', drawer)?.dataset.pageId;
  const getInput = () => $('#comment-reply-input', drawer);
  const readReplyText = (inp) => (inp ? ('value' in inp ? inp.value : inp.textContent) : '') || '';
  const clearReplyInput = (inp) => { if (!inp) return; if ('value' in inp) inp.value = ''; else clearChildren(inp); };
  const setPlaceholder = (inp, msg) => { if (!inp) return; if ('placeholder' in inp) inp.placeholder = msg; else inp.dataset.placeholder = msg; };

  const autoSizeReply = (inp) => {
    if (!inp || inp.tagName !== 'TEXTAREA') return;
    const maxH = Math.max(88, Math.floor((drawer.clientHeight || window.innerHeight || 600) / 3));
    inp.style.height = 'auto';
    const h = Math.max(30, Math.min(inp.scrollHeight, maxH));
    inp.style.height = `${h}px`;
    inp.style.overflowY = inp.scrollHeight > maxH ? 'auto' : 'hidden';
  };
  const syncSendDisabled = () => {
    const inp = getInput(), sub = $('#comment-reply-submit', drawer);
    if (inp && sub) sub.disabled = !readReplyText(inp).trim();
  };
  const ensureRich = () => loadLive().then((m) => m?.initRichComments?.(drawer, getPageId(), { syncSendDisabled })).catch(() => {});

  const syncAnchorPreview = () => {
    let box = $('#comment-anchor-preview', drawer);
    const hasAnchor = !!(pendingAnchor?.quote || pendingBlockId);
    if (!box && hasAnchor) {
      const form = $('#comment-reply-form', drawer);
      if (form) {
        box = el('div', { className: 'comment-anchor-preview hidden', id: 'comment-anchor-preview' },
          el('span', { className: 'comment-anchor-quote', dataset: { anchorQuote: '' } }),
          btn('btn-ghost btn-xs', '✕', { 'aria-label': 'Clear quote anchor', dataset: { clearAnchor: '' } }));
        form.prepend(box);
      }
    }
    if (!box) return;
    box.classList.toggle('hidden', !hasAnchor);
    box.hidden = !hasAnchor;
    if (!hasAnchor) return;
    const qEl = $('[data-anchor-quote-text], [data-anchor-quote]', box) || box.firstElementChild || box;
    qEl.textContent = pendingAnchor?.quote ? `“${pendingAnchor.quote}”` : `Block ${pendingBlockId.slice(-6)}`;
  };

  const setDrawerOpen = (open) => {
    if (open && window.innerWidth <= 1024 && $('#sidebar')?.classList.contains('mobile-open')) nav.closeDrawer?.();
    drawer.classList.toggle('hidden', !open);
    document.body.classList.toggle('drawer-open', open);
    if (toggleBtn) { toggleBtn.classList.toggle('active', open); aria(toggleBtn, 'expanded', open); }
    if (open) { ensureRich(); autoSizeReply(getInput()); }
  };
  const closeToBtn = () => { setDrawerOpen(false); focusElement(toggleBtn); };
  const selectTab = (name) => {
    const tab = $(`.drawer-tab[data-drawer-tab="${CSS.escape(name)}"]`, drawer);
    if (tab) setTabActive($$('.drawer-tab', drawer), tab);
    for (const t of ['comments', 'backlinks', 'history']) $(`#drawer-panel-${t}`, drawer)?.classList.toggle('hidden', name !== t);
    $('#drawer-reply-footer', drawer)?.classList.toggle('hidden', name !== 'comments');
    if (name === 'comments') autoSizeReply(getInput());
    if (name === 'history') loadLive().then((m) => m.loadHistory(drawer, getPageId())).catch(fail);
  };
  toggleBtn?.addEventListener('click', () => setDrawerOpen(drawer.classList.contains('hidden')), opt);
  $('#drawer-scrim')?.addEventListener('click', closeToBtn, opt);
  document.addEventListener('metis:close-drawer', () => setDrawerOpen(false), opt);

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !drawer.classList.contains('hidden') && (window.innerWidth <= 1080 || drawer.contains(document.activeElement))) closeToBtn();
  }, opt);

  document.addEventListener('metis:open-comments', (e) => {
    setDrawerOpen(true);
    selectTab('comments');
    const det = e.detail || {};
    if (det.threadId) {
      pendingBlockId = '';
      pendingAnchor = null;
      targetThreadId = det.threadId;
      const thEl = $(`article.thread-group[data-thread-id="${CSS.escape(det.threadId)}"]`, drawer);
      thEl?.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
      liveMod?.setActiveHighlight?.(det.threadId);
    } else {
      pendingBlockId = det.blockId || '';
      pendingAnchor = det.anchor || null;
      if (pendingBlockId || pendingAnchor) targetThreadId = '';
    }
    syncAnchorPreview();
    const input = getInput();
    if (input) {
      setPlaceholder(input, pendingAnchor?.quote ? 'Comment on selected text…' : (pendingBlockId ? 'Comment on selected block…' : 'Reply or start thread...'));
      focusElement(input);
    }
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

  drawer.addEventListener('focusin', (e) => { if (e.target.id === 'comment-reply-input') ensureRich(); });
  drawer.addEventListener('input', (e) => {
    if (e.target.id === 'comment-reply-input') { autoSizeReply(e.target); syncSendDisabled(); }
  });
  drawer.addEventListener('keydown', (e) => {
    if (e.target.id === 'comment-reply-input' && e.key === 'Enter' && !e.shiftKey && !e.isComposing && !$('.comment-mention-pop:not([hidden])', drawer)) {
      e.preventDefault();
      e.target.closest('form')?.requestSubmit();
    }
  });
  window.addEventListener('resize', () => {
    if (!drawer.classList.contains('hidden')) autoSizeReply(getInput());
  }, opt);

  drawer.addEventListener('click', async (e) => {
    if (hit(e, '#close-drawer')) { closeToBtn(); return; }
    if (hit(e, '[data-anchor-clear], [data-clear-anchor]')) { pendingBlockId = ''; pendingAnchor = null; syncAnchorPreview(); setPlaceholder(getInput(), 'Reply or start thread...'); return; }
    if (hit(e, '[data-cfmt]')) { ensureRich(); return; }
    const tab = hit(e, '.drawer-tab[data-drawer-tab]');
    if (tab) { selectTab(tab.dataset.drawerTab || 'comments'); return; }
    const diffBtn = hit(e, '[data-history-preview], [data-history-compare]');
    if (diffBtn) { loadLive().then((m) => m.renderHistoryDiff(drawer, getPageId(), diffBtn)).catch(fail); return; }
    const reactBtn = hit(e, '[data-react-comment]');
    if (reactBtn) {
      const cid = reactBtn.dataset.commentId || (reactBtn.dataset.reactEmoji ? reactBtn.dataset.reactComment : '') || reactBtn.closest('.comment-card')?.dataset.commentId;
      const emoji = reactBtn.dataset.reactEmoji || reactBtn.dataset.reactComment;
      const active = reactBtn.classList.contains('active') || reactBtn.getAttribute('aria-pressed') === 'true';
      if (!cid || !emoji) return;
      reactBtn.disabled = true;
      try {
        const res = active ? await del(`/api/v1/comments/${enc(cid)}/reactions?emoji=${enc(emoji)}`) : await post(`/api/v1/comments/${enc(cid)}/reactions`, { emoji });
        loadLive().then((m) => m.applyReactionUpdate(reactBtn.closest('.comment-card'), cid, emoji, !active, res?.reactions)).catch(() => {});
      } catch (err) { fail(err); }
      finally { reactBtn.disabled = false; }
      return;
    }
    const pickerBtn = hit(e, '[data-react-picker]');
    if (pickerBtn) { loadLive().then((m) => m.openReactionPicker(pickerBtn, drawer, getPageId())).catch(fail); return; }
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
      pendingBlockId = ''; pendingAnchor = null; syncAnchorPreview();
      const inp = getInput();
      if (inp) { setPlaceholder(inp, 'Reply to thread…'); focusElement(inp); }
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
        $('.comment-reactions', card)?.remove();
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
        liveMod?.syncInlineHighlights?.(drawer, getPageId());
        showToast(isRes ? 'Discussion resolved' : 'Discussion reopened');
      } catch (err) { fail(err); }
      finally { resolveBtn.disabled = false; }
    }
  });

  drawer.addEventListener('submit', async (e) => {
    if (e.target.id !== 'comment-reply-form') return;
    e.preventDefault();
    const pageId = getPageId(), input = getInput(), submit = $('#comment-reply-submit', drawer);
    const text = readReplyText(input).trim();
    if (!pageId || !text) return;
    if (submit) submit.disabled = true;
    const clientOpId = uuidv7();
    const spans = liveMod?.readCommentSpans ? liveMod.readCommentSpans(input) : [{ t: 'text', v: text }];
    try {
      const openThread = (pendingBlockId || pendingAnchor) ? null : (targetThreadId ? $(`.thread-group[data-thread-id="${CSS.escape(targetThreadId)}"][data-thread-status="open"]`, drawer) : $('.thread-group[data-thread-status="open"]', drawer));
      if (openThread) {
        const res = await post(`/api/v1/threads/${enc(openThread.dataset.threadId)}/comments`, { body: spans, client_op_id: clientOpId });
        $('.comment-thread', openThread)?.append(buildCommentCard(res?.comment, text));
        syncThreadCount(openThread);
        if (!res?.replayed) updateOpenCount(1);
      } else {
        const payload = { body: spans, client_op_id: clientOpId, ...(pendingBlockId ? { block_id: pendingBlockId } : {}), ...(pendingAnchor ? { anchor: pendingAnchor } : {}) };
        const res = await post(`/api/v1/pages/${enc(pageId)}/threads`, payload);
        pendingBlockId = '';
        pendingAnchor = null;
        syncAnchorPreview();
        targetThreadId = res?.thread?.id || '';
        await loadLive().then((m) => m.syncCommentsDrawer(drawer, pageId));
      }
      clearReplyInput(input);
      setPlaceholder(input, 'Reply or start thread...');
      autoSizeReply(input);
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
      cid ? el('div', 'comment-reactions', btn('reaction-add-btn', '+', { 'aria-label': 'Add reaction', dataset: { reactPicker: cid } })) : null,
      cid ? el('div', 'comment-actions',
        btn('btn-ghost btn-xs', 'Edit', { dataset: { commentEdit: cid } }),
        btn('btn-ghost btn-xs', 'Delete', { dataset: { commentDelete: cid } })
      ) : null
    );
  }

  const initPageId = getPageId();
  if ($('article.thread-group[data-anchor-quote]:not([data-anchor-quote=""])', drawer)) {
    loadLive().then((m) => !ac.signal.aborted && m.syncInlineHighlights?.(drawer, initPageId)).catch(() => {});
  }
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
