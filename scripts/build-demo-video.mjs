#!/usr/bin/env node
/**
 * Metis product tour — reproducible demo video builder.
 *
 * Usage:
 *   node scripts/build-demo-video.mjs
 *   ./scripts/build-demo-video.mjs
 *
 * Outputs (all owned by this task):
 *   site/assets/video/metis-tour.mp4      H.264 High / yuv420p / faststart / 30 fps
 *   site/assets/video/metis-tour.webm     VP9
 *   site/assets/video/metis-tour-poster.jpg
 *   site/assets/video/metis-tour.vtt
 *
 * Intermediates and QA stills are written under reports/demo-video/ (gitignored).
 *
 * Dependencies (no network access):
 *   - ffmpeg + ffprobe 9.x on PATH
 *   - Node 18+
 *   - Playwright 1.65 with Chromium. Resolved from the repo's e2e/node_modules,
 *     or a normal `playwright` install.
 *   - System fonts: New York / Iowan Old Style / Charter / Georgia, and the
 *     platform UI sans. Chromium falls back through the brand font stack.
 *
 * The optional site/assets/shots/raw/whiteboard-dark.png is auto-detected. If
 * present, it becomes the 23.0–28.0 s scene and the storyboard keeps its exact
 * 52.0 s nine-scene layout. If absent, the comments scene takes the 23.0–34.0 s
 * slot, so the total remains 52.0 s and the title card stays accurate.
 *
 * The script is idempotent: it rebuilds reports/demo-video from scratch and
 * atomically replaces the four deliverables only after every encode succeeds.
 */

import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const VIDEO_DIR = path.join(ROOT, 'site', 'assets', 'video');
const SRC_DIR = path.join(VIDEO_DIR, 'src');
const WORK_DIR = process.env.DEMO_WORK_DIR
  ? path.resolve(process.env.DEMO_WORK_DIR)
  : path.join(ROOT, 'reports', 'demo-video');
const QA_DIR = path.join(WORK_DIR, 'qa');
const TMP_HTML_DIR = path.join(WORK_DIR, 'html');
const WHITEBOARD = path.join(ROOT, 'site', 'assets', 'shots', 'raw', 'whiteboard-dark.png');
const EMBLEM_SRC = path.join(ROOT, 'build', 'linux', 'icons', 'scalable', 'metis.svg');

const FPS = 30;
const OUT_W = 1920;
const OUT_H = 1080;
const CROSSFADE = 0.6; // seconds, 18 frames
const CROSSFADE_FRAMES = Math.round(CROSSFADE * FPS);
const TOTAL_SECONDS = 52.0;
const INK = '0x171513';
const PAD_INK = '0x1f1c19';
const CAPTION_FADE = 0.4;

const SCENE_FRAMES = (seconds) => Math.round(seconds * FPS);
const seconds = (frames) => frames / FPS;

// ---------------------------------------------------------------------------
// Shell helpers: fail loudly, quote nothing by hand.
// ---------------------------------------------------------------------------

function run(command, args, options = {}) {
  try {
    return execFileSync(command, args, {
      cwd: ROOT,
      stdio: options.capture ? ['ignore', 'pipe', 'pipe'] : 'inherit',
      encoding: options.capture ? 'utf8' : undefined,
      maxBuffer: 64 * 1024 * 1024,
      ...options,
    });
  } catch (error) {
    const detail = options.capture && error.stderr ? `\n${error.stderr}` : '';
    throw new Error(`command failed: ${command} ${args.join(' ')}${detail}`);
  }
}

function ffmpeg(args, options = {}) {
  return run('ffmpeg', ['-hide_banner', '-loglevel', 'error', '-y', ...args], options);
}

function ffprobeJson(file) {
  const output = run('ffprobe', [
    '-v', 'error',
    '-print_format', 'json',
    '-show_format',
    '-show_streams',
    file,
  ], { capture: true });
  return JSON.parse(output);
}

function ensureDir(dir) {
  fs.mkdirSync(dir, { recursive: true });
}

function fileSize(file) {
  return fs.statSync(file).size;
}

function formatBytes(bytes) {
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${bytes} B`;
}

function assertExists(file, label) {
  if (!fs.existsSync(file)) {
    throw new Error(`${label} not found: ${path.relative(ROOT, file)}`);
  }
}

function esc(value) {
  return String(value)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;');
}

// Keep the final word pair together in the narrow caption cards. This only
// changes display wrapping; the VTT and the semantic copy are unchanged.
function keepLastWords(value) {
  const index = value.lastIndexOf(' ');
  if (index === -1) return value;
  return `${value.slice(0, index)}&nbsp;${value.slice(index + 1)}`;
}

// ---------------------------------------------------------------------------
// Scene plan.
// ---------------------------------------------------------------------------

const hasWhiteboard = fs.existsSync(WHITEBOARD);
const commentsSeconds = hasWhiteboard ? 6.0 : 11.0;

// Preferred collection capture: clean Board view, then clean Table view, then
// the legacy docs/screenshots source. The caption is unchanged.
const collectionCandidates = [
  'site/assets/shots/raw/collection-board-dark.png',
  'site/assets/shots/raw/collection-dark.png',
  'docs/screenshots/collection-dark.png',
];
const collectionSource = collectionCandidates.find((candidate) => fs.existsSync(path.join(ROOT, candidate)));
if (!collectionSource) throw new Error('no collection screenshot found');

const scenes = [
  {
    id: 'title',
    type: 'card',
    template: 'title.html',
    segment: 4.5,
    dipOut: true,
    cam: { z0: 1.012, z1: 1.0, cx0: 0.5, cx1: 0.5, cy0: 0.5, cy1: 0.5 },
    vtt: {
      start: 0.5,
      end: 4.2,
      lines: ['Your workspace, on your machine.', 'A 52-second tour'],
    },
  },
  {
    id: 'hero-dark',
    type: 'shot',
    src: 'docs/screenshots/hero-dark.png',
    segment: 6.5,
    dipIn: true,
    caption: {
      position: 'narrow',
      headline: 'Write in blocks. Build real pages.',
      subtitle: 'Callouts, checklists, code, and embeds.',
    },
    cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.505, cy0: 0.48, cy1: 0.49 },
  },
  {
    id: 'collection-dark',
    type: 'shot',
    src: collectionSource,
    segment: 6.0,
    caption: {
      position: 'normal',
      headline: 'Turn pages into databases.',
      subtitle: 'Table, board, and list views with typed properties.',
    },
    cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.505, cy0: 0.47, cy1: 0.485 },
  },
  {
    id: 'diagram-dark',
    type: 'shot',
    src: 'docs/screenshots/diagram-dark.png',
    segment: 6.0,
    caption: {
      position: 'narrow',
      headline: 'Diagram the system, right in the doc.',
      subtitle: 'Interactive Mermaid-backed diagrams.',
    },
    cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.505, cy0: 0.48, cy1: 0.49 },
  },
  ...(hasWhiteboard
    ? [{
        id: 'whiteboard-dark',
        type: 'shot',
        src: path.relative(ROOT, WHITEBOARD),
        segment: 5.0,
        caption: {
          position: 'narrow',
          headline: 'Sketch the messy part.',
          subtitle: 'An infinite HTML5 canvas, inside the page.',
        },
        cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.505, cy0: 0.48, cy1: 0.49 },
      }]
    : []),
  {
    id: 'comments-dark',
    type: 'shot',
    src: 'docs/screenshots/comments-dark.png',
    crop: { width: 2645, height: 1488, x: 475, y: 0 },
    segment: commentsSeconds,
    caption: {
      position: 'normal',
      headline: 'Feedback lands on the exact block.',
      subtitle: 'Threads, replies, and resolve — anchored in place.',
    },
    cam: { z0: 1.03, z1: 1.033, cx0: 0.49, cx1: 0.492, cy0: 0.485, cy1: 0.5 },
  },
  {
    id: 'workspace-switcher-dark',
    type: 'shot',
    src: 'docs/screenshots/workspace-switcher-dark.png',
    segment: 6.0,
    dipOut: true,
    caption: {
      position: 'top-right',
      headline: 'Local, shared, and federated.',
      subtitle: 'One switcher. OAuth 2.1. Zero ports on desktop.',
    },
    cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.49, cy0: 0.48, cy1: 0.5 },
  },
  {
    id: 'hero-light',
    type: 'shot',
    src: 'docs/screenshots/hero-light.png',
    segment: 6.5,
    dipIn: true,
    dipOut: true,
    caption: {
      position: 'narrow',
      headline: 'Your AI agent inherits your ACLs.',
      subtitle: '17 MCP tools over local stdio and hosted OAuth 2.1.',
    },
    cam: { z0: 1.03, z1: 1.045, cx0: 0.5, cx1: 0.505, cy0: 0.48, cy1: 0.49 },
  },
  {
    id: 'outro',
    type: 'card',
    template: 'outro.html',
    segment: 5.5,
    dipIn: true,
    cam: { z0: 1.0, z1: 1.008, cx0: 0.5, cx1: 0.5, cy0: 0.5, cy1: 0.5 },
    vtt: {
      start: 47.1,
      end: 51.2,
      lines: [
        'Download for macOS, Windows, and Linux.',
        'github.com/crueber/metis',
        'MIT · Local-first · Zero-port desktop',
      ],
    },
  },
];

// Compute exact frame timing. Every clip except the last carries one extra
// crossfade tail; xfade consumes that tail at each segment boundary.
let boundaryFrames = 0;
for (let index = 0; index < scenes.length; index += 1) {
  const scene = scenes[index];
  scene.startSeconds = seconds(boundaryFrames);
  scene.segmentFrames = SCENE_FRAMES(scene.segment);
  scene.clipFrames = scene.segmentFrames + (index < scenes.length - 1 ? CROSSFADE_FRAMES : 0);
  scene.endSeconds = seconds(boundaryFrames + scene.segmentFrames);
  scene.startFrame = boundaryFrames;
  boundaryFrames += scene.segmentFrames;
}
if (boundaryFrames !== SCENE_FRAMES(TOTAL_SECONDS)) {
  throw new Error(`timeline is ${seconds(boundaryFrames)}s, expected ${TOTAL_SECONDS}s`);
}
const totalFrames = boundaryFrames;

// Caption cues match the burned-in windows. The caption card fades in after a
// scene transition and is fully gone before the next transition.
for (const scene of scenes) {
  if (!scene.caption) continue;
  scene.caption.start = scene.startSeconds + 0.65;
  scene.caption.end = scene.endSeconds - 0.45;
  scene.caption.inLocal = scene.dipIn ? 0.7 : 0.5;
  scene.caption.outStartLocal = scene.segment - 0.85;
}

// ---------------------------------------------------------------------------
// Playwright.
// ---------------------------------------------------------------------------

function loadPlaywright() {
  const require = createRequire(import.meta.url);
  try {
    return require('playwright');
  } catch {
    try {
      return require(path.join(ROOT, 'e2e', 'node_modules', 'playwright'));
    } catch {
      throw new Error(
        'Playwright not found. Install it in e2e/ (npx playwright install chromium) ' +
        'or make `playwright` resolvable from Node.',
      );
    }
  }
}

function checkFonts(page) {
  return page.evaluate(() => {
    const families = {
      newYork: '16px "New York"',
      iowan: '16px "Iowan Old Style"',
      charter: '16px "Charter"',
      georgia: '16px "Georgia"',
    };
    const available = Object.fromEntries(
      Object.entries(families).map(([key, spec]) => [key, document.fonts.check(spec)]),
    );
    const headline = document.querySelector('h1, .headline');
    return {
      available,
      computed: headline ? getComputedStyle(headline).fontFamily : null,
    };
  });
}

async function renderCards() {
  ensureDir(WORK_DIR);
  ensureDir(TMP_HTML_DIR);

  // Copy the canonical emblem for the HTML cards. The original is never edited.
  assertExists(EMBLEM_SRC, 'Metis emblem');
  fs.copyFileSync(EMBLEM_SRC, path.join(SRC_DIR, 'metis.svg'));

  const { chromium } = loadPlaywright();
  const browser = await chromium.launch();
  const fontReport = {};

  try {
    // Full-screen title and outro cards at 2x for crisp typography.
    for (const scene of scenes.filter((item) => item.type === 'card')) {
      const page = await browser.newPage({
        viewport: { width: OUT_W, height: OUT_H },
        deviceScaleFactor: 2,
      });
      await page.goto(`file://${path.join(SRC_DIR, scene.template)}`);
      await page.evaluate(() => document.fonts.ready);
      await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      fontReport[scene.id] = await checkFonts(page);
      await page.screenshot({ path: path.join(WORK_DIR, `${scene.id}-card.png`) });
      await page.close();
    }

    // Transparent 1920x1080 caption overlays.
    const captionTemplate = fs.readFileSync(path.join(SRC_DIR, 'caption.html'), 'utf8');
    for (const scene of scenes.filter((item) => item.caption)) {
      const html = captionTemplate
        .replace('{{CLASS}}', scene.caption.position)
        .replace('{{HEADLINE}}', esc(scene.caption.headline))
        .replace('{{SUBTITLE}}', keepLastWords(esc(scene.caption.subtitle)));
      const htmlPath = path.join(TMP_HTML_DIR, `caption-${scene.id}.html`);
      fs.writeFileSync(htmlPath, html);
      const page = await browser.newPage({
        viewport: { width: OUT_W, height: OUT_H },
        deviceScaleFactor: 1,
      });
      await page.goto(`file://${htmlPath}`);
      await page.evaluate(() => document.fonts.ready);
      await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      fontReport[scene.id] = await checkFonts(page);
      await page.screenshot({
        path: path.join(WORK_DIR, `caption-${scene.id}.png`),
        omitBackground: true,
      });
      await page.close();
    }
  } finally {
    await browser.close();
  }

  const serif = fontReport.title?.computed ?? 'unknown';
  console.log(`cards: rendered ${scenes.filter((s) => s.type === 'card').length} cards, ` +
    `${scenes.filter((s) => s.caption).length} caption overlays`);
  console.log(`fonts: headline stack resolves to ${serif}`);
  if (fontReport.title && !fontReport.title.available.newYork) {
    console.warn('warning: New York is not available; Chromium is using a brand-stack fallback.');
  }
}

// ---------------------------------------------------------------------------
// Still prep: 16:9 framing.
//   - 16:10 source -> top crop (keeps the app chrome, trims empty bottom)
//   - wider than 16:9 -> fit width, pad with app ink (keeps comments drawer whole)
//   - otherwise -> scale / cover
// All bases become 3840x2160 for low-jitter Ken Burns.
// ---------------------------------------------------------------------------

function imageDimensions(file) {
  const output = run('ffprobe', [
    '-v', 'error',
    '-select_streams', 'v:0',
    '-show_entries', 'stream=width,height',
    '-of', 'csv=p=0',
    file,
  ], { capture: true }).trim();
  const [width, height] = output.split(',').map(Number);
  if (!width || !height) throw new Error(`could not read dimensions: ${file}`);
  return { width, height };
}

function prepareBase(scene) {
  const out = path.join(WORK_DIR, `${scene.id}-base.png`);
  if (scene.type === 'card') {
    // 3840x2160 already.
    fs.copyFileSync(path.join(WORK_DIR, `${scene.id}-card.png`), out);
    return out;
  }

  assertExists(path.join(ROOT, scene.src), `${scene.id} screenshot`);
  const { width, height } = imageDimensions(path.join(ROOT, scene.src));
  const aspect = width / height;
  let filter;
  if (scene.crop) {
    const { width: cw, height: ch, x, y } = scene.crop;
    filter = `crop=${cw}:${ch}:${x}:${y},scale=3840:2160:flags=lanczos`;
  } else if (aspect > 1.8) {
    // Wider than 16:9: show every pixel, pad vertically with the app's ink.
    filter = `scale=3840:-2:flags=lanczos,pad=3840:2160:0:(oh-ih)/2:color=${PAD_INK}`;
  } else if (aspect > 1.72) {
    filter = 'scale=3840:2160:flags=lanczos';
  } else {
    // 16:10 (and taller): crop to 16:9 from the top, preserving the chrome.
    filter = 'crop=iw:floor(iw*9/16/2)*2:0:0,scale=3840:2160:flags=lanczos';
  }
  ffmpeg(['-i', path.join(ROOT, scene.src), '-vf', filter, '-frames:v', '1', out]);
  console.log(`plate: ${scene.id} ${width}x${height} (${aspect.toFixed(3)}) -> 3840x2160`);
  return out;
}

// ---------------------------------------------------------------------------
// Scene clips.
// ---------------------------------------------------------------------------

function buildClip(scene, baseImage) {
  const out = path.join(WORK_DIR, `${scene.id}.mp4`);
  const d = scene.clipFrames;
  const denom = Math.max(d - 1, 1);
  const p = 'on';
  const zExpr = `${scene.cam.z0}+(${scene.cam.z1}-${scene.cam.z0})*${p}/${denom}`;
  const cxExpr = `${scene.cam.cx0}+(${scene.cam.cx1}-${scene.cam.cx0})*${p}/${denom}`;
  const cyExpr = `${scene.cam.cy0}+(${scene.cam.cy1}-${scene.cam.cy0})*${p}/${denom}`;
  const zoompan = [
    `zoompan=z='${zExpr}'`,
    `x='clip((${cxExpr})*iw-(iw/zoom)/2,0,iw-iw/zoom)'`,
    `y='clip((${cyExpr})*ih-(ih/zoom)/2,0,ih-ih/zoom)'`,
    `d=${d}`,
    `s=${OUT_W}x${OUT_H}`,
    'fps=30',
  ].join(':');

  const filters = [];
  const inputs = ['-i', baseImage];

  if (scene.caption) {
    inputs.push('-loop', '1', '-framerate', String(FPS), '-i', path.join(WORK_DIR, `caption-${scene.id}.png`));
    filters.push(`[0:v]${zoompan}[bg]`);
    const captionIn = scene.caption.inLocal;
    const captionOutStart = scene.caption.outStartLocal;
    filters.push(
      `[1:v]format=rgba,` +
      `fade=t=in:st=${captionIn.toFixed(3)}:d=${CAPTION_FADE}:alpha=1,` +
      `fade=t=out:st=${captionOutStart.toFixed(3)}:d=${CAPTION_FADE}:alpha=1[cap]`,
    );
    filters.push('[bg][cap]overlay=0:0:format=auto[merged]');
  } else {
    filters.push(`[0:v]${zoompan}[merged]`);
  }

  if (scene.dipIn) {
    filters.push(`[merged]fade=t=in:st=0.3:d=0.3:color=${INK}[lit]`);
  } else {
    filters.push('[merged]null[lit]');
  }

  if (scene.dipOut) {
    filters.push(
      `[lit]fade=t=out:st=${(scene.segment).toFixed(3)}:d=0.3:color=${INK}[v]`,
    );
  } else {
    filters.push('[lit]null[v]');
  }

  ffmpeg([
    ...inputs,
    '-filter_complex', filters.join(';'),
    '-map', '[v]',
    '-frames:v', String(d),
    '-r', String(FPS),
    '-an',
    '-c:v', 'libx264',
    '-preset', 'veryfast',
    '-crf', '15',
    '-pix_fmt', 'yuv420p',
    '-threads', '4',
    out,
  ]);
  console.log(`scene: ${scene.id.padEnd(24)} ${seconds(d).toFixed(2)}s (${d} frames)`);
  return out;
}

// ---------------------------------------------------------------------------
// Final assembly.
// ---------------------------------------------------------------------------

function buildFilterGraph() {
  const inputs = [];
  scenes.forEach((scene) => {
    inputs.push('-i', path.join(WORK_DIR, `${scene.id}.mp4`));
  });

  const graph = [];
  let current = '[0:v]';
  for (let index = 1; index < scenes.length; index += 1) {
    const offset = scenes[index].startSeconds;
    const output = `[x${index}]`;
    graph.push(
      `${current}[${index}:v]xfade=transition=fade:duration=${CROSSFADE}:offset=${offset.toFixed(3)}${output}`,
    );
    current = output;
  }

  graph.push(
    `${current}fade=t=in:st=0:d=0.7:color=${INK},` +
    `fade=t=out:st=${(TOTAL_SECONDS - 0.7).toFixed(3)}:d=0.7:color=${INK},` +
    'format=yuv420p[v]',
  );
  return { inputs, graph: graph.join(';') };
}

function encodeMp4(output, crf) {
  const { inputs, graph } = buildFilterGraph();
  ffmpeg([
    ...inputs,
    '-filter_complex', graph,
    '-map', '[v]',
    '-frames:v', String(totalFrames),
    '-r', String(FPS),
    '-an',
    '-c:v', 'libx264',
    '-preset', 'slow',
    '-crf', String(crf),
    '-profile:v', 'high',
    '-level:v', '4.1',
    '-pix_fmt', 'yuv420p',
    '-g', '60',
    '-keyint_min', '30',
    '-color_primaries', 'bt709',
    '-color_trc', 'bt709',
    '-colorspace', 'bt709',
    '-color_range', 'tv',
    '-movflags', '+faststart',
    '-metadata', 'title=Metis — a 52-second tour',
    '-metadata', 'comment=Atelier Press · Metis product tour',
    output,
  ]);
}

function encodeWebm(source, output, crf) {
  ffmpeg([
    '-i', source,
    '-an',
    '-c:v', 'libvpx-vp9',
    '-b:v', '0',
    '-crf', String(crf),
    '-row-mt', '1',
    '-tile-columns', '2',
    '-threads', '8',
    '-deadline', 'good',
    '-cpu-used', '2',
    '-auto-alt-ref', '1',
    '-lag-in-frames', '25',
    '-g', '60',
    '-pix_fmt', 'yuv420p',
    '-metadata', 'title=Metis — a 52-second tour',
    output,
  ]);
}

function probeSummary(file) {
  const data = ffprobeJson(file);
  const video = data.streams.find((stream) => stream.codec_type === 'video');
  const audio = data.streams.filter((stream) => stream.codec_type === 'audio');
  const frameRate = video?.avg_frame_rate ?? video?.r_frame_rate ?? '?';
  return {
    file,
    bytes: fileSize(file),
    duration: Number(data.format.duration),
    width: video?.width,
    height: video?.height,
    codec: video?.codec_name,
    profile: video?.profile,
    pixFmt: video?.pix_fmt,
    frameRate,
    frames: video?.nb_frames ? Number(video.nb_frames) : null,
    audioStreams: audio.length,
  };
}

// ---------------------------------------------------------------------------
// VTT.
// ---------------------------------------------------------------------------

function vttTimestamp(value) {
  const total = Math.max(0, value);
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = Math.floor(total % 60);
  const millis = Math.round((total - Math.floor(total)) * 1000);
  return `${String(hours).padStart(2, '0')}:${String(minutes).padStart(2, '0')}:` +
    `${String(secs).padStart(2, '0')}.${String(millis).padStart(3, '0')}`;
}

function buildVtt() {
  const cues = [];
  for (const scene of scenes) {
    if (scene.vtt) {
      cues.push({ start: scene.vtt.start, end: scene.vtt.end, lines: scene.vtt.lines });
    } else if (scene.caption) {
      cues.push({
        start: scene.caption.start,
        end: scene.caption.end,
        lines: [scene.caption.headline, scene.caption.subtitle],
      });
    }
  }
  cues.sort((a, b) => a.start - b.start);
  for (let index = 1; index < cues.length; index += 1) {
    if (cues[index].start < cues[index - 1].end) {
      throw new Error(`VTT cues overlap: ${cues[index - 1].end} > ${cues[index].start}`);
    }
  }
  const body = cues.map((cue) => (
    `${vttTimestamp(cue.start)} --> ${vttTimestamp(cue.end)}\n${cue.lines.join('\n')}`
  )).join('\n\n');
  return { text: `WEBVTT\n\n${body}\n`, cues };
}

// ---------------------------------------------------------------------------
// Main.
// ---------------------------------------------------------------------------

async function main() {
  console.log('Metis demo video build');
  console.log(`  ffmpeg: ${run('ffmpeg', ['-version'], { capture: true }).split('\n')[0]}`);
  console.log(`  whiteboard: ${hasWhiteboard ? 'included (23.0–28.0 s)' : 'absent — comments takes 23.0–34.0 s'}`);
  console.log(`  collection: ${collectionSource}`);
  console.log(`  timeline: ${TOTAL_SECONDS.toFixed(2)}s, ${totalFrames} frames, ${FPS} fps, ${OUT_W}x${OUT_H}`);

  fs.rmSync(WORK_DIR, { recursive: true, force: true });
  ensureDir(WORK_DIR);
  ensureDir(QA_DIR);
  ensureDir(TMP_HTML_DIR);
  ensureDir(VIDEO_DIR);
  assertExists(EMBLEM_SRC, 'Metis emblem');

  await renderCards();

  const baseImages = new Map();
  for (const scene of scenes) {
    baseImages.set(scene.id, prepareBase(scene));
  }

  for (const scene of scenes) {
    buildClip(scene, baseImages.get(scene.id));
  }

  const finalMp4 = path.join(WORK_DIR, 'metis-tour.mp4');
  const finalWebm = path.join(WORK_DIR, 'metis-tour.webm');
  const finalPoster = path.join(WORK_DIR, 'metis-tour-poster.jpg');
  const finalVtt = path.join(WORK_DIR, 'metis-tour.vtt');

  // MP4: CRF 20 is the quality target; only step to 21/22 if the 12 MB budget
  // would otherwise be exceeded.
  let mp4Crf = 20;
  encodeMp4(finalMp4, mp4Crf);
  while (fileSize(finalMp4) > 12 * 1024 * 1024 && mp4Crf < 22) {
    mp4Crf += 1;
    console.log(`mp4: over 12 MB, retrying at CRF ${mp4Crf}`);
    encodeMp4(finalMp4, mp4Crf);
  }

  // WebM: start at CRF 31, step up until the 10 MB budget is met.
  let webmCrf = 31;
  encodeWebm(finalMp4, finalWebm, webmCrf);
  while (fileSize(finalWebm) > 10 * 1024 * 1024 && webmCrf < 40) {
    webmCrf += 2;
    console.log(`webm: over 10 MB, retrying at CRF ${webmCrf}`);
    encodeWebm(finalMp4, finalWebm, webmCrf);
  }

  // Poster: the unzoomed opening editor scene with its caption. Use the
  // source directly, top-aligned to 16:9 so the complete app chrome, logo and
  // page header stay visible (a y=80 centre crop would cut the top bar).
  // JPEG quality is stepped until <=250 KB.
  let posterQuality = 4;
  const renderPoster = () => {
    ffmpeg([
      '-i', path.join(ROOT, 'docs/screenshots/hero-dark.png'),
      '-loop', '1', '-framerate', String(FPS),
      '-i', path.join(WORK_DIR, 'caption-hero-dark.png'),
      '-filter_complex',
      '[0:v]crop=2560:1440:0:0,scale=1920:1080:flags=lanczos[bg];' +
      '[1:v]format=rgba[cap];[bg][cap]overlay=0:0:format=auto[poster]',
      '-map', '[poster]',
      '-frames:v', '1',
      '-q:v', String(posterQuality),
      finalPoster,
    ]);
  };
  renderPoster();
  while (fileSize(finalPoster) > 250 * 1024 && posterQuality < 12) {
    posterQuality += 2;
    renderPoster();
  }

  const vtt = buildVtt();
  fs.writeFileSync(finalVtt, vtt.text, 'utf8');

  // QA stills at each cue midpoint plus a 1280-wide legibility check.
  const qaStills = [];
  for (const cue of vtt.cues) {
    const midpoint = (cue.start + cue.end) / 2;
    const file = path.join(QA_DIR, `frame-${vttTimestamp(midpoint).replaceAll(':', '-')}.png`);
    ffmpeg(['-ss', midpoint.toFixed(3), '-i', finalMp4, '-frames:v', '1', file]);
    qaStills.push({ file, at: midpoint });
  }
  const legibility = path.join(QA_DIR, 'legibility-1280.png');
  ffmpeg(['-i', qaStills[1]?.file ?? path.join(QA_DIR, 'frame-00-00-06-000.png'),
    '-vf', 'scale=1280:-2:flags=lanczos', '-frames:v', '1', legibility]);

  // Publish atomically after all encodes, probes and QA stills succeeded.
  const outputs = [
    [finalMp4, path.join(VIDEO_DIR, 'metis-tour.mp4')],
    [finalWebm, path.join(VIDEO_DIR, 'metis-tour.webm')],
    [finalPoster, path.join(VIDEO_DIR, 'metis-tour-poster.jpg')],
    [finalVtt, path.join(VIDEO_DIR, 'metis-tour.vtt')],
  ];
  for (const [source, target] of outputs) {
    fs.copyFileSync(source, target);
  }

  const mp4 = probeSummary(path.join(VIDEO_DIR, 'metis-tour.mp4'));
  const webm = probeSummary(path.join(VIDEO_DIR, 'metis-tour.webm'));
  const poster = ffprobeJson(path.join(VIDEO_DIR, 'metis-tour-poster.jpg'));
  const posterStream = poster.streams.find((stream) => stream.codec_type === 'video');

  console.log('\nDeliverables');
  for (const item of [mp4, webm]) {
    console.log(
      `  ${path.relative(ROOT, item.file).padEnd(44)} ` +
      `${formatBytes(item.bytes).padStart(9)}  ` +
      `${item.duration.toFixed(3)}s  ${item.width}x${item.height}  ` +
      `${item.frameRate} fps  ${item.codec} ${item.profile ?? ''} ${item.pixFmt}  ` +
      `${item.audioStreams === 0 ? 'no audio' : 'AUDIO PRESENT'}`,
    );
  }
  console.log(
    `  ${path.relative(ROOT, path.join(VIDEO_DIR, 'metis-tour-poster.jpg')).padEnd(44)} ` +
    `${formatBytes(fileSize(path.join(VIDEO_DIR, 'metis-tour-poster.jpg'))).padStart(9)}  ` +
    `${posterStream.width}x${posterStream.height} JPEG`,
  );
  console.log(
    `  ${path.relative(ROOT, path.join(VIDEO_DIR, 'metis-tour.vtt')).padEnd(44)} ` +
    `${formatBytes(fileSize(path.join(VIDEO_DIR, 'metis-tour.vtt'))).padStart(9)}  ` +
    `${vtt.cues.length} cues`,
  );

  console.log('\nScene timings');
  for (const scene of scenes) {
    console.log(
      `  ${scene.startSeconds.toFixed(2).padStart(5)}–${scene.endSeconds.toFixed(2).padEnd(5)}  ` +
      `${scene.segment.toFixed(2)}s  ${scene.id}`,
    );
  }
  console.log('\nVTT cues');
  for (const cue of vtt.cues) {
    console.log(`  ${vttTimestamp(cue.start)} --> ${vttTimestamp(cue.end)}  ${cue.lines[0]}`);
  }
  console.log(`\nQA stills: ${path.relative(ROOT, QA_DIR)}/  ${qaStills.length} frames + 1280px check`);
  console.log(`MP4 CRF ${mp4Crf}; WebM CRF ${webmCrf}; poster q:v ${posterQuality}`);
  if (process.env.DEMO_WORK_DIR) {
    const reportsLink = path.join(ROOT, 'reports', 'demo-video');
    ensureDir(path.dirname(reportsLink));
    fs.rmSync(reportsLink, { recursive: true, force: true });
    fs.symlinkSync(WORK_DIR, reportsLink, 'dir');
    console.log(`intermediates: reports/demo-video -> ${WORK_DIR}`);
  }

  if (mp4.bytes > 12 * 1024 * 1024) throw new Error('MP4 exceeds 12 MB');
  if (webm.bytes > 10 * 1024 * 1024) throw new Error('WebM exceeds 10 MB');
  if (posterStream.width !== 1920 || posterStream.height !== 1080) {
    throw new Error('poster is not 1920x1080');
  }
  if (fileSize(path.join(VIDEO_DIR, 'metis-tour-poster.jpg')) > 250 * 1024) {
    throw new Error('poster exceeds 250 KB');
  }
  if (mp4.audioStreams || webm.audioStreams) throw new Error('unexpected audio stream');
  if (Math.abs(mp4.duration - TOTAL_SECONDS) > 0.05) {
    throw new Error(`MP4 duration ${mp4.duration}s is not ${TOTAL_SECONDS}s`);
  }
  console.log('\nok');
}

main().catch((error) => {
  console.error(`\nbuild failed: ${error.message}`);
  process.exitCode = 1;
});
