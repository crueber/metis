// Metis Unified Block Plugin Registry & Lifecycle Host (ADR-030)
import { scopeUrl } from './api.js';
import { $, clearChildren, el, focusElement } from './dom.js';

const plugins = new Map();
const manifests = new Map();
const loading = new Map();
const loadedStyles = new Set();
const instances = new WeakMap();

export function registerBlock(def) {
  if (!def?.type) return;
  plugins.set(def.type, def);
  if (def.variants) {
    for (const k of Object.keys(def.variants)) plugins.set(k, def);
  }
}

export function registerManifests(list) {
  for (const m of list || []) {
    if (m?.type) manifests.set(m.type, m);
  }
}

export const getBlock = (type) => plugins.get(type) || null;
export const getManifest = (type) => manifests.get(type) || null;
export const isKnownBlockType = (type) => plugins.has(type) || manifests.has(type);
export const isPluginElement = (node) => !!node?.closest?.('.doc-plugin');
export const readBlockPropsWithRegistry = (blockEl, type, prevProps) => {
  const def = plugins.get(type);
  return def?.readProps ? def.readProps(blockEl, prevProps) : null;
};

export function resolveBlockDefault(kind) {
  const def = plugins.get(kind);
  if (def) {
    const props = def.variants?.[kind] ? def.variants[kind]() : (def.defaultProps ? def.defaultProps(kind) : { text: [] });
    return { type: def.type, props, def };
  }
  const m = manifests.get(kind);
  if (m) return { type: m.type, props: {}, manifest: m };
  return null;
}

export async function loadBlock(type) {
  if (plugins.has(type)) return plugins.get(type);
  const m = manifests.get(type);
  if (!m?.entry_url) return null;
  if (m.style_url && !loadedStyles.has(m.style_url)) {
    loadedStyles.add(m.style_url);
    document.head.append(el('link', { rel: 'stylesheet', href: m.style_url }));
  }
  if (!loading.has(type)) {
    loading.set(type, import(m.entry_url).then((mod) => {
      const def = mod?.default || plugins.get(type);
      if (def && !plugins.has(type)) registerBlock({ ...def, type: def.type || type });
      return plugins.get(type) || def || null;
    }).catch(() => null));
  }
  return loading.get(type);
}

const clone = (v) => JSON.parse(JSON.stringify(v || {}));

export async function mountBlockInstance(blockEl, type, props, host) {
  const mountNode = $('.doc-plugin', blockEl);
  if (!mountNode) return null;
  unmountBlockInstance(blockEl);
  const m = manifests.get(type);
  if (host.readOnly && m?.read_only_capable === false) return null;
  const def = await loadBlock(type);
  if (!def?.mount || !blockEl.isConnected) return null;
  let initProps = clone(props);
  if (def.migrate && (initProps._schema_version || 1) < (def.schemaVersion || 1)) {
    initProps = clone(def.migrate(initProps, initProps._schema_version || 1) || initProps);
  }
  const ds = document.documentElement.dataset;
  const ctx = {
    el: mountNode,
    blockId: host.blockId,
    pageId: host.pageId,
    workspaceId: host.workspaceId,
    props: initProps,
    readOnly: !!host.readOnly,
    theme: ds.theme || 'light',
    dark: ds.themeTone === 'dark' || ds.theme === 'dark',
    commit: (patch, opts = {}) => host.commit(patch, opts),
    files: host.files,
    exit: (dir) => host.exit(dir),
    toast: host.toast,
    announce: host.announce,
  };
  clearChildren(mountNode);
  const ctrl = def.mount(ctx) || {};
  instances.set(blockEl, { type, ctrl, def });
  return ctrl;
}

export function unmountBlockInstance(blockEl) {
  const inst = blockEl && instances.get(blockEl);
  if (!inst) return;
  try { inst.ctrl?.destroy?.(); } catch {}
  instances.delete(blockEl);
}

export function updateBlockInstance(blockEl, props, meta = {}) {
  const inst = blockEl && instances.get(blockEl);
  if (inst?.ctrl?.update) {
    const ds = document.documentElement.dataset;
    inst.ctrl.update(clone(props), {
      readOnly: !!meta.readOnly,
      theme: meta.theme || ds.theme || 'light',
      dark: meta.dark ?? (ds.themeTone === 'dark' || ds.theme === 'dark'),
    });
    return true;
  }
  const def = getBlock(blockEl?.dataset?.blockType);
  if (def?.reconcile) { def.reconcile(blockEl, props, meta); return true; }
  return false;
}

export function focusBlockEdge(blockEl, dir) {
  const inst = blockEl && instances.get(blockEl);
  if (inst?.ctrl?.focus) {
    if (inst.ctrl.focus(dir < 0 ? 'end' : 'start')) return true;
  }
  const def = getBlock(blockEl?.dataset?.blockType);
  if (def?.focus) return !!def.focus(blockEl, dir);
  const mount = $('.doc-plugin', blockEl);
  if (mount) { mount.tabIndex = -1; focusElement(mount); return true; }
  return false;
}

export function serializeBlockWithRegistry(type, props) {
  const def = plugins.get(type);
  if (def?.serialize) return def.serialize(props || {});
  const p = props || {}, md = p._markdown || p._search_text || '';
  const node = p._preview_file_id
    ? el('p', null, el('img', { src: scopeUrl(`/f/${p._preview_file_id}`), alt: md || type }))
    : (md ? el('p', null, md) : null);
  return { node, plain: md };
}

export function listPasteMatchers() {
  const seen = new Set(), out = [];
  for (const m of manifests.values()) {
    if (!m.paste || seen.has(m.type)) continue;
    seen.add(m.type);
    out.push({ type: m.type, paste: m.paste, priority: Number(m.paste.priority) || 0, isPlugin: true });
  }
  for (const [k, def] of plugins.entries()) {
    if (k !== def.type || !def.paste || seen.has(def.type)) continue;
    seen.add(def.type);
    out.push({ type: def.type, paste: def.paste, priority: Number(def.paste.priority) || 0, isPlugin: false });
  }
  return out.sort((a, b) => (b.priority - a.priority) || a.type.localeCompare(b.type));
}

export function matchPasteTarget(kind, val) {
  const matchers = listPasteMatchers(), hits = [];
  for (const m of matchers) {
    const ps = m.paste;
    if (kind === 'html' && ps.html_selectors?.length) {
      if (ps.html_selectors.some((sel) => { try { return val.matches(sel); } catch { return false; } })) hits.push(m);
    } else if (kind === 'code_fence' && ps.code_fences?.length) {
      if (ps.code_fences.some((f) => f.toLowerCase() === String(val || '').toLowerCase())) hits.push(m);
    } else if (kind === 'markdown' && ps.markdown_prefixes?.length) {
      if (ps.markdown_prefixes.some((rx) => { try { return new RegExp(rx).test(val); } catch { return false; } })) hits.push(m);
    } else if (kind === 'url' && ps.url_patterns?.length) {
      if (ps.url_patterns.some((rx) => { try { return new RegExp(rx, 'i').test(val); } catch { return false; } })) hits.push(m);
    } else if (kind === 'file' && (ps.mime_types?.length || ps.file_extensions?.length)) {
      const mime = (val?.type || '').toLowerCase(), name = (val?.name || '').toLowerCase();
      const okMime = ps.mime_types?.some((t) => mime === t.toLowerCase() || (t.endsWith('/*') && mime.startsWith(t.slice(0, -1).toLowerCase())));
      const okExt = ps.file_extensions?.some((ext) => name.endsWith(ext.toLowerCase()));
      if (okMime || okExt) hits.push(m);
    }
  }
  return hits;
}

export async function resolvePluginPaste(candidates, input, helpers) {
  if (!candidates?.length) return null;
  await Promise.all(candidates.map((c) => loadBlock(c.type)));
  for (const c of candidates) {
    const def = plugins.get(c.type);
    if (!def?.fromPaste) continue;
    try {
      const res = await def.fromPaste(input, helpers);
      if (!res) continue;
      const arr = Array.isArray(res) ? res : [res];
      return arr.map((it) => ({ type: it.type || c.type, depth: it.depth || 0, props: it.props || {} }));
    } catch {}
  }
  return null;
}

if (typeof window !== 'undefined') {
  window.MetisBlocks = { register: registerBlock, get: getBlock, list: () => [...new Set(plugins.values())] };
}
