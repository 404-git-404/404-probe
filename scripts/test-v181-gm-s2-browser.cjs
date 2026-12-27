'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const DashboardModel = require('../web/static/dashboard-model.js');
const StatusRow = require('../web/static/status-row.js');
const SystemChecks = require('../web/static/system-checks.js');
const BatchOperations = require('../web/static/batch-operations.js');

const NOW = Date.now();
const MIN = 60 * 1000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

test('v1.8.1 GM-S2 unit: reboot status, conflict errors, history notes, health badge, and copy', () => {
  // 1. 409 reboot conflict error mapping
  assert.equal(SystemChecks.rebootConflictText('reboot_offline'), '设备离线，不能重启');
  assert.equal(SystemChecks.rebootConflictText('reboot_busy'), '系统更新或重启正在进行');
  assert.equal(SystemChecks.rebootConflictText('reboot_not_required'), '机器已经不需要重启');
  assert.equal(SystemChecks.rebootConflictText('reboot_unsupported'), '当前 Agent 不支持面板重启');
  assert.equal(SystemChecks.rebootConflictText('reboot_not_allowed'), '未允许面板更新和重启');
  assert.equal(SystemChecks.rebootConflictText('reboot_other'), '现在不能重启（reboot_other）');

  // 2. Detail reboot status mapping (every row of section 3 table)
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'requested'}, true), {
    text: '重启中…',
    tone: 'neutral',
    state: 'requested',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'rebooting'}, false), {
    text: '重启中…',
    tone: 'neutral',
    state: 'rebooting',
    stale: false,
  });
  const finishedAt = Date.UTC(2026, 11, 7, 10, 20, 0);
  const expectedTime = SystemChecks.formatBaselineTime(finishedAt);
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'succeeded', finished_at: finishedAt}, true), {
    text: `上次重启：成功 · ${expectedTime}`,
    tone: 'ok',
    state: 'succeeded',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'timeout'}, false), {
    text: '重启后未恢复连接',
    tone: 'danger',
    state: 'timeout',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'timeout'}, true), {
    text: '上次重启未完成',
    tone: 'muted',
    state: 'timeout',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'rejected', error_code: 'not_required'}, true), {
    text: '上次重启被拒绝：已不需要重启',
    tone: 'muted',
    state: 'rejected',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'rejected', error_code: 'unsupported'}, true), {
    text: '上次重启被拒绝（unsupported）',
    tone: 'muted',
    state: 'rejected',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'failed', error_code: 'no_response'}, true), {
    text: '上次重启失败：Agent 没有响应',
    tone: 'danger',
    state: 'failed',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'failed', error_code: 'updater_failed'}, true), {
    text: '上次重启失败：无法安排重启',
    tone: 'danger',
    state: 'failed',
    stale: false,
  });
  assert.deepEqual(SystemChecks.formatRebootStatus({state: 'failed', error_code: 'boom'}, true), {
    text: '上次重启失败（boom）',
    tone: 'danger',
    state: 'failed',
    stale: false,
  });

  // 3. History row reboot note
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'succeeded'}), '已重启');
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'timeout'}), '重启后未恢复连接');
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'requested'}), '重启未完成');
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'rebooting'}), '重启未完成');
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'rejected', error_code: 'not_required'}), '重启未完成');
  assert.equal(SystemChecks.formatHistoryRebootNote({state: 'failed', error_code: 'no_response'}), '重启未完成');
  assert.equal(SystemChecks.formatHistoryRebootNote(null), '');

  // 4. DashboardModel health ("需要关注") ONLY when timeout + offline (not paused/revoked)
  const baseAgent = {
    agent_id: ID(0),
    name: 'Node-A',
    online: true,
    disabled_at: null,
    revoked: false,
    version: 'v1.8.1',
    resources: {known: true, stale: false, cpu_percent: 10, ram_percent: 20, disk_percent: 30, collected_at: NOW, max_age_ms: 600000},
    network: {known: true, monitored: true, active: false, expires_at: NOW + 60000},
    system_attention: {items: [], ignored: []},
    security_baseline: {status: 'ok'},
  };
  const server = {version: 'v1.8.1'};

  const cases = [
    {label: 'requested online', online: true, reboot: {state: 'requested'}, wantHealth: false, wantBadge: '重启中', wantTone: 'neutral'},
    {label: 'rebooting offline', online: false, reboot: {state: 'rebooting'}, wantHealth: false, wantBadge: '重启中', wantTone: 'neutral'},
    {label: 'succeeded online', online: true, reboot: {state: 'succeeded', finished_at: NOW - 1000}, wantHealth: false, wantBadge: null},
    {label: 'timeout offline', online: false, reboot: {state: 'timeout'}, wantHealth: true, wantBadge: '重启后未恢复连接', wantTone: 'danger'},
    {label: 'timeout online', online: true, reboot: {state: 'timeout'}, wantHealth: false, wantBadge: null},
    {label: 'timeout paused', online: false, disabled_at: NOW - 1000, reboot: {state: 'timeout'}, wantHealth: false, wantBadge: null},
    {label: 'rejected online', online: true, reboot: {state: 'rejected', error_code: 'not_required'}, wantHealth: false, wantBadge: null},
    {label: 'failed online', online: true, reboot: {state: 'failed', error_code: 'no_response'}, wantHealth: false, wantBadge: null},
  ];
  for (const tc of cases) {
    const agent = {
      ...baseAgent,
      online: tc.online,
      disabled_at: tc.disabled_at ?? null,
      system_update: {capability: 'available', allowed: true, reboot: tc.reboot},
    };
    const f = DashboardModel.flags(agent, server, NOW);
    assert.equal(f.health, tc.wantHealth, `${tc.label}: health mismatch`);
    const badges = DashboardModel.systemBadges(agent, false);
    assert.equal(badges.some(([text]) => text === '重启后未恢复连接'), tc.wantHealth, `${tc.label}: systemBadges mismatch`);
    const rowItems = StatusRow.items(agent, {server, warnings: f, now: NOW});
    const rebootFault = rowItems.faults.find(x => x.kind === 'reboot' || x.kind === 'reboot_timeout');
    if (tc.wantBadge) {
      assert.ok(rebootFault, `${tc.label}: expected status-row badge ${tc.wantBadge}`);
      assert.equal(rebootFault.label, tc.wantBadge, `${tc.label}: badge label`);
      assert.equal(rebootFault.tone, tc.wantTone, `${tc.label}: badge tone`);
    } else {
      assert.equal(rebootFault, undefined, `${tc.label}: expected no status-row reboot badge`);
    }
  }

  // 5. Section 4 copy in batch-operations.js
  assert.match(BatchOperations.systemUpdateConflictText('not_allowed'), /允许面板安装系统更新和重启/);
  assert.equal(BatchOperations.systemUpdateConflictText('rebooting'), '正在重启，稍后再试');
  assert.equal(BatchOperations.systemUpdateErrorText('rebooting'), '正在重启，稍后再试');
  assert.deepEqual(
    BatchOperations.itemStatusInfo({status: 'skipped', reason: 'rebooting'}, 'system_update', NOW),
    {text: '跳过（正在重启，稍后再试）', tone: 'muted'}
  );
  assert.deepEqual(
    BatchOperations.itemStatusInfo({status: 'failed', reason: 'rebooting'}, 'system_update', NOW),
    {text: '失败（正在重启，稍后再试）', tone: 'danger'}
  );
});

async function openPage(browser, fixture, {theme = 'dark', width = 1480, height = 940} = {}) {
  const context = await browser.newContext({viewport: {width, height}, locale: 'zh-CN'});
  await context.route('**/*', route => {
    const url = new URL(route.request().url());
    if (url.origin !== fixture.base) return route.abort();
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.goto(fixture.base);
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());
  await page.evaluate(t => window.ProbeTheme.set(t), theme);
  await page.waitForFunction(() => !renderFrame);
  return {context, page, errors};
}

function baseSystemChecks(rebootRequired = true) {
  return {
    supported: true,
    root_status: 'ok',
    root_collected_at: NOW - 30000,
    certificates: [],
    services: [],
    service_status: 'ok',
    failed_units: [],
    service_restarts: [],
    ntp_status: 'ok',
    ntp_synchronized: true,
    time_offset_ms: 12,
    local_dns: {status: 'not_applicable', servers: []},
    packages: {status: 'ok', upgradable: 0, security: 0},
    debian_major: 13,
    reboot_status: 'ok',
    reboot_required: rebootRequired,
    reboot_packages: rebootRequired ? ['linux-image-6.12'] : [],
    virtualization: 'kvm',
  };
}

test('v1.8.1 GM-S2 browser: reboot button, confirm dialog, 202/409, status table, card height, health filter, copy', {timeout: 120000}, async t => {
  const detailsMap = new Map();
  const rebootCalls = [];
  let nextRebootResponse = {status: 202, body: {operation_id: 'a'.repeat(32)}};
  let forceSysUpdateConflict = null;
  let systemUpdatesList = [];
  let sysBatchState = {state: 'idle'};

  const fixture = await start({
    n: 12,
    handle({req, url, body, json}) {
      const method = req.method;
      if (url.pathname === '/api/v1/web/version') {
        json({version: 'v1.8.1', upgrade_eligible: true});
        return true;
      }
      if (url.pathname === '/api/v1/web/scores') {
        json({computed_at: NOW, server_now: NOW, items: {}});
        return true;
      }
      if (url.pathname === '/api/v1/web/upgrade-all' && method === 'GET') {
        json({state: 'idle'});
        return true;
      }
      if (url.pathname === '/api/v1/web/system-updates' && method === 'GET') {
        json(systemUpdatesList);
        return true;
      }
      if (url.pathname === '/api/v1/web/system-updates/batch') {
        if (method === 'GET') {
          json(sysBatchState);
          return true;
        }
        if (method === 'POST') {
          sysBatchState = {
            batch_id: 'b-rebooting-1',
            state: 'finished',
            items: [
              {agent_id: ID(0), name: '00-Reboot-Available', status: 'skipped', reason: 'rebooting'},
            ],
          };
          json({batch: sysBatchState}, 202);
          return true;
        }
      }
      const match = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})(.*)$/.exec(url.pathname);
      if (match) {
        const [, id, suffix] = match;
        if (!suffix && method === 'GET') {
          const detail = detailsMap.get(id);
          if (detail) {
            json(detail);
            return true;
          }
        }
        if (suffix === '/reboot' && method === 'POST') {
          rebootCalls.push({id, body, csrf: req.headers['x-csrf-token']});
          const resp = nextRebootResponse;
          if (resp.onHit) resp.onHit(id);
          json(resp.body, resp.status);
          return true;
        }
        if (suffix === '/system-update' && method === 'POST') {
          if (forceSysUpdateConflict) {
            const code = forceSysUpdateConflict;
            json({error_code: code, error: {code, message: code}}, 409);
            return true;
          }
          json({operation_id: 'u'.repeat(32)}, 202);
          return true;
        }
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  const items = fixture.state.items;
  const specs = [
    {
      name: '00-Reboot-Available',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 2, security: 1, running: false,
        packages: ['openssl', 'curl'], packages_truncated: false,
        reboot_required: true, reboot_available: true, reboot: null,
        history: [
          {
            operation_id: 'op-0a', state: 'succeeded', requested_at: NOW - 10 * MIN, started_at: NOW - 10 * MIN,
            finished_at: NOW - 9 * MIN, upgraded_count: 3, reboot_required: true, log_tail: 'ok',
          },
          {
            operation_id: 'op-0b', state: 'succeeded', requested_at: NOW - 2 * DAY, started_at: NOW - 2 * DAY,
            finished_at: NOW - 2 * DAY + 60000, upgraded_count: 1, reboot_required: true,
            reboot: {operation_id: 'rb-old-1', state: 'succeeded', requested_at: NOW - 2 * DAY + 70000, finished_at: NOW - 2 * DAY + 130000},
          },
          {
            operation_id: 'op-0c', state: 'succeeded', requested_at: NOW - 4 * DAY, started_at: NOW - 4 * DAY,
            finished_at: NOW - 4 * DAY + 60000, upgraded_count: 1, reboot_required: true,
            reboot: {operation_id: 'rb-old-2', state: 'timeout', requested_at: NOW - 4 * DAY + 70000, finished_at: NOW - 4 * DAY + 670000},
          },
          {
            operation_id: 'op-0d', state: 'succeeded', requested_at: NOW - 6 * DAY, started_at: NOW - 6 * DAY,
            finished_at: NOW - 6 * DAY + 60000, upgraded_count: 1, reboot_required: true,
            reboot: {operation_id: 'rb-old-3', state: 'failed', error_code: 'no_response', requested_at: NOW - 6 * DAY + 70000, finished_at: NOW - 6 * DAY + 190000},
          },
        ],
      },
    },
    {
      name: '01-Plain-Normal',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'unsupported', reboot: null,
        history: [
          {
            operation_id: 'op-1', state: 'succeeded', requested_at: NOW - HOUR, started_at: NOW - HOUR,
            finished_at: NOW - HOUR + 30000, upgraded_count: 2, reboot_required: true,
          },
        ],
      },
    },
    {
      name: '02-State-Requested',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'busy',
        reboot: {operation_id: 'rb-2', state: 'requested', requested_at: NOW - 5000, acked_at: null, finished_at: null, error_code: null},
        history: [{operation_id: 'op-2', state: 'succeeded', requested_at: NOW - HOUR, finished_at: NOW - HOUR + 10000, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '03-State-Rebooting',
      online: false,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'busy',
        reboot: {operation_id: 'rb-3', state: 'rebooting', requested_at: NOW - 40000, acked_at: NOW - 38000, finished_at: null, error_code: null},
        history: [{operation_id: 'op-3', state: 'succeeded', requested_at: NOW - HOUR, finished_at: NOW - HOUR + 10000, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '04-State-Succeeded',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: false, reboot_available: false, reboot_blocked: 'already_rebooted',
        reboot: {operation_id: 'rb-4', state: 'succeeded', requested_at: NOW - 20 * MIN, acked_at: NOW - 20 * MIN + 1000, finished_at: NOW - 19 * MIN, error_code: null},
        history: [{operation_id: 'op-4', state: 'succeeded', requested_at: NOW - 25 * MIN, finished_at: NOW - 24 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '05-Timeout-Offline',
      online: false,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'offline',
        reboot: {operation_id: 'rb-5', state: 'timeout', requested_at: NOW - 15 * MIN, acked_at: NOW - 15 * MIN + 1000, finished_at: NOW - 5 * MIN, error_code: null},
        history: [{operation_id: 'op-5', state: 'succeeded', requested_at: NOW - 25 * MIN, finished_at: NOW - 24 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '06-Timeout-Online',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'already_rebooted',
        reboot: {operation_id: 'rb-6', state: 'timeout', requested_at: NOW - 15 * MIN, acked_at: NOW - 15 * MIN + 1000, finished_at: NOW - 5 * MIN, error_code: null},
        history: [{operation_id: 'op-6', state: 'succeeded', requested_at: NOW - 25 * MIN, finished_at: NOW - 24 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '07-Rejected-NotReq',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: false, reboot_available: false, reboot_blocked: 'not_required',
        reboot: {operation_id: 'rb-7', state: 'rejected', requested_at: NOW - 10 * MIN, acked_at: null, finished_at: NOW - 10 * MIN + 1000, error_code: 'not_required'},
        history: [{operation_id: 'op-7', state: 'succeeded', requested_at: NOW - 20 * MIN, finished_at: NOW - 19 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '08-Rejected-Other',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: false, reboot_blocked: 'unsupported',
        reboot: {operation_id: 'rb-8', state: 'rejected', requested_at: NOW - 10 * MIN, acked_at: null, finished_at: NOW - 10 * MIN + 1000, error_code: 'unsupported'},
        history: [{operation_id: 'op-8', state: 'succeeded', requested_at: NOW - 20 * MIN, finished_at: NOW - 19 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '09-Failed-NoResp',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: true,
        reboot: {operation_id: 'rb-9', state: 'failed', requested_at: NOW - 10 * MIN, acked_at: null, finished_at: NOW - 8 * MIN, error_code: 'no_response'},
        history: [{operation_id: 'op-9', state: 'succeeded', requested_at: NOW - 20 * MIN, finished_at: NOW - 19 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '10-Failed-Updater',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: true,
        reboot: {operation_id: 'rb-10', state: 'failed', requested_at: NOW - 10 * MIN, acked_at: NOW - 10 * MIN + 1000, finished_at: NOW - 10 * MIN + 2000, error_code: 'updater_failed'},
        history: [{operation_id: 'op-10', state: 'succeeded', requested_at: NOW - 20 * MIN, finished_at: NOW - 19 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
    {
      name: '11-Failed-Other',
      online: true,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        reboot_required: true, reboot_available: true,
        reboot: {operation_id: 'rb-11', state: 'failed', requested_at: NOW - 10 * MIN, acked_at: null, finished_at: NOW - 10 * MIN + 2000, error_code: 'unknown_err'},
        history: [{operation_id: 'op-11', state: 'succeeded', requested_at: NOW - 20 * MIN, finished_at: NOW - 19 * MIN, upgraded_count: 1, reboot_required: true}],
      },
    },
  ];

  for (let i = 0; i < specs.length; i++) {
    const sp = specs[i];
    const item = items[i];
    item.name = sp.name;
    item.version = 'v1.8.1';
    item.online = sp.online;
    item.disabled_at = null;
    item.revoked = false;
    item.tag_ids = [];
    item.group_id = null;
    item.network = {known: true, monitored: true, active: false, checked_at: NOW - 1000, expires_at: NOW + 600000};
    item.resources = {known: true, stale: false, cpu_percent: 12, ram_percent: 24, disk_percent: 30, collected_at: NOW - 1000, max_age_ms: 600000};
    item.renewal = {type: 'upcoming', days: 40, date: '2027-01-20', timezone: 'UTC'};
    item.system_attention = {items: [], ignored: []};
    item.security_baseline = {status: 'ok'};
    item.disk_alert = {active: [], last: null, count_30d: 0, needs_attention: false};
    item.system_update = {
      capability: sp.su.capability,
      allowed: sp.su.allowed,
      upgradable: sp.su.upgradable,
      running: sp.su.running,
      held_back: 0,
      held_back_names: [],
      lists_updated_at: NOW - 5 * MIN,
      next_allowed_at: null,
      reboot_required: sp.su.reboot_required,
      reboot_available: sp.su.reboot_available,
      ...(sp.su.reboot_blocked ? {reboot_blocked: sp.su.reboot_blocked} : {}),
      reboot: sp.su.reboot,
    };
    detailsMap.set(ID(i), {
      ...structuredClone(item),
      traffic: structuredClone(item.accumulated_traffic),
      system_checks: baseSystemChecks(sp.su.reboot_required),
      system_update: structuredClone(sp.su),
    });
  }

  systemUpdatesList = [
    {
      agent_id: ID(0), name: '00-Reboot-Available', server_local: false, online: true, paused: false,
      capability: 'available', allowed: true, upgradable: 2, security: 1, running: false,
      packages: ['openssl', 'curl'], packages_truncated: false, last: specs[0].su.history[0],
    },
  ];

  const {launch} = require('./lib/v11-panel-fixture.cjs');
  const browser = await launch();
  t.after(() => browser.close());

  const {context, page, errors} = await openPage(browser, fixture);
  t.after(() => context.close());

  // ---- A. Card status-row badges & identical card heights ----
  const cardHeight = id => page.locator(`.agent-card[data-agent-id="${id}"]`).evaluate(el => Math.round(el.getBoundingClientRect().height));
  const plainHeight = await cardHeight(ID(1));
  const requestedHeight = await cardHeight(ID(2));
  const rebootingHeight = await cardHeight(ID(3));
  const timeoutOfflineHeight = await cardHeight(ID(5));
  assert.equal(requestedHeight, plainHeight, 'Card with requested 重启中 must match plain card height');
  assert.equal(rebootingHeight, plainHeight, 'Card with rebooting 重启中 must match plain card height');
  assert.equal(timeoutOfflineHeight, plainHeight, 'Card with timeout 重启后未恢复连接 must match plain card height');

  // Verify status-row badges across all 12 cards
  for (let i = 0; i < specs.length; i++) {
    const row = page.locator(`.agent-card[data-agent-id="${ID(i)}"] .status-row`);
    const badges = row.locator('.status-fault');
    const texts = await badges.allTextContents();
    if (i === 2 || i === 3) {
      assert.deepEqual(texts, ['重启中'], `Card ${i} should show 重启中`);
      assert.equal(await badges.first().getAttribute('data-tone'), 'neutral');
    } else if (i === 5) {
      assert.deepEqual(texts, ['重启后未恢复连接'], 'Card 5 (timeout+offline) should show 重启后未恢复连接');
      assert.equal(await badges.first().getAttribute('data-tone'), 'danger');
      // Offline marker still present alongside timeout badge
      assert.ok(await page.locator(`.agent-card[data-agent-id="${ID(5)}"]`).evaluate(el => el.classList.contains('state-offline')));
    } else {
      assert.deepEqual(texts, [], `Card ${i} (${specs[i].name}) should have no reboot status badge`);
    }
  }

  // Verify list view also shows the exact same badges on status-row
  await page.locator('.dashboard-views [data-view="list"]').click();
  await page.locator('#agent-list .banner-row').first().waitFor();
  assert.deepEqual(await page.locator(`.banner-row[data-agent-id="${ID(2)}"] .status-fault`).allTextContents(), ['重启中']);
  assert.deepEqual(await page.locator(`.banner-row[data-agent-id="${ID(3)}"] .status-fault`).allTextContents(), ['重启中']);
  assert.deepEqual(await page.locator(`.banner-row[data-agent-id="${ID(5)}"] .status-fault`).allTextContents(), ['重启后未恢复连接']);
  assert.deepEqual(await page.locator(`.banner-row[data-agent-id="${ID(6)}"] .status-fault`).allTextContents(), []);
  await page.locator('.dashboard-views [data-view="cards"]').click();
  await page.locator(`.agent-card[data-agent-id="${ID(0)}"]`).waitFor();

  // ---- B. "需要关注" (health) counts ONLY timeout + offline (ID(5)) ----
  const healthFilterBtn = page.locator('#overview-health');
  assert.match(await healthFilterBtn.textContent(), /1/);
  await healthFilterBtn.click();
  await page.waitForFunction(() => document.querySelectorAll('.agent-card').length === 1);
  assert.equal(await page.locator('.agent-card').first().getAttribute('data-agent-id'), ID(5));
  await healthFilterBtn.click();
  await page.waitForFunction(() => document.querySelectorAll('.agent-card').length === 12);

  async function openSystemTab(id) {
    const card = page.locator(`.agent-card[data-agent-id="${id}"]`);
    await card.locator('.detail-toggle').click();
    const details = page.locator('#device-details[open]');
    await details.waitFor();
    await details.locator('#details-tab-system').click();
    const suBox = details.locator('#details-pane-system [data-section="system-update"]');
    await suBox.waitFor();
    return {details, suBox};
  }
  async function closeDetails(details) {
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
  }

  // ---- C. Button hidden when reboot_available === false, and reboot_blocked renders NO text ----
  {
    const {details, suBox} = await openSystemTab(ID(1));
    assert.equal(await suBox.locator('.su-reboot-btn').count(), 0, 'Button must be hidden when reboot_available=false');
    const boxText = await suBox.textContent();
    assert.doesNotMatch(boxText, /unsupported/, 'reboot_blocked must not render any text');
    assert.equal(await suBox.locator('.su-reboot-status').count(), 0);
    await closeDetails(details);
  }

  // ---- D. Verify EVERY row of Section 3 table in Details -> System -> System Update ----
  const expectedDetailRows = [
    {idx: 2, text: '重启中…', tone: 'neutral', btn: false},
    {idx: 3, text: '重启中…', tone: 'neutral', btn: false},
    {idx: 4, text: `上次重启：成功 · ${SystemChecks.formatBaselineTime(specs[4].su.reboot.finished_at)}`, tone: 'ok', btn: false},
    {idx: 5, text: '重启后未恢复连接', tone: 'danger', btn: false},
    {idx: 6, text: '上次重启未完成', tone: 'muted', btn: false},
    {idx: 7, text: '上次重启被拒绝：已不需要重启', tone: 'muted', btn: false},
    {idx: 8, text: '上次重启被拒绝（unsupported）', tone: 'muted', btn: false},
    {idx: 9, text: '上次重启失败：Agent 没有响应', tone: 'danger', btn: true},
    {idx: 10, text: '上次重启失败：无法安排重启', tone: 'danger', btn: true},
    {idx: 11, text: '上次重启失败（unknown_err）', tone: 'danger', btn: true},
  ];
  for (const row of expectedDetailRows) {
    const {details, suBox} = await openSystemTab(ID(row.idx));
    const statusEl = suBox.locator('.su-reboot-status');
    await statusEl.waitFor();
    assert.equal(await statusEl.locator('.details-label').textContent(), '上次重启', `Device ${row.idx} detail label`);
    assert.equal(await statusEl.locator('> span').nth(1).textContent(), row.text.replace(/^上次重启(?:：)?/, ''), `Device ${row.idx} detail text`);
    assert.equal(await statusEl.getAttribute('data-tone'), row.tone, `Device ${row.idx} detail tone`);
    assert.equal(await suBox.locator('.su-reboot-btn').count(), row.btn ? 1 : 0, `Device ${row.idx} button visibility`);
    await closeDetails(details);
  }

  // ---- E. History[] reboot notes + Management switch copy + Single-machine 409 rebooting/not_allowed ----
  {
    const {details, suBox} = await openSystemTab(ID(0));
    // Verify history[] rows reboot notes
    await suBox.locator('.su-history-details summary').click();
    const histNotes = await suBox.locator('.su-history-item .su-history-reboot').allTextContents();
    assert.deepEqual(histNotes, ['已重启', '重启后未恢复连接', '重启未完成']);

    // Verify Management switch label copy ("允许面板安装系统更新和重启")
    await details.locator('#details-tab-management').click();
    const switchText = await details.locator('#details-pane-management [data-check-row="system-update"]').textContent();
    assert.match(switchText, /允许面板安装系统更新和重启/);

    // Verify single-machine system update 409 rebooting & not_allowed copy
    await details.locator('#details-tab-system').click();
    await suBox.locator('.su-install-btn').click();
    const suDialog = page.locator('#system-update-confirm-dialog[open]');
    await suDialog.waitFor();
    forceSysUpdateConflict = 'rebooting';
    await suDialog.locator('button.primary-action').click();
    await suDialog.locator('.dashboard-dialog-error:not([hidden])').waitFor();
    assert.equal(await suDialog.locator('.dashboard-dialog-error').textContent(), '正在重启，稍后再试');

    forceSysUpdateConflict = 'not_allowed';
    await suDialog.locator('button.primary-action').click();
    await suDialog.locator('.dashboard-dialog-error').filter({hasText: '允许面板安装系统更新和重启'}).waitFor();
    forceSysUpdateConflict = null;
    await suDialog.locator('button', {hasText: '取消'}).click();
    await suDialog.waitFor({state: 'hidden'});

    // ---- F. Reboot button + confirm dialog (double-click confirm, 409 x5 with refresh, 202 with close & refresh) ----
    // v1.8.2: Reboot button appears when upgradable === 0 && reboot_available === true
    detailsMap.get(ID(0)).system_update.upgradable = 0;
    await details.locator('#details-tab-overview').click();
    await details.locator('#details-tab-system').click();
    const rebootBtn = suBox.locator('.su-reboot-btn');
    await rebootBtn.waitFor();
    assert.equal(await rebootBtn.textContent(), '重启');
    await rebootBtn.click();

    const dlg = page.locator('#reboot-agent-dialog[open]');
    await dlg.waitFor();
    assert.equal(await dlg.locator('.shell-head h2').textContent(), '重启 00-Reboot-Available');
    assert.equal(await dlg.locator('#reboot-agent-desc').textContent(), '机器会马上重启，通常 1–3 分钟恢复');
    assert.equal(await dlg.locator('#reboot-agent-input').count(), 0);
    const confirmBtn = dlg.locator('#reboot-agent-confirm');
    assert.equal(await confirmBtn.textContent(), '重启');
    assert.equal(await confirmBtn.isDisabled(), false);

    // 1st click arms without sending request
    const callsBeforeArm = rebootCalls.length;
    await confirmBtn.click();
    assert.equal(await confirmBtn.textContent(), '再点一次确认');
    assert.equal(rebootCalls.length, callsBeforeArm);
    // Cancel & reopen resets armed state
    await dlg.locator('#reboot-agent-cancel').click();
    await dlg.waitFor({state: 'hidden'});
    await rebootBtn.click();
    await dlg.waitFor();
    assert.equal(await confirmBtn.textContent(), '重启');

    // Four specified 409 error codes + fallback error code (all show red text + refresh device)
    const conflicts = [
      ['reboot_offline', '设备离线，不能重启'],
      ['reboot_busy', '系统更新或重启正在进行'],
      ['reboot_server_local', 'Server 本机不能从面板重启'],
      ['reboot_not_required', '机器已经不需要重启'],
      ['reboot_other', '现在不能重启（reboot_other）'],
    ];
    for (const [code, expectedText] of conflicts) {
      nextRebootResponse = {status: 409, body: {error_code: code, error: {code, message: 'could not request reboot'}}};
      await confirmBtn.click();
      await confirmBtn.click();
      const errBox = dlg.locator('#reboot-agent-error:not(.hidden)');
      await errBox.filter({hasText: expectedText}).waitFor();
      assert.equal(await errBox.textContent(), expectedText);
      // Verify error text is rendered in red (danger text token, not neutral)
      const isDangerColor = await errBox.evaluate(el => {
        const c = getComputedStyle(el).color;
        const danger = getComputedStyle(document.documentElement).getPropertyValue('--color-danger-text').trim();
        const probe = document.createElement('span');
        probe.style.color = danger;
        document.body.append(probe);
        const expected = getComputedStyle(probe).color;
        probe.remove();
        return c === expected;
      });
      assert.equal(isDangerColor, true, `409 ${code} error must use red danger text color`);
    }

    // 409 refresh hides the underlying reboot button if device became unavailable
    nextRebootResponse = {
      status: 409,
      body: {error_code: 'reboot_not_required', error: {code: 'reboot_not_required', message: 'not required'}},
      onHit(id) {
        const d = detailsMap.get(id);
        d.system_update.reboot_available = false;
        d.system_update.reboot_blocked = 'not_required';
      },
    };
    await confirmBtn.click();
    await confirmBtn.click();
    await page.waitForFunction(() => document.querySelectorAll('#details-pane-system .su-reboot-btn').length === 0);
    // Restore reboot_available for the 202 test
    detailsMap.get(ID(0)).system_update.reboot_available = true;
    delete detailsMap.get(ID(0)).system_update.reboot_blocked;

    // 202 Accepted: sends {} + CSRF header, closes dialog, refreshes device into requested/重启中
    const prevCallCount = rebootCalls.length;
    nextRebootResponse = {
      status: 202,
      body: {operation_id: 'f'.repeat(32)},
      onHit(id) {
        const newReboot = {operation_id: 'f'.repeat(32), state: 'requested', requested_at: Date.now(), acked_at: null, finished_at: null, error_code: null};
        const d = detailsMap.get(id);
        d.system_update.reboot_available = false;
        d.system_update.reboot_blocked = 'busy';
        d.system_update.reboot = newReboot;
        const cardItem = items.find(x => x.agent_id === id);
        cardItem.system_update.reboot_available = false;
        cardItem.system_update.reboot_blocked = 'busy';
        cardItem.system_update.reboot = newReboot;
      },
    };
    await confirmBtn.click();
    await confirmBtn.click();
    await dlg.waitFor({state: 'hidden'});
    assert.equal(rebootCalls.length, prevCallCount + 1);
    assert.deepEqual(rebootCalls.at(-1).body, {});
    assert.equal(rebootCalls.at(-1).csrf, 'synthetic-csrf');
    // Refreshed detail pane now shows "重启中，等待 Agent 重新连接" and hides the button
    await suBox.locator('.su-reboot-status').filter({hasText: '重启中…'}).waitFor();
    assert.equal(await suBox.locator('.su-reboot-btn').count(), 0);
    await closeDetails(details);
    // Card also refreshed to show 重启中 badge
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .status-fault`).filter({hasText: '重启中'}).waitFor();
  }

  // ---- G. Batch system update result with error code `rebooting` ----
  const settingsSummary = page.locator('#dashboard-settings > summary');
  const suNav = page.locator('[data-settings="system-updates"]');
  if (!(await suNav.isVisible())) await settingsSummary.click();
  await suNav.click();
  const suSection = page.locator('#system-updates:not([hidden])');
  await suSection.locator('.su-table tbody tr').first().waitFor();
  await suSection.locator(`tr[data-agent-id="${ID(0)}"] input[type="checkbox"]`).check();
  await suSection.locator('.su-action-bar button.primary-action').click();
  const batchDlg = page.locator('#system-update-batch-dialog[open]');
  await batchDlg.waitFor();
  await batchDlg.locator('button.primary-action').click();
  await batchDlg.locator('.batch-item-status').filter({hasText: '跳过（正在重启，稍后再试）'}).waitFor();
  await batchDlg.locator('button', {hasText: '关闭'}).click();
  await batchDlg.waitFor({state: 'hidden'});

  assert.deepEqual(errors, [], 'Zero uncaught page errors expected');
});
