// Pure DOM builders & block helpers for Metis D2/D3/D-UX editor (zero innerHTML for user content).

import { get, getCSRFToken } from './api.js';
import { $, $$, clearChildren, el, focusElement } from './dom.js';
import { focusElementAtEnd, readSpansFromDOM, renderSpansToElement, setCaretOffset, spansLength } from './spans.js';

function svgIcon(paths, size = 14) {
  const ns = 'http://www.w3.org/2000/svg';
  const s = document.createElementNS(ns, 'svg');
  s.setAttribute('width', String(size));
  s.setAttribute('height', String(size));
  s.setAttribute('viewBox', '0 0 16 16');
  s.setAttribute('fill', 'none');
  s.setAttribute('stroke', 'currentColor');
  s.setAttribute('stroke-width', '1.5');
  s.setAttribute('stroke-linecap', 'round');
  s.setAttribute('aria-hidden', 'true');
  for (const [tag, attrs] of paths) {
    const p = document.createElementNS(ns, tag);
    for (const [k, v] of Object.entries(attrs)) p.setAttribute(k, v);
    s.appendChild(p);
  }
  return s;
}

export function formatByteSize(n) {
  const num = Number(n) || 0;
  if (num < 1024) return `${num} B`;
  if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
  if (num < 1024 * 1024 * 1024) return `${(num / (1024 * 1024)).toFixed(1)} MB`;
  return `${(num / (1024 * 1024 * 1024)).toFixed(1)} GB`;
}

export async function uploadEditorFile(file, pageId) {
  const fd = new FormData();
  fd.append('file', file);
  fd.append('page_id', pageId);
  const headers = {};
  const csrf = getCSRFToken();
  if (csrf) headers['X-CSRF-Token'] = csrf;
  const resp = await fetch('/api/v1/files', { method: 'POST', headers, body: fd, credentials: 'same-origin' });
  if (!resp.ok) {
    const errBody = await resp.json().catch(() => null);
    throw new Error(errBody?.detail || errBody?.title || 'Upload failed');
  }
  return resp.json();
}

function buildTableCell(tag, rowIdx, colIdx, spans, canEdit, isHeader) {
  const cell = el(tag, {
    ...(isHeader ? { scope: 'col' } : {}),
    ...(canEdit ? {
      className: 'table-cell-editable',
      contenteditable: 'plaintext-only',
      spellcheck: 'false',
      role: 'textbox',
      'aria-multiline': 'false',
      'aria-label': isHeader ? 'Table header cell' : 'Table cell',
      dataset: { cellRow: String(rowIdx), cellCol: String(colIdx) },
    } : {}),
  });
  renderSpansToElement(cell, spans || []);
  return cell;
}

export function buildStaticTableWrap(props, canEdit) {
  const rows = Array.isArray(props?.rows) && props.rows.length
    ? props.rows
    : [[[{ t: 'text', v: 'Column 1' }], [{ t: 'text', v: 'Column 2' }]], [[{ t: 'text', v: '' }], [{ t: 'text', v: '' }]]];
  const hasHeader = props?.header !== false;
  const table = el('table', { className: 'db-table doc-static-table' },
    el('caption', { className: 'sr-only', textContent: 'Table' })
  );
  if (hasHeader && rows.length > 0) {
    table.appendChild(el('thead', null, el('tr', null,
      rows[0].map((c, ci) => buildTableCell('th', 0, ci, c, canEdit, true))
    )));
  }
  const tbody = el('tbody');
  for (let ri = hasHeader ? 1 : 0; ri < rows.length; ri++) {
    tbody.appendChild(el('tr', { dataset: { rowIndex: String(ri) } },
      rows[ri].map((c, ci) => buildTableCell('td', ri, ci, c, canEdit, false))
    ));
  }
  table.appendChild(tbody);
  const wrap = el('div', { className: 'db-table-wrap', tabindex: '0', role: 'region', 'aria-label': 'Table' }, table);
  if (!canEdit) return [wrap];
  return [wrap, el('div', { className: 'table-actions' },
    el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: '+ Row', dataset: { tableAddRow: '' } }),
    el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: '+ Column', dataset: { tableAddCol: '' } }),
    el('button', { className: 'btn btn-ghost btn-xs', type: 'button', textContent: '- Row', dataset: { tableDelRow: '' } })
  )];
}

export function createBlockDOM(id, type, props = {}, depth = 0, canEdit = true) {
  const node = el('div', {
    className: 'block',
    id: `b-${id}`,
    draggable: canEdit ? 'true' : null,
    dataset: { blockId: id, blockType: type, blockVersion: '1', depth: String(depth), editorState: 'warm' },
  });
  if (canEdit) {
    node.appendChild(el('button', {
      className: 'block-handle',
      type: 'button',
      'aria-label': 'Block menu',
      dataset: { blockMenuTrigger: id },
      textContent: '⋮⋮',
    }));
  }
  const content = el('div', { className: 'block-content' });
  if (type === 'divider') {
    content.appendChild(el('hr', { className: 'doc-divider', role: 'separator' }));
  } else if (type === 'todo') {
    const cb = el('input', { type: 'checkbox', className: 'todo-checkbox', 'aria-label': 'Toggle to-do', checked: Boolean(props.checked), disabled: !canEdit });
    const span = el('span', { className: 'todo-text block-editable', contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'To-do item', dataset: { field: 'text' } });
    renderSpansToElement(span, props.text || []);
    content.appendChild(el('ul', { className: 'todo-list', role: 'list' }, el('li', { className: `todo-item${props.checked ? ' done' : ''}` }, cb, span)));
  } else if (type === 'callout') {
    const icon = el('span', { className: 'callout-icon', 'aria-hidden': 'true' },
      svgIcon([['circle', { cx: '8', cy: '8', r: '6' }], ['path', { d: 'M8 7.25v3.5M8 5.25h.01' }]], 14)
    );
    const body = el('div', { className: 'callout-body block-editable', contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Callout', dataset: { field: 'text' } });
    renderSpansToElement(body, props.text || []);
    content.appendChild(el('aside', { className: `doc-callout tone-${props.tone || 'neutral'}`, role: 'note' }, icon, body));
  } else if (type === 'code') {
    const codeEl = el('code', { className: 'block-editable', contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Code block', dataset: { field: 'code' }, textContent: props.code || '' });
    content.appendChild(el('div', { className: 'code-block' },
      el('div', { className: 'code-header' }, el('span', { className: 'code-lang', textContent: props.language || 'text' }), el('button', { className: 'btn btn-xs', type: 'button', textContent: 'Copy', dataset: { action: 'copy-code' } })),
      el('pre', { className: 'code-pre' }, codeEl)));
  } else if (type === 'heading') {
    const tag = props.level === 3 ? 'h3' : 'h2';
    const cls = props.level === 3 ? 'doc-h3 block-editable' : 'doc-h2 block-editable';
    const h = el(tag, { className: cls, contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': `Heading ${props.level || 2}`, dataset: { field: 'text' } });
    renderSpansToElement(h, props.text || []);
    content.appendChild(h);
  } else if (type === 'image') {
    const fig = el('figure', { className: 'doc-figure' });
    if (props.file_id) {
      fig.appendChild(el('img', {
        className: 'doc-image',
        src: `/f/${props.file_id}`,
        alt: props.alt || '',
        width: props.width || null,
        height: props.height || null,
        loading: 'lazy',
      }));
      if (canEdit) {
        fig.appendChild(el('figcaption', {
          className: 'doc-figcaption doc-figcaption-edit',
          contenteditable: 'plaintext-only',
          spellcheck: 'false',
          role: 'textbox',
          'aria-label': 'Image caption',
          textContent: props.caption || '',
          dataset: { imageCaption: '', placeholder: 'Add caption...' },
        }));
        fig.appendChild(el('div', { className: 'doc-image-meta' },
          el('input', {
            className: 'input-compact doc-image-alt',
            type: 'text',
            value: props.alt || '',
            placeholder: 'Alt text...',
            'aria-label': 'Image alt text',
            dataset: { imageAlt: '' },
          })
        ));
      } else if (props.caption) {
        fig.appendChild(el('figcaption', { className: 'doc-figcaption', textContent: props.caption }));
      }
    } else {
      fig.appendChild(el('div', { className: 'doc-media-empty', textContent: 'No image attached' }));
    }
    content.appendChild(fig);
  } else if (type === 'file') {
    const box = el('div', { className: 'doc-file' });
    if (props.file_id) {
      box.appendChild(el('a', { className: 'doc-file-link', href: `/f/${props.file_id}`, download: props.name || 'file' },
        svgIcon([['path', { d: 'M4 2.5h5.5L12.5 5.5v8h-8.5z' }], ['path', { d: 'M9.5 2.5v3h3' }]], 13),
        el('span', { className: 'doc-file-name', textContent: props.name || 'Attachment' }),
        el('span', { className: 'doc-file-meta', textContent: formatByteSize(props.size_bytes) })
      ));
    } else {
      box.appendChild(el('span', { className: 'doc-file-empty', textContent: 'Missing file attachment' }));
    }
    content.appendChild(box);
  } else if (type === 'table') {
    for (const part of buildStaticTableWrap(props, canEdit)) {
      content.appendChild(part);
    }
  } else if (type === 'database') {
    content.appendChild(el('div', {
      className: 'empty-card',
      textContent: 'Loading database…',
      dataset: { collectionId: props.collection_id || '', viewId: props.view_id || '' },
    }));
  } else {
    const p = el('p', { className: 'doc-paragraph block-editable', contenteditable: canEdit ? 'plaintext-only' : 'false', spellcheck: 'false', role: 'textbox', 'aria-multiline': 'true', 'aria-label': 'Paragraph', dataset: { field: 'text' } });
    renderSpansToElement(p, props.text || []);
    content.appendChild(p);
  }
  node.appendChild(el('div', { className: 'block-body' }, content));
  return node;
}

export function readTablePropsFromDOM(blockEl, prevProps = {}) {
  const rows = [];
  for (const tr of $$('tr', blockEl)) {
    const rowCells = [];
    for (const cell of $$('th, td', tr)) {
      const txt = cell.textContent || '';
      rowCells.push(txt ? [{ t: 'text', v: txt }] : []);
    }
    if (rowCells.length > 0) rows.push(rowCells);
  }
  return {
    header: prevProps?.header !== false,
    rows,
  };
}

export function mutateTableStructure(blockEl, mod, kind, canEdit) {
  const nextProps = readTablePropsFromDOM(blockEl, mod?.props);
  const cols = nextProps.rows[0]?.length || 2;
  if (kind === 'row') {
    nextProps.rows.push(Array.from({ length: cols }, () => []));
  } else if (kind === 'col') {
    nextProps.rows.forEach((r, idx) => {
      r.push(idx === 0 && nextProps.header ? [{ t: 'text', v: `Column ${cols + 1}` }] : []);
    });
  } else if (kind === 'del-row') {
    const minRows = nextProps.header ? 2 : 1;
    if (nextProps.rows.length > minRows) {
      nextProps.rows.pop();
    }
  }
  const content = $('.block-content', blockEl);
  if (content) {
    clearChildren(content);
    for (const part of buildStaticTableWrap(nextProps, canEdit)) content.appendChild(part);
  }
  return nextProps;
}

export function handleTableCellKeydown(e, blockEl, blocksContainer) {
  const cell = e.target.closest?.('.table-cell-editable');
  if (!cell) return false;
  const cells = $$('.table-cell-editable', blockEl);
  const idx = cells.indexOf(cell);
  if (idx === -1) return false;
  if (e.key === 'Tab') {
    const next = cells[idx + (e.shiftKey ? -1 : 1)];
    if (!next) return false;
    e.preventDefault();
    focusElement(next);
    return true;
  }
  if ((e.key === 'Enter' && !e.shiftKey) || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    const tr = cell.closest('tr');
    const col = cell.dataset.cellCol;
    const allRows = $$('tr', blockEl);
    const rIdx = allRows.indexOf(tr);
    const delta = e.key === 'ArrowUp' ? -1 : 1;
    const nextTr = allRows[rIdx + delta];
    const target = nextTr ? $(`[data-cell-col="${col}"]`, nextTr) : null;
    if (target) {
      e.preventDefault();
      focusElement(target);
      return true;
    }
    if ((e.key === 'ArrowUp' || e.key === 'ArrowDown') && blocksContainer) {
      if (stepBlockFocus(blocksContainer, blockEl, delta)) {
        e.preventDefault();
        return true;
      }
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      return true;
    }
  }
  return false;
}

export function positionPopover(popover, anchorEl, preferUp = false) {
  if (!popover || !anchorEl) return;
  const parent = popover.offsetParent || document.body;
  const pR = parent.getBoundingClientRect();
  const aR = anchorEl.getBoundingClientRect();
  const popH = Math.min(popover.offsetHeight || 280, 310);
  const spaceBelow = window.innerHeight - aR.bottom;
  const openUp = (preferUp && aR.top > popH + 12) || (spaceBelow < popH + 12 && aR.top > spaceBelow);
  popover.style.top = openUp
    ? `${aR.top - pR.top - popH - 4}px`
    : `${aR.bottom - pR.top + 4}px`;
  popover.style.left = `${Math.max(0, aR.left - pR.left)}px`;
}

export function filterSlashItems(slashPopover, query, targetBlockEl) {
  if (!slashPopover) return 0;
  const q = (query || '').trim().toLowerCase();
  const visibleGroups = new Set();
  const visible = [];
  let bestIdx = 0;
  let bestRank = 99;
  for (const item of $$('.slash-item', slashPopover)) {
    const label = (item.dataset.label || '').toLowerCase();
    const group = (item.dataset.group || '').toLowerCase();
    const aliases = (item.dataset.aliases || '').toLowerCase();
    const hay = `${label} ${group} ${aliases} ${(item.textContent || '').toLowerCase()}`;
    const show = !q || hay.includes(q);
    item.hidden = !show;
    item.classList.remove('active');
    item.setAttribute('aria-selected', 'false');
    if (show) {
      let rank = 0;
      if (q) {
        const aliasTokens = aliases.split(/\s+/).filter(Boolean);
        if (label.startsWith(q)) rank = 0;
        else if (label.includes(q)) rank = 1;
        else if (aliasTokens.some((t) => t.startsWith(q))) rank = 2;
        else if (group.startsWith(q)) rank = 3;
        else rank = 4;
      }
      if (rank < bestRank) {
        bestRank = rank;
        bestIdx = visible.length;
      }
      visible.push(item);
      if (item.dataset.group) visibleGroups.add(item.dataset.group);
    }
  }
  for (const hdr of $$('.slash-header[data-slash-group]', slashPopover)) {
    hdr.hidden = !visibleGroups.has(hdr.dataset.slashGroup);
  }
  $('#slash-empty', slashPopover)?.classList.toggle('hidden', visible.length > 0);
  const best = visible[bestIdx];
  if (best) {
    best.classList.add('active');
    best.setAttribute('aria-selected', 'true');
  }
  const ed = targetBlockEl ? $('.block-editable', targetBlockEl) : null;
  if (ed) {
    if (best) ed.setAttribute('aria-activedescendant', best.id);
    else ed.removeAttribute('aria-activedescendant');
  }
  return bestIdx;
}

export async function mountInlineDatabase(contentEl, collId, viewId, pageId) {
  const url = `/api/v1/collections/${encodeURIComponent(collId)}/fragment?view_id=${encodeURIComponent(viewId || '')}&page_id=${encodeURIComponent(pageId || '')}`;
  const resp = await fetch(url, { headers: { Accept: 'text/html' }, credentials: 'same-origin' });
  if (!resp.ok) throw new Error('Unable to load embedded database');
  const html = await resp.text();
  const doc = new DOMParser().parseFromString(html, 'text/html');
  const parsed = doc.querySelector('section[data-island="dbview"]');
  if (!parsed) throw new Error('Invalid database fragment');
  const sec = document.importNode(parsed, true);
  clearChildren(contentEl);
  contentEl.appendChild(sec);
  await import('../islands/dbview.js');
  document.dispatchEvent(new CustomEvent('metis:mount-dbview', { detail: { element: sec } }));
}

export function matchMarkdownPrefix(txt) {
  const rules = [
    ['### ', 'heading', { level: 3 }],
    ['## ', 'heading', { level: 2 }],
    ['# ', 'heading', { level: 2 }],
    ['[] ', 'todo', { checked: false }],
    ['- ', 'todo', { checked: false }],
    ['> ', 'callout', { icon: 'info', tone: 'neutral' }],
    ['---', 'divider', {}],
    ['```', 'code', { language: 'text' }],
  ];
  for (const [prefix, target, extra] of rules) {
    if (txt === prefix || (prefix.endsWith(' ') && txt.startsWith(prefix))) {
      return { target, extra, rest: txt.slice(prefix.length) };
    }
  }
  return null;
}

export function updateFloatingToolbar(toolbar, root, canEdit) {
  if (!toolbar || !canEdit) return;
  const sel = window.getSelection();
  if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
    toolbar.hidden = true;
    return;
  }
  const range = sel.getRangeAt(0);
  const ed = range.commonAncestorContainer.nodeType === Node.ELEMENT_NODE
    ? range.commonAncestorContainer.closest('.block-editable')
    : range.commonAncestorContainer.parentElement?.closest('.block-editable');
  if (!ed || !root.contains(ed) || ed.dataset.field === 'code') {
    toolbar.hidden = true;
    return;
  }
  const rect = range.getBoundingClientRect();
  if (rect.width === 0 && rect.height === 0) {
    toolbar.hidden = true;
    return;
  }
  toolbar.hidden = false;
  toolbar.style.top = `${Math.max(8, rect.top - 34)}px`;
  toolbar.style.left = `${Math.max(8, Math.min(window.innerWidth - 220, rect.left))}px`;
}

export async function openMentionPopover(mentionPopover, blockEl, workspaceId) {
  if (!mentionPopover || !blockEl) return;
  clearChildren(mentionPopover);
  mentionPopover.hidden = false;
  positionPopover(mentionPopover, blockEl, false);
  try {
    const res = await get(`/api/v1/search?type=person&limit=5&workspace_id=${encodeURIComponent(workspaceId || '')}`);
    const items = res?.results || [];
    if (items.length === 0) {
      mentionPopover.appendChild(el('div', { className: 'nav-empty', textContent: 'No matching members' }));
      return;
    }
    for (const item of items) {
      const uid = item.user_id || item.id || '';
      const name = item.name || item.title || 'Member';
      mentionPopover.appendChild(el('button', {
        className: 'slash-item',
        role: 'option',
        type: 'button',
        textContent: `@${name}`,
        dataset: { mentionId: uid, mentionName: `@${name}` },
      }));
    }
  } catch {
    mentionPopover.hidden = true;
  }
}

export function stepBlockFocus(blocksContainer, blockEl, dir) {
  const list = $$('.block[data-block-id]', blocksContainer);
  let idx = list.indexOf(blockEl);
  while (true) {
    idx += dir;
    if (idx < 0) {
      focusElementAtEnd($('#page-title-h1'));
      return true;
    }
    if (idx >= list.length) return false;
    const target = list[idx];
    const ed = $('.block-editable', target);
    if (ed) {
      focusElement(ed);
      setCaretOffset(ed, dir < 0 ? spansLength(readSpansFromDOM(ed)) : 0);
      return true;
    }
    const cells = $$('.table-cell-editable', target);
    if (cells.length) {
      focusElement(dir < 0 ? cells[cells.length - 1] : cells[0]);
      return true;
    }
    const cap = $('[data-image-caption]', target);
    if (cap) {
      focusElement(cap);
      return true;
    }
  }
}
