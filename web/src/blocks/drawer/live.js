// Lazy Comments Rich Composer, Inline Highlights, Reactions, Live Sync & Visual History Diff
import { del, errMsg, get, post, scopeUrl } from '../../js/api.js';
import { ownContent } from '../../js/core-blocks.js';
import { $, $$, ask, avatarClass, btn, clearChildren, el, emit, enc, focusElement, hit, skeletons } from '../../js/dom.js';
import { ALLOWED_SCHEMES, renderSpansToElement } from '../../js/spans.js';
import { showToast } from '../../js/toast.js';

const REACTION_EMOJIS = ['👍', '❤️', '🎉', '🚀', '👀', '✅', '💡', '😂'];
let syncSeq = 0;
let activeThreadId = '';
let highlightEntries = [];
let mentionTimer = null;
let mentionSeq = 0;

function ensureDrawerStyle() {
  if (!$('link[href*="blocks/drawer/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/drawer/style.css') }));
  }
}

function formatRelTime(iso) {
  const ts = Date.parse(iso || '');
  if (!ts) return 'Just now';
  const diff = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diff < 60) return 'Just now';
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

function readCommentSpans(inp) {
  if (!inp) return [];
  if (inp.tagName === 'TEXTAREA' || inp.tagName === 'INPUT') {
    const v = inp.value || '';
    return v ? [{ t: 'text', v }] : [];
  }
  const spans = [];
  const tagMarks = { b: 'b', strong: 'b', i: 'i', em: 'i', s: 's', del: 's', u: 'u' };
  const pushText = (v, m) => {
    if (!v) return;
    const prev = spans[spans.length - 1];
    const nm = m.length ? ['b', 'i', 's', 'u'].filter((x) => m.includes(x)) : [];
    if (prev?.t === 'text' && (prev.m || []).join(',') === nm.join(',')) { prev.v += v; return; }
    spans.push(nm.length ? { t: 'text', v, m: nm } : { t: 'text', v });
  };
  const walk = (node, marks) => {
    for (const ch of node.childNodes) {
      if (ch.nodeType === 3) { pushText(ch.nodeValue, marks); continue; }
      if (ch.nodeType !== 1) continue;
      const tag = ch.tagName.toLowerCase();
      if (ch.classList?.contains('mention') || ch.hasAttribute('data-mention-id') || ch.hasAttribute('data-user-id')) {
        const uid = ch.dataset.mentionId || ch.dataset.userId || '';
        const name = ch.dataset.mentionName || ch.textContent || '@member';
        if (uid) spans.push({ t: 'mention', id: uid, v: name.startsWith('@') ? name : `@${name}` });
        else pushText(name, marks);
      } else if (tag === 'code') {
        if (ch.textContent) spans.push({ t: 'code', v: ch.textContent });
      } else if (tag === 'a') {
        const href = ch.getAttribute('href') || '', v = ch.textContent || '';
        if (v) spans.push(ALLOWED_SCHEMES.test(href) ? { t: 'link', href, v } : { t: 'text', v });
      } else if (tag === 'br') {
        pushText('\n', marks);
      } else {
        if ((tag === 'div' || tag === 'p') && ch !== node.firstChild && spans.length) pushText('\n', marks);
        const nm = tagMarks[tag] && !marks.includes(tagMarks[tag]) ? [...marks, tagMarks[tag]] : marks;
        walk(ch, nm);
      }
    }
  };
  walk(inp, []);
  return spans;
}

function buildReactionRow(cid, reactions, canComment) {
  const row = el('div', 'comment-reactions');
  for (const r of reactions || []) {
    if (!r?.emoji || !r.count) continue;
    row.append(el('button', {
      type: 'button',
      className: `reaction-pill${r.reacted ? ' active' : ''}`,
      'aria-pressed': r.reacted ? 'true' : 'false',
      dataset: { reactComment: cid, reactEmoji: r.emoji },
    }, `${r.emoji} ${r.count}`));
  }
  if (canComment && cid) {
    row.append(btn('reaction-add-btn', '+', { 'aria-label': 'Add reaction', dataset: { reactPicker: cid } }));
  }
  return row.childNodes.length ? row : null;
}

function applyReactionUpdate(card, cid, emoji, active, serverReactions = null) {
  if (!card) return;
  const canComment = !!$('#comment-reply-form', card.closest('#right-drawer') || document);
  let row = $('.comment-reactions', card);
  if (Array.isArray(serverReactions)) {
    const next = buildReactionRow(cid, serverReactions, canComment);
    if (row) row.replaceWith(next || el('div', 'comment-reactions'));
    else if (next) {
      const acts = $('.comment-actions', card);
      acts ? card.insertBefore(next, acts) : card.append(next);
    }
    return;
  }
  if (!row) {
    row = el('div', 'comment-reactions', canComment ? btn('reaction-add-btn', '+', { 'aria-label': 'Add reaction', dataset: { reactPicker: cid } }) : null);
    const acts = $('.comment-actions', card);
    acts ? card.insertBefore(row, acts) : card.append(row);
  }
  let pill = $$(`[data-react-comment]`, row).find((b) => (b.dataset.reactEmoji || b.dataset.reactComment) === emoji);
  const curCnt = pill ? Number((pill.textContent || '').trim().split(/\s+/).pop() || 0) : 0;
  const nextCnt = Math.max(0, curCnt + (active ? 1 : -1));
  if (nextCnt === 0) { pill?.remove(); return; }
  if (!pill) {
    pill = el('button', { type: 'button', className: 'reaction-pill', dataset: { reactComment: cid, reactEmoji: emoji } });
    const addBtn = $('.reaction-add-btn', row);
    addBtn ? row.insertBefore(pill, addBtn) : row.append(pill);
  }
  pill.classList.toggle('active', active);
  pill.setAttribute('aria-pressed', active ? 'true' : 'false');
  pill.textContent = `${emoji} ${nextCnt}`;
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
  const rxRow = !isDeleted ? buildReactionRow(c.id || '', c.reactions, canComment) : null;
  return el('div', { className: `comment-card${isDeleted ? ' is-deleted' : ''}`, dataset: { commentId: c.id || '' } },
    el('div', 'comment-meta',
      el('span', 'comment-author',
        el('span', { className: `owner-mini ${avatarClass(c.author_color)}`, 'aria-hidden': 'true', textContent: author.slice(0, 2).toUpperCase() }),
        el('span', null, author)
      ),
      el('span', 'comment-time', `${formatRelTime(c.created_at)}${c.edited_at ? ' · edited' : ''}`)
    ),
    txtEl,
    rxRow,
    canEdit ? el('div', 'comment-actions',
      btn('btn-ghost btn-xs', 'Edit', { dataset: { commentEdit: c.id } }),
      btn('btn-ghost btn-xs', 'Delete', { dataset: { commentDelete: c.id } })
    ) : null
  );
}

function wrapComposerSelection(inp, tagName, attrs = null) {
  const sel = window.getSelection();
  if (!sel || !sel.rangeCount) return false;
  const range = sel.getRangeAt(0);
  if (!inp.contains(range.commonAncestorContainer)) return false;
  const ancestorTag = (range.commonAncestorContainer.nodeType === 1 ? range.commonAncestorContainer : range.commonAncestorContainer.parentElement)?.closest?.(tagName);
  if (ancestorTag && inp.contains(ancestorTag)) {
    const parent = ancestorTag.parentNode;
    while (ancestorTag.firstChild) parent.insertBefore(ancestorTag.firstChild, ancestorTag);
    ancestorTag.remove();
    return true;
  }
  if (range.collapsed) return false;
  const node = el(tagName, attrs);
  node.append(range.extractContents());
  range.insertNode(node);
  const nextR = document.createRange();
  nextR.selectNodeContents(node);
  sel.removeAllRanges();
  sel.addRange(nextR);
  return true;
}

function getComposerMentionContext(inp) {
  const sel = window.getSelection();
  if (!sel || !sel.isCollapsed || !sel.rangeCount) return null;
  const r = sel.getRangeAt(0);
  if (!inp.contains(r.startContainer)) return null;
  const preR = document.createRange();
  preR.setStart(inp, 0);
  preR.setEnd(r.startContainer, r.startOffset);
  const before = preR.toString();
  const m = /(?:^|\s)@([^\s@]*)$/.exec(before);
  if (!m) return null;
  const query = m[1];
  return { query, atOffset: m[0].length - (m[0].startsWith('@') ? 0 : 1), range: r };
}

function insertComposerMention(inp, itemBtn, ctx, syncFn) {
  const uid = itemBtn?.dataset?.mentionId || '';
  const name = (itemBtn?.dataset?.mentionName || itemBtn?.textContent || 'Member').replace(/^@/, '');
  if (!inp || !uid) return;
  const sel = window.getSelection();
  if (!sel?.rangeCount) return;
  const r = ctx?.range || sel.getRangeAt(0);
  if (r.startContainer.nodeType === 3 && ctx) {
    const delLen = ctx.atOffset;
    const startOff = Math.max(0, r.startOffset - delLen);
    r.setStart(r.startContainer, startOff);
    r.deleteContents();
  }
  const chip = el('span', {
    className: 'mention',
    contenteditable: 'false',
    dataset: { mention: '', mentionId: uid, mentionName: `@${name}`, userId: uid },
  }, `@${name}`);
  const space = document.createTextNode(' ');
  r.insertNode(space);
  r.insertNode(chip);
  const afterR = document.createRange();
  afterR.setStartAfter(space);
  afterR.collapse(true);
  sel.removeAllRanges();
  sel.addRange(afterR);
  focusElement(inp);
  syncFn?.();
}

function initRichComments(drawer, pageId, opts = {}) {
  ensureDrawerStyle();
  if (!drawer || !pageId || drawer.dataset.richCommentsInit === '1') return;
  const form = $('#comment-reply-form', drawer);
  let inp = $('#comment-reply-input', drawer);
  if (!form || !inp) return;
  drawer.dataset.richCommentsInit = '1';

  if (inp.tagName === 'TEXTAREA') {
    const rich = el('div', {
      className: 'comment-rich-input',
      id: 'comment-reply-input',
      contenteditable: 'plaintext-only',
      role: 'textbox',
      'aria-multiline': 'true',
      'aria-label': inp.getAttribute('aria-label') || 'Comment text',
      dataset: { placeholder: inp.placeholder || 'Reply or start thread...' },
    });
    if (inp.value) rich.textContent = inp.value;
    const sub = $('#comment-reply-submit', form);
    const row = el('div', 'comment-composer-row', rich, sub);
    inp.replaceWith(row);
    inp = rich;
  }

  let toolbar = $('.comment-toolbar', form);
  if (!toolbar) {
    const mkFmt = (fmt, label, title) => btn('btn-ghost btn-xs', label, { title, 'aria-label': title, dataset: { cfmt: fmt } });
    toolbar = el('div', { className: 'comment-toolbar', role: 'toolbar', 'aria-label': 'Comment formatting' },
      mkFmt('b', 'B', 'Bold'),
      mkFmt('i', 'I', 'Italic'),
      mkFmt('s', 'S', 'Strikethrough'),
      mkFmt('code', '</>', 'Code'),
      mkFmt('link', 'Link', 'Insert link'),
      mkFmt('mention', '@', 'Mention person')
    );
    const row = $('.comment-composer-row', form) || inp;
    form.insertBefore(toolbar, row);
  }

  let pop = $('.comment-mention-pop', form);
  if (!pop) {
    pop = el('div', { className: 'comment-mention-pop', role: 'listbox', 'aria-label': 'Mention person', hidden: true });
    form.prepend(pop);
  }

  let activeMentionCtx = null;
  const closePop = () => { pop.hidden = true; pop.classList.add('hidden'); clearChildren(pop); activeMentionCtx = null; };
  const refreshSend = () => opts.syncSendDisabled?.();

  const searchMentions = (q, ctx) => {
    clearTimeout(mentionTimer);
    activeMentionCtx = ctx;
    const seq = ++mentionSeq;
    mentionTimer = setTimeout(async () => {
      try {
        let res = await get(`/api/v1/pages/${enc(pageId)}/mentionables?q=${enc(q)}`).catch(() => null);
        if (!res) res = await get(`/api/v1/search?type=person&q=${enc(q)}`).catch(() => null);
        if (seq !== mentionSeq) return;
        const users = res?.users || res?.mentionables || res?.results || [];
        clearChildren(pop);
        if (!users.length) { closePop(); return; }
        users.slice(0, 8).forEach((u, idx) => {
          const uid = u.user_id || u.id || '';
          const name = u.display_name || u.name || u.title || 'Member';
          if (!uid) return;
          pop.append(el('button', {
            type: 'button',
            role: 'option',
            className: `comment-mention-item${idx === 0 ? ' active' : ''}`,
            'aria-selected': idx === 0 ? 'true' : 'false',
            dataset: { mentionId: uid, mentionName: name },
          }, el('span', null, `@${name}`), u.email ? el('span', 'settings-muted', u.email) : null));
        });
        const empty = !pop.childNodes.length;
        pop.hidden = empty;
        pop.classList.toggle('hidden', empty);
      } catch { closePop(); }
    }, 80);
  };

  toolbar.addEventListener('mousedown', (e) => { if (hit(e, '[data-cfmt]')) e.preventDefault(); });
  toolbar.addEventListener('click', async (e) => {
    const b = hit(e, '[data-cfmt]');
    if (!b) return;
    const fmt = b.dataset.cfmt;
    focusElement(inp);
    if (fmt === 'mention') {
      const sel = window.getSelection();
      if (sel?.rangeCount && inp.contains(sel.getRangeAt(0).startContainer)) {
        const r = sel.getRangeAt(0);
        r.deleteContents();
        const at = document.createTextNode('@');
        r.insertNode(at);
        r.setStartAfter(at);
        r.collapse(true);
        sel.removeAllRanges();
        sel.addRange(r);
      } else {
        inp.append(document.createTextNode('@'));
      }
      const ctx = getComposerMentionContext(inp);
      if (ctx) searchMentions(ctx.query, ctx);
      refreshSend();
      return;
    }
    if (fmt === 'link') {
      const sel = window.getSelection();
      const saved = sel?.rangeCount ? sel.getRangeAt(0).cloneRange() : null;
      const url = await ask('Link URL (https://, mailto:, or /w/)', 'https://');
      if (!url) return;
      if (!ALLOWED_SCHEMES.test(url.trim())) { showToast('Link must start with https://, mailto:, or /w/'); return; }
      if (saved && sel) { sel.removeAllRanges(); sel.addRange(saved); }
      wrapComposerSelection(inp, 'a', { href: url.trim(), rel: 'noopener noreferrer nofollow ugc' });
      refreshSend();
      return;
    }
    const tagMap = { b: 'b', i: 'i', s: 's', code: 'code' };
    if (tagMap[fmt]) { wrapComposerSelection(inp, tagMap[fmt]); refreshSend(); }
  });

  inp.addEventListener('input', () => {
    const ctx = getComposerMentionContext(inp);
    if (ctx) searchMentions(ctx.query, ctx);
    else closePop();
  });

  inp.addEventListener('keydown', (e) => {
    if (pop.hidden) return;
    const items = $$('.comment-mention-item', pop);
    if (!items.length) return;
    const cur = Math.max(0, items.findIndex((n) => n.classList.contains('active')));
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      const nxt = (cur + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      items.forEach((n, i) => { n.classList.toggle('active', i === nxt); n.setAttribute('aria-selected', i === nxt ? 'true' : 'false'); });
      items[nxt].scrollIntoView({ block: 'nearest' });
    } else if (e.key === 'Enter' || e.key === 'Tab') {
      e.preventDefault();
      e.stopPropagation();
      const picked = items[cur];
      const ctx = getComposerMentionContext(inp) || activeMentionCtx;
      closePop();
      insertComposerMention(inp, picked, ctx, refreshSend);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closePop();
    }
  }, true);

  pop.addEventListener('mousedown', (e) => e.preventDefault());
  pop.addEventListener('click', (e) => {
    const it = hit(e, '.comment-mention-item');
    if (!it) return;
    const ctx = getComposerMentionContext(inp) || activeMentionCtx;
    closePop();
    insertComposerMention(inp, it, ctx, refreshSend);
  });
}

function openReactionPicker(anchorBtn, drawer) {
  const card = anchorBtn?.closest('.comment-card');
  const cid = anchorBtn?.dataset?.reactPicker || card?.dataset?.commentId;
  const row = anchorBtn?.closest('.comment-reactions');
  if (!card || !cid || !row) return;
  const existing = $('.reaction-picker', row);
  if (existing) { existing.remove(); return; }
  $$('.reaction-picker', drawer).forEach((p) => p.remove());
  const picker = el('div', { className: 'reaction-picker', role: 'dialog', 'aria-label': 'Add reaction' });
  for (const em of REACTION_EMOJIS) {
    picker.append(el('button', {
      type: 'button',
      'aria-label': `React with ${em}`,
      onClick: async () => {
        picker.remove();
        const curPill = $$('[data-react-comment]', row).find((b) => (b.dataset.reactEmoji || b.dataset.reactComment) === em);
        const active = !!curPill?.classList.contains('active');
        try {
          const res = active
            ? await del(`/api/v1/comments/${enc(cid)}/reactions?emoji=${enc(em)}`)
            : await post(`/api/v1/comments/${enc(cid)}/reactions`, { emoji: em });
          applyReactionUpdate(card, cid, em, !active, res?.reactions);
        } catch (err) { showToast(errMsg(err, 'Unable to update reaction')); }
      },
    }, em));
  }
  row.append(picker);
  const close = (ev) => {
    if (ev.type === 'keydown' && ev.key !== 'Escape') return;
    if (ev.type === 'pointerdown' && (picker.contains(ev.target) || anchorBtn.contains(ev.target))) return;
    picker.remove();
    document.removeEventListener('pointerdown', close, true);
    document.removeEventListener('keydown', close, true);
  };
  document.addEventListener('pointerdown', close, true);
  document.addEventListener('keydown', close, true);
}

function findTextRange(ed, startRune, endRune, quote) {
  if (!ed) return null;
  const full = ed.textContent || '';
  if (!full) return null;
  const runes = [...full];
  let s = Math.max(0, Math.min(runes.length, Number(startRune) || 0));
  let e = Math.max(s, Math.min(runes.length, Number(endRune) || 0));
  const q = (quote || '').trim();
  if (q && runes.slice(s, e).join('').trim() !== q) {
    const uIdx = full.indexOf(q);
    if (uIdx < 0) return null;
    s = [...full.slice(0, uIdx)].length;
    e = s + [...q].length;
  }
  if (e <= s) return null;
  const uStart = runes.slice(0, s).join('').length;
  const uEnd = runes.slice(0, e).join('').length;

  const w = document.createTreeWalker(ed, NodeFilter.SHOW_TEXT);
  let pos = 0, sNode = null, sOff = 0, eNode = null, eOff = 0, node;
  while ((node = w.nextNode())) {
    const len = node.nodeValue.length;
    if (!sNode && pos + len >= uStart) { sNode = node; sOff = uStart - pos; }
    if (!eNode && pos + len >= uEnd) { eNode = node; eOff = uEnd - pos; break; }
    pos += len;
  }
  if (!sNode || !eNode) return null;
  const r = document.createRange();
  r.setStart(sNode, sOff);
  r.setEnd(eNode, eOff);
  return r;
}

function applyHighlights() {
  if (typeof CSS === 'undefined' || !CSS.highlights || typeof Highlight === 'undefined') return;
  const all = [], active = [];
  for (const h of highlightEntries) {
    all.push(h.range);
    if (activeThreadId && h.threadId === activeThreadId) active.push(h.range);
  }
  if (all.length) CSS.highlights.set('metis-comment', new Highlight(...all));
  else CSS.highlights.delete('metis-comment');
  if (active.length) CSS.highlights.set('metis-comment-active', new Highlight(...active));
  else CSS.highlights.delete('metis-comment-active');
}

function syncInlineHighlights(drawer) {
  ensureDrawerStyle();
  const blocksContainer = $('#page-blocks');
  if (!blocksContainer || !drawer) return;

  for (const b of $$('.block-comment-badge', blocksContainer)) b.remove();
  highlightEntries = [];

  const blockCounts = new Map();
  const groups = $$('article.thread-group[data-block-id][data-thread-status="open"]:not(.is-orphaned)', drawer);
  for (const g of groups) {
    const bid = g.dataset.blockId, tid = g.dataset.threadId;
    if (!bid || !tid) continue;
    if (!blockCounts.has(bid)) blockCounts.set(bid, { count: 0, firstThreadId: tid });
    blockCounts.get(bid).count += 1;

    const quote = g.dataset.anchorQuote || '';
    if (!quote) continue;
    const bEl = $(`#b-${CSS.escape(bid)}`, blocksContainer);
    const ed = bEl && $('.block-editable', ownContent(bEl));
    const r = findTextRange(ed, g.dataset.anchorStart, g.dataset.anchorEnd, quote);
    if (r) highlightEntries.push({ range: r, threadId: tid, blockId: bid });
  }

  for (const [bid, info] of blockCounts) {
    const bEl = $(`#b-${CSS.escape(bid)}`, blocksContainer);
    const body = bEl && ($('.block-body', bEl) || bEl);
    if (!body) continue;
    body.append(el('button', {
      type: 'button',
      className: 'block-comment-badge',
      'aria-label': `${info.count} open ${info.count === 1 ? 'comment' : 'comments'}`,
      onClick: (ev) => { ev.stopPropagation(); emit('metis:open-comments', { threadId: info.firstThreadId }); },
    }, `💬 ${info.count}`));
  }

  applyHighlights();

  if (!blocksContainer.dataset.hlClickBound) {
    blocksContainer.dataset.hlClickBound = '1';
    blocksContainer.addEventListener('click', (e) => {
      if (!highlightEntries.length) return;
      const sel = window.getSelection();
      if (sel && !sel.isCollapsed) return;
      let node = null, off = 0;
      if (document.caretPositionFromPoint) {
        const cp = document.caretPositionFromPoint(e.clientX, e.clientY);
        if (cp) { node = cp.offsetNode; off = cp.offset; }
      } else if (document.caretRangeFromPoint) {
        const cr = document.caretRangeFromPoint(e.clientX, e.clientY);
        if (cr) { node = cr.startContainer; off = cr.startOffset; }
      }
      if (!node) return;
      for (const h of highlightEntries) {
        try {
          if (h.range.comparePoint(node, off) === 0) {
            activeThreadId = h.threadId;
            applyHighlights();
            emit('metis:open-comments', { threadId: h.threadId });
            return;
          }
        } catch {}
      }
    });
  }
}

async function renderHistoryDiff(drawer, pageId, triggerBtn, forcedMode = null) {
  const card = triggerBtn?.closest('.history-card');
  const ver = triggerBtn?.dataset?.historyCompare || triggerBtn?.dataset?.historyPreview || card?.dataset?.historyVersion;
  if (!card || !pageId || !ver) return;
  const existing = $('.history-diff, .history-preview', card);
  if (existing && !forcedMode) {
    existing.remove();
    const cmp = $('[data-history-compare]', card);
    const prv = $('[data-history-preview]', card);
    if (cmp) cmp.textContent = 'Compare';
    if (prv) prv.textContent = 'Preview';
    return;
  }
  const mode = forcedMode || (triggerBtn?.dataset?.compareMode || 'prev');
  if (triggerBtn) triggerBtn.disabled = true;
  try {
    ensureDrawerStyle();
    const res = await get(`/api/v1/pages/${enc(pageId)}/history/${enc(ver)}?compare=${enc(mode)}`);
    existing?.remove();
    const box = el('div', 'history-diff');
    box.append(el('div', 'diff-toggle-row',
      btn(`btn-xs${mode === 'prev' ? ' btn-accent' : ' btn-ghost'}`, 'vs Previous', {
        'aria-pressed': mode === 'prev' ? 'true' : 'false',
        onClick: (ev) => renderHistoryDiff(drawer, pageId, ev.currentTarget, 'prev'),
      }),
      btn(`btn-xs${mode === 'current' ? ' btn-accent' : ' btn-ghost'}`, 'vs Current', {
        'aria-pressed': mode === 'current' ? 'true' : 'false',
        onClick: (ev) => renderHistoryDiff(drawer, pageId, ev.currentTarget, 'current'),
      })
    ));

    const targetLbl = `v${res?.session_version || ver}`;
    const baseSessVer = Number(res?.baseline_session_version || 0);
    const baseVer = res?.baseline_version ?? res?.compare_version ?? 0;
    const noteTxt = mode === 'current'
      ? `Comparing ${targetLbl} to ${baseSessVer ? `v${baseSessVer}` : `v${baseVer}`} (current)`
      : baseSessVer
        ? `Comparing ${targetLbl} to v${baseSessVer} (previous session)`
        : baseVer === 0
          ? `Comparing ${targetLbl} to initial empty page`
          : `Comparing ${targetLbl} to initial page (v${baseVer})`;
    box.append(el('div', 'diff-baseline-note', noteTxt));

    const diff = res?.diff;
    if (diff) {
      for (const mf of diff.meta_diff || []) {
        if (!mf.changed) continue;
        const lbl = mf.field ? mf.field[0].toUpperCase() + mf.field.slice(1) : 'Field';
        box.append(el('div', 'diff-meta-row',
          el('strong', null, `${lbl}:`),
          mf.before ? el('del', 'diff-del', el('span', 'sr-only', 'Removed: '), mf.before) : null,
          '→',
          mf.after ? el('ins', 'diff-ins', el('span', 'sr-only', 'Added: '), mf.after) : el('span', null, '(cleared)')
        ));
      }
      const changed = (diff.blocks || []).filter((b) => b.kind !== 'unchanged');
      if (!changed.length && !(diff.meta_diff || []).some((m) => m.changed)) {
        box.append(el('div', 'history-preview-line is-muted', 'No differences against selected baseline.'));
      } else {
        for (const b of changed.slice(0, 60)) {
          const cls = b.kind === 'added' ? 'diff-block diff-block-add'
            : b.kind === 'removed' ? 'diff-block diff-block-del'
              : 'diff-block diff-block-mod';
          const row = el('div', cls);
          if (Array.isArray(b.segments) && b.segments.length) {
            for (const seg of b.segments) {
              if (seg.kind === 'add') row.append(el('ins', 'diff-ins', el('span', 'sr-only', 'Added: '), seg.text));
              else if (seg.kind === 'del') row.append(el('del', 'diff-del', el('span', 'sr-only', 'Removed: '), seg.text));
              else row.append(document.createTextNode(seg.text));
            }
          } else if (b.kind === 'added') {
            row.append(el('span', 'sr-only', 'Added: '), b.after_text || `[${b.type}]`);
          } else if (b.kind === 'removed') {
            row.append(el('span', 'sr-only', 'Removed: '), b.before_text || `[${b.type}]`);
          } else {
            row.textContent = b.after_text || b.before_text || `[${b.type}]`;
          }
          box.append(row);
        }
      }
    } else {
      const blocks = res?.blocks || [];
      if (!blocks.length) box.append(el('div', 'history-preview-line is-muted', '(Empty page)'));
      else for (const b of blocks.slice(0, 30)) box.append(el('div', 'history-preview-line', b.plain_text || `[${b.type}]`));
    }
    card.append(box);
    const cmp = $('[data-history-compare]', card);
    const prv = $('[data-history-preview]', card);
    if (cmp) cmp.textContent = 'Hide diff';
    if (prv) prv.textContent = 'Hide preview';
  } catch (err) {
    showToast(errMsg(err, 'Unable to load diff'));
  } finally {
    if (triggerBtn) triggerBtn.disabled = false;
  }
}

export default {
  initRichComments,
  readCommentSpans,
  openReactionPicker,
  applyReactionUpdate,
  syncInlineHighlights,
  renderHistoryDiff,
  buildLiveCommentCard,
  setActiveHighlight(tid) {
    activeThreadId = tid || '';
    applyHighlights();
  },

  async loadHistory(drawer, pageId) {
    ensureDrawerStyle();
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
            btn('btn-ghost btn-xs', 'Compare', { dataset: { historyCompare: s.end_page_version } }),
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
    ensureDrawerStyle();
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
        const anc = th.anchor_data || null;
        const anchorNode = th.orphaned
          ? 'Anchor removed'
          : (th.block_id
            ? el('a', { className: 'text-link', href: `#b-${th.block_id}` }, 'Anchored on ', el('span', 'anchor-code', th.anchor_label || anc?.quote || `block ${th.block_id.slice(-6)}`))
            : 'Page discussion');
        const listEl = el('div', 'comment-thread');
        for (const cm of cms) listEl.append(buildLiveCommentCard(cm, canComment, currentUserId, isAdmin));
        stack.append(el('article', {
          className: `thread-group${isRes ? ' is-resolved' : ''}${th.orphaned ? ' is-orphaned' : ''}`,
          dataset: {
            threadId: th.id,
            threadStatus: th.status,
            ...(th.block_id ? { blockId: th.block_id } : {}),
            ...(anc?.quote ? { anchorQuote: anc.quote, anchorStart: anc.start ?? 0, anchorEnd: anc.end ?? 0 } : {}),
          },
        },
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

    syncInlineHighlights(drawer, pageId);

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
