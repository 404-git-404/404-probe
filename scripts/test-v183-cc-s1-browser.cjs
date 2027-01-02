// v1.8.3 CC-S1 acceptance suite (frontend only, synthetic fixtures): Device Details -> hardware benchmark
// layout, system page (tiles and cards), management settings list, and "重启" ignoring the install cooldown.
// Set V183_CC_S1_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {MACHINES, buildBenchmark, GiB} = require('./lib/v182-benchmark-fixture.cjs');

const screensDir = process.env.V183_CC_S1_SCREENS || '';
const NOW = Date.now();
const MIN = 60 * 1000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(350);
  await page.screenshot({path: path.join(screensDir, `${name}.png`), animations: 'disabled'});
}

// A dialog scrolls inside itself; give screenshots a tall window so a whole tab fits.
async function captureTab(page, name, {width = 1100, height = 1500} = {}) {
  if (!screensDir) return;
  const before = page.viewportSize();
  await page.setViewportSize({width, height});
  await page.evaluate(() => {
    const dialog = document.querySelector('#device-details');
    const body = dialog.querySelector('.details-body');
    const extra = body.scrollHeight - body.clientHeight;
    if (extra > 0) dialog.style.height = `${dialog.getBoundingClientRect().height + extra}px`;
    body.scrollTop = 0;
  });
  await capture(page, name);
  await page.evaluate(() => { document.querySelector('#device-details').style.height = ''; });
  await page.setViewportSize(before);
}

function hardwareFor(benchmark) {
  return {
    cpu_model: 'AMD Ryzen 9 9950X', cpu_cores: 2, cpu_flags: ['aes', 'avx2'], cpu_host: false,
    vendor: 'QEMU', product: 'Standard PC', virtualization: 'kvm', collected_at: NOW - 5 * MIN,
    details: {
      arch: 'amd64', cpu_sockets: 1, physical_cores: 2, cpu_threads: 2, frequency_mhz: 4300,
      physical_disks: [{
        device: 'vda', size_bytes: 40 * GiB, model: 'NVMe VirtIO', interface: 'virtio', unused: false, empty: false,
        volumes: [{device: 'vda', kind: 'disk'}, {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']}],
      }],
      physical_nics: [{name: 'eth0', driver: 'virtio_net', speed_mbps: 10000, mtu: 1500, state: 'up'}],
      virtualization: 'kvm',
    },
    disks: [],
    benchmark,
  };
}

function healthyChecks() {
  return {
    supported: true, root_status: 'ok', root_collected_at: NOW - 30000,
    certificates: [{path: '/etc/ssl/example/fullchain.pem', domains: 'example-host.example.com', expires_at: NOW + 35 * DAY - HOUR}],
    services: [{name: 'sing-box', state: 'active'}, {name: 'smartdns', state: 'active'}, {name: 'caddy', state: 'active'}],
    service_status: 'ok', failed_units: [], service_restarts: [],
    ntp_status: 'ok', ntp_synchronized: true, time_offset_ms: 12,
    local_dns: {status: 'ok', servers: [{address: '127.0.0.1', result: 'ok', checked_at: new Date(NOW - 2 * MIN).toISOString()}]},
    packages: {status: 'ok', upgradable: 1, security: 0}, debian_major: 13,
    reboot_status: 'ok', reboot_required: false, reboot_packages: [], virtualization: 'kvm',
  };
}

function systemUpdate(extra = {}) {
  return {
    capability: 'available', allowed: true, upgradable: 1, security: 0, running: false,
    held_back: 0, held_back_names: [], next_allowed_at: null, reboot_required: false, reboot_available: false, reboot: null,
    history: [{operation_id: 'op-1', state: 'succeeded', requested_at: NOW - 4 * DAY, finished_at: NOW - 4 * DAY + MIN, upgraded_count: 1, reboot_required: false}],
    ...extra,
  };
}

// Three devices: 0 healthy, 1 needs reboot plus one alert and an install cooldown, 2 offline.
async function openPanel(t, {theme = 'dark', width = 1280, height = 900, handle = null} = {}) {
  const detailsMap = new Map();
  const writes = [];
  const settings = {certificate_directories: ['/opt/certs'], watched_services: ['sing-box', 'caddy.service']};
  const listItems = [];
  const fixture = await start({
    n: 3,
    handle({req, url, body, json}) {
      if (handle && handle({req, url, body, json})) return true;
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.3', upgrade_eligible: true, one_click_install: false});
        return true;
      }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/upgrade-all') { json({state: 'idle'}); return true; }
      if (url.pathname === '/api/v1/web/system-updates') { json(listItems); return true; }
      if (url.pathname === '/api/v1/web/system-updates/batch') { json({state: 'idle'}); return true; }
      const match = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})(.*)$/.exec(url.pathname);
      if (match) {
        const [, id, suffix] = match;
        if (!suffix && req.method === 'GET' && detailsMap.has(id)) { json(detailsMap.get(id)); return true; }
        if (req.method === 'PUT' || req.method === 'PATCH' || req.method === 'POST') {
          writes.push({method: req.method, suffix, body});
          if (suffix === '/system-checks') {
            detailsMap.get(id).system_check_settings = body;
            json(body);
            return true;
          }
          json({ok: true});
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  const names = ['healthy', 'attention', 'offline'];
  for (let i = 0; i < 3; i++) {
    const item = fixture.state.items[i];
    item.name = `${i}-${names[i]}`;
    item.online = i !== 2;
    item.disabled_at = null;
    item.revoked = false;
    item.version = 'v1.8.3';
    item.system_attention = {items: [], ignored: []};
    item.security_baseline = {status: 'ok', snapshot_at: NOW - MIN, changes: [], change_count: 0};
    const checks = healthyChecks();
    const su = systemUpdate();
    if (i === 1) {
      checks.services = [{name: 'sing-box', state: 'active'}, {name: 'smartdns', state: 'inactive'}];
      checks.reboot_required = true;
      checks.reboot_packages = ['dbus'];
      Object.assign(su, {reboot_required: true, reboot_available: true, next_allowed_at: Date.now() + 9 * MIN});
      item.system_attention = {items: [{kind: 'service', item: 'smartdns.service', level: 'danger'}], ignored: []};
      item.security_baseline = {
        status: 'changed', snapshot_at: NOW - MIN, snapshot_digest: 'digest-1', change_count: 1,
        changes: [{kind: 'port', change: 'added', item: {protocol: 'tcp', port: 8443, processes: ['caddy']}}],
      };
      listItems.push({
        agent_id: ID(i), name: item.name, online: true, paused: false, ...su, upgradable: 1,
        packages: [], packages_truncated: false, last: su.history[0],
      });
    }
    const benchmark = buildBenchmark({...MACHINES['8260-2c2g'], name: 'v183'});
    detailsMap.set(ID(i), {
      ...structuredClone(item),
      traffic: structuredClone(item.accumulated_traffic),
      hardware: hardwareFor(benchmark),
      management: {benchmark_enabled: true, country_code_lookup: true},
      system_checks: checks,
      system_update: su,
      system_check_settings: structuredClone(settings),
    });
  }

  const context = await browser.newContext({viewport: {width, height}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => (new URL(route.request().url()).origin === fixture.base ? route.continue() : route.abort()));
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.addInitScript(value => localStorage.setItem('404-probe.theme.v1', value), theme);
  await page.goto(fixture.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  return {page, errors, writes, detailsMap, fixture};
}

async function openTab(page, index, tab) {
  await page.evaluate(([id, key]) => { deviceDetails.close(); deviceDetails.open(id, key); }, [ID(index), tab]);
  const pane = page.locator(`#details-pane-${tab}`);
  await page.waitForFunction(id => agents.get(id)?.detail_loaded && !renderFrame, ID(index));
  const ready = {hardware: '.hw-bench-box', system: '.sys-tile', management: '.details-action-row'}[tab];
  await pane.locator(ready).first().waitFor();
  return pane;
}

const box = locator => locator.evaluate(el => { const r = el.getBoundingClientRect(); return {top: r.top, bottom: r.bottom, left: r.left, right: r.right, width: r.width, height: r.height}; });
const SUB_KEYS = ['cpu_multi', 'cpu_single', 'mem_speed', 'mem_size', 'disk_rand_read', 'disk_rand_write', 'disk_seq_read', 'disk_seq_write'];

async function labelsInside(pane) {
  return pane.locator('.hw-radar-svg').evaluate(svg => {
    const frame = svg.getBoundingClientRect(), col = svg.closest('.hw-bench-radar-col').getBoundingClientRect();
    return [...svg.querySelectorAll('.hw-radar-axis-text, .hw-radar-ring-label')].map(node => {
      const r = node.getBoundingClientRect();
      const inside = o => r.left >= o.left - 0.5 && r.right <= o.right + 0.5 && r.top >= o.top - 0.5 && r.bottom <= o.bottom + 0.5;
      return inside(frame) && inside(col) ? '' : node.textContent;
    }).filter(Boolean);
  });
}

test('v1.8.3 CC-S1 hardware: benchmark first, level halves, eight equal cards, narrow layouts', {timeout: 180000}, async t => {
  const {page, errors, detailsMap} = await openPanel(t);
  let pane = await openTab(page, 0, 'hardware');
  assert.ok(await pane.locator('.hw-pane > *').first().evaluate(el => el.classList.contains('hw-bench-box')), 'benchmark is first');
  const text = await pane.locator('.hw-bench-box').textContent();
  assert.doesNotMatch(text, /基准/);
  assert.equal(await pane.locator('.hw-radar-ring-label').count(), 0);
  assert.equal(await pane.locator('.hw-radar-caption').textContent(), '外圈 = 当前顶级水平');
  const widths = await pane.locator('.hw-radar-grid').evaluateAll(els => els.map(e => parseFloat(getComputedStyle(e).strokeWidth)));
  assert.ok(widths[3] > widths[0] && widths[0] === widths[1] && widths[1] === widths[2], `outer 100 ring is heavier: ${widths}`);
  assert.equal(await pane.locator('.hw-score-caption').textContent(), '性能分');
  assert.match(await pane.locator('.hw-score-big').textContent(), /^\d{1,3}(,\d{3})*$/);
  assert.deepEqual(await pane.locator('.hw-radar-stability > div').allTextContents(), ['CPU 稳定 ×1.00', 'steal 0.0%']);
  assert.deepEqual(await pane.locator('.hw-subscore-row').evaluateAll(els => els.map(e => e.dataset.subitem)), SUB_KEYS);
  assert.match(await pane.locator('[data-subitem="cpu_multi"] .hw-subscore-raw-sub').textContent(), /^2 线程 · 效率 \d+%$/);
  assert.match(await pane.locator('[data-subitem="disk_rand_read"] .hw-subscore-raw-sub').textContent(), /IOPS$/);
  assert.equal(await pane.locator('[data-subitem="mem_size"] .hw-subscore-raw-sub').textContent(), '');

  const check = async (columns, sideBySide) => {
    const cards = await pane.locator('.hw-subscore-row').evaluateAll(els => els.map(e => {
      const r = e.getBoundingClientRect();
      return {h: Math.round(r.height), x: Math.round(r.left)};
    }));
    assert.equal(new Set(cards.map(c => c.h)).size, 1, `equal card heights: ${cards.map(c => c.h)}`);
    assert.equal(new Set(cards.map(c => c.x)).size, columns, `${columns} columns`);
    const left = await box(pane.locator('.hw-bench-radar-col')), right = await box(pane.locator('.hw-bench-subscores'));
    if (sideBySide) {
      assert.ok(left.right <= right.left, 'side by side');
      assert.ok(Math.abs(left.bottom - right.bottom) <= 1 && Math.abs(left.top - right.top) <= 1, `level: ${left.top}/${left.bottom} vs ${right.top}/${right.bottom}`);
    } else assert.ok(right.top >= left.bottom, 'stacked');
    assert.deepEqual(await labelsInside(pane), [], 'no radar label is clipped');
  };
  await check(2, true);
  await capture(page, 'hardware-dark');

  await pane.locator('.hw-radar-axis[data-radar-key="disk_random"] .hw-radar-axis-text').hover();
  assert.deepEqual(await pane.locator('.hw-subscore-row.is-radar-highlight').evaluateAll(els => els.map(e => e.dataset.subitem)), ['disk_rand_read', 'disk_rand_write']);
  await page.mouse.move(0, 0);
  assert.equal(await pane.locator('.hw-subscore-row.is-radar-highlight').count(), 0);

  await page.evaluate(() => window.ProbeTheme.set('light'));
  await capture(page, 'hardware-light');
  await page.evaluate(() => window.ProbeTheme.set('dark'));

  await page.setViewportSize({width: 740, height: 900});
  assert.ok((await box(pane.locator('.hw-pane'))).width < 760);
  await check(2, false);
  await page.setViewportSize({width: 420, height: 900});
  await page.locator('#device-details.tablet-embedded[open] #details-pane-hardware').waitFor();
  assert.ok((await box(pane.locator('.hw-pane'))).width < 480);
  // The phone layout keeps the eight cards in two columns.
  await check(2, false);
  await captureTab(page, 'hardware-narrow', {width: 420, height: 1600});
  await page.setViewportSize({width: 1280, height: 900});
  await page.locator('#device-details:not(.tablet-embedded)[open] #details-pane-hardware').waitFor();

  // timeout / unsupported / no_data, long values and no stability.
  detailsMap.get(ID(0)).hardware.benchmark = buildBenchmark({
    ...MACHINES['9950x-2c4g'], name: 'gaps', steal: null, memGiB: 512, multi: 10890.6 * 40,
    status: {disk_rand_write: 'timeout', cpu_single: 'unsupported', disk_seq_write: 'no_data'},
  });
  await page.reload({waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  pane = await openTab(page, 0, 'hardware');
  const cell = async key => [
    await pane.locator(`[data-subitem="${key}"] .hw-subscore-raw`).textContent(),
    await pane.locator(`[data-subitem="${key}"] .hw-subscore-val`).textContent(),
  ];
  assert.deepEqual(await cell('disk_rand_write'), ['超时', '10']);
  assert.deepEqual(await cell('cpu_single'), ['未测', '—']);
  assert.deepEqual(await cell('disk_seq_write'), ['未测', '—']);
  assert.equal(await pane.locator('.hw-radar-stability').count(), 0);
  await check(2, true);
  assert.deepEqual(errors, []);
});

test('v1.8.3 CC-S1 system: six tiles, merged update card, reboot without cooldown, columns', {timeout: 180000}, async t => {
  const {page, errors} = await openPanel(t);
  let pane = await openTab(page, 0, 'system');
  const tiles = async () => pane.locator('.sys-tile').evaluateAll(els => els.map(e => [e.dataset.tile, e.dataset.tone, e.querySelector('.sys-tile-value').textContent]));
  assert.deepEqual(await tiles(), [
    ['certificate', 'ok', '1 个 · 最近 35 天'], ['service', 'ok', '3 个正常'], ['time', 'ok', '相差 0.0 秒'],
    ['dns', 'ok', '正常'], ['update', 'ok', '1 个待更新'], ['baseline', 'ok', '无变化'],
  ]);
  const tileHeights = await pane.locator('.sys-tile').evaluateAll(els => els.map(e => Math.round(e.getBoundingClientRect().height)));
  assert.equal(new Set(tileHeights).size, 1);
  assert.doesNotMatch(await pane.textContent(), /无告警/);
  assert.deepEqual(await pane.locator('.sys-cards h2').allTextContents(), ['系统更新', '时间同步', '本机 DNS', '服务', '证书', '安全基线', '机器']);
  const card = key => pane.locator(`[data-sys-card="${key}"]`);
  const labels = key => card(key).locator('.details-fact > .details-label').allTextContents();
  assert.deepEqual(await labels('update'), ['待更新', '已运行', '上次结果']);
  assert.deepEqual(await card('update').locator('button').allTextContents(), ['安装']);
  assert.equal(await card('update').locator('.system-pill').count(), 0);
  assert.deepEqual(await labels('clock'), ['NTP', '与 Server', '127.0.0.1']);
  const columns = async () => [await box(card('update')), await box(card('clock'))];
  let [update, clock] = await columns();
  assert.ok(update.right <= clock.left && Math.abs(update.top - clock.top) <= 1 && Math.abs(update.height - clock.height) <= 1, 'two equal columns');
  const columnsTemplate = await pane.locator('.details-fact').evaluateAll(els => [...new Set(els.map(e => getComputedStyle(e).gridTemplateColumns.split(' ')[0]))]);
  assert.deepEqual(columnsTemplate, ['88px']);
  const valueColumns = await card('update').locator('.details-fact').evaluateAll(els => [...new Set(els.map(e => Math.round(e.children[1].getBoundingClientRect().left)))]);
  assert.equal(valueColumns.length, 1, `values line up, 上次结果 included: ${valueColumns}`);
  assert.equal(await card('service').locator('tbody tr').count(), 3);
  assert.equal(await card('certificate').locator('table.system-certificates tbody tr').count(), 1);
  await captureTab(page, 'system-ok');

  pane = await openTab(page, 1, 'system');
  assert.deepEqual(await tiles(), [
    ['certificate', 'ok', '1 个 · 最近 35 天'], ['service', 'danger', '1 个未运行'], ['time', 'ok', '相差 0.0 秒'],
    ['dns', 'ok', '正常'], ['update', 'warning', '1 个 · 需要重启'], ['baseline', 'danger', '1 项变化'],
  ]);
  assert.deepEqual(await labels('update'), ['待更新', '重启原因', '已运行', '上次结果']);
  assert.equal(await card('update').locator('.details-box-head .system-pill').textContent(), '需要重启');
  const install = card('update').locator('.su-install-btn'), reboot = card('update').locator('.su-reboot-btn');
  assert.equal(await install.isDisabled(), true);
  assert.match(await install.textContent(), /^\d+:\d\d$/, 'install counts down');
  assert.equal(await reboot.isDisabled(), false);
  assert.equal(await reboot.textContent(), '重启', 'reboot has no countdown');
  assert.equal(await card('update').locator('.details-box-head button').allTextContents().then(a => a[0]), '重启');
  assert.equal(await card('baseline').locator('table.sb-change-table tbody tr.sb-change-item').count(), 1);
  const lefts = selector => card('baseline').locator(selector).evaluateAll(els => els.map(e => Math.round(e.getBoundingClientRect().left)));
  assert.deepEqual(await lefts('tbody tr.sb-change-item > td'), await lefts('thead th'), 'change cells sit under their headings');
  assert.equal(await card('service').locator('.system-ignore-button').count(), 1);
  await captureTab(page, 'system-attention');

  // A tile scrolls to its card and flashes the border for about a second.
  const flashed = card('baseline');
  await pane.locator('.sys-tile[data-tile="baseline"]').click();
  await page.waitForFunction(() => document.querySelector('[data-sys-card="baseline"].sys-flash'));
  await page.waitForFunction(() => {
    const body = document.querySelector('.details-body').getBoundingClientRect();
    const r = document.querySelector('[data-sys-card="baseline"]').getBoundingClientRect();
    return r.top >= body.top - 2 && r.top < body.bottom - 40;
  });
  await page.waitForFunction(() => !document.querySelector('[data-sys-card="baseline"].sys-flash'), null, {timeout: 3000});
  assert.equal(await flashed.count(), 1);
  await reboot.click();
  await page.locator('#reboot-agent-dialog[open]').waitFor();
  await page.keyboard.press('Escape');

  await page.setViewportSize({width: 740, height: 900});
  pane = await openTab(page, 1, 'system');
  [update, clock] = await columns();
  assert.ok(clock.top >= update.bottom, 'stacked below 760px');
  const rows = await pane.locator('.sys-tile').evaluateAll(els => [...new Set(els.map(e => Math.round(e.getBoundingClientRect().top)))].length);
  assert.equal(rows, 2, '3 x 2 tiles');
  await page.setViewportSize({width: 1280, height: 900});

  pane = await openTab(page, 2, 'system');
  assert.deepEqual((await tiles()).map(([, tone, value]) => [tone, value]).slice(0, 5), Array(5).fill(['off', '无数据']));

  // Settings -> system updates: the list's reboot button also ignores the cooldown.
  await page.evaluate(() => { deviceDetails.close(); location.hash = '#system-updates'; });
  const rowReboot = page.locator('.su-row-reboot');
  await page.locator('.su-row-install[data-cooldown]').waitFor();
  assert.equal(await rowReboot.count(), 1, 'pending packages do not hide an available reboot');
  assert.equal(await rowReboot.textContent(), '重启');
  assert.equal(await rowReboot.isDisabled(), false);
  assert.equal(await rowReboot.getAttribute('data-cooldown'), null);
  assert.deepEqual(errors, []);
});

test('v1.8.3 CC-S1 management: settings list order, switches, quick services', {timeout: 180000}, async t => {
  const {page, errors, writes} = await openPanel(t);
  const pane = await openTab(page, 0, 'management');
  const sections = await pane.locator('.details-management .details-box').evaluateAll(els => els.map(box => [
    box.querySelector('h2').textContent,
    [...box.querySelectorAll('.details-action-row')].filter(row => !row.hidden)
      .map(row => (row.querySelector('.pe-switch span') || row.querySelector('strong')).textContent.trim()),
  ]));
  assert.deepEqual(sections, [
    ['Agent', ['升级', '分组和标签', '重新接入（保留历史）']],
    ['检测', ['公网 IP 检测', '出口地区', 'YouTube 检测', '性能测试', '允许面板安装系统更新和重启', '设备累计流量']],
    ['系统检查', ['证书目录', '关注的服务']],
    ['危险操作', ['暂停监控', '撤销 Agent', '删除设备']],
  ]);
  const last = pane.locator('.details-management > *').last();
  assert.equal(await last.evaluate(el => el.matches('details.details-more') && !el.open), true, '"更多" is last and folded');
  assert.ok((await box(pane.locator('.details-management'))).width <= 720.5);
  const heights = await pane.locator('.details-action-row:visible').evaluateAll(els => els.map(e => e.getBoundingClientRect().height));
  assert.ok(Math.min(...heights) >= 52, `rows are at least 52px: ${heights}`);
  const switches = await pane.locator('input[type=checkbox]').evaluateAll(els => els.map(e => {
    const style = getComputedStyle(e), r = e.getBoundingClientRect();
    const name = e.parentElement.querySelector('span').getBoundingClientRect();
    return style.appearance === 'none' && Math.round(r.width) === 32 && Math.round(r.height) === 18 && r.right <= name.left;
  }));
  assert.equal(switches.length, 5);
  assert.ok(switches.every(Boolean), 'every checkbox is a switch left of its name');
  const dangerColors = await pane.locator('.details-danger .details-action-row button:visible').evaluateAll(els => els.map(e => getComputedStyle(e).borderTopColor));
  const danger = await page.evaluate(() => { const n = document.createElement('i'); n.style.color = 'var(--color-danger)'; document.body.append(n); const c = getComputedStyle(n).color; n.remove(); return c; });
  assert.ok(dangerColors.every(c => c === danger), `red outline: ${dangerColors}`);
  await captureTab(page, 'management-dark');
  await page.evaluate(() => window.ProbeTheme.set('light'));
  await captureTab(page, 'management-light');
  await page.evaluate(() => window.ProbeTheme.set('dark'));

  const watched = pane.locator('[data-setting="watched_services"]');
  const quick = () => watched.locator('.system-chip-add').evaluateAll(els => els.map(e => e.dataset.service));
  assert.deepEqual(await quick(), ['ssh', 'xray', 'smartdns', 'fail2ban', 'nginx', 'docker', 'cloudflared', 'chrony']);
  await watched.getByRole('button', {name: '关注 ssh'}).click();
  await watched.getByRole('button', {name: '移除 ssh'}).waitFor();
  assert.ok(!(await quick()).includes('ssh'));
  await watched.getByRole('button', {name: '移除 ssh'}).click();
  await watched.getByRole('button', {name: '关注 ssh'}).waitFor();
  const saved = writes.filter(w => w.suffix === '/system-checks').map(w => w.body.watched_services);
  assert.deepEqual(saved, [['sing-box', 'caddy.service', 'ssh'], ['sing-box', 'caddy.service']]);
  assert.equal(await watched.getByRole('textbox', {name: '添加关注的服务'}).getAttribute('placeholder'), '其他服务名');

  // A switch still writes through its original endpoint.
  const before = writes.length;
  await pane.getByRole('checkbox', {name: '性能测试', exact: true}).click();
  for (let i = 0; i < 50 && writes.length === before; i++) await page.waitForTimeout(100);
  assert.equal(writes.length, before + 1, 'benchmark switch saved');
  assert.deepEqual(writes.at(-1), {method: 'PUT', suffix: '/checks/benchmark', body: {enabled: false}});
  assert.deepEqual(errors, []);
});
