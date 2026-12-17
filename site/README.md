# Metis marketing site

The product site published at <https://crueber.github.io/metis/>. It is plain HTML, CSS, and ES2020 with:

- no framework, no build step, and no external fonts;
- all screenshots, the demo video, and the Open Graph card served from this directory;
- one network request (GitHub's public release API) used only to resolve the newest download asset;
- a WCAG 2.2 A/AA audited layout, reduced-motion support, and a keyboard gallery.

## Preview

```sh
python3 -m http.server 8000 -d site
open http://localhost:8000/
```

The release lookup works from localhost; if it is blocked, every download link falls back to the canonical releases page.

## Layout

| Path | Purpose |
|---|---|
| `index.html` | Landing page copy, sections, gallery data, and Standalone Desktop download cards |
| `server/index.html` | Dedicated Server-Hosted Metis page, edition comparison matrix, and deployment tabs |
| `styles.css` | Atelier Press design tokens, light/dark themes, responsive layout |
| `app.js` | Theme, mobile menu, OS detection, release lookup, video chapters, filters, lightbox, copy buttons |
| `assets/shots/` | Optimized WebP screenshots (`-1280` / `-1920`) and wide `detail-*` crops |
| `assets/shots/raw/` | Full-resolution marketing captures; excluded from the Pages artifact |
| `assets/video/` | `metis-tour.mp4`, `.webm`, poster, and captions |
| `assets/video/src/` | Title/outro/caption HTML used to render the video; excluded from Pages |
| `assets/og.png` | 1200×630 social card |
| `favicon.svg`, `robots.txt`, `sitemap.xml` | Metadata |

## Regenerate screenshots

Product screenshots stay canonical in `docs/screenshots/` for the README. Marketing-only captures live in `site/assets/shots/raw/`. Both feed the optimized WebP set:

```sh
./scripts/build-site-assets.sh        # requires cwebp
```

If `site/assets/shots/raw/collection-light.png` / `collection-dark.png` exist, they override the older README captures. The `detail-*` images are explicit wide crops used by the bento cards (coordinates live in the script).

Marketing-only captures are produced against a disposable server by `e2e/demo/capture-marketing.mjs` (it never reads `~/Library/Application Support/Metis`). The page uses only the optimized derivatives; the full-resolution sources are kept for regeneration and for the video builder.

## Regenerate the demo video

```sh
node scripts/build-demo-video.mjs
```

Requires `ffmpeg`/`ffprobe` and Playwright Chromium (resolved from `e2e/node_modules`). The script:

- builds a 52-second 1920×1080 tour from the real screenshots;
- includes the whiteboard scene when `site/assets/shots/raw/whiteboard-dark.png` exists;
- writes H.264 MP4, VP9 WebM, a JPEG poster, and a matching VTT;
- keeps intermediates in `reports/demo-video/` and replaces the deliverables only after every encode succeeds.

Chapter timings are duplicated in `index.html` (`data-tour-seek`). If the storyboard changes, update both.

## Regenerate the social card

```sh
cd e2e && node site-og.mjs
```

The card source is `scripts/site/og-card.html`; the script renders it at 2×, downsamples to 1200×630, and writes both `site/assets/og.png` and `docs/social-preview.png`.

## Accessibility check

Serve the site on port 8765, then:

```sh
cd e2e && node site-a11y.mjs
```

It runs Siteimprove Alfa's WCAG 2.2 A/AA rule set on the light page, dark page, lightbox, and mobile menu. Playwright screenshots for visual review are produced by `e2e/site-qa.mjs`.

## Download behavior

`app.js` detects the visitor's OS, fetches `https://api.github.com/repos/crueber/metis/releases/latest` once, caches the response in `sessionStorage` for six hours, and rewrites the matching buttons:

| Platform | Asset |
|---|---|
| macOS (Apple silicon) | `metis-desktop-<tag>-darwin-arm64.dmg` |
| Windows x64 | `metis-desktop-<tag>-windows-amd64.tar.gz` |
| Linux x64 | `metis-desktop-<tag>-linux-amd64.tar.gz` (plus `.deb` link) |

Mobile and unknown platforms keep the `/releases/latest` fallback. There is no macOS Intel or Linux arm64 desktop bundle; Intel Macs can build from source. If release asset names change, update `assetMatchers` in `app.js`.

## Deploy

`.github/workflows/pages.yml` deploys this directory on pushes to `main` that touch `site/**` or the workflow. It:

1. fails if `index.html`, CSS, JS, the OG card, or any video deliverable is missing;
2. removes `assets/shots/raw/` and `assets/video/src/` from the published artifact;
3. uploads `site/` and deploys through the `github-pages` environment.

Pages is configured with **Source: GitHub Actions** for this repository. No `gh-pages` branch is used.
