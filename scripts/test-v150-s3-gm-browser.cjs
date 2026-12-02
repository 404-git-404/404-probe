// v1.5.0 GM-S3 acceptance suite: Security Baseline UI (badges, "需要关注", hover, popover,
// acknowledgement with 204/409/500, detail -> system 5 statuses, lazy inventory, XSS, light & dark screenshots).
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const M = require('../web/static/dashboard-model.js');
const SC = require('../web/static/system-checks.js');
const StatusRow = require('../web/static/status-row.js');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const screensDir = process.env.V150_S3_GM_SCREENS || '';
const NOTE_TEXT = '确认是你自己做的修改后点“知道了”；如果不是你做的，请立即检查这台机器。';
const SETUP_CMD = '404-probe-install setup-root-collector';
const FULL_FP_1 = 'SHA256:AbCdEf0123456789GhIjKlMnOpQrStUvWxYz0123456';
const FULL_FP_2 = 'SHA256:9876543210FeDcBaZyXwVuTsRqPoNmLkJiHgFeDcBa0';
const FULL_SHA_1 = 'a1b2c3d4e5f678901234567890abcdef1234567890abcdef1234567890abcdef';
const FULL_SHA_2 = 'ff00ee11dd22cc33bb44aa559966887766554433221100ffeeddccbbaa998877';

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

const settle = page => page.waitForFunction(() => !renderFrame);
const cardOf = (page, i) => page.locator(`.agent-card[data-agent-id="${ID(i)}"]`);
const rowOf = (page, i) => page.locator(`.banner-row[data-agent-id="${ID(i)}"]`);

async function capture(page, name, locator = null) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, name + '.png');
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

function makeRichChanges() {
  return [
    {kind: 'ssh_key', change: 'added', item: {user: 'root', type: 'ssh-ed25519', fingerprint: FULL_FP_1, comment: 'ops-laptop'}},
    {kind: 'ssh_key', change: 'removed', item: {user: 'deploy', type: 'ssh-rsa', fingerprint: FULL_FP_2, comment: ''}},
    {kind: 'port', change: 'added', item: {protocol: 'tcp', port: 8443, processes: ['sing-box', 'nginx']}},
    {kind: 'port', change: 'added', item: {protocol: 'udp', port: 51820, processes: []}},
    {kind: 'uid0', change: 'added', item: 'toor'},
    {kind: 'sudo_member', change: 'added', item: {group: 'sudo', user: 'alice'}},
    {kind: 'sudoers_file', change: 'modified', item: {path: '/etc/sudoers.d/foo', sha256: FULL_SHA_1}},
  ];
}

function makeManyChanges(count) {
  const list = [];
  for (let i = 0; i < count; i++) {
    list.push({
      kind: 'port',
      change: 'added',
      item: {protocol: 'tcp', port: 9000 + i, processes: i % 2 === 0 ? [`svc-${i}`] : []},
    });
  }
  return list;
}

function makeInventorySnapshot() {
  return {
    ssh_keys: [
      {user: 'root', type: 'ssh-ed25519', fingerprint: FULL_FP_1, comment: 'ops-laptop'},
      {user: 'admin', type: 'ecdsa-sha2-nistp256', fingerprint: FULL_FP_2, comment: ''},
    ],
    ports: [
      {protocol: 'tcp', port: 22, processes: ['sshd']},
      {protocol: 'tcp', port: 8443, processes: ['sing-box', 'nginx']},
      {protocol: 'udp', port: 51820, processes: []},
    ],
    uid0: ['root', 'toor'],
    sudo_members: [
      {group: 'wheel', user: 'bob'},
      {group: 'sudo', user: 'alice'},
      {group: 'sudo', user: 'carol'},
      {group: 'admin', user: 'dave'},
    ],
    sudoers_files: [
      {path: '/etc/sudoers', sha256: FULL_SHA_1},
      {path: '/etc/sudoers.d/foo', sha256: FULL_SHA_2},
    ],
  };
}

test('unit: change formatting, truncation, hover lines, disabled reasons, and DashboardModel integration', () => {
  assert.equal(SC.shortFingerprint(FULL_FP_1), 'SHA256:AbCdEf012…');
  assert.equal(SC.shortFingerprint('short-fp'), 'short-fp');
  assert.equal(SC.shortSHA256(FULL_SHA_1), 'a1b2c3d4e5f6');

  assert.equal(
    SC.formatBaselineChange({kind: 'ssh_key', change: 'added', item: {user: 'root', type: 'ssh-ed25519', fingerprint: FULL_FP_1, comment: 'ops-laptop'}}),
    '新增 SSH 密钥：root · ssh-ed25519 · SHA256:AbCdEf012…（ops-laptop）'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'ssh_key', change: 'removed', item: {user: 'deploy', type: 'ssh-rsa', fingerprint: FULL_FP_2, comment: ''}}),
    '删除 SSH 密钥：deploy · ssh-rsa · SHA256:987654321…'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'port', change: 'added', item: {protocol: 'tcp', port: 8443, processes: ['sing-box', 'nginx']}}),
    '新增监听端口：tcp 8443（sing-box、nginx）'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'port', change: 'added', item: {protocol: 'udp', port: 51820, processes: []}}),
    '新增监听端口：udp 51820'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'uid0', change: 'added', item: 'toor'}),
    '新增 UID 0 用户：toor'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'sudo_member', change: 'added', item: {group: 'sudo', user: 'alice'}}),
    '新增 sudo 组成员：alice'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'sudoers_file', change: 'added', item: {path: '/etc/sudoers.d/bar'}}),
    '新增 sudoers 文件：/etc/sudoers.d/bar'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'sudoers_file', change: 'removed', item: {path: '/etc/sudoers.d/old'}}),
    '删除 sudoers 文件：/etc/sudoers.d/old'
  );
  assert.equal(
    SC.formatBaselineChange({kind: 'sudoers_file', change: 'modified', item: {path: '/etc/sudoers.d/foo'}}),
    '修改 sudoers 文件：/etc/sudoers.d/foo'
  );

  assert.equal(SC.baselineChangeTone('added'), 'warning');
  assert.equal(SC.baselineChangeTone('modified'), 'warning');
  assert.equal(SC.baselineChangeTone('removed'), 'muted');

  const rich = makeRichChanges();
  const hover7 = SC.baselineHoverLines(rich, 7, 5);
  assert.equal(hover7.length, 6);
  assert.equal(hover7[5], '还有 2 项');

  const hover5 = SC.baselineHoverLines(rich.slice(0, 5), 5, 5);
  assert.equal(hover5.length, 5);
  assert.ok(!hover5.some(l => l.startsWith('还有')));

  const hover25 = SC.baselineHoverLines(makeManyChanges(20), 25, 5);
  assert.equal(hover25.length, 6);
  assert.equal(hover25[5], '还有 20 项');

  for (const r of ['', 'disabled', 'not_enabled', 'not_collected', 'root_collection_disabled', 'unsupported']) {
    assert.equal(SC.isDisabledBaselineReason(r), true, `expected disabled reason: ${r}`);
  }
  for (const r of ['invalid_export', 'read_failed', 'permission_denied']) {
    assert.equal(SC.isDisabledBaselineReason(r), false, `expected error reason: ${r}`);
  }

  assert.equal(SC.describeBaselineError('ssh_keys:read_failed,ports:timeout'), '采集出错：SSH 密钥读取失败、监听端口超时');
  assert.equal(SC.describeBaselineError('passwd:not_found'), '采集出错：用户列表找不到');
  assert.equal(SC.describeBaselineError('sudo_members:too_large,sudoers_files:read_failed'), '采集出错：sudo 成员超出上限、sudoers 文件读取失败');
  assert.equal(SC.describeBaselineError('too_large'), '采集出错：快照超出上限');
  assert.equal(SC.describeBaselineError('invalid_export'), '采集出错：导出文件损坏');
  assert.equal(SC.describeBaselineError('permission_denied'), '采集出错（原因代码：permission_denied）');
  assert.equal(SC.describeBaselineError('ssh_keys:read_failed,foo:timeout'), '采集出错（原因代码：ssh_keys:read_failed,foo:timeout）');
  assert.equal(SC.describeBaselineError('ports:weird'), '采集出错（原因代码：ports:weird）');
  assert.equal(SC.describeBaselineError('__proto__:timeout'), '采集出错（原因代码：__proto__:timeout）');
  assert.equal(SC.describeBaselineError(''), '采集出错');

  const baseAgent = status => ({
    agent_id: 'a'.repeat(32),
    name: 'Node',
    online: true,
    disabled_at: null,
    revoked: false,
    resources: {known: true, stale: false, cpu_percent: 10, ram_percent: 20, disk_percent: 30},
    network: {known: true, active: false, monitored: true},
    security_baseline: {status, change_count: status === 'changed' ? 2 : 0, changes: status === 'changed' ? rich.slice(0, 2) : []},
  });

  const changedAgent = baseAgent('changed');
  assert.deepEqual(M.systemBadges(changedAgent, false), [['安全基线变化', 'danger']]);
  assert.equal(M.flags(changedAgent, {version: 'v1.5.0'}).health, true);
  assert.equal(StatusRow.items(changedAgent).faults.some(f => f.kind === 'security_baseline' && f.tone === 'danger'), true);

  for (const status of ['ok', 'pending', 'unavailable', 'stale']) {
    const a = baseAgent(status);
    assert.deepEqual(M.systemBadges(a, false), [], `${status} must not emit badge`);
    assert.equal(M.flags(a, {version: 'v1.5.0'}).health, false, `${status} must not count in health`);
    assert.equal(StatusRow.items(a).faults.some(f => f.kind === 'security_baseline'), false);
  }
});

function createScenario() {
  const now = Date.now();
  const HOUR = 3600000;
  const baselineRequests = [];
  const ackRequests = [];
  let ackBehavior = null; // optional ({agentId, body, f}) => {status, json}

  const fullChangesByAgent = new Map();
  const currentByAgent = new Map();
  const baselineByAgent = new Map();

  function buildDigest(seedChar) {
    return seedChar.repeat(64);
  }

  function seed(f) {
    const names = [
      'Tokyo-Sec-01',
      'Frankfurt-Many-02',
      'Singapore-OK-03',
      'Osaka-Pending-04',
      'London-Unavail-05',
      'NewYork-Stale-06',
    ];
    const countries = ['JP', 'DE', 'SG', 'JP', 'GB', 'US'];
    const rich = makeRichChanges();
    const many25 = makeManyChanges(25);
    const inv = makeInventorySnapshot();

    for (let i = 0; i < f.state.items.length; i++) {
      const a = f.state.items[i];
      a.name = names[i];
      a.country_code = countries[i];
      a.online = true;
      a.disabled_at = null;
      a.revoked = false;
      a.version = 'v1.5.0';
      a.server_local = i === 0;
      a.tag_ids = [];
      a.state.host_health = null;
      a.startup_disk_failure = false;
      a.network = {known: true, active: false, monitored: true};
      a.resources = {known: true, stale: false, cpu_percent: 12, ram_percent: 34, disk_percent: 40, collected_at: now, max_age_ms: 600000};
      a.system_attention = {};
      a.system_checks = {
        supported: true,
        debian_major: 13,
        root_status: i === 4 ? 'disabled' : 'ok',
        root_collected_at: i === 4 ? 0 : now - 120000,
        certificates: [],
        service_status: 'ok',
        services: [{name: 'sing-box', state: 'active'}],
        failed_units: [],
        service_restarts: [],
        ntp_status: 'ok',
        ntp_synchronized: true,
        time_offset_ms: 15,
        local_dns: {status: 'not_applicable'},
        packages: {status: i === 4 ? 'disabled' : 'ok', upgradable: 0, security: 0},
        reboot_status: 'ok',
        reboot_required: false,
        virtualization: 'kvm',
      };

      if (i === 0) {
        const digest = buildDigest('a');
        a.security_baseline = {
          status: 'changed',
          baseline_at: now - 6 * HOUR,
          snapshot_at: now - 120000,
          snapshot_digest: digest,
          change_count: rich.length,
          changes: rich,
        };
        fullChangesByAgent.set(a.agent_id, rich);
        currentByAgent.set(a.agent_id, inv);
        baselineByAgent.set(a.agent_id, inv);
      } else if (i === 1) {
        const digest = buildDigest('b');
        a.security_baseline = {
          status: 'changed',
          baseline_at: now - 12 * HOUR,
          snapshot_at: now - 60000,
          snapshot_digest: digest,
          change_count: many25.length,
          changes: many25.slice(0, 20),
        };
        fullChangesByAgent.set(a.agent_id, many25);
        currentByAgent.set(a.agent_id, inv);
        baselineByAgent.set(a.agent_id, inv);
      } else if (i === 2) {
        const digest = buildDigest('c');
        a.security_baseline = {
          status: 'ok',
          baseline_at: now - 48 * HOUR,
          snapshot_at: now - 90000,
          snapshot_digest: digest,
          change_count: 0,
          changes: [],
        };
        fullChangesByAgent.set(a.agent_id, []);
        currentByAgent.set(a.agent_id, {
          ...inv,
          uid0: ['root'],
          sudoers_files: [], // empty group test!
        });
        baselineByAgent.set(a.agent_id, inv);
      } else if (i === 3) {
        a.security_baseline = {
          status: 'pending',
          baseline_at: null,
          snapshot_at: null,
          snapshot_digest: '',
          change_count: 0,
          changes: [],
        };
      } else if (i === 4) {
        a.security_baseline = {
          status: 'unavailable',
          reason: 'root_collection_disabled',
          baseline_at: null,
          snapshot_at: null,
          snapshot_digest: '',
          change_count: 0,
          changes: [],
        };
      } else if (i === 5) {
        const digest = buildDigest('f');
        a.security_baseline = {
          status: 'stale',
          baseline_at: now - 72 * HOUR,
          snapshot_at: now - 2 * HOUR,
          snapshot_digest: digest,
          change_count: 0,
          changes: [],
        };
        fullChangesByAgent.set(a.agent_id, []);
        currentByAgent.set(a.agent_id, inv);
        baselineByAgent.set(a.agent_id, inv);
      }
    }
  }

  function makeHandle(getFixture) {
    return ({req, res, url, body, json}) => {
      const f = getFixture();
      if (!f) return false;

      const detailMatch = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/security-baseline$/.exec(url.pathname);
      if (detailMatch && req.method === 'GET') {
        const agentId = detailMatch[1];
        baselineRequests.push({agentId, at: Date.now()});
        const row = f.state.items.find(a => a.agent_id === agentId);
        if (!row) { json({error: {code: 'agent_not_found'}}, 404); return true; }
        const sb = row.security_baseline || {status: 'unavailable', reason: 'not_collected', changes: [], change_count: 0};
        json({
          status: sb.status,
          reason: sb.reason || undefined,
          baseline_at: sb.baseline_at ?? null,
          snapshot_at: sb.snapshot_at ?? null,
          snapshot_digest: sb.snapshot_digest || '',
          change_count: sb.change_count || 0,
          changes: fullChangesByAgent.get(agentId) || sb.changes || [],
          baseline: baselineByAgent.get(agentId) || null,
          current: currentByAgent.get(agentId) || null,
        });
        return true;
      }

      return false;
    };
  }

  async function installAckRoute(context, getFixture) {
    await context.route('**/api/v1/web/agents/*/security-baseline-acknowledgement', async route => {
      const req = route.request();
      if (req.method() !== 'PUT') return route.fallback();
      const url = new URL(req.url());
      const m = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/security-baseline-acknowledgement$/.exec(url.pathname);
      if (!m) return route.fallback();
      const agentId = m[1];
      const f = getFixture();
      let body = null;
      try { body = req.postDataJSON(); } catch {}
      ackRequests.push({agentId, csrf: req.headers()['x-csrf-token'], body});
      if (ackBehavior) {
        const custom = ackBehavior({agentId, body, f});
        if (custom) {
          if (custom.status === 204) {
            return route.fulfill({status: 204, headers: {'Cache-Control': 'no-store'}, body: ''});
          }
          return route.fulfill({status: custom.status, contentType: 'application/json', body: JSON.stringify(custom.json)});
        }
      }
      const row = f.state.items.find(a => a.agent_id === agentId);
      if (!row) {
        return route.fulfill({status: 404, contentType: 'application/json', body: JSON.stringify({error: {code: 'agent_not_found'}})});
      }
      if (body?.snapshot_digest !== row.security_baseline?.snapshot_digest) {
        return route.fulfill({
          status: 409,
          contentType: 'application/json',
          body: JSON.stringify({error: {code: 'snapshot_changed', message: 'security baseline snapshot changed'}}),
        });
      }
      row.security_baseline = {
        ...row.security_baseline,
        status: 'ok',
        baseline_at: now,
        change_count: 0,
        changes: [],
      };
      fullChangesByAgent.set(agentId, []);
      return route.fulfill({status: 204, headers: {'Cache-Control': 'no-store'}, body: ''});
    });
  }

  return {
    now,
    seed,
    makeHandle,
    installAckRoute,
    baselineRequests,
    ackRequests,
    fullChangesByAgent,
    currentByAgent,
    setAckBehavior(fn) { ackBehavior = fn; },
    buildDigest,
  };
}

test('browser: badges, attention filter, hover <=5, popover <=20, view details scroll, ack 500/409/204, 5 statuses, lazy inventory, and screenshots (light & dark)', {timeout: 180000}, async () => {
  const sc = createScenario();
  let fixtureRef = null;
  const session = await open(browser, {
    width: 1440,
    height: 960,
    theme: 'light',
    n: 6,
    handle: ctx => sc.makeHandle(() => fixtureRef)(ctx),
  });
  fixtureRef = session.f;
  sc.seed(session.f);
  await sc.installAckRoute(session.context, () => fixtureRef);

  const {page} = session;
  page.setDefaultTimeout(15000);
  try {
    await page.evaluate(() => dashboardData.reload());
    await settle(page);
    await page.waitForFunction(() => document.querySelectorAll('.agent-card').length === 6);

    // 1. Only changed devices (0 and 1) show red security_baseline badge on cards; ok/pending/unavailable/stale do not.
    for (const idx of [0, 1]) {
      const badge = cardOf(page, idx).locator('.status-fault[data-fault-kind="security_baseline"]');
      await badge.waitFor({state: 'visible'});
      assert.equal(await badge.textContent(), '⚠ 安全基线变化');
      assert.equal(await badge.getAttribute('data-tone'), 'danger');
    }
    for (const idx of [2, 3, 4, 5]) {
      assert.equal(await cardOf(page, idx).locator('.status-fault[data-fault-kind="security_baseline"]').count(), 0);
    }

    // 2. Overview "需要关注" counts both changed devices and quick filter shows exactly them.
    assert.equal(await page.locator('#overview-health-stat').textContent(), '⚠ 2 台需要关注');
    assert.equal(await page.locator('#overview-health').isDisabled(), false);
    await page.locator('#overview-health').click();
    await settle(page);
    assert.equal(await page.locator('.agent-card').count(), 2);
    await page.locator('#overview-health').click();
    await settle(page);
    assert.equal(await page.locator('.agent-card').count(), 6);

    // 3. Hover tooltip on Device 0 (7 changes -> 5 items + "还有 2 项") & capture light/dark badge+hover screenshots.
    const badge0 = cardOf(page, 0).locator('.status-fault[data-fault-kind="security_baseline"]');
    await badge0.hover();
    const tip = page.locator('.status-fault-tip.is-multiline');
    await tip.waitFor({state: 'visible'});
    const tipLines0 = await tip.locator('.status-fault-tip-line').allTextContents();
    assert.equal(tipLines0.length, 6);
    assert.equal(tipLines0[0], '新增 SSH 密钥：root · ssh-ed25519 · SHA256:AbCdEf012…（ops-laptop）');
    assert.equal(tipLines0[1], '删除 SSH 密钥：deploy · ssh-rsa · SHA256:987654321…');
    assert.equal(tipLines0[2], '新增监听端口：tcp 8443（sing-box、nginx）');
    assert.equal(tipLines0[3], '新增监听端口：udp 51820');
    assert.equal(tipLines0[4], '新增 UID 0 用户：toor');
    assert.equal(tipLines0[5], '还有 2 项');
    await capture(page, 'light-card-badge-hover');

    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await badge0.hover();
    await tip.waitFor({state: 'visible'});
    await capture(page, 'dark-card-badge-hover');
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

    // Hover Device 1 (change_count=25, 20 changes -> 5 items + "还有 20 项").
    const badge1 = cardOf(page, 1).locator('.status-fault[data-fault-kind="security_baseline"]');
    await badge1.hover();
    await tip.waitFor({state: 'visible'});
    const tipLines1 = await tip.locator('.status-fault-tip-line').allTextContents();
    assert.equal(tipLines1.length, 6);
    assert.equal(tipLines1[5], '还有 20 项');
    await page.mouse.move(0, 0);

    // 4. List view: badges and quick filter work identically; capture light & dark list view screenshots.
    await page.locator('[data-view="list"]').click();
    await settle(page);
    await page.waitForFunction(() => document.querySelectorAll('.banner-row').length === 6);
    for (const idx of [0, 1]) {
      const b = rowOf(page, idx).locator('.status-fault[data-fault-kind="security_baseline"]');
      await b.waitFor({state: 'visible'});
      assert.equal(await b.getAttribute('data-tone'), 'danger');
    }
    for (const idx of [2, 3, 4, 5]) {
      assert.equal(await rowOf(page, idx).locator('.status-fault[data-fault-kind="security_baseline"]').count(), 0);
    }
    await capture(page, 'light-list-view');
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-list-view');
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

    // Switch back to cards for popover inspection.
    await page.locator('[data-view="cards"]').click();
    await settle(page);

    // 5. Click Device 0 badge -> fault popover: title, 7 changes, tones, fingerprint hover title, NO ignore button, note, 2 buttons.
    await badge0.click();
    const popover = page.locator('.status-fault-popover[data-fault-kind="security_baseline"]');
    await popover.waitFor({state: 'visible'});
    assert.equal(await popover.locator('.status-fault-popover-title').textContent(), '安全基线变化');
    assert.equal(await popover.locator('.sb-change-item').count(), 7);
    assert.equal(await popover.locator('.fault-ignore-btn').count(), 0);
    assert.equal(await popover.locator('.sb-popover-note').textContent(), NOTE_TEXT);
    assert.equal(await popover.locator('.sb-change-more').isHidden(), true);
    assert.equal(await popover.locator('.sb-fp').first().getAttribute('title'), FULL_FP_1);
    assert.equal(await popover.locator('.sb-change-verb[data-change="added"]').first().getAttribute('data-tone'), 'warning');
    assert.equal(await popover.locator('.sb-change-verb[data-change="modified"]').first().getAttribute('data-tone'), 'warning');
    assert.equal(await popover.locator('.sb-change-verb[data-change="removed"]').first().getAttribute('data-tone'), 'muted');
    assert.equal(await popover.locator('.sb-change-item').nth(5).textContent(), '新增 sudo 组成员：alice');
    assert.equal(await popover.locator('.sb-change-item').nth(6).textContent(), '修改 sudoers 文件：/etc/sudoers.d/foo');

    await capture(page, 'light-popover');
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-popover');
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

    // 6. Close Device 0 popover, then click Device 1 badge -> 20 items + "还有 5 项，见详情" + click "查看详情" opens Details -> System & scrolls to security baseline.
    await page.keyboard.press('Escape');
    await popover.waitFor({state: 'detached'});
    await badge1.click();
    await popover.waitFor({state: 'visible'});
    assert.equal(await popover.locator('.sb-change-item').count(), 20);
    assert.equal(await popover.locator('.sb-change-more').isVisible(), true);
    assert.equal(await popover.locator('.sb-change-more').textContent(), '还有 5 项，见详情');

    await popover.locator('.sb-detail-btn').click();
    const dialog = page.locator('#device-details');
    await dialog.waitFor({state: 'visible'});
    assert.equal(await page.locator('#details-tab-system').getAttribute('aria-selected'), 'true');
    const sbSection = dialog.locator('#system-security-baseline');
    await sbSection.waitFor({state: 'visible'});
    // Full 25 changes loaded in Details -> System.
    await page.waitForFunction(() => document.querySelectorAll('#system-security-baseline .sb-change-item').length === 25);
    // Scrolled into view inside .details-body.
    await page.waitForFunction(() => {
      const body = document.querySelector('#device-details .details-body');
      const sec = document.querySelector('#system-security-baseline');
      if (!body || !sec) return false;
      const br = body.getBoundingClientRect();
      const sr = sec.getBoundingClientRect();
      return sr.top < br.bottom && sr.bottom > br.top;
    });
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 7. Capture Detail -> System screenshots for all 5 statuses (+ unavailable error reason) & verify lazy inventory!
    async function openSystemDetail(idx) {
      await page.evaluate(id => deviceDetails.open(id, 'system', null, {scrollTo: '#system-security-baseline'}), ID(idx));
      await dialog.waitFor({state: 'visible'});
      await sbSection.waitFor({state: 'visible'});
      await page.evaluate(() => document.querySelector('#system-security-baseline')?.scrollIntoView({block: 'start'}));
      await settle(page);
    }

    // 7a. Device 0: changed (7 changes -> must NOT eagerly call GET /security-baseline!)
    const beforeDev0 = sc.baselineRequests.length;
    await openSystemDetail(0);
    assert.equal(await sbSection.locator('.sb-status-changed').textContent(), '有 7 项变化');
    assert.equal(await sbSection.locator('.sb-change-item').count(), 7);
    assert.equal(sc.baselineRequests.length, beforeDev0, 'changed with <=20 items must not eagerly fetch inventory');
    await capture(page, 'light-detail-changed', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-changed', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 7b. Device 2: ok + lazy inventory expansion (with empty sudoers_files group -> "无")
    const beforeOk = sc.baselineRequests.length;
    await openSystemDetail(2);
    const okText = await sbSection.locator('.sb-status-text').textContent();
    assert.match(okText, /^正常 · 基线建立于 .+ · 最后采集 .+$/);
    assert.equal(await sbSection.locator('.sb-change-list').count(), 0);
    assert.equal(await sbSection.locator('.sb-inventory').evaluate(el => el.open), false);
    assert.equal(sc.baselineRequests.length, beforeOk, 'inventory must not load before expand');
    await capture(page, 'light-detail-ok', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-ok', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

    // Expand "当前清单" -> lazy load once, verify all 5 groups!
    await sbSection.locator('.sb-inventory > summary').click();
    await sbSection.locator('.sb-inventory-groups').waitFor({state: 'visible'});
    assert.equal(sc.baselineRequests.length, beforeOk + 1);
    assert.equal(await sbSection.locator('[data-group="ssh_keys"] .sb-inventory-heading').textContent(), 'SSH 密钥（2）');
    assert.ok((await sbSection.locator('[data-group="ssh_keys"]').textContent()).includes(FULL_FP_1), 'inventory must show full SSH fingerprint');
    assert.equal(await sbSection.locator('[data-group="ports"] .sb-inventory-heading').textContent(), '监听端口（3）');
    assert.ok((await sbSection.locator('[data-group="ports"]').textContent()).includes('tcp 8443 · sing-box、nginx'));
    assert.equal(await sbSection.locator('[data-group="uid0"] .sb-inventory-heading').textContent(), 'UID 0 用户（1）');
    assert.equal(await sbSection.locator('[data-group="sudo_members"] .sb-inventory-heading').textContent(), 'sudo / wheel / admin 成员（4）');
    assert.ok((await sbSection.locator('[data-group="sudo_members"]').textContent()).includes('sudo：alice、carol'));
    assert.ok((await sbSection.locator('[data-group="sudo_members"]').textContent()).includes('wheel：bob'));
    assert.ok((await sbSection.locator('[data-group="sudo_members"]').textContent()).includes('admin：dave'));
    assert.equal(await sbSection.locator('[data-group="sudoers_files"] .sb-inventory-heading').textContent(), 'sudoers 文件（0）');
    assert.equal(await sbSection.locator('[data-group="sudoers_files"] .sb-inventory-empty').textContent(), '无');

    // Collapse & re-expand -> cached, no duplicate GET!
    await sbSection.locator('.sb-inventory > summary').click();
    await sbSection.locator('.sb-inventory > summary').click();
    await sbSection.locator('.sb-inventory-groups').waitFor({state: 'visible'});
    assert.equal(sc.baselineRequests.length, beforeOk + 1, 're-expanding must reuse cache');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // Also expand inventory on Device 0 (which has non-empty sudoers_files with 12-char SHA-256) and screenshot!
    await openSystemDetail(0);
    await sbSection.locator('.sb-inventory > summary').click();
    await sbSection.locator('.sb-inventory-groups').waitFor({state: 'visible'});
    assert.equal(await sbSection.locator('[data-group="sudoers_files"] .sb-inventory-heading').textContent(), 'sudoers 文件（2）');
    assert.ok((await sbSection.locator('[data-group="sudoers_files"]').textContent()).includes('/etc/sudoers · a1b2c3d4e5f6'));
    assert.equal(await sbSection.locator('[data-group="sudoers_files"] .sb-sha').first().getAttribute('title'), FULL_SHA_1);
    await page.evaluate(() => document.querySelector('#system-security-baseline .sb-inventory')?.scrollIntoView({block: 'start'}));
    await capture(page, 'light-detail-inventory-expanded', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-inventory-expanded', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 7c. Device 3: pending
    await openSystemDetail(3);
    assert.equal(await sbSection.locator('.sb-status-text').textContent(), '等待首次采集');
    await capture(page, 'light-detail-pending', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-pending', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 7d. Device 4: unavailable (disabled -> setup command + copy button)
    await openSystemDetail(4);
    assert.equal(await sbSection.locator('.sb-status-text').textContent(), '未开启（需要 root 采集）');
    assert.equal(await sbSection.locator('.sb-cmd-row code').textContent(), SETUP_CMD);
    await sbSection.locator('.sb-cmd-copy').click();
    await page.waitForFunction(() => document.querySelector('#system-security-baseline .sb-cmd-copy')?.textContent === '已复制');
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    assert.equal(copied, SETUP_CMD);
    await capture(page, 'light-detail-unavailable', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-unavailable', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');

    // 7e. Device 4 switched to unavailable with error reason -> "采集出错：{reason}"
    session.f.state.items[4].security_baseline = {
      status: 'unavailable',
      reason: 'invalid_export',
      baseline_at: null,
      snapshot_at: null,
      snapshot_digest: '',
      change_count: 0,
      changes: [],
    };
    await page.evaluate(() => dashboardData.reload());
    await settle(page);
    await page.waitForFunction(() => document.querySelector('#system-security-baseline .sb-status-error')?.textContent === '采集出错：导出文件损坏');
    assert.equal(await sbSection.locator('.sb-setup-row').count(), 0);
    await capture(page, 'light-detail-unavailable-error', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-unavailable-error', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 7f. Device 5: stale
    await openSystemDetail(5);
    assert.match(await sbSection.locator('.sb-status-text').textContent(), /^数据已过期 · 最后采集 .+$/);
    await capture(page, 'light-detail-stale', dialog);
    await page.evaluate(() => window.ProbeTheme.set('dark'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'dark');
    await capture(page, 'dark-detail-stale', dialog);
    await page.evaluate(() => window.ProbeTheme.set('light'));
    await page.waitForFunction(() => document.documentElement.dataset.theme === 'light');
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 8. "知道了" flow in Popover (Device 0): 500 error -> 409 snapshot_changed -> retry 204 immediate refresh!
    await badge0.click();
    await popover.waitFor({state: 'visible'});

    // 8a. 500 failure -> message + button restored.
    sc.setAckBehavior(() => ({status: 500, json: {error: {code: 'internal_error'}}}));
    await popover.locator('.sb-ack-btn').click();
    await page.waitForFunction(() => document.querySelector('.status-fault-popover .sb-ack-feedback')?.textContent === '操作失败，请稍后重试');
    assert.equal(await popover.locator('.sb-ack-btn').isDisabled(), false);

    // 8b. 409 snapshot_changed -> backend bumps snapshot_digest + adds new change -> UI refreshes & prompts!
    const digestA2 = sc.buildDigest('e');
    sc.setAckBehavior(({agentId, f}) => {
      const row = f.state.items.find(a => a.agent_id === agentId);
      const nextChanges = [...row.security_baseline.changes, {kind: 'uid0', change: 'added', item: 'backdoor'}];
      row.security_baseline = {
        ...row.security_baseline,
        snapshot_digest: digestA2,
        change_count: nextChanges.length,
        changes: nextChanges,
      };
      sc.fullChangesByAgent.set(agentId, nextChanges);
      sc.setAckBehavior(null); // next retry succeeds with default handler!
      return {status: 409, json: {error: {code: 'snapshot_changed', message: 'security baseline snapshot changed'}}};
    });
    await popover.locator('.sb-ack-btn').click();
    await page.waitForFunction(() => document.querySelector('.status-fault-popover .sb-ack-feedback')?.textContent === '状态刚有变化，已刷新，请再确认一次');
    assert.equal(await popover.locator('.sb-ack-btn').isDisabled(), false);
    assert.equal(await popover.locator('.sb-change-item').count(), 8);
    assert.equal(await popover.locator('.sb-change-item').last().textContent(), '新增 UID 0 用户：backdoor');

    // 8c. Retry click -> sends refreshed digestA2 -> 204 -> popover closes, badge gone, overview immediately 1!
    await popover.locator('.sb-ack-btn').click();
    await popover.waitFor({state: 'detached'});
    await settle(page);
    assert.equal(sc.ackRequests.at(-1).body.snapshot_digest, digestA2);
    assert.equal(await cardOf(page, 0).locator('.status-fault[data-fault-kind="security_baseline"]').count(), 0);
    assert.equal(await page.locator('#overview-health-stat').textContent(), '⚠ 1 台需要关注');

    // 9. "知道了" flow in Detail -> System (Device 1): 500 -> 409 -> retry 204 immediate refresh!
    await openSystemDetail(1);
    sc.setAckBehavior(() => ({status: 500, json: {error: {code: 'internal_error'}}}));
    await sbSection.locator('.sb-ack-btn').click();
    await page.waitForFunction(() => document.querySelector('#system-security-baseline .sb-ack-feedback')?.textContent === '操作失败，请稍后重试');
    assert.equal(await sbSection.locator('.sb-ack-btn').isDisabled(), false);

    const digestB2 = sc.buildDigest('d');
    sc.setAckBehavior(({agentId, f}) => {
      const row = f.state.items.find(a => a.agent_id === agentId);
      const nextChanges = [{kind: 'sudoers_file', change: 'added', item: {path: '/etc/sudoers.d/newrule', sha256: FULL_SHA_2}}];
      row.security_baseline = {
        ...row.security_baseline,
        snapshot_digest: digestB2,
        change_count: 1,
        changes: nextChanges,
      };
      sc.fullChangesByAgent.set(agentId, nextChanges);
      sc.setAckBehavior(null);
      return {status: 409, json: {error: {code: 'snapshot_changed'}}};
    });
    await sbSection.locator('.sb-ack-btn').click();
    await page.waitForFunction(() => document.querySelector('#system-security-baseline .sb-ack-feedback')?.textContent === '状态刚有变化，已刷新，请再确认一次');
    assert.equal(await sbSection.locator('.sb-status-changed').textContent(), '有 1 项变化');
    assert.equal(await sbSection.locator('.sb-ack-btn').isDisabled(), false);

    await sbSection.locator('.sb-ack-btn').click();
    await settle(page);
    assert.equal(sc.ackRequests.at(-1).body.snapshot_digest, digestB2);
    assert.match(await sbSection.locator('.sb-status-text').textContent(), /^正常 · 基线建立于 .+ · 最后采集 .+$/);
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});
    assert.equal(await cardOf(page, 1).locator('.status-fault[data-fault-kind="security_baseline"]').count(), 0);
    assert.equal(await page.locator('#overview-health-stat').textContent(), '✓ 全部正常');

    assert.deepEqual(session.errors, [], `unexpected page errors: ${session.errors.join('; ')}`);
  } finally {
    await session.close();
  }
});

test('browser: collection errors count toward attention and partial inventories stay visible', {timeout: 120000}, async () => {
  const sc = createScenario();
  let fixture;
  const session = await open(browser, {
    width: 1440, height: 960, n: 6, handle: sc.makeHandle(() => fixture),
  });
  fixture = session.f;
  sc.seed(fixture);
  const error = {collection_status: 'error', reason: 'passwd:read_failed'};
  Object.assign(fixture.state.items[0].security_baseline, error);
  Object.assign(fixture.state.items[2].security_baseline, error, {skipped_count: 1, truncated: true, truncated_count: 64});
  sc.currentByAgent.get(ID(2)).skipped = [{user: 'fixture', path: '/home/fixture/.ssh/authorized_keys2', reason: 'not_regular'}];
  const {page} = session;
  page.setDefaultTimeout(15000);
  try {
    await page.evaluate(() => dashboardData.reload());
    await settle(page);
    const amber = '.status-fault[data-fault-kind="security_baseline_error"]';
    const badge = cardOf(page, 2).locator(amber);
    await badge.waitFor();
    assert.equal(await badge.getAttribute('data-tone'), 'warning');
    await cardOf(page, 0).locator(amber).waitFor();
    await cardOf(page, 0).locator('.status-fault[data-fault-kind="security_baseline"]').waitFor();
    assert.equal(await page.locator('#overview-health-stat').textContent(), '⚠ 3 台需要关注');
    await page.locator('#overview-health').click();
    await settle(page);
    await badge.waitFor();
    assert.equal(await page.locator('.agent-card').count(), 3);
    const tip = page.locator('.status-fault-tip:visible');
    for (const theme of ['light', 'dark']) {
      await page.evaluate(theme => window.ProbeTheme.set(theme), theme);
      await badge.hover();
      await tip.getByText('采集出错：用户列表读取失败', {exact: true}).waitFor();
      await capture(page, `${theme}-collection-error-badge`);
      await page.mouse.move(0, 0);
    }
    await badge.click();
    await page.locator('.status-fault-popover[data-fault-kind="security_baseline_error"]').getByRole('button', {name: '查看详情'}).click();
    const details = page.locator('#system-security-baseline');
    await details.getByText('超过上限，只比对了前 64 项', {exact: true}).waitFor();
    await details.getByText('跳过了 1 个读不了的文件', {exact: true}).click();
    await details.getByText('fixture · /home/fixture/.ssh/authorized_keys2 · 不是普通文件', {exact: true}).waitFor();
    assert.equal(sc.baselineRequests.length, 1);
    for (const theme of ['light', 'dark']) {
      await page.evaluate(theme => window.ProbeTheme.set(theme), theme);
      await capture(page, `${theme}-collection-partial-detail`, details);
    }
    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});

test('browser: XSS payloads in username, comment, process name, path, and error reason never execute and render verbatim', {timeout: 120000}, async () => {
  const sc = createScenario();
  const payload = '<img src=x onerror="window.__sbXss=(window.__sbXss||0)+1">';
  let fixtureRef = null;
  const session = await open(browser, {
    width: 1280,
    height: 900,
    theme: 'light',
    n: 2,
    handle: ctx => sc.makeHandle(() => fixtureRef)(ctx),
  });
  fixtureRef = session.f;
  const now = sc.now;
  const xssChanges = [
    {kind: 'ssh_key', change: 'added', item: {user: payload, type: 'ssh-ed25519', fingerprint: 'SHA256:' + payload, comment: payload}},
    {kind: 'port', change: 'added', item: {protocol: 'tcp', port: 4444, processes: [payload]}},
    {kind: 'uid0', change: 'added', item: payload},
    {kind: 'sudo_member', change: 'added', item: {group: 'sudo', user: payload}},
    {kind: 'sudoers_file', change: 'modified', item: {path: '/etc/sudoers.d/' + payload, sha256: FULL_SHA_1}},
  ];
  const xssSnapshot = {
    ssh_keys: [{user: payload, type: 'ssh-ed25519', fingerprint: 'SHA256:' + payload, comment: payload}],
    ports: [{protocol: 'tcp', port: 4444, processes: [payload]}],
    uid0: [payload],
    sudo_members: [{group: 'sudo', user: payload}],
    sudoers_files: [{path: '/etc/sudoers.d/' + payload, sha256: FULL_SHA_1}],
  };

  Object.assign(session.f.state.items[0], {
    name: 'XSS-Changed-01',
    online: true,
    disabled_at: null,
    system_attention: {},
    security_baseline: {
      status: 'changed',
      baseline_at: now - 3600000,
      snapshot_at: now - 60000,
      snapshot_digest: '1'.repeat(64),
      change_count: xssChanges.length,
      changes: xssChanges,
    },
  });
  sc.fullChangesByAgent.set(ID(0), xssChanges);
  sc.currentByAgent.set(ID(0), xssSnapshot);

  Object.assign(session.f.state.items[1], {
    name: 'XSS-Error-02',
    online: true,
    disabled_at: null,
    system_attention: {},
    security_baseline: {
      status: 'unavailable',
      reason: payload,
      baseline_at: null,
      snapshot_at: null,
      snapshot_digest: '',
      change_count: 0,
      changes: [],
    },
  });

  const {page} = session;
  page.setDefaultTimeout(15000);
  try {
    await page.evaluate(() => dashboardData.reload());
    await settle(page);

    // 1. Hover tooltip
    const badge = cardOf(page, 0).locator('.status-fault[data-fault-kind="security_baseline"]');
    await badge.hover();
    const tip = page.locator('.status-fault-tip.is-multiline');
    await tip.waitFor({state: 'visible'});
    assert.equal(await tip.locator('img').count(), 0);
    assert.ok((await tip.textContent()).includes(payload));

    // 2. Popover
    await badge.click();
    const popover = page.locator('.status-fault-popover[data-fault-kind="security_baseline"]');
    await popover.waitFor({state: 'visible'});
    assert.equal(await popover.locator('img').count(), 0);
    const popItems = await popover.locator('.sb-change-item').allTextContents();
    for (const line of popItems) assert.ok(line.includes(payload), `missing verbatim XSS text in popover: ${line}`);

    // 3. Detail -> System + expanded inventory
    await popover.locator('.sb-detail-btn').click();
    const dialog = page.locator('#device-details');
    await dialog.waitFor({state: 'visible'});
    const sbSection = dialog.locator('#system-security-baseline');
    await sbSection.waitFor({state: 'visible'});
    await sbSection.locator('.sb-inventory > summary').click();
    await sbSection.locator('.sb-inventory-groups').waitFor({state: 'visible'});
    assert.equal(await sbSection.locator('img').count(), 0);
    const invText = await sbSection.locator('.sb-inventory-groups').textContent();
    assert.ok(invText.includes('/etc/sudoers.d/' + payload));
    assert.ok(invText.includes('SHA256:' + payload));
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});

    // 4. Detail -> System unavailable error reason
    await page.evaluate(id => deviceDetails.open(id, 'system', null, {scrollTo: '#system-security-baseline'}), ID(1));
    await dialog.waitFor({state: 'visible'});
    await sbSection.waitFor({state: 'visible'});
    assert.equal(await sbSection.locator('img').count(), 0);
    assert.equal(await sbSection.locator('.sb-status-error').textContent(), '采集出错（原因代码：' + payload + '）');

    assert.equal(await page.evaluate(() => window.__sbXss), undefined, 'XSS payload must never execute');
    assert.deepEqual(session.errors, [], `unexpected page errors: ${session.errors.join('; ')}`);
  } finally {
    await session.close();
  }
});
