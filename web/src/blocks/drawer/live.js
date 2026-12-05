// Lazy Comments Live Sync & Revision History Drawer Helpers
import { errMsg, get } from '../../js/api.js';
import { $, avatarClass, btn, clearChildren, el, enc, skeletons } from '../../js/dom.js';
import { renderSpansToElement } from '../../js/spans.js';
import { showToast } from '../../js/toast.js';

function formatRelTime(iso) {
  const ts = Date.parse(iso || '');
  if (!ts) return 'Just now';
  const diff = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diff < 60) return 'Just now';
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

function buildLiveCommentCard(c, canComment, currentUserId, isAdmin) {
  const author = (c?.author_name || 'Member').trim() || 'Member';
  const isDeleted = !!c?.is_deleted;
  const canEdit = canComment && !isDeleted && (!!isAdmin || (!!currentUserId && c.author_id === currentUserId));
  const txtEl = el('div', 'comment-text');
  if (isDeleted) {
    txtEl.append(el('em', null, 'Comment deleted'));
  } else if (Array.isArray(c?.spans) && c.spans.length) {
    renderSpansToElement(txtEl, c.spans);
  } else {
    txtEl.textContent = c?.body_text || '';
  }
  return el('div', { className: `comment-card${isDeleted ? ' is-deleted' : ''}`, dataset: { commentId: c.id || '' } },
    el('div', 'comment-meta',
      el('span', 'comment-author',
        el('span', { className: `owner-mini ${avatarClass(c.author_color)}`, 'aria-hidden': 'true', textContent: author.slice(0, 2).toUpperCase() }),
        el('span', null, author)
      ),
      el('span', 'comment-time', `${formatRelTime(c.created_at)}${c.edited_at ? ' · edited' : ''}`)
    ),
    txtEl,
    canEdit ? el('div', 'comment-actions',
      btn('btn-ghost btn-xs', 'Edit', { dataset: { commentEdit: c.id } }),
      btn('btn-ghost btn-xs', 'Delete', { dataset: { commentDelete: c.id } })
    ) : null
  );
}

let syncSeq = 0;

export default {
  async loadHistory(drawer, pageId) {
    const panel = $('#drawer-panel-history', drawer);
    if (!panel || !pageId) return;
    clearChildren(panel);
    panel.append(skeletons(3));
    try {
      const res = await get(`/api/v1/pages/${enc(pageId)}/history`);
      const list = res?.sessions || [];
      clearChildren(panel);
      if (!list.length) {
        panel.append(el('div', 'empty-card', 'No revision history yet.'));
        return;
      }
      const wrap = el('div', { className: 'history-list', id: 'page-history-list' });
      for (const s of list) {
        const edits = `${s.op_count} ${s.op_count === 1 ? 'edit' : 'edits'} · ${s.block_count} ${s.block_count === 1 ? 'block' : 'blocks'}`;
        wrap.append(el('article', { className: 'history-card', dataset: { historyVersion: s.end_page_version } },
          el('div', 'history-head',
            el('span', 'history-ver', `v${s.version}`),
            s.is_current ? el('span', 'meta-pill sync-synced', 'Current') : null,
            el('span', 'comment-time', s.time_label || '')
          ),
          el('div', 'history-meta',
            el('span', 'comment-author',
              el('span', { className: `owner-mini ${avatarClass(s.actor_color)}`, 'aria-hidden': 'true', textContent: s.actor_initials || '?' }),
              el('span', null, s.actor_name || 'Member')
            ),
            el('span', 'history-summary', edits)
          ),
          el('div', 'history-actions',
            btn('btn-ghost btn-xs', 'Preview', { dataset: { historyPreview: s.end_page_version } }),
            res.can_edit && !s.is_current ? btn('btn-xs', 'Restore', { dataset: { historyRestore: s.end_page_version } }) : null
          )
        ));
      }
      panel.append(wrap);
    } catch (err) {
      clearChildren(panel);
      panel.append(el('div', 'empty-card', el('span', null, `${errMsg(err, 'Unable to load history')} `), btn('btn-xs', 'Retry', { onClick: () => this.loadHistory(drawer, pageId) })));
    }
  },

  async syncCommentsDrawer(drawer, pageId) {
    if (!drawer || !pageId) return;
    const seq = ++syncSeq;
    const prevEl = $('#topbar-comment-count') || $('#drawer-open-count');
    const prevCount = Number(prevEl?.textContent || 0);
    let res;
    try {
      res = await get(`/api/v1/pages/${enc(pageId)}/threads`);
    } catch { return; }
    if (seq !== syncSeq) return;

    const threads = res?.threads || [];
    const nextCount = typeof res?.open_comment_count === 'number'
      ? res.open_comment_count
      : threads.filter((t) => t.status === 'open').reduce((sum, t) => sum + (t.comments || []).filter((c) => !c.is_deleted).length, 0);
    for (const c of [$('#topbar-comment-count'), $('#drawer-open-count')]) {
      if (c) c.textContent = String(Math.max(0, nextCount));
    }

    if ($('.comment-text[contenteditable="plaintext-only"]', drawer)) return;

    const panel = $('#drawer-panel-comments', drawer);
    if (!panel) return;
    const canComment = !!$('#comment-reply-form', drawer);
    const currentUserId = res?.current_user_id || '';
    const isAdmin = !!res?.is_admin;

    clearChildren(panel);
    if (!threads.length) {
      panel.append(el('div', { className: 'empty-card', id: 'comments-empty-state' }, 'No comments yet. Start a discussion below.'));
    } else {
      const stack = el('div', { className: 'thread-stack', id: 'comment-thread-list' });
      for (const th of threads) {
        const isRes = th.status === 'resolved';
        const cms = th.comments || [];
        const liveCnt = cms.filter((c) => !c.is_deleted).length;
        const anchorNode = th.orphaned
          ? 'Anchor removed'
          : (th.block_id
            ? el('a', { className: 'text-link', href: `#b-${th.block_id}` }, 'Anchored on ', el('span', 'anchor-code', th.anchor_label || `block ${th.block_id.slice(-6)}`))
            : 'Page discussion');
        const listEl = el('div', 'comment-thread');
        for (const cm of cms) listEl.append(buildLiveCommentCard(cm, canComment, currentUserId, isAdmin));
        stack.append(el('article', { className: `thread-group${isRes ? ' is-resolved' : ''}`, dataset: { threadId: th.id, threadStatus: th.status } },
          el('div', 'anchor-banner',
            el('span', null, anchorNode, ' · ', el('span', { className: 'thread-reply-count', dataset: { threadCount: '' } }, `${liveCnt} ${liveCnt === 1 ? 'comment' : 'comments'}`)),
            canComment ? el('span', 'settings-inline-row',
              !isRes ? btn('btn-ghost btn-xs', 'Reply', { dataset: { threadReply: th.id } }) : null,
              btn(`btn-xs${isRes ? ' btn-accent' : ''}`, isRes ? 'Reopen' : 'Resolve', { dataset: { threadResolve: th.id } })
            ) : null
          ),
          listEl
        ));
      }
      panel.append(stack);
    }

    if (nextCount > prevCount) {
      let newest = null;
      for (const th of threads) {
        for (const cm of th.comments || []) {
          if (!cm.is_deleted && (!newest || String(cm.created_at) > String(newest.created_at))) newest = cm;
        }
      }
      if (newest && (!currentUserId || newest.author_id !== currentUserId)) {
        showToast('New comment on this page');
      }
    }
  },
};
