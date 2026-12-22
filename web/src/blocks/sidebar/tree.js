// Metis Sidebar Tree & Page Header Synchronization
// Lazy-loaded island helper for sidebar tree expand/collapse, windowed paging,
// keyboard navigation, scroll persistence, and realtime tree/header sync.

import { post } from '../../js/api.js';

let treeSyncSeq = 0;
let softNavSeq = 0;
let navAbort = null;
let lastPathSearch = location.pathname + location.search;

const collapsedKey = (wsId) => `metis:tree-collapsed:${wsId || 'default'}`;
const scrollKey = (wsId) => `metis:sb-scroll:${wsId || 'default'}`;
const FOCUS_CONTENT_KEY = 'metis:focus-content';
const SB_FOCUS_KEY = 'metis:sb-focus';
const LAST_PAGE_KEY = 'metis:last-page';

function readCollapsedSet(wsId) {
  try {
    const raw = localStorage.getItem(collapsedKey(wsId));
    if (!raw) return new Set();
    const arr = JSON.parse(raw);
    return Array.isArray(arr) ? new Set(arr.filter((x) => typeof x === 'string')) : new Set();
  } catch {
    return new Set();
  }
}

function writeCollapsedSet(wsId, set) {
  try {
    if (!set.size) {
      localStorage.removeItem(collapsedKey(wsId));
      return;
    }
    localStorage.setItem(collapsedKey(wsId), JSON.stringify([...set].slice(-500)));
  } catch {}
}

function uncollapsePage(wsId, pageId) {
  if (!pageId) return;
  const set = readCollapsedSet(wsId);
  if (set.delete(pageId)) writeCollapsedSet(wsId, set);
}

function visibleTreeItems(tree) {
  if (!tree) return [];
  return [...tree.querySelectorAll('a.nav-item, button.nav-load-more')].filter((n) => !n.closest('.nav-nested[hidden]'));
}

function focusPageContent(attempt = 0) {
  const ed = document.querySelector('#page-blocks .block-editable[contenteditable="true"], #page-blocks [contenteditable="true"]');
  if (ed) {
    ed.focus();
    if (ed.isContentEditable && window.getSelection) {
      try {
        const range = document.createRange();
        range.selectNodeContents(ed);
        range.collapse(true);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
      } catch {}
    }
    return;
  }
  if (attempt < 5 && document.querySelector('#page-blocks .block-editable')) {
    requestAnimationFrame(() => focusPageContent(attempt + 1));
    return;
  }
  const h1 = document.querySelector('#page-title-h1[data-editable-title]');
  if (h1) {
    h1.focus();
    return;
  }
  const main = document.getElementById('main-content');
  if (main) {
    if (!main.hasAttribute('tabindex')) main.tabIndex = -1;
    main.focus();
  }
}

function makePageIcon() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '12');
  svg.setAttribute('height', '12');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.4');
  svg.setAttribute('aria-hidden', 'true');
  const p1 = document.createElementNS(ns, 'path');
  p1.setAttribute('d', 'M4 2.5h6l2.5 2.5v8.5h-8.5z');
  const p2 = document.createElementNS(ns, 'path');
  p2.setAttribute('d', 'M9.5 2.5v3h3');
  svg.append(p1, p2);
  return svg;
}

function makeCaretIcon() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '11');
  svg.setAttribute('height', '11');
  svg.setAttribute('viewBox', '0 0 12 12');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.8');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('d', 'm4.25 2.5 3.5 3.5-3.5 3.5');
  svg.append(p);
  return svg;
}

function syncBranchUI(btn, box, open) {
  if (!btn || !box) return;
  box.hidden = !open;
  btn.setAttribute('aria-expanded', open ? 'true' : 'false');
  const wrap = btn.closest('.nav-row-wrap');
  const title = wrap?.querySelector('.nav-label')?.textContent?.trim() || 'page';
  const cntEl = wrap?.querySelector('.nav-sub-count');
  const cnt = cntEl?.textContent?.trim() || '';
  const suffix = cnt ? `, ${cnt} subpages` : '';
  btn.setAttribute('aria-label', `${open ? 'Collapse' : 'Expand'} ${title}${suffix}`);
  btn.title = open ? 'Collapse subpages' : 'Expand subpages';
  if (cntEl) cntEl.hidden = open;
  if (wrap) wrap.classList.toggle('has-active-descendant', !open && !!box.querySelector('.nav-item.active'));
}

function refreshActiveDescendants(tree) {
  if (!tree) return;
  for (const box of tree.querySelectorAll('.nav-nested[data-lazy-children]')) {
    const wrap = box.previousElementSibling;
    if (!wrap?.classList?.contains('nav-row-wrap')) continue;
    wrap.classList.toggle('has-active-descendant', box.hidden && !!box.querySelector('.nav-item.active'));
  }
}

function applyCollapsedState(tree, wsId) {
  if (!tree) return;
  const collapsed = readCollapsedSet(wsId);
  for (const btn of tree.querySelectorAll('[data-lazy-expand][data-loaded="1"]')) {
    const pid = btn.dataset.lazyExpand;
    const box = btn.closest('.nav-row-wrap')?.nextElementSibling;
    if (!pid || !box || box.dataset.lazyChildren !== pid) continue;
    syncBranchUI(btn, box, !collapsed.has(pid));
  }
  refreshActiveDescendants(tree);
}

function saveSidebarScroll(sb, wsId) {
  const sc = sb?.querySelector('.sidebar-scroll');
  if (!sc) return;
  try {
    sessionStorage.setItem(scrollKey(wsId), String(Math.round(sc.scrollTop)));
  } catch {}
}

function restoreSidebarScroll(sb, wsId) {
  const sc = sb?.querySelector('.sidebar-scroll');
  if (!sc) return;
  let saved = null;
  try {
    const raw = sessionStorage.getItem(scrollKey(wsId));
    if (raw !== null && raw !== '') {
      const n = Number(raw);
      if (Number.isFinite(n) && n >= 0) saved = n;
    }
  } catch {}
  if (saved !== null) {
    sc.scrollTop = saved;
  }
  const active = sc.querySelector('#tree-pages .nav-item.active');
  if (!active) return;
  const sr = sc.getBoundingClientRect();
  const ar = active.getBoundingClientRect();
  if (ar.height > 0 && sr.height > 0 && (ar.top < sr.top || ar.bottom > sr.bottom)) {
    active.scrollIntoView({ block: 'nearest' });
  }
}

function renderSidebarBranch(pg, { bootstrap, el, pageHref, childrenMap }) {
  const kids = childrenMap?.get(pg.id) || [];
  const hasKids = Boolean(pg.has_children || kids.length);
  const count = Number(pg.child_count || kids.length || 0);
  const isActive = pg.id === bootstrap?.page_id;
  const title = pg.title || 'Untitled';
  const wrap = el('div', {
    className: `nav-row-wrap${isActive ? ' is-active' : ''}`,
    dataset: { rowPageId: pg.id },
  });
  const iconSlot = el('span', { className: 'nav-icon', 'aria-hidden': 'true' }, pg.icon || makePageIcon());
  if (hasKids) {
    const loaded = kids.length > 0;
    const suffix = count > 0 ? `, ${count} subpages` : '';
    wrap.append(el('button', {
      className: 'nav-expand',
      type: 'button',
      dataset: { lazyExpand: pg.id, loaded: loaded ? '1' : '0' },
      'aria-expanded': loaded ? 'true' : 'false',
      'aria-controls': `nav-branch-${pg.id}`,
      'aria-label': `${loaded ? 'Collapse' : 'Expand'} ${title}${suffix}`,
      title: loaded ? 'Collapse subpages' : 'Expand subpages',
    }, iconSlot, el('span', { className: 'nav-swap-caret', 'aria-hidden': 'true' }, makeCaretIcon())));
  } else {
    wrap.append(el('span', { className: 'nav-icon-leaf', 'aria-hidden': 'true' }, iconSlot));
  }
  const link = el('a', {
    className: `nav-item${isActive ? ' active' : ''}`,
    href: pageHref(bootstrap?.workspace_slug || '', pg.id),
    dataset: { pageId: pg.id, dropParent: pg.id },
    draggable: true,
    ...(isActive ? { 'aria-current': 'page' } : {}),
  },
  el('span', { className: 'nav-item-left' }, el('span', { className: 'nav-label' }, title)),
  ...(hasKids && count > 0 ? [el('span', { className: 'nav-sub-count', 'aria-hidden': 'true', hidden: kids.length > 0 }, String(count))] : []));
  wrap.append(
    link,
    el('button', {
      className: 'nav-quick-add',
      type: 'button',
      dataset: { quickNewParent: pg.id },
      'aria-label': `New subpage in ${title}`,
      title: 'New subpage',
    }, '+')
  );
  const frag = document.createDocumentFragment();
  frag.append(wrap);
  if (hasKids) {
    const nested = el('div', {
      className: 'nav-nested',
      id: `nav-branch-${pg.id}`,
      dataset: { lazyChildren: pg.id },
      hidden: !kids.length,
    });
    for (const kid of kids) nested.append(renderSidebarBranch(kid, { bootstrap, el, pageHref, childrenMap }));
    if (pg.has_more_children && pg.next_children_offset > 0) {
      nested.append(el('button', {
        className: 'nav-load-more',
        type: 'button',
        dataset: { lazyMoreParent: pg.id, offset: String(pg.next_children_offset) },
      }, 'Load more pages…'));
    }
    frag.append(nested);
  }
  return frag;
}

function buildDedupedBranchFrag(container, pages, { bootstrap, el, pageHref }) {
  const frag = document.createDocumentFragment();
  for (const pg of pages || []) {
    const existingWrap = [...(container?.children || [])].find((ch) => ch.dataset?.rowPageId === pg.id);
    if (existingWrap) {
      const next = existingWrap.nextElementSibling;
      const existingNested = next?.dataset?.lazyChildren === pg.id ? next : null;
      frag.append(existingWrap);
      if (existingNested) frag.append(existingNested);
    } else {
      frag.append(renderSidebarBranch(pg, { bootstrap, el, pageHref }));
    }
  }
  return frag;
}

export function syncPageHeader(pg, bootstrap) {
  if (!pg || (bootstrap?.page_id && pg.id && pg.id !== bootstrap.page_id)) return;
  const title = (pg.title || '').trim();
  if (title) {
    const h1 = document.getElementById('page-title-h1');
    if (h1) {
      const prevInitial = (h1.dataset.initialTitle || '').trim();
      const curText = (h1.textContent || '').trim();
      const activelyEditing = document.activeElement === h1 && document.hasFocus() && curText !== prevInitial;
      if (!activelyEditing) h1.textContent = title;
      h1.dataset.initialTitle = title;
    }
    const crumb = document.querySelector('#breadcrumbs .crumb-current');
    if (crumb) crumb.textContent = title;
    document.title = `${title} — Metis`;
  }
  const iconSlot = document.getElementById('page-icon-btn') || document.querySelector('.page-title-row .page-icon');
  if (iconSlot) {
    const icon = (pg.icon || '').trim();
    if (icon) {
      const span = document.createElement('span');
      span.textContent = icon;
      iconSlot.replaceChildren(span);
    } else {
      iconSlot.replaceChildren(makePageIcon());
    }
  }
  if (pg.cover !== undefined) {
    import('/static/blocks/cover/index.js').then((m) => m.default.applyCoverToDOM(pg.cover)).catch(() => {});
  }
}

export async function handleSidebarLazy(btn, { bootstrap, get, el, fail, pageHref }) {
  const wsId = bootstrap?.workspace_id || '';
  const tree = document.getElementById('tree-pages');

  if ('treeCollapseAll' in btn.dataset) {
    if (!tree) return;
    const collapsed = readCollapsedSet(wsId);
    for (const exp of tree.querySelectorAll('[data-lazy-expand][aria-expanded="true"]')) {
      const pid = exp.dataset.lazyExpand;
      const box = exp.closest('.nav-row-wrap')?.nextElementSibling;
      if (!pid || !box || box.dataset.lazyChildren !== pid) continue;
      syncBranchUI(exp, box, false);
      collapsed.add(pid);
    }
    writeCollapsedSet(wsId, collapsed);
    refreshActiveDescendants(tree);
    return;
  }

  if ('lazyExpand' in btn.dataset) {
    const pid = btn.dataset.lazyExpand;
    const box = btn.closest('.nav-row-wrap')?.nextElementSibling;
    if (!box || box.dataset.lazyChildren !== pid) return;
    const collapsed = readCollapsedSet(wsId);
    if (btn.dataset.loaded === '1') {
      const nextOpen = box.hidden;
      syncBranchUI(btn, box, nextOpen);
      if (nextOpen) collapsed.delete(pid);
      else collapsed.add(pid);
      writeCollapsedSet(wsId, collapsed);
      refreshActiveDescendants(tree);
      return;
    }
    if (btn.dataset.loading === '1') return;
    btn.dataset.loading = '1';
    try {
      const url = `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=${encodeURIComponent(pid)}&limit=100&offset=0`;
      const res = await get(url);
      const frag = buildDedupedBranchFrag(box, res?.pages, { bootstrap, el, pageHref });
      if (res?.has_more && res?.next_offset > 0) {
        frag.append(el('button', {
          className: 'nav-load-more',
          type: 'button',
          dataset: { lazyMoreParent: pid, offset: String(res.next_offset) },
        }, 'Load more pages…'));
      }
      box.replaceChildren(frag);
      btn.dataset.loaded = '1';
      syncBranchUI(btn, box, true);
      collapsed.delete(pid);
      writeCollapsedSet(wsId, collapsed);
      refreshActiveDescendants(tree);
    } catch (err) {
      fail(err);
    } finally {
      delete btn.dataset.loading;
    }
    return;
  }

  if ('lazyMoreParent' in btn.dataset) {
    if (btn.disabled) return;
    const pid = btn.dataset.lazyMoreParent;
    const box = btn.closest('.nav-nested[data-lazy-children]');
    const off = Number(btn.dataset.offset || 0);
    if (!pid || !box) return;
    btn.disabled = true;
    try {
      const url = `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=${encodeURIComponent(pid)}&limit=100&offset=${off}`;
      const res = await get(url);
      const frag = buildDedupedBranchFrag(box, res?.pages, { bootstrap, el, pageHref });
      const firstNew = document.activeElement === btn ? frag.querySelector('a.nav-item') : null;
      btn.replaceWith(frag);
      const renderedCount = [...box.children].filter((ch) => ch.dataset?.rowPageId).length;
      const knownTotal = Number(box.previousElementSibling?.querySelector('.nav-sub-count')?.textContent || 0);
      if (res?.has_more && res?.next_offset > 0 && (res?.pages?.length || 0) > 0 && (!knownTotal || renderedCount < knownTotal)) {
        box.append(el('button', {
          className: 'nav-load-more',
          type: 'button',
          dataset: { lazyMoreParent: pid, offset: String(res.next_offset) },
        }, 'Load more pages…'));
      }
      applyCollapsedState(box, wsId);
      if (firstNew) firstNew.focus();
    } catch (err) {
      btn.disabled = false;
      fail(err);
    }
    return;
  }

  if ('lazyMoreRoot' in btn.dataset) {
    if (btn.disabled) return;
    const offset = Number(btn.dataset.lazyMoreRoot || 0);
    btn.disabled = true;
    try {
      const url = `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=root&limit=100&offset=${offset}`;
      const res = await get(url);
      const frag = buildDedupedBranchFrag(tree, res?.pages, { bootstrap, el, pageHref });
      const firstNew = document.activeElement === btn ? frag.querySelector('a.nav-item') : null;
      btn.replaceWith(frag);
      if (tree && res?.has_more && res?.next_offset > 0 && (res?.pages?.length || 0) > 0) {
        tree.append(el('button', {
          className: 'nav-load-more',
          type: 'button',
          dataset: { lazyMoreRoot: String(res.next_offset) },
        }, 'Load more pages…'));
      }
      applyCollapsedState(tree, wsId);
      if (firstNew) firstNew.focus();
    } catch (err) {
      btn.disabled = false;
      fail(err);
    }
  }
}

export function initFuzzyPickers() {
  for (const inp of document.querySelectorAll('input[data-fuzzy-select]')) {
    if (inp.dataset.fpInit === '1') continue;
    const picker = inp.closest('.fuzzy-picker');
    const sel = picker?.querySelector('select');
    const box = inp.parentElement?.nextElementSibling;
    if (!sel || !box) continue;
    inp.dataset.fpInit = '1';
    let ms = [];
    let act = 0;
    const setOpen = (v) => {
      box.classList.toggle('hidden', !v);
      inp.setAttribute('aria-expanded', String(v));
    };
    const pick = (m) => {
      if (!m) return;
      sel.value = m.v;
      inp.value = m.l;
      setOpen(false);
    };
    const render = () => {
      const q = inp.value.trim().toLowerCase();
      box.replaceChildren();
      if (!q) {
        ms = [];
        return setOpen(false);
      }
      ms = [...sel.options].map((o) => {
        const l = o.textContent.trim();
        const s = l.toLowerCase();
        const h = [];
        let qi = 0;
        let sc = 0;
        let run = 0;
        for (let i = 0; i < s.length && qi < q.length; i++) {
          if (s[i] === q[qi]) {
            h.push(i);
            sc += 10 + run++ * 8 + (!i || ' /:-'.includes(s[i - 1]) ? 15 : 0);
            qi++;
          } else {
            run = 0;
          }
        }
        return qi === q.length ? { v: o.value, l, g: o.parentElement?.label || '', sc: sc - s.length * 0.1, h } : null;
      }).filter(Boolean).sort((a, b) => b.sc - a.sc);
      act = 0;
      if (!ms.length) {
        const empty = document.createElement('div');
        empty.className = 'fp-empty';
        empty.textContent = 'No matches';
        box.append(empty);
      } else {
        sel.value = ms[0].v;
        ms.forEach((m, i) => {
          const btn = document.createElement('button');
          btn.className = `fp-opt${i ? '' : ' is-active'}`;
          btn.type = 'button';
          btn.setAttribute('role', 'option');
          btn.setAttribute('aria-selected', String(!i));
          btn.addEventListener('click', () => pick(m));
          const tSpan = document.createElement('span');
          tSpan.className = 'fp-opt-title';
          [...m.l].forEach((c, j) => {
            if (m.h.includes(j)) {
              const mk = document.createElement('mark');
              mk.className = 'kw';
              mk.textContent = c;
              tSpan.append(mk);
            } else {
              tSpan.append(c);
            }
          });
          btn.append(tSpan);
          if (m.g) {
            const gSpan = document.createElement('span');
            gSpan.className = 'fp-opt-meta';
            gSpan.textContent = m.g;
            btn.append(gSpan);
          }
          box.append(btn);
        });
      }
      setOpen(true);
    };
    inp.addEventListener('input', render);
    inp.addEventListener('keydown', (e) => {
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        if (!ms.length) return;
        e.preventDefault();
        act = (act + (e.key === 'ArrowDown' ? 1 : -1) + ms.length) % ms.length;
        box.querySelectorAll('.fp-opt').forEach((r, i) => {
          r.classList.toggle('is-active', i === act);
          r.setAttribute('aria-selected', String(i === act));
          if (i === act) r.scrollIntoView({ block: 'nearest' });
        });
        sel.value = ms[act].v;
      } else if (e.key === 'Enter' && !box.classList.contains('hidden') && ms[act]) {
        e.preventDefault();
        pick(ms[act]);
      } else if (e.key === 'Escape' && inp.value) {
        e.preventDefault();
        e.stopPropagation();
        inp.value = '';
        render();
      }
    });
    sel.addEventListener('change', () => {
      inp.value = '';
      setOpen(false);
    });
  }
}

function updateSidebarActiveState(sb, bootstrap, { scrollIntoView = false } = {}) {
  const pid = bootstrap?.page_id || '';
  const screen = bootstrap?.screen || '';
  for (const seg of ['inbox', 'home', 'trash']) {
    const navLink = sb.querySelector(`.sidebar-scroll > .nav-group:first-child a.nav-item[href$="/${seg}"]`);
    if (navLink) navLink.classList.toggle('active', screen === seg);
  }
  const favs = document.getElementById('nav-favorites');
  if (favs) {
    for (const a of favs.querySelectorAll('a.nav-item[data-page-id]')) {
      a.classList.toggle('active', Boolean(pid && a.dataset.pageId === pid));
    }
  }
  const tree = document.getElementById('tree-pages');
  if (tree) {
    for (const wrap of tree.querySelectorAll('.nav-row-wrap[data-row-page-id]')) {
      const active = Boolean(pid && wrap.dataset.rowPageId === pid);
      wrap.classList.toggle('is-active', active);
      const link = wrap.querySelector('a.nav-item');
      if (link) {
        link.classList.toggle('active', active);
        if (active) link.setAttribute('aria-current', 'page');
        else link.removeAttribute('aria-current');
      }
    }
    refreshActiveDescendants(tree);
  }
  try {
    sessionStorage.setItem(LAST_PAGE_KEY, pid);
  } catch {}
  if (scrollIntoView) {
    const sc = sb.querySelector('.sidebar-scroll');
    const active = sc?.querySelector('#tree-pages .nav-item.active');
    if (sc && active) {
      const sr = sc.getBoundingClientRect();
      const ar = active.getBoundingClientRect();
      if (ar.height > 0 && sr.height > 0 && (ar.top < sr.top || ar.bottom > sr.bottom)) {
        active.scrollIntoView({ block: 'nearest' });
      }
    }
  }
}

function collectBranchPairs(container) {
  const pairs = [];
  if (!container) return pairs;
  const kids = [...container.children];
  for (let i = 0; i < kids.length; i += 1) {
    const ch = kids[i];
    if (ch.classList?.contains('tree-branch')) {
      pairs.push(...collectBranchPairs(ch));
      continue;
    }
    const pid = ch.dataset?.rowPageId;
    if (ch.classList?.contains('nav-row-wrap') && pid) {
      const next = kids[i + 1];
      const nested = next?.classList?.contains('nav-nested') && next.dataset?.lazyChildren === pid ? next : null;
      if (nested) i += 1;
      pairs.push({ pid, wrap: ch, nested });
    }
  }
  return pairs;
}

function mergeBranchList(destContainer, pairs, wsId) {
  if (!destContainer || !pairs.length) return;
  const emptyEl = [...destContainer.children].find((c) => c.classList?.contains('nav-empty'));
  if (emptyEl) emptyEl.remove();
  const loadMore = [...destContainer.children].find((c) => c.classList?.contains('nav-load-more'));
  const insertNode = (node) => {
    if (loadMore && loadMore.parentNode === destContainer) destContainer.insertBefore(node, loadMore);
    else destContainer.append(node);
  };
  for (const { pid, wrap: srcWrap, nested: srcNested } of pairs) {
    const destWrap = [...destContainer.children].find((c) => c.classList?.contains('nav-row-wrap') && c.dataset?.rowPageId === pid);
    if (!destWrap) {
      insertNode(document.importNode(srcWrap, true));
      if (srcNested) insertNode(document.importNode(srcNested, true));
      continue;
    }
    if (!srcNested) continue;
    let destNested = destWrap.nextElementSibling?.dataset?.lazyChildren === pid ? destWrap.nextElementSibling : null;
    if (!destNested) {
      destNested = document.importNode(srcNested, true);
      destWrap.after(destNested);
    } else {
      const srcPairs = collectBranchPairs(srcNested);
      if (srcPairs.length) mergeBranchList(destNested, srcPairs, wsId);
      const srcMore = [...srcNested.children].find((c) => c.classList?.contains('nav-load-more'));
      const destMore = [...destNested.children].find((c) => c.classList?.contains('nav-load-more'));
      if (srcMore && !destMore) destNested.append(document.importNode(srcMore, true));
    }
    const srcBtn = srcWrap.querySelector('[data-lazy-expand]');
    const destBtn = destWrap.querySelector('[data-lazy-expand]');
    if (destBtn && srcBtn?.dataset.loaded === '1') destBtn.dataset.loaded = '1';
    if (destBtn && !srcNested.hidden) {
      uncollapsePage(wsId, pid);
      syncBranchUI(destBtn, destNested, true);
    }
  }
}

function mergeSoftNavAncestors(sb, doc, bootstrap) {
  const anc = doc?.getElementById('soft-nav-ancestors');
  const tree = sb?.querySelector('#tree-pages, #sidebar-tree');
  if (!anc || !tree) return;
  const pairs = collectBranchPairs(anc.content || anc);
  if (pairs.length) mergeBranchList(tree, pairs, bootstrap?.workspace_id || '');
}

function revealActiveSidebarBranch(sb, bootstrap, { get, el, fail, pageHref }) {
  const pid = bootstrap?.page_id || '';
  const wsId = bootstrap?.workspace_id || '';
  const tree = sb?.querySelector('#tree-pages, #sidebar-tree');
  if (!pid || !tree) return;
  uncollapsePage(wsId, pid);
  const row = tree.querySelector(`.nav-row-wrap[data-row-page-id="${CSS.escape(pid)}"]`);
  if (!row) return;
  let curBox = row.closest('.nav-nested[data-lazy-children]');
  while (curBox) {
    const ancPid = curBox.dataset.lazyChildren;
    const ancWrap = curBox.previousElementSibling;
    const ancBtn = ancWrap?.querySelector?.('button[data-lazy-expand]');
    uncollapsePage(wsId, ancPid);
    if (ancBtn) {
      if (curBox.querySelector('.nav-row-wrap') && ancBtn.dataset.loaded !== '1') ancBtn.dataset.loaded = '1';
      syncBranchUI(ancBtn, curBox, true);
    } else {
      curBox.hidden = false;
    }
    curBox = ancWrap?.closest?.('.nav-nested[data-lazy-children]') || null;
  }
  const btn = row.querySelector('button[data-lazy-expand]');
  const box = row.nextElementSibling;
  if (!btn || !box || box.dataset.lazyChildren !== pid) {
    refreshActiveDescendants(tree);
    return;
  }
  if (btn.dataset.loaded === '1' || box.querySelector('.nav-row-wrap')) {
    btn.dataset.loaded = '1';
    syncBranchUI(btn, box, true);
    refreshActiveDescendants(tree);
    return;
  }
  if (btn.getAttribute('aria-expanded') === 'false') {
    handleSidebarLazy(btn, { bootstrap, get, el, fail, pageHref });
  }
}

function initSoftNav({ sb, bootstrap, get, el, fail, pageHref }) {
  if (!sb || sb.dataset.softNavInit === '1') return;
  sb.dataset.softNavInit = '1';

  const getRp = () => (/^\/r\/[^/]+/.exec(location.pathname) || '')[0] || '';
  const escRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const isSoftRoute = (pathname) => {
    const slug = bootstrap?.workspace_slug || '';
    if (!slug) return false;
    return new RegExp(`^${escRe(getRp())}/w/${escRe(slug)}/(p/[^/?#]+|home|inbox|trash)$`).test(pathname);
  };

  async function navigateSoft(targetUrl, opts = {}) {
    const seq = ++softNavSeq;
    navAbort?.abort();
    navAbort = new AbortController();
    const { signal } = navAbort;
    const nav = window.__metisNav;

    const mc = document.getElementById('main-content');
    if (mc && document.activeElement && mc.contains(document.activeElement) && typeof document.activeElement.blur === 'function') {
      document.activeElement.blur();
    }
    if (nav?.editor?.flush) {
      await Promise.race([
        nav.editor.flush().catch(() => {}),
        new Promise((r) => setTimeout(r, 2500)),
      ]);
    }
    if (seq !== softNavSeq || signal.aborted) return;

    let resp;
    try {
      resp = await fetch(targetUrl, {
        method: 'GET',
        headers: { 'X-Metis-Partial': '1', Accept: 'text/html' },
        credentials: 'same-origin',
        signal,
      });
    } catch (err) {
      if (err?.name === 'AbortError' || seq !== softNavSeq) return;
      location.assign(targetUrl);
      return;
    }
    if (seq !== softNavSeq || signal.aborted) return;

    const ct = (resp.headers.get('Content-Type') || '').toLowerCase();
    const finalUrl = resp.url || targetUrl;
    let finalParsed;
    try {
      finalParsed = new URL(finalUrl, location.href);
    } catch {
      location.assign(targetUrl);
      return;
    }
    const okSoftStatus = resp.ok || resp.status === 403 || resp.status === 404 || resp.status === 410;
    if (!okSoftStatus || !ct.includes('text/html') || finalParsed.origin !== location.origin || !isSoftRoute(finalParsed.pathname)) {
      location.assign(finalUrl);
      return;
    }

    const html = await resp.text();
    if (seq !== softNavSeq || signal.aborted) return;

    const doc = new DOMParser().parseFromString(html, 'text/html');
    const newTopbar = doc.querySelector('header.topbar');
    const newMain = doc.getElementById('main-content');
    const newBoot = doc.getElementById('page-bootstrap');
    const curTopbar = document.querySelector('header.topbar');
    const curMain = document.getElementById('main-content');
    const curBoot = document.getElementById('page-bootstrap');
    if (!newTopbar || !newMain || !newBoot || !curTopbar || !curMain || !curBoot) {
      if (resp.status === 404 || resp.status === 410) {
        const msg = (doc.querySelector('.error-message')?.textContent || '').trim() || (resp.status === 410 ? 'This page was moved to trash.' : 'Page not found.');
        fail(msg);
        return;
      }
      location.assign(finalUrl);
      return;
    }

    nav?.editor?.destroy?.();
    nav?.comments?.destroy?.();
    nav?.dbview?.destroy?.();
    nav?.inbox?.destroy?.();

    const qf = document.getElementById('quickfind-modal');
    if (qf?.open) qf.close();
    if (nav?.closeDrawer) nav.closeDrawer();
    else {
      sb.classList.remove('mobile-open');
      document.getElementById('sidebar-scrim')?.classList.remove('open');
    }

    const coverLink = doc.querySelector('link[rel="stylesheet"][href*="cover.css"]');
    if (coverLink) {
      const href = coverLink.getAttribute('href') || '';
      if (href.startsWith('/static/') && !document.head.querySelector(`link[rel="stylesheet"][href="${CSS.escape(href)}"]`)) {
        const linkEl = document.createElement('link');
        linkEl.rel = 'stylesheet';
        linkEl.href = href;
        document.head.appendChild(linkEl);
      }
    }

    const sc = sb.querySelector('.sidebar-scroll');
    const prevScrollTop = sc ? sc.scrollTop : 0;

    curTopbar.replaceWith(document.importNode(newTopbar, true));
    curMain.replaceWith(document.importNode(newMain, true));
    curBoot.replaceWith(document.importNode(newBoot, true));
    if (doc.title) document.title = doc.title;
    if (doc.documentElement?.dataset?.width) document.documentElement.dataset.width = doc.documentElement.dataset.width;

    if (opts.push) history.pushState({ soft: 1 }, '', finalUrl);
    lastPathSearch = finalParsed.pathname + finalParsed.search;

    nav?.rebind?.();
    try {
      sessionStorage.removeItem(FOCUS_CONTENT_KEY);
      sessionStorage.removeItem(SB_FOCUS_KEY);
    } catch {}

    mergeSoftNavAncestors(sb, doc, bootstrap);
    if (sc) sc.scrollTop = prevScrollTop;
    revealActiveSidebarBranch(sb, bootstrap, { get, el, fail, pageHref });
    updateSidebarActiveState(sb, bootstrap, { scrollIntoView: !opts.fromSidebar });
    if (sc) saveSidebarScroll(sb, bootstrap?.workspace_id || '');
    initFuzzyPickers();

    const islandMeta = doc.querySelector('meta[name="metis-islands"]')?.getAttribute('content') || '';
    const islands = new Map();
    for (const part of islandMeta.split(',')) {
      const eq = part.indexOf('=');
      if (eq > 0) {
        const name = part.slice(0, eq).trim();
        const url = part.slice(eq + 1).trim();
        if (name && url.startsWith('/static/islands/')) islands.set(name, url);
      }
    }
    if (!islands.size && !doc.querySelector('meta[name="metis-partial"]')) {
      for (const scEl of doc.querySelectorAll('script[src*="/static/islands/"]')) {
        const src = scEl.getAttribute('src') || '';
        const m = /\/static\/islands\/(editor|dbview|comments|inbox)\.js/.exec(src);
        if (m && src.startsWith('/static/islands/')) islands.set(m[1], src);
      }
    }

    const loads = [];
    for (const url of islands.values()) {
      loads.push(import(url).then((m) => { if (seq === softNavSeq) m.default?.(); }).catch((err) => { console.error('island mount failed', url, err); }));
    }
    await Promise.all(loads);
    if (seq !== softNavSeq) return;

    if (finalParsed.hash) {
      try {
        const targetEl = document.getElementById(decodeURIComponent(finalParsed.hash.slice(1)));
        targetEl?.scrollIntoView();
      } catch {}
    } else {
      document.querySelector('.page-canvas-wrap, .screen-scroll')?.scrollTo?.(0, 0);
    }
    if (opts.focusContent) focusPageContent();
  }

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest?.('a[href]');
    if (!a) return;
    if ((a.target && a.target !== '_self') || a.hasAttribute('download')) return;
    if (a.isContentEditable || a.closest('[contenteditable="true"]')) return;
    const rawHref = a.getAttribute('href') || '';
    if (!rawHref || rawHref.startsWith('#')) return;
    let u;
    try {
      u = new URL(a.href, location.href);
    } catch {
      return;
    }
    if (u.origin !== location.origin || !isSoftRoute(u.pathname)) return;
    if (u.pathname + u.search === location.pathname + location.search) {
      if (!u.hash && sb.contains(a)) e.preventDefault();
      return;
    }
    e.preventDefault();
    navigateSoft(u.href, { fromSidebar: sb.contains(a), push: true, focusContent: sb.contains(a) && e.detail === 0 });
  });

  window.addEventListener('popstate', () => {
    if (location.pathname + location.search === lastPathSearch) return;
    if (isSoftRoute(location.pathname)) {
      navigateSoft(location.href, { push: false, fromSidebar: false, focusContent: false });
    } else {
      location.reload();
    }
  });
}

function initGlobalShortcuts({ bootstrap, fail, pageHref }) {
  if (document.documentElement.dataset.shortcutsInit === '1') return;
  document.documentElement.dataset.shortcutsInit = '1';

  const isMacOs = () => {
    const plat = document.documentElement?.dataset?.platform;
    if (plat === 'mac') return true;
    if (plat === 'nonmac') return false;
    return /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgentData?.platform || navigator.userAgent || '');
  };

  const mac = isMacOs();
  const qfKbd = document.querySelector('#open-quickfind .kbd');
  if (qfKbd) qfKbd.textContent = mac ? '⌘K' : 'Ctrl+K';
  const scBtn = document.getElementById('btn-shortcuts');
  if (scBtn) scBtn.title = `Keyboard shortcuts (${mac ? '⌘/' : 'Ctrl+/'})`;

  const openCheatSheet = (opener) => {
    import('/static/blocks/shortcuts/index.js')
      .then((m) => m.toggleShortcutsModal(opener))
      .catch(fail);
  };

  document.addEventListener('click', (e) => {
    const btn = e.target?.closest?.('#btn-shortcuts');
    if (!btn) return;
    e.preventDefault();
    openCheatSheet(btn);
  });

  let creatingShortcutPage = false;
  async function createPageFromShortcut(topLevel) {
    if (!bootstrap?.can_create_pages || !bootstrap.workspace_id || creatingShortcutPage) return;
    creatingShortcutPage = true;
    try {
      const nav = window.__metisNav;
      if (nav?.editor?.flush) {
        await Promise.race([
          nav.editor.flush().catch(() => {}),
          new Promise((r) => setTimeout(r, 800)),
        ]);
      }
      const payload = {
        workspace_id: bootstrap.workspace_id,
        title: 'Untitled',
        ...(!topLevel && bootstrap.page_parent_id ? { parent_page_id: bootstrap.page_parent_id } : {}),
      };
      const res = await post('/api/v1/pages', payload);
      const id = res?.page?.id || res?.id;
      if (id && bootstrap.workspace_slug) {
        location.assign(pageHref(bootstrap.workspace_slug, id));
      }
    } catch (err) {
      fail(err);
    } finally {
      creatingShortcutPage = false;
    }
  }

  document.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.repeat) return;
    const openDialog = document.querySelector('dialog[open]');

    if ((e.metaKey || e.ctrlKey) && !e.altKey && (e.key === '/' || (e.code === 'Slash' && !e.shiftKey))) {
      if (openDialog && openDialog.id !== 'shortcuts-modal') return;
      e.preventDefault();
      e.stopPropagation();
      openCheatSheet(document.activeElement);
      return;
    }

    const macNow = isMacOs();
    const mod = macNow ? (e.metaKey && !e.ctrlKey) : (e.ctrlKey && !e.metaKey);
    if (mod && !e.altKey && (e.key === 'n' || e.key === 'N' || e.code === 'KeyN')) {
      if (openDialog) return;
      e.preventDefault();
      e.stopPropagation();
      createPageFromShortcut(Boolean(e.shiftKey));
    }
  });

  const onShortcutEvent = (ev) => {
    const raw = ev?.data ?? ev?.detail ?? ev;
    const payload = Array.isArray(raw) ? raw[0] : raw;
    const act = payload?.action || '';
    if (act === 'new-page') createPageFromShortcut(false);
    else if (act === 'new-root-page') createPageFromShortcut(true);
    else if (act === 'shortcuts') openCheatSheet(document.activeElement);
  };
  window.addEventListener('metis:shortcut', onShortcutEvent);
  if (window.wails?.Events?.On) {
    window.wails.Events.On('metis:shortcut', onShortcutEvent);
  } else if (location.protocol === 'wails:' || location.hostname === 'wails.localhost') {
    import('/wails/runtime.js')
      .then((m) => (m?.Events || window.wails?.Events)?.On?.('metis:shortcut', onShortcutEvent))
      .catch(() => {});
  }
}

export function initSidebarTree({ sb, bootstrap, get, patch, el, fail, pageHref, pg }) {
  if (!sb || sb.dataset.treeInit === '1') return;
  sb.dataset.treeInit = '1';
  initGlobalShortcuts({ bootstrap, fail, pageHref });
  initFuzzyPickers();
  initSoftNav({ sb, bootstrap, get, el, fail, pageHref });
  document.addEventListener('focusin', (e) => {
    if (e.target?.matches?.('input[data-fuzzy-select]:not([data-fp-init])')) initFuzzyPickers();
  });
  if (patch && pg) {
    let dragPid = '', dropMode = '';
    const dropSel = '[data-drop-parent],[data-drop-root]';
    const clearDrop = () => {
      sb.querySelectorAll('.nav-drop-over,.nav-drop-before,.nav-drop-after').forEach((x) => x.classList.remove('nav-drop-over', 'nav-drop-before', 'nav-drop-after'));
      dropMode = '';
    };
    const dropTarget = (e) => {
      const t = dragPid && e.target?.closest?.(dropSel);
      if (!t || t.dataset.dropParent === dragPid) return null;
      const ownBranch = document.getElementById(`nav-branch-${dragPid}`);
      if (ownBranch && ownBranch.contains(t)) return null;
      return t;
    };
    const zoneFor = (t, e) => {
      if (!('dropParent' in t.dataset)) return 'root';
      const rect = t.getBoundingClientRect();
      if (!rect.height || (!e.clientY && !e.clientX)) return 'inside';
      const ratio = (e.clientY - rect.top) / rect.height;
      if (ratio < 0.25) return 'before';
      if (ratio > 0.75) return 'after';
      return 'inside';
    };
    sb.addEventListener('dragstart', (e) => { const a = e.target?.closest?.('a[data-page-id]'); if (a) { dragPid = a.dataset.pageId; e.dataTransfer?.setData('text/plain', dragPid); } });
    sb.addEventListener('dragend', () => { dragPid = ''; clearDrop(); });
    sb.addEventListener('dragover', (e) => {
      const t = dropTarget(e);
      if (!t) { clearDrop(); return; }
      e.preventDefault();
      const z = zoneFor(t, e);
      if (dropMode !== z || !t.classList.contains(z === 'before' ? 'nav-drop-before' : z === 'after' ? 'nav-drop-after' : 'nav-drop-over')) {
        clearDrop();
        dropMode = z;
        t.classList.add(z === 'before' ? 'nav-drop-before' : z === 'after' ? 'nav-drop-after' : 'nav-drop-over');
      }
    });
    sb.addEventListener('dragleave', (e) => {
      const t = e.target?.closest?.(dropSel);
      if (t && !t.contains(e.relatedTarget)) t.classList.remove('nav-drop-over', 'nav-drop-before', 'nav-drop-after');
    });
    sb.addEventListener('drop', (e) => {
      const t = dropTarget(e);
      if (!t) return;
      e.preventDefault();
      const z = zoneFor(t, e);
      clearDrop();
      const pid = dragPid; dragPid = '';
      let body;
      if (z === 'root') {
        body = { parent_page_id: null };
      } else if (z === 'inside') {
        body = { parent_page_id: t.dataset.dropParent };
      } else {
        const wrap = t.closest('.nav-row-wrap[data-row-page-id]');
        const parentPid = wrap?.parentElement?.dataset?.lazyChildren || null;
        let afterId = t.dataset.dropParent;
        if (z === 'before') {
          afterId = '';
          let cur = wrap?.previousElementSibling;
          while (cur) {
            if (cur.matches?.('.nav-row-wrap[data-row-page-id]') && cur.dataset.rowPageId !== pid) {
              afterId = cur.dataset.rowPageId;
              break;
            }
            cur = cur.previousElementSibling;
          }
        }
        body = { parent_page_id: parentPid, after_page_id: afterId };
      }
      patch(pg(pid), body)
        .then((r) => (r?.workspace_id && r.workspace_id !== bootstrap.workspace_id && r.workspace_slug ? location.assign(pageHref(r.workspace_slug, pid)) : location.reload())).catch(fail);
    });
  }
  const wsId = bootstrap?.workspace_id || '';
  const tree = document.getElementById('tree-pages');
  const curPageId = bootstrap?.page_id || '';
  try {
    const prevPageId = sessionStorage.getItem(LAST_PAGE_KEY) || '';
    if (curPageId && curPageId !== prevPageId) uncollapsePage(wsId, curPageId);
    sessionStorage.setItem(LAST_PAGE_KEY, curPageId);
  } catch {}
  applyCollapsedState(tree, wsId);
  restoreSidebarScroll(sb, wsId);

  try {
    if (sessionStorage.getItem(FOCUS_CONTENT_KEY) === '1') {
      sessionStorage.removeItem(FOCUS_CONTENT_KEY);
      sessionStorage.removeItem(SB_FOCUS_KEY);
      focusPageContent();
    } else if (sessionStorage.getItem(SB_FOCUS_KEY) === 'tree') {
      sessionStorage.removeItem(SB_FOCUS_KEY);
      tree?.querySelector('a.nav-item.active')?.focus({ preventScroll: true });
    }
  } catch {}

  const sc = sb.querySelector('.sidebar-scroll');
  let scrollTimer = null;
  sc?.addEventListener('scroll', () => {
    clearTimeout(scrollTimer);
    scrollTimer = setTimeout(() => saveSidebarScroll(sb, wsId), 80);
  }, { passive: true });
  sb.addEventListener('click', (e) => {
    const link = e.target.closest?.('a[href]');
    if (!link) return;
    saveSidebarScroll(sb, wsId);
    if (tree?.contains(link)) {
      const pid = link.dataset.pageId || '';
      uncollapsePage(wsId, pid);
      const toggle = link.closest('.nav-row-wrap')?.querySelector('[data-lazy-expand]');
      if (link.classList.contains('active') && toggle?.getAttribute('aria-expanded') === 'false') {
        handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
      }
      if (e.detail > 0) {
        try {
          sessionStorage.setItem(SB_FOCUS_KEY, 'tree');
          sessionStorage.removeItem(FOCUS_CONTENT_KEY);
        } catch {}
      }
    }
  });
  window.addEventListener('pagehide', () => saveSidebarScroll(sb, wsId));

  tree?.addEventListener('keydown', (e) => {
    const rowWrap = e.target.closest?.('.nav-row-wrap');
    const rowLink = rowWrap?.querySelector('a.nav-item');
    const moreBtn = e.target.closest?.('button.nav-load-more');
    const current = moreBtn || rowLink;
    if (!current) return;

    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End') {
      const items = visibleTreeItems(tree);
      const idx = items.indexOf(current);
      if (!items.length || idx < 0) return;
      e.preventDefault();
      const nextIdx = e.key === 'Home' ? 0
        : e.key === 'End' ? items.length - 1
          : e.key === 'ArrowDown' ? Math.min(items.length - 1, idx + 1)
            : Math.max(0, idx - 1);
      const target = items[nextIdx];
      if (target && target !== current) {
        target.focus();
        target.scrollIntoView({ block: 'nearest' });
      }
      return;
    }

    if (e.key === 'Enter' && rowLink && !e.target.closest('button')) {
      saveSidebarScroll(sb, wsId);
      uncollapsePage(wsId, rowLink.dataset.pageId || '');
      if (rowLink.classList.contains('active')) {
        e.preventDefault();
        const actToggle = rowWrap?.querySelector('[data-lazy-expand]');
        if (actToggle?.getAttribute('aria-expanded') === 'false') {
          handleSidebarLazy(actToggle, { bootstrap, get, el, fail, pageHref });
        }
        focusPageContent();
        return;
      }
      try {
        sessionStorage.setItem(FOCUS_CONTENT_KEY, '1');
        sessionStorage.removeItem(SB_FOCUS_KEY);
      } catch {}
      return;
    }

    const toggle = rowWrap?.querySelector('[data-lazy-expand]');
    if (e.key === 'ArrowRight') {
      e.preventDefault();
      if (!toggle) return;
      if (toggle.getAttribute('aria-expanded') === 'false') {
        handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
      } else {
        const firstKid = rowWrap.nextElementSibling?.querySelector('a.nav-item');
        if (firstKid) {
          firstKid.focus();
          firstKid.scrollIntoView({ block: 'nearest' });
        }
      }
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault();
      if (toggle && toggle.getAttribute('aria-expanded') === 'true') {
        handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
      } else {
        const parentBox = (rowWrap || moreBtn)?.closest('.nav-nested[data-lazy-children]');
        const parentLink = parentBox?.previousElementSibling?.querySelector('a.nav-item');
        if (parentLink) {
          parentLink.focus();
          parentLink.scrollIntoView({ block: 'nearest' });
        }
      }
    }
  });
}

export async function syncSidebarTree({ bootstrap, get, el, pageHref }) {
  const sb = document.getElementById('sidebar');
  const sc = sb?.querySelector('.sidebar-scroll');
  const tree = document.getElementById('tree-pages');
  const wsId = bootstrap?.workspace_id || '';
  const wsSlug = bootstrap?.workspace_slug || '';
  if (!tree || !wsId || !wsSlug || document.querySelector('.nav-item.is-dragging')) return;
  const seq = ++treeSyncSeq;
  const windowed = tree.dataset.windowed === '1' || !!tree.querySelector('[data-lazy-more-root]');
  const enc = encodeURIComponent;

  const fetchPaged = async (parentId, minCount) => {
    const pages = [];
    let offset = 0;
    let hasMore = false;
    let nextOffset = 0;
    for (let pageNo = 0; pageNo < 20; pageNo += 1) {
      const res = await get(`/api/v1/pages?workspace_id=${enc(wsId)}&parent_id=${enc(parentId)}&limit=100&offset=${offset}`);
      if (seq !== treeSyncSeq || !res) return null;
      pages.push(...(res.pages || []));
      hasMore = Boolean(res.has_more);
      nextOffset = Number(res.next_offset || 0);
      if (!hasMore || nextOffset <= offset || pages.length >= minCount) break;
      offset = nextOffset;
    }
    return { pages, hasMore, nextOffset };
  };

  const byId = new Map();
  const childrenMap = new Map();
  let roots = [];
  let rootHasMore = false;
  let rootNextOffset = 0;

  if (windowed) {
    const rootCount = [...tree.children].filter((ch) => ch.dataset?.rowPageId).length;
    const rootTarget = Math.max(100, rootCount);
    const expandedBranches = [];
    for (const exp of tree.querySelectorAll('[data-lazy-expand][aria-expanded="true"]')) {
      const pid = exp.dataset.lazyExpand;
      const box = exp.closest('.nav-row-wrap')?.nextElementSibling;
      if (!pid || !box || box.dataset.lazyChildren !== pid) continue;
      const childCount = [...box.children].filter((ch) => ch.dataset?.rowPageId).length;
      expandedBranches.push({ pid, minCount: Math.max(100, childCount) });
    }
    let rootRes;
    let branchResults;
    try {
      [rootRes, ...branchResults] = await Promise.all([
        fetchPaged('root', rootTarget),
        ...expandedBranches.map((b) => fetchPaged(b.pid, b.minCount).catch(() => null)),
      ]);
    } catch {
      return;
    }
    if (seq !== treeSyncSeq || !rootRes) return;
    roots = rootRes.pages;
    rootHasMore = rootRes.hasMore;
    rootNextOffset = rootRes.nextOffset;
    for (const pg of roots) byId.set(pg.id, pg);
    expandedBranches.forEach(({ pid }, idx) => {
      const br = branchResults[idx];
      if (!br) return;
      for (const pg of br.pages) byId.set(pg.id, pg);
      if (br.pages.length) childrenMap.set(pid, br.pages);
      const parentPg = byId.get(pid);
      if (parentPg) {
        parentPg.has_more_children = br.hasMore;
        parentPg.next_children_offset = br.nextOffset;
      }
    });
  } else {
    let res;
    try {
      res = await get(`/api/v1/pages?workspace_id=${enc(wsId)}`);
    } catch {
      return;
    }
    if (seq !== treeSyncSeq || !res) return;
    const pages = res.pages || [];
    for (const pg of pages) byId.set(pg.id, pg);
    for (const pg of pages) {
      if (pg.parent_page_id && byId.has(pg.parent_page_id)) {
        let list = childrenMap.get(pg.parent_page_id);
        if (!list) { list = []; childrenMap.set(pg.parent_page_id, list); }
        list.push(pg);
      } else {
        roots.push(pg);
      }
    }
  }

  if (document.querySelector('.nav-item.is-dragging')) return;
  const frag = document.createDocumentFragment();
  if (!roots.length) {
    frag.append(el('div', { className: 'nav-empty' }, 'No pages yet'));
  } else {
    for (const pg of roots) frag.append(renderSidebarBranch(pg, { bootstrap, el, pageHref, childrenMap }));
    if (windowed && rootHasMore && rootNextOffset > 0) {
      frag.append(el('button', {
        className: 'nav-load-more',
        type: 'button',
        dataset: { lazyMoreRoot: String(rootNextOffset) },
      }, 'Load more pages…'));
    }
  }

  const liveScroll = sc ? sc.scrollTop : 0;
  const ae = document.activeElement;
  const focusedWrap = ae && tree.contains(ae) ? ae.closest('.nav-row-wrap') : null;
  const focusedPid = focusedWrap?.dataset?.rowPageId || '';
  const focusedSel = ae?.matches?.('[data-lazy-expand]') ? '[data-lazy-expand]' : 'a.nav-item';

  tree.replaceChildren(frag);
  applyCollapsedState(tree, wsId);
  if (focusedPid) {
    const targetRow = [...tree.querySelectorAll('.nav-row-wrap')].find((r) => r.dataset.rowPageId === focusedPid);
    targetRow?.querySelector(focusedSel)?.focus({ preventScroll: true });
  }
  if (sc) {
    sc.scrollTop = liveScroll;
    saveSidebarScroll(sb, wsId);
  }

  const favs = document.getElementById('nav-favorites');
  if (favs) {
    for (const item of [...favs.querySelectorAll('a.nav-item[data-page-id]')]) {
      const pid = item.dataset.pageId;
      const pg = byId.get(pid);
      if (pg) {
        const lbl = item.querySelector('.nav-label');
        if (lbl) lbl.textContent = pg.title || 'Untitled';
        const ic = item.querySelector('.nav-icon');
        if (ic) ic.replaceChildren(pg.icon || makePageIcon());
      } else if (!windowed) {
        item.remove();
      }
    }
  }
  for (const link of document.querySelectorAll('#breadcrumbs a[href*="/p/"]')) {
    const m = /\/p\/([^/?#]+)/.exec(link.getAttribute('href') || '');
    const pid = m ? decodeURIComponent(m[1]) : '';
    const pg = pid ? byId.get(pid) : null;
    if (pg) link.textContent = pg.title || 'Untitled';
  }
  if (bootstrap?.page_id && byId.has(bootstrap.page_id)) {
    syncPageHeader(byId.get(bootstrap.page_id), bootstrap);
  }
}

export function initInlineTitle({ h1, bootstrap, patch, pg, pageSel, emit, selectAllText, showToast, fail, opt }) {
  if (!h1) return;
  h1.setAttribute('contenteditable', 'plaintext-only');
  h1.dataset.initialTitle = (h1.dataset.initialTitle || h1.textContent || 'Untitled').trim() || 'Untitled';
  let saving = false;
  if (h1.dataset.initialTitle === 'Untitled' && !document.querySelector('#page-blocks .block[data-block-id]')) selectAllText(h1);
  h1.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' || e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) { e.preventDefault(); emit('metis:focus-first-block'); }
    else if (e.key === 'Escape') { e.preventDefault(); h1.textContent = h1.dataset.initialTitle || 'Untitled'; h1.blur(); }
  }, opt);
  h1.addEventListener('blur', async () => {
    if (saving) return;
    const nextTitle = (h1.textContent || '').replace(/\s+/g, ' ').trim() || 'Untitled';
    h1.textContent = nextTitle;
    const prevTitle = h1.dataset.initialTitle || 'Untitled';
    if (nextTitle === prevTitle) return;
    const pageId = h1.dataset.pageId || bootstrap.page_id;
    if (!pageId) return;
    saving = true;
    const req = patch(pg(pageId), { title: nextTitle });
    emit('metis:title-saving', { pageId, promise: req });
    try {
      const res = await req;
      const saved = (res?.page?.title || nextTitle).trim() || 'Untitled';
      h1.dataset.initialTitle = h1.textContent = saved;
      const crumb = document.querySelector('#breadcrumbs .crumb-current');
      if (crumb) crumb.textContent = saved;
      for (const lbl of document.querySelectorAll(`.sidebar ${pageSel(pageId)} .nav-label`)) lbl.textContent = saved;
      document.title = `${saved} — Metis`;
      const v = res?.page?.version;
      if (v) {
        const pill = document.getElementById('page-version-pill');
        if (pill) {
          pill.textContent = 'Saved';
          pill.className = 'meta-pill sync-synced';
          pill.dataset.pageVersion = v;
          pill.dataset.syncState = 'synced';
        }
        emit('metis:page-version', { pageId, version: v });
      }
      showToast('Renamed page');
    } catch (err) { h1.textContent = prevTitle; fail(err); }
    finally { saving = false; }
  }, opt);
}

export default {
  initSidebarTree,
  handleSidebarLazy,
  syncSidebarTree,
  syncPageHeader,
  initFuzzyPickers,
  initInlineTitle,
};
