// v1.6.0 GM-S2 acceptance suite: Outbound Canvas UI (layout, click/wire-drag switch,
// vertical node drag & localStorage persistence, zoom/pan, all status messages, stale guard,
// XSS safety, sidebar drawer & modal entry, mobile responsive hiding, skin compatibility,
// and full light/dark + example-skin screenshots).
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

const screensDir = process.env.V160_S2_GM_SCREENS || '';
const exampleSkinPath = path.join(__dirname, '..', 'internal/server/skin_example.json');
const styleCssPath = path.join(__dirname, '..', 'web/static/style.css');

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name, locator = null) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, name + '.png');
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

function skinCssFromJSON(skin) {
  const build = (sel, vars) => {
    const entries = Object.entries(vars || {}).map(([k, v]) => `${k}:${v};`).join('');
    return `${sel}{${entries}}\n`;
  };
  return build(':root:not([data-theme=dark])', skin.light) + build(':root[data-theme=dark]', skin.dark);
}

// Rich synthetic graph with 2-level nesting, shared exit, unreferenced exit,
// urltest delays (normal + timeout 0 + omitted), and config ordering.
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
        // Top-level groups in server config order (z-streaming before a-proxy)
        {
          name: 'Streaming',
          type: 'selector',
          current: 'Auto-HK',
          choices: ['Auto-HK', 'Manual-JP', 'direct'],
        },
        {
          name: 'Proxy',
          type: 'selector',
          current: 'Manual-JP',
          choices: ['Manual-JP', 'Auto-HK', 'us-vless', 'direct'],
        },
        // Child groups (col 1)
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
        // Exits (col 2) - note: direct & us-vless are shared; orphan-exit is unreferenced
        {name: 'hk-hy2', type: 'hysteria2', delay_ms: 38},
        {name: 'hk-ss', type: 'shadowsocks', delay_ms: 0},
        {name: 'jp-vless', type: 'vless', delay_ms: 62},
        {name: 'us-vless', type: 'vless', delay_ms: 145},
        {name: 'direct', type: 'direct'},
        {name: 'orphan-exit', type: 'block'},
      ],
    },
  };
}

// ---------------------------------------------------------------------------
// 1. Unit tests: layout algorithm, longest-path layering, cycle safety, badges, skin whitelist
// ---------------------------------------------------------------------------
test('unit: layout columns, shared exit dedup, multi-depth child placement, unreferenced exit filter, cycle safety, and skin tokens', () => {
  const rich = makeRichGraph(Date.now());
  const layout = OutboundCanvas.computeLayout(rich.graph);
  assert.equal(layout.hasGroups, true);
  assert.equal(layout.columns.length, 3);
  // Top-level order preserved from graph.nodes (Streaming before Proxy)
  assert.deepEqual(layout.columns[0].map(n => n.name), ['Streaming', 'Proxy']);
  // Col 1 ordered by first reference from col 0
  assert.deepEqual(layout.columns[1].map(n => n.name), ['Auto-HK', 'Manual-JP']);
  // Exits all in last column, shared exits appear once, unreferenced orphan-exit excluded
  const exitNames = layout.columns[2].map(n => n.name);
  assert.equal(exitNames.includes('orphan-exit'), false);
  assert.equal(exitNames.filter(n => n === 'direct').length, 1);
  assert.equal(exitNames.filter(n => n === 'us-vless').length, 1);
  assert.equal(new Set(exitNames).size, exitNames.length);
  assert.equal(layout.columnOf.get('Streaming'), 0);
  assert.equal(layout.columnOf.get('Auto-HK'), 1);
  assert.equal(layout.columnOf.get('hk-hy2'), 2);
  assert.equal(layout.columnOf.get('direct'), 2);

  // Child group referenced by both level 0 and level 1 must be placed in column 2 (further right)
  const multiDepth = OutboundCanvas.computeLayout({
    nodes: [
      {name: 'Root', type: 'selector', current: 'Mid', choices: ['Mid', 'Deep']},
      {name: 'Mid', type: 'selector', current: 'Deep', choices: ['Deep']},
      {name: 'Deep', type: 'urltest', current: 'exit-1', choices: ['exit-1']},
      {name: 'exit-1', type: 'vless', delay_ms: 25},
    ],
  });
  assert.equal(multiDepth.columnOf.get('Root'), 0);
  assert.equal(multiDepth.columnOf.get('Mid'), 1);
  assert.equal(multiDepth.columnOf.get('Deep'), 2);
  assert.equal(multiDepth.columnOf.get('exit-1'), 3);

  // Cycle protection: back-edge omitted without throwing
  const cyclic = OutboundCanvas.computeLayout({
    nodes: [
      {name: 'G1', type: 'selector', current: 'G2', choices: ['G2', 'e1']},
      {name: 'G2', type: 'selector', current: 'e1', choices: ['G1', 'e1']},
      {name: 'e1', type: 'direct'},
    ],
  });
  assert.equal(cyclic.hasGroups, true);
  assert.equal(cyclic.edges.some(e => e.from === 'G2' && e.to === 'G1'), false);
  assert.equal(cyclic.edges.some(e => e.from === 'G1' && e.to === 'G2'), true);

  // No groups
  const noGroups = OutboundCanvas.computeLayout({nodes: [{name: 'direct', type: 'direct'}]});
  assert.equal(noGroups.hasGroups, false);

  // Sidebar badges
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: false}}), {text: '无 sing-box', tone: 'muted'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'not_detected'}}), {text: '无 sing-box', tone: 'muted'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.5.1', outbounds: {configured: true, status: 'connected', stale: false}}), {text: '需升级', tone: 'warn'});
  assert.deepEqual(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'connected', stale: true}}), {text: '过期', tone: 'warn'});
  assert.equal(OutboundCanvas.navBadge({version: 'v1.6.0', outbounds: {configured: true, status: 'connected', stale: false}}), null);

  // Shared error translation from Selector
  assert.equal(Selector.translateError('switch_failed'), 'Clash API 拒绝了切换');
  assert.equal(Selector.translateError('agent_offline'), 'Agent 离线，无法执行切换');
  assert.equal(Selector.statusText({configured: true, available: false, status: 'auth_required'}), Selector.errors.clash_api_auth_required);

  // Verify every --color-outbound-canvas-* variable exists in both light and dark style.css
  // and matches skin_validation.go's --(?:color|tag)- whitelist regex.
  const styleCss = fs.readFileSync(styleCssPath, 'utf8');
  const [lightPart, darkRest] = styleCss.split(':root[data-theme=dark]{');
  const darkPart = darkRest.slice(0, darkRest.indexOf('}'));
  const extract = block => new Set([...block.matchAll(/(--color-outbound-canvas-[a-zA-Z0-9_-]+)\s*:/g)].map(m => m[1]));
  const lightVars = extract(lightPart);
  const darkVars = extract(darkPart);
  assert.ok(lightVars.size >= 15, `expected >=15 outbound canvas tokens, got ${lightVars.size}`);
  assert.deepEqual([...lightVars].sort(), [...darkVars].sort());
});

// ---------------------------------------------------------------------------
// Helper to set up a browser scenario with customizable graph/switch handlers
// ---------------------------------------------------------------------------
async function openScenario({width = 1440, height = 900, theme = 'dark', skinCSS = '', configureAgents = null} = {}) {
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
  const items = env.f.state.items;
  items[0].name = 'Tokyo-Edge-1'; items[0].version = 'v1.6.0'; items[0].online = true; items[0].disabled_at = null;
  items[0].outbounds = {configured: true, available: true, status: 'connected', stale: false, order_source: 'config', selectors: [{name: 'Streaming', current: 'Auto-HK', choices: ['Auto-HK', 'Manual-JP', 'direct']}]};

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

  // Apply skin stylesheet if requested (matches live skin reload in settings.js)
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

  // Trigger a fresh reload so customized agent names/outbounds populate UI immediately.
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
// 2. Full Desktop Browser Test (both dark & light themes + screenshots)
// ---------------------------------------------------------------------------
for (const theme of ['dark', 'light']) {
  test(`browser (${theme}): sidebar drawer, modal entry, layout, selection, click & wire-drag switch, node drag persistence, zoom/pan, states & screenshots`, async () => {
    const s = await openScenario({width: 1440, height: 900, theme});
    const {page} = s;
    try {
      // --- Sidebar "出站" drawer ---
      const outBtn = page.locator('#dashboard-outbounds');
      const outList = page.locator('#dashboard-outbounds-machines');
      assert.equal(await outBtn.isVisible(), true);
      assert.equal(await outBtn.getAttribute('aria-expanded'), 'false');
      assert.equal(await outList.isHidden(), true);

      // Clicking "出站" button only expands list and stays on devices page
      await outBtn.click();
      assert.equal(await outBtn.getAttribute('aria-expanded'), 'true');
      assert.equal(await outList.isVisible(), true);
      assert.equal(await page.locator('#outbound-canvas-page').isHidden(), true);
      // Must NOT fetch per-device outbound-graph just for expanding the sidebar
      assert.equal(s.graphRequests.length, 0);

      // Verify sidebar labels & alphabetical ordering
      const navItems = await page.locator('#dashboard-outbounds-machines .ob-machine-nav').evaluateAll(els =>
        els.map(el => ({
          id: el.dataset.obAgent,
          name: el.querySelector('.ob-nav-name')?.textContent,
          tag: el.querySelector('.ob-nav-tag')?.textContent || '',
        }))
      );
      const byId = Object.fromEntries(navItems.map(i => [i.id, i]));
      assert.equal(byId[ID(0)].tag, '');
      assert.equal(byId[ID(1)].tag, '需升级');
      assert.equal(byId[ID(2)].tag, '过期');
      assert.equal(byId[ID(4)].tag, '无 sing-box');

      await page.locator('#dashboard-outbounds').scrollIntoViewIfNeeded();
      await page.locator('#dashboard-outbounds-machines .ob-machine-nav').last().scrollIntoViewIfNeeded();
      await capture(page, `${theme}-sidebar-drawer`);

      // --- Selector modal footer link ("在出站画布中打开 →") ---
      const card0Trigger = page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`);
      await card0Trigger.click();
      const modal = page.locator('#selector-popover');
      await modal.waitFor({state: 'visible'});
      const canvasLink = modal.locator('[data-selector-kind="canvas"]');
      assert.equal(await canvasLink.isVisible(), true);
      assert.equal((await canvasLink.textContent()).trim(), '在出站画布中打开 →');
      assert.equal((await modal.locator('.selector-record-hint').textContent()).trim(), '切换记录可在 Probe Jobs 查看');

      await capture(page, `${theme}-selector-modal`);

      // Clicking modal link closes modal and opens Tokyo-Edge-1 canvas
      await canvasLink.click();
      await modal.waitFor({state: 'hidden'});
      await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
      assert.equal(await page.locator('.ob-title').textContent(), 'Tokyo-Edge-1 · 出站画布');
      assert.match(await page.locator('.ob-subtitle').textContent(), /当前选择更新于 .+前 · 顺序按配置文件/);

      // --- Verify rendered layout geometry (columns, spacing 16px, shared exit dedup, urltest delays, no urltest ports) ---
      const domFacts = await page.evaluate(() => {
        const nodes = [...document.querySelectorAll('.ob-node')].map(el => ({
          name: el.dataset.nodeName,
          type: el.dataset.nodeType,
          col: Number(el.dataset.col),
          left: parseFloat(el.style.left),
          top: parseFloat(el.style.top),
          height: el.offsetHeight,
          ports: el.querySelectorAll('.ob-row-port').length,
          rows: [...el.querySelectorAll('.ob-row')].map(r => ({
            choice: r.dataset.choice,
            meta: r.querySelector('.ob-row-meta')?.textContent || '',
            disabled: r.disabled,
            tag: r.tagName,
          })),
        }));
        const col0 = nodes.filter(n => n.col === 0).sort((a, b) => a.top - b.top);
        const col0Gap = col0.length >= 2 ? Math.round(col0[1].top - (col0[0].top + col0[0].height)) : null;
        return {nodes, col0Gap};
      });
      const nodeMap = Object.fromEntries(domFacts.nodes.map(n => [n.name, n]));
      assert.equal(nodeMap['Streaming'].col, 0);
      assert.equal(nodeMap['Proxy'].col, 0);
      assert.equal(nodeMap['Auto-HK'].col, 1);
      assert.equal(nodeMap['Manual-JP'].col, 1);
      assert.equal(nodeMap['hk-hy2'].col, 2);
      assert.equal(nodeMap['direct'].col, 2);
      assert.equal(nodeMap['orphan-exit'], undefined);
      assert.equal(domFacts.nodes.filter(n => n.name === 'direct').length, 1);
      assert.equal(domFacts.col0Gap, 16);
      assert.equal(nodeMap['Auto-HK'].ports, 0, 'urltest must have no draggable ports');
      assert.equal(nodeMap['Streaming'].ports, 3, 'selector must have draggable ports');
      assert.ok(nodeMap['Streaming'].rows.every(r => r.tag === 'BUTTON'), 'member rows must be real buttons');
      const autoHkRows = Object.fromEntries(nodeMap['Auto-HK'].rows.map(r => [r.choice, r.meta]));
      assert.equal(autoHkRows['hk-hy2'], '38 ms · 当前');
      assert.equal(autoHkRows['hk-ss'], '超时');
      assert.equal(autoHkRows['direct'], '');

      await capture(page, `${theme}-canvas-normal`);

      // --- Group selection: highlight current path, show candidates, dim others ---
      await page.locator('.ob-node[data-node-name="Streaming"] .ob-node-head').click();
      const selState = await page.evaluate(() => ({
        selected: document.querySelector('.ob-node[data-node-name="Streaming"]').classList.contains('is-selected'),
        onPathAuto: !document.querySelector('.ob-node[data-node-name="Auto-HK"]').classList.contains('is-dimmed'),
        onPathExit: !document.querySelector('.ob-node[data-node-name="hk-hy2"]').classList.contains('is-dimmed'),
        offPathProxy: document.querySelector('.ob-node[data-node-name="Proxy"]').classList.contains('is-dimmed'),
        visibleCandidates: [...document.querySelectorAll('.ob-edges .ob-edge-candidate')].filter(p => p.style.display !== 'none').length,
      }));
      assert.equal(selState.selected, true);
      assert.equal(selState.onPathAuto, true);
      assert.equal(selState.onPathExit, true);
      assert.equal(selState.offPathProxy, true);
      assert.equal(selState.visibleCandidates, 2);

      await capture(page, `${theme}-canvas-selected`);

      // Clicking blank canvas cancels selection
      const stageBox = await page.locator('.ob-stage').boundingBox();
      await page.mouse.click(stageBox.x + stageBox.width - 20, stageBox.y + stageBox.height - 20);
      assert.equal(await page.locator('.ob-node.is-selected').count(), 0);

      // --- "显示全部候选连线" toggle ---
      const allCandBtn = page.locator('#outbound-canvas-page button', {hasText: '显示全部候选连线'});
      await allCandBtn.click();
      assert.equal(await allCandBtn.getAttribute('aria-pressed'), 'true');
      const allCandCount = await page.evaluate(() => [...document.querySelectorAll('.ob-edges .ob-edge-candidate')].filter(p => p.style.display !== 'none').length);
      // Streaming (2 candidates) + Proxy (3 candidates) + Manual-JP (2 candidates) = 7; Auto-HK (urltest) has 0 candidates
      assert.equal(allCandCount, 7);
      await capture(page, `${theme}-canvas-all-candidates`);
      await allCandBtn.click();
      assert.equal(await allCandBtn.getAttribute('aria-pressed'), 'false');

      // --- Click-row switch: in-progress state + single-flight + success reload ---
      let releaseJob;
      s.setSwitchHandler(({r, id, body, nextJobId}) => {
        const jobId = nextJobId();
        const gate = new Promise(resolve => { releaseJob = resolve; });
        s.jobs.set(jobId, async () => {
          await gate;
          const grp = s.graphByAgent.get(id).graph.nodes.find(n => n.name === body.selector);
          if (grp) grp.current = body.choice;
          return {job_id: jobId, operation_status: 'success', result: {success: true, measurement: {selector_switch: {current: body.choice}}}};
        });
        return r.fulfill({status: 201, contentType: 'application/json', body: JSON.stringify({job_id: jobId, status: 'queued', created: true})});
      });

      const targetRow = page.locator('.ob-row[data-group="Streaming"][data-choice="Manual-JP"]');
      const graphReadsBefore = s.graphRequests.length;
      await targetRow.click();

      // Verify switching UI state (row text, yellow dotted edge, bottom-left toast)
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('正在切换 Streaming → Manual-JP…'));
      assert.equal(await targetRow.locator('.ob-row-meta').textContent(), '切换中…');
      assert.equal(await page.locator('.ob-edge-switching[data-from="Streaming"][data-to="Manual-JP"]').count(), 1);
      // Second click during active switch must be blocked
      await page.locator('.ob-row[data-group="Proxy"][data-choice="us-vless"]').click({force: true});
      assert.equal(s.switchRequests.length, 1);

      await capture(page, `${theme}-canvas-switching`);

      // Release job -> succeeds and re-fetches graph
      releaseJob();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Manual-JP'));
      await page.waitForTimeout(80);
      assert.ok(s.graphRequests.length > graphReadsBefore, 'must re-fetch outbound-graph after switch');
      assert.equal(s.switchRequests[0].csrfHeader, 'synthetic-csrf');
      assert.equal(s.switchRequests[0].body.selector, 'Streaming');
      assert.equal(s.switchRequests[0].body.choice, 'Manual-JP');
      assert.match(s.switchRequests[0].body.request_id, /^[a-f0-9]{32}$/);
      assert.equal(await targetRow.locator('.ob-row-meta').textContent(), '当前');

      // --- Click-row switch failure: Chinese reason from selector.js + keeps previous choice + refreshes ---
      const graphReadsBeforeFail = s.graphRequests.length;
      s.setSwitchHandler(({r}) => r.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({error: {code: 'switch_failed', message: 'clash rejected'}}),
      }));
      await page.locator('.ob-row[data-group="Streaming"][data-choice="direct"]').click();
      await page.waitForFunction(() => document.querySelector('.ob-toast[data-tone="error"]')?.textContent.includes('切换失败：Clash API 拒绝了切换（已保持原出站）'));
      await page.waitForTimeout(80);
      assert.ok(s.graphRequests.length > graphReadsBeforeFail, 'definite failure must trigger canvas refresh');
      // Original choice Manual-JP stays current
      assert.equal(await targetRow.locator('.ob-row-meta').textContent(), '当前');
      await capture(page, `${theme}-canvas-switch-failed`);
      await page.locator('.ob-toast-close').click();

      // --- Switch succeeds, but follow-up canvas refresh fails -> amber warning, never "切换失败", local choice updated ---
      s.setSwitchHandler(null);
      s.setFailGraphReads(1);
      await page.locator('.ob-row[data-group="Streaming"][data-choice="direct"]').click();
      await page.waitForFunction(() => document.querySelector('.ob-toast[data-tone="warning"]')?.textContent.includes('已切换，但刷新画布失败，30 秒后自动重试'));
      assert.equal(await page.locator('.ob-row[data-group="Streaming"][data-choice="direct"] .ob-row-meta').textContent(), '当前');
      assert.equal(await page.locator('.ob-toast[data-tone="error"]').count(), 0);
      await capture(page, `${theme}-canvas-refresh-failed`);
      await page.locator('.ob-toast-close').click();
      // Switch back to Manual-JP cleanly so subsequent wire-drag assertions start from Manual-JP
      await page.locator('.ob-row[data-group="Streaming"][data-choice="Manual-JP"]').click();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Manual-JP'));
      await page.waitForTimeout(80);

      // --- Blueprint wire-drag switching ---
      s.setSwitchHandler(null); // restore immediate success
      const reqCountBeforeDrag = s.switchRequests.length;
      const streamingPort = await page.locator('.ob-row-port[data-port-group="Streaming"][data-port-choice="Manual-JP"]').boundingBox();
      const autoHkBox = await page.locator('.ob-node[data-node-name="Auto-HK"]').boundingBox();
      const proxyBox = await page.locator('.ob-node[data-node-name="Proxy"]').boundingBox();

      // 1) Drag to non-member (Proxy) -> no switch request, no error
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(proxyBox.x + 60, proxyBox.y + 30, {steps: 6});
      assert.equal(await page.locator('.ob-node[data-node-name="Auto-HK"].is-drop-target').count(), 1);
      assert.equal(await page.locator('.ob-node[data-node-name="Proxy"].is-drag-dimmed').count(), 1);
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqCountBeforeDrag);
      assert.equal(await page.locator('.ob-toast[data-tone="error"]').count(), 0);

      // 2) Drag to blank space -> no request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(stageBox.x + stageBox.width - 30, stageBox.y + stageBox.height - 30, {steps: 5});
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqCountBeforeDrag);

      // 3) Drag and press Esc -> cancels without request
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(autoHkBox.x + 60, autoHkBox.y + 25, {steps: 6});
      await page.keyboard.press('Escape');
      await page.mouse.up();
      assert.equal(s.switchRequests.length, reqCountBeforeDrag);

      // 4) Drag onto member node (Auto-HK) -> captures mid-drag screenshot then drops to switch!
      await page.mouse.move(streamingPort.x + streamingPort.width / 2, streamingPort.y + streamingPort.height / 2);
      await page.mouse.down();
      await page.mouse.move(autoHkBox.x + 80, autoHkBox.y + 25, {steps: 8});
      assert.equal(await page.locator('.ob-edge-drag').count(), 1);
      assert.equal(await page.locator('.ob-node[data-node-name="Auto-HK"].is-drop-target').count(), 1);
      await capture(page, `${theme}-canvas-wire-drag`);
      await page.mouse.up();
      await page.waitForFunction(() => document.querySelector('.ob-toast')?.textContent.includes('已切换 Streaming → Auto-HK'));
      assert.equal(s.switchRequests.length, reqCountBeforeDrag + 1);
      assert.equal(s.switchRequests.at(-1).body.selector, 'Streaming');
      assert.equal(s.switchRequests.at(-1).body.choice, 'Auto-HK');

      // --- Vertical node drag, localStorage persistence, reload retention, pruned disappeared node, reset layout ---
      const layoutKey = `probe.outboundCanvas.layout.${ID(0)}`;
      const headBox = await page.locator('.ob-node[data-node-name="Streaming"] .ob-node-head').boundingBox();
      const beforePos = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Streaming"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      await page.mouse.move(headBox.x + 80, headBox.y + 18);
      await page.mouse.down();
      await page.mouse.move(headBox.x + 150, headBox.y + 118, {steps: 8}); // horizontal offset must be ignored
      await page.mouse.up();
      const afterPos = await page.evaluate(() => {
        const el = document.querySelector('.ob-node[data-node-name="Streaming"]');
        return {left: parseFloat(el.style.left), top: parseFloat(el.style.top)};
      });
      assert.equal(afterPos.left, beforePos.left, 'node drag must stay within its column');
      assert.ok(afterPos.top >= beforePos.top + 80, `expected vertical move, got ${beforePos.top} -> ${afterPos.top}`);

      const stored = await page.evaluate(k => JSON.parse(localStorage.getItem(k) || 'null'), layoutKey);
      assert.equal(stored?.v, 1);
      assert.ok(Array.isArray(stored?.positions));
      assert.equal(new Map(stored.positions).get('Streaming'), Math.round(afterPos.top));

      // Inject a disappeared node into localStorage (v1 positions format), reload page -> kept valid node, pruned missing node
      await page.evaluate(k => {
        const cur = JSON.parse(localStorage.getItem(k) || '{"v":1,"positions":[]}');
        cur.positions.push(['Ghost-Removed-Node', 420]);
        localStorage.setItem(k, JSON.stringify(cur));
      }, layoutKey);
      await page.reload({waitUntil: 'domcontentloaded'});
      await page.locator('#outbound-canvas-page .ob-node[data-node-name="Streaming"]').waitFor({state: 'visible'});
      const afterReload = await page.evaluate(k => ({
        top: parseFloat(document.querySelector('.ob-node[data-node-name="Streaming"]').style.top),
        stored: JSON.parse(localStorage.getItem(k) || 'null'),
      }), layoutKey);
      assert.equal(afterReload.top, Math.round(afterPos.top));
      assert.equal(new Map(afterReload.stored?.positions || []).has('Ghost-Removed-Node'), false, 'disappeared node position must be pruned');

      // Zoom buttons (50%-200%, step 10%) & Reset layout clears saved positions + zoom
      await page.locator('.ob-zoom-btn[aria-label="放大"]').click();
      assert.equal(await page.locator('.ob-zoom-label').textContent(), '110%');
      await page.locator('#outbound-canvas-page button', {hasText: '重置布局'}).click();
      assert.equal(await page.locator('.ob-zoom-label').textContent(), '100%');
      assert.equal(await page.evaluate(k => localStorage.getItem(k), layoutKey), null);
      const resetTop = await page.evaluate(() => parseFloat(document.querySelector('.ob-node[data-node-name="Streaming"]').style.top));
      assert.equal(resetTop, 28);

      // --- Stale snapshot: amber banner + switching disabled ---
      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(2)}"]`).click();
      await page.locator('.ob-stale-banner').waitFor({state: 'visible'});
      assert.match(await page.locator('.ob-stale-banner').textContent(), /数据已过期，最后更新于 .+前/);
      const reqCountBeforeStale = s.switchRequests.length;
      const staleRow = page.locator('.ob-row[data-group="Streaming"][data-choice="direct"]');
      assert.equal(await staleRow.isDisabled(), true);
      await staleRow.click({force: true});
      assert.equal(s.switchRequests.length, reqCountBeforeStale, 'stale canvas must block click switch');
      await capture(page, `${theme}-canvas-stale`);

      // --- State messages: agent_outdated, too_many, unavailable (unconfigured & auth_required), no groups ---
      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(1)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === 'Agent 需要升级到 v1.6.0 才能显示出站画布');
      await capture(page, `${theme}-canvas-outdated`);

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(3)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '出站太多（超过 512 个），画布无法显示');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(4)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '这台机器没有配置 sing-box Clash API');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(5)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '检测到 Clash API 鉴权；请移除 secret，404-probe 不读取密钥');

      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(6)}"]`).click();
      await page.waitForFunction(() => document.querySelector('.ob-state-text')?.textContent === '配置里没有 selector 或 urltest 分组');

      assert.deepEqual(s.errors, [], `unexpected page errors: ${s.errors.join('; ')}`);
    } finally {
      await s.close();
    }
  });
}

// ---------------------------------------------------------------------------
// 3. XSS Security test
// ---------------------------------------------------------------------------
test('browser: XSS payloads in device name and outbound names render strictly as plain text', async () => {
  const payload = '<img src=x onerror="window.__obXss=1">';
  const s = await openScenario({
    width: 1440,
    height: 900,
    theme: 'dark',
    configureAgents: (items, graphByAgent, now) => {
      items[0].name = `Node ${payload}`;
      graphByAgent.set(ID(0), {
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'name', checked_at: now - 5000, updated_at: now - 5000,
        agent_version: 'v1.6.0', graph_state: 'ok',
        graph: {
          nodes: [
            {name: `Group ${payload}`, type: 'selector', current: `Exit ${payload}`, choices: [`Exit ${payload}`]},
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

    const xssCheck = await page.evaluate(() => ({
      triggered: Boolean(window.__obXss),
      imgCount: document.querySelectorAll('#outbound-canvas-page img, #dashboard-outbounds-machines img').length,
      title: document.querySelector('.ob-title')?.textContent,
      nodeTitles: [...document.querySelectorAll('.ob-node-title')].map(n => n.textContent),
      rowNames: [...document.querySelectorAll('.ob-row-name')].map(n => n.textContent),
    }));
    assert.equal(xssCheck.triggered, false);
    assert.equal(xssCheck.imgCount, 0);
    assert.equal(xssCheck.title, `Node ${payload} · 出站画布`);
    assert.deepEqual(xssCheck.nodeTitles, [`Group ${payload}`, `Exit ${payload}`]);
    assert.deepEqual(xssCheck.rowNames, [`Exit ${payload}`]);
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 4. Mobile viewport test: sidebar drawer & modal canvas link are both hidden
// ---------------------------------------------------------------------------
test('browser: phone breakpoint hides sidebar outbounds drawer and selector modal canvas link', async () => {
  const s = await openScenario({width: 390, height: 844, theme: 'light'});
  const {page} = s;
  try {
    // Open mobile navigation drawer -> outbounds drawer must stay hidden
    await page.locator('#panel-mobile-open').click();
    await page.locator('#panel-mobile-dialog').waitFor({state: 'visible'});
    assert.equal(await page.locator('#dashboard-outbounds-drawer').isVisible(), false);
    await page.keyboard.press('Escape');
    await page.locator('#panel-mobile-dialog').waitFor({state: 'hidden'});

    // Open selector modal -> canvas link must be hidden on phone width
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`).click();
    await page.locator('#selector-popover').waitFor({state: 'visible'});
    assert.equal(await page.locator('#selector-popover [data-selector-kind="canvas"]').isVisible(), false);
    assert.equal(await page.locator('#selector-popover [data-selector-kind="close"]').isVisible(), true);
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 5. Example skin compatibility test + dark screenshot
// ---------------------------------------------------------------------------
test('browser: outbound canvas adopts example skin variables cleanly (dark screenshot)', async () => {
  const skin = JSON.parse(fs.readFileSync(exampleSkinPath, 'utf8'));
  const skinCSS = skinCssFromJSON(skin);
  const s = await openScenario({width: 1440, height: 900, theme: 'dark', skinCSS});
  const {page} = s;
  try {
    await page.locator('#dashboard-outbounds').click();
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});

    const colors = await page.evaluate(() => {
      const stageStyle = getComputedStyle(document.querySelector('.ob-stage'));
      const nodeStyle = getComputedStyle(document.querySelector('.ob-node'));
      return {
        stageBg: stageStyle.backgroundColor,
        nodeBg: nodeStyle.backgroundColor,
      };
    });
    // skin_example.json dark: --color-page #101821 -> rgb(16, 24, 33), --color-card #192531 -> rgb(25, 37, 49)
    assert.equal(colors.stageBg, 'rgb(16, 24, 33)');
    assert.equal(colors.nodeBg, 'rgb(25, 37, 49)');

    await capture(page, 'dark-canvas-example-skin');
    assert.deepEqual(s.errors, []);
  } finally {
    await s.close();
  }
});

// ---------------------------------------------------------------------------
// 6. Switch result vs canvas refresh separation (3 cases)
// ---------------------------------------------------------------------------
test('browser: switch result vs refresh separation (success+refresh-fail, definite failure+refresh, unknown outcome+immediate refresh)', async () => {
  const f = await open(browser, {n: 1, width: 1440, height: 900, theme: 'dark'});
  const {page} = f;
  try {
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
      const canvas = OutboundCanvas.create({
        host,
        csrf: () => 'synthetic',
        read: async () => {
          reads++;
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
            // Server actually has 'a' while user tried to switch to 'c'
            return new Response(JSON.stringify({operation_status: 'failed', result: {success: false, error_category: 'switch_failed'}}));
          }
          if (mode === 'unknown_network') {
            if (options.method === 'POST') {
              // Simulate ambiguous server state: agent actually switched to 'c', but polling fails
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

      canvas.show('edge-case');
      await until(() => host.querySelector('.ob-row[data-choice="a"]')?.classList.contains('is-current'));

      // Case 1: task succeeded, follow-up graph GET failed -> locally updated to 'b', amber warning, never "切换失败"
      host.querySelector('.ob-row[data-choice="b"]').click();
      await until(() => host.querySelector('.ob-toast')?.dataset.tone === 'warning'
        && host.querySelector('.ob-toast')?.textContent.includes('已切换，但刷新画布失败，30 秒后自动重试'));
      const case1 = {
        toastTone: host.querySelector('.ob-toast').dataset.tone,
        toastText: host.querySelector('.ob-toast .ob-toast-text').textContent,
        bIsCurrent: host.querySelector('.ob-row[data-choice="b"]').classList.contains('is-current'),
        aIsCurrent: host.querySelector('.ob-row[data-choice="a"]').classList.contains('is-current'),
      };

      // Subsequent successful refresh clears the refresh-failed amber warning
      await canvas.refresh();
      const warningClearedAfterRefresh = host.querySelector('.ob-toast').hidden;

      // Case 2: definite job failure -> red error toast + triggers canvas refresh
      mode = 'definite_job_fail';
      const readsBeforeDefFail = reads;
      host.querySelector('.ob-row[data-choice="c"]').click();
      await until(() => host.querySelector('.ob-toast')?.dataset.tone === 'error' && reads > readsBeforeDefFail);
      const case2 = {
        toastTone: host.querySelector('.ob-toast').dataset.tone,
        toastText: host.querySelector('.ob-toast .ob-toast-text').textContent,
        bStaysCurrent: host.querySelector('.ob-row[data-choice="b"]').classList.contains('is-current'),
        refreshed: reads > readsBeforeDefFail,
      };

      // Case 3: unknown outcome (poll network error) -> amber unknown toast + immediate refresh adopts actual server state ('c')
      mode = 'unknown_network';
      const readsBeforeUnknown = reads;
      host.querySelector('.ob-row[data-choice="c"]').click();
      await until(() => host.querySelector('.ob-toast')?.dataset.tone === 'warning'
        && host.querySelector('.ob-toast')?.textContent.includes('切换结果未知，正在刷新确认…')
        && reads > readsBeforeUnknown
        && host.querySelector('.ob-row[data-choice="c"]')?.classList.contains('is-current'));
      const case3 = {
        toastTone: host.querySelector('.ob-toast').dataset.tone,
        toastText: host.querySelector('.ob-toast .ob-toast-text').textContent,
        cSyncedFromServer: host.querySelector('.ob-row[data-choice="c"]').classList.contains('is-current'),
        refreshed: reads > readsBeforeUnknown,
      };

      canvas.close();
      host.remove();
      return {case1, warningClearedAfterRefresh, case2, case3};
    });

    assert.equal(res.case1.toastTone, 'warning');
    assert.equal(res.case1.toastText, '已切换，但刷新画布失败，30 秒后自动重试');
    assert.equal(res.case1.bIsCurrent, true);
    assert.equal(res.case1.aIsCurrent, false);
    assert.equal(res.warningClearedAfterRefresh, true);

    assert.equal(res.case2.toastTone, 'error');
    assert.equal(res.case2.toastText, '切换失败：Clash API 拒绝了切换（已保持原出站）');
    assert.equal(res.case2.bStaysCurrent, true);
    assert.equal(res.case2.refreshed, true);

    assert.equal(res.case3.toastTone, 'warning');
    assert.equal(res.case3.toastText, '切换结果未知，正在刷新确认…');
    assert.equal(res.case3.cSyncedFromServer, true);
    assert.equal(res.case3.refreshed, true);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});

// ---------------------------------------------------------------------------
// 7. 300-node / 2,500-row incremental refresh performance (< 50 ms longtask)
// ---------------------------------------------------------------------------
test('browser: 300-node 2500-row incremental refresh has no >50ms longtask and preserves selection, drag y, and edges', async () => {
  const groupCount = 50;
  const exits = Array.from({length: 250}, (_, i) => ({
    name: 'e' + String(i).padStart(3, '0'), type: 'direct', delay_ms: 10 + i,
  }));
  const groups = Array.from({length: groupCount}, (_, i) => {
    const choices = Array.from({length: 50}, (_, j) => exits[(i * 5 + j) % exits.length].name);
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
        if (host.querySelectorAll('.ob-node').length === 300) break;
        await new Promise(r => setTimeout(r, 10));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const initialMs = Math.round(performance.now() - t0);
      const initialCounts = {
        nodes: host.querySelectorAll('.ob-node').length,
        rows: host.querySelectorAll('.ob-row').length,
        paths: host.querySelectorAll('.ob-edges path').length,
      };

      // Drag g00 vertically and verify smooth frames
      const g00Node = host.querySelector('.ob-node[data-node-name="g00"]');
      const g00Head = g00Node.querySelector('.ob-node-head');
      const rect = g00Head.getBoundingClientRect();
      g00Head.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, button: 0, clientX: rect.left + 20, clientY: rect.top + 10}));
      const dragFrames = [];
      let prevT = performance.now();
      for (let i = 0; i < 15; i++) {
        window.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, button: 0, clientX: rect.left + 20, clientY: rect.top + 16 + i * 3}));
        await new Promise(r => requestAnimationFrame(r));
        const nowT = performance.now();
        dragFrames.push(Math.round(nowT - prevT));
        prevT = nowT;
      }
      window.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, button: 0, clientX: rect.left + 20, clientY: rect.top + 16 + 14 * 3}));
      const draggedTop = g00Node.style.top;

      // Select g00 so selection path + candidates are active during refresh
      await new Promise(r => setTimeout(r, 20));
      g00Head.click();
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));

      // Measure incremental refresh (only g00.current flips e000 -> e001)
      let addedNodes = 0;
      const mo = new MutationObserver(entries => {
        for (const e of entries) addedNodes += e.addedNodes.length;
      });
      mo.observe(host.querySelector('.ob-nodes'), {childList: true});

      const refreshStart = performance.now();
      await canvas.refresh();
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const refreshMs = Math.round(performance.now() - refreshStart);
      mo.disconnect();
      obs.disconnect();

      const refreshLongTasks = longTasks
        .filter(t => t.start + t.duration >= refreshStart - 5)
        .map(t => Math.round(t.duration));

      const after = {
        sameDomNode: host.querySelector('.ob-node[data-node-name="g00"]') === g00Node,
        addedNodes,
        selected: g00Node.classList.contains('is-selected'),
        top: g00Node.style.top,
        e000Current: g00Node.querySelector('.ob-row[data-choice="e000"]').classList.contains('is-current'),
        e001Current: g00Node.querySelector('.ob-row[data-choice="e001"]').classList.contains('is-current'),
        e001EdgeCurrent: host.querySelector('.ob-edges path[data-from="g00"][data-to="e001"]').classList.contains('ob-edge-current'),
        e000Dimmed: host.querySelector('.ob-node[data-node-name="e000"]').classList.contains('is-dimmed'),
        e001NotDimmed: !host.querySelector('.ob-node[data-node-name="e001"]').classList.contains('is-dimmed'),
      };

      canvas.close();
      host.remove();
      localStorage.removeItem(OutboundCanvas.LAYOUT_KEY_PREFIX + 'perf-agent');
      return {initialMs, initialCounts, dragMaxMs: Math.max(...dragFrames), draggedTop, refreshMs, refreshLongTasks, after};
    });

    assert.equal(perf.initialCounts.nodes, 300);
    assert.equal(perf.initialCounts.rows, 2500);
    assert.equal(perf.initialCounts.paths, 2500);
    assert.equal(perf.after.sameDomNode, true, 'incremental refresh must reuse existing DOM nodes');
    assert.equal(perf.after.addedNodes, 0, 'incremental refresh must not rebuild .ob-nodes children');
    assert.equal(perf.after.selected, true);
    assert.equal(perf.after.top, perf.draggedTop);
    assert.equal(perf.after.e000Current, false);
    assert.equal(perf.after.e001Current, true);
    assert.equal(perf.after.e001EdgeCurrent, true);
    assert.equal(perf.after.e000Dimmed, true);
    assert.equal(perf.after.e001NotDimmed, true);
    assert.equal(perf.refreshLongTasks.filter(d => d > 50).length, 0, `expected no >50ms longtask on refresh, got ${JSON.stringify(perf.refreshLongTasks)}`);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});

// ---------------------------------------------------------------------------
// 8. Layout edge cases: __proto__ / constructor persistence, legacy format ignored,
//    and same-page refresh appends newly appeared node to column bottom
// ---------------------------------------------------------------------------
test('browser: __proto__ and constructor persist via Map v1 format, legacy format ignored, and refresh appends new node to column bottom', async () => {
  const f = await open(browser, {n: 1, width: 1440, height: 900, theme: 'dark'});
  const {page} = f;
  try {
    const result = await page.evaluate(async () => {
      const make = choices => ({
        configured: true, available: true, status: 'connected', stale: false,
        order_source: 'name', updated_at: Date.now(), graph_state: 'ok',
        graph: {
          nodes: [
            {name: 'g', type: 'selector', current: 'a', choices},
            ...choices.map(name => ({name, type: 'direct'})),
          ],
        },
      });
      const host = document.createElement('div');
      host.style.cssText = 'position:fixed;inset:20px;z-index:10000;';
      document.body.append(host);

      const key = OutboundCanvas.LAYOUT_KEY_PREFIX + 'layoutedge';
      // Seed an unrecognized legacy object format -> must be treated as no saved layout
      localStorage.setItem(key, JSON.stringify({a: 999}));

      let payload = make(['a', '__proto__', 'constructor']);
      const view = OutboundCanvas.create({host, read: async () => structuredClone(payload)});
      const getY = name => {
        for (const el of host.querySelectorAll('.ob-node')) {
          if (el.dataset.nodeName === name) return parseInt(el.style.top, 10);
        }
        return null;
      };
      const dragNode = (name, dy) => {
        let head = null;
        for (const el of host.querySelectorAll('.ob-node')) {
          if (el.dataset.nodeName === name) head = el.querySelector('.ob-node-head');
        }
        const r = head.getBoundingClientRect();
        const evt = (type, offset) => new PointerEvent(type, {bubbles: true, button: 0, clientX: r.left + 8, clientY: r.top + 8 + offset});
        head.dispatchEvent(evt('pointerdown', 0));
        window.dispatchEvent(evt('pointermove', dy));
        window.dispatchEvent(evt('pointerup', dy));
      };

      view.show('layoutedge');
      await view.refresh();
      const initialOrder = [getY('a'), getY('__proto__'), getY('constructor')];

      // Drag __proto__ and constructor -> persist in {"v":1,"positions":[...]} -> reopen restores both
      dragNode('__proto__', 90);
      dragNode('constructor', 110);
      const afterDrag = [getY('__proto__'), getY('constructor')];
      const savedRaw = JSON.parse(localStorage.getItem(key));

      view.show(null);
      view.show('layoutedge');
      await view.refresh();
      const reopened = [getY('__proto__'), getY('constructor')];

      // Clean storage, fresh initial open -> then same-page refresh inserts 'new' at index 0
      view.show(null);
      localStorage.removeItem(key);
      view.show('layoutedge');
      await view.refresh();
      const beforeNew = [getY('a'), getY('__proto__'), getY('constructor')];

      payload = make(['new', 'a', '__proto__', 'constructor']);
      await view.refresh();
      const afterNew = [getY('new'), getY('a'), getY('__proto__'), getY('constructor')];

      view.close();
      host.remove();
      localStorage.removeItem(key);
      return {initialOrder, afterDrag, savedRaw, reopened, beforeNew, afterNew};
    });

    // Legacy object format was ignored so 'a' started at auto-layout PAD_Y (28), not 999
    assert.equal(result.initialOrder[0], 28);
    assert.ok(result.initialOrder[1] > result.initialOrder[0]);
    assert.ok(result.initialOrder[2] > result.initialOrder[1]);

    // Saved format is {"v":1,"positions":[...]} and restores __proto__ & constructor identically
    assert.equal(result.savedRaw.v, 1);
    assert.ok(Array.isArray(result.savedRaw.positions));
    const savedMap = new Map(result.savedRaw.positions);
    assert.equal(savedMap.get('__proto__'), result.afterDrag[0]);
    assert.equal(savedMap.get('constructor'), result.afterDrag[1]);
    assert.deepEqual(result.reopened, result.afterDrag);

    // On same-page refresh, existing nodes did NOT move and 'new' went to the bottom of the column
    assert.deepEqual(result.afterNew.slice(1), result.beforeNew);
    assert.ok(result.afterNew[0] > result.beforeNew[2], `expected new node below existing column end: ${JSON.stringify(result.afterNew)}`);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
});
