// Single live-region toast (1900ms auto-hide, replaces previous message).

let toastTimer = null;

export function showToast(message, durationMs = 1900) {
  const el = document.getElementById('toast');
  if (!el) return;

  el.textContent = String(message ?? '');
  el.classList.add('show');

  if (toastTimer !== null) {
    clearTimeout(toastTimer);
  }
  toastTimer = setTimeout(() => {
    el.classList.remove('show');
    toastTimer = null;
  }, durationMs);
}
