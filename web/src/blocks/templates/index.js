// Lazy Page Template Gallery & "Save as template" modal (served at /static/blocks/templates/index.js).
import { del as apiDel, errMsg, get as apiGet, patch as apiPatch, post as apiPost, scopeUrl } from '../../js/api.js';
import { $, ask as domAsk, btn, el, enc, focusElement, readBootstrap, skeletons } from '../../js/dom.js';
import { showToast as domToast } from '../../js/toast.js';

const BUILTIN_TEMPLATES = [
  { key: 'blank', icon: '📄', name: 'Blank page', description: 'Start with a clean empty document.' },
  { key: 'meeting', icon: '📝', name: 'Meeting notes', description: 'Agenda, attendees, discussion notes, and action items.' },
  { key: 'brief', icon: '🧭', name: 'Project brief', description: 'Goals, scope, milestones, and stakeholders.' },
  { key: 'daily', icon: '☀️', name: 'Daily note', description: 'Top priorities, schedule, and daily reflection.' },
];

function ensureTemplateStyle() {
  if (!$('link[href*="blocks/templates/style.css"]')) {
    document.head?.append(el('link', { rel: 'stylesheet', href: scopeUrl('/static/blocks/templates/style.css') }));
  }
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

function resolveDeps(deps = {}) {
  const bootstrap = deps.bootstrap || readBootstrap();
  const get = deps.get || apiGet;
  const post = deps.post || apiPost;
  const patch = deps.patch || apiPatch;
  const del = deps.del || apiDel;
  const showToast = deps.showToast || domToast;
  const fail = deps.fail || ((err, m = 'Request failed') => showToast(errMsg(err, m)));
  const ask = deps.ask || domAsk;
  const mkPage = deps.mkPage || ((extra = {}, btnEl = null) => {
    if (btnEl) btnEl.disabled = true;
    const slug = bootstrap.workspace_slug || '';
    return post('/api/v1/pages', {
      workspace_id: bootstrap.workspace_id || undefined,
      title: 'Untitled',
      ...extra,
    }).then((r) => {
      const id = r?.page?.id || r?.id;
      if (id && slug) location.assign(scopeUrl(`/w/${enc(slug)}/p/${enc(id)}`));
      else showToast('Created');
    }).catch(fail).finally(() => {
      if (btnEl) btnEl.disabled = false;
    });
  });
  return { bootstrap, get, post, patch, del, fail, showToast, ask, mkPage };
}

function openEditTemplateModal(tpl, wsId, { patch, fail, showToast }, opener, onSaved) {
  const dlg = el('dialog', {
    className: 'modal modal-sm tpl-edit-modal',
    'aria-label': 'Edit template',
    onCancel: (e) => { e.preventDefault(); close(); },
  });
  const close = () => {
    dlg.close();
    dlg.remove();
    if (opener?.isConnected) focusElement(opener);
  };
  const nameInput = el('input', {
    className: 'input-compact',
    id: 'tpl-edit-name',
    type: 'text',
    required: true,
    maxlength: '120',
    value: tpl.name || '',
    autocomplete: 'off',
  });
  const descInput = el('textarea', {
    className: 'input-compact tpl-textarea',
    id: 'tpl-edit-desc',
    rows: '3',
    maxlength: '500',
    placeholder: 'Optional template description',
  });
  descInput.value = tpl.description || '';
  const saveBtn = el('button', { className: 'btn btn-accent', type: 'submit', textContent: 'Save' });
  const form = el('form', null,
    el('div', 'modal-content',
      el('div', 'form-field', el('label', { for: 'tpl-edit-name', textContent: 'Template name' }), nameInput),
      el('div', 'form-field', el('label', { for: 'tpl-edit-desc', textContent: 'Description' }), descInput),
    ),
    el('div', 'modal-footer modal-footer-end',
      btn('', 'Cancel', { onClick: close }),
      saveBtn,
    ),
  );
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const name = nameInput.value.trim();
    if (!name) return;
    saveBtn.disabled = true;
    try {
      const res = await patch(`/api/v1/workspaces/${enc(wsId)}/templates/${enc(tpl.id)}`, {
        name,
        description: descInput.value.trim(),
      });
      showToast('Updated template');
      const updated = res?.template || { ...tpl, name, description: descInput.value.trim() };
      close();
      onSaved?.(updated);
    } catch (err) {
      fail(err);
      saveBtn.disabled = false;
    }
  });
  dlg.append(
    el('div', 'modal-head modal-head-simple',
      el('div', 'modal-head-top',
        el('span', { className: 'modal-title', textContent: 'Edit template' }),
        el('button', {
          className: 'btn btn-ghost btn-xs icon-btn',
          type: 'button',
          'aria-label': 'Close dialog',
          onClick: close,
        }, closeSvg()),
      ),
    ),
    form,
  );
  dlg.addEventListener('click', (e) => { if (e.target === dlg) close(); });
  document.body.append(dlg);
  dlg.showModal();
  focusElement(nameInput);
}

export async function openTemplateGallery(rawDeps = {}) {
  ensureTemplateStyle();
  const d = resolveDeps(rawDeps);
  const wsId = rawDeps.workspaceId || d.bootstrap.workspace_id || '';
  if (!wsId) return;

  const opener = rawDeps.opener || document.activeElement;
  document.getElementById('tpl-gallery-modal')?.remove();

  const searchInput = el('input', {
    className: 'input-compact tpl-search-input',
    type: 'search',
    placeholder: 'Search templates…',
    'aria-label': 'Search templates',
    autocomplete: 'off',
  });
  const wsGrid = el('div', 'tpl-grid');
  const builtinGrid = el('div', 'tpl-grid');
  const wsSection = el('section', { className: 'tpl-section', 'aria-labelledby': 'tpl-ws-heading' },
    el('h3', { className: 'tpl-section-title', id: 'tpl-ws-heading', textContent: 'Workspace Templates' }),
    wsGrid,
  );
  const builtinSection = el('section', { className: 'tpl-section', 'aria-labelledby': 'tpl-builtin-heading' },
    el('h3', { className: 'tpl-section-title', id: 'tpl-builtin-heading', textContent: 'Built-in Templates' }),
    builtinGrid,
  );

  let dlg;
  const close = () => {
    dlg?.close();
    dlg?.remove();
    if (opener instanceof Element && opener.isConnected) focusElement(opener);
  };

  dlg = el('dialog', {
    className: 'modal modal-md tpl-gallery-modal',
    id: 'tpl-gallery-modal',
    'aria-labelledby': 'tpl-gallery-title',
    onCancel: (e) => { e.preventDefault(); close(); },
  },
  el('div', 'modal-head modal-head-simple',
    el('div', 'modal-head-top',
      el('h2', { className: 'modal-title', id: 'tpl-gallery-title', textContent: 'Template gallery' }),
      el('button', {
        className: 'btn btn-ghost btn-xs icon-btn',
        id: 'close-tpl-gallery',
        type: 'button',
        'aria-label': 'Close template gallery',
        onClick: close,
      }, closeSvg()),
    ),
  ),
  el('div', 'modal-content',
    el('div', 'tpl-search-row', searchInput),
    wsSection,
    builtinSection,
  ),
  el('div', 'modal-footer modal-footer-end',
    btn('', 'Close', { onClick: close }),
  ));
  dlg.addEventListener('click', (e) => { if (e.target === dlg) close(); });

  let workspaceTemplates = [];
  let loadErr = '';
  let loaded = false;
  const canEditTemplates = d.bootstrap.can_create_pages !== false;

  const renderCards = () => {
    const q = searchInput.value.trim().toLowerCase();
    const matches = (item) => !q
      || (item.name || '').toLowerCase().includes(q)
      || (item.description || '').toLowerCase().includes(q);

    if (!loaded) {
      wsGrid.replaceChildren(skeletons(2));
    } else if (loadErr) {
      wsGrid.replaceChildren(el('div', { className: 'form-error tpl-empty', role: 'alert', textContent: loadErr }));
    } else {
      const filtered = workspaceTemplates.filter(matches);
      if (!filtered.length) {
        wsGrid.replaceChildren(el('p', {
          className: 'tpl-empty',
          textContent: q ? 'No workspace templates match your search.' : 'No saved workspace templates yet.',
        }));
      } else {
        wsGrid.replaceChildren(...filtered.map((t) => {
          const useBtn = btn('btn-accent btn-xs', 'Use', {
            onClick: () => {
              close();
              d.mkPage({ template_id: t.id, title: t.name }, useBtn);
            },
          });
          const actions = [useBtn];
          if (canEditTemplates) {
            const editBtn = btn('btn-ghost btn-xs', 'Edit', {
              onClick: () => openEditTemplateModal(t, wsId, d, editBtn, (updated) => {
                workspaceTemplates = workspaceTemplates.map((x) => (x.id === updated.id ? updated : x));
                renderCards();
              }),
            });
            const delBtn = btn('btn-danger btn-xs', 'Delete', {
              onClick: async () => {
                if (!await d.ask(`Delete template "${t.name}"?`, undefined, delBtn)) return;
                try {
                  await d.del(`/api/v1/workspaces/${enc(wsId)}/templates/${enc(t.id)}`);
                  workspaceTemplates = workspaceTemplates.filter((x) => x.id !== t.id);
                  d.showToast('Deleted template');
                  renderCards();
                } catch (err) {
                  d.fail(err);
                }
              },
            });
            actions.push(editBtn, delBtn);
          }
          return el('article', { className: 'tpl-card', dataset: { templateId: t.id } },
            el('div', 'tpl-card-head',
              el('span', { className: 'tpl-card-icon', 'aria-hidden': 'true', textContent: t.icon || '📄' }),
              el('div', 'tpl-card-info',
                el('div', { className: 'tpl-card-title', textContent: t.name || 'Untitled template' }),
                t.description ? el('div', { className: 'tpl-card-desc', textContent: t.description }) : null,
              ),
            ),
            el('div', 'tpl-card-actions', ...actions),
          );
        }));
      }
    }

    const bFiltered = BUILTIN_TEMPLATES.filter(matches);
    if (!bFiltered.length) {
      builtinGrid.replaceChildren(el('p', { className: 'tpl-empty', textContent: 'No built-in templates match your search.' }));
    } else {
      builtinGrid.replaceChildren(...bFiltered.map((b) => {
        const useBtn = btn('btn-accent btn-xs', 'Use', {
          onClick: () => {
            close();
            d.mkPage({ template: b.key, title: '' }, useBtn);
          },
        });
        return el('article', { className: 'tpl-card', dataset: { builtinTemplate: b.key } },
          el('div', 'tpl-card-head',
            el('span', { className: 'tpl-card-icon', 'aria-hidden': 'true', textContent: b.icon }),
            el('div', 'tpl-card-info',
              el('div', { className: 'tpl-card-title', textContent: b.name }),
              el('div', { className: 'tpl-card-desc', textContent: b.description }),
            ),
          ),
          el('div', 'tpl-card-actions', useBtn),
        );
      }));
    }
  };

  searchInput.addEventListener('input', renderCards);
  document.body.append(dlg);
  renderCards();
  dlg.showModal();
  focusElement(searchInput);

  try {
    const res = await d.get(`/api/v1/workspaces/${enc(wsId)}/templates`);
    workspaceTemplates = Array.isArray(res?.templates) ? res.templates : [];
  } catch (err) {
    loadErr = errMsg(err, 'Unable to load workspace templates.');
  } finally {
    loaded = true;
    if (dlg.isConnected) renderCards();
  }
  return dlg;
}

export function saveCurrentPageAsTemplate(rawDeps = {}) {
  ensureTemplateStyle();
  const d = resolveDeps(rawDeps);
  const wsId = rawDeps.workspaceId || d.bootstrap.workspace_id || '';
  const pageId = rawDeps.pageId || d.bootstrap.page_id || '';
  if (!wsId || !pageId) return null;

  const opener = rawDeps.opener || document.activeElement;
  document.getElementById('tpl-save-modal')?.remove();

  const initialName = ($('#page-title-h1')?.textContent || '').trim() || 'Untitled';
  const nameInput = el('input', {
    className: 'input-compact',
    id: 'tpl-save-name',
    type: 'text',
    required: true,
    maxlength: '120',
    value: initialName,
    autocomplete: 'off',
  });
  const descInput = el('textarea', {
    className: 'input-compact tpl-textarea',
    id: 'tpl-save-desc',
    rows: '3',
    maxlength: '500',
    placeholder: 'Optional description…',
  });
  const submitBtn = el('button', { className: 'btn btn-accent', type: 'submit', textContent: 'Save template' });

  let dlg;
  const close = () => {
    dlg?.close();
    dlg?.remove();
    if (opener instanceof Element && opener.isConnected) focusElement(opener);
  };

  const form = el('form', null,
    el('div', 'modal-content',
      el('div', 'form-field', el('label', { for: 'tpl-save-name', textContent: 'Template name' }), nameInput),
      el('div', 'form-field', el('label', { for: 'tpl-save-desc', textContent: 'Description (optional)' }), descInput),
    ),
    el('div', 'modal-footer modal-footer-end',
      btn('', 'Cancel', { onClick: close }),
      submitBtn,
    ),
  );

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const name = nameInput.value.trim();
    if (!name) return;
    submitBtn.disabled = true;
    try {
      await d.post(`/api/v1/workspaces/${enc(wsId)}/templates`, {
        name,
        description: descInput.value.trim(),
        source_page_id: pageId,
      });
      close();
      d.showToast('Saved as template');
    } catch (err) {
      d.fail(err);
      submitBtn.disabled = false;
    }
  });

  dlg = el('dialog', {
    className: 'modal modal-sm tpl-save-modal',
    id: 'tpl-save-modal',
    'aria-labelledby': 'tpl-save-title',
    onCancel: (e) => { e.preventDefault(); close(); },
  },
  el('div', 'modal-head modal-head-simple',
    el('div', 'modal-head-top',
      el('h2', { className: 'modal-title', id: 'tpl-save-title', textContent: 'Save as template' }),
      el('button', {
        className: 'btn btn-ghost btn-xs icon-btn',
        type: 'button',
        'aria-label': 'Close dialog',
        onClick: close,
      }, closeSvg()),
    ),
  ),
  form);

  dlg.addEventListener('click', (e) => { if (e.target === dlg) close(); });
  document.body.append(dlg);
  dlg.showModal();
  focusElement(nameInput);
  nameInput.select?.();
  return dlg;
}

export default {
  openTemplateGallery,
  saveCurrentPageAsTemplate,
};
