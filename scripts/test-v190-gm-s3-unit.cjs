// v1.9.0 GM-S3 unit test suite (zero external dependencies):
// Tests rebootBlockedTooltip, isPVEHostAgent, estimateBootedAt,
// isUpdateFailureStale, isRebootFailureStale, resolveLastUpdateResult, formatRebootStatus.
'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');

const SystemChecks = require('../web/static/system-checks.js');
const BatchOperations = require('../web/static/batch-operations.js');

test('system update failure and partial success use the same explanation in list and details', () => {
  const entry = {state: 'failed', error_code: 'upgrade_failed', upgraded_count: 0};
  const cases = [
    [{category: 'download', packages: ['sing-box'], detail: '404'}, 0, '失败（sing-box 下载失败：404）', 'danger'],
    [{category: 'install', packages: ['sudo', 'curl']}, 0, '失败（安装 sudo 等 2 个 出错）', 'danger'],
    [{category: 'lock', packages: []}, 0, '失败（系统正在进行其他更新）', 'danger'],
    [{category: 'download', packages: ['sing-box'], detail: '404'}, 1, '部分成功（装了 1 个，sing-box 下载失败：404）', 'warn'],
    [null, 0, '失败（软件包安装失败）', 'danger'],
  ];
  for (const [failure_reason, upgraded_count, text, tone] of cases) {
    for (const mode of ['list', 'detail']) {
      const result = SystemChecks.resolveLastUpdateResult({...entry, failure_reason, upgraded_count}, null, {
        mode, errText: BatchOperations.systemUpdateErrorText,
      });
      assert.equal(result.text, text);
      assert.equal(result.tone, tone);
    }
  }
});

test('rebootBlockedTooltip covers all blocked reasons', () => {
  assert.equal(SystemChecks.rebootBlockedTooltip('not_allowed'), '未允许面板更新和重启');
  assert.equal(SystemChecks.rebootBlockedTooltip('server_local'), 'Server 本机不能从面板重启');
  assert.equal(SystemChecks.rebootBlockedTooltip('busy'), '系统更新或重启正在进行');
  assert.equal(SystemChecks.rebootBlockedTooltip('paused'), '监控已暂停，无法从面板重启');
  assert.equal(SystemChecks.rebootBlockedTooltip('offline'), '设备离线，无法从面板重启');
  assert.equal(SystemChecks.rebootBlockedTooltip('not_available'), '未开启系统更新能力，无法从面板重启');
  assert.equal(SystemChecks.rebootBlockedTooltip('unsupported'), '当前 Agent 不支持面板重启');
  assert.equal(SystemChecks.rebootBlockedTooltip(''), '');
});

test('isPVEHostAgent detects explicit hypervisor and v1.8.5 kernel package fallback', () => {
  assert.equal(SystemChecks.isPVEHostAgent({hypervisor: 'pve'}), true);
  assert.equal(SystemChecks.isPVEHostAgent({system_update: {hypervisor: 'pve'}}), true);
  assert.equal(SystemChecks.isPVEHostAgent({system_checks: {hypervisor: 'pve'}}), true);
  assert.equal(SystemChecks.isPVEHostAgent({system_checks: {reboot_packages: ['proxmox-kernel-6.8.12-4-pve']}}), true);
  assert.equal(SystemChecks.isPVEHostAgent({system_checks: {reboot_packages: ['pve-kernel-6.2']}}), true);
  assert.equal(SystemChecks.isPVEHostAgent({system_checks: {reboot_packages: ['linux-image-6.12.5-amd64']}}), false);
  assert.equal(SystemChecks.isPVEHostAgent({}), false);
});

test('resolveLastUpdateResult and formatRebootStatus cover host updates and stale failures', () => {
  const now = new Date(2026, 11, 21, 23, 0, 0).getTime();
  const bootedAt = SystemChecks.estimateBootedAt(1800, true, now, now); // 22:30
  assert.equal(bootedAt, now - 1800 * 1000);

  const failBeforeBoot = {state: 'failed', error_code: 'upgrade_failed', finished_at: now - 3600 * 1000};
  const failAfterBoot = {state: 'failed', error_code: 'upgrade_failed', finished_at: now - 600 * 1000};
  const panelSucceeded = {state: 'succeeded', upgraded_count: 2, finished_at: new Date(2026, 11, 21, 22, 55, 0).getTime()};
  const manualHost = {finished_at: new Date(2026, 11, 21, 22, 10, 0).getTime(), upgraded_count: 1, source: 'manual'};
  const autoHost = {finished_at: new Date(2026, 11, 21, 22, 45, 0).getTime(), upgraded_count: 3, source: 'auto'};
  const failedHost = {finished_at: new Date(2026, 11, 21, 22, 50, 0).getTime(), upgraded_count: 2, source: 'manual', failed: true};
  const opts = (upgradable, mode = 'detail') => ({bootedAt, upgradable, errText: BatchOperations.systemUpdateErrorText, mode});

  // 1. Active failure (after boot & pending > 0) -> danger, not stale.
  const rActive = SystemChecks.resolveLastUpdateResult(failAfterBoot, null, opts(2));
  assert.equal(rActive.kind, 'panel');
  assert.equal(rActive.tone, 'danger');
  assert.equal(rActive.stale, false);

  // 2. Stale failure because rebooted after failure -> muted, stale.
  const rRebooted = SystemChecks.resolveLastUpdateResult(failBeforeBoot, null, opts(2));
  assert.equal(rRebooted.tone, 'muted');
  assert.equal(rRebooted.stale, true);
  assert.ok(rRebooted.text.includes('失败'));

  // 3. Stale failure because 0 upgradable -> muted, stale.
  const rZero = SystemChecks.resolveLastUpdateResult(failAfterBoot, null, opts(0, 'list'));
  assert.equal(rZero.tone, 'muted');
  assert.equal(rZero.stale, true);

  // 4. Newer manual host update replaces older panel failure.
  const rManual = SystemChecks.resolveLastUpdateResult(failBeforeBoot, manualHost, opts(0));
  assert.equal(rManual.kind, 'host');
  assert.equal(rManual.tone, 'ok');
  assert.equal(rManual.text, '成功（1）· 12-21 22:10 · 手动');

  // 5. Newer auto host update shows identical format in list and detail.
  const rAutoDetail = SystemChecks.resolveLastUpdateResult(failBeforeBoot, autoHost, opts(0, 'detail'));
  const rAutoList = SystemChecks.resolveLastUpdateResult(failBeforeBoot, autoHost, opts(0, 'list'));
  assert.equal(rAutoDetail.text, '成功（3）· 12-21 22:45 · 自动');
  assert.equal(rAutoList.text, '成功（3）· 12-21 22:45 · 自动');

  // 6. Newer panel update wins over older host update.
  const rPanelWins = SystemChecks.resolveLastUpdateResult(panelSucceeded, autoHost, opts(0, 'detail'));
  assert.equal(rPanelWins.kind, 'panel');
  assert.equal(rPanelWins.tone, 'ok');
  assert.ok(rPanelWins.text.includes('成功（2 个）'));

  // 7. Failed host update: active danger vs stale muted.
  const rHostFail = SystemChecks.resolveLastUpdateResult(failBeforeBoot, failedHost, opts(2));
  assert.equal(rHostFail.tone, 'danger');
  assert.equal(rHostFail.stale, false);
  assert.equal(rHostFail.text, '失败（2）· 12-21 22:50 · 手动');

  const rHostFailStale = SystemChecks.resolveLastUpdateResult(failBeforeBoot, failedHost, opts(0));
  assert.equal(rHostFailStale.tone, 'muted');
  assert.equal(rHostFailStale.stale, true);

  // 8. Failed panel reboot: danger before reboot, muted after reboot.
  const rbActive = SystemChecks.formatRebootStatus({state: 'failed', error_code: 'no_response', finished_at: now - 600 * 1000}, true, bootedAt);
  assert.equal(rbActive.tone, 'danger');
  assert.equal(rbActive.stale, false);

  const rbStale = SystemChecks.formatRebootStatus({state: 'failed', error_code: 'no_response', finished_at: now - 3600 * 1000}, true, bootedAt);
  assert.equal(rbStale.tone, 'muted');
  assert.equal(rbStale.stale, true);
  assert.equal(rbStale.text, '上次重启失败：Agent 没有响应');
});
