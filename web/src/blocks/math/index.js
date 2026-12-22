// Lazy LaTeX math renderer and editor controls (matches internal/block/math.go).
import { btn, clearChildren, el, focusElement } from '../../js/dom.js';

const MAX_DEPTH = 16;

const OPERATORS = {
  sum: '∑',
  int: '∫',
  prod: '∏',
  lim: 'lim',
};

const SYMBOLS = {
  // Lowercase Greek
  alpha: 'α', beta: 'β', gamma: 'γ', delta: 'δ', epsilon: 'ε', varepsilon: 'ε',
  zeta: 'ζ', eta: 'η', theta: 'θ', vartheta: 'ϑ', iota: 'ι', kappa: 'κ',
  lambda: 'λ', mu: 'μ', nu: 'ν', xi: 'ξ', omicron: 'ο', pi: 'π', varpi: 'ϖ',
  rho: 'ρ', varrho: 'ϱ', sigma: 'σ', varsigma: 'ς', tau: 'τ', upsilon: 'υ',
  phi: 'φ', varphi: 'ϕ', chi: 'χ', psi: 'ψ', omega: 'ω',
  // Uppercase Greek
  Alpha: 'Α', Beta: 'Β', Gamma: 'Γ', Delta: 'Δ', Epsilon: 'Ε', Zeta: 'Ζ',
  Eta: 'Η', Theta: 'Θ', Iota: 'Ι', Kappa: 'Κ', Lambda: 'Λ', Mu: 'Μ', Nu: 'Ν',
  Xi: 'Ξ', Omicron: 'Ο', Pi: 'Π', Rho: 'Ρ', Sigma: 'Σ', Tau: 'Τ', Upsilon: 'Υ',
  Phi: 'Φ', Chi: 'Χ', Psi: 'Ψ', Omega: 'Ω',
  // Operators, relations, arrows, sets, logic
  pm: '±', mp: '∓', times: '×', div: '÷', cdot: '·', oplus: '⊕', otimes: '⊗',
  leq: '≤', le: '≤', geq: '≥', ge: '≥', neq: '≠', ne: '≠',
  approx: '≈', equiv: '≡', sim: '∼', propto: '∝', infty: '∞',
  partial: '∂', nabla: '∇',
  rightarrow: '→', to: '→', leftarrow: '←',
  Rightarrow: '⇒', Leftarrow: '⇐',
  leftrightarrow: '↔', Leftrightarrow: '⇔',
  in: '∈', notin: '∉', subset: '⊂', subseteq: '⊆', supset: '⊃', supseteq: '⊇',
  cup: '∪', cap: '∩', emptyset: '∅', forall: '∀', exists: '∃',
  ldots: '…', dots: '…', cdots: '⋯', deg: '°',
};

const DELIMS = {
  langle: '⟨', rangle: '⟩',
  lfloor: '⌊', rfloor: '⌋',
  lceil: '⌈', rceil: '⌉',
  lbrace: '{', rbrace: '}',
};

const isLetter = (code) => (code >= 65 && code <= 90) || (code >= 97 && code <= 122);
const hasOwn = (obj, k) => Object.prototype.hasOwnProperty.call(obj, k);

function makeParser(src) {
  const len = src.length;
  let pos = 0;

  const eof = () => pos >= len;
  const peek = () => src.charCodeAt(pos);
  const nextUnit = () => {
    const cp = src.codePointAt(pos);
    pos += cp > 0xffff ? 2 : 1;
    return String.fromCodePoint(cp);
  };
  const skipSpaces = () => {
    while (pos < len && /\s/.test(src[pos])) pos++;
  };
  const readWord = () => {
    const start = pos;
    while (pos < len && isLetter(src.charCodeAt(pos))) pos++;
    return src.slice(start, pos);
  };
  const appendText = (parent, text) => {
    if (text) parent.append(document.createTextNode(text));
  };

  const readRawBraceGroup = () => {
    if (eof() || peek() !== 123) return '';
    pos++;
    const start = pos;
    let nest = 1;
    while (!eof() && nest > 0) {
      const ch = peek();
      if (ch === 92 && pos + 1 < len) {
        pos += 2;
        continue;
      }
      if (ch === 123) nest++;
      else if (ch === 125) {
        nest--;
        if (nest === 0) {
          const raw = src.slice(start, pos);
          pos++;
          return raw;
        }
      }
      pos++;
    }
    return src.slice(start, pos);
  };

  const readTextArg = () => {
    skipSpaces();
    if (eof()) return '';
    if (peek() !== 123) return nextUnit();
    pos++;
    let out = '';
    let nest = 1;
    while (!eof() && nest > 0) {
      const ch = peek();
      if (ch === 92 && pos + 1 < len) {
        const nx = src[pos + 1];
        if (nx === '{' || nx === '}' || nx === '\\') {
          out += nx;
          pos += 2;
          continue;
        }
      }
      if (ch === 123) {
        nest++;
        out += '{';
        pos++;
        continue;
      }
      if (ch === 125) {
        nest--;
        pos++;
        if (nest > 0) out += '}';
        continue;
      }
      out += nextUnit();
    }
    return out;
  };

  const emitEscapedNextUnit = (parent) => {
    if (eof()) return;
    if (peek() === 92) {
      const start = pos;
      pos++;
      if (!eof()) {
        if (!isLetter(peek())) nextUnit();
        else readWord();
      }
      appendText(parent, src.slice(start, pos));
      return;
    }
    appendText(parent, nextUnit());
  };

  const parseDelimiter = (parent, depth) => {
    skipSpaces();
    if (eof()) return;
    const ch = src[pos];
    if (ch === '.') {
      pos++;
      return;
    }
    if (ch === '\\') {
      pos++;
      if (eof()) {
        parent.append(el('span', 'm-sym', '\\'));
        return;
      }
      if (!isLetter(peek())) {
        const tok = nextUnit();
        parent.append(el('span', 'm-sym', tok === '|' ? '‖' : tok));
        return;
      }
      const cmd = readWord();
      if (hasOwn(DELIMS, cmd)) parent.append(el('span', 'm-sym', DELIMS[cmd]));
      else if (hasOwn(SYMBOLS, cmd)) parent.append(el('span', 'm-sym', SYMBOLS[cmd]));
      else parent.append(el('span', 'm-text', `\\${cmd}`));
      return;
    }
    if ('()[]|<>'.includes(ch)) {
      pos++;
      parent.append(el('span', 'm-sym', ch));
      return;
    }
    parseAtom(parent, depth + 1);
  };

  const parseCommand = (parent, depth) => {
    pos++; // consume '\'
    if (eof()) {
      appendText(parent, '\\');
      return;
    }
    if (!isLetter(peek())) {
      const tok = nextUnit();
      if (tok === ' ' || tok === ',' || tok === ';' || tok === '\\') appendText(parent, ' ');
      else if ('{}%$_&#'.includes(tok)) appendText(parent, tok);
      else if (tok === '|') parent.append(el('span', 'm-sym', '‖'));
      else appendText(parent, `\\${tok}`);
      return;
    }
    const cmd = readWord();
    if (cmd === 'frac') {
      if (depth >= MAX_DEPTH) {
        appendText(parent, '\\frac');
        return;
      }
      const num = el('span', 'm-num');
      const den = el('span', 'm-den');
      parseArg(num, depth + 1);
      parseArg(den, depth + 1);
      parent.append(el('span', 'm-frac', num, den));
      return;
    }
    if (cmd === 'sqrt') {
      if (depth >= MAX_DEPTH) {
        appendText(parent, '\\sqrt');
        return;
      }
      const rad = el('span', 'm-rad');
      parseArg(rad, depth + 1);
      parent.append(el('span', 'm-sqrt', el('span', 'm-sym', '√'), rad));
      return;
    }
    if (cmd === 'text') {
      parent.append(el('span', 'm-text', readTextArg()));
      return;
    }
    if (cmd === 'mathrm') {
      const span = el('span', 'm-text');
      parseArg(span, depth + 1);
      parent.append(span);
      return;
    }
    if (cmd === 'mathbf') {
      const bold = el('b', 'm-text');
      parseArg(bold, depth + 1);
      parent.append(bold);
      return;
    }
    if (cmd === 'left' || cmd === 'right') {
      parseDelimiter(parent, depth);
      return;
    }
    if (cmd === 'quad' || cmd === 'qquad') {
      appendText(parent, '  ');
      return;
    }
    if (hasOwn(OPERATORS, cmd)) {
      parent.append(el('span', 'm-op', OPERATORS[cmd]));
      return;
    }
    if (hasOwn(SYMBOLS, cmd)) {
      parent.append(el('span', 'm-sym', SYMBOLS[cmd]));
      return;
    }
    parent.append(el('span', 'm-text', `\\${cmd}`));
  };

  const parseScript = (parent, kind, depth) => {
    pos++;
    const node = kind === '^' ? el('sup', 'm-sup') : el('sub', 'm-sub');
    parseArg(node, depth + 1);
    parent.append(node);
  };

  const parseArg = (parent, depth) => {
    skipSpaces();
    if (eof()) return;
    if (depth > MAX_DEPTH) {
      if (peek() === 123) appendText(parent, readRawBraceGroup());
      else emitEscapedNextUnit(parent);
      return;
    }
    if (peek() === 123) {
      pos++;
      parseSequence(parent, depth, true);
      return;
    }
    parseAtom(parent, depth);
  };

  const parseAtom = (parent, depth) => {
    if (eof()) return;
    const ch = src[pos];
    if (ch === '{') {
      if (depth >= MAX_DEPTH) {
        appendText(parent, readRawBraceGroup());
        return;
      }
      pos++;
      parseSequence(parent, depth + 1, true);
      return;
    }
    if (ch === '}') {
      pos++;
      appendText(parent, '}');
      return;
    }
    if (ch === '\\') {
      parseCommand(parent, depth);
      return;
    }
    if (ch === '^' || ch === '_') {
      parseScript(parent, ch, depth);
      return;
    }
    const u = nextUnit();
    appendText(parent, u === '-' ? '−' : u);
  };

  const parseSequence = (parent, depth, stopAtBrace) => {
    while (!eof()) {
      const ch = src[pos];
      if (stopAtBrace && ch === '}') {
        pos++;
        return;
      }
      if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r' || ch === '\f' || ch === '\v') {
        pos++;
        continue;
      }
      if (ch === '^' || ch === '_') {
        parseScript(parent, ch, depth);
        continue;
      }
      parseAtom(parent, depth);
    }
  };

  return { parseSequence };
}

export function renderMathDOM(expr, display = false) {
  const root = el('span', display ? 'm-expr m-display' : 'm-expr');
  makeParser(String(expr ?? '')).parseSequence(root, 0, false);
  return root;
}

function renderEquationPreview(box, expr) {
  clearChildren(box);
  const val = String(expr ?? '');
  box.dataset.math = val;
  if (val.trim()) box.append(renderMathDOM(val, true));
  else box.append(el('span', 'doc-eq-empty', 'Empty equation — click to add LaTeX'));
}

export function openEquationEditor(blockEl, { currentExpr, onSave, onCancel } = {}) {
  const box = blockEl?.querySelector?.('.doc-equation');
  if (!box) return null;
  const existing = box.querySelector('.eq-editor-inp');
  if (existing) {
    focusElement(existing);
    return null;
  }

  const initial = String(currentExpr ?? box.dataset.math ?? '');
  let done = false;

  const ta = el('textarea', {
    className: 'eq-editor-inp',
    'aria-label': 'LaTeX equation',
    placeholder: 'e.g. \\frac{-b \\pm \\sqrt{b^2 - 4ac}}{2a}',
  });
  ta.value = initial;

  const preview = el('div', { className: 'eq-editor-preview', 'aria-live': 'polite' });
  const updatePreview = () => {
    clearChildren(preview);
    if (ta.value.trim()) preview.append(renderMathDOM(ta.value, true));
    else preview.append(el('span', 'doc-eq-empty', 'Live preview'));
  };

  const finishSave = () => {
    if (done) return;
    done = true;
    const val = ta.value;
    renderEquationPreview(box, val);
    focusElement(box);
    onSave?.(val);
  };

  const finishCancel = () => {
    if (done) return;
    done = true;
    renderEquationPreview(box, initial);
    focusElement(box);
    onCancel?.();
  };

  ta.addEventListener('input', updatePreview);
  ta.addEventListener('keydown', (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault();
      finishSave();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      finishCancel();
    }
  });

  const actions = el(
    'div',
    'eq-editor-actions',
    btn('btn-ghost btn-xs', 'Cancel', { onClick: (e) => { e.stopPropagation(); finishCancel(); } }),
    btn('btn-accent btn-xs', 'Save', { onClick: (e) => { e.stopPropagation(); finishSave(); } }),
  );
  const editorBox = el(
    'div',
    { className: 'eq-editor-box', onClick: (e) => e.stopPropagation() },
    ta,
    preview,
    actions,
  );

  clearChildren(box);
  box.append(editorBox);
  updatePreview();
  focusElement(ta);
  ta.setSelectionRange(ta.value.length, ta.value.length);

  return { save: finishSave, cancel: finishCancel, textarea: ta };
}

export function openInlineMathPopover({ anchorRect, initialExpr = '', onSave, onCancel } = {}) {
  const existingPop = document.getElementById('mention-popover');
  const reused = !!existingPop;
  const pop = existingPop || el('div', { className: 'mention-popover', id: 'mention-popover' });
  const prevRole = reused ? pop.getAttribute('role') : null;
  const prevLabel = reused ? pop.getAttribute('aria-label') : null;
  const prevStyle = reused ? pop.style.cssText : '';
  const prevFocus = document.activeElement;

  let done = false;

  const inp = el('input', {
    className: 'input-compact',
    type: 'text',
    placeholder: 'e.g. E = mc^2',
    'aria-label': 'Inline LaTeX expression',
    autocomplete: 'off',
  });
  inp.value = String(initialExpr ?? '');

  const preview = el('div', { className: 'eq-editor-preview', 'aria-live': 'polite' });
  const updatePreview = () => {
    clearChildren(preview);
    if (inp.value.trim()) preview.append(renderMathDOM(inp.value, false));
    else preview.append(el('span', 'doc-eq-empty', 'Preview'));
  };

  const cleanup = () => {
    document.removeEventListener('pointerdown', onOutside, true);
    clearChildren(pop);
    if (reused) {
      pop.hidden = true;
      pop.style.cssText = prevStyle;
      if (prevRole === null) pop.removeAttribute('role');
      else pop.setAttribute('role', prevRole);
      if (prevLabel === null) pop.removeAttribute('aria-label');
      else pop.setAttribute('aria-label', prevLabel);
    } else {
      pop.remove();
    }
  };

  const finishSave = () => {
    if (done) return;
    done = true;
    const val = inp.value;
    cleanup();
    onSave?.(val);
  };

  const finishCancel = () => {
    if (done) return;
    done = true;
    cleanup();
    if (prevFocus?.isConnected) focusElement(prevFocus);
    onCancel?.();
  };

  const onOutside = (e) => {
    if (!pop.contains(e.target)) finishCancel();
  };

  inp.addEventListener('input', updatePreview);
  inp.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      finishSave();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      finishCancel();
    }
  });

  const actions = el(
    'div',
    'eq-editor-actions',
    btn('btn-ghost btn-xs', 'Cancel', { onClick: (e) => { e.stopPropagation(); finishCancel(); } }),
    btn('btn-accent btn-xs', 'Save', { onClick: (e) => { e.stopPropagation(); finishSave(); } }),
  );
  const box = el('div', { className: 'eq-editor-box', onClick: (e) => e.stopPropagation() }, inp, preview, actions);

  pop.setAttribute('role', 'dialog');
  pop.setAttribute('aria-label', 'Inline equation');
  clearChildren(pop);
  pop.append(box);

  const popW = 280;
  const vw = window.innerWidth || 1024;
  const vh = window.innerHeight || 768;
  const left = Math.max(8, Math.min(vw - popW - 8, Math.round(anchorRect?.left ?? 24)));
  const top = Math.max(8, Math.min(vh - 160, Math.round((anchorRect?.bottom ?? 80) + 6)));
  pop.style.position = 'fixed';
  pop.style.width = `${popW}px`;
  pop.style.left = `${left}px`;
  pop.style.top = `${top}px`;
  pop.hidden = false;

  if (!reused) document.body.append(pop);
  updatePreview();
  focusElement(inp);
  inp.setSelectionRange(inp.value.length, inp.value.length);
  setTimeout(() => { if (!done) document.addEventListener('pointerdown', onOutside, true); }, 0);

  return { save: finishSave, cancel: finishCancel, input: inp };
}

export default { renderMathDOM, openEquationEditor, openInlineMathPopover };
