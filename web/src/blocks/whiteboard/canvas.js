// Metis Whiteboard Canvas Engine: RDP simplification, anchor snapping, hit testing,
// theme-adaptive 2D rendering, and HiDPI PNG export (ADR-030).

export const MAX_ELEMENTS = 2000;
export const OVERFLOW_BYTES = 40960; // Overflow JSON scene to text/plain blob past 40 KiB
export const SNAP_RADIUS = 16;

export const COLOR_KEYS = ['ink', 'accent', 'blue', 'green', 'amber', 'red'];
export const STROKE_PRESETS = [
  ['S', 2],
  ['M', 4],
  ['L', 7],
  ['XL', 12],
];

const r1 = (n) => Math.round((Number(n) || 0) * 10) / 10;
const fin = (v, fb = 0) => (typeof v === 'number' && Number.isFinite(v) ? v : (typeof v === 'string' && v.trim() !== '' && Number.isFinite(Number(v)) ? Number(v) : fb));
const VALID_TYPES = new Set(['pen', 'hi', 'rect', 'ellipse', 'sticky', 'text', 'line', 'arrow']);

export function sanitizeElements(raw) {
  if (!Array.isArray(raw)) return [];
  const out = [];
  for (let i = 0; i < raw.length; i++) {
    const el = raw[i];
    if (!el || typeof el !== 'object' || Array.isArray(el) || !VALID_TYPES.has(el.t)) continue;
    const id = typeof el.id === 'string' && el.id.trim() ? el.id : `e_${i + 1}`;
    const c = typeof el.c === 'string' && COLOR_KEYS.includes(el.c) ? el.c : 'ink';
    const sw = Number.isFinite(Number(el.sw)) && Number(el.sw) > 0 ? Number(el.sw) : undefined;
    if (el.t === 'pen' || el.t === 'hi') {
      if (!Array.isArray(el.pts)) continue;
      const pts = [];
      for (const p of el.pts) {
        if (Array.isArray(p) && p.length >= 2 && Number.isFinite(Number(p[0])) && Number.isFinite(Number(p[1]))) {
          pts.push([r1(Number(p[0])), r1(Number(p[1]))]);
        }
      }
      if (!pts.length) continue;
      out.push({ id, t: el.t, c, ...(sw ? { sw } : {}), pts });
      continue;
    }
    if (isConnector(el)) {
      const bind = (b) => (b && typeof b === 'object' && typeof b.id === 'string' && b.id ? { id: b.id, ...(typeof b.a === 'string' ? { a: b.a } : {}) } : undefined);
      const from = bind(el.from), to = bind(el.to);
      out.push({
        id, t: el.t, c, ...(sw ? { sw } : {}),
        x: r1(fin(el.x, 0)), y: r1(fin(el.y, 0)), x2: r1(fin(el.x2, 0)), y2: r1(fin(el.y2, 0)),
        ...(from ? { from } : {}), ...(to ? { to } : {}),
      });
      continue;
    }
    const text = el.text == null ? undefined : (typeof el.text === 'string' ? el.text : (typeof el.text === 'number' || typeof el.text === 'boolean' ? String(el.text) : ''));
    const fs = el.t === 'text' && Number.isFinite(Number(el.fs)) && Number(el.fs) > 0 ? Number(el.fs) : undefined;
    out.push({
      id, t: el.t, c, ...(sw ? { sw } : {}),
      x: r1(fin(el.x, 0)), y: r1(fin(el.y, 0)),
      w: r1(Math.abs(fin(el.w, el.t === 'sticky' ? 160 : 80))),
      h: r1(Math.abs(fin(el.h, el.t === 'sticky' ? 110 : 40))),
      ...(el.fill ? { fill: true } : {}),
      ...(fs ? { fs } : {}),
      ...(text !== undefined ? { text } : {}),
    });
  }
  return out;
}

export function hashScene(str) {
  let h = 2166136261;
  const s = String(str || '');
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0).toString(36);
}

// Ramer-Douglas-Peucker polyline simplification + 1-decimal coordinate rounding.
export function simplifyPoints(pts, eps = 1.4) {
  if (!pts || pts.length <= 2) return (pts || []).map((p) => [r1(p[0]), r1(p[1])]);
  const sqEps = eps * eps;
  const sqSegDist = (p, a, b) => {
    let x = a[0], y = a[1], dx = b[0] - x, dy = b[1] - y;
    if (dx !== 0 || dy !== 0) {
      const t = ((p[0] - x) * dx + (p[1] - y) * dy) / (dx * dx + dy * dy);
      if (t > 1) { x = b[0]; y = b[1]; }
      else if (t > 0) { x += dx * t; y += dy * t; }
    }
    dx = p[0] - x; dy = p[1] - y;
    return dx * dx + dy * dy;
  };
  const keep = new Uint8Array(pts.length);
  keep[0] = 1;
  keep[pts.length - 1] = 1;
  const stack = [[0, pts.length - 1]];
  while (stack.length) {
    const [first, last] = stack.pop();
    let maxD = 0, idx = -1;
    for (let i = first + 1; i < last; i++) {
      const d = sqSegDist(pts[i], pts[first], pts[last]);
      if (d > maxD) { maxD = d; idx = i; }
    }
    if (maxD > sqEps && idx > first) {
      keep[idx] = 1;
      stack.push([first, idx], [idx, last]);
    }
  }
  const out = [];
  for (let i = 0; i < pts.length; i++) if (keep[i]) out.push([r1(pts[i][0]), r1(pts[i][1])]);
  return out;
}

export function resolvePalette(isDark) {
  const cs = typeof document !== 'undefined' ? getComputedStyle(document.documentElement) : null;
  const g = (v, fb) => cs?.getPropertyValue(v).trim() || fb;
  const bg = g('--bg-elevated', isDark ? '#24221F' : '#FFFFFF');
  const grid = g('--border', isDark ? '#322F2A' : '#E4DFD7');
  const ink = g('--ink-primary', isDark ? '#EDE8E0' : '#1F1E1C');
  const accent = g('--accent', isDark ? '#D46A43' : '#C25934');
  const green = g('--sage', isDark ? '#6EA889' : '#3F6E56');
  const amber = g('--amber', isDark ? '#D2A35B' : '#8C6226');
  const blue = isDark ? '#6BA3E8' : '#2E62A6';
  const red = isDark ? '#E07575' : '#B83B3B';

  return {
    bg,
    grid,
    select: accent,
    snap: green,
    stroke: { ink, accent, blue, green, amber, red },
    tint: {
      ink: isDark ? 'rgba(237,232,224,0.10)' : 'rgba(31,30,28,0.06)',
      accent: g('--accent-tint', isDark ? '#35231C' : '#F6E6DF'),
      blue: isDark ? 'rgba(107,163,232,0.18)' : 'rgba(46,98,166,0.12)',
      green: g('--sage-tint', isDark ? '#1E2E26' : '#E5EFE9'),
      amber: g('--amber-tint', isDark ? '#31281B' : '#F5ECE0'),
      red: isDark ? 'rgba(224,117,117,0.18)' : 'rgba(184,59,59,0.12)',
    },
    hi: {
      ink: isDark ? 'rgba(237,232,224,0.28)' : 'rgba(148,140,128,0.34)',
      accent: isDark ? 'rgba(224,130,96,0.36)' : 'rgba(232,126,86,0.34)',
      blue: isDark ? 'rgba(107,163,232,0.36)' : 'rgba(92,160,245,0.34)',
      green: isDark ? 'rgba(110,168,137,0.36)' : 'rgba(96,196,138,0.36)',
      amber: isDark ? 'rgba(235,196,86,0.36)' : 'rgba(250,210,72,0.48)',
      red: isDark ? 'rgba(224,117,117,0.36)' : 'rgba(240,112,112,0.34)',
    },
  };
}

export function isBoxShape(el) {
  return el && (el.t === 'rect' || el.t === 'ellipse' || el.t === 'sticky');
}

export function isConnector(el) {
  return el && (el.t === 'line' || el.t === 'arrow');
}

export function getShapeAnchors(el) {
  if (!isBoxShape(el)) return [];
  const x = Math.min(el.x, el.x + el.w);
  const y = Math.min(el.y, el.y + el.h);
  const w = Math.abs(el.w), h = Math.abs(el.h);
  const cx = x + w / 2, cy = y + h / 2;
  return [
    { id: el.id, a: 't', x: cx, y },
    { id: el.id, a: 'r', x: x + w, y: cy },
    { id: el.id, a: 'b', x: cx, y: y + h },
    { id: el.id, a: 'l', x, y: cy },
    { id: el.id, a: 'c', x: cx, y: cy },
  ];
}

export function getAnchorPoint(el, anchorName) {
  const found = getShapeAnchors(el).find((p) => p.a === anchorName);
  return found ? { x: found.x, y: found.y } : null;
}

export function findSnapAnchor(elements, wx, wy, radius = SNAP_RADIUS, excludeId = null) {
  let best = null;
  let bestD = radius;
  for (const el of elements || []) {
    if (!isBoxShape(el) || el.id === excludeId) continue;
    for (const pt of getShapeAnchors(el)) {
      const d = Math.hypot(wx - pt.x, wy - pt.y);
      if (d <= bestD) {
        bestD = d;
        best = pt;
      }
    }
  }
  return best;
}

export function resolveConnectorEndpoints(el, byId) {
  let x1 = fin(el?.x, 0), y1 = fin(el?.y, 0), x2 = fin(el?.x2, 0), y2 = fin(el?.y2, 0);
  if (el?.from?.id && byId?.has(el.from.id)) {
    const pt = getAnchorPoint(byId.get(el.from.id), el.from.a || 'c');
    if (pt) { x1 = pt.x; y1 = pt.y; }
  }
  if (el?.to?.id && byId?.has(el.to.id)) {
    const pt = getAnchorPoint(byId.get(el.to.id), el.to.a || 'c');
    if (pt) { x2 = pt.x; y2 = pt.y; }
  }
  return { x1, y1, x2, y2 };
}

export function getElementBounds(el, byId) {
  if (!el || typeof el !== 'object') return { x: 0, y: 0, w: 0, h: 0 };
  if (el.t === 'pen' || el.t === 'hi') {
    const pts = Array.isArray(el.pts) ? el.pts.filter((p) => Array.isArray(p) && p.length >= 2 && Number.isFinite(Number(p[0])) && Number.isFinite(Number(p[1]))) : [];
    if (!pts.length) return { x: 0, y: 0, w: 0, h: 0 };
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const [px, py] of pts) {
      const nx = Number(px), ny = Number(py);
      if (nx < minX) minX = nx;
      if (ny < minY) minY = ny;
      if (nx > maxX) maxX = nx;
      if (ny > maxY) maxY = ny;
    }
    const pad = (el.t === 'hi' ? (fin(el.sw, 4)) * 2.25 : (fin(el.sw, 2)) / 2) + 2;
    return { x: minX - pad, y: minY - pad, w: Math.max(8, maxX - minX + pad * 2), h: Math.max(8, maxY - minY + pad * 2) };
  }
  if (isConnector(el)) {
    const { x1, y1, x2, y2 } = resolveConnectorEndpoints(el, byId);
    const minX = Math.min(x1, x2), minY = Math.min(y1, y2);
    return { x: minX, y: minY, w: Math.max(2, Math.abs(x2 - x1)), h: Math.max(2, Math.abs(y2 - y1)) };
  }
  const ex = fin(el.x, 0), ey = fin(el.y, 0), ew = fin(el.w, 0), eh = fin(el.h, 0);
  const x = Math.min(ex, ex + ew);
  const y = Math.min(ey, ey + eh);
  return { x, y, w: Math.abs(ew), h: Math.abs(eh) };
}

function pointToSegDist(px, py, x1, y1, x2, y2) {
  const dx = x2 - x1, dy = y2 - y1;
  const len2 = dx * dx + dy * dy;
  if (len2 === 0) return Math.hypot(px - x1, py - y1);
  const t = Math.max(0, Math.min(1, ((px - x1) * dx + (py - y1) * dy) / len2));
  return Math.hypot(px - (x1 + t * dx), py - (y1 + t * dy));
}

export function hitTestElement(elements, wx, wy, tol = 7) {
  const safe = (elements || []).filter((e) => e && typeof e === 'object');
  const byId = new Map(safe.map((e) => [e.id, e]));
  // Reverse order so topmost elements win; check ink/shapes before highlighters.
  const ordered = [
    ...safe.filter((e) => e.t !== 'hi').reverse(),
    ...safe.filter((e) => e.t === 'hi').reverse(),
  ];
  for (const el of ordered) {
    if (el.t === 'pen' || el.t === 'hi') {
      const pts = Array.isArray(el.pts) ? el.pts.filter((p) => Array.isArray(p) && p.length >= 2 && Number.isFinite(Number(p[0])) && Number.isFinite(Number(p[1]))) : [];
      const thr = Math.max(tol, (el.t === 'hi' ? (el.sw || 4) * 2.4 : (el.sw || 2) * 0.8) + 4);
      if (pts.length === 1 && Math.hypot(wx - pts[0][0], wy - pts[0][1]) <= thr) return el;
      for (let i = 1; i < pts.length; i++) {
        if (pointToSegDist(wx, wy, pts[i - 1][0], pts[i - 1][1], pts[i][0], pts[i][1]) <= thr) return el;
      }
      continue;
    }
    if (isConnector(el)) {
      const { x1, y1, x2, y2 } = resolveConnectorEndpoints(el, byId);
      if (pointToSegDist(wx, wy, x1, y1, x2, y2) <= Math.max(tol, (el.sw || 2) + 5)) return el;
      continue;
    }
    const b = getElementBounds(el, byId);
    if (el.t === 'ellipse') {
      const rx = Math.max(1, b.w / 2), ry = Math.max(1, b.h / 2);
      const nx = (wx - (b.x + rx)) / rx, ny = (wy - (b.y + ry)) / ry;
      const d = nx * nx + ny * ny;
      if (el.fill || el.text ? d <= 1.15 : Math.abs(Math.sqrt(d) - 1) <= Math.max(0.14, tol / Math.min(rx, ry))) return el;
      continue;
    }
    if (wx >= b.x - tol && wx <= b.x + b.w + tol && wy >= b.y - tol && wy <= b.y + b.h + tol) {
      if (el.t === 'rect' && !el.fill && !el.text && b.w > 24 && b.h > 24) {
        const inner = wx > b.x + tol && wx < b.x + b.w - tol && wy > b.y + tol && wy < b.y + b.h - tol;
        if (inner) continue;
      }
      return el;
    }
  }
  return null;
}

export function getSelectionHandles(el, byId) {
  if (!el || el.t === 'pen' || el.t === 'hi') return [];
  if (isConnector(el)) {
    const { x1, y1, x2, y2 } = resolveConnectorEndpoints(el, byId);
    return [
      { key: 'p1', x: x1, y: y1 },
      { key: 'p2', x: x2, y: y2 },
    ];
  }
  const b = getElementBounds(el, byId);
  const mx = b.x + b.w / 2, my = b.y + b.h / 2;
  return [
    { key: 'nw', x: b.x, y: b.y },
    { key: 'n', x: mx, y: b.y },
    { key: 'ne', x: b.x + b.w, y: b.y },
    { key: 'e', x: b.x + b.w, y: my },
    { key: 'se', x: b.x + b.w, y: b.y + b.h },
    { key: 's', x: mx, y: b.y + b.h },
    { key: 'sw', x: b.x, y: b.y + b.h },
    { key: 'w', x: b.x, y: my },
  ];
}

export function hitTestHandle(el, wx, wy, zoom, byId) {
  const r = 8 / Math.max(0.4, zoom || 1);
  for (const h of getSelectionHandles(el, byId)) {
    if (Math.hypot(wx - h.x, wy - h.y) <= r) return h.key;
  }
  return null;
}

export function extractWhiteboardSearchText(elements, caption) {
  const parts = [];
  for (const el of elements || []) {
    if (el && typeof el === 'object' && el.text != null && String(el.text).trim()) parts.push(String(el.text).trim());
  }
  if (caption != null && String(caption).trim()) parts.push(String(caption).trim());
  return parts.join(' ');
}

function wrapTextLines(ctx, text, maxW) {
  const out = [];
  for (const para of String(text || '').split('\n')) {
    const words = para.split(/\s+/);
    let line = '';
    for (const w of words) {
      const test = line ? `${line} ${w}` : w;
      if (line && ctx.measureText(test).width > maxW) {
        out.push(line);
        line = w;
      } else {
        line = test;
      }
    }
    out.push(line);
  }
  return out;
}

function drawRoundRect(ctx, x, y, w, h, r) {
  const rad = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.arcTo(x + w, y, x + w, y + h, rad);
  ctx.arcTo(x + w, y + h, x, y + h, rad);
  ctx.arcTo(x, y + h, x, y, rad);
  ctx.arcTo(x, y, x + w, y, rad);
  ctx.closePath();
}

function drawStrokePath(ctx, pts) {
  const valid = Array.isArray(pts) ? pts.filter((p) => Array.isArray(p) && p.length >= 2 && Number.isFinite(Number(p[0])) && Number.isFinite(Number(p[1]))) : [];
  if (!valid.length) return;
  ctx.beginPath();
  ctx.moveTo(valid[0][0], valid[0][1]);
  if (valid.length === 1) {
    ctx.lineTo(valid[0][0] + 0.1, valid[0][1] + 0.1);
  } else if (valid.length === 2) {
    ctx.lineTo(valid[1][0], valid[1][1]);
  } else {
    for (let i = 1; i < valid.length - 1; i++) {
      const mx = (valid[i][0] + valid[i + 1][0]) / 2;
      const my = (valid[i][1] + valid[i + 1][1]) / 2;
      ctx.quadraticCurveTo(valid[i][0], valid[i][1], mx, my);
    }
    const last = valid[valid.length - 1];
    ctx.lineTo(last[0], last[1]);
  }
  ctx.stroke();
}

function drawElement(ctx, el, pal, byId) {
  const col = pal.stroke[el.c] || pal.stroke.ink;
  const tint = pal.tint[el.c] || pal.tint.ink;

  if (el.t === 'hi') {
    ctx.save();
    ctx.strokeStyle = pal.hi[el.c] || pal.hi.amber;
    ctx.lineWidth = Math.max(10, (el.sw || 4) * 4.2);
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    drawStrokePath(ctx, el.pts);
    ctx.restore();
    return;
  }

  if (el.t === 'pen') {
    ctx.save();
    ctx.strokeStyle = col;
    ctx.lineWidth = el.sw || 3;
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    drawStrokePath(ctx, el.pts);
    ctx.restore();
    return;
  }

  if (isConnector(el)) {
    const { x1, y1, x2, y2 } = resolveConnectorEndpoints(el, byId);
    ctx.save();
    ctx.strokeStyle = col;
    ctx.fillStyle = col;
    ctx.lineWidth = Math.max(1.5, el.sw || 2);
    ctx.lineCap = 'round';
    ctx.beginPath();
    ctx.moveTo(x1, y1);
    ctx.lineTo(x2, y2);
    ctx.stroke();
    if (el.t === 'arrow') {
      const ang = Math.atan2(y2 - y1, x2 - x1);
      const len = 8 + Math.min(8, (el.sw || 2) * 1.4);
      ctx.beginPath();
      ctx.moveTo(x2, y2);
      ctx.lineTo(x2 - len * Math.cos(ang - 0.42), y2 - len * Math.sin(ang - 0.42));
      ctx.lineTo(x2 - len * Math.cos(ang + 0.42), y2 - len * Math.sin(ang + 0.42));
      ctx.closePath();
      ctx.fill();
    }
    ctx.restore();
    return;
  }

  const b = getElementBounds(el, byId);
  if (el.t === 'rect' || el.t === 'sticky') {
    ctx.save();
    drawRoundRect(ctx, b.x, b.y, b.w, b.h, el.t === 'sticky' ? 8 : 6);
    if (el.t === 'sticky') {
      ctx.fillStyle = pal.tint[el.c] || pal.tint.amber;
      ctx.fill();
      ctx.strokeStyle = col;
      ctx.lineWidth = 1.4;
      ctx.stroke();
    } else {
      if (el.fill) { ctx.fillStyle = tint; ctx.fill(); }
      ctx.strokeStyle = col;
      ctx.lineWidth = Math.max(1.5, (el.sw || 2) * 0.75);
      ctx.stroke();
    }
    if (el.text) {
      ctx.fillStyle = pal.stroke.ink;
      const fs = el.t === 'sticky' ? 13.5 : 13;
      ctx.font = `500 ${fs}px Inter, -apple-system, sans-serif`;
      const lines = wrapTextLines(ctx, el.text, Math.max(24, b.w - 18));
      const lh = fs * 1.35;
      ctx.textAlign = el.t === 'sticky' ? 'left' : 'center';
      ctx.textBaseline = 'middle';
      const totalH = lines.length * lh;
      const startY = el.t === 'sticky' ? b.y + 18 : b.y + b.h / 2 - totalH / 2 + lh / 2;
      const tx = el.t === 'sticky' ? b.x + 12 : b.x + b.w / 2;
      for (let i = 0; i < lines.length; i++) {
        const y = startY + i * lh;
        if (y > b.y + b.h - 6) break;
        ctx.fillText(lines[i], tx, y);
      }
    }
    ctx.restore();
    return;
  }

  if (el.t === 'ellipse') {
    ctx.save();
    ctx.beginPath();
    ctx.ellipse(b.x + b.w / 2, b.y + b.h / 2, Math.max(1, b.w / 2), Math.max(1, b.h / 2), 0, 0, Math.PI * 2);
    if (el.fill) { ctx.fillStyle = tint; ctx.fill(); }
    ctx.strokeStyle = col;
    ctx.lineWidth = Math.max(1.5, (el.sw || 2) * 0.75);
    ctx.stroke();
    if (el.text) {
      ctx.fillStyle = pal.stroke.ink;
      ctx.font = '500 13px Inter, -apple-system, sans-serif';
      const lines = wrapTextLines(ctx, el.text, Math.max(24, b.w * 0.74));
      const lh = 17;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      const startY = b.y + b.h / 2 - ((lines.length - 1) * lh) / 2;
      lines.forEach((ln, i) => ctx.fillText(ln, b.x + b.w / 2, startY + i * lh));
    }
    ctx.restore();
    return;
  }

  if (el.t === 'text') {
    ctx.save();
    ctx.fillStyle = col;
    const fs = el.fs || 15;
    ctx.font = `500 ${fs}px Inter, -apple-system, sans-serif`;
    ctx.textAlign = 'left';
    ctx.textBaseline = 'top';
    const lines = wrapTextLines(ctx, el.text || '', Math.max(40, b.w || 220));
    const lh = fs * 1.35;
    lines.forEach((ln, i) => ctx.fillText(ln, b.x + 2, b.y + 2 + i * lh));
    ctx.restore();
  }
}

export function renderWhiteboardCanvas(ctx, width, height, scene, ui) {
  const { elements: rawElements = [], grid = true, view = { x: 0, y: 0, zoom: 1 } } = scene || {};
  const elements = (Array.isArray(rawElements) ? rawElements : []).filter((e) => e && typeof e === 'object');
  const pal = ui.palette;
  const zoom = view.zoom || 1;
  const vx = view.x || 0, vy = view.y || 0;

  ctx.save();
  ctx.fillStyle = pal.bg;
  ctx.fillRect(0, 0, width, height);

  // Subtle dot grid in world space
  if (grid) {
    const step = 20 * zoom;
    if (step >= 7) {
      ctx.fillStyle = pal.grid;
      const ox = ((vx % step) + step) % step;
      const oy = ((vy % step) + step) % step;
      for (let x = ox; x < width; x += step) {
        for (let y = oy; y < height; y += step) {
          ctx.fillRect(Math.round(x), Math.round(y), 1.5, 1.5);
        }
      }
    }
  }

  ctx.translate(vx, vy);
  ctx.scale(zoom, zoom);

  const byId = new Map(elements.map((e) => [e.id, e]));
  // Pass 1: Highlighters beneath everything so text/ink stays crisp.
  for (const el of elements) if (el.t === 'hi') drawElement(ctx, el, pal, byId);
  // Pass 2: Shapes, stickies, connectors, pen ink, text.
  for (const el of elements) if (el.t !== 'hi') drawElement(ctx, el, pal, byId);
  // Active draft element
  if (ui.draft) drawElement(ctx, ui.draft, pal, byId);

  // Snap anchor targets (when drawing/dragging connectors with snap enabled)
  if (ui.showAnchors) {
    for (const el of elements) {
      if (!isBoxShape(el)) continue;
      for (const pt of getShapeAnchors(el)) {
        const active = ui.snapTarget && ui.snapTarget.id === pt.id && ui.snapTarget.a === pt.a;
        ctx.save();
        ctx.beginPath();
        ctx.arc(pt.x, pt.y, (active ? 6.5 : 4) / zoom, 0, Math.PI * 2);
        ctx.fillStyle = active ? pal.snap : pal.bg;
        ctx.fill();
        ctx.strokeStyle = pal.snap;
        ctx.lineWidth = (active ? 2.2 : 1.4) / zoom;
        ctx.stroke();
        ctx.restore();
      }
    }
  }

  // Selection outlines & handles
  const selIds = ui.selectedIds || new Set();
  if (selIds.size > 0) {
    for (const el of elements) {
      if (!selIds.has(el.id)) continue;
      const b = getElementBounds(el, byId);
      ctx.save();
      ctx.strokeStyle = pal.select;
      ctx.lineWidth = 1.4 / zoom;
      ctx.setLineDash([4 / zoom, 3 / zoom]);
      if (!isConnector(el)) ctx.strokeRect(b.x - 4 / zoom, b.y - 4 / zoom, b.w + 8 / zoom, b.h + 8 / zoom);
      ctx.setLineDash([]);
      if (selIds.size === 1) {
        const hs = 7 / zoom;
        for (const h of getSelectionHandles(el, byId)) {
          ctx.fillStyle = pal.bg;
          ctx.strokeStyle = pal.select;
          ctx.lineWidth = 1.6 / zoom;
          ctx.fillRect(h.x - hs / 2, h.y - hs / 2, hs, hs);
          ctx.strokeRect(h.x - hs / 2, h.y - hs / 2, hs, hs);
        }
      }
      ctx.restore();
    }
  }

  // Marquee selection box
  if (ui.marquee) {
    const m = ui.marquee;
    const x = Math.min(m.x1, m.x2), y = Math.min(m.y1, m.y2);
    const w = Math.abs(m.x2 - m.x1), h = Math.abs(m.y2 - m.y1);
    ctx.save();
    ctx.fillStyle = pal.tint.accent;
    ctx.globalAlpha = 0.35;
    ctx.fillRect(x, y, w, h);
    ctx.globalAlpha = 1;
    ctx.strokeStyle = pal.select;
    ctx.lineWidth = 1.2 / zoom;
    ctx.setLineDash([4 / zoom, 3 / zoom]);
    ctx.strokeRect(x, y, w, h);
    ctx.restore();
  }

  ctx.restore();
}

export function getSceneBounds(elements) {
  const safe = (Array.isArray(elements) ? elements : []).filter((e) => e && typeof e === 'object');
  if (!safe.length) return { x: 0, y: 0, w: 480, h: 280 };
  const byId = new Map(safe.map((e) => [e.id, e]));
  let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
  for (const el of safe) {
    const b = getElementBounds(el, byId);
    if (!Number.isFinite(b.x) || !Number.isFinite(b.y) || !Number.isFinite(b.w) || !Number.isFinite(b.h)) continue;
    if (b.x < minX) minX = b.x;
    if (b.y < minY) minY = b.y;
    if (b.x + b.w > maxX) maxX = b.x + b.w;
    if (b.y + b.h > maxY) maxY = b.y + b.h;
  }
  if (!Number.isFinite(minX)) return { x: 0, y: 0, w: 480, h: 280 };
  return { x: minX, y: minY, w: Math.max(80, maxX - minX), h: Math.max(60, maxY - minY) };
}

export function exportWhiteboardPNG(elements, palette, grid = false) {
  return new Promise((resolve, reject) => {
    try {
      const sb = getSceneBounds(elements);
      const pad = 28;
      const w = Math.max(320, Math.min(2400, Math.ceil(sb.w + pad * 2)));
      const h = Math.max(200, Math.min(2400, Math.ceil(sb.h + pad * 2)));
      const dpr = 2;
      const c = document.createElement('canvas');
      c.width = w * dpr;
      c.height = h * dpr;
      const ctx = c.getContext('2d');
      if (!ctx) { reject(new Error('Canvas 2D unavailable')); return; }
      ctx.scale(dpr, dpr);
      renderWhiteboardCanvas(ctx, w, h, {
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
