// Metis Built-in Diagram Block Plugin (ADR-030)
// Drag-and-drop visual diagram editor backed by Mermaid-compatible source under the hood.
import { post as apiPost } from '../../js/api.js';
import { readBootstrap } from '../../js/dom.js';
import {
  STARTER_TEMPLATES,
  extractSearchText,
  getPortPoint,
  hashString,
  layoutDiagram,
  parseMermaid,
  renderLayoutToPNG,
  renderLayoutToSVG,
  routeEdgePath,
  serializeMermaid,
} from './engine.js';

const SVG_NS = 'http://www.w3.org/2000/svg';
const DEFAULT_HEIGHT = 420;
const MIN_HEIGHT = 200;
const MAX_HEIGHT = 1200;
const GRID_STEP = 12;
let diaSeq = 0;

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
const clampHeight = (h) => clamp(Math.round(Number(h) || DEFAULT_HEIGHT), MIN_HEIGHT, MAX_HEIGHT);
const snapVal = (v, on) => (on ? Math.round(v / GRID_STEP) * GRID_STEP : Math.round(v));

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

function svgEl(tag, attrs = null, ...children) {
  const n = document.createElementNS(SVG_NS, tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'textContent') n.textContent = String(v);
      else if (k === 'dataset' && typeof v === 'object') {
        for (const [dk, dv] of Object.entries(v)) if (dv != null) n.dataset[dk] = String(dv);
      } else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, String(v));
    }
  }
  for (const ch of children.flat()) if (ch != null && ch !== false) n.append(ch);
  return n;
}

function cleanPosMap(raw) {
  const out = {};
  if (!raw || typeof raw !== 'object') return out;
  for (const [k, v] of Object.entries(raw)) {
    if (Array.isArray(v) && v.length === 2 && Number.isFinite(Number(v[0])) && Number.isFinite(Number(v[1]))) {
      out[k] = [Math.round(Number(v[0])), Math.round(Number(v[1]))];
    }
  }
  return out;
}

async function capPreviewPNG1x(blob) {
  if (!blob || typeof createImageBitmap !== 'function') return blob;
  try {
    const bmp = await createImageBitmap(blob);
    const w = Math.max(1, Math.round(bmp.width / 2));
    const h = Math.max(1, Math.round(bmp.height / 2));
    const c = document.createElement('canvas');
    c.width = w;
    c.height = h;
    const g = c.getContext('2d');
    if (!g) { bmp.close?.(); return blob; }
    g.drawImage(bmp, 0, 0, w, h);
    bmp.close?.();
    return await new Promise((res) => c.toBlob((b) => res(b || blob), 'image/png'));
  } catch {
    return blob;
  }
}

function makeEnvelope(source, model, caption, previewFileId) {
  const src = String(source || '').trim();
  const cap = String(caption || '').trim();
  const md = src ? '```mermaid\n' + src + '\n```' + (cap ? '\n\n' + cap : '') : cap;
  const search = extractSearchText(model, cap);
  return {
    _schema_version: 1,
    _search_text: search,
    _markdown: md,
    _preview_file_id: previewFileId || '',
    _file_ids: previewFileId ? [previewFileId] : [],
  };
}

function buildProps(raw, parsedModel = null) {
  const source = String(raw?.source || '');
  const height = clampHeight(raw?.height);
  const caption = String(raw?.caption || '');
  const pos = cleanPosMap(raw?.pos);
  const previewFileId = String(raw?._preview_file_id || '').trim();
  const previewHash = String(raw?.preview_hash || '').trim();
  const snap = raw?.snap !== false;
  let model = parsedModel;
  if (!model && source.trim()) {
    const p = parseMermaid(source);
    if (p.ok) model = p.model;
  }
  const kind = model?.kind || String(raw?.kind || 'flowchart');
  return {
    ...makeEnvelope(source, model, caption, previewFileId),
    kind,
    source,
    pos,
    height,
    snap,
    caption,
    preview_hash: previewHash,
  };
}

function readThemePalette() {
  const cs = getComputedStyle(document.documentElement);
  const g = (v, fb) => cs.getPropertyValue(v).trim() || fb;
  return {
    bg: g('--bg-elevated', '#FFFFFF'),
    card: g('--bg-card', '#FCFBF9'),
    sidebar: g('--bg-sidebar', '#F2EFEA'),
    border: g('--border-strong', '#D5CEC3'),
    ink: g('--ink-primary', '#1F1E1C'),
    muted: g('--ink-secondary', '#6B665E'),
    accent: g('--accent', '#C25934'),
    accentTint: g('--accent-tint', '#F6E6DF'),
    noteBg: g('--amber-tint', '#F5ECE0'),
    noteBorder: g('--amber', '#8C6226'),
  };
}

function nextUniqueId(prefix, existing) {
  const used = new Set(existing);
  let i = 1;
  while (used.has(`${prefix}${i}`)) i++;
  return `${prefix}${i}`;
}

const FLOW_SHAPES = [
  ['rect', 'Rect'],
  ['round', 'Round'],
  ['diamond', 'Decision'],
  ['circle', 'Circle'],
  ['stadium', 'Start/End'],
  ['db', 'DB'],
];

const EDGE_STYLES = [
  ['solid', '-->'],
  ['dashed', '-.->'],
  ['thick', '==>'],
  ['line', '---'],
];

const SEQ_STYLES = [
  ['solid', '->>'],
  ['dashed', '-->>'],
  ['open', '->'],
  ['open_dashed', '-->'],
];

export default {
  type: 'diagram',
  schemaVersion: 1,

  defaultProps: () => buildProps({ height: DEFAULT_HEIGHT }),

  async fromPaste(item) {
    if (item?.kind !== 'code_fence' || !item.text) return null;
    const parsed = parseMermaid(item.text);
    if (!parsed.ok) return null;
    return [{
      type: 'diagram',
      depth: 0,
      props: buildProps({ source: item.text.trim(), height: DEFAULT_HEIGHT }, parsed.model),
    }];
  },

  serialize(props) {
    const p = buildProps(props);
    if (!p.source) return { node: null, plain: '' };
    return {
      node: node('pre', null, node('code', null, p.source)),
      plain: p._markdown,
    };
  },

  mount(ctx) {
    let state = buildProps(ctx.props);
    let readOnly = !!ctx.readOnly;
    let destroyed = false;
    let mode = 'visual'; // 'visual' | 'split' | 'code'
    let model = null;
    let parseErr = null;
    let layout = null;
    let selected = null; // { kind: 'node'|'edge'|'actor'|'step', id }
    let zoom = 1;
    let panX = 0;
    let panY = 0;
    let undoStack = [];
    let redoStack = [];
    let codeTimer = null;
    let previewTimer = null;
    let activeCleanup = null;
    let inlineInputEl = null;

    const parseCurrent = (src) => {
      if (!String(src || '').trim()) {
        model = null;
        parseErr = null;
        layout = null;
        return false;
      }
      const res = parseMermaid(src);
      if (res.ok) {
        model = res.model;
        parseErr = null;
        layout = layoutDiagram(model, state.pos);
        return true;
      }
      parseErr = res;
      if (model) layout = layoutDiagram(model, state.pos);
      return false;
    };
    parseCurrent(state.source);

    const wrap = node('div', 'dia-block');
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
    wrap._exportPNG = () => (layout ? renderLayoutToPNG(layout, readThemePalette()) : null);
    const diaA11yId = `dia-${++diaSeq}`;
    let stageEl = null;
    let svgRoot = null;
    let viewportEl = null;
    let codeEl = null;
    let errEl = null;
    let handleEl = null;
    let captionEl = null;
    let paletteEl = null;
    let zoomLabelEl = null;
    let primaryFocusEl = null;
    let bodyEl = null;
    let kbdHintEl = null;
    let summaryEl = null;
    let liveEl = null;

    const announce = (msg) => {
      if (liveEl) liveEl.textContent = msg || '';
    };

    const getSelectableItems = () => {
      if (!model) return [];
      if (model.kind === 'sequence') {
        const items = [];
        for (const a of model.actors || []) {
          items.push({ kind: 'actor', id: a.id, label: `${a.actorType === 'actor' ? 'Actor' : 'Participant'} ${a.label || a.id}` });
        }
        for (const st of model.steps || []) {
          if (st.kind === 'msg') items.push({ kind: 'step', id: st.id, label: `Message ${st.from} to ${st.to}${st.label ? `: ${st.label}` : ''}` });
          else if (st.kind === 'note') items.push({ kind: 'step', id: st.id, label: `Note: ${st.text || ''}` });
        }
        return items;
      }
      const items = [];
      const nodeNames = new Map((model.nodes || []).map((n) => [n.id, n.label || n.id]));
      for (const n of model.nodes || []) {
        items.push({ kind: 'node', id: n.id, label: `Node ${n.label || n.id} (${n.shape || 'rect'})` });
      }
      for (const e of model.edges || []) {
        const f = nodeNames.get(e.from) || e.from;
        const t = nodeNames.get(e.to) || e.to;
        items.push({ kind: 'edge', id: e.id, label: `Connection ${f} to ${t}${e.label ? ` (${e.label})` : ''}` });
      }
      return items;
    };

    const buildDiagramAriaLabel = () => {
      const cap = String(state.caption || '').trim();
      const kind = model?.kind || state.kind || 'diagram';
      if (cap) return cap;
      if (!model) return 'Diagram';
      if (model.kind === 'sequence') {
        return `Sequence diagram with ${(model.actors || []).length} actors and ${(model.steps || []).filter((s) => s.kind === 'msg' || s.kind === 'note').length} steps`;
      }
      return `${kind} diagram with ${(model.nodes || []).length} nodes and ${(model.edges || []).length} connections`;
    };

    const syncAccessibleSummary = () => {
      if (stageEl) {
        stageEl.setAttribute('aria-label', state.caption ? `Diagram: ${state.caption}` : `${model?.kind || state.kind || 'Diagram'} canvas`);
      }
      if (svgRoot) {
        svgRoot.setAttribute('aria-label', buildDiagramAriaLabel());
      }
      if (summaryEl) {
        const items = getSelectableItems();
        const parts = [];
        if (state.caption) parts.push(node('p', null, `Caption: ${state.caption}`));
        parts.push(node('p', null, buildDiagramAriaLabel()));
        if (items.length) {
          parts.push(node('ul', null, ...items.map((it) => {
            const sel = selected?.kind === it.kind && selected.id === it.id;
            return node('li', sel ? { 'aria-current': 'true' } : null, `${it.label}${sel ? ' (selected)' : ''}`);
          })));
        }
        summaryEl.replaceChildren(...parts);
      }
    };

    const snapshotState = () => ({ source: state.source, pos: JSON.parse(JSON.stringify(state.pos || {})) });

    const contentHash = () => hashString(`${state.source}|${JSON.stringify(state.pos || {})}`);
    const previewSig = () => `${contentHash()}|${document.documentElement.dataset.theme || 'light'}`;
    let lastPreviewSig = state._preview_file_id ? previewSig() : '';
    let inFlightPreviewSig = '';

    const schedulePreviewUpload = () => {
      if (readOnly || destroyed || !model || !layout || !ctx.files?.upload) return;
      const curHash = contentHash();
      const curSig = previewSig();
      if (state._preview_file_id && (curHash === state.preview_hash || curSig === lastPreviewSig || curSig === inFlightPreviewSig)) return;
      clearTimeout(previewTimer);
      previewTimer = setTimeout(async () => {
        if (destroyed || readOnly || !model || !layout) return;
        const h = contentHash();
        const sig = previewSig();
        if (state._preview_file_id && (h === state.preview_hash || sig === lastPreviewSig || sig === inFlightPreviewSig)) return;
        inFlightPreviewSig = sig;
        try {
          const rawBlob = await renderLayoutToPNG(layout, readThemePalette());
          const pngBlob = await capPreviewPNG1x(rawBlob);
          if (destroyed || !pngBlob) return;
          const up = await ctx.files.upload(pngBlob, 'diagram-preview.png');
          if (destroyed || !up?.id) return;
          lastPreviewSig = sig;
          const next = buildProps({ ...state, _preview_file_id: up.id, preview_hash: h }, model);
          state = next;
          ctx.commit(next, {
            searchText: next._search_text,
            markdown: next._markdown,
            previewFileId: next._preview_file_id,
            fileIds: next._file_ids,
            undo: false,
          });
        } catch {
          // Best-effort preview upload; never disrupt interactive editing.
        } finally {
          if (inFlightPreviewSig === sig) inFlightPreviewSig = '';
        }
      }, 2500);
    };

    const commitPatch = (patch, opts = {}) => {
      const next = buildProps({ ...state, ...patch }, model);
      state = next;
      ctx.commit(next, {
        searchText: next._search_text,
        markdown: next._markdown,
        previewFileId: next._preview_file_id,
        fileIds: next._file_ids,
        coalesce: !!opts.coalesce,
        undo: opts.undo !== false,
      });
      if (opts.preview !== false) schedulePreviewUpload();
    };

    const pushLocalUndo = () => {
      undoStack.push(snapshotState());
      if (undoStack.length > 40) undoStack.shift();
      redoStack = [];
    };

    const applyModelChange = (mutator, opts = {}) => {
      if (readOnly || !model) return;
      if (opts.recordUndo !== false) pushLocalUndo();
      mutator(model);
      const nextSource = serializeMermaid(model);
      parseCurrent(nextSource);
      commitPatch({ source: nextSource, kind: model.kind, pos: state.pos }, opts);
      syncCodeAndCanvas();
    };

    const doLocalUndo = () => {
      if (readOnly || !undoStack.length) return;
      redoStack.push(snapshotState());
      const prev = undoStack.pop();
      state.pos = prev.pos;
      parseCurrent(prev.source);
      selected = null;
      commitPatch({ source: prev.source, pos: prev.pos, kind: model?.kind || state.kind });
      syncCodeAndCanvas();
    };

    const doLocalRedo = () => {
      if (readOnly || !redoStack.length) return;
      undoStack.push(snapshotState());
      const next = redoStack.pop();
      state.pos = next.pos;
      parseCurrent(next.source);
      selected = null;
      commitPatch({ source: next.source, pos: next.pos, kind: model?.kind || state.kind });
      syncCodeAndCanvas();
    };

    const fitCanvas = () => {
      if (!stageEl || !layout) return;
      const rect = stageEl.getBoundingClientRect();
      const sw = Math.max(240, rect.width - 24);
      const sh = Math.max(160, rect.height - 24);
      const z = clamp(Math.min(sw / layout.width, sh / layout.height, 1.15), 0.35, 1.5);
      zoom = Math.round(z * 100) / 100;
      panX = Math.round((rect.width - layout.width * zoom) / 2 - (layout.minX || 0) * zoom);
      panY = Math.round((rect.height - layout.height * zoom) / 2 - (layout.minY || 0) * zoom);
      applyCameraTransform();
    };

    const applyCameraTransform = () => {
      if (!svgRoot) return;
      const world = svgRoot.querySelector('.dia-world');
      if (world) world.setAttribute('transform', `translate(${Math.round(panX)},${Math.round(panY)}) scale(${zoom})`);
      if (zoomLabelEl) zoomLabelEl.textContent = `${Math.round(zoom * 100)}%`;
    };

    const clientToWorld = (clientX, clientY) => {
      const r = stageEl.getBoundingClientRect();
      return {
        x: (clientX - r.left - panX) / zoom,
        y: (clientY - r.top - panY) / zoom,
      };
    };

    const worldToStage = (wx, wy) => ({
      x: wx * zoom + panX,
      y: wy * zoom + panY,
    });

    const closeInlineEditor = (commit = false) => {
      if (!inlineInputEl) return;
      const el = inlineInputEl;
      inlineInputEl = null;
      const onDone = el._onDone;
      el.remove();
      if (commit && onDone) onDone(el.value);
    };

    const openInlineEditor = (wx, wy, w, initialText, onDone) => {
      if (readOnly || !stageEl) return;
      closeInlineEditor(false);
      const pt = worldToStage(wx, wy);
      const inp = node('input', {
        type: 'text',
        className: 'dia-inline-edit',
        value: initialText || '',
        'aria-label': 'Edit label',
      });
      inp._onDone = onDone;
      const bw = Math.max(110, Math.min(240, (w || 130) * zoom));
      inp.style.left = `${Math.max(8, Math.round(pt.x - bw / 2))}px`;
      inp.style.top = `${Math.max(8, Math.round(pt.y - 15))}px`;
      inp.style.width = `${Math.round(bw)}px`;
      inp.addEventListener('keydown', (e) => {
        e.stopPropagation();
        if (e.key === 'Enter') { e.preventDefault(); closeInlineEditor(true); stageEl?.focus(); }
        else if (e.key === 'Escape') { e.preventDefault(); closeInlineEditor(false); stageEl?.focus(); }
      });
      inp.addEventListener('blur', () => closeInlineEditor(true));
      stageEl.append(inp);
      inlineInputEl = inp;
      inp.focus();
      inp.select();
    };

    const addNodeAt = (shape, wx, wy) => {
      if (readOnly || !model) return;
      applyModelChange((m) => {
        if (m.kind === 'sequence') {
          if (shape === 'participant' || shape === 'actor') {
            const id = nextUniqueId(shape === 'actor' ? 'U' : 'S', m.actors.map((a) => a.id));
            m.actors.push({ id, label: shape === 'actor' ? `User ${m.actors.length + 1}` : `Service ${m.actors.length + 1}`, actorType: shape });
            selected = { kind: 'actor', id };
          } else if (shape === 'note') {
            const target = m.actors[0]?.id || 'A';
            const id = nextUniqueId('s', m.steps.map((s) => s.id));
            m.steps.push({ id, kind: 'note', pos: 'over', actors: [target], text: 'Note' });
            selected = { kind: 'step', id };
          } else if (shape === 'loop') {
            const a = m.actors[0]?.id || 'A';
            const b = m.actors[1]?.id || a;
            m.steps.push(
              { id: nextUniqueId('s', m.steps.map((s) => s.id)), kind: 'frame_start', blockType: 'loop', label: 'Retry' },
              { id: nextUniqueId('s', m.steps.map((s) => s.id) + 'm'), kind: 'msg', from: a, to: b, style: 'solid', label: 'Ping' },
              { id: nextUniqueId('s', m.steps.map((s) => s.id) + 'e'), kind: 'frame_end' }
            );
          }
          return;
        }
        if (shape === 'subgraph') {
          const sgId = nextUniqueId('Group', (m.subgraphs || []).map((s) => s.id));
          m.subgraphs = m.subgraphs || [];
          m.subgraphs.push({ id: sgId, title: `Group ${m.subgraphs.length}` });
          const nid = nextUniqueId('N', m.nodes.map((n) => n.id));
          m.nodes.push({ id: nid, label: 'Step', shape: 'rect', subgraph: sgId });
          if (wx != null && wy != null) state.pos[nid] = [snapVal(wx - 54, state.snap), snapVal(wy - 22, state.snap)];
          selected = { kind: 'node', id: nid };
          return;
        }
        let id;
        let label;
        if (m.kind === 'state' && shape === 'start') {
          if (m.nodes.some((n) => n.id === '__start')) return;
          id = '__start'; label = '';
        } else if (m.kind === 'state' && shape === 'end') {
          if (m.nodes.some((n) => n.id === '__end')) return;
          id = '__end'; label = '';
        } else {
          id = nextUniqueId(m.kind === 'state' ? 'State' : 'N', m.nodes.map((n) => n.id));
          label = shape === 'diamond' ? 'Check?' : shape === 'db' ? 'Store' : m.kind === 'state' ? `State ${m.nodes.length + 1}` : `Node ${m.nodes.length + 1}`;
        }
        m.nodes.push({ id, label, shape: m.kind === 'state' && shape !== 'start' && shape !== 'end' ? 'state' : shape, subgraph: '' });
        if (wx != null && wy != null) {
          state.pos[id] = [snapVal(wx - 54, state.snap), snapVal(wy - 22, state.snap)];
        } else if (layout?.nodes?.length) {
          const last = layout.nodes[layout.nodes.length - 1];
          state.pos[id] = [snapVal(last.x + 32, state.snap), snapVal(last.y + last.h + 44, state.snap)];
        }
        selected = { kind: 'node', id };
      });
    };

    const deleteSelected = () => {
      if (readOnly || !selected || !model) return;
      const sel = selected;
      selected = null;
      applyModelChange((m) => {
        if (sel.kind === 'node') {
          m.nodes = m.nodes.filter((n) => n.id !== sel.id);
          m.edges = m.edges.filter((e) => e.from !== sel.id && e.to !== sel.id);
          delete state.pos[sel.id];
        } else if (sel.kind === 'edge') {
          m.edges = m.edges.filter((e) => e.id !== sel.id);
        } else if (sel.kind === 'actor') {
          m.actors = m.actors.filter((a) => a.id !== sel.id);
          m.steps = m.steps.filter((st) => st.kind !== 'msg' || (st.from !== sel.id && st.to !== sel.id));
        } else if (sel.kind === 'step') {
          m.steps = m.steps.filter((st) => st.id !== sel.id);
        }
      });
    };

    const startPaletteDrag = (shape, label, e) => {
      if (readOnly || e.button !== 0 || !stageEl) return;
      e.preventDefault();
      e.stopPropagation();
      const x0 = e.clientX, y0 = e.clientY;
      let dragging = false;
      let ghost = null;
      const onMove = (ev) => {
        if (!dragging && Math.hypot(ev.clientX - x0, ev.clientY - y0) < 6) return;
        if (!dragging) {
          dragging = true;
          ghost = node('div', 'dia-drag-ghost', label);
          document.body.append(ghost);
        }
        ghost.style.left = `${ev.clientX + 10}px`;
        ghost.style.top = `${ev.clientY + 10}px`;
      };
      const finish = (ev) => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        if (ghost) ghost.remove();
        if (!dragging) {
          addNodeAt(shape, null, null);
          return;
        }
        const sr = stageEl.getBoundingClientRect();
        if (ev.clientX >= sr.left && ev.clientX <= sr.right && ev.clientY >= sr.top && ev.clientY <= sr.bottom) {
          const wpt = clientToWorld(ev.clientX, ev.clientY);
          addNodeAt(shape, wpt.x, wpt.y);
        }
      };
      activeCleanup = () => {
        if (ghost) ghost.remove();
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const startNodeDrag = (laidNode, e) => {
      if (readOnly || e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      closeInlineEditor(true);
      selected = { kind: 'node', id: laidNode.id };
      renderPalette();
      const startW = clientToWorld(e.clientX, e.clientY);
      const origX = laidNode.x, origY = laidNode.y;
      let moved = false;

      // Capture snapshot for all laid nodes so auto-positioned siblings don't jump
      const basePos = { ...state.pos };
      for (const n of layout.nodes || []) {
        if (!basePos[n.id]) basePos[n.id] = [n.x, n.y];
      }

      const onMove = (ev) => {
        const curW = clientToWorld(ev.clientX, ev.clientY);
        const dx = curW.x - startW.x;
        const dy = curW.y - startW.y;
        if (!moved && Math.hypot(dx, dy) < 3) return;
        if (!moved) {
          moved = true;
          pushLocalUndo();
        }
        basePos[laidNode.id] = [snapVal(origX + dx, state.snap), snapVal(origY + dy, state.snap)];
        state.pos = { ...basePos };
        layout = layoutDiagram(model, state.pos);
        renderSVG();
      };
      const finish = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        if (moved) {
          commitPatch({ pos: state.pos }, { coalesce: true });
        } else {
          syncSelectionClasses();
        }
      };
      activeCleanup = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const startPortConnect = (srcNode, portName, e) => {
      if (readOnly || e.button !== 0 || !svgRoot) return;
      e.preventDefault();
      e.stopPropagation();
      closeInlineEditor(true);
      const startPt = getPortPoint(srcNode, portName);
      const world = svgRoot.querySelector('.dia-world');
      if (!world) return;
      const previewLine = svgEl('path', {
        class: 'dia-temp-edge',
        d: `M ${startPt.x} ${startPt.y} L ${startPt.x} ${startPt.y}`,
        'marker-end': 'url(#dia-arrow)',
      });
      world.append(previewLine);
      let hoverTargetId = null;

      const findTargetNode = (wx, wy) => {
        for (const n of layout?.nodes || []) {
          if (wx >= n.x - 10 && wx <= n.x + n.w + 10 && wy >= n.y - 10 && wy <= n.y + n.h + 10) return n;
        }
        return null;
      };

      const onMove = (ev) => {
        const pt = clientToWorld(ev.clientX, ev.clientY);
        const hit = findTargetNode(pt.x, pt.y);
        hoverTargetId = hit ? hit.id : null;
        for (const g of svgRoot.querySelectorAll('.dia-node')) {
          g.classList.toggle('is-drop-target', g.dataset.nodeId === hoverTargetId);
        }
        previewLine.setAttribute('d', `M ${Math.round(startPt.x)} ${Math.round(startPt.y)} L ${Math.round(pt.x)} ${Math.round(pt.y)}`);
      };
      const finish = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        previewLine.remove();
        for (const g of svgRoot?.querySelectorAll('.dia-node') || []) g.classList.remove('is-drop-target');
        if (hoverTargetId) {
          applyModelChange((m) => {
            const eid = nextUniqueId('e', m.edges.map((ed) => ed.id));
            m.edges.push({ id: eid, from: srcNode.id, to: hoverTargetId, label: '', style: 'solid' });
            selected = { kind: 'edge', id: eid };
          });
        }
      };
      activeCleanup = () => {
        previewLine.remove();
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const startActorReorder = (actor, idx, e) => {
      if (readOnly || e.button !== 0 || model?.kind !== 'sequence') return;
      e.preventDefault();
      e.stopPropagation();
      selected = { kind: 'actor', id: actor.id };
      renderPalette();
      const x0 = e.clientX;
      let curIdx = idx;
      let moved = false;
      const onMove = (ev) => {
        const dx = ev.clientX - x0;
        if (!moved && Math.abs(dx) < 24) return;
        const shift = Math.round(dx / (140 * zoom));
        const target = clamp(idx + shift, 0, model.actors.length - 1);
        if (target !== curIdx) {
          if (!moved) { moved = true; pushLocalUndo(); }
          const [item] = model.actors.splice(curIdx, 1);
          model.actors.splice(target, 0, item);
          curIdx = target;
          layout = layoutDiagram(model, state.pos);
          renderSVG();
        }
      };
      const finish = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        if (moved) {
          const nextSource = serializeMermaid(model);
          parseCurrent(nextSource);
          commitPatch({ source: nextSource });
          syncCodeAndCanvas();
        } else {
          syncSelectionClasses();
        }
      };
      activeCleanup = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const startLifelineConnect = (srcActor, e) => {
      if (readOnly || e.button !== 0 || model?.kind !== 'sequence' || !svgRoot) return;
      e.preventDefault();
      e.stopPropagation();
      const startPt = clientToWorld(e.clientX, e.clientY);
      const world = svgRoot.querySelector('.dia-world');
      if (!world) return;
      const lineY = Math.round(startPt.y);
      const preview = svgEl('line', {
        class: 'dia-temp-edge',
        x1: srcActor.cx, y1: lineY, x2: srcActor.cx, y2: lineY,
        'marker-end': 'url(#dia-arrow)',
      });
      world.append(preview);
      let targetActor = null;
      const onMove = (ev) => {
        const pt = clientToWorld(ev.clientX, ev.clientY);
        preview.setAttribute('x2', String(Math.round(pt.x)));
        targetActor = (layout?.actors || []).find((a) => Math.abs(pt.x - a.cx) < 42) || null;
      };
      const finish = () => {
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        preview.remove();
        if (targetActor) {
          applyModelChange((m) => {
            const sid = nextUniqueId('s', m.steps.map((s) => s.id));
            m.steps.push({ id: sid, kind: 'msg', from: srcActor.id, to: targetActor.id, style: 'solid', label: 'Message' });
            selected = { kind: 'step', id: sid };
          });
        }
      };
      activeCleanup = () => {
        preview.remove();
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const syncSelectionClasses = () => {
      if (!svgRoot) return;
      for (const g of svgRoot.querySelectorAll('.dia-node')) {
        const id = g.dataset.nodeId || g.dataset.actorId;
        const kind = g.dataset.actorId ? 'actor' : 'node';
        g.classList.toggle('is-selected', selected?.kind === kind && selected.id === id);
      }
      for (const g of svgRoot.querySelectorAll('.dia-edge')) {
        const id = g.dataset.edgeId || g.dataset.stepId;
        const kind = g.dataset.stepId ? 'step' : 'edge';
        g.classList.toggle('is-selected', selected?.kind === kind && selected.id === id);
      }
      for (const g of svgRoot.querySelectorAll('.dia-seq-note')) {
        g.classList.toggle('is-selected', selected?.kind === 'step' && selected.id === g.dataset.stepId);
      }
      syncAccessibleSummary();
    };

    const startStagePan = (e) => {
      if (e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      closeInlineEditor(true);
      if (selected) { selected = null; renderPalette(); syncSelectionClasses(); }
      const x0 = e.clientX, y0 = e.clientY, px0 = panX, py0 = panY;
      stageEl.classList.add('is-panning');
      const onMove = (ev) => {
        panX = px0 + (ev.clientX - x0);
        panY = py0 + (ev.clientY - y0);
        applyCameraTransform();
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
    };

    const renderSVG = () => {
      if (!svgRoot || !layout) return;
      const defs = svgEl('defs', null,
        svgEl('marker', {
          id: 'dia-arrow', viewBox: '0 0 10 10', refX: '9', refY: '5',
          markerWidth: '7', markerHeight: '7', orient: 'auto-start-reverse',
        }, svgEl('path', { d: 'M 0 1 L 10 5 L 0 9 z', class: 'dia-arrow-head' })),
        svgEl('marker', {
          id: 'dia-arrow-open', viewBox: '0 0 10 10', refX: '9', refY: '5',
          markerWidth: '7', markerHeight: '7', orient: 'auto-start-reverse',
        }, svgEl('path', { d: 'M 1 1 L 9 5 L 1 9', class: 'dia-arrow-open' }))
      );

      const world = svgEl('g', {
        class: 'dia-world',
        transform: `translate(${Math.round(panX)},${Math.round(panY)}) scale(${zoom})`,
      });

      if (layout.kind === 'sequence') {
        for (const f of layout.frames || []) {
          const g = svgEl('g', { class: 'dia-seq-frame' },
            svgEl('rect', { x: f.x, y: f.y1, width: f.w, height: f.y2 - f.y1, rx: 6, class: 'dia-seq-frame-box' }),
            svgEl('text', { x: f.x + 8, y: f.y1 + 14, class: 'dia-seq-frame-lbl', textContent: `${f.blockType}${f.label ? ': ' + f.label : ''}` })
          );
          for (const el of f.elses || []) {
            g.append(
              svgEl('line', { x1: f.x, y1: el.y, x2: f.x + f.w, y2: el.y, class: 'dia-seq-else' }),
              el.label ? svgEl('text', { x: f.x + 8, y: el.y + 13, class: 'dia-seq-frame-lbl', textContent: `else: ${el.label}` }) : null
            );
          }
          world.append(g);
        }

        (layout.actors || []).forEach((a, idx) => {
          const isSel = selected?.kind === 'actor' && selected.id === a.id;
          // Lifeline + clickable drag zone to create messages
          world.append(
            svgEl('line', { x1: a.cx, y1: a.y + a.h, x2: a.cx, y2: layout.footY, class: 'dia-lifeline' }),
            !readOnly ? svgEl('line', {
              x1: a.cx, y1: a.y + a.h, x2: a.cx, y2: layout.footY,
              class: 'dia-lifeline-hit',
              onPointerdown: (e) => startLifelineConnect(a, e),
            }) : null
          );
          for (const by of [a.y, layout.footY]) {
            const g = svgEl('g', {
              class: `dia-node dia-actor${isSel ? ' is-selected' : ''}`,
              dataset: { actorId: a.id },
              onPointerdown: (e) => startActorReorder(a, idx, e),
              onDblclick: (e) => {
                e.stopPropagation();
                openInlineEditor(a.cx, by + a.h / 2, a.w, a.label, (val) => {
                  const t = val.trim();
                  if (!t || t === a.label) return;
                  applyModelChange((m) => { const f = m.actors.find((x) => x.id === a.id); if (f) f.label = t; });
                });
              },
            },
            svgEl('rect', { x: a.x, y: by, width: a.w, height: a.h, rx: a.actorType === 'actor' ? 18 : 6, class: 'dia-node-shape' }),
            ...a.lines.map((ln, li) => svgEl('text', {
              x: a.cx, y: by + a.h / 2 + (li - (a.lines.length - 1) / 2) * 15,
              class: 'dia-node-label', textContent: ln,
            })));
            world.append(g);
          }
        });

        for (const st of layout.steps || []) {
          const isSel = selected?.kind === 'step' && selected.id === st.id;
          if (st.kind === 'note') {
            const g = svgEl('g', {
              class: `dia-seq-note${isSel ? ' is-selected' : ''}`,
              dataset: { stepId: st.id },
              onClick: (e) => { e.stopPropagation(); selected = { kind: 'step', id: st.id }; renderPalette(); syncSelectionClasses(); },
              onDblclick: (e) => {
                e.stopPropagation();
                openInlineEditor(st.x + st.w / 2, st.y + st.h / 2, st.w, st.text, (val) => {
                  const t = val.trim();
                  if (!t) return;
                  applyModelChange((m) => { const f = m.steps.find((x) => x.id === st.id); if (f) f.text = t; });
                });
              },
            },
            svgEl('rect', { x: st.x, y: st.y, width: st.w, height: st.h, rx: 5, class: 'dia-note-box' }),
            ...st.lines.map((ln, li) => svgEl('text', {
              x: st.x + st.w / 2, y: st.y + st.h / 2 + (li - (st.lines.length - 1) / 2) * 15,
              class: 'dia-node-label', textContent: ln,
            })));
            world.append(g);
          } else if (st.kind === 'msg') {
            const marker = st.style.startsWith('open') ? 'url(#dia-arrow-open)' : 'url(#dia-arrow)';
            const dashed = st.style === 'dashed' || st.style === 'open_dashed';
            const pathD = st.self
              ? `M ${st.x1} ${st.y} L ${st.x1 + 38} ${st.y} L ${st.x1 + 38} ${st.y + 24} L ${st.x1 + 3} ${st.y + 24}`
              : `M ${st.x1} ${st.y} L ${st.x2} ${st.y}`;
            const lx = st.self ? st.x1 + 48 : (st.x1 + st.x2) / 2;
            const ly = st.self ? st.y + 12 : st.y - 10;
            const g = svgEl('g', {
              class: `dia-edge${dashed ? ' is-dashed' : ''}${isSel ? ' is-selected' : ''}`,
              dataset: { stepId: st.id },
              onClick: (e) => { e.stopPropagation(); selected = { kind: 'step', id: st.id }; renderPalette(); syncSelectionClasses(); },
              onDblclick: (e) => {
                e.stopPropagation();
                openInlineEditor(lx, ly, 150, st.label, (val) => {
                  applyModelChange((m) => { const f = m.steps.find((x) => x.id === st.id); if (f) f.label = val.trim(); });
                });
              },
            },
            svgEl('path', { d: pathD, class: 'dia-edge-hit' }),
            svgEl('path', { d: pathD, class: 'dia-edge-path', 'marker-end': marker }),
            st.label ? svgEl('text', { x: lx, y: ly, class: `dia-edge-label${st.self ? ' is-left' : ''}`, textContent: st.label }) : null);
            world.append(g);
          }
        }
      } else {
        for (const sg of layout.subgraphs || []) {
          world.append(svgEl('g', { class: 'dia-subgraph' },
            svgEl('rect', { x: sg.x, y: sg.y, width: sg.w, height: sg.h, rx: 8, class: 'dia-subgraph-box' }),
            svgEl('text', {
              x: sg.x + 12, y: sg.y + 18, class: 'dia-subgraph-title', textContent: sg.title || sg.id,
              onDblclick: (e) => {
                e.stopPropagation();
                openInlineEditor(sg.x + 80, sg.y + 16, 150, sg.title, (val) => {
                  const t = val.trim();
                  if (!t) return;
                  applyModelChange((m) => { const f = (m.subgraphs || []).find((x) => x.id === sg.id); if (f) f.title = t; });
                });
              },
            })
          ));
        }

        for (const e of layout.edges || []) {
          const isSel = selected?.kind === 'edge' && selected.id === e.id;
          const cls = `dia-edge${e.style === 'dashed' ? ' is-dashed' : ''}${e.style === 'thick' ? ' is-thick' : ''}${isSel ? ' is-selected' : ''}`;
          const g = svgEl('g', {
            class: cls,
            dataset: { edgeId: e.id },
            onClick: (ev) => { ev.stopPropagation(); selected = { kind: 'edge', id: e.id }; renderPalette(); syncSelectionClasses(); },
            onDblclick: (ev) => {
              ev.stopPropagation();
              openInlineEditor(e.lx, e.ly, 140, e.label, (val) => {
                applyModelChange((m) => { const f = m.edges.find((x) => x.id === e.id); if (f) f.label = val.trim(); });
              });
            },
          },
          svgEl('path', { d: e.d, class: 'dia-edge-hit' }),
          svgEl('path', { d: e.d, class: 'dia-edge-path', 'marker-end': e.style === 'line' ? null : 'url(#dia-arrow)' }));
          if (e.label) {
            const lw = Math.max(36, e.label.length * 7.2 + 14);
            g.append(
              svgEl('rect', { x: e.lx - lw / 2, y: e.ly - 10, width: lw, height: 20, rx: 4, class: 'dia-edge-pill' }),
              svgEl('text', { x: e.lx, y: e.ly, class: 'dia-edge-label', textContent: e.label })
            );
          }
          world.append(g);
        }

        for (const n of layout.nodes || []) {
          const isSel = selected?.kind === 'node' && selected.id === n.id;
          const cx = n.x + n.w / 2, cy = n.y + n.h / 2;
          const shapeEls = [];
          if (n.shape === 'start' || n.shape === 'end') {
            if (n.shape === 'end') shapeEls.push(svgEl('circle', { cx, cy, r: 14, class: 'dia-state-end-ring' }));
            shapeEls.push(svgEl('circle', { cx, cy, r: 10, class: 'dia-state-dot' }));
          } else if (n.shape === 'diamond') {
            shapeEls.push(svgEl('polygon', {
              points: `${cx},${n.y} ${n.x + n.w},${cy} ${cx},${n.y + n.h} ${n.x},${cy}`,
              class: 'dia-node-shape is-diamond',
            }));
          } else if (n.shape === 'circle') {
            shapeEls.push(svgEl('circle', { cx, cy, r: n.w / 2, class: 'dia-node-shape' }));
          } else if (n.shape === 'db') {
            const ry = 8;
            shapeEls.push(
              svgEl('path', {
                d: `M ${n.x} ${n.y + ry} L ${n.x} ${n.y + n.h - ry} A ${n.w / 2} ${ry} 0 0 0 ${n.x + n.w} ${n.y + n.h - ry} L ${n.x + n.w} ${n.y + ry} Z`,
                class: 'dia-node-shape',
              }),
              svgEl('ellipse', { cx, cy: n.y + ry, rx: n.w / 2, ry, class: 'dia-node-shape' })
            );
          } else {
            const rx = n.shape === 'stadium' ? n.h / 2 : (n.shape === 'round' || n.shape === 'state' ? 12 : 6);
            shapeEls.push(svgEl('rect', { x: n.x, y: n.y, width: n.w, height: n.h, rx, class: 'dia-node-shape' }));
          }

          const g = svgEl('g', {
            class: `dia-node${isSel ? ' is-selected' : ''}`,
            dataset: { nodeId: n.id },
            onPointerdown: (e) => startNodeDrag(n, e),
            onDblclick: (e) => {
              e.stopPropagation();
              if (n.shape === 'start' || n.shape === 'end') return;
              openInlineEditor(cx, cy, n.w, n.label, (val) => {
                const t = val.trim();
                if (!t || t === n.label) return;
                applyModelChange((m) => { const f = m.nodes.find((x) => x.id === n.id); if (f) f.label = t; });
              });
            },
          },
          ...shapeEls,
          ...(n.shape !== 'start' && n.shape !== 'end'
            ? n.lines.map((ln, li) => svgEl('text', {
              x: cx, y: cy + (li - (n.lines.length - 1) / 2) * 16,
              class: 'dia-node-label', textContent: ln,
            }))
            : []));

          if (!readOnly) {
            for (const pName of ['n', 'e', 's', 'w']) {
              const pt = getPortPoint(n, pName);
              g.append(svgEl('circle', {
                cx: pt.x, cy: pt.y, r: 5,
                class: 'dia-port',
                dataset: { port: pName, nodeId: n.id },
                onPointerdown: (e) => startPortConnect(n, pName, e),
              }));
            }
          }
          world.append(g);
        }
      }

      svgRoot.replaceChildren(defs, world);
      syncAccessibleSummary();
    };

    const renderPalette = () => {
      if (!paletteEl) return;
      if (readOnly || mode === 'code' || !model) {
        paletteEl.hidden = true;
        return;
      }
      paletteEl.hidden = false;
      const items = [];
      if (model.kind === 'sequence') {
        items.push(['participant', '+ Participant'], ['actor', '+ Actor'], ['note', '+ Note'], ['loop', '+ Loop']);
      } else if (model.kind === 'state') {
        items.push(['start', 'Start'], ['state', '+ State'], ['end', 'End']);
      } else {
        items.push(...FLOW_SHAPES, ['subgraph', '+ Group']);
      }

      const addGroup = node('div', 'dia-pal-group',
        ...items.map(([shape, lbl]) => node('button', {
          type: 'button',
          className: 'dia-pal-chip',
          title: `Click or drag onto canvas to add ${lbl}`,
          dataset: { addShape: shape },
          onPointerdown: (e) => startPaletteDrag(shape, lbl, e),
          onKeydown: (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); addNodeAt(shape, null, null); } },
        }, lbl))
      );

      const tools = node('div', 'dia-pal-tools');
      if (model.kind !== 'sequence') {
        tools.append(
          node('button', {
            type: 'button',
            className: 'btn btn-ghost btn-xs',
            title: 'Reset manual positions with layered auto-layout',
            dataset: { diaAction: 'autolayout' },
            onClick: () => {
              pushLocalUndo();
              state.pos = {};
              layout = layoutDiagram(model, state.pos);
              commitPatch({ pos: {} });
              renderSVG();
              fitCanvas();
            },
          }, 'Auto-layout'),
          node('button', {
            type: 'button',
            className: `btn btn-ghost btn-xs${state.snap ? ' is-active' : ''}`,
            'aria-pressed': String(!!state.snap),
            title: 'Toggle 12px grid snapping',
            onClick: () => {
              state.snap = !state.snap;
              commitPatch({ snap: state.snap }, { undo: false, preview: false });
              renderPalette();
            },
          }, 'Snap')
        );
      }
      tools.append(
        node('button', {
          type: 'button', className: 'btn btn-ghost btn-xs', title: 'Undo',
          disabled: !undoStack.length, onClick: doLocalUndo,
        }, 'Undo'),
        node('button', {
          type: 'button', className: 'btn btn-ghost btn-xs', title: 'Redo',
          disabled: !redoStack.length, onClick: doLocalRedo,
        }, 'Redo')
      );

      let selBar = null;
      if (selected) {
        selBar = node('div', 'dia-sel-bar');
        if (selected.kind === 'node' && model.kind === 'flowchart') {
          const cur = model.nodes.find((n) => n.id === selected.id);
          if (cur) {
            for (const [sh, lbl] of FLOW_SHAPES) {
              selBar.append(node('button', {
                type: 'button',
                className: `btn btn-ghost btn-xs${cur.shape === sh ? ' is-active' : ''}`,
                onClick: () => applyModelChange((m) => { const f = m.nodes.find((x) => x.id === cur.id); if (f) f.shape = sh; }),
              }, lbl));
            }
          }
        } else if (selected.kind === 'edge' && model.kind === 'flowchart') {
          const cur = model.edges.find((e) => e.id === selected.id);
          if (cur) {
            for (const [st, lbl] of EDGE_STYLES) {
              selBar.append(node('button', {
                type: 'button',
                className: `btn btn-ghost btn-xs${cur.style === st ? ' is-active' : ''}`,
                onClick: () => applyModelChange((m) => { const f = m.edges.find((x) => x.id === cur.id); if (f) f.style = st; }),
              }, lbl));
            }
          }
        } else if (selected.kind === 'step' && model.kind === 'sequence') {
          const cur = model.steps.find((s) => s.id === selected.id);
          if (cur?.kind === 'msg') {
            for (const [st, lbl] of SEQ_STYLES) {
              selBar.append(node('button', {
                type: 'button',
                className: `btn btn-ghost btn-xs${cur.style === st ? ' is-active' : ''}`,
                onClick: () => applyModelChange((m) => { const f = m.steps.find((x) => x.id === cur.id); if (f) f.style = st; }),
              }, lbl));
            }
          }
        } else if (selected.kind === 'actor' && model.kind === 'sequence') {
          const cur = model.actors.find((a) => a.id === selected.id);
          if (cur) {
            selBar.append(node('button', {
              type: 'button', className: 'btn btn-ghost btn-xs',
              onClick: () => applyModelChange((m) => {
                const f = m.actors.find((x) => x.id === cur.id);
                if (f) f.actorType = f.actorType === 'actor' ? 'participant' : 'actor';
              }),
            }, cur.actorType === 'actor' ? '→ Participant' : '→ Actor'));
          }
        }
        selBar.append(node('button', {
          type: 'button', className: 'btn btn-ghost btn-xs dia-del-btn',
          dataset: { diaAction: 'delete' },
          onClick: deleteSelected,
        }, 'Delete'));
      }

      paletteEl.replaceChildren(...[addGroup, tools, selBar].filter(Boolean));
    };

    const syncCodeAndCanvas = () => {
      if (codeEl && document.activeElement !== codeEl && codeEl.value !== state.source) {
        codeEl.value = state.source;
      }
      if (errEl) {
        if (parseErr) {
          errEl.textContent = `Line ${parseErr.line}: ${parseErr.error}`;
          errEl.hidden = false;
        } else {
          errEl.hidden = true;
        }
      }
      renderPalette();
      renderSVG();
    };

    const applyHeight = (h, commitNow = false) => {
      const clamped = clampHeight(h);
      state.height = clamped;
      if (viewportEl) viewportEl.style.height = `${clamped}px`;
      if (handleEl) handleEl.setAttribute('aria-valuenow', String(clamped));
      if (commitNow) commitPatch({ height: clamped }, { coalesce: true, preview: false });
    };

    const startResize = (e) => {
      if (readOnly || e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      const y0 = e.clientY;
      const h0 = viewportEl?.getBoundingClientRect().height || state.height;
      wrap.dataset.resizing = 'true';
      let latest = clampHeight(h0);
      const onMove = (ev) => {
        latest = clampHeight(h0 + (ev.clientY - y0));
        applyHeight(latest, false);
      };
      const finish = () => {
        delete wrap.dataset.resizing;
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
        activeCleanup = null;
        applyHeight(latest, true);
      };
      activeCleanup = () => {
        delete wrap.dataset.resizing;
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const chooseStarter = (key) => {
      if (readOnly) return;
      const src = STARTER_TEMPLATES[key] || STARTER_TEMPLATES.flowchart;
      state.pos = {};
      parseCurrent(src);
      commitPatch({ source: src, pos: {}, kind: model?.kind || 'flowchart' });
      render();
      requestAnimationFrame(fitCanvas);
    };

    const downloadPNG = async () => {
      if (!layout) return;
      try {
        const filename = `${state.kind || 'diagram'}.png`;
        const blob = await renderLayoutToPNG(layout, readThemePalette());
        let copied = false;
        if (typeof ClipboardItem !== 'undefined' && navigator.clipboard?.write) {
          try {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
            copied = true;
          } catch {}
        }
        if (location.protocol === 'wails:') {
          const curH = contentHash();
          let fileId = (curH === state.preview_hash && state._preview_file_id) ? state._preview_file_id : '';
          if (!fileId && !readOnly && ctx.files?.upload) {
            const up = await ctx.files.upload(blob, filename);
            if (!destroyed && up?.id) {
              fileId = up.id;
              const next = buildProps({ ...state, _preview_file_id: up.id, preview_hash: curH }, model);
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

    const downloadSVG = async () => {
      if (!layout) return;
      try {
        const filename = `${state.kind || 'diagram'}.svg`;
        const svg = renderLayoutToSVG(layout, readThemePalette());
        const isStandalone = Boolean(
          readBootstrap()?.is_standalone
          || document.documentElement.dataset.standalone === '1'
          || window.location.protocol === 'wails:'
          || window.location.hostname === 'wails.localhost'
        );
        if (isStandalone) {
          const res = await apiPost('/_desktop/save-svg', { filename, svg }, { local: true });
          ctx.toast?.(res?.cancelled ? 'SVG export cancelled' : `Saved ${res?.name || filename}`);
          return;
        }
        const blob = new Blob([svg], { type: 'image/svg+xml;charset=utf-8' });
        const u = URL.createObjectURL(blob);
        const a = node('a', { href: u, download: filename, hidden: true });
        document.body.append(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(u), 2000);
        ctx.toast?.(`Downloaded ${filename}`);
      } catch {
        ctx.toast?.('Unable to export SVG');
      }
    };

    const copyMermaid = async () => {
      try {
        await navigator.clipboard.writeText(state.source || '');
        ctx.toast?.('Copied Mermaid source');
      } catch {
        ctx.toast?.('Unable to copy source');
      }
    };

    const setMode = (nextMode) => {
      mode = readOnly ? 'visual' : nextMode;
      if (bodyEl) bodyEl.dataset.mode = mode;
      for (const b of wrap.querySelectorAll('[data-dia-mode]')) {
        const on = b.dataset.diaMode === mode;
        b.classList.toggle('is-active', on);
        b.setAttribute('aria-pressed', String(on));
      }
      renderPalette();
      if (mode !== 'code') requestAnimationFrame(fitCanvas);
    };

    const render = () => {
      stageEl = svgRoot = viewportEl = codeEl = errEl = handleEl = captionEl = paletteEl = zoomLabelEl = primaryFocusEl = bodyEl = kbdHintEl = summaryEl = liveEl = null;
      closeInlineEditor(false);

      if (!state.source.trim()) {
        if (readOnly) {
          wrap.replaceChildren(node('div', 'dia-empty', node('span', null, 'Empty diagram')));
          return;
        }
        const firstBtn = node('button', {
          type: 'button', className: 'btn btn-accent btn-xs',
          dataset: { starter: 'flowchart' },
          onClick: () => chooseStarter('flowchart'),
          onKeydown: (e) => {
            if (e.key === 'ArrowUp') { e.preventDefault(); ctx.exit('up'); }
            else if (e.key === 'ArrowDown') { e.preventDefault(); ctx.exit('down'); }
          },
        }, 'Flowchart');
        primaryFocusEl = firstBtn;
        wrap.replaceChildren(node('div', 'dia-empty',
          node('div', 'dia-empty-title', 'Create a Diagram'),
          node('div', 'dia-empty-hint', 'Drag and drop nodes & connectors visually, backed by Mermaid syntax under the hood.'),
          node('div', 'dia-starter-row',
            firstBtn,
            node('button', { type: 'button', className: 'btn btn-xs', dataset: { starter: 'flowchart_lr' }, onClick: () => chooseStarter('flowchart_lr') }, 'Flowchart (LR)'),
            node('button', { type: 'button', className: 'btn btn-xs', dataset: { starter: 'sequence' }, onClick: () => chooseStarter('sequence') }, 'Sequence'),
            node('button', { type: 'button', className: 'btn btn-xs', dataset: { starter: 'state' }, onClick: () => chooseStarter('state') }, 'State')
          )
        ));
        return;
      }

      const typeSelect = !readOnly ? node('select', {
        className: 'dia-type-select',
        'aria-label': 'Diagram type',
        onChange: (e) => {
          const val = e.target.value;
          if (val === 'flowchart_td' || val === 'flowchart_lr') {
            if (model?.kind === 'flowchart') {
              const dir = val === 'flowchart_lr' ? 'LR' : 'TD';
              applyModelChange((m) => { m.dir = dir; state.pos = {}; });
              requestAnimationFrame(fitCanvas);
              return;
            }
            chooseStarter(val === 'flowchart_lr' ? 'flowchart_lr' : 'flowchart');
          } else {
            chooseStarter(val);
          }
        },
      },
      node('option', { value: 'flowchart_td', selected: model?.kind === 'flowchart' && model?.dir !== 'LR' }, 'Flowchart TD'),
      node('option', { value: 'flowchart_lr', selected: model?.kind === 'flowchart' && model?.dir === 'LR' }, 'Flowchart LR'),
      node('option', { value: 'sequence', selected: model?.kind === 'sequence' }, 'Sequence'),
      node('option', { value: 'state', selected: model?.kind === 'state' }, 'State')) : node('span', 'dia-kind-label', model?.kind || state.kind);

      const modeBtns = !readOnly ? node('div', { className: 'dia-mode-tabs', role: 'group', 'aria-label': 'Editor mode' },
        ...[['visual', 'Visual'], ['split', 'Split'], ['code', 'Code']].map(([m, lbl]) => node('button', {
          type: 'button',
          className: `btn btn-ghost btn-xs${mode === m ? ' is-active' : ''}`,
          dataset: { diaMode: m },
          'aria-pressed': String(mode === m),
          onClick: () => setMode(m),
        }, lbl))
      ) : null;

      zoomLabelEl = node('span', 'dia-zoom-pct', `${Math.round(zoom * 100)}%`);
      const zoomGrp = node('div', 'dia-zoom-group',
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Zoom out', onClick: () => { zoom = clamp(Math.round((zoom - 0.15) * 100) / 100, 0.35, 2.5); applyCameraTransform(); } }, '−'),
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Fit diagram', onClick: fitCanvas }, 'Fit'),
        node('button', { type: 'button', className: 'btn btn-ghost btn-xs', 'aria-label': 'Zoom in', onClick: () => { zoom = clamp(Math.round((zoom + 0.15) * 100) / 100, 0.35, 2.5); applyCameraTransform(); } }, '+'),
        zoomLabelEl
      );

      const copyBtn = node('button', { type: 'button', className: 'btn btn-ghost btn-xs', onClick: copyMermaid }, 'Copy');
      const pngBtn = node('button', { type: 'button', className: 'btn btn-ghost btn-xs', onClick: downloadPNG }, 'PNG');
      const svgBtn = node('button', { type: 'button', className: 'btn btn-ghost btn-xs dia-btn', title: 'Download SVG', 'aria-label': 'Download SVG', onClick: downloadSVG }, 'SVG');
      primaryFocusEl = copyBtn;

      const head = node('div', 'dia-head',
        node('div', 'dia-meta', node('span', { className: 'dia-badge', 'aria-hidden': 'true' }, 'DIA'), typeSelect, modeBtns),
        node('div', 'dia-actions', zoomGrp, copyBtn, pngBtn, svgBtn)
      );

      paletteEl = node('div', 'dia-palette');

      const cycleDiagramSelection = (dir = 1) => {
        const items = getSelectableItems();
        if (!items.length) { announce('Diagram is empty'); return; }
        const curIdx = selected ? items.findIndex((it) => it.kind === selected.kind && it.id === selected.id) : -1;
        const nextIdx = curIdx < 0
          ? (dir > 0 ? 0 : items.length - 1)
          : (curIdx + dir + items.length) % items.length;
        const next = items[nextIdx];
        selected = { kind: next.kind, id: next.id };
        renderPalette();
        syncSelectionClasses();
        announce(`Selected ${next.label} (${nextIdx + 1} of ${items.length})`);
      };

      const editSelectedLabel = () => {
        if (readOnly || !selected || !layout || !model) return false;
        if (selected.kind === 'node') {
          const ln = (layout.nodes || []).find((x) => x.id === selected.id);
          if (!ln || ln.shape === 'start' || ln.shape === 'end') return false;
          openInlineEditor(ln.x + ln.w / 2, ln.y + ln.h / 2, ln.w, ln.label, (val) => {
            const t = val.trim();
            if (!t || t === ln.label) return;
            applyModelChange((m) => { const f = m.nodes.find((x) => x.id === ln.id); if (f) f.label = t; });
          });
          return true;
        }
        if (selected.kind === 'edge') {
          const le = (layout.edges || []).find((x) => x.id === selected.id);
          if (!le) return false;
          openInlineEditor(le.lx, le.ly, 140, le.label, (val) => {
            applyModelChange((m) => { const f = m.edges.find((x) => x.id === le.id); if (f) f.label = val.trim(); });
          });
          return true;
        }
        if (selected.kind === 'actor') {
          const la = (layout.actors || []).find((x) => x.id === selected.id);
          if (!la) return false;
          openInlineEditor(la.cx, la.y + la.h / 2, la.w, la.label, (val) => {
            const t = val.trim();
            if (!t || t === la.label) return;
            applyModelChange((m) => { const f = m.actors.find((x) => x.id === la.id); if (f) f.label = t; });
          });
          return true;
        }
        if (selected.kind === 'step') {
          const st = (layout.steps || []).find((x) => x.id === selected.id);
          if (!st) return false;
          if (st.kind === 'note') {
            openInlineEditor(st.x + st.w / 2, st.y + st.h / 2, st.w, st.text, (val) => {
              const t = val.trim();
              if (!t) return;
              applyModelChange((m) => { const f = m.steps.find((x) => x.id === st.id); if (f) f.text = t; });
            });
            return true;
          }
          if (st.kind === 'msg') {
            const lx = st.self ? st.x1 + 48 : (st.x1 + st.x2) / 2;
            const ly = st.self ? st.y + 12 : st.y - 10;
            openInlineEditor(lx, ly, 150, st.label, (val) => {
              applyModelChange((m) => { const f = m.steps.find((x) => x.id === st.id); if (f) f.label = val.trim(); });
            });
            return true;
          }
        }
        return false;
      };

      kbdHintEl = node('p', { id: `${diaA11yId}-hint`, className: 'sr-only dia-kbd-hint' }, readOnly
        ? 'Diagram navigation: press brackets [ or ] to inspect elements, Arrow keys to pan, plus or minus to zoom, 0 to fit.'
        : 'Diagram shortcuts: press brackets [ or ] to cycle elements, Arrow keys to pan or move selected node (Shift+Arrow for larger step), Enter or F2 to edit label, Delete to remove, plus or minus to zoom, 0 to fit, Escape to deselect.');
      summaryEl = node('div', { id: `${diaA11yId}-summary`, className: 'sr-only dia-a11y-summary', role: 'region', 'aria-label': 'Diagram content summary' });
      liveEl = node('div', { className: 'sr-only dia-live', 'aria-live': 'polite', 'aria-atomic': 'true' });

      svgRoot = svgEl('svg', { class: 'dia-svg', role: 'img', 'aria-label': buildDiagramAriaLabel() });
      stageEl = node('div', {
        className: 'dia-stage',
        role: readOnly ? 'region' : 'application',
        'aria-roledescription': 'interactive diagram',
        tabindex: '0',
        'aria-label': state.caption ? `Diagram: ${state.caption}` : `${model?.kind || state.kind || 'Diagram'} canvas`,
        'aria-describedby': `${diaA11yId}-hint ${diaA11yId}-summary`,
        onPointerdown: startStagePan,
        onWheel: (e) => {
          if (!e.ctrlKey && !e.metaKey) return;
          e.preventDefault();
          const factor = e.deltaY < 0 ? 1.1 : 0.9;
          zoom = clamp(Math.round(zoom * factor * 100) / 100, 0.35, 2.5);
          applyCameraTransform();
        },
        onKeydown: (e) => {
          if (e.target !== stageEl) return;
          if (!e.metaKey && !e.ctrlKey && !e.altKey) {
            if (e.key === '[' || e.key === ']') {
              e.preventDefault();
              cycleDiagramSelection(e.key === ']' ? 1 : -1);
              return;
            }
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'ArrowUp' || e.key === 'ArrowDown') {
              e.preventDefault();
              const step = e.shiftKey ? GRID_STEP * 3 : GRID_STEP;
              const dx = e.key === 'ArrowLeft' ? -step : (e.key === 'ArrowRight' ? step : 0);
              const dy = e.key === 'ArrowUp' ? -step : (e.key === 'ArrowDown' ? step : 0);
              if (!readOnly && selected?.kind === 'node' && model && model.kind !== 'sequence') {
                const laid = (layout?.nodes || []).find((n) => n.id === selected.id);
                if (laid) {
                  pushLocalUndo();
                  const basePos = { ...state.pos };
                  for (const n of layout.nodes || []) if (!basePos[n.id]) basePos[n.id] = [n.x, n.y];
                  basePos[laid.id] = [snapVal(laid.x + dx, state.snap), snapVal(laid.y + dy, state.snap)];
                  state.pos = basePos;
                  layout = layoutDiagram(model, state.pos);
                  renderSVG();
                  commitPatch({ pos: state.pos }, { coalesce: true });
                  announce(`Moved ${laid.label || laid.id}`);
                  return;
                }
              }
              panX -= dx * 2;
              panY -= dy * 2;
              applyCameraTransform();
              return;
            }
            if (e.key === '+' || e.key === '=') {
              e.preventDefault();
              zoom = clamp(Math.round((zoom + 0.15) * 100) / 100, 0.35, 2.5);
              applyCameraTransform();
              return;
            }
            if (e.key === '-') {
              e.preventDefault();
              zoom = clamp(Math.round((zoom - 0.15) * 100) / 100, 0.35, 2.5);
              applyCameraTransform();
              return;
            }
            if (e.key === '0') {
              e.preventDefault();
              fitCanvas();
              return;
            }
          }
          if ((e.key === 'Enter' || e.key === 'F2') && selected && !readOnly) {
            if (editSelectedLabel()) { e.preventDefault(); return; }
          }
          if ((e.key === 'Delete' || e.key === 'Backspace') && selected && !readOnly) {
            e.preventDefault(); deleteSelected(); announce('Deleted selected item');
          } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'z' && !readOnly) {
            e.preventDefault();
            if (e.shiftKey) doLocalRedo();
            else doLocalUndo();
          } else if (e.key === 'Escape') {
            if (selected) { selected = null; renderPalette(); renderSVG(); announce('Selection cleared'); }
            else ctx.exit('down');
          }
        },
      }, svgRoot);

      errEl = node('div', { className: 'dia-error', role: 'alert', hidden: !parseErr }, parseErr ? `Line ${parseErr.line}: ${parseErr.error}` : '');
      codeEl = node('textarea', {
        className: 'dia-code-input',
        value: state.source,
        spellcheck: 'false',
        'aria-label': 'Mermaid diagram source',
        onInput: () => {
          const val = codeEl.value;
          clearTimeout(codeTimer);
          codeTimer = setTimeout(() => {
            const ok = parseCurrent(val);
            if (errEl) {
              if (parseErr) { errEl.textContent = `Line ${parseErr.line}: ${parseErr.error}`; errEl.hidden = false; }
              else errEl.hidden = true;
            }
            if (ok) {
              renderSVG();
              renderPalette();
              commitPatch({ source: val, kind: model.kind }, { coalesce: true });
            }
          }, 180);
        },
        onKeydown: (e) => {
          e.stopPropagation();
          if (e.key === 'Tab') {
            e.preventDefault();
            const s = codeEl.selectionStart, end = codeEl.selectionEnd;
            codeEl.value = `${codeEl.value.slice(0, s)}  ${codeEl.value.slice(end)}`;
            codeEl.selectionStart = codeEl.selectionEnd = s + 2;
            codeEl.dispatchEvent(new Event('input'));
          } else if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
            e.preventDefault();
            setMode('visual');
          } else if (e.key === 'Escape') {
            e.preventDefault();
            ctx.exit('down');
          }
        },
      });
      const codePane = node('div', 'dia-code-pane', errEl, codeEl);

      bodyEl = node('div', { className: 'dia-body', dataset: { mode: readOnly ? 'visual' : mode } }, stageEl, codePane);
      viewportEl = node('div', 'dia-viewport', bodyEl);
      viewportEl.style.height = `${state.height}px`;

      if (!readOnly) {
        handleEl = node('button', {
          type: 'button',
          className: 'dia-resize-handle',
          role: 'separator',
          'aria-orientation': 'horizontal',
          'aria-label': 'Resize diagram height',
          'aria-valuemin': String(MIN_HEIGHT),
          'aria-valuemax': String(MAX_HEIGHT),
          'aria-valuenow': String(state.height),
          title: 'Drag to resize height (double-click to reset)',
          dataset: { diaResize: '' },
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
          className: 'dia-caption-input',
          value: state.caption || '',
          placeholder: 'Add a caption…',
          'aria-label': 'Diagram caption',
          onBlur: () => {
            if ((captionEl?.value || '') !== (state.caption || '')) {
              commitPatch({ caption: captionEl.value || '' }, { preview: false });
              syncAccessibleSummary();
            }
          },
          onKeydown: (e) => {
            e.stopPropagation();
            if (e.key === 'Enter') {
              e.preventDefault();
              if ((captionEl?.value || '') !== (state.caption || '')) {
                commitPatch({ caption: captionEl.value || '' }, { preview: false });
                syncAccessibleSummary();
              }
              ctx.exit('down');
            } else if (e.key === 'ArrowDown') {
              e.preventDefault(); ctx.exit('down');
            } else if (e.key === 'ArrowUp') {
              e.preventDefault(); (handleEl || stageEl)?.focus();
            }
          },
        });
        capWrap = node('div', 'dia-caption-wrap', captionEl);
      } else if (state.caption) {
        capWrap = node('div', 'dia-caption-wrap', node('p', 'dia-caption-text', state.caption));
      }

      wrap.replaceChildren(...[head, paletteEl, kbdHintEl, viewportEl, summaryEl, liveEl, handleEl, capWrap].filter(Boolean));
      renderPalette();
      renderSVG();
      requestAnimationFrame(fitCanvas);
    };

    let lastTheme = ctx.theme || document.documentElement.dataset.theme || 'light';
    ctx.el.append(wrap);
    render();
    if (model && !readOnly && !state._preview_file_id) schedulePreviewUpload();

    return {
      update(nextProps, meta) {
        const next = buildProps(nextProps);
        const nextRO = !!meta?.readOnly;
        const nextTheme = meta?.theme || document.documentElement.dataset.theme || 'light';
        const themeChanged = nextTheme !== lastTheme;
        lastTheme = nextTheme;
        const srcChanged = next.source !== state.source;
        const posChanged = JSON.stringify(next.pos) !== JSON.stringify(state.pos);
        const roChanged = nextRO !== readOnly;
        const emptyChanged = !next.source.trim() !== !state.source.trim();
        state = next;
        readOnly = nextRO;
        if (emptyChanged || roChanged || !viewportEl) {
          parseCurrent(state.source);
          render();
          return;
        }
        if (srcChanged || posChanged) {
          parseCurrent(state.source);
          syncCodeAndCanvas();
        } else if (themeChanged && model) {
          renderSVG();
          if (!readOnly) schedulePreviewUpload();
        }
        applyHeight(state.height, false);
        if (captionEl && document.activeElement !== captionEl && captionEl.value !== state.caption) {
          captionEl.value = state.caption;
        }
        syncAccessibleSummary();
      },
      focus(edge) {
        const target = edge === 'end' ? (captionEl || handleEl || primaryFocusEl) : (primaryFocusEl || stageEl || captionEl);
        if (!target) return false;
        target.focus();
        return true;
      },
      destroy() {
        destroyed = true;
        clearTimeout(codeTimer);
        clearTimeout(previewTimer);
        closeInlineEditor(false);
        if (activeCleanup) activeCleanup();
      },
    };
  },
};
