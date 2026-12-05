import { errMsg, patch, post, scopeUrl } from '../../js/api.js';
import { readBootstrap } from '../../js/dom.js';
import { showToast } from '../../js/toast.js';

const COLORS = [
  { id: 'prussian', label: 'Prussian Ink', light: false },
  { id: 'terracotta', label: 'Terracotta', light: false },
  { id: 'sage', label: 'Botanical Sage', light: false },
  { id: 'ochre', label: 'Warm Ochre', light: false },
  { id: 'paperwash', label: 'Paper Wash', light: true },
  { id: 'slate', label: 'Ink Slate', light: false },
];

const PATTERNS = [
  { id: 'blueprint', label: 'Blueprint', light: false },
  { id: 'linen', label: 'Linen Press', light: true },
  { id: 'topo', label: 'Contours', light: true },
  { id: 'dots', label: 'Archival Dots', light: true },
  { id: 'waves', label: 'Woodcut', light: true },
  { id: 'stripes', label: 'Book Cloth', light: true },
];

const LIGHT_PRESETS = new Set(['paperwash', 'linen', 'topo', 'dots', 'waves', 'stripes']);
const enc = encodeURIComponent;
const snapFocal = (v) => Math.max(0, Math.min(100, Math.round(Number(v ?? 50) / 5) * 5));

let pickerEl = null;
let activeTab = 'colors';
let outsideBound = false;
let lastTrigger = null;

function parseCover(raw) {
  if (!raw) return null;
  if (typeof raw === 'object') return raw.kind ? raw : null;
  try {
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === 'object' && parsed.kind ? parsed : null;
  } catch {
    return null;
  }
}

function currentHeaderCover() {
  const hdr = document.getElementById('page-header');
  if (!hdr) return null;
  const kind = hdr.dataset.coverKind || '';
  if (!kind) return null;
  return {
    kind,
    value: hdr.dataset.coverValue || '',
    file_id: hdr.dataset.coverFile || '',
    focal_y: Number(hdr.dataset.coverFocal ?? 50),
  };
}

function applyCoverToDOM(rawCover) {
  const hdr = document.getElementById('page-header');
  const bg = document.getElementById('page-cover-bg');
  if (!hdr || !bg) return;

  const cov = parseCover(rawCover);
  const coverBtn = document.getElementById('btn-page-cover');
  const reposBtn = document.getElementById('btn-cover-repos');
  const removeBtn = document.getElementById('btn-cover-remove');
  const reposBar = document.getElementById('cover-repos-bar');

  if (!cov) {
    hdr.classList.remove('page-masthead', 'is-light');
    delete hdr.dataset.coverKind;
    delete hdr.dataset.coverValue;
    delete hdr.dataset.coverFile;
    delete hdr.dataset.coverFocal;
    bg.replaceChildren();
    if (coverBtn) coverBtn.textContent = '+ Add cover';
    if (reposBtn) reposBtn.hidden = true;
    if (removeBtn) removeBtn.hidden = true;
    if (reposBar) reposBar.hidden = true;
    syncPickerSelection(null);
    return;
  }

  const isImage = cov.kind === 'image' && cov.file_id;
  const isLight = !isImage && LIGHT_PRESETS.has(cov.value || '');
  const focalY = Number.isFinite(Number(cov.focal_y)) ? snapFocal(cov.focal_y) : 50;

  hdr.classList.add('page-masthead');
  hdr.classList.toggle('is-light', isLight);
  hdr.dataset.coverKind = cov.kind || '';
  hdr.dataset.coverValue = cov.value || '';
  hdr.dataset.coverFile = cov.file_id || '';
  hdr.dataset.coverFocal = String(focalY);

  if (isImage) {
    let img = document.getElementById('page-cover-img');
    const wantSrc = scopeUrl(`/f/${enc(cov.file_id)}?size=preview`);
    if (!img) {
      img = document.createElement('img');
      img.id = 'page-cover-img';
      img.className = 'masthead-img';
      img.alt = '';
      bg.replaceChildren(img);
    }
    if (!img.getAttribute('src') || !img.getAttribute('src').includes(cov.file_id)) {
      img.src = wantSrc;
    }
  } else {
    bg.replaceChildren();
  }

  if (coverBtn) coverBtn.textContent = 'Cover';
  if (reposBtn) reposBtn.hidden = !isImage;
  if (removeBtn) removeBtn.hidden = false;
  const range = document.getElementById('cover-focal-range');
  if (range) range.value = String(focalY);
  syncPickerSelection(cov);
}

function syncPickerSelection(cov) {
  if (!pickerEl) return;
  for (const sw of pickerEl.querySelectorAll('.cover-swatch')) {
    const active = Boolean(cov && cov.kind === sw.dataset.kind && cov.value === sw.dataset.val);
    sw.classList.toggle('is-active', active);
    sw.setAttribute('aria-pressed', String(active));
  }
}

async function saveCover(nextCover) {
  const pid = readBootstrap()?.page_id;
  if (!pid) return;
  const prev = currentHeaderCover();
  applyCoverToDOM(nextCover);
  try {
    const res = await patch(`/api/v1/pages/${enc(pid)}`, { cover: nextCover });
    if (res?.page && 'cover' in res.page) applyCoverToDOM(res.page.cover);
  } catch (err) {
    applyCoverToDOM(prev);
    showToast(errMsg(err, 'Unable to update cover'));
  }
}

function getPickerFocusables() {
  if (!pickerEl) return [];
  return [...pickerEl.querySelectorAll('a[href],button:not([disabled]),input:not([disabled]),textarea:not([disabled]),select:not([disabled]),[tabindex]:not([tabindex="-1"])')]
    .filter((n) => !n.hidden && n.getClientRects().length > 0);
}

function closePicker(restoreFocus = false) {
  if (!pickerEl || pickerEl.hidden) return;
  pickerEl.hidden = true;
  document.getElementById('btn-page-cover')?.setAttribute('aria-expanded', 'false');
  if (restoreFocus) {
    const coverBtn = document.getElementById('btn-page-cover');
    const target = (lastTrigger && lastTrigger.isConnected && lastTrigger.getClientRects().length > 0)
      ? lastTrigger
      : (coverBtn && coverBtn.getClientRects().length > 0 ? coverBtn : document.getElementById('page-menu-btn'));
    lastTrigger = null;
    target?.focus();
  }
}

function renderPickerBody() {
  const body = pickerEl?.querySelector('[data-cover-body]');
  if (!body) return;
  body.setAttribute('aria-labelledby', `cover-tab-${activeTab}`);
  body.replaceChildren();

  if (activeTab === 'upload') {
    const box = document.createElement('div');
    box.className = 'cover-upload-box';
    const note = document.createElement('div');
    note.textContent = 'Upload an image (PNG, JPEG, WebP) stored locally on this page.';
    const inp = document.createElement('input');
    inp.id = 'cover-upload-file';
    inp.type = 'file';
    inp.accept = 'image/png,image/jpeg,image/webp,image/gif';
    inp.hidden = true;
    const lbl = document.createElement('label');
    lbl.className = 'btn btn-accent';
    lbl.htmlFor = inp.id;
    lbl.tabIndex = 0;
    lbl.setAttribute('role', 'button');
    lbl.textContent = 'Choose image…';
    lbl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        inp.click();
      }
    });
    inp.addEventListener('change', async () => {
      const f = inp.files?.[0];
      const pid = readBootstrap()?.page_id;
      if (!f || !pid) return;
      lbl.textContent = 'Uploading…';
      inp.disabled = true;
      try {
        const fd = new FormData();
        fd.append('page_id', pid);
        fd.append('file', f);
        const up = await post('/api/v1/files', fd);
        const fid = up?.file?.id;
        if (!fid) throw new Error('Missing uploaded file ID');
        await saveCover({ kind: 'image', file_id: fid, focal_y: 50 });
        closePicker(true);
      } catch (err) {
        showToast(errMsg(err, 'Cover upload failed'));
      } finally {
        inp.disabled = false;
        lbl.textContent = 'Choose image…';
        inp.value = '';
      }
    });
    box.append(note, lbl, inp);
    body.appendChild(box);
    return;
  }

  const list = activeTab === 'patterns' ? PATTERNS : COLORS;
  const kind = activeTab === 'patterns' ? 'pattern' : 'color';
  const cur = currentHeaderCover();
  const grid = document.createElement('div');
  grid.className = 'cover-picker-grid';

  for (const item of list) {
    const sw = document.createElement('button');
    sw.type = 'button';
    sw.className = `cover-swatch${item.light ? ' is-light' : ''}`;
    sw.dataset.kind = kind;
    sw.dataset.val = item.id;
    sw.setAttribute('data-cover-kind', kind);
    sw.setAttribute('data-cover-value', item.id);
    const active = Boolean(cur && cur.kind === kind && cur.value === item.id);
    sw.classList.toggle('is-active', active);
    sw.setAttribute('aria-pressed', String(active));

    const art = document.createElement('span');
    art.className = 'masthead-bg';
    art.setAttribute('aria-hidden', 'true');
    const lbl = document.createElement('span');
    lbl.className = 'cover-swatch-lbl';
    lbl.textContent = item.label;
    sw.append(art, lbl);
    sw.addEventListener('click', () => saveCover({ kind, value: item.id }));
    grid.appendChild(sw);
  }
  body.appendChild(grid);
}

function ensurePicker() {
  const actions = document.getElementById('masthead-actions') || document.getElementById('page-header');
  if (!actions) return null;
  if (!pickerEl || !actions.contains(pickerEl)) {
    pickerEl = document.createElement('div');
    pickerEl.id = 'cover-picker';
    pickerEl.className = 'cover-picker';
    pickerEl.setAttribute('role', 'dialog');
    pickerEl.setAttribute('aria-label', 'Choose page cover');
    pickerEl.hidden = true;

    const head = document.createElement('div');
    head.className = 'cover-picker-head';
    const tabs = document.createElement('div');
    tabs.className = 'cover-picker-tabs';
    tabs.setAttribute('role', 'tablist');
    tabs.setAttribute('aria-label', 'Cover options');

    const activateTab = (id) => {
      activeTab = id;
      for (const t of tabs.querySelectorAll('[data-tab]')) {
        t.setAttribute('aria-selected', String(t.dataset.tab === id));
      }
      renderPickerBody();
    };

    for (const [id, label] of [['colors', 'Colors'], ['patterns', 'Patterns'], ['upload', 'Upload']]) {
      const tb = document.createElement('button');
      tb.type = 'button';
      tb.id = `cover-tab-${id}`;
      tb.className = 'cover-picker-tab';
      tb.setAttribute('role', 'tab');
      tb.setAttribute('aria-controls', 'cover-picker-panel');
      tb.dataset.tab = id;
      tb.textContent = label;
      tb.setAttribute('aria-selected', String(activeTab === id));
      tb.addEventListener('click', () => activateTab(id));
      tabs.appendChild(tb);
    }

    tabs.addEventListener('keydown', (e) => {
      const tabBtns = [...tabs.querySelectorAll('[role="tab"]')];
      const idx = tabBtns.indexOf(document.activeElement);
      if (idx < 0) return;
      let next = -1;
      if (e.key === 'ArrowRight') next = (idx + 1) % tabBtns.length;
      else if (e.key === 'ArrowLeft') next = (idx - 1 + tabBtns.length) % tabBtns.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = tabBtns.length - 1;
      if (next >= 0) {
        e.preventDefault();
        tabBtns[next].focus();
        activateTab(tabBtns[next].dataset.tab);
      }
    });

    const rem = document.createElement('button');
    rem.type = 'button';
    rem.className = 'btn btn-ghost btn-xs';
    rem.textContent = 'Remove';
    rem.addEventListener('click', () => {
      closePicker(true);
      saveCover(null);
    });
    head.append(tabs, rem);

    const body = document.createElement('div');
    body.id = 'cover-picker-panel';
    body.setAttribute('role', 'tabpanel');
    body.setAttribute('aria-labelledby', `cover-tab-${activeTab}`);
    body.dataset.coverBody = '1';
    pickerEl.append(head, body);

    pickerEl.addEventListener('keydown', (e) => {
      if (pickerEl.hidden) return;
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closePicker(true);
        return;
      }
      if (e.key !== 'Tab') return;
      const focusables = getPickerFocusables();
      if (!focusables.length) return;
      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      const active = document.activeElement;
      if (e.shiftKey) {
        if (active === first || !pickerEl.contains(active)) {
          e.preventDefault();
          last.focus();
        }
      } else if (active === last || !pickerEl.contains(active)) {
        e.preventDefault();
        first.focus();
      }
    });

    pickerEl.addEventListener('focusout', (e) => {
      if (!pickerEl || pickerEl.hidden) return;
      const next = e.relatedTarget;
      if (next && pickerEl.contains(next)) return;
      if (next) {
        if (!next.closest?.('#btn-page-cover') && !next.closest?.('[data-paction="cover"]')) {
          closePicker(false);
        }
        return;
      }
      requestAnimationFrame(() => {
        if (!pickerEl || pickerEl.hidden) return;
        const act = document.activeElement;
        if (act && act !== document.body && !pickerEl.contains(act) && !act.closest?.('#btn-page-cover') && !act.closest?.('[data-paction="cover"]')) {
          closePicker(false);
        }
      });
    });

    actions.appendChild(pickerEl);
  }

  if (!outsideBound) {
    outsideBound = true;
    document.addEventListener('click', (e) => {
      if (!pickerEl || pickerEl.hidden) return;
      if (pickerEl.contains(e.target) || e.target.closest('#btn-page-cover') || e.target.closest('[data-paction="cover"]')) return;
      closePicker(false);
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && pickerEl && !pickerEl.hidden) {
        e.preventDefault();
        closePicker(true);
      }
    });
  }
  return pickerEl;
}

export default {
  openPicker() {
    const p = ensurePicker();
    if (!p) return;
    const willOpen = p.hidden;
    if (willOpen) {
      const act = document.activeElement;
      lastTrigger = (act && act !== document.body && !p.contains(act)) ? act : document.getElementById('btn-page-cover');
      p.hidden = false;
      document.getElementById('btn-page-cover')?.setAttribute('aria-expanded', 'true');
      renderPickerBody();
      const first = p.querySelector('.cover-picker-tab[aria-selected="true"]') || getPickerFocusables()[0];
      first?.focus();
    } else {
      closePicker(true);
    }
  },

  openReposition() {
    const bar = document.getElementById('cover-repos-bar');
    const range = document.getElementById('cover-focal-range');
    const done = document.getElementById('btn-cover-repos-done');
    const cur = currentHeaderCover();
    if (!bar || !range || !cur || cur.kind !== 'image') return;
    closePicker();
    bar.hidden = false;
    range.value = String(cur.focal_y ?? 50);
    range.focus();

    if (bar.dataset.bound !== '1') {
      bar.dataset.bound = '1';
      range.addEventListener('input', () => {
        const hdr = document.getElementById('page-header');
        if (hdr) hdr.dataset.coverFocal = String(snapFocal(range.value));
      });
      done?.addEventListener('click', () => {
        bar.hidden = true;
        const c = currentHeaderCover();
        if (c && c.kind === 'image') {
          saveCover({ kind: 'image', file_id: c.file_id, focal_y: snapFocal(range.value) });
        }
      });
    }
  },

  removeCover() {
    closePicker();
    saveCover(null);
  },

  applyCoverToDOM,
};
