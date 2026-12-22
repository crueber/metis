// Metis Diagram Engine: zero-dependency Mermaid-compatible parser, serializer,
// layered auto-layout, and 2D-canvas PNG renderer (ADR-030).

export const MAX_SOURCE_BYTES = 20480;
export const MAX_NODES = 200;
export const MAX_EDGES = 400;
export const MAX_SUBGRAPH_DEPTH = 12;

export const STARTER_TEMPLATES = {
  flowchart: [
    'flowchart TD',
    '  A([Start]) --> B[Request]',
    '  B --> C{Authorized?}',
    '  C -->|Yes| D[Handle]',
    '  C -->|No| E[Reject]',
  ].join('\n'),
  flowchart_lr: [
    'flowchart LR',
    '  A[Client] --> B[API]',
    '  B --> C[(SQLite)]',
  ].join('\n'),
  sequence: [
    'sequenceDiagram',
    '  participant U as User',
    '  participant A as App',
    '  participant D as DB',
    '  U->>A: Open page',
    '  A->>D: Query blocks',
    '  D-->>A: Rows',
    '  A-->>U: Render HTML',
  ].join('\n'),
  state: [
    'stateDiagram-v2',
    '  [*] --> Draft',
    '  Draft --> Review : submit',
    '  Review --> Published : approve',
    '  Review --> Draft : revise',
    '  Published --> [*]',
  ].join('\n'),
};

export function hashString(s) {
  let h = 2166136261;
  const str = String(s || '');
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0).toString(36);
}

const cleanId = (raw) => String(raw || '').replace(/[^A-Za-z0-9_]/g, '_') || 'N';
const unquote = (s) => {
  const t = String(s || '').trim();
  if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) {
    return t.slice(1, -1).replace(/\\"/g, '"');
  }
  return t;
};
const quoteIfNeeded = (s) => {
  const t = String(s ?? '').replace(/\r?\n/g, ' ').trim();
  if (!t) return '""';
  if (/[\[\](){}|"<>\x60;]/.test(t)) return '"' + t.replace(/"/g, '\\"') + '"';
  return t;
};

// Parse a single flowchart node token like: A[Label], B(Round), C{Dec}, D((Circ)), E([Stad]), F[(DB)], or bare A.
function parseFlowNodeToken(raw) {
  const s = raw.trim();
  if (!s) return null;
  const mId = /^([A-Za-z_][A-Za-z0-9_-]*)(.*)$/.exec(s);
  if (!mId) return null;
  const id = mId[1];
  const rest = mId[2].trim();
  if (!rest) return { id, label: null, shape: null };
  const patterns = [
    [/^\(\[(.*)\]\)$/, 'stadium'],
    [/^\[\((.*)\)\]$/, 'db'],
    [/^\(\((.*)\)\)$/, 'circle'],
    [/^\[(.*)\]$/, 'rect'],
    [/^\((.*)\)$/, 'round'],
    [/^\{(.*)\}$/, 'diamond'],
  ];
  for (const [rx, shape] of patterns) {
    const m = rx.exec(rest);
    if (m) return { id, label: unquote(m[1]), shape };
  }
  return null;
}

function splitFlowChain(line) {
  // Split a flowchart statement into alternating node tokens and edge operators.
  const ops = [];
  const parts = [];
  const edgeRx = /\s*(?:--\s+([^->=\n]+?)\s+-->|-\.\s+([^.\n]+?)\s+\.->|==\s+([^=\n]+?)\s+==>|-->\|([^|\n]*)\||-\.->\|([^|\n]*)\||==>\|([^|\n]*)\||---\|([^|\n]*)\||-->|-\.->|==>|---)\s*/g;
  let last = 0;
  let m;
  while ((m = edgeRx.exec(line)) !== null) {
    // Skip matches inside brackets/quotes by checking delimiter balance in prefix.
    const prefix = line.slice(last, m.index);
    if (!isBalanced(prefix)) continue;
    parts.push(prefix.trim());
    const full = m[0].trim();
    let style = 'solid';
    if (full.startsWith('-.')) style = 'dashed';
    else if (full.startsWith('==')) style = 'thick';
    else if (full.startsWith('---')) style = 'line';
    const label = unquote(m[1] || m[2] || m[3] || m[4] || m[5] || m[6] || m[7] || '');
    ops.push({ style, label });
    last = edgeRx.lastIndex;
  }
  parts.push(line.slice(last).trim());
  return { parts, ops };
}

function isBalanced(s) {
  let q = '', d = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (q) {
      if (c === '\\') { i++; continue; }
      if (c === q) q = '';
    } else if (c === '"' || c === "'") {
      q = c;
    } else if (c === '[' || c === '(' || c === '{') {
      d++;
    } else if (c === ']' || c === ')' || c === '}') {
      d--;
    }
  }
  return !q && d === 0;
}

export function parseMermaid(rawSource) {
  const src = String(rawSource || '');
  if (src.length > MAX_SOURCE_BYTES) {
    return { ok: false, error: `Diagram source exceeds ${MAX_SOURCE_BYTES} bytes limit`, line: 1 };
  }
  const rawLines = src.replace(/\r\n?/g, '\n').split('\n');
  let headerIdx = -1;
  let headerLine = '';
  for (let i = 0; i < rawLines.length; i++) {
    const t = rawLines[i].trim();
    if (!t || t.startsWith('%%')) continue;
    headerIdx = i;
    headerLine = t;
    break;
  }
  if (headerIdx < 0) {
    return { ok: false, error: 'Diagram is empty', line: 1 };
  }

  const flowM = /^(?:flowchart|graph)(?:\s+(TD|TB|LR|BT|RL))?\b/i.exec(headerLine);
  if (flowM) return parseFlowchart(rawLines, headerIdx + 1, (flowM[1] || 'TD').toUpperCase());
  if (/^sequenceDiagram\b/i.test(headerLine)) return parseSequence(rawLines, headerIdx + 1);
  if (/^stateDiagram(?:-v2)?\b/i.test(headerLine)) return parseState(rawLines, headerIdx + 1);
  return { ok: false, error: `Unsupported diagram header "${headerLine}". Use flowchart, sequenceDiagram, or stateDiagram-v2.`, line: headerIdx + 1 };
}

function parseFlowchart(lines, startIdx, rawDir) {
  const dir = rawDir === 'TB' ? 'TD' : rawDir;
  const nodes = [];
  const nodeMap = new Map();
  const edges = [];
  const subgraphs = [];
  const sgStack = [];

  const ensureNode = (tok) => {
    if (!tok) return null;
    let n = nodeMap.get(tok.id);
    if (!n) {
      if (nodes.length >= MAX_NODES) return null;
      n = {
        id: tok.id,
        label: tok.label != null ? tok.label : tok.id,
        shape: tok.shape || 'rect',
        subgraph: sgStack.length ? sgStack[sgStack.length - 1] : '',
      };
      nodeMap.set(tok.id, n);
      nodes.push(n);
    } else {
      if (tok.label != null) n.label = tok.label;
      if (tok.shape) n.shape = tok.shape;
      if (!n.subgraph && sgStack.length) n.subgraph = sgStack[sgStack.length - 1];
    }
    return n;
  };

  for (let i = startIdx; i < lines.length; i++) {
    const lineNo = i + 1;
    const raw = lines[i].trim();
    if (!raw || raw.startsWith('%%')) continue;
    if (/^(?:classDef|class|style|linkStyle|click)\b/i.test(raw)) continue;

    if (/^end\b/i.test(raw)) {
      if (!sgStack.length) return { ok: false, error: 'Unexpected "end" without matching subgraph', line: lineNo };
      sgStack.pop();
      continue;
    }

    const sgM = /^subgraph\s+(.+)$/i.exec(raw);
    if (sgM) {
      if (sgStack.length >= MAX_SUBGRAPH_DEPTH) {
        return { ok: false, error: `Subgraph nesting exceeds ${MAX_SUBGRAPH_DEPTH}`, line: lineNo };
      }
      const rest = sgM[1].trim();
      let id = `sg${subgraphs.length + 1}`;
      let title = unquote(rest);
      const idTitleM = /^([A-Za-z_][A-Za-z0-9_-]*)\s*\[(.+)\]$/.exec(rest);
      if (idTitleM) {
        id = idTitleM[1];
        title = unquote(idTitleM[2]);
      }
      subgraphs.push({ id, title });
      sgStack.push(id);
      continue;
    }

    const dirM = /^direction\s+(TD|TB|LR|BT|RL)\b/i.exec(raw);
    if (dirM) continue;

    // Split optional semicolon-delimited statements
    const stmts = raw.split(';').map((s) => s.trim()).filter(Boolean);
    for (const stmt of stmts) {
      const { parts, ops } = splitFlowChain(stmt);
      if (ops.length === 0) {
        const tok = parseFlowNodeToken(parts[0]);
        if (!tok) return { ok: false, error: `Could not parse statement: ${stmt}`, line: lineNo };
        if (!ensureNode(tok)) return { ok: false, error: `Diagram exceeds ${MAX_NODES} nodes limit`, line: lineNo };
      } else {
        for (let k = 0; k < ops.length; k++) {
          const leftTok = parseFlowNodeToken(parts[k]);
          const rightTok = parseFlowNodeToken(parts[k + 1]);
          if (!leftTok || !rightTok) {
            return { ok: false, error: `Invalid edge endpoints in: ${stmt}`, line: lineNo };
          }
          const a = ensureNode(leftTok);
          const b = ensureNode(rightTok);
          if (!a || !b) return { ok: false, error: `Diagram exceeds ${MAX_NODES} nodes limit`, line: lineNo };
          if (edges.length >= MAX_EDGES) return { ok: false, error: `Diagram exceeds ${MAX_EDGES} edges limit`, line: lineNo };
          edges.push({
            id: `e${edges.length + 1}`,
            from: a.id,
            to: b.id,
            label: ops[k].label || '',
            style: ops[k].style || 'solid',
          });
        }
      }
    }
  }

  if (sgStack.length) {
    return { ok: false, error: 'Unclosed subgraph (missing "end")', line: lines.length };
  }
  return { ok: true, model: { kind: 'flowchart', dir, nodes, edges, subgraphs } };
}

function parseState(lines, startIdx) {
  let dir = 'TD';
  const nodes = [];
  const nodeMap = new Map();
  const edges = [];

  const ensureState = (id, label, shape) => {
    let n = nodeMap.get(id);
    if (!n) {
      if (nodes.length >= MAX_NODES) return null;
      n = { id, label: label ?? id, shape: shape || 'state' };
      nodeMap.set(id, n);
      nodes.push(n);
    } else {
      if (label != null && (n.label === n.id || shape === 'state')) n.label = label;
      if (shape && n.shape === 'state') n.shape = shape;
    }
    return n;
  };

  for (let i = startIdx; i < lines.length; i++) {
    const lineNo = i + 1;
    const raw = lines[i].trim();
    if (!raw || raw.startsWith('%%')) continue;

    const dirM = /^direction\s+(TD|TB|LR|BT|RL)\b/i.exec(raw);
    if (dirM) {
      dir = dirM[1].toUpperCase() === 'TB' ? 'TD' : dirM[1].toUpperCase();
      continue;
    }
    const aliasM = /^state\s+"([^"]+)"\s+as\s+([A-Za-z_][A-Za-z0-9_-]*)$/i.exec(raw);
    if (aliasM) {
      if (!ensureState(aliasM[2], aliasM[1], 'state')) {
        return { ok: false, error: `Diagram exceeds ${MAX_NODES} states limit`, line: lineNo };
      }
      continue;
    }
    const edgeM = /^(\[\*\]|[A-Za-z_][A-Za-z0-9_-]*)\s*-->\s*(\[\*\]|[A-Za-z_][A-Za-z0-9_-]*)(?:\s*:\s*(.*))?$/.exec(raw);
    if (edgeM) {
      const fromRaw = edgeM[1];
      const toRaw = edgeM[2];
      const fromId = fromRaw === '[*]' ? '__start' : fromRaw;
      const toId = toRaw === '[*]' ? '__end' : toRaw;
      const a = ensureState(fromId, fromRaw === '[*]' ? '' : fromId, fromRaw === '[*]' ? 'start' : 'state');
      const b = ensureState(toId, toRaw === '[*]' ? '' : toId, toRaw === '[*]' ? 'end' : 'state');
      if (!a || !b) return { ok: false, error: `Diagram exceeds ${MAX_NODES} states limit`, line: lineNo };
      if (edges.length >= MAX_EDGES) return { ok: false, error: `Diagram exceeds ${MAX_EDGES} transitions limit`, line: lineNo };
      edges.push({ id: `e${edges.length + 1}`, from: fromId, to: toId, label: (edgeM[3] || '').trim(), style: 'solid' });
      continue;
    }
    const descM = /^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(.+)$/.exec(raw);
    if (descM) {
      if (!ensureState(descM[1], descM[2].trim(), 'state')) {
        return { ok: false, error: `Diagram exceeds ${MAX_NODES} states limit`, line: lineNo };
      }
      continue;
    }
    const bareM = /^([A-Za-z_][A-Za-z0-9_-]*)$/.exec(raw);
    if (bareM) {
      if (!ensureState(bareM[1], bareM[1], 'state')) {
        return { ok: false, error: `Diagram exceeds ${MAX_NODES} states limit`, line: lineNo };
      }
      continue;
    }
    return { ok: false, error: `Could not parse state line: ${raw}`, line: lineNo };
  }

  return { ok: true, model: { kind: 'state', dir, nodes, edges, subgraphs: [] } };
}

function parseSequence(lines, startIdx) {
  const actors = [];
  const actorMap = new Map();
  const steps = [];
  let frameDepth = 0;

  const ensureActor = (id, label, actorType) => {
    let a = actorMap.get(id);
    if (!a) {
      if (actors.length >= MAX_NODES) return null;
      a = { id, label: label || id, actorType: actorType || 'participant' };
      actorMap.set(id, a);
      actors.push(a);
    } else {
      if (label) a.label = label;
      if (actorType) a.actorType = actorType;
    }
    return a;
  };

  for (let i = startIdx; i < lines.length; i++) {
    const lineNo = i + 1;
    const raw = lines[i].trim();
    if (!raw || raw.startsWith('%%')) continue;
    if (/^(?:autonumber|activate|deactivate)\b/i.test(raw)) continue;

    const pM = /^(participant|actor)\s+([A-Za-z_][A-Za-z0-9_-]*)(?:\s+as\s+(.+))?$/i.exec(raw);
    if (pM) {
      if (!ensureActor(pM[2], pM[3] ? unquote(pM[3]) : pM[2], pM[1].toLowerCase())) {
        return { ok: false, error: `Diagram exceeds ${MAX_NODES} participants limit`, line: lineNo };
      }
      continue;
    }

    const noteM = /^Note\s+(left of|right of|over)\s+([A-Za-z0-9_,\s-]+?)\s*:\s*(.*)$/i.exec(raw);
    if (noteM) {
      const posRaw = noteM[1].toLowerCase();
      const pos = posRaw.startsWith('left') ? 'left' : posRaw.startsWith('right') ? 'right' : 'over';
      const ids = noteM[2].split(',').map((s) => s.trim()).filter(Boolean);
      for (const id of ids) ensureActor(id);
      steps.push({ id: `s${steps.length + 1}`, kind: 'note', pos, actors: ids, text: noteM[3].trim() });
      continue;
    }

    const blkM = /^(alt|opt|loop)\s*(.*)$/i.exec(raw);
    if (blkM) {
      frameDepth++;
      steps.push({ id: `s${steps.length + 1}`, kind: 'frame_start', blockType: blkM[1].toLowerCase(), label: blkM[2].trim() });
      continue;
    }
    const elseM = /^else\s*(.*)$/i.exec(raw);
    if (elseM) {
      if (frameDepth <= 0) return { ok: false, error: '"else" outside alt/opt/loop block', line: lineNo };
      steps.push({ id: `s${steps.length + 1}`, kind: 'frame_else', label: elseM[1].trim() });
      continue;
    }
    if (/^end\b/i.test(raw)) {
      if (frameDepth <= 0) return { ok: false, error: 'Unexpected "end" without matching block', line: lineNo };
      frameDepth--;
      steps.push({ id: `s${steps.length + 1}`, kind: 'frame_end' });
      continue;
    }

    const msgM = /^([A-Za-z_](?:[A-Za-z0-9_]|-(?![->]))*)\s*(-->>|->>|-->|->)\s*[+-]?\s*([A-Za-z_](?:[A-Za-z0-9_]|-(?![->]))*)\s*:\s*(.*)$/.exec(raw);
    if (msgM) {
      if (steps.length >= MAX_EDGES) return { ok: false, error: `Diagram exceeds ${MAX_EDGES} steps limit`, line: lineNo };
      ensureActor(msgM[1]);
      ensureActor(msgM[3]);
      const arrowMap = { '->>': 'solid', '-->>': 'dashed', '->': 'open', '-->': 'open_dashed' };
      steps.push({
        id: `s${steps.length + 1}`,
        kind: 'msg',
        from: msgM[1],
        to: msgM[3],
        style: arrowMap[msgM[2]] || 'solid',
        label: msgM[4].trim(),
      });
      continue;
    }
    return { ok: false, error: `Could not parse sequence line: ${raw}`, line: lineNo };
  }

  if (frameDepth > 0) {
    return { ok: false, error: 'Unclosed alt/opt/loop block (missing "end")', line: lines.length };
  }
  return { ok: true, model: { kind: 'sequence', actors, steps } };
}

function formatFlowNodeDecl(n) {
  const id = cleanId(n.id);
  const lbl = quoteIfNeeded(n.label || id);
  switch (n.shape) {
    case 'round': return `${id}(${lbl})`;
    case 'diamond': return `${id}{${lbl}}`;
    case 'circle': return `${id}((${lbl}))`;
    case 'stadium': return `${id}([${lbl}])`;
    case 'db': return `${id}[(${lbl})]`;
    default: return `${id}[${lbl}]`;
  }
}

export function serializeMermaid(model) {
  if (!model) return '';
  if (model.kind === 'sequence') {
    const out = ['sequenceDiagram'];
    for (const a of model.actors || []) {
      const t = a.actorType === 'actor' ? 'actor' : 'participant';
      out.push(a.label && a.label !== a.id ? `  ${t} ${cleanId(a.id)} as ${a.label}` : `  ${t} ${cleanId(a.id)}`);
    }
    let indent = 2;
    const opMap = { solid: '->>', dashed: '-->>', open: '->', open_dashed: '-->' };
    for (const st of model.steps || []) {
      if (st.kind === 'frame_end') {
        indent = Math.max(2, indent - 2);
        out.push(`${' '.repeat(indent)}end`);
      } else if (st.kind === 'frame_else') {
        out.push(`${' '.repeat(Math.max(2, indent - 2))}else${st.label ? ' ' + st.label : ''}`);
      } else if (st.kind === 'frame_start') {
        out.push(`${' '.repeat(indent)}${st.blockType}${st.label ? ' ' + st.label : ''}`);
        indent += 2;
      } else if (st.kind === 'note') {
        const where = st.pos === 'left' ? 'left of' : st.pos === 'right' ? 'right of' : 'over';
        out.push(`${' '.repeat(indent)}Note ${where} ${(st.actors || []).join(',')}: ${st.text || ''}`);
      } else if (st.kind === 'msg') {
        out.push(`${' '.repeat(indent)}${cleanId(st.from)}${opMap[st.style] || '->>'}${cleanId(st.to)}: ${st.label || ''}`);
      }
    }
    return out.join('\n');
  }

  if (model.kind === 'state') {
    const out = ['stateDiagram-v2'];
    if (model.dir && model.dir !== 'TD') out.push(`  direction ${model.dir}`);
    const referenced = new Set();
    for (const n of model.nodes || []) {
      if (n.shape === 'start' || n.shape === 'end') continue;
      if (n.label && n.label !== n.id) out.push('  state "' + String(n.label).replace(/"/g, '\\"') + '" as ' + cleanId(n.id));
    }
    for (const e of model.edges || []) {
      const f = e.from === '__start' ? '[*]' : cleanId(e.from);
      const t = e.to === '__end' ? '[*]' : cleanId(e.to);
      referenced.add(e.from);
      referenced.add(e.to);
      out.push(e.label ? `  ${f} --> ${t} : ${e.label}` : `  ${f} --> ${t}`);
    }
    for (const n of model.nodes || []) {
      if (n.shape !== 'start' && n.shape !== 'end' && !referenced.has(n.id) && (!n.label || n.label === n.id)) {
        out.push(`  ${cleanId(n.id)}`);
      }
    }
    return out.join('\n');
  }

  // Flowchart
  const out = [`flowchart ${model.dir || 'TD'}`];
  const declared = new Set();
  for (const sg of model.subgraphs || []) {
    const members = (model.nodes || []).filter((n) => n.subgraph === sg.id);
    out.push(`  subgraph ${cleanId(sg.id)}[${quoteIfNeeded(sg.title || sg.id)}]`);
    for (const n of members) {
      out.push(`    ${formatFlowNodeDecl(n)}`);
      declared.add(n.id);
    }
    out.push('  end');
  }
  for (const n of model.nodes || []) {
    if (!declared.has(n.id)) {
      out.push(`  ${formatFlowNodeDecl(n)}`);
      declared.add(n.id);
    }
  }
  const arrowFor = (style, label) => {
    const op = style === 'dashed' ? '-.->' : style === 'thick' ? '==>' : style === 'line' ? '---' : '-->';
    return label ? `${op}|${String(label).replace(/\|/g, '/')}|` : op;
  };
  for (const e of model.edges || []) {
    out.push(`  ${cleanId(e.from)} ${arrowFor(e.style, e.label)} ${cleanId(e.to)}`);
  }
  return out.join('\n');
}

export function extractSearchText(model, caption) {
  const parts = [];
  if (model?.kind === 'sequence') {
    for (const a of model.actors || []) if (a.label) parts.push(a.label);
    for (const st of model.steps || []) {
      if (st.label) parts.push(st.label);
      if (st.text) parts.push(st.text);
    }
  } else if (model) {
    for (const sg of model.subgraphs || []) if (sg.title) parts.push(sg.title);
    for (const n of model.nodes || []) if (n.label) parts.push(n.label);
    for (const e of model.edges || []) if (e.label) parts.push(e.label);
  }
  if (caption) parts.push(caption);
  return parts.map((s) => String(s).trim()).filter(Boolean).join(' ');
}

function measureLabelLines(label, maxChars = 18) {
  const text = String(label || '').trim();
  if (!text) return [''];
  const words = text.split(/\s+/);
  const lines = [];
  let cur = '';
  for (const w of words) {
    if (!cur) cur = w;
    else if (cur.length + 1 + w.length <= maxChars) cur += ' ' + w;
    else { lines.push(cur); cur = w; }
  }
  if (cur) lines.push(cur);
  return lines.slice(0, 3);
}

function nodeSize(n) {
  if (n.shape === 'start' || n.shape === 'end') return { w: 28, h: 28, lines: [''] };
  const lines = measureLabelLines(n.label || n.id, n.shape === 'diamond' ? 14 : 18);
  const maxLen = Math.max(...lines.map((l) => l.length), 4);
  if (n.shape === 'circle') {
    const d = Math.max(58, Math.min(110, maxLen * 8 + 24));
    return { w: d, h: d, lines };
  }
  if (n.shape === 'diamond') {
    const w = Math.max(118, maxLen * 8.5 + 44);
    const h = Math.max(66, lines.length * 18 + 34);
    return { w, h, lines };
  }
  const w = Math.max(108, maxLen * 8 + 32);
  const h = Math.max(44, lines.length * 18 + (n.shape === 'db' ? 28 : 22));
  return { w, h, lines };
}

export function getPortPoint(box, port) {
  const cx = box.x + box.w / 2;
  const cy = box.y + box.h / 2;
  if (port === 'n') return { x: cx, y: box.y };
  if (port === 's') return { x: cx, y: box.y + box.h };
  if (port === 'w') return { x: box.x, y: cy };
  return { x: box.x + box.w, y: cy };
}

function bestPorts(a, b) {
  const acx = a.x + a.w / 2, acy = a.y + a.h / 2;
  const bcx = b.x + b.w / 2, bcy = b.y + b.h / 2;
  const dx = bcx - acx, dy = bcy - acy;
  if (Math.abs(dx) > Math.abs(dy)) {
    return dx >= 0 ? ['e', 'w'] : ['w', 'e'];
  }
  return dy >= 0 ? ['s', 'n'] : ['n', 's'];
}

export function routeEdgePath(a, b) {
  if (a.id === b.id) {
    const x = a.x + a.w, y = a.y + a.h / 2;
    const d = `M ${x} ${y - 8} C ${x + 42} ${y - 36}, ${x + 42} ${y + 36}, ${x} ${y + 8}`;
    return { d, lx: x + 36, ly: y };
  }
  const [p1, p2] = bestPorts(a, b);
  const s = getPortPoint(a, p1);
  const t = getPortPoint(b, p2);
  const dist = Math.hypot(t.x - s.x, t.y - s.y);
  const c = Math.max(28, Math.min(90, dist * 0.36));
  const off = (pt, p) => {
    if (p === 'n') return { x: pt.x, y: pt.y - c };
    if (p === 's') return { x: pt.x, y: pt.y + c };
    if (p === 'w') return { x: pt.x - c, y: pt.y };
    return { x: pt.x + c, y: pt.y };
  };
  const c1 = off(s, p1);
  const c2 = off(t, p2);
  const d = `M ${Math.round(s.x)} ${Math.round(s.y)} C ${Math.round(c1.x)} ${Math.round(c1.y)}, ${Math.round(c2.x)} ${Math.round(c2.y)}, ${Math.round(t.x)} ${Math.round(t.y)}`;
  // Cubic bezier midpoint at t=0.5
  const lx = 0.125 * s.x + 0.375 * c1.x + 0.375 * c2.x + 0.125 * t.x;
  const ly = 0.125 * s.y + 0.375 * c1.y + 0.375 * c2.y + 0.125 * t.y;
  return { d, lx: Math.round(lx), ly: Math.round(ly), s, t, c1, c2 };
}

export function layoutDiagram(model, posOverrides = {}) {
  if (!model) return { kind: 'flowchart', width: 480, height: 260, nodes: [], edges: [], subgraphs: [] };
  if (model.kind === 'sequence') return layoutSequence(model);

  const dir = model.dir || 'TD';
  const horiz = dir === 'LR' || dir === 'RL';
  const rev = dir === 'BT' || dir === 'RL';
  const nodes = model.nodes || [];
  const edges = model.edges || [];

  const sizes = new Map();
  for (const n of nodes) sizes.set(n.id, nodeSize(n));

  // Cycle-safe topological ranking
  const adj = new Map(nodes.map((n) => [n.id, []]));
  const indeg = new Map(nodes.map((n) => [n.id, 0]));
  const visited = new Set(), stack = new Set();
  const dagEdges = [];
  for (const e of edges) {
    if (!adj.has(e.from) || !adj.has(e.to) || e.from === e.to) continue;
    adj.get(e.from).push(e.to);
  }
  const backSet = new Set();
  const dfs = (u) => {
    visited.add(u);
    stack.add(u);
    for (const v of adj.get(u) || []) {
      if (stack.has(v)) backSet.add(`${u}->${v}`);
      else if (!visited.has(v)) dfs(v);
    }
    stack.delete(u);
  };
  for (const n of nodes) if (!visited.has(n.id)) dfs(n.id);

  for (const e of edges) {
    if (!adj.has(e.from) || !adj.has(e.to) || e.from === e.to) continue;
    if (backSet.has(`${e.from}->${e.to}`)) continue;
    dagEdges.push(e);
    indeg.set(e.to, (indeg.get(e.to) || 0) + 1);
  }

  const rank = new Map(nodes.map((n) => [n.id, 0]));
  const queue = nodes.filter((n) => (indeg.get(n.id) || 0) === 0).map((n) => n.id);
  const outDag = new Map(nodes.map((n) => [n.id, []]));
  const inDag = new Map(nodes.map((n) => [n.id, []]));
  for (const e of dagEdges) {
    outDag.get(e.from).push(e.to);
    inDag.get(e.to).push(e.from);
  }
  for (let qi = 0; qi < queue.length; qi++) {
    const u = queue[qi];
    const ru = rank.get(u) || 0;
    for (const v of outDag.get(u) || []) {
      if ((rank.get(v) || 0) < ru + 1) rank.set(v, ru + 1);
      indeg.set(v, (indeg.get(v) || 1) - 1);
      if (indeg.get(v) === 0) queue.push(v);
    }
  }

  const maxRank = Math.max(0, ...rank.values());
  const layers = Array.from({ length: maxRank + 1 }, () => []);
  for (const n of nodes) layers[rank.get(n.id) || 0].push(n.id);

  // 2-pass barycenter crossing reduction
  for (let pass = 0; pass < 2; pass++) {
    for (let r = 1; r <= maxRank; r++) {
      const prevIdx = new Map(layers[r - 1].map((id, i) => [id, i]));
      layers[r].sort((a, b) => {
        const avg = (id) => {
          const ps = (inDag.get(id) || []).map((p) => prevIdx.get(p)).filter((v) => v != null);
          return ps.length ? ps.reduce((s, v) => s + v, 0) / ps.length : 999;
        };
        return avg(a) - avg(b);
      });
    }
  }

  const gapMajor = horiz ? 72 : 66;
  const gapMinor = horiz ? 42 : 48;
  const orderedLayers = rev ? [...layers].reverse() : layers;
  const layerMajorSizes = orderedLayers.map((ids) =>
    Math.max(44, ...ids.map((id) => (horiz ? sizes.get(id).w : sizes.get(id).h)))
  );
  const layerMinorTotals = orderedLayers.map((ids) =>
    ids.reduce((sum, id) => sum + (horiz ? sizes.get(id).h : sizes.get(id).w), 0) + Math.max(0, ids.length - 1) * gapMinor
  );
  const maxMinor = Math.max(220, ...layerMinorTotals);

  const autoPos = new Map();
  let majorCursor = 48;
  for (let li = 0; li < orderedLayers.length; li++) {
    const ids = orderedLayers[li];
    const majorSz = layerMajorSizes[li];
    let minorCursor = 48 + (maxMinor - layerMinorTotals[li]) / 2;
    for (const id of ids) {
      const sz = sizes.get(id);
      if (horiz) {
        const x = Math.round(majorCursor + (majorSz - sz.w) / 2);
        const y = Math.round(minorCursor);
        autoPos.set(id, { x, y });
        minorCursor += sz.h + gapMinor;
      } else {
        const x = Math.round(minorCursor);
        const y = Math.round(majorCursor + (majorSz - sz.h) / 2);
        autoPos.set(id, { x, y });
        minorCursor += sz.w + gapMinor;
      }
    }
    majorCursor += majorSz + gapMajor;
  }

  const laidNodes = nodes.map((n) => {
    const sz = sizes.get(n.id);
    const ov = posOverrides && Array.isArray(posOverrides[n.id]) && posOverrides[n.id].length === 2 ? posOverrides[n.id] : null;
    const base = ov ? { x: Math.round(Number(ov[0]) || 0), y: Math.round(Number(ov[1]) || 0) } : (autoPos.get(n.id) || { x: 48, y: 48 });
    return { ...n, x: base.x, y: base.y, w: sz.w, h: sz.h, lines: sz.lines };
  });
  const byId = new Map(laidNodes.map((n) => [n.id, n]));

  const laidSubgraphs = [];
  for (const sg of model.subgraphs || []) {
    const ms = laidNodes.filter((n) => n.subgraph === sg.id);
    if (!ms.length) continue;
    const minX = Math.min(...ms.map((n) => n.x)) - 22;
    const minY = Math.min(...ms.map((n) => n.y)) - 34;
    const maxX = Math.max(...ms.map((n) => n.x + n.w)) + 22;
    const maxY = Math.max(...ms.map((n) => n.y + n.h)) + 20;
    laidSubgraphs.push({ ...sg, x: minX, y: minY, w: maxX - minX, h: maxY - minY });
  }

  const laidEdges = [];
  for (const e of edges) {
    const a = byId.get(e.from);
    const b = byId.get(e.to);
    if (!a || !b) continue;
    const geom = routeEdgePath(a, b);
    laidEdges.push({ ...e, ...geom });
  }

  const allBoxes = [...laidNodes, ...laidSubgraphs];
  const minX = allBoxes.length ? Math.min(0, ...allBoxes.map((b) => b.x - 36)) : 0;
  const minY = allBoxes.length ? Math.min(0, ...allBoxes.map((b) => b.y - 36)) : 0;
  const maxX = allBoxes.length ? Math.max(460, ...allBoxes.map((b) => b.x + b.w + 48)) : 460;
  const maxY = allBoxes.length ? Math.max(260, ...allBoxes.map((b) => b.y + b.h + 48)) : 260;

  return {
    kind: model.kind,
    dir,
    minX,
    minY,
    width: Math.max(420, maxX - minX),
    height: Math.max(240, maxY - minY),
    nodes: laidNodes,
    edges: laidEdges,
    subgraphs: laidSubgraphs,
  };
}

function layoutSequence(model) {
  const actors = model.actors || [];
  const steps = model.steps || [];
  const colGap = 168;
  const boxW = 122;
  const boxH = 40;
  const topY = 28;
  const laidActors = actors.map((a, idx) => {
    const lines = measureLabelLines(a.label || a.id, 14);
    const w = Math.max(boxW, Math.max(...lines.map((l) => l.length), 4) * 8 + 26);
    const cx = 84 + idx * colGap;
    return { ...a, x: Math.round(cx - w / 2), y: topY, w, h: boxH, cx, lines };
  });
  const actorById = new Map(laidActors.map((a) => [a.id, a]));

  const laidSteps = [];
  const frames = [];
  const frameStack = [];
  let y = topY + boxH + 34;

  for (const st of steps) {
    if (st.kind === 'frame_start') {
      const f = { id: st.id, blockType: st.blockType, label: st.label, y1: y - 14, y2: y + 36, elses: [] };
      frameStack.push(f);
      frames.push(f);
      y += 28;
    } else if (st.kind === 'frame_else') {
      const cur = frameStack[frameStack.length - 1];
      if (cur) cur.elses.push({ y, label: st.label });
      y += 26;
    } else if (st.kind === 'frame_end') {
      const cur = frameStack.pop();
      if (cur) cur.y2 = y + 4;
      y += 20;
    } else if (st.kind === 'note') {
      const target = actorById.get(st.actors?.[0]) || laidActors[0];
      const target2 = st.actors?.[1] ? actorById.get(st.actors[1]) : target;
      if (!target) continue;
      const lines = measureLabelLines(st.text || 'Note', 22);
      const nw = Math.max(120, Math.max(...lines.map((l) => l.length), 6) * 7.5 + 24);
      const nh = Math.max(32, lines.length * 16 + 14);
      let nx = target.cx - nw / 2;
      if (st.pos === 'right') nx = target.cx + 16;
      else if (st.pos === 'left') nx = target.cx - nw - 16;
      else if (target2 && target2 !== target) nx = (target.cx + target2.cx) / 2 - nw / 2;
      laidSteps.push({ ...st, x: Math.round(nx), y: Math.round(y - 8), w: Math.round(nw), h: Math.round(nh), lines });
      y += nh + 18;
    } else if (st.kind === 'msg') {
      const a = actorById.get(st.from);
      const b = actorById.get(st.to);
      if (!a || !b) continue;
      const self = a.id === b.id;
      laidSteps.push({ ...st, x1: a.cx, x2: b.cx, y, self });
      y += self ? 52 : 44;
    }
  }

  const footY = y + 12;
  const minX = 0;
  const minY = 0;
  const width = Math.max(460, laidActors.length ? laidActors[laidActors.length - 1].x + laidActors[laidActors.length - 1].w + 64 : 460);
  const height = Math.max(240, footY + boxH + 28);
  const frameX1 = laidActors.length ? Math.max(16, laidActors[0].x - 12) : 20;
  const frameX2 = laidActors.length ? laidActors[laidActors.length - 1].x + laidActors[laidActors.length - 1].w + 12 : width - 20;
  for (const f of frames) {
    f.x = frameX1;
    f.w = Math.max(160, frameX2 - frameX1);
    if (f.y2 < f.y1 + 36) f.y2 = footY - 8;
  }

  return { kind: 'sequence', minX, minY, width, height, actors: laidActors, steps: laidSteps, frames, footY };
}

// Pure 2D-canvas PNG exporter (zero SVG-to-image tainting across WKWebView/Safari/Chromium).
export function renderLayoutToPNG(layout, palette) {
  return new Promise((resolve, reject) => {
    try {
      const pad = 20;
      const w = Math.max(320, Math.min(2400, Math.ceil((layout.width || 480) + pad * 2)));
      const h = Math.max(180, Math.min(2400, Math.ceil((layout.height || 260) + pad * 2)));
      const dpr = 2;
      const canvas = document.createElement('canvas');
      canvas.width = w * dpr;
      canvas.height = h * dpr;
      const ctx = canvas.getContext('2d');
      if (!ctx) { reject(new Error('Canvas 2D unavailable')); return; }

      const pal = {
        bg: palette?.bg || '#FFFFFF',
        card: palette?.card || '#FCFBF9',
        sidebar: palette?.sidebar || '#F2EFEA',
        border: palette?.border || '#D5CEC3',
        ink: palette?.ink || '#1F1E1C',
        muted: palette?.muted || '#6B665E',
        accent: palette?.accent || '#C25934',
        accentTint: palette?.accentTint || '#F6E6DF',
        noteBg: palette?.noteBg || '#F5ECE0',
        noteBorder: palette?.noteBorder || '#8C6226',
      };

      ctx.scale(dpr, dpr);
      ctx.fillStyle = pal.bg;
      ctx.fillRect(0, 0, w, h);
      ctx.translate(pad - (layout.minX || 0), pad - (layout.minY || 0));
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';

      const drawRoundRect = (x, y, rw, rh, r) => {
        const rad = Math.min(r, rw / 2, rh / 2);
        ctx.beginPath();
        ctx.moveTo(x + rad, y);
        ctx.arcTo(x + rw, y, x + rw, y + rh, rad);
        ctx.arcTo(x + rw, y + rh, x, y + rh, rad);
        ctx.arcTo(x, y + rh, x, y, rad);
        ctx.arcTo(x, y, x + rw, y, rad);
        ctx.closePath();
      };

      const drawArrowHead = (x, y, angle, open) => {
        const len = 9;
        ctx.save();
        ctx.translate(x, y);
        ctx.rotate(angle);
        ctx.beginPath();
        ctx.moveTo(0, 0);
        ctx.lineTo(-len, -4.5);
        if (!open) ctx.lineTo(-len, 4.5);
        else { ctx.moveTo(0, 0); ctx.lineTo(-len, 4.5); }
        if (!open) { ctx.closePath(); ctx.fillStyle = pal.muted; ctx.fill(); }
        else { ctx.strokeStyle = pal.muted; ctx.lineWidth = 1.6; ctx.stroke(); }
        ctx.restore();
      };

      if (layout.kind === 'sequence') {
        for (const f of layout.frames || []) {
          drawRoundRect(f.x, f.y1, f.w, f.y2 - f.y1, 6);
          ctx.fillStyle = pal.sidebar;
          ctx.globalAlpha = 0.45;
          ctx.fill();
          ctx.globalAlpha = 1;
          ctx.strokeStyle = pal.border;
          ctx.lineWidth = 1.2;
          ctx.stroke();
          ctx.font = '600 11px Inter, -apple-system, sans-serif';
          ctx.fillStyle = pal.accent;
          ctx.textAlign = 'left';
          ctx.fillText(`${f.blockType}${f.label ? ': ' + f.label : ''}`, f.x + 8, f.y1 + 11);
          ctx.textAlign = 'center';
          for (const el of f.elses || []) {
            ctx.save();
            ctx.setLineDash([4, 4]);
            ctx.beginPath();
            ctx.moveTo(f.x, el.y);
            ctx.lineTo(f.x + f.w, el.y);
            ctx.strokeStyle = pal.border;
            ctx.stroke();
            ctx.restore();
          }
        }
        for (const a of layout.actors || []) {
          ctx.save();
          ctx.setLineDash([4, 4]);
          ctx.beginPath();
          ctx.moveTo(a.cx, a.y + a.h);
          ctx.lineTo(a.cx, layout.footY);
          ctx.strokeStyle = pal.border;
          ctx.lineWidth = 1.4;
          ctx.stroke();
          ctx.restore();
          for (const by of [a.y, layout.footY]) {
            drawRoundRect(a.x, by, a.w, a.h, a.actorType === 'actor' ? 18 : 6);
            ctx.fillStyle = pal.card;
            ctx.fill();
            ctx.strokeStyle = pal.border;
            ctx.lineWidth = 1.5;
            ctx.stroke();
            ctx.fillStyle = pal.ink;
            ctx.font = '500 12.5px Inter, -apple-system, sans-serif';
            a.lines.forEach((ln, idx) => ctx.fillText(ln, a.cx, by + a.h / 2 + (idx - (a.lines.length - 1) / 2) * 15));
          }
        }
        for (const st of layout.steps || []) {
          if (st.kind === 'note') {
            drawRoundRect(st.x, st.y, st.w, st.h, 5);
            ctx.fillStyle = pal.noteBg;
            ctx.fill();
            ctx.strokeStyle = pal.noteBorder;
            ctx.lineWidth = 1.2;
            ctx.stroke();
            ctx.fillStyle = pal.ink;
            ctx.font = '12px Inter, -apple-system, sans-serif';
            st.lines.forEach((ln, idx) => ctx.fillText(ln, st.x + st.w / 2, st.y + st.h / 2 + (idx - (st.lines.length - 1) / 2) * 15));
          } else if (st.kind === 'msg') {
            ctx.save();
            if (st.style === 'dashed' || st.style === 'open_dashed') ctx.setLineDash([5, 4]);
            ctx.strokeStyle = pal.muted;
            ctx.lineWidth = 1.6;
            ctx.beginPath();
            if (st.self) {
              ctx.moveTo(st.x1, st.y);
              ctx.lineTo(st.x1 + 38, st.y);
              ctx.lineTo(st.x1 + 38, st.y + 24);
              ctx.lineTo(st.x1 + 2, st.y + 24);
              ctx.stroke();
              ctx.restore();
              drawArrowHead(st.x1 + 2, st.y + 24, Math.PI, st.style.startsWith('open'));
              if (st.label) {
                ctx.fillStyle = pal.ink;
                ctx.font = '12px Inter, -apple-system, sans-serif';
                ctx.textAlign = 'left';
                ctx.fillText(st.label, st.x1 + 44, st.y + 12);
                ctx.textAlign = 'center';
              }
            } else {
              const dir = st.x2 >= st.x1 ? 1 : -1;
              ctx.moveTo(st.x1, st.y);
              ctx.lineTo(st.x2 - dir * 3, st.y);
              ctx.stroke();
              ctx.restore();
              drawArrowHead(st.x2 - dir * 2, st.y, dir > 0 ? 0 : Math.PI, st.style.startsWith('open'));
              if (st.label) {
                ctx.fillStyle = pal.ink;
                ctx.font = '12px Inter, -apple-system, sans-serif';
                ctx.fillText(st.label, (st.x1 + st.x2) / 2, st.y - 10);
              }
            }
          }
        }
      } else {
        for (const sg of layout.subgraphs || []) {
          drawRoundRect(sg.x, sg.y, sg.w, sg.h, 8);
          ctx.fillStyle = pal.sidebar;
          ctx.fill();
          ctx.save();
          ctx.setLineDash([5, 4]);
          ctx.strokeStyle = pal.border;
          ctx.lineWidth = 1.2;
          ctx.stroke();
          ctx.restore();
          ctx.fillStyle = pal.muted;
          ctx.font = '600 11.5px Inter, -apple-system, sans-serif';
          ctx.textAlign = 'left';
          ctx.fillText(sg.title || sg.id, sg.x + 10, sg.y + 15);
          ctx.textAlign = 'center';
        }
        for (const e of layout.edges || []) {
          ctx.save();
          ctx.strokeStyle = pal.muted;
          ctx.lineWidth = e.style === 'thick' ? 2.8 : 1.6;
          if (e.style === 'dashed') ctx.setLineDash([5, 4]);
          ctx.beginPath();
          if (e.from === e.to && e.s == null) {
            const p = new Path2D(e.d);
            ctx.stroke(p);
          } else if (e.s && e.t && e.c1 && e.c2) {
            ctx.moveTo(e.s.x, e.s.y);
            ctx.bezierCurveTo(e.c1.x, e.c1.y, e.c2.x, e.c2.y, e.t.x, e.t.y);
            ctx.stroke();
          }
          ctx.restore();
          if (e.style !== 'line' && e.t && e.c2) {
            drawArrowHead(e.t.x, e.t.y, Math.atan2(e.t.y - e.c2.y, e.t.x - e.c2.x), false);
          }
          if (e.label) {
            ctx.font = '11.5px Inter, -apple-system, sans-serif';
            const tw = ctx.measureText(e.label).width + 12;
            drawRoundRect(e.lx - tw / 2, e.ly - 10, tw, 20, 4);
            ctx.fillStyle = pal.bg;
            ctx.fill();
            ctx.fillStyle = pal.muted;
            ctx.fillText(e.label, e.lx, e.ly);
          }
        }
        for (const n of layout.nodes || []) {
          const cx = n.x + n.w / 2, cy = n.y + n.h / 2;
          ctx.fillStyle = n.shape === 'diamond' ? pal.accentTint : pal.card;
          ctx.strokeStyle = n.shape === 'diamond' ? pal.accent : pal.border;
          ctx.lineWidth = 1.6;
          if (n.shape === 'start' || n.shape === 'end') {
            ctx.beginPath();
            ctx.arc(cx, cy, 10, 0, Math.PI * 2);
            ctx.fillStyle = pal.ink;
            ctx.fill();
            if (n.shape === 'end') {
              ctx.beginPath();
              ctx.arc(cx, cy, 14, 0, Math.PI * 2);
              ctx.strokeStyle = pal.ink;
              ctx.stroke();
            }
            continue;
          }
          if (n.shape === 'diamond') {
            ctx.beginPath();
            ctx.moveTo(cx, n.y);
            ctx.lineTo(n.x + n.w, cy);
            ctx.lineTo(cx, n.y + n.h);
            ctx.lineTo(n.x, cy);
            ctx.closePath();
            ctx.fill();
            ctx.stroke();
          } else if (n.shape === 'circle') {
            ctx.beginPath();
            ctx.arc(cx, cy, n.w / 2, 0, Math.PI * 2);
            ctx.fill();
            ctx.stroke();
          } else if (n.shape === 'db') {
            const ry = 8;
            ctx.beginPath();
            ctx.ellipse(cx, n.y + ry, n.w / 2, ry, 0, 0, Math.PI * 2);
            ctx.fill();
            ctx.fillRect(n.x, n.y + ry, n.w, n.h - ry * 2);
            ctx.beginPath();
            ctx.ellipse(cx, n.y + n.h - ry, n.w / 2, ry, 0, 0, Math.PI);
            ctx.fill();
            ctx.stroke();
            ctx.beginPath();
            ctx.moveTo(n.x, n.y + ry);
            ctx.lineTo(n.x, n.y + n.h - ry);
            ctx.moveTo(n.x + n.w, n.y + ry);
            ctx.lineTo(n.x + n.w, n.y + n.h - ry);
            ctx.stroke();
            ctx.beginPath();
            ctx.ellipse(cx, n.y + ry, n.w / 2, ry, 0, 0, Math.PI * 2);
            ctx.stroke();
          } else {
            const r = n.shape === 'stadium' ? n.h / 2 : (n.shape === 'round' || n.shape === 'state' ? 12 : 6);
            drawRoundRect(n.x, n.y, n.w, n.h, r);
            ctx.fill();
            ctx.stroke();
          }
          ctx.fillStyle = pal.ink;
          ctx.font = '500 12.5px Inter, -apple-system, sans-serif';
          n.lines.forEach((ln, idx) => ctx.fillText(ln, cx, cy + (idx - (n.lines.length - 1) / 2) * 16));
        }
      }

      canvas.toBlob((blob) => {
        if (blob) resolve(blob);
        else reject(new Error('PNG export failed'));
      }, 'image/png');
    } catch (err) {
      reject(err);
    }
  });
}

function escSvg(s) {
  return String(s ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function renderLayoutToSVG(layout, palette) {
  const pad = 20;
  const minX = Math.round((layout?.minX || 0) - pad);
  const minY = Math.round((layout?.minY || 0) - pad);
  const w = Math.max(320, Math.ceil((layout?.width || 480) + pad * 2));
  const h = Math.max(180, Math.ceil((layout?.height || 260) + pad * 2));
  const pal = {
    bg: palette?.bg || '#FFFFFF',
    card: palette?.card || '#FCFBF9',
    sidebar: palette?.sidebar || '#F2EFEA',
    border: palette?.border || '#D5CEC3',
    ink: palette?.ink || '#1F1E1C',
    muted: palette?.muted || '#6B665E',
    accent: palette?.accent || '#C25934',
    accentTint: palette?.accentTint || '#F6E6DF',
    noteBg: palette?.noteBg || '#F5ECE0',
    noteBorder: palette?.noteBorder || '#8C6226',
  };
  const font = 'Inter, -apple-system, BlinkMacSystemFont, sans-serif';
  const out = [
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${minX} ${minY} ${w} ${h}" width="${w}" height="${h}">`,
    `<defs>`,
    `<marker id="dia-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">`,
    `<path d="M 0 1 L 10 5 L 0 9 z" fill="${escSvg(pal.muted)}"/>`,
    `</marker>`,
    `<marker id="dia-arrow-open" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">`,
    `<path d="M 1 1 L 9 5 L 1 9" fill="none" stroke="${escSvg(pal.muted)}" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/>`,
    `</marker>`,
    `</defs>`,
    `<rect x="${minX}" y="${minY}" width="${w}" height="${h}" fill="${escSvg(pal.bg)}"/>`,
  ];

  if (layout?.kind === 'sequence') {
    for (const f of layout.frames || []) {
      const fh = Math.max(24, (f.y2 || f.y1 + 36) - f.y1);
      out.push(`<rect x="${f.x}" y="${f.y1}" width="${f.w}" height="${fh}" rx="6" fill="${escSvg(pal.sidebar)}" fill-opacity="0.45" stroke="${escSvg(pal.border)}" stroke-width="1.2"/>`);
      out.push(`<text x="${f.x + 8}" y="${f.y1 + 14}" font-family="${font}" font-size="11" font-weight="600" fill="${escSvg(pal.accent)}" text-anchor="start" dominant-baseline="central">${escSvg(`${f.blockType}${f.label ? ': ' + f.label : ''}`)}</text>`);
      for (const el of f.elses || []) {
        out.push(`<line x1="${f.x}" y1="${el.y}" x2="${f.x + f.w}" y2="${el.y}" stroke="${escSvg(pal.border)}" stroke-width="1.2" stroke-dasharray="4 4"/>`);
        if (el.label) {
          out.push(`<text x="${f.x + 8}" y="${el.y + 13}" font-family="${font}" font-size="11" font-weight="600" fill="${escSvg(pal.accent)}" text-anchor="start" dominant-baseline="central">${escSvg(`else: ${el.label}`)}</text>`);
        }
      }
    }
    for (const a of layout.actors || []) {
      out.push(`<line x1="${a.cx}" y1="${a.y + a.h}" x2="${a.cx}" y2="${layout.footY}" stroke="${escSvg(pal.border)}" stroke-width="1.4" stroke-dasharray="4 4"/>`);
      const rx = a.actorType === 'actor' ? 18 : 6;
      for (const by of [a.y, layout.footY]) {
        out.push(`<rect x="${a.x}" y="${by}" width="${a.w}" height="${a.h}" rx="${rx}" fill="${escSvg(pal.card)}" stroke="${escSvg(pal.border)}" stroke-width="1.5"/>`);
        (a.lines || []).forEach((ln, idx) => {
          const ly = by + a.h / 2 + (idx - (a.lines.length - 1) / 2) * 15;
          out.push(`<text x="${a.cx}" y="${ly}" font-family="${font}" font-size="12.5" font-weight="500" fill="${escSvg(pal.ink)}" text-anchor="middle" dominant-baseline="central">${escSvg(ln)}</text>`);
        });
      }
    }
    for (const st of layout.steps || []) {
      if (st.kind === 'note') {
        out.push(`<rect x="${st.x}" y="${st.y}" width="${st.w}" height="${st.h}" rx="5" fill="${escSvg(pal.noteBg)}" stroke="${escSvg(pal.noteBorder)}" stroke-width="1.2"/>`);
        (st.lines || []).forEach((ln, idx) => {
          const ly = st.y + st.h / 2 + (idx - (st.lines.length - 1) / 2) * 15;
          out.push(`<text x="${st.x + st.w / 2}" y="${ly}" font-family="${font}" font-size="12" fill="${escSvg(pal.ink)}" text-anchor="middle" dominant-baseline="central">${escSvg(ln)}</text>`);
        });
      } else if (st.kind === 'msg') {
        const open = String(st.style || '').startsWith('open');
        const dashed = st.style === 'dashed' || st.style === 'open_dashed';
        const dashAttr = dashed ? ' stroke-dasharray="5 4"' : '';
        const marker = open ? 'url(#dia-arrow-open)' : 'url(#dia-arrow)';
        const d = st.self
          ? `M ${st.x1} ${st.y} L ${st.x1 + 38} ${st.y} L ${st.x1 + 38} ${st.y + 24} L ${st.x1 + 3} ${st.y + 24}`
          : `M ${st.x1} ${st.y} L ${st.x2} ${st.y}`;
        out.push(`<path d="${d}" fill="none" stroke="${escSvg(pal.muted)}" stroke-width="1.6"${dashAttr} marker-end="${marker}"/>`);
        if (st.label) {
          const lx = st.self ? st.x1 + 48 : (st.x1 + st.x2) / 2;
          const ly = st.self ? st.y + 12 : st.y - 10;
          const anchor = st.self ? 'start' : 'middle';
          out.push(`<text x="${lx}" y="${ly}" font-family="${font}" font-size="12" fill="${escSvg(pal.ink)}" text-anchor="${anchor}" dominant-baseline="central">${escSvg(st.label)}</text>`);
        }
      }
    }
  } else if (layout) {
    for (const sg of layout.subgraphs || []) {
      out.push(`<rect x="${sg.x}" y="${sg.y}" width="${sg.w}" height="${sg.h}" rx="8" fill="${escSvg(pal.sidebar)}" stroke="${escSvg(pal.border)}" stroke-width="1.2" stroke-dasharray="5 4"/>`);
      out.push(`<text x="${sg.x + 12}" y="${sg.y + 16}" font-family="${font}" font-size="11.5" font-weight="600" fill="${escSvg(pal.muted)}" text-anchor="start" dominant-baseline="central">${escSvg(sg.title || sg.id)}</text>`);
    }
    for (const e of layout.edges || []) {
      const sw = e.style === 'thick' ? '2.8' : '1.6';
      const dashAttr = e.style === 'dashed' ? ' stroke-dasharray="5 4"' : '';
      const markerAttr = e.style === 'line' ? '' : ' marker-end="url(#dia-arrow)"';
      out.push(`<path d="${escSvg(e.d)}" fill="none" stroke="${escSvg(pal.muted)}" stroke-width="${sw}"${dashAttr}${markerAttr}/>`);
      if (e.label) {
        const lw = Math.max(36, e.label.length * 7.2 + 14);
        out.push(`<rect x="${e.lx - lw / 2}" y="${e.ly - 10}" width="${lw}" height="20" rx="4" fill="${escSvg(pal.bg)}"/>`);
        out.push(`<text x="${e.lx}" y="${e.ly}" font-family="${font}" font-size="11.5" fill="${escSvg(pal.muted)}" text-anchor="middle" dominant-baseline="central">${escSvg(e.label)}</text>`);
      }
    }
    for (const n of layout.nodes || []) {
      const cx = n.x + n.w / 2;
      const cy = n.y + n.h / 2;
      const fill = n.shape === 'diamond' ? pal.accentTint : pal.card;
      const stroke = n.shape === 'diamond' ? pal.accent : pal.border;
      if (n.shape === 'start' || n.shape === 'end') {
        if (n.shape === 'end') {
          out.push(`<circle cx="${cx}" cy="${cy}" r="14" fill="none" stroke="${escSvg(pal.ink)}" stroke-width="1.6"/>`);
        }
        out.push(`<circle cx="${cx}" cy="${cy}" r="10" fill="${escSvg(pal.ink)}"/>`);
        continue;
      }
      if (n.shape === 'diamond') {
        out.push(`<polygon points="${cx},${n.y} ${n.x + n.w},${cy} ${cx},${n.y + n.h} ${n.x},${cy}" fill="${escSvg(fill)}" stroke="${escSvg(stroke)}" stroke-width="1.6"/>`);
      } else if (n.shape === 'circle') {
        out.push(`<circle cx="${cx}" cy="${cy}" r="${n.w / 2}" fill="${escSvg(fill)}" stroke="${escSvg(stroke)}" stroke-width="1.6"/>`);
      } else if (n.shape === 'db') {
        const ry = 8;
        out.push(`<path d="M ${n.x} ${n.y + ry} L ${n.x} ${n.y + n.h - ry} A ${n.w / 2} ${ry} 0 0 0 ${n.x + n.w} ${n.y + n.h - ry} L ${n.x + n.w} ${n.y + ry} Z" fill="${escSvg(fill)}" stroke="${escSvg(stroke)}" stroke-width="1.6"/>`);
        out.push(`<ellipse cx="${cx}" cy="${n.y + ry}" rx="${n.w / 2}" ry="${ry}" fill="${escSvg(fill)}" stroke="${escSvg(stroke)}" stroke-width="1.6"/>`);
      } else {
        const rx = n.shape === 'stadium' ? n.h / 2 : (n.shape === 'round' || n.shape === 'state' ? 12 : 6);
        out.push(`<rect x="${n.x}" y="${n.y}" width="${n.w}" height="${n.h}" rx="${rx}" fill="${escSvg(fill)}" stroke="${escSvg(stroke)}" stroke-width="1.6"/>`);
      }
      (n.lines || []).forEach((ln, idx) => {
        const ly = cy + (idx - (n.lines.length - 1) / 2) * 16;
        out.push(`<text x="${cx}" y="${ly}" font-family="${font}" font-size="12.5" font-weight="500" fill="${escSvg(pal.ink)}" text-anchor="middle" dominant-baseline="central">${escSvg(ln)}</text>`);
      });
    }
  }

  out.push('</svg>');
  return out.join('');
}
