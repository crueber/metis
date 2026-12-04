import { get as apiGet, post as apiPost, remotePrefix } from '../../js/api.js';
import { readBootstrap } from '../../js/dom.js';

let treeSyncSeq = 0;
let xferState = null;

const collapsedKey = (wsId) => `metis:tree-collapsed:${wsId || 'default'}`;
const scrollKey = (wsId) => `metis:sb-scroll:${wsId || 'default'}`;
const FOCUS_CONTENT_KEY = 'metis:focus-content';
const SB_FOCUS_KEY = 'metis:sb-focus';
const LAST_PAGE_KEY = 'metis:last-page';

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
let ctxTargetEl = null;

function closePageContextMenu() {
  if (ctxCloseCleanup) {
    ctxCloseCleanup();
    ctxCloseCleanup = null;
  }
  if (ctxTargetEl) {
    ctxTargetEl.classList.remove('nav-drop-over');
    delete ctxTargetEl.dataset.ctxTarget;
    ctxTargetEl = null;
  }
  if (ctxMenuEl) ctxMenuEl.hidden = true;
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

export default {
  initSwitcher({ get, post, fail, goHome, showToast, menu, wsModal, wsForm, bootstrap }) {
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
    sync(0);
    hostSelect?.addEventListener('change', () => sync());
    document.getElementById('btn-new-workspace')?.addEventListener('click', () => sync());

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
              errEl.textContent = `Offline (${rm.error})`;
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

        const planEl = document.querySelector('#ws-switcher .ws-plan');
        if (planEl && activeRemote) {
          planEl.textContent = `${activeRemote.name} · ${activeRemoteWs?.kind || 'remote'}`;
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
    const { pid, href, rowEl } = target || {};
    const { bootstrap, post, del, fail, showToast, copyText, ask, mkPage, goPage, goHome, pg, pageHref, enc, getCSRFToken, openMove } = h || {};
    const slug = bootstrap?.workspace_slug || '';
    if (!pid || !slug) return;

    closePageContextMenu();
    const row = rowEl
      || document.querySelector(`#sidebar .nav-row-wrap[data-row-page-id="${CSS.escape(pid)}"]`)
      || document.querySelector(`#sidebar a[data-page-id="${CSS.escape(pid)}"]`);
    if (row) {
      row.classList.add('nav-drop-over');
      row.dataset.ctxTarget = '1';
      ctxTargetEl = row;
    }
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
      b.textContent = label;
      b.addEventListener('click', () => {
        closePageContextMenu();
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
    if (pg.cover !== undefined) {
      import('/static/blocks/cover/index.js').then((m) => m.default.applyCoverToDOM(pg.cover)).catch(() => {});
    }
  },

  initSidebarTree({ sb, bootstrap, get, el, fail, pageHref }) {
    if (!sb || sb.dataset.treeInit === '1') return;
    sb.dataset.treeInit = '1';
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
          this.handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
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
            this.handleSidebarLazy(actToggle, { bootstrap, get, el, fail, pageHref });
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
          this.handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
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
          this.handleSidebarLazy(toggle, { bootstrap, get, el, fail, pageHref });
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
  },

  async syncSidebarTree({ bootstrap, get, el, pageHref }) {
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
      this.syncPageHeader(byId.get(bootstrap.page_id), bootstrap);
    }
  },

  async handleSidebarLazy(btn, { bootstrap, get, el, fail, pageHref }) {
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

    const seq = ++treeSyncSeq;
    const reqs = [get('/api/v1/remotes?probe=1', { local: true }).catch(() => null)];
    if (currentConnID !== '') {
      reqs.push(get('/api/v1/workspaces', { local: true }).catch(() => null));
    }
    Promise.all(reqs).then(([remData, localData]) => {
      if (seq !== treeSyncSeq || !modal.open) return;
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
};
