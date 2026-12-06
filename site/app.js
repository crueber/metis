/* Metis marketing site — vanilla ES2020, no dependencies, no trackers. */
(() => {
  'use strict';

  const root = document.documentElement;
  const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
  const $ = (sel, scope = document) => scope.querySelector(sel);
  const $$ = (sel, scope = document) => Array.from(scope.querySelectorAll(sel));

  // Decorative inline icons sit next to text labels; hide them from the
  // accessibility tree without touching the two intentional brand marks.
  $$('svg.icon').forEach((svg) => { svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('focusable', 'false'); });

  /* ---------- Theme ---------- */
  const themeMeta = $('meta[name="theme-color"]');
  const themeToggle = $('#theme-toggle');

  function setTheme(theme, persist = true) {
    root.setAttribute('data-theme', theme);
    if (themeMeta) themeMeta.setAttribute('content', theme === 'dark' ? '#171513' : '#F7F3EB');
    if (themeToggle) {
      themeToggle.setAttribute('aria-label', theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme');
    }
    if (persist) {
      try { localStorage.setItem('metis-theme', theme); } catch (e) { /* private mode */ }
    }
  }

  setTheme(root.getAttribute('data-theme') === 'dark' ? 'dark' : 'light', false);

  if (themeToggle) {
    themeToggle.addEventListener('click', () => {
      setTheme(root.getAttribute('data-theme') === 'dark' ? 'light' : 'dark');
    });
  }

  const systemTheme = window.matchMedia('(prefers-color-scheme: dark)');
  const onSystemTheme = (event) => {
    let stored = null;
    try { stored = localStorage.getItem('metis-theme'); } catch (e) { /* ignore */ }
    if (!stored) setTheme(event.matches ? 'dark' : 'light', false);
  };
  if (typeof systemTheme.addEventListener === 'function') systemTheme.addEventListener('change', onSystemTheme);

  /* ---------- Header + mobile menu ---------- */
  const header = $('#header');
  const menuToggle = $('#menu-toggle');
  const mobileNav = $('#mobile-nav');

  const onScroll = () => {
    if (header) header.classList.toggle('is-scrolled', window.scrollY > 8);
  };
  onScroll();
  window.addEventListener('scroll', onScroll, { passive: true });

  function setMenu(open) {
    if (!menuToggle || !mobileNav) return;
    menuToggle.setAttribute('aria-expanded', String(open));
    menuToggle.setAttribute('aria-label', open ? 'Close menu' : 'Open menu');
    mobileNav.hidden = !open;
  }

  if (menuToggle && mobileNav) {
    menuToggle.addEventListener('click', () => setMenu(menuToggle.getAttribute('aria-expanded') !== 'true'));
    $$('a', mobileNav).forEach((link) => link.addEventListener('click', () => setMenu(false)));
    document.addEventListener('keydown', (event) => {
      if (event.key === 'Escape' && menuToggle.getAttribute('aria-expanded') === 'true') {
        setMenu(false);
        menuToggle.focus();
      }
    });
    window.addEventListener('resize', () => {
      if (window.innerWidth > 900) setMenu(false);
    }, { passive: true });
  }

  /* ---------- Section scrollspy ---------- */
  const navLinks = new Map(
    $$('.nav a[href^="#"]').map((link) => [link.getAttribute('href').slice(1), link])
  );
  if (navLinks.size && 'IntersectionObserver' in window) {
    const spy = new IntersectionObserver((entries) => {
      entries.forEach((entry) => {
        if (!entry.isIntersecting) return;
        const id = entry.target.id;
        navLinks.forEach((link, key) => link.classList.toggle('is-current', key === id));
      });
    }, { rootMargin: '-18% 0px -68% 0px' });
    const hero = $('.hero');
    if (hero) spy.observe(hero);
    ['product', 'use-cases', 'gallery', 'self-host', 'agents'].forEach((id) => {
      const section = document.getElementById(id);
      if (section) spy.observe(section);
    });
  }

  /* ---------- OS-aware download ---------- */
  const os = root.getAttribute('data-os') || 'other';
  const osNames = { mac: 'macOS', win: 'Windows', linux: 'Linux' };
  const ctaLabels = {
    mac: 'Download for macOS',
    win: 'Download for Windows',
    linux: 'Download for Linux',
    other: 'Download Metis'
  };

  $$('[data-download-label]').forEach((label) => {
    label.textContent = ctaLabels[os] || ctaLabels.other;
  });

  const RELEASES_LATEST = 'https://github.com/crueber/metis/releases/latest';
  const RELEASES_PAGE = 'https://github.com/crueber/metis/releases';
  const RELEASE_API = 'https://api.github.com/repos/crueber/metis/releases/latest';
  const assetMatchers = {
    mac: { primary: /^metis-desktop-.*-darwin-arm64\.dmg$/, alt: /^metis-desktop-.*-darwin-arm64\.tar\.gz$/ },
    win: { primary: /^metis-desktop-.*-windows-amd64\.tar\.gz$/, alt: /^metis-desktop-.*-windows-amd64\.zip$/ },
    linux: { primary: /^metis-desktop-.*-linux-amd64\.tar\.gz$/, alt: /^metis_.*_amd64\.deb$/ }
  };

  function formatSize(bytes) {
    if (!Number.isFinite(bytes) || bytes <= 0) return '';
    return `${(bytes / 1048576).toFixed(bytes > 10485760 ? 0 : 1)} MB`;
  }

  function findAsset(assets, pattern) {
    return assets.find((asset) => pattern.test(asset.name));
  }

  function applyRelease(release) {
    if (!release || !Array.isArray(release.assets)) return;
    const tag = release.tag_name || '';

    if (tag) {
      $$('[data-release-version]').forEach((node) => {
        node.textContent = `${tag} · Free · MIT licensed`;
      });
      document.title = `Metis ${tag} — a local-first workspace for your machine`;
    }

    const versionRow = $('[data-release-version]');
    if (versionRow) versionRow.setAttribute('title', `Latest release: ${tag}`);

    Object.keys(assetMatchers).forEach((platform) => {
      const primary = findAsset(release.assets, assetMatchers[platform].primary);
      const alternate = findAsset(release.assets, assetMatchers[platform].alt);
      const primaryLink = $(`[data-asset="${platform}"]`);
      const altLink = $(`[data-asset-alt="${platform}"]`);

      if (primary && primaryLink) {
        primaryLink.href = primary.browser_download_url;
        const label = $('[data-asset-label]', primaryLink);
        const extension = primary.name.endsWith('.tar.gz') ? 'tar.gz' : primary.name.split('.').pop();
        if (label) label.textContent = `Download .${extension}`;
        const size = $(`[data-asset-size="${platform}"]`);
        if (size) size.textContent = formatSize(primary.size);
      }
      if (alternate && altLink) {
        altLink.href = alternate.browser_download_url;
        if (platform === 'linux') altLink.textContent = 'Download .deb';
        if (platform === 'mac') altLink.textContent = 'Tarball';
      }
    });

    const detected = assetMatchers[os] ? findAsset(release.assets, assetMatchers[os].primary) : null;
    const ctaHref = detected ? detected.browser_download_url : (release.html_url || RELEASES_LATEST);
    $$('[data-download]').forEach((link) => { link.href = ctaHref; });

    $$('[data-os-card]').forEach((card) => {
      if (card.getAttribute('data-os-card') === os) card.classList.add('is-detected');
    });
  }

  function readReleaseCache() {
    try {
      const raw = sessionStorage.getItem('metis-release');
      if (!raw) return null;
      const cached = JSON.parse(raw);
      if (!cached || !cached.at || Date.now() - cached.at > 6 * 60 * 60 * 1000) return null;
      return cached.release;
    } catch (e) {
      return null;
    }
  }

  function writeReleaseCache(release) {
    try {
      sessionStorage.setItem('metis-release', JSON.stringify({ at: Date.now(), release }));
    } catch (e) { /* ignore quota */ }
  }

  async function loadRelease() {
    const cached = readReleaseCache();
    if (cached) {
      applyRelease(cached);
      return;
    }
    try {
      const response = await fetch(RELEASE_API, {
        headers: { Accept: 'application/vnd.github+json' },
        credentials: 'omit'
      });
      if (!response.ok) throw new Error(`release lookup ${response.status}`);
      const release = await response.json();
      writeReleaseCache(release);
      applyRelease(release);
    } catch (error) {
      // Offline, rate-limited, or blocked: every download link already points
      // at the canonical releases page, so the page stays useful.
      if (window.console && console.info) {
        console.info('Metis: live release metadata unavailable; using the releases page.', error);
      }
    }
  }
  loadRelease();

  /* ---------- Product tour ---------- */
  const tourFrame = $('#tour-frame');
  const video = $('#tour-video');
  const tourToggle = $('#tour-toggle');
  const tourProgress = $('#tour-progress');
  const tourChapters = $$('[data-tour-seek]');
  let userPaused = false;

  function formatTime(seconds) {
    const total = Number.isFinite(seconds) ? Math.max(0, Math.round(seconds)) : 0;
    return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
  }

  function syncTourUI() {
    if (!video || !tourFrame) return;
    const playing = !video.paused && !video.ended;
    tourFrame.classList.toggle('is-playing', playing);
    if (tourToggle) {
      tourToggle.setAttribute('aria-label', playing ? 'Pause the tour' : 'Play the tour');
      const use = $('use', tourToggle);
      if (use) use.setAttribute('href', playing ? '#i-pause' : '#i-play');
      const text = $('.tour-toggle-text', tourToggle);
      if (text) text.textContent = playing ? 'Pause' : 'Play the tour';
    }
  }

  function syncProgress() {
    if (!video) return;
    if (tourProgress) {
      const duration = video.duration || 0;
      const ratio = duration ? Math.min(1, video.currentTime / duration) : 0;
      tourProgress.style.width = `${(ratio * 100).toFixed(2)}%`;
    }
    if (tourChapters.length) {
      let active = 0;
      tourChapters.forEach((button, index) => {
        const start = Number(button.getAttribute('data-tour-seek')) || 0;
        if (video.currentTime >= start - 0.15) active = index;
      });
      tourChapters.forEach((button, index) => {
        button.classList.toggle('is-active', index === active);
        if (index === active) button.setAttribute('aria-current', 'true');
        else button.removeAttribute('aria-current');
      });
    }
  }

  if (video) {
    video.addEventListener('play', syncTourUI);
    video.addEventListener('pause', syncTourUI);
    video.addEventListener('ended', syncTourUI);
    video.addEventListener('timeupdate', syncProgress);
    video.addEventListener('loadedmetadata', syncProgress);

    if (tourToggle) {
      tourToggle.addEventListener('click', () => {
        if (video.paused || video.ended) {
          userPaused = false;
          video.play().catch(() => {});
        } else {
          userPaused = true;
          video.pause();
        }
      });
    }

    tourChapters.forEach((button) => {
      button.addEventListener('click', () => {
        const time = Number(button.getAttribute('data-tour-seek')) || 0;
        userPaused = false;
        try { video.currentTime = time; } catch (e) { /* not seekable yet */ }
        video.play().catch(() => {});
      });
    });

    const connection = navigator.connection || navigator.mozConnection || navigator.webkitConnection;
    const saveData = Boolean(connection && connection.saveData);
    // Autoplay is a desktop nicety; on phones the poster + play button avoids
    // pulling a multi-megabyte video the visitor did not ask for.
    const canAutoPlay = !reduceMotion.matches && !saveData && window.innerWidth >= 900;

    if (canAutoPlay && 'IntersectionObserver' in window) {
      const observer = new IntersectionObserver((entries) => {
        const entry = entries[0];
        if (!entry) return;
        if (entry.isIntersecting && !userPaused && video.paused) {
          video.play().catch(() => {});
        } else if (!entry.isIntersecting && !video.paused) {
          video.pause();
        }
      }, { threshold: 0.35 });
      observer.observe(video);
    }

    syncTourUI();
    syncProgress();
  }

  /* ---------- Gallery filter ---------- */
  const gallery = $('#gallery-grid');
  const filterBar = $('#gallery-filters');
  const shots = $$('[data-shot]');

  function visibleShots() {
    return shots.filter((shot) => !shot.classList.contains('is-hidden'));
  }

  if (filterBar) {
    $$('[data-filter]', filterBar).forEach((button) => {
      button.addEventListener('click', () => {
        const filter = button.getAttribute('data-filter') || 'all';
        $$('[data-filter]', filterBar).forEach((candidate) => {
          const active = candidate === button;
          candidate.classList.toggle('is-active', active);
          candidate.setAttribute('aria-pressed', String(active));
        });
        shots.forEach((shot) => {
          const tags = (shot.getAttribute('data-tags') || '').split(/\s+/);
          shot.classList.toggle('is-hidden', filter !== 'all' && !tags.includes(filter));
        });
      });
    });
  }

  /* ---------- Lightbox ---------- */
  const lightbox = $('#lightbox');
  const lbImage = $('#lb-image');
  const lbTitle = $('#lb-title');
  const lbCaption = $('#lb-caption');
  const lbCount = $('#lb-count');
  const lbPrev = $('#lb-prev');
  const lbNext = $('#lb-next');
  const lbClose = $('#lb-close');
  let lbList = [];
  let lbIndex = 0;

  function renderLightbox() {
    const shot = lbList[lbIndex];
    if (!shot) return;
    const full = shot.getAttribute('data-full');
    const title = shot.getAttribute('data-title') || '';
    const caption = shot.getAttribute('data-caption') || '';
    const alt = $('img', shot)?.getAttribute('alt') || title;

    if (lbImage && full) {
      lbImage.src = full;
      lbImage.alt = alt;
    }
    if (lbTitle) lbTitle.textContent = title;
    if (lbCaption) lbCaption.textContent = caption;
    if (lbCount) lbCount.textContent = `${lbIndex + 1} / ${lbList.length}`;

    const next = lbList[(lbIndex + 1) % lbList.length];
    const prev = lbList[(lbIndex - 1 + lbList.length) % lbList.length];
    [next, prev].forEach((neighbor) => {
      const src = neighbor?.getAttribute('data-full');
      if (src) { const image = new Image(); image.src = src; }
    });
  }

  function openLightbox(index) {
    if (!lightbox || typeof lightbox.showModal !== 'function') return;
    lbList = visibleShots();
    lbIndex = Math.max(0, Math.min(index, lbList.length - 1));
    renderLightbox();
    lightbox.showModal();
    document.body.style.overflow = 'hidden';
  }

  function stepLightbox(delta) {
    if (!lbList.length) return;
    lbIndex = (lbIndex + delta + lbList.length) % lbList.length;
    renderLightbox();
  }

  shots.forEach((shot) => {
    shot.addEventListener('click', () => {
      const list = visibleShots();
      openLightbox(list.indexOf(shot));
    });
  });

  if (lightbox) {
    lbPrev?.addEventListener('click', () => stepLightbox(-1));
    lbNext?.addEventListener('click', () => stepLightbox(1));
    lbClose?.addEventListener('click', () => lightbox.close());
    lightbox.addEventListener('click', (event) => {
      if (event.target === lightbox) lightbox.close();
    });
    lightbox.addEventListener('keydown', (event) => {
      if (event.key === 'ArrowLeft') { event.preventDefault(); stepLightbox(-1); }
      if (event.key === 'ArrowRight') { event.preventDefault(); stepLightbox(1); }
    });
    lightbox.addEventListener('close', () => {
      document.body.style.overflow = '';
      if (lbImage) lbImage.removeAttribute('src');
    });
  }

  /* ---------- Code tabs ---------- */
  const tabs = $$('[role="tab"]');
  tabs.forEach((tab) => {
    const select = () => {
      const panelId = tab.getAttribute('aria-controls');
      tabs.forEach((candidate) => {
        const isCurrent = candidate === tab;
        candidate.setAttribute('aria-selected', String(isCurrent));
        candidate.tabIndex = isCurrent ? 0 : -1;
        const panel = document.getElementById(candidate.getAttribute('aria-controls'));
        if (panel) panel.hidden = !isCurrent;
      });
      const panel = panelId ? document.getElementById(panelId) : null;
      if (panel) panel.hidden = false;
    };
    tab.addEventListener('click', select);
    tab.addEventListener('keydown', (event) => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
      event.preventDefault();
      const index = tabs.indexOf(tab);
      const next = tabs[(index + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length];
      next.focus();
      next.click();
    });
  });

  /* ---------- Copy buttons ---------- */
  async function copyText(text) {
    if (!text) return false;
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch (e) {
      const area = document.createElement('textarea');
      area.value = text;
      area.setAttribute('readonly', '');
      area.style.position = 'fixed';
      area.style.opacity = '0';
      document.body.appendChild(area);
      area.select();
      let ok = false;
      try { ok = document.execCommand('copy'); } catch (err) { ok = false; }
      area.remove();
      return ok;
    }
  }

  $$('[data-copy]').forEach((button) => {
    const original = button.innerHTML;
    const originalLabel = button.getAttribute('aria-label');
    button.addEventListener('click', async () => {
      const card = button.closest('.terminal-card, .code-card');
      if (!card) return;
      const panel = $('[role="tabpanel"]:not([hidden])', card) || card;
      const pre = $('pre', panel);
      const ok = await copyText(pre ? pre.innerText.trim() : '');
      if (!ok) return;
      button.classList.add('is-copied');
      button.textContent = 'Copied';
      button.setAttribute('aria-label', 'Copied');
      window.setTimeout(() => {
        button.classList.remove('is-copied');
        button.innerHTML = original;
        if (originalLabel) button.setAttribute('aria-label', originalLabel);
        else button.removeAttribute('aria-label');
      }, 1600);
    });
  });

  /* ---------- Scroll reveal ---------- */
  if (!reduceMotion.matches && 'IntersectionObserver' in window) {
    const targets = $$('.section-head, .bento-card, .use-case, .share-band, .pull-quote p, .shot, .os-card, .ink-points article, .facts-row, .footer-grid > *');
    targets.forEach((node, index) => {
      node.classList.add('reveal');
      node.style.transitionDelay = `${Math.min(index % 4, 3) * 55}ms`;
    });
    const reveal = new IntersectionObserver((entries) => {
      entries.forEach((entry) => {
        if (!entry.isIntersecting) return;
        entry.target.classList.add('is-visible');
        reveal.unobserve(entry.target);
      });
    }, { rootMargin: '0px 0px -8% 0px', threshold: 0.08 });
    targets.forEach((node) => reveal.observe(node));
  }
})();
