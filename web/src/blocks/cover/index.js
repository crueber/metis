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

function closePicker() {
  if (!pickerEl || pickerEl.hidden) return;
  pickerEl.hidden = true;
  document.getElementById('btn-page-cover')?.setAttribute('aria-expanded', 'false');
}

function renderPickerBody() {
  const body = pickerEl?.querySelector('[data-cover-body]');
  if (!body) return;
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
    lbl.textContent = 'Choose image…';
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
        closePicker();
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

    for (const [id, label] of [['colors', 'Colors'], ['patterns', 'Patterns'], ['upload', 'Upload']]) {
      const tb = document.createElement('button');
      tb.type = 'button';
      tb.className = 'cover-picker-tab';
      tb.setAttribute('role', 'tab');
      tb.dataset.tab = id;
      tb.textContent = label;
      tb.setAttribute('aria-selected', String(activeTab === id));
      tb.addEventListener('click', () => {
        activeTab = id;
        for (const t of tabs.querySelectorAll('[data-tab]')) {
          t.setAttribute('aria-selected', String(t.dataset.tab === id));
        }
        renderPickerBody();
      });
      tabs.appendChild(tb);
    }

    const rem = document.createElement('button');
    rem.type = 'button';
    rem.className = 'btn btn-ghost btn-xs';
    rem.textContent = 'Remove';
    rem.addEventListener('click', () => {
      closePicker();
      saveCover(null);
    });
    head.append(tabs, rem);

    const body = document.createElement('div');
    body.dataset.coverBody = '1';
    pickerEl.append(head, body);
    actions.appendChild(pickerEl);
  }

  if (!outsideBound) {
    outsideBound = true;
    document.addEventListener('click', (e) => {
      if (!pickerEl || pickerEl.hidden) return;
      if (pickerEl.contains(e.target) || e.target.closest('#btn-page-cover') || e.target.closest('[data-paction="cover"]')) return;
      closePicker();
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && pickerEl && !pickerEl.hidden) {
        closePicker();
        document.getElementById('btn-page-cover')?.focus();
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
    p.hidden = !willOpen;
    document.getElementById('btn-page-cover')?.setAttribute('aria-expanded', String(willOpen));
    if (willOpen) {
      renderPickerBody();
      p.querySelector('.cover-picker-tab[aria-selected="true"]')?.focus();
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
