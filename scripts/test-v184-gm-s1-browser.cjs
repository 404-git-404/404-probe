// v1.8.4 GM-S1 unit & browser acceptance suite (synthetic fixtures, production CSP enabled):
// Covers:
// 1. Plan item 5: per-axis logarithmic radar chart (0..100 positions, 25/50/75/100 rings without numbers,
//    corner "name pos", 3-line hover tooltip with position/measured/points, missing axis handling, bottom caption).
// 2. Plan item 4: container hardware display (threads-only CPU spec, filter unmounted physical disks on hardware
//    panel + dashboard card/list counts, root partition fallback table, storage pool note; non-container unchanged).
// 3. Plan item 7 (frontend): alert reason text with first_reason (3 combinations + missing field fallback).
// 4. Plan item 8: left sidebar single-select items (全部分组, custom group, 需要关注, 7 天内续费) always select &
//    navigate when outside Devices page, and only toggle off when already on Devices page.
// Set V184_GM_S1_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {MACHINES, buildBenchmark} = require('./lib/v182-benchmark-fixture.cjs');
const HardwarePanel = require('../web/static/hardware-panel.js');
const DashboardModel = require('../web/static/dashboard-model.js');
const Card = require('../web/static/card.js');
const NetworkStatus = require('../web/static/network-status.js');

const screensDir = process.env.V184_GM_S1_SCREENS || '';
const STATIC = path.resolve(__dirname, '../web/static');
const PROD_CSP = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";

const MINUTE = 60000;
const HOUR = 3600000;
const DAY = 24 * HOUR;
const GiB = 2 ** 30;
const NOW = Date.UTC(2026, 11, 15, 12, 0);

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name, locator = null, options = {}) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, `${name}.png`);
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled', ...options});
  else await page.screenshot({path: outPath, animations: 'disabled', ...options});
}

// ============================================================================
// Unit tests
// ============================================================================
test('v1.8.4 GM-S1 unit: per-axis radar position conversion, clamping, and missing items', () => {
  const pos = HardwarePanel.radarPosition;
  const frac = HardwarePanel.radarRadiusFraction;

  // Known values from v1.8.4 task spec & mockup
  assert.equal(Math.round(pos('cpu_single', 1.04)), 91, 'cpu_single ratio 1.04 -> ~91');
  assert.equal(Math.round(pos('mem_size', 0.96)), 39, 'mem_size ratio 0.96 -> ~39');

  // Memory capacity doubling step (+10 per doubling: 256MiB=0, 1G=20, 2G=30, 4G=40, 8G=50, 32G=70, 256G=100)
  assert.ok(Math.abs(pos('mem_size', 1 / 16) - 0) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 0.25) - 20) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 0.5) - 30) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 1) - 40) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 2) - 50) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 8) - 70) < 1e-9);
  assert.ok(Math.abs(pos('mem_size', 64) - 100) < 1e-9);

  // All 6 ranges: exact min -> 0, exact max -> 100, below min -> 0, above max -> 100
  const ranges = {
    cpu_multi: {min: 0.05, max: 64}, mem_size: {min: 1 / 16, max: 64},
    memory: {min: 1 / 20.51, max: 300 / 20.51}, cpu_single: {min: 0.1, max: 1.3},
    disk_random: {min: 0.01, max: 30}, disk_seq: {min: 0.02, max: 20},
  };
  assert.deepEqual(HardwarePanel.RADAR_RANGES, ranges);
  for (const [key, {min, max}] of Object.entries(ranges)) {
    assert.equal(pos(key, min), 0, `${key} min -> 0`);
    assert.equal(pos(key, min * 0.1), 0, `${key} below min clamps to 0`);
    assert.equal(pos(key, 0), 0, `${key} zero clamps to 0`);
    assert.equal(pos(key, max), 100, `${key} max -> 100`);
    assert.equal(pos(key, max * 5), 100, `${key} above max clamps to 100`);
    assert.equal(frac(key, max), 1, `${key} max radius -> 1`);
    assert.equal(frac(key, min), 0, `${key} min radius -> 0`);
  }

  // Missing / non-finite / unknown axis
  assert.equal(pos('cpu_single', null), null);
  assert.equal(pos('cpu_single', undefined), null);
  assert.equal(pos('cpu_single', NaN), null);
  assert.equal(pos('unknown_axis', 1), null);
  assert.equal(frac('cpu_single', null), 0);
  assert.equal(frac('disk_random', null), 0);
  const none = HardwarePanel.resolveRadarAxes();
  assert.deepEqual(none.map(a => a.ratio), [null, null, null, null, null, null]);
  const partial = HardwarePanel.resolveRadarAxes({radar: [
    {key: 'cpu_single', points: 1040, ratio: 1.0404},
    {key: 'disk_random', points: 0, ratio: 0.0003},
    {key: 'disk_seq', points: null, ratio: null},
  ]});
  assert.equal(partial.length, 6, 'omitted axes keep their spokes');
  assert.equal(partial.find(a => a.key === 'cpu_single').ratio, 1.04);
  assert.equal(pos('disk_random', partial.find(a => a.key === 'disk_random').ratio), 0);
  assert.equal(partial.find(a => a.key === 'disk_seq').ratio, null);
});

test('v1.8.4 GM-S1 unit: container vs non-container disk count labels and card model', () => {
  const baseState = {cpu_percent: 12, ram_percent: 30, disk_percent: 15, disk_used: 15.5 * GiB, disk_total: 100 * GiB};

  // Non-container: unchanged
  const vmOneUnused = {online: true, disk_count: 1, unused_disk_count: 1, state: baseState};
  assert.equal(DashboardModel.isContainerAgent(vmOneUnused), false);
  assert.equal(DashboardModel.diskCountLabel(vmOneUnused), '1 块（1 块未用）');

  const vmTwoOneUnused = {online: true, disk_count: 2, unused_disk_count: 1, state: baseState};
  assert.equal(DashboardModel.diskCountLabel(vmTwoOneUnused), '2 块（1 块未用）');
  const vmCard = Card.machineView(vmTwoOneUnused);
  assert.equal(vmCard.rings[2].diskCountText, '2 块（1 块未用）');
  assert.equal(vmCard.rings[2].diskCount, 2);

  // Container flagged via host_health.disk.container (dashboard summary before detail hydration)
  const ctDash1 = {
    online: true, disk_count: 1, unused_disk_count: 1,
    state: {...baseState, host_health: {disk: {status: 'unknown', container: true}}},
  };
  assert.equal(DashboardModel.isContainerAgent(ctDash1), true);
  assert.equal(DashboardModel.diskCountLabel(ctDash1), '');
  const ctCard1 = Card.machineView(ctDash1);
  assert.equal(ctCard1.rings[2].diskCountText, '');
  assert.equal(ctCard1.rings[2].diskCount, 0);
  assert.doesNotMatch(ctCard1.rows[2].value, /未用|块/);

  // Card and list use the same summary data, even after detail hydration.
  const ctDash3 = {...ctDash1, disk_count: 3};
  assert.equal(DashboardModel.diskCountLabel(ctDash3), '2 块');
  assert.equal(Card.machineView(ctDash3).rings[2].diskCount, 2);

  for (const disk of [undefined, {container: false}, {container: 'true'}]) {
    const legacy = {
      ...vmTwoOneUnused,
      hardware: {cpu_host: true, details: {virtualization: 'lxc', physical_disks: []}},
      system_checks: {virtualization: 'container'},
      state: {...baseState, host_health: {disk}},
    };
    assert.equal(DashboardModel.isContainerAgent(legacy), false);
    assert.equal(DashboardModel.diskCountLabel(legacy), '2 块（1 块未用）');
    assert.equal(Card.machineView(legacy).rings[2].diskCountText, '2 块（1 块未用）');
  }
});

test('v1.8.4 CX review: detail container flags and root-only disk data', () => {
  for (const virtualization of ['kvm', '', 'container', 'lxc', 'docker']) {
    assert.equal(HardwarePanel.isContainerHardware({cpu_host: false, virtualization}), false);
    assert.equal(HardwarePanel.isContainerHardware({virtualization}), false);
  }
  assert.equal(HardwarePanel.isContainerHardware({cpu_host: false, benchmark: {container: true}}), false);
  assert.equal(HardwarePanel.isContainerHardware({cpu_host: true}), true);
  assert.equal(HardwarePanel.isContainerHardware({container: true}), true);
  assert.equal(HardwarePanel.isContainerHardware({benchmark: {container: true}}), true);
  assert.equal(HardwarePanel.isContainerHardware(), false);

  const dataDisk = {mount: '/data', fs: 'ext4', total: 600, used: 200};
  const rootDisk = {mount: '/', fs: 'btrfs', total: 100, used: 20};
  const root = HardwarePanel.findContainerRootDisk;
  assert.equal(root({disks: [dataDisk]}, new Map([['/data', {total: 600, used: 200}]])), null);
  assert.deepEqual(root({disks: [dataDisk]}, new Map([['/', {total: 110, used: 0}]])),
    {mount: '/', fs: '—', total: 110, used: 0});
  assert.deepEqual(root({disks: [dataDisk, rootDisk]}, new Map([['/', {total: 110, used: 0}]])),
    {mount: '/', fs: 'btrfs', total: 110, used: 0});
  assert.deepEqual(root({disks: [dataDisk, rootDisk]}, new Map()),
    {mount: '/', fs: 'btrfs', total: 100, used: 20});
});

test('v1.8.4 GM-S1 unit: alertReasonLabel handles first_reason combinations and missing field', () => {
  const lbl = NetworkStatus.alertReasonLabel;
  assert.equal(lbl({first_reason: 'latency_failure', reason: 'loss'}), '延迟 / 失败 → 丢包');
  assert.equal(lbl({first_reason: 'loss', reason: 'loss'}), '丢包');
  assert.equal(lbl({first_reason: 'latency_failure', reason: 'latency_failure'}), '延迟 / 失败');
  assert.equal(lbl({first_reason: 'loss', reason: 'latency_failure'}), '延迟 / 失败');
  // Legacy Server without first_reason
  assert.equal(lbl({reason: 'loss'}), '丢包');
  assert.equal(lbl({reason: 'latency_failure'}), '延迟 / 失败');
  assert.equal(lbl({reason: 'latency'}), '延迟 / 失败');
});

// ============================================================================
// Browser tests + screenshots
// ============================================================================
function buildKnownRadarBench() {
  // Exact 9950X 2C4G ratios from v184-效果图.html: [1.04, 0.96, 0.99, 1.04, 1.00, 1.04]
  const base = buildBenchmark(MACHINES['9950x-2c4g']);
  const ratios = {
    cpu_multi: 1.04,
    mem_size: 0.96,
    memory: 0.99,
    cpu_single: 1.04,
    disk_random: 1.00,
    disk_seq: 1.04,
  };
  base.radar = base.radar.map(a => ({
    ...a,
    ratio: ratios[a.key],
    points: Math.round(ratios[a.key] * 1000),
  }));
  base.metrics.cpu_single = {...base.metrics.cpu_single, value: 5762.1 * 1.04, ratio: 1.04, points: 1040};
  base.metrics.cpu_multi = {...base.metrics.cpu_multi, value: 10890.6 * 1.04, ratio: 1.04, points: 1040};
  base.metrics.mem_size = {...base.metrics.mem_size, value: 4 * GiB * 0.96, ratio: 0.96, points: 960};
  base.metrics.mem_speed = {...base.metrics.mem_speed, value: 20.51 * 0.99, ratio: 0.99, points: 990};
  base.performance = 1015;
  return base;
}

function buildMissingAxisBench() {
  const b = buildBenchmark({
    ...MACHINES['9950x-2c4g'],
    name: 'missing-4k',
    status: {disk_rand_read: 'unsupported', disk_rand_write: 'unsupported'},
    steal: null,
  });
  const zero = b.radar.find(a => a.key === 'disk_seq');
  zero.ratio = 0;
  zero.points = 0;
  return b;
}

async function openHarness(t, {width = 1440, height = 940, theme = 'dark'} = {}) {
  const detailsMap = new Map();
  const groupCommon = {id: ID(100), name: '常用', sort_order: 0};
  const groupBackup = {id: ID(101), name: '备用', sort_order: 1};

  const alertsList = [
    {
      slot: 'telecom', family: 'ipv4', protocol: 'tcp', target_id: 'a'.repeat(32),
      start: NOW - 42 * MINUTE, end: NOW - 10 * MINUTE, duration_ms: 32 * MINUTE,
      worst_p95_ms: 486, worst_failure_percent: 24, worst_packet_loss_percent: 38.5,
      first_reason: 'latency_failure', reason: 'loss',
    },
    {
      slot: 'unicom', family: 'ipv4', protocol: 'tcp', target_id: 'b'.repeat(32),
      start: NOW - 3 * HOUR, end: NOW - 2.8 * HOUR, duration_ms: 12 * MINUTE,
      worst_p95_ms: 190, worst_failure_percent: null, worst_packet_loss_percent: 28,
      first_reason: 'loss', reason: 'loss',
    },
    {
      slot: 'mobile', family: 'ipv4', protocol: 'tcp', target_id: 'c'.repeat(32),
      start: NOW - 5 * HOUR, end: NOW - 4.7 * HOUR, duration_ms: 18 * MINUTE,
      worst_p95_ms: 520, worst_failure_percent: 15, worst_packet_loss_percent: null,
      first_reason: 'latency_failure', reason: 'latency_failure',
    },
    {
      slot: 'telecom', family: 'ipv4', protocol: 'tcp', target_id: 'd'.repeat(32),
      start: NOW - 9 * HOUR, end: NOW - 8.7 * HOUR, duration_ms: 18 * MINUTE,
      worst_p95_ms: 310, worst_failure_percent: null, worst_packet_loss_percent: 25,
      reason: 'loss', // old server without first_reason
    },
    {
      slot: 'unicom', family: 'ipv4', protocol: 'tcp', target_id: 'e'.repeat(32),
      start: NOW - 11 * HOUR, end: NOW - 10.8 * HOUR, duration_ms: 12 * MINUTE,
      worst_p95_ms: 440, worst_failure_percent: 12, worst_packet_loss_percent: null,
      reason: 'latency_failure', // old server without first_reason
    },
  ];

  const objects = [
    {slot: 'telecom', library_id: '1'.repeat(32), kind: 'custom', region: '香港', isp: 'HK-1', host: 'hk1.example.net', port: 443, slot_enabled: true, show_on_card: true, ipv4_tcp: true, ipv4_icmp: true, ipv6_tcp: true, ipv6_icmp: true},
    {slot: 'unicom', library_id: '2'.repeat(32), kind: 'custom', region: '', isp: 'Cloudflare', host: '1.1.1.1', port: 443, slot_enabled: true, show_on_card: true, ipv4_tcp: true, ipv4_icmp: true, ipv6_tcp: true, ipv6_icmp: true},
    {slot: 'mobile', library_id: '3'.repeat(32), kind: 'custom', region: '', isp: 'Google', host: 'www.google.com', port: 443, slot_enabled: true, show_on_card: true, ipv4_tcp: true, ipv4_icmp: true, ipv6_tcp: true, ipv6_icmp: true},
  ];

  const fixture = await start({
    n: 4,
    handle({req, res, url, json}) {
      if (req.method === 'GET' && (url.pathname === '/' || url.pathname === '/index.html')) {
        res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': PROD_CSP});
        res.end(fs.readFileSync(path.join(STATIC, 'index.html')));
        return true;
      }
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.4', upgrade_eligible: false, one_click_install: false});
        return true;
      }
      if (url.pathname === '/api/v1/web/scores') {
        json({computed_at: NOW, server_now: NOW, items: {}});
        return true;
      }
      if (url.pathname === '/api/v1/web/deletions') {
        json({deletions: [], manual_uninstall: []});
        return true;
      }
      if (url.pathname === '/api/v1/web/upgrade-all') {
        json({state: 'idle'});
        return true;
      }
      if (url.pathname.endsWith('/clock')) {
        json({cities: []});
        return true;
      }
      const dm = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})$/.exec(url.pathname);
      if (dm && req.method === 'GET' && detailsMap.has(dm[1])) {
        json(detailsMap.get(dm[1]));
        return true;
      }
      if (url.pathname === '/api/v1/web/network-quality/fleet') {
        const agentFilter = url.searchParams.get('agent_id');
        const list = [0, 1, 2, 3].filter(idx => !agentFilter || ID(idx) === agentFilter).map(idx => ({
          agent_id: ID(idx),
          name: fixture.state.items[idx].name,
          server_local: idx === 0,
          country_code: fixture.state.items[idx].country_code,
          status: 'online',
          last_seen: NOW,
          slow_threshold_ms: 200,
          alerts_30d: alertsList.length,
          current_alerts: idx === 0 ? 1 : 0,
          objects,
          lines: objects.map((o, ti) => ({
            slot: o.slot, family: 'ipv4', protocol: 'tcp',
            status: idx === 0 && ti === 0 ? 'alert' : 'normal',
            stats: {samples: 60, state: idx === 0 && ti === 0 ? 'red' : 'green', p50_ms: 35 + ti * 20, p95_ms: 60 + ti * 20, mean_ms: 42 + ti * 20, jitter_ms: 4, packet_loss_percent: ti === 0 && idx === 0 ? 25 : 0, loss_count: 0, loss_attempts: 60, error_count: 0, error_attempts: 60},
            evening_p50_ms: 40 + ti * 20,
            latest_p50_ms: 35 + ti * 20,
            latest_bucket_at: NOW - MINUTE,
            alert: idx === 0 && ti === 0 ? {slot: o.slot, family: 'ipv4', protocol: 'tcp', start: NOW - 32 * MINUTE, end: null, duration_ms: 32 * MINUTE, first_reason: 'latency_failure', reason: 'loss'} : null,
            spark: [{start: NOW - DAY, p50_ms: 35}, {start: NOW, p50_ms: 40}],
          })),
        }));
        json({start: NOW - DAY, end: NOW, now: NOW, machines: list});
        return true;
      }
      const nm = url.pathname.match(/^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/network-quality\/(.+)$/);
      if (nm) {
        const suffix = nm[2];
        if (suffix === 'alerts') { json(alertsList); return true; }
        if (suffix === 'range') {
          const slot = url.searchParams.get('slot') || 'telecom';
          const pts = Array.from({length: 24}, (_, i) => ({
            start: NOW - (24 - i) * HOUR, end: NOW - (23 - i) * HOUR, samples: 60, state: 'green', reason: 'normal',
            p50_ms: 38 + (i % 5) * 3, p95_ms: 52 + (i % 5) * 4, mean_ms: 41, jitter_ms: 3, max_ms: 65,
            packet_loss_percent: 0, loss_count: 0, loss_attempts: 60, error_count: 0, error_attempts: 60, error_percent: 0, categories: {}, completeness: 'complete',
          }));
          json({slot, start: NOW - DAY, end: NOW, resolution_ms: HOUR, points: pts, target_changes: [], gaps: []});
          return true;
        }
        if (suffix === 'heatmap') {
          const slot = url.searchParams.get('slot') || 'telecom';
          json({
            slot, timezone: 'Asia/Shanghai',
            days: [{date: '2026-12-15', hours: Array.from({length: 24}, (_, hr) => ({hour: hr, start: NOW - (24 - hr) * HOUR, samples: 60, state: 'green', reason: 'normal', p50_ms: 40, packet_loss_percent: 0}))}],
          });
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  fixture.state.groups = [groupCommon, groupBackup];

  // 0: Normal VM (non-container) with 9950X 2C4G benchmark, 2 disks (1 unused), renewal due soon + network alert
  const vm = fixture.state.items[0];
  vm.name = 'vm-9950x';
  vm.country_code = 'DE';
  vm.group_id = groupCommon.id;
  vm.online = true;
  vm.disk_count = 2;
  vm.unused_disk_count = 1;
  vm.renewal = {type: 'due_soon', days: 3, date: '2026-12-18', timezone: 'UTC'};
  vm.network = {known: true, active: true, monitored: true, checked_at: NOW, expires_at: NOW + HOUR};
  vm.state.cpu_cores = 8;
  vm.state.ram_total = 4 * GiB;
  vm.state.disk_total = 40 * GiB;
  vm.state.disk_used = 12 * GiB;
  vm.state.disk_percent = 30;
  vm.state.volume_usage = [{mount: '/', used_bytes: 12 * GiB, total_bytes: 40 * GiB}];
  detailsMap.set(ID(0), {
    ...structuredClone(vm),
    hardware: {
      container: false,
      cpu_model: 'AMD Ryzen 9 9950X', cpu_cores: 8, cpu_flags: ['aes', 'avx2'], cpu_host: false,
      vendor: 'QEMU', product: 'Standard PC', virtualization: 'kvm', collected_at: NOW - 5 * MINUTE,
      details: {
        arch: 'amd64', cpu_sockets: 1, physical_cores: 4, cpu_threads: 8, frequency_mhz: 4300,
        physical_disks: [
          {device: 'vda', size_bytes: 40 * GiB, model: 'VirtIO NVMe', interface: 'virtio', unused: false, empty: false, volumes: [{device: 'vda', kind: 'disk'}, {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']}]},
          {device: 'vdb', size_bytes: 160 * GiB, model: 'Data Disk', interface: 'scsi', unused: true, empty: true, volumes: [{device: 'vdb', kind: 'disk'}]},
        ],
        physical_nics: [{name: 'eth0', driver: 'virtio_net', speed_mbps: 10000, mtu: 1500, state: 'up'}],
        virtualization: 'kvm',
      },
      disk_media: [{device: 'vda', mount: '/', status: 'ssd', median_us: 180, samples: 64, measured_at: NOW - 10 * MINUTE}],
      disks: [],
      benchmark: buildKnownRadarBench(),
    },
    management: {benchmark_enabled: true},
  });

  // 1: PVE / Incus Container with 1 unmounted host disk sda (filtered to empty -> rootfs fallback)
  const ctRoot = fixture.state.items[1];
  ctRoot.name = 'lxc-pve-root';
  ctRoot.country_code = 'US';
  ctRoot.group_id = groupCommon.id;
  ctRoot.online = true;
  ctRoot.disk_count = 1;
  ctRoot.unused_disk_count = 1;
  ctRoot.state.cpu_cores = 2;
  ctRoot.state.ram_total = 2 * GiB;
  ctRoot.state.disk_total = 300 * GiB;
  ctRoot.state.disk_used = 45.5 * GiB;
  ctRoot.state.disk_percent = 15.5;
  ctRoot.state.host_health = {disk: {status: 'unknown', checked_at: NOW, container: true}};
  ctRoot.state.volume_usage = [{mount: '/', used_bytes: 15.5 * GiB, total_bytes: 100 * GiB}];
  detailsMap.set(ID(1), {
    ...structuredClone(ctRoot),
    hardware: {
      container: true,
      cpu_model: 'AMD EPYC 9xxx', cpu_cores: 2, cpu_flags: ['aes', 'avx2'], cpu_host: true,
      vendor: null, product: null, virtualization: 'container', collected_at: NOW - 3 * MINUTE,
      details: {
        arch: 'amd64', cpu_sockets: 1, physical_cores: 4, cpu_threads: 2, frequency_mhz: 3200,
        physical_disks: [
          {device: 'sda', size_bytes: 160 * GiB, model: 'QEMU HARDDISK', interface: 'scsi', unused: true, empty: true, volumes: [{device: 'sda', kind: 'disk'}]},
        ],
        physical_nics: [{name: 'eth0', driver: 'veth', speed_mbps: 10000, mtu: 1500, state: 'up'}],
        virtualization: 'container',
      },
      disk_media: [],
      disks: [{mount: '/', fs: 'btrfs', total: 90 * GiB, used: 10 * GiB, model: null, device: '/dev/loop0', media: null}],
      benchmark: buildMissingAxisBench(),
    },
    management: {benchmark_enabled: true},
  });

  // 2: Container with 1 mounted disk + 1 unmounted host disk (filtered to 1 mounted disk)
  const ctMixed = fixture.state.items[2];
  ctMixed.name = 'lxc-mixed-disk';
  ctMixed.country_code = 'JP';
  ctMixed.group_id = groupBackup.id;
  ctMixed.online = true;
  ctMixed.disk_count = 2;
  ctMixed.unused_disk_count = 1;
  ctMixed.state.cpu_cores = 4;
  ctMixed.state.disk_total = 60 * GiB;
  ctMixed.state.disk_used = 20 * GiB;
  ctMixed.state.disk_percent = 33.3;
  ctMixed.state.host_health = {disk: {status: 'unknown', checked_at: NOW, container: true}};
  ctMixed.state.volume_usage = [{mount: '/data', used_bytes: 20 * GiB, total_bytes: 60 * GiB}];
  detailsMap.set(ID(2), {
    ...structuredClone(ctMixed),
    hardware: {
      container: true,
      cpu_model: 'Intel Xeon', cpu_cores: 4, cpu_flags: ['aes'], cpu_host: true,
      virtualization: 'container', collected_at: NOW - 3 * MINUTE,
      details: {
        arch: 'amd64', cpu_sockets: 2, physical_cores: 16, cpu_threads: 4,
        physical_disks: [
          {device: 'sda', size_bytes: 500 * GiB, model: 'Host Disk', interface: 'scsi', unused: true, empty: true, volumes: [{device: 'sda', kind: 'disk'}]},
          {device: 'vdb', size_bytes: 60 * GiB, model: 'Mounted Vol', interface: 'virtio', unused: false, empty: false, volumes: [{device: 'vdb', kind: 'disk', fs: 'ext4', mounts: ['/data']}]},
        ],
        physical_nics: [],
        virtualization: 'container',
      },
      disk_media: [],
      disks: [{mount: '/data', fs: 'ext4', total: 60 * GiB, used: 20 * GiB}],
      benchmark: buildKnownRadarBench(),
    },
    management: {benchmark_enabled: true},
  });

  // 3: Ungrouped offline VM (for status checkbox + ungrouped verification)
  const offlineVm = fixture.state.items[3];
  offlineVm.name = 'vm-offline';
  offlineVm.country_code = 'SG';
  offlineVm.group_id = null;
  offlineVm.online = false;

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
  return {page, errors, cspViolations, fixture};
}

async function openHardwareTab(page, agentId) {
  const details = page.locator('#device-details[open]');
  if (await details.count()) {
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
  }
  await page.locator(`.agent-card[data-agent-id="${agentId}"] [data-focus-key="manage"]`).click();
  await details.waitFor();
  await details.locator('#details-tab-hardware').click();
  const hwPane = details.locator('#details-pane-hardware');
  await hwPane.locator('.hw-bench-box').waitFor({state: 'visible'});
  return {details, hwPane};
}

test('v1.8.4 GM-S1 browser: radar per-axis scales (wide & narrow), missing corner, and hover tooltips', {timeout: 180000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t);

  // 1. Known machine (9950X 2C4G ratios): wide desktop view
  const {hwPane} = await openHardwareTab(page, ID(0));
  const benchBox = hwPane.locator('.hw-bench-box');

  assert.deepEqual(
    await benchBox.locator('.hw-radar-grid').evaluateAll(els => els.map(e => e.getAttribute('data-level'))),
    ['25', '50', '75', '100']
  );
  assert.equal(await benchBox.locator('.hw-radar-ring-label').count(), 0, 'no numbers on rings');
  const ringWidths = await benchBox.locator('.hw-radar-grid').evaluateAll(els => els.map(e => parseFloat(getComputedStyle(e).strokeWidth)));
  assert.ok(ringWidths[3] > ringWidths[0], `outer 100 ring is thicker: ${ringWidths}`);
  assert.equal(await benchBox.locator('.hw-radar-caption').textContent(), '外圈 = 当前顶级水平');
  assert.deepEqual(
    await benchBox.locator('.hw-radar-axis .hw-radar-axis-text').allTextContents(),
    ['多核 42', '内存容量 39', '内存带宽 53', '单核 91', '4K 读写 58', '顺序读写 57']
  );

  // Performance score & 8 subscore cards remain intact
  assert.equal(await benchBox.locator('.hw-score-big').textContent(), '1,015');
  assert.equal(await benchBox.locator('.hw-subscore-row').count(), 8);

  await capture(page, 'radar-wide-dark', benchBox);

  await page.evaluate(() => window.ProbeTheme.set('light'));
  await page.waitForTimeout(100);
  await capture(page, 'radar-wide-light', benchBox);
  await page.evaluate(() => window.ProbeTheme.set('dark'));
  await page.waitForTimeout(100);

  // Hover single-core corner label -> 3-line tooltip
  const tip = benchBox.locator('.hw-radar-tooltip');
  await benchBox.locator('.hw-radar-axis[data-radar-key="cpu_single"] .hw-radar-axis-text').hover();
  await tip.waitFor({state: 'visible'});
  assert.equal(await tip.locator('.hw-radar-tip-label').textContent(), '单核');
  assert.equal(await tip.locator('.hw-radar-tip-score').textContent(), '91 / 100');
  assert.deepEqual(await tip.locator('.hw-radar-tip-line').allTextContents(), ['实测 5,993 份/秒', '积分 1,040']);
  await capture(page, 'radar-hover-dark', benchBox);

  // Hover 4K vertex dot -> measured read/write + points
  await benchBox.locator('.hw-radar-axis[data-radar-key="disk_random"] .hw-radar-dot').hover();
  assert.equal(await tip.locator('.hw-radar-tip-label').textContent(), '4K 读写');
  assert.equal(await tip.locator('.hw-radar-tip-score').textContent(), '58 / 100');
  assert.deepEqual(await tip.locator('.hw-radar-tip-line').allTextContents(), [
    '实测 读 128.7 MB/s · 31,413 IOPS',
    '写 34.4 MB/s · 8,397 IOPS',
    '积分 1,000',
  ]);
  await page.mouse.move(4, 4);
  await tip.waitFor({state: 'hidden'});

  // Narrow screen check (< 760px / 430px): no label clipped outside radar col
  await page.setViewportSize({width: 430, height: 920});
  await page.waitForTimeout(200);
  const clipped = await benchBox.locator('.hw-radar-svg').evaluate(svg => {
    const col = svg.closest('.hw-bench-radar-col').getBoundingClientRect();
    return [...svg.querySelectorAll('.hw-radar-axis-text')].filter(n => {
      const r = n.getBoundingClientRect();
      return r.left < col.left - 1 || r.right > col.right + 1 || r.top < col.top - 1 || r.bottom > col.bottom + 1;
    }).map(n => n.textContent);
  });
  assert.deepEqual(clipped, [], 'narrow viewport radar labels stay inside card');
  await capture(page, 'radar-narrow-dark', benchBox);
  await page.setViewportSize({width: 1440, height: 940});

  // 2. Missing axis machine (ID(1) has disk_random unsupported)
  const {hwPane: paneMissing} = await openHardwareTab(page, ID(1));
  const missingAxis = paneMissing.locator('.hw-radar-axis[data-radar-key="disk_random"]');
  const zeroAxis = paneMissing.locator('.hw-radar-axis[data-radar-key="disk_seq"]');
  assert.equal(await zeroAxis.locator('.hw-radar-dot').count(), 1, 'zero points draw a center dot');
  assert.equal(await zeroAxis.locator('.hw-radar-axis-text').textContent(), '顺序读写 0');
  assert.equal(await missingAxis.locator('.hw-radar-dot').count(), 0, 'no dot for missing corner');
  assert.equal(await missingAxis.locator('.hw-radar-axis-text').textContent(), '4K 读写 —');
  await missingAxis.locator('.hw-radar-axis-text').hover();
  const tip2 = paneMissing.locator('.hw-radar-tooltip');
  await tip2.waitFor({state: 'visible'});
  assert.equal(await tip2.locator('.hw-radar-tip-score').textContent(), '—');
  assert.deepEqual(await tip2.locator('.hw-radar-tip-line').allTextContents(), ['实测 读 未测', '写 未测', '积分 —']);

  assert.deepEqual(await page.evaluate(() => window.__cspViolations), []);
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});

test('v1.8.4 GM-S1 browser: container vs non-container CPU, disks, root fallback, and card/list disk counts', {timeout: 180000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t);

  // Dashboard cards: VM shows "2 块（1 块未用）", containers hide unmounted disks!
  const vmCardDisk = await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .c7-ring`).nth(2).textContent();
  assert.match(vmCardDisk, /2 块（1 块未用）/);
  const ctRootCardDisk = await page.locator(`.agent-card[data-agent-id="${ID(1)}"] .c7-ring`).nth(2).textContent();
  assert.doesNotMatch(ctRootCardDisk, /未用|块/);
  const ctMixedCardDisk = await page.locator(`.agent-card[data-agent-id="${ID(2)}"] .c7-ring`).nth(2).textContent();
  assert.doesNotMatch(ctMixedCardDisk, /未用|块/);
  await capture(page, 'container-vs-vm-cards-dark');

  // Dashboard list view: same rule
  await page.locator('[data-view="list"]').click();
  await page.waitForFunction(() => !renderFrame);
  const vmRowDisk = await page.locator(`.banner-row[data-agent-id="${ID(0)}"] [data-column="disk"]`).textContent();
  assert.match(vmRowDisk, /2 块（1 块未用）/);
  const ctRootRowDisk = await page.locator(`.banner-row[data-agent-id="${ID(1)}"] [data-column="disk"]`).textContent();
  assert.doesNotMatch(ctRootRowDisk, /未用|块/);
  const ctMixedRowDisk = await page.locator(`.banner-row[data-agent-id="${ID(2)}"] [data-column="disk"]`).textContent();
  assert.doesNotMatch(ctMixedRowDisk, /未用|块/);
  await page.locator('[data-view="cards"]').click();
  await page.waitForFunction(() => !renderFrame);

  // Container A (all physical disks unmounted -> root partition fallback)
  let {hwPane} = await openHardwareTab(page, ID(1));
  const ctCpuText = await hwPane.locator('.hw-cpu-box').textContent();
  assert.match(ctCpuText, /2 线程/);
  assert.doesNotMatch(ctCpuText, /4 核|1 插槽/);

  const ctDiskBox = hwPane.locator('.hw-disks-box');
  assert.equal(await ctDiskBox.locator('.hw-disks-summary').textContent(), '根分区 · 15.5 GiB / 100 GiB');
  assert.deepEqual(await ctDiskBox.locator('thead th').allTextContents(), ['挂载点', '文件系统', '容量', '已用']);
  assert.equal(await ctDiskBox.locator('tbody tr').count(), 1);
  const rootRowText = await ctDiskBox.locator('tbody tr').first().textContent();
  assert.match(rootRowText, /\//);
  assert.match(rootRowText, /btrfs/);
  assert.match(rootRowText, /100 GiB/);
  assert.match(rootRowText, /15\.5 GiB/);
  assert.doesNotMatch(await ctDiskBox.textContent(), /sda|未挂载|未用/);
  assert.equal(await ctDiskBox.locator('.hw-container-note').textContent(), '容器内显示的是存储池容量');
  await hwPane.locator('.hw-disks-box').scrollIntoViewIfNeeded();
  await capture(page, 'container-hardware-dark', page.locator('#device-details'));

  // Container B (1 mounted + 1 unmounted host disk -> only mounted shown)
  ({hwPane} = await openHardwareTab(page, ID(2)));
  assert.match(await hwPane.locator('.hw-cpu-box').textContent(), /4 线程/);
  assert.doesNotMatch(await hwPane.locator('.hw-cpu-box').textContent(), /16 核|2 插槽/);
  const mixedDiskBox = hwPane.locator('.hw-disks-box');
  assert.match(await mixedDiskBox.locator('.hw-disks-summary').textContent(), /^1 块/);
  assert.doesNotMatch(await mixedDiskBox.textContent(), /sda|未挂载|未用/);
  assert.match(await mixedDiskBox.textContent(), /vdb/);
  assert.equal(await mixedDiskBox.locator('.hw-container-note').textContent(), '容器内显示的是存储池容量');

  // Non-container VM: completely unchanged
  ({hwPane} = await openHardwareTab(page, ID(0)));
  assert.match(await hwPane.locator('.hw-cpu-box').textContent(), /1 插槽 · 4 核 · 8 线程/);
  const vmDiskBox = hwPane.locator('.hw-disks-box');
  assert.match(await vmDiskBox.locator('.hw-disks-summary').textContent(), /2 块（1 块未用）/);
  assert.match(await vmDiskBox.textContent(), /vdb/);
  assert.match(await vmDiskBox.textContent(), /未挂载 · 空盘/);
  assert.equal(await vmDiskBox.locator('.hw-container-note').count(), 0, 'non-container has no storage pool note');

  assert.deepEqual(await page.evaluate(() => window.__cspViolations), []);
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});

test('v1.8.4 GM-S1 browser: alert records display first_reason -> reason escalation and legacy fallback', {timeout: 180000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t);

  await page.locator('#dashboard-network').click();
  await page.locator('.net-fleet tbody tr').first().click();
  await page.locator('.net-alerts tbody tr').first().waitFor({state: 'visible'});

  const reasonCells = await page.locator('.net-alerts tbody tr').evaluateAll(rows =>
    rows.map(r => r.querySelectorAll('td')[3]?.textContent?.trim())
  );
  assert.deepEqual(reasonCells, [
    '延迟 / 失败 → 丢包',
    '丢包',
    '延迟 / 失败',
    '丢包',
    '延迟 / 失败',
  ]);

  await page.locator('.net-alerts').scrollIntoViewIfNeeded();
  await capture(page, 'alerts-first-reason-dark', page.locator('.net-alerts'));

  assert.deepEqual(await page.evaluate(() => window.__cspViolations), []);
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});

test('v1.8.4 GM-S1 browser: sidebar single-select items select & jump from non-devices pages, cancel only on devices', {timeout: 180000}, async t => {
  const {page, errors, cspViolations} = await openHarness(t);
  const settle = async () => { await page.waitForFunction(() => !renderFrame); };
  const hash = () => new URL(page.url()).hash;

  const ensureGroupsOpen = async () => {
    // Expand devices drawer directly if closed (without clearing active filter when returning from another page)
    await page.evaluate(() => {
      document.getElementById('dashboard-devices').open = true;
      document.getElementById('dashboard-groups').open = true;
    });
  };
  // Open 自定义分组 drawer
  if (!await page.locator('#dashboard-groups').evaluate(d => d.open)) {
    await page.locator('#dashboard-groups > summary').click();
  }

  // 1. 全部分组 -> 网络状态 -> 子项 -> 全部分组 -> stays on 全部分组! Then click again on devices -> cancels!
  await page.locator('#dashboard-all-groups').click();
  await settle();
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'true');
  assert.ok(await page.locator('#agents .dashboard-group-header').count() >= 2, 'segmented by groups');

  await page.locator('#dashboard-network').click();
  await settle();
  assert.equal(hash(), '#network');
  await page.locator('#dashboard-network-machines .net-machine-nav').first().click();
  await settle();
  assert.match(hash(), /^#network\//);

  // Click 全部分组 while on #network/<id>: must jump to devices AND keep 全部分组 selected!
  await ensureGroupsOpen();
  await page.locator('#dashboard-all-groups').click();
  await settle();
  assert.equal(hash(), '');
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'true', '全部分组 remains selected when returning from network machine');
  assert.ok(await page.locator('#agents .dashboard-group-header').count() >= 2, 'still segmented after returning');
  await capture(page, 'sidebar-all-groups-return-dark');

  // Also test from #network overview
  await page.locator('#dashboard-network').click();
  await settle();
  assert.equal(hash(), '#network');
  await ensureGroupsOpen();
  await page.locator('#dashboard-all-groups').click();
  await settle();
  assert.equal(hash(), '');
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'true', '全部分组 remains selected when returning from network overview');

  // Now ALREADY on devices: clicking 全部分组 again cancels it
  await page.locator('#dashboard-all-groups').click();
  await settle();
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'false', 'second click on devices cancels 全部分组');
  assert.equal(await page.locator('#agents .dashboard-group-header:visible').count(), 0, 'back to flat all devices');

  // 2. Custom group「常用」: select -> #network -> click「常用」-> stays selected -> click again on devices -> cancels
  const commonBtn = page.locator('#dashboard-groups .dashboard-option').filter({hasText: '常用'});
  await commonBtn.click();
  await settle();
  assert.equal(await commonBtn.getAttribute('aria-pressed'), 'true');
  assert.equal(await page.locator('#agents .agent-card').count(), 2);

  await page.locator('#dashboard-network').click();
  await settle();
  await ensureGroupsOpen();
  await commonBtn.click();
  await settle();
  assert.equal(hash(), '');
  assert.equal(await commonBtn.getAttribute('aria-pressed'), 'true', 'custom group stays selected from non-devices page');
  assert.equal(await page.locator('#agents .agent-card').count(), 2);

  await commonBtn.click();
  await settle();
  assert.equal(await commonBtn.getAttribute('aria-pressed'), 'false', 'custom group cancels on devices page');
  assert.equal(await page.locator('#agents .agent-card').count(), 4);

  // 3. Bottom overview「需要关注」and「7 天内续费」
  for (const selector of ['#overview-health', '#overview-renewal']) {
    const btn = page.locator(selector);
    await btn.click();
    await settle();
    assert.equal(await btn.getAttribute('aria-pressed'), 'true');
    const filteredCount = await page.locator('#agents .agent-card').count();
    assert.ok(filteredCount > 0 && filteredCount < 4, `${selector} filters to subset (${filteredCount})`);

    await page.locator('#dashboard-network').click();
    await settle();
    assert.equal(hash(), '#network');

    await btn.click();
    await settle();
    assert.equal(hash(), '');
    assert.equal(await btn.getAttribute('aria-pressed'), 'true', `${selector} stays selected when jumping from non-devices page`);
    assert.equal(await page.locator('#agents .agent-card').count(), filteredCount);

    await btn.click();
    await settle();
    assert.equal(await btn.getAttribute('aria-pressed'), 'false', `${selector} cancels when clicked again on devices page`);
    assert.equal(await page.locator('#agents .agent-card').count(), 4);
  }

  // Settings and outbound pages use the same rule, and history only changes the page.
  await page.locator('#dashboard-all-groups').click();
  await settle();
  const settings = page.locator('#dashboard-settings');
  if (!await settings.evaluate(d => d.open)) await settings.locator('summary').click();
  await page.locator('[data-settings="appearance"]').click();
  await page.waitForURL('**/#appearance');
  await ensureGroupsOpen();
  await page.locator('#dashboard-all-groups').click();
  await settle();
  assert.equal(hash(), '');
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'true');
  const historyLength = await page.evaluate(() => history.length);
  await page.goBack();
  await page.waitForURL('**/#appearance');
  await page.locator('#appearance').waitFor({state: 'visible'});
  await page.goForward();
  await page.locator('#dashboard-toolbar').waitFor({state: 'visible'});
  assert.equal(hash(), '');
  assert.equal(await page.evaluate(() => history.length), historyLength);
  assert.equal(await page.locator('#dashboard-all-groups').getAttribute('aria-pressed'), 'true');
  await page.locator('#dashboard-all-groups').click();
  await settle();

  const health = page.locator('#overview-health');
  await health.click();
  await settle();
  await page.locator('#dashboard-outbounds').click();
  await page.waitForURL('**/#outbounds');
  await page.locator('#dashboard-outbounds-machines .ob-machine-nav').first().click();
  await page.waitForURL('**/#outbounds/*');
  await health.click();
  await settle();
  assert.equal(hash(), '');
  assert.equal(await health.getAttribute('aria-pressed'), 'true');
  await health.click();
  await settle();
  assert.equal(await health.getAttribute('aria-pressed'), 'false');

  // 4. Checkbox filter (状态: 离线) still toggles normally
  if (!await page.locator('#dashboard-statuses').evaluate(d => d.open)) {
    await page.locator('#dashboard-statuses > summary').click();
  }
  const offlineCheck = page.locator('#dashboard-statuses label.dashboard-option').filter({hasText: '离线'}).locator('input');
  await offlineCheck.check();
  await settle();
  assert.equal(await page.locator('#agents .agent-card').count(), 1);
  await offlineCheck.uncheck();
  await settle();
  assert.equal(await page.locator('#agents .agent-card').count(), 4);

  assert.deepEqual(await page.evaluate(() => window.__cspViolations), []);
  assert.deepEqual(cspViolations, []);
  assert.deepEqual(errors, []);
});
