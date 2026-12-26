// D1 Chrome island: theme, density, sidebar collapse, workspace switcher,
// new page, favorite toggle, inline page title rename, and <=1024px mobile drawer.

import { del, errMsg, get, getCSRFToken, patch, post, remotePrefix, request, scopeUrl, withRetry } from '../js/api.js';
import { $, $$, aria, ask, avatarClass, clearChildren, copyText, el, emit, enc, focusElement, hit, on, readBootstrap, selectAllText, setCE } from '../js/dom.js';
import { sendPresence, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

const bootstrap = readBootstrap(), htmlEl = document.documentElement, isDesk = bootstrap.is_standalone || location.protocol === 'wails:', fail = (err, m = 'Request failed') => showToast(errMsg(err, m)), fed = () => import('/static/blocks/federation/index.js'), tree = (fn, ...a) => import(htmlEl.dataset.treeSrc || '/static/blocks/sidebar/tree.js').then((m) => m.default[fn](...a)), exp = () => import('/static/blocks/export/page-png.js'), cov = (fn, ...a) => import('/static/blocks/cover/index.js').then((m) => m.default[fn](...a)).catch(fail), ico = (fn, ...a) => import('/static/blocks/emoji/index.js').then((m) => m.default[fn](...a)).catch(fail), tpl = (fn, ...a) => import('/static/blocks/templates/index.js').then((m) => m.default[fn](...a)).catch(fail);
const pageHref = (slug, id) => scopeUrl(`/w/${enc(slug)}/p/${enc(id)}`), goHome = (s) => location.assign(scopeUrl(`/w/${enc(s || '')}/home`)), pg = (id, s = '') => `/api/v1/pages/${enc(id)}${s}`, pageSel = (id) => `.nav-item[data-page-id="${CSS.escape(id)}"]`, isOn = (b, a = 'aria-pressed') => b?.getAttribute(a) === 'true', patchPref = (p) => patch('/api/v1/me/preferences', p);
const goPage = (p) => p.then((r) => { const id = r?.page?.id || r?.id; if (id && bootstrap.workspace_slug) location.assign(pageHref(bootstrap.workspace_slug, id)); else showToast('Created'); }).catch(fail);
const mkPage = (extra = {}, btnEl = null) => {
  if (btnEl) btnEl.disabled = true;
  goPage(post('/api/v1/pages', { workspace_id: bootstrap.workspace_id || undefined, title: 'Untitled', ...extra })).finally(() => { if (btnEl) btnEl.disabled = false; });
};
const copyMsg = (u, msg = 'Link copied') => u && copyText(u).then((ok) => (showToast(ok ? msg : 'Copy failed'), ok));
const DARK_THEMES = new Set(['dark', 'twilight', 'ash', 'slate', 'blackout', 'forest', 'midnight']);
const VALID_THEMES = new Set(['light', 'linen', 'chalk', 'papyrus', 'dusk', 'sage', 'rose', ...DARK_THEMES]);
const lsTheme = (d, v) => { try { const k = `metis:theme-${d ? 'd' : 'l'}`; return v ? localStorage.setItem(k, v) : localStorage.getItem(k); } catch {} };
let pageAC = null, shellReady = Promise.resolve();

function bindMenuToggle(trigger, menu, focusFirst = false, opt = undefined) {
  const items = () => $$('[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])', menu).filter((n) => !n.hidden);
  const syncTabs = (act = null) => { for (const m of $$('[role^="menuitem"]', menu)) m.tabIndex = m === act ? 0 : -1; };
  const focusAt = (idx) => {
    const list = items();
    if (!list.length) return;
    const t = list[((idx % list.length) + list.length) % list.length];
    syncTabs(t);
    focusElement(t);
  };
  const setOpen = (open, focusItem = focusFirst, idx = 0) => {
    menu.hidden = !open;
    aria(trigger, 'expanded', open);
    if (open) { syncTabs(); if (focusItem) focusAt(idx); }
  };
  syncTabs();
  trigger.addEventListener('click', (e) => { e.stopPropagation(); setOpen(menu.hidden, e.detail === 0); }, opt);
  trigger.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    e.preventDefault();
    const n = e.key === 'ArrowUp' ? -1 : 0;
    if (menu.hidden) setOpen(true, true, n);
    else focusAt(n);
  }, opt);
  menu.addEventListener('keydown', (e) => {
    if (e.key === 'Tab') { setOpen(false); return; }
    const d = { ArrowDown: 1, ArrowUp: -1, Home: -99, End: 99 }[e.key];
    if (!d) return;
    e.preventDefault();
    const list = items(), i = list.indexOf(document.activeElement);
    focusAt(d === -99 ? 0 : d === 99 ? list.length - 1 : i < 0 ? (d < 0 ? -1 : 0) : i + d);
  }, opt);
  document.addEventListener('click', (e) => {
    if (menu.hidden || menu.contains(e.target) || trigger.contains(e.target)) return;
    const hadFocus = menu.contains(document.activeElement) && !hit(e, 'a,button,input,select,textarea,[tabindex],[contenteditable]');
    setOpen(false);
    if (hadFocus) focusElement(trigger);
  }, opt);
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !menu.hidden) { e.preventDefault(); e.stopPropagation(); setOpen(false); focusElement(trigger); } }, opt);
  return setOpen;
}

function applyTheme(pref) {
  const resolved = VALID_THEMES.has(pref) ? pref : (window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
  const dark = DARK_THEMES.has(resolved);
  if (VALID_THEMES.has(pref)) lsTheme(dark, resolved);
  const name = ($(`#theme-menu [data-pick-theme="${resolved}"] .theme-menu-label`)?.textContent || resolved).trim();
  htmlEl.classList.add('theme-switching');
  htmlEl.dataset.theme = resolved;
  htmlEl.dataset.themeTone = dark ? 'dark' : 'light';
  void htmlEl.offsetHeight;
  htmlEl.classList.remove('theme-switching');
  const tb = $('#toggle-theme');
  if (tb) {
    aria(tb, 'pressed', dark);
    if (!tb.getAttribute('aria-label')) tb.setAttribute('aria-label', 'Dark theme');
    tb.title = name;
  }
  const label = $('#theme-label');
  if (label) label.textContent = name;
  const act = VALID_THEMES.has(pref) ? pref : 'system';
  for (const b of $$('#theme-menu [data-pick-theme]')) {
    const on = b.dataset.pickTheme === act;
    b.classList.toggle('active', on);
    aria(b, 'checked', on);
    if (b.lastElementChild) b.lastElementChild.textContent = on ? '✓' : '';
  }
  for (const c of $$('.theme-swatch-card[data-pick-theme]')) {
    const on = c.dataset.pickTheme === act;
    c.classList.toggle('is-active', on);
    aria(c, 'pressed', on);
  }
  const sel = $('#pref_theme');
  if (sel && sel.value !== act) sel.value = act;
}

const pickTheme = (next) => {
  const prev = bootstrap.theme || 'system';
  if (!next || next === prev) return;
  applyTheme(next);
  bootstrap.theme = next;
  patchPref({ theme: next }).catch((err) => { applyTheme(prev); bootstrap.theme = prev; fail(err); });
};

const toggleWidth = () => {
  const prev = htmlEl.dataset.width === 'fluid' ? 'fluid' : 'fixed', next = prev === 'fluid' ? 'fixed' : 'fluid';
  const set = (v) => {
    htmlEl.dataset.width = v;
    const f = v === 'fluid';
    aria($('#toggle-width'), 'pressed', f);
    const m = $('[data-paction="width"]');
    if (m) m.textContent = f ? 'Fixed width' : 'Full width';
  };
  set(next);
  patchPref({ width: next }).catch((err) => { set(prev); fail(err); });
};

function boot() {
  htmlEl.classList.add('js');
  try {
    const sc = $('#sidebar .sidebar-scroll'), v = sessionStorage.getItem(`metis:sb-scroll:${bootstrap.workspace_id || 'default'}`);
    if (sc && v !== null && v !== '') { const n = Number(v); if (Number.isFinite(n) && n >= 0) sc.scrollTop = n; }
  } catch {}
  // Theme, density, and editor width toggles
  const initialPref = bootstrap.theme || htmlEl.dataset.theme || 'system';
  bootstrap.theme = initialPref;
  applyTheme(initialPref);
  window.matchMedia?.('(prefers-color-scheme: dark)').addEventListener('change', () => { if (bootstrap.theme === 'system') applyTheme('system'); });
  $('#toggle-theme')?.addEventListener('click', () => {
    const d = htmlEl.dataset.themeTone !== 'dark', s = lsTheme(d);
    pickTheme(s && VALID_THEMES.has(s) && DARK_THEMES.has(s) === d ? s : (d ? 'dark' : 'light'));
  });
  const tBtn = $('#toggle-theme-menu'), tMenu = $('#theme-menu');
  if (tBtn && tMenu) {
    const setTOpen = bindMenuToggle(tBtn, tMenu, true);
    on(tMenu, 'click', '[data-pick-theme]', (_e, it) => { setTOpen(false); pickTheme(it.dataset.pickTheme); });
  }
  on(document, 'click', '.theme-swatch-card[data-pick-theme]', (_e, c) => pickTheme(c.dataset.pickTheme));
  on(document, 'change', '#pref_theme', (_e, s) => pickTheme(s.value));
  const dBtn = $('#toggle-density'), dMenu = $('#density-menu');
  if (dBtn && dMenu) {
    const setDOpen = bindMenuToggle(dBtn, dMenu, true);
    const setD = (v) => {
      htmlEl.dataset.density = v;
      for (const b of $$('[data-pick-density]', dMenu)) {
        const active = b.dataset.pickDensity === v;
        b.classList.toggle('active', active);
        aria(b, 'checked', active);
        if (b.lastElementChild) b.lastElementChild.textContent = active ? '✓' : '';
        if (active && $('#density-label')) $('#density-label').textContent = b.firstElementChild?.textContent || 'Compact';
      }
    };
    on(dMenu, 'click', '[data-pick-density]', (_e, it) => {
      setDOpen(false);
      const prev = htmlEl.dataset.density || 'compact', next = it.dataset.pickDensity;
      if (!next || next === prev) return;
      setD(next);
      patchPref({ density: next }).catch((err) => { setD(prev); fail(err); });
    });
  }

  // Sidebar collapse & tree toggles
  on(document, 'click', '[data-collapsible] .nav-section-header', (_e, btn) => {
    const group = btn.closest('[data-collapsible]');
    if (!group) return;
    aria(btn, 'expanded', !group.classList.toggle('collapsed'));
    const state = {};
    for (const g of $$('[data-collapsible]')) if (g.dataset.collapsible) state[g.dataset.collapsible] = g.classList.contains('collapsed');
    patchPref({ sidebar_collapsed: state }).catch(() => {});
  });

  // New page / template / database split button
  const ctxExtra = () => (bootstrap.active_parent_page_id ? { parent_page_id: bootstrap.active_parent_page_id } : {});
  $('#new-page-form')?.addEventListener('submit', (e) => { e.preventDefault(); mkPage(ctxExtra(), $('#btn-new-page')); });
  const newTrig = $('#btn-new-menu'), newMenu = $('#new-page-menu');
  if (newTrig && newMenu) {
    const setNewOpen = bindMenuToggle(newTrig, newMenu, true);
    on(newMenu, 'click', '[data-tpl]', (_e, it) => { setNewOpen(false); mkPage({ ...ctxExtra(), template: it.dataset.tpl, ...(it.dataset.kind ? { kind: it.dataset.kind } : {}), title: '' }, it); });
    on(newMenu, 'click', '[data-open-tpl-gallery]', () => { setNewOpen(false); tpl('openTemplateGallery', { bootstrap, get, post, patch, del, fail, showToast, ask, opener: newTrig, mkPage: (ex, b) => mkPage({ ...ctxExtra(), ...ex }, b) }); });
  }

  // Tablist arrow navigation
  on(document, 'keydown', '[role="tablist"] [role="tab"]', (e, tab) => {
    const d = { ArrowRight: 1, ArrowLeft: -1, Home: -99, End: 99 }[e.key];
    if (!d) return;
    const tabs = $$('[role="tab"]:not([disabled])', tab.closest('[role="tablist"]')), idx = tabs.indexOf(tab);
    if (idx < 0 || tabs.length < 2) return;
    e.preventDefault();
    const next = tabs[d === -99 ? 0 : d === 99 ? tabs.length - 1 : (idx + d + tabs.length) % tabs.length];
    if (next) { focusElement(next); next.click(); }
  });

  // Desktop print / external links / file open & optional multi-tab strip
  if (isDesk) fed().then((m) => m.default.initDesktop({ post, showToast, fail })).catch(fail);
  if (isDesk || new URLSearchParams(location.search).get('desktop_tabs') === '1' || localStorage.getItem('metis_tabs') === '1') {
    import('/static/blocks/tabs/index.js').then((m) => m.default.initDesktopTabs({ bootstrap, post, showToast, fail })).catch(fail);
  }

  on(document, 'click', 'a[href="#main-content"]', (e) => {
    const m = $('#main-content');
    if (!m) return;
    e.preventDefault();
    if (!m.hasAttribute('tabindex')) m.tabIndex = -1;
    focusElement(m);
    m.scrollIntoView?.({ block: 'start' });
  });

  initWorkspaceSwitcher(); initMobileDrawer();
  if ($('#delete-workspace-confirm,[data-copy-target],[data-member-role-select],#btn-export-workspace,#form-import-workspace,#oidc-directory-panel,#settings-remotes-panel')) {
    fed().then((m) => m.default.initSettings({ get, post, patch, del, fail, goHome, showToast, copyMsg, bootstrap, isDesk, enc, scopeUrl })).catch(fail);
  }
  if (bootstrap.user_id || bootstrap.workspace_id) shellReady = fed().then((m) => m.default.initRealtimeShell({ bootstrap, get, el, emit, enc, showToast, pageHref })).catch(() => {});
  initSidebarChrome();
  rebindPageChrome();
  (window.__metisNav ??= {}).rebind = rebindPageChrome;
}

function initWorkspaceSwitcher() {
  const trigger = $('#ws-switcher'), menu = $('#ws-menu');
  if (!trigger || !menu) return;
  const setOpen = bindMenuToggle(trigger, menu, true);
  const loadFed = (skipProbe = false) => fed()
    .then((m) => m.default.initSwitcher({ get, post, del, fail, goHome, showToast, trigger, menu, setOpen, wsModal: $('#new-ws-modal'), wsForm: $('#new-ws-form'), bootstrap, skipProbe }))
    .catch(fail);
  trigger.addEventListener('pointerenter', () => loadFed(true), { once: true });
  trigger.addEventListener('focus', () => loadFed(true), { once: true });
  trigger.addEventListener('click', () => loadFed(false));
  trigger.addEventListener('keydown', (e) => { if (e.key === 'ArrowDown' || e.key === 'ArrowUp') loadFed(false); }, { once: true });
}

function initMobileDrawer() {
  const sb = $('#sidebar'), mq = window.matchMedia?.('(max-width: 1024px)');
  if (!sb) return;
  const syncMob = () => {
    if ((mq ? mq.matches : window.innerWidth <= 1024) && !sb.classList.contains('mobile-open')) {
      sb.inert = true; sb.setAttribute('aria-hidden', 'true'); sb.removeAttribute('role'); sb.removeAttribute('aria-label');
    }
  };
  syncMob();
  if (mq?.matches) fed().then((m) => m.default.initMobileDrawer(true)).catch(fail);
  mq?.addEventListener?.('change', () => { syncMob(); fed().then((m) => m.default.initMobileDrawer(true)).catch(fail); });
  on(document, 'click', '#mobile-menu-btn', () => {
    if (window.innerWidth <= 1024) emit('metis:close-drawer');
    fed().then((m) => m.default.toggleMobileDrawer()).catch(fail);
  });
}

function initShareModal() {
  const modal = $('#share-modal'), openBtn = $('#open-share');
  if (!modal || !openBtn) return;
  let lastTrigger = null, ready = null;
  const load = () => (ready ??= exp().then((m) => m.initShareModal({
    modal, openBtn, getLastTrigger: () => lastTrigger, clearTrigger: () => { lastTrigger = null; },
    bootstrap, pg, isOn, enc, patch, post, del, fail, showToast, copyMsg,
  })).catch((err) => { ready = null; fail(err); }));
  openBtn.addEventListener('click', () => { lastTrigger = openBtn; if (!modal.open) modal.showModal(); load(); });
}

const openMove = (pid = bootstrap.page_id, opener = null) => pid && fed().then((m) => m.default.openTransferModal({ pid, opener }, { bootstrap, get, post, fail, showToast, enc })).catch(fail);

function bindPagePresence(opt) {
  const stack = $('#topbar-presence-stack'), uid = bootstrap.user_id, pageTopic = bootstrap.page_id ? `page:${bootstrap.page_id}` : '';
  clearChildren(stack);
  if (!pageTopic) return;
  const avPalette = ['av-l', 'av-e', 'av-h', 'av-m'], ping = () => !document.hidden && sendPresence(pageTopic);
  const isList = stack && (stack.tagName === 'UL' || stack.tagName === 'OL');
  const itemTag = isList ? 'li' : 'span';
  if (stack && !isList) stack.setAttribute('role', 'list');
  shellReady.then(() => {
    if (opt.signal.aborted) return;
    const unsub = subscribeRealtime([pageTopic], (f) => {
      if (f.type === 'presence' && stack && Array.isArray(f.users) && f.topic === pageTopic) {
        clearChildren(stack);
        const peers = f.users.filter((u) => u?.id && u.id !== uid);
        peers.slice(0, 4).forEach((u, i) => {
          const n = (u.name || 'Member').trim();
          const cls = avPalette.includes(u.color) ? u.color : (u.color && !String(u.color).startsWith('#') ? avatarClass(u.color) : avPalette[i % 4]);
          stack.append(el(itemTag, { className: `avatar-dot ${cls}`, ...(isList ? {} : { role: 'listitem' }), title: n },
            el('span', { 'aria-hidden': 'true', textContent: (n[0] || 'M').toUpperCase() }),
            el('span', 'sr-only', n)));
        });
        if (peers.length > 4) {
          const m = peers.length - 4;
          stack.append(el(itemTag, { className: 'avatar-dot av-overflow', ...(isList ? {} : { role: 'listitem' }), title: `${m} more` },
            el('span', { 'aria-hidden': 'true', textContent: `+${m}` }),
            el('span', 'sr-only', `${m} more active members`)));
        }
      } else if (f.type === 'subscribed') ping();
    });
    const iv = setInterval(ping, 25000);
    document.addEventListener('visibilitychange', ping, opt);
    opt.signal.addEventListener('abort', () => { unsub(); clearInterval(iv); });
    ping();
  });
}

function initSidebarChrome() {
  const openCtx = (e, link, keyboard = false) => {
    let pid = link?.dataset?.pageId || '';
    const href = link?.getAttribute('href') || '';
    if (!pid && !keyboard && bootstrap.page_id && hit(e, '.page-canvas,.page-header,.breadcrumbs') && !hit(e, '[contenteditable="true"],input,textarea,select,pre,code,canvas,.block-plugin-body,a,button') && !String(window.getSelection?.() || '').trim()) {
      pid = bootstrap.page_id;
    }
    if (!pid) return;
    e.preventDefault();
    const rowEl = link?.closest('.nav-row-wrap') || link || null;
    fed().then((m) => m.default.openPageContextMenu(e, { pid, href, rowEl, opener: link || document.activeElement, keyboard }, { bootstrap, get, post, patch, del, fail, showToast, copyText, ask, mkPage, goPage, goHome, pg, pageHref, enc, getCSRFToken, openMove })).catch(fail);
  };
  document.addEventListener('contextmenu', (e) => openCtx(e, hit(e, 'a[data-page-id]') || $('a[data-page-id]', hit(e, '.nav-row-wrap'))));
  const sb = $('#sidebar');
  if (!sb) return;
  sb.addEventListener('keydown', (e) => {
    if (e.key !== 'ContextMenu' && !(e.shiftKey && e.key === 'F10')) return;
    const link = hit(e, 'a[data-page-id]') || $('a[data-page-id]', hit(e, '.nav-row-wrap'));
    if (link?.dataset?.pageId) openCtx(e, link, true);
  });
  const stop = (e) => { e.preventDefault(); e.stopPropagation(); };
  tree('initSidebarTree', { sb, bootstrap, get, patch, el, fail, pageHref, pg }).catch(() => {});
  on(sb, 'click', '[data-lazy-expand],[data-lazy-more-root],[data-lazy-more-parent],[data-tree-collapse-all]', (e, b) => {
    stop(e);
    tree('handleSidebarLazy', b, { bootstrap, get, el, fail, pageHref }).catch(fail);
  });
  on(sb, 'click', '[data-quick-new-root],[data-quick-new-parent]', (e, b) => {
    stop(e);
    mkPage('quickNewParent' in b.dataset ? { parent_page_id: b.dataset.quickNewParent } : {});
  });
}

function rebindPageChrome() {
  if (pageAC) {
    pageAC.abort();
    for (const k in bootstrap) delete bootstrap[k];
    Object.assign(bootstrap, readBootstrap());
  }
  pageAC = new AbortController();
  const opt = { signal: pageAC.signal };
  const mc = $('#main-content');
  if (mc && !mc.hasAttribute('tabindex')) mc.tabIndex = -1;
  bootstrap.theme = bootstrap.theme || htmlEl.dataset.theme || 'system';

  $('#toggle-width')?.addEventListener('click', toggleWidth, opt);
  const favBtn = $('#btn-favorite-page');
  favBtn?.addEventListener('click', () => {
    const id = favBtn.dataset.pageId || bootstrap.page_id;
    if (!id) return;
    const prev = isOn(favBtn), next = !prev, sel = pageSel(id);
    const setFav = (v) => {
      aria(favBtn, 'pressed', v);
      favBtn.classList.toggle('is-favorited', v);
      const list = $('#nav-favorites'), item = $(sel, list);
      if (v && !item) list?.append(el('a', { className: 'nav-item active', href: pageHref(bootstrap.workspace_slug, id), dataset: { pageId: id } }, el('span', 'nav-item-left', $(`#sidebar [data-row-page-id="${CSS.escape(id)}"] .nav-icon`)?.cloneNode(true), el('span', 'nav-label', $('#page-title-h1')?.textContent.trim() || 'Untitled'))));
      else if (!v) item?.remove();
    };
    setFav(next);
    withRetry(() => patch(pg(id, '/state'), { favorited: next })).then(() => showToast(next ? 'Added to favorites' : 'Removed from favorites')).catch((err) => { setFav(prev); fail(err); });
  }, opt);

  const watchBtn = $('#btn-watch-page');
  const setWatch = (v) => {
    if (watchBtn) {
      aria(watchBtn, 'pressed', v);
      watchBtn.classList.toggle('is-watching', v);
      const lbl = v ? 'Stop watching page' : 'Watch page for edits';
      watchBtn.setAttribute('aria-label', lbl);
      watchBtn.title = lbl;
    }
    const m = $('[data-paction="watch"]');
    if (m) {
      m.dataset.watching = v ? '1' : '0';
      m.textContent = v ? 'Stop watching' : 'Watch page';
    }
  };
  const toggleWatch = () => {
    const id = watchBtn?.dataset.pageId || bootstrap.page_id;
    if (!id) return;
    const prev = watchBtn ? isOn(watchBtn) : ($('[data-paction="watch"]')?.dataset.watching === '1');
    const next = !prev;
    setWatch(next);
    withRetry(() => (next ? request('PUT', pg(id, '/watch')) : del(pg(id, '/watch'))))
      .then(() => showToast(next ? 'Watching page' : 'Stopped watching page'))
      .catch((err) => { setWatch(prev); fail(err); });
  };
  watchBtn?.addEventListener('click', toggleWatch, opt);
  on(document, 'submit', 'form[data-confirm]', (e, f) => {
    if (f.dataset.confirmed === '1') return;
    e.preventDefault();
    ask(f.dataset.confirm, undefined, e.submitter).then((ok) => {
      if (ok) { f.dataset.confirmed = '1'; f.submit(); }
    });
  }, opt);

  initShareModal();
  const h1 = $('#page-title-h1[data-editable-title]');
  if (h1) { setCE(h1, true); tree('initInlineTitle', { h1, bootstrap, patch, pg, pageSel, emit, selectAllText, showToast, fail, opt }).catch(fail); }
  bindPagePresence(opt);

  const btnEl = $('#page-menu-btn'), menu = $('#page-menu'), expPng = () => exp().then((m) => m.default.exportCurrentPagePNG({ showToast })).catch(fail);
  if (btnEl && menu) {
    const setOpen = bindMenuToggle(btnEl, menu, false, opt);
    on(menu, 'click', '[data-paction]', async (_e, it) => {
      const ae = document.activeElement, opener = !ae || ae === document.body || menu.contains(ae) ? btnEl : ae;
      setOpen(false);
      const act = it.dataset.paction, pid = bootstrap.page_id, slug = bootstrap.workspace_slug;
      if (act === 'width') return toggleWidth();
      if (act === 'watch') return toggleWatch();
      if (act === 'history') return emit('metis:open-history');
      if (act === 'print') return window.print();
      if (act === 'export-png') return expPng();
      if (act === 'export-md' || act === 'export-html') return exp().then((m) => m.default.exportPageDocument(pid, act.slice(7), false, { post, isDesk, showToast, fail })).catch(fail);
      if (act === 'save-template') return tpl('saveCurrentPageAsTemplate', { bootstrap, post, fail, showToast, opener });
      if (act === 'toggle-edit-protect' || act === 'toggle-protect-managers') return fed().then((m) => m.default.togglePageProtection(act, it, { patch, fail, showToast, pageId: pid })).catch(fail);
      if (act === 'copy-link') return copyMsg($('#copy-share-link')?.dataset?.canonicalUrl || location.href);
      if (act === 'move') return openMove(undefined, opener);
      if (act === 'cover') return cov('openPicker');
      if (act === 'archive' && pid) {
        const nextArch = it.dataset.archived !== '1';
        patch(pg(pid), { archived: nextArch }).then(() => location.reload()).catch(fail);
      } else if (act === 'duplicate' && pid) goPage(post(pg(pid, '/duplicate'), {}));
      else if (act === 'subpage' && pid) mkPage({ parent_page_id: pid });
      else if (act === 'delete' && pid && await ask('Move this page to trash?', undefined, opener)) del(pg(pid)).then(() => goHome(slug)).catch(fail);
    });
  }
  if (bootstrap.page_id && new URLSearchParams(location.search).get('export') === 'png') {
    history.replaceState(null, '', location.pathname + location.hash);
    setTimeout(expPng, 450);
  }
  const iconBtn = $('#page-icon-btn'), iconPop = $('#page-icon-picker'), pageHdr = $('#page-header');
  if (pageHdr) on(pageHdr, 'click', '#btn-page-cover,#btn-cover-repos,#btn-cover-remove', (_e, b) => cov(b.id === 'btn-cover-repos' ? 'openReposition' : b.id === 'btn-cover-remove' ? 'removeCover' : 'openPicker'));
  iconBtn?.addEventListener('click', (e) => {
    if (!iconPop) return;
    e.stopPropagation();
    ico('togglePicker', { btn: iconBtn, pop: iconPop, bootstrap, pg, pageSel, patch, showToast, fail });
  });
  if ($('[data-island="audit-log"]')) import('/static/blocks/audit/index.js').then((m) => m.default?.()).catch(fail);
  if (remotePrefix || $('#settings-remotes-panel')) fed().then((m) => m.default.initRemoteOutboxBanner?.()).catch(() => {});
}

boot();
