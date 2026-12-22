// Public/Published Page Theme Switcher (browser-persisted via localStorage, zero app chrome dependencies).
const KEY = 'metis:pub-theme';

function readSaved() {
  try {
    const v = localStorage.getItem(KEY);
    return v === 'light' || v === 'dark' ? v : '';
  } catch {
    return '';
  }
}

function resolveTheme() {
  return readSaved() || (window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
}

function apply(theme, persist = false) {
  const next = theme === 'dark' ? 'dark' : 'light';
  document.documentElement.dataset.theme = next;
  for (const b of document.querySelectorAll('button[data-public-theme]')) {
    const on = b.dataset.publicTheme === next;
    b.classList.toggle('active', on);
    b.setAttribute('aria-pressed', String(on));
  }
  if (persist) {
    try { localStorage.setItem(KEY, next); } catch {}
  }
}

apply(resolveTheme(), false);

for (const b of document.querySelectorAll('button[data-public-theme]')) {
  b.addEventListener('click', () => apply(b.dataset.publicTheme, true));
}

window.matchMedia?.('(prefers-color-scheme: dark)').addEventListener?.('change', () => {
  if (!readSaved()) apply(resolveTheme(), false);
});

window.addEventListener('storage', (e) => {
  if (e.key === KEY && (e.newValue === 'light' || e.newValue === 'dark')) {
    apply(e.newValue, false);
  }
});

// Mobile Metis Site navigation drawer (#public-nav-toggle + #public-nav-backdrop + Escape)
const navToggle = document.getElementById('public-nav-toggle');
const siteNav = document.getElementById('public-site-nav');
const navBackdrop = document.getElementById('public-nav-backdrop');

if (navToggle && siteNav) {
  const setNavOpen = (open, restoreFocus = false) => {
    siteNav.classList.toggle('is-open', open);
    navBackdrop?.classList.toggle('is-open', open);
    navToggle.setAttribute('aria-expanded', String(open));
    if (open) {
      const active = siteNav.querySelector('a[aria-current="page"], a');
      active?.focus?.({ preventScroll: true });
    } else if (restoreFocus && navToggle.offsetParent !== null) {
      navToggle.focus({ preventScroll: true });
    }
  };

  navToggle.addEventListener('click', () => setNavOpen(!siteNav.classList.contains('is-open')));
  navBackdrop?.addEventListener('click', () => setNavOpen(false, true));
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && siteNav.classList.contains('is-open')) {
      e.preventDefault();
      setNavOpen(false, true);
    }
  });
  window.matchMedia?.('(min-width: 769px)').addEventListener?.('change', (mq) => {
    if (mq.matches && siteNav.classList.contains('is-open')) setNavOpen(false, false);
  });
}

// Public "Duplicate as template" CTA (#public-duplicate-btn)
function readCSRFCookie() {
  const m = /(?:^|;\s*)(?:__Host-)?metis_csrf=([^;]*)/.exec(document.cookie || '');
  try { return m ? decodeURIComponent(m[1].trim()) : ''; } catch { return m?.[1]?.trim() || ''; }
}

const dupBtn = document.getElementById('public-duplicate-btn');
if (dupBtn) {
  const defaultLabel = dupBtn.textContent || 'Duplicate as template';
  dupBtn.addEventListener('click', async () => {
    if (dupBtn.disabled) return;
    if (dupBtn.dataset.isAuthed !== '1') {
      location.assign(`/auth/oidc/login?next=${encodeURIComponent(location.pathname)}`);
      return;
    }
    const ws = dupBtn.dataset.dupWs || '';
    const slug = dupBtn.dataset.dupSlug || '';
    const csrf = readCSRFCookie();
    dupBtn.disabled = true;
    dupBtn.textContent = 'Duplicating…';
    try {
      const hdrs = { 'Content-Type': 'application/json', Accept: 'application/json' };
      if (csrf) hdrs['X-CSRF-Token'] = csrf;
      const resp = await fetch('/api/v1/pub/duplicate', {
        method: 'POST',
        headers: hdrs,
        credentials: 'same-origin',
        body: JSON.stringify({ ws, slug }),
      });
      if (resp.status === 401) {
        location.assign(`/auth/oidc/login?next=${encodeURIComponent(location.pathname)}`);
        return;
      }
      const data = await resp.json().catch(() => null);
      if (resp.ok && data?.redirect_url) {
        location.assign(data.redirect_url);
        return;
      }
      dupBtn.disabled = false;
      dupBtn.textContent = data?.detail || data?.title || 'Unable to duplicate';
      setTimeout(() => { dupBtn.textContent = defaultLabel; }, 2500);
    } catch {
      dupBtn.disabled = false;
      dupBtn.textContent = 'Unable to duplicate';
      setTimeout(() => { dupBtn.textContent = defaultLabel; }, 2500);
    }
  });
}
