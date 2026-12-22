// Lazy Keyboard Shortcuts Cheat Sheet modal.
// Loaded on demand via Mod+/ or the sidebar "?" trigger.

let dialogEl = null;
let lastOpener = null;

export function isMacOS() {
  const plat = document.documentElement?.dataset?.platform;
  if (plat === 'mac') return true;
  if (plat === 'nonmac') return false;
  return /mac|iphone|ipad|ipod/i.test(navigator.platform || navigator.userAgentData?.platform || navigator.userAgent || '');
}

export function modLabel() {
  return isMacOS() ? '⌘' : 'Ctrl';
}

function el(tag, attrs, ...children) {
  const n = document.createElement(tag);
  if (typeof attrs === 'string') n.className = attrs;
  else if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'className' || k === 'textContent') n[k] = String(v);
      else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, v === true ? '' : String(v));
    }
  }
  for (const ch of children.flat()) if (ch != null && ch !== false) n.append(ch);
  return n;
}

function closeSvg() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '12');
  svg.setAttribute('height', '12');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.6');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('d', 'm4 4 8 8M12 4l-8 8');
  svg.append(p);
  return svg;
}

function buildGroups(mac) {
  const mod = mac ? '⌘' : 'Ctrl';
  const alt = mac ? '⌥' : 'Alt';
  const shift = mac ? '⇧' : 'Shift';
  const del = mac ? '⌫' : 'Del';
  return [
    {
      id: 'nav',
      title: 'Navigation & Pages',
      items: [
        ['Quick Find', [[mod, 'K']]],
        ['New page at current level', [[mod, 'N']]],
        ['New top-level page', [[mod, shift, 'N']]],
        ['Keyboard shortcuts', [[mod, '/']]],
        ['Print / Save PDF', [[mod, 'P']]],
        ['Navigate sidebar tree', [['↑'], ['↓'], ['←'], ['→'], ['Enter']]],
        ['Page context menu', [[shift, 'F10']]],
      ],
    },
    {
      id: 'blocks',
      title: 'Blocks & Editing',
      items: [
        ['Insert block menu', [['/']]],
        ['Mention someone', [['@']]],
        ['Paragraph / Heading 1–3', [[mod, alt, '0–3']]],
        ['Duplicate block', [[mod, 'D']]],
        ['Delete block', [[mod, shift, del]]],
        ['Move block up / down', [[alt, '↑'], [alt, '↓']]],
        ['Select block / all blocks', [[mod, 'A']]],
        ['Multi-block select', [[shift, '↑'], [shift, '↓']]],
        ['Undo / Redo', [[mod, 'Z'], [mod, shift, 'Z']]],
      ],
    },
    {
      id: 'fmt',
      title: 'Formatting',
      items: [
        ['Bold / Italic / Underline', [[mod, 'B'], [mod, 'I'], [mod, 'U']]],
        ['Inline code', [[mod, 'E']]],
        ['Add link to selection', [[mod, 'K']]],
        ['Focus formatting toolbar', [[alt, 'F10']]],
      ],
    },
    {
      id: 'lists',
      title: 'Lists, Code & Tables',
      items: [
        ['Indent / Outdent or next cell', [['Tab'], [shift, 'Tab']]],
        ['Toggle to-do / Exit block', [[mod, 'Enter']]],
        ['Exit table', [['Esc']]],
      ],
    },
    {
      id: 'drawers',
      title: 'Comments & Drawers',
      items: [
        ['Open comments drawer', [[mod, shift, 'M']]],
        ['Close drawer, menu, or modal', [['Esc']]],
      ],
    },
    {
      id: 'canvas',
      title: 'Diagrams & Whiteboards',
      items: [
        ['Tools (Select, Pan, Pen, Marker, Eraser)', [['V'], ['H'], ['P'], ['M'], ['E']]],
        ['Shapes (Sticky, Rect, Ellipse, Text, Arrow, Line)', [['N'], ['R'], ['O'], ['T'], ['A'], ['L']]],
        ['Hold to pan / Cycle items', [['Space'], ['['], [']']]],
        ['Zoom in / out / fit', [['+'], ['-'], ['0']]],
        ['Edit shape label', [['Enter'], ['F2']]],
      ],
    },
    {
      id: 'tabs',
      title: 'Desktop Tabs & Windows',
      items: [
        ['New tab', [[mod, 'T']]],
        ['Close tab', [[mod, 'W']]],
        ['Switch tab', [[mod, '1–9']]],
        ['New window', [[mod, alt, 'N']]],
      ],
    },
  ];
}

function renderShortcuts(dialog) {
  const mac = isMacOS();
  const mod = mac ? '⌘' : 'Ctrl';
  const badge = dialog.querySelector('.shortcuts-os');
  if (badge) badge.textContent = mac ? 'macOS' : 'Windows / Linux';

  const grid = dialog.querySelector('.shortcuts-grid');
  if (grid) {
    grid.replaceChildren(...buildGroups(mac).map((grp) => {
      const headingId = `shortcuts-grp-${grp.id}`;
      return el('section', { className: 'shortcuts-group', 'aria-labelledby': headingId },
        el('h3', { id: headingId, textContent: grp.title }),
        ...grp.items.map(([label, chords]) => el('div', 'shortcuts-row',
          el('span', { className: 'shortcuts-label', textContent: label }),
          el('span', 'shortcuts-keys',
            ...chords.map((chord) => el('span', 'shortcuts-chord',
              ...chord.map((k) => el('kbd', { className: 'kbd', textContent: k }))))))),
      );
    }));
  }

  const note = dialog.querySelector('.shortcuts-note');
  if (note) {
    note.textContent = `Press Esc or ${mod}/ to close. Browser tabs may reserve ${mod}N; use Metis Desktop for OS-level bindings.`;
  }
}

function ensureDialog() {
  if (dialogEl && dialogEl.isConnected) return dialogEl;
  const existing = document.getElementById('shortcuts-modal');
  if (existing) {
    dialogEl = existing;
    return dialogEl;
  }

  const closeBtn = el('button', {
    className: 'btn btn-ghost btn-xs icon-btn',
    id: 'close-shortcuts-modal',
    type: 'button',
    'aria-label': 'Close keyboard shortcuts',
    onClick: () => dialogEl?.close(),
  }, closeSvg());

  const titleWrap = el('div', 'shortcuts-title-wrap',
    el('h2', { className: 'modal-title', id: 'shortcuts-modal-title', textContent: 'Keyboard shortcuts' }),
    el('span', 'badge-neutral shortcuts-os'));

  const head = el('div', 'modal-head modal-head-simple',
    el('div', 'modal-head-top', titleWrap, closeBtn));

  const body = el('div', 'modal-content shortcuts-body', el('div', 'shortcuts-grid'));
  const footer = el('div', 'modal-footer', el('p', 'shortcuts-note'));

  dialogEl = el('dialog', {
    className: 'modal shortcuts-modal',
    id: 'shortcuts-modal',
    'aria-labelledby': 'shortcuts-modal-title',
  }, head, body, footer);

  dialogEl.addEventListener('click', (e) => {
    if (e.target === dialogEl) dialogEl.close();
  });

  dialogEl.addEventListener('close', () => {
    const target = lastOpener;
    lastOpener = null;
    if (target && target.isConnected && typeof target.focus === 'function') {
      target.focus();
    }
  });

  document.body.append(dialogEl);
  return dialogEl;
}

export function openShortcutsModal(opener = document.activeElement) {
  const dialog = ensureDialog();
  renderShortcuts(dialog);
  if (dialog.open) return dialog;
  lastOpener = opener instanceof Element ? opener : document.activeElement;
  dialog.showModal();
  return dialog;
}

export function toggleShortcutsModal(opener = document.activeElement) {
  const dialog = ensureDialog();
  if (dialog.open) {
    dialog.close();
    return dialog;
  }
  return openShortcutsModal(opener);
}

export default {
  isMacOS,
  modLabel,
  openShortcutsModal,
  toggleShortcutsModal,
};
