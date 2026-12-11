// v1.8.2 GM-S4 acceptance suite:
// - Item 7: Settings -> Backup -> Restore section (list, double-confirm, private key hygiene,
//   error codes, 2s status polling, restoring->401 redirect to /login?restored=1 with notice)
// - Item 12: Network Status & Outbounds drawers/overview share Device filter & grouping state,
//   filter bar with "×" clear, and staying on current page when filtering from Network/Outbounds
// - Item 13: Outbound canvas Prev/Next buttons matching drawer order, wrap-around, disabled on <=1,
//   per-machine layout preserved while zoom/pan resets across machines
// - Radar chart refinements: integer sub-item scores + enlarged radar without label clipping
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const BackupSettings = require('../web/static/backup-settings.js');

const screensDir = process.env.V182_GM_S4_SCREENS || '';
const NOW = Date.now();
const MIN = 60 * 1000;
const DAY = 24 * 60 * MIN;
const GiB = 2 ** 30;

const LOGIN_HTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="color-scheme" content="light dark"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>404-probe · 登录</title><script src="/theme.js"></script><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/skin.css"></head>
<body><main class="login"><article class="login-card"><h1>404-probe</h1><p>管理员登录</p>
<form method="post" action="/login"><input type="text" autocomplete="username" value="404-probe" hidden tabindex="-1" aria-hidden="true"><input type="hidden" name="csrf_token" value="synthetic">
<label for="password">密码</label><input id="password" name="password" type="password" maxlength="1024" required autocomplete="current-password" autofocus>
<button type="submit">登录</button></form></article></main></body></html>`;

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

function makeGraph(prefix) {
  return {
    configured: true,
    available: true,
    status: 'connected',
    stale: false,
    graph_state: 'ok',
    updated_at: NOW - 15000,
    graph: {
      nodes: [
        {name: `${prefix}-Proxy`, type: 'selector', current: `${prefix}-HK`, choices: [`${prefix}-HK`, `${prefix}-JP`]},
        {name: `${prefix}-HK`, type: 'vmess', delay_ms: 42},
        {name: `${prefix}-JP`, type: 'vmess', delay_ms: 68},
      ],
    },
  };
}

function makeFleetMachine(item) {
  return {
    agent_id: item.agent_id,
    name: item.name,
    status: item.disabled_at ? 'paused' : item.online ? 'online' : 'offline',
    server_local: Boolean(item.server_local),
    current_alerts: 0,
    alerts_30d: 0,
    last_seen: item.last_seen,
    slow_threshold_ms: 150,
    objects: [
      {slot: 'telecom', region: '上海', isp: '电信', host: '1.1.1.1', port: 443, slot_enabled: true, ipv4_tcp: true},
    ],
    lines: [
      {
        slot: 'telecom',
        status: item.online ? 'normal' : 'offline',
        stats: {samples: 10, state: 'green', p50_ms: 28.5, p95_ms: 35.2, jitter_ms: 1.4, packet_loss_percent: 0},
        spark: [28, 29, 27, 28, 30, 28],
      },
    ],
  };
}

function make9950XHardware() {
  return {
    cpu_model: 'AMD Ryzen 9 9950X',
    cpu_cores: 2,
    cpu_flags: ['aes', 'avx2', 'avx512f'],
    cpu_host: false,
    vendor: 'QEMU',
    product: 'Standard PC',
    virtualization: 'kvm',
    collected_at: NOW - 5 * MIN,
    details: {
      arch: 'amd64',
      cpu_sockets: 1,
      physical_cores: 2,
      cpu_threads: 2,
      frequency_mhz: 4300,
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
      virtualization: 'kvm',
    },
    disk_media: [{device: 'vda', mount: '/', status: 'ssd', median_us: 180, seq_median_us: 120, samples: 64, measured_at: NOW - 10 * MIN}],
    disks: [],
    benchmark: {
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
        skipped: [],
        legacy: false,
      },
      history: [],
    },
  };
}

test('v1.8.2 GM-S4 unit: backup restore formatting and error code translations', () => {
  assert.match(BackupSettings.formatRestoreTime(1796950800000), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/);
  assert.equal(BackupSettings.formatRestoreSizeMB(1234567), '1.2 MB');
  assert.equal(BackupSettings.formatRestoreSizeMB(52428800), '52.4 MB');

  assert.equal(BackupSettings.translateRestoreObjectsError('r2_not_configured'), '先在上面填好 R2 信息并保存');
  assert.equal(BackupSettings.translateRestoreObjectsError('r2_error', 'timeout'), '读取失败：timeout');

  assert.equal(BackupSettings.translateRestoreSubmitError('invalid_private_key'), '私钥格式不对');
  assert.equal(BackupSettings.translateRestoreSubmitError('object_not_found'), '这份备份不存在');
  assert.equal(BackupSettings.translateRestoreSubmitError('restore_running'), '已有恢复在进行');
  assert.equal(BackupSettings.translateRestoreSubmitError('restore_unsupported'), '这台 Server 不支持面板恢复，请用命令行 database restore-backup');
  assert.equal(BackupSettings.translateRestoreSubmitError('upgrade_pending'), '有未完成的 Server 升级');
  assert.equal(BackupSettings.translateRestoreSubmitError('low_space'), '磁盘空间不足');
  assert.equal(BackupSettings.translateRestoreSubmitError('r2_not_configured'), '先在上面填好 R2 信息并保存');
  assert.equal(BackupSettings.translateRestoreSubmitError('r2_error', '502 bad'), '读取失败：502 bad');

  assert.equal(BackupSettings.translateRestoreFailedError('decrypt_failed'), '解密失败，私钥可能不对');
  assert.equal(BackupSettings.translateRestoreFailedError('verify_failed'), '备份校验失败');
  assert.equal(BackupSettings.translateRestoreFailedError('schema_too_new'), '备份来自更新的版本，请先升级 Server');
  assert.equal(BackupSettings.translateRestoreFailedError('download_failed', 'reset by peer'), '下载失败：reset by peer');
  assert.equal(BackupSettings.translateRestoreFailedError('timeout'), '超时');
  assert.equal(BackupSettings.translateRestoreFailedError('helper_failed'), '恢复失败，已回滚');
  assert.equal(BackupSettings.translateRestoreFailedError('rollback_failed', '/var/lib/404-probe-backup-recovery/2026'), '恢复和回滚都失败，原数据在：/var/lib/404-probe-backup-recovery/2026');
});

test('v1.8.2 GM-S4 browser: backup restore UI, double-confirm, status polling, error codes, and login redirect', {timeout: 180000}, async t => {
  let objectsMode = 'ok';
  let submitMode = {status: 202, body: {restore_id: 'rst-1'}};
  let statusQueue = [{status: 200, body: {state: 'idle'}}];
  let statusFallback = {status: 200, body: {state: 'idle'}};
  const restorePosts = [];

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
          revision: 3, enabled: true, endpoint: 'https://acc.r2.cloudflarestorage.com',
          bucket: 'probe-backups', prefix: '404-probe/', keep: 30, daily_at: '04:00',
          credentials_saved: true, recipient_saved: true, running: false,
          last_success: NOW - 3600000, last_size: 1843200, object_count: 2,
          next: NOW + 7200000, alert: false, overdue: false,
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/objects') {
        if (objectsMode === 'not_configured') {
          json({error: {code: 'r2_not_configured', message: 'not configured'}}, 400);
          return true;
        }
        if (objectsMode === 'r2_error') {
          json({error: {code: 'r2_error', message: 'AccessDenied'}}, 502);
          return true;
        }
        if (objectsMode === 'empty') {
          json({objects: []});
          return true;
        }
        json({
          objects: [
            {name: '404-probe/2026-12-11T040000Z.tar.zst.age', size: 12460000, last_modified: 1796961600000},
            {name: '404-probe/2026-12-10T040000Z.tar.zst.age', size: 1234567, last_modified: 1796875200000},
          ],
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/restore' && req.method === 'POST') {
        restorePosts.push(body);
        json(submitMode.body, submitMode.status);
        return true;
      }
      if (url.pathname === '/api/v1/web/backup/restore/status') {
        const next = statusQueue.length > 0 ? statusQueue.shift() : statusFallback;
        if (next.drop) {
          res.destroy();
          return true;
        }
        json(next.body, next.status);
        return true;
      }
      return false;
    },
  });
  t.after(() => server.close());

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

  await page.goto(server.base + '/#backup', {waitUntil: 'domcontentloaded'});
  await page.locator('#backup-restore').waitFor({state: 'visible'});

  // Heading, note, textarea attributes
  assert.equal(await page.locator('#backup-restore h3').textContent(), '恢复');
  assert.equal(await page.locator('#backup-restore > p.settings-note').first().textContent(), '会替换当前全部数据，原数据会另存一份');
  assert.equal(await page.locator('#backup-restore-key').getAttribute('autocomplete'), 'off');
  assert.equal(await page.locator('#backup-restore-key').getAttribute('spellcheck'), 'false');
  assert.equal(await page.locator('#backup-restore-key').getAttribute('placeholder'), 'AGE-SECRET-KEY-1…');
  assert.equal(await page.locator('#backup-restore-submit').isDisabled(), true);

  // List backups: r2_not_configured, r2_error, empty, normal
  objectsMode = 'not_configured';
  await page.locator('#backup-restore-list-btn').click();
  await page.waitForFunction(() => document.getElementById('backup-restore-list-msg').textContent === '先在上面填好 R2 信息并保存');

  objectsMode = 'r2_error';
  await page.locator('#backup-restore-list-btn').click();
  await page.waitForFunction(() => document.getElementById('backup-restore-list-msg').textContent === '读取失败：AccessDenied');

  objectsMode = 'empty';
  await page.locator('#backup-restore-list-btn').click();
  await page.waitForFunction(() => document.getElementById('backup-restore-list-msg').textContent === '没有备份');
  assert.equal(await page.locator('#backup-restore-list').isHidden(), true);

  objectsMode = 'ok';
  await page.locator('#backup-restore-list-btn').click();
  await page.locator('#backup-restore-list .backup-restore-row').first().waitFor({state: 'visible'});
  const rows = page.locator('#backup-restore-list .backup-restore-row');
  assert.equal(await rows.count(), 2);
  assert.equal(await rows.nth(0).locator('input').getAttribute('value'), '404-probe/2026-12-11T040000Z.tar.zst.age');
  assert.equal(await rows.nth(0).locator('.backup-restore-size').textContent(), '12.5 MB');
  assert.match(await rows.nth(0).locator('.backup-restore-time').textContent(), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/);
  assert.equal(await rows.nth(1).locator('.backup-restore-size').textContent(), '1.2 MB');

  // Select first backup + private key hygiene
  await rows.nth(0).click();
  assert.equal(await page.locator('#backup-restore-submit').isDisabled(), true, 'still disabled without private key');

  const FAKE_KEY = 'AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ';
  await page.locator('#backup-restore-key').fill(FAKE_KEY);
  assert.equal(await page.locator('#backup-restore-submit').isDisabled(), false, 'enabled once object and key provided');

  // Capture screenshot of restore list + armed/ready UI
  await page.locator('#backup-restore').scrollIntoViewIfNeeded();
  await capture(page, 'restore-list', page.locator('#backup-restore'));

  // Key must NEVER enter localStorage or sessionStorage
  const checkStorageClean = async () => {
    const dumps = await page.evaluate(() => ({
      ls: JSON.stringify(localStorage),
      ss: JSON.stringify(sessionStorage),
    }));
    assert.ok(!dumps.ls.includes(FAKE_KEY), 'private key must not be in localStorage');
    assert.ok(!dumps.ss.includes(FAKE_KEY), 'private key must not be in sessionStorage');
  };
  await checkStorageClean();

  // Leaving page clears private key textarea
  await page.locator('[data-settings="about"]').click();
  await page.locator('#about').waitFor({state: 'visible'});
  await page.locator('[data-settings="backup"]').click();
  await page.locator('#backup-restore').waitFor({state: 'visible'});
  assert.equal(await page.locator('#backup-restore-key').inputValue(), '', 'private key cleared when leaving backup page');
  await checkStorageClean();

  // Double-confirm check + POST error codes
  const postCases = [
    ['invalid_private_key', 400, '私钥格式不对'],
    ['object_not_found', 404, '这份备份不存在'],
    ['restore_unsupported', 503, '这台 Server 不支持面板恢复，请用命令行 database restore-backup'],
    ['upgrade_pending', 409, '有未完成的 Server 升级'],
    ['low_space', 507, '磁盘空间不足'],
    ['r2_not_configured', 400, '先在上面填好 R2 信息并保存'],
    ['r2_error', 502, '读取失败：R2 unreachable', 'R2 unreachable'],
    ['restore_running', 409, '已有恢复在进行'],
  ];
  for (const [code, httpStatus, expectedText, msg] of postCases) {
    submitMode = {status: httpStatus, body: {error: {code, message: msg || code}}};
    await page.locator('#backup-restore-key').fill(FAKE_KEY);
    const submitBtn = page.locator('#backup-restore-submit');
    const beforeCount = restorePosts.length;
    await submitBtn.click();
    assert.equal(await submitBtn.getAttribute('data-confirm-armed'), 'true');
    assert.equal(await submitBtn.textContent(), '再点一次确认');
    assert.equal(restorePosts.length, beforeCount, 'first click must only arm, not submit');
    await submitBtn.click();
    await page.waitForFunction(exp => document.getElementById('backup-restore-status').textContent === exp, expectedText);
    assert.equal(restorePosts.length, beforeCount + 1, 'second click submits');
    assert.equal(await page.locator('#backup-restore-key').inputValue(), '', 'private key cleared after submit');
    await checkStorageClean();
  }

  // Test downloading -> verifying -> restoring -> 503 restarting -> failed error codes
  submitMode = {status: 202, body: {restore_id: 'rst-progress'}};
  statusQueue = [
    {status: 200, body: {state: 'downloading', restore_id: 'rst-progress', downloaded_bytes: 524288, total_bytes: 1234567}},
    {status: 200, body: {state: 'verifying', restore_id: 'rst-progress'}},
    {status: 200, body: {state: 'restoring', restore_id: 'rst-progress'}},
    {status: 503, body: {error: {code: 'restore_running', message: 'Server is restarting'}}},
    {drop: true},
    {status: 200, body: {state: 'failed', error_code: 'decrypt_failed', message: ''}},
  ];
  statusFallback = {status: 200, body: {state: 'idle'}};

  await page.locator('#backup-restore-key').fill(FAKE_KEY);
  await page.locator('#backup-restore-submit').click();
  await page.locator('#backup-restore-submit').click();

  // downloading state
  await page.waitForFunction(() => document.getElementById('backup-restore-status').textContent === '下载中 42%');
  assert.equal(await page.locator('#backup-restore-bar-track').isVisible(), true);
  assert.equal(await page.locator('#backup-fields').evaluate(el => el.disabled), true, 'backup fieldset disabled during restore');
  assert.equal(await page.locator('#backup-test').isDisabled(), true, 'backup-test disabled during restore');
  assert.equal(await page.locator('#backup-save').isDisabled(), true, 'backup-save disabled during restore');
  assert.equal(await page.locator('#backup-run').isDisabled(), true, 'backup-run disabled during restore');
  assert.equal(await page.locator('#backup-restore-list-btn').isDisabled(), true, 'list button disabled during restore');
  assert.equal(await page.locator('#backup-restore-submit').isDisabled(), true, 'restore button disabled during restore');
  await capture(page, 'restore-downloading', page.locator('#backup-restore'));

  // verifying -> restoring -> restarting (503 + connection drop) -> failed
  await page.waitForFunction(() => document.getElementById('backup-restore-status').textContent === '校验中…');
  assert.equal(await page.locator('#backup-restore-bar-track').isHidden(), true);
  await page.waitForFunction(() => document.getElementById('backup-restore-status').textContent === '恢复中，Server 即将重启…');
  await page.waitForFunction(() => document.getElementById('backup-restore-status').textContent === '正在重启…');
  await page.waitForFunction(() => document.getElementById('backup-restore-status').textContent === '解密失败，私钥可能不对');
  assert.equal(await page.locator('#backup-fields').evaluate(el => el.disabled), false, 'backup fieldset re-enabled after failed');
  assert.equal(await page.locator('#backup-test').isDisabled(), false, 'backup-test re-enabled after failed');
  assert.equal(await page.locator('#backup-restore-list-btn').isDisabled(), false);
  await capture(page, 'restore-failed', page.locator('#backup-restore'));

  // Verify remaining failed error codes directly on page re-entry
  const failCases = [
    ['verify_failed', '', '备份校验失败'],
    ['schema_too_new', '', '备份来自更新的版本，请先升级 Server'],
    ['download_failed', 'network reset', '下载失败：network reset'],
    ['timeout', '', '超时'],
    ['helper_failed', '', '恢复失败，已回滚'],
    ['rollback_failed', '/var/lib/404-probe-backup-recovery/20261211', '恢复和回滚都失败，原数据在：/var/lib/404-probe-backup-recovery/20261211'],
  ];
  for (const [code, msg, expected] of failCases) {
    statusQueue = [{status: 200, body: {state: 'failed', error_code: code, message: msg}}];
    await page.locator('[data-settings="about"]').click();
    await page.locator('[data-settings="backup"]').click();
    await page.waitForFunction(exp => document.getElementById('backup-restore-status').textContent === exp, expected);
  }

  // Opening backup page directly while restore is active (verifying -> restoring -> 401 -> /login?restored=1)
  statusQueue = [
    {status: 200, body: {state: 'verifying', restore_id: 'rst-reopen'}},
    {status: 200, body: {state: 'restoring', restore_id: 'rst-reopen'}},
    {status: 401, body: {error: {code: 'unauthorized'}}},
  ];
  statusFallback = {status: 401, body: {error: {code: 'unauthorized'}}};

  await page.reload({waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => document.getElementById('backup-restore-status')?.textContent === '校验中…');
  assert.equal(await page.locator('#backup-fields').evaluate(el => el.disabled), true, 'other controls disabled on direct open during active restore');
  assert.equal(await page.locator('#backup-test').isDisabled(), true, 'backup-test disabled on direct open during active restore');
  await page.waitForFunction(() => document.getElementById('backup-restore-status')?.textContent === '恢复中，Server 即将重启…');

  // After seeing restoring, 401 redirects to /login?restored=1 and displays notice above form
  await page.waitForURL(u => u.pathname === '/login' && u.searchParams.get('restored') === '1');
  const notice = page.locator('.login-card .login-notice');
  await notice.waitFor({state: 'visible'});
  assert.equal(await notice.textContent(), '已恢复，请用备份里的密码登录');
  const aboveForm = await page.evaluate(() => {
    const n = document.querySelector('.login-card .login-notice');
    const f = document.querySelector('.login-card form');
    return Boolean(n && f && (n.compareDocumentPosition(f) & Node.DOCUMENT_POSITION_FOLLOWING));
  });
  assert.equal(aboveForm, true, 'restored notice must appear above login form');
  await capture(page, 'login-restored', page.locator('.login-card'));

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});

test('v1.8.2 GM-S4 browser: network/outbound filter grouping, filter bar clear, stay on page, canvas prev/next, and radar refinements', {timeout: 180000}, async t => {
  const detailsMap = new Map();
  let fleetServer;
  const server = await start({
    n: 6,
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
      if (url.pathname === '/api/v1/web/network-quality/fleet') {
        const agentId = url.searchParams.get('agent_id');
        const list = fleetServer.state.items.map(makeFleetMachine);
        json({
          now: NOW,
          start: NOW - DAY,
          end: NOW,
          machines: agentId ? list.filter(m => m.agent_id === agentId) : list,
        });
        return true;
      }
      const graphMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/outbound-graph$/.exec(url.pathname);
      if (graphMatch) {
        const item = fleetServer.state.items.find(a => a.agent_id === graphMatch[1]);
        json(makeGraph(item?.name || 'Node'));
        return true;
      }
      const detailMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})$/.exec(url.pathname);
      if (detailMatch && req.method === 'GET' && detailsMap.has(detailMatch[1])) {
        json(detailsMap.get(detailMatch[1]));
        return true;
      }
      return false;
    },
  });
  fleetServer = server;
  t.after(() => server.close());

  // Set names intentionally so flat alphabetical order differs from grouped order!
  // Group 常用 (ID(100)): Zebra-A, Beta-A
  // Group 备用 (ID(101)): Alpha-B, Delta-B
  // Ungrouped (null):     Gamma-U, Echo-U
  const specs = [
    {name: 'Zebra-A', group: ID(100), country: 'US', online: true},
    {name: 'Beta-A',  group: ID(100), country: 'JP', online: true},
    {name: 'Alpha-B', group: ID(101), country: 'HK', online: true},
    {name: 'Delta-B', group: ID(101), country: 'US', online: false},
    {name: 'Gamma-U', group: null,    country: 'SG', online: true},
    {name: 'Echo-U',  group: null,    country: 'DE', online: true},
  ];
  for (let i = 0; i < specs.length; i++) {
    const item = server.state.items[i];
    item.name = specs[i].name;
    item.group_id = specs[i].group;
    item.country_code = specs[i].country;
    item.online = specs[i].online;
    item.disabled_at = null;
    item.version = 'v1.8.2';
    item.search_fields = [specs[i].name, `host-${i}`];
    item.state.ram_total = 4 * GiB;
    item.state.ram_available_bytes = 2.8 * GiB;
    if (i === 0) {
      detailsMap.set(item.agent_id, {
        ...structuredClone(item),
        hardware: make9950XHardware(),
        management: {benchmark_enabled: true},
      });
    }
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

  await page.addInitScript(() => {
    localStorage.setItem('probe.outboundCanvas.tourDone', '1');
  });

  await page.goto(server.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());
  await page.waitForFunction(() => !renderFrame);

  // ---- Part 1: Radar chart two refinements (integer sub-item scores + enlarged radar without label clipping) ----
  await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .score-stamp-card`).click();
  const details = page.locator('#device-details[open]');
  await details.waitFor();
  await details.locator('#details-tab-hardware').click();
  const benchBox = details.locator('#details-pane-hardware .hw-bench-box');
  await benchBox.waitFor({state: 'visible'});
  await benchBox.scrollIntoViewIfNeeded();

  const subScores = await benchBox.locator('.hw-subscore-row[data-subitem] .hw-subscore-val').allTextContents();
  assert.deepEqual(subScores, ['85', '46', '99', '52', '64', '49', '68', '52'], 'sub-item scores must be integers matching radar');

  const radarGeometry = await benchBox.evaluate(box => {
    const col = box.querySelector('.hw-bench-radar-col').getBoundingClientRect();
    const perf = box.querySelector('.hw-radar-perf').getBoundingClientRect();
    const outer = box.querySelector('.hw-radar-grid.is-outer').getBoundingClientRect();
    const labels = [...box.querySelectorAll('.hw-radar-axis-text')].map(el => {
      const r = el.getBoundingClientRect();
      return {
        text: el.textContent,
        insideCol: r.left >= col.left - 1 && r.right <= col.right + 1 && r.top >= col.top - 1 && r.bottom <= col.bottom + 1,
        overlapsPerf: !(r.right <= perf.left - 2 || r.left >= perf.right + 2 || r.bottom <= perf.top - 2 || r.top >= perf.bottom + 2),
      };
    });
    return {colW: col.width, colH: col.height, outerW: outer.width, outerH: outer.height, labels};
  });
  assert.ok(radarGeometry.outerH > 180, `enlarged radar outer hexagon height should exceed 180px, got ${radarGeometry.outerH}`);
  for (const lbl of radarGeometry.labels) {
    assert.equal(lbl.insideCol, true, `radar label "${lbl.text}" must not be clipped outside left box`);
    assert.equal(lbl.overlapsPerf, false, `radar label "${lbl.text}" must not overlap 性能分`);
  }
  await capture(page, 'radar-chart', benchBox);

  await page.keyboard.press('Escape');
  await details.waitFor({state: 'hidden'});

  // ---- Part 2: Network Status & Outbounds filtering and grouping (Item 12) ----
  // Expand Outbounds drawer first (opens #outbounds overview since v1.8.2 Item 14), then switch to #network
  await page.locator('#dashboard-outbounds').click();
  await page.locator('#dashboard-outbounds-machines .ob-machine-nav').first().waitFor({state: 'visible'});
  await page.locator('#dashboard-network').click();
  await page.locator('#network-placeholder .net-fleet').waitFor({state: 'visible'});

  const flatExpected = ['Alpha-B', 'Beta-A', 'Delta-B', 'Echo-U', 'Gamma-U', 'Zebra-A'];
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .net-machine-nav > span').allTextContents(),
    flatExpected,
    'Network drawer flat alphabetical order under 全部设备'
  );
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .ob-machine-nav .ob-nav-name').allTextContents(),
    flatExpected,
    'Outbounds drawer flat alphabetical order under 全部设备'
  );
  assert.equal(await page.locator('#dashboard-network-machines .panel-group-header').count(), 0);
  assert.equal(await page.locator('#dashboard-outbounds-machines .panel-group-header').count(), 0);
  assert.equal(await page.locator('#dashboard-network-machines [data-filter-bar]').count(), 0);
  assert.equal(await page.locator('#dashboard-outbounds-machines [data-filter-bar]').count(), 0);

  // Click 「全部分组」 while on #network -> MUST stay on #network!
  await page.locator('#dashboard-all-groups').click();
  await page.waitForFunction(() => !renderFrame);
  assert.equal(new URL(page.url()).hash, '#network', 'clicking filter on network page must stay on #network');
  assert.equal(await page.locator('#network-placeholder').isVisible(), true);

  const groupedExpected = ['Beta-A', 'Zebra-A', 'Alpha-B', 'Delta-B', 'Echo-U', 'Gamma-U'];
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .panel-group-header > span').allTextContents(),
    ['常用', '备用', '未分组']
  );
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .net-machine-nav > span').allTextContents(),
    groupedExpected
  );
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .panel-group-header > span').allTextContents(),
    ['常用', '备用', '未分组']
  );
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .ob-machine-nav .ob-nav-name').allTextContents(),
    groupedExpected
  );
  // Network fleet overview also grouped with .dashboard-group-header
  assert.equal(await page.locator('#network-placeholder .net-fleet-group .dashboard-group-header').count(), 3);
  assert.match(await page.locator('#dashboard-network-machines [data-filter-bar]').textContent(), /筛选：全部分组/);
  await capture(page, 'network-drawer-grouped');

  // Select single group 「常用」 while on #network -> stays on #network
  await page.locator('#dashboard-groups .dashboard-option').filter({hasText: '常用'}).click();
  await page.waitForFunction(() => !renderFrame);
  assert.equal(new URL(page.url()).hash, '#network', 'selecting single group on network page stays on #network');
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .panel-group-header > span').allTextContents(),
    ['常用']
  );
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .net-machine-nav > span').allTextContents(),
    ['Beta-A', 'Zebra-A']
  );
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .panel-group-header > span').allTextContents(),
    ['常用']
  );
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .ob-machine-nav .ob-nav-name').allTextContents(),
    ['Beta-A', 'Zebra-A']
  );
  assert.match(await page.locator('#dashboard-outbounds-machines [data-filter-bar]').textContent(), /筛选：常用/);
  assert.equal(await page.locator('#network-placeholder .net-fleet-group').count(), 1);

  // Capture outbounds drawer with filter bar scrolled into view
  await page.locator('#dashboard-outbounds-drawer').scrollIntoViewIfNeeded();
  await capture(page, 'outbounds-drawer-filtered', page.locator('#dashboard-panel'));

  // Clear filter via × button in Network drawer -> clears filter and stays on #network
  await page.locator('#dashboard-network-machines [data-clear-filter]').click();
  await page.waitForFunction(() => !renderFrame);
  assert.equal(new URL(page.url()).hash, '#network', 'clearing filter via × stays on #network');
  assert.equal(await page.locator('#dashboard-network-machines [data-filter-bar]').count(), 0);
  assert.equal(await page.locator('#dashboard-outbounds-machines [data-filter-bar]').count(), 0);
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .net-machine-nav > span').allTextContents(),
    flatExpected
  );

  // Click status filter while on #network -> stays on #network
  const statusDetails = page.locator('#dashboard-statuses');
  if (!(await statusDetails.evaluate(d => d.open))) await statusDetails.locator('summary').click();
  await statusDetails.locator('label.dashboard-option').filter({hasText: '离线'}).click();
  await page.waitForFunction(() => !renderFrame);
  assert.equal(new URL(page.url()).hash, '#network', 'clicking status filter on network page stays on #network');
  assert.deepEqual(
    await page.locator('#dashboard-network-machines .net-machine-nav > span').allTextContents(),
    ['Delta-B']
  );
  await page.locator('#dashboard-network-machines [data-clear-filter]').click();
  await page.waitForFunction(() => !renderFrame);

  // ---- Part 3: Outbound Canvas Prev/Next buttons (Item 13) ----
  // Pre-seed a custom saved node layout for Beta-A (ID(1)) to verify per-machine layout on switch
  await page.evaluate(id => {
    localStorage.setItem(`probe.outboundCanvas.layout.${id}`, JSON.stringify({
      v: 2,
      positions: [['Beta-A-Proxy', 148, 92]],
    }));
  }, ID(1));

  // Open first machine in flat list: Alpha-B (ID(2))
  await page.locator('#dashboard-outbounds-machines .ob-machine-nav').first().click();
  await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});

  const prevBtn = page.locator('#outbound-canvas-page [data-ob-nav="prev"]');
  const nextBtn = page.locator('#outbound-canvas-page [data-ob-nav="next"]');
  assert.equal(await prevBtn.textContent(), '上一台');
  assert.equal(await nextBtn.textContent(), '下一台');
  assert.equal(await prevBtn.isDisabled(), false);
  assert.equal(await nextBtn.isDisabled(), false);
  await capture(page, 'canvas-toolbar', page.locator('#outbound-canvas-page .ob-head'));

  // Zoom in on Alpha-B, then switch to Beta-A via 下一台 -> zoom resets to 100% AND Beta-A uses its own saved layout!
  await page.locator('#outbound-canvas-page .ob-zoom-btn[aria-label="放大"]').click();
  await page.locator('#outbound-canvas-page .ob-zoom-btn[aria-label="放大"]').click();
  assert.equal(await page.locator('#outbound-canvas-page .ob-zoom-label').textContent(), '120%');

  const drawerOrderFlat = await page.locator('#dashboard-outbounds-machines [data-ob-agent]').evaluateAll(els => els.map(e => e.dataset.obAgent));
  assert.equal(drawerOrderFlat.length, 6);
  assert.equal(new URL(page.url()).hash, `#outbounds/${drawerOrderFlat[0]}`);

  // Step forward through entire flat list + wrap around to index 0
  for (let step = 1; step <= drawerOrderFlat.length; step++) {
    const expectedId = drawerOrderFlat[step % drawerOrderFlat.length];
    await nextBtn.click();
    await page.waitForFunction(id => location.hash === `#outbounds/${id}`, expectedId);
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
    if (step === 1) {
      // Beta-A: zoom reset to 100%, saved layout position (148, 92) applied!
      assert.equal(await page.locator('#outbound-canvas-page .ob-zoom-label').textContent(), '100%');
      const pos = await page.locator('#outbound-canvas-page .ob-node[data-node-name="Beta-A-Proxy"]').evaluate(el => ({
        left: parseInt(el.style.left, 10),
        top: parseInt(el.style.top, 10),
      }));
      assert.deepEqual(pos, {left: 148, top: 92}, 'switched machine must load its own saved layout');
    }
  }

  // Wrap backwards from index 0 -> last machine
  await prevBtn.click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, drawerOrderFlat[drawerOrderFlat.length - 1]);

  // Switch to 「全部分组」 while on canvas -> stays on canvas page & Prev/Next follow grouped order!
  const currentCanvasHash = new URL(page.url()).hash;
  await page.locator('#dashboard-all-groups').click();
  await page.waitForFunction(() => !renderFrame);
  assert.equal(new URL(page.url()).hash, currentCanvasHash, 'filtering on canvas page stays on canvas');

  const drawerOrderGrouped = await page.locator('#dashboard-outbounds-machines [data-ob-agent]').evaluateAll(els => els.map(e => e.dataset.obAgent));
  assert.deepEqual(
    await page.locator('#dashboard-outbounds-machines .ob-machine-nav .ob-nav-name').allTextContents(),
    groupedExpected
  );
  // Jump to first in grouped list (Beta-A) then click 下一台 -> Zebra-A, click 上一台 -> Beta-A, click 上一台 -> Gamma-U (wrap)
  await page.locator('#dashboard-outbounds-machines [data-ob-agent]').first().click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, drawerOrderGrouped[0]);
  await nextBtn.click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, drawerOrderGrouped[1]);
  await prevBtn.click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, drawerOrderGrouped[0]);
  await prevBtn.click();
  await page.waitForFunction(id => location.hash === `#outbounds/${id}`, drawerOrderGrouped[drawerOrderGrouped.length - 1]);

  // Clear filter from Outbounds drawer × -> stays on canvas
  const hashBeforeClear = new URL(page.url()).hash;
  await page.locator('#dashboard-outbounds-machines [data-clear-filter]').click();
  assert.equal(new URL(page.url()).hash, hashBeforeClear, 'clearing filter in outbounds drawer stays on canvas');

  // Filter down to a single machine -> Prev and Next buttons become disabled!
  await page.locator('#dashboard-search').fill('Beta-A');
  await page.waitForFunction(() => document.querySelectorAll('#dashboard-outbounds-machines [data-ob-agent]').length === 1);
  assert.equal(await prevBtn.isDisabled(), true, 'prev button disabled when only 1 machine');
  assert.equal(await nextBtn.isDisabled(), true, 'next button disabled when only 1 machine');

  assert.deepEqual(pageErrors, [], `Unexpected page errors: ${pageErrors.join('; ')}`);
});
