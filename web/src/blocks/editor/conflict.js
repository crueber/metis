import { get, uuidv7 } from '../../js/api.js';
import { btn, clearChildren, el } from '../../js/dom.js';
import { spansPlainText } from '../../js/spans.js';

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
          el('div', 'conflict-pane', el('div', 'conflict-pane-title', 'Your draft'), el('div', null, pair.mine || '(pending edit)')),
          el('div', 'conflict-pane', el('div', 'conflict-pane-title', 'Latest saved'), el('div', null, pair.theirs || '(empty)'))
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
