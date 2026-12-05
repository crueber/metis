import { errMsg, get, post } from '../../js/api.js';
import { showToast } from '../../js/toast.js';

const isDesktopWebview = () => location.protocol === 'wails:' || location.hostname === 'wails.localhost';

function setVisible(el, on) {
  if (el) el.hidden = !on;
}

export function initUpdaterPanel() {
  const panel = document.getElementById('updater-panel');
  if (!panel || panel.dataset.updaterBound) return;
  panel.dataset.updaterBound = '1';

  const verEl = document.getElementById('updater-current-version');
  const badgeEl = document.getElementById('updater-badge');
  const statusEl = document.getElementById('updater-status-text');
  const noticeEl = document.getElementById('updater-notice');
  const errorEl = document.getElementById('updater-error');
  const notesEl = document.getElementById('updater-notes');
  const checkBtn = document.getElementById('updater-check-btn');
  const installBtn = document.getElementById('updater-install-btn');
  const quitBtn = document.getElementById('updater-quit-btn');

  let busy = false;
  let latestTag = '';
  let canInstall = false;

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
      installBtn.textContent = on && activeBtn === installBtn ? (label || 'Installing…') : (latestTag ? `Install ${latestTag}` : 'Install update');
    }
    if (quitBtn) quitBtn.disabled = on;
  };

  const renderStatus = (st) => {
    if (!st) return;
    if (verEl) verEl.textContent = st.current_version || 'dev';

    const rel = st.last_check || null;
    const applied = st.applied || null;
    latestTag = rel?.update_available ? (rel.tag_name || '') : '';
    canInstall = Boolean(rel?.update_available && st.writable && st.signing_key_configured && !applied);

    setVisible(badgeEl, Boolean(rel?.update_available && !applied));
    if (badgeEl && rel?.tag_name) badgeEl.textContent = `${rel.tag_name} available`;

    if (applied) {
      if (statusEl) statusEl.textContent = `Update ${applied.new_version} installed at ${applied.target_path}. Quit and reopen Metis to run the new version.`;
      setNotice(`Installed ${applied.new_version}. Quit and reopen Metis to finish updating.`);
      setVisible(installBtn, false);
      setVisible(quitBtn, isDesktopWebview());
      setVisible(notesEl, false);
      syncBusy(false);
      return;
    }

    setVisible(quitBtn, false);
    if (rel) {
      if (rel.update_available) {
        if (statusEl) statusEl.textContent = `Version ${rel.tag_name} is available (${rel.asset_name}).`;
        if (notesEl) {
          notesEl.textContent = rel.release_notes || '';
          setVisible(notesEl, Boolean(rel.release_notes));
        }
        if (!st.signing_key_configured) {
          setError('In-app install unavailable: no release signing public key is embedded or configured.');
        } else if (!st.writable) {
          setError(st.writable_error || 'Install location is not writable by the current user.');
        }
      } else {
        if (statusEl) statusEl.textContent = `You are up to date (latest release: ${rel.tag_name}).`;
        setVisible(notesEl, false);
      }
      setVisible(installBtn, Boolean(rel.update_available));
    } else {
      setVisible(installBtn, false);
      setVisible(notesEl, false);
      if (statusEl) {
        statusEl.textContent = st.signing_key_configured
          ? 'Click Check for updates to query signed releases.'
          : 'Click Check for updates to check release availability (set METIS_UPDATE_PUBKEY or build with RELEASE_SIGNING_PUBKEY to enable verified installs).';
      }
    }
    syncBusy(false);
  };

  get('/api/v1/updates/status', { local: true })
    .then(renderStatus)
    .catch((err) => {
      if (statusEl) statusEl.textContent = 'Updater status unavailable.';
      setError(errMsg(err, 'Unable to load updater status.'));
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
    syncBusy(true, installBtn, 'Verifying & installing…');
    try {
      const out = await post('/api/v1/updates/apply', latestTag ? { version: latestTag } : {}, { local: true });
      if (out?.status) renderStatus(out.status);
      showToast('Update installed — restart Metis');
    } catch (err) {
      setError(errMsg(err, 'Update installation failed.'));
      showToast('Update installation failed');
      syncBusy(false);
    }
  });

  quitBtn?.addEventListener('click', async () => {
    if (busy) return;
    syncBusy(true, quitBtn, 'Closing…');
    try {
      await post('/_desktop/updates/quit', {}, { local: true });
    } catch (err) {
      setError(errMsg(err, 'Unable to quit automatically; close and reopen Metis manually.'));
      syncBusy(false);
    }
  });
}

initUpdaterPanel();
