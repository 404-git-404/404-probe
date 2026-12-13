// v1.8.3 GM-S1 browser acceptance suite (synthetic fixtures, production CSP enabled):
// Covers network detail page redesign (A), evening peak heatmap (B), 30d alert records (C),
// card back mini latency chart (D), and production CSP color verification across themes & skins.
// Set V183_GM_S1_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {load} = require('./lib/r07-harness.cjs');

const screensDir = process.env.V183_GM_S1_SCREENS || '';
const STATIC = path.resolve(__dirname, '../web/static');
const EXAMPLE_SKIN = JSON.parse(fs.readFileSync(path.resolve(__dirname, '../internal/server/skin_example.json'), 'utf8'));
const PROD_CSP = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";

const MINUTE = 60000;
const HOUR = 3600000;
const DAY = 24 * HOUR;
const BEIJING = 8 * HOUR;
const NOW = Date.UTC(2026, 11, 13, 4, 37); // 2026-12-13 12:37 Beijing
const THRESHOLD = 200;

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function hash01(n, salt) {
  const x = Math.sin(n * 12.9898 + salt * 78.233) * 43758.5453123;
  return x - Math.floor(x);
}

const FIVE_TARGETS = [
  {slot: 'telecom', region: '', isp: 'Bahamut', host: 'gamer.com.tw', port: 443, base: 68, evRise: 92, spikeP: 0.022, lossBase: 0.015, evDelta: true, highLoss: false},
  {slot: 'unicom', region: '', isp: 'Cloudflare', host: '1.1.1.1', port: 443, base: 28, evRise: 0, spikeP: 0.008, lossBase: 0.004, evDelta: false, highLoss: false},
  {slot: 'mobile', region: '', isp: 'Google', host: 'www.google.com', port: 443, base: 112, evRise: 66, spikeP: 0.018, lossBase: 0.012, evDelta: true, highLoss: false},
  {slot: 'obj-0000000000000004', region: 'AWS', isp: '东京', host: 'ec2.ap-northeast-1.amazonaws.com', port: 443, base: 52, evRise: 48, spikeP: 0.015, lossBase: 0.008, evDelta: true, highLoss: false},
  {slot: 'obj-0000000000000005', region: '', isp: 'HiNet', host: 'dns.hinet.net', port: 443, base: 86, evRise: 118, spikeP: 0.025, lossBase: 0.025, evDelta: true, highLoss: true, ongoingMin: 24},
];

const EIGHT_TARGETS = [
  ...FIVE_TARGETS,
  {slot: 'obj-0000000000000006', region: '香港', isp: 'PCCW', host: 'pccw-hk-core.example.net', port: 443, base: 44, evRise: 30, spikeP: 0.012, lossBase: 0.006, evDelta: true, highLoss: false},
  {slot: 'obj-0000000000000007', region: '新加坡', isp: 'Singtel', host: 'sg-edge-node.example.net', port: 443, base: 74, evRise: 40, spikeP: 0.014, lossBase: 0.009, evDelta: true, highLoss: false},
  {slot: 'obj-0000000000000008', region: '法兰克福', isp: 'Telia', host: 'de-fra-transit.example.net', port: 443, base: 145, evRise: 25, spikeP: 0.012, lossBase: 0.005, evDelta: false, highLoss: false},
];

function makeSlotObj(spec, i) {
  return {
    slot: spec.slot,
    library_id: String(i + 1).padStart(32, '0'),
    kind: 'custom',
    region: spec.region,
    isp: spec.isp,
    host: spec.host,
    port: spec.port,
    slot_enabled: true,
    show_on_card: i < 3,
    ipv4_tcp: true,
    ipv4_icmp: true,
    ipv6_tcp: true,
    ipv6_icmp: true,
  };
}

const GAP_START = NOW - 352 * MINUTE;
const GAP_END = NOW - 326 * MINUTE;
const CHANGE_AT = NOW - 19 * HOUR;

function makePoint(spec, ti, at, stepMs, family, protocol) {
  if (at >= GAP_START && at < GAP_END) {
    return {
      start: at, end: at + stepMs, samples: 0, state: 'gray', reason: 'no_data',
      p50_ms: null, p95_ms: null, mean_ms: null, jitter_ms: null, max_ms: null,
      packet_loss_percent: null, loss_count: 0, loss_attempts: 0,
      error_count: 0, error_attempts: 0, error_percent: null, categories: {}, completeness: 'no_data',
    };
  }
  const famMult = family === 'ipv6' ? 1.07 : 1;
  const protoMult = protocol === 'icmp' ? 0.88 : 1;
  const mins = Math.round(at / MINUTE);
  const h = ((((at + BEIJING) % DAY) + DAY) % DAY) / HOUR;
  const evBell = spec.evDelta ? Math.exp(-Math.pow((h - 21.25) / 1.55, 2)) : 0;
  const wave = Math.sin(mins / 90 + ti * 1.3) * 5 + Math.sin(mins / 29 + ti * 2.1) * 3;
  const r1 = hash01(mins, ti * 17 + 3);
  const r2 = hash01(mins, ti * 29 + 11);
  const r3 = hash01(mins, ti * 43 + 5);
  const spike = r1 > 1 - spec.spikeP * (1 + evBell * 2.2) ? 35 + r2 * (85 + evBell * 95) : 0;

  const p50 = Math.max(10, (spec.base + spec.evRise * evBell + wave + r2 * 7 + spike * 0.65) * famMult * protoMult);
  const jitter = Math.max(1, (2.4 + evBell * 9.5 + Math.abs(wave) * 0.4 + r3 * 2.8) * protoMult);
  const p95 = p50 + jitter * 1.9 + 8 + evBell * 16 + spike * 0.5;
  const mean = p50 * 0.72 + p95 * 0.28;
  const samples = stepMs <= MINUTE ? 60 : stepMs <= 5 * MINUTE ? 100 : 120;

  let lossCount = 0;
  if (spec.highLoss && r3 > 0.68) {
    lossCount = Math.round(samples * (0.24 + r2 * 0.35));
  } else if (r3 > 1 - spec.lossBase * (0.5 + evBell * 3.2)) {
    lossCount = Math.max(1, Math.round(samples * (0.04 + r2 * 0.14)));
  }
  const lossPct = Math.round((lossCount / samples) * 1000) / 10;
  const errCount = protocol === 'tcp' && r2 > 0.985 ? Math.max(1, Math.round(r1 * 2)) : 0;
  const state = lossPct >= 20 || p50 > THRESHOLD * 2 ? 'red' : lossPct > 0 || p50 > THRESHOLD ? 'yellow' : 'green';
  return {
    start: at, end: at + stepMs, samples, state, reason: state === 'green' ? 'normal' : state === 'red' ? 'loss_red' : 'latency_yellow',
    p50_ms: Math.round(p50 * 10) / 10,
    p95_ms: Math.round(p95 * 10) / 10,
    mean_ms: Math.round(mean * 10) / 10,
    jitter_ms: Math.round(jitter * 10) / 10,
    max_ms: Math.round((p95 + 15) * 10) / 10,
    packet_loss_percent: lossPct,
    loss_count: lossCount,
    loss_attempts: samples,
    error_count: errCount,
    error_attempts: protocol === 'tcp' ? samples : 0,
    error_percent: protocol === 'tcp' ? Math.round((errCount / samples) * 1000) / 10 : null,
    categories: lossCount ? {timeout: lossCount} : {},
    completeness: 'complete',
  };
}

function makeAlerts(specs) {
  const list = [];
  // Ongoing alert on HiNet (index 4) in IPv4 TCP
  if (specs[4]) {
    list.push({
      slot: specs[4].slot, family: 'ipv4', protocol: 'tcp', target_id: 'a'.repeat(32),
      start: NOW - 24 * MINUTE, end: null, duration_ms: 24 * MINUTE,
      worst_p95_ms: 486, worst_failure_percent: null, worst_packet_loss_percent: 38.5, reason: 'loss',
    });
  }
  // 75 historical IPv4 alerts (tests 20 -> +50 -> +6 -> hidden)
  for (let i = 0; i < 75; i++) {
    const ti = i % specs.length;
    const endAt = NOW - (i + 2) * 3.2 * HOUR;
    const dur = (6 + (i % 9) * 5) * MINUTE;
    const isLoss = i % 2 === 0;
    list.push({
      slot: specs[ti].slot, family: 'ipv4', protocol: 'tcp', target_id: 'b'.repeat(32),
      start: endAt - dur, end: endAt, duration_ms: dur,
      worst_p95_ms: 240 + (i % 7) * 55,
      worst_failure_percent: null,
      worst_packet_loss_percent: isLoss ? 22 + (i % 5) * 8 : null,
      reason: isLoss ? 'loss' : 'latency',
    });
  }
  // 9 IPv6 alerts (tests family filter isolation)
  for (let i = 0; i < 9; i++) {
    const ti = i % Math.min(3, specs.length);
    const endAt = NOW - (i + 1) * 12 * HOUR;
    const dur = 11 * MINUTE;
    list.push({
      slot: specs[ti].slot, family: 'ipv6', protocol: 'tcp', target_id: 'c'.repeat(32),
      start: endAt - dur, end: endAt, duration_ms: dur,
      worst_p95_ms: 310 + i * 20, worst_failure_percent: null, worst_packet_loss_percent: 25, reason: 'loss',
    });
  }
  // Add chart-visible alert intervals within last 24h for Bahamut and Cloudflare
  if (specs[0]) {
    list.push({
      slot: specs[0].slot, family: 'ipv4', protocol: 'tcp', target_id: 'd'.repeat(32),
      start: NOW - 8.2 * HOUR, end: NOW - 7.6 * HOUR, duration_ms: 36 * MINUTE,
      worst_p95_ms: 412, worst_failure_percent: null, worst_packet_loss_percent: 28, reason: 'loss',
    });
  }
  list.sort((a, b) => b.start - a.start);
  return list;
}

function skinCSSFrom(skin) {
  let css = '';
  for (const [sel, vals] of [[':root:not([data-theme=dark])', skin.light || {}], [':root[data-theme=dark]', skin.dark || {}]]) {
    css += sel + '{';
    for (const [k, v] of Object.entries(vals)) css += `${k}:${v};`;
    css += '}\n';
  }
  return css;
}

function make1DayHistory(target, ti, now) {
  const winStart = Math.floor(now / MINUTE) * MINUTE - 1439 * MINUTE;
  const spec = FIVE_TARGETS[ti] || FIVE_TARGETS[0];
  const points = Array.from({length: 1440}, (_, i) => {
    const start = winStart + i * MINUTE;
    const end = Math.min(start + MINUTE, now);
    const h = ((((start + BEIJING) % DAY) + DAY) % DAY) / HOUR;
    const ev = spec.evDelta ? Math.exp(-Math.pow((h - 21.25) / 1.55, 2)) : 0;
    const wave = Math.sin(i / 28 + ti * 1.6) * 14 + Math.cos(i / 11 + ti) * 6;
    const val = Math.max(14, Math.round((spec.base + spec.evRise * ev * 0.7 + wave) * 4) / 4);
    return {
      start, end, count: 2, valid_rtts: 2, not_executed: 0, sent: 2, received: 2,
      p50_ms: val, p50_5m_ms: val, p95_ms: val + 12,
      completeness: 'complete', execution_coverage: 'unverified',
      config_revision_min: '1', config_revision_max: '1',
      slot_revision_min: target.slot_revision, slot_revision_max: target.slot_revision,
      categories: {success: 2},
    };
  });
  return {
    target, view: '1day', resolution_ms: MINUTE, now, window_start: winStart,
    algorithm: 'weighted-grid-rtt-adjacent-v3', histogram_version: 1, grid_ms: 0.25, percentile_max_error_ms: 0.125,
    groups: [{semantics: 'tcp_connect_timeout_v1', metric: target.protocol === 'tcp' ? 'pure_connect' : 'echo_rtt', points}],
  };
}

async function openHarness(t, {width = 1440, height = 960, theme = 'dark', skinCss = ''} = {}) {
  let activeSkinCss = skinCss;
  const alerts5 = makeAlerts(FIVE_TARGETS);
  const alerts8 = makeAlerts(EIGHT_TARGETS);
  const baseV4 = load('v4-running');
  const cardSlots = FIVE_TARGETS.slice(0, 3).map(makeSlotObj);
  const v4Config = {
    ...baseV4,
    settings_revision: '1',
    config_revision: '1',
    slow_threshold_ms: THRESHOLD,
    slots: cardSlots,
    lanes: cardSlots.flatMap((o, idx) => ['ipv4', 'ipv6'].flatMap(fam => ['tcp', 'icmp'].map(proto => ({
      slot: o.slot, family: fam, protocol: proto, status: 'active', condition: '', slot_revision: '1',
      target_id: ((idx + 1) * 10 + (fam === 'ipv6' ? 2 : 0) + (proto === 'icmp' ? 1 : 0)).toString(16).padStart(32, '0'),
    })))),
  };

  const fixture = await start({
    n: 2,
    handle({req, res, url, json}) {
      // Serve index.html and static files with EXACT production CSP!
      if (req.method === 'GET' && (url.pathname === '/' || url.pathname === '/index.html')) {
        res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': PROD_CSP});
        res.end(fs.readFileSync(path.join(STATIC, 'index.html')));
        return true;
      }
      if (req.method === 'GET' && url.pathname === '/skin.css') {
        res.writeHead(200, {'Content-Type': 'text/css; charset=utf-8', 'Cache-Control': 'no-store'});
        res.end(activeSkinCss);
        return true;
      }
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.3', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') {
        const part = (key, s) => ({key, score: s, weight: 20, effective_weight: 20});
        json({
          computed_at: NOW, server_now: NOW,
          items: {
            [ID(0)]: {network: {score: 86, grade: 'A', parts: [part('availability', 92), part('latency', 84), part('stability', 88), part('evening', 80), part('alerts', 85)]}, overall: {score: 88, grade: 'A', parts: []}},
            [ID(1)]: {network: {score: 94, grade: 'S', parts: [part('availability', 96), part('latency', 92)]}, overall: {score: 93, grade: 'S', parts: []}},
          },
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/upgrade-all') { json({state: 'idle'}); return true; }
      if (url.pathname.endsWith('/clock')) { json({cities: []}); return true; }

      if (url.pathname === '/api/v1/web/network-quality/fleet') {
        const params = url.searchParams;
        const family = params.get('family') || 'ipv4';
        const protocol = params.get('protocol') || 'tcp';
        const win = params.get('window') || '24h';
        const spanMap = {'1h': HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY};
        const st = params.has('start') ? Number(params.get('start')) : NOW - (spanMap[win] || DAY);
        const en = params.has('end') ? Number(params.get('end')) : NOW;
        const agentFilter = params.get('agent_id');
        const list = [0, 1].filter(idx => !agentFilter || ID(idx) === agentFilter).map(idx => {
          const specs = idx === 0 ? FIVE_TARGETS : EIGHT_TARGETS;
          const objects = specs.map(makeSlotObj);
          const machineAlerts = idx === 0 ? alerts5 : alerts8;
          const lines = specs.map((spec, ti) => {
            const p50 = spec.base + (spec.evDelta ? spec.evRise * 0.25 : 0);
            const evP50 = spec.evDelta ? p50 * 1.24 : p50 * 0.98; // Cloudflare has evening < normal -> MUST NOT show amber 晚高峰
            const lossPct = spec.highLoss ? 24.5 : (ti === 0 ? 0.6 : 0.1); // HiNet >= 20% -> red; others < 20% -> normal
            const ongoing = spec.ongoingMin && family === 'ipv4' && protocol === 'tcp'
              ? {slot: spec.slot, family, protocol, start: NOW - spec.ongoingMin * MINUTE, end: null, duration_ms: spec.ongoingMin * MINUTE, reason: 'loss'}
              : null;
            return {
              slot: spec.slot, family, protocol,
              status: ongoing ? 'alert' : 'normal',
              stats: {
                samples: 1400, state: ongoing ? 'red' : 'green',
                p50_ms: p50, p95_ms: p50 + 28, mean_ms: p50 + 8, jitter_ms: 6 + ti * 1.5,
                packet_loss_percent: lossPct,
                loss_count: Math.round(1400 * lossPct / 100), loss_attempts: 1400,
                error_count: protocol === 'tcp' ? (ti === 4 ? 13 : ti) : 0, error_attempts: protocol === 'tcp' ? 1400 : 0,
              },
              evening_p50_ms: evP50,
              latest_p50_ms: p50,
              latest_bucket_at: NOW - MINUTE,
              alert: ongoing,
              spark: [{start: st, p50_ms: p50}, {start: en, p50_ms: p50 + 5}],
            };
          });
          return {
            agent_id: ID(idx), name: idx === 0 ? 'us-lax-8260' : 'jp-nrt-8target',
            server_local: idx === 0, country_code: idx === 0 ? 'US' : 'JP', status: 'online',
            last_seen: NOW, slow_threshold_ms: THRESHOLD,
            alerts_30d: machineAlerts.length, current_alerts: 1,
            objects, lines,
          };
        });
        json({start: st, end: en, now: NOW, machines: list});
        return true;
      }

      const m = url.pathname.match(/^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/network-quality\/(.+)$/);
      if (m) {
        const idx = parseInt(m[1], 16) - 1;
        const suffix = m[2];
        const params = url.searchParams;
        const specs = idx === 0 ? FIVE_TARGETS : EIGHT_TARGETS;
        if (suffix === 'v4/config') { json(v4Config); return true; }
        if (suffix === 'v3/history') {
          const tid = params.get('target_id');
          const lane = v4Config.lanes.find(l => l.target_id === tid);
          if (!lane) return false;
          const ti = cardSlots.findIndex(s => s.slot === lane.slot);
          const target = {
            id: lane.target_id, slot: lane.slot, family: lane.family, protocol: lane.protocol,
            slot_revision: lane.slot_revision, status: 'active',
          };
          json(make1DayHistory(target, ti, NOW));
          return true;
        }
        if (suffix === 'range') {
          const slot = params.get('slot');
          const family = params.get('family') || 'ipv4';
          const protocol = params.get('protocol') || 'tcp';
          const win = params.get('window') || '24h';
          const spanMap = {'1h': HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY};
          const st = params.has('start') ? Number(params.get('start')) : NOW - (spanMap[win] || DAY);
          const en = params.has('end') ? Number(params.get('end')) : NOW;
          const stepMs = (en - st) <= DAY ? MINUTE : (en - st) <= 7 * DAY ? 5 * MINUTE : HOUR;
          const ti = Math.max(0, specs.findIndex(s => s.slot === slot));
          const spec = specs[ti];
          const points = [];
          for (let at = Math.floor(st / stepMs) * stepMs; at < en; at += stepMs) {
            points.push(makePoint(spec, ti, at, stepMs, family, protocol));
          }
          json({
            slot, start: st, end: en, resolution_ms: stepMs, points,
            last_target_change_at: ti === 0 ? CHANGE_AT : null,
            target_changes: ti === 0 && st <= CHANGE_AT && CHANGE_AT <= en ? [{at: CHANGE_AT, from_target_id: 'old', to_target_id: 'new'}] : [],
            gaps: [],
          });
          return true;
        }
        if (suffix === 'heatmap') {
          const daysCount = Number(params.get('days')) || 7;
          const slot = params.get('slot');
          const family = params.get('family') || 'ipv4';
          const protocol = params.get('protocol') || 'tcp';
          const ti = Math.max(0, specs.findIndex(s => s.slot === slot));
          const spec = specs[ti];
          const midnight = Math.floor((NOW + BEIJING) / DAY) * DAY - BEIJING;
          const days = Array.from({length: daysCount}, (_, d) => {
            const dayStart = midnight - (daysCount - 1 - d) * DAY;
            return {
              date: new Date(dayStart + BEIJING).toISOString().slice(0, 10),
              hours: Array.from({length: 24}, (_, hr) => {
                const at = dayStart + hr * HOUR;
                if (at > NOW) return {hour: hr, start: at, samples: 0, state: 'gray', reason: 'no_data'};
                return {hour: hr, ...makePoint(spec, ti, at, HOUR, family, protocol)};
              }),
            };
          });
          json({slot, timezone: 'Asia/Shanghai', days});
          return true;
        }
        if (suffix === 'alerts') {
          json(idx === 0 ? alerts5 : alerts8);
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  fixture.state.items[0].name = 'us-lax-8260';
  fixture.state.items[0].country_code = 'US';
  fixture.state.items[0].online = true;
  fixture.state.items[0].disabled_at = null;
  fixture.state.items[1].name = 'jp-nrt-8target';
  fixture.state.items[1].country_code = 'JP';
  fixture.state.items[1].online = true;
  fixture.state.items[1].disabled_at = null;

  const context = await browser.newContext({viewport: {width, height}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => (new URL(route.request().url()).origin === fixture.base ? route.continue() : route.abort()));
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  const cspViolations = [];
  page.on('pageerror', err => errors.push(err.message));
  page.on('console', msg => {
    if (msg.type() === 'error' && /Content Security Policy|CSP/i.test(msg.text())) {
      cspViolations.push(msg.text());
    }
  });
  await page.addInitScript(val => {
    localStorage.setItem('404-probe.theme.v1', val);
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', e => {
      window.__cspViolations.push(`${e.violatedDirective}: ${e.blockedURI || e.sample || ''}`);
    });
  }, theme);
  await page.goto(fixture.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);

  async function setSkin(css) {
    activeSkinCss = css;
    await page.evaluate(async () => {
      const link = document.querySelector('link[href*="/skin.css"]');
      if (link) {
        const next = link.cloneNode();
        next.href = '/skin.css?v=' + Date.now();
        await new Promise(resolve => { next.onload = resolve; next.onerror = resolve; link.after(next); });
        link.remove();
      }
      window.dispatchEvent(new CustomEvent('404-probe:skinchange', {detail: {id: 'test'}}));
    });
    await page.waitForTimeout(100);
  }

  return {page, errors, cspViolations, setSkin, fixture};
}

async function capture(page, name, options = {}) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(250);
  await page.screenshot({path: path.join(screensDir, `${name}.png`), animations: 'disabled', ...options});
}

async function openMachine(page, name = 'us-lax-8260') {
  await page.locator('#dashboard-network').click();
  const row = page.locator('.net-fleet tbody tr').filter({hasText: name}).first();
  await row.waitFor();
  await row.click();
  await page.locator('.net-chart-main svg .net-series').first().waitFor({state: 'attached'});
  await page.locator('.net-heat-cell').first().waitFor();
}

test('A/B/C: machine detail layout, 3-row fixed rail, hover isolation without redraw, nice ticks, narrow <900px, 8 targets, heatmap & alerts', {timeout: 180000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t, {width: 1440, height: 980, theme: 'dark'});
  await openMachine(page, 'us-lax-8260');

  // 1. Header inline summary; old overview strip, target table, note, and top target chips are gone.
  const headText = await page.locator('.net-heading').textContent();
  assert.match(headText, /us-lax-8260/);
  assert.match(headText, /US/);
  assert.match(headText, /网络评分/);
  assert.match(headText, /A\s*86/);
  assert.match(headText, /门槛 200 \/ 400 ms/);
  assert.match(headText, /30 天告警/);
  assert.match(headText, /更新于 \d\d:\d\d/);
  assert.equal(await page.locator('.net-strip').count(), 0, 'old overview strip removed');
  assert.equal(await page.locator('.net-note').count(), 0, 'old note removed');
  assert.equal(await page.locator('.net-charts .net-chips').count(), 0, 'old top target chips removed');
  // Only the alerts table exists on machine page (no old target table).
  assert.equal(await page.locator('#network-placeholder table').count(), 1, 'only alerts table exists');

  // 2. Chart card layout: right 260px rail equals combined height of latency + loss charts.
  const layoutWide = await page.evaluate(() => {
    const rail = document.querySelector('.net-legend-rail');
    const col = document.querySelector('.net-charts-col');
    const main = document.querySelector('.net-chart-main svg');
    const loss = document.querySelector('.net-chart-loss svg');
    const rr = rail.getBoundingClientRect();
    const cr = col.getBoundingClientRect();
    return {
      railWidth: Math.round(rr.width),
      railHeight: Math.round(rr.height),
      colHeight: Math.round(cr.height),
      railRightOfCharts: rr.left >= cr.right - 2,
      mainW: Number(main.getAttribute('width')),
      lossW: Number(loss.getAttribute('width')),
      mainH: Number(main.getAttribute('height')),
      lossH: Number(loss.getAttribute('height')),
    };
  });
  assert.equal(layoutWide.railWidth, 260);
  assert.ok(Math.abs(layoutWide.railHeight - layoutWide.colHeight) <= 2, `rail height (${layoutWide.railHeight}) matches combined charts (${layoutWide.colHeight})`);
  assert.equal(layoutWide.railRightOfCharts, true);
  assert.equal(layoutWide.mainW, layoutWide.lossW, 'latency and loss time axes share exact width');
  assert.ok(layoutWide.mainH >= 310 && layoutWide.mainH <= 340);
  assert.ok(layoutWide.lossH >= 120 && layoutWide.lossH <= 145);

  // 3. Legend rail 3-row fixed height (no growth on hover), truncated address with title, evening/alert/loss>=20% rules.
  const railCheck = await page.evaluate(() => {
    const items = [...document.querySelectorAll('.net-rail-item')];
    return items.map(it => {
      const addr = it.querySelector('.net-rail-addr');
      return {
        slot: it.dataset.netLegend,
        height: Math.round(it.getBoundingClientRect().height),
        rows: [
          it.querySelector('.net-rail-row1')?.textContent.trim(),
          it.querySelector('.net-rail-row2')?.textContent.trim(),
          it.querySelector('.net-rail-row3')?.textContent.trim(),
        ],
        addrTitle: addr?.getAttribute('title'),
        addrTruncated: addr ? addr.scrollWidth > addr.clientWidth : false,
        hasEv: Boolean(it.querySelector('.net-rail-ev')),
        hasAlertPip: Boolean(it.querySelector('.net-rail-alert-pip')),
        hasAlertTxt: Boolean(it.querySelector('.net-rail-alert-txt')),
        hasLossRed: Boolean(it.querySelector('.net-rail-loss-red')),
        clipped: [...it.querySelectorAll('.net-rail-row2, .net-rail-row3')].some(row => row.scrollWidth > row.clientWidth + 1),
      };
    });
  });
  assert.equal(railCheck.length, 5);
  for (const r of railCheck) {
    assert.ok(r.height >= 60 && r.height <= 66, `rail height ~62-64px, got ${r.height}`);
    assert.ok(r.addrTitle && r.addrTitle.includes(':443'));
    assert.match(r.rows[1], /^最近 (\d+|—)/, 'the latest value of the old table stays in the rail');
    assert.equal(r.clipped, false, `rail rows fit without clipping: ${r.rows.slice(1).join(' | ')}`);
  }
  // AWS Tokyo has long domain -> truncated with full address in title.
  assert.equal(railCheck[3].addrTitle, 'ec2.ap-northeast-1.amazonaws.com:443');
  assert.equal(railCheck[3].addrTruncated, true, 'long address truncates with ellipsis');
  // Cloudflare (index 1): evening <= normal -> NO amber evening label, loss < 20% -> NOT red.
  assert.equal(railCheck[1].hasEv, false, 'evening label hidden when evening <= normal');
  assert.equal(railCheck[1].hasLossRed, false, 'loss < 20% is not red');
  // Bahamut (index 0): evening > normal -> amber evening label, loss < 20% -> NOT red.
  assert.equal(railCheck[0].hasEv, true, 'evening label shown when evening > normal');
  assert.equal(railCheck[0].hasLossRed, false);
  // HiNet (index 4): loss >= 20% -> red, ongoing alert -> red pip + red alert duration text.
  assert.equal(railCheck[4].hasLossRed, true, 'loss >= 20% is red');
  assert.equal(railCheck[4].hasAlertPip, true, 'ongoing alert shows red pip after name');
  assert.equal(railCheck[4].hasAlertTxt, true, 'ongoing alert shows red duration text');

  // Hovering a rail item MUST NOT change its height!
  const beforeH = await page.locator('.net-rail-item').nth(3).evaluate(el => el.getBoundingClientRect().height);
  await page.locator('.net-rail-item').nth(3).hover();
  const afterH = await page.locator('.net-rail-item').nth(3).evaluate(el => el.getBoundingClientRect().height);
  assert.equal(afterH, beforeH, 'rail item height stays fixed on hover');

  // Capture wide dark screenshot (clean unhovered state first).
  await page.mouse.move(0, 0);
  await page.waitForTimeout(150);
  await capture(page, 'machine-wide-dark', {fullPage: true});

  // 4. Nice Y-axis ticks (clean multiples of 50/100/250/500/1000, ~4 grid intervals).
  const yTicks = await page.locator('.net-chart-main .net-y-tick').allTextContents();
  const yNums = yTicks.map(s => Number(s.replace(/[^0-9.]/g, '')));
  assert.ok(yNums.length >= 4 && yNums.length <= 6, `~4 grid intervals, got ticks: ${yNums}`);
  const yTop = yNums.at(-1);
  assert.equal(yTop % 50, 0, `yTop ${yTop} must be clean multiple of 50/100/250/500/1000`);
  // Threshold pill inside plot.
  assert.equal(await page.locator('.net-chart-main .net-th-label').textContent(), '门槛 200');

  // 5. Bidirectional hover focus: rail hover -> chart dims others to ~0.15, NO blur, NO path redraw!
  await page.evaluate(() => {
    window.__origPaths = [...document.querySelectorAll('.net-chart-main .net-series')];
  });
  await page.locator('.net-rail-item').nth(0).hover();
  await page.waitForTimeout(200);
  const railFocus = await page.evaluate(() => {
    const paths = [...document.querySelectorAll('.net-chart-main .net-series')];
    const sameNodes = paths.every(p => window.__origPaths.includes(p));
    const focused = document.querySelector('.net-chart-main .net-series[data-slot="telecom"]');
    const dimmed = document.querySelector('.net-chart-main .net-series[data-slot="unicom"]');
    const dimmedLoss = document.querySelector('.net-chart-loss .net-loss-path[data-slot="unicom"]');
    const dimmedRail = document.querySelector('.net-rail-item[data-net-legend="unicom"]');
    return {
      sameNodes,
      hasFocus: document.querySelector('.net-chart-main svg').classList.contains('has-focus'),
      focOpacity: Number(getComputedStyle(focused).opacity),
      dimOpacity: Number(getComputedStyle(dimmed).opacity),
      dimFilter: getComputedStyle(dimmed).filter,
      dimLossOpacity: Number(getComputedStyle(dimmedLoss).opacity),
      dimRailOpacity: Number(getComputedStyle(dimmedRail).opacity),
    };
  });
  assert.equal(railFocus.sameNodes, true, 'focus toggle must NOT recreate path DOM nodes');
  assert.equal(railFocus.hasFocus, true);
  assert.equal(railFocus.focOpacity, 1);
  assert.ok(railFocus.dimOpacity <= 0.2, `dimmed series opacity ~0.15, got ${railFocus.dimOpacity}`);
  assert.doesNotMatch(railFocus.dimFilter, /blur/, 'dimmed elements must NEVER use blur');
  assert.ok(railFocus.dimLossOpacity <= 0.2, `dimmed loss bars opacity ~0.15, got ${railFocus.dimLossOpacity}`);
  assert.ok(railFocus.dimRailOpacity <= 0.2, `dimmed rail item opacity ~0.15, got ${railFocus.dimRailOpacity}`);

  // 6. Plot hover within ~10px of a line focuses it bidirectionally (rail highlights + tooltip shows sub-line).
  const targetPoint = await page.evaluate(() => {
    const svg = document.querySelector('.net-chart-main svg');
    const rect = svg.getBoundingClientRect();
    const path = svg.querySelector('.net-series[data-slot="unicom"]');
    const len = path.getTotalLength();
    const pt = path.getPointAtLength(len * 0.55);
    return {x: rect.left + pt.x, y: rect.top + pt.y};
  });
  await page.mouse.move(targetPoint.x, targetPoint.y);
  await page.waitForTimeout(200);
  const plotFocus = await page.evaluate(() => {
    const focusedRail = document.querySelector('.net-rail-item[data-net-legend="unicom"]');
    const dimmedRail = document.querySelector('.net-rail-item[data-net-legend="telecom"]');
    const tip = document.querySelector('.net-tooltip');
    return {
      railFocused: focusedRail.classList.contains('is-focused'),
      otherRailDimmed: dimmedRail.classList.contains('is-dimmed'),
      tipVisible: !tip.hidden,
      tipHasTime: /\d\d-\d\d \d\d:\d\d/.test(tip.querySelector('.net-tip-time')?.textContent || ''),
      tipRows: tip.querySelectorAll('.net-tip-entry').length,
      tipFocusedSub: tip.querySelector('.net-tip-entry.is-focused .net-tip-sub')?.textContent || '',
      dotVisible: document.querySelector('.net-hover-dot[data-slot="unicom"]')?.getAttribute('visibility') === 'visible',
    };
  });
  assert.equal(plotFocus.railFocused, true, 'hovering near line highlights corresponding rail item');
  assert.equal(plotFocus.otherRailDimmed, true);
  assert.equal(plotFocus.tipVisible, true);
  assert.equal(plotFocus.tipHasTime, true);
  assert.equal(plotFocus.tipRows, 5);
  assert.match(plotFocus.tipFocusedSub, /p95 .* ms · 抖动 .* ms · 样本 \d+ · 丢包 \d+\/\d+/);
  assert.equal(plotFocus.dotVisible, true);

  // Capture hover focus screenshot (cropped to chart card + header for crisp inspection, plus full page).
  await capture(page, 'machine-hover-focus-dark');
  await page.mouse.move(0, 0);

  // 7. Click legend item -> hide/show target (hollow dot, gray/strikethrough, series removed & restored).
  await page.locator('.net-rail-item[data-net-legend="unicom"]').click();
  assert.equal(await page.locator('.net-rail-item[data-net-legend="unicom"]').getAttribute('aria-pressed'), 'false');
  assert.equal(await page.locator('.net-chart-main .net-series').count(), 4);
  const dotHollow = await page.locator('.net-rail-item[data-net-legend="unicom"] .net-rail-dot').evaluate(el => getComputedStyle(el).backgroundColor);
  assert.equal(dotHollow, 'rgba(0, 0, 0, 0)', 'hidden item dot becomes hollow');
  await page.locator('.net-rail-item[data-net-legend="unicom"]').click();
  assert.equal(await page.locator('.net-chart-main .net-series').count(), 5);

  // 8. Heatmap: no internal scrollbar, 7 rows directly visible, legend texts match spec.
  const heatInfo = await page.evaluate(() => {
    const content = document.querySelector('.net-heat-content');
    const grid = document.querySelector('.net-heat');
    const legendText = document.querySelector('.net-heat-legend').textContent;
    return {
      noScrollY: content.scrollHeight <= content.clientHeight + 1 && grid.scrollHeight <= grid.clientHeight + 1,
      noScrollX: content.scrollWidth <= content.clientWidth + 1 && grid.scrollWidth <= grid.clientWidth + 1,
      days: document.querySelectorAll('.net-heat-day').length,
      cells: document.querySelectorAll('.net-heat-cell').length,
      chips: document.querySelectorAll('.net-heat-panel .net-chip').length,
      legendText,
    };
  });
  assert.equal(heatInfo.noScrollY, true, 'heatmap has no vertical internal scrollbar');
  assert.equal(heatInfo.noScrollX, true, 'heatmap has no horizontal internal scrollbar');
  assert.equal(heatInfo.days, 7);
  assert.equal(heatInfo.cells, 168);
  assert.equal(heatInfo.chips, 5);
  for (const word of ['正常', '偏慢或有丢包、错误', '异常', '无数据', '有告警']) {
    assert.ok(heatInfo.legendText.includes(word), `heatmap legend missing "${word}"`);
  }

  // 9. Alert records: default 20 rows, "+50" button, target filter dropdown, family filter, "峰值" column, colored dot.
  assert.deepEqual(await page.locator('.net-alerts thead th').allTextContents(), ['线路', '开始', '结束', '持续', '原因', '峰值']);
  assert.equal(await page.locator('.net-alerts tbody tr').count(), 20);
  const moreBtn = page.locator('[data-net-alerts-more]');
  assert.match(await moreBtn.textContent(), /再显示 50 条（还有 57 条）/);
  await moreBtn.click();
  assert.equal(await page.locator('.net-alerts tbody tr').count(), 70);
  assert.match(await moreBtn.textContent(), /再显示 50 条（还有 7 条）/);
  await moreBtn.click();
  assert.equal(await page.locator('.net-alerts tbody tr').count(), 77);
  assert.equal(await moreBtn.count(), 0, 'more button hides once all alerts shown');

  // Alert row colored dot matches series color (not muted gray/transparent).
  const firstAlertDotColor = await page.locator('.net-alerts tbody .net-t-dot').first().evaluate(el => getComputedStyle(el).backgroundColor);
  assert.notEqual(firstAlertDotColor, 'rgba(0, 0, 0, 0)');

  // Alert target dropdown filter.
  await page.locator('[data-net-alert-filter]').focus();
  await page.locator('[data-net-alert-filter]').selectOption('telecom');
  const telecomCount = await page.locator('.net-alerts tbody tr').count();
  assert.ok(telecomCount > 0 && telecomCount < 77);
  assert.ok((await page.locator('.net-alerts tbody tr th').allTextContents()).every(txt => txt.includes('Bahamut')));
  assert.equal(await page.evaluate(() => document.activeElement?.matches('[data-net-alert-filter]')), true,
    'the filter keeps keyboard focus after the list repaints');
  await page.locator('[data-net-alert-filter]').selectOption('all');

  // Family filter (IPv6 shows only the 9 IPv6 alerts).
  await page.locator('[data-net-control="family"][data-net-value="ipv6"]').click();
  await page.locator('.net-chart-main svg .net-series').first().waitFor({state: 'attached'});
  assert.equal(await page.locator('.net-alerts tbody tr').count(), 9);
  assert.ok((await page.locator('.net-alerts tbody tr th').allTextContents()).every(txt => txt.includes('IPv6')));
  await page.locator('[data-net-control="family"][data-net-value="ipv4"]').click();
  await page.locator('.net-chart-main svg .net-series').first().waitFor({state: 'attached'});

  // 10. Switch to Light theme -> capture wide light screenshot.
  await page.evaluate(() => window.ProbeTheme.set('light'));
  await page.waitForTimeout(200);
  await capture(page, 'machine-wide-light', {fullPage: true});
  await page.evaluate(() => window.ProbeTheme.set('dark'));
  await page.waitForTimeout(150);

  // 11. 8 targets fit inside rail height without stretching the card or overflowing.
  await page.locator('#dashboard-network-machines button').filter({hasText: 'jp-nrt-8target'}).click();
  await page.locator('.net-rail-item').nth(7).waitFor();
  const eightCheck = await page.evaluate(() => {
    const rail = document.querySelector('.net-legend-rail');
    const col = document.querySelector('.net-charts-col');
    return {
      count: document.querySelectorAll('.net-rail-item').length,
      railH: Math.round(rail.getBoundingClientRect().height),
      colH: Math.round(col.getBoundingClientRect().height),
      scrollH: rail.scrollHeight,
      clientH: rail.clientHeight,
    };
  });
  assert.equal(eightCheck.count, 8);
  assert.ok(Math.abs(eightCheck.railH - eightCheck.colH) <= 2, `8 targets must not stretch card (${eightCheck.railH} vs ${eightCheck.colH})`);
  assert.ok(eightCheck.scrollH <= eightCheck.clientH + 4, `8 targets should fit directly inside rail (scrollH=${eightCheck.scrollH}, clientH=${eightCheck.clientH})`);

  // 12. Narrow card (< 900px): legend rail moves BELOW loss chart in 2 columns, latency & loss stay adjacent.
  await page.locator('#dashboard-network-machines button').filter({hasText: 'us-lax-8260'}).click();
  await page.locator('.net-chart-main svg .net-series').first().waitFor({state: 'attached'});
  await page.setViewportSize({width: 820, height: 1000});
  await page.waitForTimeout(300);
  const narrowInfo = await page.evaluate(() => {
    const panel = document.querySelector('.net-charts');
    const main = document.querySelector('.net-chart-main').getBoundingClientRect();
    const loss = document.querySelector('.net-chart-loss').getBoundingClientRect();
    const rail = document.querySelector('.net-legend-rail').getBoundingClientRect();
    const item0 = document.querySelectorAll('.net-rail-item')[0].getBoundingClientRect();
    const item1 = document.querySelectorAll('.net-rail-item')[1].getBoundingClientRect();
    return {
      panelW: Math.round(panel.getBoundingClientRect().width),
      lossBelowMain: loss.top > main.bottom,
      railBelowLoss: rail.top >= loss.bottom - 2,
      twoCols: Math.abs(item0.top - item1.top) < 4 && item1.left > item0.right,
    };
  });
  assert.ok(narrowInfo.panelW < 900, `card width ${narrowInfo.panelW} < 900`);
  assert.equal(narrowInfo.lossBelowMain, true);
  assert.equal(narrowInfo.railBelowLoss, true, 'legend rail sits below loss chart when card < 900px');
  assert.equal(narrowInfo.twoCols, true, 'legend rail lays out in 2 columns');
  await capture(page, 'machine-narrow-dark', {fullPage: true});

  // Zero JS errors and ZERO CSP violations under real production CSP!
  const domCsp = await page.evaluate(() => window.__cspViolations);
  assert.deepEqual(domCsp, [], 'zero CSP violations under style-src self');
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});

test('A.8: series strokes are valid distinct non-white colors under production CSP across dark/light and skins', {timeout: 120000}, async t => {
  const {page, errors, cspViolations, setSkin} = await openHarness(t, {width: 1440, height: 900, theme: 'dark'});
  await openMachine(page, 'us-lax-8260');

  const skins = [
    ['default', ''],
    ['example-cool-slate', skinCSSFrom(EXAMPLE_SKIN)],
    ['custom-series-override', ':root:not([data-theme=dark]){--color-net-series-1:#1166cc;--color-net-series-2:#aa3399;}\n:root[data-theme=dark]{--color-net-series-1:#33aaff;--color-net-series-2:#ff66aa;}\n'],
  ];

  for (const [skinName, css] of skins) {
    await setSkin(css);
    for (const theme of ['dark', 'light']) {
      await page.evaluate(th => window.ProbeTheme.set(th), theme);
      await page.waitForTimeout(150);
      const strokes = await page.evaluate(() => {
        const textRgb = getComputedStyle(document.documentElement).getPropertyValue('--color-text').trim();
        const paths = [...document.querySelectorAll('.net-chart-main .net-series')];
        return {
          textRgb,
          items: paths.map(p => ({
            slot: p.dataset.slot,
            attr: p.getAttribute('stroke'),
            computed: getComputedStyle(p).stroke,
            hasInlineStyle: p.hasAttribute('style'),
          })),
        };
      });
      assert.equal(strokes.items.length, 5, `${skinName}/${theme}: 5 series paths`);
      const uniqueComputed = new Set();
      for (const s of strokes.items) {
        assert.equal(s.hasInlineStyle, false, `${skinName}/${theme}: no CSP-blocked inline style attr`);
        assert.match(s.attr || '', /^#[0-9a-f]{3,8}$|^rgb/i, `${skinName}/${theme}: valid SVG stroke attr, got ${s.attr}`);
        assert.match(s.computed, /^rgb\(\d+, \d+, \d+\)$/, `${skinName}/${theme}: valid computed stroke, got ${s.computed}`);
        assert.notEqual(s.computed, 'rgb(255, 255, 255)', `${skinName}/${theme}: stroke must not be white`);
        assert.notEqual(s.computed, 'rgb(231, 228, 223)', `${skinName}/${theme}: stroke must not fall back to dark text color`);
        uniqueComputed.add(s.computed);
      }
      assert.equal(uniqueComputed.size, 5, `${skinName}/${theme}: all 5 targets have distinct colors`);
      if (skinName === 'custom-series-override') {
        assert.equal(strokes.items[0].attr, theme === 'dark' ? '#33aaff' : '#1166cc');
      }
    }
  }

  const domCsp = await page.evaluate(() => window.__cspViolations);
  assert.deepEqual(domCsp, [], 'zero CSP violations across all skins/themes');
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});

test('D: card back mini latency chart uses unified series colors, hover focus isolation, and concise tooltip', {timeout: 120000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t, {width: 1440, height: 900, theme: 'dark'});
  const card = page.locator(`.agent-card[data-agent-id="${ID(0)}"]`);
  await card.waitFor();
  // Flip card to Face B.
  await card.locator('.c7-flip').click();
  await card.locator('.latency-mini .lm-plot svg path.lm-series').first().waitFor({state: 'attached'});

  // Verify colors match --color-net-series-1..3.
  const colorCheck = await card.evaluate(el => {
    const cs = getComputedStyle(document.documentElement);
    const expected = [1, 2, 3].map(i => cs.getPropertyValue(`--color-net-series-${i}`).trim());
    const paths = [...el.querySelectorAll('.lm-plot svg path.lm-series')];
    return {
      expected,
      strokes: paths.map(p => p.getAttribute('stroke')),
      computed: paths.map(p => getComputedStyle(p).stroke),
    };
  });
  assert.equal(colorCheck.strokes.length, 3);
  assert.deepEqual(colorCheck.strokes, colorCheck.expected, 'card back uses exact same series colors as detail page');

  // Hover on legend item focuses its series and dims others without blur.
  await card.locator('.lm-legend button').nth(0).hover();
  await page.waitForTimeout(180);
  const legFocus = await card.evaluate(el => {
    const svg = el.querySelector('.lm-plot svg');
    const p0 = svg.querySelector('path.lm-series[data-slot="telecom"]');
    const p1 = svg.querySelector('path.lm-series[data-slot="unicom"]');
    return {
      hasFocus: svg.classList.contains('has-focus'),
      p0Focused: p0.classList.contains('is-focused'),
      p1Opacity: Number(getComputedStyle(p1).opacity),
      p1Filter: getComputedStyle(p1).filter,
    };
  });
  assert.equal(legFocus.hasFocus, true);
  assert.equal(legFocus.p0Focused, true);
  assert.ok(legFocus.p1Opacity <= 0.2);
  assert.doesNotMatch(legFocus.p1Filter, /blur/);

  // Hover inside plot near second series -> focuses it and shows concise tooltip (time + each target latency).
  const pt = await card.evaluate(el => {
    const svg = el.querySelector('.lm-plot svg');
    const rect = svg.getBoundingClientRect();
    const p = svg.querySelector('path.lm-series[data-slot="unicom"]');
    const pt = p.getPointAtLength(p.getTotalLength() * 0.6);
    return {x: rect.left + pt.x, y: rect.top + pt.y};
  });
  await page.mouse.move(pt.x, pt.y);
  await page.waitForTimeout(180);
  const tipInfo = await page.evaluate(() => {
    const tip = document.querySelector('.lm7-tip:not([hidden])');
    if (!tip) return null;
    return {
      time: tip.querySelector('.lm-tip-t')?.textContent || '',
      rows: [...tip.querySelectorAll('.lm-tip-r')].map(r => ({
        text: r.textContent.trim(),
        focused: r.classList.contains('is-focused'),
        dimmed: r.classList.contains('is-dimmed'),
      })),
    };
  });
  assert.ok(tipInfo, 'mini chart tooltip visible on hover');
  assert.match(tipInfo.time, /^\d\d-\d\d \d\d:\d\d$/);
  assert.equal(tipInfo.rows.length, 3);
  assert.ok(tipInfo.rows.some(r => r.focused), 'hovered series highlighted in mini tooltip');
  assert.ok(tipInfo.rows.every(r => /ms/.test(r.text)), 'each row shows latency in ms');

  // Capture card back screenshot with hover focus + tooltip visible!
  const cardBox = await card.boundingBox();
  await capture(page, 'card-back-dark', {
    clip: {
      x: Math.max(0, Math.floor(cardBox.x - 16)),
      y: Math.max(0, Math.floor(cardBox.y - 16)),
      width: Math.ceil(cardBox.width + 32),
      height: Math.ceil(cardBox.height + 32),
    },
  });

  // The legend highlight box stays inside the legend, which clips its overflow.
  const legendBox = await card.evaluate(el => {
    const box = el.querySelector('.lm-legend').getBoundingClientRect();
    const first = el.querySelector('.lm-legend button').getBoundingClientRect();
    return {left: first.left - box.left, top: first.top - box.top, bottom: box.bottom - first.bottom};
  });
  assert.ok(Object.values(legendBox).every(gap => gap >= -0.5), `legend button not clipped: ${JSON.stringify(legendBox)}`);

  // A tooltip dismissed by scrolling stays dismissed when the chart redraws.
  await card.locator('.lm-plot').focus();
  await page.mouse.move(pt.x, pt.y);
  await page.locator('.lm7-tip:not([hidden])').waitFor();
  await page.evaluate(() => window.dispatchEvent(new Event('scroll')));
  assert.equal(await page.locator('.lm7-tip:not([hidden])').count(), 0);
  await page.evaluate(() => window.dispatchEvent(new CustomEvent('404-probe:themechange')));
  assert.equal(await page.locator('.lm7-tip:not([hidden])').count(), 0);

  const domCsp = await page.evaluate(() => window.__cspViolations);
  assert.deepEqual(domCsp, [], 'zero CSP violations on card back');
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});
