// Metis Built-in Whiteboard Block Plugin (ADR-030)
// Interactive HiDPI HTML5 Canvas with pen, highlighter, shapes, sticky notes,
// text, stroke width presets, selectable connector snapping, Expand modal,
// >40 KiB blob overflow, and automatic PNG previews for zero-JS /pub/{slug}.
import { scopeUrl } from '../../js/api.js';
import {
  COLOR_KEYS,
  MAX_ELEMENTS,
  OVERFLOW_BYTES,
  SNAP_RADIUS,
  STROKE_PRESETS,
  exportWhiteboardPNG,
  extractWhiteboardSearchText,
  findSnapAnchor,
  getElementBounds,
  getSceneBounds,
  hashScene,
  hitTestElement,
  hitTestHandle,
  isBoxShape,
  isConnector,
  renderWhiteboardCanvas,
  resolveConnectorEndpoints,
  resolvePalette,
  sanitizeElements,
  simplifyPoints,
} from './canvas.js';

const DEFAULT_HEIGHT = 480;
const MIN_HEIGHT = 240;
const MAX_HEIGHT = 1200;
const MAX_UNDO_SNAPSHOTS = 50;
const MAX_UNDO_BYTES = 512 * 1024;
let wbSeq = 0;

const TOOLS = [
  ['select', 'Select', 'V'],
  ['pan', 'Pan', 'H'],
  ['pen', 'Pen', 'P'],
  ['hi', 'Highlight', 'M'],
  ['rect', 'Rect', 'R'],
  ['ellipse', 'Oval', 'O'],
  ['line', 'Line', 'L'],
  ['arrow', 'Arrow', 'A'],
  ['sticky', 'Sticky', 'S'],
  ['text', 'Text', 'T'],
  ['eraser', 'Erase', 'E'],
];

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
const clampHeight = (h) => clamp(Math.round(Number(h) || DEFAULT_HEIGHT), MIN_HEIGHT, MAX_HEIGHT);
const r1 = (n) => Math.round((Number(n) || 0) * 10) / 10;

function node(tag, attrs = null, ...children) {
  const n = document.createElement(tag);
  if (typeof attrs === 'string') n.className = attrs;
  else if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'className' || k === 'textContent' || k === 'value') n[k] = String(v);
      else if (k === 'dataset' && typeof v === 'object') {
        for (const [dk, dv] of Object.entries(v)) if (dv != null) n.dataset[dk] = String(dv);
      } else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, v === true ? '' : String(v));
    }
  }
  for (const ch of children.flat()) if (ch != null && ch !== false) n.append(ch);
  return n;
}

function nextElId(elements) {
  let max = 0;
  for (const el of elements || []) {
    const n = Number(String(el.id || '').replace(/^e/, ''));
    if (Number.isFinite(n) && n > max) max = n;
  }
  return `e${max + 1}`;
}

const hasMalformedProps = (raw) => raw != null && (typeof raw !== 'object' || Array.isArray(raw) || (raw.elements != null && !Array.isArray(raw.elements)));

function renderPreviewPNG(elements, palette, grid = false) {
  return new Promise((resolve, reject) => {
    try {
      const sb = getSceneBounds(elements);
      const pad = 28;
      const w = Math.max(320, Math.min(2400, Math.ceil(sb.w + pad * 2)));
      const h = Math.max(200, Math.min(2400, Math.ceil(sb.h + pad * 2)));
      const c = document.createElement('canvas');
      c.width = w;
      c.height = h;
      const g = c.getContext('2d');
      if (!g) { reject(new Error('Canvas 2D unavailable')); return; }
      renderWhiteboardCanvas(g, w, h, {
        elements,
        grid,
        view: { x: pad - sb.x, y: pad - sb.y, zoom: 1 },
      }, { palette, selectedIds: new Set() });
      c.toBlob((blob) => (blob ? resolve(blob) : reject(new Error('PNG export failed'))), 'image/png');
    } catch (err) {
      reject(err);
    }
  });
}

function makeEnvelope(elements, caption, previewFileId, sceneFileId) {
  const hasEls = Array.isArray(elements) && elements.length > 0;
  const cap = String(caption || '').trim();
  const search = extractWhiteboardSearchText(elements, cap);
  const rawLabel = cap || (search ? search.slice(0, 60) : 'Whiteboard');
  const label = rawLabel.replace(/\s+/g, ' ').trim() || 'Whiteboard';
  const prevId = hasEls ? (previewFileId || '') : '';
  const md = prevId ? `![${label}](/f/${prevId})` : (hasEls ? (cap || 'Whiteboard') : cap);
  const fileIds = [];
  if (prevId) fileIds.push(prevId);
  if (hasEls && sceneFileId && !fileIds.includes(sceneFileId)) fileIds.push(sceneFileId);
  return {
    _schema_version: 1,
    _search_text: search,
    _markdown: md,
    _preview_file_id: prevId,
    _file_ids: fileIds,
  };
}

function buildProps(raw, liveElements = null) {
  const obj = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw : {};
  const elements = sanitizeElements(Array.isArray(liveElements) ? liveElements : obj.elements);
  const height = clampHeight(obj.height);
  const caption = typeof obj.caption === 'string' ? obj.caption : (obj.caption == null ? '' : String(obj.caption));
  const grid = obj.grid !== false;
  const snap = obj.snap !== false;
  const view = {
    x: r1(obj.view?.x ?? 0),
    y: r1(obj.view?.y ?? 0),
    zoom: clamp(r1(obj.view?.zoom ?? 1) || 1, 0.25, 3),
  };
  const hasEls = elements.length > 0;
  const previewFileId = hasEls && typeof obj._preview_file_id === 'string' ? obj._preview_file_id.trim() : '';
  const previewHash = hasEls && typeof obj.preview_hash === 'string' ? obj.preview_hash.trim() : '';
  const sceneFileId = hasEls && typeof obj.scene_file_id === 'string' ? obj.scene_file_id.trim() : '';
  const storeInline = !sceneFileId;
  return {
    ...makeEnvelope(elements, caption, previewFileId, sceneFileId),
    version: 1,
    height,
    grid,
    snap,
    view,
    elements: storeInline ? elements : [],
    scene_file_id: sceneFileId,
    caption,
    preview_hash: previewHash,
  };
}

export default {
  type: 'whiteboard',
  schemaVersion: 1,

  defaultProps: () => buildProps({ height: DEFAULT_HEIGHT, grid: true, snap: true }),

  serialize(props) {
    const p = buildProps(props);
    if (p._preview_file_id) {
      return {
        node: node('p', null, node('img', { src: scopeUrl(`/f/${p._preview_file_id}`), alt: p.caption || 'Whiteboard' })),
        plain: p._markdown,
      };
    }
    return { node: p._search_text ? node('p', null, p._search_text) : null, plain: p._markdown };
  },

  mount(ctx) {
    let state = buildProps(ctx.props);
    let elements = JSON.parse(JSON.stringify(state.elements));
    let sceneError = hasMalformedProps(ctx.props) ? 'Unable to load whiteboard: invalid scene data.' : '';
    let readOnly = !!ctx.readOnly;
    let isDark = ctx.dark ?? (ctx.theme === 'dark' || document.documentElement.dataset.themeTone === 'dark' || document.documentElement.dataset.theme === 'dark');
    let destroyed = false;

    let tool = readOnly ? 'pan' : 'pen';
    let color = 'ink';
    let strokeWidth = 4; // S=2, M=4, L=7, XL=12
    let fillOn = false;
    let expanded = false;
    let preExpandFocus = null;
    let selectedIds = new Set();
    let draft = null;
    let marquee = null;
    let snapTarget = null;
    let showAnchors = false;
    let spacePan = false;
    let spacePanned = false;
    let undoStack = [];
    let redoStack = [];
    let previewTimer = null;
    let overflowTimer = null;
    let overflowSeq = 0;
    let overflowDirty = false;
    let pendingOverflowOpts = null;
    let lastPreviewHash = state._preview_file_id ? state.preview_hash : '';
    let inFlightPreviewHash = '';
    let activeCleanup = null;
    let textEditEl = null;
    let resizeObs = null;
    let expandKeyHandler = null;

    const wrap = node('div', 'wb-block');
    // Prevent ancestor .block[draggable="true"] from hijacking pointer drags inside the canvas.
    wrap.addEventListener('pointerdown', () => {
      const bEl = wrap.closest('.block[data-block-id]');
      if (!bEl?.draggable) return;
      bEl.draggable = false;
      const restore = () => {
        bEl.draggable = true;
        window.removeEventListener('pointerup', restore, true);
        window.removeEventListener('pointercancel', restore, true);
        window.removeEventListener('blur', restore);
      };
      window.addEventListener('pointerup', restore, true);
      window.addEventListener('pointercancel', restore, true);
      window.addEventListener('blur', restore);
    }, true);
    wrap.addEventListener('dragstart', (e) => e.preventDefault());
    wrap._exportPNG = () => exportWhiteboardPNG(elements, palette(), state.grid);

    const a11yId = `wb-${++wbSeq}`;
    let headEl = null;
    let styleBarEl = null;
    let stageEl = null;
    let canvasEl = null;
    let viewportEl = null;
    let handleEl = null;
    let captionEl = null;
    let zoomLabelEl = null;
    let primaryFocusEl = null;
    let expandBtnEl = null;
    let kbdHintEl = null;
    let summaryEl = null;
    let liveEl = null;

    const palette = () => resolvePalette(isDark);

    const describeElement = (el, byId) => {
      if (!el) return '';
      const typeLabels = {
        sticky: 'Sticky note', text: 'Text', rect: 'Rectangle', ellipse: 'Oval',
        line: 'Line', arrow: 'Arrow', pen: 'Pen stroke', hi: 'Highlight stroke',
      };
      const kind = typeLabels[el.t] || el.t;
      if (isConnector(el)) {
        const fromEl = el.from?.id ? byId?.get(el.from.id) : null;
        const toEl = el.to?.id ? byId?.get(el.to.id) : null;
        const fromTxt = fromEl ? (fromEl.text?.trim() || typeLabels[fromEl.t] || fromEl.id) : `${Math.round(el.x)}, ${Math.round(el.y)}`;
        const toTxt = toEl ? (toEl.text?.trim() || typeLabels[toEl.t] || toEl.id) : `${Math.round(el.x2)}, ${Math.round(el.y2)}`;
        return `${kind} from ${fromTxt} to ${toTxt}`;
      }
      if (el.t === 'pen' || el.t === 'hi') return kind;
      const txt = el.text != null && String(el.text).trim() ? `: "${String(el.text).trim()}"` : '';
      return `${kind}${txt} (${el.c || 'ink'} at ${Math.round(el.x || 0)}, ${Math.round(el.y || 0)})`;
    };

    const buildCanvasAriaLabel = () => {
      const cap = String(state.caption || '').trim();
      if (cap && elements.length) return `${cap} (${elements.length} element${elements.length === 1 ? '' : 's'})`;
      if (cap) return cap;
      if (!elements.length) return 'Empty whiteboard canvas';
      const texts = elements.map((el) => (el.text || '').trim()).filter(Boolean);
      const base = `Whiteboard with ${elements.length} element${elements.length === 1 ? '' : 's'}`;
      return texts.length ? `${base}: ${texts.slice(0, 5).join(', ')}` : base;
    };

    const announce = (msg) => {
      if (liveEl) liveEl.textContent = msg || '';
    };

    const syncAccessibleSummary = () => {
      if (stageEl) {
        stageEl.setAttribute('aria-label', state.caption ? `Whiteboard: ${state.caption}` : 'Whiteboard canvas');
      }
      if (canvasEl) {
        canvasEl.setAttribute('aria-label', buildCanvasAriaLabel());
      }
      if (summaryEl) {
        const byId = new Map(elements.map((el) => [el.id, el]));
        const parts = [];
        if (state.caption) parts.push(node('p', null, `Caption: ${state.caption}`));
        parts.push(node('p', null, elements.length ? `${elements.length} item${elements.length === 1 ? '' : 's'} on whiteboard.` : 'Whiteboard is empty.'));
        if (elements.length) {
          parts.push(node('ul', null, ...elements.map((el) => {
            const sel = selectedIds.has(el.id);
            return node('li', sel ? { 'aria-current': 'true' } : null, `${describeElement(el, byId)}${sel ? ' (selected)' : ''}`);
          })));
        }
        summaryEl.replaceChildren(...parts);
      }
    };

    const draw = () => {
      if (!canvasEl || !stageEl) return;
      const rect = stageEl.getBoundingClientRect();
      const w = Math.max(1, Math.round(rect.width));
      const h = Math.max(1, Math.round(rect.height));
      const dpr = Math.min(2, window.devicePixelRatio || 1);
      if (canvasEl.width !== Math.round(w * dpr) || canvasEl.height !== Math.round(h * dpr)) {
        canvasEl.width = Math.round(w * dpr);
        canvasEl.height = Math.round(h * dpr);
      }
      const g = canvasEl.getContext('2d');
      if (!g) return;
      g.setTransform(dpr, 0, 0, dpr, 0, 0);
      renderWhiteboardCanvas(g, w, h, { elements, grid: state.grid, view: state.view }, {
        palette: palette(),
        selectedIds,
        draft,
        marquee,
        showAnchors,
        snapTarget,
      });
      if (zoomLabelEl) zoomLabelEl.textContent = `${Math.round((state.view.zoom || 1) * 100)}%`;
      syncAccessibleSummary();
    };

    const sceneHash = () => hashScene(JSON.stringify(elements));

    const schedulePreviewUpload = (delayMs) => {
      if (readOnly || destroyed || !elements.length || !ctx.files?.upload) return;
      if (overflowDirty || (JSON.stringify(elements).length > OVERFLOW_BYTES && !state.scene_file_id)) return;
      const curH = sceneHash();
      if (state._preview_file_id && (curH === state.preview_hash || curH === lastPreviewHash || curH === inFlightPreviewHash)) return;
      clearTimeout(previewTimer);
      const wait = typeof delayMs === 'number' ? delayMs : 2500;
      previewTimer = setTimeout(async () => {
        if (destroyed || readOnly || !elements.length || overflowDirty) return;
        const h = sceneHash();
        if (state._preview_file_id && (h === state.preview_hash || h === lastPreviewHash || h === inFlightPreviewHash)) return;
        inFlightPreviewHash = h;
        try {
          const blob = await renderPreviewPNG(elements, resolvePalette(false), state.grid);
          if (destroyed || !blob) return;
          const up = await ctx.files.upload(blob, 'whiteboard-preview.png');
          if (destroyed || !up?.id) return;
          lastPreviewHash = h;
          const next = buildProps({ ...state, _preview_file_id: up.id, preview_hash: h }, elements);
          state = next;
          ctx.commit(next, {
            searchText: next._search_text,
            markdown: next._markdown,
            previewFileId: next._preview_file_id,
            fileIds: next._file_ids,
            undo: false,
          });
        } catch {
          // Best-effort preview upload.
        } finally {
          if (inFlightPreviewHash === h) inFlightPreviewHash = '';
        }
      }, wait);
    };

    const uploadOverflowScene = async (force = false) => {
      clearTimeout(overflowTimer);
      overflowTimer = null;
      if (!overflowDirty || readOnly || (destroyed && !force) || !elements.length || !ctx.files?.upload) return;
      const rawJSON = JSON.stringify(elements);
      if (rawJSON.length <= OVERFLOW_BYTES) {
        overflowDirty = false;
        commitScene(pendingOverflowOpts || {});
        return;
      }
      const seq = ++overflowSeq;
      const opts = pendingOverflowOpts || {};
      try {
        const blob = new Blob([rawJSON], { type: 'text/plain' });
        const up = await ctx.files.upload(blob, 'whiteboard-scene.txt');
        if ((destroyed && !force) || seq !== overflowSeq) return;
        if (!up?.id) return;
        overflowDirty = false;
        const next = buildProps({ ...state, scene_file_id: up.id }, elements);
        state = next;
        ctx.commit(next, {
          searchText: next._search_text,
          markdown: next._markdown,
          previewFileId: next._preview_file_id,
          fileIds: next._file_ids,
          coalesce: !!opts.coalesce,
          undo: opts.undo !== false,
        });
        if (!destroyed && elements.length && opts.preview !== false) schedulePreviewUpload();
      } catch {
        if (!destroyed) ctx.toast?.('Whiteboard scene is very large; unable to offload to blob storage');
      }
    };

    const commitScene = (opts = {}) => {
      if (readOnly) return;
      if (sceneError) { sceneError = ''; wrap.querySelector('.wb-error')?.remove(); }
      if (!elements.length) {
        clearTimeout(previewTimer);
        previewTimer = null;
        clearTimeout(overflowTimer);
        overflowTimer = null;
        overflowDirty = false;
        lastPreviewHash = '';
      }
      const rawJSON = JSON.stringify(elements);
      if (elements.length && rawJSON.length > OVERFLOW_BYTES && ctx.files?.upload) {
        overflowDirty = true;
        overflowSeq++;
        pendingOverflowOpts = opts;
        clearTimeout(overflowTimer);
        overflowTimer = setTimeout(() => uploadOverflowScene(), 1200);
        return;
      }
      overflowDirty = false;
      clearTimeout(overflowTimer);
      overflowTimer = null;
      const clearMeta = elements.length ? {} : { _preview_file_id: '', preview_hash: '' };
      const next = buildProps({ ...state, ...clearMeta, scene_file_id: '' }, elements);
      state = next;
      ctx.commit(next, {
        searchText: next._search_text,
        markdown: next._markdown,
        previewFileId: next._preview_file_id,
        fileIds: next._file_ids,
        coalesce: !!opts.coalesce,
        undo: opts.undo !== false,
      });
      if (elements.length && opts.preview !== false) schedulePreviewUpload();
    };

    const commitMeta = (patch, opts = {}) => {
      if (readOnly) return;
      if (overflowDirty && !state.scene_file_id) {
        state = { ...state, ...patch };
        return;
      }
      const next = buildProps({ ...state, ...patch }, elements);
      state = next;
      ctx.commit(next, {
        searchText: next._search_text,
        markdown: next._markdown,
        previewFileId: next._preview_file_id,
        fileIds: next._file_ids,
        coalesce: !!opts.coalesce,
        undo: opts.undo !== false,
      });
    };

    const pushHistory = (stack, snap) => {
      stack.push(snap);
      let bytes = 0;
      for (const s of stack) bytes += s.length;
      while (stack.length > MAX_UNDO_SNAPSHOTS || (stack.length > 1 && bytes > MAX_UNDO_BYTES)) {
        bytes -= stack.shift().length;
      }
    };

    const pushUndo = () => {
      pushHistory(undoStack, JSON.stringify(elements));
      redoStack = [];
      syncToolbarStates();
    };

    const doUndo = () => {
      if (readOnly || !undoStack.length) return;
      pushHistory(redoStack, JSON.stringify(elements));
      elements = sanitizeElements(JSON.parse(undoStack.pop()));
      selectedIds.clear();
      commitScene();
      syncToolbarStates();
      draw();
    };

    const doRedo = () => {
      if (readOnly || !redoStack.length) return;
      pushHistory(undoStack, JSON.stringify(elements));
      elements = sanitizeElements(JSON.parse(redoStack.pop()));
      selectedIds.clear();
      commitScene();
      syncToolbarStates();
      draw();
    };

    const clientToWorld = (clientX, clientY) => {
      const r = stageEl.getBoundingClientRect();
      const z = state.view.zoom || 1;
      return {
        x: (clientX - r.left - state.view.x) / z,
        y: (clientY - r.top - state.view.y) / z,
      };
    };

    const worldToStage = (wx, wy) => {
      const z = state.view.zoom || 1;
      return { x: wx * z + state.view.x, y: wy * z + state.view.y };
    };

    const fitView = () => {
      if (!stageEl) return;
      const r = stageEl.getBoundingClientRect();
      if (!elements.length) {
        state.view = { x: 0, y: 0, zoom: 1 };
        draw();
        return;
      }
      const sb = getSceneBounds(elements);
      const sw = Math.max(200, r.width - 48);
      const sh = Math.max(140, r.height - 48);
      const z = clamp(Math.round(Math.min(sw / sb.w, sh / sb.h, 1.2) * 100) / 100, 0.25, 2);
      state.view = {
        x: Math.round((r.width - sb.w * z) / 2 - sb.x * z),
        y: Math.round((r.height - sb.h * z) / 2 - sb.y * z),
        zoom: z,
      };
      draw();
    };

    const setZoom = (nextZ, anchorClient = null) => {
      const z0 = state.view.zoom || 1;
      const z1 = clamp(Math.round(nextZ * 100) / 100, 0.25, 3);
      if (stageEl) {
        const r = stageEl.getBoundingClientRect();
        const sx = anchorClient ? anchorClient.x - r.left : r.width / 2;
        const sy = anchorClient ? anchorClient.y - r.top : r.height / 2;
        const wx = (sx - state.view.x) / z0;
        const wy = (sy - state.view.y) / z0;
        state.view = { x: Math.round(sx - wx * z1), y: Math.round(sy - wy * z1), zoom: z1 };
      } else {
        state.view.zoom = z1;
      }
      draw();
    };

    const closeTextEditor = (commit = false) => {
      if (!textEditEl) return;
      const el = textEditEl;
      textEditEl = null;
      const onDone = el._onDone;
      el.remove();
      if (commit && onDone) onDone(el.value);
    };

    const openTextEditor = (targetEl, isNew = false) => {
      if (readOnly || !stageEl) return;
      closeTextEditor(true);
      const b = getElementBounds(targetEl);
      const pt = worldToStage(b.x, b.y);
      const z = state.view.zoom || 1;
      const ta = node('textarea', {
        className: 'wb-text-edit',
        value: targetEl.text || '',
        placeholder: targetEl.t === 'sticky' ? 'Sticky note…' : 'Type text…',
        'aria-label': 'Whiteboard text editor',
      });
      ta.style.left = `${Math.max(6, Math.round(pt.x))}px`;
      ta.style.top = `${Math.max(6, Math.round(pt.y))}px`;
      ta.style.width = `${Math.max(120, Math.round((b.w || 160) * z))}px`;
      ta.style.minHeight = `${Math.max(36, Math.round((b.h || 40) * z))}px`;
      ta._onDone = (val) => {
        const t = val.trim();
        if (!t && targetEl.t === 'text') {
          if (!isNew) {
            pushUndo();
            elements = elements.filter((x) => x.id !== targetEl.id);
            selectedIds.delete(targetEl.id);
            commitScene();
          }
          draw();
          return;
        }
        if (isNew) {
          pushUndo();
          targetEl.text = t;
          if (targetEl.t === 'text') {
            targetEl.w = Math.max(100, Math.min(340, t.length * 9 + 24));
            targetEl.h = Math.max(30, t.split('\n').length * 22 + 10);
          }
          elements.push(targetEl);
          selectedIds = new Set([targetEl.id]);
          commitScene();
        } else if (targetEl.text !== t) {
          pushUndo();
          targetEl.text = t;
          commitScene();
        }
        draw();
      };
      ta.addEventListener('keydown', (e) => {
        e.stopPropagation();
        if (e.key === 'Escape') { e.preventDefault(); closeTextEditor(false); stageEl?.focus(); }
        else if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') { e.preventDefault(); closeTextEditor(true); stageEl?.focus(); }
      });
      ta.addEventListener('blur', () => closeTextEditor(true));
      stageEl.append(ta);
      textEditEl = ta;
      ta.focus();
      ta.select();
    };

    const deleteSelection = () => {
      if (readOnly || !selectedIds.size) return;
      pushUndo();
      const removed = new Set(selectedIds);
      elements = elements.filter((e) => !removed.has(e.id));
      // Detach any connector binding pointing to a deleted shape
      for (const el of elements) {
        if (el.from?.id && removed.has(el.from.id)) delete el.from;
        if (el.to?.id && removed.has(el.to.id)) delete el.to;
      }
      selectedIds.clear();
      commitScene();
      syncToolbarStates();
      draw();
    };

    const duplicateSelection = () => {
      if (readOnly || !selectedIds.size || elements.length >= MAX_ELEMENTS) return;
      pushUndo();
      const clones = [];
      const newIds = new Set();
      for (const el of elements) {
        if (!selectedIds.has(el.id)) continue;
        const c = JSON.parse(JSON.stringify(el));
        c.id = nextElId([...elements, ...clones]);
        delete c.from;
        delete c.to;
        if (c.pts) c.pts = c.pts.map(([x, y]) => [r1(x + 20), r1(y + 20)]);
        else {
          c.x = r1((c.x || 0) + 20);
          c.y = r1((c.y || 0) + 20);
          if (c.x2 != null) { c.x2 = r1(c.x2 + 20); c.y2 = r1(c.y2 + 20); }
        }
        clones.push(c);
        newIds.add(c.id);
      }
      elements.push(...clones);
      selectedIds = newIds;
      commitScene();
      draw();
    };

    const applyStyleToSelection = (mutator) => {
      if (readOnly || !selectedIds.size) return;
      pushUndo();
      for (const el of elements) {
        if (selectedIds.has(el.id)) mutator(el);
      }
      commitScene({ coalesce: true });
      draw();
    };

    const createKeyboardElement = (kind) => {
      if (readOnly || !stageEl) return null;
      if (elements.length >= MAX_ELEMENTS) { ctx.toast?.(`Max ${MAX_ELEMENTS} elements reached`); return null; }
      const rect = stageEl.getBoundingClientRect();
      const z = state.view.zoom || 1;
      const cx = r1(((rect.width || 480) / 2 - state.view.x) / z);
      const cy = r1(((rect.height || 320) / 2 - state.view.y) / z);
      const off = (elements.length % 5) * 24;
      const id = nextElId(elements);
      let el = null;
      if (kind === 'sticky') {
        el = { id, t: 'sticky', x: r1(cx - 80 + off), y: r1(cy - 55 + off), w: 160, h: 110, c: color === 'ink' ? 'amber' : color, text: 'Sticky note' };
      } else if (kind === 'text') {
        el = { id, t: 'text', x: r1(cx - 70 + off), y: r1(cy - 18 + off), w: 140, h: 36, c: color, fs: 15, text: 'Text' };
      } else if (kind === 'rect' || kind === 'ellipse') {
        el = { id, t: kind, x: r1(cx - 60 + off), y: r1(cy - 40 + off), w: 120, h: 80, c: color, sw: strokeWidth, fill: fillOn };
      } else if (kind === 'line' || kind === 'arrow') {
        const boxes = elements.filter((x) => isBoxShape(x));
        const selBox = boxes.find((x) => selectedIds.has(x.id));
        const otherBox = selBox ? boxes.find((x) => x.id !== selBox.id) : (boxes.length >= 2 ? boxes[boxes.length - 1] : null);
        const firstBox = selBox || (boxes.length >= 2 ? boxes[boxes.length - 2] : null);
        if (firstBox && otherBox) {
          const b1 = getElementBounds(firstBox);
          const b2 = getElementBounds(otherBox);
          el = {
            id, t: kind, c: color, sw: strokeWidth,
            x: r1(b1.x + b1.w), y: r1(b1.y + b1.h / 2),
            x2: r1(b2.x), y2: r1(b2.y + b2.h / 2),
            from: { id: firstBox.id, a: 'r' }, to: { id: otherBox.id, a: 'l' },
          };
        } else {
          el = { id, t: kind, x: r1(cx - 70 + off), y: r1(cy + off), x2: r1(cx + 70 + off), y2: r1(cy + off), c: color, sw: strokeWidth };
        }
      } else {
        const strokeT = kind === 'hi' ? 'hi' : 'pen';
        el = { id, t: strokeT, c: strokeT === 'hi' && color === 'ink' ? 'amber' : color, sw: strokeWidth, pts: [[r1(cx - 50 + off), r1(cy + off)], [r1(cx + 50 + off), r1(cy + off)]] };
      }
      pushUndo();
      elements.push(el);
      selectedIds = new Set([el.id]);
      commitScene();
      syncToolbarStates();
      draw();
      announce(`Added ${describeElement(el, new Map(elements.map((x) => [x.id, x])))}`);
      return el;
    };

    const cycleSelection = (dir = 1) => {
      if (!elements.length) { announce('Whiteboard is empty'); return; }
      const curId = selectedIds.size === 1 ? [...selectedIds][0] : '';
      const curIdx = curId ? elements.findIndex((x) => x.id === curId) : -1;
      const nextIdx = curIdx < 0
        ? (dir > 0 ? 0 : elements.length - 1)
        : (curIdx + dir + elements.length) % elements.length;
      const nextEl = elements[nextIdx];
      selectedIds = new Set([nextEl.id]);
      draw();
      announce(`Selected ${describeElement(nextEl, new Map(elements.map((x) => [x.id, x])))} (${nextIdx + 1} of ${elements.length})`);
    };

    const nudgeSelection = (dx, dy) => {
      if (readOnly || !selectedIds.size) return;
      const byId = new Map(elements.map((x) => [x.id, x]));
      pushUndo();
      for (const el of elements) {
        if (!selectedIds.has(el.id)) continue;
        if (el.pts) {
          el.pts = el.pts.map(([px, py]) => [r1(px + dx), r1(py + dy)]);
        } else if (isConnector(el)) {
          const ep = resolveConnectorEndpoints(el, byId);
          if (!el.from || !selectedIds.has(el.from.id)) { delete el.from; el.x = r1(ep.x1 + dx); el.y = r1(ep.y1 + dy); }
          if (!el.to || !selectedIds.has(el.to.id)) { delete el.to; el.x2 = r1(ep.x2 + dx); el.y2 = r1(ep.y2 + dy); }
        } else {
          el.x = r1((el.x || 0) + dx);
          el.y = r1((el.y || 0) + dy);
        }
      }
      commitScene({ coalesce: true });
      draw();
      const firstSel = elements.find((x) => selectedIds.has(x.id));
      if (firstSel) announce(`Moved ${describeElement(firstSel, byId)}`);
    };

    const setTool = (nextTool) => {
      tool = readOnly ? 'pan' : nextTool;
      if (stageEl) stageEl.dataset.tool = tool;
      showAnchors = !readOnly && state.snap && (tool === 'line' || tool === 'arrow');
      snapTarget = null;
      syncToolbarStates();
      draw();
    };

    const syncToolbarStates = () => {
      for (const b of wrap.querySelectorAll('[data-wb-tool]')) {
        const on = b.dataset.wbTool === tool;
        b.classList.toggle('is-active', on);
        b.setAttribute('aria-pressed', String(on));
      }
      for (const b of wrap.querySelectorAll('[data-wb-color]')) {
        const on = b.dataset.wbColor === color;
        b.classList.toggle('is-active', on);
        b.setAttribute('aria-pressed', String(on));
      }
      for (const b of wrap.querySelectorAll('[data-wb-sw]')) {
        const on = Number(b.dataset.wbSw) === strokeWidth;
        b.classList.toggle('is-active', on);
        b.setAttribute('aria-pressed', String(on));
      }
      const fillBtn = wrap.querySelector('[data-wb-toggle="fill"]');
      if (fillBtn) { fillBtn.classList.toggle('is-active', fillOn); fillBtn.setAttribute('aria-pressed', String(fillOn)); }
      const snapBtn = wrap.querySelector('[data-wb-toggle="snap"]');
      if (snapBtn) { snapBtn.classList.toggle('is-active', !!state.snap); snapBtn.setAttribute('aria-pressed', String(!!state.snap)); }
      const gridBtn = wrap.querySelector('[data-wb-toggle="grid"]');
      if (gridBtn) { gridBtn.classList.toggle('is-active', !!state.grid); gridBtn.setAttribute('aria-pressed', String(!!state.grid)); }
      const undoBtn = wrap.querySelector('[data-wb-action="undo"]');
      if (undoBtn) undoBtn.disabled = !undoStack.length;
      const redoBtn = wrap.querySelector('[data-wb-action="redo"]');
      if (redoBtn) redoBtn.disabled = !redoStack.length;
      if (expandBtnEl) expandBtnEl.textContent = expanded ? 'Done' : 'Expand';
    };

    const onStagePointerDown = (e) => {
      if (e.target !== canvasEl) return;
      if (e.button !== 0 && e.button !== 1) return;
      e.preventDefault();
      e.stopPropagation();
      closeTextEditor(true);
      stageEl.focus({ preventScroll: true });

      const activeTool = (e.button === 1 || spacePan || readOnly) ? 'pan' : tool;
      if (spacePan) spacePanned = true;
      const startW = clientToWorld(e.clientX, e.clientY);

      if (activeTool === 'pan') {
        const x0 = e.clientX, y0 = e.clientY, vx0 = state.view.x, vy0 = state.view.y;
        stageEl.classList.add('is-panning');
        const onMove = (ev) => {
          state.view.x = Math.round(vx0 + (ev.clientX - x0));
          state.view.y = Math.round(vy0 + (ev.clientY - y0));
          draw();
        };
        const finish = () => {
          stageEl?.classList.remove('is-panning');
          document.removeEventListener('pointermove', onMove);
          document.removeEventListener('pointerup', finish);
          document.removeEventListener('pointercancel', finish);
          window.removeEventListener('blur', finish);
          activeCleanup = null;
        };
        activeCleanup = finish;
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', finish);
        document.addEventListener('pointercancel', finish);
        window.addEventListener('blur', finish);
        return;
      }

      if (activeTool === 'text') {
        if (elements.length >= MAX_ELEMENTS) { ctx.toast?.(`Max ${MAX_ELEMENTS} elements reached`); return; }
        const newText = { id: nextElId(elements), t: 'text', x: r1(startW.x), y: r1(startW.y), w: 180, h: 36, c: color, fs: 15, text: '' };
        openTextEditor(newText, true);
        return;
      }

      if (activeTool === 'sticky') {
        if (elements.length >= MAX_ELEMENTS) { ctx.toast?.(`Max ${MAX_ELEMENTS} elements reached`); return; }
        const sticky = { id: nextElId(elements), t: 'sticky', x: r1(startW.x - 80), y: r1(startW.y - 55), w: 160, h: 110, c: color === 'ink' ? 'amber' : color, text: '' };
        openTextEditor(sticky, true);
        return;
      }

      if (activeTool === 'eraser') {
        let erased = false;
        const eraseAt = (wx, wy) => {
          const hit = hitTestElement(elements, wx, wy, 10 / (state.view.zoom || 1));
          if (!hit) return;
          if (!erased) { erased = true; pushUndo(); }
          elements = elements.filter((x) => x.id !== hit.id);
          selectedIds.delete(hit.id);
          for (const el of elements) {
            if (el.from?.id === hit.id) delete el.from;
            if (el.to?.id === hit.id) delete el.to;
          }
          draw();
        };
        eraseAt(startW.x, startW.y);
        const onMove = (ev) => { const w = clientToWorld(ev.clientX, ev.clientY); eraseAt(w.x, w.y); };
        const finish = () => {
          document.removeEventListener('pointermove', onMove);
          document.removeEventListener('pointerup', finish);
          document.removeEventListener('pointercancel', finish);
          window.removeEventListener('blur', finish);
          activeCleanup = null;
          if (erased) commitScene();
        };
        activeCleanup = finish;
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', finish);
        document.addEventListener('pointercancel', finish);
        window.addEventListener('blur', finish);
        return;
      }

      if (activeTool === 'pen' || activeTool === 'hi') {
        if (elements.length >= MAX_ELEMENTS) { ctx.toast?.(`Max ${MAX_ELEMENTS} elements reached`); return; }
        const pts = [[r1(startW.x), r1(startW.y)]];
        draft = { id: nextElId(elements), t: activeTool, c: activeTool === 'hi' && color === 'ink' ? 'amber' : color, sw: strokeWidth, pts };
        draw();
        const onMove = (ev) => {
          const w = clientToWorld(ev.clientX, ev.clientY);
          const last = pts[pts.length - 1];
          if (Math.hypot(w.x - last[0], w.y - last[1]) >= 2) {
            pts.push([r1(w.x), r1(w.y)]);
            draw();
          }
        };
        const finish = () => {
          document.removeEventListener('pointermove', onMove);
          document.removeEventListener('pointerup', finish);
          document.removeEventListener('pointercancel', finish);
          window.removeEventListener('blur', finish);
          activeCleanup = null;
          if (draft) {
            draft.pts = simplifyPoints(draft.pts, activeTool === 'hi' ? 2.2 : 1.4);
            pushUndo();
            elements.push(draft);
            draft = null;
            commitScene();
            draw();
          }
        };
        activeCleanup = finish;
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', finish);
        document.addEventListener('pointercancel', finish);
        window.addEventListener('blur', finish);
        return;
      }

      if (activeTool === 'rect' || activeTool === 'ellipse' || activeTool === 'line' || activeTool === 'arrow') {
        if (elements.length >= MAX_ELEMENTS) { ctx.toast?.(`Max ${MAX_ELEMENTS} elements reached`); return; }
        const isConn = activeTool === 'line' || activeTool === 'arrow';
        let sx = r1(startW.x), sy = r1(startW.y), fromBind = null;
        if (isConn && state.snap) {
          showAnchors = true;
          const snap = findSnapAnchor(elements, startW.x, startW.y, SNAP_RADIUS / (state.view.zoom || 1));
          if (snap) { sx = r1(snap.x); sy = r1(snap.y); fromBind = { id: snap.id, a: snap.a }; snapTarget = snap; }
        }
        draft = isConn
          ? { id: nextElId(elements), t: activeTool, x: sx, y: sy, x2: sx, y2: sy, c: color, sw: strokeWidth, ...(fromBind ? { from: fromBind } : {}) }
          : { id: nextElId(elements), t: activeTool, x: sx, y: sy, w: 0, h: 0, c: color, sw: strokeWidth, fill: fillOn };
        draw();

        const onMove = (ev) => {
          const w = clientToWorld(ev.clientX, ev.clientY);
          if (isConn) {
            let ex = w.x, ey = w.y;
            let toBind = null;
            if (state.snap) {
              const snap = findSnapAnchor(elements, w.x, w.y, SNAP_RADIUS / (state.view.zoom || 1));
              snapTarget = snap;
              if (snap) { ex = snap.x; ey = snap.y; toBind = { id: snap.id, a: snap.a }; }
            }
            if (!toBind && ev.shiftKey) {
              const ang = Math.round(Math.atan2(ey - sy, ex - sx) / (Math.PI / 4)) * (Math.PI / 4);
              const d = Math.hypot(ex - sx, ey - sy);
              ex = sx + Math.cos(ang) * d;
              ey = sy + Math.sin(ang) * d;
            }
            draft.x2 = r1(ex);
            draft.y2 = r1(ey);
            if (toBind) draft.to = toBind;
            else delete draft.to;
          } else {
            let dw = w.x - sx, dh = w.y - sy;
            if (ev.shiftKey) {
              const s = Math.max(Math.abs(dw), Math.abs(dh));
              dw = Math.sign(dw || 1) * s;
              dh = Math.sign(dh || 1) * s;
            }
            draft.x = r1(dw < 0 ? sx + dw : sx);
            draft.y = r1(dh < 0 ? sy + dh : sy);
            draft.w = r1(Math.abs(dw));
            draft.h = r1(Math.abs(dh));
          }
          draw();
        };
        const finish = () => {
          document.removeEventListener('pointermove', onMove);
          document.removeEventListener('pointerup', finish);
          document.removeEventListener('pointercancel', finish);
          window.removeEventListener('blur', finish);
          activeCleanup = null;
          snapTarget = null;
          showAnchors = state.snap && (tool === 'line' || tool === 'arrow');
          if (draft) {
            const valid = isConn ? Math.hypot(draft.x2 - draft.x, draft.y2 - draft.y) >= 6 : (draft.w >= 8 && draft.h >= 8);
            if (valid) {
              pushUndo();
              elements.push(draft);
              selectedIds = new Set([draft.id]);
              commitScene();
            }
            draft = null;
          }
          draw();
        };
        activeCleanup = finish;
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', finish);
        document.addEventListener('pointercancel', finish);
        window.addEventListener('blur', finish);
        return;
      }

      // Select / Move / Resize / Marquee
      const byId = new Map(elements.map((el) => [el.id, el]));
      if (selectedIds.size === 1) {
        const selEl = byId.get([...selectedIds][0]);
        const handle = selEl && hitTestHandle(selEl, startW.x, startW.y, state.view.zoom, byId);
        if (handle) {
          pushUndo();
          const orig = JSON.parse(JSON.stringify(selEl));
          const isConn = isConnector(selEl);
          if (isConn && state.snap) showAnchors = true;
          const onMove = (ev) => {
            const w = clientToWorld(ev.clientX, ev.clientY);
            if (isConn) {
              let x = w.x, y = w.y, bind = null;
              if (state.snap) {
                const snap = findSnapAnchor(elements, w.x, w.y, SNAP_RADIUS / (state.view.zoom || 1), selEl.id);
                snapTarget = snap;
                if (snap) { x = snap.x; y = snap.y; bind = { id: snap.id, a: snap.a }; }
              }
              if (handle === 'p1') {
                selEl.x = r1(x); selEl.y = r1(y);
                if (bind) selEl.from = bind; else delete selEl.from;
              } else {
                selEl.x2 = r1(x); selEl.y2 = r1(y);
                if (bind) selEl.to = bind; else delete selEl.to;
              }
            } else {
              let x1 = orig.x, y1 = orig.y, x2 = orig.x + orig.w, y2 = orig.y + orig.h;
              if (handle.includes('w')) x1 = w.x;
              if (handle.includes('e')) x2 = w.x;
              if (handle.includes('n')) y1 = w.y;
              if (handle.includes('s')) y2 = w.y;
              selEl.x = r1(Math.min(x1, x2));
              selEl.y = r1(Math.min(y1, y2));
              selEl.w = r1(Math.max(20, Math.abs(x2 - x1)));
              selEl.h = r1(Math.max(20, Math.abs(y2 - y1)));
            }
            draw();
          };
          const finish = () => {
            document.removeEventListener('pointermove', onMove);
            document.removeEventListener('pointerup', finish);
            document.removeEventListener('pointercancel', finish);
            window.removeEventListener('blur', finish);
            activeCleanup = null;
            showAnchors = false;
            snapTarget = null;
            commitScene({ coalesce: true });
            draw();
          };
          activeCleanup = finish;
          document.addEventListener('pointermove', onMove);
          document.addEventListener('pointerup', finish);
          document.addEventListener('pointercancel', finish);
          window.addEventListener('blur', finish);
          return;
        }
      }

      const hit = hitTestElement(elements, startW.x, startW.y, 8 / (state.view.zoom || 1));
      if (hit) {
        if (e.shiftKey) {
          if (selectedIds.has(hit.id)) selectedIds.delete(hit.id);
          else selectedIds.add(hit.id);
        } else if (!selectedIds.has(hit.id)) {
          selectedIds = new Set([hit.id]);
        }
        draw();

        const snapshot = new Map();
        for (const el of elements) if (selectedIds.has(el.id)) snapshot.set(el.id, JSON.parse(JSON.stringify(el)));
        let moved = false;
        const onMove = (ev) => {
          const w = clientToWorld(ev.clientX, ev.clientY);
          const dx = w.x - startW.x, dy = w.y - startW.y;
          if (!moved && Math.hypot(dx, dy) < 3) return;
          if (!moved) { moved = true; pushUndo(); }
          for (const el of elements) {
            const orig = snapshot.get(el.id);
            if (!orig) continue;
            if (orig.pts) {
              el.pts = orig.pts.map(([px, py]) => [r1(px + dx), r1(py + dy)]);
            } else if (isConnector(orig)) {
              const ep = resolveConnectorEndpoints(orig, byId);
              if (!orig.from || !selectedIds.has(orig.from.id)) {
                if (orig.from) delete el.from;
                el.x = r1(ep.x1 + dx); el.y = r1(ep.y1 + dy);
              }
              if (!orig.to || !selectedIds.has(orig.to.id)) {
                if (orig.to) delete el.to;
                el.x2 = r1(ep.x2 + dx); el.y2 = r1(ep.y2 + dy);
              }
            } else {
              el.x = r1(orig.x + dx);
              el.y = r1(orig.y + dy);
            }
          }
          draw();
        };
        const finish = () => {
          document.removeEventListener('pointermove', onMove);
          document.removeEventListener('pointerup', finish);
          document.removeEventListener('pointercancel', finish);
          window.removeEventListener('blur', finish);
          activeCleanup = null;
          if (moved) commitScene({ coalesce: true });
        };
        activeCleanup = finish;
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', finish);
        document.addEventListener('pointercancel', finish);
        window.addEventListener('blur', finish);
        return;
      }

      // Empty background -> marquee select
      selectedIds.clear();
      marquee = { x1: startW.x, y1: startW.y, x2: startW.x, y2: startW.y };
      draw();
      const onMove = (ev) => {
        const w = clientToWorld(ev.clientX, ev.clientY);
        marquee.x2 = w.x;
        marquee.y2 = w.y;
        const mx1 = Math.min(marquee.x1, marquee.x2), mx2 = Math.max(marquee.x1, marquee.x2);
        const my1 = Math.min(marquee.y1, marquee.y2), my2 = Math.max(marquee.y1, marquee.y2);
        selectedIds = new Set();
        for (const el of elements) {
          const b = getElementBounds(el, byId);
          if (b.x + b.w >= mx1 && b.x <= mx2 && b.y + b.h >= my1 && b.y <= my2) selectedIds.add(el.id);
        }
        draw();
      };
      const finish = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        window.removeEventListener('blur', finish);
        activeCleanup = null;
        marquee = null;
        draw();
      };
      activeCleanup = finish;
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
      window.addEventListener('blur', finish);
    };

    const onStageDblClick = (e) => {
      if (readOnly || e.target !== canvasEl) return;
      const w = clientToWorld(e.clientX, e.clientY);
      const hit = hitTestElement(elements, w.x, w.y, 8 / (state.view.zoom || 1));
      if (hit && (isBoxShape(hit) || hit.t === 'text')) {
        openTextEditor(hit, false);
      }
    };

    const detachExpandTrap = () => {
      if (expandKeyHandler) {
        document.removeEventListener('keydown', expandKeyHandler, true);
        expandKeyHandler = null;
      }
    };

    const toggleExpand = () => {
      expanded = !expanded;
      wrap.classList.toggle('is-expanded', expanded);
      syncToolbarStates();
      detachExpandTrap();
      if (expanded) {
        preExpandFocus = document.activeElement;
        expandKeyHandler = (e) => {
          if (!expanded) return;
          if (e.key === 'Escape') {
            e.preventDefault();
            e.stopPropagation();
            if (textEditEl) closeTextEditor(false);
            else toggleExpand();
            return;
          }
          if (e.key !== 'Tab') return;
          const focusables = [...wrap.querySelectorAll('a[href],button:not([disabled]),input:not([disabled]),textarea:not([disabled]),select:not([disabled]),[tabindex]:not([tabindex="-1"])')]
            .filter((n) => !n.hidden && n.getClientRects().length > 0);
          if (!focusables.length) return;
          const first = focusables[0], last = focusables[focusables.length - 1];
          if (e.shiftKey ? (document.activeElement === first || !wrap.contains(document.activeElement)) : (document.activeElement === last || !wrap.contains(document.activeElement))) {
            e.preventDefault();
            (e.shiftKey ? last : first).focus();
          }
        };
        document.addEventListener('keydown', expandKeyHandler, true);
        if (!wrap.contains(document.activeElement)) (expandBtnEl || stageEl)?.focus();
      } else {
        const ret = preExpandFocus && preExpandFocus.isConnected && !wrap.contains(preExpandFocus) ? preExpandFocus : expandBtnEl;
        preExpandFocus = null;
        ret?.focus?.();
      }
      requestAnimationFrame(draw);
    };

    const downloadPNG = async () => {
      try {
        const filename = 'whiteboard.png';
        const blob = await exportWhiteboardPNG(elements, palette(), state.grid);
        let copied = false;
        if (typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
          try {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
            copied = true;
          } catch {}
        }
        if (location.protocol === 'wails:') {
          const curH = sceneHash();
          let fileId = (curH === state.preview_hash && state._preview_file_id) ? state._preview_file_id : '';
          if (!fileId && !readOnly && ctx.files?.upload) {
            const up = await ctx.files.upload(blob, filename);
            if (!destroyed && up?.id) {
              fileId = up.id;
              const next = buildProps({ ...state, _preview_file_id: up.id, preview_hash: curH }, elements);
              state = next;
              ctx.commit(next, {
                searchText: next._search_text,
                markdown: next._markdown,
                previewFileId: next._preview_file_id,
                fileIds: next._file_ids,
                undo: false,
              });
            }
          }
          if (fileId) {
            const a = node('a', { href: ctx.files.url(fileId), download: filename, hidden: true });
            wrap.append(a);
            a.click();
            a.remove();
            if (copied) ctx.toast?.(`Opened ${filename} & copied PNG`);
            return;
          }
          if (copied) { ctx.toast?.('Copied PNG to clipboard'); return; }
          ctx.toast?.('Unable to export PNG');
          return;
        }
        const u = URL.createObjectURL(blob);
        const a = node('a', { href: u, download: filename, hidden: true });
        document.body.append(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(u), 2000);
        ctx.toast?.(copied ? `Downloaded ${filename} & copied PNG` : `Downloaded ${filename}`);
      } catch {
        ctx.toast?.('Unable to export PNG');
      }
    };

    const applyHeight = (h, commitNow = false) => {
      const clamped = clampHeight(h);
      state.height = clamped;
      if (viewportEl && !expanded) viewportEl.style.height = `${clamped}px`;
      if (handleEl) handleEl.setAttribute('aria-valuenow', String(clamped));
      if (commitNow) commitMeta({ height: clamped }, { coalesce: true });
      requestAnimationFrame(draw);
    };

    const startResize = (e) => {
      if (readOnly || expanded || e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      const y0 = e.clientY, pid = e.pointerId, prevTA = handleEl ? handleEl.style.touchAction : '';
      const h0 = viewportEl?.getBoundingClientRect().height || state.height;
      wrap.dataset.resizing = 'true';
      if (handleEl) {
        handleEl.style.touchAction = 'none';
        try { handleEl.setPointerCapture?.(pid); } catch {}
      }
      let latest = clampHeight(h0);
      const onMove = (ev) => {
        if (ev.pointerId !== pid) return;
        latest = clampHeight(h0 + (ev.clientY - y0));
        applyHeight(latest, false);
      };
      const finish = (ev) => {
        if (ev && ev.pointerId != null && ev.pointerId !== pid) return;
        delete wrap.dataset.resizing;
        if (handleEl) {
          handleEl.style.touchAction = prevTA;
          try { handleEl.releasePointerCapture?.(pid); } catch {}
        }
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        window.removeEventListener('blur', finish);
        activeCleanup = null;
        if (ev?.type === 'pointercancel') applyHeight(h0, false);
        else applyHeight(latest, true);
      };
      activeCleanup = finish;
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
      window.addEventListener('blur', finish);
    };

    const render = () => {
      if (resizeObs) { resizeObs.disconnect(); resizeObs = null; }
      closeTextEditor(false);
      headEl = styleBarEl = stageEl = canvasEl = viewportEl = handleEl = captionEl = zoomLabelEl = primaryFocusEl = expandBtnEl = kbdHintEl = summaryEl = liveEl = null;

      const toolGroup = !readOnly ? node('div', { className: 'wb-tool-group', role: 'toolbar', 'aria-label': 'Whiteboard tools' },
        ...TOOLS.map(([id, lbl, key]) => node('button', {
          type: 'button',
          className: `btn btn-ghost btn-xs${tool === id ? ' is-active' : ''}`,
          dataset: { wbTool: id },
          title: `${lbl} (${key})`,
          'aria-pressed': String(tool === id),
          onClick: () => setTool(id),
        }, lbl))
      ) : node('span', 'wb-ro-label', 'Whiteboard (Read-only)');

      zoomLabelEl = node('span', 'wb-zoom-pct', `${Math.round((state.view.zoom || 1) * 100)}%`);
      const zoomGroup = node('div', 'wb-zoom-group',
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Zoom out', onClick: () => setZoom((state.view.zoom || 1) - 0.15) }, '−'),
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Fit whiteboard', onClick: fitView }, 'Fit'),
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Zoom in', onClick: () => setZoom((state.view.zoom || 1) + 0.15) }, '+'),
        zoomLabelEl
      );

      expandBtnEl = node('button', { type: 'button', className: 'btn btn-ghost btn-xs', dataset: { wbAction: 'expand' }, onClick: toggleExpand }, expanded ? 'Done' : 'Expand');
      const pngBtn = node('button', { type: 'button', className: 'btn btn-ghost btn-xs', dataset: { wbAction: 'png' }, onClick: downloadPNG }, 'PNG');
      primaryFocusEl = expandBtnEl;

      headEl = node('div', 'wb-head',
        node('div', 'wb-meta', node('span', { className: 'wb-badge', 'aria-hidden': 'true' }, 'WB'), toolGroup),
        node('div', 'wb-actions', zoomGroup, expandBtnEl, pngBtn)
      );

      if (!readOnly) {
        const swatches = node('div', { className: 'wb-swatches', role: 'group', 'aria-label': 'Color palette' },
          ...COLOR_KEYS.map((c) => node('button', {
            type: 'button',
            className: `wb-swatch c-${c}${color === c ? ' is-active' : ''}`,
            dataset: { wbColor: c },
            title: `Color: ${c}`,
            'aria-label': `Color ${c}`,
            'aria-pressed': String(color === c),
            onClick: () => {
              color = c;
              syncToolbarStates();
              if (selectedIds.size) applyStyleToSelection((el) => { el.c = c; });
            },
          }))
        );

        const widths = node('div', { className: 'wb-widths', role: 'group', 'aria-label': 'Stroke width' },
          ...STROKE_PRESETS.map(([lbl, px]) => node('button', {
            type: 'button',
            className: `btn btn-ghost btn-xs${strokeWidth === px ? ' is-active' : ''}`,
            dataset: { wbSw: String(px) },
            title: `Stroke size ${lbl} (${px}px)`,
            'aria-pressed': String(strokeWidth === px),
            onClick: () => {
              strokeWidth = px;
              syncToolbarStates();
              if (selectedIds.size) applyStyleToSelection((el) => { el.sw = px; });
            },
          }, lbl))
        );

        const toggles = node('div', 'wb-toggles',
          node('button', {
            type: 'button', className: `btn btn-ghost btn-xs${fillOn ? ' is-active' : ''}`,
            dataset: { wbToggle: 'fill' }, 'aria-pressed': String(fillOn),
            title: 'Toggle shape fill tint',
            onClick: () => {
              fillOn = !fillOn;
              syncToolbarStates();
              if (selectedIds.size) applyStyleToSelection((el) => { if (el.t === 'rect' || el.t === 'ellipse') el.fill = fillOn; });
            },
          }, 'Fill'),
          node('button', {
            type: 'button', className: `btn btn-ghost btn-xs${state.snap ? ' is-active' : ''}`,
            dataset: { wbToggle: 'snap' }, 'aria-pressed': String(!!state.snap),
            title: 'Toggle connector snapping to shape anchors',
            onClick: () => {
              state.snap = !state.snap;
              showAnchors = state.snap && (tool === 'line' || tool === 'arrow');
              commitMeta({ snap: state.snap }, { undo: false });
              syncToolbarStates();
              draw();
            },
          }, 'Snap'),
          node('button', {
            type: 'button', className: `btn btn-ghost btn-xs${state.grid ? ' is-active' : ''}`,
            dataset: { wbToggle: 'grid' }, 'aria-pressed': String(!!state.grid),
            title: 'Toggle background dot grid',
            onClick: () => {
              state.grid = !state.grid;
              commitMeta({ grid: state.grid }, { undo: false });
              syncToolbarStates();
              draw();
            },
          }, 'Grid')
        );

        const history = node('div', 'wb-history',
          node('button', { type: 'button', className: 'btn btn-ghost btn-xs', dataset: { wbAction: 'undo' }, disabled: !undoStack.length, onClick: doUndo }, 'Undo'),
          node('button', { type: 'button', className: 'btn btn-ghost btn-xs', dataset: { wbAction: 'redo' }, disabled: !redoStack.length, onClick: doRedo }, 'Redo'),
          node('button', {
            type: 'button', className: 'btn btn-ghost btn-xs', dataset: { wbAction: 'clear' },
            onClick: () => {
              if (!elements.length) return;
              pushUndo();
              elements = [];
              selectedIds.clear();
              commitScene();
              draw();
            },
          }, 'Clear')
        );

        styleBarEl = node('div', 'wb-stylebar', swatches, widths, toggles, history);
      }

      kbdHintEl = node('p', { id: `${a11yId}-hint`, className: 'sr-only wb-kbd-hint' }, readOnly
        ? 'Whiteboard navigation: press brackets [ or ] to cycle items, Arrow keys to pan, plus or minus to zoom, 0 to fit.'
        : 'Whiteboard shortcuts: press N or S for sticky note, R for rectangle, O for oval, T for text, C or A for connector, Enter to add with current tool. Press [ or ] to cycle items, Arrow keys to move selected item (Shift+Arrow for larger step), Enter or F2 to edit text, Delete to remove, Escape to deselect.');
      summaryEl = node('div', { id: `${a11yId}-summary`, className: 'sr-only wb-a11y-summary', role: 'region', 'aria-label': 'Whiteboard content summary' });
      liveEl = node('div', { className: 'sr-only wb-live', 'aria-live': 'polite', 'aria-atomic': 'true' });

      canvasEl = node('canvas', { className: 'wb-canvas', role: 'img', 'aria-label': buildCanvasAriaLabel() });
      stageEl = node('div', {
        className: 'wb-stage',
        role: readOnly ? 'region' : 'application',
        'aria-roledescription': 'interactive whiteboard',
        tabindex: '0',
        dataset: { tool },
        'aria-label': state.caption ? `Whiteboard: ${state.caption}` : 'Whiteboard canvas',
        'aria-describedby': `${a11yId}-hint ${a11yId}-summary`,
        onPointerdown: onStagePointerDown,
        onDblclick: onStageDblClick,
        onPointermove: (e) => {
          if (readOnly || draft || activeCleanup) return;
          if (state.snap && (tool === 'line' || tool === 'arrow')) {
            const w = clientToWorld(e.clientX, e.clientY);
            const next = findSnapAnchor(elements, w.x, w.y, SNAP_RADIUS / (state.view.zoom || 1));
            if ((next?.id || '') !== (snapTarget?.id || '') || (next?.a || '') !== (snapTarget?.a || '')) {
              snapTarget = next;
              draw();
            }
          }
        },
        onWheel: (e) => {
          if (!e.ctrlKey && !e.metaKey) return;
          e.preventDefault();
          const factor = e.deltaY < 0 ? 1.12 : 0.89;
          setZoom((state.view.zoom || 1) * factor, { x: e.clientX, y: e.clientY });
        },
        onKeydown: (e) => {
          if (e.target !== stageEl) return;
          if (e.key === ' ') {
            e.preventDefault();
            spacePan = true;
            spacePanned = false;
            stageEl.classList.add('is-panning');
            return;
          }
          if (e.key === 'Escape') {
            if (expanded) { e.preventDefault(); toggleExpand(); }
            else if (selectedIds.size) { e.preventDefault(); selectedIds.clear(); draw(); announce('Selection cleared'); }
            else ctx.exit('down');
            return;
          }
          if (!e.metaKey && !e.ctrlKey && !e.altKey) {
            if (e.key === '[' || e.key === ']') {
              e.preventDefault();
              cycleSelection(e.key === ']' ? 1 : -1);
              return;
            }
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'ArrowUp' || e.key === 'ArrowDown') {
              e.preventDefault();
              const step = e.shiftKey ? 40 : 12;
              const dx = e.key === 'ArrowLeft' ? -step : (e.key === 'ArrowRight' ? step : 0);
              const dy = e.key === 'ArrowUp' ? -step : (e.key === 'ArrowDown' ? step : 0);
              if (!readOnly && selectedIds.size) nudgeSelection(dx, dy);
              else {
                state.view.x = Math.round((state.view.x || 0) - dx * 2);
                state.view.y = Math.round((state.view.y || 0) - dy * 2);
                draw();
              }
              return;
            }
            if (e.key === '+' || e.key === '=') { e.preventDefault(); setZoom((state.view.zoom || 1) + 0.15); return; }
            if (e.key === '-') { e.preventDefault(); setZoom((state.view.zoom || 1) - 0.15); return; }
            if (e.key === '0') { e.preventDefault(); fitView(); return; }
          }
          if (readOnly) return;
          if ((e.key === 'Delete' || e.key === 'Backspace') && selectedIds.size) {
            e.preventDefault();
            deleteSelection();
            announce('Deleted selection');
            return;
          }
          if (e.key === 'F2' || e.key === 'Enter') {
            if (selectedIds.size === 1) {
              const selEl = elements.find((x) => selectedIds.has(x.id));
              if (selEl && (isBoxShape(selEl) || selEl.t === 'text')) {
                e.preventDefault();
                openTextEditor(selEl, false);
                return;
              }
            }
            if (e.key === 'Enter') {
              e.preventDefault();
              const createTool = ['sticky', 'rect', 'ellipse', 'text', 'line', 'arrow', 'pen', 'hi'].includes(tool) ? tool : 'sticky';
              createKeyboardElement(createTool);
              return;
            }
          }
          if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'z') { e.preventDefault(); if (e.shiftKey) doRedo(); else doUndo(); return; }
          if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'd' && selectedIds.size) { e.preventDefault(); duplicateSelection(); return; }
          if (!e.metaKey && !e.ctrlKey && !e.altKey) {
            const k = e.key.toLowerCase();
            const createMap = { n: 'sticky', s: 'sticky', r: 'rect', o: 'ellipse', t: 'text', c: 'arrow', a: 'arrow', l: 'line' };
            if (createMap[k]) {
              e.preventDefault();
              setTool(createMap[k]);
              createKeyboardElement(createMap[k]);
              return;
            }
            const toolMap = { v: 'select', h: 'pan', p: 'pen', m: 'hi', e: 'eraser' };
            if (toolMap[k]) { e.preventDefault(); setTool(toolMap[k]); }
          }
        },
        onKeyup: (e) => {
          if (e.key === ' ') {
            const wasPan = spacePanned;
            spacePan = false;
            spacePanned = false;
            stageEl.classList.remove('is-panning');
            if (!wasPan && !readOnly) {
              const createTool = ['sticky', 'rect', 'ellipse', 'text', 'line', 'arrow', 'pen', 'hi'].includes(tool) ? tool : 'sticky';
              createKeyboardElement(createTool);
            }
          }
        },
      }, canvasEl);

      viewportEl = node('div', 'wb-viewport', stageEl);
      viewportEl.style.height = `${state.height}px`;

      if (!readOnly) {
        handleEl = node('button', {
          type: 'button',
          className: 'wb-resize-handle',
          role: 'separator',
          'aria-orientation': 'horizontal',
          'aria-label': 'Resize whiteboard height',
          'aria-valuemin': String(MIN_HEIGHT),
          'aria-valuemax': String(MAX_HEIGHT),
          'aria-valuenow': String(state.height),
          title: 'Drag to resize height (double-click to reset)',
          dataset: { wbResize: '' },
          onPointerdown: startResize,
          onDblclick: () => applyHeight(DEFAULT_HEIGHT, true),
          onKeydown: (e) => {
            const step = e.shiftKey ? 80 : 24;
            if (e.key === 'ArrowDown') { e.preventDefault(); applyHeight(state.height + step, true); }
            else if (e.key === 'ArrowUp') { e.preventDefault(); applyHeight(state.height - step, true); }
            else if (e.key === 'Home') { e.preventDefault(); applyHeight(DEFAULT_HEIGHT, true); }
            else if (e.key === 'Escape') { e.preventDefault(); ctx.exit('down'); }
          },
        });
      }

      let capWrap = null;
      if (!readOnly) {
        captionEl = node('input', {
          type: 'text',
          className: 'wb-caption-input',
          value: state.caption || '',
          placeholder: 'Add a caption…',
          'aria-label': 'Whiteboard caption',
          onBlur: () => {
            if ((captionEl?.value || '') !== (state.caption || '')) { commitMeta({ caption: captionEl.value || '' }); syncAccessibleSummary(); }
          },
          onKeydown: (e) => {
            e.stopPropagation();
            if (e.key === 'Enter') {
              e.preventDefault();
              if ((captionEl?.value || '') !== (state.caption || '')) { commitMeta({ caption: captionEl.value || '' }); syncAccessibleSummary(); }
              ctx.exit('down');
            } else if (e.key === 'ArrowDown') { e.preventDefault(); ctx.exit('down'); }
            else if (e.key === 'ArrowUp') { e.preventDefault(); (handleEl || stageEl)?.focus(); }
          },
        });
        capWrap = node('div', 'wb-caption-wrap', captionEl);
      } else if (state.caption) {
        capWrap = node('div', 'wb-caption-wrap', node('p', 'wb-caption-text', state.caption));
      }

      const errBanner = sceneError ? node('div', { className: 'form-error wb-error', role: 'alert' },
        node('span', null, sceneError),
        !readOnly ? node('button', { type: 'button', className: 'btn btn-ghost btn-xs', onClick: () => { sceneError = ''; render(); } }, 'Dismiss') : null
      ) : null;

      wrap.replaceChildren(...[errBanner, headEl, styleBarEl, kbdHintEl, viewportEl, summaryEl, liveEl, handleEl, capWrap].filter(Boolean));
      syncAccessibleSummary();
      if (typeof ResizeObserver !== 'undefined') {
        resizeObs = new ResizeObserver(() => draw());
        resizeObs.observe(stageEl);
      }
      requestAnimationFrame(draw);
    };

    const loadOverflowScene = async (fileId) => {
      if (!fileId || !ctx.files?.url) return;
      try {
        const res = await fetch(ctx.files.url(fileId), { credentials: 'same-origin' });
        if (!res.ok) {
          if (!destroyed) { sceneError = 'Unable to load whiteboard scene.'; render(); }
          return;
        }
        if (destroyed) return;
        const parsed = await res.json();
        if (!Array.isArray(parsed)) {
          if (!destroyed) { sceneError = 'Unable to load whiteboard: invalid scene data.'; render(); }
          return;
        }
        if (!destroyed) {
          sceneError = '';
          elements = sanitizeElements(parsed);
          draw();
          if (elements.length && !readOnly && !state._preview_file_id) schedulePreviewUpload(250);
        }
      } catch {
        if (!destroyed && navigator.onLine) { sceneError = 'Unable to load whiteboard scene.'; render(); }
      }
    };

    const flushOnLeave = () => { if (overflowDirty) uploadOverflowScene(true); };
    const onVisHide = () => { if (document.visibilityState === 'hidden') flushOnLeave(); };
    document.addEventListener('visibilitychange', onVisHide);
    window.addEventListener('pagehide', flushOnLeave);

    ctx.el.append(wrap);
    render();
    if (state.scene_file_id) loadOverflowScene(state.scene_file_id);
    if (elements.length && !readOnly && !state._preview_file_id) schedulePreviewUpload(250);

    return {
      update(nextProps, meta) {
        const nextRO = !!meta?.readOnly;
        const nextDark = meta?.dark ?? (meta?.theme === 'dark' || document.documentElement.dataset.themeTone === 'dark' || document.documentElement.dataset.theme === 'dark');
        const prevSceneId = state.scene_file_id;
        sceneError = hasMalformedProps(nextProps) ? 'Unable to load whiteboard: invalid scene data.' : '';
        const incomingInline = Array.isArray(nextProps?.elements) ? sanitizeElements(nextProps.elements) : null;
        const next = buildProps(nextProps, nextProps?.scene_file_id ? elements : (incomingInline || elements));
        const roChanged = nextRO !== readOnly;
        state = next;
        readOnly = nextRO;
        isDark = nextDark;
        if (next.scene_file_id && next.scene_file_id !== prevSceneId) {
          loadOverflowScene(next.scene_file_id);
        } else if (!next.scene_file_id && incomingInline && JSON.stringify(incomingInline) !== JSON.stringify(elements)) {
          elements = JSON.parse(JSON.stringify(incomingInline));
        }
        if (roChanged || sceneError || !viewportEl) {
          tool = readOnly ? 'pan' : (tool || 'pen');
          render();
          if (elements.length && !readOnly && !state._preview_file_id) schedulePreviewUpload(250);
          return;
        }
        applyHeight(state.height, false);
        syncToolbarStates();
        if (captionEl && document.activeElement !== captionEl && captionEl.value !== state.caption) {
          captionEl.value = state.caption;
        }
        draw();
        if (elements.length && !readOnly && !state._preview_file_id) schedulePreviewUpload(250);
      },
      focus(edge) {
        const target = edge === 'end' ? (captionEl || handleEl || primaryFocusEl) : (primaryFocusEl || stageEl || captionEl);
        if (!target) return false;
        target.focus();
        return true;
      },
      destroy() {
        clearTimeout(previewTimer);
        clearTimeout(overflowTimer);
        if (overflowDirty && !readOnly) uploadOverflowScene(true);
        destroyed = true;
        document.removeEventListener('visibilitychange', onVisHide);
        window.removeEventListener('pagehide', flushOnLeave);
        detachExpandTrap();
        closeTextEditor(false);
        if (resizeObs) resizeObs.disconnect();
        if (activeCleanup) activeCleanup();
      },
    };
  },
};
