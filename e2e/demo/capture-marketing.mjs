// Marketing screenshot capture for Metis.
//
// Spawns a throwaway hosted Metis server (helpers.startMetisServer creates an
// isolated temp data dir, mock OIDC, and local SMTP), seeds realistic product
// content through the app's own HTTP API, and captures viewport-only 2x
// screenshots. Nothing here touches the real user data directory.
//
// Run from e2e/:  node demo/capture-marketing.mjs
import fs from 'node:fs';
import path from 'node:path';
import { chromium } from '@playwright/test';
import { loginViaOIDC, startMetisServer, REPO_ROOT } from '../tests/helpers.mjs';

const OUT_DIR = path.join(REPO_ROOT, 'site', 'assets', 'shots', 'raw');
const VIEWPORT = { width: 1280, height: 800 };
const DPR = 2;
// Optional comma-separated allowlist, e.g. METIS_SHOTS=home-dark.png,whiteboard-dark.png
const ONLY_SHOTS = new Set(
  String(process.env.METIS_SHOTS || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
);
const want = (name) => ONLY_SHOTS.size === 0 || ONLY_SHOTS.has(name);

fs.mkdirSync(OUT_DIR, { recursive: true });

const OWNER = { email: 'alex@northwind.studio', name: 'Alex Rivera', groups: ['metis_admin'] };
const TEAMMATE = { email: 'nadia@northwind.studio', name: 'Nadia Chen', groups: ['metis_user'] };
const WS_NAME = 'Product Studio';

const log = (...args) => console.log('[shots]', ...args);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function api(page, method, url, body) {
  const result = await page.evaluate(async ({ method, url, body }) => {
    const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
    const res = await fetch(url, {
      method,
      headers: {
        'Content-Type': 'application/json',
        'X-CSRF-Token': csrf,
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await res.text();
    let json = null;
    try { json = text ? JSON.parse(text) : null; } catch { /* non-JSON */ }
    return { ok: res.ok, status: res.status, json, text: text.slice(0, 500) };
  }, { method, url, body });
  if (!result.ok) {
    throw new Error(`${method} ${url} -> ${result.status}: ${result.text}`);
  }
  return result.json;
}

const text = (v) => [{ t: 'text', v }];

function block(type, props) {
  return { op_id: crypto.randomUUID(), op: 'insert', client_block_id: crypto.randomUUID(), type, props };
}

async function createPage(page, wsId, title, { icon, parentId } = {}) {
  const res = await api(page, 'POST', '/api/v1/pages', {
    workspace_id: wsId,
    title,
    ...(icon ? { icon } : {}),
    ...(parentId ? { parent_page_id: parentId } : {}),
  });
  const pg = res.page || res;
  if (!pg?.id) throw new Error(`page create failed: ${JSON.stringify(res)}`);
  return pg;
}

async function insertBlocks(page, pageId, baseVersion, ops) {
  return api(page, 'POST', `/api/v1/pages/${pageId}/ops`, {
    base_version: baseVersion,
    atomic: true,
    ops,
  });
}

async function setBlocks(page, pg, blocks) {
  const ops = blocks.map(([type, props]) => block(type, props));
  for (let i = 1; i < ops.length; i++) {
    ops[i].after_id = ops[i - 1].client_block_id;
  }
  return insertBlocks(page, pg.id, pg.version, ops);
}

async function gotoStable(page, url, settle = 500) {
  await page.goto(url, { waitUntil: 'networkidle' });
  await sleep(settle);
}

async function waitSynced(page) {
  try {
    await page.waitForFunction(() => {
      const pill = document.querySelector('#page-version-pill');
      if (!pill) return true;
      const state = pill.getAttribute('data-sync-state');
      return state === 'synced' || state === 'saved';
    }, { timeout: 7000 });
  } catch {
    // Some screens have no sync pill.
  }
  await sleep(400);
}

async function shoot(page, name, settle = 650) {
  await waitSynced(page);
  await page.mouse.move(VIEWPORT.width - 6, 6);
  await sleep(settle);
  const file = path.join(OUT_DIR, name);
  await page.screenshot({ path: file, animations: 'disabled' });
  const stat = fs.statSync(file);
  log(`captured ${name} (${(stat.size / 1024).toFixed(0)} KB)`);
  return file;
}

// The whiteboard plugin currently appends a stray "null" text node above its
// toolbar (wrap.replaceChildren(errBanner, ...) with a null error banner).
// Remove only that text node so the screenshot shows the real block chrome.
async function stripWhiteboardNull(page) {
  const removed = await page.evaluate(() => {
    let count = 0;
    for (const wb of document.querySelectorAll('.wb-block')) {
      for (const node of [...wb.childNodes]) {
        if (node.nodeType === Node.TEXT_NODE && node.textContent.trim() === 'null') {
          node.remove();
          count += 1;
        }
      }
    }
    return count;
  });
  log(`whiteboard stray-null text nodes removed: ${removed}`);
}

// Home always renders an onboarding callout even when the workspace is active.
// Drop the card for this staged shot only; no other home content is changed.
async function hideHomeOnboardingCallout(page) {
  const removed = await page.evaluate(() => {
    const card = document.querySelector('.home-two-col .home-panel .doc-callout');
    if (!card) return false;
    card.remove();
    return true;
  });
  log(`home onboarding callout hidden: ${removed}`);
}

function whiteboardProps() {
  const sticky = (id, c, x, label, detail) => ({
    id, t: 'sticky', c, x, y: 96, w: 172, h: 116,
    text: `${label}\n${detail}`,
  });
  return {
    height: 500,
    grid: true,
    snap: true,
    view: { x: 0, y: 0, zoom: 1 },
    caption: 'First-session onboarding — three moments that matter',
    elements: [
      { id: 'hl', t: 'hi', c: 'amber', sw: 12, pts: [[18, 150], [120, 156], [260, 150], [400, 158], [540, 150], [690, 156]] },
      sticky('a', 'amber', 22, 'Welcome', 'Choose a starting point'),
      sticky('b', 'blue', 274, 'Invite', 'Bring the whole team in'),
      sticky('c', 'green', 500, 'First page', 'Write it, then share it'),
      { id: 'arr1', t: 'arrow', c: 'ink', sw: 2, x: 198, y: 154, x2: 270, y2: 154, from: { id: 'a', a: 'right' }, to: { id: 'b', a: 'left' } },
      { id: 'arr2', t: 'arrow', c: 'ink', sw: 2, x: 450, y: 154, x2: 496, y2: 154, from: { id: 'b', a: 'right' }, to: { id: 'c', a: 'left' } },
      { id: 'label', t: 'text', c: 'accent', x: 22, y: 260, w: 500, h: 34, fs: 23, text: 'First ten minutes, zero setup' },
      { id: 'under', t: 'pen', c: 'accent', sw: 4, pts: [[24, 306], [90, 310], [170, 306], [250, 312], [330, 307], [410, 311], [470, 306]] },
      { id: 'loop', t: 'pen', c: 'blue', sw: 2.5, pts: [[560, 268], [600, 256], [640, 266], [664, 288], [650, 308], [612, 312], [584, 296], [592, 276]] },
    ],
  };
}

async function seedWorkspace(ownerPage) {
  const created = await api(ownerPage, 'POST', '/api/v1/workspaces', { name: WS_NAME, kind: 'shared' });
  const ws = created.workspace;
  const wsSlug = ws.slug;

  const handbook = await createPage(ownerPage, ws.id, 'Q3 Launch Handbook', { icon: '🚀' });
  const review = await createPage(ownerPage, ws.id, 'Launch Readiness Review', { icon: '✅', parentId: handbook.id });
  const decisions = await createPage(ownerPage, ws.id, 'Design Decisions', { icon: '🎨' });
  const roadmap = await createPage(ownerPage, ws.id, 'Release Roadmap', { icon: '🗓️' });
  const brand = await createPage(ownerPage, ws.id, 'Brand Voice', { icon: '✍️' });
  const research = await createPage(ownerPage, ws.id, 'Research Notes', { icon: '🔎' });
  const workshop = await createPage(ownerPage, ws.id, 'Workshop — Onboarding Flow', { icon: '🧭' });

  await setBlocks(ownerPage, handbook, [
    ['paragraph', { text: text('Everything the team needs for the September launch — the story, the owners, and the final go-live checklist.') }],
    ['callout', {
      icon: 'info',
      tone: 'info',
      text: text('Launch day is September 12. Content freezes on the 5th, and no scope changes land after the 8th.'),
    }],
    ['heading', { level: 2, text: text('Launch checklist') }],
    ['todo', {
      checked: false,
      items: [
        { text: text('Finalize pricing page copy'), checked: true },
        { text: text('Record the 90-second product tour'), checked: true },
        { text: text('QA the invite flow on a small screen'), checked: false },
        { text: text('Brief support on the top five launch questions'), checked: false },
      ],
    }],
    ['heading', { level: 2, text: text('Release note snippet') }],
    ['code', {
      language: 'bash',
      caption: 'One deploy train, one rollback plan',
      code: 'RELEASE=q3-launch\nTAG=v1.8.0\nWINDOW=2026-09-12T16:00Z\nROLLBACK=previous-green\n',
    }],
  ]);

  await setBlocks(ownerPage, review, [
    ['paragraph', { text: text('A 30-minute pass through the launch surface, one day before the freeze.') }],
    ['heading', { level: 2, text: text('What we verify') }],
    ['bullet_list', { items: [
      { text: text('New accounts can create a first page in under a minute.') },
      { text: text('Invites land, accept cleanly, and respect the chosen role.') },
      { text: text('Published pages render without app chrome.') },
      { text: text('Search finds the handbook from a cold start.') },
    ] }],
    ['callout', { icon: 'check', tone: 'success', text: text('Sign-off belongs to the launch owner, not the release manager.') }],
  ]);

  await setBlocks(ownerPage, decisions, [
    ['paragraph', { text: text('A running log of the product decisions that shape Metis — and the reasons behind them.') }],
    ['heading', { level: 2, text: text('Blocks are the unit of thought') }],
    ['paragraph', { text: text('A page is a sequence of typed blocks, not a freeform canvas. Every block has a schema, so search, export, comments, and permissions all speak the same language.') }],
    ['heading', { level: 2, text: text('Navigation stays shallow') }],
    ['paragraph', { text: text('One page tree per workspace, with favorites and recents for the paths people actually walk. Depth is available; it is never required.') }],
    ['callout', { icon: 'note', tone: 'neutral', text: text('If a decision needs a meeting to explain, it needs a page to live on.') }],
  ]);

  await setBlocks(ownerPage, roadmap, [
    ['paragraph', { text: text('The launch window is fixed. Scope flexes around it, never the other way around.') }],
    ['table', {
      header: true,
      rows: [
        [[{ t: 'text', v: 'Phase' }], [{ t: 'text', v: 'Window' }], [{ t: 'text', v: 'Owner' }], [{ t: 'text', v: 'Status' }]],
        [[{ t: 'text', v: 'Content freeze' }], [{ t: 'text', v: 'Sep 5' }], [{ t: 'text', v: 'Nadia Chen' }], [{ t: 'text', v: 'On track' }]],
        [[{ t: 'text', v: 'Release candidate' }], [{ t: 'text', v: 'Sep 8' }], [{ t: 'text', v: 'Alex Rivera' }], [{ t: 'text', v: 'In review' }]],
        [[{ t: 'text', v: 'Launch' }], [{ t: 'text', v: 'Sep 12' }], [{ t: 'text', v: 'Alex Rivera' }], [{ t: 'text', v: 'Scheduled' }]],
        [[{ t: 'text', v: 'Retrospective' }], [{ t: 'text', v: 'Sep 19' }], [{ t: 'text', v: 'Whole team' }], [{ t: 'text', v: 'Planned' }]],
      ],
    }],
  ]);

  await setBlocks(ownerPage, brand, [
    ['paragraph', { text: text('How Metis sounds when we are at our best: calm, specific, and allergic to hype.') }],
    ['heading', { level: 2, text: text('Three rules') }],
    ['numbered_list', { items: [
      { text: text('Name the work, not the magic.') },
      { text: text('Prefer one concrete example to three adjectives.') },
      { text: text('Say what the product does, then stop.') },
    ] }],
    ['callout', { icon: 'tip', tone: 'accent', text: text('The best line in the launch copy is the one a customer could repeat from memory.') }],
  ]);

  await setBlocks(ownerPage, research, [
    ['paragraph', { text: text('Twelve interviews with small product teams, condensed into the patterns that kept repeating.') }],
    ['heading', { level: 2, text: text('What we heard') }],
    ['bullet_list', { items: [
      { text: text('“Our docs live in four tools and none of them agree.”') },
      { text: text('People want a shared surface without a migration project.') },
      { text: text('Search is the first feature they test, and the one they judge hardest.') },
      { text: text('Invites are where trust is won or lost.') },
    ] }],
    ['heading', { level: 2, text: text('What we are not building') }],
    ['paragraph', { text: text('A general-purpose project tracker. Metis should sit beside the work, not become another system to maintain.') }],
  ]);

  await setBlocks(ownerPage, workshop, [
    ['whiteboard', whiteboardProps()],
  ]);

  return { ws, wsSlug, handbook, review, decisions, roadmap, brand, research, workshop };
}

async function removeStarterPage(ownerPage, wsId) {
  const list = await api(ownerPage, 'GET', `/api/v1/pages?workspace_id=${encodeURIComponent(wsId)}`);
  const welcome = (list.pages || []).find((p) => /welcome to/i.test(p.title || '') && !p.parent_page_id);
  if (welcome) {
    await api(ownerPage, 'DELETE', `/api/v1/pages/${welcome.id}`);
    log('removed starter page', welcome.title);
  }
}

async function readDbBootstrap(ownerPage, server, wsSlug, collectionPageId) {
  const html = await ownerPage.evaluate(async (url) => (await fetch(url)).text(), `${server.baseURL}/w/${wsSlug}/p/${collectionPageId}`);
  const match = html.match(/<script type="application\/json" class="db-bootstrap">([\s\S]*?)<\/script>/);
  if (!match) throw new Error('database bootstrap not found');
  return JSON.parse(match[1]);
}

// Replace the Release Roadmap page's static table with a real embedded collection.
// The collection page is a child titled "Launch Roadmap"; its name is data, not
// a label, and it is never "Untitled Database".
async function seedRoadmapCollection(ownerPage, server, wsSlug, ws, roadmapPage) {
  const created = await api(ownerPage, 'POST', '/api/v1/collections', {
    workspace_id: ws.id,
    parent_page_id: roadmapPage.id,
    name: 'Launch Roadmap',
    row_id_prefix: 'DB',
    template: 'blank',
  });
  const coll = created.collection;
  const collPageId = created.page.id;

  const boot = await readDbBootstrap(ownerPage, server, wsSlug, collPageId);
  const propByName = new Map((boot.properties || []).map((p) => [p.name, p]));
  const category = propByName.get('Category');
  const notes = propByName.get('Notes');
  if (!category || !notes) throw new Error('roadmap properties missing');

  const rows = [
    ['Editorial Masthead covers & emoji picker', 'general', 'Shipped (v0.1)'],
    ['Zero-port Wails desktop (all platforms)', 'general', 'Shipped (v0.1)'],
    ['OAuth 2.1 + PKCE for hosted MCP', 'reference', 'Active'],
    ['Unified local & federated switcher', 'reference', 'Active UX'],
    ['Valkey edit leases & live watch', 'archive', 'ADR-034'],
    ['Private RustFS / S3 offload', 'archive', 'Cluster'],
  ];
  for (const [title, cat, note] of rows) {
    await api(ownerPage, 'POST', `/api/v1/collections/${coll.id}/rows`, {
      title,
      values: {
        [category.id]: cat,
        [notes.id]: note,
      },
    });
  }

  // Swap the static table for the embedded collection block.
  const snapshot = await api(ownerPage, 'GET', `/api/v1/pages/${roadmapPage.id}/snapshot`);
  const table = (snapshot.blocks || []).find((b) => b.type === 'table');
  const intro = (snapshot.blocks || []).find((b) => b.type === 'paragraph');
  const ops = [];
  if (table) {
    ops.push({ op_id: crypto.randomUUID(), op: 'delete', block_id: table.id });
  }
  ops.push({
    op_id: crypto.randomUUID(),
    op: 'insert',
    client_block_id: crypto.randomUUID(),
    type: 'database',
    ...(intro ? { after_id: intro.id } : {}),
    props: { collection_id: coll.id, view_id: coll.default_view_id },
  });
  await insertBlocks(ownerPage, roadmapPage.id, snapshot.page.version, ops);
  log('embedded collection', coll.name, collPageId);
  return { collection: coll, collectionPageId: collPageId };
}

async function main() {
  const server = await startMetisServer();
  const browser = await chromium.launch();
  const captures = [];
  try {
    const dark = await browser.newContext({
      viewport: VIEWPORT,
      deviceScaleFactor: DPR,
      colorScheme: 'dark',
    });
    const page = await dark.newPage();
    await loginViaOIDC(page, server, OWNER);
    await api(page, 'PATCH', '/api/v1/me/preferences', { theme: 'dark' });

    const seed = await seedWorkspace(page);
    const { ws, wsSlug } = seed;
    log('seeded workspace', wsSlug);
    await seedRoadmapCollection(page, server, wsSlug, ws, seed.roadmap);

    // Drop the stock "Welcome to Product Studio" starter page so the sidebar is
    // the team's own workspace, not a template.
    await removeStarterPage(page, ws.id);

    // A second real person makes sharing, comments, and the Inbox honest.
    const teammateCtx = await browser.newContext({
      viewport: VIEWPORT,
      deviceScaleFactor: DPR,
      colorScheme: 'dark',
    });
    const teammate = await teammateCtx.newPage();
    await loginViaOIDC(teammate, server, TEAMMATE);
    const directory = await api(page, 'GET', '/api/v1/users/directory');
    const teammateUser = (directory.users || []).find((u) => u.email === TEAMMATE.email);
    const ownerUser = (directory.users || []).find((u) => u.email === OWNER.email);
    if (!teammateUser || !ownerUser) throw new Error('user directory lookup failed');
    await api(page, 'POST', `/api/v1/workspaces/${ws.id}/members`, {
      user_id: teammateUser.id,
      role: 'member',
    });
    await api(page, 'POST', `/api/v1/pages/${seed.handbook.id}/invite`, {
      email: TEAMMATE.email,
      role: 'edit',
    });
    await api(page, 'PATCH', `/api/v1/pages/${seed.handbook.id}/share`, {
      general_role: 'view',
      restricted: false,
    });

    // Nadia asks for access to the review page, then leaves a real mention on the
    // handbook. Both become unread inbox items for Alex.
    await api(page, 'PATCH', `/api/v1/pages/${seed.review.id}/share`, {
      general_role: '',
      restricted: true,
    });
    await gotoStable(teammate, `${server.baseURL}/w/${wsSlug}/p/${seed.review.id}`, 300);
    await api(teammate, 'POST', `/api/v1/pages/${seed.review.id}/access-requests`, { desired_role: 'edit' });

    await gotoStable(teammate, `${server.baseURL}/w/${wsSlug}/p/${seed.handbook.id}`, 500);
    const snapshot = await api(teammate, 'GET', `/api/v1/pages/${seed.handbook.id}/snapshot`);
    const anchor = (snapshot.blocks || []).find((b) => b.type === 'paragraph');
    if (!anchor) throw new Error('no paragraph anchor for comment');
    await api(teammate, 'POST', `/api/v1/pages/${seed.handbook.id}/threads`, {
      block_id: anchor.id,
      spans: [
        { t: 'mention', id: ownerUser.id, v: '@Alex Rivera' },
        { t: 'text', v: ' I tightened the launch checklist and flagged the export QA gap — can you confirm the freeze date before I brief support?' },
      ],
      text: '@Alex Rivera I tightened the launch checklist and flagged the export QA gap — can you confirm the freeze date before I brief support?',
    });
    log('seeded teammate activity');

    // Visits feed Recent. Visit the handbook last so it leads the row.
    for (const pg of [seed.brand, seed.research, seed.roadmap, seed.decisions, seed.handbook]) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${pg.id}`, 120);
    }

    // Pin through the same Home form the product uses.
    for (const pg of [seed.handbook, seed.decisions, seed.roadmap]) {
      await page.evaluate(async ({ slug, pageId }) => {
        const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
        const body = new URLSearchParams({ csrf_token: csrf, page_id: pageId, action: 'pin' });
        await fetch(`/w/${slug}/home/pin`, { method: 'POST', body });
      }, { slug: wsSlug, pageId: pg.id });
    }
    for (const pg of [seed.brand, seed.research]) {
      await api(page, 'PATCH', `/api/v1/pages/${pg.id}/state`, { favorited: true });
    }

    if (want('home-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/home`, 700);
      await hideHomeOnboardingCallout(page);
      await sleep(250);
      captures.push(await shoot(page, 'home-dark.png'));
    }

    if (want('search-dark.png')) {
      await page.keyboard.press(process.platform === 'darwin' ? 'Meta+k' : 'Control+k');
      await page.locator('#qf-input').waitFor({ state: 'visible' });
      await page.locator('#qf-input').fill('launch');
      await sleep(700);
      captures.push(await shoot(page, 'search-dark.png'));
      await page.keyboard.press('Escape');
    }

    if (want('editor-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.handbook.id}`, 700);
      captures.push(await shoot(page, 'editor-dark.png'));
    }

    if (want('share-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.handbook.id}`, 700);
      await page.click('#open-share');
      await page.locator('#share-modal').waitFor({ state: 'visible' });
      await sleep(600);
      captures.push(await shoot(page, 'share-dark.png'));
      await page.keyboard.press('Escape');
    }

    if (want('inbox-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/inbox`, 700);
      captures.push(await shoot(page, 'inbox-dark.png'));
    }

    if (want('mcp-settings-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/settings/mcp`, 700);
      captures.push(await shoot(page, 'mcp-settings-dark.png'));
    }

    if (want('whiteboard-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.workshop.id}`, 900);
      await stripWhiteboardNull(page);
      await sleep(300);
      captures.push(await shoot(page, 'whiteboard-dark.png', 900));
    }

    if (want('collection-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.roadmap.id}`, 800);
      captures.push(await shoot(page, 'collection-dark.png', 800));
    }

    if (want('collection-board-dark.png')) {
      await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.roadmap.id}`, 800);
      const boardTab = page.locator('.view-tab[data-db-view-kind="board"]').first();
      await boardTab.click();
      await page.locator('.db-board').waitFor({ state: 'visible', timeout: 10000 });
      await page.waitForLoadState('networkidle').catch(() => {});
      await page.evaluate(() => document.activeElement?.blur());
      await sleep(500);
      captures.push(await shoot(page, 'collection-board-dark.png', 800));
    }

    // The roadmap collection is captured in both themes from the same page/rows.
    if (want('collection-light.png') || want('editor-light.png')) {
      await api(page, 'PATCH', '/api/v1/me/preferences', { theme: 'light' });
      await page.emulateMedia({ colorScheme: 'light' });

      if (want('collection-light.png')) {
        await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.roadmap.id}`, 800);
        captures.push(await shoot(page, 'collection-light.png', 800));
      }

      if (want('editor-light.png')) {
        await gotoStable(page, `${server.baseURL}/w/${wsSlug}/p/${seed.handbook.id}`, 800);
        captures.push(await shoot(page, 'editor-light.png', 800));
      }
    }

    await teammateCtx.close();
    await dark.close();
    log('done', captures.length);
  } finally {
    await browser.close().catch(() => {});
    await server.stop().catch(() => {});
  }
}

main().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
