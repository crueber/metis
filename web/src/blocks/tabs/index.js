// Lazy Desktop Multi-Tab Strip & Multi-Window controller (served at /static/blocks/tabs/index.js).
import { post as apiPost, scopeUrl } from '../../js/api.js';
import { $, el, enc, readBootstrap } from '../../js/dom.js';

const WIN_PREFIX = 'metis-win:';
let initialized = false;
let stripEl = null;
let listEl = null;
let state = { activeId: '', tabs: [] };
let depsRef = {};

function ensureTabsStyle() {
  if (!$('link[href*="blocks/tabs/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/tabs/style.css') }));
  }
}

const isDesktopWebview = () => location.protocol === 'wails:' || location.hostname === 'wails.localhost';

function isMacOS() {
  const plat = document.documentElement?.dataset?.platform;
  if (plat === 'mac') return true;
  if (plat === 'nonmac') return false;
  return /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgentData?.platform || navigator.userAgent || '');
}

function makeId() {
  try {
    if (crypto?.randomUUID) return crypto.randomUUID();
  } catch {}
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 9)}`;
}

function getWinId() {
  try {
    if (typeof window.name === 'string' && window.name.startsWith(WIN_PREFIX) && window.name.length > WIN_PREFIX.length) {
      return window.name.slice(WIN_PREFIX.length);
    }
    const id = makeId();
    window.name = `${WIN_PREFIX}${id}`;
    return id;
  } catch {
    return 'default';
  }
}

const storageKey = () => `metis_tabs:${getWinId()}`;

function readState() {
  try {
    const raw = sessionStorage.getItem(storageKey());
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    const tabs = Array.isArray(parsed) ? parsed : Array.isArray(parsed?.tabs) ? parsed.tabs : [];
    const clean = tabs
      .filter((t) => t && typeof t.url === 'string' && t.url)
      .map((t) => ({
        id: String(t.id || makeId()),
        url: String(t.url),
        title: String(t.title || 'Untitled'),
        icon: String(t.icon || ''),
      }));
    if (!clean.length) return null;
    const activeId = typeof parsed?.activeId === 'string' && clean.some((t) => t.id === parsed.activeId)
      ? parsed.activeId
      : clean[0].id;
    return { activeId, tabs: clean };
  } catch {
    return null;
  }
}

function writeState(next) {
  state = next;
  try {
    sessionStorage.setItem(storageKey(), JSON.stringify(state));
  } catch {}
}

function currentUrl() {
  return `${location.pathname}${location.search}`;
}

function currentPageInfo() {
  const h1 = $('#page-title-h1')?.textContent?.trim();
  const crumb = $('#breadcrumbs .crumb-current')?.textContent?.trim();
  const docTitle = (document.title || '').replace(/\s+[—-]\s+Metis$/, '').trim();
  const title = h1 || crumb || docTitle || 'Metis';
  const icon = ($('#page-icon-btn span, .page-title-row .page-icon span')?.textContent || '').trim();
  return { url: currentUrl(), title, icon };
}

function navigateTo(url) {
  if (!url) return;
  let parsed;
  try {
    parsed = new URL(url, location.href);
  } catch {
    location.assign(url);
    return;
  }
  const targetPathSearch = `${parsed.pathname}${parsed.search}`;
  if (targetPathSearch === currentUrl() && !parsed.hash) return;
  const sb = document.getElementById('sidebar');
  if (sb?.dataset.softNavInit === '1' && parsed.origin === location.origin) {
    const link = el('a', { href: parsed.href, className: 'sr-only', tabindex: '-1', 'aria-hidden': 'true' });
    document.body.append(link);
    link.click();
    link.remove();
    return;
  }
  location.assign(parsed.href);
}

function syncActiveTabFromDOM() {
  const info = currentPageInfo();
  if (!state.tabs.length) {
    const tab = { id: makeId(), ...info };
    writeState({ activeId: tab.id, tabs: [tab] });
    renderTabs();
    return;
  }
  let act = state.tabs.find((t) => t.id === state.activeId);
  if (!act) {
    act = state.tabs[0];
    state.activeId = act.id;
  }
  if (act.url !== info.url || act.title !== info.title || act.icon !== info.icon) {
    act.url = info.url;
    act.title = info.title;
    act.icon = info.icon;
    writeState({ activeId: state.activeId, tabs: state.tabs });
  }
  renderTabs();
}

function activateTab(tabId) {
  const tab = state.tabs.find((t) => t.id === tabId);
  if (!tab) return;
  writeState({ activeId: tab.id, tabs: state.tabs });
  renderTabs();
  if (tab.url !== currentUrl()) {
    navigateTo(tab.url);
  }
}

function openTab(url, title = 'Home', icon = '') {
  const cleanUrl = url || currentUrl();
  const tab = { id: makeId(), url: cleanUrl, title: title || 'Metis', icon: icon || '' };
  writeState({ activeId: tab.id, tabs: [...state.tabs, tab] });
  renderTabs();
  if (cleanUrl !== currentUrl()) {
    navigateTo(cleanUrl);
  }
}

function openNewHomeTab() {
  const boot = readBootstrap();
  const slug = boot.workspace_slug || depsRef.bootstrap?.workspace_slug || '';
  const homeUrl = slug ? scopeUrl(`/w/${enc(slug)}/home`) : currentUrl();
  openTab(homeUrl, 'Home', '');
}

function closeTab(tabId) {
  const idx = state.tabs.findIndex((t) => t.id === tabId);
  if (idx < 0) return;
  if (state.tabs.length <= 1) {
    if (isDesktopWebview()) {
      const post = depsRef.post || apiPost;
      post('/_desktop/window/close', {}, { local: true }).catch(() => {});
    }
    return;
  }
  const nextTabs = state.tabs.filter((t) => t.id !== tabId);
  const closingActive = state.activeId === tabId;
  const nextActive = closingActive ? nextTabs[Math.min(idx, nextTabs.length - 1)] : state.tabs.find((t) => t.id === state.activeId) || nextTabs[0];
  writeState({ activeId: nextActive.id, tabs: nextTabs });
  renderTabs();
  if (closingActive && nextActive.url !== currentUrl()) {
    navigateTo(nextActive.url);
  }
}

function openNewWindow() {
  const curPath = currentUrl();
  if (isDesktopWebview()) {
    const post = depsRef.post || apiPost;
    post('/_desktop/window/new', { path: curPath }, { local: true }).catch((err) => {
      depsRef.fail?.(err);
    });
    return;
  }
  window.open(location.href, '_blank', 'noopener');
}

function renderTabs() {
  if (!listEl) return;
  listEl.replaceChildren(...state.tabs.map((tab) => {
    const isActive = tab.id === state.activeId;
    const titleText = tab.title || 'Untitled';
    const tabBtn = el('button', {
      className: `dt-tab${isActive ? ' is-active' : ''}`,
      type: 'button',
      role: 'tab',
      'aria-selected': isActive ? 'true' : 'false',
      tabindex: isActive ? '0' : '-1',
      title: titleText,
      dataset: { tabId: tab.id },
      onClick: () => activateTab(tab.id),
    },
    tab.icon ? el('span', { className: 'dt-tab-icon', 'aria-hidden': 'true', textContent: tab.icon }) : null,
    el('span', { className: 'dt-tab-title', textContent: titleText }));

    const closeBtn = el('button', {
      className: 'dt-tab-close',
      type: 'button',
      'aria-label': `Close tab ${titleText}`,
      title: 'Close tab',
      dataset: { closeTab: tab.id },
      onClick: (e) => { e.stopPropagation(); closeTab(tab.id); },
    }, '×');

    return el('div', {
      className: `dt-tab-item${isActive ? ' is-active' : ''}`,
      role: 'none',
    }, tabBtn, closeBtn);
  }));
}

function mountStrip() {
  if (stripEl && stripEl.isConnected) return true;
  const topbar = document.querySelector('header.topbar');
  const host = document.querySelector('.app-main, .main-column') || topbar?.parentElement;
  if (!host || !topbar) return false;

  const existing = document.getElementById('desktop-tab-strip');
  if (existing) {
    stripEl = existing;
    listEl = existing.querySelector('.dt-list');
    return true;
  }

  listEl = el('div', { className: 'dt-list', role: 'none' });
  const newTabBtn = el('button', {
    className: 'dt-action-btn',
    id: 'dt-new-tab',
    type: 'button',
    'aria-label': 'New tab',
    title: `New tab (${isMacOS() ? '⌘T' : 'Ctrl+T'})`,
    onClick: openNewHomeTab,
  }, el('span', { 'aria-hidden': 'true', textContent: '+' }), el('span', { className: 'dt-action-label', textContent: 'New tab' }));

  const newWinBtn = el('button', {
    className: 'dt-action-btn',
    id: 'dt-new-window',
    type: 'button',
    'aria-label': 'New window',
    title: `New window (${isMacOS() ? '⌘⌥N' : 'Ctrl+Alt+N'})`,
    onClick: openNewWindow,
  }, el('span', { 'aria-hidden': 'true', textContent: '❐' }), el('span', { className: 'dt-action-label', textContent: 'New window' }));

  stripEl = el('div', {
    className: 'desktop-tab-strip',
    id: 'desktop-tab-strip',
    role: 'tablist',
    'aria-label': 'Open pages',
  }, listEl, el('div', { className: 'dt-actions', role: 'none' }, newTabBtn, newWinBtn));

  host.insertBefore(stripEl, topbar);
  return true;
}

function wrapRebindHook() {
  const nav = (window.__metisNav ??= {});
  if (typeof nav.rebind === 'function' && !nav.rebind.__dtWrapped) {
    const orig = nav.rebind;
    const wrapped = function (...args) {
      const res = orig.apply(this, args);
      syncActiveTabFromDOM();
      return res;
    };
    wrapped.__dtWrapped = true;
    nav.rebind = wrapped;
  }
}

export function initDesktopTabs(deps = {}) {
  depsRef = { ...depsRef, ...deps };
  ensureTabsStyle();
  if (!mountStrip()) return;
  wrapRebindHook();

  if (initialized) {
    syncActiveTabFromDOM();
    return;
  }
  initialized = true;

  const saved = readState();
  if (saved) {
    state = saved;
    syncActiveTabFromDOM();
  } else {
    const info = currentPageInfo();
    const first = { id: makeId(), ...info };
    writeState({ activeId: first.id, tabs: [first] });
    renderTabs();
  }

  // Intercept Cmd/Ctrl+Click and middle-click on internal workspace links
  const openLinkInNewTab = (a, e) => {
    if (!a || a.hasAttribute('data-no-soft') || a.hasAttribute('download')) return;
    if (a.isContentEditable || a.closest('[contenteditable="true"]')) return;
    const rawHref = a.getAttribute('href') || '';
    if (!rawHref || rawHref.startsWith('#')) return;
    let u;
    try {
      u = new URL(a.href, location.href);
    } catch {
      return;
    }
    if (u.origin !== location.origin) return;
    if (!/^(?:\/r\/[^/]+)?\/w\//.test(u.pathname)) return;
    e.preventDefault();
    e.stopPropagation();
    const linkTitle = (a.querySelector('.nav-label')?.textContent || a.textContent || '').trim() || 'Metis';
    openTab(`${u.pathname}${u.search}`, linkTitle, '');
  };

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey) return;
    openLinkInNewTab(e.target?.closest?.('a[href]'), e);
  });

  document.addEventListener('auxclick', (e) => {
    if (e.defaultPrevented || e.button !== 1) return;
    openLinkInNewTab(e.target?.closest?.('a[href]'), e);
  });

  // Tab keyboard shortcuts (Mod+T, Mod+W, Mod+1..9, Mod+Alt+N)
  document.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.repeat) return;
    if (document.querySelector('dialog[open]')) return;
    const mac = isMacOS();
    const mod = mac ? (e.metaKey && !e.ctrlKey) : (e.ctrlKey && !e.metaKey);
    if (!mod) return;

    if (!e.altKey && !e.shiftKey && (e.key === 't' || e.key === 'T' || e.code === 'KeyT')) {
      e.preventDefault();
      e.stopPropagation();
      openNewHomeTab();
    } else if (!e.altKey && !e.shiftKey && (e.key === 'w' || e.key === 'W' || e.code === 'KeyW')) {
      e.preventDefault();
      e.stopPropagation();
      closeTab(state.activeId);
    } else if (e.altKey && !e.shiftKey && (e.key === 'n' || e.key === 'N' || e.code === 'KeyN')) {
      e.preventDefault();
      e.stopPropagation();
      openNewWindow();
    } else if (!e.altKey && !e.shiftKey && /^[1-9]$/.test(e.key)) {
      const idx = Number(e.key) - 1;
      if (idx < state.tabs.length) {
        e.preventDefault();
        e.stopPropagation();
        activateTab(state.tabs[idx].id);
      }
    }
  });

  const onShortcutEvent = (ev) => {
    const raw = ev?.data ?? ev?.detail ?? ev;
    const payload = Array.isArray(raw) ? raw[0] : raw;
    const act = payload?.action || '';
    if (act === 'new-tab') openNewHomeTab();
    else if (act === 'close-tab') closeTab(state.activeId);
    else if (act === 'new-window') openNewWindow();
  };
  window.addEventListener('metis:shortcut', onShortcutEvent);
  if (window.wails?.Events?.On) {
    window.wails.Events.On('metis:shortcut', onShortcutEvent);
  } else if (isDesktopWebview()) {
    import('/wails/runtime.js')
      .then((m) => (m?.Events || window.wails?.Events)?.On?.('metis:shortcut', onShortcutEvent))
      .catch(() => {});
  }

  window.addEventListener('popstate', () => setTimeout(syncActiveTabFromDOM, 0));
  document.addEventListener('metis:navigated', syncActiveTabFromDOM);
  window.addEventListener('metis:navigated', syncActiveTabFromDOM);

  const titleEl = document.querySelector('title');
  if (titleEl && typeof MutationObserver !== 'undefined') {
    const obs = new MutationObserver(() => syncActiveTabFromDOM());
    obs.observe(titleEl, { childList: true, characterData: true, subtree: true });
  }
}

export default {
  initDesktopTabs,
};
