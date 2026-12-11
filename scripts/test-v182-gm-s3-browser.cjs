// v1.8.2 GM-S3 acceptance suite:
// - Device Details -> Hardware -> Benchmark 6-axis SVG radar chart + right-side 8-row metrics table
// - Covers all 6 axes scored (9950X fixture), null corner falling at center with "—",
//   hover tooltips (cpu_multi, disk_random, cpu_stable with days<7, cpu_single, memory, disk_seq),
//   timeout / unsupported / no_data subitems, scoring / enabled:false / unsupported / failed states,
//   legacy history badge, number formatting rules, and light + dark theme visibility.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const HardwarePanel = require('../web/static/hardware-panel.js');

const screensDir = process.env.V182_GM_S3_SCREENS || '';
const NOW = Date.now();
const MIN = 60 * 1000;
const DAY = 24 * 60 * MIN;
const GiB = 2 ** 30;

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

test('v1.8.2 GM-S3 unit: benchmark number formatting and radar tooltip lines', () => {
  assert.equal(HardwarePanel.formatOps(5762), '5,762 份/秒');
  assert.equal(HardwarePanel.formatOps(10891.4), '10,891 份/秒');
  assert.equal(HardwarePanel.formatIops(31413), '31,413 IOPS');
  assert.equal(HardwarePanel.formatIops(8397.2), '8,397 IOPS');
  assert.equal(HardwarePanel.formatFixed1(20.5, 'GB/s'), '20.5 GB/s');
  assert.equal(HardwarePanel.formatFixed1(20, 'GB/s'), '20.0 GB/s');
  assert.equal(HardwarePanel.formatMbps(4.56), '4.56 MB/s');
  assert.equal(HardwarePanel.formatMbps(9.95), '9.95 MB/s');
  assert.equal(HardwarePanel.formatMbps(10), '10.0 MB/s');
  assert.equal(HardwarePanel.formatMbps(34.4), '34.4 MB/s');
  assert.equal(HardwarePanel.formatMbps(128.7), '128.7 MB/s');
  assert.equal(HardwarePanel.formatMbps(1490), '1490.0 MB/s');
  assert.equal(HardwarePanel.formatSteal(0.24), '0.2%');
  assert.equal(HardwarePanel.formatSteal(3.67), '3.7%');
  assert.equal(HardwarePanel.formatDaysSuffix(7), '');
  assert.equal(HardwarePanel.formatDaysSuffix(7.0), '');
  assert.equal(HardwarePanel.formatDaysSuffix(3.5), '（3.5 天）');
  assert.equal(HardwarePanel.formatDaysSuffix(3), '（3 天）');
  assert.equal(HardwarePanel.formatEfficiency(0.945), '效率 95%');
  assert.equal(HardwarePanel.formatEfficiency(1.032), '效率 103%');
  assert.equal(HardwarePanel.formatIntScore(62.1), '62');
  assert.equal(HardwarePanel.formatIntScore(62.6), '63');
  assert.equal(HardwarePanel.formatIntScore(null), '—');

  const metrics = {
    cpu_single: {value: 5762, unit: 'workloads/s', score: 85.4, status: ''},
    cpu_multi: {value: 10891, unit: 'workloads/s', score: 46.4, status: '', threads: 2, efficiency: 0.945},
    cpu_steal: {value: 1.4, unit: '%', score: 93.0, status: '', days: 3.5},
    mem_speed: {value: 20.5, unit: 'GB/s', score: 52.4, status: '', threads: 2},
    disk_rand_read: {value: 128.7, unit: 'MB/s', score: 64.5, status: '', iops: 31413},
    disk_rand_write: {value: null, unit: 'MB/s', score: 0, status: 'timeout'},
    disk_seq_read: {value: 1490, unit: 'MB/s', score: 67.6, status: ''},
    disk_seq_write: {value: null, unit: 'MB/s', score: null, status: 'unsupported'},
  };
  assert.deepEqual(HardwarePanel.radarTooltipLines('cpu_single', metrics), ['5,762 份/秒']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('cpu_multi', metrics), ['10,891 份/秒 · 2 线程 · 效率 95%']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('cpu_stable', metrics), ['7 天平均 steal 1.4%（3.5 天）']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('memory', metrics), ['20.5 GB/s']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('disk_random', metrics), ['读 128.7 MB/s · 31,413 IOPS', '写 超时']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('disk_seq', metrics), ['读 1490.0 MB/s', '写 未测']);
});

function baseHardware({cpuModel = 'AMD Ryzen 9 9950X', cores = 2, container = false, benchmark}) {
  return {
    cpu_model: cpuModel,
    cpu_cores: cores,
    cpu_flags: ['aes', 'avx2', 'avx512f'],
    cpu_host: container,
    vendor: container ? null : 'QEMU',
    product: container ? null : 'Standard PC',
    virtualization: container ? 'lxc' : 'kvm',
    collected_at: NOW - 5 * MIN,
    details: {
      arch: 'amd64',
      cpu_sockets: 1,
      physical_cores: cores,
      cpu_threads: cores,
      frequency_mhz: 4300,
      l1d_bytes: 48 * 1024,
      l2_bytes: 1024 * 1024,
      l3_bytes: 64 * 1024 * 1024,
      physical_disks: [
        {
          device: 'vda',
          size_bytes: 40 * GiB,
          model: 'NVMe VirtIO',
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vda', kind: 'disk'},
            {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']},
          ],
        },
      ],
      physical_nics: [{name: 'eth0', driver: 'virtio_net', speed_mbps: 10000, mtu: 1500, state: 'up'}],
      virtualization: container ? 'lxc' : 'kvm',
    },
    disk_media: [{device: 'vda', mount: '/', status: 'ssd', median_us: 180, seq_median_us: 120, samples: 64, measured_at: NOW - 10 * MIN}],
    disks: [],
    benchmark,
  };
}

function make9950XBenchmark() {
  return {
    enabled: true,
    state: 'ok',
    container: false,
    performance: 63.93,
    partial: false,
    next_manual_at: null,
    radar: [
      {key: 'cpu_single', label: '单核', score: 85.37, weight: 20},
      {key: 'cpu_multi', label: '多核', score: 46.42, weight: 25},
      {key: 'cpu_stable', label: 'CPU 稳定', score: 99.0, weight: 10},
      {key: 'memory', label: '内存', score: 52.38, weight: 10},
      {key: 'disk_random', label: '4K 读写', score: 56.51, weight: 25},
      {key: 'disk_seq', label: '顺序读写', score: 59.82, weight: 10},
    ],
    metrics: {
      cpu_single: {value: 5762, unit: 'workloads/s', score: 85.37, status: ''},
      cpu_multi: {value: 10891, unit: 'workloads/s', score: 46.42, status: '', threads: 2, efficiency: 0.94507},
      cpu_steal: {value: 0.2, unit: '%', score: 99.0, status: '', days: 7.0},
      mem_speed: {value: 20.5, unit: 'GB/s', score: 52.38, status: '', threads: 2},
      disk_rand_read: {value: 128.7, unit: 'MB/s', score: 64.45, status: '', iops: 31413},
      disk_rand_write: {value: 34.4, unit: 'MB/s', score: 48.58, status: '', iops: 8397},
      disk_seq_read: {value: 1490, unit: 'MB/s', score: 67.57, status: ''},
      disk_seq_write: {value: 438, unit: 'MB/s', score: 52.08, status: ''},
    },
    latest: {
      format: 4,
      run_id: 'fmt4-9950x',
      measured_at: NOW - 8 * MIN,
      duration_ms: 14200,
      cpu_single: 5762,
      cpu_multi: 10891,
      cpu_threads: 2,
      mem_gbps: 20.5,
      mem_threads: 2,
      disk_rand_read_mbps: 128.7,
      disk_rand_read_iops: 31413,
      disk_rand_write_mbps: 34.4,
      disk_rand_write_iops: 8397,
      disk_seq_read_mbps: 1490,
      disk_seq_write_mbps: 438,
      skipped: [],
      high_load: false,
      container: false,
      trigger: 'schedule',
      legacy: false,
    },
    history: [
      {
        format: 4,
        run_id: 'fmt4-9950x',
        measured_at: NOW - 8 * MIN,
        duration_ms: 14200,
        cpu_single: 5762,
        cpu_multi: 10891,
        cpu_threads: 2,
        mem_gbps: 20.5,
        disk_rand_read_mbps: 128.7,
        disk_rand_write_mbps: 34.4,
        disk_seq_read_mbps: 1490,
        disk_seq_write_mbps: 438,
        skipped: [],
        trigger: 'schedule',
        legacy: false,
      },
      {
        format: 3,
        run_id: 'fmt3-legacy',
        measured_at: NOW - 3 * DAY,
        duration_ms: 21000,
        cpu_single: 5600,
        cpu_multi: 10500,
        mem_gbps: 12.1,
        disk_rand_read_p90_us: 420,
        disk_rand_write_p90_us: 890,
        disk_seq_read_mbps: 1420,
        disk_seq_write_mbps: 410,
        skipped: [],
        trigger: 'schedule',
        legacy: true,
      },
    ],
  };
}

function makeNullAxisBenchmark() {
  return {
    enabled: true,
    state: 'ok',
    container: true,
    performance: 58.2,
    partial: true,
    next_manual_at: null,
    radar: [
      {key: 'cpu_single', label: '单核', score: 85.4, weight: 22.2},
      {key: 'cpu_multi', label: '多核', score: 46.4, weight: 27.8},
      {key: 'cpu_stable', label: 'CPU 稳定', score: null, weight: 0},
      {key: 'memory', label: '内存', score: 52.4, weight: 11.1},
      {key: 'disk_random', label: '4K 读写', score: 24.5, weight: 27.8},
      {key: 'disk_seq', label: '顺序读写', score: 67.6, weight: 11.1},
    ],
    metrics: {
      cpu_single: {value: 5762, unit: 'workloads/s', score: 85.4, status: ''},
      cpu_multi: {value: 10891, unit: 'workloads/s', score: 46.4, status: '', threads: 2, efficiency: 0.945},
      cpu_steal: {value: null, unit: '%', score: null, status: 'unsupported', days: 0},
      mem_speed: {value: 20.5, unit: 'GB/s', score: 52.4, status: '', threads: 2},
      disk_rand_read: {value: 4.56, unit: 'MB/s', score: 49.0, status: '', iops: 1113},
      disk_rand_write: {value: null, unit: 'MB/s', score: 0, status: 'timeout'},
      disk_seq_read: {value: 1490, unit: 'MB/s', score: 67.6, status: ''},
      disk_seq_write: {value: null, unit: 'MB/s', score: null, status: 'no_data'},
    },
    latest: {
      format: 4,
      run_id: 'fmt4-null',
      measured_at: NOW - 12 * MIN,
      duration_ms: 19400,
      cpu_single: 5762,
      cpu_multi: 10891,
      cpu_threads: 2,
      mem_gbps: 20.5,
      disk_rand_read_mbps: 4.56,
      disk_rand_read_iops: 1113,
      disk_seq_read_mbps: 1490,
      skipped: ['disk_rand_write_timeout'],
      container: true,
      trigger: 'schedule',
      legacy: false,
    },
    history: [],
  };
}

function makeShortStealAndOver100EffBenchmark() {
  return {
    enabled: true,
    state: 'ok',
    container: false,
    performance: null,
    partial: false,
    next_manual_at: null,
    radar: [
      {key: 'cpu_single', label: '单核', score: 72.0, weight: 20},
      {key: 'cpu_multi', label: '多核', score: 55.2, weight: 25},
      {key: 'cpu_stable', label: 'CPU 稳定', score: 93.0, weight: 10},
      {key: 'memory', label: '内存', score: 50.0, weight: 10},
      {key: 'disk_random', label: '4K 读写', score: 55.0, weight: 25},
      {key: 'disk_seq', label: '顺序读写', score: 60.0, weight: 10},
    ],
    metrics: {
      cpu_single: {value: 4860, unit: 'workloads/s', score: 72.0, status: ''},
      cpu_multi: {value: 10012, unit: 'workloads/s', score: 55.2, status: '', threads: 2, efficiency: 1.03},
      cpu_steal: {value: 1.4, unit: '%', score: 93.0, status: '', days: 3.5},
      mem_speed: {value: 18.2, unit: 'GB/s', score: 50.0, status: '', threads: 2},
      disk_rand_read: {value: 80.5, unit: 'MB/s', score: 57.7, status: '', iops: 19653},
      disk_rand_write: {value: 42.1, unit: 'MB/s', score: 52.3, status: '', iops: 10278},
      disk_seq_read: {value: 920.4, unit: 'MB/s', score: 60.6, status: ''},
      disk_seq_write: {value: 680.2, unit: 'MB/s', score: 59.4, status: ''},
    },
    latest: {
      format: 4,
      run_id: 'fmt4-edge',
      measured_at: NOW - 15 * MIN,
      duration_ms: 11200,
      skipped: [],
      container: false,
      trigger: 'manual',
      legacy: false,
    },
    history: [],
  };
}

async function openHardwareTab(page, agentId) {
  const details = page.locator('#device-details[open]');
  if (await details.count()) {
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
  }
  await page.locator(`.agent-card[data-agent-id="${agentId}"] .score-stamp-card`).click();
  await details.waitFor();
  await details.locator('#details-tab-hardware').click();
  const hwPane = details.locator('#details-pane-hardware');
  await hwPane.locator('.hw-bench-box').waitFor({state: 'visible'});
  return {details, hwPane};
}

test('v1.8.2 GM-S3 browser: radar chart, tooltips, subitem statuses, states, light & dark themes', {timeout: 180000}, async t => {
  const detailsMap = new Map();
  const server = await start({
    n: 7,
    handle({req, url, json}) {
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false});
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
      const m = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})$/.exec(url.pathname);
      if (m && req.method === 'GET') {
        const d = detailsMap.get(m[1]);
        if (d) {
          json(d);
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => server.close());

  const names = [
    '01-9950X-AllScored',
    '02-Container-NullAxis',
    '03-ShortSteal-Over100Eff',
    '04-Scoring',
    '05-Disabled',
    '06-Unsupported',
    '07-Failed',
  ];
  const hwByIdx = [
    baseHardware({benchmark: make9950XBenchmark()}),
    baseHardware({cpuModel: 'AMD Ryzen 9 9950X', container: true, benchmark: makeNullAxisBenchmark()}),
    baseHardware({benchmark: makeShortStealAndOver100EffBenchmark()}),
    baseHardware({
      benchmark: {
        enabled: true,
        state: 'scoring',
        container: false,
        performance: null,
        partial: false,
        radar: [],
        metrics: {},
        latest: null,
        history: [
          {
            format: 3, run_id: 'old-3', measured_at: NOW - 5 * DAY, duration_ms: 19000,
            cpu_single: 5100, cpu_multi: 9800, mem_gbps: 11.4, disk_rand_read_p90_us: 380,
            disk_rand_write_p90_us: 720, disk_seq_read_mbps: 1200, disk_seq_write_mbps: 450,
            skipped: [], trigger: 'schedule', legacy: true,
          },
        ],
      },
    }),
    // Server returns enabled:false + state:"unsupported" when disabled in management!
    baseHardware({benchmark: {enabled: false, state: 'unsupported', container: false, performance: null, radar: [], metrics: {}, history: []}}),
    baseHardware({benchmark: {enabled: true, state: 'unsupported', container: false, performance: null, radar: [], metrics: {}, history: []}}),
    baseHardware({
      benchmark: {
        enabled: true,
        state: 'failed',
        container: false,
        performance: null,
        radar: [],
        metrics: {},
        latest: {format: 4, run_id: 'fail-1', measured_at: NOW - 3 * MIN, duration_ms: 30000, skipped: ['timeout'], legacy: false},
        history: [],
      },
    }),
  ];

  for (let i = 0; i < names.length; i++) {
    const item = server.state.items[i];
    item.name = names[i];
    item.online = true;
    item.version = 'v1.8.2';
    item.state.ram_total = 4 * GiB;
    item.state.ram_available_bytes = 2.8 * GiB;
    detailsMap.set(ID(i), {
      ...structuredClone(item),
      hardware: hwByIdx[i],
      management: {benchmark_enabled: i !== 4},
    });
  }

  const context = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => {
    const u = new URL(route.request().url());
    if (u.origin !== server.base) return route.abort();
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));

  await page.goto(server.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());
  await page.waitForFunction(() => !renderFrame);

  // ---- 1. Device 0: All 6 corners scored (9950X) in Light theme ----
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'light'));
  const {details, hwPane} = await openHardwareTab(page, ID(0));
  const benchBox = hwPane.locator('.hw-bench-box');
  await benchBox.scrollIntoViewIfNeeded();

  assert.equal(await benchBox.getAttribute('data-bench-state'), 'ok');
  assert.equal(await benchBox.locator('.hw-radar-grid').count(), 5, '5 concentric hexagon rings');
  assert.deepEqual(
    await benchBox.locator('.hw-radar-grid').evaluateAll(els => els.map(e => e.getAttribute('data-level'))),
    ['20', '40', '60', '80', '100']
  );
  assert.equal(await benchBox.locator('.hw-radar-spoke').count(), 6, '6 spokes from center');
  assert.equal(await benchBox.locator('.hw-radar-poly').count(), 1, 'score polygon present');

  // 6 corners in exact radar order with integer scores
  const axisTexts = await benchBox.locator('.hw-radar-axis .hw-radar-axis-text').allTextContents();
  assert.deepEqual(axisTexts, ['单核 85', '多核 46', 'CPU 稳定 99', '内存 52', '4K 读写 57', '顺序读写 60']);
  assert.equal(await benchBox.locator('.hw-radar-perf .hw-score-caption').textContent(), '性能分');
  assert.equal(await benchBox.locator('.hw-radar-perf .hw-score-big').textContent(), '64');

  // Old left-column copy and reference footnotes / score tooltips must be gone
  const benchText = await benchBox.textContent();
  assert.doesNotMatch(benchText, /取最近 3 次的中位数/);
  assert.doesNotMatch(benchText, /性能 × 30%/);
  assert.doesNotMatch(benchText, /分数 = 相当于顶级硬件/);
  assert.doesNotMatch(benchText, /参考硬件/);
  assert.doesNotMatch(benchText, /内存容量/);
  assert.equal(await benchBox.locator('.hw-subscore-val[title]').count(), 0, 'no reference hover tooltips on scores');

  // Memory capacity still displayed in Memory box above
  assert.match(await hwPane.locator('.hw-memory-box').textContent(), /4\.00 GiB/);

  // Right-side subitem table: exact 8 rows & formatted values
  const subitemKeys = await benchBox.locator('.hw-subscore-row[data-subitem]').evaluateAll(els => els.map(e => e.dataset.subitem));
  assert.deepEqual(subitemKeys, [
    'cpu_single', 'cpu_multi', 'cpu_steal', 'mem_speed',
    'disk_rand_read', 'disk_rand_write', 'disk_seq_read', 'disk_seq_write',
  ]);
  const subitemLabels = await benchBox.locator('.hw-subscore-row[data-subitem] .hw-subscore-label').allTextContents();
  assert.deepEqual(subitemLabels, ['单核', '多核', 'CPU 稳定', '内存带宽', '4K 随机读', '4K 随机写', '顺序读', '顺序写']);
  assert.equal(await benchBox.locator('[data-subitem="cpu_single"] .hw-subscore-raw').textContent(), '5,762 份/秒');
  assert.equal(await benchBox.locator('[data-subitem="cpu_multi"] .hw-subscore-raw').textContent(), '10,891 份/秒 · 2 线程 · 效率 95%');
  assert.equal(await benchBox.locator('[data-subitem="cpu_steal"] .hw-subscore-raw').textContent(), '0.2%');
  assert.equal(await benchBox.locator('[data-subitem="mem_speed"] .hw-subscore-raw').textContent(), '20.5 GB/s');
  assert.equal(await benchBox.locator('[data-subitem="disk_rand_read"] .hw-subscore-raw').textContent(), '128.7 MB/s · 31,413 IOPS');
  assert.equal(await benchBox.locator('[data-subitem="disk_rand_write"] .hw-subscore-raw').textContent(), '34.4 MB/s · 8,397 IOPS');
  assert.equal(await benchBox.locator('[data-subitem="disk_seq_read"] .hw-subscore-raw').textContent(), '1490.0 MB/s');
  assert.equal(await benchBox.locator('[data-subitem="disk_seq_write"] .hw-subscore-raw').textContent(), '438.0 MB/s');

  // Light theme visibility check on radar polygon
  const lightStyle = await benchBox.locator('.hw-radar-poly').evaluate(el => {
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    return {stroke: cs.stroke, fill: cs.fill, fillOpacity: Number(cs.fillOpacity), width: r.width, height: r.height};
  });
  assert.equal(lightStyle.stroke, 'rgb(42, 111, 99)', 'light theme accent stroke');
  assert.equal(lightStyle.fill, 'rgb(42, 111, 99)', 'light theme accent fill');
  assert.ok(lightStyle.fillOpacity > 0.1 && lightStyle.fillOpacity < 0.6, `light fillOpacity=${lightStyle.fillOpacity}`);
  assert.ok(lightStyle.width > 50 && lightStyle.height > 50, 'radar polygon has non-trivial visible size');

  // Capture light theme screenshot (clean state before hovering)
  await capture(page, 'ok-light', benchBox);

  // Hover cpu_multi corner (label & vertex) -> check tooltip
  const tooltip = benchBox.locator('.hw-radar-tooltip');
  await benchBox.locator('.hw-radar-axis[data-radar-key="cpu_multi"] .hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(
    await tooltip.locator('.hw-radar-tip-line').allTextContents(),
    ['10,891 份/秒 · 2 线程 · 效率 95%']
  );

  // Hover disk_random corner -> check 2-line tooltip (read & write with MB/s + IOPS)
  await benchBox.locator('.hw-radar-axis[data-radar-key="disk_random"] .hw-radar-dot').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(
    await tooltip.locator('.hw-radar-tip-line').allTextContents(),
    ['读 128.7 MB/s · 31,413 IOPS', '写 34.4 MB/s · 8,397 IOPS']
  );

  // Hover disk_seq corner -> check 2-line tooltip
  await benchBox.locator('.hw-radar-axis[data-radar-key="disk_seq"] .hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(
    await tooltip.locator('.hw-radar-tip-line').allTextContents(),
    ['读 1490.0 MB/s', '写 438.0 MB/s']
  );

  // Hover cpu_stable corner -> 7 days (no days suffix)
  await benchBox.locator('.hw-radar-axis[data-radar-key="cpu_stable"] .hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(
    await tooltip.locator('.hw-radar-tip-line').allTextContents(),
    ['7 天平均 steal 0.2%']
  );

  // Move mouse away -> tooltip hides
  await page.mouse.move(4, 4);
  await tooltip.waitFor({state: 'hidden'});

  // History check: legacy row labeled 旧测法 · 不计分, format 4 row has MB/s
  await benchBox.locator('.hw-history summary').click();
  assert.equal(await benchBox.locator('.hw-history-table tr.is-legacy').count(), 1);
  assert.match(await benchBox.locator('.hw-history-table tr.is-legacy').textContent(), /旧测法 · 不计分/);
  assert.match(await benchBox.locator('.hw-history-table tbody tr').first().textContent(), /128\.7 MB\/s/);
  await benchBox.locator('.hw-history summary').click(); // collapse before dark screenshot

  // Dark theme visibility check + screenshot
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'dark'));
  const darkStyle = await benchBox.locator('.hw-radar-poly').evaluate(el => {
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    return {stroke: cs.stroke, fill: cs.fill, fillOpacity: Number(cs.fillOpacity), width: r.width, height: r.height};
  });
  assert.equal(darkStyle.stroke, 'rgb(85, 184, 157)', 'dark theme accent stroke');
  assert.equal(darkStyle.fill, 'rgb(85, 184, 157)', 'dark theme accent fill');
  assert.ok(darkStyle.fillOpacity > 0.1 && darkStyle.fillOpacity < 0.6, `dark fillOpacity=${darkStyle.fillOpacity}`);
  assert.notEqual(darkStyle.stroke, lightStyle.stroke, 'accent adapts between light and dark themes');
  await capture(page, 'ok-dark', benchBox);

  // ---- 2. Device 1: Null corner (cpu_stable: null) + timeout + unsupported + <10 MB/s ----
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'light'));
  await openHardwareTab(page, ID(1));
  await benchBox.scrollIntoViewIfNeeded();
  const nullAxis = benchBox.locator('.hw-radar-axis[data-radar-key="cpu_stable"]');
  assert.equal(await nullAxis.locator('.hw-radar-axis-text').textContent(), 'CPU 稳定 —');
  assert.equal(await nullAxis.getAttribute('data-score'), 'null');
  assert.equal(await nullAxis.getAttribute('data-vertex-x'), '180.0', 'null vertex X falls at center');
  assert.equal(await nullAxis.getAttribute('data-vertex-y'), '140.0', 'null vertex Y falls at center');
  const polyPoints = (await benchBox.locator('.hw-radar-poly').getAttribute('points')).trim().split(/\s+/);
  assert.equal(polyPoints[2], '180.0,140.0', 'polygon point for null corner sits at center (0)');
  assert.equal(await nullAxis.locator('.hw-radar-dot').count(), 0, 'no vertex dot on null corner');

  // Subitem rows: timeout & unsupported & no_data & <10 MB/s (2 decimals)
  assert.equal(await benchBox.locator('[data-subitem="disk_rand_read"] .hw-subscore-raw').textContent(), '4.56 MB/s · 1,113 IOPS');
  assert.equal(await benchBox.locator('[data-subitem="disk_rand_write"] .hw-subscore-raw').textContent(), '超时');
  assert.equal(await benchBox.locator('[data-subitem="disk_rand_write"] .hw-subscore-val').textContent(), '0');
  assert.equal(await benchBox.locator('[data-subitem="cpu_steal"] .hw-subscore-raw').textContent(), '未测');
  assert.equal(await benchBox.locator('[data-subitem="cpu_steal"] .hw-subscore-val').textContent(), '—');
  assert.equal(await benchBox.locator('[data-subitem="disk_seq_write"] .hw-subscore-raw').textContent(), '未测');
  assert.equal(await benchBox.locator('[data-subitem="disk_seq_write"] .hw-subscore-val').textContent(), '—');
  await capture(page, 'null-axis', benchBox);

  // ---- 3. Device 2: days < 7 steal + efficiency > 100% + performance: null ----
  await openHardwareTab(page, ID(2));
  await benchBox.scrollIntoViewIfNeeded();
  assert.equal(await benchBox.locator('.hw-radar-perf .hw-score-big').textContent(), '—');
  assert.equal(await benchBox.locator('[data-subitem="cpu_multi"] .hw-subscore-raw').textContent(), '10,012 份/秒 · 2 线程 · 效率 103%');
  assert.equal(await benchBox.locator('[data-subitem="cpu_steal"] .hw-subscore-raw').textContent(), '1.4%（3.5 天）');
  await benchBox.locator('.hw-radar-axis[data-radar-key="cpu_stable"] .hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(await tooltip.locator('.hw-radar-tip-line').allTextContents(), ['7 天平均 steal 1.4%（3.5 天）']);
  await page.mouse.move(4, 4);

  // ---- 4. Device 3: state === 'scoring' ----
  await openHardwareTab(page, ID(3));
  await benchBox.scrollIntoViewIfNeeded();
  assert.equal(await benchBox.getAttribute('data-bench-state'), 'scoring');
  assert.match(await benchBox.textContent(), /评分中，空闲时自动测试/);
  assert.equal(await benchBox.locator('.hw-radar-svg').count(), 0);
  assert.equal(await benchBox.locator('.hw-subscore-row').count(), 0);
  assert.equal(await benchBox.locator('.hw-history').count(), 1, 'legacy history still visible in scoring state');
  await capture(page, 'scoring', benchBox);

  // ---- 5. Device 4: enabled === false with state === 'unsupported' ----
  await openHardwareTab(page, ID(4));
  assert.equal(await benchBox.getAttribute('data-bench-state'), 'disabled');
  assert.match(await benchBox.textContent(), /性能测试已关闭/);
  assert.doesNotMatch(await benchBox.textContent(), /不支持性能测试/);
  assert.equal(await benchBox.locator('.hw-radar-svg').count(), 0);
  assert.equal(await benchBox.locator('.hw-retest-btn').count(), 0);
  await benchBox.locator('.hw-link-btn').click();
  assert.equal(await details.locator('#details-tab-management').getAttribute('aria-selected'), 'true');

  // ---- 6. Device 5: enabled === true with state === 'unsupported' ----
  await openHardwareTab(page, ID(5));
  assert.equal(await benchBox.getAttribute('data-bench-state'), 'unsupported');
  assert.match(await benchBox.textContent(), /不支持性能测试/);
  assert.equal(await benchBox.locator('.hw-radar-svg').count(), 0);
  assert.equal(await benchBox.locator('.hw-retest-btn').count(), 0);

  // ---- 7. Device 6: state === 'failed' ----
  await openHardwareTab(page, ID(6));
  assert.equal(await benchBox.getAttribute('data-bench-state'), 'failed');
  assert.match(await benchBox.textContent(), /测试失败/);
  assert.match(await benchBox.textContent(), /原因：测试超时/);
  assert.equal(await benchBox.locator('.hw-radar-svg').count(), 0);

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});
