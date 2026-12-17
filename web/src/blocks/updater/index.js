import { errMsg, get, post, remotePrefix } from '../../js/api.js';
import { el, readBootstrap } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

const isDesktopWebview = () => location.protocol === 'wails:' || location.hostname === 'wails.localhost';

function setVisible(elNode, on) {
  if (elNode) elNode.hidden = !on;
}

function dismissUpdateToast() {
  document.getElementById('update-toast')?.remove();
}

function statusFromResp(res) {
  if (!res || typeof res !== 'object') return null;
  if (res.status && typeof res.status === 'object') return res.status;
  return 'current_version' in res ? res : null;
}

function detailsHref() {
  if (!remotePrefix) {
    const a = document.querySelector('a[href*="/settings/"]');
    const raw = a?.getAttribute('href') || '';
    if (raw && !raw.startsWith('/r/')) {
      return `${raw.replace(/\/settings\/[^#?]+.*$/, '/settings/account')}#updater-panel`;
    }
    const slug = readBootstrap()?.workspace_slug || 'local';
    return `/w/${encodeURIComponent(slug)}/settings/account#updater-panel`;
  }
  const localSlug = document.querySelector('#ws-local-list [data-switch-ws-slug]')?.dataset?.switchWsSlug || 'local';
  return `/w/${encodeURIComponent(localSlug)}/settings/account#updater-panel`;
}

function formatSnoozeUntil(st, rel) {
  const raw = st?.snoozed_until || '';
  const dt = raw ? new Date(raw) : null;
  const hasValidDate = Boolean(dt && !Number.isNaN(dt.getTime()));
  const activeDate = hasValidDate && dt.getTime() > Date.now();
  const sameVer = !st?.snoozed_version || !rel?.tag_name || st.snoozed_version === rel.tag_name;
  if (!st?.snoozed && !(activeDate && sameVer)) return '';
  if (hasValidDate) {
    return `Snoozed until ${dt.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })}`;
  }
  return raw ? `Snoozed until ${raw}` : 'Snoozed until next daily check';
}

function syncPanelFromStatus(st) {
  const panel = document.getElementById('updater-panel');
  if (panel?._syncUpdaterStatus && st) panel._syncUpdaterStatus(st);
}

function syncToastFromStatus(st, hooks = {}) {
  const notifyToast = hooks.showToast || showToast;
  const failFn = hooks.fail;
  const rel = st?.last_check || null;
  if (!st || st.enabled === false || st.managed_by || !st.should_notify || !rel?.update_available || st.applied) {
    dismissUpdateToast();
    return;
  }

  const tag = rel.tag_name || '';
  const canInstall = Boolean(st.writable && st.signing_key_configured);
  const canRestart = Boolean(st.can_restart);
  const href = canInstall ? '' : detailsHref();
  const key = `${tag}|${canInstall ? 1 : 0}|${canRestart ? 1 : 0}|${href}`;

  const existing = document.getElementById('update-toast');
  if (existing && (existing.dataset.busy === '1' || existing.dataset.key === key)) {
    return;
  }

  const msg = el('span', { className: 'toast-action-msg', role: 'status', 'aria-live': 'polite' },
    tag ? `Metis ${tag} is available` : 'Metis update is available');

  const snoozeBtn = el('button', {
    className: 'btn btn-secondary',
    type: 'button',
    id: 'update-toast-snooze',
    'aria-label': 'Snooze update until next daily check',
  }, 'Snooze');

  let primaryEl;
  if (canInstall) {
    const idleLabel = canRestart ? 'Update & Restart' : 'Install update';
    primaryEl = el('button', {
      className: 'btn btn-primary',
      type: 'button',
      id: 'update-toast-apply',
    }, idleLabel);
    primaryEl.addEventListener('click', async () => {
      const toastEl = document.getElementById('update-toast');
      if (!toastEl || toastEl.dataset.busy === '1') return;
      toastEl.dataset.busy = '1';
      primaryEl.disabled = true;
      snoozeBtn.disabled = true;
      primaryEl.setAttribute('aria-busy', 'true');
      primaryEl.textContent = 'Updating…';
      try {
        const res = await post('/api/v1/updates/apply', tag ? { version: tag } : {}, { local: true });
        const nextStatus = statusFromResp(res);
        if (nextStatus) syncPanelFromStatus(nextStatus);
        const needsRestart = Boolean(
          res?.applied?.restart_required ??
          res?.result?.restart_required ??
          nextStatus?.applied?.restart_required
        );
        const useRestart = Boolean(nextStatus?.can_restart ?? res?.can_restart ?? canRestart);
        if (needsRestart) {
          await post(useRestart ? '/_desktop/updates/restart' : '/_desktop/updates/quit', {}, { local: true });
        }
        dismissUpdateToast();
        if (!needsRestart) notifyToast('Update installed');
      } catch (err) {
        delete toastEl.dataset.busy;
        primaryEl.disabled = false;
        snoozeBtn.disabled = false;
        primaryEl.removeAttribute('aria-busy');
        primaryEl.textContent = idleLabel;
        if (failFn) failFn(err, 'Update installation failed.');
        else notifyToast(errMsg(err, 'Update installation failed.'));
      }
    });
  } else {
    primaryEl = el('a', {
      className: 'btn btn-primary',
      id: 'update-toast-details',
      href,
    }, 'Details');
  }

  snoozeBtn.addEventListener('click', async () => {
    const toastEl = document.getElementById('update-toast');
    if (!toastEl || toastEl.dataset.busy === '1') return;
    toastEl.dataset.busy = '1';
    primaryEl.disabled = true;
    snoozeBtn.disabled = true;
    try {
      const res = await post('/api/v1/updates/snooze', tag ? { version: tag } : {}, { local: true });
      dismissUpdateToast();
      notifyToast('Update snoozed until next daily check');
      const nextStatus = statusFromResp(res);
      if (nextStatus) {
        syncPanelFromStatus(nextStatus);
      } else if (document.getElementById('updater-panel')) {
        get('/api/v1/updates/status', { local: true }).then(syncPanelFromStatus).catch(() => {});
      }
    } catch (err) {
      delete toastEl.dataset.busy;
      primaryEl.disabled = false;
      snoozeBtn.disabled = false;
      if (failFn) failFn(err, 'Unable to snooze update.');
      else notifyToast(errMsg(err, 'Unable to snooze update.'));
    }
  });

  const toastEl = el('aside', {
    id: 'update-toast',
    className: 'toast toast-action show',
    role: 'region',
    'aria-label': 'Software update',
    dataset: { key },
  }, msg, el('div', 'toast-action-btns', primaryEl, snoozeBtn));

  if (existing) existing.replaceWith(toastEl);
  else document.body.append(toastEl);
}

function mountDesktopUpdaterPanelIfNeeded() {
  if (!isDesktopWebview() || document.getElementById('updater-panel')) return;
  const secAppearance = document.getElementById('sec-appearance')?.closest('section');
  const container = secAppearance?.closest('.settings-content');
  if (!secAppearance || !container) return;
  const panel = el('section', { className: 'settings-section', 'aria-labelledby': 'sec-updates', id: 'updater-panel', dataset: { updaterPanel: '' } },
    el('h2', { className: 'settings-section-title', id: 'sec-updates' }, 'Updates'),
    el('p', { className: 'settings-section-desc' }, 'Check GitHub Releases for signed Metis updates. Automatic daily checks only look up release metadata; downloads and installs require your confirmation.'),
    el('div', { className: 'settings-card' },
      el('div', { className: 'form-field' },
        el('div', { className: 'settings-inline-row' },
          el('span', null, 'Installed version'),
          el('span', { className: 'badge-neutral', id: 'updater-current-version' }, 'Loading…'),
          el('span', { className: 'badge-verified', id: 'updater-badge', hidden: true }, 'Update available'))),
      el('p', { className: 'settings-section-desc', id: 'updater-status-text', role: 'status', 'aria-live': 'polite' }, 'Click Check for updates to query signed releases.'),
      el('p', { className: 'settings-section-desc', id: 'updater-snooze-status', hidden: true }),
      el('p', { className: 'settings-section-desc' },
        el('label', { className: 'settings-inline-row', htmlFor: 'updater-auto-check' },
          el('input', { type: 'checkbox', id: 'updater-auto-check', checked: true }),
          el('span', null, 'Automatically check for updates once a day'))),
      el('div', { className: 'form-notice', id: 'updater-notice', role: 'status', hidden: true }),
      el('div', { className: 'form-error', id: 'updater-error', role: 'alert', hidden: true }),
      el('pre', { className: 'code-pre', id: 'updater-notes', hidden: true }),
      el('div', { className: 'settings-actions' },
        el('button', { className: 'btn btn-secondary', type: 'button', id: 'updater-check-btn' }, 'Check for updates'),
        el('button', { className: 'btn btn-primary', type: 'button', id: 'updater-install-btn' }, 'Update now'),
        el('button', { className: 'btn btn-primary', type: 'button', id: 'updater-quit-btn', hidden: true }, 'Quit to finish update'))));
  secAppearance.after(panel);
  initUpdaterPanel();
}

export function initDesktopUpdateNotifier({ showToast: notify, fail } = {}) {
  const root = document.documentElement;
  if (root.dataset.updaterNotifierBound === '1') return;
  root.dataset.updaterNotifierBound = '1';

  mountDesktopUpdaterPanelIfNeeded();

  const hooks = { showToast: notify || showToast, fail };
  const handleStatus = (st) => {
    if (!st || typeof st !== 'object') return;
    syncToastFromStatus(st, hooks);
    syncPanelFromStatus(st);
  };
  const handleEvent = (ev) => {
    const raw = ev?.data !== undefined ? ev.data : ev?.detail !== undefined ? ev.detail : ev;
    const payload = Array.isArray(raw) ? raw[0] : raw;
    if (payload && typeof payload === 'object' && 'should_notify' in payload) {
      handleStatus(payload);
    } else {
      get('/api/v1/updates/status', { local: true }).then(handleStatus).catch(() => {});
    }
  };

  window.wails?.Events?.On?.('metis:update-available', handleEvent);
  window.addEventListener('metis:update-available', handleEvent);
  get('/api/v1/updates/status', { local: true }).then(handleStatus).catch(() => {});
}

export function initUpdaterPanel() {
  const panel = document.getElementById('updater-panel');
  if (!panel || panel.dataset.updaterBound) return;
  panel.dataset.updaterBound = '1';

  const verEl = document.getElementById('updater-current-version');
  const badgeEl = document.getElementById('updater-badge');
  const statusEl = document.getElementById('updater-status-text');
  const snoozeEl = document.getElementById('updater-snooze-status');
  const autoCheckEl = document.getElementById('updater-auto-check');
  const noticeEl = document.getElementById('updater-notice');
  const errorEl = document.getElementById('updater-error');
  const notesEl = document.getElementById('updater-notes');
  const checkBtn = document.getElementById('updater-check-btn');
  const installBtn = document.getElementById('updater-install-btn');
  const quitBtn = document.getElementById('updater-quit-btn');

  let busy = false;
  let latestTag = '';
  let canInstall = false;
  let canRestart = false;
  let autoCheckDisabled = false;

  const setNotice = (msg) => {
    if (!noticeEl) return;
    noticeEl.textContent = msg || '';
    setVisible(noticeEl, Boolean(msg));
  };

  const setError = (msg) => {
    if (!errorEl) return;
    errorEl.textContent = msg || '';
    setVisible(errorEl, Boolean(msg));
  };

  const syncBusy = (on, activeBtn, label) => {
    busy = on;
    if (checkBtn) {
      checkBtn.disabled = on;
      checkBtn.textContent = on && activeBtn === checkBtn ? (label || 'Checking…') : 'Check for updates';
    }
    if (installBtn) {
      installBtn.disabled = on || !canInstall;
      const idleLabel = 'Update now';
      installBtn.textContent = on && activeBtn === installBtn ? (label || 'Updating…') : idleLabel;
    }
    if (quitBtn) {
      quitBtn.disabled = on;
      if (!on) quitBtn.textContent = canRestart ? 'Restart to finish update' : 'Quit to finish update';
    }
    if (autoCheckEl) autoCheckEl.disabled = on;
  };

  const renderStatus = (st) => {
    if (!st) return;
    if (verEl) verEl.textContent = st.current_version || 'dev';
    const managedBy = typeof st.managed_by === 'string' ? st.managed_by.trim() : '';
    if (managedBy || st.enabled === false) {
      setVisible(badgeEl, false);
      setVisible(snoozeEl, false);
      setVisible(autoCheckEl?.closest('p'), false);
      setVisible(notesEl, false);
      setVisible(checkBtn, false);
      setVisible(installBtn, false);
      setVisible(quitBtn, false);
      setNotice('');
      setError('');
      if (statusEl) {
        statusEl.textContent = managedBy
          ? `Updates for this installation are managed by ${managedBy}.`
          : 'In-app updates are disabled for this installation.';
      }
      dismissUpdateToast();
      syncBusy(false);
      return;
    }
    setVisible(autoCheckEl?.closest('p'), true);
    setVisible(checkBtn, true);
    if ('auto_check_disabled' in st) {
      autoCheckDisabled = Boolean(st.auto_check_disabled);
      if (autoCheckEl) autoCheckEl.checked = !autoCheckDisabled;
    }
    canRestart = Boolean(st.can_restart);

    const rel = st.last_check || null;
    const applied = st.applied || null;
    latestTag = rel?.update_available ? (rel.tag_name || '') : '';
    canInstall = Boolean(st.writable && st.signing_key_configured && !applied);

    setVisible(badgeEl, Boolean(rel?.update_available && !applied));
    if (badgeEl && rel?.tag_name) badgeEl.textContent = `${rel.tag_name} available`;

    const snoozeText = (!applied && rel?.update_available) ? formatSnoozeUntil(st, rel) : '';
    if (snoozeEl) {
      snoozeEl.textContent = snoozeText;
      setVisible(snoozeEl, Boolean(snoozeText));
    }

    syncToastFromStatus(st);

    if (applied) {
      if (statusEl) {
        statusEl.textContent = canRestart
          ? `Update ${applied.new_version} installed at ${applied.target_path}. Restart Metis to run the new version.`
          : `Update ${applied.new_version} installed at ${applied.target_path}. Quit and reopen Metis to run the new version.`;
      }
      setNotice(canRestart
        ? `Installed ${applied.new_version}. Restart Metis to finish updating.`
        : `Installed ${applied.new_version}. Quit and reopen Metis to finish updating.`);
      setVisible(installBtn, false);
      setVisible(quitBtn, isDesktopWebview());
      setVisible(notesEl, false);
      syncBusy(false);
      return;
    }

    setVisible(quitBtn, false);
    setVisible(installBtn, true);
    if (!st.signing_key_configured) {
      setError('In-app install unavailable: no release signing public key is embedded or configured.');
    } else if (!st.writable) {
      setError(st.writable_error || 'Install location is not writable by the current user.');
    } else {
      setError('');
    }
    if (rel) {
      if (rel.update_available) {
        if (statusEl) statusEl.textContent = `Version ${rel.tag_name} is available (${rel.asset_name}).`;
        if (notesEl) {
          notesEl.textContent = rel.release_notes || '';
          setVisible(notesEl, Boolean(rel.release_notes));
        }
      } else {
        if (statusEl) statusEl.textContent = `You are up to date (latest release: ${rel.tag_name}).`;
        setVisible(notesEl, false);
      }
    } else {
      setVisible(notesEl, false);
      if (statusEl) {
        statusEl.textContent = st.signing_key_configured
          ? 'Click Check for updates or Update now to query signed releases.'
          : 'Click Check for updates to check release availability (set METIS_UPDATE_PUBKEY or build with RELEASE_SIGNING_PUBKEY to enable verified installs).';
      }
    }
    syncBusy(false);
  };

  panel._syncUpdaterStatus = renderStatus;

  get('/api/v1/updates/status', { local: true })
    .then(renderStatus)
    .catch((err) => {
      if (statusEl) statusEl.textContent = 'Updater status unavailable.';
      setError(errMsg(err, 'Unable to load updater status.'));
    });

  autoCheckEl?.addEventListener('change', async () => {
    const nextDisabled = !autoCheckEl.checked;
    setError('');
    autoCheckEl.disabled = true;
    try {
      const out = await post('/api/v1/updates/preferences', { auto_check_disabled: nextDisabled }, { local: true });
      const st = statusFromResp(out);
      if (st) renderStatus(st);
      else autoCheckDisabled = nextDisabled;
      showToast(nextDisabled ? 'Daily update checks disabled' : 'Daily update checks enabled');
    } catch (err) {
      autoCheckEl.checked = !autoCheckDisabled;
      setError(errMsg(err, 'Unable to save update preference.'));
      showToast('Failed to save update preference');
    } finally {
      autoCheckEl.disabled = busy;
    }
  });

  checkBtn?.addEventListener('click', async () => {
    if (busy) return;
    setError('');
    setNotice('');
    syncBusy(true, checkBtn, 'Checking…');
    try {
      const st = await post('/api/v1/updates/check', {}, { local: true });
      renderStatus(st);
      if (st?.last_check?.update_available) {
        showToast(`Update ${st.last_check.tag_name} available`);
      } else {
        showToast('Metis is up to date');
      }
    } catch (err) {
      setError(errMsg(err, 'Update check failed.'));
      showToast('Update check failed');
      syncBusy(false);
    }
  });

  installBtn?.addEventListener('click', async () => {
    if (busy || !canInstall) return;
    setError('');
    setNotice('');
    syncBusy(true, installBtn, latestTag ? (canRestart ? 'Updating…' : 'Verifying & installing…') : 'Checking…');
    try {
      let targetTag = latestTag;
      if (!targetTag) {
        const checked = await post('/api/v1/updates/check', {}, { local: true });
        renderStatus(checked);
        if (!checked?.last_check?.update_available) {
          showToast('Metis is up to date');
          return;
        }
        targetTag = checked.last_check.tag_name || '';
        if (!checked.writable || !checked.signing_key_configured) {
          return;
        }
        syncBusy(true, installBtn, checked.can_restart ? 'Updating…' : 'Verifying & installing…');
      }
      const out = await post('/api/v1/updates/apply', targetTag ? { version: targetTag } : {}, { local: true });
      dismissUpdateToast();
      const nextStatus = statusFromResp(out);
      if (nextStatus) renderStatus(nextStatus);
      const needsRestart = Boolean(
        out?.applied?.restart_required ??
        out?.result?.restart_required ??
        nextStatus?.applied?.restart_required
      );
      const useRestart = Boolean(nextStatus?.can_restart ?? out?.can_restart ?? canRestart);
      if (needsRestart && useRestart) {
        await post('/_desktop/updates/restart', {}, { local: true });
        showToast('Restarting Metis…');
      } else {
        showToast('Update installed — restart Metis');
      }
    } catch (err) {
      setError(errMsg(err, 'Update installation failed.'));
      showToast('Update installation failed');
      syncBusy(false);
    }
  });

  quitBtn?.addEventListener('click', async () => {
    if (busy) return;
    syncBusy(true, quitBtn, canRestart ? 'Restarting…' : 'Closing…');
    try {
      await post(canRestart ? '/_desktop/updates/restart' : '/_desktop/updates/quit', {}, { local: true });
    } catch (err) {
      setError(errMsg(err, 'Unable to restart automatically; close and reopen Metis manually.'));
      syncBusy(false);
    }
  });
}

initUpdaterPanel();
