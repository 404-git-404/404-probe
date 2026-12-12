'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {DialogShell} = require('../web/static/management.js');
const SystemChecks = require('../web/static/system-checks.js');
const BatchOperations = require('../web/static/batch-operations.js');

const NOW = Date.now();
const MIN = 60 * 1000;
const HOUR = 60 * MIN;

test('v1.8.2 GM-S1 unit: m:ss format, cooldown-skip filtering, and doubleConfirm export', () => {
  assert.equal(typeof DialogShell.doubleConfirm, 'function');

  assert.equal(SystemChecks.formatRemainingMinSec(1000), '0:01');
  assert.equal(SystemChecks.formatRemainingMinSec(59000), '0:59');
  assert.equal(SystemChecks.formatRemainingMinSec(60000), '1:00');
  assert.equal(SystemChecks.formatRemainingMinSec(9 * MIN + 5000), '9:05');
  assert.equal(SystemChecks.formatRemainingMinSec(10 * MIN), '10:00');
  assert.equal(BatchOperations.formatRemainingMinSec(9 * MIN + 5000), '9:05');

  assert.equal(SystemChecks.isCooldownSkippedEntry({state: 'skipped', error_code: 'rate_limited'}), true);
  assert.equal(SystemChecks.isCooldownSkippedEntry({state: 'skipped', error_code: 'system_update_cooldown'}), true);
  assert.equal(SystemChecks.isCooldownSkippedEntry({state: 'skipped', error_code: 'disk_fault'}), false);
  assert.equal(SystemChecks.isCooldownSkippedEntry({state: 'succeeded', error_code: null}), false);

  assert.equal(
    BatchOperations.resolveVisibleLast({last: {state: 'skipped', error_code: 'rate_limited'}}),
    null
  );
  assert.deepEqual(
    BatchOperations.resolveVisibleLast({
      last: {state: 'skipped', error_code: 'rate_limited'},
      history: [
        {state: 'skipped', error_code: 'rate_limited'},
        {state: 'skipped', error_code: 'system_update_cooldown'},
        {state: 'succeeded', upgraded_count: 4},
      ],
    }),
    {state: 'succeeded', upgraded_count: 4}
  );
  assert.deepEqual(
    BatchOperations.resolveVisibleLast({last: {state: 'skipped', error_code: 'disk_fault'}}),
    {state: 'skipped', error_code: 'disk_fault'}
  );

  SystemChecks.recordSystemUpdateCooldown('agent-x', 1000);
  SystemChecks.recordSystemUpdateCooldown('agent-x', 500);
  assert.equal(SystemChecks.getSystemUpdateCooldown('agent-x'), 1000);
  SystemChecks.recordSystemUpdateCooldown('agent-x', 2000);
  assert.equal(SystemChecks.getSystemUpdateCooldown('agent-x'), 2000);
});

test('v1.8.2 GM-S1 browser: [hidden], system updates, cooldown, doubleConfirm, outbound picker', {timeout: 180000}, async t => {
  const detailsMap = new Map();
  const deleteCalls = [];
  const revokeCalls = [];
  const rebootCalls = [];
  let holdDeleteResolve = null;
  let holdRebootResolve = null;

  const healthyDisk = {
    status: 'ok',
    checked_at: NOW - 30000,
    probe_ms: 12,
    read_back_verified: true,
    read_only_super: false,
  };
  const baseSystemChecks = (rebootRequired = false) => ({
    debian_major: 13,
    virtualization: 'kvm',
    reboot_status: 'ok',
    reboot_required: rebootRequired,
    reboot_packages: rebootRequired ? ['linux-image-amd64'] : [],
    packages: {status: 'ok', upgradable: 0, security: 0},
    service_status: 'ok',
    services: [],
    failed_units: [],
  });

  // 8 devices covering every case:
  // 0: os_read_failed=false, upgradable=3, allowed=true, reboot_required=false, last=rate_limited + history=[rate_limited, system_update_cooldown, succeeded(5)]
  // 1: os_read_failed=true, upgradable=0, allowed=true, reboot_required=true, reboot_available=true, last=succeeded(reboot_required=false)
  // 2: upgradable=0, allowed=true, reboot_required=false, reboot_available=false, last=succeeded(reboot_required=true) -> stale last.reboot_required must NOT show badge
  // 3: upgradable=2, allowed=false, capability='available' -> 未允许 / 去管理
  // 4: upgradable=null (not checked yet), allowed=true, capability='available' -> 安装
  // 5: capability='needs_setup', allowed=false -> no button in list / setup cmd in detail
  // 6: upgradable=2, allowed=true, next_allowed_at = NOW + 2500 (short cooldown -> expires to '安装')
  // 7: upgradable=0, allowed=true, reboot_required=true, reboot_available=true, next_allowed_at = NOW + 2500 (short cooldown -> expires to '重启'), history=[rate_limited only]
  const longSelectors = Array.from({length: 18}, (_, i) => ({
    name: `Group-${String(i + 1).padStart(2, '0')}`,
    current: 'Node-A',
    choices: ['Node-A', 'Node-B', 'Node-C'],
  }));
  const shortSelectors = [
    {name: 'Proxy', current: 'HK-01', choices: ['HK-01', 'JP-01']},
  ];

  const suListSpecs = [
    {
      idx: 0,
      name: '00-Install-Filter',
      osReadFailed: false,
      deleteMode: 'remote_uninstall',
      selectors: longSelectors,
      su: {
        capability: 'available', allowed: true, upgradable: 3, security: 1, running: false,
        packages: ['curl', 'openssl', 'tzdata'], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: null,
        reboot_required: false, reboot_available: false, reboot: null,
        last: {operation_id: 'op-skip-1', state: 'skipped', error_code: 'rate_limited', finished_at: NOW - 2 * MIN, upgraded_count: 0, reboot_required: false},
        history: [
          {operation_id: 'op-skip-1', state: 'skipped', error_code: 'rate_limited', requested_at: NOW - 2 * MIN, finished_at: NOW - 2 * MIN, upgraded_count: 0, reboot_required: false},
          {operation_id: 'op-skip-2', state: 'skipped', error_code: 'system_update_cooldown', requested_at: NOW - 5 * MIN, finished_at: NOW - 5 * MIN, upgraded_count: 0, reboot_required: false},
          {operation_id: 'op-real-1', state: 'succeeded', requested_at: NOW - HOUR, finished_at: NOW - HOUR + 10000, upgraded_count: 5, reboot_required: true, log_tail: 'real log tail'},
        ],
      },
    },
    {
      idx: 1,
      name: '01-Reboot-Only',
      osReadFailed: true,
      deleteMode: 'panel_only',
      selectors: shortSelectors,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        packages: [], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: null,
        reboot_required: true, reboot_available: true, reboot: null,
        last: {operation_id: 'op-1', state: 'succeeded', error_code: null, finished_at: NOW - 20 * MIN, upgraded_count: 2, reboot_required: false},
        history: [
          {operation_id: 'op-1', state: 'succeeded', error_code: null, requested_at: NOW - 21 * MIN, finished_at: NOW - 20 * MIN, upgraded_count: 2, reboot_required: false},
        ],
      },
    },
    {
      idx: 2,
      name: '02-No-Button-Stale-Last',
      osReadFailed: false,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        packages: [], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: null,
        reboot_required: false, reboot_available: false, reboot: null,
        last: {operation_id: 'op-2', state: 'succeeded', error_code: null, finished_at: NOW - HOUR, upgraded_count: 1, reboot_required: true},
        history: [
          {operation_id: 'op-2', state: 'succeeded', error_code: null, requested_at: NOW - HOUR - 10000, finished_at: NOW - HOUR, upgraded_count: 1, reboot_required: true},
        ],
      },
    },
    {
      idx: 3,
      name: '03-Not-Allowed',
      osReadFailed: false,
      su: {
        capability: 'available', allowed: false, upgradable: 2, security: 0, running: false,
        packages: ['vim', 'git'], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: null,
        reboot_required: false, reboot_available: false, reboot: null,
        last: null, history: [],
      },
    },
    {
      idx: 4,
      name: '04-Unchecked-Null',
      osReadFailed: false,
      su: {
        capability: 'available', allowed: true, upgradable: null, security: null, running: false,
        packages: [], packages_truncated: false,
        lists_updated_at: null, next_allowed_at: null,
        reboot_required: false, reboot_available: false, reboot: null,
        last: null, history: [],
      },
    },
    {
      idx: 5,
      name: '05-Needs-Setup',
      osReadFailed: false,
      su: {
        capability: 'needs_setup', allowed: false, upgradable: null, security: null, running: false,
        packages: [], packages_truncated: false,
        lists_updated_at: null, next_allowed_at: null,
        reboot_required: false, reboot_available: false, reboot: null,
        last: null, history: [],
      },
    },
    {
      idx: 6,
      name: '06-Cooldown-Install',
      osReadFailed: false,
      su: {
        capability: 'available', allowed: true, upgradable: 2, security: 1, running: false,
        packages: ['curl', 'git'], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: Date.now() + 3000,
        reboot_required: false, reboot_available: false, reboot: null,
        last: null, history: [],
      },
    },
    {
      idx: 7,
      name: '07-Cooldown-Reboot-OnlySkip',
      osReadFailed: false,
      su: {
        capability: 'available', allowed: true, upgradable: 0, security: 0, running: false,
        packages: [], packages_truncated: false,
        lists_updated_at: NOW - HOUR, next_allowed_at: Date.now() + 3000,
        reboot_required: true, reboot_available: true, reboot: null,
        last: {operation_id: 'op-skip-only', state: 'skipped', error_code: 'rate_limited', finished_at: NOW - MIN, upgraded_count: 0, reboot_required: false},
        history: [
          {operation_id: 'op-skip-only', state: 'skipped', error_code: 'rate_limited', requested_at: NOW - MIN, finished_at: NOW - MIN, upgraded_count: 0, reboot_required: false},
        ],
      },
    },
  ];

  const fixture = await start({
    n: 8,
    handle({req, res, url, body, json}) {
      const method = req.method;
      if (method === 'GET' && url.pathname === '/api/v1/web/system-updates') {
        const list = suListSpecs.map(sp => ({
          agent_id: ID(sp.idx),
          name: sp.name,
          server_local: false,
          online: true,
          paused: false,
          capability: sp.su.capability,
          allowed: sp.su.allowed,
          upgradable: sp.su.upgradable,
          security: sp.su.security,
          running: sp.su.running,
          packages: sp.su.packages,
          packages_truncated: sp.su.packages_truncated,
          lists_updated_at: sp.su.lists_updated_at,
          next_allowed_at: sp.su.next_allowed_at,
          reboot_required: sp.su.reboot_required,
          reboot_available: sp.su.reboot_available,
          reboot: sp.su.reboot,
          last: sp.su.last,
        }));
        json(list);
        return true;
      }
      if (method === 'GET' && url.pathname === '/api/v1/web/system-updates/batch') {
        json({state: 'idle', items: []});
        return true;
      }
      if (method === 'GET' && url.pathname === '/api/v1/web/upgrade-all') {
        json({state: 'idle', items: []});
        return true;
      }
      if (method === 'GET' && url.pathname === '/api/v1/web/deletions') {
        json({items: []});
        return true;
      }
      const detailMatch = url.pathname.match(/^\/api\/v1\/web\/agents\/([^/]+)$/);
      if (method === 'GET' && detailMatch) {
        const d = detailsMap.get(decodeURIComponent(detailMatch[1]));
        if (d) {
          json(d);
          return true;
        }
      }
      const deleteMatch = url.pathname.match(/^\/api\/v1\/web\/agents\/([^/]+)\/delete$/);
      if (method === 'POST' && deleteMatch) {
        const id = decodeURIComponent(deleteMatch[1]);
        const parsed = typeof body === 'string' ? JSON.parse(body) : (body || {});
        deleteCalls.push({id, body: parsed});
        const finish = () => json({operation_id: 'del-1', agent_id: id, state: 'pending'}, 202);
        if (holdDeleteResolve === 'hold') {
          holdDeleteResolve = finish;
        } else {
          finish();
        }
        return true;
      }
      const revokeMatch = url.pathname.match(/^\/api\/v1\/web\/agents\/([^/]+)\/revoke$/);
      if (method === 'POST' && revokeMatch) {
        const id = decodeURIComponent(revokeMatch[1]);
        revokeCalls.push({id});
        json({agent: {agent_id: id, revoked: true}});
        return true;
      }
      const rebootMatch = url.pathname.match(/^\/api\/v1\/web\/agents\/([^/]+)\/reboot$/);
      if (method === 'POST' && rebootMatch) {
        const id = decodeURIComponent(rebootMatch[1]);
        rebootCalls.push({id});
        const finish = () => json({operation_id: 'reb-1'}, 202);
        if (holdRebootResolve === 'hold') {
          holdRebootResolve = finish;
        } else {
          finish();
        }
        return true;
      }
      return false;
    },
  });
  t.after(() => fixture.close());

  const {state} = fixture;
  for (const sp of suListSpecs) {
    const item = state.items[sp.idx];
    item.name = sp.name;
    item.search_fields = [sp.name];
    item.online = true;
    item.disabled_at = null;
    item.revoked = false;
    item.version = 'v1.8.2';
    item.delete_mode = sp.deleteMode || 'panel_only';
    item.state.os = 'debian 13.8';
    item.state.host_health = {os_read_failed: Boolean(sp.osReadFailed), disk: {...healthyDisk}};
    item.system_update = {...sp.su};
    if (sp.selectors) {
      item.outbounds = {configured: true, selectors: sp.selectors};
    }
    detailsMap.set(ID(sp.idx), {
      ...item,
      debian_stable_major: 13,
      system_checks: baseSystemChecks(sp.su.reboot_required),
      system_update: {...sp.su},
      security_baseline: {status: 'ok'},
    });
  }

  const browser = await launch();
  t.after(() => browser.close());
  const context = await browser.newContext({viewport: {width: 1280, height: 760}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => {
    const u = new URL(route.request().url());
    if (u.origin !== fixture.base) return route.abort();
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', e => errors.push(String(e)));
  await page.goto(fixture.base);
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready());
  await page.waitForFunction(() => document.querySelectorAll('.agent-card').length === 8);

  // =========================================================================
  // 1. Item 1: Global [hidden] fixes `.disk-os-failed` in #device-details
  // =========================================================================
  {
    // os_read_failed = false -> computed display MUST be 'none'
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .detail-toggle`).click();
    const details = page.locator('#device-details[open]');
    await details.waitFor();
    const falseDisplay = await details.locator('#details-pane-overview .disk-os-failed').evaluate(el => ({
      hidden: el.hidden,
      display: getComputedStyle(el).display,
      width: el.getBoundingClientRect().width,
    }));
    assert.equal(falseDisplay.hidden, true);
    assert.equal(falseDisplay.display, 'none', 'os_read_failed=false label must have computed display:none');
    assert.equal(falseDisplay.width, 0);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});

    // os_read_failed = true -> visible with expected text
    await page.locator(`.agent-card[data-agent-id="${ID(1)}"] .detail-toggle`).click();
    await details.waitFor();
    const trueDisplay = await details.locator('#details-pane-overview .disk-os-failed').evaluate(el => ({
      hidden: el.hidden,
      display: getComputedStyle(el).display,
      width: el.getBoundingClientRect().width,
      text: el.textContent,
    }));
    assert.equal(trueDisplay.hidden, false);
    assert.notEqual(trueDisplay.display, 'none', 'os_read_failed=true label must be visible');
    assert.ok(trueDisplay.width > 0);
    assert.equal(trueDisplay.text, '读取失败，显示上次的值');
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
  }

  // =========================================================================
  // 2. Item 8: Outbound selector dialog pinned footer (long & short content)
  // =========================================================================
  {
    // Long list (18 selectors): footer pinned in viewport, only .selector-body scrolls
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`).click();
    const picker = page.locator('#selector-popover[open]');
    await picker.waitFor();
    const longGeom = await picker.evaluate(dlg => {
      const body = dlg.querySelector('.selector-body');
      const actions = dlg.querySelector('.selector-actions');
      const canvasLink = actions.querySelector('.selector-canvas-link');
      const dlgRect = dlg.getBoundingClientRect();
      const actRect = actions.getBoundingClientRect();
      const linkRect = canvasLink.getBoundingClientRect();
      const beforeTop = actRect.top;
      body.scrollTop = 300;
      const afterTop = actions.getBoundingClientRect().top;
      return {
        viewportH: window.innerHeight,
        dlgBottom: dlgRect.bottom,
        actTop: actRect.top,
        actBottom: actRect.bottom,
        linkVisible: linkRect.height > 0 && linkRect.bottom <= window.innerHeight + 1,
        bodyScrollable: body.scrollHeight > body.clientHeight,
        bodyScrolled: body.scrollTop > 0,
        pinnedAcrossScroll: Math.abs(afterTop - beforeTop) <= 1,
        dlgScrollable: dlg.scrollHeight > dlg.clientHeight + 2,
      };
    });
    assert.equal(longGeom.bodyScrollable, true, 'Middle selector list must be scrollable when long');
    assert.equal(longGeom.bodyScrolled, true, 'Middle selector list must actually scroll');
    assert.equal(longGeom.dlgScrollable, false, 'Outer dialog must not scroll when middle list scrolls');
    assert.equal(longGeom.linkVisible, true, 'Open-in-canvas footer link must be visible inside viewport');
    assert.ok(longGeom.actBottom <= longGeom.viewportH + 1, 'Footer must stay inside viewport');
    assert.ok(longGeom.actBottom <= longGeom.dlgBottom + 1, 'Footer must stay inside dialog bounds');
    assert.equal(longGeom.pinnedAcrossScroll, true, 'Footer position must stay fixed while list scrolls');
    await picker.locator('[data-selector-kind="close"]').click();
    await picker.waitFor({state: 'hidden'});

    // Short list (1 selector): footer sits right below content, no large empty gap
    await page.locator(`.agent-card[data-agent-id="${ID(1)}"] .selector-trigger`).click();
    await picker.waitFor();
    const shortGeom = await picker.evaluate(dlg => {
      const body = dlg.querySelector('.selector-body');
      const actions = dlg.querySelector('.selector-actions');
      const dlgRect = dlg.getBoundingClientRect();
      const bodyRect = body.getBoundingClientRect();
      const actRect = actions.getBoundingClientRect();
      return {
        dlgHeight: dlgRect.height,
        gap: actRect.top - bodyRect.bottom,
        bodyScrollable: body.scrollHeight > body.clientHeight + 2,
      };
    });
    assert.equal(shortGeom.bodyScrollable, false, 'Short list should not overflow');
    assert.ok(shortGeom.gap >= -1 && shortGeom.gap <= 2, `Footer should touch body with no extra whitespace, got gap=${shortGeom.gap}`);
    assert.ok(shortGeom.dlgHeight < 360, `Short dialog should stay compact, got height=${shortGeom.dlgHeight}`);
    await picker.locator('[data-selector-kind="close"]').click();
    await picker.waitFor({state: 'hidden'});
  }

  // =========================================================================
  // 3. Item 4: Settings -> System Updates list page & Details -> System
  // =========================================================================
  {
    // Refresh short cooldown timestamps right before opening the list
    const shortUntil = Date.now() + 2600;
    suListSpecs[6].su.next_allowed_at = shortUntil;
    suListSpecs[7].su.next_allowed_at = shortUntil;
    detailsMap.get(ID(6)).system_update.next_allowed_at = shortUntil;
    detailsMap.get(ID(7)).system_update.next_allowed_at = shortUntil;

    const settingsSummary = page.locator('#dashboard-settings > summary');
    const suNav = page.locator('[data-settings="system-updates"]');
    if (!(await suNav.isVisible())) await settingsSummary.click();
    await suNav.click();
    const suSection = page.locator('#system-updates:not([hidden])');
    await suSection.locator('.su-table tbody tr').first().waitFor();

    const row = i => suSection.locator(`tr[data-agent-id="${ID(i)}"]`);

    // 3a. Action column 4+ cases
    assert.equal(await row(0).locator('.su-col-actions button').textContent(), '安装');
    assert.equal(await row(1).locator('.su-col-actions button').textContent(), '重启');
    assert.equal(await row(2).locator('.su-col-actions button').count(), 0, 'No action button when upgradable=0 & reboot_available=false');
    assert.equal(await row(3).locator('.su-col-actions button').textContent(), '去管理');
    assert.equal(await row(4).locator('.su-col-actions button').textContent(), '安装', 'upgradable=null must show 安装');
    assert.equal(await row(5).locator('.su-col-actions button').count(), 0, 'needs_setup shows no button');

    // 3b. "需要重启" pill ONLY follows system_update.reboot_required (in status col, NEVER in last col)
    assert.equal(await row(0).locator('.su-col-status .system-pill', {hasText: '需要重启'}).count(), 0);
    assert.equal(await row(0).locator('.su-col-last .system-pill', {hasText: '需要重启'}).count(), 0);
    assert.equal(await row(1).locator('.su-col-status .system-pill', {hasText: '需要重启'}).count(), 1, 'reboot_required=true must show in status col');
    assert.equal(await row(1).locator('.su-col-last .system-pill', {hasText: '需要重启'}).count(), 0, 'reboot_required must NOT appear in last-result col');
    assert.equal(await row(2).locator('.su-col-status .system-pill', {hasText: '需要重启'}).count(), 0, 'stale last.reboot_required=true must NOT show badge when reboot_required=false');
    assert.equal(await row(2).locator('.su-col-last .system-pill', {hasText: '需要重启'}).count(), 0);

    // 3c. rate_limited skipped entry must NOT show "已跳过（距上次执行不足 10 分钟）"
    assert.doesNotMatch(await row(0).locator('.su-col-last').textContent(), /不足 10 分钟|已跳过/);
    assert.equal(await row(0).locator('.su-col-last').textContent(), '—');
    assert.doesNotMatch(await row(7).locator('.su-col-last').textContent(), /不足 10 分钟|已跳过/);

    // 3d. Cooldown buttons (both Install on row 6 and Reboot on row 7): disabled, m:ss, constant width, restore at 0
    const cdInstall = row(6).locator('.su-col-actions button');
    const cdReboot = row(7).locator('.su-col-actions button');
    assert.equal(await cdInstall.isDisabled(), true);
    assert.equal(await cdReboot.isDisabled(), true);
    const cdInstallText = (await cdInstall.textContent()).trim();
    const cdRebootText = (await cdReboot.textContent()).trim();
    assert.match(cdInstallText, /^\d+:\d{2}$/, `Expected m:ss on install cooldown button, got "${cdInstallText}"`);
    assert.match(cdRebootText, /^\d+:\d{2}$/, `Expected m:ss on reboot cooldown button, got "${cdRebootText}"`);
    const cdInstallWidthDuring = (await cdInstall.boundingBox()).width;
    const cdRebootWidthDuring = (await cdReboot.boundingBox()).width;

    // Wait for both cooldowns to expire -> text restores to 安装 / 重启 and width stays unchanged
    await page.waitForFunction(
      ([id6, id7]) => {
        const b6 = document.querySelector(`#system-updates tr[data-agent-id="${id6}"] .su-col-actions button`);
        const b7 = document.querySelector(`#system-updates tr[data-agent-id="${id7}"] .su-col-actions button`);
        return b6 && !b6.disabled && b6.textContent === '安装' && b7 && !b7.disabled && b7.textContent === '重启';
      },
      [ID(6), ID(7)],
      {timeout: 6000}
    );
    const cdInstallWidthAfter = (await cdInstall.boundingBox()).width;
    const cdRebootWidthAfter = (await cdReboot.boundingBox()).width;
    assert.ok(Math.abs(cdInstallWidthDuring - cdInstallWidthAfter) <= 1, `Install button width changed: ${cdInstallWidthDuring} -> ${cdInstallWidthAfter}`);
    assert.ok(Math.abs(cdRebootWidthDuring - cdRebootWidthAfter) <= 1, `Reboot button width changed: ${cdRebootWidthDuring} -> ${cdRebootWidthAfter}`);

    // 3e. Clicking device name link opens Details directly on System tab
    await row(0).locator('.su-device-link').click();
    const details = page.locator('#device-details[open]');
    await details.waitFor();
    assert.equal(await details.locator('#details-tab-system').getAttribute('aria-selected'), 'true', 'Clicking list device name must open System tab');
    const suBox = details.locator('#details-pane-system [data-section="system-update"]');
    await suBox.waitFor();

    // Verify Details -> System for Device 0:
    // - Action row has '安装' button, NO '需要重启' pill (su.reboot_required=false even though real history entry had reboot_required=true)
    assert.equal(await suBox.locator('.su-action-fact .su-install-btn').textContent(), '安装');
    assert.equal(await suBox.locator('.su-action-fact .system-pill', {hasText: '需要重启'}).count(), 0);
    // - Last result skips rate_limited & system_update_cooldown and shows the previous real succeeded(5) entry WITHOUT '需要重启' pill
    const lastResultText = await suBox.locator('.su-last-result').textContent();
    assert.match(lastResultText, /上次结果：成功（升级 5 个）/);
    assert.doesNotMatch(lastResultText, /需要重启|不足 10 分钟|已跳过/);
    // - History skips both rate_limited & system_update_cooldown entries -> only 1 real record
    assert.equal(await suBox.locator('.su-history-details summary').textContent(), '最近 1 次更新记录');
    assert.equal(await suBox.locator('.su-history-item').count(), 1);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});

    // Verify Details -> System for Device 1 (upgradable=0, reboot_required=true, reboot_available=true):
    await row(1).locator('.su-device-link').click();
    await details.waitFor();
    await suBox.waitFor();
    assert.equal(await suBox.locator('.su-action-fact .system-pill', {hasText: '需要重启'}).count(), 1, '需要重启 pill must appear in action row');
    assert.equal(await suBox.locator('.su-action-fact .su-reboot-btn').textContent(), '重启');
    assert.equal(await suBox.locator('.su-install-btn').count(), 0);
    assert.equal(await suBox.locator('.su-last-result .system-pill', {hasText: '需要重启'}).count(), 0);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});

    // Verify Details -> System for Device 2 (upgradable=0, reboot_required=false, reboot_available=false): no button, no 需要重启
    await row(2).locator('.su-device-link').click();
    await details.waitFor();
    await suBox.waitFor();
    assert.equal(await suBox.locator('.su-install-btn').count(), 0);
    assert.equal(await suBox.locator('.su-reboot-btn').count(), 0);
    assert.equal(await suBox.locator('.system-pill', {hasText: '需要重启'}).count(), 0);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});

    // Verify Details -> System for Device 7 (history has ONLY rate_limited -> no last result, no history; plus local cooldown via SystemChecks)
    const detailCooldownUntil = Date.now() + 3000;
    await page.evaluate(([id, until]) => {
      SystemChecks.recordSystemUpdateCooldown(id, until);
    }, [ID(7), detailCooldownUntil]);
    const detailResp7 = page.waitForResponse(r => r.url().endsWith(`/api/v1/web/agents/${ID(7)}`) && r.status() === 200);
    await row(7).locator('.su-device-link').click();
    await detailResp7;
    await details.waitFor();
    await suBox.waitFor();
    assert.equal(await suBox.locator('.su-last-result').count(), 0, 'Only rate_limited entry must hide last result completely');
    assert.equal(await suBox.locator('.su-history-details').count(), 0, 'Only rate_limited entry must hide history completely');
    const detailRebootBtn = suBox.locator('.su-reboot-btn');
    await detailRebootBtn.waitFor({state: 'visible'});
    assert.equal(await detailRebootBtn.isDisabled(), true);
    assert.match((await detailRebootBtn.textContent()).trim(), /^\d+:\d{2}$/);
    const detailW1 = await detailRebootBtn.evaluate(el => el.getBoundingClientRect().width);
    await page.waitForFunction(() => {
      const b = document.querySelector('#details-pane-system .su-reboot-btn');
      return b && !b.disabled && b.textContent === '重启';
    }, null, {timeout: 6000});
    const detailW2 = await detailRebootBtn.evaluate(el => el.getBoundingClientRect().width);
    assert.ok(Math.abs(detailW1 - detailW2) <= 1, `Detail reboot cooldown width changed: ${detailW1} -> ${detailW2}`);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});

    // 3f. Clicking '重启' on list page opens #reboot-agent-dialog (Item 4 + Item 6 integration!)
    await row(1).locator('.su-col-actions button.su-row-reboot').click();
    const rebootDlg = page.locator('#reboot-agent-dialog[open]');
    await rebootDlg.waitFor();

    // =========================================================================
    // 4. Item 6: Double-click confirm (no name input, 1st click arms, 5s reset,
    //    close reset, 2nd click executes, in-flight disables & blocks 3rd click)
    // =========================================================================
    assert.equal(await page.locator('#reboot-agent-input').count(), 0, 'reboot name input must be removed');
    assert.equal(await page.locator('#reboot-agent-prompt').count(), 0, 'reboot name prompt must be removed');
    assert.equal(await page.locator('#remove-agent-input').count(), 0, 'remove name input must be removed');
    assert.equal(await page.locator('#remove-agent-prompt').count(), 0, 'remove name prompt must be removed');

    const rebootConfirm = rebootDlg.locator('#reboot-agent-confirm');
    assert.equal(await rebootConfirm.isDisabled(), false);
    assert.equal(await rebootConfirm.textContent(), '重启');
    const rebootBgBefore = await rebootConfirm.evaluate(el => getComputedStyle(el).backgroundColor);
    const rebootWBefore = (await rebootConfirm.boundingBox()).width;

    // 1st click arms without sending request
    await rebootConfirm.click();
    assert.equal(rebootCalls.length, 0, '1st click must not execute');
    assert.equal(await rebootConfirm.textContent(), '再点一次确认');
    const rebootArmedInfo = await rebootConfirm.evaluate(el => {
      const probe = document.createElement('span');
      probe.style.backgroundColor = getComputedStyle(document.documentElement).getPropertyValue('--color-danger').trim();
      document.body.append(probe);
      const dangerBg = getComputedStyle(probe).backgroundColor;
      probe.remove();
      return {
        bg: getComputedStyle(el).backgroundColor,
        dangerBg,
        width: el.getBoundingClientRect().width,
        armed: el.dataset.confirmArmed,
      };
    });
    assert.equal(rebootArmedInfo.armed, 'true');
    assert.equal(rebootArmedInfo.bg, rebootArmedInfo.dangerBg, 'Armed button must be solid --color-danger');
    assert.notEqual(rebootArmedInfo.bg, rebootBgBefore);
    assert.ok(Math.abs(rebootArmedInfo.width - rebootWBefore) <= 1, `Armed button width changed: ${rebootWBefore} -> ${rebootArmedInfo.width}`);

    // Close dialog resets armed state immediately
    await rebootDlg.locator('#reboot-agent-cancel').click();
    await rebootDlg.waitFor({state: 'hidden'});
    await row(1).locator('.su-col-actions button.su-row-reboot').click();
    await rebootDlg.waitFor();
    assert.equal(await rebootConfirm.textContent(), '重启', 'Reopened dialog must be reset to original label');
    assert.equal(await rebootConfirm.getAttribute('data-confirm-armed'), 'false');

    // 5-second timeout auto-resets without executing
    await rebootConfirm.click();
    assert.equal(await rebootConfirm.textContent(), '再点一次确认');
    await page.waitForFunction(() => {
      const b = document.querySelector('#reboot-agent-confirm');
      return b && b.textContent === '重启' && b.dataset.confirmArmed === 'false';
    }, null, {timeout: 7000});
    assert.equal(rebootCalls.length, 0, 'Timed-out armed button must not execute');

    // Two clicks within 5s execute once; in-flight disables button and blocks 3rd click
    holdRebootResolve = 'hold';
    await rebootConfirm.click();
    assert.equal(await rebootConfirm.textContent(), '再点一次确认');
    await rebootConfirm.click();
    await page.waitForFunction(() => document.querySelector('#reboot-agent-confirm')?.disabled === true);
    assert.equal(rebootCalls.length, 1);
    // Attempt 3rd click (force + programmatic) while in flight -> must NOT fire 2nd request
    await rebootConfirm.evaluate(el => el.click());
    assert.equal(rebootCalls.length, 1, 'In-flight 3rd click must not send duplicate request');
    holdRebootResolve();
    holdRebootResolve = null;
    await rebootDlg.waitFor({state: 'hidden'});

    // Permanent delete dialog (Item 6): sends agent name automatically without input box, blocks triple-click
    await page.evaluate(id => openRemoveAgentDialog(agents.get(id), true), ID(0));
    const rmDlg = page.locator('#remove-agent-dialog[open]');
    await rmDlg.waitFor();
    const rmConfirm = rmDlg.locator('#remove-agent-confirm');
    assert.equal(await rmConfirm.textContent(), '卸载并删除');
    assert.equal(await rmConfirm.isDisabled(), false);
    const rmWBefore = (await rmConfirm.boundingBox()).width;
    holdDeleteResolve = 'hold';
    await rmConfirm.click();
    assert.equal(deleteCalls.length, 0);
    assert.equal(await rmConfirm.textContent(), '再点一次确认');
    assert.ok(Math.abs((await rmConfirm.boundingBox()).width - rmWBefore) <= 1);
    await rmConfirm.click();
    await page.waitForFunction(() => document.querySelector('#remove-agent-confirm')?.disabled === true);
    assert.equal(deleteCalls.length, 1);
    assert.deepEqual(deleteCalls[0], {id: ID(0), body: {name: '00-Install-Filter', delete_mode: 'remote_uninstall'}});
    await rmConfirm.evaluate(el => el.click());
    assert.equal(deleteCalls.length, 1);
    holdDeleteResolve();
    holdDeleteResolve = null;
    await rmDlg.waitFor({state: 'hidden'});

    // DialogShell.confirm({ danger: true }) also uses double-click confirmation
    const confirmPromise = page.evaluate(() => DialogShell.confirm({
      title: '删除测试',
      message: '确认删除这条测试项？',
      confirmText: '删除',
      danger: true,
    }));
    const actionConfirm = page.locator('#action-confirm[open]');
    await actionConfirm.waitFor();
    const yesBtn = actionConfirm.locator('button.danger-action');
    assert.equal(await yesBtn.textContent(), '删除');
    await yesBtn.click();
    assert.equal(await actionConfirm.isVisible(), true, '1st click on danger DialogShell.confirm must not close');
    assert.equal(await yesBtn.textContent(), '再点一次确认');
    await yesBtn.click();
    await actionConfirm.waitFor({state: 'hidden'});
    assert.equal(await confirmPromise, true);
  }

  assert.deepEqual(errors, [], 'Zero uncaught page errors expected');
});
