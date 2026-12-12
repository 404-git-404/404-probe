// v1.8.2 CC-S6 acceptance suite (frontend only, synthetic fixtures built from the interface file):
// - Item 3 scoring rework: points on the hardware benchmark (big score + baseline caption), log-scale radar
//   (centre 0.1x, rings 0.3/1/3/10x, 1x ring marked "基准"), CPU stability line under the radar, 8-row table with
//   points, card/detail score popup showing "性能 {points} · 余量 {y}".
// - Item 7 supplement: 202 followed by a 401 from the status endpoint always lands on /login?restored=1;
//   the login page asks GET /api/v1/web/backup/restore/outcome once; new error code helper_timeout.
// Set V182_CC_S6_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {MACHINES, buildBenchmark} = require('./lib/v182-benchmark-fixture.cjs');
const HardwarePanel = require('../web/static/hardware-panel.js');
const BackupSettings = require('../web/static/backup-settings.js');

const screensDir = process.env.V182_CC_S6_SCREENS || '';
const NOW = Date.now();
const MIN = 60 * 1000;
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

test('v1.8.2 CC-S6 unit: points formatting, log radar radius, tooltip lines, helper_timeout text', () => {
  assert.equal(HardwarePanel.formatPoints(1559.4), '1,559');
  assert.equal(HardwarePanel.formatPoints(999.6), '1,000');
  assert.equal(HardwarePanel.formatPoints(158), '158');
  assert.equal(HardwarePanel.formatPoints(1234567), '1,234,567');
  assert.equal(HardwarePanel.formatPoints(null), '—');
  assert.equal(HardwarePanel.formatGiB(4 * GiB), '4 GiB');
  assert.equal(HardwarePanel.formatGiB(1.94 * GiB), '1.94 GiB');
  assert.equal(HardwarePanel.formatGiB(null), '—');
  assert.equal(HardwarePanel.formatFactor(0.995), '×1.00', 'rounds half up like the 3-decimal server value');
  assert.equal(HardwarePanel.formatFactor(0.965), '×0.97');
  assert.equal(HardwarePanel.formatFactor(1), '×1.00');
  assert.equal(HardwarePanel.formatFactor(0.5), '×0.50');

  const r = HardwarePanel.radarRadiusFraction;
  assert.equal(r(null), 0);
  assert.equal(r(0.1), 0);
  assert.equal(r(0.01), 0, 'below 0.1 sits at the centre');
  assert.equal(r(10), 1);
  assert.equal(r(25), 1, 'above 10 sits on the outer ring');
  assert.ok(Math.abs(r(1) - 0.5) < 1e-12, 'baseline ring is half way');
  assert.ok(Math.abs(r(0.3) - (Math.log10(0.3) + 1) / 2) < 1e-12);
  assert.ok(Math.abs(r(3) - (Math.log10(3) + 1) / 2) < 1e-12);

  const metrics = {
    cpu_single: {value: 5762, status: ''},
    cpu_multi: {value: 10891, status: '', threads: 2, efficiency: 0.945},
    mem_size: {value: 4 * GiB, unit: 'bytes', status: ''},
    mem_speed: {value: 20.5, status: ''},
    disk_rand_read: {value: 128.7, status: '', iops: 31413},
    disk_rand_write: {value: null, status: 'timeout'},
    disk_seq_read: {value: 1490, status: ''},
    disk_seq_write: {value: null, status: 'unsupported'},
  };
  assert.deepEqual(HardwarePanel.radarTooltipLines('mem_size', metrics), ['4 GiB']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('cpu_multi', metrics), ['10,891 份/秒 · 2 线程 · 效率 95%']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('cpu_single', metrics), ['5,762 份/秒']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('memory', metrics), ['20.5 GB/s']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('disk_random', metrics), ['读 128.7 MB/s · 31,413 IOPS', '写 超时']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('disk_seq', metrics), ['读 1490.0 MB/s', '写 未测']);
  assert.deepEqual(HardwarePanel.radarTooltipLines('mem_size', {}), ['未测']);

  assert.equal(BackupSettings.translateRestoreFailedError('helper_timeout'), '恢复没有开始，请在 Server 上检查恢复服务');
});

test('v1.8.2 CC-S6 fixture: six test machines reproduce the planned points', () => {
  for (const m of Object.values(MACHINES)) {
    const got = buildBenchmark(m).performance;
    assert.ok(Math.abs(got - m.points) <= 2, `${m.name}: ${got} vs ${m.points}`);
  }
});

function hardwareFor(name, cores, benchmark) {
  return {
    cpu_model: name, cpu_cores: cores, cpu_flags: ['aes', 'avx2'], cpu_host: false,
    vendor: 'QEMU', product: 'Standard PC', virtualization: 'kvm', collected_at: NOW - 5 * MIN,
    details: {
      arch: 'amd64', cpu_sockets: 1, physical_cores: cores, cpu_threads: cores, frequency_mhz: 4300,
      physical_disks: [{
        device: 'vda', size_bytes: 40 * GiB, model: 'NVMe VirtIO', interface: 'virtio', unused: false, empty: false,
        volumes: [{device: 'vda', kind: 'disk'}, {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']}],
      }],
      physical_nics: [{name: 'eth0', driver: 'virtio_net', speed_mbps: 10000, mtu: 1500, state: 'up'}],
      virtualization: 'kvm',
    },
    disk_media: [{device: 'vda', mount: '/', status: 'ssd', median_us: 180, seq_median_us: 120, samples: 64, measured_at: NOW - 10 * MIN}],
    disks: [],
    benchmark,
  };
}

function makePart(key, score, weight, extra = {}) {
  return {key, score, weight, effective_weight: score == null ? 0 : weight, ...extra};
}

function makeScore({overall, grade, performance, headroom}) {
  return {
    network: {score: overall, grade, parts: [makePart('availability', overall, 30), makePart('latency', overall, 25)]},
    overall: {
      score: overall, grade,
      parts: [
        makePart('network', overall, 50),
        makePart('uptime', 99.5, 30),
        makePart('resources', 60, 20, {performance, headroom, performance_state: 'ok'}),
      ],
    },
    online_percent: 99.8, value_rank: 1, value_count: 5, value_score: 90, high_value: true,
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

const SUB_KEYS = ['cpu_multi', 'cpu_single', 'mem_speed', 'mem_size', 'disk_rand_read', 'disk_rand_write', 'disk_seq_read', 'disk_seq_write'];
const SUB_LABELS = ['多核', '单核', '内存带宽', '内存容量', '4K 随机读', '4K 随机写', '顺序读', '顺序写'];

test('v1.8.2 CC-S6 browser: points, log radar, stability line, sub-item table, score popup', {timeout: 240000}, async t => {
  const m = MACHINES;
  const lineup = [
    {slug: '9950x-4c8g', bench: buildBenchmark(m['9950x-4c8g']), cores: 4},                     // 0 -> 1,559
    {slug: '9950x-2c4g', bench: buildBenchmark(m['9950x-2c4g']), cores: 2},                     // 1 -> 1,000 (baseline)
    {slug: '9700x-1c2g', bench: buildBenchmark(m['9700x-1c2g']), cores: 1},                     // 2 -> 858
    {slug: 'server-3c2g', bench: buildBenchmark(m['server-3c2g']), cores: 3},                   // 3 -> 569
    {slug: '2274g-1c1g', bench: buildBenchmark(m['2274g-1c1g']), cores: 1},                     // 4 -> 396
    {slug: '8260-2c2g', bench: buildBenchmark(m['8260-2c2g']), cores: 2},                       // 5 -> 301
    {slug: '8168-2c2g', bench: buildBenchmark(m['8168-2c2g']), cores: 2},                       // 6 -> 158
    {slug: 'edge-ratios', cores: 2, bench: buildBenchmark({                                    // 7: 0.1x / 1x / 10x / >10x / null / <0.1x
      ...m['9950x-2c4g'], name: 'edge', multi: 1089.06, mem: 205.1, single: 5762.1 * 12,
      status: {disk_rand_read: 'unsupported', disk_rand_write: 'unsupported'},
      sr: 1490.2 * 0.05, sw: 438.3 * 0.05, steal: null,
    })},
    {slug: 'short-steal', cores: 2, bench: buildBenchmark({...m['9950x-2c4g'], name: 'steal', steal: 2, days: 3.5})}, // 8
    {slug: 'timeouts', cores: 2, bench: buildBenchmark({                                         // 9
      ...m['9950x-2c4g'], name: 'timeouts', status: {disk_rand_write: 'timeout', cpu_single: 'unsupported', disk_seq_write: 'no_data'},
    })},
  ];
  const detailsMap = new Map();
  const server = await start({
    n: lineup.length,
    handle({req, url, json}) {
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false});
        return true;
      }
      if (url.pathname === '/api/v1/web/scores') {
        json({
          computed_at: NOW, server_now: NOW,
          items: {
            [ID(0)]: makeScore({overall: 92, grade: 'SS', performance: 1559, headroom: 86.2}),
            [ID(1)]: makeScore({overall: 90, grade: 'S', performance: 1000, headroom: 70.4}),
          },
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/deletions') {
        json({deletions: [], manual_uninstall: []});
        return true;
      }
      const dm = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})$/.exec(url.pathname);
      if (dm && req.method === 'GET' && detailsMap.has(dm[1])) {
        json(detailsMap.get(dm[1]));
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

  for (let i = 0; i < lineup.length; i++) {
    const item = server.state.items[i];
    item.name = `${i}-${lineup[i].slug}`;
    item.online = true;
    item.version = 'v1.8.2';
    item.state.ram_total = (m[lineup[i].slug]?.memGiB ?? 4) * GiB;
    detailsMap.set(ID(i), {
      ...structuredClone(item),
      hardware: hardwareFor('AMD Ryzen 9 9950X', lineup[i].cores, lineup[i].bench),
      management: {benchmark_enabled: true},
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

  const axisTexts = box => box.locator('.hw-radar-axis .hw-radar-axis-text').allTextContents();
  const ringPoints = (box, level) => box.locator(`.hw-radar-grid[data-level="${level}"]`).getAttribute('points');
  const polyPoints = async box => (await box.locator('.hw-radar-poly').getAttribute('points')).trim().split(/\s+/);

  // ---- A. Baseline machine (9950X 2C4G), dark theme -----------------------------------------------------------
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'dark'));
  let {details, hwPane} = await openHardwareTab(page, ID(1));
  const box = hwPane.locator('.hw-bench-box');
  await box.scrollIntoViewIfNeeded();
  assert.equal(await box.getAttribute('data-bench-state'), 'ok');
  assert.equal(await box.locator('.hw-radar-perf .hw-score-caption').textContent(), '性能分');
  assert.equal(await box.locator('.hw-radar-perf .hw-score-big').textContent(), '1,000');
  assert.equal(await box.locator('.hw-radar-perf .hw-score-baseline').textContent(), '基准 1000 = 9950X 2 核 4G');
  assert.deepEqual(await axisTexts(box), ['多核 1,000', '内存容量 1,000', '内存带宽 1,000', '单核 1,000', '4K 读写 1,000', '顺序读写 1,000']);

  // Rings: 4 polygons at 0.3 / 1 / 3 / 10x; only the 1x ring is emphasised and labelled.
  assert.deepEqual(
    await box.locator('.hw-radar-grid').evaluateAll(els => els.map(e => e.getAttribute('data-level'))),
    ['0.3', '1', '3', '10']
  );
  assert.deepEqual(
    await box.locator('.hw-radar-grid').evaluateAll(els => els.map(e => e.classList.contains('is-base'))),
    [false, true, false, false]
  );
  assert.equal(await box.locator('.hw-radar-ring-label').textContent(), '基准');
  assert.equal(await box.locator('.hw-radar-spoke').count(), 6);
  const widths = await box.locator('.hw-radar-grid').evaluateAll(els => els.map(e => getComputedStyle(e).strokeOpacity + '|' + getComputedStyle(e).stroke));
  assert.notEqual(widths[1], widths[0], '1x ring line differs from the other rings');
  assert.equal(widths[0], widths[2]);
  // R = 104, centre (180,140): ring radii 0.3 -> 24.8, 1 -> 52, 3 -> 76.8, 10 -> 104 (top vertex)
  const top = async level => (await ringPoints(box, level)).split(' ')[0];
  assert.equal(await top('1'), '180.0,88.0');
  assert.equal(await top('10'), '180.0,36.0');
  assert.equal(await top('0.3'), `180.0,${(140 - 104 * (Math.log10(0.3) + 1) / 2).toFixed(1)}`);
  assert.equal(await top('3'), `180.0,${(140 - 104 * (Math.log10(3) + 1) / 2).toFixed(1)}`);
  // ratio 1 on every corner -> polygon coincides with the 1x ring
  assert.equal((await box.locator('.hw-radar-poly').getAttribute('points')).trim(), (await ringPoints(box, '1')).trim());
  // No old text left.
  const benchText = await box.textContent();
  assert.doesNotMatch(benchText, /取最近 3 次的中位数/);
  assert.doesNotMatch(benchText, /分数 = /);
  assert.doesNotMatch(benchText, /CPU 稳定 \d/, 'CPU stability is no longer a radar corner');
  assert.equal(await box.locator('.hw-radar-axis[data-radar-key="cpu_stable"]').count(), 0);

  // Stability line under the radar (7 days: no day suffix).
  const stab = box.locator('.hw-bench-radar-col .hw-radar-stability');
  assert.equal(await stab.textContent(), 'CPU 稳定 ×1.00 · 7 天平均 steal 0.0%');
  const geo = await box.evaluate(el => {
    const col = el.querySelector('.hw-bench-radar-col').getBoundingClientRect();
    const svg = el.querySelector('.hw-radar-svg').getBoundingClientRect();
    const s = el.querySelector('.hw-radar-stability').getBoundingClientRect();
    return {below: s.top >= svg.bottom - 1, inside: s.bottom <= col.bottom + 1 && s.left >= col.left - 1 && s.right <= col.right + 1};
  });
  assert.equal(geo.below, true, 'stability row sits below the radar');
  assert.equal(geo.inside, true, 'stability row inside the radar column');

  // Table: header, 8 rows in the new order, points with thousands separator.
  assert.deepEqual(await box.locator('.hw-subscore-head .hw-subscore-colhead').allTextContents(), ['子项', '实测值', '积分']);
  assert.deepEqual(await box.locator('.hw-subscore-row[data-subitem]').evaluateAll(els => els.map(e => e.dataset.subitem)), SUB_KEYS);
  assert.deepEqual(await box.locator('.hw-subscore-row[data-subitem] .hw-subscore-label').allTextContents(), SUB_LABELS);
  assert.deepEqual(await box.locator('.hw-subscore-row[data-subitem] .hw-subscore-val').allTextContents(), Array(8).fill('1,000'));
  assert.equal(await box.locator('[data-subitem="cpu_multi"] .hw-subscore-raw').textContent(), '10,891 份/秒 · 2 线程 · 效率 95%');
  assert.equal(await box.locator('[data-subitem="mem_size"] .hw-subscore-raw').textContent(), '4 GiB');
  assert.equal(await box.locator('[data-subitem="cpu_steal"]').count(), 0, 'no CPU stability row in the table');
  await capture(page, 'perf-9950x-2c4g-dark', box);

  // Hover: memory capacity and 4K read/write tooltips.
  const tooltip = box.locator('.hw-radar-tooltip');
  await box.locator('.hw-radar-axis[data-radar-key="mem_size"] .hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(await tooltip.locator('.hw-radar-tip-line').allTextContents(), ['4 GiB']);
  assert.equal(await tooltip.locator('.hw-radar-tip-label').textContent(), '内存容量');
  assert.equal(await tooltip.locator('.hw-radar-tip-score').textContent(), '1,000');
  assert.ok(await box.locator('[data-subitem="mem_size"]').evaluate(e => e.classList.contains('is-radar-highlight')));
  await box.locator('.hw-radar-axis[data-radar-key="disk_random"] .hw-radar-axis-text').hover();
  assert.deepEqual(await tooltip.locator('.hw-radar-tip-line').allTextContents(), ['读 128.7 MB/s · 31,413 IOPS', '写 34.4 MB/s · 8,397 IOPS']);
  await page.mouse.move(4, 4);
  await tooltip.waitFor({state: 'hidden'});

  // ---- B. Four-core 8G box: points above the baseline, polygon outside the 1x ring ----------------------------
  ({hwPane} = await openHardwareTab(page, ID(0)));
  await box.scrollIntoViewIfNeeded();
  assert.equal(await box.locator('.hw-score-big').textContent(), '1,559');
  assert.deepEqual(await axisTexts(box), ['多核 2,147', '内存容量 2,000', '内存带宽 1,000', '单核 1,000', '4K 读写 1,000', '顺序读写 1,000']);
  const p0 = await polyPoints(box);
  const frac2 = Math.log10(23380 / 10890.6) / 2 + 0.5;
  assert.equal(p0[0], `180.0,${(140 - 104 * frac2).toFixed(1)}`, 'multi 2.147x uses the log scale');
  assert.equal(await box.locator('[data-subitem="mem_size"] .hw-subscore-raw').textContent(), '8 GiB');
  assert.equal(await box.locator('[data-subitem="cpu_multi"] .hw-subscore-val').textContent(), '2,147');
  await box.locator('.hw-radar-axis[data-radar-key="mem_size"] .hw-radar-axis-text').hover();
  assert.deepEqual(await tooltip.locator('.hw-radar-tip-line').allTextContents(), ['8 GiB']);
  await page.mouse.move(4, 4);

  // ---- C. The remaining machines: points on the big number ----------------------------------------------------
  const bigByIndex = {2: '858', 3: '569', 4: '396', 5: '301', 6: '158'};
  for (const [idx, big] of Object.entries(bigByIndex)) {
    ({hwPane} = await openHardwareTab(page, ID(Number(idx))));
    await box.scrollIntoViewIfNeeded();
    assert.equal(await box.locator('.hw-score-big').textContent(), big, `machine ${idx}`);
    if (idx === '2') {
      assert.deepEqual(await axisTexts(box), ['多核 603', '内存容量 500', '内存带宽 1,185', '单核 1,126', '4K 读写 1,968', '顺序读写 5,265']);
      assert.deepEqual(await box.locator('.hw-subscore-row[data-subitem] .hw-subscore-val').allTextContents(),
        ['603', '1,126', '1,185', '500', '651', '3,285', '2,793', '7,737']);
      await capture(page, 'perf-9700x-dark', box);
    }
    if (idx === '6') {
      // 8168: memory 0.074x and sequential 0.098x are below 0.1 -> centre; multi 0.134x still on the scale.
      const p = await polyPoints(box);
      assert.equal(p[2], '180.0,140.0', 'memory < 0.1x at centre');
      assert.equal(p[5], '180.0,140.0', 'sequential < 0.1x at centre');
      assert.notEqual(p[0], '180.0,140.0');
      assert.deepEqual(await axisTexts(box), ['多核 134', '内存容量 500', '内存带宽 74', '单核 134', '4K 读写 143', '顺序读写 98']);
      await capture(page, 'perf-8168-dark', box);
    }
  }

  // ---- D. Edge ratios (0.1x, 1x, 10x, >10x, null, <0.1x) ------------------------------------------------------
  ({hwPane} = await openHardwareTab(page, ID(7)));
  await box.scrollIntoViewIfNeeded();
  assert.deepEqual(await axisTexts(box), ['多核 100', '内存容量 1,000', '内存带宽 10,000', '单核 12,000', '4K 读写 —', '顺序读写 50']);
  const pe = await polyPoints(box);
  assert.equal(pe[0], '180.0,140.0', 'ratio 0.1 -> centre');
  assert.equal(pe[1], '225.0,114.0', 'ratio 1 -> 1x ring (angle -30deg)');
  assert.equal(pe[2], '270.1,192.0', 'ratio 10 -> outer ring (angle 30deg)');
  assert.equal(pe[3], '180.0,244.0', 'ratio 12 is clamped to the outer ring (bottom)');
  assert.equal(pe[4], '180.0,140.0', 'null ratio -> centre');
  assert.equal(pe[5], '180.0,140.0', 'ratio 0.05 -> centre');
  assert.deepEqual(
    await box.locator('.hw-radar-axis').evaluateAll(els => els.map(e => e.getAttribute('data-ratio'))).then(a => a.map(v => (v === 'null' ? v : Number(v).toFixed(2)))),
    ['0.10', '1.00', '10.00', '12.00', 'null', '0.05']
  );
  const nullAxis = box.locator('.hw-radar-axis[data-radar-key="disk_random"]');
  assert.equal(await nullAxis.locator('.hw-radar-dot').count(), 0, 'no dot for the null corner');
  assert.equal(await nullAxis.getAttribute('data-points'), 'null');
  assert.equal(await box.locator('.hw-bench-radar-col .hw-radar-stability').count(), 0, 'stability null -> no row');
  assert.equal(await box.locator('.hw-badge-warn').textContent(), '部分项未测');
  assert.equal(await box.locator('[data-subitem="disk_rand_read"] .hw-subscore-raw').textContent(), '未测');
  assert.equal(await box.locator('[data-subitem="disk_rand_read"] .hw-subscore-val').textContent(), '—');
  await nullAxis.locator('.hw-radar-axis-text').hover();
  await tooltip.waitFor({state: 'visible'});
  assert.deepEqual(await tooltip.locator('.hw-radar-tip-line').allTextContents(), ['读 未测', '写 未测']);
  await page.mouse.move(4, 4);

  // ---- E. Stability line with fewer than 7 days of data -------------------------------------------------------
  ({hwPane} = await openHardwareTab(page, ID(8)));
  await box.scrollIntoViewIfNeeded();
  assert.equal(await box.locator('.hw-radar-stability').textContent(), 'CPU 稳定 ×0.95 · 7 天平均 steal 2.0%（3.5 天）');
  assert.equal(await box.locator('.hw-score-big').textContent(), '950');

  // ---- F. timeout / unsupported / no_data sub-items -----------------------------------------------------------
  ({hwPane} = await openHardwareTab(page, ID(9)));
  await box.scrollIntoViewIfNeeded();
  assert.equal(await box.locator('[data-subitem="disk_rand_write"] .hw-subscore-raw').textContent(), '超时');
  assert.equal(await box.locator('[data-subitem="disk_rand_write"] .hw-subscore-val').textContent(), '10');
  assert.equal(await box.locator('[data-subitem="cpu_single"] .hw-subscore-raw').textContent(), '未测');
  assert.equal(await box.locator('[data-subitem="cpu_single"] .hw-subscore-val').textContent(), '—');
  assert.equal(await box.locator('[data-subitem="disk_seq_write"] .hw-subscore-raw').textContent(), '未测');
  assert.equal(await box.locator('[data-subitem="disk_seq_write"] .hw-subscore-val').textContent(), '—');
  assert.equal(await box.locator('[data-subitem="disk_rand_read"] .hw-subscore-val').textContent(), '1,000');
  assert.match((await axisTexts(box))[3], /^单核 —$/);

  // ---- G. Light theme screenshot ------------------------------------------------------------------------------
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'light'));
  ({hwPane} = await openHardwareTab(page, ID(1)));
  await box.scrollIntoViewIfNeeded();
  await capture(page, 'perf-9950x-2c4g-light', box);

  // ---- H. Score popup: card hover and detail overview show points ---------------------------------------------
  await page.keyboard.press('Escape');
  await page.locator('#device-details[open]').waitFor({state: 'hidden'});
  const popup = page.locator('#device-score-tooltip');
  const stamp = page.locator(`.agent-card[data-agent-id="${ID(0)}"] .score-stamp-card`);
  await stamp.scrollIntoViewIfNeeded();
  await page.waitForFunction(() => !document.documentElement.classList.contains('score-scrolling'));
  await page.mouse.move(0, 0);
  await stamp.hover();
  await popup.waitFor();
  assert.equal(await popup.locator('.score-resource-note').textContent(), '性能 1,559 · 余量 86.2');
  await page.mouse.move(0, 0);
  await popup.waitFor({state: 'hidden'});
  await stamp.click();
  const det = page.locator('#device-details[open]');
  await det.waitFor();
  assert.equal(await det.locator('.score-breakdown .score-resource-note').textContent(), '性能 1,559 · 余量 86.2');

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});

// -------------------------------------------------------------------------------------------------------------------
const LOGIN_HTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="color-scheme" content="light dark"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>404-probe · 登录</title><script src="/theme.js"></script><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/skin.css"></head>
<body><main class="login"><article class="login-card"><h1>404-probe</h1><p>管理员登录</p>
<form method="post" action="/login"><input type="text" autocomplete="username" value="404-probe" hidden tabindex="-1" aria-hidden="true"><input type="hidden" name="csrf_token" value="synthetic">
<label for="password">密码</label><input id="password" name="password" type="password" maxlength="1024" required autocomplete="current-password" autofocus>
<button type="submit">登录</button></form></article></main></body></html>`;

test('v1.8.2 CC-S6 browser: restore success = 401 after 202, outcome notice on the login page, helper_timeout', {timeout: 240000}, async t => {
  let outcomeMode = 'succeeded';
  let statusQueue = [];
  let statusFallback = {status: 200, body: {state: 'idle'}};
  const outcomeCalls = [];
  const restorePosts = [];
  let posted = false; // the status endpoint only reports queued states once a restore was submitted
  const FAKE_KEY = 'AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ';

  const server = await start({
    n: 2,
    handle({req, res, url, body, json}) {
      if (url.pathname === '/login') {
        res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
        res.end(LOGIN_HTML);
        return true;
      }
      if (url.pathname === '/skin.css') {
        res.writeHead(200, {'Content-Type': 'text/css'});
        res.end('');
        return true;
      }
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.2', upgrade_eligible: false, one_click_install: false, backup_available: true});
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
      if (url.pathname === '/api/v1/web/settings/backup') {
        json({
          revision: 3, enabled: true, endpoint: 'https://acc.r2.cloudflarestorage.com', bucket: 'probe-backups', prefix: '404-probe/',
          keep: 30, daily_at: '04:00', credentials_saved: true, recipient_saved: true, running: false,
          last_success: NOW - 3600000, last_size: 1843200, object_count: 2, next: NOW + 7200000, alert: false, overdue: false,
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/objects') {
        json({objects: [{name: '404-probe/2026-12-11T040000Z.tar.zst.age', size: 12460000, last_modified: 1796961600000}]});
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/restore' && req.method === 'POST') {
        restorePosts.push(body);
        posted = true;
        json({restore_id: 'rst-cc6'}, 202);
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/restore/status') {
        const next = !posted ? {status: 200, body: {state: 'idle'}} : (statusQueue.length ? statusQueue.shift() : statusFallback);
        json(next.body, next.status);
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/restore/outcome') {
        outcomeCalls.push({method: req.method, cookie: req.headers.cookie || ''});
        if (outcomeMode === 'error') { json({error: {code: 'rate_limited'}}, 429); return true; }
        if (outcomeMode === 'drop') { res.destroy(); return true; }
        if (outcomeMode === 'garbage') { json({state: 'weird'}); return true; }
        json({state: outcomeMode});
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

  const context = await browser.newContext({viewport: {width: 1280, height: 860}, locale: 'zh-CN'});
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

  async function submitRestoreFromPage() {
    posted = false;
    await page.goto(server.base + '/#backup', {waitUntil: 'domcontentloaded'});
    await page.locator('#backup-restore').waitFor({state: 'visible'});
    await page.locator('#backup-restore-list-btn').click();
    await page.locator('#backup-restore-list .backup-restore-row').first().click();
    await page.locator('#backup-restore-key').fill(FAKE_KEY);
    await page.locator('#backup-restore-submit').click();
    await page.locator('#backup-restore-submit').click();
  }

  // 1. 202 then an immediate 401 (never saw "restoring") -> login page with restored=1; outcome says succeeded.
  outcomeMode = 'succeeded';
  statusQueue = [{status: 401, body: {error: {code: 'unauthorized'}}}];
  statusFallback = {status: 401, body: {error: {code: 'unauthorized'}}};
  await submitRestoreFromPage();
  await page.waitForURL(u => u.pathname === '/login' && u.searchParams.get('restored') === '1');
  assert.equal(restorePosts.length, 1);
  const notice = page.locator('.login-card .login-notice');
  await notice.waitFor({state: 'visible'});
  assert.equal(await notice.textContent(), '已恢复，请用备份里的密码登录');
  assert.equal(await notice.evaluate(el => el.classList.contains('is-error')), false);
  assert.equal(await page.locator('.login-card .login-notice').count(), 1);
  assert.equal(outcomeCalls.length, 1, 'outcome asked exactly once');
  assert.equal(outcomeCalls[0].method, 'GET');
  await capture(page, 'login-restore-succeeded', page.locator('.login-card'));

  // 2. Same flow, outcome failed -> failure notice with the recovery directory.
  outcomeMode = 'failed';
  statusQueue = [{status: 401, body: {error: {code: 'unauthorized'}}}];
  await submitRestoreFromPage();
  await page.waitForURL(u => u.pathname === '/login' && u.searchParams.get('restored') === '1');
  await notice.waitFor({state: 'visible'});
  assert.equal(await notice.textContent(), '恢复失败，原数据在 Server 的 /var/lib/404-probe-backup-recovery/');
  assert.equal(await notice.evaluate(el => el.classList.contains('is-error')), true);
  assert.equal(outcomeCalls.length, 2);
  await capture(page, 'login-restore-failed', page.locator('.login-card'));
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'dark'));
  await capture(page, 'login-restore-failed-dark', page.locator('.login-card'));

  // 3. 202, a few progress polls, then 401: still redirected (and "restoring" is not required).
  outcomeMode = 'succeeded';
  statusQueue = [
    {status: 200, body: {state: 'downloading', restore_id: 'rst-cc6', downloaded_bytes: 1, total_bytes: 2}},
    {status: 200, body: {state: 'verifying', restore_id: 'rst-cc6'}},
    {status: 401, body: {error: {code: 'unauthorized'}}},
  ];
  await page.evaluate(() => localStorage.clear());
  await submitRestoreFromPage();
  await page.waitForURL(u => u.pathname === '/login' && u.searchParams.get('restored') === '1', {timeout: 30000});
  await notice.waitFor({state: 'visible'});
  assert.equal(await notice.textContent(), '已恢复，请用备份里的密码登录');

  // 4. outcome none, unknown state, HTTP error and dropped connection -> no notice; the form stays usable.
  for (const mode of ['none', 'garbage', 'error', 'drop']) {
    outcomeMode = mode;
    const before = outcomeCalls.length;
    await page.goto(server.base + '/login?restored=1', {waitUntil: 'load'});
    await page.waitForFunction(() => document.readyState === 'complete');
    await page.waitForTimeout(400);
    // A reset connection may be retried by the browser's network stack; the page itself asks only once.
    if (mode === 'drop') assert.ok(outcomeCalls.length > before, 'drop: outcome requested');
    else assert.equal(outcomeCalls.length, before + 1, `${mode}: one outcome request`);
    assert.equal(await page.locator('.login-card .login-notice').count(), 0, `${mode}: no notice`);
    assert.equal(await page.locator('#password').isVisible(), true);
  }

  // 5. Plain /login (no restored=1) never asks for the outcome.
  const callsBefore = outcomeCalls.length;
  outcomeMode = 'succeeded';
  await page.goto(server.base + '/login', {waitUntil: 'load'});
  await page.waitForTimeout(300);
  assert.equal(outcomeCalls.length, callsBefore);
  assert.equal(await page.locator('.login-card .login-notice').count(), 0);

  posted = true;
  // 6. A reloaded page (this page did not submit the restore) that gets a 401 goes to plain /login.
  statusQueue = [{status: 200, body: {state: 'downloading', restore_id: 'rst-x', downloaded_bytes: 1, total_bytes: 4}}, {status: 401, body: {}}];
  statusFallback = {status: 401, body: {error: {code: 'unauthorized'}}};
  await page.goto(server.base + '/#backup', {waitUntil: 'domcontentloaded'});
  await page.waitForURL(u => u.pathname === '/login', {timeout: 30000});
  assert.equal(new URL(page.url()).search, '', 'not submitted from this page -> no restored flag');

  // 7. helper_timeout shown when the status endpoint reports it.
  statusQueue = [{status: 200, body: {state: 'failed', error_code: 'helper_timeout', message: ''}}];
  statusFallback = {status: 200, body: {state: 'idle'}};
  await page.goto(server.base + '/#backup', {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => document.getElementById('backup-restore-status')?.textContent === '恢复没有开始，请在 Server 上检查恢复服务');
  assert.equal(await page.locator('#backup-restore-status').evaluate(el => el.classList.contains('settings-error')), true);
  await capture(page, 'restore-helper-timeout', page.locator('#backup-restore'));

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});
