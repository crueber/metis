import { post as apiPost, remotePrefix } from '../../js/api.js';
import { readBootstrap } from '../../js/dom.js';

let treeSyncSeq = 0;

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

function renderSidebarBranch(pg, { bootstrap, el, pageHref, childrenMap }) {
  const kids = childrenMap?.get(pg.id) || [];
  const title = pg.title || 'Untitled';
  const wrap = el('div', { className: 'nav-row-wrap' });
  if (pg.has_children && !kids.length) {
    wrap.append(el('button', {
      className: 'nav-expand',
      type: 'button',
      dataset: { lazyExpand: pg.id },
      'aria-expanded': 'false',
      'aria-label': `Expand ${title}`,
    }, '▸'));
  }
  const link = el('a', {
    className: `nav-item${pg.id === bootstrap?.page_id ? ' active' : ''}`,
    href: pageHref(bootstrap?.workspace_slug || '', pg.id),
    dataset: { pageId: pg.id, dropParent: pg.id },
    draggable: true,
  }, el('span', { className: 'nav-item-left' },
    el('span', { className: 'nav-icon', 'aria-hidden': 'true' }, pg.icon || makePageIcon()),
    el('span', { className: 'nav-label' }, title)));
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
  if (kids.length) {
    const nested = el('div', { className: 'nav-nested' });
    for (const kid of kids) nested.append(renderSidebarBranch(kid, { bootstrap, el, pageHref, childrenMap }));
    frag.append(nested);
  } else if (pg.has_children) {
    frag.append(el('div', { className: 'nav-nested', dataset: { lazyChildren: pg.id }, hidden: true }));
  }
  return frag;
}

function syncWSFormState(hostSelect, hostField, kindField, kindSelect, isStandalone, remoteCount) {
  const hasHost = Boolean((hostSelect?.value || '').trim());
  const allowShared = !isStandalone || hasHost;
  if (hostField && remoteCount !== null) hostField.hidden = isStandalone && remoteCount === 0;
  if (kindField) kindField.hidden = !allowShared;
  if (kindSelect) {
    const sharedOpt = kindSelect.querySelector('option[value="shared"]');
    if (sharedOpt) sharedOpt.disabled = !allowShared;
    if (!allowShared) kindSelect.value = 'private';
  }
}

function makeOption(value, label) {
  const opt = document.createElement('option');
  opt.value = value;
  opt.textContent = label;
  return opt;
}

function populateHostSelect(hostSelect, remotes, isStandalone) {
  if (!hostSelect) return;
  hostSelect.replaceChildren(
    makeOption('', isStandalone ? 'This Metis instance (local)' : 'This Metis instance')
  );
  for (const rm of remotes) {
    hostSelect.appendChild(makeOption(rm.id, `${rm.name} (${rm.server_url})`));
  }
}

const isDesktopWebview = () => location.protocol === 'wails:' || location.hostname === 'wails.localhost';

function isPrivateOrLoopbackHost(hostname) {
  const h = String(hostname || '').replace(/^\[|\]$/g, '').toLowerCase();
  if (!h) return false;
  if (h === 'localhost' || h.endsWith('.localhost') || h === '::1') return true;
  if (/^127\./.test(h) || /^10\./.test(h) || /^192\.168\./.test(h)) return true;
  const m172 = /^172\.(\d+)\./.exec(h);
  if (m172 && Number(m172[1]) >= 16 && Number(m172[1]) <= 31) return true;
  return /^(fc|fd)[0-9a-f]{2}:/.test(h);
}

function validateRemoteAuthorizeURL(authorizeUrl, serverUrl) {
  let expected;
  let target;
  try {
    expected = new URL(serverUrl);
    target = new URL(authorizeUrl);
  } catch {
    throw new Error('Invalid remote authorization URL.');
  }
  const allowedProtocol = (u) => (
    u.protocol === 'https:' ||
    (u.protocol === 'http:' && isPrivateOrLoopbackHost(u.hostname))
  );
  if (!allowedProtocol(expected) || !allowedProtocol(target) || target.origin !== expected.origin) {
    throw new Error('Remote authorization URL failed origin validation.');
  }
  return target.href;
}

function bindConnectForm(form, urlEl, nameEl, tokEl, { get, post, fail, showToast }, onDone) {
  if (!form || form.dataset.federatedBound) return;
  form.dataset.federatedBound = '1';
  let busy = false;
  const submitBtn = form.querySelector('button[type="submit"]');
  const defaultBtnText = submitBtn?.textContent || 'Connect server';
  const setBusy = (on, label) => {
    busy = on;
    if (submitBtn) {
      submitBtn.disabled = on;
      submitBtn.textContent = on ? (label || 'Connecting…') : defaultBtnText;
    }
  };
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (busy) return;
    const server_url = (urlEl?.value || '').trim();
    const name = (nameEl?.value || '').trim();
    const access_token = (tokEl?.value || '').trim();
    if (!server_url) return;
    setBusy(true, 'Connecting…');
    try {
      if (access_token) {
        await post('/api/v1/remotes', { name, server_url, access_token });
        form.reset();
        showToast('Remote server connected');
        onDone?.();
      } else if (isDesktopWebview()) {
        const out = await post('/_desktop/remotes/oauth/start', { name, server_url });
        if (!out?.flow_id) throw new Error('Unable to start browser sign-in.');
        setBusy(true, 'Waiting for browser sign-in…');
        showToast('Finish signing in via your browser to connect.');
        const deadline = Date.now() + 300000;
        while (Date.now() < deadline) {
          await new Promise((r) => setTimeout(r, 1000));
          const st = await get(`/_desktop/remotes/oauth/status?id=${encodeURIComponent(out.flow_id)}`);
          if (st?.status === 'connected') {
            form.reset();
            showToast(`Connected to ${st.remote?.name || name || 'remote server'}`);
            onDone?.();
            return;
          }
          if (st?.status === 'cancelled') {
            showToast('Connection cancelled');
            return;
          }
          if (st?.status === 'error') {
            throw new Error(st.error || 'Remote sign-in failed');
          }
        }
        throw new Error('Remote sign-in timed out. Please try again.');
      } else {
        const out = await post('/api/v1/remotes/oauth/start', { name, server_url });
        if (out?.authorize_url) {
          window.location.assign(validateRemoteAuthorizeURL(out.authorize_url, server_url));
        }
      }
    } catch (err) { fail(err); } finally {
      setBusy(false);
    }
  });
}

async function submitWorkspaceCreate(target, name, kind, { post, fail }, onBeforeRedirect) {
  try {
    const isRemote = target.startsWith('/r/');
    const r = await post(target, { name, kind }, { local: !isRemote });
    onBeforeRedirect?.();
    if (r?.workspace?.slug) {
      const hostPrefix = isRemote ? target.slice(0, target.indexOf('/api/')) : '';
      location.assign(`${hostPrefix}/w/${encodeURIComponent(r.workspace.slug)}/home`);
    }
  } catch (err) { fail(err); }
}

let ctxMenuEl = null;
let ctxCloseCleanup = null;
let ctxPinnedSet = null;

function closePageContextMenu() {
  if (ctxCloseCleanup) {
    ctxCloseCleanup();
    ctxCloseCleanup = null;
  }
  if (ctxMenuEl) ctxMenuEl.hidden = true;
}

export default {
  initSwitcher({ get, post, del, fail, goHome, showToast, menu, wsModal, wsForm }) {
    const remoteList = document.getElementById('remote-ws-list');
    const hostSelect = document.getElementById('new-ws-host');
    const hostField = document.getElementById('new-ws-host-field');
    const kindField = document.getElementById('new-ws-kind-field');
    const kindSelect = document.getElementById('new-ws-kind');
    const connModal = document.getElementById('connect-remote-modal');
    const connForm = document.getElementById('connect-remote-form');
    const isStandalone = wsForm?.dataset.standalone === '1';

    const sync = (cnt = null) => syncWSFormState(hostSelect, hostField, kindField, kindSelect, isStandalone, cnt);
    sync(0);
    hostSelect?.addEventListener('change', () => sync());
    document.getElementById('btn-new-workspace')?.addEventListener('click', () => sync());

    const loadRemotes = async () => {
      try {
        const res = await get('/api/v1/remotes?probe=1');
        const remotes = res?.remotes || [];
        populateHostSelect(hostSelect, remotes, isStandalone);
        sync(remotes.length);
        if (remoteList) {
          remoteList.replaceChildren();
          if (remotePrefix) {
            const sepLocal = document.createElement('div');
            sepLocal.className = 'ws-menu-sep';
            remoteList.appendChild(sepLocal);
            const backLocal = document.createElement('a');
            backLocal.className = 'ws-menu-item';
            backLocal.href = '/';
            backLocal.textContent = '← Local workspace (This device)';
            remoteList.appendChild(backLocal);
          }
          for (const rm of remotes) {
            const sep = document.createElement('div');
            sep.className = 'ws-menu-sep';
            remoteList.appendChild(sep);
            const hdr = document.createElement('div');
            hdr.className = 'new-menu-label';
            hdr.textContent = `${rm.name} · ${rm.server_url}`;
            remoteList.appendChild(hdr);
            if (rm.error) {
              const errEl = document.createElement('div');
              errEl.className = 'ws-menu-item';
              errEl.textContent = `Offline (${rm.error})`;
              remoteList.appendChild(errEl);
            } else {
              for (const ws of rm.workspaces || []) {
                const a = document.createElement('a');
                a.className = 'ws-menu-item';
                a.href = `/r/${encodeURIComponent(rm.id)}/w/${encodeURIComponent(ws.slug)}/home`;
                a.textContent = `${ws.name} (${ws.kind || 'remote'})`;
                remoteList.appendChild(a);
              }
            }
            const rmBtn = document.createElement('button');
            rmBtn.className = 'ws-menu-item danger';
            rmBtn.type = 'button';
            rmBtn.textContent = `Disconnect ${rm.name}`;
            rmBtn.addEventListener('click', () => {
              del(`/api/v1/remotes/${encodeURIComponent(rm.id)}`).then(() => {
                showToast(`Disconnected ${rm.name}`);
                loadRemotes();
              }).catch(fail);
            });
            remoteList.appendChild(rmBtn);
          }
        }
      } catch (e) { fail(e); }
    };

    loadRemotes();

    bindConnectForm(
      connForm,
      document.getElementById('remote-server-url'),
      document.getElementById('remote-server-name'),
      document.getElementById('remote-access-token'),
      { get, post, fail, showToast },
      () => { connModal?.close?.(); loadRemotes(); }
    );

    if (wsForm && !wsForm.dataset.federatedBound) {
      wsForm.dataset.federatedBound = '1';
      wsForm.addEventListener('submit', async (e) => {
        const hostId = (hostSelect?.value || '').trim();
        const kind = (kindSelect?.value || 'private').trim();
        if (!hostId && kind === 'private') return;
        e.preventDefault();
        e.stopImmediatePropagation();
        const name = (document.getElementById('new-ws-name')?.value || '').trim();
        if (!name) return;
        const target = hostId ? `/r/${encodeURIComponent(hostId)}/api/v1/workspaces` : '/api/v1/workspaces';
        await submitWorkspaceCreate(target, name, kind, { post, goHome, fail }, () => wsModal?.close?.());
      }, true);
    }
    return menu;
  },

  async initServersSettings({ get, post, del, fail, goHome, showToast }) {
    const panel = document.getElementById('settings-remotes-panel');
    const hostSelect = document.getElementById('settings-ws-host');
    const hostField = document.getElementById('settings-ws-host-field');
    const kindField = document.getElementById('settings-ws-kind-field');
    const kindSelect = document.getElementById('settings-ws-kind');
    const wsForm = document.getElementById('settings-create-ws-form');
    const isStandalone = wsForm?.dataset.standalone === '1';

    const sync = (cnt = null) => syncWSFormState(hostSelect, hostField, kindField, kindSelect, isStandalone, cnt);
    sync(0);
    hostSelect?.addEventListener('change', () => sync());

    const refresh = async () => {
      try {
        const res = await get('/api/v1/remotes?probe=1');
        const remotes = res?.remotes || [];
        populateHostSelect(hostSelect, remotes, isStandalone);
        sync(remotes.length);
        if (!panel) return;
        panel.replaceChildren();
        if (!remotes.length) {
          const empty = document.createElement('p');
          empty.className = 'settings-section-desc';
          empty.textContent = 'No hosted servers connected yet. Add one above to access shared workspaces.';
          panel.appendChild(empty);
          return;
        }
        for (const rm of remotes) {
          const row = document.createElement('div');
          row.className = 'danger-row';
          const info = document.createElement('div');
          const title = document.createElement('div');
          title.className = 'danger-title';
          title.textContent = `${rm.name} (${rm.server_url})`;
          info.appendChild(title);
          const desc = document.createElement('div');
          desc.className = 'danger-desc';
          if (rm.error) {
            desc.textContent = `Offline: ${rm.error}`;
          } else if (!(rm.workspaces || []).length) {
            desc.textContent = 'Connected — no workspaces available yet.';
          } else {
            rm.workspaces.forEach((ws, idx) => {
              if (idx > 0) desc.appendChild(document.createTextNode(' · '));
              const a = document.createElement('a');
              a.className = 'text-link';
              a.href = `/r/${encodeURIComponent(rm.id)}/w/${encodeURIComponent(ws.slug)}/home`;
              a.textContent = `${ws.name} (${ws.kind || 'remote'})`;
              desc.appendChild(a);
            });
          }
          info.appendChild(desc);
          row.appendChild(info);
          const btn = document.createElement('button');
          btn.className = 'btn btn-danger btn-xs';
          btn.type = 'button';
          btn.textContent = 'Disconnect';
          btn.addEventListener('click', () => {
            del(`/api/v1/remotes/${encodeURIComponent(rm.id)}`).then(() => {
              showToast(`Disconnected ${rm.name}`);
              refresh();
            }).catch(fail);
          });
          row.appendChild(btn);
          panel.appendChild(row);
        }
      } catch (e) { fail(e); }
    };

    await refresh();

    bindConnectForm(
      document.getElementById('settings-connect-remote-form'),
      document.getElementById('settings-remote-url'),
      document.getElementById('settings-remote-name'),
      document.getElementById('settings-remote-token'),
      { get, post, fail, showToast },
      refresh
    );

    if (wsForm && !wsForm.dataset.federatedBound) {
      wsForm.dataset.federatedBound = '1';
      wsForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const name = (document.getElementById('settings-ws-name')?.value || '').trim();
        if (!name) return;
        const hostId = (hostSelect?.value || '').trim();
        const kind = isStandalone && !hostId ? 'private' : (kindSelect?.value || 'private').trim();
        const target = hostId ? `/r/${encodeURIComponent(hostId)}/api/v1/workspaces` : '/api/v1/workspaces';
        await submitWorkspaceCreate(target, name, kind, { post, goHome, fail });
      });
    }
  },

  async initDirectory(panel, { get, post, fail, showToast }) {
    const wsId = panel.dataset.workspaceId;
    const sel = document.getElementById('oidc-dir-user');
    const submit = document.getElementById('oidc-grant-submit');
    const form = document.getElementById('oidc-grant-form');
    if (!wsId || !sel || !form) return;
    const existingEmails = new Set(
      Array.from(document.querySelectorAll('[data-member-email]'))
        .map((el) => (el.dataset.memberEmail || '').trim().toLowerCase())
        .filter(Boolean),
    );
    try {
      const res = await get('/api/v1/users/directory');
      const candidates = (res?.users || []).filter((u) => {
        const email = (u.email || '').trim().toLowerCase();
        return !email || !existingEmails.has(email);
      });
      sel.replaceChildren();
      for (const u of candidates) {
        const name = (u.display_name || '').trim() || u.email || 'User';
        const emailPart = u.email ? ` (${u.email})` : '';
        const tierNote = u.oidc_tier === 'metis_guest' ? ' · Guest' : '';
        sel.appendChild(makeOption(u.id, `${name}${emailPart}${tierNote}`));
      }
      if (!sel.options.length) {
        sel.replaceChildren(makeOption('', 'All signed-in OIDC users already have access'));
        sel.disabled = true;
        if (submit) submit.disabled = true;
      } else {
        sel.disabled = false;
        if (submit) submit.disabled = false;
      }
    } catch {
      sel.replaceChildren(makeOption('', 'Unavailable for current tier'));
      sel.disabled = true;
      if (submit) submit.disabled = true;
    }
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const user_id = (sel.value || '').trim();
      const role = (document.getElementById('oidc-dir-role')?.value || 'user').trim();
      if (!user_id) return;
      try {
        await post(`/api/v1/workspaces/${encodeURIComponent(wsId)}/members`, { user_id, role });
        showToast('Member role updated');
        location.reload();
      } catch (err) { fail(err); }
    });
  },

  async togglePageProtection(act, btn, { patch, fail, showToast, pageId }) {
    if (!pageId) return;
    try {
      if (act === 'toggle-edit-protect') {
        const next = btn.dataset.protected !== 'true';
        await patch(`/api/v1/pages/${encodeURIComponent(pageId)}/protection`, { edit_protected: next });
        btn.dataset.protected = String(next);
        btn.textContent = next ? 'Unlock user edits' : 'Protect page from user edits';
        showToast(next ? 'Page protected from User edits' : 'User edits allowed');
      } else if (act === 'toggle-protect-managers') {
        const next = btn.dataset.protectManagers !== 'true';
        await patch(`/api/v1/pages/${encodeURIComponent(pageId)}/protection`, { protect_managers: next });
        btn.dataset.protectManagers = String(next);
        btn.textContent = next ? 'Allow manager edits' : 'Also lock manager edits';
        showToast(next ? 'Managers restricted on this page' : 'Managers may edit');
      }
    } catch (err) { fail(err); }
  },

  initWorkspaceImport(form, { post, fail, showToast }) {
    if (!form || form.dataset.importBound) return;
    form.dataset.importBound = '1';
    const fileInput = document.getElementById('import-workspace-file');
    const fileLabel = document.getElementById('import-workspace-filename');
    const submitBtn = document.getElementById('btn-import-workspace');
    const statusEl = document.getElementById('import-workspace-status');
    const syncFile = () => {
      const f = fileInput?.files?.[0];
      if (fileLabel) {
        fileLabel.textContent = f ? f.name : 'Choose .zip…';
        if (fileLabel.parentElement) fileLabel.parentElement.title = f ? f.name : '';
      }
      if (submitBtn) submitBtn.disabled = !f;
    };
    syncFile();
    fileInput?.addEventListener('change', syncFile);
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const wsId = (form.dataset.workspaceId || '').trim();
      const slug = (form.dataset.workspaceSlug || '').trim();
      const file = fileInput?.files?.[0];
      if (!wsId || !file) return;
      if (submitBtn) submitBtn.disabled = true;
      if (fileInput) fileInput.disabled = true;
      if (statusEl) {
        statusEl.hidden = false;
        statusEl.textContent = 'Importing archive…';
      }
      try {
        const fd = new FormData();
        fd.append('file', file);
        const res = await post(`/api/v1/workspaces/${encodeURIComponent(wsId)}/import`, fd);
        const summary = `Imported ${res?.imported_pages || 0} page(s), ${res?.imported_blocks || 0} block(s), ${res?.imported_files || 0} file(s).`;
        if (statusEl) statusEl.textContent = summary;
        showToast(summary);
        form.reset();
        syncFile();
        setTimeout(() => {
          if (res?.first_page_id && slug) {
            location.assign(`${remotePrefix}/w/${encodeURIComponent(slug)}/p/${encodeURIComponent(res.first_page_id)}`);
          } else {
            location.reload();
          }
        }, 500);
      } catch (err) {
        if (statusEl) statusEl.textContent = '';
        if (statusEl) statusEl.hidden = true;
        fail(err);
      } finally {
        if (fileInput) fileInput.disabled = false;
        syncFile();
      }
    });
  },

  openPageContextMenu(event, target, h) {
    const { pid, href } = target || {};
    const { bootstrap, post, del, fail, showToast, copyText, ask, mkPage, goPage, goHome, pg, pageHref, enc, getCSRFToken } = h || {};
    const slug = bootstrap?.workspace_slug || '';
    if (!pid || !slug) return;

    closePageContextMenu();
    if (!ctxPinnedSet) ctxPinnedSet = new Set(bootstrap?.pinned_page_ids || []);
    const topbarPinInput = pid === bootstrap?.page_id ? document.querySelector('#page-menu input[name="action"]') : null;
    if (topbarPinInput) {
      if (topbarPinInput.value === 'unpin') ctxPinnedSet.add(pid);
      else ctxPinnedSet.delete(pid);
    }

    if (!ctxMenuEl) {
      ctxMenuEl = document.createElement('div');
      ctxMenuEl.id = 'page-ctx-menu';
      ctxMenuEl.className = 'ws-menu page-ctx-menu';
      ctxMenuEl.setAttribute('role', 'menu');
      ctxMenuEl.setAttribute('aria-label', 'Page actions');
      ctxMenuEl.tabIndex = -1;
      document.body.appendChild(ctxMenuEl);
    }

    const canCreate = Boolean(bootstrap?.can_create_pages ?? (pid === bootstrap?.page_id && bootstrap?.can_edit));
    const canEdit = pid === bootstrap?.page_id ? Boolean(bootstrap?.can_edit) : canCreate;
    const canPin = Boolean(bootstrap?.can_pin);
    const isHosted = !bootstrap?.is_standalone;
    const isPinned = ctxPinnedSet.has(pid);

    ctxMenuEl.replaceChildren();
    const addItem = (label, onClick, cls = '') => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = `ws-menu-item${cls ? ` ${cls}` : ''}`;
      b.setAttribute('role', 'menuitem');
      b.textContent = label;
      b.addEventListener('click', () => {
        closePageContextMenu();
        onClick();
      });
      ctxMenuEl.appendChild(b);
    };

    if (canCreate) addItem('New subpage', () => mkPage({ parent_page_id: pid }));
    if (canEdit) addItem('Duplicate page', () => goPage(post(pg(pid, '/duplicate'), {})));
    if (canPin) {
      addItem(isPinned ? 'Unpin from Home' : 'Pin to Home', async () => {
        const nextAction = isPinned ? 'unpin' : 'pin';
        const csrf = getCSRFToken();
        try {
          const body = new URLSearchParams({ csrf_token: csrf, page_id: pid, action: nextAction, next: location.pathname });
          const resp = await fetch(`${remotePrefix}/w/${enc(slug)}/home/pin`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'X-CSRF-Token': csrf },
            body,
            credentials: 'same-origin',
          });
          if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
          if (nextAction === 'pin') ctxPinnedSet.add(pid);
          else ctxPinnedSet.delete(pid);
          if (topbarPinInput) {
            topbarPinInput.value = nextAction === 'pin' ? 'unpin' : 'pin';
            const topbarBtn = topbarPinInput.form?.querySelector('[data-paction-pin]');
            if (topbarBtn) topbarBtn.textContent = nextAction === 'pin' ? 'Unpin from Home' : 'Pin to Home';
          }
          showToast(nextAction === 'pin' ? 'Pinned to Home' : 'Unpinned from Home');
          if (bootstrap?.screen === 'home') location.reload();
        } catch (err) { fail(err); }
      });
    }
    if (isHosted) {
      addItem('Copy page link', () => {
        const url = new URL(href || pageHref(slug, pid), location.href).href;
        copyText(url).then((ok) => showToast(ok ? 'Link copied' : 'Copy failed'));
      });
    }
    addItem('Export as PNG', () => {
      if (pid === bootstrap?.page_id) {
        import('/static/blocks/export/page-png.js').then((m) => m.default.exportCurrentPagePNG({ showToast })).catch(fail);
      } else {
        location.assign(`${pageHref(slug, pid)}?export=png`);
      }
    });
    if (canEdit) {
      const sep = document.createElement('div');
      sep.className = 'ws-menu-sep';
      sep.setAttribute('role', 'separator');
      ctxMenuEl.appendChild(sep);
      addItem('Delete page', async () => {
        if (await ask('Move this page to trash?')) {
          del(pg(pid)).then(() => (pid === bootstrap?.page_id ? goHome(slug) : location.reload())).catch(fail);
        }
      }, 'danger');
    }

    ctxMenuEl.hidden = false;
    const rect = ctxMenuEl.getBoundingClientRect();
    const x = Math.max(8, Math.min(event.clientX, window.innerWidth - rect.width - 8));
    const y = Math.max(8, Math.min(event.clientY, window.innerHeight - rect.height - 8));
    ctxMenuEl.style.left = `${x}px`;
    ctxMenuEl.style.top = `${y}px`;
    ctxMenuEl.focus?.({ preventScroll: true });

    const onDown = (ev) => { if (!ctxMenuEl.contains(ev.target)) closePageContextMenu(); };
    const onKey = (ev) => {
      if (ev.key === 'Escape') { ev.preventDefault(); closePageContextMenu(); return; }
      if (ev.key !== 'ArrowDown' && ev.key !== 'ArrowUp') return;
      const items = [...ctxMenuEl.querySelectorAll('[role="menuitem"]')];
      if (!items.length) return;
      ev.preventDefault();
      const idx = items.indexOf(document.activeElement);
      const nextIdx = idx < 0 ? 0 : (idx + (ev.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      items[nextIdx]?.focus();
    };
    const onScroll = () => closePageContextMenu();
    const onResize = () => closePageContextMenu();
    document.addEventListener('pointerdown', onDown, true);
    document.addEventListener('keydown', onKey, true);
    window.addEventListener('scroll', onScroll, true);
    window.addEventListener('resize', onResize);
    ctxCloseCleanup = () => {
      document.removeEventListener('pointerdown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', onResize);
    };
  },

  syncPageHeader(pg, bootstrap) {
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
  },

  async syncSidebarTree({ bootstrap, get, el, pageHref }) {
    const tree = document.getElementById('tree-pages');
    const wsId = bootstrap?.workspace_id || '';
    const wsSlug = bootstrap?.workspace_slug || '';
    if (!tree || !wsId || !wsSlug || document.querySelector('.nav-item.is-dragging')) return;
    const seq = ++treeSyncSeq;
    const windowed = !!tree.querySelector('[data-lazy-more-root], [data-lazy-expand]');
    const url = windowed
      ? `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=root&limit=100&offset=0`
      : `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}`;
    let res;
    try {
      res = await get(url);
    } catch {
      return;
    }
    if (seq !== treeSyncSeq || !res) return;
    const pages = res.pages || [];
    const byId = new Map();
    const childrenMap = new Map();
    for (const pg of pages) byId.set(pg.id, pg);
    const roots = [];
    for (const pg of pages) {
      if (!windowed && pg.parent_page_id && byId.has(pg.parent_page_id)) {
        let list = childrenMap.get(pg.parent_page_id);
        if (!list) { list = []; childrenMap.set(pg.parent_page_id, list); }
        list.push(pg);
      } else {
        roots.push(pg);
      }
    }
    const frag = document.createDocumentFragment();
    if (!roots.length) {
      frag.append(el('div', { className: 'nav-empty' }, 'No pages yet'));
    } else {
      for (const pg of roots) frag.append(renderSidebarBranch(pg, { bootstrap, el, pageHref, childrenMap }));
      if (windowed && res.has_more && res.next_offset > 0) {
        frag.append(el('button', {
          className: 'nav-load-more',
          type: 'button',
          dataset: { lazyMoreRoot: String(res.next_offset) },
        }, 'Load more pages…'));
      }
    }
    tree.replaceChildren(frag);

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
      this.syncPageHeader(byId.get(bootstrap.page_id), bootstrap);
    }
  },

  async handleSidebarLazy(btn, { bootstrap, get, el, fail, pageHref }) {
    const wsId = bootstrap?.workspace_id || '';
    const renderNode = (pg) => renderSidebarBranch(pg, { bootstrap, el, pageHref });

    if ('lazyExpand' in btn.dataset) {
      const pid = btn.dataset.lazyExpand;
      const box = btn.closest('.nav-row-wrap')?.nextElementSibling;
      if (!box || box.dataset.lazyChildren !== pid) return;
      if (btn.dataset.loaded === '1') {
        const nextOpen = box.hidden;
        box.hidden = !nextOpen;
        btn.setAttribute('aria-expanded', nextOpen ? 'true' : 'false');
        btn.textContent = nextOpen ? '▾' : '▸';
        return;
      }
      if (btn.dataset.loading === '1') return;
      btn.dataset.loading = '1';
      try {
        const url = `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=${encodeURIComponent(pid)}&limit=100&offset=0`;
        const res = await get(url);
        const frag = document.createDocumentFragment();
        for (const pg of res?.pages || []) frag.append(renderNode(pg));
        if (res?.has_more && res?.next_offset > 0) {
          frag.append(el('button', {
            className: 'nav-load-more',
            type: 'button',
            dataset: { lazyMoreParent: pid, offset: String(res.next_offset) },
          }, 'Load more pages…'));
        }
        box.replaceChildren(frag);
        box.hidden = false;
        btn.dataset.loaded = '1';
        btn.setAttribute('aria-expanded', 'true');
        btn.textContent = '▾';
        if (!box.dataset.boundMore) {
          box.dataset.boundMore = '1';
          box.addEventListener('click', (ev) => {
            const moreBtn = ev.target.closest?.('[data-lazy-more-parent]');
            if (moreBtn) {
              ev.preventDefault(); ev.stopPropagation();
              const off = Number(moreBtn.dataset.offset || 0);
              const pUrl = `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}&parent_id=${encodeURIComponent(pid)}&limit=100&offset=${off}`;
              moreBtn.disabled = true;
              get(pUrl).then((r) => {
                const f = document.createDocumentFragment();
                for (const p of r?.pages || []) f.append(renderNode(p));
                moreBtn.replaceWith(f);
                if (r?.has_more && r?.next_offset > 0) {
                  box.append(el('button', {
                    className: 'nav-load-more',
                    type: 'button',
                    dataset: { lazyMoreParent: pid, offset: String(r.next_offset) },
                  }, 'Load more pages…'));
                }
              }).catch((err) => { moreBtn.disabled = false; fail(err); });
            }
          });
        }
      } catch (err) {
        fail(err);
      } finally {
        delete btn.dataset.loading;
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
        const tree = document.getElementById('tree-pages');
        const frag = document.createDocumentFragment();
        for (const pg of res?.pages || []) frag.append(renderNode(pg));
        btn.replaceWith(frag);
        if (tree && res?.has_more && res?.next_offset > 0) {
          tree.append(el('button', {
            className: 'nav-load-more',
            type: 'button',
            dataset: { lazyMoreRoot: String(res.next_offset) },
          }, 'Load more pages…'));
        }
      } catch (err) {
        btn.disabled = false;
        fail(err);
      }
    }
  },

  initRemoteRealtime(onFrame, onStatus, onOnline, wailsEvents) {
    const connId = decodeURIComponent(remotePrefix.slice(3));
    const wsId = readBootstrap().workspace_id || '';
    (wailsEvents || window.wails?.Events)?.On('metis:remote-realtime', (ev) => {
      const d = ev?.data ?? ev;
      if (d?.conn_id === connId && d?.frame) onFrame(d.frame);
    });
    window.addEventListener('online', () => onOnline?.());
    window.addEventListener('offline', () => onStatus('offline'));
    onStatus(navigator.onLine ? 'connected' : 'offline');
    return (msg) => {
      if (!msg || !connId) return Promise.resolve();
      if (msg.type === 'sub') {
        return apiPost('/_desktop/realtime/sub', {
          conn_id: connId,
          workspace_id: wsId,
          topics: msg.topics || [],
          since: msg.since || 0,
          ...(msg.epoch ? { epoch: msg.epoch } : {}),
        }).then(() => onStatus('connected')).catch(() => onStatus('offline'));
      }
      return apiPost('/_desktop/realtime/send', { conn_id: connId, frame: msg }).catch(() => {});
    };
  },
};
