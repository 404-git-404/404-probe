// v1.6.1 GM-S1 acceptance suite: Outbound Canvas Interaction Redesign
// Covers: dynamic visibility & auto-collapse, single header output port (selector green / urltest purple),
// wire-drag & child-group drawer drag + merge animation, free 2D node drag & v:3/v:1 layout storage,
// wheel/Shift+wheel/blank-drag pan with bounds clamping, first-time guided tour & '?' replay,
// right sidebar legend/help contrast, XSS safety, switch/refresh separation, 300-node performance
// (refresh longtask + wire-drag & sub-drag frame times), and dark/light screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const AgentState = require('../web/static/agent-state.js');
globalThis.AgentState = AgentState;
const Selector = require('../web/static/selector.js');
globalThis.Selector = Selector;
const OutboundCanvas = require('../web/static/outbound-canvas.js');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const screensDir = process.env.V161_GM_S1_SCREENS || '';
const v170ScreensDir = process.env.V170_GM_S1_SCREENS || '';
const exampleSkinPath = path.join(__dirname, '..', 'internal/server/skin_example.json');
const styleCssPath = path.join(__dirname, '..', 'web/static/style.css');

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function captureTo(dir, page, name, locator = null) {
  if (!dir) return;
  fs.mkdirSync(dir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(dir, name + '.png');
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

async function capture(page, name, locator = null) {
  return captureTo(screensDir, page, name, locator);
}

function skinCssFromJSON(skin) {
  const build = (sel, vars) => {
    const entries = Object.entries(vars || {}).map(([k, v]) => `${k}:${v};`).join('');
    return `${sel}{${entries}}\n`;
  };
  return build(':root:not([data-theme=dark])', skin.light) + build(':root[data-theme=dark]', skin.dark);
}

// Rich synthetic graph with:
// - Top-level selectors Streaming (current: Auto-HK) and Proxy (current: Manual-JP)
// - Active child groups: Auto-HK (urltest), Manual-JP (selector)
// - Initially hidden child group: Backup-Sub (selector) with unique exit sg-only
// - Shared exits (direct, us-vless), unique exits (hk-hy2, hk-ss, jp-vless, sg-only), unreferenced orphan-exit
function makeRichGraph(now) {
  return {
    configured: true,
    available: true,
    status: 'connected',
    stale: false,
    order_source: 'config',
    checked_at: now - 45000,
    updated_at: now - 45000,
    agent_version: 'v1.6.0',
    graph_state: 'ok',
    graph: {
      nodes: [
        {
          name: 'Streaming',
          type: 'selector',
          current: 'Auto-HK',
          choices: ['Auto-HK', 'Manual-JP', 'Backup-Sub', 'direct'],
        },
        {
          name: 'Proxy',
          type: 'selector',
          current: 'Manual-JP',
          choices: ['Manual-JP', 'Auto-HK', 'us-vless', 'direct'],
        },
        {
          name: 'Auto-HK',
          type: 'urltest',
          current: 'hk-hy2',
          choices: ['hk-hy2', 'hk-ss', 'direct'],
        },
        {
          name: 'Manual-JP',
          type: 'selector',
          current: 'jp-vless',
          choices: ['jp-vless', 'us-vless', 'direct'],
        },
        {
          name: 'Backup-Sub',
          type: 'selector',
          current: 'sg-only',
          choices: ['sg-only', 'direct'],
        },
        {name: 'hk-hy2', type: 'hysteria2', delay_ms: 38},
        {name: 'hk-ss', type: 'shadowsocks', delay_ms: 0},
        {name: 'jp-vless', type: 'vless', delay_ms: 62},
        {name: 'us-vless', type: 'vless', delay_ms: 145},
        {name: 'sg-only', type: 'vless', delay_ms: 88},
        {name: 'direct', type: 'direct'},
        {name: 'orphan-exit', type: 'block'},
      ],
    },
  };
}

// ---------------------------------------------------------------------------
// 1. Unit tests: dynamic visibility, auto-collapse, shared child/exit retention,
//    multi-depth longest-path layering, cycle safety, v:3/v:1 storage, CSS tokens
// ---------------------------------------------------------------------------
test('unit: visibility rules, auto-collapse, shared retention, no column labels, cycle safety, v3/v1 storage, and CSS tokens', () => {
  const rich = makeRichGraph(Date.now());
  const layout = OutboundCanvas.computeLayout(rich.graph);
  assert.equal(layout.hasGroups, true);
  assert.equal(layout.columns.length, 3);
  assert.equal('colLabels' in layout, false);
  assert.deepEqual(layout.columns[0].map(n => n.name), ['Streaming', 'Proxy']);
  // Active child groups Auto-HK & Manual-JP are visible; unused Backup-Sub is hidden.
  assert.deepEqual(layout.columns[1].map(n => n.name), ['Auto-HK', 'Manual-JP']);
  assert.equal(layout.nodes.has('Backup-Sub'), false);
  // The drawer has the union of visible group exit members. The canvas has current exits.
  const exitNames = layout.columns[2].map(n => n.name);
  assert.deepEqual(exitNames, ['hk-hy2', 'jp-vless']);
  assert.deepEqual([...layout.exits.keys()], ['direct', 'us-vless', 'hk-hy2', 'hk-ss', 'jp-vless']);
  assert.equal(layout.exits.has('sg-only'), false);
  assert.equal(layout.exits.has('orphan-exit'), false);
  assert.deepEqual(layout.exits.get('direct').groups, ['Streaming', 'Proxy', 'Auto-HK', 'Manual-JP']);

  // Switch Streaming to direct -> Auto-HK and its unique exits (hk-hy2, hk-ss) collapse; direct stays.
  const collapsedGraph = structuredClone(rich.graph);
  collapsedGraph.nodes.find(n => n.name === 'Streaming').current = 'direct';
  const collapsed = OutboundCanvas.computeLayout(collapsedGraph);
  assert.equal(collapsed.nodes.has('Auto-HK'), false);
  assert.equal(collapsed.nodes.has('hk-hy2'), false);
  assert.equal(collapsed.nodes.has('hk-ss'), false);
  assert.equal(collapsed.nodes.has('Manual-JP'), true);
  assert.equal(collapsed.nodes.has('direct'), true);

  // Two groups share Manual-JP: Streaming -> Manual-JP & Proxy -> Manual-JP -> only 1 Manual-JP node,
  // and when Streaming switches away to direct, Manual-JP remains visible.
  const sharedGraph = structuredClone(rich.graph);
  sharedGraph.nodes.find(n => n.name === 'Streaming').current = 'Manual-JP';
  const sharedLayout = OutboundCanvas.computeLayout(sharedGraph);
  assert.equal(sharedLayout.columns[1].filter(n => n.name === 'Manual-JP').length, 1);
  assert.equal(sharedLayout.edges.filter(e => e.to === 'Manual-JP' && e.isCurrent).length, 2);

  // Candidate edges only connect selector groups to visible direct EXIT members (never child groups).
  const candToChild = layout.edges.filter(e => !e.isCurrent && (e.to === 'Auto-HK' || e.to === 'Manual-JP'));
  assert.equal(candToChild.length, 0);

  // Multi-depth longest-path layering: Root -> Mid -> Deep -> exit-1
  const multiDepth = OutboundCanvas.computeLayout({
    nodes: [
      {name: 'Root', type: 'selector', current: 'Mid', choices: ['Mid', 'Deep']},
      {name: 'Mid', type: 'selector', current: 'Deep', choices: ['Deep']},
      {name: 'Deep', type: 'urltest', current: 'exit-1', choices: ['exit-1']},
      {name: 'exit-1', type: 'vless', delay_ms: 25},
    ],
  });
  assert.equal('colLabels' in multiDepth, false);
  assert.equal(multiDepth.columnOf.get('Root'), 0);
  assert.equal(multiDepth.columnOf.get('Mid'), 1);
  assert.equal(multiDepth.columnOf.get('Deep'), 2);
  assert.equal(multiDepth.columnOf.get('exit-1'), 3);

  // Cycle protection: back-edge omitted without throwing
  const cyclic = OutboundCanvas.computeLayout({
    nodes: [
      {name: 'G1', type: 'selector', current: 'G2', choices: ['G2', 'e1']},
      {name: 'G2', type: 'selector', current: 'G1', choices: ['G1', 'e1']},
      {name: 'e1', type: 'direct'},
    ],
  });
  assert.equal(cyclic.hasGroups, true);
  assert.equal(cyclic.edges.some(e => e.from === 'G2' && e.to === 'G1'), false);
  assert.equal(cyclic.edges.some(e => e.from === 'G1' && e.to === 'G2'), true);

  // No groups
  const noGroups = OutboundCanvas.computeLayout({nodes: [{name: 'direct', type: 'direct'}]});
  assert.equal(noGroups.hasGroups, false);

  // Storage v:3 write/read + v:1 backward-compatible group read (auto X, saved Y)
  const store = new Map();
  const mockStorage = {
    getItem: k => store.has(k) ? store.get(k) : null,
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: k => store.delete(k),
  };
  mockStorage.setItem(OutboundCanvas.LAYOUT_KEY_PREFIX + 'ag1', JSON.stringify({v: 1, positions: [['Streaming', 195], ['__proto__', 310]]}));
  const loadedV1 = OutboundCanvas.readSavedLayout(mockStorage, 'ag1', new Map([['Streaming', {type: 'selector'}], ['__proto__', {type: 'urltest'}]]));
  assert.deepEqual(loadedV1.get('Streaming'), {x: null, y: 195});
  assert.deepEqual(loadedV1.get('__proto__'), {x: null, y: 310});

  const v3Map = new Map([['__proto__', {x: 120, y: 210}], ['constructor', {x: 420, y: 150}]]);
  OutboundCanvas.writeSavedLayout(mockStorage, 'ag2', v3Map);
  const rawV3 = JSON.parse(mockStorage.getItem(OutboundCanvas.LAYOUT_KEY_PREFIX + 'ag2'));
  assert.equal(rawV3.v, 3);
  const loadedV3 = OutboundCanvas.readSavedLayout(mockStorage, 'ag2', new Map([['__proto__', {type: 'selector'}], ['constructor', {type: 'vless'}]]));
  assert.deepEqual(loadedV3.get('__proto__'), {x: 120, y: 210});
  assert.deepEqual(loadedV3.get('constructor'), {x: 420, y: 150});

  // Sidebar badges & Selector error translations
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: false}}), {text: '无 sing-box', tone: 'muted'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'not_detected'}}), {text: '无 sing-box', tone: 'muted'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.5.1', outbounds: {configured: true, status: 'connected', stale: false}}), {text: '需升级', tone: 'warn'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'connected', stale: true}}), {text: '过期', tone: 'warn'});
  assert.equal(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'connected', stale: false}}), null);
  assert.equal(Selector.translateError('switch_failed'), 'Clash API 拒绝了切换');

  // CSS token parity between light & dark in style.css
  const styleCss = fs.readFileSync(styleCssPath, 'utf8');
  const [lightPart, darkRest] = styleCss.split(':root[data-theme=dark]{');
  const darkPart = darkRest.slice(0, darkRest.indexOf('}'));
  const extract = block => new Set([...block.matchAll(/(--color-outbound-canvas-[a-zA-Z0-9_-]+)\s*:/g)].map(m => m[1]));
  const lightVars = extract(lightPart);
  const darkVars = extract(darkPart);
  assert.ok(lightVars.size >= 25, `expected >=25 outbound canvas tokens, got ${lightVars.size}`);
  assert.deepEqual([...lightVars].sort(), [...darkVars].sort());
});

// ---------------------------------------------------------------------------
// Helper to set up a browser scenario
// ---------------------------------------------------------------------------
async function openScenario({width = 1440, height = 900, theme = 'dark', skinCSS = '', configureAgents = null, tourDone = true} = {}) {
  const now = Date.now();
  const graphByAgent = new Map();
  const graphRequests = [];
  const switchRequests = [];
  let switchHandler = null;
  let failGraphReads = 0;
  const jobs = new Map();
  let jobCounter = 1;

  graphByAgent.set(ID(0), makeRichGraph(now));
  graphByAgent.set(ID(1), {
    configured: true, available: true, status: 'connected', stale: false,
    order_source: 'name', checked_at: now - 30000, updated_at: now - 30000,
    agent_version: 'v1.5.1', graph_state: 'agent_outdated',
  });
  graphByAgent.set(ID(2), {
    configured: true, available: true, status: 'connected', stale: true,
    order_source: 'config', checked_at: now - 900000, updated_at: now - 900000,
    agent_version: 'v1.6.0', graph_state: 'ok',
    graph: makeRichGraph(now).graph,
  });
  graphByAgent.set(ID(3), {
    configured: true, available: true, status: 'connected', stale: false,
    order_source: 'name', checked_at: now - 20000, updated_at: now - 20000,
    agent_version: 'v1.6.0', graph_state: 'too_many',
  });
  graphByAgent.set(ID(4), {
    configured: false, available: false, status: 'unavailable', stale: false,
    agent_version: 'v1.6.0', graph_state: 'unavailable',
  });
  graphByAgent.set(ID(5), {
    configured: true, available: false, status: 'auth_required', stale: false,
    agent_version: 'v1.6.0', graph_state: 'unavailable',
  });
  graphByAgent.set(ID(6), {
    configured: true, available: true, status: 'connected', stale: false,
    order_source: 'name', checked_at: now - 10000, updated_at: now - 10000,
    agent_version: 'v1.6.0', graph_state: 'ok',
    graph: {nodes: [{name: 'direct', type: 'direct'}]},
  });

  const env = await open(browser, {width, height, theme, n: 7});
  await env.page.evaluate(()=>globalThis.PanelAssets?.run('outbounds',()=>{}));
  if (tourDone) {
    await env.page.evaluate(k => localStorage.setItem(k, '1'), OutboundCanvas.TOUR_DONE_KEY);
  } else {
    await env.page.evaluate(k => localStorage.removeItem(k), OutboundCanvas.TOUR_DONE_KEY);
  }

  const items = env.f.state.items;
  items[0].name = 'Tokyo-Edge-1'; items[0].version = 'v1.6.0'; items[0].online = true; items[0].disabled_at = null;
  items[0].outbounds = {configured: true, available: true, status: 'connected', stale: false, order_source: 'config', selectors: [{name: 'Streaming', current: 'Auto-HK', choices: ['Auto-HK', 'Manual-JP', 'Backup-Sub', 'direct']}]};

  items[1].name = 'HongKong-Old'; items[1].version = 'v1.5.1'; items[1].online = true; items[1].disabled_at = null;
  items[1].outbounds = {configured: true, available: true, status: 'connected', stale: false, order_source: 'name', selectors: [{name: 'Proxy', current: 'direct', choices: ['direct']}]};

  items[2].name = 'Singapore-Stale'; items[2].version = 'v1.6.0'; items[2].online = true; items[2].disabled_at = null;
  items[2].outbounds = {configured: true, available: true, status: 'connected', stale: true, order_source: 'config', selectors: [{name: 'Streaming', current: 'Auto-HK', choices: ['Auto-HK', 'direct']}]};

  items[3].name = 'Frankfurt-Many'; items[3].version = 'v1.6.0'; items[3].online = true; items[3].disabled_at = null;
  items[3].outbounds = {configured: true, available: true, status: 'connected', stale: false, order_source: 'name', selectors: []};

  items[4].name = 'LA-NoSingbox'; items[4].version = 'v1.6.0'; items[4].online = true; items[4].disabled_at = null;
  items[4].outbounds = {configured: false, available: false, status: 'unavailable', stale: false, selectors: []};

  items[5].name = 'London-Auth'; items[5].version = 'v1.6.0'; items[5].online = true; items[5].disabled_at = null;
  items[5].outbounds = {configured: true, available: false, status: 'auth_required', stale: false, selectors: []};

  items[6].name = 'Osaka-NoGroups'; items[6].version = 'v1.6.0'; items[6].online = true; items[6].disabled_at = null;
  items[6].outbounds = {configured: true, available: true, status: 'connected', stale: false, selectors: []};

  if (configureAgents) configureAgents(items, graphByAgent, now);

  await env.context.route('**/*', async r => {
    const u = new URL(r.request().url());
    const method = r.request().method();
    if (u.origin !== env.f.base) return r.abort();
    if (u.pathname === '/skin.css') {
      return r.fulfill({status: 200, contentType: 'text/css; charset=utf-8', body: skinCSS});
    }
    const graphMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-graph$/.exec(u.pathname);
    if (graphMatch && method === 'GET') {
      const id = graphMatch[1];
      graphRequests.push(id);
      if (failGraphReads > 0) {
        failGraphReads--;
        return r.fulfill({status: 500, contentType: 'application/json', body: JSON.stringify({error: {code: 'internal_error', message: 'graph read lost'}})});
      }
      const payload = graphByAgent.get(id) || {configured: false, available: false, status: 'unavailable', stale: false, graph_state: 'unavailable'};
      return r.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify(payload)});
    }
    const switchMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbounds\/switch$/.exec(u.pathname);
    if (switchMatch && method === 'POST') {
      const id = switchMatch[1];
      const body = r.request().postDataJSON();
      const csrfHeader = r.request().headers()['x-csrf-token'] || '';
      switchRequests.push({id, body, csrfHeader});
      if (switchHandler) {
        return switchHandler({r, id, body, csrfHeader, jobs, graphByAgent, nextJobId: () => `job-${jobCounter++}`});
      }
      const jobId = `job-${jobCounter++}`;
      const graphData = graphByAgent.get(id);
      const grp = graphData?.graph?.nodes?.find(n => n.name === body.selector);
      if (grp) grp.current = body.choice;
      jobs.set(jobId, {
        job_id: jobId,
        operation_status: 'success',
        result: {success: true, measurement: {selector_switch: {current: body.choice}}},
      });
      return r.fulfill({status: 201, contentType: 'application/json', body: JSON.stringify({job_id: jobId, status: 'queued', created: true})});
    }
    const jobMatch = /^\/api\/v1\/web\/jobs\/([^/]+)$/.exec(u.pathname);
    if (jobMatch && method === 'GET') {
      const job = jobs.get(decodeURIComponent(jobMatch[1]));
      if (!job) return r.fulfill({status: 404, contentType: 'application/json', body: JSON.stringify({error: {code: 'not_found'}})});
      const resolved = typeof job === 'function' ? await job() : job;
      return r.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify(resolved)});
    }
    if (u.pathname === '/api/v1/web/jobs') {
      return r.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify({items: [], next_cursor: ''})});
    }
    return r.continue();
  });

  if (skinCSS) {
    await env.page.evaluate(() => new Promise(resolve => {
      const oldLink = document.querySelector('link[href^="/skin.css"]');
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = '/skin.css?test=1';
      link.onload = () => { oldLink?.remove(); resolve(); };
      link.onerror = () => resolve();
      (oldLink || document.head.lastElementChild).after(link);
    }));
  }

  await env.page.evaluate(() => dashboardData.reload());
  await env.page.waitForFunction(() => document.querySelector('#dashboard-outbounds-machines')?.children.length === 7);

  return {
    ...env,
    now,
    graphByAgent,
    graphRequests,
    switchRequests,
    jobs,
    setSwitchHandler(fn) { switchHandler = fn; },
    setFailGraphReads(count) { failGraphReads = count; },
  };
}

// ---------------------------------------------------------------------------
// 2. Full Desktop Browser E2E (both dark & light themes + all required screenshots)
// ---------------------------------------------------------------------------
async function pullCanvasExit(page, name, x, y) {
  const stage = await page.locator('.ob-stage').boundingBox();
  const row = page.locator('.ob-exit-row[data-exit-name="' + name + '"]');
  await row.scrollIntoViewIfNeeded();
  const box = await row.boundingBox();
  await page.mouse.move(box.x + Math.min(15, box.width / 2), box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(stage.x + stage.width * x, stage.y + stage.height * y, {steps: 8});
  await page.mouse.up();
  await page.locator('.ob-node[data-node-name="' + name + '"]').waitFor({state: 'visible'});
}

for (const theme of ['dark', 'light']) {
  test(`browser (${theme}): tour, visibility, wire-drag, drawer drag/merge/fail, auto-collapse, free drag, pan/scroll, states & screenshots`, async () => {
    const s = await openScenario({width: 1440, height: 900, theme, tourDone: false});
    const {page} = s;
    try {
      // --- Sidebar & modal entry (unchanged invariants) ---
      const outBtn = page.locator('#dashboard-outbounds');
      const outList = page.locator('#dashboard-outbounds-machines');
      assert.equal(await outBtn.getAttribute('aria-expanded'), 'false');
      assert.equal(await outList.isHidden(), true);
      await outBtn.click();
      assert.equal(await outBtn.getAttribute('aria-expanded'), 'true');
      assert.equal(await outList.isVisible(), true);
      // v1.8.2 Item 14: clicking "出站" header opens Outbounds Overview (#outbounds), canvas view stays hidden
      assert.equal(await page.locator('#outbound-canvas-page .ob-overview').isVisible(), true);
      assert.equal(await page.locator('#outbound-canvas-page .ob-canvas-view').isHidden(), true);
      for (const [i, label, tone] of [[0, '', ''], [1, '需升级', 'warn'], [2, '过期', 'warn'], [4, '无 sing-box', 'muted']]) {
        const badge = outList.locator(`[data-ob-agent="${ID(i)}"] .ob-nav-tag`);
        if (label) {
          assert.equal(await badge.textContent(), label);
          assert.equal(await badge.getAttribute('data-tone'), tone);
        } else {
          assert.equal(await badge.count(), 0);
        }
      }

      // Return to Devices page to test modal entry from an agent card
      await page.locator('#dashboard-devices > summary').click();
      await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`).click();
      const modal = page.locator('#selector-popover');
      await modal.waitFor({state: 'visible'});
      const canvasLink = modal.locator('[data-selector-kind="canvas"]');
      assert.equal((await canvasLink.textContent()).trim(), '在出站画布中打开 →');
      assert.equal(await modal.locator('.selector-record-hint').count(), 0);
      await canvasLink.click();
      await modal.waitFor({state: 'hidden'});
      await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
      assert.equal(await page.locator('.ob-title').textContent(), 'Tokyo-Edge-1 · 出站画布');
      assert.match(await page.locator('.ob-subtitle').textContent(), /^更新于 .+前$/);

      // --- First-time guided tour (5 steps) ---
      const tourLayer = page.locator('.ob-tour-layer');
      await tourLayer.waitFor({state: 'visible'});
      assert.equal(await page.locator('.ob-tour-step').textContent(), '1 / 5');
      assert.equal(await page.locator('.ob-tour-title').textContent(), '从抽屉拖出出口');
      await capture(page, `${theme}-08-tour-step1`);

      await page.locator('.ob-tour-backdrop').click({position: {x: 40, y: 40}});
      assert.equal(await page.locator('.ob-tour-step').textContent(), '2 / 5');
      assert.equal(await page.locator('.ob-tour-title').textContent(), '拖线切换出口');
      await page.locator('.ob-tour-next').click();
      assert.equal(await page.locator('.ob-tour-step').textContent(), '3 / 5');
      assert.equal(await page.locator('.ob-tour-title').textContent(), '拖出子分组');
      await page.locator('.ob-tour-next').click();
      assert.equal(await page.locator('.ob-tour-step').textContent(), '4 / 5');
      assert.equal(await page.locator('.ob-tour-title').textContent(), '自动收起');
      await page.locator('.ob-tour-next').click();
      assert.equal(await page.locator('.ob-tour-step').textContent(), '5 / 5');
      assert.equal(await page.locator('.ob-tour-title').textContent(), '调整画面');
      assert.equal(await page.locator('.ob-tour-next').textContent(), '完成');
      await capture(page, `${theme}-09-tour-last`);

      await page.locator('.ob-tour-next').click();
      await tourLayer.waitFor({state: 'hidden'});
      assert.equal(await page.evaluate(k => localStorage.getItem(k), OutboundCanvas.TOUR_DONE_KEY), '1');

      // '?' button replays tour; '跳过' dismisses it
      await page.locator('.ob-tour-btn[aria-label="操作引导"]').click();
      await tourLayer.waitFor({state: 'visible'});
      assert.equal(await page.locator('.ob-tour-step').textContent(), '1 / 5');
      await page.locator('.ob-tour-skip').click();
      await tourLayer.waitFor({state: 'hidden'});

      // --- Verify default rendered canvas ---
      const defaultFacts = await page.evaluate(() => ({
        colHeaders: [...document.querySelectorAll('.ob-col-header')].map(el => el.textContent),
        colHeadersLayers: document.querySelectorAll('.ob-col-headers').length,
        topYs: [...document.querySelectorAll('.ob-node[data-col="0"]')].map(el => parseFloat(el.style.top)),
        nodes: [...document.querySelectorAll('.ob-node')].map(el => ({
          name: el.dataset.nodeName,
          type: el.dataset.nodeType,
          col: Number(el.dataset.col),
          outPorts: el.querySelectorAll('.ob-out-port').length,
          rows: el.querySelectorAll('.ob-row').length,
          curText: el.querySelector('.ob-selector-current-val')?.textContent || '',
          drawerBtn: el.querySelector('.ob-drawer-toggle')?.textContent || '',
        })),
        legendText: document.querySelector('.ob-legend-list')?.textContent || '',
      }));
      assert.equal(defaultFacts.colHeaders.length, 0, 'canvas must not render .ob-col-header elements');
      assert.equal(defaultFacts.colHeadersLayers, 0, 'canvas must not render .ob-col-headers layer');
      assert.equal(defaultFacts.topYs[0], 16, 'auto-layout nodes should start at top PAD_Y=16 without header space');
      const byName = Object.fromEntries(defaultFacts.nodes.map(n => [n.name, n]));
      assert.equal(byName['Streaming'].outPorts, 1);
      assert.equal(byName['Streaming'].rows, 0, 'selector must not list direct exit rows inside node');
      assert.equal(byName['Streaming'].curText, 'Auto-HK');
      assert.ok(byName['Streaming'].drawerBtn.includes('子分组（3）'));
      assert.equal(byName['Auto-HK'].outPorts, 1);
      assert.equal(byName['Auto-HK'].rows, 3, 'urltest keeps member rows');
      assert.equal(byName['Backup-Sub'], undefined, 'unused child group hidden on open');
      assert.equal(byName['sg-only'], undefined, 'unique exit of hidden child group hidden on open');
      assert.ok(defaultFacts.legendText.includes('输出插槽（拖线切换）'));

      await capture(page, `${theme}-01-default`);
      await captureTo(v170ScreensDir, page, `${theme}-01-canvas-default`);

      const pull = (name, x, y) => pullCanvasExit(page, name, x, y);
      await pull('direct', 0.73, 0.55);
      await pull('hk-ss', 0.73, 0.71);
      // --- Selection & candidate lines (only visible exits) ---
      await page.locator('.ob-node[data-node-name="Streaming"] .ob-node-head').click();
      const selFacts = await page.evaluate(() => ({
        selected: document.querySelector('.ob-node[data-node-name="Streaming"]').classList.contains('is-selected'),
        onPathAuto: !document.querySelector('.ob-node[data-node-name="Auto-HK"]').classList.contains('is-dimmed'),
        onPathExit: !document.querySelector('.ob-node[data-node-name="hk-hy2"]').classList.contains('is-dimmed'),
        offPathProxy: document.querySelector('.ob-node[data-node-name="Proxy"]').classList.contains('is-dimmed'),
        candTargets: [...document.querySelectorAll('.ob-edges .ob-edge-candidate')]
          .filter(p => p.style.display !== 'none')
          .map(p => p.getAttribute('data-to')),
      }));
      assert.equal(selFacts.selected, true);
      assert.equal(selFacts.onPathAuto, true);
      assert.equal(selFacts.onPathExit, true);
      assert.equal(selFacts.offPathProxy, true);
      assert.deepEqual(selFacts.candTargets, ['direct'], 'selector candidates only link visible direct exit members');

      // Click blank space to clear selection
      const stageBox = await page.locator('.ob-stage').boundingBox();
      await page.mouse.click(stageBox.x + stageBox.width - 20, stageBox.y + stageBox.height - 20);
      assert.equal(await page.locator('.ob-node.is-selected').count(), 0);

      // --- Wire drag tests ---
      const reqBeforeWire = s.switchRequests.length;
      const urltestPort = await page.locator('.ob-out-port[data-out-port-group="Auto-HK"]').boundingBox();
      const hkSsBox = await page.locator('.ob-node[data-node-name="hk-ss"]').boundingBox();
      // urltest purple port cannot be dragged
      await page.mouse.move(urltestPort.x + urltestPort.width / 2, urltestPort.y + urltestPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(hkSsBox.x + 60, hkSsBox.y + 20, {steps: 5});
      assert.equal(await page.locator('.ob-edge-drag').count(), 0);
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqBeforeWire);

      const streamingPort = await page.locator('.ob-out-port[data-out-port-group="Streaming"]').boundingBox();
      const proxyBox = await page.locator('.ob-node[data-node-name="Proxy"]').boundingBox();
      const directBox = await page.locator('.ob-node[data-node-name="direct"]').boundingBox();
      const manualJpBox = await page.locator('.ob-node[data-node-name="Manual-JP"]').boundingBox();

      // Drag to non-member (Proxy) -> no request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(proxyBox.x + 50, proxyBox.y + 20, {steps: 5});
      assert.equal(await page.locator('.ob-node[data-node-name="direct"].is-drop-target').count(), 1);
      assert.equal(await page.locator('.ob-node[data-node-name="Proxy"].is-drag-dimmed').count(), 1);
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqBeforeWire);

      // Drag to blank space -> no request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(stageBox.x + stageBox.width - 30, stageBox.y + stageBox.height - 30, {steps: 5});
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqBeforeWire);

      // Drag and press Esc -> cancels without request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(directBox.x + 50, directBox.y + 20, {steps: 5});
      await page.keyboard.press('Escape');
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqBeforeWire);

      // Drag to already-current member (Auto-HK) -> info toast, no request
      const autoHkBox = await page.locator('.ob-node[data-node-name="Auto-HK"]').boundingBox();
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(autoHkBox.x + 60, autoHkBox.y + 25, {steps: 5});
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('Auto-HK 已经是 Streaming 的当前选择'));
      assert.equal(s.switchRequests.length, reqBeforeWire);

      // Drag to member child group already on canvas (Manual-JP) -> sends switch request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(manualJpBox.x + 60, manualJpBox.y + 25, {steps: 6});
      assert.equal(await page.locator('.ob-node[data-node-name="Manual-JP"].is-drop-target').count(), 1);
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Manual-JP'));
      assert.equal(s.switchRequests.length, reqBeforeWire + 1);
      assert.equal(s.switchRequests.at(-1).body.choice, 'Manual-JP');
      // Auto-HK & its unique exits collapsed; Manual-JP is shared by Streaming & Proxy with 2 green lines.
      assert.equal(await page.locator('.ob-node[data-node-name="Auto-HK"]').count(), 0);
      assert.equal(await page.locator('.ob-node[data-node-name="hk-hy2"]').count(), 0);
      assert.equal(await page.locator('.ob-edges .ob-edge-current[data-to="Manual-JP"]').count(), 2);

      // Drag to member exit (Streaming -> direct) -> capture mid-drag screenshot, then drop!
      const streamingPort2 = await page.locator('.ob-out-port[data-out-port-group="Streaming"]').boundingBox();
      const directBox2 = await page.locator('.ob-node[data-node-name="direct"]').boundingBox();
      await page.mouse.move(streamingPort2.x + streamingPort2.width / 2, streamingPort2.y + streamingPort2.height / 2);
      await page.mouse.down();
      await page.mouse.move(directBox2.x + 60, directBox2.y + 22, {steps: 8});
      assert.equal(await page.locator('.ob-edge-drag').count(), 1);
      assert.equal(await page.locator('.ob-node[data-node-name="direct"].is-drop-target').count(), 1);
      await capture(page, `${theme}-02-wire-drag`);
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → direct'));
      // Shared Manual-JP must STILL be visible because Proxy still selects Manual-JP!
      assert.equal(await page.locator('.ob-node[data-node-name="Manual-JP"]').count(), 1);
      // Now switch Proxy to us-vless -> Manual-JP and jp-vless auto-collapse, while us-vless and direct remain!
      const proxyPort = await page.locator('.ob-out-port[data-out-port-group="Proxy"]').boundingBox();
      await pull('us-vless', 0.72, 0.72);
      const usBox = await page.locator('.ob-node[data-node-name="us-vless"]').boundingBox();
      await page.mouse.move(proxyPort.x + proxyPort.width / 2, proxyPort.y + proxyPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(usBox.x + 60, usBox.y + 22, {steps: 6});
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Proxy → us-vless'));
      await page.waitForFunction(() => document.querySelectorAll('.ob-node[data-node-name="Manual-JP"]').length === 0);
      assert.equal(await page.locator('.ob-node[data-node-name="jp-vless"]').count(), 0);
      assert.equal(await page.locator('.ob-node[data-node-name="us-vless"]').count(), 1);
      assert.equal(await page.locator('.ob-node[data-node-name="direct"]').count(), 1);
      await capture(page, `${theme}-06-auto-collapse`);

      // --- Child-group drawer: expand, click hint, drag out new sub-group, reload retention, merge, failure ---
      const streamingDrawerBtn = page.locator('.ob-drawer-toggle[data-drawer-group="Streaming"]');
      await streamingDrawerBtn.click();
      assert.equal(await streamingDrawerBtn.getAttribute('aria-expanded'), 'true');
      await capture(page, `${theme}-03-drawer-open`);

      // Click once -> NO request, shows hint toast
      const reqBeforeSubClick = s.switchRequests.length;
      const backupSubItem = page.locator('.ob-sub-item[data-sub-group="Streaming"][data-sub-choice="Backup-Sub"]');
      await backupSubItem.click();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('拖到画布上松开才会切换'));
      assert.equal(s.switchRequests.length, reqBeforeSubClick);

      // Drag Backup-Sub out to canvas (x=360, y=140 relative to stage) -> capture mid-drag, verify drop position & reload retention
      const subItemBox = await backupSubItem.boundingBox();
      const dropClientX = stageBox.x + 420;
      const dropClientY = stageBox.y + 220;
      await page.mouse.move(subItemBox.x + subItemBox.width / 2, subItemBox.y + subItemBox.height / 2);
      await page.mouse.down();
      await page.mouse.move(dropClientX, dropClientY, {steps: 8});
      assert.equal(await page.locator('.ob-ghost').textContent(), 'Backup-Sub · 松开切换');
      assert.equal(await page.locator('.ob-edge-drag').count(), 1);
      await capture(page, `${theme}-04-sub-drag`);
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Backup-Sub'));
      await page.locator('.ob-node[data-node-name="Backup-Sub"]').waitFor({state: 'visible'});
      assert.equal(await page.locator('.ob-node[data-node-name="sg-only"]').count(), 1);

      const droppedPos = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Backup-Sub"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      // Reload and verify Backup-Sub stays at dropped position
      await page.reload({waitUntil: 'domcontentloaded'});
      await page.locator('#outbound-canvas-page .ob-node[data-node-name="Backup-Sub"]').waitFor({state: 'visible'});
      // Tour must NOT auto-open after reload since tourDone=1
      assert.equal(await page.locator('.ob-tour-layer').isHidden(), true);
      const afterReloadPos = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Backup-Sub"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      assert.deepEqual(afterReloadPos, droppedPos);

      // Drag an ALREADY-visible child group (Manual-JP) from Proxy -> first put Manual-JP on canvas via Streaming,
      // then drag Manual-JP from Proxy's drawer -> merge animation, 1 node, 2 green lines!
      await page.locator('.ob-drawer-toggle[data-drawer-group="Streaming"]').click();
      const streamManualItem = await page.locator('.ob-sub-item[data-sub-group="Streaming"][data-sub-choice="Manual-JP"]').boundingBox();
      const stageBox2 = await page.locator('.ob-stage').boundingBox();
      await page.mouse.move(streamManualItem.x + 40, streamManualItem.y + 12);
      await page.mouse.down();
      await page.mouse.move(stageBox2.x + 430, stageBox2.y + 120, {steps: 6});
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Manual-JP'));
      await page.locator('.ob-node[data-node-name="Manual-JP"]').waitFor({state: 'visible'});

      // Now expand Proxy's drawer and drag Manual-JP (which shows '画布上') onto canvas -> merge!
      await page.locator('.ob-drawer-toggle[data-drawer-group="Proxy"]').click();
      const proxyManualNote = await page.locator('.ob-sub-item[data-sub-group="Proxy"][data-sub-choice="Manual-JP"] .ob-sub-note').textContent();
      assert.equal(proxyManualNote, '画布上');
      const proxyManualItem = await page.locator('.ob-sub-item[data-sub-group="Proxy"][data-sub-choice="Manual-JP"]').boundingBox();
      await page.mouse.move(proxyManualItem.x + 40, proxyManualItem.y + 12);
      await page.mouse.down();
      await page.mouse.move(stageBox2.x + 460, stageBox2.y + 320, {steps: 8});
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Proxy → Manual-JP'));
      // Wait for 0.35s merge animation to finish
      await page.waitForTimeout(460);
      assert.equal(await page.locator('.ob-ghost').count(), 0);
      assert.equal(await page.locator('.ob-node[data-node-name="Manual-JP"]').count(), 1);
      assert.equal(await page.locator('.ob-edges .ob-edge-current[data-to="Manual-JP"]').count(), 2);
      await capture(page, `${theme}-05-merged`);

      // Drawer drag switch FAILURE -> ghost disappears, red toast, original selection preserved
      s.setSwitchHandler(({r}) => r.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({error: {code: 'switch_failed', message: 'clash rejected'}}),
      }));
      const proxyAutoItem = await page.locator('.ob-sub-item[data-sub-group="Proxy"][data-sub-choice="Auto-HK"]').boundingBox();
      await page.mouse.move(proxyAutoItem.x + 40, proxyAutoItem.y + 12);
      await page.mouse.down();
      await page.mouse.move(stageBox2.x + 440, stageBox2.y + 340, {steps: 6});
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast[data-tone="error"]')?.textContent.includes('切换失败：Clash API 拒绝了切换（已保持原出站）'));
      assert.equal(await page.locator('.ob-ghost').count(), 0, 'ghost must disappear on failure');
      assert.equal(await page.locator('.ob-node[data-node-name="Proxy"] .ob-selector-current-val').textContent(), 'Manual-JP');
      await capture(page, `${theme}-10-switch-failed`);
      await page.locator('.ob-toast-close').click();
      s.setSwitchHandler(null);

      // --- Free 2D node drag + position retention across collapse/reappear ---
      const layoutKey = `probe.outboundCanvas.layout.${ID(0)}`;
      const mHead = await page.locator('.ob-node[data-node-name="Manual-JP"] .ob-node-head').boundingBox();
      const beforeFree = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Manual-JP"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      await page.mouse.move(mHead.x + 50, mHead.y + 16);
      await page.mouse.down();
      await page.mouse.move(mHead.x + 140, mHead.y + 110, {steps: 8});
      await page.mouse.up();
      const afterFree = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Manual-JP"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      assert.ok(afterFree.left >= beforeFree.left + 60, `expected free X move: ${beforeFree.left} -> ${afterFree.left}`);
      assert.ok(afterFree.top >= beforeFree.top + 60, `expected free Y move: ${beforeFree.top} -> ${afterFree.top}`);
      const storedV3 = await page.evaluate(k => JSON.parse(localStorage.getItem(k) || 'null'), layoutKey);
      assert.equal(storedV3?.v, 3);
      const storedMap = new Map(storedV3.positions.map(([n, x, y]) => [n, [x, y]]));
      assert.deepEqual(storedMap.get('Manual-JP'), [Math.round(afterFree.left), Math.round(afterFree.top)]);
      await capture(page, `${theme}-07-node-freely-dragged`);

      // Collapse Manual-JP (both Streaming & Proxy switch to direct) -> Manual-JP disappears,
      // then switch Streaming back to Manual-JP via wire/drawer -> Manual-JP returns to its saved position!
      await pull('direct', 0.72, 0.66);
      for (const grp of ['Streaming', 'Proxy']) {
        const pBox = await page.locator(`.ob-out-port[data-out-port-group="${grp}"]`).boundingBox();
        const dBox = await page.locator('.ob-node[data-node-name="direct"]').boundingBox();
        await page.mouse.move(pBox.x + pBox.width / 2, pBox.y + pBox.height / 2);
        await page.mouse.down();
        await page.mouse.move(dBox.x + 40, dBox.y + 20, {steps: 5});
        await page.mouse.up();
        await page.waitForFunction(g => document.querySelector(`.ob-node[data-node-name="${g}"] .ob-selector-current-val`)?.textContent === 'direct', grp);
      }
      assert.equal(await page.locator('.ob-node[data-node-name="Manual-JP"]').count(), 0);
      // Saved position of collapsed Manual-JP must still be in localStorage
      const storedWhileCollapsed = await page.evaluate(k => JSON.parse(localStorage.getItem(k) || 'null'), layoutKey);
      assert.ok(storedWhileCollapsed.positions.some(([n]) => n === 'Manual-JP'), 'collapsed node position must be retained');

      // --- Scroll, Shift+scroll, blank-drag pan, clamping & Reset layout ---
      const getTransform = () => page.evaluate(() => {
        const t = document.querySelector('.ob-world').style.transform;
        const m = /translate\(([-\d.]+)px,\s*([-\d.]+)px\)\s*scale\(([-\d.]+)\)/.exec(t);
        return m ? {x: parseFloat(m[1]), y: parseFloat(m[2]), z: parseFloat(m[3])} : null;
      });
      await page.mouse.move(stageBox2.x + stageBox2.width - 40, stageBox2.y + stageBox2.height - 40);
      await page.mouse.wheel(0, 120);
      const afterWheelY = await getTransform();
      assert.ok(afterWheelY.y < 0, `expected wheel vertical panY < 0, got ${JSON.stringify(afterWheelY)}`);

      // Shift + wheel horizontal pan
      await page.keyboard.down('Shift');
      await page.mouse.wheel(0, 120);
      await page.keyboard.up('Shift');
      const afterShiftWheel = await getTransform();
      assert.ok(afterShiftWheel.x < 0, `expected Shift+wheel horizontal panX < 0, got ${JSON.stringify(afterShiftWheel)}`);

      // Drag blank space to pan
      const beforePanDrag = await getTransform();
      await page.mouse.move(stageBox2.x + stageBox2.width - 30, stageBox2.y + stageBox2.height - 30);
      await page.mouse.down();
      await page.mouse.move(stageBox2.x + stageBox2.width - 130, stageBox2.y + stageBox2.height - 110, {steps: 6});
      await page.mouse.up();
      const afterPanDrag = await getTransform();
      assert.notEqual(afterPanDrag.x, beforePanDrag.x);

      // Pan clamping: huge wheel scroll cannot push content completely off-screen
      await page.mouse.wheel(0, 50000);
      const clampedY = await getTransform();
      assert.ok(clampedY.y > -5000, `panY must be clamped, got ${clampedY.y}`);

      // Zoom + Reset layout returns to top-left (0, 0), 100%, clears storage
      await page.locator('.ob-zoom-btn[aria-label="放大"]').click();
      assert.equal(await page.locator('.ob-zoom-label').textContent(), '110%');
      await page.locator('#outbound-canvas-page button', {hasText: '重置布局'}).click();
      const afterReset = await getTransform();
      assert.deepEqual(afterReset, {x: 0, y: 0, z: 1});
      assert.equal(await page.locator('.ob-zoom-label').textContent(), '100%');
      assert.equal(await page.evaluate(k => localStorage.getItem(k), layoutKey), null);

      // --- Stale snapshot & all status messages (invariants) ---
      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(2)}"]`).click();
      await page.locator('.ob-stale-banner').waitFor({state: 'visible'});
      assert.match(await page.locator('.ob-stale-banner').textContent(), /数据已过期，.+前更新/);
      const stalePort = page.locator('.ob-out-port[data-out-port-group="Streaming"]');
      await pull('direct', 0.72, 0.57);
      const staleExit = page.locator('.ob-node[data-node-name="direct"]');
      assert.match(await stalePort.getAttribute('class'), /\bis-disabled\b/);
      const requestsBeforeStaleDrag = s.switchRequests.length;
      const from = await stalePort.boundingBox();
      const to = await staleExit.boundingBox();
      await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
      await page.mouse.down();
      await page.mouse.move(to.x + to.width / 2, to.y + to.height / 2, {steps: 6});
      assert.equal(await page.locator('.ob-edge-drag').count(), 0);
      await page.mouse.up();
      assert.equal(s.switchRequests.length, requestsBeforeStaleDrag);

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(1)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === 'Agent 需要升级到 v1.6.0 才能显示出站画布');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(3)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '出站太多（超过 512 个），画布无法显示');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(4)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '这台机器没有配置 sing-box Clash API');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(5)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === 'Clash API 设置了密钥，请移除 secret');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(6)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '配置里没有 selector 或 urltest 分组');

      assert.deepEqual(s.errors, [], `unexpected page errors: ${s.errors.join('; ')}`);
    } finally {
      await s.close();
    }
  });
}

// ---------------------------------------------------------------------------
// 3. Tour edge cases: no child groups (4 steps, highlights exits) & localStorage unavailable
// ---------------------------------------------------------------------------
test('browser: tour skips step 2 when no child groups exist and handles unavailable localStorage without error', async () => {
  const s = await openScenario({
    width: 1440,
    height: 900,
    theme: 'dark',
    tourDone: false,
    configureAgents: (items, graphByAgent, now) => {
      graphByAgent.set(ID(0), {
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'config', checked_at: now - 5000, updated_at: now - 5000,
        agent_version: 'v1.6.0', graph_state: 'ok',
        graph: {
          nodes: [
            {name: 'Main', type: 'selector', current: 'e1', choices: ['e1', 'e2']},
            {name: 'e1', type: 'vless', delay_ms: 30},
            {name: 'e2', type: 'direct'},
          ],
        },
      });
    },
  });
  const {page} = s;
  try {
    await page.locator('#dashboard-outbounds').click();
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
    await page.locator('.ob-tour-layer').waitFor({state: 'visible'});

    assert.equal(await page.locator('.ob-tour-step').textContent(), '1 / 4');
    assert.equal(await page.locator('.ob-tour-title').textContent(), '从抽屉拖出出口');
    await page.locator('.ob-tour-next').click();
    assert.equal(await page.locator('.ob-tour-step').textContent(), '2 / 4');
    assert.equal(await page.locator('.ob-tour-title').textContent(), '拖线切换出口');
    await page.locator('.ob-tour-next').click();
    assert.equal(await page.locator('.ob-tour-step').textContent(), '3 / 4');
    assert.equal(await page.locator('.ob-tour-title').textContent(), '自动收起');
    await page.locator('.ob-tour-next').click();
    assert.equal(await page.locator('.ob-tour-step').textContent(), '4 / 4');
    assert.equal(await page.locator('.ob-tour-title').textContent(), '调整画面');
    assert.equal(await page.locator('.ob-tour-next').textContent(), '完成');
    await page.locator('.ob-tour-next').click();
    await page.locator('.ob-tour-layer').waitFor({state: 'hidden'});

    // Test unavailable storage (throwing getItem/setItem) inside direct OutboundCanvas.create
    const noStorageOk = await page.evaluate(async () => {
      const brokenStorage = {
        getItem() { throw new Error('SecurityError'); },
        setItem() { throw new Error('QuotaExceededError'); },
        removeItem() { throw new Error('SecurityError'); },
      };
      const host = document.createElement('div');
      host.style.cssText = 'position:fixed;inset:20px;z-index:10000;';
      document.body.append(host);
      const view = OutboundCanvas.create({
        host,
        storage: brokenStorage,
        read: async () => ({
          configured: true, available: true, status: 'connected', stale: false,
          order_source: 'name', updated_at: Date.now(), graph_state: 'ok',
          graph: {
            nodes: [
              {name: 'Solo', type: 'selector', current: 'd1', choices: ['d1']},
              {name: 'd1', type: 'direct'},
            ],
          },
        }),
      });
      view.show('broken-storage-agent');
      for (let i = 0; i < 60; i++) {
        if (!host.querySelector('.ob-tour-layer').hidden) break;
        await new Promise(r => setTimeout(r, 15));
      }
      const opened = !host.querySelector('.ob-tour-layer').hidden;
      const stepText = host.querySelector('.ob-tour-step').textContent;
      host.querySelector('.ob-tour-skip').click();
      const closed = host.querySelector('.ob-tour-layer').hidden;
      view.close();
      host.remove();
      return {opened, stepText, closed};
    });
    assert.deepEqual(noStorageOk, {opened: true, stepText: '1 / 4', closed: true});
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 4. XSS Security test (device name, group name, child group name in drawer, exit name)
// ---------------------------------------------------------------------------
test('browser: XSS payloads in device, group, child group, and exit names render strictly as plain text', async () => {
  const payload = '<img src=x onerror="window.__obXss=1">';
  const s = await openScenario({
    width: 1440,
    height: 900,
    theme: 'dark',
    tourDone: true,
    configureAgents: (items, graphByAgent, now) => {
      items[0].name = `Node ${payload}`;
      graphByAgent.set(ID(0), {
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'name', checked_at: now - 5000, updated_at: now - 5000,
        agent_version: 'v1.6.0', graph_state: 'ok',
        graph: {
          nodes: [
            {name: `Group ${payload}`, type: 'selector', current: `Sub ${payload}`, choices: [`Sub ${payload}`, `Exit ${payload}`]},
            {name: `Sub ${payload}`, type: 'selector', current: `Exit ${payload}`, choices: [`Exit ${payload}`]},
            {name: `Exit ${payload}`, type: 'vless', delay_ms: 42},
          ],
        },
      });
    },
  });
  const {page} = s;
  try {
    await page.locator('#dashboard-outbounds').click();
    const firstNav = page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`);
    assert.equal(await firstNav.locator('.ob-nav-name').textContent(), `Node ${payload}`);
    await firstNav.click();
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
    await page.locator('.ob-drawer-toggle').first().click();

    const xssCheck = await page.evaluate(() => ({
      triggered: Boolean(window.__obXss),
      imgCount: document.querySelectorAll('#outbound-canvas-page img, #dashboard-outbounds-machines img').length,
      title: document.querySelector('.ob-title')?.textContent,
      nodeTitles: [...document.querySelectorAll('.ob-node-title')].map(n => n.textContent),
      subNames: [...document.querySelectorAll('.ob-sub-name')].map(n => n.textContent),
    }));
    assert.equal(xssCheck.triggered, false);
    assert.equal(xssCheck.imgCount, 0);
    assert.equal(xssCheck.title, `Node ${payload} · 出站画布`);
    assert.deepEqual(xssCheck.nodeTitles, [`Group ${payload}`, `Sub ${payload}`, `Exit ${payload}`]);
    assert.deepEqual(xssCheck.subNames, [`Sub ${payload}`]);
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 5. Mobile viewport & example skin compatibility
// ---------------------------------------------------------------------------
test('browser: phone breakpoint hides sidebar drawer & modal link; example skin tokens apply cleanly', async () => {
  const sMobile = await openScenario({width: 390, height: 844, theme: 'light', tourDone: true});
  try {
    await sMobile.page.locator('#panel-mobile-open').click();
    await sMobile.page.locator('#panel-mobile-dialog').waitFor({state: 'visible'});
    assert.equal(await sMobile.page.locator('#dashboard-outbounds-drawer').isVisible(), false);
    await sMobile.page.keyboard.press('Escape');
    await sMobile.page.locator('#panel-mobile-dialog').waitFor({state: 'hidden'});
    await sMobile.page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`).click();
    await sMobile.page.locator('#selector-popover').waitFor({state: 'visible'});
    assert.equal(await sMobile.page.locator('#selector-popover [data-selector-kind="canvas"]').isVisible(), false);
    assert.equal(await sMobile.page.locator('#selector-popover [data-selector-kind="close"]').isVisible(), true);
    assert.deepEqual(sMobile.errors, []);
  } finally {
    await sMobile.close();
  }

  const skin = JSON.parse(fs.readFileSync(exampleSkinPath, 'utf8'));
  const sSkin = await openScenario({width: 1440, height: 900, theme: 'dark', skinCSS: skinCssFromJSON(skin), tourDone: true});
  try {
    await sSkin.page.locator('#dashboard-outbounds').click();
    await sSkin.page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
    await sSkin.page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
    const colors = await sSkin.page.evaluate(() => ({
      stageBg: getComputedStyle(document.querySelector('.ob-stage')).backgroundColor,
      nodeBg: getComputedStyle(document.querySelector('.ob-node')).backgroundColor,
    }));
    assert.equal(colors.stageBg, 'rgb(16, 24, 33)');
    assert.equal(colors.nodeBg, 'rgb(25, 37, 49)');
    assert.deepEqual(sSkin.errors, []);
  } finally {
    await sSkin.close();
  }
});

// ---------------------------------------------------------------------------
// 6. Switch result vs canvas refresh separation (3 cases)
// ---------------------------------------------------------------------------
test('browser: switch result vs refresh separation via wire-drag (success+refresh-fail, definite failure, unknown outcome)', async () => {
  const f = await open(browser, {n: 1, width: 1440, height: 900, theme: 'dark'});
  const {page} = f;
  try {
    await page.evaluate(()=>globalThis.PanelAssets?.run('outbounds',()=>{}));
    await page.evaluate(k => localStorage.setItem(k, '1'), OutboundCanvas.TOUR_DONE_KEY);
    const res = await page.evaluate(async () => {
      const makePayload = current => ({
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'name', updated_at: Date.now(), graph_state: 'ok',
        graph: {
          nodes: [
            {name: 'g', type: 'selector', current, choices: ['a', 'b', 'c']},
            {name: 'a', type: 'direct'},
            {name: 'b', type: 'direct'},
            {name: 'c', type: 'direct'},
          ],
        },
      });
      const until = async pred => {
        for (let i = 0; i < 200; i++) {
          if (pred()) return;
          await new Promise(r => setTimeout(r, 10));
        }
        throw new Error('timed out waiting for predicate');
      };

      const host = document.createElement('div');
      host.style.cssText = 'position:fixed;inset:20px;z-index:10000;';
      document.body.append(host);

      let mode = 'success_refresh_fail';
      let serverCurrent = 'a';
      let reads = 0;
      let failNextRead = false;
      let unknownToast;
      const canvas = OutboundCanvas.create({
        host,
        csrf: () => 'synthetic',
        read: async () => {
          reads++;
          if (mode === 'unknown_network') unknownToast = host.querySelector('.ob-toast-text')?.textContent;
          if (failNextRead) {
            failNextRead = false;
            throw new Error('graph read lost');
          }
          return makePayload(serverCurrent);
        },
        fetcher: async (_url, options) => {
          if (mode === 'success_refresh_fail') {
            if (options.method === 'POST') {
              serverCurrent = JSON.parse(options.body).choice;
              return new Response(JSON.stringify({job_id: 'j1'}), {status: 201});
            }
            failNextRead = true;
            return new Response(JSON.stringify({operation_status: 'success', result: {success: true, measurement: {selector_switch: {current: serverCurrent}}}}));
          }
          if (mode === 'definite_job_fail') {
            if (options.method === 'POST') return new Response(JSON.stringify({job_id: 'j2'}), {status: 201});
            return new Response(JSON.stringify({operation_status: 'failed', result: {success: false, error_category: 'switch_failed'}}));
          }
          if (mode === 'unknown_network') {
            if (options.method === 'POST') {
              serverCurrent = 'c';
              return new Response(JSON.stringify({job_id: 'j3'}), {status: 201});
            }
            throw new TypeError('network lost');
          }
          throw new Error('unexpected mode');
        },
        switchBudgetMs: 1500,
        switchPollMs: 20,
      });

      const wireSwitch = targetName => {
        if (!host.querySelector('.ob-node[data-node-name="' + targetName + '"]')) {
          const row = host.querySelector('[data-exit-name="' + targetName + '"]');
          const stage = host.querySelector('.ob-stage').getBoundingClientRect();
          row.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: row.getBoundingClientRect().x, clientY: row.getBoundingClientRect().y}));
          const drop = {button: 0, clientX: stage.x + stage.width * .75, clientY: stage.y + stage.height * .65};
          window.dispatchEvent(new PointerEvent('pointermove', drop));
          window.dispatchEvent(new PointerEvent('pointerup', drop));
        }
        const port = host.querySelector('.ob-out-port[data-out-port-group="g"]');
        const target = host.querySelector(`.ob-node[data-node-name="${targetName}"]`);
        const pr = port.getBoundingClientRect();
        const tr = target.getBoundingClientRect();
        port.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: pr.left + 8, clientY: pr.top + 8}));
        window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: tr.left + 40, clientY: tr.top + 20}));
        window.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, button: 0, clientX: tr.left + 40, clientY: tr.top + 20}));
      };

      canvas.show('edge-case');
      await until(() => host.querySelector('.ob-node[data-node-name="g"] .ob-selector-current-val')?.textContent === 'a');

      // Case 1: success + follow-up refresh fail
      wireSwitch('b');
      await until(() => host.querySelector('.ob-toast')?.dataset.tone === 'warning'
        && host.querySelector('.ob-toast')?.textContent.includes('已切换，画布刷新失败，稍后重试'));
      const case1 = {
        toastTone: host.querySelector('.ob-toast').dataset.tone,
        toastText: host.querySelector('.ob-toast .ob-toast-text').textContent,
        cur: host.querySelector('.ob-node[data-node-name="g"] .ob-selector-current-val').textContent,
      };
      await canvas.refresh();
      const warningClearedAfterRefresh = host.querySelector('.ob-toast').hidden;

      // Case 2: definite job failure
      mode = 'definite_job_fail';
      const readsBeforeDefFail = reads;
      wireSwitch('c');
      await until(() => host.querySelector('.ob-toast')?.dataset.tone === 'error' && reads > readsBeforeDefFail);
      const case2 = {
        toastTone: host.querySelector('.ob-toast').dataset.tone,
        toastText: host.querySelector('.ob-toast .ob-toast-text').textContent,
        cur: host.querySelector('.ob-node[data-node-name="g"] .ob-selector-current-val').textContent,
      };

      // Case 3: unknown outcome -> immediate refresh syncs server state 'c'
      mode = 'unknown_network';
      const readsBeforeUnknown = reads;
      wireSwitch('c');
      await until(() => reads > readsBeforeUnknown
        && host.querySelector('.ob-node[data-node-name="g"] .ob-selector-current-val')?.textContent === 'c');
      const case3 = {
        toastText: unknownToast,
        toastCleared: host.querySelector('.ob-toast').hidden,
        cur: host.querySelector('.ob-node[data-node-name="g"] .ob-selector-current-val').textContent,
      };

      canvas.close();
      host.remove();
      return {case1, warningClearedAfterRefresh, case2, case3};
    });

    assert.equal(res.case1.toastTone, 'warning');
    assert.equal(res.case1.cur, 'b');
    assert.equal(res.warningClearedAfterRefresh, true);
    assert.equal(res.case2.toastTone, 'error');
    assert.equal(res.case2.toastText, '切换失败：Clash API 拒绝了切换（已保持原出站）');
    assert.equal(res.case2.cur, 'b');
    assert.equal(res.case3.toastText, '切换结果确认中…');
    assert.equal(res.case3.toastCleared, true);
    assert.equal(res.case3.cur, 'c');
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});

// ---------------------------------------------------------------------------
// 7. Layout storage edge cases: v:1 reading, v:2 __proto__/constructor, new node appended
// ---------------------------------------------------------------------------
test('browser: v1 group layout reads y with auto x, v3 persists __proto__/constructor, new exit appends to drawer', async () => {
  const f = await open(browser, {n: 1, width: 1440, height: 900, theme: 'dark'});
  const {page} = f;
  try {
    await page.evaluate(()=>globalThis.PanelAssets?.run('outbounds',()=>{}));
    await page.evaluate(k => localStorage.setItem(k, '1'), OutboundCanvas.TOUR_DONE_KEY);
    const result = await page.evaluate(async () => {
      const make = choices => ({
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'name', updated_at: Date.now(), graph_state: 'ok',
        graph: {
          nodes: [
            {name: 'g', type: 'selector', current: 'a', choices},
            {name: '__proto__', type: 'selector', current: 'p', choices: ['p']},
            {name: 'constructor', type: 'selector', current: 'c', choices: ['c']},
            ...[...choices, 'p', 'c'].map(name => ({name, type: 'direct'})),
          ],
        },
      });
      const host = document.createElement('div');
      host.style.cssText = 'position:fixed;inset:20px;z-index:10000;';
      document.body.append(host);

      const key = OutboundCanvas.LAYOUT_KEY_PREFIX + 'layoutedge';
      // Seed v:1 format -> 'g' must keep auto X (32) and saved Y (215)
      localStorage.setItem(key, JSON.stringify({v: 1, positions: [['g', 215]]}));

      let payload = make(['a']);
      const view = OutboundCanvas.create({host, read: async () => structuredClone(payload)});
      const getPos = name => {
        for (const el of host.querySelectorAll('.ob-node')) {
          if (el.dataset.nodeName === name) return {x: parseInt(el.style.left, 10), y: parseInt(el.style.top, 10)};
        }
        return null;
      };
      const dragNode = (name, dx, dy) => {
        let head = null;
        for (const el of host.querySelectorAll('.ob-node')) {
          if (el.dataset.nodeName === name) head = el.querySelector('.ob-node-head');
        }
        const r = head.getBoundingClientRect();
        head.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: r.left + 8, clientY: r.top + 8}));
        window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: r.left + 8 + dx, clientY: r.top + 8 + dy}));
        window.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, button: 0, clientX: r.left + 8 + dx, clientY: r.top + 8 + dy}));
      };

      view.show('layoutedge');
      await view.refresh();
      const v1RestoredGroup = getPos('g');

      // Drag __proto__ and constructor freely in 2D
      dragNode('__proto__', 85, 75);
      dragNode('constructor', 110, 95);
      const afterDrag = {proto: getPos('__proto__'), ctor: getPos('constructor')};
      const savedRaw = JSON.parse(localStorage.getItem(key));

      view.show(null);
      view.show('layoutedge');
      await view.refresh();
      const reopened = {proto: getPos('__proto__'), ctor: getPos('constructor')};

      // Clean storage -> refresh inserts 'new' at member index 0 -> 'new' appends to the drawer
      view.show(null);
      localStorage.removeItem(key);
      view.show('layoutedge');
      await view.refresh();
      const beforeNew = [getPos('a').y, getPos('__proto__').y, getPos('constructor').y];
      payload = make(['new', 'a']);
      await view.refresh();
      const afterNew = [getPos('a').y, getPos('__proto__').y, getPos('constructor').y];
      const drawerOrder = [...host.querySelectorAll('[data-exit-name]')].map(row => row.dataset.exitName);
      const newCanvasPosition = getPos('new');

      view.close();
      host.remove();
      localStorage.removeItem(key);
      return {v1RestoredGroup, afterDrag, savedRaw, reopened, beforeNew, afterNew, drawerOrder, newCanvasPosition};
    });

    assert.equal(result.v1RestoredGroup.x, 32); // First column PAD_X
    assert.equal(result.v1RestoredGroup.y, 215);
    assert.equal(result.savedRaw.v, 3);
    assert.deepEqual(result.reopened, result.afterDrag);
    assert.deepEqual(result.afterNew, result.beforeNew);
    assert.deepEqual(result.drawerOrder, ['a', 'p', 'c', 'new']);
    assert.equal(result.newCanvasPosition, null);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});

// ---------------------------------------------------------------------------
// 7b. v:2 saved layout positions stay unchanged after removing column headers
// ---------------------------------------------------------------------------
test('browser: pre-existing v:2 layout restores exact group positions and discards exit positions', async () => {
  const s = await openScenario({width: 1440, height: 900, theme: 'dark', tourDone: true});
  const {page} = s;
  try {
    const layoutKey = `${OutboundCanvas.LAYOUT_KEY_PREFIX}${ID(0)}`;
    const savedV2 = {
      v: 2,
      positions: [
        ['Streaming', 48, 40],
        ['Manual-JP', 375, 224],
        ['direct', 690, 152],
        ['hk-hy2', 690, 200],
      ],
    };
    await page.evaluate(({k, v}) => localStorage.setItem(k, JSON.stringify(v)), {k: layoutKey, v: savedV2});

    await page.locator('#dashboard-outbounds').click();
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});

    const facts = await page.evaluate(() => {
      const posOf = name => {
        const el = document.querySelector(`.ob-node[data-node-name="${name}"]`);
        return el ? {x: parseFloat(el.style.left), y: parseFloat(el.style.top)} : null;
      };
      return {
        colHeaderCount: document.querySelectorAll('.ob-col-header').length,
        streaming: posOf('Streaming'),
        manualJp: posOf('Manual-JP'),
        direct: posOf('direct'),
        activeExit: posOf('hk-hy2'),
        autoHk: posOf('Auto-HK'),
      };
    });

    assert.equal(facts.colHeaderCount, 0);
    assert.deepEqual(facts.streaming, {x: 48, y: 40});
    assert.deepEqual(facts.manualJp, {x: 375, y: 224});
    assert.equal(facts.direct, null);
    assert.notDeepEqual(facts.activeExit, {x: 690, y: 200});
    const migrated = await page.evaluate(k => JSON.parse(localStorage.getItem(k)), layoutKey);
    assert.deepEqual(migrated, {v: 3, positions: [['Streaming', 48, 40], ['Manual-JP', 375, 224]]});
    // Unpinned nodes in column 1 still auto-place cleanly without crashing
    assert.ok(facts.autoHk && Number.isFinite(facts.autoHk.y));
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 8. 300-node performance: incremental 30s refresh (<50ms longtask) + wire-drag & sub-drag frame times
// ---------------------------------------------------------------------------
test('browser: 300-node fixture has no >50ms longtask on refresh and records wire-drag & sub-drag frame times', async () => {
  const groupCount = 50;
  const exits = Array.from({length: 250}, (_, i) => ({
    name: 'e' + String(i).padStart(3, '0'), type: 'direct', delay_ms: 10 + i,
  }));
  // Include a hidden child group in g00's choices so we can also benchmark sub-group drag frame time!
  const hiddenSub = {name: 'sub-extra', type: 'selector', current: 'e000', choices: ['e000', 'e001']};
  const groups = Array.from({length: groupCount}, (_, i) => {
    const choices = Array.from({length: 50}, (_, j) => exits[(i * 5 + j) % exits.length].name);
    if (i === 0) choices.push('sub-extra');
    if (i === 1) choices.unshift('e000');
    if (i === 2) choices.unshift('e001');
    return {name: 'g' + String(i).padStart(2, '0'), type: i % 5 === 4 ? 'urltest' : 'selector', current: choices[0], choices};
  });
  let graphRequests = 0;
  const makePerfPayload = changed => ({
    configured: true, available: true, status: 'connected', stale: false,
    order_source: 'name', checked_at: Date.now(), updated_at: Date.now(),
    agent_version: 'v1.6.0', graph_state: 'ok',
    graph: {
      nodes: [
        changed ? {...groups[0], current: groups[0].choices[1]} : groups[0],
        ...groups.slice(1),
        hiddenSub,
        ...exits,
      ],
    },
  });

  const f = await open(browser, {
    n: 1,
    width: 1440,
    height: 900,
    theme: 'dark',
    handle: ({url, json}) => {
      if (!url.pathname.endsWith('/outbound-graph')) return false;
      graphRequests++;
      json(makePerfPayload(graphRequests >= 2));
      return true;
    },
  });
  const {page} = f;
  try {
    await page.evaluate(()=>globalThis.PanelAssets?.run('outbounds',()=>{}));
    await page.evaluate(k => localStorage.setItem(k, '1'), OutboundCanvas.TOUR_DONE_KEY);
    const perf = await page.evaluate(async () => {
      const host = document.createElement('div');
      host.style.cssText = 'position:fixed;inset:0;z-index:10000;background:var(--color-page);overflow:auto;';
      document.body.append(host);
      const longTasks = [];
      const obs = new PerformanceObserver(list => {
        for (const e of list.getEntries()) longTasks.push({start: e.startTime, duration: e.duration});
      });
      obs.observe({type: 'longtask', buffered: false});

      const canvas = OutboundCanvas.create({
        host,
        read: url => fetch(url).then(r => r.json()),
        refreshMs: 60000,
      });

      const t0 = performance.now();
      canvas.show('perf-agent');
      for (let i = 0; i < 400; i++) {
        if (host.querySelectorAll('.ob-exit-row').length === 250) break;
        await new Promise(r => setTimeout(r, 10));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const initialMs = Math.round(performance.now() - t0);
      const initialCounts = {
        nodes: host.querySelectorAll('.ob-node').length,
        drawerRows: host.querySelectorAll('.ob-exit-row').length,
        paths: host.querySelectorAll('.ob-edges path').length,
      };

      // 1) Measure wire-drag frame times across 15 animation frames
      const g00Node = host.querySelector('.ob-node[data-node-name="g00"]');
      const g00Port = g00Node.querySelector('.ob-out-port');
      const pr = g00Port.getBoundingClientRect();
      g00Port.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: pr.left + 8, clientY: pr.top + 8}));
      const wireFrames = [];
      let prevT = performance.now();
      for (let i = 0; i < 15; i++) {
        window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: pr.left + 20 + i * 18, clientY: pr.top + 8 + i * 6}));
        await new Promise(r => requestAnimationFrame(r));
        const nowT = performance.now();
        wireFrames.push(+(nowT - prevT).toFixed(2));
        prevT = nowT;
      }
      window.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));

      // 2) Measure sub-group drawer drag frame times across 15 animation frames
      g00Node.querySelector('.ob-drawer-toggle').click();
      await new Promise(r => requestAnimationFrame(r));
      const subItem = g00Node.querySelector('.ob-sub-item[data-sub-choice="sub-extra"]');
      const sr = subItem.getBoundingClientRect();
      subItem.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: sr.left + 20, clientY: sr.top + 10}));
      const subFrames = [];
      prevT = performance.now();
      for (let i = 0; i < 15; i++) {
        window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: sr.left + 40 + i * 20, clientY: sr.top + 20 + i * 8}));
        await new Promise(r => requestAnimationFrame(r));
        const nowT = performance.now();
        subFrames.push(+(nowT - prevT).toFixed(2));
        prevT = nowT;
      }
      window.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));

      // 3) Free drag g00 and select g00 before incremental refresh
      const g00Head = g00Node.querySelector('.ob-node-head');
      const hr = g00Head.getBoundingClientRect();
      g00Head.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: hr.left + 20, clientY: hr.top + 10}));
      window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: hr.left + 50, clientY: hr.top + 40}));
      window.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, button: 0, clientX: hr.left + 50, clientY: hr.top + 40}));
      const draggedPos = {left: g00Node.style.left, top: g00Node.style.top};
      await new Promise(r => setTimeout(r, 20));
      g00Head.click();
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));

      // 4) Incremental 30s refresh (g00 flips e000 -> e001)
      let addedNodes = 0;
      const mo = new MutationObserver(entries => {
        for (const e of entries) addedNodes += e.addedNodes.length;
      });
      mo.observe(host.querySelector('.ob-nodes'), {childList: true});

      const refreshStart = performance.now();
      await canvas.refresh();
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const refreshMs = +(performance.now() - refreshStart).toFixed(2);
      mo.disconnect();
      obs.disconnect();

      const refreshLongTasks = longTasks
        .filter(t => t.start + t.duration >= refreshStart - 5)
        .map(t => Math.round(t.duration));

      const after = {
        sameDomNode: host.querySelector('.ob-node[data-node-name="g00"]') === g00Node,
        addedNodes,
        selected: g00Node.classList.contains('is-selected'),
        pos: {left: g00Node.style.left, top: g00Node.style.top},
        curText: g00Node.querySelector('.ob-selector-current-val').textContent,
        e001EdgeCurrent: host.querySelector('.ob-edges path[data-from="g00"][data-to="e001"]').classList.contains('ob-edge-current'),
        e000Dimmed: host.querySelector('.ob-node[data-node-name="e000"]').classList.contains('is-dimmed'),
        e001NotDimmed: !host.querySelector('.ob-node[data-node-name="e001"]').classList.contains('is-dimmed'),
      };

      const avg = arr => +(arr.reduce((a, b) => a + b, 0) / arr.length).toFixed(2);
      canvas.close();
      host.remove();
      localStorage.removeItem(OutboundCanvas.LAYOUT_KEY_PREFIX + 'perf-agent');
      return {
        initialMs,
        initialCounts,
        wireDrag: {avgMs: avg(wireFrames), maxMs: Math.max(...wireFrames)},
        subDrag: {avgMs: avg(subFrames), maxMs: Math.max(...subFrames)},
        draggedPos,
        refreshMs,
        refreshLongTasks,
        after,
      };
    });

    console.log('PERF_METRICS:', JSON.stringify(perf));
    assert.equal(perf.initialCounts.nodes, 99);
    assert.equal(perf.initialCounts.drawerRows, 250);
    assert.equal(perf.after.sameDomNode, true);
    assert.equal(perf.after.addedNodes, 0);
    assert.equal(perf.after.selected, true);
    assert.deepEqual(perf.after.pos, perf.draggedPos);
    assert.equal(perf.after.curText, 'e001');
    assert.equal(perf.after.e001EdgeCurrent, true);
    assert.equal(perf.after.e000Dimmed, true);
    assert.equal(perf.after.e001NotDimmed, true);
    assert.equal(perf.refreshLongTasks.filter(d => d > 50).length, 0, `expected no >50ms longtask on refresh, got ${JSON.stringify(perf.refreshLongTasks)}`);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});
