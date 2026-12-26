// Lazy editor popovers, slash commands, @mentions (people/pages/dates), color picker, convert menu, and block menu actions.
import { get, post, scopeUrl, uuidv7 } from '../../js/api.js';
import { getManifest, loadBlock, resolveBlockDefault } from '../../js/block-registry.js';
import { CALLOUT_ICONS, calloutIconSvg, isListType, ownContent, readListPropsFromDOM, rebuildListBlockDOM, syncBlockVisualAttrs } from '../../js/core-blocks.js';
import { $, $$, aria, ask, clearChildren, copyText, el, emit, enc, focusElement, hit } from '../../js/dom.js';
import { adjacentSurvivingBlocks, createBlockDOM, decorateColumnResizers, focusAfterBlockDelete, isContainerBlock, mountBlockDOM, mountInlineDatabase, nextBlockSibling, prevBlockSibling, refreshTOCs } from '../../js/editor-blocks.js';
import { COLOR_LIST, getCaretOffset, readSpansFromDOM, renderSpansToElement, setCaretOffset, sliceSpans, spansLength, spansPlainText, splitSpansAt } from '../../js/spans.js';

const TONE_ICONS = { neutral: 'note', info: 'info', warning: 'warning', success: 'check', danger: 'alert', accent: 'tip' };

const isIME = (e) => !!(e.isComposing || e.keyCode === 229);
const CONTAINER_TYPES = new Set(['toggle', 'callout', 'blockquote', 'bullet_list', 'numbered_list', 'todo', 'column']);
const COLORABLE_TYPES = new Set(['paragraph', 'heading', 'callout', 'toggle', 'blockquote']);
const CONVERTIBLE_TYPES = new Set(['paragraph', 'heading', 'bullet_list', 'numbered_list', 'todo', 'callout', 'toggle', 'blockquote', 'code']);
const TEXT_TYPES = new Set(['paragraph', 'heading', 'toggle', 'blockquote', 'callout', 'code', 'todo', 'bullet_list', 'numbered_list']);
const COL_PRESETS = [[50, 50], [33, 66], [66, 33], [25, 75], [75, 25]];

const CONVERT_TARGETS = [
  ['Text', 'paragraph', {}],
  ['Heading 1', 'heading', { level: 1, toggleable: false }],
  ['Heading 2', 'heading', { level: 2, toggleable: false }],
  ['Heading 3', 'heading', { level: 3, toggleable: false }],
  ['Toggle Heading 1', 'heading', { level: 1, toggleable: true, open: true }],
  ['Toggle Heading 2', 'heading', { level: 2, toggleable: true, open: true }],
  ['Toggle Heading 3', 'heading', { level: 3, toggleable: true, open: true }],
  ['Bulleted list', 'bullet_list', {}],
  ['Numbered list', 'numbered_list', {}],
  ['To-do list', 'todo', {}],
  ['Toggle', 'toggle', { open: true }],
  ['Quote', 'blockquote', {}],
  ['Callout', 'callout', { icon: '', tone: 'neutral' }],
  ['Code', 'code', { language: 'text' }],
];

const mentionCache = new Map();
let mentionTimer = null;
let mentionSeq = 0;

export const cancelMentionSearch = () => {
  clearTimeout(mentionTimer);
  mentionTimer = null;
  mentionSeq += 1;
};

const isoLocalDate = (offsetDays = 0) => {
  const d = new Date();
  d.setDate(d.getDate() + offsetDays);
  const y = d.getFullYear(), m = String(d.getMonth() + 1).padStart(2, '0'), day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
};

export function positionPopover(pop, anchor, preferUp = false) {
  if (!pop || !anchor) return;
  const pR = (pop.offsetParent || document.body).getBoundingClientRect();
  const aR = anchor.getBoundingClientRect ? anchor.getBoundingClientRect() : anchor;
  const h = Math.min(pop.offsetHeight || 220, Math.max(160, window.innerHeight - 64)), below = window.innerHeight - aR.bottom;
  const flip = (preferUp && aR.top > h + 12) || (below < h + 12 && aR.top > below);
  const top = flip ? aR.top - pR.top - h - 4 : aR.bottom - pR.top + 4;
  pop.style.top = `${Math.max(48 - pR.top, Math.min(window.innerHeight - h - 8 - pR.top, top))}px`;
  pop.style.left = `${Math.max(0, Math.min(Math.max(0, pR.width - (pop.offsetWidth || 220)), aR.left - pR.left))}px`;
}

export function showPickerPopover(popover, anchor, items, render, onPick, up = false) {
  if (!popover) return;
  popover.setAttribute('role', 'listbox');
  clearChildren(popover);
  for (const it of items) {
    popover.append(el('button', { className: 'slash-item', role: 'option', type: 'button', onClick: () => { popover.hidden = true; onPick(it); } }, ...render(it)));
  }
  popover.hidden = false;
  positionPopover(popover, anchor, up);
}

export function pickCalloutIconDOM(popover, bEl, anchor, onPatch) {
  const id = bEl?.dataset?.blockId, aside = bEl && $('.doc-callout', bEl), wrap = aside && $('.callout-icon', aside);
  if (id && aside && wrap) {
    showPickerPopover(popover, anchor || wrap, CALLOUT_ICONS, (ic) => [el('span', 'slash-item-left', calloutIconSvg(ic), ic)], (ic) => {
      aside.dataset.calloutIcon = ic;
      clearChildren(wrap);
      wrap.append(calloutIconSvg(ic));
      onPatch(id, { icon: ic });
    });
  }
}

export function cycleCalloutToneDOM(bEl, mod, onPatch) {
  const tones = 'neutral,info,warning,success,danger,accent'.split(',');
  const prevTone = mod?.props?.tone || 'neutral';
  const nextTone = tones[(tones.indexOf(prevTone) + 1) % tones.length];
  const prevIcon = mod?.props?.icon || '';
  const swapIcon = !prevIcon || prevIcon === TONE_ICONS[prevTone] || (prevTone !== 'info' && prevIcon === 'info');
  const nextIcon = swapIcon ? TONE_ICONS[nextTone] : prevIcon;
  const aside = $('.doc-callout', bEl);
  if (aside && mod) {
    aside.className = `doc-callout tone-${nextTone}`;
    const wrap = $('.callout-icon', aside);
    if (swapIcon && wrap) {
      aside.dataset.calloutIcon = nextIcon;
      clearChildren(wrap);
      wrap.append(calloutIconSvg(nextIcon));
    }
    onPatch(bEl.dataset.blockId, swapIcon ? { tone: nextTone, icon: nextIcon } : { tone: nextTone });
  }
}

export function cycleCodeLangDOM(langEl, bEl, mod, onPatch) {
  const langs = 'go,js,ts,sql,python,bash,json,html,css,text'.split(',');
  if (!bEl || !mod) return;
  const next = langs[(langs.indexOf((mod.props?.language || 'text').toLowerCase()) + 1) % langs.length];
  langEl.textContent = next;
  onPatch(bEl.dataset.blockId, { language: next });
}

export function filterSlashItems(pop, query, targetBlockEl) {
  if (!pop) return 0;
  const q = (query || '').trim().toLowerCase(), groups = new Set(), visible = [];
  let bestIdx = 0, bestRank = 99;
  for (const it of $$('.slash-item', pop)) {
    const label = (it.dataset.label || '').toLowerCase(), group = (it.dataset.group || '').toLowerCase(), aliases = (it.dataset.aliases || '').toLowerCase();
    const show = !q || `${label} ${group} ${aliases} ${(it.textContent || '').toLowerCase()}`.includes(q);
    it.hidden = !show; it.classList.remove('active'); aria(it, 'selected', false);
    if (!show) continue;
    const aliasList = aliases.split(/\s+/);
    const rank = !q ? 0
      : label === q ? 0
      : (label.startsWith(q) || aliasList.includes(q)) ? 1
      : label.includes(q) ? 2
      : aliasList.some((t) => t.startsWith(q)) ? 3
      : group.startsWith(q) ? 4
      : 5;
    if (rank < bestRank) { bestRank = rank; bestIdx = visible.length; }
    visible.push(it);
    if (it.dataset.group) groups.add(it.dataset.group);
  }
  for (const h of $$('.slash-header[data-slash-group]', pop)) h.hidden = !groups.has(h.dataset.slashGroup);
  $('#slash-empty', pop)?.classList.toggle('hidden', visible.length > 0);
  const best = visible[bestIdx];
  if (best) { best.classList.add('active'); aria(best, 'selected', true); }
  const ed = targetBlockEl ? $('.block-editable', targetBlockEl) : null;
  if (ed) best ? aria(ed, 'activedescendant', best.id) : ed.removeAttribute('aria-activedescendant');
  return bestIdx;
}

function readLiveSlashMatch(ed) {
  if (!ed || document.activeElement !== ed) return null;
  const caret = getCaretOffset(ed).anchor;
  const before = splitSpansAt(readSpansFromDOM(ed), caret)[0].map((s) => (s.t === 'mention' || s.t === 'math' ? '\uFFFC' : (s.v || ''))).join('');
  const m = /(?:^|\s)\/([^\s]*)$/.exec(before);
  if (!m) return null;
  return { query: m[1], startOff: m.index + (m[0].startsWith('/') ? 0 : 1), endOff: caret };
}

export function syncOpenSlash(pop, bEl, ed, trigger, onReady) {
  if (!pop) return -1;
  if (bEl) {
    const m = readLiveSlashMatch(ed);
    if (!m) return -1;
    pop.hidden = false;
    aria(trigger, 'expanded', true);
    const idx = filterSlashItems(pop, m.query, bEl);
    positionPopover(pop, bEl, false);
    onReady?.(idx, m.startOff, m.endOff);
    return idx;
  }
  pop.hidden = false;
  aria(trigger, 'expanded', true);
  const idx = filterSlashItems(pop, '', null);
  positionPopover(pop, trigger, true);
  focusElement($('.slash-item.active', pop));
  onReady?.(idx, 0, 0);
  return idx;
}

export function pendingSlashEnter(pop, bEl, ed, trigger, onRun) {
  const m = bEl ? readLiveSlashMatch(ed) : null;
  if (bEl && !m) return false;
  const idx = syncOpenSlash(pop, bEl, ed, trigger);
  if (idx < 0) return false;
  const it = $$('.slash-item', pop).filter((i) => !i.hidden)[idx];
  if (!it) return false;
  onRun(it.dataset.insert, m ? m.startOff : 0, m ? m.endOff : 0);
  return true;
}

export function stripSlashQueryDOM(tEl, startOff, blockMap, syncEmpty, queueOp, activeEd = null, endOff = null) {
  const actEd = document.activeElement?.closest?.('.block-editable');
  const ed = tEl && (activeEd?.closest?.('[data-block-id]') === tEl ? activeEd : (actEd?.closest('[data-block-id]') === tEl ? actEd : $('.block-editable', ownContent(tEl))));
  if (!ed) return false;
  const cur = document.activeElement === ed ? getCaretOffset(ed).anchor : (endOff ?? spansLength(readSpansFromDOM(ed)));
  const [left, , right] = sliceSpans(readSpansFromDOM(ed), startOff, Math.max(startOff, cur));
  const cleaned = [...left, ...right];
  renderSpansToElement(ed, cleaned);
  setCaretOffset(ed, startOff);
  const id = tEl.dataset.blockId, mod = blockMap.get(id);
  if (mod) {
    if (isListType(mod.type)) {
      mod.props = readListPropsFromDOM(tEl, mod.type, mod.props);
      queueOp({ op: 'update_props', block_id: id, patch: mod.props });
    } else {
      mod.props = { ...mod.props, text: cleaned };
      if (spansLength(cleaned) > 0 || syncEmpty) queueOp({ op: 'update_text', block_id: id, text: cleaned });
    }
  }
  return spansLength(cleaned) === 0;
}

export function stepPopoverKeydown(e, popover, activeIdx, onIdx, onSelect, onClose, ed) {
  if (!popover || popover.hidden || isIME(e)) return false;
  const items = $$('.slash-item', popover).filter((i) => !i.hidden);
  const inPop = popover.contains(document.activeElement), cur = inPop ? Math.max(0, items.indexOf(document.activeElement)) : activeIdx;
  const k = e.key, isUD = k === 'ArrowDown' || k === 'ArrowUp', isHE = (!ed || inPop) && (k === 'Home' || k === 'End');
  if (isUD || isHE) {
    e.preventDefault();
    if (items.length) {
      const next = isHE ? (k === 'Home' ? 0 : items.length - 1) : (cur + (k === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      onIdx(next);
      items.forEach((it, i) => { it.classList.toggle('active', i === next); aria(it, 'selected', i === next); });
      items[next].scrollIntoView({ block: 'nearest' });
      if (!ed || inPop) focusElement(items[next]);
      else if (items[next].id) aria(ed, 'activedescendant', items[next].id);
    }
    return true;
  }
  if (k === 'Enter' && items[cur]) { e.preventDefault(); onSelect(items[cur]); return true; }
  if (k === 'Escape') { e.preventDefault(); onClose(true); return true; }
  return false;
}

export function commitMentionDOM(itemBtn, bEl, startOff, onSync) {
  const act = document.activeElement?.closest?.('.block-editable');
  const ed = bEl && (act && bEl.contains(act) ? act : $('.block-editable', ownContent(bEl)));
  if (!itemBtn || !bEl || !ed) return;
  const { anchor } = getCaretOffset(ed);
  const [left, , right] = sliceSpans(readSpansFromDOM(ed), startOff, Math.max(anchor, startOff));
  const kind = itemBtn.dataset.mentionKind || 'user';
  let mentionSpan;
  if (kind === 'page') {
    const href = itemBtn.dataset.mentionHref || '';
    mentionSpan = { t: 'mention', k: 'page', id: itemBtn.dataset.mentionId || '', ...(href ? { href } : {}), v: (itemBtn.dataset.mentionName || 'Page').slice(0, 80) };
  } else if (kind === 'date') {
    mentionSpan = { t: 'mention', k: 'date', v: (itemBtn.dataset.mentionDate || itemBtn.dataset.mentionName || isoLocalDate(0)).slice(0, 40) };
  } else {
    mentionSpan = { t: 'mention', id: itemBtn.dataset.mentionId || '', v: (itemBtn.dataset.mentionName || '@user').slice(0, 80) };
  }
  renderSpansToElement(ed, [...left, mentionSpan, { t: 'text', v: ' ' }, ...right]);
  focusElement(ed);
  setCaretOffset(ed, startOff + 2);
  onSync(bEl, true);
}

function cacheMentionFetch(key, fetcher) {
  if (!mentionCache.has(key)) {
    if (mentionCache.size >= 50) mentionCache.delete(mentionCache.keys().next().value);
    const p = fetcher().catch((e) => { mentionCache.delete(key); throw e; });
    mentionCache.set(key, p);
  }
  return mentionCache.get(key);
}

export async function filterMentionPopover(mentionPopover, blockEl, workspaceId, query = '', workspaceSlug = '') {
  if (!mentionPopover || !blockEl) return 0;
  clearTimeout(mentionTimer);
  const seq = ++mentionSeq;
  const q = String(query || '').trim().toLowerCase(), ws = workspaceId || '_';
  const matchLocal = (items, keys) => !q ? items : items.filter((it) => keys.some((k) => String(it?.[k] || '').toLowerCase().includes(q)));
  const renderList = (people, pages) => {
    const dates = [
      ['Today', isoLocalDate(0)],
      ['Tomorrow', isoLocalDate(1)],
      ['Yesterday', isoLocalDate(-1)],
    ].filter(([lbl, iso]) => !q || lbl.toLowerCase().includes(q) || iso.includes(q));
    if (/^\d{4}-\d{2}-\d{2}$/.test(q) && !dates.some(([, iso]) => iso === q)) dates.unshift([q, q]);

    mentionPopover.setAttribute('role', 'listbox');
    mentionPopover.setAttribute('aria-label', 'Mention a person, page, or date');
    clearChildren(mentionPopover);
    mentionPopover.hidden = false;
    positionPopover(mentionPopover, blockEl, false);

    let idx = 0;
    const addOpt = (label, dataset, meta = '') => {
      const active = idx === 0;
      mentionPopover.append(el('button', {
        className: `slash-item${active ? ' active' : ''}`,
        id: `mention-opt-${idx++}`,
        role: 'option',
        'aria-selected': active ? 'true' : 'false',
        type: 'button',
        dataset,
      }, el('span', 'slash-item-left', label), meta ? el('span', 'kbd', meta) : null));
    };
    if (people.length) {
      mentionPopover.append(el('div', 'slash-header', 'People'));
      for (const it of people.slice(0, 8)) {
        const name = it.name || it.title || 'Member';
        addOpt(`@${name}`, { mentionKind: 'user', mentionId: it.user_id || it.id || '', mentionName: `@${name}` });
      }
    }
    if (pages.length) {
      mentionPopover.append(el('div', 'slash-header', 'Pages'));
      for (const pg of pages.slice(0, 8)) {
        const pid = pg.page_id || pg.id || '', title = pg.title || 'Untitled';
        const href = pg.href || (workspaceSlug && pid ? `/w/${enc(workspaceSlug)}/p/${enc(pid)}` : '');
        addOpt(title, { mentionKind: 'page', mentionId: pid, mentionName: title, mentionHref: href }, 'Page');
      }
    }
    if (dates.length) {
      mentionPopover.append(el('div', 'slash-header', 'Dates'));
      for (const [lbl, iso] of dates) {
        addOpt(lbl, { mentionKind: 'date', mentionId: '', mentionDate: iso, mentionName: iso }, iso);
      }
    }
    if (!idx) mentionPopover.append(el('div', 'nav-empty', 'No matching mentions'));
  };

  const initPeopleP = cacheMentionFetch(`u:${ws}:`, () => get(`/api/v1/search?type=person&limit=10&workspace_id=${enc(workspaceId || '')}`).then((r) => r?.results || []));
  const initPagesP = cacheMentionFetch(`p:${ws}:`, () => get(`/api/v1/pages?workspace_id=${enc(workspaceId || '')}&limit=20`).then((r) => r?.results || r?.pages || []));

  if (!q) {
    const [pRes, pgRes] = await Promise.allSettled([initPeopleP, initPagesP]);
    if (seq !== mentionSeq) return 0;
    renderList(pRes.status === 'fulfilled' ? pRes.value : [], pgRes.status === 'fulfilled' ? pgRes.value : []);
    return 0;
  }

  const [ipRes, ipgRes] = await Promise.allSettled([initPeopleP, initPagesP]);
  if (seq !== mentionSeq) return 0;
  const initPeople = ipRes.status === 'fulfilled' ? ipRes.value : [];
  const initPages = ipgRes.status === 'fulfilled' ? ipgRes.value : [];
  const localPeople = matchLocal(initPeople, ['name', 'title']);
  const localPages = matchLocal(initPages, ['title']);
  renderList(localPeople, localPages);

  const needRemotePeople = initPeople.length >= 10 && !mentionCache.has(`u:${ws}:${q}`);
  const needRemotePages = !mentionCache.has(`p:${ws}:${q}`);
  if (mentionCache.has(`u:${ws}:${q}`) || mentionCache.has(`p:${ws}:${q}`)) {
    const [rp, rpg] = await Promise.allSettled([
      initPeople.length < 10 ? Promise.resolve(localPeople) : cacheMentionFetch(`u:${ws}:${q}`, () => get(`/api/v1/search?type=person&limit=10&workspace_id=${enc(workspaceId || '')}&q=${enc(q)}`).then((r) => r?.results || [])),
      cacheMentionFetch(`p:${ws}:${q}`, () => get(`/api/v1/search?title_only=1&q=${enc(q)}&limit=8&workspace_id=${enc(workspaceId || '')}`).then((r) => r?.results || [])),
    ]);
    if (seq !== mentionSeq) return 0;
    renderList(rp.status === 'fulfilled' ? rp.value : localPeople, rpg.status === 'fulfilled' ? rpg.value : localPages);
    return 0;
  }
  if (needRemotePeople || needRemotePages) {
    mentionTimer = setTimeout(async () => {
      if (seq !== mentionSeq) return;
      const [rp, rpg] = await Promise.allSettled([
        needRemotePeople ? cacheMentionFetch(`u:${ws}:${q}`, () => get(`/api/v1/search?type=person&limit=10&workspace_id=${enc(workspaceId || '')}&q=${enc(q)}`).then((r) => r?.results || [])) : Promise.resolve(localPeople),
        needRemotePages ? cacheMentionFetch(`p:${ws}:${q}`, () => get(`/api/v1/search?title_only=1&q=${enc(q)}&limit=8&workspace_id=${enc(workspaceId || '')}`).then((r) => r?.results || [])) : Promise.resolve(localPages),
      ]);
      if (seq !== mentionSeq || mentionPopover.hidden) return;
      renderList(rp.status === 'fulfilled' ? rp.value : localPeople, rpg.status === 'fulfilled' ? rpg.value : localPages);
    }, 140);
  }
  return 0;
}

export function openLinkPopover(pop, info) {
  if (!pop || !info) return;
  const inp = $('#link-url-input', pop), r = info.rect;
  pop.hidden = false;
  if (r && (r.width || r.height)) { pop.style.top = `${Math.max(8, r.top - 40)}px`; pop.style.left = `${Math.max(8, Math.min(window.innerWidth - 310, r.left))}px`; }
  $('#link-remove-btn', pop)?.classList.toggle('hidden', !info.currentHref);
  if (inp) { inp.value = info.currentHref || 'https://'; focusElement(inp); inp.select(); }
}

export function bindLinkPageSearch(linkPopover, bootstrap) {
  if (!linkPopover || linkPopover._boundSearch) return;
  linkPopover._boundSearch = true;
  let timer = null;
  $('#link-url-input', linkPopover)?.addEventListener('input', (e) => {
    const q = (e.target.value || '').trim(), box = $('#link-page-results', linkPopover);
    if (!box) return;
    clearTimeout(timer);
    if (!q || /^(https?:|mailto:|\/)/i.test(q)) { box.classList.add('hidden'); return; }
    timer = setTimeout(async () => {
      try {
        const res = await get(`/api/v1/search?q=${enc(q)}&limit=5&workspace_id=${enc(bootstrap.workspace_id || '')}`);
        clearChildren(box);
        for (const h of res?.results || []) {
          box.append(el('button', { className: 'fp-opt', type: 'button', role: 'option', dataset: { linkPageHref: scopeUrl(h.href || `/w/${bootstrap.workspace_slug}/p/${h.page_id}`) } },
            el('span', 'fp-opt-title', h.title || 'Untitled'),
            h.container_name ? el('span', 'fp-opt-meta', h.container_name) : null));
        }
        box.classList.toggle('hidden', !box.children.length);
      } catch {}
    }, 180);
  });
}

export function openColorPicker(popover, anchor, onPick, preferUp = false) {
  if (!popover || !anchor) return;
  popover.setAttribute('role', 'dialog');
  popover.setAttribute('aria-label', 'Text and highlight color');
  clearChildren(popover);
  const mkGrid = (lbl, field, prefix) => {
    const grid = el('div', 'color-picker-grid');
    for (const c of ['', ...COLOR_LIST]) {
      const name = c ? c[0].toUpperCase() + c.slice(1) : 'Default';
      grid.append(el('button', {
        className: `color-swatch-btn${c ? ` ${prefix}-${c}` : ''}`,
        type: 'button',
        'aria-label': `${lbl}: ${name}`,
        textContent: c ? name : 'Clear',
        onClick: (e) => {
          e.stopPropagation();
          popover.hidden = true;
          popover.setAttribute('role', 'listbox');
          onPick({ [field]: c });
        },
      }));
    }
    return [el('div', 'color-picker-lbl', lbl), grid];
  };
  popover.append(el('div', 'color-picker-wrap', ...mkGrid('Text color', 'c', 'txt'), ...mkGrid('Highlight', 'bg', 'bg')));
  popover.hidden = false;
  positionPopover(popover, anchor, preferUp);
  focusElement($('button', popover));
}

export function openConvertPicker(popover, bEl, onConvert) {
  if (!popover || !bEl) return;
  showPickerPopover(popover, bEl, CONVERT_TARGETS, ([lbl]) => [el('span', 'slash-item-left', lbl)], ([, type, props]) => onConvert(bEl, type, props));
}

export function openBlockMenu(menu, trigger, blockEl = null, mod = null) {
  if (!menu || !trigger) return;
  const bEl = blockEl || trigger.closest('[data-block-id]'), bt = bEl?.dataset?.blockType || '';
  const isCallout = bt === 'callout';
  const isContainer = CONTAINER_TYPES.has(bt) || (bt === 'heading' && (!!mod?.props?.toggleable || !!bEl?.hasAttribute('data-open')));
  const vis = {
    'cycle-tone': isCallout,
    'cycle-icon': isCallout,
    'add-child': isContainer,
    convert: CONVERTIBLE_TYPES.has(bt),
    color: COLORABLE_TYPES.has(bt),
  };
  for (const [act, show] of Object.entries(vis)) {
    const b = $(`[data-baction="${act}"]`, menu);
    if (b) b.hidden = !show;
  }
  menu._trig = trigger;
  menu.hidden = false;
  positionPopover(menu, trigger);
  focusElement($('[role="menuitem"]:not([hidden])', menu));
}

export function closeBlockMenu(menu, restore = true) {
  if (!menu || menu.hidden) return;
  menu.hidden = true;
  if (restore === true || (restore?.target && menu.contains(document.activeElement) && !hit(restore, 'a,button,input,select,textarea,[tabindex],[contenteditable]'))) {
    focusElement(menu._trig);
  }
}

export function handleBlockMenuKeydown(e, menu) {
  if (!menu || menu.hidden || !menu.contains(e.target) || isIME(e)) return false;
  const items = $$('[role="menuitem"]:not([hidden])', menu), idx = items.indexOf(e.target);
  if (e.key === 'ArrowDown' || e.key === 'ArrowRight' || e.key === 'ArrowUp' || e.key === 'ArrowLeft') {
    e.preventDefault();
    const step = (e.key === 'ArrowDown' || e.key === 'ArrowRight') ? 1 : -1;
    if (items.length) focusElement(items[(idx + step + items.length) % items.length]);
    return true;
  }
  if (e.key === 'Escape') { e.preventDefault(); closeBlockMenu(menu, true); return true; }
  return false;
}

export async function handleSlashSelect(kind, ctx) {
  const { tEl, targetId, wasEmpty, afterId, canReplace } = ctx;
  const isMedia = kind === 'image' || kind === 'file';
  if (isMedia) { ctx.openMediaPicker(kind, afterId, canReplace ? targetId : null); return; }
  if (kind === 'subpage') {
    if (canReplace && tEl) ctx.removeEmptyTriggerBlock(tEl);
    else if (tEl && !isListType(tEl.dataset.blockType)) ctx.syncBlockNow(tEl);
    try {
      const [res] = await Promise.all([post('/api/v1/pages', { workspace_id: ctx.workspaceId, parent_page_id: ctx.pageId, title: 'Untitled' }), ctx.flushBeforeNav()]);
      const nid = res?.page?.id || res?.id;
      if (nid && ctx.workspaceSlug) location.assign(scopeUrl(`/w/${enc(ctx.workspaceSlug)}/p/${enc(nid)}`));
    } catch (err) { ctx.fail(err); }
    return;
  }
  if (kind === 'embed-db') {
    try {
      const list = (await get(`/api/v1/collections?workspace_id=${enc(ctx.workspaceId || '')}`))?.collections || [];
      if (!list.length) { ctx.toast('No existing databases to embed'); return; }
      showPickerPopover(ctx.mentionPopover, tEl || ctx.slashTrigger, list, (c) => [c.name || 'Database'], (c) => ctx.insertDb(c.id, c.default_view_id || '', tEl, afterId, canReplace), !tEl);
    } catch (err) { ctx.fail(err); }
    return;
  }
  if (kind === 'database') {
    try {
      const res = await post('/api/v1/pages', { workspace_id: ctx.workspaceId, title: 'Untitled Database', kind: 'collection', template: 'blank' });
      const collId = res?.collection?.id || res?.collection_id;
      if (!collId) throw new Error('missing collection');
      const dom = await ctx.insertDb(collId, res?.collection?.default_view_id || '', tEl, afterId, canReplace);
      if (dom) focusElement($('[data-db-add-row], .db-cell-editable', dom));
    } catch (err) { ctx.fail(err); }
    return;
  }
  if (kind === '2col' || kind === '3col' || kind === '4col') {
    ctx.insertColumnLayout(Number(kind[0]), afterId, canReplace ? tEl : null);
    return;
  }
  if (kind === 'equation') {
    const dom = ctx.insertNewBlock('equation', canReplace ? ctx.removeEmptyTriggerBlock(tEl) : afterId, { expression: '' }, { silent: true });
    if (dom) ctx.openEquation(dom);
    return;
  }
  if (kind === 'toc') {
    ctx.insertNewBlock('toc', canReplace ? ctx.removeEmptyTriggerBlock(tEl) : afterId, {}, { silent: true });
    ctx.refreshTOCs();
    return;
  }
  if (kind === 'bookmark') {
    const raw = await ask('Enter bookmark URL (https://...)', 'https://');
    const url = String(raw || '').trim();
    if (!url || url === 'https://') return;
    if (!/^https?:\/\//i.test(url)) { ctx.toast('Bookmark URL must start with https:// or http://'); return; }
    let meta = { url, title: url, description: '', site_name: '' };
    try {
      const res = await post('/api/v1/bookmarks/unfurl', { url });
      meta = { url: res?.url || url, title: res?.title || url, description: res?.description || '', site_name: res?.site_name || '' };
    } catch {}
    ctx.insertNewBlock('bookmark', canReplace ? ctx.removeEmptyTriggerBlock(tEl) : afterId, meta, { silent: true });
    return;
  }
  const man = getManifest(kind);
  if (man) {
    const def = await loadBlock(man.type);
    ctx.insertNewBlock(man.type, canReplace ? ctx.removeEmptyTriggerBlock(tEl) : afterId, def?.defaultProps?.() || {});
    return;
  }
  const spec = kind !== 'table' && kind !== 'divider' && resolveBlockDefault(kind);
  if (tEl && wasEmpty && tEl.dataset.blockType === 'paragraph' && spec) ctx.convertBlock(tEl, spec.type, spec.props);
  else if ((kind === 'table' || kind === 'divider') && canReplace) ctx.insertNewBlock(kind, ctx.removeEmptyTriggerBlock(tEl));
  else ctx.insertNewBlock(kind, afterId);
}

export async function runSlashSelect(kind, opts) {
  const { targetId, slashStartOffset, slashEndOffset, slashEd, closeSlashMenu, blockMap, blockElById, queueOp, resolveAfterId, root, pageId, insertNewBlock, removeEmptyTriggerBlock, setPendingMedia } = opts;
  const tEl = targetId ? blockElById(targetId) : null;
  const wasEmpty = tEl ? stripSlashQueryDOM(tEl, slashStartOffset, blockMap, kind === 'image' || kind === 'file', queueOp, slashEd, slashEndOffset) : false;
  closeSlashMenu();
  const afterId = resolveAfterId(targetId || null);
  const canReplace = wasEmpty && tEl?.dataset?.blockType === 'paragraph' && Number(tEl.dataset.depth || 0) === 0;
  await handleSlashSelect(kind, {
    ...opts, tEl, wasEmpty, afterId, canReplace,
    syncBlockNow: (elN) => queueOp({ op: 'update_text', block_id: elN.dataset.blockId, text: blockMap.get(elN.dataset.blockId)?.props?.text || [] }),
    openMediaPicker: (type, aId, rId) => { setPendingMedia({ type, afterId: aId, replaceId: rId }); const inp = $(type === 'image' ? '#editor-image-input' : '#editor-file-input', root); if (inp) { inp.value = ''; inp.click(); } },
    insertDb: async (cid, vid, elN, aId, canR) => { const dom = insertNewBlock('database', canR ? removeEmptyTriggerBlock(elN) : aId, { collection_id: cid, view_id: vid }); if (dom) await mountInlineDatabase($('.block-content', dom), cid, vid, pageId); return dom; },
    refreshTOCs: () => refreshTOCs(opts.container),
  });
}

export async function loadMorePageBlocks(btnEl, pageId, blockMap, blocksContainer, canEdit, onMountPlugin) {
  btnEl.disabled = true;
  try {
    const snap = await get(`/api/v1/pages/${enc(pageId)}/snapshot?limit=200&offset=${blockMap.size}`);
    for (const b of snap?.blocks || []) {
      if (!b?.id || blockMap.has(b.id)) continue;
      const props = b.props || {};
      blockMap.set(b.id, { ...b, props });
      const dom = createBlockDOM(b.id, b.type, props, b.depth || 0, canEdit);
      mountBlockDOM(blocksContainer, dom, b.parent_id || null, null);
      if ($('.doc-plugin', ownContent(dom))) onMountPlugin?.(dom, b.type, props);
    }
    decorateColumnResizers(blocksContainer, canEdit);
    refreshTOCs(blocksContainer);
    if (!snap?.has_more) btnEl.parentElement?.remove();
    return true;
  } catch { return false; }
  finally { btnEl.disabled = false; }
}

export async function handleBlockAction(act, targetId, ctx) {
  const target = ctx.blockElById(targetId);
  closeBlockMenu(ctx.blockMenu, act === 'copy-link' || act === 'cycle-tone');
  if (!target) return;
  if (act === 'comment') emit('metis:open-comments', { blockId: targetId });
  else if (act === 'cycle-tone' && target.dataset.blockType === 'callout') cycleCalloutToneDOM(target, ctx.blockMap.get(targetId), ctx.patchBlock);
  else if (act === 'cycle-icon' && target.dataset.blockType === 'callout') pickCalloutIconDOM(ctx.mentionPopover, target, undefined, ctx.patchBlock);
  else if (act === 'add-child') ctx.insertChildParagraph(target);
  else if (act === 'convert') openConvertPicker(ctx.mentionPopover, target, (bEl, type, props) => ctx.convertBlock(bEl, type, props));
  else if (act === 'color') {
    openColorPicker(ctx.mentionPopover, target, (patch) => {
      const mapped = {};
      if ('c' in patch) mapped.color = patch.c;
      if ('bg' in patch) mapped.bg = patch.bg;
      const mod = ctx.blockMap.get(targetId);
      const before = {};
      for (const k of Object.keys(mapped)) before[k] = mod?.props?.[k] || '';
      ctx.pushUndo({ kind: 'props', blockId: targetId, before, after: mapped });
      ctx.patchBlock(targetId, mapped);
      syncBlockVisualAttrs(target, ctx.blockMap.get(targetId)?.props || mapped, target.dataset.blockType);
    });
  } else if (act === 'move-up' || act === 'move-down') ctx.moveBlockSibling(target, act === 'move-up' ? -1 : 1);
  else if (act === 'duplicate') { const mod = ctx.blockMap.get(targetId); if (mod) ctx.insertNewBlock(mod.type, targetId, JSON.parse(JSON.stringify(mod.props || {}))); }
  else if (act === 'copy-link') copyText(`${location.origin}${location.pathname}#b-${targetId}`).then((ok) => ok && ctx.toast('Block link copied'));
  else if (act === 'delete') {
    if (target.dataset.blockType === 'column') { await deleteColumnWithRebalance(target, ctx); return; }
    ctx.deleteBlockAndFocus(target); ctx.announce('Block deleted');
  }
}

function bumpSubtreeDepth(blk, targetDepth, blockMap) {
  const prevD = Number(blk.dataset.depth || 0);
  const nextD = Math.min(4, targetDepth);
  const delta = nextD - prevD;
  blk.dataset.depth = nextD;
  const m = blockMap.get(blk.dataset.blockId);
  if (m) m.depth = nextD;
  for (const ch of $$('.block[data-block-id]', blk)) {
    const nd = Math.max(0, Math.min(4, Number(ch.dataset.depth || 0) + delta));
    ch.dataset.depth = nd;
    const cm = blockMap.get(ch.dataset.blockId);
    if (cm) cm.depth = nd;
  }
}

function snapshotSubtreeItems(rootEl, ctx, overrideLoc = null) {
  const out = [];
  const walk = (elNode, pId, aId) => {
    const id = elNode.dataset.blockId, mod = ctx.blockMap.get(id);
    const tp = elNode.dataset.blockType || mod?.type || 'paragraph';
    const dp = Number(elNode.dataset.depth ?? mod?.depth ?? 0);
    const props = JSON.parse(JSON.stringify(mod?.props || {}));
    out.push({ blockId: id, parentId: pId, afterId: aId, prepend: false, type: tp, depth: dp, props });
    let prevChId = null;
    for (const ch of $$(':scope > .block-body > .block-children > .block[data-block-id]', elNode)) {
      walk(ch, id, prevChId);
      prevChId = ch.dataset.blockId;
    }
  };
  const loc = overrideLoc || ctx.blockLoc(rootEl);
  walk(rootEl, loc.parentId, loc.afterId);
  return out;
}

function recreateSubtreeDOM(items, ctx, skipIds = null) {
  for (const it of items) {
    if (skipIds?.has(it.blockId)) continue;
    const dom = createBlockDOM(it.blockId, it.type, it.props, it.depth, ctx.canEdit);
    mountBlockDOM(ctx.container, dom, it.parentId, it.afterId || (it.prepend === false ? null : '__start__'));
    ctx.blockMap.set(it.blockId, { id: it.blockId, type: it.type, depth: it.depth, version: 1, props: it.props });
  }
}

async function deleteColumnWithRebalance(target, ctx) {
  const targetId = target.dataset.blockId;
  const listEl = target.parentElement?.closest('[data-block-type="column_list"]');
  if (!listEl) { ctx.deleteBlockAndFocus(target); return; }
  const cols = $$(':scope > .block-body > .block-children > .block[data-block-type="column"]', listEl);
  const kids = $$(':scope > .block-body > .block-children > .block[data-block-id]', target);
  const nonEmpty = kids.filter((k) => k.dataset.blockType !== 'paragraph' || (k.textContent || '').trim() !== '');
  if (nonEmpty.length > 0 && !(await ask(`Delete column and its ${nonEmpty.length} ${nonEmpty.length === 1 ? 'block' : 'blocks'}?`))) return;

  if (cols.length <= 2) {
    const survivor = cols.find((c) => c !== target);
    const listId = listEl.dataset.blockId;
    const listLoc = ctx.blockLoc(listEl);
    const listDepth = Number(listEl.dataset.depth || 0);
    const survivorId = survivor?.dataset?.blockId || '';
    const survivorKids = survivor ? $$(':scope > .block-body > .block-children > .block[data-block-id]', survivor) : [];
    const survivorKidIds = new Set(survivorKids.map((k) => k.dataset.blockId));
    const snapItems = snapshotSubtreeItems(listEl, ctx, listLoc);

    const promote = () => {
      const lEl = ctx.blockElById(listId);
      let curAfter = listLoc.afterId;
      for (const kId of survivorKidIds) {
        const k = ctx.blockElById(kId);
        if (!k) continue;
        if (lEl?.parentElement) lEl.parentElement.insertBefore(k, lEl);
        bumpSubtreeDepth(k, listDepth, ctx.blockMap);
        ctx.queueOp({ op: 'move', block_id: kId, parent_id: listLoc.parentId, after_id: curAfter, ...(curAfter ? {} : { prepend: true }) });
        curAfter = kId;
      }
      if (lEl) ctx.removeBlock(lEl, listId);
      const firstPromoted = survivorKids[0]?.dataset?.blockId && ctx.blockElById(survivorKids[0].dataset.blockId);
      if (firstPromoted) ctx.focusEditable(firstPromoted);
      ctx.announce('Column deleted');
    };

    const demote = () => {
      recreateSubtreeDOM(snapItems, ctx, survivorKidIds);
      ctx.queueOp({ op: 'restore', block_id: listId });
      let prevChId = null;
      for (const kId of survivorKidIds) {
        const k = ctx.blockElById(kId);
        if (!k || !survivorId) continue;
        mountBlockDOM(ctx.container, k, survivorId, prevChId || '__start__');
        bumpSubtreeDepth(k, listDepth + 2, ctx.blockMap);
        ctx.queueOp({ op: 'move', block_id: kId, parent_id: survivorId, after_id: prevChId, ...(prevChId ? {} : { prepend: false }) });
        prevChId = kId;
      }
      decorateColumnResizers(ctx.container, ctx.canEdit);
    };

    promote();
    ctx.pushUndo({ kind: 'fn', undo: demote, redo: promote });
    return;
  }

  const remCols = cols.filter((c) => c !== target);
  const getW = (c) => Number(ctx.blockMap.get(c.dataset.blockId)?.props?.width) || Math.round(100 / cols.length);
  const remSum = remCols.reduce((s, c) => s + getW(c), 0) || (remCols.length * 50);
  const oldWidths = remCols.map((c) => ({ id: c.dataset.blockId, prev: Number(ctx.blockMap.get(c.dataset.blockId)?.props?.width) || 0 }));
  let alloc = 0;
  const newWidths = remCols.map((c, idx) => {
    const raw = idx === remCols.length - 1 ? 100 - alloc : Math.round((getW(c) / remSum) * 100);
    const clamped = Math.max(10, Math.min(90, raw));
    alloc += clamped;
    return clamped;
  });
  let diff = 100 - newWidths.reduce((a, b) => a + b, 0);
  for (let i = newWidths.length - 1; i >= 0 && diff !== 0; i--) {
    const nx = Math.max(10, Math.min(90, newWidths[i] + diff));
    diff -= (nx - newWidths[i]);
    newWidths[i] = nx;
  }

  const targetLoc = ctx.blockLoc(target);
  const snapTarget = snapshotSubtreeItems(target, ctx, targetLoc);
  const [prevEl, nextEl] = adjacentSurvivingBlocks(ctx.container, target);

  const applyDelete = () => {
    const tEl = ctx.blockElById(targetId);
    if (tEl) ctx.removeBlock(tEl, targetId);
    oldWidths.forEach(({ id }, idx) => {
      const nw = newWidths[idx], cEl = ctx.blockElById(id);
      ctx.patchBlock(id, { width: nw });
      if (cEl) syncBlockVisualAttrs(cEl, { width: nw }, 'column');
    });
    decorateColumnResizers(ctx.container, ctx.canEdit);
    focusAfterBlockDelete(ctx.container, prevEl, nextEl, -1);
    ctx.announce('Column deleted');
  };

  const restoreDelete = () => {
    recreateSubtreeDOM(snapTarget, ctx);
    ctx.queueOp({ op: 'restore', block_id: targetId });
    oldWidths.forEach(({ id, prev }) => {
      const cEl = ctx.blockElById(id);
      ctx.patchBlock(id, { width: prev });
      if (cEl) syncBlockVisualAttrs(cEl, { width: prev }, 'column');
    });
    decorateColumnResizers(ctx.container, ctx.canEdit);
  };

  applyDelete();
  ctx.pushUndo({ kind: 'fn', undo: restoreDelete, redo: applyDelete });
}

export function insertColumnLayout(n, afterId, replaceEl, ctx) {
  if (!ctx.canEdit) return;
  const w = n === 2 ? 50 : n === 3 ? 33 : 25, baseAfter = replaceEl ? ctx.removeEmptyTriggerBlock(replaceEl) : afterId;
  const listId = uuidv7(), isPrep = baseAfter === '__start__', exactAfter = isPrep || baseAfter === false ? null : ctx.resolveAfterId(baseAfter);
  $('#page-empty-hint', ctx.container)?.remove();
  const listDom = createBlockDOM(listId, 'column_list', {}, 0, ctx.canEdit);
  mountBlockDOM(ctx.container, listDom, null, isPrep ? '__start__' : exactAfter);
  ctx.registerBlock(listId, 'column_list', {}, 0);
  ctx.queueOp({ op: 'insert', client_block_id: listId, after_id: exactAfter, type: 'column_list', props: {}, ...(exactAfter ? {} : { prepend: isPrep }) });
  const items = [{ blockId: listId, parentId: null, afterId: exactAfter, prepend: isPrep, type: 'column_list', depth: 0, props: {} }];
  let firstP = null, prevColId = null;
  for (let i = 0; i < n; i++) {
    const cId = uuidv7(), cDom = createBlockDOM(cId, 'column', { width: w }, 1, ctx.canEdit);
    mountBlockDOM(ctx.container, cDom, listId, null);
    ctx.registerBlock(cId, 'column', { width: w }, 1);
    ctx.queueOp({ op: 'insert', client_block_id: cId, parent_id: listId, after_id: prevColId, ...(prevColId ? {} : { prepend: false }), type: 'column', props: { width: w } });
    const pId = uuidv7(), pDom = createBlockDOM(pId, 'paragraph', { text: [] }, 2, ctx.canEdit);
    mountBlockDOM(ctx.container, pDom, cId, null);
    ctx.registerBlock(pId, 'paragraph', { text: [] }, 2);
    ctx.queueOp({ op: 'insert', client_block_id: pId, parent_id: cId, after_id: null, prepend: false, type: 'paragraph', props: { text: [] } });
    items.push(
      { blockId: cId, parentId: listId, afterId: prevColId, prepend: false, type: 'column', depth: 1, props: { width: w } },
      { blockId: pId, parentId: cId, afterId: null, prepend: false, type: 'paragraph', depth: 2, props: { text: [] } }
    );
    prevColId = cId;
    if (!firstP) firstP = pDom;
  }
  decorateColumnResizers(ctx.container, ctx.canEdit);
  ctx.pushUndo({ kind: 'batch-insert', items });
  if (firstP) ctx.focusEditable(firstP);
}

export function wrapSideBySide(dragged, target, side, ctx) {
  const prevTarget = prevBlockSibling(target);
  const afterTarget = prevTarget === dragged ? prevBlockSibling(dragged) : prevTarget;
  const exactAfter = afterTarget?.dataset?.blockId || null;
  const isPrep = !exactAfter;
  const b1Before = ctx.blockLoc(dragged), b2Before = ctx.blockLoc(target);
  const b1Depth = Number(dragged.dataset.depth || 0), b2Depth = Number(target.dataset.depth || 0);
  const listId = uuidv7(), c1 = uuidv7(), c2 = uuidv7();
  const listDom = createBlockDOM(listId, 'column_list', {}, 0, ctx.canEdit);
  target.parentElement.insertBefore(listDom, target);
  ctx.registerBlock(listId, 'column_list', {}, 0);
  ctx.queueOp({ op: 'insert', client_block_id: listId, after_id: exactAfter, type: 'column_list', props: {}, ...(exactAfter ? {} : { prepend: isPrep }) });
  const pairs = side === 'left' ? [[c1, dragged], [c2, target]] : [[c1, target], [c2, dragged]];
  let prevColId = null;
  for (const [cid, blk] of pairs) {
    const cDom = createBlockDOM(cid, 'column', { width: 50 }, 1, ctx.canEdit);
    mountBlockDOM(ctx.container, cDom, listId, null);
    ctx.registerBlock(cid, 'column', { width: 50 }, 1);
    ctx.queueOp({ op: 'insert', client_block_id: cid, parent_id: listId, after_id: prevColId, ...(prevColId ? {} : { prepend: false }), type: 'column', props: { width: 50 } });
    prevColId = cid;
    mountBlockDOM(ctx.container, blk, cid, null);
    bumpSubtreeDepth(blk, 2, ctx.blockMap);
    ctx.queueOp({ op: 'move', block_id: blk.dataset.blockId, parent_id: cid, after_id: null });
  }
  decorateColumnResizers(ctx.container, ctx.canEdit);

  const draggedId = dragged.dataset.blockId, targetId = target.dataset.blockId;
  const undoWrap = () => {
    const restoreOrder = b1Before.afterId === targetId
      ? [[targetId, b2Before, b2Depth], [draggedId, b1Before, b1Depth]]
      : [[draggedId, b1Before, b1Depth], [targetId, b2Before, b2Depth]];
    for (const [id, loc, dp] of restoreOrder) {
      const elNode = ctx.blockElById(id);
      if (!elNode) continue;
      mountBlockDOM(ctx.container, elNode, loc.parentId, loc.afterId || '__start__');
      bumpSubtreeDepth(elNode, dp, ctx.blockMap);
      ctx.queueOp({ op: 'move', block_id: id, parent_id: loc.parentId, after_id: loc.afterId, ...(loc.afterId ? {} : { prepend: true }) });
    }
    const lEl = ctx.blockElById(listId);
    if (lEl) ctx.removeBlock(lEl, listId);
  };
  const redoWrap = () => {
    const listItem = { blockId: listId, parentId: null, afterId: exactAfter, prepend: !isPrep, type: 'column_list', depth: 0, props: {} };
    const colItems = [
      listItem,
      { blockId: c1, parentId: listId, afterId: null, prepend: false, type: 'column', depth: 1, props: { width: 50 } },
      { blockId: c2, parentId: listId, afterId: c1, prepend: false, type: 'column', depth: 1, props: { width: 50 } },
    ];
    recreateSubtreeDOM(colItems, ctx);
    ctx.queueOp({ op: 'restore', block_id: listId });
    for (const [cid, bId] of side === 'left' ? [[c1, draggedId], [c2, targetId]] : [[c1, targetId], [c2, draggedId]]) {
      const blk = ctx.blockElById(bId);
      if (!blk) continue;
      mountBlockDOM(ctx.container, blk, cid, null);
      bumpSubtreeDepth(blk, 2, ctx.blockMap);
      ctx.queueOp({ op: 'move', block_id: bId, parent_id: cid, after_id: null });
    }
    decorateColumnResizers(ctx.container, ctx.canEdit);
  };
  ctx.pushUndo({ kind: 'fn', undo: undoWrap, redo: redoWrap });
}

export function cycleColumnResize(colH, ctx) {
  const l = prevBlockSibling(colH), r = nextBlockSibling(colH);
  if (!l || !r) return;
  const lid = l.dataset.blockId, rid = r.dataset.blockId;
  const lw = Number(ctx.blockMap.get(lid)?.props?.width) || 50, rw = Number(ctx.blockMap.get(rid)?.props?.width) || 50, sum = lw + rw;
  const cur = Math.round((lw / sum) * 100), pi = COL_PRESETS.findIndex(([a]) => Math.abs(a - cur) <= 4);
  const [na] = COL_PRESETS[(pi + 1) % COL_PRESETS.length];
  const nl = Math.max(10, Math.min(90, Math.round((sum * na) / 100))), nr = Math.max(10, Math.min(90, sum - nl));
  ctx.patchBlock(lid, { width: nl }); ctx.patchBlock(rid, { width: nr });
  syncBlockVisualAttrs(l, { width: nl }, 'column'); syncBlockVisualAttrs(r, { width: nr }, 'column');
}

function replaceInSpans(spans, query, replacement, replaceAll) {
  const esc = String(query).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = new RegExp(esc, replaceAll ? 'gi' : 'i');
  let done = false;
  return (spans || []).map((s) => {
    if ((done && !replaceAll) || (s.t !== 'text' && s.t !== 'link' && s.t !== 'code') || !s.v) return s;
    re.lastIndex = 0;
    const nextV = s.v.replace(re, () => { done = true; return replacement; });
    return nextV === s.v ? s : { ...s, v: nextV };
  });
}

export function handleEditorFind(loadFind, ctx) {
  loadFind().then((m) => m.openFindBar({
    root: ctx.root,
    canEdit: ctx.canEdit,
    getTextBlocks: () => ctx.allBlocks().flatMap((bEl) => {
      const id = bEl.dataset.blockId, tp = bEl.dataset.blockType || '', mod = ctx.blockMap.get(id);
      if (!TEXT_TYPES.has(tp)) return [];
      if (isListType(tp)) return (mod?.props?.items || []).map((it) => ({ id, blockId: id, type: tp, text: spansPlainText(it.text), el: bEl }));
      const ed = $('.block-editable', ownContent(bEl));
      return [{ id, blockId: id, type: tp, text: tp === 'code' ? (ed?.textContent || '') : spansPlainText(ed ? readSpansFromDOM(ed) : (mod?.props?.text || [])), el: bEl }];
    }),
    applyReplace: (ops) => {
      for (const op of ops || []) {
        const bEl = ctx.blockElById(op.blockId), mod = ctx.blockMap.get(op.blockId);
        if (!bEl || !mod) continue;
        if (mod.type === 'code') {
          const ed = $('.block-editable', ownContent(bEl));
          if (ed) { ed.textContent = op.newText; ctx.syncBlockTextModel(bEl, true); }
        } else if (isListType(mod.type)) {
          const props = readListPropsFromDOM(bEl, mod.type, mod.props);
          const it = props.items.find((x) => spansPlainText(x.text) === op.oldText);
          if (it) {
            it.text = replaceInSpans(it.text, op.query, op.replacement, op.replaceAll);
            ctx.syncListBlock(bEl, props, true, false);
            rebuildListBlockDOM(bEl, mod.type, props, ctx.canEdit);
          }
        } else {
          const ed = $('.block-editable', ownContent(bEl));
          if (!ed) continue;
          renderSpansToElement(ed, replaceInSpans(readSpansFromDOM(ed), op.query, op.replacement, op.replaceAll));
          ctx.syncBlockTextModel(bEl, true);
        }
      }
      refreshTOCs(ctx.container);
    },
  }));
}

export async function handleOpenEquation(bEl, loadMath, ctx) {
  const id = bEl?.dataset?.blockId, mod = id && ctx.blockMap.get(id);
  if (!id || !mod) return;
  const m = await loadMath();
  m.openEquationEditor(bEl, {
    currentExpr: mod.props?.expression || '',
    onSave: (expr) => {
      const prev = mod.props?.expression || '';
      if (prev !== expr) {
        ctx.pushUndo({ kind: 'props', blockId: id, before: { expression: prev }, after: { expression: expr } });
        ctx.patchBlock(id, { expression: expr });
      }
    },
  });
}

export async function handleOpenInlineMath(bEl, mathEl, loadMath, ctx) {
  const ed = mathEl.closest('.block-editable');
  if (!ed || !bEl) return;
  const r = document.createRange();
  r.setStartBefore(mathEl); r.setEndBefore(mathEl);
  const prevSel = window.getSelection();
  prevSel?.removeAllRanges(); prevSel?.addRange(r);
  const startOff = getCaretOffset(ed).anchor, initExpr = mathEl.dataset.math || '';
  const m = await loadMath();
  m.openInlineMathPopover({
    anchorRect: mathEl.getBoundingClientRect(),
    initialExpr: initExpr,
    onSave: (val) => {
      const expr = String(val || '').trim();
      const spans = readSpansFromDOM(ed);
      const left = splitSpansAt(spans, startOff)[0], right = splitSpansAt(spans, startOff + 1)[1];
      renderSpansToElement(ed, [...left, ...(expr ? [{ t: 'math', v: expr }] : []), ...right]);
      if (expr) $$('.math-inline', ed).forEach((elM) => { if (elM.dataset.math === expr) { clearChildren(elM); elM.append(m.renderMathDOM(expr, false)); } });
      focusElement(ed);
      setCaretOffset(ed, startOff + (expr ? 1 : 0));
      ctx.syncBlockTextModel(bEl, true);
    },
  });
}

export function handleEditorDragOver(e, dragBlockId, ctx) {
  if (!dragBlockId && e.dataTransfer?.types?.includes('Files') && ctx.canEdit) { e.preventDefault(); return; }
  const bEl = dragBlockId && hit(e, '[data-block-id]'), dragged = dragBlockId && ctx.blockElById(dragBlockId);
  if (!bEl || !dragged || bEl === dragged || dragged.contains(bEl)) return;
  e.preventDefault();
  ctx.clrDrop();
  const r = bEl.getBoundingClientRect(), bt = bEl.dataset.blockType || '', dt = dragged.dataset.blockType || '';
  const canCols = Number(dragged.dataset.depth || 0) === 0 && Number(bEl.dataset.depth || 0) === 0 && bt !== 'column_list' && bt !== 'column' && dt !== 'column_list' && dt !== 'column';
  const rx = (e.clientX - r.left) / (r.width || 1), ry = (e.clientY - r.top) / (r.height || 1);
  if (canCols && rx < 0.2) bEl.classList.add('is-drop-left');
  else if (canCols && rx > 0.8) bEl.classList.add('is-drop-right');
  else if (isContainerBlock(bEl, ctx.blockMap.get(bEl.dataset.blockId)) && ry > 0.3 && ry < 0.7 && Number(bEl.dataset.depth || 0) < 4) bEl.classList.add('is-drop-inside');
  else bEl.classList.add(ry < 0.5 ? 'is-drop-before' : 'is-drop-after');
}

export function handleEditorDrop(e, dragBlockId, ctx) {
  const target = hit(e, '[data-block-id]'), dragged = ctx.blockElById(dragBlockId);
  const side = target?.classList.contains('is-drop-left') ? 'left' : target?.classList.contains('is-drop-right') ? 'right' : target?.classList.contains('is-drop-inside') ? 'inside' : '';
  ctx.clrDrop();
  if (!target || !dragged || target === dragged || dragged.contains(target)) return;
  e.preventDefault();
  if (side === 'left' || side === 'right') { wrapSideBySide(dragged, target, side, ctx); return; }
  const before = ctx.blockLoc(dragged);
  if (side === 'inside') {
    if (target.dataset.blockType === 'toggle' || target.hasAttribute('data-open')) ctx.setToggleOpen(target, true, true);
    mountBlockDOM(ctx.container, dragged, target.dataset.blockId, null);
    bumpSubtreeDepth(dragged, Number(target.dataset.depth || 0) + 1, ctx.blockMap);
    ctx.emitMove(dragged, before);
    return;
  }
  const r = target.getBoundingClientRect();
  target.parentElement.insertBefore(dragged, e.clientY < r.top + r.height / 2 ? target : target.nextSibling);
  ctx.emitMove(dragged, before);
}

export async function handleSecondaryClick(e, ctx) {
  const colH = hit(e, '[data-col-resize]');
  if (colH && ctx.canEdit) { cycleColumnResize(colH, ctx); return true; }
  const imgWBtn = hit(e, '[data-image-width]');
  if (imgWBtn && ctx.canEdit) {
    const bEl = imgWBtn.closest('[data-block-id]'), w = Number(imgWBtn.dataset.imageWidth || 0), id = bEl?.dataset?.blockId;
    if (id && ctx.blockMap.has(id) && w > 0) { $('img.doc-image', ownContent(bEl))?.setAttribute('width', w); ctx.patchImgW(id, { width: w }); }
    return true;
  }
  const calloutIconEl = hit(e, '.callout-icon');
  if (calloutIconEl && ctx.canEdit) { e.stopPropagation(); pickCalloutIconDOM(ctx.mentionPopover, calloutIconEl.closest('[data-block-id]'), calloutIconEl, ctx.patchBlock); return true; }
  const tableBtn = hit(e, '[data-table-add-row], [data-table-add-col], [data-table-del-row], [data-table-del-col], [data-table-toggle-header]');
  if (tableBtn && ctx.canEdit) {
    const bEl = tableBtn.closest('[data-block-id]'), id = bEl?.dataset?.blockId, mod = id && ctx.blockMap.get(id);
    const kind = tableBtn.hasAttribute('data-table-add-row') ? 'row' : tableBtn.hasAttribute('data-table-add-col') ? 'col' : tableBtn.hasAttribute('data-table-del-col') ? 'del-col' : tableBtn.hasAttribute('data-table-toggle-header') ? 'toggle-header' : 'del-row';
    if (mod) {
      const before = JSON.parse(JSON.stringify(mod.props || {})), next = ctx.mutateTableStructure(bEl, mod, kind, ctx.canEdit);
      if (before.header !== next.header || JSON.stringify(before.rows) !== JSON.stringify(next.rows)) {
        mod.props = next;
        ctx.pushUndo?.({ kind: 'table-props', blockId: id, before, after: JSON.parse(JSON.stringify(next)) });
        ctx.queueOp({ op: 'update_props', block_id: id, patch: next });
      }
    }
    return true;
  }
  const mathEl = hit(e, '.math-inline');
  if (mathEl && ctx.canEdit && mathEl.closest('.block-editable')) { e.preventDefault(); e.stopPropagation(); handleOpenInlineMath(mathEl.closest('[data-block-id]'), mathEl, ctx.loadMath, ctx); return true; }
  const eqEl = hit(e, '.doc-equation');
  if (eqEl && ctx.canEdit && !hit(e, '.eq-editor-box')) { handleOpenEquation(eqEl.closest('[data-block-id]'), ctx.loadMath, ctx); return true; }
  const copyBtn = hit(e, '[data-action="copy-code"]');
  if (copyBtn) { ctx.toast((await copyText(copyBtn.closest('.code-block')?.querySelector('pre code')?.textContent || '')) ? 'Copied code block' : 'Unable to copy'); return true; }
  const langEl = hit(e, '.code-lang');
  if (langEl && ctx.canEdit) { const bEl = langEl.closest('[data-block-id]'); cycleCodeLangDOM(langEl, bEl, bEl && ctx.blockMap.get(bEl.dataset.blockId), ctx.patchBlock); return true; }
  const linkPick = hit(e, '[data-link-page-href]');
  if (linkPick && ctx.hasPendingLink()) { ctx.commitLink(linkPick.dataset.linkPageHref); return true; }
  return false;
}

export default {
  cancelMentionSearch,
  positionPopover,
  showPickerPopover,
  pickCalloutIconDOM,
  cycleCalloutToneDOM,
  cycleCodeLangDOM,
  filterSlashItems,
  syncOpenSlash,
  pendingSlashEnter,
  stripSlashQueryDOM,
  stepPopoverKeydown,
  commitMentionDOM,
  filterMentionPopover,
  openLinkPopover,
  bindLinkPageSearch,
  openColorPicker,
  openConvertPicker,
  openBlockMenu,
  closeBlockMenu,
  handleBlockMenuKeydown,
  handleSlashSelect,
  runSlashSelect,
  loadMorePageBlocks,
  handleBlockAction,
  insertColumnLayout,
  wrapSideBySide,
  cycleColumnResize,
  handleEditorFind,
  handleOpenEquation,
  handleOpenInlineMath,
  handleEditorDragOver,
  handleEditorDrop,
  handleSecondaryClick,
};
