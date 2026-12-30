// v1.8.2 GM-S2 acceptance suite:
// - Item 5: Copy simplification across cards, list, details, settings, dialogs, network status, outbound canvas, login CSS
// - Item 5 supplement: Outbound canvas right collapsible drawer (width expansion + localStorage persistence + original legend/help text)
// - Item 11: Left panel active selection styling unified (neutral gray fill & text across drawer titles & child items, transparent when merely expanded, lighter hover, light & dark themes)
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const BackupSettings = require('../web/static/backup-settings.js');

const screensDir = process.env.V182_GM_S2_SCREENS || '';
const NOW = Date.now();
const MIN = 60 * 1000;
const HOUR = 60 * MIN;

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

function makeRichGraph(now, {stale = false} = {}) {
  return {
    configured: true,
    available: true,
    status: 'connected',
    stale,
    order_source: 'config',
    checked_at: now - 45000,
    updated_at: now - 45000,
    agent_version: 'v1.8.2',
    graph_state: 'ok',
    graph: {
      nodes: [
        {name: 'Streaming', type: 'selector', current: 'Auto-HK', choices: ['Auto-HK', 'Manual-JP', 'direct']},
        {name: 'Proxy', type: 'selector', current: 'Manual-JP', choices: ['Manual-JP', 'us-vless', 'direct']},
        {name: 'Auto-HK', type: 'urltest', current: 'hk-hy2', choices: ['hk-hy2', 'hk-ss', 'direct']},
        {name: 'Manual-JP', type: 'selector', current: 'jp-vless', choices: ['jp-vless', 'us-vless', 'direct']},
        {name: 'hk-hy2', type: 'hysteria2', delay_ms: 42},
        {name: 'hk-ss', type: 'shadowsocks', delay_ms: 68},
        {name: 'jp-vless', type: 'vless', delay_ms: 55},
        {name: 'us-vless', type: 'vless', delay_ms: 145},
        {name: 'direct', type: 'direct', delay_ms: 0},
      ],
    },
  };
}

test('v1.8.2 GM-S2 unit: backup server-reason translation (S467-S472)', () => {
  assert.equal(BackupSettings.translateBackupReason('could not create backup working directory'), '无法创建备份工作目录');
  assert.equal(BackupSettings.translateBackupReason('could not remove backup working files'), '无法清理备份临时文件');
  assert.equal(BackupSettings.translateBackupReason('prepare backup: disk full'), '打包失败：disk full');
  assert.equal(BackupSettings.translateBackupReason('upload backup: could not reopen encrypted backup working file'), '上传失败：无法读取加密文件');
  assert.equal(BackupSettings.translateBackupReason('upload backup: timeout'), '上传失败：timeout');
  assert.equal(BackupSettings.translateBackupReason('apply R2 retention: 403 Forbidden'), '清理旧备份失败：403 Forbidden');
});

test('v1.8.2 GM-S2 browser: 20 copy items, canvas right drawer, left panel selection styles (light & dark)', {timeout: 180000}, async () => {
  let versionPayload = {version: 'v1.8.2', upgrade_eligible: false, one_click_install: false};
  let backupStatusPayload = {
    enabled: true,
    revision: 1,
    endpoint: 'https://r2.example.invalid',
    bucket: 'probe-backups',
    prefix: 'prod/',
    keep: 30,
    daily_at: '03:00',
    credentials_saved: true,
    recipient_saved: true,
    last_success: NOW - 24 * HOUR,
    last_size: 204800,
    last_failure: NOW - HOUR,
    reason: 'upload backup: access denied',
    next: NOW + 12 * HOUR,
    object_count: 5,
    overdue: false,
    running: false,
    alert: false,
  };

  const server = await start({
    n: 6,
    async handle({req, res, url, json}) {
      if (url.pathname === '/login-mock') {
        res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
        res.end('<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><link rel="stylesheet" href="/style.css"></head><body><main class="login"><article class="login-card"><h1>404-probe</h1><p>管理员登录</p><form><label>密码<input type="password"></label><button type="submit">登录</button></form></article></main></body></html>');
        return true;
      }
      if (url.pathname === '/api/v1/web/version') {
        json(versionPayload);
        return true;
      }
      if (url.pathname === '/api/v1/web/deletions') {
        json({deletions: [], manual_uninstall: []});
        return true;
      }
      if (url.pathname === '/api/v1/web/settings/backup') {
        json(backupStatusPayload);
        return true;
      }
      if (url.pathname === '/api/v1/web/settings/backup/test' && req.method === 'POST') {
        json(backupStatusPayload);
        return true;
      }
      if (url.pathname === '/api/v1/web/settings/system-updates') {
        json({items: [], active_batch: null});
        return true;
      }
      if (url.pathname === '/api/v1/web/network/overview') {
        json({
          now: NOW,
          window_ms: HOUR,
          machines: server.state.items.map(a => ({
            agent_id: a.agent_id,
            name: a.name,
            online: a.online,
            status: a.online ? 'normal' : 'offline',
            targets: [],
          })),
        });
        return true;
      }
      if (url.pathname === '/api/v1/web/agents' && req.method === 'POST') {
        json({
          agent_id: ID(99),
          name: 'Manual-Test',
          enrollment_value: 'secret-token-123',
          install_available: false,
          install_message: 'Server is a development or unverifiable build; use a verified release build before copying an install command.',
        }, 201);
        return true;
      }
      const m = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/(outbound-graph|system-checks|hardware|security-baseline|disk-events|network\/v4\/config|network\/v5\/card|network\/overview|upgrade-targets)$/.exec(url.pathname);
      if (m) {
        const [, id, ep] = m;
        if (ep === 'outbound-graph') {
          if (id === ID(0)) { json(makeRichGraph(NOW, {stale: false})); return true; }
          if (id === ID(1)) { json(makeRichGraph(NOW, {stale: true})); return true; }
          json({configured: true, available: false, status: 'auth_required', graph_state: 'unavailable'});
          return true;
        }
        if (ep === 'upgrade-targets') {
          json({targets: [{version: 'v1.8.2', channel: 'stable', supported: false, reason_code: 'server_build_ineligible'}]});
          return true;
        }
        if (ep === 'security-baseline') {
          json({status: 'clean', entries: [], pending_changes: []});
          return true;
        }
        if (ep === 'disk-events') {
          json({events: []});
          return true;
        }
        if (ep === 'hardware') {
          json({
            available: true,
            cpu: {model: 'AMD EPYC 7763', cores: 2},
            memory: {total_bytes: 2 * 2 ** 30},
            disks: [{name: 'vda', size_bytes: 25 * 2 ** 30, rotational: false}],
            benchmark: {enabled: true, state: 'pending', history: []},
          });
          return true;
        }
        if (ep === 'network/overview') {
          json({now: NOW, agent_id: id, name: 'Synthetic-LAX-1', online: true, targets: []});
          return true;
        }
      }
      return false;
    },
  });

  // Enrich fixture items so S026/S027/S104/S228/S350/S419/S554 are exercised
  const item0 = server.state.items[0];
  item0.country_code = 'JP';
  item0.country_source = 'manual';
  item0.plan.country_code_override = 'JP';
  item0.delete_mode = 'remote_uninstall';
  item0.version = 'v1.8.1';
  item0.system_attention = {
    service: true,
    items: [
      {kind: 'service', item: 'nginx.service', level: 'danger', detail: 'nginx.service 处于 failed 状态'},
    ],
  };
  item0.system_checks = {
    debian_major: 13,
    virtualization: 'kvm',
    reboot_status: 'ok',
    reboot_required: true,
    reboot_packages: ['linux-image-amd64'],
    packages: {status: 'ok', upgradable: 4, security: 1, lists_updated_at: NOW - HOUR},
    service_status: 'ok',
    services: [{name: 'ssh', state: 'active', active: true}],
    failed_units: [],
    cron_status: 'ok',
    cron_jobs: [],
    checked_at: NOW - 30000,
    problems: [{kind: 'reboot', item: 'reboot', severity: 'warn', detail: '需要重启（linux-image-amd64）'}],
  };
  item0.system_update = {
    capability: 'available',
    allowed: true,
    upgradable: 4,
    security: 1,
    packages: ['linux-image-amd64', 'openssl', 'curl', 'tzdata'],
    lists_updated_at: NOW - HOUR,
    reboot_required: true,
    reboot_available: true,
    running: false,
    last: null,
    history: [],
  };
  const item1 = server.state.items[1];
  item1.country_code = 'US';
  item1.country_source = 'automatic';
  item1.server_local = true;
  item1.version = 'v1.8.2';
  const item2 = server.state.items[2];
  item2.country_code = '';
  item2.country_source = '';

  const context = await browser.newContext({viewport: {width: 1440, height: 900}});
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const pageErrors = [];
  page.on('pageerror', err => pageErrors.push(err.message));

  try {
    // --- S001: Login page subtitle hidden via style.css ---
    await page.goto(`${server.base}/login-mock`, {waitUntil: 'load'});
    const loginSubDisplay = await page.evaluate(() => getComputedStyle(document.querySelector('.login-card > h1 + p')).display);
    assert.equal(loginSubDisplay, 'none', 'S001: login subtitle must be hidden via CSS');

    // --- Load main dashboard ---
    await page.goto(`${server.base}/`, {waitUntil: 'domcontentloaded'});
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"]`).waitFor({state: 'visible'});
    await page.waitForFunction(() => !document.querySelector('#add-agent').disabled);
    // Pre-mark outbound canvas tour done so tour modal doesn't obscure canvas interactions/screenshots
    await page.evaluate(() => localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1'));

    // Capture Screenshot 1: Cards view
    await capture(page, 'cards');

    // --- Verify representative copy items (1..20) ---
    // Item 1 (S010): collapsed view toggle tooltip
    assert.equal(await page.locator('#panel-view-toggle').getAttribute('title'), '切换到简洁', 'S010');

    // Item 2 (S016): left panel filter summaries removed
    assert.equal(await page.locator('#dashboard-groups summary .panel-summary, #dashboard-countries summary .panel-summary, #dashboard-statuses summary .panel-summary').count(), 0, 'S016');

    // Item 3 (S026 & S027): country flag tooltips (manual / auto / unknown)
    const flag0 = await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .country-mark`).getAttribute('title');
    assert.match(flag0, /日本 · 手动设置/, 'S026 manual');
    const flag1 = await page.locator(`.agent-card[data-agent-id="${ID(1)}"] .country-mark`).getAttribute('title');
    assert.equal(flag1, '美国', 'S026 auto');
    const flag2 = await page.locator(`.agent-card[data-agent-id="${ID(2)}"] .country-mark`).getAttribute('title');
    assert.equal(flag2, '地区未知', 'S027 unknown');

    // Item 4 (S031 & S032): card flip-all button tooltip
    const flipBtn = page.locator(`.agent-card[data-agent-id="${ID(0)}"] .c7-flip`);
    assert.equal(await flipBtn.getAttribute('title'), '全部详细', 'S032');
    await flipBtn.click();
    assert.equal(await flipBtn.getAttribute('title'), '全部简要', 'S031');
    await flipBtn.click(); // restore

    // Item 5 (S074 & S077): network quality mini sub title & settings gear title
    const nqSubTitle = await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .nq7-sub`).getAttribute('title');
    assert.match(nqSubTitle || '', /^门槛 \d+ \/ \d+ ms · 最近 1 小时$/, 'S074');
    const nqGearTitle = await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .nq-link`).getAttribute('title');
    assert.equal(nqGearTitle, '网络质量设置', 'S077');

    // Item 6 (S104): card status-row fault popover maps server's '处于 failed 状态' to '运行失败'
    const faultBtn = page.locator(`.agent-card[data-agent-id="${ID(0)}"] .status-row .status-fault`).first();
    await faultBtn.waitFor({state: 'visible'});
    await faultBtn.click();
    const popoverText = await page.locator('.status-fault-popover').textContent();
    assert.match(popoverText, /nginx\.service 运行失败/, 'S104 server service detail mapped on frontend');
    await page.keyboard.press('Escape');

    // Item 7 & 8 (S673, S680/S681, S684): Selector dialog copy
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .selector-trigger`).click();
    const selDlg = page.locator('#selector-popover');
    await selDlg.waitFor({state: 'visible'});
    assert.equal(await selDlg.locator('select').first().getAttribute('title'), null, 'S673 select title deleted');
    assert.match(await selDlg.textContent(), /状态未核实，重新打开可核对/, 'S680/S681');
    assert.equal(await selDlg.locator('.selector-record-hint').count(), 0, 'S684 deleted');
    await selDlg.locator('.selector-actions button', {hasText: '关闭'}).click();
    await selDlg.waitFor({state: 'hidden'});

    // Item 9 & 10 (S228/S238, S333/S362/S364/S371/S419): Device details -> System & Management tabs
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .detail-toggle`).click();
    const detailDlg = page.locator('#device-details[open]');
    await detailDlg.waitFor({state: 'visible'});
    await detailDlg.locator('#details-tab-system').click();
    await detailDlg.locator('#details-pane-system [data-section="system-update"]').waitFor({state: 'visible'});
    const sysText = await detailDlg.locator('#details-pane-system').textContent();
    assert.doesNotMatch(sysText, /每小时检查系统更新/, 'S228/S229 old subtitle gone');
    assert.match(sysText, /需要重启/, 'S238 system reboot text present');
    // Capture Screenshot 2: Device Details -> System
    await capture(page, 'detail-system', detailDlg);

    await detailDlg.locator('#details-tab-management').click();
    const mgmtText = await detailDlg.locator('#details-pane-management').textContent();
    assert.match(mgmtText, /面板不再接收数据，历史保留/, 'S362');
    assert.match(mgmtText, /重装系统或换机器后用/, 'S364');
    assert.match(mgmtText, /旧版历史页面/, 'S371');
    assert.doesNotMatch(mgmtText, /兼容入口/, 'S371 deleted suffix');
    const upgTitle0 = await detailDlg.locator('#details-pane-management .upgrade-agent').getAttribute('title');
    assert.equal(upgTitle0, '当前面板版本不能远程升级', 'S419 server_build_ineligible');

    // Item 11 (S554 & S557): Permanent delete dialog copy
    await detailDlg.locator('#details-pane-management button', {hasText: '卸载并删除'}).click();
    const rmDlg = page.locator('#remove-agent-dialog');
    await rmDlg.waitFor({state: 'visible'});
    assert.equal(await page.locator('#remove-agent-delete-desc').textContent(), 'Agent 会自己卸载，然后删除面板上的全部历史', 'S554');
    assert.equal(await page.locator('#remove-agent-delete-warning').textContent(), '不能恢复。只是重装或换机器，请用「重新接入」', 'S557');
    await page.locator('#remove-agent-cancel').click();
    await rmDlg.waitFor({state: 'hidden'});
    await page.keyboard.press('Escape');
    await detailDlg.waitFor({state: 'hidden'});

    // Item 12 & 13 (S495, S496, S502): Add Agent dialog (deleted subtitle, non-release reason, manual English error mapping)
    await page.locator('#add-agent').click();
    const addDlg = page.locator('#add-agent-dialog');
    await addDlg.waitFor({state: 'visible'});
    assert.equal(await addDlg.locator('.shell-head p').isHidden(), true, 'S495 subtitle hidden');
    assert.equal(await addDlg.locator('.shell-head p').textContent(), '', 'S495 subtitle empty');
    assert.equal(await page.locator('#add-agent-oneclick-reason').textContent(), '这个 Server 不是正式版，只能手动安装', 'S496');
    await page.locator('#add-agent-choice-name').fill('Manual-Test');
    await page.locator('#add-agent-next').click();
    await page.locator('#created-install-command').waitFor({state: 'visible'});
    assert.equal(await page.locator('#created-install-command').textContent(), '这个 Server 不是正式版，不能生成安装命令', 'S502');
    await page.locator('#add-agent-done').click();
    await addDlg.waitFor({state: 'hidden'});

    // Item 14 (S585 & S594/S595): Traffic quota dialog copy
    await page.locator(`.agent-card[data-agent-id="${ID(0)}"] .c7-quota`).click();
    const planDlg = page.locator('#plan-dialog');
    await planDlg.waitFor({state: 'visible'});
    assert.equal(await page.locator('#plan-quota-note').textContent(), '照常统计，不显示进度条', 'S585');
    assert.equal(await page.locator('#plan-quota-note').getAttribute('title'), null, 'S594/S595 title deleted');
    await page.locator('#plan-dismiss').click();
    await planDlg.waitFor({state: 'hidden'});

    // Item 15 (S002): Logout confirm dialog has no body sentence
    await page.locator('#dashboard-settings > summary').click();
    await page.locator('#logout').click();
    const confirmDlg = page.locator('dialog.dialog-shell[open]').last();
    const confirmBodyCount = await confirmDlg.locator('.shell-content').count();
    assert.equal(confirmBodyCount, 0, 'S002 logout confirm body deleted');
    assert.doesNotMatch(await confirmDlg.textContent(), /退出后需要重新登录/, 'S002 text deleted');
    await confirmDlg.locator('button', {hasText: '取消'}).click();

    // Item 16 (S423, S460, S466, S467): Settings -> Update & Backup
    await page.locator('[data-settings="update"]').click();
    await page.locator('#update').waitFor({state: 'visible'});
    assert.doesNotMatch(await page.locator('#update').textContent(), /查看 GitHub Release/, 'S423 deleted');

    await page.locator('[data-settings="backup"]').click();
    await page.locator('#backup').waitFor({state: 'visible'});
    await page.waitForFunction(() => (document.getElementById('backup-last-failure')?.textContent || '').includes('上传失败'));
    const backupText = await page.locator('#backup').textContent();
    assert.match(backupText, /已保存，留空不变/, 'S460');
    assert.match(backupText, /已设置加密公钥。重新生成后，旧备份仍需旧私钥。/, 'S462');
    assert.match(await page.locator('#backup-last-failure').textContent(), /上传失败：access denied/, 'S471 mapped');
    await page.locator('#backup-test').click();
    await page.waitForFunction(() => (document.getElementById('backup-result')?.textContent || '') === '连接成功');
    assert.equal(await page.locator('#backup-result').textContent(), '连接成功', 'S466');
    // Capture Screenshot 3: Settings -> Backup
    await capture(page, 'settings-backup');

    // Item 17 (S722): Network status overview intro deleted
    await page.locator('#dashboard-network').click();
    await page.locator('#network-placeholder').waitFor({state: 'visible'});
    const netText = await page.locator('#network-placeholder').textContent();
    assert.doesNotMatch(netText, /按时间范围对比所有机器/, 'S722 deleted');

    // --- Item 18-20 (S695, S696, S697, S705, S706) + Item 5 Supplement (Outbound Canvas Right Drawer) ---
    await page.locator('#dashboard-outbounds').click();
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});

    // Verify S695, S705, S706, and original S686-S694 text in drawer
    const obSub = await page.locator('#outbound-canvas-page .ob-subtitle').textContent();
    assert.match(obSub, /^更新于 /, 'S695');
    assert.doesNotMatch(obSub, /顺序按配置文件/, 'S695 suffix removed');
    const selPortTitle = await page.locator('#outbound-canvas-page .ob-out-port[data-out-port-type="selector"]').first().getAttribute('title');
    assert.equal(selPortTitle, '拖到出口上切换', 'S705');
    const urlPortTitle = await page.locator('#outbound-canvas-page .ob-out-port[data-out-port-type="urltest"]').first().getAttribute('title');
    assert.equal(urlPortTitle, '自动选择，不能拖', 'S706');
    const asideText = await page.locator('#outbound-canvas-page .ob-aside').textContent();
    assert.match(asideText, /可选出口（选中分组时显示）/, 'S686 kept verbatim');
    assert.match(asideText, /urltest：自动选择，只看不切/, 'S688 kept verbatim');
    assert.match(asideText, /滚轮上下平移，Shift \+ 滚轮左右平移/, 'S694 kept verbatim');

    // Verify the default, then open the legend before checking its expanded layout.
    const obBody = page.locator('#outbound-canvas-page .ob-body');
    const obAside = page.locator('#outbound-canvas-page .ob-aside');
    const obToggle = page.locator('#outbound-canvas-page .ob-aside-toggle');
    const obStage = page.locator('#outbound-canvas-page .ob-stage');
    assert.equal(await obToggle.getAttribute('aria-expanded'), 'false', 'legend defaults to collapsed');
    await obToggle.click();
    assert.equal(await obToggle.getAttribute('aria-expanded'), 'true');
    assert.equal(await obAside.getAttribute('data-collapsed'), 'false');
    assert.equal(await page.locator('#outbound-canvas-page .ob-aside-body').isVisible(), true);
    const expandedStageW = (await obStage.boundingBox()).width;
    const expandedAsideW = (await obAside.boundingBox()).width;
    assert.ok(expandedAsideW > 200, `expanded aside width should be >200px, got ${expandedAsideW}`);

    // Capture Screenshot 4: Outbound Canvas Expanded
    await capture(page, 'outbound-canvas-expanded');

    // Collapse drawer -> stage widens & localStorage persists
    await obToggle.click();
    assert.equal(await obToggle.getAttribute('aria-expanded'), 'false', 'drawer collapsed');
    assert.equal(await obAside.getAttribute('data-collapsed'), 'true');
    assert.equal(await obBody.evaluate(el => el.classList.contains('is-aside-collapsed')), true);
    assert.equal(await page.locator('#outbound-canvas-page .ob-aside-body').isHidden(), true);
    const collapsedStageW = (await obStage.boundingBox()).width;
    const collapsedAsideW = (await obAside.boundingBox()).width;
    assert.ok(collapsedAsideW <= 44, `collapsed aside strip should be narrow (<=44px), got ${collapsedAsideW}`);
    assert.ok(collapsedStageW > expandedStageW + 150, `stage should widen by >150px (${expandedStageW} -> ${collapsedStageW})`);
    assert.equal(await page.evaluate(() => localStorage.getItem('probe.outboundCanvas.asideCollapsed')), '1', 'collapsed state saved in localStorage');

    // Capture Screenshot 5: Outbound Canvas Collapsed
    await capture(page, 'outbound-canvas-collapsed');

    // Reload page -> collapsed state persists from localStorage
    await page.reload({waitUntil: 'domcontentloaded'});
    await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
    assert.equal(await page.locator('#outbound-canvas-page .ob-aside-toggle').getAttribute('aria-expanded'), 'false', 'collapsed persists after reload');
    assert.equal(await page.locator('#outbound-canvas-page .ob-aside-body').isHidden(), true);
    const reloadedStageW = (await page.locator('#outbound-canvas-page .ob-stage').boundingBox()).width;
    assert.ok(Math.abs(reloadedStageW - collapsedStageW) < 4, 'reloaded collapsed stage width matches');

    // Expand drawer again -> restores width
    await page.locator('#outbound-canvas-page .ob-aside-toggle').click();
    assert.equal(await page.locator('#outbound-canvas-page .ob-aside-toggle').getAttribute('aria-expanded'), 'true', 'drawer expands back');
    assert.equal(await page.evaluate(() => localStorage.getItem('probe.outboundCanvas.asideCollapsed')), '0');
    const reExpandedStageW = (await page.locator('#outbound-canvas-page .ob-stage').boundingBox()).width;
    assert.ok(Math.abs(reExpandedStageW - expandedStageW) < 4, 're-expanded stage width matches original');

    // Also verify S697 (stale banner) & S696 (unavailable subtitle hidden) & S699 (auth_required text)
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(1)}"]`).click();
    await page.locator('#outbound-canvas-page .ob-stale-banner').waitFor({state: 'visible'});
    assert.match(await page.locator('#outbound-canvas-page .ob-stale-banner').textContent(), /^数据已过期，.*更新$/, 'S697');
    await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(2)}"]`).click();
    await page.locator('#outbound-canvas-page .ob-state-text', {hasText: 'Clash API 设置了密钥'}).waitFor({state: 'visible'});
    assert.equal(await page.locator('#outbound-canvas-page .ob-subtitle').isHidden(), true, 'S696 deleted');
    assert.match(await page.locator('#outbound-canvas-page .ob-state-box').textContent(), /Clash API 设置了密钥，请移除 secret/, 'S699');

    // --- Item 11: Left Panel Active Selection Styles (Light & Dark Themes) ---
    async function verifyLeftPanelTheme(theme) {
      await page.evaluate(t => {
        if (t === 'dark') document.documentElement.setAttribute('data-theme', 'dark');
        else document.documentElement.removeAttribute('data-theme');
      }, theme);

      // 1. Go to Devices overview (no filter) -> #dashboard-devices > summary selected
      await page.locator('#dashboard-devices > summary').click();
      // If clicking collapsed it, click once more to ensure open & selected
      await page.evaluate(() => {
        document.getElementById('dashboard-devices').open = true;
        document.getElementById('dashboard-settings').open = true;
      });
      await page.mouse.move(10, 10); // avoid stray hover on nav items

      const devicesState = await page.evaluate(() => {
        const devSum = document.querySelector('#dashboard-devices > summary');
        const netBtn = document.querySelector('#dashboard-network');
        const outBtn = document.querySelector('#dashboard-outbounds');
        const setSum = document.querySelector('#dashboard-settings > summary');
        const cs = el => { const s = getComputedStyle(el); return {bg: s.backgroundColor, color: s.color}; };
        return {
          devPressed: devSum.getAttribute('aria-pressed'),
          dev: cs(devSum),
          net: cs(netBtn),
          out: cs(outBtn),
          set: cs(setSum),
        };
      });
      assert.equal(devicesState.devPressed, 'true', `${theme}: devices summary active`);
      assert.notEqual(devicesState.dev.bg, 'rgba(0, 0, 0, 0)', `${theme}: devices summary must have neutral gray fill`);
      assert.equal(devicesState.net.bg, 'rgba(0, 0, 0, 0)', `${theme}: unselected network title transparent`);
      assert.equal(devicesState.out.bg, 'rgba(0, 0, 0, 0)', `${theme}: unselected outbounds title transparent`);
      assert.equal(devicesState.set.bg, 'rgba(0, 0, 0, 0)', `${theme}: merely-expanded settings title transparent`);

      const selectedBg = devicesState.dev.bg;
      const selectedColor = devicesState.dev.color;

      // 2. Navigate to Network overview -> #dashboard-network selected (same gray & text color, NO green!)
      await page.locator('#dashboard-network').click();
      await page.mouse.move(10, 10);
      const netOverview = await page.evaluate(() => {
        const devSum = document.querySelector('#dashboard-devices > summary');
        const netBtn = document.querySelector('#dashboard-network');
        return {
          devBg: getComputedStyle(devSum).backgroundColor,
          netBg: getComputedStyle(netBtn).backgroundColor,
          netColor: getComputedStyle(netBtn).color,
          netPressed: netBtn.getAttribute('aria-pressed'),
        };
      });
      assert.equal(netOverview.netPressed, 'true');
      assert.equal(netOverview.netBg, selectedBg, `${theme}: network title selected bg == devices title selected bg`);
      assert.equal(netOverview.netColor, selectedColor, `${theme}: network title selected color == neutral text (no green)`);
      assert.equal(netOverview.devBg, 'rgba(0, 0, 0, 0)', `${theme}: merely-expanded devices title transparent`);

      // 3. Navigate to Outbounds child machine -> #dashboard-outbounds expanded & transparent; child item selected with same gray & text!
      if (await page.locator('#dashboard-outbounds').getAttribute('aria-expanded') !== 'true') {
        await page.locator('#dashboard-outbounds').click();
      }
      await page.locator(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${ID(0)}"]`).click();
      await page.locator('#outbound-canvas-page .ob-node').first().waitFor({state: 'visible'});
      await page.mouse.move(10, 10);
      const obChild = await page.evaluate(id => {
        const outBtn = document.querySelector('#dashboard-outbounds');
        const item = document.querySelector(`#dashboard-outbounds-machines .ob-machine-nav[data-ob-agent="${id}"]`);
        return {
          outExpanded: outBtn.getAttribute('aria-expanded'),
          outPressed: outBtn.getAttribute('aria-pressed'),
          outBg: getComputedStyle(outBtn).backgroundColor,
          itemCurrent: item.getAttribute('aria-current'),
          itemBg: getComputedStyle(item).backgroundColor,
          itemColor: getComputedStyle(item).color,
        };
      }, ID(0));
      assert.equal(obChild.outExpanded, 'true');
      assert.equal(obChild.outPressed, 'false', `${theme}: outbounds title is merely expanded on child page`);
      assert.equal(obChild.outBg, 'rgba(0, 0, 0, 0)', `${theme}: merely-expanded outbounds title transparent`);
      assert.equal(obChild.itemCurrent, 'page');
      assert.equal(obChild.itemBg, selectedBg, `${theme}: selected outbound machine bg == selected title bg`);
      assert.equal(obChild.itemColor, selectedColor, `${theme}: selected outbound machine color == neutral text`);

      // 4. Navigate to Settings -> Backup -> settings summary expanded & transparent; backup item selected with same gray & text!
      if (!await page.locator('#dashboard-settings').evaluate(n => n.open)) {
        await page.locator('#dashboard-settings > summary').click();
      }
      await page.locator('[data-settings="backup"]').click();
      await page.mouse.move(10, 10);
      const setChild = await page.evaluate(() => {
        const setSum = document.querySelector('#dashboard-settings > summary');
        const item = document.querySelector('[data-settings="backup"]');
        return {
          setBg: getComputedStyle(setSum).backgroundColor,
          itemBg: getComputedStyle(item).backgroundColor,
          itemColor: getComputedStyle(item).color,
        };
      });
      assert.equal(setChild.setBg, 'rgba(0, 0, 0, 0)', `${theme}: merely-expanded settings title transparent`);
      assert.equal(setChild.itemBg, selectedBg, `${theme}: selected settings subitem bg == selected title bg`);
      assert.equal(setChild.itemColor, selectedColor, `${theme}: selected settings subitem color == neutral text`);

      // 5. Hover an unselected settings subitem -> lighter gray than selectedBg and not transparent
      const aboutBtn = page.locator('[data-settings="about"]');
      await aboutBtn.hover();
      const hoverBg = await aboutBtn.evaluate(el => getComputedStyle(el).backgroundColor);
      assert.notEqual(hoverBg, 'rgba(0, 0, 0, 0)', `${theme}: hover must have subtle fill`);
      assert.notEqual(hoverBg, selectedBg, `${theme}: hover gray must be distinct/lighter than selected gray`);
      await page.mouse.move(10, 10);

      // Capture left panel screenshot for this theme (scroll nav to top so all 4 drawers + selected subitem show cleanly)
      await page.evaluate(() => {
        document.getElementById('dashboard-devices').open = false;
        const netBtn = document.getElementById('dashboard-network');
        if (netBtn.getAttribute('aria-expanded') === 'true') netBtn.click();
      });
      await page.locator('[data-settings="backup"]').click();
      await page.mouse.move(10, 10);
      await capture(page, theme === 'dark' ? 'left-panel-dark' : 'left-panel-light', page.locator('#dashboard-panel'));
    }

    await verifyLeftPanelTheme('light');
    await verifyLeftPanelTheme('dark');

    assert.deepEqual(pageErrors, [], `no uncaught page errors: ${pageErrors.join('; ')}`);
  } finally {
    await context.close();
    server.close();
  }
});
