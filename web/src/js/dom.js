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
      if (k === 'className' || k === 'textContent') n[k] = String(v);
      else if (k === 'dataset' && typeof v === 'object') { for (const [dk, dv] of Object.entries(v)) if (dv != null) n.dataset[dk] = String(dv); }
      else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
      else n.setAttribute(k, v === true ? '' : String(v));
    }
  }
  for (const ch of children.flat()) if (ch != null && ch !== false) n.append(ch);
  return n;
}

export const clearChildren = (n) => { n?.replaceChildren(); };
export const aria = (n, k, v) => n?.setAttribute(`aria-${k}`, v);
export const setCE = (n, on) => n?.setAttribute('contenteditable', on ? 'plaintext-only' : 'false');
export const focusElement = (t) => { t?.focus?.(); };
export const emit = (t, d) => document.dispatchEvent(new CustomEvent(t, { detail: d }));
export const enc = encodeURIComponent;
export const hit = (e, s) => e.target?.closest?.(s);
export const btn = (c, t, o) => el('button', { className: c ? `btn ${c}` : 'btn', type: 'button', textContent: t, ...o });
export const selectAllText = (t) => { focusElement(t); const s = window.getSelection(); if (s && t) { const r = document.createRange(); r.selectNodeContents(t); s.removeAllRanges(); s.addRange(r); } };
export const getFocusable = (c) => (c ? $$('a[href],:is(button,input,select,textarea):not([disabled]),[tabindex]:not([tabindex="-1"])', c).filter((n) => !n.hidden) : []);

export function setTabActive(tabs, active) {
  for (const t of tabs) {
    const a = t === active;
    t.classList.toggle('active', a);
    aria(t, 'selected', a);
    t.tabIndex = a ? 0 : -1;
  }
}

export function readBootstrap() {
  try { return JSON.parse($('#page-bootstrap')?.textContent || '{}') || {}; } catch { return {}; }
}

export async function copyText(t) {
  const s = String(t || '');
  if (!s) return false;
  try { await navigator.clipboard.writeText(s); return true; } catch {}
  try { const a = el('textarea', null, s); document.body.append(a); a.select(); const ok = document.execCommand('copy'); a.remove(); return ok; } catch { return false; }
}

export const skeletons = (n = 3) => el('div', { className: 'skeleton-stack', 'aria-busy': 'true' }, Array.from({ length: n }, () => el('div', 'skeleton-line')));

export const avatarClass = (c) => ({ 'av-e': 'av-e', slate: 'av-e', blue: 'av-e', 'av-h': 'av-h', sage: 'av-h', green: 'av-h', 'av-m': 'av-m', plum: 'av-m', purple: 'av-m' }[String(c || '').trim().toLowerCase()] || 'av-l');

export const ask = (msg, def, ret = null) => new Promise((res) => {
  const prev = ret || document.activeElement;
  const menu = prev?.closest?.('[role="menu"][id]');
  const opener = menu?.hidden ? $(`[aria-controls="${CSS.escape(menu.id)}"]`) : prev;
  const p = def !== undefined, done = (v) => { d.close(); d.remove(); if (opener?.isConnected && opener.getClientRects?.().length) focusElement(opener); res(v); }, no = () => done(p ? null : false);
  const ok = btn('btn-accent', p ? 'Save' : 'Confirm', { onClick: () => done(p ? i.value : true) });
  const i = p && el('input', { className: 'input-compact', value: def, onKeydown: (e) => { if (e.key === 'Enter') { e.preventDefault(); ok.click(); } } });
  const d = el('dialog', { className: 'modal modal-sm', 'aria-label': msg, onCancel: (e) => { e.preventDefault(); no(); } },
    el('div', 'modal-content', el('p', 'confirm-msg', msg), i),
    el('div', 'modal-footer modal-footer-end', btn('', 'Cancel', { onClick: no }), ok));
  document.body.append(d); d.showModal(); focusElement(i || ok);
});
