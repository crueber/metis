// D1 Chrome island: theme, density, sidebar collapse, workspace switcher,
// new page, favorite toggle, inline page title rename, and <=1024px mobile drawer.

import { del, errMsg, get, getCSRFToken, patch, post, remotePrefix, scopeUrl, withRetry } from '../js/api.js';
import { $, $$, aria, ask, btn, clearChildren, copyText, el, emit, enc, focusElement, getFocusable, hit, on, readBootstrap, selectAllText, setCE, setTabActive } from '../js/dom.js';
import { sendPresence, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

const bootstrap = readBootstrap(), htmlEl = document.documentElement, isDesk = bootstrap.is_standalone || location.protocol === 'wails:', fail = (err, m = 'Request failed') => showToast(errMsg(err, m)), fed = () => import('/static/blocks/federation/index.js'), tree = (fn, ...a) => import(htmlEl.dataset.treeSrc || '/static/blocks/sidebar/tree.js').then((m) => m.default[fn](...a)), exp = () => import('/static/blocks/export/page-png.js'), cov = (fn, ...a) => import('/static/blocks/cover/index.js').then((m) => m.default[fn](...a)).catch(fail), ico = (fn, ...a) => import('/static/blocks/emoji/index.js').then((m) => m.default[fn](...a)).catch(fail);
const pageHref = (slug, id) => scopeUrl(`/w/${enc(slug)}/p/${enc(id)}`), goHome = (s) => location.assign(scopeUrl(`/w/${enc(s || '')}/home`)), pg = (id, s = '') => `/api/v1/pages/${enc(id)}${s}`, pageSel = (id) => `.nav-item[data-page-id="${CSS.escape(id)}"]`, isOn = (b, a = 'aria-pressed') => b?.getAttribute(a) === 'true', patchPref = (p) => patch('/api/v1/me/preferences', p);
const goPage = (p) => p.then((r) => { const id = r?.page?.id || r?.id; if (id && bootstrap.workspace_slug) location.assign(pageHref(bootstrap.workspace_slug, id)); else showToast('Created'); }).catch(fail);
const mkPage = (extra = {}, btnEl = null) => {
  if (btnEl) btnEl.disabled = true;
  goPage(post('/api/v1/pages', { workspace_id: bootstrap.workspace_id || undefined, title: 'Untitled', ...extra })).finally(() => { if (btnEl) btnEl.disabled = false; });
};
const copyMsg = (u, msg = 'Link copied') => u && copyText(u).then((ok) => (showToast(ok ? msg : 'Copy failed'), ok));
let lastMobileTrigger = null, pageAC = null;

function bindMenuToggle(trigger, menu, focusFirst = false, opt = undefined) {
  const setOpen = (open, focusItem = focusFirst) => {
    menu.hidden = !open;
    aria(trigger, 'expanded', open);
    if (open && focusItem) focusElement(getFocusable(menu)[0]);
  };
  trigger.addEventListener('click', (e) => { e.stopPropagation(); setOpen(menu.hidden, focusFirst && e.detail === 0); }, opt);
  document.addEventListener('click', (e) => {
    if (menu.hidden || menu.contains(e.target) || trigger.contains(e.target)) return;
    const hadFocus = menu.contains(document.activeElement) && !hit(e, 'a,button,input,select,textarea,[tabindex],[contenteditable]');
    setOpen(false);
    if (hadFocus) focusElement(trigger);
  }, opt);
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !menu.hidden) { setOpen(false); focusElement(trigger); } }, opt);
  return setOpen;
}

function applyTheme(pref) {
  const resolved = pref === 'dark' || pref === 'light' ? pref : window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light', dark = resolved === 'dark';
  htmlEl.classList.add('theme-switching');
  htmlEl.dataset.theme = resolved;
  void htmlEl.offsetHeight;
  htmlEl.classList.remove('theme-switching');
  aria($('#toggle-theme'), 'pressed', dark);
  const label = $('#theme-label');
  if (label) label.textContent = dark ? 'Dark' : 'Light';
}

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
    const prev = bootstrap.theme || htmlEl.dataset.theme || 'light', next = htmlEl.dataset.theme === 'dark' ? 'light' : 'dark';
    applyTheme(next);
    bootstrap.theme = next;
    patchPref({ theme: next }).catch((err) => { applyTheme(prev); bootstrap.theme = prev; fail(err); });
  });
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

  // Desktop print / external links / file open
  if (isDesk) {
    window.print = () => post('/_desktop/print').catch(fail);
    document.addEventListener('keydown', (e) => { if ((e.metaKey || e.ctrlKey) && e.key === 'p') { e.preventDefault(); window.print(); } });
    on(document, 'click', 'a[href]', (e, link) => {
      const raw = link.getAttribute('href') || '';
      if (!raw || raw.startsWith('#')) return;
      const u = new URL(link.href, location.href);
      if (u.origin !== location.origin) {
        if (/^(https?:|mailto:)$/.test(u.protocol)) { e.preventDefault(); post('/_desktop/open-url', { url: u.href }).catch(fail); }
      } else if (link.hasAttribute('download') || link.classList.contains('doc-file-link')) {
        e.preventDefault();
        post('/_desktop/open-file', { path: u.pathname + u.search, filename: link.getAttribute('download') || '' }).then((r) => showToast(`Opened ${r?.name || 'file'}`)).catch(fail);
      }
    });
  }

  initWorkspaceSwitcher(); initMobileDrawer(); initSettingsEnhancements(); initRealtimeShell(); initSidebarChrome();
  rebindPageChrome();
  (window.__metisNav ??= {}).rebind = rebindPageChrome;
}

function initWorkspaceSwitcher() {
  const trigger = $('#ws-switcher'), menu = $('#ws-menu');
  if (!trigger || !menu) return;
  const setOpen = bindMenuToggle(trigger, menu, true);
  const wsModal = $('#new-ws-modal'), wsForm = $('#new-ws-form');
  let fedPromise = null;
  const loadFed = () => (fedPromise ??= fed()
    .then((m) => m.default.initSwitcher({ get, post, del, fail, goHome, showToast, menu, wsModal, wsForm, bootstrap }))
    .catch((err) => { fedPromise = null; fail(err); }));

  trigger.addEventListener('click', loadFed);
  if (remotePrefix && isDesk) $('form[action$="/logout"]', menu)?.remove();
  on(menu, 'click', '[data-switch-ws-id]', (_e, btn) => {
    const { switchWsId: id, switchWsSlug: slug } = btn.dataset;
    if (!id || !slug) return;
    if (id === bootstrap.workspace_id) return setOpen(false);
    post('/api/v1/session/workspace', { workspace_id: id }).then(() => goHome(slug)).catch(fail);
  });
  for (const [id, m, f, s] of [['#btn-new-workspace', wsModal, '#new-ws-name', '#close-new-ws,#cancel-new-ws'], ['#btn-connect-remote', $('#connect-remote-modal'), '#remote-server-url', '#close-connect-remote,#cancel-connect-remote']]) {
    $(id, menu)?.addEventListener('click', () => { setOpen(false); m?.showModal?.(); focusElement($(f, m)); loadFed(); });
    if (m) on(m, 'click', s, () => m.close());
  }
  wsForm?.addEventListener('submit', (e) => {
    if ($('#new-ws-host', wsForm)?.value) return;
    e.preventDefault();
    const name = ($('#new-ws-name', wsForm)?.value || '').trim();
    const kind = wsForm.dataset.standalone === '1' ? 'private' : ($('#new-ws-kind', wsForm)?.value || 'private').trim();
    if (name) post('/api/v1/workspaces', { name, kind }).then((r) => { if (r?.workspace?.slug) goHome(r.workspace.slug); }).catch(fail);
  });
  const dirPanel = $('#oidc-directory-panel');
  if (dirPanel) fed().then((m) => m.default.initDirectory(dirPanel, { get, post, fail, showToast })).catch(fail);
  if ($('#settings-remotes-panel')) fed().then((m) => m.default.initServersSettings({ get, post, del, fail, goHome, showToast })).catch(fail);
}

function initInlineTitleRename() {
  const h1 = $('#page-title-h1[data-editable-title]');
  if (!h1) return;
  setCE(h1, true);
  h1.dataset.initialTitle = (h1.dataset.initialTitle || h1.textContent || 'Untitled').trim() || 'Untitled';
  let saving = false;
  if (h1.dataset.initialTitle === 'Untitled' && !$('#page-blocks .block[data-block-id]')) selectAllText(h1);
  h1.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' || e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) { e.preventDefault(); emit('metis:focus-first-block'); }
    else if (e.key === 'Escape') { e.preventDefault(); h1.textContent = h1.dataset.initialTitle || 'Untitled'; h1.blur(); }
  });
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
      const crumb = $('#breadcrumbs .crumb-current');
      if (crumb) crumb.textContent = saved;
      for (const lbl of $$(`.sidebar ${pageSel(pageId)} .nav-label`)) lbl.textContent = saved;
      document.title = `${saved} — Metis`;
      const v = res?.page?.version;
      if (v) {
        const pill = $('#page-version-pill');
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
  });
}

function initMobileDrawer() {
  const sidebar = $('#sidebar'), scrim = $('#sidebar-scrim');
  if (!sidebar || !scrim) return;
  const setDrawerOpen = (open) => {
    sidebar.classList.toggle('mobile-open', open);
    scrim.classList.toggle('open', open);
    aria($('#mobile-menu-btn'), 'expanded', open);
    if (open) { lastMobileTrigger = document.activeElement; focusElement(getFocusable(sidebar)[0]); }
    else if (lastMobileTrigger) { focusElement(lastMobileTrigger); lastMobileTrigger = null; }
  };
  on(document, 'click', '#mobile-menu-btn', () => setDrawerOpen(!sidebar.classList.contains('mobile-open')));
  scrim.addEventListener('click', () => setDrawerOpen(false));
  document.addEventListener('keydown', (e) => {
    if (!sidebar.classList.contains('mobile-open')) return;
    if (e.key === 'Escape') { setDrawerOpen(false); return; }
    if (e.key !== 'Tab') return;
    const fs = getFocusable(sidebar).filter((n) => n.getClientRects().length);
    if (!fs.length) return;
    const first = fs[0], last = fs[fs.length - 1];
    if (e.shiftKey ? (document.activeElement === first || !sidebar.contains(document.activeElement)) : document.activeElement === last) {
      e.preventDefault();
      focusElement(e.shiftKey ? last : first);
    }
  });
}

function initSettingsEnhancements() {
  const slugInput = $('#delete-workspace-confirm'), deleteBtn = $('#delete-workspace-btn');
  if (slugInput && deleteBtn) {
    const syncDeleteBtn = () => { deleteBtn.disabled = slugInput.value.trim() !== (slugInput.dataset.expectedSlug || ''); };
    syncDeleteBtn();
    slugInput.addEventListener('input', syncDeleteBtn);
  }
  on(document, 'click', '[data-copy-target]', (_e, b) => copyMsg(document.getElementById(b.dataset.copyTarget)?.textContent?.trim(), 'Copied to clipboard'));
  on(document, 'change', '[data-member-role-select]', (_e, sel) => {
    const id = sel.dataset.membershipId, prev = sel.dataset.currentRole || sel.value, next = sel.value;
    if (!id || next === prev) return;
    sel.disabled = true;
    patch(`/api/v1/memberships/${enc(id)}`, { role: next }).then(() => { sel.dataset.currentRole = next; showToast('Role updated'); }).catch((err) => { sel.value = prev; fail(err); }).finally(() => { sel.disabled = false; });
  });
  $('#btn-export-workspace')?.addEventListener('click', (e) => exp().then((m) => m.exportWorkspace({ btn: e.currentTarget, bootstrap, isDesk, post, enc, scopeUrl, showToast, fail })).catch(fail));
  const importForm = $('#form-import-workspace');
  if (importForm) fed().then((m) => m.default.initWorkspaceImport(importForm, { post, fail, showToast })).catch(fail);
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

const openMove = (pid = bootstrap.page_id) => pid && fed().then((m) => m.default.openTransferModal({ pid }, { bootstrap, get, post, fail, showToast, enc })).catch(fail);

function initRealtimeShell() {
  const wsId = bootstrap.workspace_id, uid = bootstrap.user_id;
  if (!uid && !wsId) return;
  const treeTopic = wsId ? `tree:${wsId}` : '';
  const topics = [treeTopic, wsId && `presence:${wsId}`, uid && `inbox:${uid}`].filter(Boolean);
  let badgeTimer = null, treeTimer = null;

  subscribeRealtime(topics, (f) => {
    if (f.topic === `inbox:${uid}`) {
      if (f.type === 'page_edited') showToast(`${f.updated_by || 'Someone'} edited ${f.changed?.[1] || 'a watched page'}`);
      clearTimeout(badgeTimer);
      badgeTimer = setTimeout(async () => {
        try {
          const r = await get(`/api/v1/notifications?limit=1&filter=all&workspace_id=${enc(wsId || '')}`);
          if (typeof r?.unread === 'number') {
            const n = Math.max(0, r.unread), b = $('#sidebar-inbox-badge'), t = $('#inbox-tab-unread-count');
            if (b) { b.textContent = n; b.classList.toggle('hidden', !n); }
            if (t) t.textContent = n;
          }
        } catch {}
      }, 200);
    } else if (treeTopic && ((f.type === 'inv' && f.topic === treeTopic) || f.type === 'resync')) {
      clearTimeout(treeTimer);
      treeTimer = setTimeout(() => tree('syncSidebarTree', { bootstrap, get, el, pageHref }).catch(() => {}), 200);
    } else if (f.type === 'acl.changed') {
      emit('metis:acl-changed', f);
      if (f.revoked) showToast('Permissions changed — reload');
    }
  });
  document.addEventListener('metis:page-meta', (e) => { if (e.detail) fed().then((m) => m.default.syncPageHeader(e.detail, bootstrap)).catch(() => {}); });
}

function bindPagePresence(opt) {
  const stack = $('#topbar-presence-stack'), uid = bootstrap.user_id, pageTopic = bootstrap.page_id ? `page:${bootstrap.page_id}` : '';
  clearChildren(stack);
  if (!pageTopic) return;
  const avPalette = ['av-l', 'av-e', 'av-h', 'av-m'], ping = () => !document.hidden && sendPresence(pageTopic);
  const unsub = subscribeRealtime([pageTopic], (f) => {
    if (f.type === 'presence' && stack && Array.isArray(f.users) && f.topic === pageTopic) {
      clearChildren(stack);
      const peers = f.users.filter((u) => u?.id && u.id !== uid);
      peers.slice(0, 4).forEach((u, i) => { const n = (u.name || 'Member').trim(); stack.append(el('span', { className: `avatar-dot ${avPalette.includes(u.color) ? u.color : avPalette[i % 4]}`, title: n, textContent: (n[0] || 'M').toUpperCase() })); });
      if (peers.length > 4) stack.append(el('span', { className: 'avatar-dot av-overflow', title: `${peers.length - 4} more`, textContent: `+${peers.length - 4}` }));
    } else if (f.type === 'subscribed') ping();
  });
  const iv = setInterval(ping, 25000);
  document.addEventListener('visibilitychange', ping, opt);
  opt.signal.addEventListener('abort', () => { unsub(); clearInterval(iv); });
  ping();
}

function initSidebarChrome() {
  document.addEventListener('contextmenu', (e) => {
    const link = hit(e, 'a[data-page-id]') || $('a[data-page-id]', hit(e, '.nav-row-wrap'));
    let pid = link?.dataset?.pageId || '';
    const href = link?.getAttribute('href') || '';
    if (!pid && bootstrap.page_id && hit(e, '.page-canvas,.page-header,.breadcrumbs') && !hit(e, '[contenteditable="true"],input,textarea,select,pre,code,canvas,.block-plugin-body,a,button') && !String(window.getSelection?.() || '').trim()) {
      pid = bootstrap.page_id;
    }
    if (!pid) return;
    e.preventDefault();
    const rowEl = link?.closest('.nav-row-wrap') || link || null;
    fed().then((m) => m.default.openPageContextMenu(e, { pid, href, rowEl }, { bootstrap, get, post, del, fail, showToast, copyText, ask, mkPage, goPage, goHome, pg, pageHref, enc, getCSRFToken, openMove })).catch(fail);
  });
  const sb = $('#sidebar');
  if (!sb) return;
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

  initShareModal();
  initInlineTitleRename();
  bindPagePresence(opt);

  const btnEl = $('#page-menu-btn'), menu = $('#page-menu'), expPng = () => exp().then((m) => m.default.exportCurrentPagePNG({ showToast })).catch(fail);
  if (btnEl && menu) {
    const setOpen = bindMenuToggle(btnEl, menu, false, opt);
    on(menu, 'click', '[data-paction]', async (_e, it) => {
      setOpen(false);
      const act = it.dataset.paction, pid = bootstrap.page_id, slug = bootstrap.workspace_slug;
      if (act === 'width') return toggleWidth();
      if (act === 'history') return emit('metis:open-history');
      if (act === 'print') return window.print();
      if (act === 'export-png') return expPng();
      if (act === 'toggle-edit-protect' || act === 'toggle-protect-managers') return fed().then((m) => m.default.togglePageProtection(act, it, { patch, fail, showToast, pageId: pid })).catch(fail);
      if (act === 'copy-link') return copyMsg($('#copy-share-link')?.dataset?.canonicalUrl || location.href);
      if (act === 'move') return openMove();
      if (act === 'cover') return cov('openPicker');
      if (act === 'duplicate' && pid) goPage(post(pg(pid, '/duplicate'), {}));
      else if (act === 'subpage' && pid) mkPage({ parent_page_id: pid });
      else if (act === 'delete' && pid && await ask('Move this page to trash?')) del(pg(pid)).then(() => goHome(slug)).catch(fail);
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
}

boot();
