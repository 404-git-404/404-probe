// v1.8.2 GM-S5 acceptance suite:
// - Item 9 (Exits on demand): only exits of visible groups shown, first-time placement right of owning group,
//   reappear restores remembered browser position, Reset layout clears storage.
// - Item 9 (Traffic flow): 2s polling while canvas visible, stops on leave/switch/hidden, log10 level mapping
//   (idle <1KB/s, 1KB/s->L=0, 1MB/s->L=0.5, 1GB/s+->L=1), stale freezes flow keeping opacity, unsupported hides flow
//   and shows toolbar note, hover tooltip "↑ up/s ↓ down/s" (1000-based B/KB/MB/GB).
// - Item 9 (Connectivity test): per-node "测试" button + toolbar "测试全部", POST /outbound-delay + 1s polling,
//   "测试中…", "{ms} ms" / red "不通" / red "测试失败", persistent across refreshes, error codes
//   (unsupported disables all buttons with "需升级 Agent", delay_running, offline, clash_unavailable, batch failed).
// - Item 14 (Outbounds overview): grouped & filtered thumbnail grid (~240x160 cards), lazy loading (<=4 concurrent),
//   offline/stale/unconfigured status text, click opens canvas, zero outbound-traffic calls.
// - Item 10 (Clock, weather & collapsible overview): left-panel bottom clock + divider + overview, independent
//   localStorage collapse states, clock hidden when empty, collapsed shows 1 city / expanded shows all, weather:null
//   shows only time, WMO weather codes + monochrome SVG icons, overview collapsed single line with attention colors
//   and clickable filters, Settings -> Clock (before 外观, 400ms debounced search, rate_limited retry once,
//   search_failed message, add up to 6 with grayed-out "最多 6 个", reorder ↑↓, delete ×, immediate PUT on every edit).
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const AgentState = require('../web/static/agent-state.js');
globalThis.AgentState = AgentState;
const Selector = require('../web/static/selector.js');
globalThis.Selector = Selector;
const OutboundCanvas = require('../web/static/outbound-canvas.js');
const ClockWidget = require('../web/static/clock-widget.js');
const Overview = require('../web/static/overview.js');

const screensDir = process.env.V182_GM_S5_SCREENS || '';
const NOW = Date.now();

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name, locator = null) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, `${name}.png`);
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

function makeRichGraph(now = NOW) {
  return {
    configured: true,
    available: true,
    status: 'connected',
    stale: false,
    order_source: 'config',
    checked_at: now - 20000,
    updated_at: now - 20000,
    agent_version: 'v1.8.2',
    graph_state: 'ok',
    graph: {
      nodes: [
        {name: 'Streaming', type: 'selector', current: 'Auto-HK', choices: ['Auto-HK', 'Backup-Sub', 'direct']},
        {name: 'Proxy', type: 'selector', current: 'jp-vless', choices: ['jp-vless', 'us-vless', 'direct']},
        {name: 'Auto-HK', type: 'urltest', current: 'hk-hy2', choices: ['hk-hy2', 'hk-ss']},
        {name: 'Backup-Sub', type: 'selector', current: 'sg-only', choices: ['sg-only', 'direct']},
        {name: 'hk-hy2', type: 'hysteria2', delay_ms: 38},
        {name: 'hk-ss', type: 'shadowsocks', delay_ms: 52},
        {name: 'jp-vless', type: 'vless', delay_ms: 64},
        {name: 'us-vless', type: 'vless', delay_ms: 140},
        {name: 'sg-only', type: 'vless', delay_ms: 88},
        {name: 'direct', type: 'direct'},
        {name: 'orphan-exit', type: 'block'},
      ],
    },
  };
}

function makeSimpleGraph(prefix, now = NOW) {
  return {
    configured: true,
    available: true,
    status: 'connected',
    stale: false,
    order_source: 'config',
    checked_at: now - 15000,
    updated_at: now - 15000,
    agent_version: 'v1.8.2',
    graph_state: 'ok',
    graph: {
      nodes: [
        {name: `${prefix}-Proxy`, type: 'selector', current: `${prefix}-HK`, choices: [`${prefix}-HK`, `${prefix}-JP`]},
        {name: `${prefix}-HK`, type: 'vless', delay_ms: 35},
        {name: `${prefix}-JP`, type: 'vless', delay_ms: 62},
      ],
    },
  };
}

// ---------------------------------------------------------------------------
// 1. Unit tests: traffic level math, rate formatting, delay errors, exit placement,
//    WMO weather code table, time/temp formatting
// ---------------------------------------------------------------------------
test('v1.8.2 GM-S5 unit: traffic flow mapping, rate formatting, exit positioning, and WMO weather codes', () => {
  // Traffic flow level mapping
  const idle0 = OutboundCanvas.computeTrafficFlow(0, 0);
  assert.equal(idle0.active, false);
  const idleUnder = OutboundCanvas.computeTrafficFlow(400, 599);
  assert.equal(idleUnder.active, false);

  const atMin = OutboundCanvas.computeTrafficFlow(400, 600); // 1000 B/s -> L=0
  assert.equal(atMin.active, true);
  assert.ok(Math.abs(atMin.level - 0) < 1e-9);
  assert.ok(Math.abs(atMin.durationSec - 4.0) < 1e-9);
  assert.ok(Math.abs(atMin.opacity - 0.35) < 1e-9);

  const at1MB = OutboundCanvas.computeTrafficFlow(200_000, 800_000); // 1 MB/s -> L=0.5
  assert.equal(at1MB.active, true);
  assert.ok(Math.abs(at1MB.level - 0.5) < 1e-9);
  assert.ok(Math.abs(at1MB.durationSec - 2.2) < 1e-9);
  assert.ok(Math.abs(at1MB.opacity - 0.675) < 1e-9);

  const at1GB = OutboundCanvas.computeTrafficFlow(0, 1_000_000_000); // 1 GB/s -> L=1
  assert.equal(at1GB.active, true);
  assert.ok(Math.abs(at1GB.level - 1.0) < 1e-9);
  assert.ok(Math.abs(at1GB.durationSec - 0.4) < 1e-9);
  assert.ok(Math.abs(at1GB.opacity - 1.0) < 1e-9);

  const aboveCap = OutboundCanvas.computeTrafficFlow(2_000_000_000, 3_000_000_000); // > 1 GB/s -> clamped L=1
  assert.equal(aboveCap.level, 1);
  assert.ok(Math.abs(aboveCap.durationSec - 0.4) < 1e-9);
  assert.ok(Math.abs(aboveCap.opacity - 1.0) < 1e-9);

  // Rate formatting (1000-based B / KB / MB / GB)
  assert.equal(OutboundCanvas.formatTrafficRate(0), '0 B/s');
  assert.equal(OutboundCanvas.formatTrafficRate(999), '999 B/s');
  assert.equal(OutboundCanvas.formatTrafficRate(1000), '1.0 KB/s');
  assert.equal(OutboundCanvas.formatTrafficRate(12000), '12.0 KB/s');
  assert.equal(OutboundCanvas.formatTrafficRate(840000), '840.0 KB/s');
  assert.equal(OutboundCanvas.formatTrafficRate(2_500_000), '2.5 MB/s');
  assert.equal(OutboundCanvas.formatTrafficRate(1_200_000_000), '1.2 GB/s');
  assert.equal(OutboundCanvas.formatEdgeTrafficTooltip(12000, 840000), '↑ 12.0 KB/s ↓ 840.0 KB/s');

  // Delay error code translations
  assert.equal(OutboundCanvas.translateDelayError('unsupported'), '需升级 Agent');
  assert.equal(OutboundCanvas.translateDelayError('delay_running'), '正在测试，请稍候');
  assert.equal(OutboundCanvas.translateDelayError('offline'), '机器离线');
  assert.equal(OutboundCanvas.translateDelayError('clash_unavailable'), 'Clash API 不可用');

  // On-demand exit positioning: new exit appears right of its owning group
  const gWithBackup = makeRichGraph().graph;
  gWithBackup.nodes.find(n => n.name === 'Streaming').current = 'Backup-Sub';
  const layout = OutboundCanvas.computeLayout(gWithBackup);
  const heights = new Map([...layout.nodes.keys()].map(k => [k, 60]));
  const saved = new Map([['Backup-Sub', {x: 420, y: 260}]]);
  const prev = new Map([
    ['Streaming', {x: 32, y: 16, col: 0}],
    ['Proxy', {x: 32, y: 120, col: 0}],
    ['jp-vless', {x: 332, y: 120, col: 2}],
    ['us-vless', {x: 332, y: 200, col: 2}],
    ['direct', {x: 332, y: 16, col: 2}],
  ]);
  const pos = OutboundCanvas.resolvePositions(layout, heights, saved, prev);
  // sg-only is owned by Backup-Sub at (420, 260): x = 420 + 220 + 80 = 720, y = 260
  assert.deepEqual({x: pos.get('sg-only').x, y: pos.get('sg-only').y}, {x: 720, y: 260});

  // WMO weather codes
  assert.deepEqual(ClockWidget.describeWeatherCode(0), {text: '晴', icon: 'sun'});
  assert.deepEqual(ClockWidget.describeWeatherCode(1), {text: '大致晴', icon: 'sun'});
  assert.deepEqual(ClockWidget.describeWeatherCode(2), {text: '多云', icon: 'partly-cloudy'});
  assert.deepEqual(ClockWidget.describeWeatherCode(3), {text: '阴', icon: 'cloudy'});
  assert.deepEqual(ClockWidget.describeWeatherCode(45), {text: '雾', icon: 'fog'});
  assert.deepEqual(ClockWidget.describeWeatherCode(48), {text: '雾', icon: 'fog'});
  for (const c of [51, 53, 55, 57]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '毛毛雨', icon: 'rain'});
  for (const c of [61, 63, 65, 67]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '雨', icon: 'rain'});
  for (const c of [71, 73, 75, 77]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '雪', icon: 'snow'});
  for (const c of [80, 81, 82]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '阵雨', icon: 'rain'});
  for (const c of [85, 86]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '阵雪', icon: 'snow'});
  for (const c of [95, 96, 99]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '雷雨', icon: 'thunder'});
  for (const c of [4, 50, 70, 100, null, undefined, 1.5]) assert.deepEqual(ClockWidget.describeWeatherCode(c), {text: '未知', icon: 'unknown'});

  // Clock time & temp & search result formatting
  const refDate = new Date('2026-12-11T00:05:09Z');
  assert.equal(ClockWidget.formatCityTime(refDate, 'UTC'), '00:05:09');
  assert.equal(ClockWidget.formatCityTime(refDate, 'Asia/Tokyo'), '09:05:09');
  assert.equal(ClockWidget.formatTemperature(8.4), '8°C');
  assert.equal(ClockWidget.formatTemperature(-0.2), '0°C');
  assert.equal(ClockWidget.formatTemperature(-3.6), '-4°C');
  assert.equal(ClockWidget.formatSearchResult({name: '东京', admin1: '东京都', country: '日本'}), '东京 · 东京都 · 日本');
  assert.equal(ClockWidget.formatSearchResult({name: '新加坡', admin1: '', country: '新加坡'}), '新加坡 · 新加坡');
  assert.equal(Overview.COLLAPSED_KEY, 'probe.panelOverview.collapsed');
  assert.equal(ClockWidget.CLOCK_COLLAPSED_KEY, 'probe.panelClock.collapsed');
});

// ---------------------------------------------------------------------------
// 2. Browser test: Outbound Canvas (on-demand exits + memory + reset, traffic flow,
//    stale/unsupported/stop polling, connectivity tests + all error codes)
// ---------------------------------------------------------------------------
async function pullCanvasExit(page, name, x = .75, y = .72) {
  const canvasNode = page.locator('.ob-node[data-node-name="' + name + '"]');
  if (await canvasNode.count()) return;
  const stage = await page.locator('.ob-stage').boundingBox();
  const row = page.locator('.ob-exit-row[data-exit-name="' + name + '"]');
  await row.scrollIntoViewIfNeeded();
  const box = await row.boundingBox();
  await page.mouse.move(box.x + Math.min(15, box.width / 2), box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(stage.x + stage.width * x, stage.y + stage.height * y, {steps: 8});
  await page.mouse.up();
  await canvasNode.waitFor({state: 'visible'});
}

test('v1.8.2 GM-S5 browser: outbound canvas on-demand exits, traffic flow, and connectivity tests', {timeout: 180000}, async t => {
  const graphState = new Map([
    [ID(0), makeRichGraph()],
    [ID(1), makeSimpleGraph('Beta')],
  ]);
  let trafficResp = {
    state: 'ok',
    updated_at: NOW,
    interval_ms: 2000,
    edges: [
      {from: 'Streaming', to: 'Auto-HK', up_bps: 200_000, down_bps: 800_000}, // 1 MB/s -> L=0.5, 2.2s, 0.675
      {from: 'Auto-HK', to: 'hk-hy2', up_bps: 0, down_bps: 1_500_000_000},    // >1 GB/s -> L=1.0, 0.4s, 1.0
      {from: 'Proxy', to: 'jp-vless', up_bps: 300, down_bps: 400},           // 700 B/s (<1 KB/s) -> idle
    ],
  };
  const trafficCalls = [];
  const delayPosts = [];
  const jobs = new Map();
  let jobCounter = 1;
  let delayPostMode = {kind: 'ok'};
  let delayPollQueue = [];
  const delayPolls = new Map();
  let delayReqCounter = 1;

  const server = await start({
    n: 2,
    handle({req, res, url, body, json}) {
      if (url.pathname === '/skin.css') { res.writeHead(200, {'Content-Type': 'text/css'}); res.end(''); return true; }
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/clock') { json({cities: []}); return true; }
      const gMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-graph$/.exec(url.pathname);
      if (gMatch) {
        json(graphState.get(gMatch[1]) || makeSimpleGraph('Other'));
        return true;
      }
      const swMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbounds\/switch$/.exec(url.pathname);
      if (swMatch && req.method === 'POST') {
        const g = graphState.get(swMatch[1]);
        const node = g?.graph?.nodes?.find(n => n.name === body.selector);
        if (node) node.current = body.choice;
        const jobId = `job-${jobCounter++}`;
        jobs.set(jobId, {operation_status: 'success', result: {success: true, measurement: {selector_switch: {current: body.choice}}}});
        json({job_id: jobId}, 202);
        return true;
      }
      const jobMatch = /^\/api\/v1\/web\/jobs\/(.+)$/.exec(url.pathname);
      if (jobMatch) { json(jobs.get(jobMatch[1]) || {operation_status: 'failed'}); return true; }

      const tMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-traffic$/.exec(url.pathname);
      if (tMatch) {
        trafficCalls.push({id: tMatch[1], at: Date.now()});
        json(trafficResp);
        return true;
      }
      const dPostMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-delay$/.exec(url.pathname);
      if (dPostMatch && req.method === 'POST') {
        delayPosts.push({id: dPostMatch[1], names: body.names});
        if (delayPostMode.kind === 'error') {
          json({error: {code: delayPostMode.code}}, delayPostMode.status || 400);
          return true;
        }
        const rid = `dreq-${delayReqCounter++}`;
        delayPolls.set(rid, [...delayPollQueue]);
        json({request_id: rid}, 202);
        return true;
      }
      const dPollMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-delay\/(.+)$/.exec(url.pathname);
      if (dPollMatch && req.method === 'GET') {
        const q = delayPolls.get(dPollMatch[2]) || [];
        const next = q.length > 1 ? q.shift() : q[0] || {state: 'done', results: []};
        json(next);
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());
  server.state.items[0].name = 'Tokyo-Node';
  server.state.items[0].version = 'v1.8.2';
  server.state.items[1].name = 'Osaka-Node';
  server.state.items[1].version = 'v1.8.2';

  const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => new URL(route.request().url()).origin === server.base ? route.continue() : route.abort());
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));
  await page.addInitScript(() => localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1'));

  await page.goto(`${server.base}/#outbounds/${ID(0)}`, {waitUntil: 'domcontentloaded'});
  await page.locator('#outbound-canvas-page .ob-node[data-node-name="Streaming"]').waitFor({state: 'visible'});

  // --- A. Traffic flow levels + hover tooltip ---
  await page.waitForFunction(() => document.querySelector('.ob-edge-flow[data-from="Streaming"][data-to="Auto-HK"]')?.dataset.flowState === 'flowing');
  const flowMetrics = await page.evaluate(() => {
    const read = (from, to) => {
      const el = document.querySelector(`.ob-edge-flow[data-from="${from}"][data-to="${to}"]`);
      return {
        state: el?.dataset.flowState,
        level: Number(el?.dataset.flowLevel),
        duration: Number(el?.dataset.flowDuration),
        opacity: Number(el?.dataset.flowOpacity),
        display: el?.style.display,
      };
    };
    return {
      mid: read('Streaming', 'Auto-HK'),
      max: read('Auto-HK', 'hk-hy2'),
      idle: read('Proxy', 'jp-vless'),
    };
  });
  assert.equal(flowMetrics.mid.state, 'flowing');
  assert.ok(Math.abs(flowMetrics.mid.level - 0.5) < 0.01);
  assert.ok(Math.abs(flowMetrics.mid.duration - 2.2) < 0.02);
  assert.ok(Math.abs(flowMetrics.mid.opacity - 0.675) < 0.01);
  assert.equal(flowMetrics.max.state, 'flowing');
  assert.equal(flowMetrics.max.level, 1);
  assert.ok(Math.abs(flowMetrics.max.duration - 0.4) < 0.02);
  assert.equal(flowMetrics.max.opacity, 1);
  assert.equal(flowMetrics.idle.state, 'idle');
  assert.equal(flowMetrics.idle.display, 'none');

  // Hover on Streaming -> Auto-HK edge hit path
  const hitMid = await page.evaluate(() => {
    const p = document.querySelector('.ob-edge-hit[data-from="Streaming"][data-to="Auto-HK"]');
    const pt = p.getPointAtLength(p.getTotalLength() / 2);
    const svgRect = document.querySelector('.ob-edges').getBoundingClientRect();
    return {x: svgRect.left + pt.x, y: svgRect.top + pt.y};
  });
  await page.mouse.move(hitMid.x, hitMid.y);
  await page.locator('.ob-edge-tip').waitFor({state: 'visible'});
  assert.equal(await page.locator('.ob-edge-tip').textContent(), '↑ 200.0 KB/s ↓ 800.0 KB/s');
  await page.mouse.move(10, 10);

  // Stale state freezes flow while preserving opacity
  trafficResp = {...trafficResp, state: 'stale'};
  await page.waitForFunction(() => document.querySelector('.ob-edge-flow[data-from="Streaming"][data-to="Auto-HK"]')?.dataset.flowState === 'stale');
  const staleCheck = await page.evaluate(() => {
    const el = document.querySelector('.ob-edge-flow[data-from="Streaming"][data-to="Auto-HK"]');
    return {hasStale: el.classList.contains('is-stale'), opacity: Number(el.dataset.flowOpacity), display: el.style.display};
  });
  assert.equal(staleCheck.hasStale, true);
  assert.ok(Math.abs(staleCheck.opacity - 0.675) < 0.01);
  assert.notEqual(staleCheck.display, 'none');

  // Unsupported state hides flow and shows toolbar note
  trafficResp = {state: 'unsupported', updated_at: NOW, interval_ms: 2000, edges: []};
  await page.waitForFunction(() => !document.querySelector('.ob-traffic-note').hidden);
  assert.equal(await page.locator('.ob-traffic-note').textContent(), '流量：需升级 Agent');
  assert.equal(await page.locator('.ob-edge-flow[data-flow-state="flowing"]').count(), 0);
  // Restore ok state
  trafficResp = {
    state: 'ok', updated_at: NOW, interval_ms: 2000,
    edges: [{from: 'Streaming', to: 'Auto-HK', up_bps: 12000, down_bps: 840000}],
  };
  await page.waitForFunction(() => document.querySelector('.ob-traffic-note').hidden);

  // --- B. On-demand final exits + position memory + reset layout ---
  assert.equal(await page.locator('.ob-node[data-node-name="Backup-Sub"]').count(), 0);
  assert.equal(await page.locator('.ob-node[data-node-name="sg-only"]').count(), 0);

  // Drag Backup-Sub out from Streaming's sub-group drawer to a custom drop spot
  await page.locator('.ob-drawer-toggle[data-drawer-group="Streaming"]').click();
  const subItem = await page.locator('.ob-sub-item[data-sub-group="Streaming"][data-sub-choice="Backup-Sub"]').boundingBox();
  const stageBox = await page.locator('.ob-stage').boundingBox();
  await page.mouse.move(subItem.x + 30, subItem.y + 10);
  await page.mouse.down();
  await page.mouse.move(stageBox.x + 330, stageBox.y + 260, {steps: 8});
  await page.mouse.up();
  await page.locator('.ob-node[data-node-name="sg-only"]').waitFor({state: 'visible'});

  // sg-only should be placed to the right of Backup-Sub with gap
  const firstPlace = await page.evaluate(() => {
    const b = document.querySelector('.ob-node[data-node-name="Backup-Sub"]');
    const s = document.querySelector('.ob-node[data-node-name="sg-only"]');
    return {
      bLeft: parseFloat(b.style.left), bTop: parseFloat(b.style.top), bW: b.offsetWidth,
      sLeft: parseFloat(s.style.left), sTop: parseFloat(s.style.top),
    };
  });
  assert.ok(firstPlace.sLeft >= firstPlace.bLeft + firstPlace.bW + 40, `sg-only should appear right of Backup-Sub: ${JSON.stringify(firstPlace)}`);

  // Drag sg-only to a custom position, then collapse Backup-Sub, then bring Backup-Sub back -> sg-only remembers position!
  const sgHead = await page.locator('.ob-node[data-node-name="sg-only"] .ob-node-head').boundingBox();
  await page.mouse.move(sgHead.x + 30, sgHead.y + 16);
  await page.mouse.down();
  await page.mouse.move(sgHead.x + 110, sgHead.y + 80, {steps: 8});
  await page.mouse.up();
  const rememberedPos = await page.evaluate(() => {
    const s = document.querySelector('.ob-node[data-node-name="sg-only"]');
    return {left: parseFloat(s.style.left), top: parseFloat(s.style.top)};
  });
  assert.ok(rememberedPos.left >= firstPlace.sLeft + 50, `expected sg-only to move right: ${JSON.stringify(firstPlace)} -> ${JSON.stringify(rememberedPos)}`);

  // Switch Streaming -> direct via wire drag -> Backup-Sub & sg-only collapse
  await pullCanvasExit(page, 'direct');
  const outPort = await page.locator('.ob-out-port[data-out-port-group="Streaming"]').boundingBox();
  const directBox = await page.locator('.ob-node[data-node-name="direct"]').boundingBox();
  await page.mouse.move(outPort.x + outPort.width / 2, outPort.y + outPort.height / 2);
  await page.mouse.down();
  await page.mouse.move(directBox.x + 40, directBox.y + 20, {steps: 6});
  await page.mouse.up();
  await page.waitForFunction(() => document.querySelectorAll('.ob-node[data-node-name="sg-only"]').length === 0);

  // Drag Backup-Sub back out to a DIFFERENT spot -> sg-only returns to rememberedPos!
  const subItem2 = await page.locator('.ob-sub-item[data-sub-group="Streaming"][data-sub-choice="Backup-Sub"]').boundingBox();
  await page.mouse.move(subItem2.x + 30, subItem2.y + 10);
  await page.mouse.down();
  await page.mouse.move(stageBox.x + 360, stageBox.y + 180, {steps: 8});
  await page.mouse.up();
  await page.locator('.ob-node[data-node-name="sg-only"]').waitFor({state: 'visible'});
  const reappearedPos = await page.evaluate(() => {
    const s = document.querySelector('.ob-node[data-node-name="sg-only"]');
    return {left: parseFloat(s.style.left), top: parseFloat(s.style.top)};
  });
  assert.deepEqual(reappearedPos, rememberedPos, 'sg-only must return to its remembered position on reappear');

  // Reset layout clears storage and resets positions
  const layoutKey = `probe.outboundCanvas.layout.${ID(0)}`;
  assert.ok(await page.evaluate(k => localStorage.getItem(k), layoutKey));
  await page.locator('#outbound-canvas-page button', {hasText: '重置布局'}).click();
  assert.equal(await page.evaluate(k => localStorage.getItem(k), layoutKey), null);

  // --- C. Connectivity testing: single node, test all, all error codes ---
  // 1. Single node test (group node Streaming): pending -> done (182 ms)
  delayPostMode = {kind: 'ok'};
  delayPollQueue = [
    {state: 'pending'},
    {state: 'done', results: [{name: 'Streaming', delay_ms: 182, error: null}]},
  ];
  await page.locator('.ob-node[data-node-name="Streaming"] .ob-test-btn').click();
  await page.waitForFunction(() => document.querySelector('.ob-node[data-node-name="Streaming"] .ob-node-delay')?.textContent === '测试中…');
  await page.waitForFunction(() => document.querySelector('.ob-node[data-node-name="Streaming"] .ob-node-delay')?.textContent === '182 ms');
  assert.deepEqual(delayPosts.at(-1).names, ['Streaming']);

  // 2. Test every drawer exit: mix of ok + timeout + failed
  delayPollQueue = [
    {
      state: 'done',
      results: [
        {name: 'jp-vless', delay_ms: 64, error: null},
        {name: 'us-vless', delay_ms: null, error: 'timeout'},
        {name: 'sg-only', delay_ms: null, error: 'failed'},
        {name: 'direct', delay_ms: 12, error: null},
      ],
    },
  ];
  await page.locator('#outbound-canvas-page [data-ob-test-all]').click();
  await page.waitForFunction(() => document.querySelector('.ob-exit-row[data-exit-name="us-vless"] .ob-exit-delay')?.textContent === '不通');
  assert.equal(await page.locator('.ob-node[data-node-name="jp-vless"] .ob-node-delay').textContent(), '64 ms');
  assert.equal(await page.locator('.ob-node[data-node-name="sg-only"] .ob-node-delay').textContent(), '不通');
  assert.equal(await page.locator('.ob-exit-row[data-exit-name="us-vless"]').getAttribute('data-delay-state'), 'error');
  assert.equal(await page.locator('.ob-exit-row[data-exit-name="jp-vless"] .ob-exit-delay').textContent(), '64 ms');
  // Previous Streaming result stays intact
  assert.equal(await page.locator('.ob-node[data-node-name="Streaming"] .ob-node-delay').textContent(), '182 ms');

  // 3. Batch failed (with error_code: timeout) -> marks tested node(s) as 测试失败
  delayPollQueue = [{state: 'failed', error_code: 'timeout'}];
  await pullCanvasExit(page, 'direct');
  await page.locator('.ob-node[data-node-name="direct"] .ob-test-btn').click();
  await page.waitForFunction(() => document.querySelector('.ob-node[data-node-name="direct"] .ob-node-delay')?.textContent === '测试失败');

  // 4. Error codes: delay_running, offline, clash_unavailable, unsupported
  for (const [code, status, expected] of [
    ['delay_running', 409, '正在测试，请稍候'],
    ['offline', 503, '机器离线'],
    ['clash_unavailable', 503, 'Clash API 不可用'],
  ]) {
    delayPostMode = {kind: 'error', code, status};
    await page.locator('.ob-node[data-node-name="Proxy"] .ob-test-btn').click();
    await page.waitForFunction(msg => document.querySelector('.ob-toast')?.textContent.includes(msg), expected);
  }
  delayPostMode = {kind: 'error', code: 'unsupported', status: 400};
  await page.locator('.ob-node[data-node-name="Proxy"] .ob-test-btn').click();
  await page.waitForFunction(() => document.querySelector('#outbound-canvas-page [data-ob-test-all]').disabled === true);
  assert.equal(await page.locator('#outbound-canvas-page [data-ob-test-all]').getAttribute('title'), '需升级 Agent');
  const allBtnsDisabled = await page.locator('#outbound-canvas-page .ob-test-btn').evaluateAll(btns =>
    btns.every(b => b.disabled && b.title === '需升级 Agent')
  );
  assert.equal(allBtnsDisabled, true, 'unsupported must disable all per-node test buttons with title 需升级 Agent');

  // --- D. Leaving canvas stops traffic polling ---
  await page.locator('#dashboard-devices > summary').click();
  await page.waitForFunction(() => location.hash === '' || location.hash === '#devices');
  const callsAfterLeave = trafficCalls.length;
  await page.waitForTimeout(2600);
  assert.equal(trafficCalls.length, callsAfterLeave, 'traffic polling must stop after leaving canvas');

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});


test('v1.8.2 GM-S5 browser: test all 70 drawer exits in pull order and pause or discard outstanding delay requests', {timeout: 30000}, async t => {
  const groups = Array.from({length: 7}, (_, group) => {
    const choices = Array.from({length: 10}, (_, index) => `exit-${group}-${index}`);
    return {name: `group-${group}`, type: 'selector', current: choices[0], choices};
  });
  const graph = makeRichGraph();
  graph.graph.nodes = [...groups, ...groups.flatMap(group => group.choices.map(name => ({name, type: 'vless'})))];
  const requests = [];
  const polls = [];
  const timeline = [];
  let releaseFirstPoll, releaseLatePost;
  const server = await start({
    n: 2,
    handle({req, res, url, body, json}) {
      if (url.pathname === '/skin.css') { res.writeHead(200, {'Content-Type':'text/css'}); res.end(''); return true; }
      if (url.pathname.endsWith('/clock')) { json({cities: []}); return true; }
      if (url.pathname.endsWith('/outbound-graph')) { json(graph); return true; }
      if (url.pathname.endsWith('/outbound-traffic')) { json({state: 'ok', edges: []}); return true; }
      if (req.method === 'POST' && url.pathname.endsWith('/outbound-delay')) {
        const id = 'batch-' + (requests.length + 1);
        requests.push({id, path: url.pathname, names: body.names});
        timeline.push('post:' + id);
        const accepted = () => { if (!res.destroyed) json({request_id: id}, 202); };
        if (requests.length === 3) releaseLatePost = accepted;
        else accepted();
        return true;
      }
      const id = url.pathname.match(/\/outbound-delay\/(batch-\d+)$/)?.[1];
      if (id) {
        const names = requests.find(entry => entry.id === id).names;
        polls.push(id);
        if (id === 'batch-1' && polls.length === 1) {
          releaseFirstPoll = () => { if (!res.destroyed) json({state: 'pending'}); };
        } else {
          timeline.push('done:' + id);
          json({state: 'done', results: names.map(name => ({name, delay_ms: 25, error: null}))});
        }
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());
  const context = await browser.newContext({viewport: {width: 1440, height: 920}});
  t.after(() => context.close());
  await context.route('**/*', route => new URL(route.request().url()).origin === server.base ? route.continue() : route.abort());
  await context.addInitScript(() => {
    localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
    window.showTestTab = visible => {
      Object.defineProperty(document, 'hidden', {configurable: true, value: !visible});
      document.dispatchEvent(new Event('visibilitychange'));
    };
    window.abortedDelayRequests = [];
    const fetch = window.fetch.bind(window);
    window.fetch = (url, options) => {
      if (String(url).includes('/outbound-delay')) {
        options.signal.addEventListener('abort', () => window.abortedDelayRequests.push(String(url)), {once: true});
      }
      return fetch(url, options);
    };
  });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const canvasURL = id => `${server.base}/#outbounds/${id}`;
  await page.goto(canvasURL(ID(0)));
  await page.waitForFunction(() => document.querySelectorAll('.ob-exit-row').length === 70);
  const pullOrder = groups.flatMap(group => group.choices);
  assert.equal(await page.locator('.ob-node[data-node-type="vless"]').count(), 7);
  assert.deepEqual(await page.locator('.ob-exit-row').evaluateAll(rows => rows.map(row => row.dataset.exitName)), pullOrder);
  await page.locator('.ob-exit-sort').selectOption('name');
  await page.locator('.ob-exit-search').fill('exit-6');
  assert.equal(await page.locator('.ob-exit-row').count(), 10);
  assert.equal(await page.locator('[data-ob-test-all]').getAttribute('title'), '测试抽屉里的全部出口');

  const firstRequest = page.waitForRequest(req => req.url().endsWith('/outbound-delay/batch-1'));
  await page.locator('[data-ob-test-all]').click();
  await firstRequest;
  await page.locator('.ob-exit-search').clear();
  await page.waitForFunction(() => document.querySelectorAll('.ob-exit-row[data-delay-state="testing"]').length === 64);
  // Wait until the HTTP fixture holds the status request, then cancel it by hiding.
  for (let n = 0; !releaseFirstPoll && n < 40; n++) await page.waitForTimeout(25);
  assert.equal(typeof releaseFirstPoll, 'function');
  await page.evaluate(() => showTestTab(false));
  await page.waitForFunction(() => abortedDelayRequests.some(url => url.endsWith('/batch-1')));
  const beforeHidden = polls.length;
  releaseFirstPoll();
  await page.waitForTimeout(2200);
  assert.equal(polls.length, beforeHidden, 'hidden tab issues zero status GETs');
  assert.equal(requests.length, 1, 'hidden tab may not start the next batch');
  await page.evaluate(() => showTestTab(true));
  await page.waitForFunction(() => document.querySelectorAll('.ob-exit-row[data-delay-state="ok"]').length === 70);
  assert.equal(await page.locator('.ob-node-delay[data-delay-state="ok"]').count(), 7);
  assert.deepEqual(requests.map(entry => entry.names.length), [64,6]);
  assert.deepEqual(requests.flatMap(entry => entry.names), pullOrder);
  assert.deepEqual(polls, ['batch-1','batch-1','batch-2']);
  assert.deepEqual(timeline, ['post:batch-1','done:batch-1','post:batch-2','done:batch-2']);

  const priorPostAborts = await page.evaluate(() => abortedDelayRequests.filter(url => url.endsWith('/outbound-delay')).length);
  const lateRequest = page.waitForRequest(req => req.method() === 'POST' && req.url().endsWith('/outbound-delay'));
  await page.locator('.ob-node[data-node-name="group-0"] .ob-test-btn').click();
  await lateRequest;
  for (let n = 0; !releaseLatePost && n < 40; n++) await page.waitForTimeout(25);
  assert.equal(typeof releaseLatePost, 'function');
  await page.evaluate(id => { location.hash = '#outbounds/' + id; }, ID(1));
  await page.waitForFunction(id => location.hash === '#outbounds/' + id, ID(1));
  await page.waitForFunction(previous => abortedDelayRequests.filter(url => url.endsWith('/outbound-delay')).length === previous + 1, priorPostAborts);
  releaseLatePost();
  await page.evaluate(id => { location.hash = '#outbounds/' + id; }, ID(0));
  await page.waitForTimeout(1200);
  assert.equal(polls.includes('batch-3'), false, 'returning to the old machine must discard its pending POST');
});

// ---------------------------------------------------------------------------
// 3. Browser test: Outbound Overview page (Item 14)
//    Filter/group parity, status text for offline/stale/unconfigured, lazy load <=4 concurrent,
//    click opens canvas, ZERO outbound-traffic calls
// ---------------------------------------------------------------------------
test('v1.8.2 GM-S5 browser: outbound overview grid, filtering/grouping, lazy concurrency <=4, no traffic calls', {timeout: 180000}, async t => {
  let trafficCalls = 0;
  let inFlight = 0, maxInFlight = 0;
  const graphCalls = [];

  const server = await start({
    n: 8,
    async handle({res, url, json}) {
      if (url.pathname === '/skin.css') { res.writeHead(200, {'Content-Type': 'text/css'}); res.end(''); return true; }
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/clock') { json({cities: []}); return true; }
      if (/\/outbound-traffic$/.test(url.pathname)) { trafficCalls++; json({state: 'ok', edges: []}); return true; }
      const gMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-graph$/.exec(url.pathname);
      if (gMatch) {
        graphCalls.push(gMatch[1]);
        inFlight++;
        if (inFlight > maxInFlight) maxInFlight = inFlight;
        await new Promise(r => setTimeout(r, 80));
        inFlight--;
        json(makeSimpleGraph(gMatch[1].slice(-2)));
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

  const specs = [
    {name: 'Alpha-1', group: ID(100), online: true,  outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Alpha-2', group: ID(100), online: true,  outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Alpha-3', group: ID(100), online: true,  outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Alpha-4', group: ID(100), online: true,  outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Alpha-5', group: ID(100), online: true,  outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Beta-Off', group: ID(101), online: false, outbounds: {configured: true, available: true, status: 'connected', stale: false}},
    {name: 'Beta-Stale', group: ID(101), online: true, outbounds: {configured: true, available: true, status: 'connected', stale: true}},
    {name: 'Gamma-NoAPI', group: null, online: true, outbounds: {configured: false, available: false, status: 'not_detected', stale: false}},
  ];
  for (let i = 0; i < specs.length; i++) {
    const it = server.state.items[i];
    it.name = specs[i].name;
    it.group_id = specs[i].group;
    it.online = specs[i].online;
    it.disabled_at = null;
    it.version = 'v1.8.2';
    it.outbounds = specs[i].outbounds;
  }

  const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => new URL(route.request().url()).origin === server.base ? route.continue() : route.abort());
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));
  await page.addInitScript(() => localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1'));

  await page.goto(server.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());

  // Click left "出站" header -> opens #outbounds overview page
  await page.locator('#dashboard-outbounds').click();
  await page.waitForFunction(() => location.hash === '#outbounds');
  await page.locator('.ob-overview .ob-ov-card').first().waitFor({state: 'visible'});

  // Wait for thumbnails on the 5 eligible cards
  await page.waitForFunction(() => document.querySelectorAll('.ob-ov-card .ob-ov-svg').length === 5);
  assert.ok(maxInFlight <= 4, `overview max concurrent graph fetches must be <=4, got ${maxInFlight}`);
  assert.equal(trafficCalls, 0, 'overview page must NEVER call outbound-traffic');

  // Verify status texts for offline, stale, and unconfigured cards
  assert.equal(await page.locator(`.ob-ov-card[data-ob-card-agent="${ID(5)}"] .ob-ov-status`).textContent(), '离线');
  assert.equal(await page.locator(`.ob-ov-card[data-ob-card-agent="${ID(6)}"] .ob-ov-status`).textContent(), '数据已过期');
  assert.equal(await page.locator(`.ob-ov-card[data-ob-card-agent="${ID(7)}"] .ob-ov-status`).textContent(), '未配置 Clash API');
  // No flow paths in thumbnails
  assert.equal(await page.locator('.ob-ov-svg .ob-edge-flow').count(), 0);

  // 「按分组」 in the outbounds drawer (v1.8.3) -> stays on #outbounds and groups cards with headers!
  await page.locator('#dashboard-outbounds-scope').selectOption('groups');
  await page.waitForFunction(() => document.querySelectorAll('.ob-ov-group .dashboard-group-header').length === 3);
  assert.equal(new URL(page.url()).hash, '#outbounds');
  assert.deepEqual(
    await page.locator('.ob-ov-group .dashboard-group-header span').allTextContents(),
    ['常用 · 5 台', '备用 · 2 台', '未分组 · 1 台']
  );

  // Single group 「备用」
  await page.locator('#dashboard-outbounds-scope').selectOption(ID(101));
  await page.waitForFunction(() => document.querySelectorAll('.ob-ov-card').length === 2);
  assert.equal(new URL(page.url()).hash, '#outbounds');

  // Back to all -> wait & verify still 0 traffic calls -> click Alpha-1 card -> opens canvas!
  await page.locator('#dashboard-outbounds-scope').selectOption('all');
  await page.waitForFunction(() => document.querySelectorAll('.ob-ov-card').length === 8);
  assert.equal(trafficCalls, 0, 'overview must still have 0 traffic calls before opening canvas');

  await page.locator(`.ob-ov-card[data-ob-card-agent="${ID(0)}"]`).click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, ID(0));
  await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});

// ---------------------------------------------------------------------------
// 4. Browser test: Left-panel Clock & Weather + Collapsible Overview + Settings -> Clock
// ---------------------------------------------------------------------------
test('v1.8.2 GM-S5 browser: clock widget, collapsible overview, and Settings -> Clock', {timeout: 180000}, async t => {
  let clockCities = [];
  const clockPuts = [];
  let searchMode = 'ok';
  let rateLimitCalls = 0;

  const catalogCities = [
    {name: '东京', admin1: '东京都', country: '日本', latitude: 35.69, longitude: 139.69, timezone: 'Asia/Tokyo'},
    {name: '上海', admin1: '上海市', country: '中国', latitude: 31.23, longitude: 121.47, timezone: 'Asia/Shanghai'},
    {name: '伦敦', admin1: '英格兰', country: '英国', latitude: 51.51, longitude: -0.13, timezone: 'Europe/London'},
    {name: '纽约', admin1: '纽约州', country: '美国', latitude: 40.71, longitude: -74.01, timezone: 'America/New_York'},
    {name: '悉尼', admin1: '新南威尔士', country: '澳大利亚', latitude: -33.87, longitude: 151.21, timezone: 'Australia/Sydney'},
    {name: '新加坡', admin1: '', country: '新加坡', latitude: 1.35, longitude: 103.82, timezone: 'Asia/Singapore'},
    {name: '巴黎', admin1: '法兰西岛', country: '法国', latitude: 48.85, longitude: 2.35, timezone: 'Europe/Paris'},
  ];

  const weatherByName = {
    '东京': {temperature_c: 8.4, weather_code: 3, updated_at: NOW},
    '上海': null, // explicitly test weather: null -> only time shown
    '伦敦': {temperature_c: 4.9, weather_code: 61, updated_at: NOW},
    '纽约': {temperature_c: -1.2, weather_code: 73, updated_at: NOW},
    '悉尼': {temperature_c: 24.6, weather_code: 0, updated_at: NOW},
    '新加坡': {temperature_c: 30.1, weather_code: 95, updated_at: NOW},
  };

  const server = await start({
    n: 4,
    handle({req, res, url, body, json}) {
      if (url.pathname === '/skin.css') { res.writeHead(200, {'Content-Type': 'text/css'}); res.end(''); return true; }
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/clock' && req.method === 'GET') {
        json({cities: clockCities});
        return true;
      }
      if (url.pathname === '/api/v1/web/clock' && req.method === 'PUT') {
        clockPuts.push(body.cities);
        clockCities = (body.cities || []).map(c => ({
          ...c,
          weather: Object.hasOwn(weatherByName, c.name) ? weatherByName[c.name] : {temperature_c: 15, weather_code: 2, updated_at: NOW},
        }));
        json({cities: clockCities});
        return true;
      }
      if (url.pathname === '/api/v1/web/clock/search' && req.method === 'GET') {
        const q = url.searchParams.get('q') || '';
        if (searchMode === 'search_failed') {
          json({error: {code: 'search_failed'}}, 502);
          return true;
        }
        if (searchMode === 'rate_limited_once') {
          rateLimitCalls++;
          if (rateLimitCalls === 1) { json({error: {code: 'rate_limited'}}, 429); return true; }
        }
        const results = catalogCities.filter(c => q === 'city' || c.name.includes(q) || c.country.includes(q));
        json({results});
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

  const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => new URL(route.request().url()).origin === server.base ? route.continue() : route.abort());
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));

  await page.goto(server.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());

  // 1. Empty cities -> entire clock block is hidden
  assert.equal(await page.locator('#panel-clock').isHidden(), true, 'clock block must be hidden when no cities');

  // 2. Settings drawer order: 时钟 is right before 外观
  const settingsOrder = await page.locator('#dashboard-settings [data-settings]').evaluateAll(els => els.map(e => e.dataset.settings));
  assert.equal(settingsOrder.indexOf('clock') + 1, settingsOrder.indexOf('appearance'), '时钟 must be right before 外观');

  // 3. Overview collapse -> single line with attention colors + clickable filters + persisted in localStorage
  await page.locator('#overview-collapse').click();
  await page.locator('#overview-compact').waitFor({state: 'visible'});
  assert.equal(await page.evaluate(() => localStorage.getItem('probe.panelOverview.collapsed')), '1');
  const compactText = (await page.locator('#overview-compact .overview-compact-line').textContent()).replace(/\s+/g, ' ').trim();
  assert.match(compactText, /^在线 \d+\/\d+ · 需要关注 2 · 7 天内续费 2$/);
  assert.equal(await page.locator('#overview-compact-health-num').evaluate(e => e.classList.contains('is-attention')), true);
  assert.equal(await page.locator('#overview-compact-renewal-num').evaluate(e => e.classList.contains('is-attention')), true);
  // Click 需要关注 in compact overview -> applies quick filter just like expanded!
  await page.locator('#overview-compact-health').click();
  await page.waitForFunction(() => document.getElementById('overview-compact-health').getAttribute('aria-pressed') === 'true');
  assert.equal(await page.locator('#overview-health').getAttribute('aria-pressed'), 'true');
  // Toggle off & expand back
  await page.locator('#overview-compact-health').click();
  await page.waitForFunction(() => document.getElementById('overview-compact-health').getAttribute('aria-pressed') === 'false');
  await page.locator('#overview-expand').click();
  await page.locator('#overview-expanded').waitFor({state: 'visible'});
  assert.equal(await page.evaluate(() => localStorage.getItem('probe.panelOverview.collapsed')), '0');

  // 4. Open Settings -> 时钟
  await page.locator('#dashboard-settings summary').click();
  await page.locator('[data-settings="clock"]').click();
  await page.locator('#clock').waitFor({state: 'visible'});

  // Test search_failed message
  searchMode = 'search_failed';
  await page.locator('#clock-search').fill('东京');
  await page.waitForFunction(() => document.getElementById('clock-search-status').textContent === '搜索失败，稍后再试');

  // Test rate_limited auto-retry once
  searchMode = 'rate_limited_once';
  rateLimitCalls = 0;
  await page.locator('#clock-search').fill('city');
  await page.locator('.clock-search-item').first().waitFor({state: 'visible'});
  assert.equal(rateLimitCalls, 2, 'rate_limited must auto-retry once');

  // Verify result row format "名称 · 一级行政区 · 国家"
  assert.equal(await page.locator('.clock-search-item').first().textContent(), '东京 · 东京都 · 日本');

  // Add 6 cities one by one -> each click immediately PUTs
  searchMode = 'ok';
  for (let i = 0; i < 6; i++) {
    const putsBefore = clockPuts.length;
    await page.locator(`.clock-search-item[data-clock-search-idx="${i}"]`).click();
    await page.waitForFunction(n => document.getElementById('clock-count').textContent === `${n} / 6`, i + 1);
    assert.equal(clockPuts.length, putsBefore + 1, `adding city #${i + 1} must trigger immediate PUT`);
  }

  // At 6 cities: all search items are disabled (grayed out) with hover title "最多 6 个"
  const fullState = await page.locator('.clock-search-item').evaluateAll(btns =>
    btns.every(b => b.disabled && b.title === '最多 6 个')
  );
  assert.equal(fullState, true, 'at 6 cities, all search results must be disabled with title 最多 6 个');

  // Reorder: move 上海 (index 1) UP to index 0 -> immediate PUT
  const putsBeforeMove = clockPuts.length;
  await page.locator('.clock-selected-row[data-clock-idx="1"] [data-clock-move="up"]').click();
  await page.waitForFunction(() => document.querySelector('.clock-selected-row[data-clock-idx="0"] .clock-selected-name')?.textContent === '上海');
  assert.equal(clockPuts.length, putsBeforeMove + 1);
  assert.equal(clockPuts.at(-1)[0].name, '上海');

  // Move 上海 back DOWN to index 1 -> immediate PUT
  await page.locator('.clock-selected-row[data-clock-idx="0"] [data-clock-move="down"]').click();
  await page.waitForFunction(() => document.querySelector('.clock-selected-row[data-clock-idx="0"] .clock-selected-name')?.textContent === '东京');

  // Delete 6th city (新加坡, index 5) -> immediate PUT, search results re-enabled!
  const putsBeforeDel = clockPuts.length;
  await page.locator('.clock-selected-row[data-clock-idx="5"] [data-clock-remove]').click();
  await page.waitForFunction(() => document.getElementById('clock-count').textContent === '5 / 6' && !document.querySelector('.clock-search-item')?.disabled);
  assert.equal(clockPuts.length, putsBeforeDel + 1);
  assert.equal(await page.locator('.clock-search-item').first().isDisabled(), false);

  // 5. Left panel Clock widget reflects cities immediately!
  await page.locator('#panel-clock').waitFor({state: 'visible'});
  assert.equal(await page.locator('#clock-list .clock-row').count(), 5);
  // 东京 has weather (8°C, 阴, SVG icon)
  const tokyoRow = page.locator('#clock-list .clock-row[data-city-name="东京"]');
  assert.match(await tokyoRow.locator('.clock-time').textContent(), /^\d{2}:\d{2}:\d{2}$/);
  assert.equal(await tokyoRow.locator('.clock-temp').textContent(), '8°C');
  assert.equal(await tokyoRow.locator('.clock-weather-text').textContent(), '阴');
  assert.equal(await tokyoRow.locator('svg.clock-weather-icon').getAttribute('data-weather-icon'), 'cloudy');
  // 上海 has weather: null -> ONLY city name + time, NO weather element
  const shanghaiRow = page.locator('#clock-list .clock-row[data-city-name="上海"]');
  assert.match(await shanghaiRow.locator('.clock-time').textContent(), /^\d{2}:\d{2}:\d{2}$/);
  assert.equal(await shanghaiRow.locator('.clock-weather').count(), 0, 'weather:null city must show only time');

  // Collapse clock -> only first city (东京) shown, saved independently in localStorage
  await page.locator('#clock-toggle').click();
  assert.equal(await page.locator('#clock-list .clock-row').count(), 1);
  assert.equal(await page.locator('#clock-list .clock-row').first().getAttribute('data-city-name'), '东京');
  assert.equal(await page.evaluate(() => localStorage.getItem('probe.panelClock.collapsed')), '1');
  assert.equal(await page.evaluate(() => localStorage.getItem('probe.panelOverview.collapsed')), '0');

  // Reload preserves clock collapsed state!
  await page.reload({waitUntil: 'domcontentloaded'});
  await page.locator('#panel-clock .clock-row').first().waitFor({state: 'visible'});
  assert.equal(await page.locator('#clock-list .clock-row').count(), 1);
  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});

// ---------------------------------------------------------------------------
// 5. Visual capture suite (Light + Dark sets) when V182_GM_S5_SCREENS is set
// ---------------------------------------------------------------------------
test('v1.8.2 GM-S5 screenshots: light & dark verification captures', {skip: !screensDir, timeout: 180000}, async t => {
  const cities = [
    {name: '东京', country: '日本', latitude: 35.69, longitude: 139.69, timezone: 'Asia/Tokyo', weather: {temperature_c: 8.4, weather_code: 3, updated_at: NOW}},
    {name: '伦敦', country: '英国', latitude: 51.51, longitude: -0.13, timezone: 'Europe/London', weather: {temperature_c: 5.1, weather_code: 61, updated_at: NOW}},
    {name: '纽约', country: '美国', latitude: 40.71, longitude: -74.01, timezone: 'America/New_York', weather: {temperature_c: -1.4, weather_code: 73, updated_at: NOW}},
    {name: '上海', country: '中国', latitude: 31.23, longitude: 121.47, timezone: 'Asia/Shanghai', weather: null},
  ];
  const searchResults = [
    {name: '新加坡', admin1: '中区', country: '新加坡', latitude: 1.35, longitude: 103.82, timezone: 'Asia/Singapore'},
    {name: '悉尼', admin1: '新南威尔士', country: '澳大利亚', latitude: -33.87, longitude: 151.21, timezone: 'Australia/Sydney'},
  ];

  const server = await start({
    n: 6,
    handle({req, res, url, json}) {
      if (url.pathname === '/skin.css') { res.writeHead(200, {'Content-Type': 'text/css'}); res.end(''); return true; }
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/clock') { json({cities}); return true; }
      if (url.pathname === '/api/v1/web/clock/search') { json({results: searchResults}); return true; }
      if (/\/outbound-traffic$/.test(url.pathname)) {
        json({
          state: 'ok', updated_at: NOW, interval_ms: 2000,
          edges: [
            {from: 'Streaming', to: 'Auto-HK', up_bps: 200_000, down_bps: 1_200_000},
            {from: 'Auto-HK', to: 'hk-hy2', up_bps: 150_000, down_bps: 85_000_000},
            {from: 'Proxy', to: 'jp-vless', up_bps: 42_000, down_bps: 380_000},
          ],
        });
        return true;
      }
      if (/\/outbound-delay$/.test(url.pathname) && req.method === 'POST') {
        json({request_id: 'snap-delay'}, 202);
        return true;
      }
      if (/\/outbound-delay\/snap-delay$/.test(url.pathname)) {
        json({
          state: 'done',
          results: [
            {name: 'hk-hy2', delay_ms: 38, error: null},
            {name: 'hk-ss', delay_ms: null, error: 'timeout'},
            {name: 'jp-vless', delay_ms: 64, error: null},
            {name: 'us-vless', delay_ms: 142, error: null},
            {name: 'direct', delay_ms: 8, error: null},
          ],
        });
        return true;
      }
      const gMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-graph$/.exec(url.pathname);
      if (gMatch) {
        json(gMatch[1] === ID(0) ? makeRichGraph() : makeSimpleGraph(gMatch[1].slice(-2)));
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

  const names = ['Tokyo-Edge-1', 'HK-Core-2', 'SG-Relay-3', 'US-West-4', 'EU-Stale-5', 'LA-NoAPI-6'];
  for (let i = 0; i < 6; i++) {
    const it = server.state.items[i];
    it.name = names[i];
    it.version = 'v1.8.2';
    it.online = i !== 3;
    it.disabled_at = null;
    it.outbounds = i === 5
      ? {configured: false, available: false, status: 'not_detected', stale: false}
      : i === 4
        ? {configured: true, available: true, status: 'connected', stale: true}
        : {configured: true, available: true, status: 'connected', stale: false};
  }

  for (const theme of ['light', 'dark']) {
    const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
    await context.route('**/*', route => new URL(route.request().url()).origin === server.base ? route.continue() : route.abort());
    const page = await context.newPage();
    page.setDefaultTimeout(15000);
    await page.addInitScript(tName => {
      localStorage.setItem('404-probe.theme.v1', tName);
      localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
      localStorage.setItem('probe.panelClock.collapsed', '0');
      localStorage.setItem('probe.panelOverview.collapsed', '0');
    }, theme);

    // 1. Left panel bottom (both expanded, clock collapsed, overview collapsed, both collapsed)
    await page.goto(server.base, {waitUntil: 'domcontentloaded'});
    await page.locator('#panel-clock .clock-row').first().waitFor({state: 'visible'});
    await page.waitForFunction(() => document.getElementById('overview-online').textContent.includes('/'));
    const panelBottom = page.locator('#dashboard-panel .panel-bottom');
    await capture(page, `panel-bottom-both-expanded-${theme}`, panelBottom);

    await page.locator('#clock-toggle').click();
    await capture(page, `panel-bottom-clock-collapsed-${theme}`, panelBottom);

    await page.locator('#overview-collapse').click();
    await capture(page, `panel-bottom-both-collapsed-${theme}`, panelBottom);

    await page.locator('#clock-toggle').click();
    await capture(page, `panel-bottom-overview-collapsed-${theme}`, panelBottom);
    await page.locator('#overview-expand').click();

    // 2. Outbound Overview page (with grouping)
    await page.locator('#dashboard-outbounds').click();
    await page.waitForFunction(() => document.querySelectorAll('.ob-ov-card .ob-ov-svg').length === 3);
    await capture(page, `outbounds-overview-${theme}`);

    // 3. Outbound Canvas with traffic flow + delay test results
    await page.locator(`.ob-ov-card[data-ob-card-agent="${ID(0)}"]`).click();
    await page.waitForFunction(() => document.querySelector('.ob-edge-flow[data-from="Streaming"][data-to="Auto-HK"]')?.dataset.flowState === 'flowing');
    await page.locator('#outbound-canvas-page [data-ob-test-all]').click();
    await page.waitForFunction(() => document.querySelector('.ob-exit-row[data-exit-name="hk-ss"] .ob-exit-delay')?.textContent === '不通');
    await capture(page, `canvas-traffic-delay-${theme}`);

    // 4. Settings -> Clock
    await page.locator('#dashboard-settings summary').click();
    await page.locator('[data-settings="clock"]').click();
    await page.locator('#clock-selected-list .clock-selected-row').first().waitFor({state: 'visible'});
    await page.locator('#clock-search').fill('新');
    await page.locator('.clock-search-item').first().waitFor({state: 'visible'});
    await capture(page, `settings-clock-${theme}`);

    await context.close();
  }
});
