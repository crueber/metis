// D1 Chrome island: theme, density, sidebar collapse, workspace switcher,
// new page, favorite toggle, inline page title rename, and <=1024px mobile drawer.

import { del, errMsg, get, patch, post, withRetry } from '../js/api.js';
import { $, $$, btn, clearChildren, copyText, el, emit, enc, focusElement, getFocusable, hit, on, readBootstrap, selectAllText, setCE, setTabActive } from '../js/dom.js';
import { sendPresence, subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

const bootstrap = readBootstrap(), htmlEl = document.documentElement, isDesk = bootstrap.is_standalone || location.protocol === 'wails:', fail = (err, m = 'Request failed') => showToast(errMsg(err, m));
const pageHref = (slug, id) => `/w/${enc(slug)}/p/${enc(id)}`;
let lastMobileTrigger = null;

function bindMenuToggle(trigger, menu, focusFirst = false) {
  const setOpen = (open) => {
    menu.hidden = !open;
    trigger.setAttribute('aria-expanded', String(open));
    if (open && focusFirst) focusElement(getFocusable(menu)[0]);
  };
  trigger.addEventListener('click', (e) => { e.stopPropagation(); setOpen(menu.hidden); });
  document.addEventListener('click', (e) => { if (!menu.hidden && !menu.contains(e.target) && !trigger.contains(e.target)) setOpen(false); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !menu.hidden) { setOpen(false); focusElement(trigger); } });
  return setOpen;
}

const resolveTheme = (pref) => (pref === 'dark' || pref === 'light' ? pref : window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');

function applyTheme(pref) {
  const resolved = resolveTheme(pref), dark = resolved === 'dark';
  htmlEl.classList.add('theme-switching');
  htmlEl.dataset.theme = resolved;
  void htmlEl.offsetHeight;
  htmlEl.classList.remove('theme-switching');
  $('#toggle-theme')?.setAttribute('aria-pressed', String(dark));
  const label = $('#theme-label');
  if (label) label.textContent = dark ? 'Dark' : 'Light';
}

function initTheme() {
  const initialPref = bootstrap.theme || htmlEl.dataset.theme || 'system';
  bootstrap.theme = initialPref;
  applyTheme(initialPref);
  window.matchMedia?.('(prefers-color-scheme: dark)').addEventListener('change', () => { if (bootstrap.theme === 'system') applyTheme('system'); });
  $('#toggle-theme')?.addEventListener('click', async () => {
    const prev = bootstrap.theme || (htmlEl.dataset.theme === 'dark' ? 'dark' : 'light');
    const next = htmlEl.dataset.theme === 'dark' ? 'light' : 'dark';
    applyTheme(next);
    bootstrap.theme = next;
    try { await patch('/api/v1/me/preferences', { theme: next }); }
    catch (err) { applyTheme(prev); bootstrap.theme = prev; fail(err); }
  });
}

function initDensity() {
  const btn = $('#toggle-density');
  btn?.addEventListener('click', async () => {
    const prev = htmlEl.dataset.density === 'tight' ? 'tight' : 'compact', next = prev === 'tight' ? 'compact' : 'tight';
    const setD = (v) => { htmlEl.dataset.density = v; btn.setAttribute('aria-pressed', String(v === 'tight')); const l = $('#density-label'); if (l) l.textContent = v === 'tight' ? 'Tight' : 'Compact'; };
    setD(next);
    try { await patch('/api/v1/me/preferences', { density: next }); }
    catch (err) { setD(prev); fail(err); }
  });
}

function initSidebarCollapse() {
  on(document, 'click', '[data-collapsible] .nav-section-header', async (_e, btn) => {
    const group = btn.closest('[data-collapsible]');
    if (!group) return;
    btn.setAttribute('aria-expanded', String(!group.classList.toggle('collapsed')));
    const state = {};
    for (const g of $$('[data-collapsible]')) if (g.dataset.collapsible) state[g.dataset.collapsible] = g.classList.contains('collapsed');
    try { await patch('/api/v1/me/preferences', { sidebar_collapsed: state }); } catch {}
  });
  on(document, 'click', '[data-tree-toggle]', (_e, btn) => {
    const list = btn.dataset.treeToggle && document.getElementById(btn.dataset.treeToggle);
    if (!list) return;
    const collapsed = list.classList.toggle('collapsed');
    btn.classList.toggle('is-collapsed', collapsed);
    btn.setAttribute('aria-expanded', String(!collapsed));
  });
}

function initWorkspaceSwitcher() {
  const trigger = $('#ws-switcher'), menu = $('#ws-menu');
  if (!trigger || !menu) return;
  const setOpen = bindMenuToggle(trigger, menu, true);
  on(menu, 'click', '[data-switch-ws-id]', async (_e, btn) => {
    const { switchWsId: id, switchWsSlug: slug } = btn.dataset;
    if (!id || !slug) return;
    if (id === bootstrap.workspace_id) { setOpen(false); return; }
    try { await post('/api/v1/session/workspace', { workspace_id: id }); location.assign(`/w/${enc(slug)}/home`); }
    catch (err) { fail(err); }
  });
  const wsModal = $('#new-ws-modal'), wsForm = $('#new-ws-form');
  $('#btn-new-workspace', menu)?.addEventListener('click', () => { setOpen(false); wsModal?.showModal?.(); focusElement($('#new-ws-name', wsModal)); });
  for (const id of ['#close-new-ws', '#cancel-new-ws']) $(id, wsModal)?.addEventListener('click', () => wsModal?.close?.());
  wsForm?.addEventListener('submit', async (e) => {
    e.preventDefault();
    const name = ($('#new-ws-name', wsForm)?.value || '').trim();
    if (!name) return;
    try { const slug = (await post('/api/v1/workspaces', { name }))?.workspace?.slug; if (slug) location.assign(`/w/${enc(slug)}/home`); }
    catch (err) { fail(err); }
  });
}

function initNewPage() {
  const mkPage = async (extra = {}, btnEl = null) => {
    if (btnEl) btnEl.disabled = true;
    try {
      const payload = { workspace_id: bootstrap.workspace_id || undefined, title: 'Untitled', ...extra };
      if (bootstrap.active_teamspace_id) payload.teamspace_id = bootstrap.active_teamspace_id;
      if (bootstrap.active_parent_page_id) payload.parent_page_id = bootstrap.active_parent_page_id;
      const res = await post('/api/v1/pages', payload);
      const pageId = res?.page?.id || res?.id;
      if (pageId && bootstrap.workspace_slug) { location.assign(pageHref(bootstrap.workspace_slug, pageId)); return; }
      showToast('Created');
    } catch (err) { fail(err); }
    finally { if (btnEl) btnEl.disabled = false; }
  };
  $('#new-page-form')?.addEventListener('submit', (e) => { e.preventDefault(); mkPage({}, $('#btn-new-page')); });
  $('#btn-new-db')?.addEventListener('click', (e) => mkPage({ title: 'Untitled Database', kind: 'collection', template: 'blank' }, e.currentTarget));
}

function initFavoriteToggle() {
  const favBtn = $('#btn-favorite-page');
  if (!favBtn) return;
  favBtn.addEventListener('click', async () => {
    const pageId = favBtn.dataset.pageId || bootstrap.page_id;
    if (!pageId) return;
    const prev = favBtn.getAttribute('aria-pressed') === 'true', next = !prev;
    const setFav = (v) => { favBtn.setAttribute('aria-pressed', String(v)); favBtn.classList.toggle('is-favorited', v); };
    setFav(next);
    try {
      await withRetry(() => patch(`/api/v1/pages/${enc(pageId)}/state`, { favorited: next }));
      showToast(next ? 'Added to favorites' : 'Removed from favorites');
    } catch (err) { setFav(prev); fail(err); }
  });
}

function initInlineTitleRename() {
  const h1 = $('#page-title-h1[data-editable-title]');
  if (!h1) return;
  setCE(h1, true);
  let committedTitle = (h1.dataset.initialTitle || h1.textContent || 'Untitled').trim() || 'Untitled', saving = false;
  if (committedTitle === 'Untitled' && !$('#page-blocks .block[data-block-id]')) selectAllText(h1);
  h1.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === 'ArrowDown' || (e.key === 'Tab' && !e.shiftKey)) { e.preventDefault(); emit('metis:focus-first-block'); }
    else if (e.key === 'Escape') { e.preventDefault(); h1.textContent = committedTitle; h1.blur(); }
  });
  h1.addEventListener('blur', async () => {
    if (saving) return;
    const nextTitle = (h1.textContent || '').replace(/\s+/g, ' ').trim() || 'Untitled';
    h1.textContent = nextTitle;
    if (nextTitle === committedTitle) return;
    const pageId = h1.dataset.pageId || bootstrap.page_id;
    if (!pageId) return;
    saving = true;
    const prevTitle = committedTitle;
    const req = patch(`/api/v1/pages/${enc(pageId)}`, { title: nextTitle });
    emit('metis:title-saving', { pageId, promise: req });
    try {
      const res = await req;
      const saved = (res?.page?.title || nextTitle).trim() || 'Untitled';
      committedTitle = h1.dataset.initialTitle = h1.textContent = saved;
      const crumb = $('#breadcrumbs .crumb-current');
      if (crumb) crumb.textContent = saved;
      for (const lbl of $$(`.sidebar .nav-item[data-page-id="${CSS.escape(pageId)}"] .nav-label`)) lbl.textContent = saved;
      document.title = `${saved} — Metis`;
      if (res?.page?.version) {
        const pill = $('#page-version-pill');
        if (pill) {
          pill.textContent = 'Saved';
          pill.className = 'meta-pill sync-synced';
          pill.dataset.pageVersion = String(res.page.version);
          pill.dataset.syncState = 'synced';
        }
        emit('metis:page-version', { pageId, version: res.page.version });
      }
      showToast('Renamed page');
    } catch (err) { h1.textContent = prevTitle; fail(err); }
    finally { saving = false; }
  });
}

function initMobileDrawer() {
  const sidebar = $('#sidebar'), scrim = $('#sidebar-scrim'), menuBtn = $('#mobile-menu-btn');
  if (!sidebar || !scrim || !menuBtn) return;
  const setDrawerOpen = (open) => {
    sidebar.classList.toggle('mobile-open', open);
    scrim.classList.toggle('open', open);
    menuBtn.setAttribute('aria-expanded', String(open));
    if (open) { lastMobileTrigger = document.activeElement; focusElement(getFocusable(sidebar)[0]); }
    else if (lastMobileTrigger) { focusElement(lastMobileTrigger); lastMobileTrigger = null; }
  };
  menuBtn.addEventListener('click', () => setDrawerOpen(!sidebar.classList.contains('mobile-open')));
  scrim.addEventListener('click', () => setDrawerOpen(false));
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && sidebar.classList.contains('mobile-open')) setDrawerOpen(false); });
}

function initSettingsEnhancements() {
  const slugInput = $('#delete-workspace-confirm'), deleteBtn = $('#delete-workspace-btn');
  if (slugInput && deleteBtn) {
    const syncDeleteBtn = () => { deleteBtn.disabled = slugInput.value.trim() !== (slugInput.dataset.expectedSlug || ''); };
    syncDeleteBtn();
    slugInput.addEventListener('input', syncDeleteBtn);
  }
  on(document, 'change', '[data-member-role-select]', async (_e, sel) => {
    const id = sel.dataset.membershipId, prev = sel.dataset.currentRole || sel.value, next = sel.value;
    if (!id || next === prev) return;
    sel.disabled = true;
    try { await patch(`/api/v1/memberships/${enc(id)}`, { role: next }); sel.dataset.currentRole = next; showToast('Role updated'); }
    catch (err) { sel.value = prev; fail(err); }
    finally { sel.disabled = false; }
  });
  $('#btn-export-workspace')?.addEventListener('click', async (e) => {
    const btn = e.currentTarget, wsId = btn.dataset.workspaceId || bootstrap.workspace_id;
    if (!wsId) return;
    btn.disabled = true;
    try {
      const res = await post(`/api/v1/workspaces/${enc(wsId)}/export`, {});
      const dl = res?.export?.download_url || res?.download_url;
      if (!dl) throw new Error('Missing export URL');
      if (isDesk) {
        const u = new URL(dl, location.href);
        await post('/_desktop/open-file', { path: u.pathname + u.search, filename: `metis-export-${bootstrap.workspace_slug || 'workspace'}.zip` });
        showToast('Export ready');
      } else location.assign(dl);
    } catch (err) { fail(err); }
    finally { btn.disabled = false; }
  });
}

function initShareModal() {
  const modal = $('#share-modal'), openBtn = $('#open-share');
  if (!modal || !openBtn) return;
  let lastTrigger = null;
  const pageId = modal.dataset.pageId || bootstrap.page_id, pageApi = pageId ? `/api/v1/pages/${enc(pageId)}` : '';
  const closeModal = () => { if (modal.open) modal.close(); if (lastTrigger) { focusElement(lastTrigger); lastTrigger = null; } };
  openBtn.addEventListener('click', () => { lastTrigger = openBtn; modal.showModal(); });
  for (const id of ['#close-share', '#done-share']) $(id, modal)?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => { if (e.target === modal) closeModal(); });
  on(modal, 'click', '.modal-tab[data-share-tab]', (_e, tab) => {
    setTabActive($$('.modal-tab', modal), tab);
    const isShare = tab.dataset.shareTab !== 'publish';
    $('#share-tab-share', modal)?.classList.toggle('hidden', !isShare);
    $('#share-tab-publish', modal)?.classList.toggle('hidden', isShare);
  });
  $('#share-invite-form', modal)?.addEventListener('submit', async (e) => {
    e.preventDefault();
    const input = $('#share-invite-email', modal), email = (input?.value || '').trim(), role = $('#share-invite-role', modal)?.value || 'edit';
    if (!email || !pageApi) return;
    try {
      const res = await post(`${pageApi}/invite`, { email, role });
      $('#share-access-list', modal)?.appendChild(el('div', 'access-row',
        el('div', 'access-person',
          el('span', { className: 'avatar-pill av-h', 'aria-hidden': 'true', textContent: email[0].toUpperCase() }),
          el('div', null, el('div', { className: 'access-name', textContent: res?.grant ? email : `${email} (Invited)` }), el('div', 'access-sub', 'Invited just now'))
        ),
        el('span', 'badge-neutral', role)
      ));
      if (input) input.value = '';
      showToast(`Invited ${email}`);
    } catch (err) { fail(err); }
  });
  on(modal, 'change', '[data-grant-select]', async (_e, sel) => {
    const gid = sel.dataset.grantSelect, prev = sel.dataset.currentRole || sel.value, next = sel.value;
    if (!gid || !pageApi) return;
    sel.disabled = true;
    try {
      await patch(`${pageApi}/share/grants/${enc(gid)}`, { role: next === '__remove__' ? null : next });
      if (next === '__remove__') { sel.closest('.access-row')?.remove(); showToast('Removed access'); }
      else { sel.dataset.currentRole = next; showToast('Updated access'); }
    } catch (err) { sel.value = prev; fail(err); }
    finally { sel.disabled = false; }
  });
  const generalSel = $('#share-general-role', modal);
  generalSel?.addEventListener('change', async () => {
    const prev = generalSel.dataset.currentRole || '', next = generalSel.value;
    if (!pageApi) return;
    try { await patch(`${pageApi}/share`, { general_role: next || null }); generalSel.dataset.currentRole = next; showToast('Updated access'); }
    catch (err) { generalSel.value = prev; fail(err); }
  });
  const pubToggle = $('#pub-toggle', modal), indexToggle = $('#index-toggle', modal), pubBox = $('#pub-url-box', modal), pubField = $('#pub-url-field', modal), copyPubBtn = $('#copy-pub-url', modal);
  const savePublish = async (pubChecked, idxChecked) => {
    const res = await patch(`${pageApi}/share`, { published: pubChecked, allow_index: idxChecked });
    pubBox?.classList.toggle('is-suppressed', !pubChecked);
    if (copyPubBtn) copyPubBtn.disabled = !pubChecked;
    if (pubField) pubField.textContent = res?.publish?.url || (pubChecked ? pubField.textContent : 'Not published');
  };
  const bindSwitch = (btn, key, onMsg) => btn?.addEventListener('click', async () => {
    const prev = btn.getAttribute('aria-checked') === 'true', next = !prev;
    btn.setAttribute('aria-checked', String(next));
    try {
      await savePublish(key === 'pub' ? next : pubToggle?.getAttribute('aria-checked') === 'true', key === 'idx' ? next : indexToggle?.getAttribute('aria-checked') === 'true');
      if (onMsg) showToast(onMsg(next));
    } catch (err) { btn.setAttribute('aria-checked', String(prev)); fail(err); }
  });
  bindSwitch(pubToggle, 'pub', (n) => (n ? 'Page published' : 'Page unpublished'));
  bindSwitch(indexToggle, 'idx');
  $('#create-share-link-btn', modal)?.addEventListener('click', async () => {
    if (!pageApi) return;
    const role = $('#share-link-role', modal)?.value || 'view';
    const expires_in_hours = Number($('#share-link-expiry', modal)?.value || 0);
    const pwInp = $('#share-link-password', modal), password = (pwInp?.value || '').trim();
    try {
      const res = await post(`${pageApi}/share/links`, { role, ...(expires_in_hours > 0 ? { expires_in_hours } : {}), ...(password ? { password } : {}) }), lid = res?.link?.id || '';
      if (pwInp) pwInp.value = '';
      if (res?.link?.url) $('#share-links-list', modal)?.appendChild(el('div', { className: 'access-row', dataset: { linkId: lid } },
        el('span', 'pub-url-field', res.link.url),
        el('span', 'badge-neutral', role),
        btn('btn-danger btn-xs', 'Revoke', { dataset: { revokeLink: lid } })
      ));
      showToast('Link created');
    } catch (err) { fail(err); }
  });
  on(modal, 'click', '[data-revoke-link]', async (_e, btn) => {
    const lid = btn.dataset.revokeLink;
    if (!lid) return;
    try { await del(`/api/v1/share-links/${enc(lid)}`); btn.closest('.access-row')?.remove(); showToast('Link revoked'); }
    catch (err) { fail(err); }
  });

  const copyUrl = async (url, okMsg, labelEl) => {
    if (!url) return;
    if (await copyText(url)) {
      if (labelEl) { labelEl.textContent = 'Copied!'; setTimeout(() => { labelEl.textContent = 'Copy link'; }, 1500); }
      showToast(okMsg);
    } else showToast('Copy failed');
  };
  const copyCanonicalBtn = $('#copy-share-link', modal);
  copyCanonicalBtn?.addEventListener('click', () => copyUrl(copyCanonicalBtn.dataset.canonicalUrl || location.href, 'Link copied', $('#copy-share-label', modal)));
  copyPubBtn?.addEventListener('click', () => copyUrl(pubField?.textContent || '', 'Link copied'));
}

function initRealtimeChrome() {
  if (!bootstrap.user_id && !bootstrap.workspace_id) return;
  const topics = [bootstrap.workspace_id && `tree:${bootstrap.workspace_id}`, bootstrap.workspace_id && `presence:${bootstrap.workspace_id}`, bootstrap.user_id && `inbox:${bootstrap.user_id}`, bootstrap.page_id && `page:${bootstrap.page_id}`].filter(Boolean);
  const stack = $('#topbar-presence-stack'), avPalette = ['av-l', 'av-e', 'av-h', 'av-m'];
  let badgeTimer = null;

  const pageTopic = bootstrap.page_id ? `page:${bootstrap.page_id}` : '';
  subscribeRealtime(topics, (f) => {
    if (f.type === 'presence' && stack && Array.isArray(f.users) && (!pageTopic || f.topic === pageTopic)) {
      clearChildren(stack);
      const peers = f.users.filter((u) => u?.id && u.id !== bootstrap.user_id);
      peers.slice(0, 4).forEach((u, i) => { const n = (u.name || 'Member').trim(); stack.appendChild(el('span', { className: `avatar-dot ${avPalette.includes(u.color) ? u.color : avPalette[i % 4]}`, title: n, textContent: (n[0] || 'M').toUpperCase() })); });
      if (peers.length > 4) stack.appendChild(el('span', { className: 'avatar-dot av-overflow', title: `${peers.length - 4} more`, textContent: `+${peers.length - 4}` }));
    } else if (f.topic === `inbox:${bootstrap.user_id}`) {
      clearTimeout(badgeTimer);
      badgeTimer = setTimeout(async () => {
        try {
          const r = await get('/api/v1/notifications?limit=1&filter=all');
          if (typeof r?.unread === 'number') {
            const n = Math.max(0, r.unread), b = $('#sidebar-inbox-badge'), t = $('#inbox-tab-unread-count');
            if (b) { b.textContent = String(n); b.classList.toggle('hidden', !n); }
            if (t) t.textContent = String(n);
          }
        } catch {}
      }, 200);
    } else if (f.type === 'subscribed' && pageTopic && !document.hidden) {
      sendPresence(pageTopic);
    } else if (f.type === 'acl.changed') {
      emit('metis:acl-changed', f);
      if (f.revoked) showToast('Permissions changed — reload');
    }
  }, { since: Number(bootstrap.page_version || 0) });
  if (pageTopic) setInterval(() => { if (!document.hidden) sendPresence(pageTopic); }, 4000);
}

function initDesktopDownloads() {
  if (!isDesk) return;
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

function initPageMenu() {
  const btnEl = $('#page-menu-btn'), menu = $('#page-menu'), moveModal = $('#move-page-modal'), moveForm = $('#move-page-form');
  if (btnEl && menu) {
    const setOpen = bindMenuToggle(btnEl, menu);
    on(menu, 'click', '[data-paction]', async (_e, it) => {
      setOpen(false);
      const act = it.dataset.paction, pid = bootstrap.page_id, slug = bootstrap.workspace_slug;
      if (act === 'history') return emit('metis:open-history');
      if (act === 'print') return window.print();
      if (act === 'copy-link') return copyText(location.href).then((ok) => showToast(ok ? 'Link copied' : 'Copy failed'));
      if (act === 'move') { moveModal?.showModal?.(); focusElement($('#move-page-dest', moveModal)); return; }
      if (act === 'duplicate' && pid) {
        try { const nid = (await post(`/api/v1/pages/${enc(pid)}/duplicate`, {}))?.page?.id; if (nid && slug) location.assign(pageHref(slug, nid)); }
        catch (err) { fail(err); }
      } else if (act === 'subpage' && pid) {
        try { const nid = (await post('/api/v1/pages', { workspace_id: bootstrap.workspace_id, parent_page_id: pid, title: 'Untitled' }))?.page?.id; if (nid && slug) location.assign(pageHref(slug, nid)); }
        catch (err) { fail(err); }
      } else if (act === 'delete' && pid && confirm('Move this page to trash?')) {
        try { await del(`/api/v1/pages/${enc(pid)}`); location.assign(`/w/${enc(slug || '')}/home`); }
        catch (err) { fail(err); }
      }
    });
  }
  for (const id of ['#close-move-page', '#cancel-move-page']) $(id, moveModal)?.addEventListener('click', () => moveModal?.close?.());
  moveForm?.addEventListener('submit', async (e) => {
    e.preventDefault();
    const pid = bootstrap.page_id, raw = $('#move-page-dest', moveForm)?.value || '';
    if (!pid) return;
    const payload = raw.startsWith('p:') ? { parent_page_id: raw.slice(2) } : { teamspace_id: raw.startsWith('ts:') ? (raw.slice(3) || null) : null, parent_page_id: null };
    try { await patch(`/api/v1/pages/${enc(pid)}`, payload); moveModal?.close?.(); location.reload(); }
    catch (err) { fail(err); }
  });
  const iconBtn = $('#page-icon-btn'), iconPop = $('#page-icon-picker');
  if (iconBtn && iconPop) {
    const setIconOpen = bindMenuToggle(iconBtn, iconPop);
    on(iconPop, 'click', '[data-pick-icon]', async (_e, it) => {
      setIconOpen(false);
      const pid = bootstrap.page_id, icon = it.dataset.pickIcon || '';
      if (!pid) return;
      try {
        await patch(`/api/v1/pages/${enc(pid)}`, { icon });
        iconBtn.textContent = icon || '📄';
        showToast(icon ? 'Icon updated' : 'Icon cleared');
      } catch (err) { fail(err); }
    });
  }
  const sb = $('#sidebar');
  if (sb) {
    on(sb, 'click', '[data-fav-teamspace]', async (e, b) => {
      e.preventDefault(); e.stopPropagation();
      const prev = b.getAttribute('aria-pressed') === 'true', next = !prev;
      const setSt = (v) => { b.setAttribute('aria-pressed', String(v)); b.classList.toggle('is-fav', v); b.textContent = v ? '★' : '☆'; };
      setSt(next);
      const ids = $$('[data-fav-teamspace]', sb).filter((x) => x.getAttribute('aria-pressed') === 'true').map((x) => x.dataset.favTeamspace);
      try { await patch('/api/v1/me/preferences', { favorite_teamspaces: ids }); showToast(next ? 'Teamspace favorited' : 'Removed from favorites'); }
      catch (err) { setSt(prev); fail(err); }
    });
    on(sb, 'click', '[data-quick-new-ts],[data-quick-new-parent]', async (e, b) => {
      e.preventDefault(); e.stopPropagation();
      const body = { workspace_id: bootstrap.workspace_id, title: 'Untitled' };
      if ('quickNewParent' in b.dataset) body.parent_page_id = b.dataset.quickNewParent;
      else if (b.dataset.quickNewTs) body.teamspace_id = b.dataset.quickNewTs;
      try { const nid = (await post('/api/v1/pages', body))?.page?.id; if (nid && bootstrap.workspace_slug) location.assign(pageHref(bootstrap.workspace_slug, nid)); }
      catch (err) { fail(err); }
    });
    let dragPid = '';
    sb.addEventListener('dragstart', (e) => { const a = hit(e, 'a[data-page-id]'); if (a) { dragPid = a.dataset.pageId; e.dataTransfer?.setData('text/plain', dragPid); } });
    sb.addEventListener('dragend', () => { dragPid = ''; $$('.nav-drop-over', sb).forEach((x) => x.classList.remove('nav-drop-over')); });
    sb.addEventListener('dragover', (e) => { const t = dragPid && hit(e, '[data-drop-parent],[data-drop-ts]'); if (t && t.dataset.dropParent !== dragPid) { e.preventDefault(); t.classList.add('nav-drop-over'); } });
    sb.addEventListener('dragleave', (e) => { hit(e, '[data-drop-parent],[data-drop-ts]')?.classList.remove('nav-drop-over'); });
    sb.addEventListener('drop', async (e) => {
      const t = dragPid && hit(e, '[data-drop-parent],[data-drop-ts]');
      if (!t || t.dataset.dropParent === dragPid) return;
      e.preventDefault();
      t.classList.remove('nav-drop-over');
      const pid = dragPid; dragPid = '';
      const payload = 'dropParent' in t.dataset ? { parent_page_id: t.dataset.dropParent } : { teamspace_id: t.dataset.dropTs || null, parent_page_id: null };
      try { await patch(`/api/v1/pages/${enc(pid)}`, payload); location.reload(); }
      catch (err) { fail(err); }
    });
  }
}

function initTablistKeys() {
  on(document, 'keydown', '[role="tablist"] [role="tab"]', (e, tab) => {
    const keys = { ArrowRight: 1, ArrowLeft: -1, Home: -99, End: 99 };
    if (!(e.key in keys)) return;
    const list = tab.closest('[role="tablist"]'), tabs = list ? $$('[role="tab"]:not([disabled])', list) : [], idx = tabs.indexOf(tab);
    if (idx < 0 || tabs.length < 2) return;
    e.preventDefault();
    const d = keys[e.key], next = tabs[d === -99 ? 0 : d === 99 ? tabs.length - 1 : (idx + d + tabs.length) % tabs.length];
    if (next) { focusElement(next); next.click(); }
  });
}

function boot() {
  htmlEl.classList.add('js');
  initTheme(); initDensity(); initSidebarCollapse(); initWorkspaceSwitcher(); initNewPage(); initFavoriteToggle(); initInlineTitleRename(); initMobileDrawer(); initSettingsEnhancements(); initShareModal(); initRealtimeChrome(); initDesktopDownloads(); initPageMenu(); initTablistKeys();
}

boot();
