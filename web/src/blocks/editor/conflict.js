import { get, uuidv7 } from '../../js/api.js';
import { btn, clearChildren, el } from '../../js/dom.js';
import { spansPlainText } from '../../js/spans.js';

function tokenizeWords(s) {
  return String(s || '').split(/(\s+)/).filter(Boolean);
}

function renderTokenDiffPane(title, baseText, otherText, isMine) {
  const wrap = el('div', 'conflict-pane', el('div', 'conflict-pane-title', title));
  const body = el('div', null);
  const a = tokenizeWords(baseText);
  const b = tokenizeWords(otherText);
  if (!a.length && !b.length) {
    body.textContent = isMine ? '(pending edit)' : '(empty)';
    wrap.append(body);
    return wrap;
  }
  if (a.length > 300 || b.length > 300) {
    body.append(baseText ? el(isMine ? 'ins' : 'del', isMine ? 'diff-ins' : 'diff-del', baseText) : (isMine ? '(pending edit)' : '(empty)'));
    wrap.append(body);
    return wrap;
  }
  const m = a.length, n = b.length;
  const dp = Array.from({ length: m + 1 }, () => new Uint16Array(n + 1));
  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
    }
  }
  const tag = isMine ? 'ins' : 'del';
  const cls = isMine ? 'diff-ins' : 'diff-del';
  let i = 0, j = 0, eqBuf = '', chBuf = '';
  const flushEq = () => { if (eqBuf) { body.append(document.createTextNode(eqBuf)); eqBuf = ''; } };
  const flushCh = () => { if (chBuf) { body.append(el(tag, cls, chBuf)); chBuf = ''; } };
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      flushCh();
      eqBuf += a[i];
      i++; j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      flushEq();
      chBuf += a[i];
      i++;
    } else {
      j++;
    }
  }
  while (i < m) { flushEq(); chBuf += a[i++]; }
  flushCh();
  flushEq();
  if (!body.childNodes.length) body.textContent = isMine ? '(pending edit)' : '(empty)';
  wrap.append(body);
  return wrap;
}

function renderConflictCard(cardEl, onKeepMine, onKeepTheirs, onLoadBoth) {
  clearChildren(cardEl);
  const box = el('div', 'conflict-compare hidden');
  cardEl.append(el('div', 'conflict-card-head',
    el('span', null, 'Conflict detected — another session saved changes first.'),
    el('div', 'conflict-card-actions',
      btn('btn-accent btn-xs', 'Keep mine', { onClick: onKeepMine }),
      btn('btn-xs', 'Keep theirs', { onClick: onKeepTheirs }),
      btn('btn-ghost btn-xs', 'Open both', { onClick: async () => {
        clearChildren(box);
        const pair = await onLoadBoth();
        if (!pair) return;
        box.append(
          renderTokenDiffPane('Your draft', pair.mine, pair.theirs, true),
          renderTokenDiffPane('Latest saved', pair.theirs, pair.mine, false)
        );
        box.classList.remove('hidden');
      } }))), box);
  cardEl.classList.remove('hidden');
}

function showEditorConflictCard(conflictCard, batch, opts) {
  if (!conflictCard) { opts.showReloadBanner('Page changed elsewhere.'); return []; }
  renderConflictCard(conflictCard,
    async () => {
      try {
        const snap = await get(opts.snapUrl()), ver = new Map((snap?.blocks || []).map((b) => [b.id, b.version || 1]));
        if (typeof snap?.page_version === 'number') opts.setPageVersion(snap.page_version);
        const retry = opts.getBatch().map(({ lease_id: _, ...o }) => ({ ...o, op_id: uuidv7(), ...(o.block_id && ver.has(o.block_id) ? { block_version: ver.get(o.block_id) } : {}) }));
        opts.hideConflictCard();
        opts.retryOps(retry);
      } catch { opts.showToast('Unable to retry edit'); }
    },
    async () => {
      opts.hideConflictCard(); opts.clearOps();
      try { await opts.applySnapshot(await get(opts.snapUrl()), false); opts.hideStatusBanner(); } catch { opts.reload(); }
    },
    async () => {
      try {
        const cur = opts.getBatch(), snap = await get(opts.snapUrl()), ids = new Set(cur.map((o) => o.block_id).filter(Boolean));
        return {
          mine: cur.map((o) => spansPlainText(o.text) || o.patch?.code || o.op).join('\n'),
          theirs: (snap?.blocks || []).filter((b) => !ids.size || ids.has(b.id)).map((b) => spansPlainText(b.props?.text) || b.props?.code || '').join('\n'),
        };
      } catch { opts.showToast('Unable to load comparison'); return null; }
    }
  );
  return batch;
}

export default { showEditorConflictCard };
