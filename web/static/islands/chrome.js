// D1 Chrome island: theme, density, sidebar collapse, workspace switcher,
// new page, favorite toggle, inline page title rename, and <=1024px mobile drawer.

import { ApiError, del, get, getCSRFToken, patch, post, withRetry } from '../js/api.js';
import { $, $$, clearChildren, el, focusElement, getFocusable, on, readBootstrap } from '../js/dom.js';
import { subscribeRealtime } from '../js/realtime.js';
import { showToast } from '../js/toast.js';

const bootstrap = readBootstrap();
const htmlEl = document.documentElement;
let lastMobileTrigger = null;

function resolveTheme(pref) {
  if (pref === 'dark' || pref === 'light') return pref;
  if (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches) {
    return 'dark';
  }
  return 'light';
}

function applyTheme(pref) {
  const resolved = resolveTheme(pref);
  htmlEl.classList.add('theme-switching');
  htmlEl.dataset.theme = resolved;
  // Flush computed style synchronously so color transitions do not lag behind canvas/sidebar.
  void htmlEl.offsetHeight;
  htmlEl.classList.remove('theme-switching');
  const toggleBtn = $('#toggle-theme');
  const label = $('#theme-label');
  if (toggleBtn) {
    toggleBtn.setAttribute('aria-pressed', resolved === 'dark' ? 'true' : 'false');
  }
  if (label) {
    label.textContent = resolved === 'dark' ? 'Dark' : 'Light';
  }
}

function initTheme() {
  const initialPref = bootstrap.theme || htmlEl.dataset.theme || 'light';
  applyTheme(initialPref);

  if (initialPref === 'system' && window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    mq.addEventListener('change', () => applyTheme('system'));
  }

  const toggleBtn = $('#toggle-theme');
  if (!toggleBtn) return;

  toggleBtn.addEventListener('click', async () => {
    const prevResolved = htmlEl.dataset.theme === 'dark' ? 'dark' : 'light';
    const nextTheme = prevResolved === 'dark' ? 'light' : 'dark';
    applyTheme(nextTheme);
    bootstrap.theme = nextTheme;

    try {
      await patch('/api/v1/me/preferences', { theme: nextTheme });
    } catch (err) {
      applyTheme(prevResolved);
      bootstrap.theme = prevResolved;
      showToast(err instanceof ApiError ? err.message : 'Unable to save theme preference');
    }
  });
}

function initDensity() {
  const toggleBtn = $('#toggle-density');
  if (!toggleBtn) return;

  toggleBtn.addEventListener('click', async () => {
    const prev = htmlEl.dataset.density === 'tight' ? 'tight' : 'compact';
    const next = prev === 'tight' ? 'compact' : 'tight';
    htmlEl.dataset.density = next;
    toggleBtn.setAttribute('aria-pressed', next === 'tight' ? 'true' : 'false');
    const label = $('#density-label');
    if (label) label.textContent = next === 'tight' ? 'Tight' : 'Compact';

    try {
      await patch('/api/v1/me/preferences', { density: next });
    } catch (err) {
      htmlEl.dataset.density = prev;
      toggleBtn.setAttribute('aria-pressed', prev === 'tight' ? 'true' : 'false');
      if (label) label.textContent = prev === 'tight' ? 'Tight' : 'Compact';
      showToast(err instanceof ApiError ? err.message : 'Unable to save density preference');
    }
  });
}

function collectSidebarCollapsed() {
  const state = {};
  for (const group of $$('[data-collapsible]')) {
    const key = group.dataset.collapsible;
    if (key) {
      state[key] = group.classList.contains('collapsed');
    }
  }
  return state;
}

function initSidebarCollapse() {
  on(document, 'click', '[data-collapsible] .nav-section-header', async (_e, btn) => {
    const group = btn.closest('[data-collapsible]');
    if (!group) return;
    const collapsed = group.classList.toggle('collapsed');
    btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');

    const state = collectSidebarCollapsed();
    try {
      await patch('/api/v1/me/preferences', { sidebar_collapsed: state });
    } catch {
      // Non-fatal UI preference failure; keep local state until next navigation.
    }
  });

  on(document, 'click', '[data-tree-toggle]', (_e, btn) => {
    const targetId = btn.dataset.treeToggle;
    if (!targetId) return;
    const list = document.getElementById(targetId);
    if (!list) return;
    const collapsed = list.classList.toggle('collapsed');
    btn.classList.toggle('is-collapsed', collapsed);
    btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
  });
}

function initWorkspaceSwitcher() {
  const trigger = $('#ws-switcher');
  const menu = $('#ws-menu');
  if (!trigger || !menu) return;

  function setOpen(open) {
    menu.hidden = !open;
    trigger.setAttribute('aria-expanded', open ? 'true' : 'false');
    if (open) {
      const items = getFocusable(menu);
      if (items.length > 0) focusElement(items[0]);
    }
  }

  trigger.addEventListener('click', (e) => {
    e.stopPropagation();
    setOpen(menu.hidden);
  });

  document.addEventListener('click', (e) => {
    if (!menu.hidden && !menu.contains(e.target) && !trigger.contains(e.target)) {
      setOpen(false);
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !menu.hidden) {
      setOpen(false);
      focusElement(trigger);
    }
  });

  on(menu, 'click', '[data-switch-ws-id]', async (_e, btn) => {
    const workspaceID = btn.dataset.switchWsId;
    const workspaceSlug = btn.dataset.switchWsSlug;
    if (!workspaceID || !workspaceSlug) return;
    if (workspaceID === bootstrap.workspace_id) {
      setOpen(false);
      return;
    }

    try {
      await post('/api/v1/session/workspace', { workspace_id: workspaceID });
      window.location.assign(`/w/${encodeURIComponent(workspaceSlug)}/home`);
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to switch workspace');
    }
  });
}

function initNewPage() {
  const form = $('#new-page-form');
  if (!form) return;

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const wsSlug = bootstrap.workspace_slug;
    const btn = $('#btn-new-page');
    if (btn) btn.disabled = true;

    try {
      const payload = {
        workspace_id: bootstrap.workspace_id || undefined,
        title: 'Untitled',
      };
      const res = await post('/api/v1/pages', payload);
      const pageId = res?.page?.id || res?.id;
      if (pageId && wsSlug) {
        window.location.assign(`/w/${encodeURIComponent(wsSlug)}/p/${encodeURIComponent(pageId)}`);
        return;
      }
      showToast('Created new page');
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to create page');
    } finally {
      if (btn) btn.disabled = false;
    }
  });
}

function initFavoriteToggle() {
  const favBtn = $('#btn-favorite-page');
  if (!favBtn) return;

  favBtn.addEventListener('click', async () => {
    const pageId = favBtn.dataset.pageId || bootstrap.page_id;
    if (!pageId) return;

    const prev = favBtn.getAttribute('aria-pressed') === 'true';
    const next = !prev;
    favBtn.setAttribute('aria-pressed', next ? 'true' : 'false');
    favBtn.classList.toggle('is-favorited', next);

    try {
      await withRetry(() => patch(`/api/v1/pages/${encodeURIComponent(pageId)}/state`, { favorited: next }));
      showToast(next ? 'Added to favorites' : 'Removed from favorites');
    } catch (err) {
      favBtn.setAttribute('aria-pressed', prev ? 'true' : 'false');
      favBtn.classList.toggle('is-favorited', prev);
      showToast(err instanceof ApiError ? err.message : 'Unable to update favorite');
    }
  });
}

function initInlineTitleRename() {
  const h1 = $('#page-title-h1[contenteditable]');
  if (!h1) return;

  let committedTitle = (h1.dataset.initialTitle || h1.textContent || 'Untitled').trim() || 'Untitled';
  let saving = false;

  h1.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === 'ArrowDown') {
      e.preventDefault();
      document.dispatchEvent(new CustomEvent('metis:focus-first-block'));
    } else if (e.key === 'Escape') {
      e.preventDefault();
      h1.textContent = committedTitle;
      h1.blur();
    }
  });

  h1.addEventListener('blur', async () => {
    if (saving) return;
    const raw = (h1.textContent || '').replace(/\s+/g, ' ').trim();
    const nextTitle = raw || 'Untitled';
    if (h1.textContent !== nextTitle) {
      h1.textContent = nextTitle;
    }
    if (nextTitle === committedTitle) return;

    const pageId = h1.dataset.pageId || bootstrap.page_id;
    if (!pageId) return;

    saving = true;
    const prevTitle = committedTitle;
    const req = patch(`/api/v1/pages/${encodeURIComponent(pageId)}`, { title: nextTitle });
    document.dispatchEvent(new CustomEvent('metis:title-saving', { detail: { pageId, promise: req } }));
    try {
      const res = await req;
      const savedTitle = (res?.page?.title || nextTitle).trim() || 'Untitled';
      committedTitle = savedTitle;
      h1.dataset.initialTitle = savedTitle;
      h1.textContent = savedTitle;

      const crumbCurrent = $('#breadcrumbs .crumb-current');
      if (crumbCurrent) crumbCurrent.textContent = savedTitle;

      for (const navLabel of $$(`.sidebar .nav-item[data-page-id="${CSS.escape(pageId)}"] .nav-label`)) {
        navLabel.textContent = savedTitle;
      }

      document.title = `${savedTitle} — Metis`;

      if (res?.page?.version) {
        const versionPill = $('#page-version-pill');
        if (versionPill) versionPill.textContent = `v${res.page.version} · synced`;
        document.dispatchEvent(new CustomEvent('metis:page-version', { detail: { pageId, version: res.page.version } }));
      }
      showToast('Renamed page');
    } catch (err) {
      h1.textContent = prevTitle;
      showToast(err instanceof ApiError ? err.message : 'Unable to rename page');
    } finally {
      saving = false;
    }
  });
}

function initMobileDrawer() {
  const sidebar = $('#sidebar');
  const scrim = $('#sidebar-scrim');
  const menuBtn = $('#mobile-menu-btn');
  if (!sidebar || !scrim || !menuBtn) return;

  function setDrawerOpen(open) {
    sidebar.classList.toggle('mobile-open', open);
    scrim.classList.toggle('open', open);
    menuBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
    if (open) {
      lastMobileTrigger = document.activeElement;
      const focusable = getFocusable(sidebar);
      if (focusable.length > 0) focusElement(focusable[0]);
    } else if (lastMobileTrigger) {
      focusElement(lastMobileTrigger);
      lastMobileTrigger = null;
    }
  }

  menuBtn.addEventListener('click', () => {
    setDrawerOpen(!sidebar.classList.contains('mobile-open'));
  });

  scrim.addEventListener('click', () => {
    setDrawerOpen(false);
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && sidebar.classList.contains('mobile-open')) {
      setDrawerOpen(false);
    }
  });
}

function initSettingsEnhancements() {
  const slugInput = $('#delete-workspace-confirm');
  const deleteBtn = $('#delete-workspace-btn');
  if (slugInput && deleteBtn) {
    const expected = slugInput.dataset.expectedSlug || '';
    const syncDeleteBtn = () => {
      deleteBtn.disabled = slugInput.value.trim() !== expected;
    };
    syncDeleteBtn();
    slugInput.addEventListener('input', syncDeleteBtn);
  }

  on(document, 'change', '[data-member-role-select]', async (_e, selectEl) => {
    const membershipID = selectEl.dataset.membershipId;
    const prevRole = selectEl.dataset.currentRole || selectEl.value;
    const nextRole = selectEl.value;
    if (!membershipID || nextRole === prevRole) return;

    selectEl.disabled = true;
    try {
      await patch(`/api/v1/memberships/${encodeURIComponent(membershipID)}`, { role: nextRole });
      selectEl.dataset.currentRole = nextRole;
      showToast('Member role updated');
    } catch (err) {
      selectEl.value = prevRole;
      showToast(err instanceof ApiError ? err.message : 'Unable to update member role');
    } finally {
      selectEl.disabled = false;
    }
  });
}

function initShareModal() {
  const modal = $('#share-modal');
  const openBtn = $('#open-share');
  if (!modal || !openBtn) return;

  let lastTrigger = null;
  const pageId = modal.dataset.pageId || bootstrap.page_id;

  const closeModal = () => {
    if (modal.open) modal.close();
    if (lastTrigger) {
      focusElement(lastTrigger);
      lastTrigger = null;
    }
  };

  openBtn.addEventListener('click', () => {
    lastTrigger = openBtn;
    modal.showModal();
  });

  $('#close-share', modal)?.addEventListener('click', closeModal);
  $('#done-share', modal)?.addEventListener('click', closeModal);
  modal.addEventListener('click', (e) => {
    if (e.target === modal) closeModal();
  });

  on(modal, 'click', '.modal-tab[data-share-tab]', (_e, tab) => {
    $$('.modal-tab', modal).forEach((t) => {
      const act = t === tab;
      t.classList.toggle('active', act);
      t.setAttribute('aria-selected', act ? 'true' : 'false');
    });
    const isShare = tab.dataset.shareTab !== 'publish';
    $('#share-tab-share', modal)?.classList.toggle('hidden', !isShare);
    $('#share-tab-publish', modal)?.classList.toggle('hidden', isShare);
  });

  const inviteForm = $('#share-invite-form', modal);
  if (inviteForm) {
    inviteForm.addEventListener('submit', async (e) => {
      e.preventDefault();
      const input = $('#share-invite-email', modal);
      const roleSel = $('#share-invite-role', modal);
      const email = (input?.value || '').trim();
      const role = roleSel?.value || 'edit';
      if (!email || !pageId) return;
      try {
        const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/invite`, { email, role });
        const list = $('#share-access-list', modal);
        if (list) {
          const label = res?.grant ? email : `${email} (Invited)`;
          list.appendChild(el('div', { className: 'access-row' },
            el('div', { className: 'access-person' },
              el('span', { className: 'avatar-pill av-h', 'aria-hidden': 'true', textContent: email.slice(0, 1).toUpperCase() }),
              el('div', null,
                el('div', { className: 'access-name', textContent: label }),
                el('div', { className: 'access-sub', textContent: 'Invited just now' })
              )
            ),
            el('span', { className: 'badge-neutral', textContent: role })
          ));
        }
        if (input) input.value = '';
        showToast(`Invited ${email}`);
      } catch (err) {
        showToast(err instanceof ApiError ? err.message : 'Unable to send invite');
      }
    });
  }

  on(modal, 'change', '[data-grant-select]', async (_e, sel) => {
    const grantId = sel.dataset.grantSelect;
    const prev = sel.dataset.currentRole || sel.value;
    const next = sel.value;
    if (!grantId || !pageId) return;
    sel.disabled = true;
    try {
      const roleVal = next === '__remove__' ? null : next;
      await patch(`/api/v1/pages/${encodeURIComponent(pageId)}/share/grants/${encodeURIComponent(grantId)}`, { role: roleVal });
      if (next === '__remove__') {
        sel.closest('.access-row')?.remove();
        showToast('Removed access');
      } else {
        sel.dataset.currentRole = next;
        showToast('Updated access level');
      }
    } catch (err) {
      sel.value = prev;
      showToast(err instanceof ApiError ? err.message : 'Unable to update access');
    } finally {
      sel.disabled = false;
    }
  });

  const generalSel = $('#share-general-role', modal);
  if (generalSel) {
    generalSel.addEventListener('change', async () => {
      const prev = generalSel.dataset.currentRole || '';
      const next = generalSel.value;
      if (!pageId) return;
      try {
        await patch(`/api/v1/pages/${encodeURIComponent(pageId)}/share`, { general_role: next || null });
        generalSel.dataset.currentRole = next;
        showToast('Updated general access');
      } catch (err) {
        generalSel.value = prev;
        showToast(err instanceof ApiError ? err.message : 'Unable to update general access');
      }
    });
  }

  const pubToggle = $('#pub-toggle', modal);
  const indexToggle = $('#index-toggle', modal);
  const pubBox = $('#pub-url-box', modal);
  const pubField = $('#pub-url-field', modal);
  const copyPubBtn = $('#copy-pub-url', modal);

  async function savePublish(pubChecked, idxChecked) {
    const res = await patch(`/api/v1/pages/${encodeURIComponent(pageId)}/share`, {
      published: pubChecked,
      allow_index: idxChecked,
    });
    if (pubBox) pubBox.classList.toggle('is-suppressed', !pubChecked);
    if (copyPubBtn) copyPubBtn.disabled = !pubChecked;
    if (pubField && res?.publish?.url) pubField.textContent = res.publish.url;
    else if (pubField && !pubChecked) pubField.textContent = 'Not published';
  }

  if (pubToggle) {
    pubToggle.addEventListener('click', async () => {
      const prev = pubToggle.getAttribute('aria-checked') === 'true';
      const next = !prev;
      const idxChecked = indexToggle?.getAttribute('aria-checked') === 'true';
      pubToggle.setAttribute('aria-checked', String(next));
      try {
        await savePublish(next, idxChecked);
        showToast(next ? 'Page published' : 'Page unpublished');
      } catch (err) {
        pubToggle.setAttribute('aria-checked', String(prev));
        showToast(err instanceof ApiError ? err.message : 'Unable to update publish settings');
      }
    });
  }

  if (indexToggle) {
    indexToggle.addEventListener('click', async () => {
      const prev = indexToggle.getAttribute('aria-checked') === 'true';
      const next = !prev;
      const pubChecked = pubToggle?.getAttribute('aria-checked') === 'true';
      indexToggle.setAttribute('aria-checked', String(next));
      try {
        await savePublish(pubChecked, next);
      } catch (err) {
        indexToggle.setAttribute('aria-checked', String(prev));
        showToast(err instanceof ApiError ? err.message : 'Unable to update indexing');
      }
    });
  }

  $('#create-share-link-btn', modal)?.addEventListener('click', async () => {
    if (!pageId) return;
    try {
      const res = await post(`/api/v1/pages/${encodeURIComponent(pageId)}/share/links`, { role: 'view' });
      const list = $('#share-links-list', modal);
      if (list && res?.link?.url) {
        const lid = res.link.id || '';
        list.appendChild(el('div', { className: 'access-row', dataset: { linkId: lid } },
          el('span', { className: 'pub-url-field', textContent: res.link.url }),
          el('button', { className: 'btn btn-danger btn-xs', type: 'button', textContent: 'Revoke', dataset: { revokeLink: lid } })
        ));
      }
      showToast('Share link created');
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to create share link');
    }
  });

  on(modal, 'click', '[data-revoke-link]', async (_e, btn) => {
    const lid = btn.dataset.revokeLink;
    if (!lid) return;
    try {
      await del(`/api/v1/share-links/${encodeURIComponent(lid)}`);
      btn.closest('.access-row')?.remove();
      showToast('Share link revoked');
    } catch (err) {
      showToast(err instanceof ApiError ? err.message : 'Unable to revoke share link');
    }
  });

  const copyCanonicalBtn = $('#copy-share-link', modal);
  copyCanonicalBtn?.addEventListener('click', async () => {
    const url = copyCanonicalBtn.dataset.canonicalUrl || window.location.href;
    try {
      await navigator.clipboard.writeText(url);
      const lbl = $('#copy-share-label', modal);
      if (lbl) {
        lbl.textContent = 'Copied!';
        setTimeout(() => { lbl.textContent = 'Copy link'; }, 1500);
      }
      showToast('Page link copied');
    } catch {
      showToast('Unable to copy link');
    }
  });

  copyPubBtn?.addEventListener('click', async () => {
    const url = pubField?.textContent || '';
    if (!url) return;
    try {
      await navigator.clipboard.writeText(url);
      showToast('Public URL copied');
    } catch {
      showToast('Unable to copy URL');
    }
  });
}

function initFileDropUpload() {
  const editor = $('[data-island="editor"]');
  if (!editor || editor.dataset.canEdit !== 'true') return;
  const pageId = editor.dataset.pageId || bootstrap.page_id;
  if (!pageId) return;

  editor.addEventListener('drop', async (e) => {
    const files = e.dataTransfer?.files;
    if (!files || files.length === 0) return;
    e.preventDefault();
    const file = files[0];
    const fd = new FormData();
    fd.append('file', file);
    fd.append('page_id', pageId);
    const headers = {};
    const csrf = getCSRFToken();
    if (csrf) headers['X-CSRF-Token'] = csrf;

    try {
      const resp = await fetch('/api/v1/files', { method: 'POST', headers, body: fd, credentials: 'same-origin' });
      if (!resp.ok) {
        const errBody = await resp.json().catch(() => null);
        throw new Error(errBody?.detail || errBody?.title || 'Upload failed');
      }
      showToast(`Uploaded ${file.name}`);
    } catch (err) {
      showToast(err.message || 'Unable to upload file');
    }
  });
}

function initRealtimeChrome() {
  if (!bootstrap.user_id && !bootstrap.workspace_id) return;
  const topics = [];
  if (bootstrap.workspace_id) {
    topics.push(`tree:${bootstrap.workspace_id}`, `presence:${bootstrap.workspace_id}`);
  }
  if (bootstrap.user_id) topics.push(`inbox:${bootstrap.user_id}`);
  if (bootstrap.page_id) topics.push(`page:${bootstrap.page_id}`);

  const stack = $('#topbar-presence-stack');
  const avPalette = ['av-l', 'av-e', 'av-h', 'av-m'];
  let badgeTimer = null;

  function renderPresence(users) {
    if (!stack || !Array.isArray(users)) return;
    clearChildren(stack);
    const peers = users.filter((u) => u && u.id && u.id !== bootstrap.user_id);
    const visible = peers.slice(0, 4);
    visible.forEach((u, idx) => {
      const cls = avPalette.includes(u.color) ? u.color : avPalette[idx % avPalette.length];
      const name = (u.name || 'Member').trim();
      const initial = name ? name[0].toUpperCase() : 'M';
      stack.appendChild(el('span', {
        className: `avatar-dot ${cls}`,
        title: name,
        textContent: initial,
      }));
    });
    if (peers.length > 4) {
      stack.appendChild(el('span', {
        className: 'avatar-dot av-overflow',
        title: `${peers.length - 4} more active`,
        textContent: `+${peers.length - 4}`,
      }));
    }
  }

  function refreshInboxBadge() {
    clearTimeout(badgeTimer);
    badgeTimer = setTimeout(async () => {
      try {
        const res = await get('/api/v1/notifications?limit=1&filter=all');
        if (typeof res?.unread === 'number') {
          const n = Math.max(0, res.unread);
          const badge = $('#sidebar-inbox-badge');
          if (badge) {
            badge.textContent = String(n);
            badge.classList.toggle('hidden', n === 0);
          }
          const tabCount = $('#inbox-tab-unread-count');
          if (tabCount) tabCount.textContent = String(n);
        }
      } catch { /* ignore transient badge refresh error */ }
    }, 200);
  }

  subscribeRealtime(topics, (frame) => {
    if (frame.type === 'presence') {
      renderPresence(frame.users);
    } else if (frame.topic && frame.topic === `inbox:${bootstrap.user_id}`) {
      refreshInboxBadge();
    } else if (frame.type === 'acl.changed') {
      document.dispatchEvent(new CustomEvent('metis:acl-changed', { detail: frame }));
      if (frame.revoked) {
        showToast('Access permissions changed — please reload');
      }
    }
  }, { since: Number(bootstrap.page_version || 0) });
}

function boot() {
  initTheme();
  initDensity();
  initSidebarCollapse();
  initWorkspaceSwitcher();
  initNewPage();
  initFavoriteToggle();
  initInlineTitleRename();
  initMobileDrawer();
  initSettingsEnhancements();
  initShareModal();
  initFileDropUpload();
  initRealtimeChrome();
}

boot();
