// Lazy Inbox DOM renderer & action helpers (zero innerHTML).
import { scopeUrl } from '../../js/api.js';
import { $, $$, avatarClass, btn, clearChildren, el, enc } from '../../js/dom.js';

const roleLbl = (r) => ({ view: 'Can view', comment: 'Can comment', edit: 'Can edit' }[r] || r || 'Can edit');
export const reqPill = (ok, role) => el('span', `status-pill ${ok ? 'st-done' : 'st-todo'}`, ok ? `Approved · ${roleLbl(role)}` : 'Declined');
const reqActs = (n) => el('div', 'notif-actions', ...(n.request_status === 'pending'
  ? [btn('btn-accent btn-xs', 'Approve', { dataset: { reqAction: 'approve', reqId: n.access_request_id, notifId: n.id } }),
     btn('btn-xs', 'Decline', { dataset: { reqAction: 'decline', reqId: n.access_request_id, notifId: n.id } })]
  : [reqPill(n.request_status === 'approved', n.desired_role)]));
const badgeMeta = (n) => n.type === 'access_request' ? ['request', 'Access Request'] : (n.is_mention || n.type === 'mention') ? ['mention', 'Mention'] : n.type === 'reply' ? ['watch', 'Reply'] : ['', 'Update'];

export const caughtUp = (onAll) => el('div', { className: 'empty-state', id: 'inbox-empty-state' },
  el('span', null, "You're all caught up. "),
  btn('btn-secondary btn-xs', 'View All', { onClick: onAll }));

export function undoToast(msg, fn) {
  $('#inbox-undo')?.remove();
  const b = el('aside', { id: 'inbox-undo', className: 'toast toast-action show', role: 'status', 'aria-live': 'polite' },
    el('span', 'toast-action-msg', msg),
    el('div', 'toast-action-btns', btn('btn-xs', 'Undo', { onClick: () => { b.remove(); fn(); } })));
  document.body.append(b);
  setTimeout(() => b.remove(), 5000);
}

export function clearPreview(root, listEl, previewEl, setSel) {
  setSel('');
  root.classList.remove('has-selection');
  $$('.notif-item.selected', listEl).forEach((n) => n.classList.remove('selected'));
  if (previewEl) { clearChildren(previewEl); previewEl.append(el('div', 'empty-card', 'Select a notification')); }
}

export function syncRowUnread(row, isRead) {
  if (!row) return;
  row.classList.toggle('is-read', isRead);
  const sr = $('.sr-only', row);
  if (isRead) sr?.remove();
  else if (!sr) $('.notif-actor-row', row)?.insertBefore(el('span', 'sr-only', 'Unread: '), $('.notif-headline', row));
}

export function renderPreview(previewEl, it, onClear) {
  if (!previewEl) return;
  clearChildren(previewEl);
  if (!it) { onClear(); return; }
  const isReq = it.type === 'access_request';
  previewEl.append(
    el('div', 'preview-toolbar',
      el('div', 'breadcrumbs', btn('btn-ghost btn-xs inbox-back-btn', '← Back', { id: 'inbox-back-btn' }), el('span', null, it.breadcrumb || '')),
      el('div', 'settings-inline-row',
        btn('btn-xs', it.unread ? 'Mark as read' : 'Mark unread', { id: 'preview-toggle-read', dataset: { notifId: it.id, unread: !!it.unread } }),
        it.page_href ? el('a', { className: 'btn btn-accent btn-xs', href: scopeUrl(it.page_href), textContent: 'Open page ↗' }) : null)),
    el('div', 'preview-card',
      el('div', 'section-kicker', isReq ? 'Access request' : 'Quoted block'),
      el('h2', 'doc-h2', it.page_title || 'Page'),
      ...(isReq
        ? [el('p', 'comment-text', `${it.actor_name || 'Member'} requested `, el('strong', null, roleLbl(it.desired_role || 'view')), ' access.'), reqActs(it)]
        : [el('blockquote', 'doc-callout preview-quote', el('div', null, it.block_preview || 'Original block is no longer available.'))])),
    ...(isReq ? [] : [el('div', 'preview-thread-card',
      el('div', 'section-kicker', 'Activity detail'),
      el('div', 'comment-card',
        el('div', 'comment-meta',
          el('span', 'comment-author', el('span', { className: `owner-mini ${avatarClass(it.actor_color)}`, 'aria-hidden': 'true', textContent: it.actor_initials || 'U' }), el('span', null, it.actor_name || 'Member')),
          el('span', 'comment-time', it.time_label || '')),
        el('div', 'comment-text', it.snippet || '')))]),
  );
}

export function renderRow(n, selectedId, urlFn) {
  const [bCls, bTxt] = badgeMeta(n);
  const row = el('div', { className: `notif-item${n.unread ? '' : ' is-read'}${n.id === selectedId ? ' selected' : ''}`, dataset: { notifId: n.id } },
    el('a', { className: 'notif-row-link', href: urlFn(n.id) },
      el('div', 'notif-head',
        el('span', `notif-type-badge${bCls ? ` ${bCls}` : ''}`, bTxt),
        el('span', 'notif-time', n.time_label || '')),
      el('div', 'notif-top',
        el('div', 'notif-actor-row', el('span', { className: 'unread-dot', 'aria-hidden': 'true' }), n.unread ? el('span', 'sr-only', 'Unread: ') : null, el('span', 'notif-headline', n.headline || ''))),
      n.snippet ? el('div', 'notif-sub', n.snippet) : null));
  if (n.type === 'access_request') row.append(reqActs(n));
  return row;
}
