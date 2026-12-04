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
