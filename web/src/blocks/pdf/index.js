// Metis Built-in PDF Block Plugin (ADR-030)
// Renders an uploaded PDF inline fitting container width, with a drag + keyboard resizable height handle.

import { scopeUrl } from '../../js/api.js';

const DEFAULT_HEIGHT = 520;
const MIN_HEIGHT = 200;
const MAX_HEIGHT = 1200;
const MAX_PDF_BYTES = 26214400; // 25 MiB

const clampHeight = (h) => {
  const n = Math.round(Number(h) || DEFAULT_HEIGHT);
  return Math.max(MIN_HEIGHT, Math.min(MAX_HEIGHT, n));
};

function fmtBytes(n) {
  let v = Number(n) || 0, u = 0;
  while (v >= 1024 && u < 3) { v /= 1024; u++; }
  return `${u ? v.toFixed(1) : v} ${'B,KB,MB,GB'.split(',')[u]}`;
}

function isPDFFile(f) {
  if (!f) return false;
  const t = (f.type || '').toLowerCase(), n = (f.name || '').toLowerCase();
  return t === 'application/pdf' || n.endsWith('.pdf');
}

const str = (v) => (typeof v === 'string' ? v : (typeof v === 'number' || typeof v === 'boolean' ? String(v) : ''));
const isBadFileId = (raw) => {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return raw != null;
  if (raw.file_id == null || raw.file_id === '') return false;
  return typeof raw.file_id !== 'string' || /[\s/\\?#]/.test(raw.file_id.trim());
};

function makeEnvelope(fileId, name, caption) {
  const safeName = str(name).trim() || 'document.pdf';
  const cap = str(caption).trim();
  const md = fileId ? `[${safeName}](/f/${fileId})${cap ? ` — ${cap}` : ''}` : cap;
  const search = [safeName, cap].filter(Boolean).join(' ');
  return {
    _schema_version: 1,
    _file_ids: fileId ? [fileId] : [],
    _markdown: md,
    _search_text: search,
  };
}

function buildProps(raw) {
  const obj = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw : {};
  const rawFid = typeof obj.file_id === 'string' ? obj.file_id.trim() : '';
  const fileId = rawFid && !/[\s/\\?#]/.test(rawFid) ? rawFid : '';
  const name = str(obj.name).trim() || (fileId ? 'document.pdf' : '');
  const rawSz = Number(obj.size_bytes);
  const sizeBytes = Number.isFinite(rawSz) && rawSz > 0 ? Math.round(rawSz) : 0;
  const height = clampHeight(obj.height);
  const caption = str(obj.caption);
  return {
    ...makeEnvelope(fileId, name, caption),
    file_id: fileId,
    name,
    size_bytes: sizeBytes,
    height,
    caption,
  };
}

function node(tag, attrs = null, ...children) {
  const n = document.createElement(tag);
  if (typeof attrs === 'string') n.className = attrs;
  else if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'className' || k === 'textContent') n[k] = String(v);
      else if (k === 'dataset' && typeof v === 'object') {
        for (const [dk, dv] of Object.entries(v)) if (dv != null) n.dataset[dk] = String(dv);
      } else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, v === true ? '' : String(v));
    }
  }
  for (const ch of children.flat()) if (ch != null && ch !== false) n.append(ch);
  return n;
}

export default {
  type: 'pdf',
  schemaVersion: 1,

  defaultProps: () => buildProps({ height: DEFAULT_HEIGHT }),

  async fromPaste(item, helpers) {
    if (item?.kind !== 'file' || !isPDFFile(item.file) || !helpers?.uploadFile) return null;
    const f = item.file;
    const uploaded = await helpers.uploadFile(f, f.name || 'document.pdf');
    if (!uploaded?.id) return null;
    return [{
      type: 'pdf',
      depth: 0,
      props: buildProps({
        file_id: uploaded.id,
        name: f.name || 'document.pdf',
        size_bytes: uploaded.size_bytes || f.size || 0,
        height: DEFAULT_HEIGHT,
        caption: '',
      }),
    }];
  },

  serialize(props) {
    const p = buildProps(props);
    if (!p.file_id) return { node: null, plain: '' };
    const a = node('a', { href: scopeUrl(`/f/${p.file_id}`) }, p.name || 'document.pdf');
    return { node: node('p', null, a), plain: p._markdown };
  },

  mount(ctx) {
    let state = buildProps(ctx.props);
    let invalidProps = isBadFileId(ctx.props);
    let readOnly = !!ctx.readOnly;
    let destroyed = false;
    let activeResizeCleanup = null;

    const wrap = node('div', 'pdf-block');
    const fileInput = node('input', {
      type: 'file',
      className: 'pdf-file-input',
      accept: 'application/pdf,.pdf',
      'aria-label': 'Upload PDF file',
    });

    const inlineUrl = (fileId) => {
      const base = ctx.files.url(fileId);
      const sep = base.includes('?') ? '&' : '?';
      return `${base}${sep}inline=1`;
    };

    const commitPatch = (patch, opts = {}) => {
      const next = buildProps({ ...state, ...patch });
      state = next;
      ctx.commit(next, {
        searchText: next._search_text,
        markdown: next._markdown,
        fileIds: next._file_ids,
        coalesce: !!opts.coalesce,
        undo: opts.undo !== false,
      });
    };

    const handleUpload = async (file) => {
      if (readOnly || !file) return;
      if (!isPDFFile(file)) { ctx.toast?.('Please choose a PDF (.pdf) file'); return; }
      if (file.size > MAX_PDF_BYTES) { ctx.toast?.('PDF exceeds 25 MiB limit'); return; }
      setBusy(true, `Uploading ${file.name || 'PDF'}…`);
      try {
        const up = await ctx.files.upload(file, file.name || 'document.pdf');
        if (destroyed || !up?.id) return;
        invalidProps = false;
        commitPatch({ file_id: up.id, name: file.name || 'document.pdf', size_bytes: up.size_bytes || file.size || 0 });
        render();
        ctx.announce?.(`Attached ${file.name || 'PDF'}`);
      } catch (err) {
        ctx.toast?.(err?.message || 'PDF upload failed');
        render();
      }
    };

    fileInput.addEventListener('change', () => {
      const f = fileInput.files?.[0];
      fileInput.value = '';
      if (f) handleUpload(f);
    });

    wrap.addEventListener('dragover', (e) => {
      if (readOnly || !e.dataTransfer?.types?.includes('Files')) return;
      e.preventDefault();
      e.stopPropagation();
      wrap.classList.add('is-dragover');
    });
    wrap.addEventListener('dragleave', (e) => {
      if (!wrap.contains(e.relatedTarget)) wrap.classList.remove('is-dragover');
    });
    wrap.addEventListener('drop', (e) => {
      wrap.classList.remove('is-dragover');
      if (readOnly || !e.dataTransfer?.files?.length) return;
      const pdf = [...e.dataTransfer.files].find(isPDFFile);
      if (!pdf) return;
      e.preventDefault();
      e.stopPropagation();
      handleUpload(pdf);
    });

    let statusEl = null;
    let viewportEl = null;
    let frameEl = null;
    let handleEl = null;
    let captionEl = null;
    let primaryFocusEl = null;

    const setBusy = (show, text) => {
      if (statusEl) {
        statusEl.textContent = text || '';
        statusEl.hidden = !show;
      } else if (show) {
        wrap.replaceChildren(fileInput, node('div', 'pdf-empty', node('div', 'pdf-empty-title', text || 'Loading PDF…')));
      }
    };

    const applyHeight = (h, commitNow = false) => {
      const clamped = clampHeight(h);
      state.height = clamped;
      if (viewportEl) viewportEl.style.height = `${clamped}px`;
      if (handleEl) handleEl.setAttribute('aria-valuenow', String(clamped));
      if (commitNow) commitPatch({ height: clamped }, { coalesce: true });
    };

    const startResize = (e) => {
      if (readOnly || e.button !== 0) return;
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
      const cleanup = () => {
        delete wrap.dataset.resizing;
        if (handleEl) {
          handleEl.style.touchAction = prevTA;
          try { handleEl.releasePointerCapture?.(pid); } catch {}
        }
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', finish);
        document.removeEventListener('pointercancel', finish);
      };
      const finish = (ev) => {
        if (ev && ev.pointerId !== pid) return;
        cleanup();
        activeResizeCleanup = null;
        if (ev?.type === 'pointercancel') applyHeight(h0, false);
        else applyHeight(latest, true);
      };
      activeResizeCleanup = cleanup;
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', finish);
      document.addEventListener('pointercancel', finish);
    };

    const render = () => {
      statusEl = viewportEl = frameEl = handleEl = captionEl = primaryFocusEl = null;
      if (!state.file_id) {
        if (readOnly) {
          wrap.replaceChildren(fileInput, node('div', 'pdf-empty', node('span', null, invalidProps ? 'Invalid PDF attachment' : 'No PDF attached')));
          return;
        }
        const pickBtn = node('button', {
          type: 'button',
          className: 'btn btn-accent btn-xs',
          onClick: () => fileInput.click(),
          onKeydown: (e) => {
            if (e.key === 'ArrowUp') { e.preventDefault(); ctx.exit('up'); }
            else if (e.key === 'ArrowDown') { e.preventDefault(); ctx.exit('down'); }
          },
        }, 'Choose PDF…');
        primaryFocusEl = pickBtn;
        wrap.replaceChildren(
          fileInput,
          node('div', 'pdf-empty',
            node('div', 'pdf-empty-title', invalidProps ? 'Invalid PDF attachment' : 'Embed a PDF'),
            node('div', 'pdf-empty-hint', invalidProps ? 'This PDF block has invalid file metadata. Choose a .pdf file to replace it.' : 'Drop a .pdf file here or choose one from your computer (up to 25 MiB).'),
            pickBtn
          )
        );
        return;
      }

      const fileUrl = ctx.files.url(state.file_id);
      const viewUrl = inlineUrl(state.file_id);
      const downloadLink = node('a', {
        className: 'btn btn-ghost btn-xs',
        href: fileUrl,
        download: state.name || 'document.pdf',
      }, 'Download');

      const openBtn = node('button', {
        type: 'button',
        className: 'btn btn-ghost btn-xs',
        onClick: () => {
          if (location.protocol === 'wails:') downloadLink.click();
          else window.open(viewUrl, '_blank', 'noopener,noreferrer');
        },
      }, 'Open');

      const replaceBtn = !readOnly ? node('button', {
        type: 'button',
        className: 'btn btn-ghost btn-xs',
        onClick: () => fileInput.click(),
      }, 'Replace') : null;

      const head = node('div', 'pdf-head',
        node('div', 'pdf-meta',
          node('span', { className: 'pdf-badge', 'aria-hidden': 'true' }, 'PDF'),
          node('span', { className: 'pdf-name', title: state.name || 'document.pdf' }, state.name || 'document.pdf'),
          state.size_bytes > 0 ? node('span', 'pdf-size', fmtBytes(state.size_bytes)) : null
        ),
        node('div', 'pdf-actions', openBtn, downloadLink, replaceBtn)
      );

      statusEl = node('div', 'pdf-status', 'Loading PDF…');
      frameEl = node('iframe', {
        className: 'pdf-frame',
        src: `${viewUrl}#view=FitH`,
        title: state.name || 'Embedded PDF',
        loading: 'lazy',
        onLoad: () => { if (statusEl) statusEl.hidden = true; },
        onError: () => {
          if (!statusEl) return;
          statusEl.replaceChildren(
            node('span', null, 'Unable to display PDF inline.'),
            node('a', { className: 'btn btn-xs', href: fileUrl, download: state.name || 'document.pdf' }, 'Download PDF')
          );
          statusEl.hidden = false;
        },
      });
      viewportEl = node('div', 'pdf-viewport', frameEl, statusEl);
      viewportEl.style.height = `${state.height}px`;

      if (!readOnly) {
        handleEl = node('button', {
          type: 'button',
          className: 'pdf-resize-handle',
          role: 'separator',
          'aria-orientation': 'horizontal',
          'aria-label': 'Resize PDF viewer height',
          'aria-valuemin': String(MIN_HEIGHT),
          'aria-valuemax': String(MAX_HEIGHT),
          'aria-valuenow': String(state.height),
          title: 'Drag to resize height (double-click to reset)',
          dataset: { pdfResize: '' },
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
          className: 'pdf-caption-input',
          value: state.caption || '',
          placeholder: 'Add a caption…',
          'aria-label': 'PDF caption',
          onBlur: () => {
            if ((captionEl?.value || '') !== (state.caption || '')) commitPatch({ caption: captionEl.value || '' });
          },
          onKeydown: (e) => {
            if (e.key === 'Enter') {
              e.preventDefault();
              if ((captionEl?.value || '') !== (state.caption || '')) commitPatch({ caption: captionEl.value || '' });
              ctx.exit('down');
            } else if (e.key === 'ArrowDown') {
              e.preventDefault();
              ctx.exit('down');
            } else if (e.key === 'ArrowUp') {
              e.preventDefault();
              (handleEl || openBtn)?.focus();
            }
          },
        });
        capWrap = node('div', 'pdf-caption-wrap', captionEl);
      } else if (state.caption) {
        capWrap = node('div', 'pdf-caption-wrap', node('p', 'pdf-caption-text', state.caption));
      }

      primaryFocusEl = openBtn;
      wrap.replaceChildren(...[fileInput, head, viewportEl, handleEl, capWrap].filter(Boolean));
    };

    ctx.el.append(wrap);
    render();

    return {
      update(nextProps, meta) {
        const next = buildProps(nextProps);
        const nextInvalid = isBadFileId(nextProps);
        const nextRO = !!meta?.readOnly;
        const fileChanged = next.file_id !== state.file_id || next.name !== state.name || next.size_bytes !== state.size_bytes || nextInvalid !== invalidProps;
        const roChanged = nextRO !== readOnly;
        state = next;
        invalidProps = nextInvalid;
        readOnly = nextRO;
        if (fileChanged || roChanged || !viewportEl) {
          render();
          return;
        }
        applyHeight(state.height, false);
        if (captionEl && document.activeElement !== captionEl && captionEl.value !== state.caption) {
          captionEl.value = state.caption;
        }
      },
      focus(edge) {
        const target = edge === 'end' ? (captionEl || handleEl || primaryFocusEl) : (primaryFocusEl || handleEl || captionEl);
        if (!target) return false;
        target.focus();
        return true;
      },
      destroy() {
        destroyed = true;
        if (activeResizeCleanup) activeResizeCleanup();
      },
    };
  },
};
