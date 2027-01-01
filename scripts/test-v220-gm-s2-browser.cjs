'use strict';

const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {setTimeout: delay} = require('node:timers/promises');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {NOW} = require('./lib/v11-theme-fixture.cjs');

const root = path.resolve(__dirname, '../web/static');
const MINUTE = 60000, HOUR = 60 * MINUTE, DAY = 24 * HOUR;
const MIME = new Map([
  ['.js', 'text/javascript'], ['.css', 'text/css'], ['.svg', 'image/svg+xml'],
  ['.html', 'text/html'], ['.png', 'image/png'],
]);

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function buildStatic(source) {
  const files = new Map();
  const rawIndex = fs.readFileSync(path.join(source, 'index.html'), 'utf8');
  const html = rawIndex.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g, (match, attr, name) => {
    let data = name === 'skin.css' ? Buffer.alloc(0) : fs.readFileSync(path.join(source, name));
    const url = name === 'style.css' || name === 'skin.css'
      ? '/' + name
      : '/assets/' + createHash('sha256').update(data).digest('hex') + '/' + name;
    files.set(url, {name, data});
    return attr + url + '"';
  });
  return {files, document: Buffer.from(html)};
}

const NAMES = [
  ['洛杉矶 1', 'US'], ['法兰克福 1', 'DE'], ['东京 1', 'JP'],
  ['香港 1', 'HK'], ['新加坡 1', 'SG'], ['巴黎 1', 'FR'],
  ['圣何塞 1', 'US'], ['伦敦 1', 'GB'], ['阿姆斯特丹', 'NL'],
];
const RES = [
  [12, 45, 38, 1750e3, 620e3], [28, 61, 72, 8.2e6, 3.1e6], [85, 55, 40, 12.4e6, 11.8e6],
  [6, 38, 22, 96e3, 41e3], [9, 42, 51, 240e3, 180e3], [0, 0, 0, 0, 0],
  [17, 33, 29, 2.1e6, 1.4e6], [4, 29, 18, 52e3, 30e3], [22, 58, 94, 3.3e6, 2.7e6],
];
const BASE_MS = [150, 190, 55, 34, 70, 210, 142, 205, 180];
const WINDOWS = {'1h': HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY};

function objectsFor(m, customFour = false) {
  if (customFour && m === 0) {
    return [
      ['ct', '华东电信', ''],
      ['cu', '华北联通', ''],
      ['cm', '华南移动', ''],
      ['hk', '香港 BGP', ''],
    ].map(([slot, isp, region]) => ({
      slot, isp, region, host: slot + '.example', port: 443,
      slot_enabled: true, ipv4_tcp: true, ipv6_tcp: true, ipv4_icmp: true, ipv6_icmp: true,
    }));
  }
  return [['telecom', '电信', ''], ['unicom', '联通', ''], ['mobile', '移动', '']].map(([slot, isp, region]) => ({
    slot, isp, region, host: slot + '.example', port: 443,
    slot_enabled: true, ipv4_tcp: true, ipv6_tcp: true, ipv4_icmp: true, ipv6_icmp: true,
  }));
}

function qualitySample(m, i, at) {
  const w = Math.sin(at / 1900000 + m) + Math.cos(at / 870000 + i);
  const h = ((at + 8 * HOUR) / HOUR) % 24;
  const ev = Math.max(0, 1 - Math.abs(h - 21) / 3);
  const p50 = BASE_MS[m % BASE_MS.length] + i * 9 + w * 3 + (18 + i * 8) * ev;
  const loss = m === 2 && i === 0 ? 4.2 : (m === 0 && i === 2 ? 1.5 : 0);
  const st = loss >= 3 ? 'red' : p50 > 200 ? 'yellow' : 'green';
  return {
    samples: 12, p50_ms: p50, p95_ms: p50 + 12, mean_ms: p50 + 4,
    jitter_ms: 3 + Math.abs(w), packet_loss_percent: loss,
    loss_count: Math.round(loss / 5), loss_attempts: 20,
    completeness: 'complete', state: st, reason: st === 'green' ? 'normal' : 'slow',
  };
}

function rangeSpec(searchParams) {
  const end = searchParams.has('end') ? +searchParams.get('end') : NOW;
  const st = searchParams.has('start') ? +searchParams.get('start') : end - (WINDOWS[searchParams.get('window')] || DAY);
  const res = NOW - st <= DAY ? 10 * MINUTE : NOW - st <= 7 * DAY ? 30 * MINUTE : HOUR;
  const first = Math.floor(st / res) * res;
  return {start: st, end, first, resolution: res, count: Math.max(4, Math.ceil((end - first) / res))};
}

function trafficRange(m, r) {
  const k = RES[m % RES.length][3] || 1e5, u = RES[m % RES.length][4] || 1e5;
  const points = Array.from({length: r.count}, (_, n) => {
    const at = r.first + n * r.resolution;
    const h = ((at + 8 * HOUR) / HOUR) % 24;
    const b = Math.exp(-((h - 21) ** 2) / 9) + 0.15;
    const rx = Math.round(k * b * (1 + 0.3 * Math.sin(n * 0.4)));
    const tx = Math.round(u * b * (1 + 0.3 * Math.cos(n * 0.4)));
    return [rx, tx, Math.round(rx * 1.2), Math.round(tx * 1.2)];
  });
  const pk = i => points.reduce((a, p, n) => !a || p[i] > a.rate ? {rate: p[i], at: r.first + n * r.resolution} : a, null);
  const sum = i => points.reduce((a, p) => a + p[i], 0) * r.resolution / 1000;
  return {start: r.start, end: r.end, first: r.first, resolution_ms: r.resolution, points, rx_total: sum(0), tx_total: sum(1), rx_peak: pk(2), tx_peak: pk(3)};
}

function makeChoices(n) {
  const base = ['自动选择', '日本家宽', '新加坡直连', '直连'];
  for (let i = 1; i <= n; i++) base.push(`备用节点 ${i}`);
  return base;
}

async function s2Fixture(t, {source = root, customFour = false, includePaused = false, extraChoices = 0, liveSSE = false} = {}) {
  const assets = buildStatic(source);
  const state = {
    switches: [],
    rangeCalls: [],
    jobs: new Map(),
    sseClients: new Set(),
    sessions: [
      {id: 'cur', device_type: 'phone', device_name: 'iPhone · Safari', current: true, last_seen: NOW - 15000, expires_at: NOW + 30 * DAY, remembered: true},
      {id: 'pad', device_type: 'tablet', device_name: 'iPad · Safari', current: false, last_seen: NOW - 3600000, expires_at: NOW + 29 * DAY, remembered: true},
    ],
  };

  const f = await start({
    n: 9,
    async handle({req, res, url, body, json}) {
      const p = url.pathname;
      if (p === '/') {
        res.writeHead(200, {'Content-Type': 'text/html', 'Cache-Control': 'no-store'});
        res.end(assets.document);
        return true;
      }
      if (liveSSE && p === '/api/events') {
        res.writeHead(200, {'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive'});
        res.write(': ok\n\n');
        state.sseClients.add(res);
        req.on('close', () => state.sseClients.delete(res));
        return true;
      }
      const asset = assets.files.get(p);
      if (p.startsWith('/assets/') || asset) {
        if (!asset) { res.writeHead(404); res.end(); return true; }
        res.writeHead(200, {'Content-Type': MIME.get(path.extname(asset.name)) || 'application/octet-stream', 'Cache-Control': 'public, max-age=31536000, immutable'});
        res.end(asset.data);
        return true;
      }
      if (p.startsWith('/vendor/') || p === '/score-stamps.svg') {
        const disk = path.resolve(source, '.' + p);
        if (disk.startsWith(source + path.sep) && fs.existsSync(disk)) {
          res.writeHead(200, {'Content-Type': MIME.get(path.extname(disk)) || 'application/octet-stream'});
          res.end(fs.readFileSync(disk));
          return true;
        }
      }
      if (p === '/api/v1/web/version') {
        json({version: 'v2.2.0', commit: 'abcdef1234567890', schema_version: 59, upgrade_eligible: true, one_click_install: true, backup_available: true, update: {enabled: true, checked_at: NOW - 3600000, newer: false, latest: 'v2.2.0'}});
        return true;
      }
      if (p === '/api/v1/web/clock') {
        json({cities: [
          {name: '洛杉矶', country: '美国', latitude: 34.05, longitude: -118.24, timezone: 'America/Los_Angeles', weather: {temperature_c: 14, weather_code: 0}},
          {name: '法兰克福', country: '德国', latitude: 50.11, longitude: 8.68, timezone: 'Europe/Berlin', weather: {temperature_c: 3, weather_code: 3}},
        ]});
        return true;
      }
      if (p === '/api/v1/web/sessions') { json({sessions: state.sessions}); return true; }
      if (p === '/api/v1/web/ha') { json({enabled: false}); return true; }
      if (p === '/api/v1/web/skins') { json({active_id: 'default', skins: []}); return true; }
      if (p === '/api/v1/web/settings/backup') { json({enabled: true, alert: false}); return true; }
      if (p === '/api/v1/web/settings/youtube-ad-free-regions') { json({regions: ['AL', 'RU'], defaults: ['AL', 'RU']}); return true; }
      if (p === '/api/v1/web/network-targets') { json({targets: []}); return true; }
      if (p === '/api/v1/web/system-updates' || p === '/api/v1/web/jobs') { json({items: []}); return true; }
      if (p === '/api/v1/web/scores') {
        const part = (key, s, w) => ({key, score: s, weight: w, effective_weight: w});
        const mk = (s, g) => ({
          network: {score: s, grade: g, parts: [part('availability', s, 30), part('latency', s, 25), part('stability', s, 20), part('evening', s, 15), part('alerts', s, 10)]},
          overall: {score: s, grade: g, parts: [part('network', s, 50), part('uptime', 99, 30), part('resources', Math.max(30, s - 12), 20)]},
          online_percent: 99.6, value_rank: 1, value_count: 8, high_value: s >= 82,
        });
        const scores = [[82, 'S'], [91, 'SS'], [66, 'B'], [77, 'A'], [74, 'A'], [0, ''], [71, 'B'], [79, 'A'], [62, 'C']];
        json({computed_at: NOW, server_now: NOW, items: Object.fromEntries(scores.map(([s, g], i) => [ID(i), g && mk(s, g)]).filter(x => x[1]))});
        return true;
      }
      if (p === '/api/v1/web/network-quality/fleet') {
        const r = rangeSpec(url.searchParams);
        const only = url.searchParams.get('agent_id');
        const machines = f.state.items.map((a, m) => {
          const objs = objectsFor(m, customFour);
          return {
            agent_id: a.agent_id,
            name: a.name,
            country_code: a.country_code,
            server_local: m === 1,
            status: a.disabled_at ? 'paused' : (a.online ? 'online' : 'offline'),
            offline_since: a.online ? null : NOW - 26 * MINUTE,
            last_seen: a.last_seen,
            slow_threshold_ms: 200,
            alerts_30d: m === 2 ? 3 : 0,
            current_alerts: m === 2 ? 1 : 0,
            objects: objs,
            lines: objs.map((o, j) => {
              const sample = qualitySample(m, j, NOW);
              return {
                slot: o.slot,
                status: m === 2 && j === 0 ? 'alert' : 'normal',
                stats: sample,
                latest_p50_ms: sample.p50_ms,
                evening_p50_ms: sample.p50_ms * 1.18,
                latest_bucket_at: NOW - MINUTE,
                alert: m === 2 && j === 0 ? {start: NOW - 15 * MINUTE, duration_ms: 15 * MINUTE, reason: 'loss'} : null,
                spark: Array.from({length: 10}, (_, k) => ({start: NOW - (10 - k) * 6 * MINUTE, p50_ms: sample.p50_ms + (k % 3) * 4})),
              };
            }),
          };
        }).filter(m => !only || m.agent_id === only);
        json({start: r.start, end: r.end, now: NOW, machines});
        return true;
      }

      const jobMatch = p.match(/^\/api\/v1\/web\/jobs\/([^/]+)$/);
      if (jobMatch) {
        const job = state.jobs.get(jobMatch[1]);
        if (!job) { json({error: {code: 'not_found'}}, 404); return true; }
        json(job);
        return true;
      }

      const m = p.match(/^\/api\/v1\/web\/agents\/([^/]+)\/(.+)$/);
      if (m) {
        const id = decodeURIComponent(m[1]), sub = m[2];
        const idx = f.state.items.findIndex(a => a.agent_id === id);
        const agent = idx >= 0 ? f.state.items[idx] : null;
        if (sub === 'network-quality/range') {
          state.rangeCalls.push({id, query: url.search});
          const r = rangeSpec(url.searchParams);
          const objs = objectsFor(Math.max(0, idx), customFour);
          const slotIdx = Math.max(0, objs.findIndex(o => o.slot === url.searchParams.get('slot')));
          json({
            start: r.start, end: r.end, resolution_ms: r.resolution,
            points: Array.from({length: r.count}, (_, k) => {
              const st = r.first + k * r.resolution;
              return {...qualitySample(Math.max(0, idx), slotIdx, st), start: st, end: st + r.resolution};
            }),
            target_changes: [], gaps: [],
          });
          return true;
        }
        if (sub === 'network-quality/heatmap') {
          const daysCount = +url.searchParams.get('days') || 7;
          const mid = Math.floor((NOW + 8 * HOUR) / DAY) * DAY - 8 * HOUR;
          json({
            days: Array.from({length: daysCount}, (_, k) => {
              const day = mid + (k + 1 - daysCount) * DAY;
              return {
                date: new Date(day + 8 * HOUR).toISOString().slice(0, 10),
                hours: Array.from({length: 24}, (_, h) => ({hour: h, start: day + h * HOUR, ...qualitySample(Math.max(0, idx), 0, day + h * HOUR)})),
              };
            }),
          });
          return true;
        }
        if (sub === 'network-quality/alerts') {
          json(idx === 2 ? [{
            slot: 'telecom', family: 'ipv4', protocol: 'tcp',
            start: NOW - 2 * HOUR, end: NOW - HOUR, duration_ms: HOUR,
            reason: 'loss', worst_p95_ms: 268, worst_packet_loss_percent: 12.5,
          }] : []);
          return true;
        }
        if (sub === 'traffic/range') {
          json(trafficRange(Math.max(0, idx), rangeSpec(url.searchParams)));
          return true;
        }
        if (sub === 'resources/history') {
          const hours = +(url.searchParams.get('hours') || 1);
          const from = NOW - hours * HOUR;
          const count = 20;
          const step = Math.floor((hours * HOUR) / count);
          json({
            agent_id: id, from, to: NOW,
            points: Array.from({length: count}, (_, k) => ({
              timestamp: from + k * step,
              cpu: 18 + (k % 7) * 3,
              ram_percent: 44 + (k % 5) * 2,
              rx_rate: 1200000 + k * 25000,
              tx_rate: 520000 + k * 14000,
            })),
          });
          return true;
        }
        if (sub === 'outages') {
          json({count: 1, total_ms: 12 * MINUTE, offline: false, short_count: 0, panel_count: 0, details: [{started_at: NOW - 2 * DAY, ended_at: NOW - 2 * DAY + 12 * MINUTE, duration_ms: 12 * MINUTE, reason: 'network'}]});
          return true;
        }
        if (sub === 'disk-events') {
          json({events: []});
          return true;
        }
        if (sub === 'security-baseline') {
          json({status: 'ok', snapshot_digest: 'sha256:abc', inventory: {groups: []}});
          return true;
        }
        if (sub === 'outbound-graph') {
          const sels = agent?.outbounds?.selectors || [];
          const nodes = [];
          for (const s of sels) {
            nodes.push({name: s.name, type: 'selector', current: s.current, choices: s.choices});
            for (const c of s.choices) {
              if (!nodes.some(x => x.name === c)) {
                nodes.push(c === '自动选择'
                  ? {name: c, type: 'urltest', current: '香港自动 1', delay_ms: 42}
                  : {name: c, type: c === '直连' ? 'direct' : 'vless', delay_ms: c === '直连' ? 12 : 68});
              }
            }
          }
          json({configured: sels.length > 0, available: true, status: 'connected', stale: false, graph_state: 'ok', order_source: 'config', updated_at: NOW - 20000, checked_at: NOW - 20000, graph: {nodes}});
          return true;
        }
        if (sub === 'outbounds/switch' && req.method === 'POST') {
          const payload = typeof body === 'string' ? JSON.parse(body || '{}') : (body || {});
          state.switches.push({id, group: payload.selector, target: payload.choice});
          const sel = agent?.outbounds?.selectors?.find(s => s.name === payload.selector);
          if (sel) sel.current = payload.choice;
          const jobID = 'job-' + state.switches.length;
          state.jobs.set(jobID, {job_id: jobID, operation_status: 'success', result: {success: true, measurement: {selector_switch: {selector: payload.selector, current: payload.choice}}}});
          json({job_id: jobID}, 202);
          return true;
        }
        if (sub === 'upgrade-target') {
          json({supported: false, version: 'v2.2.0', reason: '已是最新版本'});
          return true;
        }
      }
      return false;
    },
  });

  f.state.youtube_ad_free_regions = ['AL', 'RU'];
  const choices = makeChoices(extraChoices);
  f.state.items.forEach((a, i) => {
    const [name, cc] = NAMES[i];
    const [cpu, ram, disk, rx, tx] = RES[i];
    a.name = name;
    a.country_code = cc;
    a.country_lookup_enabled = true;
    a.online = i !== 5;
    a.disabled_at = includePaused && i === 6 ? NOW - 10 * MINUTE : null;
    a.last_seen = NOW - (i === 5 ? 26 * MINUTE : 5000);
    a.version = 'v2.2.0';
    a.search_fields = [name, `node-${i + 1}`, cc];
    a.group_id = i < 4 ? ID(100) : i < 7 ? ID(101) : null;
    a.tag_ids = i % 2 === 0 ? [ID(200)] : [ID(201)];
    Object.assign(a.state, {
      hostname: `node-${i + 1}.example`,
      os: 'Debian 13.6',
      arch: 'amd64',
      cpu_cores: 4,
      cpu_percent: cpu,
      ram_percent: ram,
      ram_used: 2 * 1024 ** 3,
      ram_total: 4 * 1024 ** 3,
      disk_percent: disk,
      disk_used: Math.round(disk / 100 * 40) * 1024 ** 3,
      disk_total: 40 * 1024 ** 3,
      rx_rate: rx,
      tx_rate: tx,
      load1: 0.42,
      uptime: 18 * 86400,
      collected_at: NOW - 3000,
      stale: i === 5,
    });
    a.resources = {known: true, stale: i === 5, collected_at: NOW - 3000, max_age_ms: 60000, cpu_percent: cpu, ram_percent: ram, disk_percent: disk};
    if (i === 8) {
      a.resources.disk_usage_alert = {mount: '/', percent: 94, text: '/ 94%'};
      a.disk_alert = {active: [], last: {kind: 'fault', reason: 'write_error', device: '', root: true, started_at: NOW - 2 * HOUR, ended_at: NOW - 2 * HOUR, duration_seconds: 0}, count_30d: 1, needs_attention: false};
    }
    a.plan = {
      currency: 'USD',
      renewal_price: i === 0 ? '29.99' : '5.00',
      renewal_price_period: i === 0 ? 'yearly' : 'monthly',
      bandwidth_value: 1000,
      bandwidth_unit: 'Mbps',
      renewal_date: i === 2 ? '2026-12-31' : '2027-06-15',
      expiry_date: '2027-06-15',
      timezone: 'Asia/Shanghai',
      traffic_mode: 'sum',
      cycle_kind: 'monthly',
      cycle_anchor: '2026-01-01',
      cycle_count: 1,
      cycle_start: NOW - 15 * DAY,
      cycle_end: NOW + 15 * DAY,
      usage_bytes: 120 * 1e9,
      quota_bytes: 1000 * 1e9,
      cycle_rx_bytes: 80 * 1e9,
      cycle_tx_bytes: 40 * 1e9,
    };
    a.renewal = i === 2 ? {type: 'due_soon', days: 3, date: '2026-12-31', timezone: 'Asia/Shanghai'} : {type: 'upcoming', days: 60, date: '2027-06-15', timezone: 'Asia/Shanghai'};
    a.network = {known: true, active: i === 2, monitored: true, checked_at: NOW, expires_at: NOW + 600000};
    a.outbounds = (i === 0 || i === 1 || i === 2 || i === 4 || i === 8)
      ? {configured: true, available: true, status: 'connected', stale: false, selectors: [
          {name: '代理', current: '自动选择', choices: choices.slice()},
          {name: 'AI 服务', current: '日本家宽', choices: ['日本家宽', '直连']},
        ]}
      : {configured: false};
    a.hardware = {
      collected_at: NOW - HOUR,
      cpu_model: 'AMD EPYC 7763',
      memory_total_bytes: 4 * 1024 ** 3,
      virtualization: 'kvm',
      benchmark: {enabled: true, status: 'done', score: 84, collected_at: NOW - DAY},
      details: {physical_disks: [{device: 'vda', capacity_bytes: 40 * 1024 ** 3, media: 'ssd', volumes: [{mounts: ['/'], used_bytes: 15 * 1024 ** 3, size_bytes: 40 * 1024 ** 3}]}], nics: [{name: 'eth0', state: 'up', speed_mbps: 1000}]},
    };
    a.system_checks = {
      checked_at: NOW - MINUTE,
      virtualization: 'kvm',
      reboot_status: 'ok',
      reboot_required: false,
      time: {status: 'ok', synced: true},
      dns: {status: 'ok', resolvers: ['1.1.1.1']},
      certificates: [],
      services: [],
      fail2ban: {status: 'ok', installed: false},
    };
    a.security = {supported: true, status: 'ok', current: {status: 'complete', window_start: NOW - DAY, window_end: NOW, collected_at: NOW - MINUTE, total_events: 12, tracked_sources: 2, sources: [{ip: '198.51.100.7', count: 9, first_seen: NOW - 4 * HOUR, last_seen: NOW - MINUTE}, {ip: '203.0.113.42', count: 3, first_seen: NOW - 8 * HOUR, last_seen: NOW - 2 * HOUR}]}};
    a.system_update = {capability: 'available', allowed: true, upgradable_count: i === 0 ? 4 : 0, security_count: i === 0 ? 1 : 0, reboot_required: false};
  });

  t.after(() => {
    for (const c of state.sseClients) { try { c.end(); } catch {} }
    f.close();
  });

  function broadcastAgentTick(agentIdx = 0) {
    const a = f.state.items[agentIdx];
    a.state.cpu_percent = ((a.state.cpu_percent || 10) + 1) % 80 + 5;
    a.state.collected_at = Date.now();
    a.last_seen = Date.now();
    const payload = `event: agent\ndata: ${JSON.stringify(a)}\n\n`;
    for (const c of state.sseClients) { try { c.write(payload); } catch {} }
  }

  return {f, state, broadcastAgentTick};
}

async function openContext(t, f, {width = 390, height = 844, dpr = 2, isMobile = true, hasTouch = true, theme = 'dark', hash = '', viewMode = null} = {}) {
  const ctx = await browser.newContext({
    viewport: {width, height},
    deviceScaleFactor: dpr,
    isMobile,
    hasTouch,
    colorScheme: theme,
    locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai',
    reducedMotion: 'reduce',
  });
  t.after(() => ctx.close());
  const page = await ctx.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.clock.setFixedTime(NOW);
  await page.addInitScript(({theme, viewMode}) => {
    try {
      localStorage.setItem('404-probe.theme.v1', theme);
      localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
      if (viewMode) {
        localStorage.setItem('404-probe.dashboard.v1', JSON.stringify({version: 1, viewMode, viewModeSet: true}));
      }
    } catch {}
  }, {theme, viewMode});
  await page.goto(f.base + '/' + hash, {waitUntil: 'load'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  return {ctx, page, errors};
}

async function comparePng(beforeBuf, afterBuf) {
  const p = await browser.newPage();
  try {
    return await p.evaluate(async ([aRaw, bRaw]) => {
      const decode = async b64 => {
        const img = new Image();
        img.src = 'data:image/png;base64,' + b64;
        await img.decode();
        const c = document.createElement('canvas');
        c.width = img.width;
        c.height = img.height;
        const g = c.getContext('2d');
        g.drawImage(img, 0, 0);
        return {w: img.width, h: img.height, data: g.getImageData(0, 0, img.width, img.height).data};
      };
      const [a, b] = await Promise.all([decode(aRaw), decode(bRaw)]);
      if (a.w !== b.w || a.h !== b.h) return {changed: -1, significant: -1, maxDelta: 255, sizeMismatch: [a.w, a.h, b.w, b.h]};
      let changed = 0, significant = 0, maxDelta = 0;
      for (let i = 0; i < a.data.length; i += 4) {
        const d = Math.max(Math.abs(a.data[i] - b.data[i]), Math.abs(a.data[i + 1] - b.data[i + 1]), Math.abs(a.data[i + 2] - b.data[i + 2]));
        if (d > 0) {
          changed++;
          if (d > maxDelta) maxDelta = d;
          if (d > 1) significant++;
        }
      }
      return {changed, significant, maxDelta, pixels: a.data.length / 4};
    }, [beforeBuf.toString('base64'), afterBuf.toString('base64')]);
  } finally {
    await p.close();
  }
}

test('batch 1 fixes: outbound sheet preserves DOM & clicks under continuous live updates, paused chip works, desktop nq click does not open touch tip', async t => {
  const {f, state, broadcastAgentTick} = await s2Fixture(t, {includePaused: true, extraChoices: 12, liveSSE: true});

  // 1. Paused quick chip on phone
  const {page, errors} = await openContext(t, f);
  const pausedChip = page.locator('[data-m-quick="paused"]');
  await pausedChip.waitFor({state: 'visible'});
  assert.match(await pausedChip.textContent(), /暂停 1/);
  await pausedChip.click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 1);
  assert.match(await page.locator('#agent-compact .compact-card').textContent(), /圣何塞 1/);
  await page.locator('[data-m-quick="all"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 9);

  // 2. Outbound sheet under rapid live SSE ticks: DOM node stays stable, scroll preserved, consecutive taps + switch work
  await page.locator('[data-m-tab="outbounds"]').click();
  await page.locator('[data-m-ob-agent="' + ID(0) + '"][data-m-ob-group="代理"]').click();
  await page.locator('#m-sheet-ob.open').waitFor({state: 'visible'});

  // Tag DOM reference and scroll down inside the sheet
  await page.evaluate(() => {
    const body = document.querySelector('#m-sheet-ob .m-sheet-body');
    body.scrollTop = 120;
    window.__obChoiceNode = document.querySelector('#m-sheet-ob [data-m-choice="备用节点 6"]');
  });

  // Fire rapid live SSE ticks while selecting multiple choices consecutively and switching
  const tickTimer = setInterval(() => broadcastAgentTick(0), 25);
  try {
    await delay(100);
    await page.locator('#m-sheet-ob [data-m-choice="备用节点 6"]').click();
    await delay(60);
    await page.locator('#m-sheet-ob [data-m-choice="备用节点 7"]').click();
    await delay(60);
    const sameNode = await page.evaluate(() => document.querySelector('#m-sheet-ob [data-m-choice="备用节点 6"]') === window.__obChoiceNode);
    assert.equal(sameNode, true, 'outbound sheet must not recreate choice button DOM nodes on live updates');
    const scrollAfter = await page.evaluate(() => document.querySelector('#m-sheet-ob .m-sheet-body').scrollTop);
    assert.ok(scrollAfter > 0, `outbound sheet scrollTop should be preserved (got ${scrollAfter})`);
    await page.locator('#m-sheet-ob [data-m-choice="日本家宽"]').click();
    await delay(60);
    assert.equal(await page.locator('#m-sheet-ob [data-m-ob-switch]').textContent(), '切换到 日本家宽');
    await page.locator('#m-sheet-ob [data-m-ob-switch]').click();
    await page.locator('#m-sheet-ob').waitFor({state: 'hidden'});
  } finally {
    clearInterval(tickTimer);
  }
  assert.equal(state.switches.length, 1);
  assert.equal(state.switches[0].target, '日本家宽');
  assert.deepEqual(errors, []);

  // 3. Desktop fine-pointer click on .nq7-b must NOT open touch tap tooltip
  const {page: desk, errors: deskErr} = await openContext(t, f, {width: 1440, height: 1000, dpr: 1, isMobile: false, hasTouch: false, viewMode: 'cards'});
  await desk.waitForFunction(() => document.querySelectorAll('.agent-card .nq7-b[data-i]').length > 0);
  await desk.evaluate(() => {
    const cell = document.querySelector('.agent-card .nq7-b[data-i]');
    cell.dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true}));
  });
  const tipVisible = await desk.evaluate(() => [...document.querySelectorAll('.nq7-tip')].some(n => !n.hidden));
  assert.equal(tipVisible, false, 'desktop click on .nq7-b should not open touch-only tooltip');
  assert.deepEqual(deskErr, []);
});

test('mobile network list: custom target names, >3 targets wrap, loss only when >0, normal hides status, search & filter', async t => {
  const {f} = await s2Fixture(t, {customFour: true});
  const {page, errors} = await openContext(t, f, {hash: '#network'});
  await page.locator('#network-placeholder .net-fleet tbody tr').first().waitFor({state: 'visible'});

  const layout = await page.evaluate(id0 => {
    const row0 = document.querySelector(`#network-placeholder .net-fleet tr[data-net-agent="${id0}"]`);
    const isps = [...row0.querySelectorAll('.m-isp')].map(n => n.textContent);
    const rects = [...row0.querySelectorAll('td.m-net-target')].map(n => n.getBoundingClientRect());
    const losses0 = [...row0.querySelectorAll('.m-loss')].map(n => n.textContent);
    const normalPill = row0.querySelector('.net-pill[data-tone="normal"]');
    const normalDisplay = normalPill ? getComputedStyle(normalPill).display : 'none';
    const visibleAlert = document.querySelector('#network-placeholder .net-fleet .net-pill[data-tone="alert"]');
    const visibleOffline = document.querySelector('#network-placeholder .net-fleet .net-pill[data-tone="offline"]');
    return {
      rowCount: document.querySelectorAll('#network-placeholder .net-fleet tbody tr').length,
      isps,
      fourthWraps: rects.length === 4 && rects[3].top > rects[0].bottom - 2,
      losses0,
      normalDisplay,
      alertShown: Boolean(visibleAlert && getComputedStyle(visibleAlert).display !== 'none'),
      offlineShown: Boolean(visibleOffline && getComputedStyle(visibleOffline).display !== 'none'),
      overflow: document.documentElement.scrollWidth > window.innerWidth,
    };
  }, ID(0));

  assert.equal(layout.rowCount, 9);
  assert.deepEqual(layout.isps, ['华东电信', '华北联通', '华南移动', '香港 BGP']);
  assert.equal(layout.fourthWraps, true, '4th network target should wrap onto second row');
  assert.deepEqual(layout.losses0, ['丢包 1.5%']);
  assert.equal(layout.normalDisplay, 'none', 'normal machine hides status pill');
  assert.equal(layout.alertShown, true, 'alert status pill visible');
  assert.equal(layout.offlineShown, true, 'offline status pill visible');
  assert.equal(layout.overflow, false);

  // Search works on mobile network page
  await page.locator('#m-chrome-top [aria-label="搜索"]').click();
  await page.locator('#m-search-input').fill('阿姆斯特丹');
  await page.waitForFunction(() => document.querySelectorAll('#network-placeholder .net-fleet tbody tr').length === 1);
  assert.match(await page.locator('#m-chrome-top h1 small').textContent(), /1 \/ 9 台/);
  await page.locator('.m-search-clear').click();
  await page.waitForFunction(() => document.querySelectorAll('#network-placeholder .net-fleet tbody tr').length === 9);
  assert.deepEqual(errors, []);
});

test('mobile network detail: header, summary line, touch horizontal scrub without zoom, vertical swipe, heatmap tap tip', async t => {
  const {f, state} = await s2Fixture(t);
  const {page, errors} = await openContext(t, f, {hash: '#network'});
  await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).click();
  await page.waitForFunction(() => location.hash.startsWith('#network/'));
  await page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
  await page.locator('#network-placeholder .net-heat-cell').first().waitFor({state: 'visible'});
  await page.locator('#network-placeholder .net-chart-traffic svg').waitFor({state: 'visible'});

  // Header & summary line
  assert.equal(await page.locator('#m-chrome-top h1').textContent(), '洛杉矶 1');
  await page.locator('#m-chrome-top [data-m-go-detail]').waitFor({state: 'visible'});
  const sumText = await page.locator('#network-placeholder .m-sumline').textContent();
  assert.match(sumText, /网络评分\s*82/);
  assert.match(sumText, /门槛\s*200 \/ 400 ms/);
  assert.match(sumText, /30 天告警\s*0/);
  assert.equal(await page.locator('.net-range-meta').first().textContent(), '手指在图上滑动，看每一刻的数值');

  // Horizontal touch scrub shows tooltip and does NOT zoom
  const callsBefore = state.rangeCalls.length;
  const scrubRes = await page.evaluate(() => {
    const chart = document.querySelector('.net-chart-main');
    const r = chart.getBoundingClientRect();
    const y = r.top + r.height * 0.5;
    const x1 = r.left + r.width * 0.35;
    const x2 = r.left + r.width * 0.65;
    chart.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerId: 11, pointerType: 'touch', button: 0, clientX: x1, clientY: y}));
    chart.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, pointerId: 11, pointerType: 'touch', clientX: x2, clientY: y}));
    const tip = document.querySelector('.net-tooltip');
    const tipVisible = Boolean(tip && !tip.hidden && tip.textContent.trim().length > 0);
    const crossVisible = document.querySelector('.net-chart-main .net-cross')?.getAttribute('visibility') === 'visible';
    chart.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, pointerId: 11, pointerType: 'touch', button: 0, clientX: x2, clientY: y}));
    return {tipVisible, crossVisible, resetShown: Boolean(document.querySelector('[data-net-reset]'))};
  });
  assert.equal(scrubRes.tipVisible, true, 'touch scrub must show chart tooltip');
  assert.equal(scrubRes.crossVisible, true, 'touch scrub must show crosshair');
  assert.equal(scrubRes.resetShown, false, 'touch scrub must not trigger zoom on phone');
  assert.equal(state.rangeCalls.length, callsBefore, 'touch scrub must not fetch zoomed range');

  // Vertical swipe cancels scrub without keeping hover locked
  const vRes = await page.evaluate(() => {
    const chart = document.querySelector('.net-chart-main');
    const r = chart.getBoundingClientRect();
    const x = r.left + r.width * 0.5;
    chart.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerId: 12, pointerType: 'touch', button: 0, clientX: x, clientY: r.top + 80}));
    chart.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, pointerId: 12, pointerType: 'touch', clientX: x + 2, clientY: r.top + 110}));
    chart.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, pointerId: 12, pointerType: 'touch', button: 0, clientX: x + 2, clientY: r.top + 110}));
    const tip = document.querySelector('.net-tooltip');
    return {tipHidden: !tip || tip.hidden};
  });
  assert.equal(vRes.tipHidden, true, 'vertical touch swipe should cancel scrub');

  // Heatmap cell tap shows explanation tooltip
  const heatCell = page.locator('.net-heat-cell[title]').first();
  await heatCell.scrollIntoViewIfNeeded();
  await heatCell.click();
  await page.locator('.m-tip[role="tooltip"]').waitFor({state: 'visible'});
  assert.ok((await page.locator('.m-tip').textContent()).length > 5);

  // Top-right "设备详情" opens details with "< 网络" back button
  await page.locator('#m-chrome-top [data-m-go-detail]').click();
  await page.locator('#device-details[open]').waitFor({state: 'visible'});
  assert.equal(await page.locator('#device-details > .m-back').textContent(), '网络');
  await page.locator('#device-details > .m-back').click();
  await page.locator('#device-details').waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));
  assert.deepEqual(errors, []);
});

test('mobile device details: fullscreen, attention reasons, 6 tabs, browser back, sub-dialogs, jump to network & outbound scroll', async t => {
  const {f} = await s2Fixture(t);
  const {page, errors} = await openContext(t, f);

  // Open 阿姆斯特丹 (has disk_usage_alert 94% and outbound group at bottom of outbound list)
  await page.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).click();
  await page.locator('#device-details[open]').waitFor({state: 'visible'});

  // Fullscreen & attention reasons & jump buttons
  const meta = await page.evaluate(() => {
    const dlg = document.querySelector('#device-details');
    const r = dlg.getBoundingClientRect();
    const closeBtn = dlg.querySelector('.details-close');
    return {
      width: Math.round(r.width),
      height: Math.round(r.height),
      vpW: window.innerWidth,
      vpH: window.innerHeight,
      backText: dlg.querySelector(':scope > .m-back')?.textContent?.trim(),
      closeHidden: !closeBtn || getComputedStyle(closeBtn).display === 'none',
      whyText: dlg.querySelector('.m-why')?.textContent?.trim(),
      goButtons: [...dlg.querySelectorAll('.m-go button')].map(b => b.textContent.trim()),
    };
  });
  assert.equal(meta.width, meta.vpW);
  assert.equal(meta.height, meta.vpH);
  assert.equal(meta.backText, '设备');
  assert.equal(meta.closeHidden, true);
  assert.match(meta.whyText, /磁盘已用 94%/);
  assert.deepEqual(meta.goButtons, ['网络状态', '切换出站']);

  // Browser back closes details without exiting panel
  await page.goBack();
  await page.locator('#device-details').waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.pathname), '/');
  assert.equal(await page.locator('#agent-compact .compact-card').count(), 9);

  // Reopen and check all 6 tabs + zero overflow
  await page.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).click();
  await page.locator('#device-details[open]').waitFor({state: 'visible'});
  for (const tabKey of ['overview', 'resources', 'system', 'hardware', 'security', 'management']) {
    await page.locator('#details-tab-' + tabKey).click();
    await page.locator('#details-pane-' + tabKey).waitFor({state: 'visible'});
    await delay(120);
    const ov = await page.evaluate(() => ({
      doc: document.documentElement.scrollWidth - window.innerWidth,
      dlg: document.querySelector('#device-details').scrollWidth - window.innerWidth,
      body: document.querySelector('#device-details .details-body').scrollWidth - document.querySelector('#device-details .details-body').clientWidth,
    }));
    assert.ok(ov.doc <= 1 && ov.dlg <= 1 && ov.body <= 1, `tab ${tabKey} overflow: ${JSON.stringify(ov)}`);
  }

  // Check sub-dialogs opened from details: plan editor, renewal, remove/delete
  await page.locator('#details-tab-overview').click();
  await page.locator('#device-details [data-focus-key="detail-plan"]').click();
  await page.locator('#plan-dialog[open]').waitFor({state: 'visible'});
  assert.ok(await page.evaluate(() => document.querySelector('#plan-dialog').getBoundingClientRect().width <= window.innerWidth));
  await page.locator('#plan-dismiss').click();
  await page.locator('#plan-dialog').waitFor({state: 'hidden'});

  await page.locator('#device-details [data-focus-key="detail-renewal"]').click();
  await page.locator('#renewal-dialog[open]').waitFor({state: 'visible'});
  assert.ok(await page.evaluate(() => document.querySelector('#renewal-dialog').getBoundingClientRect().width <= window.innerWidth));
  await page.locator('#renewal-dismiss').click();
  await page.locator('#renewal-dialog').waitFor({state: 'hidden'});

  await page.locator('#details-tab-management').click();
  await page.locator('#device-details .delete-agent').click();
  await page.locator('#remove-agent-dialog[open]').waitFor({state: 'visible'});
  assert.ok(await page.evaluate(() => document.querySelector('#remove-agent-dialog').getBoundingClientRect().width <= window.innerWidth));
  await page.locator('#remove-agent-cancel').click();
  await page.locator('#remove-agent-dialog').waitFor({state: 'hidden'});

  // Jump from details -> 网络状态, then Back returns to Devices
  await page.locator('#details-tab-overview').click();
  await page.locator('#device-details [data-m-go="network"]').click();
  await page.locator('#device-details').waitFor({state: 'hidden'});
  await page.waitForFunction(id => location.hash === '#network/' + id, ID(8));
  await page.goBack();
  await page.waitForFunction(() => location.hash === '' || location.hash === '#');

  // Jump from details -> 切换出站 scrolls directly to that device
  await page.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).click();
  await page.locator('#device-details[open]').waitFor({state: 'visible'});
  await page.locator('#device-details [data-m-go="outbounds"]').click();
  await page.locator('#device-details').waitFor({state: 'hidden'});
  await page.waitForFunction(id => location.hash === '#outbounds/' + id, ID(8));
  await page.locator(`#m-outbounds-page .m-box[data-agent-id="${ID(8)}"]`).waitFor({state: 'visible'});
  await delay(120);
  const targetRect = await page.evaluate(id => {
    const el = document.querySelector(`#m-outbounds-page .m-box[data-agent-id="${id}"]`);
    const r = el.getBoundingClientRect();
    return {top: r.top, bottom: r.bottom, vh: window.innerHeight};
  }, ID(8));
  assert.ok(targetRect.top >= 0 && targetRect.top < targetRect.vh, `expected target device in viewport, got ${JSON.stringify(targetRect)}`);
  assert.deepEqual(errors, []);
});

test('iPad touch layout: 820 portrait 2-col cards, untruncated price, >=44px targets, >=12.5px small text, tap tips, 1180 landscape', async t => {
  const {f} = await s2Fixture(t);
  const {page, errors} = await openContext(t, f, {width: 820, height: 1180, dpr: 1.5, isMobile: true, hasTouch: true, viewMode: 'cards'});
  await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
  await page.waitForFunction(() => {
    const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
      const r = el.getBoundingClientRect();
      return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
    });
    return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
  });

  const metrics = await page.evaluate(() => {
    const cards = [...document.querySelectorAll('#agents .agent-card')];
    const r0 = cards[0].getBoundingClientRect();
    const r1 = cards[1].getBoundingClientRect();
    const r2 = cards[2].getBoundingClientRect();
    const twoCol = Math.abs(r0.top - r1.top) < 2 && r1.left > r0.right - 2 && r2.top > r0.bottom - 2;
    const priceEl = cards[0].querySelector('.edit-plan .c7-money-main');
    const priceTruncated = priceEl.scrollWidth > priceEl.clientWidth + 1;
    const sideEl = cards[0].querySelector('.edit-plan .c7-money-side');
    const hideHidden = sideEl ? getComputedStyle(sideEl).fontSize === '0px' : false;

    const btnSelectors = [
      '#dashboard-toolbar #dashboard-sort',
      '#dashboard-toolbar #dashboard-direction',
      '#dashboard-panel #panel-collapse',
      '#dashboard-panel #panel-search-open',
      '.agent-card .c7-flip',
      '.agent-card .c7-detail',
      '.agent-card .nq7-head button',
      '.agent-card .selector-trigger',
      '.agent-card .c7-foot2 > button',
    ];
    const smallButtons = [];
    for (const sel of btnSelectors) {
      const node = document.querySelector(sel);
      if (!node || getComputedStyle(node).display === 'none') continue;
      const b = node.getBoundingClientRect();
      if (b.height < 43.5 || b.width < 43.5) smallButtons.push({sel, w: Math.round(b.width), h: Math.round(b.height)});
    }
    const smallTexts = [];
    for (const sel of ['.agent-card .c7-sub', '.agent-card .nq7-sub', '.agent-card .status-tag']) {
      const node = document.querySelector(sel);
      if (!node) continue;
      const px = parseFloat(getComputedStyle(node).fontSize);
      if (px < 12.4) smallTexts.push({sel, px});
    }
    return {twoCol, priceTruncated, hideHidden, smallButtons, smallTexts, overflow: document.documentElement.scrollWidth > window.innerWidth};
  });

  assert.equal(metrics.twoCol, true, 'iPad 820 portrait must render 2 full-card columns');
  assert.equal(metrics.priceTruncated, false, 'iPad 820 card price must not truncate');
  assert.equal(metrics.hideHidden, true, 'iPad 820 hides redundant edit-plan text label');
  assert.deepEqual(metrics.smallButtons, [], `iPad buttons smaller than 44x44: ${JSON.stringify(metrics.smallButtons)}`);
  assert.deepEqual(metrics.smallTexts, [], `iPad small text < 12.5px: ${JSON.stringify(metrics.smallTexts)}`);
  assert.equal(metrics.overflow, false);

  // Tap-to-show tooltips on iPad touch (.nq7-b block and DISK alert ring)
  await page.locator('.agent-card .nq7-b[data-i]').first().click();
  await page.locator('.nq7-tip:not([hidden])').first().waitFor({state: 'visible'});
  await page.locator('#dashboard-main').click({position: {x: 4, y: 4}});
  await page.waitForFunction(() => [...document.querySelectorAll('.nq7-tip')].every(n => n.hidden));

  const diskRing = page.locator('.agent-card', {hasText: '阿姆斯特丹'}).locator('.c7-ring').nth(2);
  await diskRing.scrollIntoViewIfNeeded();
  await diskRing.click();
  await page.locator('.disk-alert-tip').waitFor({state: 'visible'});
  assert.deepEqual(errors, []);

  // Landscape 1180x820 check
  const {page: land, errors: landErr} = await openContext(t, f, {width: 1180, height: 820, dpr: 1.5, isMobile: true, hasTouch: true, viewMode: 'cards'});
  await land.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
  const landMetrics = await land.evaluate(() => {
    const cards = [...document.querySelectorAll('#agents .agent-card')];
    const widths = cards.slice(0, 3).map(c => Math.round(c.getBoundingClientRect().width));
    return {widths, overflow: document.documentElement.scrollWidth > window.innerWidth};
  });
  assert.equal(landMetrics.overflow, false);
  assert.ok(landMetrics.widths.every(w => w >= 300), `iPad 1180 cards too narrow: ${JSON.stringify(landMetrics.widths)}`);
  assert.deepEqual(landErr, []);
});

test('no horizontal overflow across 360, 390, and 430 widths on network, network detail, and device details', async t => {
  const {f} = await s2Fixture(t, {customFour: true});
  for (const width of [360, 390, 430]) {
    const {page, errors} = await openContext(t, f, {width, height: 844, hash: '#network'});
    await page.locator('#network-placeholder .net-fleet tbody tr').first().waitFor({state: 'visible'});
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${width}px #network overflowed`);

    await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).click();
    await page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
    await page.locator('#network-placeholder .net-heat-cell').first().waitFor({state: 'visible'});
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${width}px #network/<id> overflowed`);

    await page.locator('#m-chrome-top [data-m-go-detail]').click();
    await page.locator('#device-details[open]').waitFor({state: 'visible'});
    for (const tabKey of ['overview', 'resources', 'system', 'hardware', 'security', 'management']) {
      await page.locator('#details-tab-' + tabKey).click();
      await delay(80);
      const ov = await page.evaluate(() => Math.max(
        document.documentElement.scrollWidth - window.innerWidth,
        document.querySelector('#device-details').scrollWidth - window.innerWidth
      ));
      assert.ok(ov <= 1, `${width}px detail tab ${tabKey} overflowed by ${ov}px`);
    }
    assert.deepEqual(errors, []);
  }
});

test('capture 12 deliverable screenshots (dark and light)', {
  skip: !process.env.V220_GM_S2_SHOTS || !process.env.BT_OUT,
  timeout: 180000,
}, async t => {
  const out = process.env.BT_OUT;
  const {f} = await s2Fixture(t);
  for (const theme of ['dark', 'light']) {
    // 1. Mobile network list
    {
      const {page, errors} = await openContext(t, f, {width: 390, height: 844, dpr: 2, theme, hash: '#network'});
      await page.locator('#network-placeholder .net-fleet tbody tr').first().waitFor({state: 'visible'});
      await delay(200);
      await page.screenshot({path: path.join(out, `network-${theme}.png`), animations: 'disabled'});

      // 2. Mobile network detail (finger pressed on chart)
      await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).click();
      await page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
      await page.locator('#network-placeholder .net-heat-cell').first().waitFor({state: 'visible'});
      await delay(250);
      await page.evaluate(() => {
        const chart = document.querySelector('.net-chart-main');
        const r = chart.getBoundingClientRect();
        const x = r.left + r.width * 0.62, y = r.top + r.height * 0.48;
        chart.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerId: 9, pointerType: 'touch', button: 0, clientX: x, clientY: y}));
        chart.dispatchEvent(new PointerEvent('pointermove', {bubbles: true, pointerId: 9, pointerType: 'touch', clientX: x + 8, clientY: y}));
      });
      await page.locator('.net-tooltip').waitFor({state: 'visible'});
      await delay(100);
      await page.screenshot({path: path.join(out, `network-detail-${theme}.png`), animations: 'disabled'});
      assert.deepEqual(errors, []);
    }
    // 3 & 4. Mobile device detail overview + management
    {
      const {page, errors} = await openContext(t, f, {width: 390, height: 844, dpr: 2, theme});
      await page.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).click();
      await page.locator('#device-details[open]').waitFor({state: 'visible'});
      await delay(250);
      await page.screenshot({path: path.join(out, `detail-overview-${theme}.png`), animations: 'disabled'});

      await page.locator('#details-tab-management').click();
      await delay(200);
      await page.screenshot({path: path.join(out, `detail-management-${theme}.png`), animations: 'disabled'});
      assert.deepEqual(errors, []);
    }
    // 5. iPad portrait 820x1180
    {
      const {page, errors} = await openContext(t, f, {width: 820, height: 1180, dpr: 1.5, isMobile: true, hasTouch: true, theme, viewMode: 'cards'});
      await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
      await page.waitForFunction(() => {
        const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
          const r = el.getBoundingClientRect();
          return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
        });
        return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
      });
      await delay(200);
      await page.screenshot({path: path.join(out, `ipad-portrait-${theme}.png`), animations: 'disabled'});
      assert.deepEqual(errors, []);
    }
    // 6. iPad landscape 1180x820
    {
      const {page, errors} = await openContext(t, f, {width: 1180, height: 820, dpr: 1.5, isMobile: true, hasTouch: true, theme, viewMode: 'cards'});
      await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
      await page.waitForFunction(() => {
        const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
          const r = el.getBoundingClientRect();
          return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
        });
        return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
      });
      await delay(200);
      await page.screenshot({path: path.join(out, `ipad-landscape-${theme}.png`), animations: 'disabled'});
      assert.deepEqual(errors, []);
    }
  }
});

test('desktop 1440 screenshots are pixel-identical before and after', {
  skip: !process.env.V220_GM_S2_BASE,
  timeout: 240000,
}, async t => {
  const out = process.env.BT_OUT;
  const checkout = fs.mkdtempSync(path.join(os.tmpdir(), 'v220-gm2-base-'));
  t.after(() => fs.rmSync(checkout, {recursive: true, force: true}));
  const archive = execFileSync('git', ['archive', process.env.V220_GM_S2_BASE, 'web/static'], {maxBuffer: 32 * 1024 * 1024});
  execFileSync('tar', ['-x', '-C', checkout], {input: archive});

  const pages = [
    ['home', '', '.agent-card'],
    ['network', '#network', '#network-placeholder .net-fleet tbody tr'],
    ['network-detail', '#network/' + ID(0), '#network-placeholder .net-chart-main svg'],
    ['outbounds', '#outbounds/' + ID(0), '.ob-stage .ob-node'],
    ['sessions', '#sessions', '#sessions-list li'],
  ];

  const beforeShots = new Map();
  const report = {};
  for (const [ver, source] of [['before', path.join(checkout, 'web/static')], ['after', root]]) {
    const {f} = await s2Fixture(t, {source});
    const ctx = await browser.newContext({
      viewport: {width: 1440, height: 1000},
      deviceScaleFactor: 1,
      hasTouch: false,
      colorScheme: 'dark',
      locale: 'zh-CN',
      timezoneId: 'Asia/Shanghai',
      reducedMotion: 'reduce',
    });
    t.after(() => ctx.close());
    const page = await ctx.newPage();
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on('pageerror', err => errors.push(err.message));
    await page.clock.setFixedTime(NOW);
    await page.addInitScript(() => {
      try {
        localStorage.setItem('404-probe.theme.v1', 'dark');
        localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
      } catch {}
    });

    for (const [pageName, hash, waitSel] of pages) {
      const key = `desktop-1440-${pageName}`;
      await page.goto(f.base + '/' + hash, {waitUntil: 'load'});
      await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
      await page.locator('#stream.live').waitFor({state: 'attached', timeout: 5000}).catch(() => {});
      await page.locator(waitSel).first().waitFor({state: 'visible'});
      if (pageName === 'home') {
        await page.waitForFunction(() => {
          const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
            const r = el.getBoundingClientRect();
            return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
          });
          return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
        });
        await page.waitForTimeout(200);
        // Re-navigate once after initial assets & SSE warm so Skia composites #stream identically.
        await page.goto(f.base + '/', {waitUntil: 'load'});
        await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
        await page.locator('#stream.live').waitFor({state: 'attached', timeout: 5000}).catch(() => {});
        await page.waitForFunction(() => {
          const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
            const r = el.getBoundingClientRect();
            return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
          });
          return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
        });
        await page.waitForTimeout(150);
      } else if (pageName === 'network-detail') {
        await page.locator('#network-placeholder .net-heat-cell').first().waitFor({state: 'visible'});
        await page.locator('#network-placeholder .net-chart-traffic svg').waitFor({state: 'visible'});
        await page.waitForTimeout(150);
      } else {
        await page.waitForTimeout(150);
      }
      await page.mouse.move(0, 0);
      await page.evaluate(async () => {
        document.activeElement?.blur();
        scrollTo(0, 0);
        if (document.fonts && document.fonts.ready) await document.fonts.ready;
        await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      });
      const buf = await page.screenshot({animations: 'disabled', path: out ? path.join(out, `${ver}-${key}.png`) : undefined});
      if (ver === 'before') beforeShots.set(key, buf);
      else report[key] = await comparePng(beforeShots.get(key), buf);
    }

    // Also check desktop 1440 Device Details modal pixel identity
    await page.goto(f.base + '/', {waitUntil: 'load'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
    await page.locator('.agent-card', {hasText: '阿姆斯特丹'}).locator('.detail-toggle').click();
    await page.locator('#device-details[open]').waitFor({state: 'visible'});
    await page.waitForTimeout(200);
    await page.mouse.move(0, 0);
    await page.evaluate(async () => {
      document.activeElement?.blur();
      if (document.fonts && document.fonts.ready) await document.fonts.ready;
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
    });
    const detailBuf = await page.screenshot({animations: 'disabled', path: out ? path.join(out, `${ver}-desktop-1440-details.png`) : undefined});
    if (ver === 'before') beforeShots.set('desktop-1440-details', detailBuf);
    else report['desktop-1440-details'] = await comparePng(beforeShots.get('desktop-1440-details'), detailBuf);

    assert.deepEqual(errors, []);
    await ctx.close();
  }
  if (out) fs.writeFileSync(path.join(out, 'desktop-1440-diff.json'), JSON.stringify(report, null, 2) + '\n');
  console.log('Desktop 1440 pixel diff:', JSON.stringify(report));
  for (const [key, diff] of Object.entries(report)) {
    assert.equal(diff.significant, 0, `${key} had ${diff.significant} significant changed pixels (maxDelta=${diff.maxDelta})`);
  }
});

test('S3: network UI Back, same-page jump from device details, and press-guarded network list', async t => {
  const {f} = await s2Fixture(t);
  const {page, errors} = await openContext(t, f, {width: 390, height: 844});

  // Network list -> detail -> UI Back -> browser Back goes to Devices (no loop).
  await page.locator('#m-tabs [data-m-tab="network"]').tap();
  await page.locator('#network-placeholder .net-fleet tbody tr').first().waitFor({state: 'visible'});
  await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).tap();
  await page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
  await page.locator('.m-top .m-back').tap();
  await page.waitForFunction(() => location.hash === '#network');
  await page.goBack();
  await page.waitForFunction(() => location.hash === '');

  // Network detail -> Device details -> 网络状态 (same device) -> closes details without extra history -> browser Back returns to #network.
  await page.locator('#m-tabs [data-m-tab="network"]').tap();
  await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).tap();
  await page.locator('#m-chrome-top [data-m-go-detail]').tap();
  await page.locator('#device-details[open]').waitFor({state: 'visible'});
  await page.locator('#device-details [data-m-go="network"]').tap();
  await page.locator('#device-details').waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));
  await page.goBack();
  await page.waitForFunction(() => location.hash === '#network');

  // Deep link to #network/<id> -> UI Back replaces to #network without adding history.
  const direct = await openContext(t, f, {width: 390, height: 844, hash: '#network/' + ID(0)});
  await direct.page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
  const lenBefore = await direct.page.evaluate(() => history.length);
  await direct.page.locator('.m-top .m-back').tap();
  await direct.page.waitForFunction(() => location.hash === '#network');
  assert.equal(await direct.page.evaluate(() => history.length), lenBefore);

  // Network list press guard: holding a row while filterView changes preserves click.
  const row = page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(1)}"]`);
  await row.scrollIntoViewIfNeeded();
  const box = await row.boundingBox();
  const orig = await row.elementHandle();
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  f.state.items[3].name = '香港 1改';
  await page.evaluate(async () => {
    await dashboardData.reload();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  assert.equal(await orig.evaluate(n => n.isConnected), true, 'network row must stay connected while held');
  await page.mouse.up();
  await page.waitForFunction(id => location.hash === '#network/' + id, ID(1));
  assert.deepEqual(errors, []);
  assert.deepEqual(direct.errors, []);
});

test('S3: phone device details header wraps without clipping, and iPad cards show full Debian 13.6 and quota text', async t => {
  const {f} = await s2Fixture(t);

  // Phone 390 device details header system info line wraps without truncation.
  const {page: phone, errors: phoneErr} = await openContext(t, f, {width: 390, height: 844});
  await phone.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).tap();
  await phone.locator('#device-details[open]').waitFor({state: 'visible'});
  const noteCheck = await phone.evaluate(() => {
    const el = document.querySelector('#device-details .details-identity > .details-note');
    const style = getComputedStyle(el);
    return {
      text: el.textContent,
      whiteSpace: style.whiteSpace,
      overflowX: el.scrollWidth > el.clientWidth + 1,
      rightClip: el.getBoundingClientRect().right > window.innerWidth + 1,
    };
  });
  assert.ok(noteCheck.text.includes('运行 18 天'), noteCheck.text);
  assert.equal(noteCheck.overflowX, false, `details header note clipped: ${JSON.stringify(noteCheck)}`);
  assert.equal(noteCheck.rightClip, false, `details header note overflows viewport: ${JSON.stringify(noteCheck)}`);
  assert.deepEqual(phoneErr, []);

  // iPad 820 portrait & 1180 landscape full cards: Debian 13.6 and 已用 120 GB / 1 TB are not truncated.
  for (const [label, width, height] of [['ipad-820', 820, 1180], ['ipad-1180', 1180, 820]]) {
    const {page, errors} = await openContext(t, f, {width, height, dpr: 1.5, isMobile: true, hasTouch: true, viewMode: 'cards'});
    await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
    const check = await page.evaluate(() => {
      const cards = [...document.querySelectorAll('#agents .agent-card')];
      const sysClipped = [];
      const quotaClipped = [];
      for (const c of cards.slice(0, 6)) {
        const name = c.querySelector('h2')?.textContent?.trim() || '';
        const sys = c.querySelector('.c7-system');
        if (sys && sys.scrollWidth > sys.clientWidth + 1) {
          sysClipped.push({name, text: sys.textContent, sw: Math.round(sys.scrollWidth), cw: Math.round(sys.clientWidth)});
        }
        const q = c.querySelector('.c7-quota-left');
        if (q && q.scrollWidth > q.clientWidth + 1) {
          quotaClipped.push({name, text: q.textContent, sw: Math.round(q.scrollWidth), cw: Math.round(q.clientWidth)});
        }
      }
      return {sysClipped, quotaClipped, overflow: document.documentElement.scrollWidth > window.innerWidth};
    });
    assert.equal(check.overflow, false, `${label} horizontal overflow`);
    assert.deepEqual(check.sysClipped, [], `${label} Debian 13.6 truncated: ${JSON.stringify(check.sysClipped)}`);
    assert.deepEqual(check.quotaClipped, [], `${label} quota text truncated: ${JSON.stringify(check.quotaClipped)}`);
    assert.deepEqual(errors, []);
  }
});

test('S4: browser Back/Forward restores device details tab without empty steps, reload restores details, and address bar escape works', async t => {
  const {f} = await s2Fixture(t);
  const {page, errors} = await openContext(t, f, {width: 390, height: 844});
  const details = page.locator('#device-details');

  // Case 2: Network list -> Network detail -> Device details (switch to Management tab) -> Back -> Forward -> Back.
  await page.locator('#m-tabs [data-m-tab="network"]').tap();
  await page.locator('#network-placeholder .net-fleet tbody tr').first().waitFor({state: 'visible'});
  await page.locator(`#network-placeholder .net-fleet tr[data-net-agent="${ID(0)}"]`).tap();
  await page.locator('#network-placeholder .net-chart-main svg').waitFor({state: 'visible'});
  await page.locator('#m-chrome-top [data-m-go-detail]').tap();
  await details.waitFor({state: 'visible'});
  const lenBeforeTab = await page.evaluate(() => history.length);
  await page.locator('#details-tab-management').tap();
  await page.waitForFunction(() => document.querySelector('#details-tab-management')?.getAttribute('aria-selected') === 'true');
  assert.equal(await page.evaluate(() => history.length), lenBeforeTab, 'switching tabs must replaceState, not pushState');

  await page.goBack();
  await details.waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));

  await page.goForward();
  await details.waitFor({state: 'visible'});
  assert.equal(await page.locator('#details-tab-management').getAttribute('aria-selected'), 'true', 'Forward must restore active details tab');

  await page.goBack();
  await details.waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));

  // Case 3: Reload while inside Device Details -> restores details -> browser Back closes details.
  await page.goForward();
  await details.waitFor({state: 'visible'});
  await page.reload({waitUntil: 'domcontentloaded'});
  await details.waitFor({state: 'visible'});
  assert.equal(await page.locator('#details-tab-management').getAttribute('aria-selected'), 'true', 'reload must restore active details tab');
  await page.goBack();
  await details.waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));

  // Case 4: Open Device Details -> address bar changes to #sessions -> browser Back returns to Device Details -> Back closes it.
  await page.locator('#m-chrome-top [data-m-go-detail]').tap();
  await details.waitFor({state: 'visible'});
  await page.goto(`${f.base}/#sessions`);
  await details.waitFor({state: 'hidden'});
  await page.locator('#sessions-list li').first().waitFor({state: 'visible'});
  await page.goBack();
  await details.waitFor({state: 'visible'});
  assert.equal(await page.evaluate(() => location.hash), '#network/' + ID(0));
  await page.goBack();
  await details.waitFor({state: 'hidden'});

  // Deleted device: reloading a history entry whose device no longer exists does not open details or throw.
  await page.locator('#m-chrome-top [data-m-go-detail]').tap();
  await details.waitFor({state: 'visible'});
  const removed = f.state.items.shift();
  t.after(() => { if (removed) f.state.items.unshift(removed); });
  await page.reload({waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  await delay(200);
  assert.equal(await details.isVisible(), false, 'deleted device must not open details on reload');
  assert.deepEqual(errors, []);
});

test('capture S3 4 dark deliverable screenshots', {
  skip: !process.env.V220_GM_S3_SHOTS || !process.env.BT_OUT,
  timeout: 180000,
}, async t => {
  const out = process.env.BT_OUT;
  const {f} = await s2Fixture(t, {includePaused: true});
  // 1. Filter sheet (dark)
  {
    const {page, errors} = await openContext(t, f, {width: 390, height: 844, dpr: 2, theme: 'dark'});
    await page.locator('.m-top [aria-label="筛选和排序"]').tap();
    await page.locator('#m-sheet-filter.open').waitFor({state: 'visible'});
    await delay(250);
    await page.screenshot({path: path.join(out, 'filter-sheet-dark.png'), animations: 'disabled'});
    assert.deepEqual(errors, []);
  }
  // 2. Device detail overview (dark)
  {
    const {page, errors} = await openContext(t, f, {width: 390, height: 844, dpr: 2, theme: 'dark'});
    await page.locator('#agent-compact .compact-card', {hasText: '阿姆斯特丹'}).tap();
    await page.locator('#device-details[open]').waitFor({state: 'visible'});
    await delay(250);
    await page.screenshot({path: path.join(out, 'detail-overview-dark.png'), animations: 'disabled'});
    assert.deepEqual(errors, []);
  }
  // 3. iPad portrait home (dark)
  {
    const {page, errors} = await openContext(t, f, {width: 820, height: 1180, dpr: 1.5, isMobile: true, hasTouch: true, theme: 'dark', viewMode: 'cards'});
    await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
    await page.waitForFunction(() => {
      const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
        const r = el.getBoundingClientRect();
        return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
      });
      return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
    });
    await delay(200);
    await page.screenshot({path: path.join(out, 'ipad-portrait-dark.png'), animations: 'disabled'});
    assert.deepEqual(errors, []);
  }
  // 4. iPad landscape home (dark)
  {
    const {page, errors} = await openContext(t, f, {width: 1180, height: 820, dpr: 1.5, isMobile: true, hasTouch: true, theme: 'dark', viewMode: 'cards'});
    await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
    await page.waitForFunction(() => {
      const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
        const r = el.getBoundingClientRect();
        return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
      });
      return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
    });
    await delay(200);
    await page.screenshot({path: path.join(out, 'ipad-landscape-dark.png'), animations: 'disabled'});
    assert.deepEqual(errors, []);
  }
});
