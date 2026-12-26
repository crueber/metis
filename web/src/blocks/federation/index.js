import { del as apiDel, errMsg, get as apiGet, post as apiPost, remotePrefix, request as apiRequest, scopeUrl } from '../../js/api.js';
import { $, aria, ask as defaultAsk, btn, clearChildren, el, enc, focusElement, getFocusable, on, readBootstrap } from '../../js/dom.js';
import { onRealtimeStatus, subscribeRealtime } from '../../js/realtime.js';
import { showToast } from '../../js/toast.js';
import { syncPageHeader, syncSidebarTree } from '../sidebar/tree.js';

function ensureFederationStyle() {
  if (!$('link[href*="blocks/federation/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/federation/style.css') }));
  }
}

let xferSeq = 0;
let xferState = null;
let xferOpener = null;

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
let ctxWatchedSet = null;
let ctxTargetEl = null;
let ctxOpener = null;

function sanitizeOutboxError(raw) {
  const s = String(raw || '').replace(/[\r\n\t]+/g, ' ').trim();
  if (!s) return '';
  if (/\b(?:dial tcp|lookup |https?:\/\/|ws:\/\/|x509:|tls:)/i.test(s)) {
    return 'Unable to reach remote server.';
  }
  return s.length > 180 ? `${s.slice(0, 179)}…` : s;
}

function closePageContextMenu(restoreFocus = false) {
  if (ctxCloseCleanup) {
    ctxCloseCleanup();
    ctxCloseCleanup = null;
  }
  if (ctxTargetEl) {
    ctxTargetEl.classList.remove('nav-drop-over');
    delete ctxTargetEl.dataset.ctxTarget;
    ctxTargetEl = null;
  }
  const opener = ctxOpener;
  ctxOpener = null;
  if (ctxMenuEl) ctxMenuEl.hidden = true;
  if (restoreFocus && opener?.isConnected && opener.getClientRects?.().length) {
    opener.focus({ preventScroll: true });
  }
}

function wsInitials(name) {
  const s = String(name || '').trim();
  return s ? s[0].toUpperCase() : 'W';
}

function makeGearIcon() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '12');
  svg.setAttribute('height', '12');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.4');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.setAttribute('aria-hidden', 'true');
  const c = document.createElementNS(ns, 'circle');
  c.setAttribute('cx', '8');
  c.setAttribute('cy', '8');
  c.setAttribute('r', '2.1');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('d', 'M8 1.5v1.6M8 12.9v1.6M3.4 3.4l1.1 1.1M11.5 11.5l1.1 1.1M1.5 8h1.6M12.9 8h1.6M3.4 12.6l1.1-1.1M11.5 4.5l1.1-1.1');
  svg.append(c, p);
  return svg;
}

function makeWsGroupHead(label, dotCls, { title = '', gearHref = '', gearLabel = '' } = {}) {
  const head = document.createElement('div');
  head.className = 'ws-group-head';
  const ttl = document.createElement('span');
  ttl.className = 'new-menu-label ws-group-title';
  if (title) ttl.title = title;
  const dot = document.createElement('span');
  dot.className = `ws-dot ${dotCls}`;
  dot.setAttribute('aria-hidden', 'true');
  const txt = document.createElement('span');
  txt.textContent = label;
  ttl.append(dot, txt);
  head.appendChild(ttl);
  if (gearHref) {
    const gear = document.createElement('a');
    gear.className = 'btn-ghost ws-group-gear';
    gear.href = gearHref;
    gear.title = 'Manage hosted servers';
    gear.setAttribute('aria-label', gearLabel || 'Manage hosted servers');
    gear.appendChild(makeGearIcon());
    head.appendChild(gear);
  }
  return head;
}

function buildWsRow({ name, kindLabel, active, href, wsId, wsSlug }) {
  const row = document.createElement(href ? 'a' : 'button');
  row.className = `ws-menu-item${active ? ' active' : ''}`;
  row.setAttribute('role', 'menuitem');
  row.tabIndex = -1;
  if (href) {
    row.href = href;
  } else {
    row.type = 'button';
    row.dataset.switchWsId = wsId;
    row.dataset.switchWsSlug = wsSlug;
  }
  const info = document.createElement('span');
  info.className = 'ws-info';
  const av = document.createElement('span');
  av.className = 'ws-avatar ws-mini-av';
  av.setAttribute('aria-hidden', 'true');
  av.textContent = wsInitials(name);
  const lbl = document.createElement('span');
  lbl.textContent = name;
  info.append(av, lbl);
  if (kindLabel) {
    const badge = document.createElement('span');
    badge.className = 'badge-neutral';
    badge.textContent = kindLabel;
    info.appendChild(badge);
  }
  row.appendChild(info);
  if (active) {
    const chk = document.createElement('span');
    chk.setAttribute('aria-hidden', 'true');
    chk.textContent = '✓';
    row.appendChild(chk);
  }
  return row;
}

let mobDrawerCtrl = null;

function ensureMobileDrawer() {
  if (mobDrawerCtrl) return mobDrawerCtrl;
  const sidebar = $('#sidebar'), scrim = $('#sidebar-scrim');
  if (!sidebar || !scrim) return null;
  const mq = window.matchMedia?.('(max-width: 1024px)'), deskRole = sidebar.getAttribute('role') || 'navigation';
  const isMob = () => (mq ? mq.matches : window.innerWidth <= 1024);
  const bgEls = () => ['.main-column', '.main-wrap', '#main-wrap', '#main-content', '#quickfind', '#quickfind-modal'].map((s) => $(s)).filter(Boolean);
  let lastTrigger = null;
  const setOpen = (open, restore = true) => {
    const mob = isMob(), isOpen = mob && open;
    sidebar.classList.toggle('mobile-open', isOpen);
    scrim.classList.toggle('open', isOpen);
    aria($('#mobile-menu-btn'), 'expanded', isOpen);
    for (const n of bgEls()) n.inert = isOpen;
    if (!mob) {
      sidebar.inert = false;
      sidebar.removeAttribute('aria-hidden');
      sidebar.setAttribute('role', deskRole);
      sidebar.removeAttribute('aria-modal');
      sidebar.setAttribute('aria-label', 'Workspace navigation');
      lastTrigger = null;
    } else if (isOpen) {
      sidebar.inert = false;
      sidebar.removeAttribute('aria-hidden');
      sidebar.setAttribute('role', 'dialog');
      sidebar.setAttribute('aria-modal', 'true');
      sidebar.setAttribute('aria-label', 'Workspace navigation');
      lastTrigger = document.activeElement;
      focusElement($('#sidebar-close-btn', sidebar) || getFocusable(sidebar)[0]);
    } else {
      sidebar.inert = true;
      sidebar.setAttribute('aria-hidden', 'true');
      sidebar.removeAttribute('role');
      sidebar.removeAttribute('aria-modal');
      sidebar.removeAttribute('aria-label');
      if (restore) {
        const t = lastTrigger?.isConnected ? lastTrigger : $('#mobile-menu-btn');
        lastTrigger = null;
        focusElement(t);
      } else lastTrigger = null;
    }
  };
  (window.__metisNav ??= {}).closeDrawer = () => setOpen(false, false);
  on(sidebar, 'click', '#sidebar-close-btn', () => setOpen(false));
  scrim.addEventListener('click', () => setOpen(false));
  document.addEventListener('keydown', (e) => {
    if (!sidebar.classList.contains('mobile-open')) return;
    if (e.key === 'Escape') { e.preventDefault(); setOpen(false); return; }
    if (e.key !== 'Tab') return;
    const fs = getFocusable(sidebar).filter((n) => n.getClientRects().length);
    if (!fs.length) return;
    const first = fs[0], last = fs[fs.length - 1];
    if (e.shiftKey ? (document.activeElement === first || !sidebar.contains(document.activeElement)) : document.activeElement === last) {
      e.preventDefault();
      focusElement(e.shiftKey ? last : first);
    }
  });
  mobDrawerCtrl = {
    sync: () => setOpen(false, false),
    toggle: () => setOpen(!sidebar.classList.contains('mobile-open')),
  };
  return mobDrawerCtrl;
}

export default {
  initMobileDrawer(syncOnly = false) {
    const c = ensureMobileDrawer();
    if (c && syncOnly) c.sync();
  },
  toggleMobileDrawer() {
    ensureMobileDrawer()?.toggle();
  },
  initRealtimeShell({ bootstrap, get, el, emit, enc, showToast, pageHref }) {
    if (document.getElementById('share-modal')) ensureFederationStyle();
    const wsId = bootstrap.workspace_id, uid = bootstrap.user_id;
    if (!uid && !wsId) return;
    const treeTopic = wsId ? `tree:${wsId}` : '';
    const topics = [treeTopic, wsId && `presence:${wsId}`, uid && `inbox:${uid}`].filter(Boolean);
    let badgeTimer = null, treeTimer = null, lastTreeVer = 0, missedWhileRetrying = false;
    const scheduleTreeSync = () => {
      clearTimeout(treeTimer);
      treeTimer = setTimeout(() => syncSidebarTree({ bootstrap, get, el, pageHref }).catch(() => {}), 200);
    };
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
      } else if (f.type === 'error' && f.retryable) {
        missedWhileRetrying = true;
      } else if (f.type === 'subscribed' && treeTopic && typeof f.versions?.[treeTopic] === 'number') {
        const nextVer = f.versions[treeTopic];
        if ((lastTreeVer > 0 && nextVer > lastTreeVer) || missedWhileRetrying) scheduleTreeSync();
        missedWhileRetrying = false;
        lastTreeVer = Math.max(lastTreeVer, nextVer);
      } else if (treeTopic && ((f.type === 'inv' && f.topic === treeTopic) || f.type === 'resync')) {
        if (typeof f.version === 'number') lastTreeVer = Math.max(lastTreeVer, f.version);
        scheduleTreeSync();
      } else if (f.type === 'acl.changed') {
        emit('metis:acl-changed', f);
        if (f.revoked) showToast('Permissions changed — reload');
      }
    });
    document.addEventListener('metis:page-meta', (e) => { if (e.detail) syncPageHeader(e.detail, bootstrap); });
  },

  initDesktop({ post, showToast, fail }) {
    if (document.documentElement.dataset.deskBound) return;
    document.documentElement.dataset.deskBound = '1';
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
    import('../updater/index.js').then((m) => m.initDesktopUpdateNotifier?.({ showToast, fail })).catch(() => {});
  },
  initSwitcher({ get, post, fail, goHome, showToast, trigger, menu, setOpen, wsModal, wsForm, bootstrap, skipProbe = false }) {
    const localList = document.getElementById('ws-local-list');
    const remoteList = document.getElementById('remote-ws-list');
    const hostSelect = document.getElementById('new-ws-host');
    const hostField = document.getElementById('new-ws-host-field');
    const kindField = document.getElementById('new-ws-kind-field');
    const kindSelect = document.getElementById('new-ws-kind');
    const connModal = document.getElementById('connect-remote-modal');
    const connForm = document.getElementById('connect-remote-form');
    const isStandalone = wsForm?.dataset.standalone === '1';
    const curBoot = bootstrap || readBootstrap() || {};
    const ssrLocalWorkspaces = [...(localList?.querySelectorAll('[data-switch-ws-id]') || [])].map((b) => ({
      id: b.dataset.switchWsId || '',
      slug: b.dataset.switchWsSlug || '',
      name: b.querySelector('.ws-info > span:nth-child(2)')?.textContent || '',
      kind: b.dataset.wsKind || '',
    }));

    const sync = (cnt = null) => syncWSFormState(hostSelect, hostField, kindField, kindSelect, isStandalone, cnt);
    if (menu && !menu.dataset.swBound) {
      menu.dataset.swBound = '1';
      sync(0);
      hostSelect?.addEventListener('change', () => sync());
      document.getElementById('btn-new-workspace')?.addEventListener('click', () => sync());
      if (remotePrefix && (curBoot.is_standalone || isDesktopWebview())) {
        menu.querySelector('form[action$="/logout"]')?.remove();
      }
      on(menu, 'click', '[data-switch-ws-id]', (_e, b) => {
        const { switchWsId: id, switchWsSlug: slug } = b.dataset;
        if (!id || !slug) return;
        if (id === curBoot.workspace_id) return setOpen?.(false);
        post('/api/v1/session/workspace', { workspace_id: id }).then(() => goHome(slug)).catch(fail);
      });
      for (const [id, m, f, s] of [['#btn-new-workspace', wsModal, '#new-ws-name', '#close-new-ws,#cancel-new-ws'], ['#btn-connect-remote', connModal, '#remote-server-url', '#close-connect-remote,#cancel-connect-remote']]) {
        let opener = null;
        $(id, menu)?.addEventListener('click', () => {
          const ae = document.activeElement;
          opener = !ae || ae === document.body || menu.contains(ae) ? trigger : ae;
          setOpen?.(false);
          m?.showModal?.();
          focusElement($(f, m));
        });
        if (m) {
          on(m, 'click', s, () => m.close());
          m.addEventListener('close', () => { focusElement(opener?.isConnected ? opener : trigger); opener = null; });
        }
      }
    }

    const loadRemotes = async () => {
      try {
        const [res, localRes] = await Promise.all([
          get('/api/v1/remotes?probe=1'),
          get('/api/v1/workspaces', { local: true }).catch(() => null),
        ]);
        const remotes = res?.remotes || [];
        populateHostSelect(hostSelect, remotes, isStandalone);
        sync(remotes.length);

        if (remotePrefix && (isDesktopWebview() || isStandalone)) {
          menu?.querySelector('form[action$="/logout"]')?.remove();
        }

        const localWorkspaces = localRes?.workspaces?.length
          ? localRes.workspaces
          : (!remotePrefix ? ssrLocalWorkspaces : []);
        const localSettingsSlug = localWorkspaces[0]?.slug || (!remotePrefix ? curBoot.workspace_slug : '') || 'local';
        const localSettingsHref = `/w/${encodeURIComponent(localSettingsSlug)}/settings/servers`;
        const deskLocal = isStandalone || isDesktopWebview();

        const ae = document.activeElement;
        const focusInDynamic = Boolean(ae && ((localList && localList.contains(ae)) || (remoteList && remoteList.contains(ae))));
        const focusedWsId = focusInDynamic ? (ae?.dataset?.switchWsId || '') : '';
        const focusedHref = focusInDynamic ? (ae?.getAttribute?.('href') || '') : '';

        if (localList) {
          localList.replaceChildren();
          if (remotes.length > 0 || remotePrefix) {
            localList.appendChild(makeWsGroupHead('This device', 'dot-amber'));
          }
          for (const ws of localWorkspaces) {
            const k = ws.kind === 'private' && deskLocal ? 'local' : (ws.kind || 'local');
            const isAct = !remotePrefix && ws.id === curBoot.workspace_id;
            localList.appendChild(buildWsRow({
              name: ws.name,
              kindLabel: k,
              active: isAct,
              ...(remotePrefix
                ? { href: `/w/${encodeURIComponent(ws.slug)}/home` }
                : { wsId: ws.id, wsSlug: ws.slug }),
            }));
          }
        }

        let activeRemote = null;
        let activeRemoteWs = null;
        if (remoteList) {
          remoteList.replaceChildren();
          for (const rm of remotes) {
            const sep = document.createElement('div');
            sep.className = 'ws-menu-sep';
            sep.setAttribute('role', 'separator');
            remoteList.appendChild(sep);
            remoteList.appendChild(makeWsGroupHead(rm.name, rm.error ? 'dot-slate' : 'dot-sage', {
              title: rm.server_url || '',
              gearHref: localSettingsHref,
              gearLabel: `Manage ${rm.name}`,
            }));
            const rmPref = `/r/${encodeURIComponent(rm.id)}`;
            const isThisRemote = remotePrefix === rmPref || remotePrefix === `/r/${rm.id}`;
            if (rm.error) {
              const errEl = document.createElement('div');
              errEl.className = 'ws-menu-item';
              errEl.textContent = `Offline (${sanitizeOutboxError(rm.error)})`;
              remoteList.appendChild(errEl);
            } else {
              for (const ws of rm.workspaces || []) {
                const isAct = isThisRemote && (ws.id === curBoot.workspace_id || ws.slug === curBoot.workspace_slug);
                if (isAct) {
                  activeRemote = rm;
                  activeRemoteWs = ws;
                }
                remoteList.appendChild(buildWsRow({
                  name: ws.name,
                  kindLabel: ws.kind || 'remote',
                  active: isAct,
                  href: `/r/${encodeURIComponent(rm.id)}/w/${encodeURIComponent(ws.slug)}/home`,
                }));
              }
            }
          }
        }

        if (focusInDynamic && menu && !menu.hidden) {
          const restoreTarget = (focusedWsId && menu.querySelector(`[data-switch-ws-id="${CSS.escape(focusedWsId)}"]`))
            || (focusedHref && menu.querySelector(`a[href="${CSS.escape(focusedHref)}"]`))
            || menu.querySelector('[role^="menuitem"]:not([disabled]):not([aria-disabled="true"])');
          if (restoreTarget) {
            for (const m of menu.querySelectorAll('[role^="menuitem"]')) m.tabIndex = m === restoreTarget ? 0 : -1;
            focusElement(restoreTarget);
          }
        }

        const planEl = document.querySelector('#ws-switcher .ws-plan');
        if (planEl && activeRemote) {
          planEl.textContent = `${activeRemote.name} · ${activeRemoteWs?.kind || 'remote'}`;
        }
      } catch (e) { fail(e); }
    };

    if (!skipProbe) loadRemotes();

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
        e.preventDefault();
        const hostId = (hostSelect?.value || '').trim();
        const kind = isStandalone && !hostId ? 'private' : (kindSelect?.value || 'private').trim();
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
            desc.textContent = `Offline: ${sanitizeOutboxError(rm.error)}`;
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
          const actions = document.createElement('span');
          actions.className = 'settings-inline-row';
          if (rm.error) {
            const retryBtn = document.createElement('button');
            retryBtn.className = 'btn btn-secondary btn-xs';
            retryBtn.type = 'button';
            retryBtn.textContent = 'Retry';
            retryBtn.addEventListener('click', () => {
              retryBtn.disabled = true;
              refresh();
            });
            actions.appendChild(retryBtn);
          }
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
          actions.appendChild(btn);
          row.appendChild(actions);
          panel.appendChild(row);
        }
        refreshOutboxBanner();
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

  initExternalImport(panel, { post = apiPost, fail, showToast: toast = showToast, bootstrap } = {}) {
    if (!panel || panel.dataset.extImportBound) return;
    panel.dataset.extImportBound = '1';
    ensureFederationStyle();

    const sourceEl = document.getElementById('ext-import-source');
    const fileInput = document.getElementById('ext-import-file');
    const fileLabel = document.getElementById('ext-import-filename');
    const previewBtn = document.getElementById('btn-ext-import-preview');
    const runBtn = document.getElementById('btn-ext-import-run');
    const previewEl = document.getElementById('ext-import-preview');
    const statusEl = document.getElementById('ext-import-status');

    let busy = false;
    const syncControls = () => {
      const f = fileInput?.files?.[0];
      if (fileLabel) {
        fileLabel.textContent = f ? f.name : 'Choose .zip…';
        if (fileLabel.parentElement) fileLabel.parentElement.title = f ? f.name : '';
      }
      if (fileInput) fileInput.disabled = busy;
      if (sourceEl) sourceEl.disabled = busy;
      if (previewBtn) previewBtn.disabled = busy || !f;
      if (runBtn) runBtn.disabled = busy || !f;
    };

    const clearPreviewAndStatus = () => {
      if (previewEl) {
        clearChildren(previewEl);
        previewEl.hidden = true;
      }
      if (statusEl) {
        clearChildren(statusEl);
        statusEl.hidden = true;
      }
    };

    const renderWarningsList = (warnings) => {
      if (!Array.isArray(warnings) || !warnings.length) return null;
      const ul = el('ul', 'ext-preview-warnings');
      for (const w of warnings.slice(0, 20)) {
        ul.append(el('li', null, String(w?.message || w?.code || 'Import warning')));
      }
      if (warnings.length > 20) {
        ul.append(el('li', null, `… and ${warnings.length - 20} more warning(s)`));
      }
      return ul;
    };

    const renderPreview = (res) => {
      if (!previewEl) return;
      clearChildren(previewEl);
      const pages = Array.isArray(res?.pages) ? res.pages : [];
      const dbs = Array.isArray(res?.databases) ? res.databases : [];
      const warnings = Array.isArray(res?.warnings) ? res.warnings : [];

      const stats = el('div', 'ext-preview-stats',
        el('span', 'ext-preview-stat', `${pages.length} page(s)`),
        el('span', 'ext-preview-stat', `${dbs.length} database(s)`),
        el('span', 'ext-preview-stat', `${Number(res?.media_count || 0)} media file(s)`),
        el('span', 'ext-preview-stat', `${Number(res?.resolved_links || 0)} link(s) resolved`),
        el('span', 'ext-preview-stat ext-preview-stat-muted', `${Number(res?.unresolved_links || 0)} unresolved`)
      );
      previewEl.append(stats);

      if (pages.length) {
        previewEl.append(el('h3', 'ext-preview-heading', 'Sample pages'));
        const ul = el('ul', 'ext-preview-list');
        for (const p of pages.slice(0, 12)) {
          const indent = p.depth > 0 ? `${'› '.repeat(Math.min(4, p.depth))}` : '';
          const meta = p.virtual ? ' (folder)' : ` (${Number(p.blocks || 0)} blocks)`;
          ul.append(el('li', null,
            indent,
            el('span', 'ext-preview-item-title', String(p.title || 'Untitled')),
            meta
          ));
        }
        if (pages.length > 12) {
          ul.append(el('li', null, `… and ${pages.length - 12} more page(s)`));
        }
        previewEl.append(ul);
      }

      if (dbs.length) {
        previewEl.append(el('h3', 'ext-preview-heading', 'Databases (CSV)'));
        const dbList = el('ul', 'ext-preview-list');
        for (const db of dbs.slice(0, 8)) {
          dbList.append(el('li', null,
            el('span', 'ext-preview-item-title', String(db.title || 'Database')),
            ` (${Number(db.rows || 0)} rows · ${Number(db.columns || 0)} cols)`
          ));
        }
        if (dbs.length > 8) {
          dbList.append(el('li', null, `… and ${dbs.length - 8} more database(s)`));
        }
        previewEl.append(dbList);
      }

      const warnList = renderWarningsList(warnings);
      if (warnList) previewEl.append(warnList);
      previewEl.hidden = false;
    };

    const runAction = async (dryRun) => {
      const wsId = (panel.dataset.workspaceId || bootstrap?.workspace_id || '').trim();
      const slug = (panel.dataset.workspaceSlug || bootstrap?.workspace_slug || '').trim();
      const file = fileInput?.files?.[0];
      const source = sourceEl?.value === 'markdown' ? 'markdown' : 'notion';
      if (!wsId || !file || busy) return;

      busy = true;
      syncControls();
      if (statusEl) {
        clearChildren(statusEl);
        statusEl.textContent = dryRun ? 'Analyzing archive…' : 'Importing into workspace…';
        statusEl.hidden = false;
      }
      if (dryRun && previewEl) {
        clearChildren(previewEl);
        previewEl.hidden = true;
      }

      try {
        const fd = new FormData();
        fd.append('file', file);
        const endpoint = `/api/v1/workspaces/${enc(wsId)}/import/${source}${dryRun ? '?dry_run=1' : ''}`;
        const res = await post(endpoint, fd);
        if (dryRun) {
          renderPreview(res);
          const pCnt = Array.isArray(res?.pages) ? res.pages.length : 0;
          const dCnt = Array.isArray(res?.databases) ? res.databases.length : 0;
          if (statusEl) {
            statusEl.textContent = `Preview ready: ${pCnt} page(s), ${dCnt} database(s), ${Number(res?.media_count || 0)} media file(s).`;
          }
          return;
        }

        const warnings = Array.isArray(res?.warnings) ? res.warnings : [];
        const summary = `Imported ${res?.imported_pages || 0} page(s), ${res?.imported_databases || 0} database(s), ${res?.imported_blocks || 0} block(s), ${res?.imported_files || 0} file(s).`;
        if (statusEl) {
          clearChildren(statusEl);
          statusEl.append(el('div', null, summary));
          const warnList = renderWarningsList(warnings);
          if (warnList) statusEl.append(warnList);
          if (res?.first_page_id && slug) {
            statusEl.append(el('a', {
              className: 'ext-import-next-link',
              href: `${remotePrefix}/w/${enc(slug)}/p/${enc(res.first_page_id)}`,
            }, 'Open imported page'));
          }
        }
        toast(summary);
        if (fileInput) fileInput.value = '';
        if (!warnings.length) {
          setTimeout(() => {
            if (res?.first_page_id && slug) {
              location.assign(`${remotePrefix}/w/${enc(slug)}/p/${enc(res.first_page_id)}`);
            } else {
              location.reload();
            }
          }, 500);
        }
      } catch (err) {
        if (statusEl) {
          clearChildren(statusEl);
          statusEl.hidden = true;
        }
        fail?.(err, dryRun ? 'Preview failed' : 'Import failed');
      } finally {
        busy = false;
        syncControls();
      }
    };

    syncControls();
    fileInput?.addEventListener('change', () => {
      clearPreviewAndStatus();
      syncControls();
    });
    sourceEl?.addEventListener('change', () => {
      clearPreviewAndStatus();
    });
    previewBtn?.addEventListener('click', () => runAction(true));
    runBtn?.addEventListener('click', () => runAction(false));
  },

  async savePageAsTemplate(pid, defaultTitle, { bootstrap = readBootstrap(), post = apiPost, ask = defaultAsk, fail, showToast: toast = showToast, opener = null } = {}) {
    const wsId = bootstrap?.workspace_id || '';
    if (!pid || !wsId) return false;
    const name = await ask('Template name', defaultTitle || 'Untitled', opener);
    if (!name || !name.trim()) return false;
    await post(`/api/v1/workspaces/${enc(wsId)}/templates`, {
      name: name.trim(),
      source_page_id: pid,
    });
    toast('Saved as template');
    return true;
  },

  initSettings({ get, post, patch, del, fail, goHome, showToast, copyMsg, bootstrap, isDesk, enc, scopeUrl }) {
    const slugInput = document.getElementById('delete-workspace-confirm');
    const deleteBtn = document.getElementById('delete-workspace-btn');
    if (slugInput && deleteBtn) {
      const syncDeleteBtn = () => { deleteBtn.disabled = slugInput.value.trim() !== (slugInput.dataset.expectedSlug || ''); };
      syncDeleteBtn();
      slugInput.addEventListener('input', syncDeleteBtn);
    }
    document.addEventListener('click', (e) => {
      const b = e.target instanceof Element ? e.target.closest('[data-copy-target]') : null;
      if (b) copyMsg?.(document.getElementById(b.dataset.copyTarget)?.textContent?.trim(), 'Copied to clipboard');
    });
    document.addEventListener('change', (e) => {
      const sel = e.target instanceof Element ? e.target.closest('[data-member-role-select]') : null;
      if (!sel) return;
      const id = sel.dataset.membershipId;
      const prev = sel.dataset.currentRole || sel.value;
      const next = sel.value;
      if (!id || next === prev) return;
      sel.disabled = true;
      patch(`/api/v1/memberships/${enc(id)}`, { role: next })
        .then(() => { sel.dataset.currentRole = next; showToast('Role updated'); })
        .catch((err) => { sel.value = prev; fail(err); })
        .finally(() => { sel.disabled = false; });
    });
    document.getElementById('btn-export-workspace')?.addEventListener('click', (e) => {
      const btnEl = e.currentTarget;
      import('/static/blocks/export/page-png.js')
        .then((m) => m.exportWorkspace({ btn: btnEl, bootstrap, isDesk, post, enc, scopeUrl, showToast, fail }))
        .catch(fail);
    });
    const importForm = document.getElementById('form-import-workspace');
    if (importForm) this.initWorkspaceImport(importForm, { post, fail, showToast });
    const extPanel = document.getElementById('ext-import-panel');
    if (extPanel) this.initExternalImport(extPanel, { post, fail, showToast, bootstrap });
    const dirPanel = document.getElementById('oidc-directory-panel');
    if (dirPanel) this.initDirectory(dirPanel, { get, post, fail, showToast });
    if (document.getElementById('settings-remotes-panel')) {
      this.initServersSettings({ get, post, del, fail, goHome, showToast });
    }
  },

  openPageContextMenu(event, target, h) {
    const { pid, href, rowEl } = target || {};
    const { bootstrap, post, patch, del, fail, showToast, copyText, ask, mkPage, goPage, goHome, pg, pageHref, enc, getCSRFToken, openMove } = h || {};
    const slug = bootstrap?.workspace_slug || '';
    if (!pid || !slug) return;

    closePageContextMenu(false);
    const row = rowEl
      || document.querySelector(`#sidebar .nav-row-wrap[data-row-page-id="${CSS.escape(pid)}"]`)
      || document.querySelector(`#sidebar a[data-page-id="${CSS.escape(pid)}"]`);
    if (row) {
      row.classList.add('nav-drop-over');
      row.dataset.ctxTarget = '1';
      ctxTargetEl = row;
    }
    ctxOpener = target?.opener
      || (row?.matches?.('a.nav-item') ? row : row?.querySelector?.('a.nav-item'))
      || (document.activeElement?.isConnected ? document.activeElement : null);
    const openerEl = ctxOpener;
    const rawTitle = (
      row?.querySelector('.nav-label')?.textContent
      || row?.textContent
      || (pid === bootstrap?.page_id ? document.getElementById('page-title-h1')?.textContent : '')
      || ''
    ).trim();

    if (!ctxPinnedSet) ctxPinnedSet = new Set(bootstrap?.pinned_page_ids || []);
    const topbarPinInput = pid === bootstrap?.page_id ? document.querySelector('#page-menu input[name="action"]') : null;
    if (topbarPinInput) {
      if (topbarPinInput.value === 'unpin') ctxPinnedSet.add(pid);
      else ctxPinnedSet.delete(pid);
    }
    if (!ctxWatchedSet) ctxWatchedSet = new Set(bootstrap?.watched_page_ids || []);
    const topbarWatchBtn = pid === bootstrap?.page_id ? document.getElementById('btn-watch-page') : null;
    const topbarWatchItem = pid === bootstrap?.page_id ? document.querySelector('#page-menu [data-paction="watch"]') : null;
    if (topbarWatchBtn || topbarWatchItem) {
      const watchingCur = topbarWatchBtn
        ? topbarWatchBtn.getAttribute('aria-pressed') === 'true'
        : topbarWatchItem?.dataset.watching === '1';
      if (watchingCur) ctxWatchedSet.add(pid);
      else ctxWatchedSet.delete(pid);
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
    const menuArchiveBtn = pid === bootstrap?.page_id ? document.querySelector('#page-menu [data-paction="archive"]') : null;
    const hasPageMenu = pid === bootstrap?.page_id && Boolean(document.getElementById('page-menu'));
    const canArchive = hasPageMenu ? Boolean(menuArchiveBtn) : canEdit;
    const isArchived = menuArchiveBtn?.dataset.archived === '1';
    const isHosted = !bootstrap?.is_standalone;
    const isPinned = ctxPinnedSet.has(pid);
    const isWatched = ctxWatchedSet.has(pid);

    ctxMenuEl.replaceChildren();
    if (rawTitle) {
      const hdr = document.createElement('div');
      hdr.className = 'new-menu-label';
      hdr.setAttribute('role', 'presentation');
      hdr.title = rawTitle;
      hdr.textContent = rawTitle.length > 28 ? `${rawTitle.slice(0, 27)}…` : rawTitle;
      const sepTop = document.createElement('div');
      sepTop.className = 'ws-menu-sep';
      sepTop.setAttribute('role', 'separator');
      ctxMenuEl.append(hdr, sepTop);
    }
    const addItem = (label, onClick, cls = '') => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = `ws-menu-item${cls ? ` ${cls}` : ''}`;
      b.setAttribute('role', 'menuitem');
      b.tabIndex = -1;
      b.textContent = label;
      b.addEventListener('click', () => {
        closePageContextMenu(true);
        onClick();
      });
      ctxMenuEl.appendChild(b);
    };

    if (openMove) addItem('Move / Copy…', () => openMove(pid));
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
    addItem(isWatched ? 'Stop watching' : 'Watch page', async () => {
      const next = !isWatched;
      const watchPath = pg ? pg(pid, '/watch') : `/api/v1/pages/${enc(pid)}/watch`;
      try {
        await (next ? apiRequest('PUT', watchPath) : (del || apiDel)(watchPath));
        if (next) ctxWatchedSet.add(pid);
        else ctxWatchedSet.delete(pid);
        if (Array.isArray(bootstrap?.watched_page_ids)) {
          bootstrap.watched_page_ids = [...ctxWatchedSet];
        }
        if (pid === bootstrap?.page_id) {
          const watchBtn = document.getElementById('btn-watch-page');
          if (watchBtn) {
            aria(watchBtn, 'pressed', next);
            watchBtn.classList.toggle('is-watching', next);
            const lbl = next ? 'Stop watching page' : 'Watch page for edits';
            watchBtn.setAttribute('aria-label', lbl);
            watchBtn.title = lbl;
          }
          const topWatch = document.querySelector('#page-menu [data-paction="watch"]');
          if (topWatch) {
            topWatch.dataset.watching = next ? '1' : '0';
            topWatch.textContent = next ? 'Stop watching' : 'Watch page';
          }
        }
        showToast(next ? 'Watching page' : 'Stopped watching page');
      } catch (err) { fail(err); }
    });
    addItem('Export as PNG', () => {
      if (pid === bootstrap?.page_id) {
        import('/static/blocks/export/page-png.js').then((m) => m.default.exportCurrentPagePNG({ showToast })).catch(fail);
      } else {
        location.assign(`${pageHref(slug, pid)}?export=png`);
      }
    });
    addItem('Export as Markdown', () => {
      import('/static/blocks/export/page-png.js')
        .then((m) => (m.exportPageDocument || m.default?.exportPageDocument)(pid, 'md', false, {
          bootstrap, isDesk: !isHosted || isDesktopWebview(), post, enc, scopeUrl, showToast, fail,
        }))
        .catch(fail);
    });
    addItem('Export as HTML', () => {
      import('/static/blocks/export/page-png.js')
        .then((m) => (m.exportPageDocument || m.default?.exportPageDocument)(pid, 'html', false, {
          bootstrap, isDesk: !isHosted || isDesktopWebview(), post, enc, scopeUrl, showToast, fail,
        }))
        .catch(fail);
    });
    if (canEdit) {
      addItem('Save as template', () => {
        this.savePageAsTemplate(pid, rawTitle || 'Untitled', {
          bootstrap, post, ask: ask || defaultAsk, fail, showToast, opener: openerEl,
        }).catch(fail);
      });
    }
    if (bootstrap?.is_standalone || isDesktopWebview()) {
      addItem('Open in new window', () => {
        post('/_desktop/window/new', { path: pageHref(slug, pid) }, { local: true }).catch(fail);
      });
    }
    if (canArchive || canEdit) {
      const sep = document.createElement('div');
      sep.className = 'ws-menu-sep';
      sep.setAttribute('role', 'separator');
      ctxMenuEl.appendChild(sep);
      if (canArchive && patch) {
        addItem(isArchived ? 'Unarchive page' : 'Archive page', () => {
          patch(pg(pid), { archived: !isArchived }).then(() => (pid === bootstrap?.page_id ? location.reload() : goHome(slug))).catch(fail);
        });
      }
      if (canEdit) {
        addItem('Delete page', async () => {
          if (await ask('Move this page to trash?')) {
            del(pg(pid)).then(() => (pid === bootstrap?.page_id ? goHome(slug) : location.reload())).catch(fail);
          }
        }, 'danger');
      }
    }

    ctxMenuEl.hidden = false;
    const rect = ctxMenuEl.getBoundingClientRect();
    let cx = event?.clientX ?? 0;
    let cy = event?.clientY ?? 0;
    if ((target?.keyboard || (cx === 0 && cy === 0)) && row) {
      const rr = row.getBoundingClientRect();
      cx = rr.left + Math.min(rr.width * 0.5, 48);
      cy = rr.bottom - 2;
    }
    const x = Math.max(8, Math.min(cx, window.innerWidth - rect.width - 8));
    const y = Math.max(8, Math.min(cy, window.innerHeight - rect.height - 8));
    ctxMenuEl.style.left = `${x}px`;
    ctxMenuEl.style.top = `${y}px`;
    const firstItem = ctxMenuEl.querySelector('[role="menuitem"]');
    if (target?.keyboard && firstItem) {
      firstItem.tabIndex = 0;
      firstItem.focus({ preventScroll: true });
    } else {
      ctxMenuEl.focus?.({ preventScroll: true });
    }

    const onDown = (ev) => { if (!ctxMenuEl.contains(ev.target)) closePageContextMenu(false); };
    const onKey = (ev) => {
      if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); closePageContextMenu(true); return; }
      if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(ev.key)) return;
      const items = [...ctxMenuEl.querySelectorAll('[role="menuitem"]')];
      if (!items.length) return;
      ev.preventDefault();
      const idx = items.indexOf(document.activeElement);
      const nextIdx = ev.key === 'Home' ? 0
        : ev.key === 'End' ? items.length - 1
          : idx < 0 ? (ev.key === 'ArrowUp' ? items.length - 1 : 0)
            : (idx + (ev.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
      items.forEach((it, i) => { it.tabIndex = i === nextIdx ? 0 : -1; });
      items[nextIdx]?.focus();
    };
    const onScroll = () => closePageContextMenu(ctxMenuEl.contains(document.activeElement));
    const onResize = () => closePageContextMenu(ctxMenuEl.contains(document.activeElement));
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

  syncPageHeader,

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

  openTransferModal(target, h) {
    const pid = target?.pid || '';
    const { bootstrap = readBootstrap(), get = apiGet, post = apiPost, fail, showToast, enc = encodeURIComponent } = h || {};
    const modal = document.getElementById('move-page-modal');
    const form = document.getElementById('move-page-form');
    const dest = document.getElementById('move-page-dest');
    const search = document.getElementById('move-page-search');
    const moveBtn = document.getElementById('move-mode-move');
    const copyBtn = document.getElementById('move-mode-copy');
    const scopeBox = document.getElementById('move-copy-scope');
    const subtreeRadio = document.getElementById('move-scope-subtree');
    const singleRadio = document.getElementById('move-scope-single');
    const statusEl = document.getElementById('move-page-status');
    const submitBtn = document.getElementById('move-page-submit');
    if (!pid || !modal || !form || !dest) return;

    const rawOpener = target?.opener || document.activeElement;
    const hiddenMenu = rawOpener?.closest?.('[role="menu"][id]');
    xferOpener = hiddenMenu?.hidden
      ? document.querySelector(`[aria-controls="${CSS.escape(hiddenMenu.id)}"]`)
      : rawOpener;

    const currentConnID = remotePrefix.startsWith('/r/') ? decodeURIComponent(remotePrefix.slice(3)) : '';
    const canMove = pid === bootstrap?.page_id
      ? Boolean(bootstrap?.can_edit)
      : Boolean(bootstrap?.can_create_pages ?? bootstrap?.can_edit);

    const setStatus = (msg, isError = false) => {
      if (!statusEl) return;
      statusEl.classList.toggle('form-error', Boolean(isError && msg));
      statusEl.setAttribute('role', isError ? 'alert' : 'status');
      if (msg) {
        statusEl.textContent = msg;
        statusEl.hidden = false;
      } else {
        statusEl.textContent = '';
        statusEl.hidden = true;
      }
    };

    const setMode = (mode) => {
      if (!xferState) return;
      if (mode === 'move' && !xferState.canMove) mode = 'copy';
      xferState.mode = mode;
      const isCopy = mode === 'copy';
      if (moveBtn) {
        moveBtn.classList.toggle('btn-accent', !isCopy);
        moveBtn.setAttribute('aria-pressed', String(!isCopy));
      }
      if (copyBtn) {
        copyBtn.classList.toggle('btn-accent', isCopy);
        copyBtn.setAttribute('aria-pressed', String(isCopy));
      }
      if (scopeBox) scopeBox.hidden = !isCopy;
      if (submitBtn) submitBtn.textContent = isCopy ? 'Copy' : 'Move';
    };

    xferState = {
      pid,
      mode: canMove ? 'move' : 'copy',
      canMove,
      currentConnID,
      bootstrap,
      post,
      fail,
      showToast,
      enc,
      busy: false,
    };

    if (moveBtn) moveBtn.disabled = !canMove;
    if (subtreeRadio) subtreeRadio.checked = true;
    if (singleRadio) singleRadio.checked = false;
    setMode(xferState.mode);
    setStatus('');

    // Enable all Nest options except the page itself.
    for (const opt of dest.querySelectorAll('option')) {
      if (opt.value.startsWith('p:')) {
        opt.disabled = opt.value === `p:${pid}`;
      }
    }
    const defaultOpt = dest.querySelector(`option[value="ws:${CSS.escape(bootstrap?.workspace_id || '')}"]`) || dest.querySelector('option:not([disabled])');
    if (defaultOpt) dest.value = defaultOpt.value;

    // Clear previous dynamic remote/local host optgroups.
    for (const og of dest.querySelectorAll('optgroup[data-xfer-dyn]')) og.remove();

    if (modal.dataset.xferBound !== '1') {
      modal.dataset.xferBound = '1';
      modal.addEventListener('close', () => {
        const ret = xferOpener;
        xferOpener = null;
        if (ret?.isConnected && ret.getClientRects?.().length) ret.focus?.();
      });
      document.getElementById('close-move-page')?.addEventListener('click', () => !xferState?.busy && modal.close());
      document.getElementById('cancel-move-page')?.addEventListener('click', () => !xferState?.busy && modal.close());
      moveBtn?.addEventListener('click', () => !xferState?.busy && setMode('move'));
      copyBtn?.addEventListener('click', () => !xferState?.busy && setMode('copy'));

      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        if (!xferState || xferState.busy) return;
        const st = xferState;
        const raw = dest.value || '';
        let targetConnID = st.currentConnID;
        let targetWSID = st.bootstrap?.workspace_id || '';
        let targetParentID = '';
        if (raw.startsWith('p:')) {
          targetParentID = raw.slice(2);
        } else if (raw.startsWith('ws:')) {
          targetWSID = raw.slice(3);
        } else if (raw.startsWith('loc::')) {
          targetConnID = '';
          targetWSID = raw.slice(5);
        } else if (raw.startsWith('rem:')) {
          const rest = raw.slice(4);
          const sep = rest.indexOf(':');
          if (sep > 0) {
            targetConnID = rest.slice(0, sep);
            targetWSID = rest.slice(sep + 1);
          }
        }
        if (!targetWSID) return;

        const isCrossHost = targetConnID !== st.currentConnID;
        const payload = {
          mode: st.mode,
          include_subpages: st.mode === 'move' ? true : !singleRadio?.checked,
          source_conn_id: st.currentConnID,
          source_workspace_id: st.bootstrap?.workspace_id || '',
          source_page_id: st.pid,
          target_conn_id: targetConnID,
          target_workspace_id: targetWSID,
          ...(targetParentID ? { target_parent_page_id: targetParentID } : {}),
        };

        st.busy = true;
        if (submitBtn) submitBtn.disabled = true;
        const cancelBtn = document.getElementById('cancel-move-page');
        if (cancelBtn) cancelBtn.disabled = true;
        setStatus(isCrossHost ? 'Transferring across servers…' : (st.mode === 'copy' ? 'Copying page…' : 'Moving page…'));
        const slowTimer = isCrossHost
          ? setTimeout(() => { if (xferState?.busy) setStatus('Still transferring pages & media…'); }, 2500)
          : null;

        try {
          await window.__metisNav?.editor?.flush?.();
          const res = await st.post('/api/v1/transfer', payload, { local: true });
          if (slowTimer) clearTimeout(slowTimer);
          modal.close();
          if (res?.source_delete_warning) st.showToast?.(res.source_delete_warning);
          else st.showToast?.(st.mode === 'copy' ? 'Copied page' : 'Moved page');
          const destPage = res?.first_page_id || res?.page_id || st.pid;
          const destSlug = res?.workspace_slug || st.bootstrap?.workspace_slug || '';
          const destPrefix = res?.target_conn_id ? `/r/${st.enc(res.target_conn_id)}` : '';
          if (destSlug && destPage) {
            location.assign(`${destPrefix}/w/${st.enc(destSlug)}/p/${st.enc(destPage)}`);
          } else {
            location.reload();
          }
        } catch (err) {
          if (slowTimer) clearTimeout(slowTimer);
          setStatus(err?.message || 'Transfer failed', true);
          st.fail?.(err, 'Transfer failed');
        } finally {
          st.busy = false;
          if (submitBtn) submitBtn.disabled = false;
          if (cancelBtn) cancelBtn.disabled = false;
        }
      });
    }

    if (search) {
      search.value = '';
      search.dispatchEvent(new Event('input'));
    }
    modal.showModal?.();
    (search || dest).focus?.();

    const seq = ++xferSeq;
    const reqs = [get('/api/v1/remotes?probe=1', { local: true }).catch(() => null)];
    if (currentConnID !== '') {
      reqs.push(get('/api/v1/workspaces', { local: true }).catch(() => null));
    }
    Promise.all(reqs).then(([remData, localData]) => {
      if (seq !== xferSeq || !modal.open) return;
      for (const og of dest.querySelectorAll('optgroup[data-xfer-dyn]')) og.remove();
      if (localData?.workspaces?.length) {
        const og = document.createElement('optgroup');
        og.label = 'Local Workspaces';
        og.dataset.xferDyn = '1';
        for (const ws of localData.workspaces) {
          if (ws.can_write === false) continue;
          const opt = document.createElement('option');
          opt.value = `loc::${ws.id}`;
          opt.textContent = ws.name;
          og.appendChild(opt);
        }
        if (og.children.length) dest.appendChild(og);
      }
      for (const rem of remData?.remotes || []) {
        if (!rem?.id || rem.id === currentConnID || !rem.workspaces?.length) continue;
        const og = document.createElement('optgroup');
        og.label = `${rem.name || rem.server_url} — Workspaces`;
        og.dataset.xferDyn = '1';
        for (const rws of rem.workspaces) {
          if (rws.can_write === false) continue;
          const opt = document.createElement('option');
          opt.value = `rem:${rem.id}:${rws.id}`;
          opt.textContent = rws.name;
          og.appendChild(opt);
        }
        if (og.children.length) dest.appendChild(og);
      }
      if (search && search.value) search.dispatchEvent(new Event('input'));
    });
  },
  initRemoteOutboxBanner() {
    ensureOutboxListeners();
    refreshOutboxBanner();
  },
};

let outboxListenersBound = false;
let outboxRefreshSeq = 0;

function ensureDrawerStyle() {
  if (!$('link[href*="blocks/drawer/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/drawer/style.css') }));
  }
}

function ensureOutboxListeners() {
  if (outboxListenersBound) return;
  outboxListenersBound = true;
  document.addEventListener('metis:remote-outbox-change', () => refreshOutboxBanner());
  window.addEventListener('online', () => refreshOutboxBanner());
  onRealtimeStatus((st) => {
    if (st === 'connected') refreshOutboxBanner();
  });
}

function renderOutboxIssueActions(cid, item) {
  const targetTitle = item.page_title || item.page_id || 'this page';
  return el('span', 'settings-inline-row',
    btn('btn-xs', 'Retry', {
      onClick: async (ev) => {
        ev.currentTarget.disabled = true;
        try {
          await apiPost(`/api/v1/remotes/${enc(cid)}/outbox/${enc(item.device_seq)}/retry`, {}, { local: true });
          showToast('Queued for retry');
        } catch (err) { showToast(errMsg(err, 'Retry failed')); }
        refreshOutboxBanner();
      },
    }),
    btn('btn-ghost btn-xs danger', 'Discard', {
      onClick: async (ev) => {
        const b = ev.currentTarget;
        const ok = await defaultAsk(`Discard unsynced changes for ${targetTitle}? This cannot be undone.`, undefined, b);
        if (!ok) return;
        b.disabled = true;
        try {
          await apiDel(`/api/v1/remotes/${enc(cid)}/outbox/${enc(item.device_seq)}`, { local: true });
          showToast('Outbox item discarded');
        } catch (err) { showToast(errMsg(err, 'Discard failed')); }
        refreshOutboxBanner();
      },
    })
  );
}

function hydrateSettingsOutboxSection({ pending = 0, conflict = 0, dead = 0, items = [], syncConns = new Set() } = {}) {
  const section = document.getElementById('settings-outbox-section');
  if (!section) return false;
  const badge = $('[data-outbox-badge]', section);
  const syncBtn = $('[data-outbox-sync]', section);
  const listEl = $('[data-outbox-list]', section);

  if (badge) {
    const parts = [];
    if (pending > 0) parts.push(`${pending} pending`);
    if (conflict > 0) parts.push(`${conflict} ${conflict === 1 ? 'conflict' : 'conflicts'}`);
    if (dead > 0) parts.push(`${dead} failed`);
    badge.textContent = parts.length ? parts.join(' · ') : '0 pending';
  }
  if (syncBtn) {
    syncBtn.hidden = syncConns.size === 0;
    syncBtn.disabled = false;
    syncBtn.onclick = async () => {
      syncBtn.disabled = true;
      try {
        await Promise.all([...syncConns].map((cid) => apiPost(`/api/v1/remotes/${enc(cid)}/outbox/flush`, {}, { local: true })));
        showToast('Remote sync complete');
      } catch (err) {
        showToast(errMsg(err, 'Remote sync failed'));
      }
      refreshOutboxBanner();
    };
  }
  if (listEl) {
    clearChildren(listEl);
    if (!items.length) {
      listEl.append(el('p', 'settings-section-desc', 'No queued remote edits.'));
    } else {
      ensureDrawerStyle();
      for (const { cid, connLabel, item } of items) {
        const cleanErr = sanitizeOutboxError(item.last_error);
        const stateText = item.state || 'pending';
        const pageLbl = item.page_title || `${connLabel ? `${connLabel} · ` : ''}Page ${String(item.page_id || '').slice(0, 8)}…`;
        const label = cleanErr
          ? `${pageLbl} (${stateText}): ${cleanErr}`
          : `${pageLbl} (${stateText})`;
        listEl.append(el('div', 'remote-sync-conflict-row',
          el('span', { title: item.page_id || '' }, label),
          renderOutboxIssueActions(cid, item)
        ));
      }
    }
  }
  return true;
}

async function refreshOutboxBanner() {
  const seq = ++outboxRefreshSeq;
  const host = $('.settings-content') || $('.page-canvas') || $('#main-content');
  const existing = $('#remote-sync-banner');
  let connIDs = [];
  if (remotePrefix.startsWith('/r/')) {
    connIDs = [decodeURIComponent(remotePrefix.slice(3))];
  } else if ($('#settings-remotes-panel') || $('#settings-outbox-section')) {
    try {
      const rem = await apiGet('/api/v1/remotes', { local: true });
      connIDs = (rem?.remotes || []).map((r) => r.id).filter(Boolean);
    } catch {
      if (seq !== outboxRefreshSeq) return;
      existing?.remove();
      hydrateSettingsOutboxSection();
      return;
    }
  } else {
    existing?.remove();
    hydrateSettingsOutboxSection();
    return;
  }
  if (!connIDs.length || !host) {
    existing?.remove();
    hydrateSettingsOutboxSection();
    return;
  }

  const results = await Promise.all(connIDs.map((cid) => (
    apiGet(`/api/v1/remotes/${enc(cid)}/outbox`, { local: true })
      .then((res) => ({ cid, res }))
      .catch(() => null)
  )));
  if (seq !== outboxRefreshSeq) return;

  let pending = 0, conflict = 0, dead = 0;
  const syncConns = new Set();
  const allItems = [];
  const issues = [];
  for (const entry of results) {
    if (!entry?.res) continue;
    const { cid, res } = entry;
    const connLabel = res?.conn_label || '';
    const c = res.counts || res;
    const p = Number(c.pending || 0) + Number(c.sending || 0);
    const cf = Number(c.conflict || 0);
    const d = Number(c.dead || 0);
    pending += p;
    conflict += cf;
    dead += d;
    if (p > 0) syncConns.add(cid);
    for (const it of res.items || []) {
      if (it.state !== 'acked') allItems.push({ cid, connLabel, item: it });
      if (it.state === 'conflict' || it.state === 'dead') issues.push({ cid, connLabel, item: it });
    }
  }

  const hasSettingsQueue = hydrateSettingsOutboxSection({ pending, conflict, dead, items: allItems, syncConns });

  if (pending === 0 && conflict === 0 && dead === 0) {
    existing?.remove();
    return;
  }
  ensureDrawerStyle();
  const banner = existing || el('div', { id: 'remote-sync-banner', className: 'remote-sync-banner', role: 'status', 'aria-live': 'polite' });
  clearChildren(banner);

  const parts = [];
  if (pending > 0) parts.push(`${pending} pending ${pending === 1 ? 'change' : 'changes'}`);
  if (conflict > 0) parts.push(`${conflict} sync ${conflict === 1 ? 'conflict' : 'conflicts'}`);
  if (dead > 0) parts.push(`${dead} failed`);
  const summary = el('span', null, `Remote sync: ${parts.join(' · ')}`);
  const actions = el('span', 'settings-inline-row');
  if (syncConns.size > 0) {
    const syncBtn = btn('btn-xs btn-accent', 'Sync now', {
      onClick: async () => {
        syncBtn.disabled = true;
        try {
          await Promise.all([...syncConns].map((cid) => apiPost(`/api/v1/remotes/${enc(cid)}/outbox/flush`, {}, { local: true })));
          showToast('Remote sync complete');
        } catch (err) {
          showToast(errMsg(err, 'Remote sync failed'));
        }
        refreshOutboxBanner();
      },
    });
    actions.append(syncBtn);
  }
  if (hasSettingsQueue) {
    actions.append(el('a', { className: 'btn btn-xs', href: '#settings-outbox-section' }, 'View queue ↓'));
  }
  banner.append(summary, actions);

  if (!hasSettingsQueue && issues.length) {
    const list = el('div', 'remote-sync-conflicts');
    for (const { cid, connLabel, item } of issues) {
      const cleanErr = sanitizeOutboxError(item.last_error);
      const pageLbl = item.page_title || `${connLabel ? `${connLabel} · ` : ''}Page ${String(item.page_id || '').slice(0, 8)}…`;
      const label = `${pageLbl}: ${cleanErr || item.state}`;
      const row = el('div', 'remote-sync-conflict-row',
        el('span', { title: item.page_id || '' }, label),
        renderOutboxIssueActions(cid, item)
      );
      list.append(row);
    }
    banner.append(list);
  }

  if (!banner.parentElement) host.prepend(banner);
}
