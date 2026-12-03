(function () {
  'use strict';

  var STORAGE_THEME = 'metis_proto_theme';
  var STORAGE_ACCENT = 'metis_proto_accent';
  var root = document.documentElement;

  function safeGet(key, fallback) {
    try { return window.localStorage.getItem(key) || fallback; } catch (e) { return fallback; }
  }
  function safeSet(key, val) {
    try { window.localStorage.setItem(key, val); } catch (e) { /* file:// restricted */ }
  }

  function applyTheme(theme) {
    root.setAttribute('data-theme', theme);
    safeSet(STORAGE_THEME, theme);
    document.querySelectorAll('[data-proto-theme-toggle]').forEach(function (btn) {
      var isDark = theme === 'dark';
      btn.setAttribute('aria-pressed', isDark ? 'true' : 'false');
      var lbl = btn.querySelector('[data-theme-label]');
      if (lbl) lbl.textContent = isDark ? 'Dark' : 'Light';
    });
  }

  function applyAccent(accent) {
    root.setAttribute('data-accent', accent);
    safeSet(STORAGE_ACCENT, accent);
    document.querySelectorAll('[data-accent-choice]').forEach(function (btn) {
      btn.classList.toggle('active', btn.getAttribute('data-accent-choice') === accent);
    });
  }

  function showToast(msg) {
    var toast = document.getElementById('proto-toast');
    if (!toast) {
      toast = document.createElement('div');
      toast.id = 'proto-toast';
      toast.className = 'toast';
      toast.setAttribute('role', 'status');
      document.body.appendChild(toast);
    }
    toast.textContent = msg;
    toast.hidden = false;
    clearTimeout(toast._timer);
    toast._timer = setTimeout(function () { toast.hidden = true; }, 2600);
  }

  function ensureQuickFind() {
    var qf = document.getElementById('qf-modal');
    if (qf) return qf;
    qf = document.createElement('div');
    qf.id = 'qf-modal';
    qf.className = 'qf-backdrop';
    qf.setAttribute('hidden', '');
    qf.innerHTML =
      '<div class="qf-dialog" role="dialog" aria-label="Quick Find">' +
      '<div class="qf-input-row"><span>⌘</span><input class="qf-input" id="qf-search-input" type="search" placeholder="Jump to page, database, or screen..." />' +
      '<button class="btn btn-xs" type="button" data-close-qf>Esc</button></div>' +
      '<div class="qf-list">' +
      '<a class="qf-item" href="./page.html"><span>📐 Q4 Architecture &amp; Scale Brief</span><span class="kbd">Page</span></a>' +
      '<a class="qf-item" href="./inbox.html"><span>📥 Inbox — Roadmap Review (Maya Lin)</span><span class="kbd">Inbox</span></a>' +
      '<a class="qf-item" href="./page.html"><span>🗂️ Task Tracker</span><span class="kbd">Database</span></a>' +
      '<a class="qf-item" href="./page.html"><span>🧩 Whiteboard: Sync Topology</span><span class="kbd">Canvas</span></a>' +
      '<a class="qf-item" href="./home.html"><span>🏠 Workspace Home</span><span class="kbd">Home</span></a>' +
      '</div></div>';
    document.body.appendChild(qf);
    return qf;
  }

  function ensureWsMenu(wsBtn) {
    var footer = wsBtn && wsBtn.closest('.sidebar-footer');
    if (!footer) return null;
    var menu = document.getElementById('ws-menu');
    if (menu) return menu;
    menu = document.createElement('div');
    menu.id = 'ws-menu';
    menu.className = 'ws-menu';
    menu.setAttribute('hidden', '');
    menu.innerHTML =
      '<button class="ws-menu-item" type="button" data-ws-pick="Metis Engineering" data-ws-kind="Shared · 14 members" data-ws-initials="ME"><span>Metis Engineering</span><span>✓</span></button>' +
      '<button class="ws-menu-item" type="button" data-ws-pick="Personal Notes" data-ws-kind="Private · Local" data-ws-initials="PN"><span>Personal Notes</span><span class="kbd">Local</span></button>' +
      '<button class="ws-menu-item" type="button" data-ws-pick="Design Guild" data-ws-kind="Remote · notes.packden.us" data-ws-initials="DG"><span>Design Guild</span><span class="kbd">Fed</span></button>';
    footer.appendChild(menu);
    return menu;
  }

  /* Initialize theme & accent */
  applyTheme(safeGet(STORAGE_THEME, root.getAttribute('data-theme') || 'light'));
  applyAccent(safeGet(STORAGE_ACCENT, root.getAttribute('data-accent') || 'signature'));

  document.addEventListener('click', function (e) {
    var themeBtn = e.target.closest('[data-proto-theme-toggle]');
    if (themeBtn) {
      applyTheme(root.getAttribute('data-theme') === 'dark' ? 'light' : 'dark');
      return;
    }

    var accentBtn = e.target.closest('[data-accent-choice]');
    if (accentBtn) {
      applyAccent(accentBtn.getAttribute('data-accent-choice'));
      return;
    }

    /* Mobile sidebar drawer */
    var mobBtn = e.target.closest('#mobile-menu-btn');
    if (mobBtn) {
      var sb = document.getElementById('sidebar');
      var scrim = document.getElementById('sidebar-scrim');
      var open = sb && !sb.classList.contains('mobile-open');
      if (sb) sb.classList.toggle('mobile-open', open);
      if (scrim) scrim.classList.toggle('open', open);
      mobBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
      return;
    }
    if (e.target.closest('#sidebar-scrim')) {
      var sb2 = document.getElementById('sidebar');
      var scrim2 = document.getElementById('sidebar-scrim');
      if (sb2) sb2.classList.remove('mobile-open');
      if (scrim2) scrim2.classList.remove('open');
      return;
    }

    /* Workspace switcher */
    var wsBtn = e.target.closest('#ws-switcher');
    if (wsBtn) {
      var menu = ensureWsMenu(wsBtn);
      if (menu) {
        var willShow = menu.hasAttribute('hidden');
        if (willShow) menu.removeAttribute('hidden');
        else menu.setAttribute('hidden', '');
        wsBtn.setAttribute('aria-expanded', willShow ? 'true' : 'false');
      }
      return;
    }
    var wsOpt = e.target.closest('[data-ws-pick]');
    if (wsOpt) {
      var nameEl = document.querySelector('.ws-name');
      var planEl = document.querySelector('.ws-plan');
      var avEl = document.querySelector('.ws-avatar');
      if (nameEl) nameEl.textContent = wsOpt.getAttribute('data-ws-pick');
      if (planEl) planEl.textContent = wsOpt.getAttribute('data-ws-kind') || 'Workspace';
      if (avEl) avEl.textContent = wsOpt.getAttribute('data-ws-initials') || 'M';
      var wsMenu = document.getElementById('ws-menu');
      if (wsMenu) wsMenu.setAttribute('hidden', '');
      showToast('Switched to ' + wsOpt.getAttribute('data-ws-pick'));
      return;
    }
    if (!e.target.closest('.sidebar-footer')) {
      var wsMenuOpen = document.getElementById('ws-menu');
      if (wsMenuOpen && !wsMenuOpen.hasAttribute('hidden')) wsMenuOpen.setAttribute('hidden', '');
    }

    /* Quick Find open/close */
    if (e.target.closest('[data-open-quickfind]')) {
      var qf = ensureQuickFind();
      if (qf) {
        qf.removeAttribute('hidden');
        var qfIn = qf.querySelector('input');
        if (qfIn) { qfIn.value = ''; filterQF(''); qfIn.focus(); }
      }
      return;
    }
    if (e.target.id === 'qf-modal' || e.target.closest('[data-close-qf]')) {
      var qf2 = document.getElementById('qf-modal');
      if (qf2) qf2.setAttribute('hidden', '');
      return;
    }

    /* Home checklist toggles */
    var chk = e.target.closest('[data-toggle-todo]');
    if (chk) {
      var row = chk.closest('.checklist-row');
      var isDone = row && row.classList.toggle('done');
      chk.classList.toggle('checked', isDone);
      chk.setAttribute('aria-checked', isDone ? 'true' : 'false');
      chk.innerHTML = isDone ? '✓' : '';
      return;
    }

    /* Page watch & favorite */
    var watchBtn = e.target.closest('[data-toggle-watch]');
    if (watchBtn) {
      var watching = watchBtn.getAttribute('aria-pressed') === 'true';
      watchBtn.setAttribute('aria-pressed', watching ? 'false' : 'true');
      watchBtn.textContent = watching ? 'Watch page' : 'Watching ✓';
      showToast(watching ? 'Stopped watching page' : 'Watching page for edits');
      return;
    }
    var favBtn = e.target.closest('[data-toggle-fav]');
    if (favBtn) {
      var faved = favBtn.getAttribute('aria-pressed') === 'true';
      favBtn.setAttribute('aria-pressed', faved ? 'false' : 'true');
      favBtn.textContent = faved ? '☆' : '★';
      showToast(faved ? 'Removed from Favorites' : 'Added to Favorites');
      return;
    }

    /* Page drawer toggle & tabs */
    if (e.target.closest('[data-toggle-drawer]')) {
      var drawer = document.getElementById('right-drawer');
      if (drawer) {
        var hidden = drawer.hasAttribute('hidden');
        if (hidden) drawer.removeAttribute('hidden');
        else drawer.setAttribute('hidden', '');
      }
      return;
    }
    if (e.target.closest('[data-close-drawer]')) {
      var d = document.getElementById('right-drawer');
      if (d) d.setAttribute('hidden', '');
      return;
    }
    var dTab = e.target.closest('[data-drawer-tab]');
    if (dTab) {
      var target = dTab.getAttribute('data-drawer-tab');
      document.querySelectorAll('[data-drawer-tab]').forEach(function (t) {
        t.classList.toggle('active', t === dTab);
      });
      document.querySelectorAll('[data-drawer-panel]').forEach(function (p) {
        if (p.getAttribute('data-drawer-panel') === target) p.removeAttribute('hidden');
        else p.setAttribute('hidden', '');
      });
      return;
    }

    /* Resolve/reopen thread in Page drawer */
    var resBtn = e.target.closest('[data-thread-resolve]');
    if (resBtn) {
      var grp = resBtn.closest('.thread-group');
      var resolved = grp && grp.classList.toggle('is-resolved');
      resBtn.textContent = resolved ? 'Reopen' : 'Resolve';
      showToast(resolved ? 'Thread resolved' : 'Thread reopened');
      return;
    }

    /* Database Table <-> Board switcher */
    var viewTab = e.target.closest('[data-db-view]');
    if (viewTab) {
      var mode = viewTab.getAttribute('data-db-view');
      var container = viewTab.closest('[data-db-container]');
      if (container) {
        container.querySelectorAll('[data-db-view]').forEach(function (b) {
          b.classList.toggle('active', b === viewTab);
        });
        container.querySelectorAll('[data-db-panel]').forEach(function (p) {
          if (p.getAttribute('data-db-panel') === mode) p.removeAttribute('hidden');
          else p.setAttribute('hidden', '');
        });
      }
      return;
    }

    /* Studio Workbench: view diff toast toggle */
    if (e.target.closest('[data-toggle-diff]')) {
      var diffBox = document.getElementById('sw-diff-card');
      if (diffBox) {
        var wasHidden = diffBox.hasAttribute('hidden');
        if (wasHidden) diffBox.removeAttribute('hidden');
        else diffBox.setAttribute('hidden', '');
      }
      return;
    }

    /* Inbox: filter tabs */
    var inboxTab = e.target.closest('[data-inbox-filter]');
    if (inboxTab) {
      var filter = inboxTab.getAttribute('data-inbox-filter');
      document.querySelectorAll('[data-inbox-filter]').forEach(function (t) {
        t.classList.toggle('active', t === inboxTab);
      });
      document.querySelectorAll('.notif-card[data-notif-id]').forEach(function (card) {
        var cat = card.getAttribute('data-cat');
        var unread = card.getAttribute('data-unread') === 'true';
        var show = filter === 'all' ||
          (filter === 'unread' && unread) ||
          (filter === 'mentions' && cat === 'mention') ||
          (filter === 'requests' && cat === 'request');
        if (show) card.removeAttribute('hidden');
        else card.setAttribute('hidden', '');
      });
      return;
    }

    /* Inbox: Approve / Decline request inline */
    var reqBtn = e.target.closest('[data-req-action]');
    if (reqBtn) {
      e.stopPropagation();
      var action = reqBtn.getAttribute('data-req-action');
      var rowWrap = reqBtn.closest('[data-req-wrap]');
      if (rowWrap) {
        rowWrap.innerHTML = action === 'approve'
          ? '<span class="status-pill st-done"><span class="status-dot"></span>Approved · Editor</span>'
          : '<span class="status-pill st-todo"><span class="status-dot"></span>Declined</span>';
        showToast(action === 'approve' ? 'Access request approved (Editor)' : 'Access request declined');
      }
      return;
    }

    /* Inbox: select notification */
    var notifCard = e.target.closest('.notif-card[data-notif-id]');
    if (notifCard) {
      selectNotification(notifCard.getAttribute('data-notif-id'));
      return;
    }

    /* Inbox: mobile back */
    if (e.target.closest('#inbox-back-btn')) {
      var shell = document.getElementById('inbox-shell');
      if (shell) shell.classList.remove('has-selection');
      return;
    }

    /* Inbox: mark all read */
    if (e.target.closest('#mark-all-read-btn')) {
      document.querySelectorAll('.notif-card[data-notif-id]').forEach(function (c) {
        c.setAttribute('data-unread', 'false');
        c.classList.add('is-read');
      });
      updateUnreadCounts();
      showToast('All notifications marked as read');
      return;
    }

    /* Inbox: toggle read in preview */
    var toggleRead = e.target.closest('#preview-toggle-read');
    if (toggleRead) {
      var selId = toggleRead.getAttribute('data-notif-id');
      var card = document.querySelector('.notif-card[data-notif-id="' + selId + '"]');
      if (card) {
        var nowUnread = card.getAttribute('data-unread') !== 'true';
        card.setAttribute('data-unread', nowUnread ? 'true' : 'false');
        card.classList.toggle('is-read', !nowUnread);
        toggleRead.textContent = nowUnread ? 'Mark as read' : 'Mark unread';
        updateUnreadCounts();
      }
      return;
    }

    /* Inbox: inline resolve */
    if (e.target.closest('#inbox-resolve-btn')) {
      showToast('Thread resolved from Inbox');
      var btn = e.target.closest('#inbox-resolve-btn');
      btn.textContent = 'Resolved ✓';
      return;
    }
  });

  function selectNotification(id) {
    var shell = document.getElementById('inbox-shell');
    if (shell) shell.classList.add('has-selection');
    document.querySelectorAll('.notif-card[data-notif-id]').forEach(function (c) {
      c.classList.toggle('selected', c.getAttribute('data-notif-id') === id);
    });
    document.querySelectorAll('[data-preview-id]').forEach(function (panel) {
      if (panel.getAttribute('data-preview-id') === id) panel.removeAttribute('hidden');
      else panel.setAttribute('hidden', '');
    });
    var activeCard = document.querySelector('.notif-card[data-notif-id="' + id + '"]');
    var trBtn = document.getElementById('preview-toggle-read');
    if (activeCard && trBtn) {
      trBtn.setAttribute('data-notif-id', id);
      trBtn.textContent = activeCard.getAttribute('data-unread') === 'true' ? 'Mark as read' : 'Mark unread';
    }
  }

  function updateUnreadCounts() {
    var unread = document.querySelectorAll('.notif-card[data-unread="true"]').length;
    document.querySelectorAll('[data-unread-counter]').forEach(function (el) {
      el.textContent = String(unread);
    });
  }

  /* Quick Find filtering */
  function filterQF(query) {
    var q = (query || '').trim().toLowerCase();
    document.querySelectorAll('.qf-item').forEach(function (item) {
      var text = item.textContent.toLowerCase();
      if (!q || text.indexOf(q) !== -1) item.removeAttribute('hidden');
      else item.setAttribute('hidden', '');
    });
  }
  document.addEventListener('input', function (e) {
    if (e.target.id === 'qf-search-input') filterQF(e.target.value);
  });

  /* Form submit handlers (Comment drawer + Inbox quick reply) */
  document.addEventListener('submit', function (e) {
    if (e.target.id === 'drawer-reply-form') {
      e.preventDefault();
      var inp = e.target.querySelector('input, textarea');
      var txt = inp && inp.value.trim();
      if (!txt) return;
      var list = document.getElementById('drawer-thread-list');
      if (list) {
        var card = document.createElement('article');
        card.className = 'thread-group';
        card.innerHTML =
          '<div class="anchor-banner"><span>Page discussion · just now</span><button class="btn btn-ghost btn-xs" type="button" data-thread-resolve>Resolve</button></div>' +
          '<div class="comment-card"><div style="font-weight:600;font-size:12px;margin-bottom:3px">Christopher · You</div><div style="font-size:12.5px"></div></div>';
        card.querySelector('.comment-card div:last-child').textContent = txt;
        list.prepend(card);
      }
      inp.value = '';
      showToast('Comment posted');
    }

    if (e.target.classList.contains('inbox-reply-form')) {
      e.preventDefault();
      var inp2 = e.target.querySelector('input, textarea');
      var txt2 = inp2 && inp2.value.trim();
      if (!txt2) return;
      var thread = e.target.previousElementSibling;
      if (thread) {
        var bubble = document.createElement('div');
        bubble.className = 'card';
        bubble.style.cssText = 'padding:10px 12px;margin-top:8px;border-left:3px solid var(--accent-primary)';
        bubble.innerHTML = '<div style="font-size:11.5px;font-weight:600;margin-bottom:4px">Christopher (You) · just now</div><div style="font-size:13px"></div>';
        bubble.querySelector('div:last-child').textContent = txt2;
        thread.appendChild(bubble);
      }
      inp2.value = '';
      showToast('Reply sent to thread');
    }
  });

  /* Global keyboard shortcuts (⌘K / Ctrl+K, Escape, J/K in Inbox) */
  document.addEventListener('keydown', function (e) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      var qf = ensureQuickFind();
      if (qf) {
        if (qf.hasAttribute('hidden')) {
          qf.removeAttribute('hidden');
          var qfIn = qf.querySelector('input');
          if (qfIn) { qfIn.value = ''; filterQF(''); qfIn.focus(); }
        } else {
          qf.setAttribute('hidden', '');
        }
      }
      return;
    }
    if (e.key === 'Escape') {
      var qfOpen = document.getElementById('qf-modal');
      if (qfOpen && !qfOpen.hasAttribute('hidden')) qfOpen.setAttribute('hidden', '');
      var sb = document.getElementById('sidebar');
      var scrim = document.getElementById('sidebar-scrim');
      if (sb) sb.classList.remove('mobile-open');
      if (scrim) scrim.classList.remove('open');
      return;
    }
    if (document.body.getAttribute('data-screen') === 'inbox' &&
        !/INPUT|TEXTAREA/.test(document.activeElement.tagName)) {
      if (e.key === 'j' || e.key === 'k') {
        var cards = Array.prototype.slice.call(document.querySelectorAll('.notif-card[data-notif-id]:not([hidden])'));
        var idx = cards.findIndex(function (c) { return c.classList.contains('selected'); });
        var next = e.key === 'j' ? Math.min(cards.length - 1, idx + 1) : Math.max(0, idx - 1);
        if (cards[next]) selectNotification(cards[next].getAttribute('data-notif-id'));
      } else if (e.key === 'r') {
        var tr = document.getElementById('preview-toggle-read');
        if (tr) tr.click();
      }
    }
  });
})();
