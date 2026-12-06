'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');

const NOW = Date.now();
const MIN = 60 * 1000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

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

function buildFixtureData() {
  const items = [];
  const names = ['LAX-Server', 'HK-PastStall', 'US-ActiveStall', 'DE-ReadOnly', 'JP-OldAgent', 'CT-Container'];
  for (let i = 0; i < names.length; i++) {
    items.push({
      agent_id: ID(i),
      name: names[i],
      summary_version: `sv-${i}`,
      version: i === 4 ? 'v1.7.0' : 'v1.8.0',
      online: i !== 5 ? true : true,
      disabled_at: null,
      revoked: false,
      created_at: NOW - 30 * DAY,
      last_seen: NOW - 5000,
      upgrade_capable: i !== 4,
      upgrade_v2: i !== 4,
      server_local: i === 0,
      delete_mode: i === 4 ? 'panel_only' : 'remote_uninstall',
      reattached_at: null,
      disk_count: i === 0 ? 2 : i === 2 ? 2 : 1,
      unused_disk_count: i === 0 ? 1 : 0,
      startup_disk_failure: false,
      lifecycle: 'online',
      hostname: names[i].toLowerCase(),
      country_code: ['US', 'HK', 'US', 'DE', 'JP', 'SG'][i],
      country_source: 'automatic',
      group_id: null,
      tag_ids: [],
      organization_revision: 1,
      resources: {
        known: true,
        stale: false,
        cpu_percent: 12 + i * 3,
        ram_percent: 38 + i * 4,
        disk_percent: 25 + i * 7,
        collected_at: NOW - 2000,
        received_at: NOW - 1000,
        max_age_ms: 90000,
        disk_usage_alert: i === 0 ? {mount: '/data', percent: 91.4, text: '磁盘使用率过高（/data）'} : null,
      },
      state: {
        hostname: names[i].toLowerCase(),
        os: 'Debian 13',
        arch: 'amd64',
        uptime: 12 * 86400,
        cpu_percent: 12 + i * 3,
        cpu_cores: 2,
        load1: 0.25, load5: 0.20, load15: 0.15,
        ram_used: 1.2 * 2 ** 30,
        ram_total: 4 * 2 ** 30,
        ram_available_bytes: 2.6 * 2 ** 30,
        ram_percent: 38 + i * 4,
        swap_used: 120 * 2 ** 20,
        swap_total: 1.5 * 2 ** 30,
        swap_percent: 8,
        disk_used: 12.4 * 2 ** 30,
        disk_total: 40 * 2 ** 30,
        disk_percent: 25 + i * 7,
        disk_read_rate: 1024,
        disk_write_rate: 2048,
        disk_busy_percent: 2.1,
        rx_rate: 1000,
        tx_rate: 2000,
        rx_total: 5e9,
        tx_total: 3e9,
        collected_at: NOW - 2000,
        stale: false,
        volume_usage: [
          {mount: '/', used_bytes: 12.6 * 2 ** 30, total_bytes: 39.9 * 2 ** 30},
          {mount: '/boot/efi', used_bytes: 6.1 * 2 ** 20, total_bytes: 124 * 2 ** 20},
          {mount: '/srv', used_bytes: 45.7 * 2 ** 30, total_bytes: 98 * 2 ** 30},
        ],
      },
      disk_alert: {active: [], last: null, count_30d: 0, needs_attention: false},
      plan: null,
      traffic: {known: false, stale: true, cycle_current: false, quota_state: 'unconfigured'},
      renewal: {type: 'missing', timezone: 'UTC'},
      network: {known: true, monitored: true, active: false, checked_at: NOW - 1000, expires_at: NOW + 60000},
      network_slots: [
        {slot: 1, state: 'ok', latest_ms: 21.3, target_name: 'Tokyo'},
        {slot: 2, state: 'no_target'},
        {slot: 3, state: 'no_target'},
      ],
      google_status: {supported: true, pending: false, stale: false, result: {youtube: {status: 'ok', region: 'US'}}},
      outbounds: {configured: false, available: false, selectors: []},
      accumulated_traffic: {rx_total: 5e9, tx_total: 3e9, started_at: NOW - 10 * DAY},
      masked_ips: ['1.2.*.*'],
      masked_egress: {},
      search_fields: [names[i]],
      system_attention: {items: [], ignored: []},
      security_baseline: {status: 'ok'},
      system_update: {
        capability: 'available',
        allowed: true,
        upgradable: 4,
        security: 1,
        running: false,
        held_back: i === 0 ? 2 : 0,
        held_back_names: i === 0 ? ['linux-image-amd64', 'grub-pc'] : [],
        lists_updated_at: i === 0 ? NOW - 15 * MIN : null,
        next_allowed_at: i === 1 ? NOW + 245000 : null,
        packages: ['openssl', 'curl', 'ca-certificates', 'tzdata'],
        packages_truncated: false,
        history: i === 1 ? [{
          operation_id: 'op-skip-1',
          state: 'skipped',
          error_code: 'rate_limited',
          requested_at: NOW - 2 * MIN,
          started_at: NOW - 2 * MIN,
          finished_at: NOW - 2 * MIN,
        }] : [],
      },
    });
  }

  // Card 1: past stall (amber)
  items[1].disk_alert = {
    active: [],
    last: {kind: 'stall', reason: 'stall', device: '', started_at: NOW - 3 * HOUR, ended_at: NOW - 3 * HOUR + 240000, duration_seconds: 240},
    count_30d: 2,
    needs_attention: true,
  };
  // Card 2: active stall on vdb (red)
  items[2].disk_alert = {
    active: [{kind: 'stall', reason: 'stall', device: 'vdb', started_at: NOW - 180000, ended_at: null, duration_seconds: 180}],
    last: null,
    count_30d: 3,
    needs_attention: true,
  };
  // Card 3: active read_only (red)
  items[3].disk_alert = {
    active: [{kind: 'fault', reason: 'read_only', device: '', started_at: NOW - 120000, ended_at: null, duration_seconds: 120}],
    last: null,
    count_30d: 1,
    needs_attention: true,
  };

  return items;
}

function buildV180Hardware(agent, {container = false} = {}) {
  const isCT = container;
  return {
    cpu_model: isCT ? 'Intel Xeon E-2274G' : 'AMD EPYC 9654 96-Core Processor',
    cpu_cores: 2,
    cpu_flags: ['aes', 'avx2', 'avx512f'],
    cpu_host: isCT,
    vendor: isCT ? null : 'QEMU',
    product: isCT ? null : 'Standard PC (Q35 + ICH9, 2009)',
    virtualization: isCT ? 'lxc' : 'kvm',
    collected_at: NOW - 3 * MIN,
    details: {
      arch: 'amd64',
      cpu_sockets: 1,
      physical_cores: 2,
      cpu_threads: 2,
      frequency_mhz: 2400,
      l1d_bytes: 32 * 1024,
      l2_bytes: 1024 * 1024,
      l3_bytes: 32 * 1024 * 1024,
      swap_types: ['file', 'zram'],
      physical_disks: [
        {
          device: 'vda',
          size_bytes: 40 * 2 ** 30,
          model: '',
          vendor: '',
          interface: 'virtio',
          unused: false,
          empty: false,
          volumes: [
            {device: 'vda', kind: 'disk'},
            {device: 'vda1', parent: 'vda', kind: 'partition', fs: 'ext4', mounts: ['/']},
            {device: 'vda15', parent: 'vda', kind: 'partition', fs: 'vfat', mounts: ['/boot/efi']},
          ],
        },
        {
          device: 'sda',
          size_bytes: 100 * 2 ** 30,
          model: 'QEMU HARDDISK',
          vendor: '',
          interface: 'SCSI',
          unused: false,
          empty: false,
          volumes: [
            {device: 'sda', kind: 'disk'},
            {device: 'sda1', parent: 'sda', kind: 'partition', fs: 'LVM2_member'},
            {device: 'vg0-data', parent: 'sda1', kind: 'holder', fs: 'xfs', mounts: ['/srv']},
          ],
        },
        {
          device: 'vdb',
          size_bytes: 2 * 2 ** 40,
          model: '',
          vendor: '',
          interface: 'virtio',
          unused: true,
          empty: true,
          volumes: [{device: 'vdb', kind: 'disk'}],
        },
      ],
      physical_nics: [
        {name: 'eth0', driver: 'virtio_net', speed_mbps: -1, mtu: 1500, state: 'up'},
        {name: 'eth1', driver: 'virtio_net', speed_mbps: 1000, mtu: 1500, state: 'down'},
      ],
      baseboard_vendor: isCT ? '' : '',
      baseboard_model: isCT ? '' : '',
      bios_vendor: isCT ? '' : 'SeaBIOS',
      bios_version: isCT ? '' : 'rel-1.16.3',
      bios_date: isCT ? '' : '2014-04-01',
      virtualization: isCT ? 'container' : 'kvm',
    },
    disk_media: [
      {device: 'vda', mount: '/', status: 'ssd', median_us: 310, seq_median_us: 200, samples: 64, measured_at: NOW - HOUR},
      {device: 'sda', mount: '/srv', status: 'hdd', median_us: 14200, seq_median_us: 600, samples: 64, measured_at: NOW - HOUR},
      {device: 'vdb', status: 'unmounted', median_us: 0, seq_median_us: null, samples: 0, measured_at: NOW - HOUR},
    ],
    disks: [],
    benchmark: {
      enabled: true,
      state: 'ok',
      container: isCT,
      performance: 28.9,
      partial: false,
      next_manual_at: null,
      latest: {
        format: 3,
        run_id: 'fmt3-run',
        measured_at: NOW - 10 * MIN,
        duration_ms: 31500,
        cpu_single: 7559,
        cpu_multi: 14100,
        mem_gbps: 8.5,
        mem_buffer_bytes: 256 * 2 ** 20,
        disk_rand_read_us: 410,
        disk_rand_read_p90_us: 620,
        disk_rand_write_us: null,
        disk_rand_write_p90_us: null,
        disk_seq_read_mbps: 1400,
        disk_seq_write_mbps: 900,
        skipped: ['disk_rand_write_no_samples'],
        high_load: false,
        container: isCT,
        trigger: 'schedule',
        legacy: false,
      },
      metrics: {
        cpu_single: {value: 7559, unit: 'workloads/s', score: 100, top_percent: 112, reference: 6749.1},
        cpu_multi: {value: 14100, unit: 'workloads/s', score: 3.2, top_percent: 3.2, reference: 441113},
        mem_size: {value: 4 * 2 ** 30, unit: 'bytes', score: 1.56, top_percent: 1.56, reference: 274877906944},
        mem_speed: {value: 8.5, unit: 'GB/s', score: 39.2, top_percent: 39.2, reference: 21.68},
        disk_rand_read: {value: 0.62, unit: 'ms', score: 8.1, top_percent: 8.1, reference: 0.05},
        disk_rand_write: {value: null, unit: 'ms', score: 0, top_percent: 0, reference: 0.02, status: 'timeout'},
        disk_seq_read: {value: 1400, unit: 'MB/s', score: 10, top_percent: 10, reference: 14000},
        disk_seq_write: {value: 900, unit: 'MB/s', score: 7.5, top_percent: 7.5, reference: 12000},
      },
      history: [
        {
          format: 3, run_id: 'fmt3-run', measured_at: NOW - 10 * MIN, duration_ms: 31500,
          cpu_single: 7559, cpu_multi: 14100, mem_gbps: 8.5, disk_rand_read_p90_us: 620,
          disk_seq_read_mbps: 1400, disk_seq_write_mbps: 900, skipped: ['disk_rand_write_no_samples'],
          trigger: 'schedule', legacy: false,
        },
        {
          format: 2, run_id: 'fmt2-old', measured_at: NOW - 3 * DAY, duration_ms: 9200,
          cpu_single: 2280, cpu_multi: 4350, mem_gbps: 6.2, disk_rand_read_us: 400,
          disk_rand_write_us: 1200, disk_seq_read_mbps: 900, disk_seq_write_mbps: 500,
          skipped: [], trigger: 'schedule', legacy: true,
        },
      ],
    },
  };
}

test('v1.8.0 GM-S1 complete frontend contract (disk alerts, hardware, bench, delete, reattach, system updates, server badge)', {timeout: 120000}, async t => {
  const items = buildFixtureData();
  const reattachState = new Map();
  let deletionsPayload = {deletions: [], manual_uninstall: []};
  let deleteModeFlipOnce = true;
  let ackCalls = 0;
  let skipWaitCalls = 0;
  let ackNoticeCalls = 0;

  const scores = {
    computed_at: NOW,
    server_now: NOW,
    items: Object.fromEntries(items.map(a => [a.agent_id, {
      overall: {
        score: 84.5, grade: 'A',
        parts: [
          {key: 'network', score: 90, weight: 50, effective_weight: 50},
          {key: 'uptime', score: 99, weight: 30, effective_weight: 30},
          {key: 'resources', score: 50.7, weight: 20, effective_weight: 20, performance: 28.9, headroom: 60.0},
        ],
      },
      network: {score: 90, grade: 'S', parts: []},
      online_percent: 99.9,
    }])),
  };

  const fixture = await start({
    n: 0,
    handle({req, res, url, body, json}) {
      const pathname = url.pathname;
      if (pathname === '/api/v1/web/version') {
        json({version: 'v1.8.0', upgrade_eligible: true, one_click_install: true, update: {}});
        return true;
      }
      if (pathname === '/api/v1/web/scores') {
        json(scores);
        return true;
      }
      if (pathname === '/api/v1/web/deletions' && req.method === 'GET') {
        json(deletionsPayload);
        return true;
      }
      const skipMatch = /^\/api\/v1\/web\/deletions\/([^/]+)\/skip-wait$/.exec(pathname);
      if (skipMatch && req.method === 'POST') {
        skipWaitCalls++;
        deletionsPayload.deletions = deletionsPayload.deletions.map(d =>
          d.operation_id === skipMatch[1] ? {...d, stage: 'deleting', progress_percent: 35} : d
        );
        deletionsPayload.manual_uninstall.push({
          operation_id: skipMatch[1],
          name: 'US-ActiveStall',
          created_at: NOW,
          command: 'sudo 404-probe-install uninstall agent --confirm-delete-data',
        });
        res.writeHead(204);
        res.end();
        return true;
      }
      const ackNoticeMatch = /^\/api\/v1\/web\/deletions\/([^/]+)\/acknowledgement$/.exec(pathname);
      if (ackNoticeMatch && req.method === 'POST') {
        ackNoticeCalls++;
        deletionsPayload.manual_uninstall = deletionsPayload.manual_uninstall.filter(n => n.operation_id !== ackNoticeMatch[1]);
        res.writeHead(204);
        res.end();
        return true;
      }
      const diskEventsMatch = /^\/api\/v1\/web\/agents\/([^/]+)\/disk-events$/.exec(pathname);
      if (diskEventsMatch && req.method === 'GET') {
        json({
          items: [
            {kind: 'stall', reason: 'stall', device: 'vdb', started_at: NOW - 3 * HOUR, ended_at: NOW - 3 * HOUR + 240000, duration_seconds: 240},
            {kind: 'stall', reason: 'slow', device: 'vda', started_at: NOW - 2 * DAY, ended_at: NOW - 2 * DAY + 18000, duration_seconds: 18, probe_ms: 18200},
          ],
        });
        return true;
      }
      const diskAckMatch = /^\/api\/v1\/web\/agents\/([^/]+)\/disk-fault-acknowledgement$/.exec(pathname);
      if (diskAckMatch && req.method === 'PUT') {
        ackCalls++;
        const target = items.find(a => a.agent_id === diskAckMatch[1]);
        if (target) {
          target.disk_alert = {...target.disk_alert, last: null, needs_attention: target.disk_alert.active.length > 0};
        }
        json({disk_fault_acknowledged_at: NOW});
        return true;
      }
      const reattachMatch = /^\/api\/v1\/web\/agents\/([^/]+)\/reattach$/.exec(pathname);
      if (reattachMatch) {
        const id = reattachMatch[1];
        if (req.method === 'GET') {
          json(reattachState.get(id) || {active: false, expires_at: null});
          return true;
        }
        if (req.method === 'POST') {
          const parsed = body || {};
          const expires_at = NOW + DAY;
          reattachState.set(id, {active: true, expires_at});
          const cmd = `curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.8.0/install.sh | PROBE_404_ROLE=agent PROBE_404_SERVER=https://panel.example ${parsed.root_collector ? 'PROBE_404_SETUP_ROOT_COLLECTOR=1 ' : ''}PROBE_404_ENROLL_TOKEN='tok123' bash -s -- --reattach`;
          json({active: true, expires_at, command: cmd}, 201);
          return true;
        }
        if (req.method === 'DELETE') {
          reattachState.set(id, {active: false, expires_at: null});
          res.writeHead(204);
          res.end();
          return true;
        }
      }
      const deleteMatch = /^\/api\/v1\/web\/agents\/([^/]+)\/delete$/.exec(pathname);
      if (deleteMatch && req.method === 'POST') {
        const id = deleteMatch[1];
        const parsed = body || {};
        const idx = items.findIndex(a => a.agent_id === id);
        if (idx < 0) {
          json({error: {code: 'agent_not_found'}}, 404);
          return true;
        }
        if (id === ID(2) && deleteModeFlipOnce && parsed.delete_mode === 'remote_uninstall') {
          deleteModeFlipOnce = false;
          items[idx].online = false;
          items[idx].delete_mode = 'panel_only';
          json({error: {code: 'delete_mode_changed', message: 'mode changed'}}, 409);
          return true;
        }
        const removed = items.splice(idx, 1)[0];
        const op = {
          operation_id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
          name: removed.name,
          delete_mode: parsed.delete_mode || removed.delete_mode,
          stage: parsed.delete_mode === 'remote_uninstall' ? 'waiting_agent' : 'deleting',
          wait_seconds: 12,
          progress_percent: parsed.delete_mode === 'remote_uninstall' ? 0 : 42,
        };
        deletionsPayload.deletions.unshift(op);
        json(op, 202);
        return true;
      }
      if (pathname === '/api/v1/web/system-updates' && req.method === 'GET') {
        json(items.map(a => ({
          agent_id: a.agent_id,
          name: a.name,
          server_local: a.server_local,
          online: a.online,
          paused: Boolean(a.disabled_at),
          ...a.system_update,
          last: a.system_update.history?.[0] || null,
        })));
        return true;
      }
      if (pathname === '/api/v1/web/system-updates/batch' && req.method === 'GET') {
        json({
          batch_id: 'b1',
          state: 'finished',
          failed_count: 0,
          items: [
            {agent_id: ID(1), name: 'HK-PastStall', status: 'skipped', reason: 'system_update_cooldown', next_allowed_at: Date.now() + 185000},
          ],
        });
        return true;
      }
      const suPostMatch = /^\/api\/v1\/web\/agents\/([^/]+)\/system-update$/.exec(pathname);
      if (suPostMatch && req.method === 'POST') {
        json({
          error_code: 'system_update_cooldown',
          error: {code: 'system_update_cooldown', message: 'cooldown'},
          next_allowed_at: Date.now() + 300000,
        }, 409);
        return true;
      }
      const detailMatch = /^\/api\/v1\/web\/agents\/([^/]+)$/.exec(pathname);
      if (detailMatch && req.method === 'GET') {
        const a = items.find(x => x.agent_id === detailMatch[1]);
        if (!a) {
          json({error: {code: 'agent_not_found'}}, 404);
          return true;
        }
        json({
          ...a,
          hardware: buildV180Hardware(a, {container: a.agent_id === ID(5)}),
          system_checks: {
            supported: true,
            root_status: 'ok',
            root_collected_at: NOW - 60000,
            packages: {status: 'ok', upgradable: 4, security: 1, held_back: a.system_update.held_back, held_back_names: a.system_update.held_back_names, lists_updated_at: a.system_update.lists_updated_at},
            service_status: 'ok',
            ntp_status: 'ok',
            ntp_synchronized: true,
            reboot_status: 'ok',
            reboot_required: false,
            virtualization: a.agent_id === ID(5) ? 'lxc' : 'kvm',
            debian_major: 13,
          },
          debian_stable_major: 13,
          management: {remote_uninstall: a.delete_mode === 'remote_uninstall', benchmark_enabled: true},
        });
        return true;
      }
      return false;
    },
  });
  fixture.state.items = items;
  fixture.state.groups = [];
  fixture.state.tags = [];
  t.after(() => fixture.close());

  const {launch} = require('./lib/v11-panel-fixture.cjs');
  const browser = await launch();
  t.after(() => browser.close());

  const {context, page, errors} = await openPage(browser, fixture, {theme: 'dark'});
  t.after(() => context.close());

  // 1. Cards: equal height across normal, amber, red stall, red read_only
  const heights = [];
  for (let i = 0; i < 4; i++) {
    const box = await page.locator(`.agent-card[data-agent-id="${ID(i)}"]`).boundingBox();
    heights.push(Math.round(box.height));
  }
  assert.equal(new Set(heights).size, 1, `Expected all 4 cards same height, got ${heights}`);
  assert.equal(await page.locator('.dashboard-disk-warning').count(), 0);

  // Card 0: Server badge + 2 块（1 块未用）+ capacity alert in tooltip
  const card0 = page.locator(`.agent-card[data-agent-id="${ID(0)}"]`);
  assert.match(await card0.locator('.status-row-tags').textContent(), /Server/);
  assert.equal(await card0.locator('.c7-disk-count:not([hidden])').textContent(), '· 2 块（1 块未用）');
  await card0.locator('.c7-ring').nth(2).hover();
  await page.locator('.disk-alert-tip').waitFor();
  assert.match(await page.locator('.disk-alert-tip').textContent(), /容量告警：\/data 91%/);

  // Card 1: amber ring + ⚠ + hover tooltip with 30-day count
  const card1 = page.locator(`.agent-card[data-agent-id="${ID(1)}"]`);
  assert.equal(await card1.locator('.c7-ring-alert').getAttribute('data-tone'), 'warn');
  await card1.locator('.c7-ring').nth(2).hover();
  const tip1 = await page.locator('.disk-alert-tip').textContent();
  assert.match(tip1, /磁盘曾卡住 4 分钟/);
  assert.match(tip1, /30 天内共 2 次/);

  // Card 2: red ring + active status row badge "vdb 卡住 3 分钟"
  const card2 = page.locator(`.agent-card[data-agent-id="${ID(2)}"]`);
  assert.equal(await card2.locator('.c7-ring-alert').getAttribute('data-tone'), 'crit');
  assert.match(await card2.locator('.status-row-faults').textContent(), /vdb 卡住 3 分钟/);

  // Card 3: active status row badge "根分区只读"
  const card3 = page.locator(`.agent-card[data-agent-id="${ID(3)}"]`);
  assert.match(await card3.locator('.status-row-faults').textContent(), /根分区只读/);

  // Overview "需要关注": 3 devices with disk_alert.needs_attention + card0 capacity alert = 4
  assert.match(await page.locator('#overview-health').textContent(), /4 台需要关注/);

  // List view: 2 块（1 块未用）+ amber/red ⚠ icons, no old text
  await page.locator('[data-view="list"]').click();
  await page.waitForSelector('.banner-row');
  assert.equal(await page.locator(`.banner-row[data-agent-id="${ID(0)}"] .banner-disk-count`).textContent(), ' · 2 块（1 块未用）');
  assert.equal(await page.locator(`.banner-row[data-agent-id="${ID(1)}"] .banner-disk-alert-icon`).getAttribute('data-tone'), 'warn');
  assert.equal(await page.locator(`.banner-row[data-agent-id="${ID(2)}"] .banner-disk-alert-icon`).getAttribute('data-tone'), 'crit');
  await page.locator('[data-view="cards"]').click();
  await page.waitForFunction(() => !renderFrame);

  // 2. Hardware tab & Benchmark & Disk Events & Ack on Card 1
  await card1.locator('.score-stamp-card').click();
  const details = page.locator('#device-details[open]');
  await details.waitFor();
  await details.locator('#details-tab-hardware').click();
  const hwPane = details.locator('#details-pane-hardware');
  await hwPane.locator('.hw-disk-alert-banner').waitFor();
  const hwText = await hwPane.textContent();
  assert.match(hwText, /AMD EPYC 9654/);
  assert.match(hwText, /1 插槽 · 2 核 · 2 线程/);
  assert.match(hwText, /2\.40 GHz/);
  assert.match(hwText, /L1d 32\.0 KiB · L2 1\.00 MiB · L3 32\.0 MiB/);
  assert.match(hwText, /2\.60 GiB/);
  assert.match(hwText, /文件 · zram/);
  assert.match(hwText, /3 块（1 块未用）/);
  assert.match(hwText, /vda1 \//);
  assert.match(hwText, /vg0-data \/srv/);
  assert.match(hwText, /未挂载 · 空盘/);
  assert.match(hwText, /固态（推测）/);
  assert.match(hwText, /机械盘（推测）/);
  assert.match(hwText, /未挂载，无法判断/);
  assert.match(hwText, /virtio_net/);
  assert.match(hwText, /已连接/);
  assert.match(hwText, /1 Gb\/s/);
  assert.match(hwText, /SeaBIOS · rel-1\.16\.3 · 2014-04-01/);
  // Benchmark checks
  assert.match(hwText, /= 性能 × 30% \+ 余量 × 70%/);
  assert.match(hwText, /分数 = 相当于顶级硬件的百分比，最高 100/);
  assert.match(hwText, /超时（单次超过 750 ms）/);
  assert.match(hwText, /参考值为估算/);
  assert.doesNotMatch(hwText, /相当于顶级.*封顶/);
  const cpuSingleTip = await hwPane.locator('[data-subitem="cpu_single"] .hw-subscore-val').getAttribute('title');
  assert.match(cpuSingleTip, /Ryzen 9 9950X/);
  assert.match(cpuSingleTip, /实测为顶级的 112%/);
  // History legacy row
  await hwPane.locator('.hw-history summary').click();
  assert.equal(await hwPane.locator('.hw-history-table tr.is-legacy').count(), 1);
  assert.match(await hwPane.locator('.hw-history-table tr.is-legacy').textContent(), /旧测法 · 不计分/);

  // Open 告警记录 dialog
  await hwPane.locator('.hw-disk-events-link').click();
  const evDialog = page.locator('.hw-disk-events-dialog[open]');
  await evDialog.waitFor();
  await evDialog.locator('tbody tr').first().waitFor();
  assert.match(await evDialog.textContent(), /磁盘曾响应慢，用时 18 秒/);
  await evDialog.locator('button', {hasText: '关闭'}).click();
  await evDialog.waitFor({state: 'hidden'});

  // Click 知道了 on disk alert banner
  await hwPane.locator('.hw-disk-ack-btn').click();
  await hwPane.locator('.hw-disk-alert-banner').waitFor({state: 'hidden'});
  assert.equal(ackCalls, 1);

  // Check System tab on Card 1 (skipped neutral + cooldown countdown)
  await details.locator('#details-tab-system').click();
  const sysText1 = await details.locator('#details-pane-system').textContent();
  assert.match(sysText1, /上次结果：已跳过（距上次执行不足 10 分钟）/);
  assert.match(await details.locator('.su-install-btn').textContent(), /\d{2}:\d{2} 后可再执行/);
  assert.equal(await details.locator('.su-install-btn').isDisabled(), true);

  // Close details, check Container Hardware tab on Card 5
  await page.keyboard.press('Escape');
  await details.waitFor({state: 'hidden'});
  await page.locator(`.agent-card[data-agent-id="${ID(5)}"] .score-stamp-card`).click();
  await details.waitFor();
  await details.locator('#details-tab-hardware').click();
  assert.match(await hwPane.locator('.hw-board-box').textContent(), /容器内看不到主板信息/);
  await page.keyboard.press('Escape');
  await details.waitFor({state: 'hidden'});

  // 3. Card 0: Server-local delete disabled text + System Update held_back + lists_updated_at + 409 cooldown + new confirm title
  await card0.locator('.score-stamp-card').click();
  await details.waitFor();
  await details.locator('#details-tab-system').click();
  const sysText0 = await details.locator('#details-pane-system').textContent();
  assert.match(sysText0, /软件源更新于 \d{2}-\d{2} \d{2}:\d{2}/);
  assert.match(sysText0, /另有 2 个需要手动处理/);
  const heldTip = await details.locator('.su-held-back-text').getAttribute('title');
  assert.match(heldTip, /linux-image-amd64/);
  assert.match(heldTip, /自动更新不会处理/);
  // Open confirm dialog -> title "将安装系统更新" + lead line -> submit -> 409 cooldown
  await details.locator('.su-install-btn').click();
  const suDialog = page.locator('#system-update-confirm-dialog[open]');
  await suDialog.waitFor();
  assert.match(await suDialog.textContent(), /将安装系统更新/);
  assert.match(await suDialog.textContent(), /先刷新软件源，然后直接安装当前大版本内的所有可用更新/);
  await suDialog.locator('button.primary-action').click();
  await suDialog.locator('.dashboard-dialog-error:not([hidden])').waitFor();
  assert.match(await suDialog.locator('button.primary-action').textContent(), /\d{2}:\d{2} 后可再执行/);
  await suDialog.locator('button', {hasText: '取消'}).click();
  await suDialog.waitFor({state: 'hidden'});

  // Card 0 Management: Server-local hides delete buttons and shows gray note
  await details.locator('#details-tab-management').click();
  assert.equal(await details.locator('.delete-agent').isVisible(), false);
  assert.match(await details.locator('.details-server-local-note').textContent(), /这是 Server 本机的 Agent，不能删除/);
  await page.keyboard.press('Escape');
  await details.waitFor({state: 'hidden'});

  // 4. Reattach flow on Card 1 (generate -> active -> revoke -> regenerate -> live success)
  await card1.locator('.score-stamp-card').click();
  await details.waitFor();
  await details.locator('#details-tab-management').click();
  await details.locator('.reattach-agent-btn').click();
  const rtDialog = page.locator('#reattach-agent-dialog[open]');
  await rtDialog.waitFor();
  await rtDialog.locator('button.primary-action', {hasText: '生成安装命令'}).waitFor();
  assert.match(await rtDialog.textContent(), /这台 Agent 目前在线，重新接入以后旧的 Agent 会失效/);
  await rtDialog.locator('.reattach-root-label input').check();
  await rtDialog.locator('button.primary-action', {hasText: '生成安装命令'}).click();
  await rtDialog.locator('.copy-block code').waitFor();
  assert.match(await rtDialog.locator('.copy-block code').textContent(), /PROBE_404_SETUP_ROOT_COLLECTOR=1.*--reattach/);
  assert.match(await rtDialog.textContent(), /等待新 Agent 接入/);
  // Close & reopen -> active: true branch
  await rtDialog.locator('button', {hasText: '关闭'}).click();
  await rtDialog.waitFor({state: 'hidden'});
  await details.locator('.reattach-agent-btn').click();
  await rtDialog.waitFor();
  await rtDialog.locator('button', {hasText: '重新生成'}).waitFor();
  assert.match(await rtDialog.textContent(), /这台设备有一条有效命令.*命令只在生成时显示一次/);
  // Simulate agent reattached_at update via SSE
  items[1].reattached_at = NOW + 5000;
  fixture.publish('dashboard', {agent_id: ID(1), kind: 'reattach'});
  await rtDialog.locator('.reattach-success').waitFor();
  assert.match(await rtDialog.textContent(), /已重新接入/);
  await rtDialog.locator('button', {hasText: '完成'}).click();
  await rtDialog.waitFor({state: 'hidden'});
  await page.keyboard.press('Escape');
  await details.waitFor({state: 'hidden'});

  // SSE reattach while dialog closed -> bottom-right toast
  fixture.publish('dashboard', {agent_id: ID(0), kind: 'reattach'});
  await page.locator('.lifecycle-toast-reattach').waitFor();
  assert.match(await page.locator('.lifecycle-toast-reattach').textContent(), /LAX-Server 已重新接入/);

  // 5. Delete flow on Card 2: remote_uninstall -> 409 delete_mode_changed -> panel_only -> 202 -> bottom-right progress + skip-wait + ack
  await card2.locator('.score-stamp-card').click();
  await details.waitFor();
  await details.locator('#details-tab-management').click();
  assert.equal(await details.locator('.delete-agent').textContent(), '卸载并删除');
  await details.locator('.delete-agent').click();
  const rmDialog = page.locator('#remove-agent-dialog[open]');
  await rmDialog.waitFor();
  assert.equal(await rmDialog.locator('#remove-agent-confirm').isDisabled(), true);
  await rmDialog.locator('#remove-agent-input').fill('US-ActiveStall');
  assert.equal(await rmDialog.locator('#remove-agent-confirm').isDisabled(), false);
  await rmDialog.locator('#remove-agent-confirm').click();
  // First submit gets 409 delete_mode_changed -> dialog switches to panel_only with manual command
  await rmDialog.locator('#remove-agent-delete-cmd-box:not([hidden])').waitFor();
  assert.match(await rmDialog.locator('#remove-agent-delete-desc').textContent(), /这台 Agent 现在离线，只能删除面板数据/);
  await rmDialog.locator('#remove-agent-input').fill('US-ActiveStall');
  await rmDialog.locator('#remove-agent-confirm').click();
  await rmDialog.waitFor({state: 'hidden'});
  await details.waitFor({state: 'hidden'});
  await page.locator(`.agent-card[data-agent-id="${ID(2)}"]`).waitFor({state: 'detached'});

  // Test waiting_agent + skip-wait + manual_uninstall acknowledgement + >3 overflow
  deletionsPayload = {
    deletions: [
      {operation_id: '11111111111111111111111111111111', name: 'Node-A', delete_mode: 'remote_uninstall', stage: 'waiting_agent', wait_seconds: 42, progress_percent: 0},
      {operation_id: '22222222222222222222222222222222', name: 'Node-B', delete_mode: 'remote_uninstall', stage: 'deleting', wait_seconds: 0, progress_percent: 64},
      {operation_id: '33333333333333333333333333333333', name: 'Node-C', delete_mode: 'panel_only', stage: 'deleting', wait_seconds: 0, progress_percent: 15},
      {operation_id: '44444444444444444444444444444444', name: 'Node-D', delete_mode: 'panel_only', stage: 'deleting', wait_seconds: 0, progress_percent: 5},
    ],
    manual_uninstall: [],
  };
  fixture.publish('dashboard', {agent_id: 'dead', kind: 'delete'});
  await page.locator('.lifecycle-toast[data-operation-id="11111111111111111111111111111111"]').waitFor();
  assert.equal(await page.locator('.lifecycle-toast').count(), 3);
  assert.match(await page.locator('.lifecycle-toast-more').textContent(), /另有 \d+ 台删除中/);
  await page.locator('.lifecycle-toast-link', {hasText: '不等了，直接删除'}).click();
  await page.locator('.lifecycle-toast-manual').waitFor();
  assert.equal(skipWaitCalls, 1);
  await page.locator('.lifecycle-toast-ack', {hasText: '知道了'}).click();
  await page.locator('.lifecycle-toast-manual').waitFor({state: 'hidden'});
  assert.equal(ackNoticeCalls, 1);

  // 6. Settings -> System Updates: lists_updated_at + held_back + skipped + batch cooldown text
  await page.locator('#dashboard-settings summary').click();
  await page.locator('[data-settings="system-updates"]').click();
  const suSection = page.locator('#system-updates');
  await suSection.locator('tbody tr').first().waitFor();
  const suTableText = await suSection.textContent();
  assert.match(suTableText, /软件源更新于/);
  assert.match(suTableText, /另有 2 个需要手动处理/);
  assert.match(suTableText, /已跳过（距上次执行不足 10 分钟）/);
  assert.match(suTableText, /\d{2}:\d{2} 后可再执行/);

  // 7. SSE server-local moves Server badge from Card 0 to Card 1
  items[0].server_local = false;
  items[1].server_local = true;
  fixture.publish('dashboard', {agent_id: ID(1), kind: 'server-local'});
  await page.locator('#dashboard-devices > summary').click();
  await page.waitForFunction(id => {
    const card = document.querySelector(`.agent-card[data-agent-id="${id}"]`);
    return card && /Server/.test(card.querySelector('.status-row-tags')?.textContent || '');
  }, ID(1));
  assert.doesNotMatch(await card0.locator('.status-row-tags').textContent(), /Server/);

  assert.deepEqual(errors, []);
});
