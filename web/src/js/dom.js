// Safe DOM helpers: query selectors, event delegation, focus utilities, and textContent builders.
export const $ = (s, r = document) => r?.querySelector(s) || null;
export const $$ = (s, r = document) => (r ? [...r.querySelectorAll(s)] : []);

export function on(root, ev, sel, fn) {
  root.addEventListener(ev, (e) => {
    const t = e.target instanceof Element ? e.target.closest(sel) : null;
    if (t && root.contains(t)) fn(e, t);
  });
}

export function el(tag, attrs = null, ...children) {
  const n = document.createElement(tag);
  if (typeof attrs === 'string') n.className = attrs;
  else if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k === 'className') n.className = String(v);
      else if (k === 'textContent') n.textContent = String(v);
      else if (k === 'dataset' && typeof v === 'object') { for (const [dk, dv] of Object.entries(v)) if (dv != null) n.dataset[dk] = String(dv); }
      else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, v === true ? '' : String(v));
    }
  }
  for (const ch of children.flat()) {
    if (ch != null && ch !== false) n.appendChild(ch instanceof Node ? ch : document.createTextNode(String(ch)));
  }
  return n;
}

export const clearChildren = (n) => { while (n?.firstChild) n.removeChild(n.firstChild); };
export const setCE = (n, on) => n?.setAttribute('contenteditable', on ? 'plaintext-only' : 'false');
export const focusElement = (t) => { t?.focus?.({ preventScroll: false }); };
export const emit = (t, d) => document.dispatchEvent(new CustomEvent(t, { detail: d }));
export const enc = encodeURIComponent;
export const hit = (e, s) => e.target?.closest?.(s);
export const btn = (c, t, o) => el('button', { className: c ? `btn ${c}` : 'btn', type: 'button', textContent: t, ...o });
export const selectAllText = (t) => { focusElement(t); const s = window.getSelection(); if (s && t) { const r = document.createRange(); r.selectNodeContents(t); s.removeAllRanges(); s.addRange(r); } };
export const getFocusable = (c) => (c ? $$('a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])', c).filter((n) => !n.hasAttribute('hidden')) : []);

export function setTabActive(tabs, active) {
  for (const t of tabs) {
    const a = t === active;
    t.classList.toggle('active', a);
    t.setAttribute('aria-selected', String(a));
    t.tabIndex = a ? 0 : -1;
  }
}

export function readBootstrap() {
  try { return JSON.parse(document.getElementById('page-bootstrap')?.textContent || '{}') || {}; } catch { return {}; }
}

export async function copyText(t) {
  const s = String(t || '');
  if (!s) return false;
  try { if (navigator.clipboard?.writeText) { await navigator.clipboard.writeText(s); return true; } } catch {}
  try {
    const a = el('textarea', { style: 'position:fixed;opacity:0' });
    a.value = s; document.body.appendChild(a); a.select();
    const ok = document.execCommand('copy'); a.remove(); return ok;
  } catch { return false; }
}

export const skeletons = (n = 3) => el('div', { className: 'skeleton-stack', 'aria-busy': 'true' }, Array.from({ length: n }, () => el('div', 'skeleton-line')));
