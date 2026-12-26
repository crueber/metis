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
  let statusEl = null;

  const setDupStatus = (msg) => {
    if (!statusEl) {
      statusEl = document.createElement('span');
      statusEl.className = 'public-dup-status';
      statusEl.setAttribute('role', 'status');
      dupBtn.insertAdjacentElement('afterend', statusEl);
    }
    statusEl.textContent = String(msg || '');
  };

  const resetBtnLater = (label) => {
    dupBtn.disabled = false;
    dupBtn.textContent = label;
    setTimeout(() => {
      if (!dupBtn.disabled) dupBtn.textContent = defaultLabel;
    }, 2500);
  };

  const executeDuplicate = async (ws, slug, targetWorkspaceId, btnEl, btnDefault) => {
    const csrf = readCSRFCookie();
    const hdrs = { 'Content-Type': 'application/json', Accept: 'application/json' };
    if (csrf) hdrs['X-CSRF-Token'] = csrf;
    const payload = { ws, slug };
    if (targetWorkspaceId) payload.target_workspace_id = targetWorkspaceId;
    const resp = await fetch('/api/v1/pub/duplicate', {
      method: 'POST',
      headers: hdrs,
      credentials: 'same-origin',
      body: JSON.stringify(payload),
    });
    if (resp.status === 401) {
      location.assign(`/auth/oidc/login?next=${encodeURIComponent(location.pathname)}`);
      return { handled: true };
    }
    const data = await resp.json().catch(() => null);
    if (resp.ok && data?.redirect_url) {
      location.assign(data.redirect_url);
      return { handled: true };
    }
    if (btnEl && btnDefault) {
      btnEl.disabled = false;
      btnEl.textContent = btnDefault;
    }
    return { handled: false, error: data?.detail || data?.title || 'Unable to duplicate' };
  };

  const openDupModal = (targets, ws, slug) => {
    let dlg = document.getElementById('public-dup-modal');
    if (dlg) dlg.remove();
    dlg = document.createElement('dialog');
    dlg.id = 'public-dup-modal';
    dlg.className = 'public-dup-modal';
    dlg.setAttribute('aria-labelledby', 'public-dup-title');

    const head = document.createElement('div');
    head.className = 'public-dup-head';
    const title = document.createElement('h2');
    title.id = 'public-dup-title';
    title.className = 'public-dup-title';
    title.textContent = 'Duplicate to workspace';
    head.append(title);

    const copy = document.createElement('p');
    copy.className = 'public-dup-copy';
    copy.textContent = 'Copies page content and referenced images/files into the selected workspace.';

    const label = document.createElement('label');
    label.className = 'public-dup-label';
    label.htmlFor = 'public-dup-ws';
    label.textContent = 'Destination workspace';

    const sel = document.createElement('select');
    sel.id = 'public-dup-ws';
    sel.className = 'public-dup-select';
    let defaultVal = '';
    for (const t of targets) {
      const opt = document.createElement('option');
      opt.value = t.id;
      const suffix = (t.kind === 'private' || t.kind === 'local') ? ' (Private)' : ' (Shared)';
      opt.textContent = `${t.name}${suffix}`;
      if (t.is_default || (!defaultVal && (t.kind === 'private' || t.kind === 'local'))) {
        defaultVal = t.id;
      }
      sel.append(opt);
    }
    if (defaultVal) sel.value = defaultVal;

    const errBox = document.createElement('div');
    errBox.className = 'public-dup-err';
    errBox.setAttribute('role', 'alert');

    const actions = document.createElement('div');
    actions.className = 'public-dup-actions';
    const cancelBtn = document.createElement('button');
    cancelBtn.type = 'button';
    cancelBtn.className = 'btn-theme-pub';
    cancelBtn.textContent = 'Cancel';
    const submitBtn = document.createElement('button');
    submitBtn.type = 'button';
    submitBtn.className = 'btn-theme-pub btn-pub-dup';
    submitBtn.textContent = 'Duplicate here';
    actions.append(cancelBtn, submitBtn);

    dlg.append(head, copy, label, sel, errBox, actions);
    document.body.append(dlg);

    const closeAndRestore = () => {
      if (dlg.open) dlg.close();
      dlg.remove();
      dupBtn.disabled = false;
      dupBtn.textContent = defaultLabel;
      dupBtn.focus?.({ preventScroll: true });
    };

    cancelBtn.addEventListener('click', closeAndRestore);
    dlg.addEventListener('cancel', (e) => {
      e.preventDefault();
      closeAndRestore();
    });
    dlg.addEventListener('click', (e) => {
      if (e.target === dlg) closeAndRestore();
    });
    submitBtn.addEventListener('click', async () => {
      if (submitBtn.disabled) return;
      errBox.textContent = '';
      submitBtn.disabled = true;
      submitBtn.textContent = 'Duplicating…';
      try {
        const res = await executeDuplicate(ws, slug, sel.value, submitBtn, 'Duplicate here');
        if (!res.handled) errBox.textContent = res.error;
      } catch {
        submitBtn.disabled = false;
        submitBtn.textContent = 'Duplicate here';
        errBox.textContent = 'Unable to duplicate';
      }
    });

    dlg.showModal();
    sel.focus?.({ preventScroll: true });
  };

  dupBtn.addEventListener('click', async () => {
    if (dupBtn.disabled) return;
    if (dupBtn.dataset.isAuthed !== '1') {
      location.assign(`/auth/oidc/login?next=${encodeURIComponent(location.pathname)}`);
      return;
    }
    const ws = dupBtn.dataset.dupWs || '';
    const slug = dupBtn.dataset.dupSlug || '';
    dupBtn.disabled = true;
    dupBtn.textContent = 'Checking workspaces…';
    try {
      const tResp = await fetch('/api/v1/pub/duplicate/targets', {
        method: 'GET',
        headers: { Accept: 'application/json' },
        credentials: 'same-origin',
      });
      if (tResp.status === 401) {
        location.assign(`/auth/oidc/login?next=${encodeURIComponent(location.pathname)}`);
        return;
      }
      const tData = await tResp.json().catch(() => null);
      if (!tResp.ok) {
        resetBtnLater(tData?.detail || tData?.title || 'Unable to duplicate');
        return;
      }
      const targets = Array.isArray(tData?.workspaces) ? tData.workspaces : [];
      if (!tData?.can_duplicate || targets.length === 0) {
        dupBtn.disabled = false;
        dupBtn.textContent = defaultLabel;
        setDupStatus('Your account is read-only and cannot duplicate templates.');
        return;
      }
      if (targets.length === 1) {
        dupBtn.textContent = `Duplicating to ${targets[0].name}…`;
        const res = await executeDuplicate(ws, slug, targets[0].id, dupBtn, defaultLabel);
        if (!res.handled) resetBtnLater(res.error);
        return;
      }
      dupBtn.disabled = false;
      dupBtn.textContent = defaultLabel;
      openDupModal(targets, ws, slug);
    } catch {
      resetBtnLater('Unable to duplicate');
    }
  });
}
