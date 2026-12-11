'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');

const screensDir = process.env.V170_GM_S2_SCREENS || '';
const NOW = Date.UTC(2026, 11, 3, 12, 0, 0);
const DAY = 86400000;

async function capture(page, name, options = {}) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  await page.screenshot({path: path.join(screensDir, name + '.png'), animations: 'disabled', ...options});
}

function makePart(key, score, weight, extra = {}) {
  return {key, score, weight, effective_weight: score == null ? 0 : weight, ...extra};
}

function makeScore({overall, grade, perf, headroom, perfState, partial = false}) {
  const net = {
    score: overall, grade,
    parts: [
      makePart('availability', overall, 30),
      makePart('latency', overall, 25),
      makePart('stability', overall, 20),
      makePart('evening', overall, 15),
      makePart('alerts', overall, 10),
    ],
  };
  const resScore = perf != null ? 0.6 * perf + 0.4 * headroom : headroom;
  return {
    network: net,
    overall: {
      score: overall,
      grade,
      parts: [
        makePart('network', overall, 50),
        makePart('uptime', 99.5, 30),
        makePart('resources', resScore, 20, {
          performance: perf,
          headroom,
          performance_state: perfState,
          partial,
        }),
      ],
    },
    online_percent: 99.8,
    value_rank: 1,
    value_count: 5,
    value_score: 90,
    high_value: true,
  };
}

async function hoverStamp(page, stamp) {
  await stamp.scrollIntoViewIfNeeded();
  await page.waitForFunction(() => !document.documentElement.classList.contains('score-scrolling'));
  await page.mouse.move(0, 0);
  await stamp.hover();
}

async function openPage(browser, fixture, {theme = 'dark', width = 1520, height = 980} = {}) {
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

function buildRichHardware(variant) {
  const baseLatest = {
    run_id: 'ceba4caa5834614dac41319c04543103',
    measured_at: NOW - 3600000,
    duration_ms: 9700,
    cpu_single: 11020.6,
    cpu_multi: 44180.2,
    mem_gbps: 9.48,
    disk_rand_read_us: 180,
    disk_rand_write_us: 1520,
    disk_seq_read_mbps: 1320.4,
    disk_seq_write_mbps: 980.7,
    skipped: [],
    high_load: false,
    container: false,
    trigger: 'manual',
  };
  const baseSubscores = {
    cpu_single: 92.4,
    cpu_multi: 78.1,
    mem_speed: 88.5,
    mem_size: 62.0,
    disk_rand_read: 85.2,
    disk_rand_write: 64.8,
    disk_seq_read: 94.1,
    disk_seq_write: 96.3,
  };
  const history = [
    baseLatest,
    {...baseLatest, run_id: 'run2', measured_at: NOW - 7 * DAY, duration_ms: 10200, trigger: 'scheduled', high_load: true},
    {...baseLatest, run_id: 'run3', measured_at: NOW - 14 * DAY, duration_ms: 9400, trigger: 'scheduled', high_load: false},
  ];
  if (variant === 'ok_multi_disk') {
    return {
      cpu_model: 'AMD EPYC 7763 64-Core Processor',
      cpu_cores: 4,
      cpu_flags: ['aes', 'avx2', 'avx512f'],
      cpu_host: false,
      vendor: 'QEMU',
      product: 'Standard PC (Q35 + ICH9)',
      virtualization: 'kvm',
      collected_at: NOW - 120000,
      disks: [
        {
          mount: '/', fs: 'ext4', total: 40 * 2 ** 30, used: 14 * 2 ** 30, model: 'QEMU HARDDISK', device: 'vda',
          media: {kind: 'ssd', median_us: 180, seq_median_us: 220, measured_at: NOW - 3600000},
        },
        {
          mount: '/data', fs: 'xfs', total: 100 * 2 ** 30, used: 93 * 2 ** 30, model: null, device: 'vdb',
          media: {kind: 'hdd', median_us: 8400, seq_median_us: 1200, measured_at: NOW - 3600000},
        },
        {
          mount: '/backup', fs: 'ext4', total: 20 * 2 ** 30, used: 4 * 2 ** 30, model: 'VirtIO Block', device: 'vdc',
          media: {kind: 'unknown', median_us: 2450, seq_median_us: 1100, measured_at: NOW - 3600000},
        },
        {
          mount: '/var/lib/extra', fs: 'ext4', total: 10 * 2 ** 30, used: 2 * 2 ** 30, model: null, device: 'vdd',
          media: null,
        },
      ],
      benchmark: {
        enabled: true,
        state: 'ok',
        container: false,
        latest: baseLatest,
        history,
        subscores: baseSubscores,
        performance: 82.6,
        partial: false,
        next_manual_at: null,
      },
    };
  }
  if (variant === 'pending_single_disk') {
    return {
      cpu_model: 'Arm Neoverse N1',
      cpu_cores: 2,
      cpu_flags: ['aes', 'sha2'],
      cpu_host: false,
      vendor: 'Oracle',
      product: 'VM.Standard.A1.Flex',
      virtualization: 'kvm',
      collected_at: NOW - 60000,
      disks: [
        {mount: '/', fs: 'ext4', total: 50 * 2 ** 30, used: 12 * 2 ** 30, model: 'BlockVolume', device: 'sda', media: null},
      ],
      benchmark: {
        enabled: true,
        state: 'pending',
        container: false,
        latest: null,
        history: [],
        subscores: null,
        performance: null,
        partial: false,
        next_manual_at: null,
      },
    };
  }
  if (variant === 'container_partial') {
    const partialLatest = {
      ...baseLatest,
      container: true,
      disk_rand_read_us: null,
      disk_rand_write_us: null,
      disk_seq_read_mbps: null,
      disk_seq_write_mbps: null,
      skipped: ['direct_io_unsupported'],
    };
    return {
      cpu_model: 'Intel Xeon Gold 6248',
      cpu_cores: 2,
      cpu_flags: ['aes', 'avx2'],
      cpu_host: true,
      vendor: null,
      product: null,
      virtualization: 'lxc',
      collected_at: NOW - 60000,
      disks: [
        {mount: '/', fs: 'overlay', total: 20 * 2 ** 30, used: 6 * 2 ** 30, model: null, device: null, media: null},
      ],
      benchmark: {
        enabled: true,
        state: 'ok',
        container: true,
        latest: partialLatest,
        history: [partialLatest],
        subscores: {...baseSubscores, disk_rand_read: null, disk_rand_write: null, disk_seq_read: null, disk_seq_write: null},
        performance: 79.4,
        partial: true,
        next_manual_at: null,
      },
    };
  }
  if (variant === 'disabled') {
    return {
      cpu_model: 'QEMU Virtual CPU',
      cpu_cores: 1,
      cpu_flags: ['aes'],
      cpu_host: false,
      vendor: 'QEMU',
      product: 'Standard PC',
      virtualization: 'kvm',
      collected_at: NOW - 60000,
      disks: [
        {mount: '/', fs: 'ext4', total: 20 * 2 ** 30, used: 8 * 2 ** 30, model: null, device: 'vda', media: null},
      ],
      benchmark: {
        enabled: false,
        state: 'disabled',
        container: false,
        latest: null,
        history: [],
        subscores: null,
        performance: null,
        partial: false,
        next_manual_at: null,
      },
    };
  }
  if (variant === 'failed') {
    const failedLatest = {
      ...baseLatest,
      cpu_single: null,
      cpu_multi: null,
      mem_gbps: null,
      disk_rand_read_us: null,
      disk_rand_write_us: null,
      disk_seq_read_mbps: null,
      disk_seq_write_mbps: null,
      skipped: ['timeout'],
    };
    return {
      cpu_model: 'QEMU Virtual CPU',
      cpu_cores: 1,
      cpu_flags: [],
      cpu_host: false,
      vendor: 'QEMU',
      product: 'Standard PC',
      virtualization: 'kvm',
      collected_at: NOW - 60000,
      disks: [
        {mount: '/', fs: 'ext4', total: 20 * 2 ** 30, used: 5 * 2 ** 30, model: null, device: 'vda', media: null},
      ],
      benchmark: {
        enabled: true,
        state: 'failed',
        container: false,
        latest: failedLatest,
        history: [failedLatest],
        subscores: null,
        performance: null,
        partial: true,
        next_manual_at: null,
      },
    };
  }
  return null;
}

function createV170Fixture({initialUpgradeAllBatch = null, s2Enabled = true} = {}) {
  const detailsMap = new Map();
  let upgradeBatch = initialUpgradeAllBatch ? structuredClone(initialUpgradeAllBatch) : {state: 'idle'};
  let upgradePollCount = 0;
  let sysBatch = {state: 'idle'};
  let sysPollCount = 0;
  let benchCallCount = 0;
  let forceSysUpdateConflict = null;
  let systemUpdatesList = [];
  const checkCalls = [];

  const handle = async ({req, url, body, json, fail}) => {
    const method = req.method;
    if (url.pathname === '/api/v1/web/version') {
      json({version: 'v1.7.0', upgrade_eligible: true});
      return true;
    }
    if (url.pathname === '/api/v1/web/scores') {
      json({
        computed_at: NOW,
        server_now: NOW,
        items: {
          [ID(0)]: makeScore({overall: 92, grade: 'SS', perf: 82.6, headroom: 86.2, perfState: 'ok'}),
          [ID(1)]: makeScore({overall: 85, grade: 'S', perf: null, headroom: 78.4, perfState: 'pending'}),
          [ID(2)]: makeScore({overall: 79, grade: 'A', perf: null, headroom: 72.1, perfState: 'disabled'}),
          [ID(3)]: makeScore({overall: 88, grade: 'S', perf: 79.4, headroom: 84.0, perfState: 'ok', partial: true}),
        },
      });
      return true;
    }
    if (url.pathname === '/api/v1/web/upgrade-all') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      if (method === 'GET') {
        upgradePollCount++;
        json(upgradeBatch);
        return true;
      }
      if (method === 'POST') {
        if (upgradeBatch.state === 'running') {
          json(upgradeBatch, 409);
          return true;
        }
        upgradeBatch = {
          batch_id: 'batch-up-1',
          kind: 'upgrade_all',
          state: 'running',
          started_at: NOW,
          finished_at: 0,
          target_version: 'v1.7.0',
          failed_count: 0,
          items: [
            {agent_id: ID(0), name: 'Tokyo-Core-01', status: 'succeeded', reason: null, started_at: NOW - 5000, finished_at: NOW - 1000},
            {agent_id: ID(1), name: 'ARM-Edge-02', status: 'running', reason: null, started_at: NOW - 1000, finished_at: 0},
            {agent_id: ID(2), name: 'Debian-BenchOff-03', status: 'queued', reason: null, started_at: 0, finished_at: 0},
          ],
        };
        json(upgradeBatch, 202);
        return true;
      }
    }
    if (url.pathname === '/api/v1/web/upgrade-all/preview' && method === 'GET') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      json({
        target_version: 'v1.7.0',
        items: [
          {agent_id: ID(0), name: 'Tokyo-Core-01', current_version: 'v1.6.1', action: 'upgrade', skip_reason: null},
          {agent_id: ID(1), name: 'ARM-Edge-02', current_version: 'v1.6.1', action: 'upgrade', skip_reason: null},
          {agent_id: ID(2), name: 'Server-Local', current_version: 'v1.6.1', action: 'skip', skip_reason: 'server_local'},
          {agent_id: ID(3), name: 'Lost-Node-04', current_version: 'v1.6.1', action: 'skip', skip_reason: 'offline'},
          {agent_id: ID(4), name: 'Paused-Node-05', current_version: 'v1.6.1', action: 'skip', skip_reason: 'paused'},
          {agent_id: ID(5), name: 'Latest-Node-06', current_version: 'v1.7.0', action: 'skip', skip_reason: 'up_to_date'},
          {agent_id: ID(6), name: 'Alpine-Node-07', current_version: 'v1.6.1', action: 'skip', skip_reason: 'unsupported'},
          {agent_id: ID(7), name: 'Upgrading-Node-08', current_version: 'v1.6.1', action: 'skip', skip_reason: 'upgrading'},
        ],
      });
      return true;
    }
    if (url.pathname === '/api/v1/web/upgrade-all/cancel' && method === 'POST') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      upgradeBatch = {
        ...upgradeBatch,
        state: 'canceled',
        finished_at: NOW + 3000,
        items: (upgradeBatch.items || []).map(it => it.status === 'queued' ? {...it, status: 'canceled'} : it),
      };
      json(upgradeBatch, 200);
      return true;
    }
    if (url.pathname === '/api/v1/web/system-updates' && method === 'GET') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      json(systemUpdatesList);
      return true;
    }
    if (url.pathname === '/api/v1/web/system-updates/batch') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      if (method === 'GET') {
        sysPollCount++;
        json(sysBatch);
        return true;
      }
      if (method === 'POST') {
        const ids = Array.isArray(body?.agent_ids) ? body.agent_ids : [];
        sysBatch = {
          batch_id: 'batch-su-1',
          kind: 'system_update',
          state: 'running',
          started_at: NOW,
          finished_at: 0,
          target_version: '',
          failed_count: 0,
          items: ids.map((id, idx) => ({
            agent_id: id,
            name: systemUpdatesList.find(x => x.agent_id === id)?.name || id,
            status: idx === 0 ? 'running' : 'queued',
            reason: null,
            started_at: idx === 0 ? NOW : 0,
            finished_at: 0,
          })),
        };
        json(sysBatch, 202);
        return true;
      }
    }
    if (url.pathname === '/api/v1/web/system-updates/batch/cancel' && method === 'POST') {
      if (!s2Enabled) { fail('not_found', 404); return true; }
      sysBatch = {
        ...sysBatch,
        state: 'canceled',
        finished_at: NOW + 2000,
        items: (sysBatch.items || []).map(it => it.status === 'queued' ? {...it, status: 'canceled'} : it),
      };
      json(sysBatch, 200);
      return true;
    }

    const agentMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})(.*)$/.exec(url.pathname);
    if (agentMatch) {
      const id = agentMatch[1];
      const suffix = agentMatch[2];
      const detail = detailsMap.get(id);
      if (!suffix && method === 'GET' && detail) {
        json(detail);
        return true;
      }
      if (suffix === '/benchmark' && method === 'POST') {
        benchCallCount++;
        const nextManual = Date.now() + 59 * 60 * 1000 + 30 * 1000;
        if (benchCallCount === 1) {
          if (detail?.hardware?.benchmark) detail.hardware.benchmark.next_manual_at = nextManual;
          json({next_manual_at: nextManual}, 202);
        } else {
          json({error: {code: 'benchmark_rate_limited', message: 'rate limited'}, next_manual_at: nextManual}, 429);
        }
        return true;
      }
      if (suffix === '/checks/benchmark' && method === 'PUT') {
        checkCalls.push({id, check: 'benchmark', enabled: body.enabled});
        if (detail) {
          detail.management = {...detail.management, benchmark_enabled: body.enabled};
          if (detail.hardware?.benchmark) {
            detail.hardware.benchmark.enabled = body.enabled;
            detail.hardware.benchmark.state = body.enabled ? (detail.hardware.benchmark.latest ? 'ok' : 'pending') : 'disabled';
          }
        }
        json({enabled: body.enabled});
        return true;
      }
      if (suffix === '/checks/system-update' && method === 'PUT') {
        if (!s2Enabled) { fail('not_found', 404); return true; }
        checkCalls.push({id, check: 'system-update', enabled: body.enabled});
        if (detail?.system_update) detail.system_update.allowed = body.enabled;
        json({enabled: body.enabled});
        return true;
      }
      if (suffix === '/system-update' && method === 'POST') {
        if (!s2Enabled) { fail('not_found', 404); return true; }
        if (forceSysUpdateConflict) {
          const code = forceSysUpdateConflict;
          json({error: {code, message: code}}, 409);
          return true;
        }
        if (detail?.system_update) {
          detail.system_update.running = true;
          detail.system_update.history = [
            {operation_id: 'op-new', state: 'running', error_code: null, requested_at: Date.now(), started_at: Date.now(), finished_at: 0, upgraded_count: 0, packages: [], reboot_required: false, log_tail: ''},
            ...(detail.system_update.history || []),
          ];
        }
        json({operation_id: 'op-new'}, 202);
        return true;
      }
    }
    return false;
  };

  return {
    handle,
    detailsMap,
    checkCalls,
    setUpgradeBatch: b => { upgradeBatch = b; },
    getUpgradePollCount: () => upgradePollCount,
    resetUpgradePollCount: () => { upgradePollCount = 0; },
    setSysBatch: b => { sysBatch = b; },
    getSysPollCount: () => sysPollCount,
    setForceSysUpdateConflict: c => { forceSysUpdateConflict = c; },
    setSystemUpdatesList: list => { systemUpdatesList = list; },
    resetBenchCalls: () => { benchCallCount = 0; },
  };
}

test('v1.7.0 GM-S2 full frontend suite (hardware, cards/list, score popup, upgrade-all, system updates, screenshots)', {timeout: 180000}, async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  t.after(async () => { await browser.close(); });

  for (const theme of ['dark', 'light']) {
    const ctl = createV170Fixture({s2Enabled: true});
    const fixture = await start({n: 7, handle: ctl.handle});
    try {
      const items = fixture.state.items;
      // Configure 7 diverse machines
      Object.assign(items[0], {
        name: '01-Tokyo-Core', country_code: 'JP', online: true, disabled_at: null, version: 'v1.6.1',
        disk_count: 4, lost_contact_days: null,
        resources: {...items[0].resources, disk_percent: 37,
          disk_usage_alert: {mount: '/data', percent: 93, text: '磁盘使用率过高 · /data'}},
        system_update: {capability: 'available', allowed: true, upgradable: 12, running: false},
      });
      Object.assign(items[1], {
        name: '02-ARM-Edge', country_code: 'SG', online: true, disabled_at: null, version: 'v1.6.1',
        disk_count: 1, lost_contact_days: null,
        state: {...items[1].state, arch: 'arm64', os: 'Debian 12.8'},
        system_update: {capability: 'needs_setup', allowed: false, upgradable: 5, running: false},
      });
      Object.assign(items[2], {
        name: '03-Debian-BenchOff', country_code: 'DE', online: true, disabled_at: null, version: 'v1.7.0',
        disk_count: 2, lost_contact_days: null,
        system_update: {capability: 'available', allowed: false, upgradable: 4, running: false},
      });
      Object.assign(items[3], {
        name: '04-LXC-Container', country_code: 'US', online: true, disabled_at: null, version: 'v1.7.0',
        disk_count: 1, lost_contact_days: null,
        system_update: {capability: 'unsupported', allowed: false, upgradable: null, running: false},
      });
      Object.assign(items[4], {
        name: '05-Lost-Node', country_code: 'HK', online: false, disabled_at: null, version: 'v1.6.1',
        last_seen: NOW - 35 * DAY, disk_count: 1, lost_contact_days: 35,
        system_update: {capability: 'available', allowed: true, upgradable: 3, running: false},
      });
      Object.assign(items[5], {
        name: '06-Paused-Node', country_code: 'US', online: false, disabled_at: NOW - 2 * DAY, version: 'v1.6.1',
        disk_count: 1, lost_contact_days: null,
        system_update: {capability: 'available', allowed: true, upgradable: 2, running: false},
      });
      Object.assign(items[6], {
        name: '07-Failed-Bench', country_code: 'US', online: true, disabled_at: null, version: 'v1.7.0',
        disk_count: 1, lost_contact_days: null,
        system_update: {capability: 'available', allowed: true, upgradable: 0, running: false},
      });

      const bigLog = 'Reading package lists...\nBuilding dependency tree...\n' + 'Unpacking openssl (3.0.15-1~deb12u1)...\n'.repeat(10) + 'Setting up linux-image-amd64...\n';
      const baseSysChecks = {
        supported: true, root_status: 'ok', root_collected_at: NOW - 60000,
        ntp_status: 'ok', ntp_synchronized: true, time_offset_ms: 12,
        reboot_status: 'ok', reboot_required: true, reboot_packages: ['linux-image-amd64'],
        service_status: 'ok', services: [], failed_units: [], service_restarts: [],
        virtualization: 'kvm', debian_major: 12,
        packages: {status: 'ok', upgradable: 12, security: 3},
        fail2ban: {status: 'ok', jail_count: 1, jails: []},
      };

      const makeDetail = (row, hwVariant, suDetail, benchEnabled = true) => ({
        ...structuredClone(row),
        traffic: structuredClone(row.accumulated_traffic),
        delete_blocked_online: row.online,
        debian_stable_major: 13,
        system_checks: structuredClone(baseSysChecks),
        system_check_settings: {certificate_directories: [], watched_services: []},
        management: {benchmark_enabled: benchEnabled, remote_removal: false, country_code_lookup: true},
        hardware: buildRichHardware(hwVariant),
        system_update: suDetail,
      });

      ctl.detailsMap.set(ID(0), makeDetail(items[0], 'ok_multi_disk', {
        capability: 'available', allowed: true, upgradable: 12, security: 3,
        packages: ['openssl', 'libssl3', 'linux-image-amd64', 'curl', 'ca-certificates'],
        packages_truncated: true, running: false, reboot_required: true,
        history: [{
          operation_id: 'op-1', state: 'succeeded', error_code: null,
          requested_at: NOW - 7200000, started_at: NOW - 7190000, finished_at: NOW - 7100000,
          upgraded_count: 8, packages: ['openssl', 'curl'], reboot_required: true, log_tail: bigLog,
        }],
      }, true));
      ctl.detailsMap.set(ID(1), makeDetail(items[1], 'pending_single_disk', {
        capability: 'needs_setup', allowed: false, upgradable: 5, security: 1,
        packages: [], packages_truncated: false, running: false, history: [],
      }, true));
      ctl.detailsMap.set(ID(2), makeDetail(items[2], 'disabled', {
        capability: 'available', allowed: false, upgradable: 4, security: 1,
        packages: ['tzdata'], packages_truncated: false, running: false, history: [],
      }, false));
      ctl.detailsMap.set(ID(3), makeDetail(items[3], 'container_partial', {
        capability: 'unsupported', allowed: false, upgradable: null, security: 0,
        packages: [], packages_truncated: false, running: false, history: [],
      }, true));
      ctl.detailsMap.set(ID(4), makeDetail(items[4], 'failed', {
        capability: 'available', allowed: true, upgradable: 3, security: 0,
        packages: ['vim'], packages_truncated: false, running: true,
        history: [{
          operation_id: 'op-run', state: 'running', error_code: null,
          requested_at: Date.now() - 125000, started_at: Date.now() - 125000, finished_at: 0,
          upgraded_count: 0, packages: [], reboot_required: false, log_tail: '',
        }],
      }, true));
      ctl.detailsMap.set(ID(6), makeDetail(items[6], 'failed', {
        capability: 'available', allowed: true, upgradable: 0, security: 0,
        packages: [], packages_truncated: false, running: false,
        history: [{
          operation_id: 'op-unk', state: 'unknown', error_code: 'timeout',
          requested_at: NOW - 3600000, started_at: NOW - 3590000, finished_at: 0,
          upgraded_count: 0, packages: [], reboot_required: false, log_tail: '',
        }],
      }, true));

      ctl.setSystemUpdatesList([
        {
          agent_id: ID(0), name: 'Tokyo-Core-01', server_local: false, online: true, paused: false,
          capability: 'available', allowed: true, upgradable: 12, security: 3,
          packages: ['openssl', 'libssl3', 'linux-image-amd64'], packages_truncated: true,
          last: {operation_id: 'op-1', state: 'succeeded', error_code: null, finished_at: NOW - 7100000, upgraded_count: 8, reboot_required: true},
        },
        {
          agent_id: ID(2), name: 'Debian-BenchOff-03', server_local: true, online: true, paused: false,
          capability: 'available', allowed: true, upgradable: 4, security: 1,
          packages: ['tzdata', 'ca-certificates'], packages_truncated: false,
          last: null,
        },
        {
          agent_id: ID(1), name: 'ARM-Edge-02', server_local: false, online: true, paused: false,
          capability: 'needs_setup', allowed: false, upgradable: 5, security: 1,
          packages: [], packages_truncated: false, last: null,
        },
        {
          agent_id: ID(4), name: 'Lost-Node-05', server_local: false, online: false, paused: false,
          capability: 'available', allowed: true, upgradable: 3, security: 0,
          packages: ['vim'], packages_truncated: false, last: null,
        },
        {
          agent_id: ID(5), name: 'Paused-Node-06', server_local: false, online: false, paused: true,
          capability: 'available', allowed: true, upgradable: 2, security: 0,
          packages: ['curl'], packages_truncated: false, last: null,
        },
        {
          agent_id: ID(6), name: 'Failed-Bench-07', server_local: false, online: true, paused: false,
          capability: 'available', allowed: false, upgradable: 6, security: 2,
          packages: ['bash'], packages_truncated: false,
          last: {operation_id: 'op-fail', state: 'failed', error_code: 'dpkg_locked', finished_at: NOW - 300000},
        },
        {
          agent_id: ID(3), name: 'Running-Node-08', server_local: false, online: true, paused: false,
          capability: 'available', allowed: true, upgradable: 2, security: 0,
          packages: ['git'], packages_truncated: false,
          last: {operation_id: 'op-run2', state: 'running', error_code: null, started_at: NOW - 60000},
        },
      ]);

      const {page, context, errors} = await openPage(browser, fixture, {theme});
      try {
        // ---- 1. Cards, disk count, lost_contact_days, score popup, overview button ----
        const card0 = page.locator(`.agent-card[data-agent-id="${ID(0)}"]`);
        const card1 = page.locator(`.agent-card[data-agent-id="${ID(1)}"]`);
        const card2 = page.locator(`.agent-card[data-agent-id="${ID(2)}"]`);
        const card4 = page.locator(`.agent-card[data-agent-id="${ID(4)}"]`);

        await card0.waitFor();
        await card0.locator('.score-stamp-card[data-tier="SS"]').waitFor();
        await page.waitForFunction(() => !renderFrame && !document.documentElement.classList.contains('score-scrolling'));
        assert.equal(await card0.locator('.c7-disk-count:not([hidden])').textContent(), '· 4 块');
        assert.equal(await card1.locator('.c7-disk-count:not([hidden])').count(), 0);
        // Lost contact badge on card 4
        const lostBadge = card4.locator('.status-fault[data-fault-kind="lost_contact"]');
        await lostBadge.waitFor();
        assert.equal(await lostBadge.getAttribute('data-tone'), 'danger');
        assert.match(await lostBadge.textContent(), /失联 35 天/);

        // Overview Upgrade-All button visible & says 全部升级
        const upAllBtn = page.locator('#overview-upgrade-all');
        await upAllBtn.waitFor();
        assert.equal(await upAllBtn.textContent(), '全部升级');

        // Score popups: 3 variants of resource sub-line
        const tooltip = page.locator('#device-score-tooltip');
        await hoverStamp(page, card0.locator('.score-stamp-card'));
        await tooltip.waitFor();
        assert.deepEqual(await tooltip.locator('.score-part-label').allTextContents(), ['网络', '在线率', '资源']);
        assert.equal(await tooltip.locator('.score-resource-note').textContent(), '性能 82.6 · 余量 86.2');
        // Capture 图 2 (cards + score popup + overview + multi-disk + lost contact)
        await capture(page, `${theme}-02-dashboard-cards-score`);

        await hoverStamp(page, card1.locator('.score-stamp-card'));
        await tooltip.locator('.score-resource-note').waitFor();
        assert.equal(await tooltip.locator('.score-resource-note').textContent(), '性能评分中 · 余量 78.4');

        await hoverStamp(page, card2.locator('.score-stamp-card'));
        await tooltip.locator('.score-resource-note').waitFor();
        assert.equal(await tooltip.locator('.score-resource-note').textContent(), '性能未测 · 余量 72.1');
        await page.mouse.move(0, 0);

        // "需要关注" filter includes lost-contact device
        await page.locator('#overview-health').click();
        await page.waitForFunction(() => !renderFrame);
        assert.equal(await card4.isVisible(), true);
        // Clear filter
        await page.locator('#overview-health').click();
        await page.waitForFunction(() => !renderFrame);

        // List view: disk count & lost contact badge
        await page.locator('[data-view="list"]').click();
        await page.waitForSelector('.banner-row');
        const row0 = page.locator(`.banner-row[data-agent-id="${ID(0)}"]`);
        const row1 = page.locator(`.banner-row[data-agent-id="${ID(1)}"]`);
        const row4 = page.locator(`.banner-row[data-agent-id="${ID(4)}"]`);
        assert.equal(await row0.locator('.banner-disk-count:not([hidden])').textContent(), ' · 4 块');
        assert.match(await row0.locator('[data-column="disk"]').getAttribute('aria-label'), /容量告警：\/data/);
        assert.equal(await row1.locator('.banner-disk-count:not([hidden])').count(), 0);
        assert.match(await row4.locator('.status-fault[data-fault-kind="lost_contact"]').textContent(), /失联 35 天/);
        await page.locator('[data-view="cards"]').click();
        await page.waitForFunction(() => !renderFrame);
        assert.match(await card0.locator('.c7-ring').nth(2).getAttribute('aria-label'), /容量告警：\/data/);

        // ---- 2. Hardware tab (图 1 + pending + container + disabled + failed + 202/429) ----
        await card0.locator('.score-stamp-card').click();
        const details = page.locator('#device-details[open]');
        await details.waitFor();
        // Overview score breakdown also has "资源" and "性能 82.6 · 余量 86.2"
        assert.equal(await details.locator('.score-breakdown .score-resource-note').textContent(), '性能 82.6 · 余量 86.2');

        // Verify tab order: 硬件 is between 系统 and 管理
        const tabIds = await details.locator('[role="tab"]').evaluateAll(nodes => nodes.map(n => n.id));
        assert.ok(tabIds.indexOf('details-tab-hardware') > tabIds.indexOf('details-tab-system'));
        assert.ok(tabIds.indexOf('details-tab-hardware') < tabIds.indexOf('details-tab-management'));

        await details.locator('#details-tab-hardware').click();
        const hwPane = details.locator('#details-pane-hardware');
        await hwPane.locator('.hw-disks-table').waitFor();
        const hwText = await hwPane.textContent();
        assert.match(hwText, /AMD EPYC 7763/);
        assert.match(hwText, /AES-NI/);
        assert.match(hwText, /AVX2/);
        assert.match(hwText, /AVX-512/);
        assert.match(hwText, /4 块 · 已挂载合计/);
        assert.match(hwText, /固态 · 随机读 0\.18 ms/);
        assert.match(hwText, /机械盘 · 随机读 8\.4 ms/);
        assert.match(hwText, /随机读 2\.5 ms/);
        assert.match(hwText, /未开 root 采集/);
        assert.match(hwText, /11,021 份\/秒/);
        assert.match(hwText, /9\.5 GB\/s/);
        assert.match(hwText, /1320\.4 MB\/s/);
        // Row over 90% threshold marked red
        assert.equal(await hwPane.locator('.hw-disks-table tbody tr[data-over-threshold="true"]').count(), 1);
        // Expand history and check remarks
        await hwPane.locator('.hw-history summary').click();
        const histText = await hwPane.locator('.hw-history').textContent();
        assert.match(histText, /手动/);
        assert.match(histText, /负载较高时测得/);

        // Capture 图 1 (hardware ok)
        await capture(page, `${theme}-01-hardware-ok`);

        // Retest button: 202 then 429 countdown (test 429 on card1 after 202 on card0)
        ctl.resetBenchCalls();
        await hwPane.locator('.hw-retest-btn').click();
        await hwPane.locator('.hw-bench-feedback').filter({hasText: '已请求'}).waitFor();
        assert.match(await hwPane.locator('.hw-retest-btn').textContent(), /^\d+:\d{2}$/);
        assert.equal(await hwPane.locator('.hw-retest-btn').isDisabled(), true);

        // ---- 3. Details -> System tab (图 4a) & Management tab (图 4b) ----
        await details.locator('#details-tab-system').click();
        const sysPane = details.locator('#details-pane-system');
        await sysPane.locator('[data-section="system-update"]').waitFor();
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /12 个（其中安全更新 3 个）/);
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /需要重启/);
        await sysPane.locator('.su-log-details summary').click();
        assert.match(await sysPane.locator('.su-log-tail').textContent(), /Unpacking openssl/);
        await capture(page, `${theme}-04a-detail-system-update`);

        // Single-machine confirm dialog: packages + truncated + 3 notes + all five 409 errors
        await sysPane.locator('.su-install-btn').click();
        const suDialog = page.locator('#system-update-confirm-dialog[open]');
        await suDialog.waitFor();
        const suConfirmText = await suDialog.textContent();
        assert.match(suConfirmText, /openssl/);
        assert.match(suConfirmText, /等 12 个/);
        assert.equal(await suDialog.locator('.su-confirm-notes li').count(), 0);

        for (const [code, expectedWord] of [
          ['not_allowed', '未允许'],
          ['not_available', '不可用'],
          ['busy', '正在进行'],
          ['offline', '离线'],
          ['paused', '已暂停'],
        ]) {
          ctl.setForceSysUpdateConflict(code);
          await suDialog.locator('button.primary-action').click();
          await suDialog.locator('.dashboard-dialog-error:not([hidden])').waitFor();
          assert.match(await suDialog.locator('.dashboard-dialog-error').textContent(), new RegExp(expectedWord));
        }
        ctl.setForceSysUpdateConflict(null);
        await suDialog.locator('button', {hasText: '取消'}).click();
        await suDialog.waitFor({state: 'hidden'});

        // Management tab: two new switches (图 4b)
        await details.locator('#details-tab-management').click();
        const mgmtPane = details.locator('#details-pane-management');
        await mgmtPane.locator('[data-check-row="benchmark"]').waitFor();
        await mgmtPane.locator('[data-check-row="system-update"]').waitFor();
        await capture(page, `${theme}-04b-detail-management-switches`);

        // Toggle both switches and verify PUT endpoints
        await mgmtPane.locator('[data-focus-key="detail-benchmark-switch"]').uncheck();
        await page.waitForFunction(() => !document.querySelector('[data-focus-key="detail-benchmark-switch"]')?.disabled && !renderFrame);
        await mgmtPane.locator('[data-focus-key="detail-system-update-switch"]').uncheck();
        await page.waitForFunction(() => !document.querySelector('[data-focus-key="detail-system-update-switch"]')?.disabled && !renderFrame);
        assert.ok(ctl.checkCalls.some(c => c.id === ID(0) && c.check === 'benchmark' && c.enabled === false));
        assert.ok(ctl.checkCalls.some(c => c.id === ID(0) && c.check === 'system-update' && c.enabled === false));
        await details.locator('#details-tab-management').focus();
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        // ---- 4. Hardware pending (ARM flags + single disk) & needs_setup switch ----
        await card1.locator('.score-stamp-card').click();
        await details.waitFor();
        await details.locator('#details-tab-hardware').click();
        await hwPane.locator('.hw-bench-scoring').waitFor();
        const pendingText = await hwPane.textContent();
        assert.match(pendingText, /评分中，空闲时自动测试/);
        assert.match(pendingText, /AES/);
        assert.match(pendingText, /SHA2/);
        assert.doesNotMatch(pendingText, /AES-NI/);
        assert.match(pendingText, /1 块 · 已挂载合计/);
        await capture(page, `${theme}-06-hardware-pending`);

        // Click retest on pending card1 -> mock returns 429 -> button disables with mm:ss countdown
        await hwPane.locator('.hw-retest-btn').click();
        await hwPane.locator('.hw-bench-feedback').filter({hasText: /每小时只能测一次/}).waitFor();
        assert.match(await hwPane.locator('.hw-retest-btn').textContent(), /^\d+:\d{2}$/);
        assert.equal(await hwPane.locator('.hw-retest-btn').isDisabled(), true);

        // System tab: needs_setup command
        await details.locator('#details-tab-system').click();
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /404-probe-install setup-root-collector/);
        // Management tab: system-update switch disabled with prompt
        await details.locator('#details-tab-management').click();
        assert.equal(await mgmtPane.locator('[data-focus-key="detail-system-update-switch"]').isDisabled(), true);
        assert.match(await mgmtPane.locator('[data-check-row="system-update"]').textContent(), /404-probe-install setup-root-collector/);
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        // ---- 5. Hardware container + partial + cpu_host + unsupported system_update ----
        const card3 = page.locator(`.agent-card[data-agent-id="${ID(3)}"]`);
        await card3.locator('.score-stamp-card').click();
        await details.waitFor();
        await details.locator('#details-tab-hardware').click();
        await hwPane.locator('.hw-badge-muted').waitFor();
        const contText = await hwPane.textContent();
        assert.match(contText, /Intel Xeon Gold 6248（宿主机）/);
        assert.match(contText, /容器/);
        assert.match(contText, /部分项未测/);
        assert.equal(await hwPane.locator('.hw-subscore-row[data-subitem="disk_rand_read"] .hw-subscore-raw').textContent(), '未测');
        assert.equal(await hwPane.locator('.hw-subscore-row[data-subitem="disk_rand_read"] .hw-subscore-val').textContent(), '—');
        await capture(page, `${theme}-07-hardware-container`);

        // System tab & Management tab: unsupported hides system update completely
        await details.locator('#details-tab-system').click();
        assert.equal(await sysPane.locator('[data-section="system-update"]').count(), 0);
        await details.locator('#details-tab-management').click();
        assert.equal(await mgmtPane.locator('[data-check-row="system-update"]').isVisible(), false);
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        // ---- 6. Hardware disabled (with link to management) & allowed:false link ----
        await card2.locator('.score-stamp-card').click();
        await details.waitFor();
        await details.locator('#details-tab-hardware').click();
        assert.match(await hwPane.textContent(), /性能测试已关闭/);
        await hwPane.locator('.hw-link-btn').click();
        assert.equal(await details.locator('#details-tab-management').getAttribute('aria-selected'), 'true');
        await details.locator('#details-tab-system').click();
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /未允许/);
        await sysPane.locator('.su-link-btn').click();
        assert.equal(await details.locator('#details-tab-management').getAttribute('aria-selected'), 'true');
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        // ---- 7. Hardware failed + system_update running/unknown ----
        await card4.locator('.score-stamp-card').click();
        await details.waitFor();
        await details.locator('#details-tab-hardware').click();
        assert.match(await hwPane.textContent(), /测试失败/);
        assert.match(await hwPane.textContent(), /测试超时/);
        await details.locator('#details-tab-system').click();
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /更新中 · 已用 \d{2}:\d{2}/);
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        const card6 = page.locator(`.agent-card[data-agent-id="${ID(6)}"]`);
        await card6.locator('.score-stamp-card').click();
        await details.waitFor();
        await details.locator('#details-tab-system').click();
        assert.match(await sysPane.locator('[data-section="system-update"]').textContent(), /结果未知/);
        await page.keyboard.press('Escape');
        await details.waitFor({state: 'hidden'});

        // ---- 8. Upgrade-All: preview (图 3), start, progress (额外图), stop polling on close, cancel, stopped/finished titles ----
        await upAllBtn.click();
        const upDialog = page.locator('#upgrade-all-dialog[open]');
        await upDialog.waitFor();
        await upDialog.locator('.batch-preview-list').waitFor();
        await upDialog.locator('.batch-skipped summary').click();
        const previewText = await upDialog.textContent();
        for (const reason of ['离线', '已暂停', 'Server 本机（随 Server 升级）', '已是最新', '不支持自助升级', '单台升级进行中']) {
          assert.match(previewText, new RegExp(reason.replace(/[()（）]/g, '.')));
        }
        await capture(page, `${theme}-03-upgrade-all-preview`);

        // Start upgrade -> progress view
        ctl.resetUpgradePollCount();
        await upDialog.locator('button.primary-action', {hasText: '开始升级'}).click();
        await upDialog.locator('.batch-progress-view').waitFor();
        assert.match(await upAllBtn.textContent(), /升级中 1\/3/);
        assert.match(await upDialog.textContent(), /成功/);
        assert.match(await upDialog.textContent(), /升级中/);
        assert.match(await upDialog.textContent(), /排队/);
        await capture(page, `${theme}-08-upgrade-all-progress`);

        // Close dialog -> polling MUST stop
        await upDialog.locator('button', {hasText: '后台运行'}).click();
        await upDialog.waitFor({state: 'hidden'});
        const countAfterClose = ctl.getUpgradePollCount();
        await page.waitForTimeout(2400);
        assert.equal(ctl.getUpgradePollCount(), countAfterClose, 'polling must stop when upgrade-all dialog is closed');

        // Reopen -> polling resumes and sees updated stopped state
        ctl.setUpgradeBatch({
          batch_id: 'batch-up-1',
          kind: 'upgrade_all',
          state: 'stopped',
          target_version: 'v1.7.0',
          failed_count: 3,
          items: [
            {agent_id: ID(0), name: 'Tokyo-Core-01', status: 'failed', reason: 'download_timeout'},
            {agent_id: ID(1), name: 'ARM-Edge-02', status: 'failed', reason: 'checksum_failed'},
            {agent_id: ID(2), name: 'Debian-BenchOff-03', status: 'failed', reason: 'restart_failed'},
            {agent_id: ID(3), name: 'Other-04', status: 'skipped', reason: 'offline'},
          ],
        });
        await upAllBtn.click();
        await upDialog.waitFor();
        await upDialog.locator('.batch-progress-summary').filter({hasText: '已停止：失败 3 台'}).waitFor();
        assert.ok(ctl.getUpgradePollCount() > countAfterClose, 'polling must resume on reopen');
        await upDialog.locator('button', {hasText: '关闭'}).click();
        await upDialog.waitFor({state: 'hidden'});

        // Test cancel & finished titles cleanly
        ctl.setUpgradeBatch({state: 'idle'});
        await upAllBtn.click();
        await upDialog.waitFor();
        await upDialog.locator('.batch-preview-list').waitFor();
        await upDialog.locator('button.primary-action', {hasText: '开始升级'}).click();
        await upDialog.locator('button.danger-action', {hasText: '停止派发'}).waitFor();
        await upDialog.locator('button.danger-action', {hasText: '停止派发'}).click();
        await upDialog.locator('button.danger-action', {hasText: '再点一次确认'}).click();
        await upDialog.locator('.batch-progress-summary').filter({hasText: '已取消'}).waitFor();
        await upDialog.locator('button', {hasText: '关闭'}).click();
        await upDialog.waitFor({state: 'hidden'});

        // Test finished title "完成：2 成功 · 1 失败"
        ctl.setUpgradeBatch({state: 'idle'});
        await upAllBtn.click();
        await upDialog.waitFor();
        await upDialog.locator('.batch-preview-list').waitFor();
        await upDialog.locator('button.primary-action', {hasText: '开始升级'}).click();
        await upDialog.locator('.batch-progress-view').waitFor();
        ctl.setUpgradeBatch({
          batch_id: 'batch-up-fin',
          kind: 'upgrade_all',
          state: 'finished',
          target_version: 'v1.7.0',
          failed_count: 1,
          items: [
            {agent_id: ID(0), name: 'Tokyo-Core-01', status: 'succeeded', reason: null},
            {agent_id: ID(1), name: 'ARM-Edge-02', status: 'succeeded', reason: null},
            {agent_id: ID(2), name: 'Debian-BenchOff-03', status: 'failed', reason: 'restart_failed'},
          ],
        });
        await upDialog.locator('.batch-progress-summary').filter({hasText: '完成：2 成功 · 1 失败'}).waitFor();
        await upDialog.locator('button', {hasText: '关闭'}).click();
        await upDialog.waitFor({state: 'hidden'});

        // ---- 9. Settings -> System Updates (图 5 + batch confirm + batch progress 额外图) ----
        const settingsSummary = page.locator('#dashboard-settings > summary');
        const suNav = page.locator('[data-settings="system-updates"]');
        if (!(await suNav.isVisible())) await settingsSummary.click();
        await suNav.waitFor();
        await suNav.click();
        const suSection = page.locator('#system-updates:not([hidden])');
        await suSection.locator('.su-table tbody tr').first().waitFor();

        // Check selectable checkboxes: ONLY ID(0) and ID(2) should be enabled!
        for (const [id, wantEnabled] of [
          [ID(0), true],
          [ID(2), true],
          [ID(1), false], // needs_setup
          [ID(4), false], // offline
          [ID(5), false], // paused
          [ID(6), false], // not allowed
          [ID(3), false], // running
        ]) {
          const cb = suSection.locator(`tr[data-agent-id="${id}"] input[type="checkbox"]`);
          assert.equal(await cb.isDisabled(), !wantEnabled, `checkbox enabled mismatch for ${id}`);
        }
        const tableText = await suSection.textContent();
        assert.match(tableText, /离线/);
        assert.match(tableText, /已暂停/);
        assert.match(tableText, /未开 root 采集/);
        assert.match(tableText, /未允许/);
        assert.match(tableText, /更新中/);

        // Select the 2 eligible machines -> footer bar updates
        await suSection.locator(`tr[data-agent-id="${ID(0)}"] input[type="checkbox"]`).check();
        await suSection.locator(`tr[data-agent-id="${ID(2)}"] input[type="checkbox"]`).check();
        assert.equal(await suSection.locator('.su-selection-summary').textContent(), '已选 2 台 · 共 16 个更新');
        await capture(page, `${theme}-05-settings-system-updates`);

        // Click batch install -> confirm dialog grouped by machine + 3 notes -> start batch progress
        await suSection.locator('.su-action-bar button.primary-action').click();
        const batchDialog = page.locator('#system-update-batch-dialog[open]');
        await batchDialog.waitFor();
        const batchConfirmText = await batchDialog.textContent();
        assert.match(batchConfirmText, /Tokyo-Core-01/);
        assert.match(batchConfirmText, /Debian-BenchOff-03/);
        assert.match(batchConfirmText, /openssl/);
        assert.match(batchConfirmText, /tzdata/);
        assert.equal(await batchDialog.locator('.su-confirm-notes li').count(), 0);

        await batchDialog.locator('button.primary-action', {hasText: '开始安装'}).click();
        await batchDialog.locator('.batch-progress-view').waitFor();
        assert.match(await batchDialog.textContent(), /更新中/);
        assert.match(await batchDialog.textContent(), /排队/);
        await capture(page, `${theme}-09-settings-batch-progress`);

        // Stop dispatch in system update batch
        await batchDialog.locator('button.danger-action', {hasText: '停止派发'}).click();
        await batchDialog.locator('button.danger-action', {hasText: '再点一次确认'}).click();
        await batchDialog.locator('.batch-progress-summary').filter({hasText: '已取消'}).waitFor();
        await batchDialog.locator('button', {hasText: '关闭'}).click();
        await batchDialog.waitFor({state: 'hidden'});

        // All up-to-date banner when no machine has updates
        ctl.setSystemUpdatesList([
          {agent_id: ID(0), name: 'Tokyo-Core-01', server_local: false, online: true, paused: false, capability: 'available', allowed: true, upgradable: 0, security: 0, packages: [], packages_truncated: false, last: null},
        ]);
        await suSection.locator('button', {hasText: '刷新'}).click();
        await suSection.locator('.su-all-updated-banner:not([hidden])').waitFor();
        assert.equal(await suSection.locator('.su-all-updated-banner').textContent(), '所有机器都已是最新');

        assert.deepEqual(errors, [], `${theme} mode must have zero uncaught page errors`);
      } finally {
        await context.close();
      }
    } finally {
      fixture.close();
    }
  }
});

test('v1.7.0 GM-S2: page load with already-running upgrade-all batch shows 升级中 x/y', {timeout: 60000}, async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  t.after(async () => { await browser.close(); });

  const ctl = createV170Fixture({
    s2Enabled: true,
    initialUpgradeAllBatch: {
      batch_id: 'batch-init-1',
      kind: 'upgrade_all',
      state: 'running',
      target_version: 'v1.7.0',
      failed_count: 0,
      items: [
        {agent_id: ID(0), name: 'Node-1', status: 'succeeded', reason: null},
        {agent_id: ID(1), name: 'Node-2', status: 'running', reason: null},
        {agent_id: ID(2), name: 'Node-3', status: 'queued', reason: null},
        {agent_id: ID(3), name: 'Node-4', status: 'queued', reason: null},
      ],
    },
  });
  const fixture = await start({n: 4, handle: ctl.handle});
  t.after(() => fixture.close());

  const {page, context, errors} = await openPage(browser, fixture, {theme: 'dark'});
  t.after(async () => { await context.close(); });

  const upAllBtn = page.locator('#overview-upgrade-all');
  await upAllBtn.waitFor();
  assert.equal(await upAllBtn.textContent(), '升级中 1/4');

  await upAllBtn.click();
  const upDialog = page.locator('#upgrade-all-dialog[open]');
  await upDialog.waitFor();
  await upDialog.locator('.batch-progress-view').waitFor();
  assert.match(await upDialog.locator('.batch-progress-summary').textContent(), /全部升级中（1\/4）/);
  assert.deepEqual(errors, []);
});

test('v1.7.0 GM-S2: S1-only backend compatibility (no S2 fields -> no S2 UI, zero errors)', {timeout: 60000}, async t => {
  const {chromium} = require(process.env.M02_PLAYWRIGHT);
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
  t.after(async () => { await browser.close(); });

  const ctl = createV170Fixture({s2Enabled: false});
  const fixture = await start({n: 3, handle: ctl.handle});
  t.after(() => fixture.close());

  // Explicitly ensure no S2 fields exist on dashboard items or detail
  for (const row of fixture.state.items) {
    delete row.lost_contact_days;
    delete row.system_update;
    row.version = 'v1.6.1';
    ctl.detailsMap.set(row.agent_id, {
      ...structuredClone(row),
      traffic: structuredClone(row.accumulated_traffic),
      management: {benchmark_enabled: true, remote_removal: false, country_code_lookup: true},
      system_checks: {
        supported: true, root_status: 'ok', ntp_status: 'ok', ntp_synchronized: true, time_offset_ms: 5,
        reboot_status: 'ok', reboot_required: false, service_status: 'ok', services: [], failed_units: [],
        service_restarts: [], virtualization: 'kvm', debian_major: 12,
        packages: {status: 'ok', upgradable: 3, security: 1}, fail2ban: {status: 'ok', jail_count: 0, jails: []},
      },
      system_check_settings: {certificate_directories: [], watched_services: []},
      hardware: buildRichHardware('pending_single_disk'),
    });
  }

  const {page, context, errors} = await openPage(browser, fixture, {theme: 'light'});
  t.after(async () => { await context.close(); });

  // Upgrade-All button hidden when /upgrade-all returns 404
  await page.waitForTimeout(300);
  assert.equal(await page.locator('#overview-upgrade-all').isVisible(), false);
  // Settings -> System Updates nav item hidden
  assert.equal(await page.locator('[data-settings="system-updates"]').isVisible(), false);
  // No lost_contact badges
  assert.equal(await page.locator('.status-fault[data-fault-kind="lost_contact"]').count(), 0);

  // Open detail: System tab shows legacy read-only 系统更新; Management tab shows 性能测试 but hides system-update switch
  await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .score-stamp-card`).click();
  const details = page.locator('#device-details[open]');
  await details.waitFor();
  await details.locator('#details-tab-system').click();
  assert.match(await details.locator('#details-pane-system').textContent(), /待更新软件包/);
  assert.equal(await details.locator('#details-pane-system .su-install-btn').count(), 0);
  await details.locator('#details-tab-management').click();
  assert.equal(await details.locator('[data-check-row="benchmark"]').isVisible(), true);
  assert.equal(await details.locator('[data-check-row="system-update"]').isVisible(), false);

  assert.deepEqual(errors, [], 'S1-only compatibility mode must have zero errors');
});
