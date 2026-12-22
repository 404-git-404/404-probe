/* Shared batch progress component, Upgrade-All flow, single-machine System Update dialog, and Settings -> System Updates. */
(function (root) {
  'use strict';

  const POLL_INTERVAL_MS = 2000;
  const LIST_REFRESH_MS = 5000;
  const MAX_LOG_BYTES = 64 * 1024;

  const UPGRADE_SKIP_REASONS = {
    offline: '离线',
    paused: '已暂停',
    server_local: 'Server 本机（随 Server 升级）',
    up_to_date: '已是最新',
    unsupported: '不支持自助升级',
    upgrading: '单台升级进行中',
  };

  const SYSTEM_UPDATE_CONFLICT_ERRORS = {
    not_allowed: '未允许：请先在“管理”中开启“允许面板安装系统更新和重启”。',
    not_available: '不可用：该机器未开启 root 采集或不支持面板系统更新。',
    busy: '正在进行：该机器已有正在执行的系统更新任务。',
    rebooting: '正在重启，稍后再试',
    offline: '离线：机器当前离线，请恢复连接后再试。',
    paused: '已暂停：机器监控已暂停，请先恢复监控。',
    system_update_cooldown: '冷却中：距上次执行不足 10 分钟，请稍后再试。',
  };

  const SYSTEM_UPDATE_EXEC_ERRORS = {
    rate_limited: '距上次执行不足 10 分钟',
    system_update_cooldown: '距上次执行不足 10 分钟',
    disk_fault: '检测到磁盘故障',
    low_space: '剩余磁盘空间不足 1 GiB',
    agent_upgrading: 'Agent 正在升级',
    apt_update_failed: 'apt-get update 失败',
    major_version_change: '检测到跨大版本升级，已拒绝',
    dpkg_locked: 'dpkg 锁被占用超时',
    upgrade_failed: '软件包安装失败',
    timeout: '执行超时',
    not_allowed: '未允许',
    not_available: '不可用',
    busy: '正在进行',
    rebooting: '正在重启，稍后再试',
    offline: '离线',
    paused: '已暂停',
  };

  const SYSTEM_UPDATE_CONFIRM_LEAD = '刷新软件源并安装所有更新，不升级大版本，不自动重启';

  const SYSTEM_UPDATE_NOTES = [];

  function isCooldownSkippedEntry(entry) {
    if (!entry || entry.state !== 'skipped') return false;
    const code = entry.error_code || entry.reason || '';
    return code === 'rate_limited' || code === 'system_update_cooldown';
  }

  function resolveVisibleLast(item) {
    if (Array.isArray(item?.history)) {
      return item.history.find(entry => entry && !isCooldownSkippedEntry(entry)) || null;
    }
    if (item?.last && !isCooldownSkippedEntry(item.last)) return item.last;
    return null;
  }

  function formatRemainingMinSec(ms) {
    const totalSeconds = Math.max(0, Math.ceil(ms / 1000));
    const minutes = Math.floor(totalSeconds / 60);
    const seconds = totalSeconds % 60;
    return `${minutes}:${String(seconds).padStart(2, '0')}`;
  }

  function formatMMDDHHMM(ms) {
    if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '';
    const d = new Date(ms);
    if (!Number.isFinite(d.getTime())) return '';
    const pad = n => String(n).padStart(2, '0');
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function heldBackTooltip(names) {
    const note = '需手动处理，面板不会安装';
    const list = Array.isArray(names) ? names.filter(Boolean) : [];
    return list.length ? `${list.join('、')}\n${note}` : note;
  }

  function el(doc, tag, className, text) {
    const node = doc.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  function formatTime(ms) {
    if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '—';
    const d = new Date(ms);
    if (!Number.isFinite(d.getTime())) return '—';
    const pad = n => String(n).padStart(2, '0');
    const yearPrefix = d.getFullYear() !== new Date().getFullYear() ? `${d.getFullYear()}-` : '';
    return `${yearPrefix}${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function truncateLogTail(text) {
    if (typeof text !== 'string' || !text) return '';
    const encoder = new TextEncoder();
    const bytes = encoder.encode(text);
    if (bytes.length <= MAX_LOG_BYTES) return text;
    const sliced = bytes.slice(bytes.length - MAX_LOG_BYTES);
    return new TextDecoder('utf-8', {fatal: false}).decode(sliced);
  }

  function systemUpdateErrorText(code) {
    if (!code) return '更新失败';
    return SYSTEM_UPDATE_EXEC_ERRORS[code] || String(code);
  }

  function systemUpdateConflictText(code, fallback) {
    if (code && Object.hasOwn(SYSTEM_UPDATE_CONFLICT_ERRORS, code)) {
      return SYSTEM_UPDATE_CONFLICT_ERRORS[code];
    }
    return fallback || '操作被拒绝，请检查设备状态后重试。';
  }

  function upgradeSkipReasonText(reason) {
    if (!reason) return '跳过';
    return UPGRADE_SKIP_REASONS[reason] || String(reason);
  }

  function batchProgressCounts(batch) {
    const items = Array.isArray(batch?.items) ? batch.items : [];
    let succeeded = 0;
    let failed = 0;
    let skipped = 0;
    let canceled = 0;
    let running = 0;
    let queued = 0;
    for (const item of items) {
      switch (item?.status) {
        case 'succeeded': succeeded++; break;
        case 'failed': failed++; break;
        case 'skipped': skipped++; break;
        case 'canceled': canceled++; break;
        case 'running': running++; break;
        default: queued++; break;
      }
    }
    const done = succeeded + failed + skipped + canceled;
    return {total: items.length, done, succeeded, failed, skipped, canceled, running, queued};
  }

  function batchTitleText(batch, kind) {
    const counts = batchProgressCounts(batch);
    const label = kind === 'system_update' ? '批量系统更新' : '全部升级';
    switch (batch?.state) {
      case 'running':
        return `${label}中（${counts.done}/${counts.total}）`;
      case 'finished':
        return `完成：${counts.succeeded} 成功 · ${counts.failed} 失败`;
      case 'stopped':
        return `已停止：失败 ${batch.failed_count || counts.failed || 3} 台`;
      case 'canceled':
        return '已取消';
      default:
        return label;
    }
  }

  function itemStatusInfo(item, kind, now = Date.now()) {
    const status = item?.status || 'queued';
    if (status === 'skipped' && kind === 'system_update' && item?.reason === 'system_update_cooldown') {
      if (typeof item.next_allowed_at === 'number' && Number.isFinite(item.next_allowed_at) && item.next_allowed_at > 0) {
        const rem = Math.max(0, item.next_allowed_at - now);
        return {text: `冷却中 ${formatRemainingMinSec(rem)}`, tone: 'muted'};
      }
      return {text: '冷却中', tone: 'muted'};
    }
    const reason = item?.reason
      ? (kind === 'system_update' ? systemUpdateErrorText(item.reason) : (UPGRADE_SKIP_REASONS[item.reason] || item.reason))
      : '';
    switch (status) {
      case 'queued': return {text: '排队', tone: 'muted'};
      case 'running': return {text: kind === 'system_update' ? '更新中' : '升级中', tone: 'accent'};
      case 'succeeded': return {text: '成功', tone: 'ok'};
      case 'failed': return {text: reason ? `失败（${reason}）` : '失败', tone: 'danger'};
      case 'skipped': return {text: reason ? `跳过（${reason}）` : '跳过', tone: 'muted'};
      case 'canceled': return {text: '已取消', tone: 'muted'};
      default: return {text: status, tone: 'muted'};
    }
  }

  async function postJSON(path, payload, {csrf, unauthorized, signal} = {}) {
    const response = await root.fetch(path, {
      method: 'POST',
      cache: 'no-store',
      signal,
      headers: {
        'Content-Type': 'application/json',
        'X-CSRF-Token': typeof csrf === 'function' ? csrf() : (csrf || ''),
      },
      body: JSON.stringify(payload ?? {}),
    });
    if (response.status === 401) {
      unauthorized?.();
      throw Object.assign(new Error('authentication required'), {status: 401});
    }
    const body = await response.json().catch(() => ({}));
    return {ok: response.ok, status: response.status, body};
  }

  function renderPackageList(doc, packages, truncated, totalCount) {
    const wrap = el(doc, 'div', 'su-pkg-list');
    const list = Array.isArray(packages) ? packages : [];
    if (!list.length) {
      wrap.append(el(doc, 'span', 'details-note', '安装时计算'));
      return wrap;
    }
    for (const pkg of list) {
      wrap.append(el(doc, 'code', 'su-pkg-chip', String(pkg)));
    }
    if (truncated) {
      const count = typeof totalCount === 'number' && totalCount > list.length ? totalCount : list.length;
      wrap.append(el(doc, 'span', 'su-pkg-more', `等 ${count} 个`));
    }
    return wrap;
  }

  function renderSystemUpdateNotes(doc) {
    const ul = el(doc, 'ul', 'su-confirm-notes');
    for (const line of SYSTEM_UPDATE_NOTES) {
      ul.append(el(doc, 'li', '', line));
    }
    return ul;
  }

  /* ---- Shared Batch Progress Renderer & Poller ---- */
  function createBatchProgressView({
    doc = root.document,
    kind = 'upgrade_all',
    statusEndpoint,
    cancelEndpoint,
    read,
    csrf,
    unauthorized,
    onUpdate = () => {},
    onFinished = () => {},
  }) {
    const wrapper = el(doc, 'div', 'batch-progress-view');
    wrapper.dataset.batchKind = kind;
    const summaryBanner = el(doc, 'div', 'batch-progress-summary');
    const progressBarTrack = el(doc, 'div', 'batch-progress-track');
    const progressBarFill = el(doc, 'i', 'batch-progress-fill');
    progressBarTrack.append(progressBarFill);
    const errorBanner = el(doc, 'div', 'dashboard-dialog-error batch-error');
    errorBanner.setAttribute('role', 'alert');
    errorBanner.hidden = true;
    const listEl = el(doc, 'div', 'batch-item-list');
    wrapper.append(summaryBanner, progressBarTrack, errorBanner, listEl);

    let batch = null;
    let pollTimer = null;
    let cooldownTickTimer = null;
    let pollController = null;
    let active = false;
    let canceling = false;
    let finishedNotifiedId = null;

    function stopCooldownTick() {
      if (cooldownTickTimer != null) {
        clearInterval(cooldownTickTimer);
        cooldownTickTimer = null;
      }
    }

    function stopPolling() {
      active = false;
      stopCooldownTick();
      if (pollTimer != null) {
        clearTimeout(pollTimer);
        pollTimer = null;
      }
      pollController?.abort();
      pollController = null;
    }

    function paint(nextBatch) {
      batch = nextBatch;
      const now = Date.now();
      const counts = batchProgressCounts(batch);
      const title = batchTitleText(batch, kind);
      summaryBanner.textContent = title;
      summaryBanner.dataset.state = batch?.state || 'idle';
      const pct = counts.total > 0 ? Math.round((counts.done / counts.total) * 100) : 0;
      progressBarFill.style.width = `${pct}%`;
      progressBarTrack.dataset.state = batch?.state || 'idle';

      const rows = [];
      let hasActiveCooldown = false;
      for (const item of batch?.items || []) {
        const row = el(doc, 'div', 'batch-item-row');
        row.dataset.agentId = item.agent_id || '';
        row.dataset.status = item.status || 'queued';
        const name = el(doc, 'span', 'batch-item-name', item.name || item.agent_id || '未命名设备');
        const info = itemStatusInfo(item, kind, now);
        if (item.status === 'skipped' && item.reason === 'system_update_cooldown' && typeof item.next_allowed_at === 'number' && item.next_allowed_at > now) {
          hasActiveCooldown = true;
        }
        const status = el(doc, 'span', 'batch-item-status', info.text);
        status.dataset.tone = info.tone;
        row.append(name, status);
        rows.push(row);
      }
      listEl.replaceChildren(...rows);
      if (hasActiveCooldown && wrapper.isConnected && cooldownTickTimer == null) {
        cooldownTickTimer = setInterval(() => {
          if (!wrapper.isConnected || !batch) { stopCooldownTick(); return; }
          paint(batch);
        }, 1000);
      } else if (!hasActiveCooldown) {
        stopCooldownTick();
      }
      onUpdate(batch, title);
    }

    function schedulePoll() {
      if (!active || (batch && batch.state !== 'running')) return;
      if (pollTimer != null) clearTimeout(pollTimer);
      pollTimer = setTimeout(() => {
        pollTimer = null;
        void pollOnce();
      }, POLL_INTERVAL_MS);
    }

    async function pollOnce() {
      if (!active || pollController) return;
      clearTimeout(pollTimer);
      pollTimer = null;
      const controller = new AbortController();
      pollController = controller;
      try {
        const data = await read(statusEndpoint, controller.signal);
        if (!active || controller.signal.aborted) return;
        errorBanner.hidden = true;
        paint(data);
        if (data?.state === 'running') {
          schedulePoll();
        } else {
          if (data?.batch_id && finishedNotifiedId !== data.batch_id) {
            finishedNotifiedId = data.batch_id;
            onFinished(data);
          }
        }
      } catch (err) {
        if (!active || controller.signal.aborted || err?.name === 'AbortError') return;
        errorBanner.textContent = '状态读取失败，正在重试…';
        errorBanner.hidden = false;
        schedulePoll();
      } finally {
        if (pollController === controller) pollController = null;
      }
    }

    function start(initialBatch) {
      stopPolling();
      active = true;
      errorBanner.hidden = true;
      if (initialBatch) paint(initialBatch);
      if (!initialBatch || initialBatch.state === 'running') {
        if (initialBatch) schedulePoll();
        else void pollOnce();
      }
    }

    async function cancel() {
      if (canceling || !batch || batch.state !== 'running') return;
      canceling = true;
      errorBanner.hidden = true;
      try {
        const res = await postJSON(cancelEndpoint, {}, {csrf, unauthorized});
        if (!res.ok) {
          errorBanner.textContent = res.body?.error?.message || '停止派发失败，请重试。';
          errorBanner.hidden = false;
          return;
        }
        if (res.body && res.body.state) {
          paint(res.body);
          if (res.body.state !== 'running') {
            stopPolling();
            if (res.body.batch_id && finishedNotifiedId !== res.body.batch_id) {
              finishedNotifiedId = res.body.batch_id;
              onFinished(res.body);
            }
          }
        } else {
          void pollOnce();
        }
      } catch {
        errorBanner.textContent = '停止派发失败，请重试。';
        errorBanner.hidden = false;
      } finally {
        canceling = false;
      }
    }

    return {
      node: wrapper,
      start,
      stop: stopPolling,
      cancel,
      pollOnce,
      current: () => batch,
      isPolling: () => active && (pollTimer != null || pollController != null),
    };
  }

  /* ---- Upgrade-All Controller (Overview Button + Preview/Progress Dialog) ---- */
  function createUpgradeAll({
    document: doc = root.document,
    button,
    read,
    csrf,
    unauthorized,
    onRefresh = () => {},
  }) {
    let supported = false;
    let lastUpgradeCount = 0;
    let currentBatch = null;
    let previewController = null;
    let starting = false;

    const dialog = el(doc, 'dialog', 'dashboard-dialog batch-dialog');
    dialog.id = 'upgrade-all-dialog';
    const content = el(doc, 'div', 'shell-content batch-dialog-content');
    const actions = el(doc, 'div', 'shell-actions');
    const cancelBtn = el(doc, 'button', '', '关闭');
    cancelBtn.type = 'button';
    const stopBtn = el(doc, 'button', 'danger-action', '停止派发');
    stopBtn.type = 'button';
    stopBtn.hidden = true;
    const startBtn = el(doc, 'button', 'primary-action', '开始升级');
    startBtn.type = 'button';
    startBtn.hidden = true;
    actions.append(stopBtn, cancelBtn, startBtn);
    dialog.append(content, actions);
    doc.body.append(dialog);

    const progress = createBatchProgressView({
      doc,
      kind: 'upgrade_all',
      statusEndpoint: '/api/v1/web/upgrade-all',
      cancelEndpoint: '/api/v1/web/upgrade-all/cancel',
      read,
      csrf,
      unauthorized,
      onUpdate(nextBatch) {
        currentBatch = nextBatch;
        if (dialog.open && dialog.dataset.mode === 'progress') {
          shell.heading('全部升级', nextBatch?.target_version ? `目标版本 ${nextBatch.target_version}` : '');
          const isRunning = nextBatch?.state === 'running';
          stopBtn.hidden = !isRunning;
          if (!isRunning) stopDoubleConfirm?.reset('停止派发');
          else if (!stopDoubleConfirm?.isRunning()) stopBtn.disabled = false;
          cancelBtn.textContent = isRunning ? '后台运行' : '关闭';
        }
        paintOverviewButton();
      },
      onFinished() {
        onRefresh();
      },
    });

    const shell = root.DialogShell.attach(dialog, {
      size: 'medium',
      title: '全部升级',
      guard: false,
      onclose() {
        previewController?.abort();
        previewController = null;
        progress.stop();
      },
    });

    cancelBtn.addEventListener('click', () => shell.close());
    const stopDoubleConfirm = root.DialogShell?.doubleConfirm
      ? root.DialogShell.doubleConfirm(stopBtn, {
        dialog,
        label: '停止派发',
        onConfirm: async () => { await progress.cancel(); },
      })
      : null;
    if (!stopDoubleConfirm) {
      stopBtn.addEventListener('click', async () => {
        stopBtn.disabled = true;
        await progress.cancel();
        stopBtn.disabled = false;
      });
    }

    function paintOverviewButton() {
      if (!button) return;
      if (!supported) {
        button.hidden = true;
        return;
      }
      if (currentBatch?.state === 'running') {
        const counts = batchProgressCounts(currentBatch);
        button.hidden = false;
        button.textContent = `升级中 ${counts.done}/${counts.total}`;
        button.dataset.running = 'true';
        return;
      }
      delete button.dataset.running;
      if (lastUpgradeCount > 0) {
        button.hidden = false;
        button.textContent = '全部升级';
      } else {
        button.hidden = true;
      }
    }

    function showProgressMode(batchData) {
      dialog.dataset.mode = 'progress';
      startBtn.hidden = true;
      const isRunning = !batchData || batchData.state === 'running';
      stopBtn.hidden = !isRunning;
      stopBtn.disabled = false;
      cancelBtn.textContent = isRunning ? '后台运行' : '关闭';
      content.replaceChildren(progress.node);
      shell.heading('全部升级', batchData?.target_version ? `目标版本 ${batchData.target_version}` : '');
      progress.start(batchData);
    }

    async function showPreviewMode() {
      dialog.dataset.mode = 'preview';
      stopBtn.hidden = true;
      startBtn.hidden = false;
      startBtn.disabled = true;
      cancelBtn.textContent = '取消';
      shell.heading('全部升级', '正在读取待升级设备…');
      content.replaceChildren(el(doc, 'p', 'dashboard-dialog-note', '正在加载升级预览…'));

      previewController?.abort();
      const controller = new AbortController();
      previewController = controller;
      try {
        const preview = await read('/api/v1/web/upgrade-all/preview', controller.signal);
        if (controller.signal.aborted || !dialog.open || dialog.dataset.mode !== 'preview') return;
        const targetVersion = preview?.target_version || '';
        const items = Array.isArray(preview?.items) ? preview.items : [];
        const toUpgrade = items.filter(item => item.action === 'upgrade');
        const toSkip = items.filter(item => item.action === 'skip');

        shell.heading('全部升级', targetVersion ? `目标版本 ${targetVersion}` : '');
        const frag = doc.createDocumentFragment();

        const errorBox = el(doc, 'div', 'dashboard-dialog-error batch-error');
        errorBox.setAttribute('role', 'alert');
        errorBox.hidden = true;
        errorBox.id = 'upgrade-all-preview-error';
        frag.append(errorBox);

        if (toUpgrade.length) {
          frag.append(el(doc, 'p', 'batch-section-title', `将升级 ${toUpgrade.length} 台`));
          const list = el(doc, 'div', 'batch-preview-list');
          for (const item of toUpgrade) {
            const row = el(doc, 'div', 'batch-preview-row');
            row.append(
              el(doc, 'span', 'batch-item-name', item.name || item.agent_id),
              el(doc, 'span', 'batch-version-arrow', `${item.current_version || '未知'} → ${targetVersion || '最新'}`)
            );
            list.append(row);
          }
          frag.append(list);
          startBtn.disabled = !csrf();
        } else {
          frag.append(el(doc, 'p', 'dashboard-dialog-note', '没有可升级的设备'));
          startBtn.disabled = true;
        }

        if (toSkip.length) {
          const details = el(doc, 'details', 'batch-skipped');
          details.append(el(doc, 'summary', '', `跳过 ${toSkip.length} 台设备`));
          const skipList = el(doc, 'div', 'batch-skip-list');
          for (const item of toSkip) {
            const row = el(doc, 'div', 'batch-skip-row');
            row.append(
              el(doc, 'span', 'batch-item-name', item.name || item.agent_id),
              el(doc, 'span', 'batch-skip-reason', upgradeSkipReasonText(item.skip_reason))
            );
            skipList.append(row);
          }
          details.append(skipList);
          frag.append(details);
        }

        content.replaceChildren(frag);
      } catch (err) {
        if (controller.signal.aborted || err?.name === 'AbortError') return;
        content.replaceChildren(el(doc, 'div', 'dashboard-dialog-error', '预览读取失败，请关闭后重试。'));
        startBtn.disabled = true;
      }
    }

    startBtn.addEventListener('click', async () => {
      if (starting || startBtn.disabled) return;
      starting = true;
      startBtn.disabled = true;
      const errBox = content.querySelector('#upgrade-all-preview-error');
      if (errBox) errBox.hidden = true;
      try {
        const res = await postJSON('/api/v1/web/upgrade-all', {}, {csrf, unauthorized});
        if (res.status === 202 || res.status === 409) {
          const nextBatch = res.body?.batch || (res.body?.state ? res.body : null);
          currentBatch = nextBatch;
          paintOverviewButton();
          if (dialog.open) showProgressMode(nextBatch);
          return;
        }
        if (errBox) {
          errBox.textContent = res.body?.error?.message || '启动全部升级失败，请重试。';
          errBox.hidden = false;
        }
        startBtn.disabled = false;
      } catch {
        if (errBox) {
          errBox.textContent = '启动全部升级失败，请重试。';
          errBox.hidden = false;
        }
        startBtn.disabled = false;
      } finally {
        starting = false;
      }
    });

    function open(trigger) {
      if (!supported) return;
      shell.open(trigger || button);
      if (currentBatch?.state === 'running') {
        showProgressMode(currentBatch);
        void progress.pollOnce();
      } else {
        void showPreviewMode();
      }
    }

    if (button) {
      button.addEventListener('click', () => open(button));
    }

    async function probe() {
      try {
        const data = await read('/api/v1/web/upgrade-all');
        supported = true;
        currentBatch = data && data.state ? data : {state: 'idle'};
        paintOverviewButton();
      } catch (err) {
        if (err?.status === 404 || err?.status === 405) {
          supported = false;
          currentBatch = null;
          paintOverviewButton();
        }
      }
    }

    function syncOverview(upgradeCount) {
      lastUpgradeCount = typeof upgradeCount === 'number' ? upgradeCount : 0;
      paintOverviewButton();
    }

    function close() {
      progress.stop();
      if (dialog.open) shell.close();
    }

    return {probe, syncOverview, open, close, isSupported: () => supported, currentBatch: () => currentBatch};
  }

  /* ---- Single-Machine System Update Confirm Dialog ---- */
  function openSystemUpdateConfirm({
    document: doc = root.document,
    agent,
    systemUpdate = null,
    csrf,
    unauthorized,
    serverNow = () => Date.now(),
    onStarted = () => {},
    onCooldown = () => {},
    trigger = null,
  }) {
    const su = systemUpdate || agent?.system_update || {};
    const agentId = agent?.agent_id || su.agent_id || '';
    const agentName = agent?.name || su.name || agent?.state?.hostname || agentId || '未命名设备';
    const packages = Array.isArray(su.packages) ? su.packages : [];
    const truncated = Boolean(su.packages_truncated);
    const upgradable = typeof su.upgradable === 'number' ? su.upgradable : packages.length;
    const security = typeof su.security === 'number' ? su.security : 0;

    const dialog = el(doc, 'dialog', 'dashboard-dialog su-confirm-dialog');
    dialog.id = 'system-update-confirm-dialog';
    const content = el(doc, 'div', 'shell-content su-confirm-content');
    const errorBox = el(doc, 'div', 'dashboard-dialog-error');
    errorBox.setAttribute('role', 'alert');
    errorBox.hidden = true;

    const countText = upgradable > 0
      ? `待更新软件包：${upgradable} 个${security > 0 ? `（其中安全更新 ${security} 个）` : ''}`
      : '待更新软件包：0 个';
    content.append(
      errorBox,
      el(doc, 'p', 'su-confirm-lead', SYSTEM_UPDATE_CONFIRM_LEAD),
      el(doc, 'p', 'batch-section-title', countText),
      renderPackageList(doc, packages, truncated, upgradable)
    );

    const actions = el(doc, 'div', 'shell-actions');
    const cancelBtn = el(doc, 'button', '', '取消');
    cancelBtn.type = 'button';
    const installBtn = el(doc, 'button', 'primary-action su-cooldown-btn', '安装');
    installBtn.type = 'button';
    actions.append(cancelBtn, installBtn);
    dialog.append(content, actions);
    doc.body.append(dialog);

    let submitting = false;
    let cooldownUntil = Math.max(
      typeof su.next_allowed_at === 'number' ? su.next_allowed_at : 0,
      root.SystemChecks?.getSystemUpdateCooldown?.(agentId) || 0
    );
    let cooldownTimer = null;
    const getNow = () => {
      const n = typeof serverNow === 'function' ? serverNow() : Date.now();
      return typeof n === 'number' && Number.isFinite(n) && n > 0 ? n : Date.now();
    };
    const clearCooldownTimer = () => {
      if (cooldownTimer != null) { clearInterval(cooldownTimer); cooldownTimer = null; }
    };
    const syncInstallCooldown = () => {
      const rem = cooldownUntil > 0 ? cooldownUntil - getNow() : 0;
      if (rem > 0) {
        installBtn.disabled = true;
        installBtn.dataset.cooldown = 'true';
        installBtn.textContent = formatRemainingMinSec(rem);
        return true;
      }
      delete installBtn.dataset.cooldown;
      installBtn.disabled = submitting;
      installBtn.textContent = '安装';
      clearCooldownTimer();
      return false;
    };
    const startCooldown = until => {
      cooldownUntil = Math.max(cooldownUntil, until || 0);
      clearCooldownTimer();
      if (syncInstallCooldown()) {
        cooldownTimer = setInterval(() => {
          if (!dialog.isConnected || !syncInstallCooldown()) clearCooldownTimer();
        }, 1000);
      }
    };
    if (cooldownUntil > getNow()) startCooldown(cooldownUntil);

    const shell = root.DialogShell.attach(dialog, {
      size: 'medium',
      title: '将安装系统更新',
      subtitle: agentName,
      guard: false,
      busy: () => submitting,
      onclose() {
        clearCooldownTimer();
        dialog.remove();
      },
    });

    cancelBtn.addEventListener('click', () => shell.close());
    installBtn.addEventListener('click', async () => {
      if (submitting || installBtn.disabled) return;
      submitting = true;
      installBtn.disabled = true;
      cancelBtn.disabled = true;
      errorBox.hidden = true;
      try {
        const res = await postJSON(`/api/v1/web/agents/${encodeURIComponent(agentId)}/system-update`, {}, {csrf, unauthorized});
        if (res.ok || res.status === 202) {
          submitting = false;
          shell.close();
          onStarted(agentId, res.body);
          return;
        }
        const code = res.body?.error?.code || res.body?.error_code || res.body?.code || '';
        if (res.status === 409 && code === 'system_update_cooldown') {
          const nextAt = Number(res.body?.next_allowed_at || 0);
          if (nextAt > 0) {
            root.SystemChecks?.recordSystemUpdateCooldown?.(agentId, nextAt);
            onCooldown(agentId, nextAt);
            startCooldown(nextAt);
          }
          const rem = nextAt > getNow() ? formatRemainingMinSec(nextAt - getNow()) : '';
          errorBox.textContent = rem ? `距上次执行不足 10 分钟，${rem} 后可再执行。` : systemUpdateConflictText(code, res.body?.error?.message);
          errorBox.hidden = false;
          return;
        }
        const message = res.status === 409
          ? systemUpdateConflictText(code, res.body?.error?.message)
          : (res.body?.error?.message || '触发系统更新失败，请重试。');
        errorBox.textContent = message;
        errorBox.hidden = false;
      } catch {
        errorBox.textContent = '触发系统更新失败，请重试。';
        errorBox.hidden = false;
      } finally {
        submitting = false;
        if (dialog.isConnected) {
          cancelBtn.disabled = false;
          syncInstallCooldown();
        }
      }
    });

    shell.open(trigger);
    if (!installBtn.disabled) installBtn.focus({preventScroll: true});
    return {dialog, close: () => shell.close()};
  }

  /* ---- Settings -> System Updates Page Controller ---- */
  function createSystemUpdatesSettings({
    document: doc = root.document,
    section,
    read,
    csrf,
    unauthorized,
    onOpenManagement = () => {},
    onOpenSystem = () => {},
    onOpenReboot = () => {},
    onRefreshDashboard = () => {},
  }) {
    if (!section) return {load: () => {}, close: () => {}};

    const head = el(doc, 'div', 'su-settings-head');
    const headMain = el(doc, 'div', 'su-settings-head-main');
    const title = el(doc, 'h2', '', '系统更新');
    title.id = 'system-updates-title';
    headMain.append(title);
    const headActions = el(doc, 'div', 'su-settings-head-actions');
    const batchStatusBtn = el(doc, 'button', 'su-batch-status-btn', '');
    batchStatusBtn.type = 'button';
    batchStatusBtn.hidden = true;
    const refreshBtn = el(doc, 'button', '', '刷新');
    refreshBtn.type = 'button';
    headActions.append(batchStatusBtn, refreshBtn);
    head.append(headMain, headActions);

    const statusBanner = el(doc, 'div', 'su-all-updated-banner');
    statusBanner.setAttribute('role', 'status');
    statusBanner.hidden = true;
    const errorBanner = el(doc, 'p', 'settings-error');
    errorBanner.setAttribute('role', 'alert');
    errorBanner.hidden = true;

    const tableWrap = el(doc, 'div', 'targets-table-wrap su-table-wrap');
    const table = el(doc, 'table', 'targets-table su-table');
    table.hidden = true;
    const thead = el(doc, 'thead');
    const headRow = el(doc, 'tr');
    const checkAllTh = el(doc, 'th', 'su-col-check');
    const checkAll = el(doc, 'input');
    checkAll.type = 'checkbox';
    checkAll.setAttribute('aria-label', '全选可安装机器');
    checkAllTh.append(checkAll);
    headRow.append(checkAllTh);
    for (const label of ['设备', '待更新', '状态', '上次结果', '操作']) {
      const th = el(doc, 'th', '', label);
      th.scope = 'col';
      headRow.append(th);
    }
    thead.append(headRow);
    const tbody = el(doc, 'tbody');
    table.append(thead, tbody);
    tableWrap.append(table);

    const emptyBox = el(doc, 'div', 'targets-empty su-empty', '没有支持的机器');
    emptyBox.hidden = true;

    const footerBar = el(doc, 'div', 'su-action-bar');
    footerBar.hidden = true;
    const selectionSummary = el(doc, 'span', 'su-selection-summary', '已选 0 台 · 共 0 个更新');
    const installSelectedBtn = el(doc, 'button', 'primary-action', '安装所选');
    installSelectedBtn.type = 'button';
    installSelectedBtn.disabled = true;
    footerBar.append(selectionSummary, installSelectedBtn);

    section.replaceChildren(head, statusBanner, errorBanner, emptyBox, tableWrap, footerBar);

    let items = [];
    const selectedIds = new Set();
    const cooldownOverrides = new Map();
    const rowCooldownButtons = new Map();
    let cooldownTickTimer = null;
    let currentBatch = null;
    let loadController = null;
    let active = false;
    let refreshTimer = null;

    // The list refreshes itself while any install or reboot is queued or running.
    function hasWork() {
      return currentBatch?.state === 'running' || items.some(item =>
        isRowRunning(item) || item.reboot?.state === 'requested' || item.reboot?.state === 'rebooting');
    }

    function stopAutoRefresh() {
      if (refreshTimer != null) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }
    }

    function scheduleAutoRefresh() {
      if (!active || section.hidden || doc.hidden || !hasWork()) {
        stopAutoRefresh();
        return;
      }
      if (refreshTimer != null || loadController) return;
      refreshTimer = setTimeout(() => {
        refreshTimer = null;
        void load({quiet: true});
      }, LIST_REFRESH_MS);
    }

    const showingProgress = () => batchDialog.open && batchDialog.dataset.mode === 'progress';
    doc.addEventListener('visibilitychange', () => {
      if (doc.hidden) {
        stopAutoRefresh();
        batchProgress.stop();
      } else if (active && !section.hidden && hasWork()) {
        if (showingProgress()) batchProgress.start(currentBatch);
        void load({quiet: true});
      }
    });

    function clearRowCooldownTimer() {
      if (cooldownTickTimer != null) {
        clearInterval(cooldownTickTimer);
        cooldownTickTimer = null;
      }
    }

    function effectiveNextAllowedAt(item) {
      const fromItem = typeof item?.next_allowed_at === 'number' ? item.next_allowed_at : 0;
      const fromOverride = cooldownOverrides.get(item?.agent_id) || 0;
      const fromShared = root.SystemChecks?.getSystemUpdateCooldown?.(item?.agent_id) || 0;
      return Math.max(fromItem, fromOverride, fromShared);
    }

    function syncRowCooldownButtons() {
      if (!active || section.hidden) {
        clearRowCooldownTimer();
        return false;
      }
      const now = Date.now();
      let anyActive = false;
      for (const [id, entry] of rowCooldownButtons) {
        if (!entry.btn.isConnected) { rowCooldownButtons.delete(id); continue; }
        const rem = entry.nextAllowedAt - now;
        if (rem > 0) {
          entry.btn.disabled = true;
          entry.btn.dataset.cooldown = 'true';
          entry.btn.textContent = formatRemainingMinSec(rem);
          anyActive = true;
        } else {
          delete entry.btn.dataset.cooldown;
          entry.btn.disabled = !csrf();
          entry.btn.textContent = entry.label;
          rowCooldownButtons.delete(id);
        }
      }
      if (!anyActive) clearRowCooldownTimer();
      return anyActive;
    }

    function ensureRowCooldownTimer() {
      if (!active || section.hidden) {
        clearRowCooldownTimer();
        return;
      }
      if (!syncRowCooldownButtons()) return;
      if (cooldownTickTimer == null) {
        cooldownTickTimer = setInterval(() => {
          if (!syncRowCooldownButtons()) clearRowCooldownTimer();
        }, 1000);
      }
    }

    // Shared batch progress dialog for system_update
    const batchDialog = el(doc, 'dialog', 'dashboard-dialog batch-dialog');
    batchDialog.id = 'system-update-batch-dialog';
    const batchContent = el(doc, 'div', 'shell-content batch-dialog-content');
    const batchActions = el(doc, 'div', 'shell-actions');
    const batchStopBtn = el(doc, 'button', 'danger-action', '停止派发');
    batchStopBtn.type = 'button';
    batchStopBtn.hidden = true;
    const batchCloseBtn = el(doc, 'button', '', '关闭');
    batchCloseBtn.type = 'button';
    const batchStartBtn = el(doc, 'button', 'primary-action', '开始安装');
    batchStartBtn.type = 'button';
    batchStartBtn.hidden = true;
    batchActions.append(batchStopBtn, batchCloseBtn, batchStartBtn);
    batchDialog.append(batchContent, batchActions);
    doc.body.append(batchDialog);

    const batchProgress = createBatchProgressView({
      doc,
      kind: 'system_update',
      statusEndpoint: '/api/v1/web/system-updates/batch',
      cancelEndpoint: '/api/v1/web/system-updates/batch/cancel',
      read,
      csrf,
      unauthorized,
      onUpdate(nextBatch) {
        if (!active || section.hidden) {
          batchProgress.stop();
          return;
        }
        currentBatch = nextBatch;
        paintBatchStatusButton();
        if (batchDialog.open && batchDialog.dataset.mode === 'progress') {
          batchShell.heading('批量系统更新', '');
          const isRunning = nextBatch?.state === 'running';
          batchStopBtn.hidden = !isRunning;
          if (!isRunning) batchStopDoubleConfirm?.reset('停止派发');
          else if (!batchStopDoubleConfirm?.isRunning()) batchStopBtn.disabled = false;
          batchCloseBtn.textContent = isRunning ? '后台运行' : '关闭';
        }
      },
      onFinished() {
        void load();
        onRefreshDashboard();
      },
    });

    const batchShell = root.DialogShell.attach(batchDialog, {
      size: 'medium',
      title: '批量系统更新',
      guard: false,
      onclose() {
        batchProgress.stop();
      },
    });

    batchCloseBtn.addEventListener('click', () => batchShell.close());
    const batchStopDoubleConfirm = root.DialogShell?.doubleConfirm
      ? root.DialogShell.doubleConfirm(batchStopBtn, {
        dialog: batchDialog,
        label: '停止派发',
        onConfirm: async () => { await batchProgress.cancel(); },
      })
      : null;
    if (!batchStopDoubleConfirm) {
      batchStopBtn.addEventListener('click', async () => {
        batchStopBtn.disabled = true;
        await batchProgress.cancel();
        batchStopBtn.disabled = false;
      });
    }

    function isRowRunning(item) {
      return Boolean(item?.running || item?.last?.state === 'running' || item?.last?.state === 'requested');
    }

    function isSelectable(item) {
      return Boolean(
        item &&
        item.online &&
        !item.paused &&
        item.allowed &&
        item.capability === 'available' &&
        !isRowRunning(item) &&
        typeof item.upgradable === 'number' &&
        item.upgradable > 0
      );
    }

    function rowStatusInfo(item) {
      if (item.paused) return {text: '已暂停', tone: 'muted'};
      if (!item.online) return {text: '离线', tone: 'muted'};
      if (isRowRunning(item)) return {text: '更新中', tone: 'accent'};
      if (item.capability === 'needs_setup') return {text: '未开 root 采集', tone: 'muted'};
      if (!item.allowed) return {text: '未允许', tone: 'muted'};
      if (typeof item.upgradable === 'number' && item.upgradable > 0) return {text: '可更新', tone: 'ok'};
      if (item.upgradable === 0) return {text: '已是最新', tone: 'muted'};
      return {text: '等待检测', tone: 'muted'};
    }

    function paintBatchStatusButton() {
      if (currentBatch?.state === 'running') {
        const counts = batchProgressCounts(currentBatch);
        batchStatusBtn.hidden = false;
        batchStatusBtn.textContent = `批量更新中 ${counts.done}/${counts.total}`;
      } else {
        batchStatusBtn.hidden = true;
      }
      updateSelectionBar();
      scheduleAutoRefresh();
    }

    function updateSelectionBar() {
      const selectable = items.filter(isSelectable);
      const liveSelectableIds = new Set(selectable.map(i => i.agent_id));
      for (const id of [...selectedIds]) {
        if (!liveSelectableIds.has(id)) selectedIds.delete(id);
      }
      const chosen = selectable.filter(i => selectedIds.has(i.agent_id));
      const totalUpdates = chosen.reduce((sum, item) => sum + (item.upgradable || 0), 0);
      selectionSummary.textContent = `已选 ${chosen.length} 台 · 共 ${totalUpdates} 个更新`;
      const batchRunning = currentBatch?.state === 'running';
      installSelectedBtn.disabled = chosen.length === 0 || batchRunning || !csrf();
      checkAll.disabled = selectable.length === 0;
      checkAll.checked = selectable.length > 0 && chosen.length === selectable.length;
      checkAll.indeterminate = chosen.length > 0 && chosen.length < selectable.length;
    }

    function renderTable() {
      clearRowCooldownTimer();
      rowCooldownButtons.clear();
      const now = Date.now();
      const hasItems = items.length > 0;
      emptyBox.hidden = hasItems;
      table.hidden = !hasItems;
      footerBar.hidden = !hasItems;

      const allUpToDate = hasItems && items.every(item => !(typeof item.upgradable === 'number' && item.upgradable > 0));
      statusBanner.hidden = !allUpToDate;
      if (allUpToDate) {
        statusBanner.textContent = '所有机器都已是最新';
      }

      const rows = [];
      for (const item of items) {
        const tr = el(doc, 'tr');
        tr.dataset.agentId = item.agent_id;
        const selectable = isSelectable(item);

        const checkTd = el(doc, 'td', 'su-col-check');
        const cb = el(doc, 'input');
        cb.type = 'checkbox';
        cb.disabled = !selectable;
        cb.checked = selectable && selectedIds.has(item.agent_id);
        cb.setAttribute('aria-label', `选择 ${item.name || item.agent_id}`);
        cb.addEventListener('change', () => {
          if (cb.checked) selectedIds.add(item.agent_id);
          else selectedIds.delete(item.agent_id);
          updateSelectionBar();
        });
        checkTd.append(cb);

        const nameTd = el(doc, 'td', 'su-col-name');
        const nameWrap = el(doc, 'div', 'su-name-wrap');
        const nameLink = el(doc, 'button', 'su-device-name su-device-link', item.name || item.agent_id);
        nameLink.type = 'button';
        nameLink.addEventListener('click', () => onOpenSystem(item.agent_id, nameLink));
        nameWrap.append(nameLink);
        if (item.server_local) {
          const pill = el(doc, 'span', 'system-pill', 'Server');
          pill.dataset.tone = 'server';
          nameWrap.append(pill);
        }
        nameTd.append(nameWrap);

        const countTd = el(doc, 'td', 'su-col-count');
        const countMain = el(doc, 'div', 'su-count-main');
        if (typeof item.upgradable === 'number') {
          if (item.upgradable > 0) {
            countMain.append(el(doc, 'strong', '', `${item.upgradable} 个`));
            if (item.security > 0) {
              countMain.append(el(doc, 'span', 'su-sec-count', `（${item.security} 安全）`));
            }
          } else {
            countMain.append(el(doc, 'span', 'details-note', '已是最新'));
          }
        } else {
          countMain.append(el(doc, 'span', 'details-note', '—'));
        }
        countTd.append(countMain);
        if (typeof item.held_back === 'number' && item.held_back > 0) {
          const heldSub = el(doc, 'div', 'su-held-back-sub', `另有 ${item.held_back} 个需要手动处理`);
          heldSub.title = heldBackTooltip(item.held_back_names);
          countTd.append(heldSub);
        }

        const statusInfo = rowStatusInfo(item);
        const statusTd = el(doc, 'td', 'su-col-status');
        const statusWrap = el(doc, 'div', 'su-status-wrap');
        const statusPill = el(doc, 'span', 'su-status-badge', statusInfo.text);
        statusPill.dataset.tone = statusInfo.tone;
        statusWrap.append(statusPill);
        if (item.reboot_required) {
          const rb = el(doc, 'span', 'system-pill', '需要重启');
          rb.dataset.tone = 'warning';
          if (!item.reboot_available && item.reboot_blocked) {
            const tip = root.SystemChecks?.rebootBlockedTooltip?.(item.reboot_blocked);
            if (tip) rb.title = tip;
          }
          statusWrap.append(rb);
        }
        statusTd.append(statusWrap);

        const lastTd = el(doc, 'td', 'su-col-last');
        const panelLast = resolveVisibleLast(item);
        const bootedAt = root.SystemChecks?.estimateBootedAt
          ? root.SystemChecks.estimateBootedAt(item.uptime, Boolean(item.online), item.last_seen, now)
          : 0;
        const resolvedLast = root.SystemChecks?.resolveLastUpdateResult
          ? root.SystemChecks.resolveLastUpdateResult(panelLast, item.last_host_update, {
            bootedAt,
            upgradable: item.upgradable,
            errText: systemUpdateErrorText,
            mode: 'list',
          })
          : null;
        if (!resolvedLast) {
          lastTd.append(el(doc, 'span', 'details-note', '—'));
        } else {
          const lastWrap = el(doc, 'div', 'su-last-wrap');
          const lastSpan = el(doc, 'span', 'su-last-text', resolvedLast.text);
          if (resolvedLast.tone) lastSpan.dataset.tone = resolvedLast.tone;
          if (resolvedLast.stale) lastSpan.dataset.stale = 'true';
          lastWrap.append(lastSpan);
          lastTd.append(lastWrap);
        }

        const actionTd = el(doc, 'td', 'targets-row-actions su-col-actions');
        if (item.capability === 'available' && !item.allowed) {
          const mgmtLink = el(doc, 'button', 'targets-action-btn', '去管理');
          mgmtLink.type = 'button';
          mgmtLink.addEventListener('click', () => onOpenManagement(item.agent_id, mgmtLink));
          actionTd.append(mgmtLink);
        } else if (item.online && !item.paused && item.capability === 'available' && item.allowed && !isRowRunning(item)) {
          const canInstall = item.upgradable == null || (typeof item.upgradable === 'number' && item.upgradable > 0);
          const nextAt = effectiveNextAllowedAt(item);
          const inCooldown = nextAt > now;
          if (canInstall) {
            const installLink = el(doc, 'button', 'targets-action-btn su-row-install su-cooldown-btn', inCooldown ? formatRemainingMinSec(nextAt - now) : '安装');
            installLink.type = 'button';
            installLink.disabled = inCooldown || !csrf();
            if (inCooldown) {
              installLink.dataset.cooldown = 'true';
              rowCooldownButtons.set(item.agent_id, {btn: installLink, nextAllowedAt: nextAt, label: '安装'});
            }
            installLink.addEventListener('click', () => {
              if (installLink.disabled) return;
              openSystemUpdateConfirm({
                document: doc,
                agent: {agent_id: item.agent_id, name: item.name, system_update: item},
                systemUpdate: item,
                csrf,
                unauthorized,
                trigger: installLink,
                onCooldown(id, until) {
                  cooldownOverrides.set(id, until);
                  root.SystemChecks?.recordSystemUpdateCooldown?.(id, until);
                  rowCooldownButtons.set(id, {btn: installLink, nextAllowedAt: until, label: '安装'});
                  // A refresh may have replaced the row while the dialog was open.
                  if (!installLink.isConnected) renderTable();
                  else if (active && !section.hidden) ensureRowCooldownTimer();
                },
                onStarted() {
                  if (active && !section.hidden) void load();
                  onRefreshDashboard();
                },
              });
            });
            actionTd.append(installLink);
          }
          if (item.reboot_available === true) {
            // The install cooldown does not apply to rebooting.
            const rebootLink = el(doc, 'button', 'targets-action-btn su-row-reboot', '重启');
            rebootLink.type = 'button';
            rebootLink.disabled = !csrf();
            rebootLink.addEventListener('click', () => {
              if (rebootLink.disabled) return;
              onOpenReboot(item, rebootLink);
            });
            actionTd.append(rebootLink);
          } else if (!canInstall) {
            actionTd.append(el(doc, 'span', 'details-note', '—'));
          }
        } else {
          actionTd.append(el(doc, 'span', 'details-note', '—'));
        }

        tr.append(checkTd, nameTd, countTd, statusTd, lastTd, actionTd);
        rows.push(tr);
      }
      tbody.replaceChildren(...rows);
      ensureRowCooldownTimer();
      updateSelectionBar();
    }

    checkAll.addEventListener('change', () => {
      const selectable = items.filter(isSelectable);
      if (checkAll.checked) {
        for (const item of selectable) selectedIds.add(item.agent_id);
      } else {
        selectedIds.clear();
      }
      renderTable();
    });

    function openBatchProgress(batchData) {
      batchDialog.dataset.mode = 'progress';
      batchStartBtn.hidden = true;
      const isRunning = !batchData || batchData.state === 'running';
      batchStopBtn.hidden = !isRunning;
      batchStopBtn.disabled = false;
      batchCloseBtn.textContent = isRunning ? '后台运行' : '关闭';
      batchContent.replaceChildren(batchProgress.node);
      batchShell.heading('批量系统更新', '');
      if (!batchDialog.open) batchShell.open(installSelectedBtn);
      if (!doc.hidden) batchProgress.start(batchData);
    }

    batchStatusBtn.addEventListener('click', () => {
      openBatchProgress(currentBatch);
      void batchProgress.pollOnce();
    });

    let batchSubmitting = false;
    let pendingBatchIds = [];

    installSelectedBtn.addEventListener('click', () => {
      const chosen = items.filter(item => isSelectable(item) && selectedIds.has(item.agent_id));
      if (!chosen.length) return;
      // Order server_local last to match backend ordering visually as well.
      const ordered = [...chosen].sort((a, b) => Number(!!a.server_local) - Number(!!b.server_local));
      pendingBatchIds = ordered.map(i => i.agent_id);
      const totalUpdates = ordered.reduce((sum, i) => sum + (i.upgradable || 0), 0);

      batchDialog.dataset.mode = 'confirm';
      batchStopBtn.hidden = true;
      batchStartBtn.hidden = false;
      batchStartBtn.disabled = false;
      batchCloseBtn.textContent = '取消';
      batchShell.heading('将安装系统更新', `已选 ${ordered.length} 台 · 共 ${totalUpdates} 个更新`);

      const frag = doc.createDocumentFragment();
      const errBox = el(doc, 'div', 'dashboard-dialog-error batch-error');
      errBox.id = 'su-batch-confirm-error';
      errBox.setAttribute('role', 'alert');
      errBox.hidden = true;
      frag.append(errBox, el(doc, 'p', 'su-confirm-lead', SYSTEM_UPDATE_CONFIRM_LEAD));

      const groups = el(doc, 'div', 'su-batch-groups');
      for (const item of ordered) {
        const card = el(doc, 'div', 'su-batch-group');
        const gHead = el(doc, 'div', 'su-batch-group-head');
        gHead.append(
          el(doc, 'strong', '', item.name || item.agent_id),
          el(doc, 'span', 'details-note', `${item.upgradable} 个更新${item.security > 0 ? `（${item.security} 安全）` : ''}${item.server_local ? ' · Server 本机（排最后）' : ''}`)
        );
        card.append(gHead, renderPackageList(doc, item.packages, item.packages_truncated, item.upgradable));
        groups.append(card);
      }
      frag.append(groups);
      batchContent.replaceChildren(frag);
      batchShell.open(installSelectedBtn);
    });

    batchStartBtn.addEventListener('click', async () => {
      if (batchSubmitting || !pendingBatchIds.length) return;
      batchSubmitting = true;
      batchStartBtn.disabled = true;
      const errBox = batchContent.querySelector('#su-batch-confirm-error');
      if (errBox) errBox.hidden = true;
      try {
        const res = await postJSON('/api/v1/web/system-updates/batch', {agent_ids: pendingBatchIds}, {csrf, unauthorized});
        if (res.status === 202 || res.status === 409) {
          const nextBatch = res.body?.batch || (res.body?.state ? res.body : null);
          currentBatch = nextBatch;
          selectedIds.clear();
          paintBatchStatusButton();
          if (active && !section.hidden && batchDialog.open) openBatchProgress(nextBatch);
          return;
        }
        if (errBox) {
          errBox.textContent = res.body?.error?.message || '启动批量系统更新失败，请重试。';
          errBox.hidden = false;
        }
        batchStartBtn.disabled = false;
      } catch {
        if (errBox) {
          errBox.textContent = '启动批量系统更新失败，请重试。';
          errBox.hidden = false;
        }
        batchStartBtn.disabled = false;
      } finally {
        batchSubmitting = false;
      }
    });

    async function load({quiet = false} = {}) {
      active = true;
      stopAutoRefresh();
      loadController?.abort();
      const controller = new AbortController();
      loadController = controller;
      if (!quiet) {
        errorBanner.hidden = true;
        refreshBtn.disabled = true;
      }
      try {
        const [listRes, batchRes] = await Promise.allSettled([
          read('/api/v1/web/system-updates', controller.signal),
          // The open progress dialog already updates currentBatch every two seconds.
          showingProgress() ? null : read('/api/v1/web/system-updates/batch', controller.signal),
        ]);
        if (controller.signal.aborted || !active || section.hidden) return;
        if (listRes.status === 'fulfilled') {
          errorBanner.hidden = true;
          items = Array.isArray(listRes.value) ? listRes.value : (Array.isArray(listRes.value?.items) ? listRes.value.items : []);
          renderTable();
        } else {
          errorBanner.textContent = listRes.reason?.status === 404
            ? '当前 Server 版本不支持系统更新列表。'
            : '读取系统更新列表失败，请重试。';
          errorBanner.hidden = false;
        }
        if (batchRes.status === 'fulfilled' && batchRes.value !== null && !showingProgress()) {
          currentBatch = batchRes.value && batchRes.value.state ? batchRes.value : {state: 'idle'};
          paintBatchStatusButton();
        }
      } finally {
        if (loadController === controller) {
          loadController = null;
          refreshBtn.disabled = false;
          scheduleAutoRefresh();
        }
      }
    }

    refreshBtn.addEventListener('click', () => void load());

    function close() {
      active = false;
      stopAutoRefresh();
      clearRowCooldownTimer();
      loadController?.abort();
      loadController = null;
      refreshBtn.disabled = false;
      batchProgress.stop();
      if (batchDialog.open) batchShell.close();
    }

    return {load, close, isSelectable, currentBatch: () => currentBatch};
  }

  const api = {
    POLL_INTERVAL_MS,
    MAX_LOG_BYTES,
    UPGRADE_SKIP_REASONS,
    SYSTEM_UPDATE_CONFLICT_ERRORS,
    SYSTEM_UPDATE_EXEC_ERRORS,
    truncateLogTail,
    isCooldownSkippedEntry,
    resolveVisibleLast,
    formatRemainingMinSec,
    systemUpdateErrorText,
    systemUpdateConflictText,
    upgradeSkipReasonText,
    batchProgressCounts,
    batchTitleText,
    itemStatusInfo,
    createBatchProgressView,
    createUpgradeAll,
    openSystemUpdateConfirm,
    createSystemUpdatesSettings,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.BatchOperations = api;
})(globalThis);
