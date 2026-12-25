(() => {
  'use strict';

  const PAGE_POLL_MS = 30000;
  const ALERT_POLL_MS = 60000;
  const SAVED_BADGE_MS = 2000;
  const RELEASE_TAG = /^v\d+\.\d+\.\d+(?:-(?:beta|rc)\.\d+)?$/;
  const TAKEOVER_NORMAL_NOTE = '在要接管的机器上运行。计划内切换数据不丢，中断约 1 分钟。';
  const FORBIDDEN_SAVE = '保存被拒绝（CSRF 校验失败或页面已过期），请刷新后重试。';
  const GENERIC_SAVE = '保存失败，请重试。';

  function formatJoinCommand(version) {
    const tag = typeof version === 'string' && RELEASE_TAG.test(version) ? version : 'vX.Y.Z';
    return `curl -fsSL https://github.com/404-git-404/404-probe/releases/download/${tag}/install.sh | sudo PROBE_404_VERSION=${tag} bash -s -- ha join`;
  }

  function parseTimestamp(value) {
    if (!value) return NaN;
    const ms = new Date(value).getTime();
    return Number.isFinite(ms) ? ms : NaN;
  }

  function formatLocalTime(value) {
    const ms = parseTimestamp(value);
    if (!Number.isFinite(ms)) return '';
    const d = new Date(ms);
    const pad = n => String(n).padStart(2, '0');
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function formatRelativeAge(value, now = Date.now()) {
    const ms = parseTimestamp(value);
    if (!Number.isFinite(ms)) return '';
    const sec = Math.max(0, Math.floor((now - ms) / 1000));
    const mins = Math.floor(sec / 60);
    if (mins < 1) return '刚刚';
    if (mins < 60) return `${mins} 分钟前`;
    const hours = Math.floor(mins / 60);
    if (hours < 24) return `${hours} 小时前`;
    return `${Math.floor(hours / 24)} 天前`;
  }

  function toFiniteNonNegative(value) {
    if (value == null || value === '' || typeof value === 'boolean') return NaN;
    const n = Number(value);
    return Number.isFinite(n) && n >= 0 ? n : NaN;
  }

  function formatUploadedBytes(bytes) {
    const n = toFiniteNonNegative(bytes);
    if (!Number.isFinite(n)) return '—';
    if (n >= 1e9) return `${(n / 1e9).toFixed(1)} GB`;
    return `${(n / 1e6).toFixed(1)} MB`;
  }

  function calcLostMinutes(standby, now = Date.now()) {
    const syncMs = parseTimestamp(standby?.last_sync_at);
    if (Number.isFinite(syncMs)) {
      return Math.max(1, Math.round(Math.max(0, now - syncMs) / 60000));
    }
    const lag = toFiniteNonNegative(standby?.lag_seconds);
    if (Number.isFinite(lag) && lag > 0) {
      return Math.max(1, Math.round(lag / 60));
    }
    return null;
  }

  function formatDowntime(kind, seconds) {
    if (kind === 'init') return '—';
    const n = toFiniteNonNegative(seconds);
    if (!Number.isFinite(n)) return '—';
    const rounded = Math.round(n);
    if (rounded < 60) return `中断 ${rounded} 秒`;
    return `中断 ${Math.round(rounded / 60)} 分钟`;
  }

  function describeEvent(ev) {
    const from = ev?.from || '—';
    const to = ev?.to || '—';
    switch (ev?.kind) {
      case 'init':
        return `开通 · ${ev.to || ev.from || '—'} 当班`;
      case 'auto':
        return `自动切换 · ${from} → ${to}（主机失联）`;
      case 'manual':
        return `手动切换 · ${from} → ${to}`;
      case 'force':
        return `强制接管 · ${from} → ${to}`;
      default:
        return ev?.from ? `${ev?.kind || '切换'} · ${from} → ${to}` : `${ev?.kind || '切换'} · ${to}`;
    }
  }

  function describeOnStandbyBanner(events) {
    const tail = '主机恢复后会自动转为备机；要切回，在主机上运行下方的切换命令。';
    const list = Array.isArray(events) ? events : [];
    const latest = list.find(ev => ev && (ev.kind === 'auto' || ev.kind === 'force'));
    if (!latest) return `当前由备机当班。${tail}`;
    const when = formatLocalTime(latest.at);
    let reason = '';
    if (latest.kind === 'auto') {
      reason = latest.reason === 'primary_lost' || !latest.reason ? '主机失联，自动切换' : '自动切换';
    } else {
      reason = '强制接管';
    }
    const detail = when ? `${when} ${reason}` : reason;
    return `当前由备机当班：${detail}。${tail}`;
  }

  function attach({
    request,
    session,
    page,
    version,
    doc = document,
    win = window,
    now = () => Date.now(),
  }) {
    const path = '/api/v1/web/ha';
    const settingsPath = '/api/v1/web/ha/settings';
    const versionPath = '/api/v1/web/version';
    const get = id => doc.getElementById(id);
    const menuButton = doc.querySelector('[data-settings="ha"]');
    const panelAlert = get('panel-ha-alert');
    const loadingEl = get('ha-loading');
    const errorEl = get('ha-error');
    const disabledBox = get('ha-disabled');
    const enabledBox = get('ha-enabled');
    const cmdJoinEl = get('ha-cmd-join');
    const cmdStandbyJoinEl = get('ha-cmd-standby-join');
    const bannerEl = get('ha-banner');
    const activeEl = get('ha-active');
    const standbyInfoEl = get('ha-standby-info');
    const standbyJoinEl = get('ha-standby-join');
    const dataEl = get('ha-data');
    const autoCheckbox = get('ha-auto-failover');
    const autoSavedEl = get('ha-auto-saved');
    const autoPendingEl = doc.createElement('p');
    autoPendingEl.className = 'settings-note';
    autoPendingEl.setAttribute('role', 'status');
    autoPendingEl.textContent = '等待 R2 确认，会自动完成';
    autoPendingEl.hidden = true;
    autoSavedEl?.parentElement?.insertAdjacentElement('afterend', autoPendingEl);
    const autoErrorEl = get('ha-auto-error');
    const takeoverNoteEl = get('ha-takeover-note');
    const eventsBlockEl = get('ha-events-block');
    const eventsListEl = get('ha-events');

    let state = null;
    let unsupported = false;
    let reading = false;
    let saving = false;
    let operation = 0;
    let pollTimer = null;
    let savedTimer = null;
    let closed = false;
    let knownVersion = typeof version === 'function' ? (version() || '') : (typeof version === 'string' ? version : '');
    let versionFetched = false;

    function renderJoinCommands() {
      const command = formatJoinCommand(knownVersion);
      if (cmdJoinEl) cmdJoinEl.textContent = command;
      if (cmdStandbyJoinEl) cmdStandbyJoinEl.textContent = command;
    }

    async function ensureVersion() {
      if (typeof version === 'function') {
        const current = version();
        if (current) {
          knownVersion = current;
          renderJoinCommands();
          return;
        }
      }
      if (knownVersion && RELEASE_TAG.test(knownVersion)) {
        renderJoinCommands();
        return;
      }
      if (versionFetched || closed || (!cmdJoinEl && !cmdStandbyJoinEl)) return;
      versionFetched = true;
      try {
        const view = await request(versionPath);
        if (!closed && typeof view?.version === 'string' && view.version) {
          knownVersion = view.version;
          renderJoinCommands();
        }
      } catch {
        versionFetched = false;
      }
    }

    const span = (cls, text) => {
      const node = doc.createElement('span');
      if (cls) node.className = cls;
      node.textContent = text;
      return node;
    };

    function clearPollTimer() {
      if (pollTimer != null) {
        win.clearTimeout(pollTimer);
        pollTimer = null;
      }
    }

    function clearSavedTimer() {
      if (savedTimer != null) {
        win.clearTimeout(savedTimer);
        savedTimer = null;
      }
    }

    function scheduleNextPoll() {
      clearPollTimer();
      if (closed || unsupported) return;
      const onPage = page() === 'ha';
      if (!onPage && state && state.enabled !== true) return;
      const delay = onPage ? PAGE_POLL_MS : ALERT_POLL_MS;
      pollTimer = win.setTimeout(() => {
        pollTimer = null;
        if (closed || unsupported) return;
        if (doc.hidden || saving) {
          scheduleNextPoll();
          return;
        }
        void refresh();
      }, delay);
    }

    function renderPanelAlert(view) {
      if (!panelAlert) return;
      if (unsupported || !view || view.enabled !== true) {
        panelAlert.hidden = true;
        panelAlert.textContent = '';
        panelAlert.removeAttribute('data-tone');
        return;
      }
      if (view.alert === 'standby_lost') {
        panelAlert.textContent = '备机失联';
        panelAlert.removeAttribute('data-tone');
        panelAlert.hidden = false;
      } else if (view.alert === 'on_standby') {
        panelAlert.textContent = '正在备机上运行';
        panelAlert.dataset.tone = 'warning';
        panelAlert.hidden = false;
      } else {
        panelAlert.hidden = true;
        panelAlert.textContent = '';
        panelAlert.removeAttribute('data-tone');
      }
    }

    function renderBanner(view, currentNow) {
      if (!bannerEl) return;
      bannerEl.replaceChildren();
      if (view.alert === 'standby_lost') {
        bannerEl.dataset.tone = 'danger';
        const content = doc.createElement('span');
        const standbyNode = view.standby?.node;
        const mins = calcLostMinutes(view.standby, currentNow);
        if (standbyNode && mins != null) {
          content.append(doc.createTextNode('备机 '));
          const strong = doc.createElement('strong');
          strong.textContent = standbyNode;
          content.append(strong, doc.createTextNode(` 已 ${mins} 分钟没有同步。这期间主机出问题，将无法自动接管。`));
        } else if (standbyNode) {
          content.append(doc.createTextNode('备机 '));
          const strong = doc.createElement('strong');
          strong.textContent = standbyNode;
          content.append(strong, doc.createTextNode(' 已失联。这期间主机出问题，将无法自动接管。'));
        } else {
          content.textContent = '备机已失联。这期间主机出问题，将无法自动接管。';
        }
        bannerEl.append(content);
        bannerEl.hidden = false;
      } else if (view.alert === 'on_standby') {
        bannerEl.removeAttribute('data-tone');
        const content = doc.createElement('span');
        content.textContent = describeOnStandbyBanner(view.events);
        bannerEl.append(content);
        bannerEl.hidden = false;
      } else {
        bannerEl.removeAttribute('data-tone');
        bannerEl.hidden = true;
      }
    }

    function renderActive(view) {
      if (!activeEl) return;
      const node = view.active?.node || '—';
      const nodes = [span('ha-node', node)];
      const subParts = [];
      if (view.active?.node && view.self && view.active.node === view.self) {
        subParts.push('本机');
      }
      const sinceText = formatLocalTime(view.active?.since);
      if (sinceText) subParts.push(`自 ${sinceText}`);
      if (subParts.length) nodes.push(span('ha-sub', subParts.join(' · ')));
      // Why the copy is not being kept up to date, when something is wrong.
      if (view.active?.problem) nodes.push(span('ha-warn', String(view.active.problem)));
      activeEl.replaceChildren(...nodes);
    }

    function renderStandby(view, currentNow) {
      if (!standbyInfoEl) return;
      const standby = view.standby;
      if (!standby) {
        standbyInfoEl.replaceChildren(span('ha-sub', '还没有备机加入'));
        if (standbyJoinEl) standbyJoinEl.hidden = false;
        return;
      }
      if (standbyJoinEl) standbyJoinEl.hidden = true;
      const nodes = [span('ha-node', standby.node || '—')];
      const version = standby.version || '';
      const mismatch = standby.version_mismatch === true;
      let versionMerged = false;

      if (standby.status === 'ok') {
        const lag = toFiniteNonNegative(standby.lag_seconds);
        const text = Number.isFinite(lag)
          ? `同步正常 · 落后 ${Math.round(lag)} 秒`
          : '同步正常';
        nodes.push(span('ha-ok', text));
      } else if (standby.status === 'lagging') {
        const lag = toFiniteNonNegative(standby.lag_seconds);
        const text = Number.isFinite(lag)
          ? `同步落后 ${Math.round(lag)} 秒`
          : '同步落后';
        nodes.push(span('ha-warn', text));
      } else if (standby.status === 'lost') {
        const mins = calcLostMinutes(standby, currentNow);
        const pill = span('status-dot-pill', mins != null ? `失联 ${mins} 分钟` : '失联');
        pill.dataset.tone = 'danger';
        nodes.push(pill);
        const lastSyncText = formatLocalTime(standby.last_sync_at);
        if (lastSyncText) {
          if (version && !mismatch) {
            nodes.push(span('ha-sub', `最后同步 ${lastSyncText} · ${version}`));
            versionMerged = true;
          } else {
            nodes.push(span('ha-sub', `最后同步 ${lastSyncText}`));
          }
        }
      } else {
        nodes.push(span('ha-sub', '等待备机上报'));
      }

      if (mismatch) {
        nodes.push(span('status-dot-pill', version ? `版本不一致 ${version}` : '版本不一致'));
      } else if (version && !versionMerged) {
        nodes.push(span('ha-sub', version));
      }
      standbyInfoEl.replaceChildren(...nodes);
    }

    function renderData(view, currentNow) {
      if (!dataEl) return;
      const age = formatRelativeAge(view.data?.last_base_at, currentNow);
      const baseText = age ? `最近底库 ${age}` : '最近底库 —';
      const uploadText = `今日上传 ${formatUploadedBytes(view.data?.uploaded_today_bytes)}`;
      dataEl.replaceChildren(span('', baseText), span('ha-sub', uploadText));
    }

    function renderTakeover(view) {
      if (!takeoverNoteEl) return;
      const onHome = !view.home || view.active?.node === view.home;
      takeoverNoteEl.textContent = onHome
        ? TAKEOVER_NORMAL_NOTE
        : `在主机 ${view.home} 上运行即可切回。数据不丢，中断约 1 分钟。`;
    }

    function renderEvents(view) {
      if (!eventsBlockEl || !eventsListEl) return;
      const events = Array.isArray(view.events) ? view.events : [];
      if (!events.length) {
        eventsBlockEl.hidden = true;
        eventsListEl.replaceChildren();
        return;
      }
      const items = events.map(ev => {
        const li = doc.createElement('li');
        const timeEl = doc.createElement('time');
        timeEl.textContent = formatLocalTime(ev?.at) || '—';
        if (ev?.at) timeEl.dateTime = String(ev.at);
        const desc = span('', describeEvent(ev));
        const gap = span('ha-gap', formatDowntime(ev?.kind, ev?.downtime_seconds));
        li.append(timeEl, desc, gap);
        return li;
      });
      eventsListEl.replaceChildren(...items);
      eventsBlockEl.hidden = false;
    }

    function render(view) {
      state = view;
      renderJoinCommands();
      renderPanelAlert(view);
      if (loadingEl) loadingEl.hidden = true;
      if (errorEl) {
        errorEl.textContent = '';
        errorEl.hidden = true;
      }
      if (!view || view.enabled !== true) {
        autoPendingEl.hidden = true;
        if (disabledBox) disabledBox.hidden = false;
        if (enabledBox) enabledBox.hidden = true;
        return;
      }
      if (disabledBox) disabledBox.hidden = true;
      if (enabledBox) enabledBox.hidden = false;
      const currentNow = now();
      renderBanner(view, currentNow);
      renderActive(view);
      renderStandby(view, currentNow);
      renderData(view, currentNow);
      if (autoCheckbox && !saving) {
        autoCheckbox.checked = Boolean(view.auto_failover);
        autoCheckbox.disabled = false;
      }
      autoPendingEl.hidden = view.auto_failover_pending !== true;
      if (!autoPendingEl.hidden && autoSavedEl) autoSavedEl.hidden = true;
      renderTakeover(view);
      renderEvents(view);
    }

    function handleUnsupported() {
      unsupported = true;
      clearPollTimer();
      clearSavedTimer();
      if (menuButton) menuButton.hidden = true;
      renderPanelAlert(null);
      if (loadingEl) loadingEl.hidden = true;
      if (disabledBox) disabledBox.hidden = true;
      if (enabledBox) enabledBox.hidden = true;
      if (errorEl) {
        errorEl.textContent = '当前 Server 不支持主备功能。';
        errorEl.hidden = false;
      }
    }

    async function refresh() {
      if (closed || unsupported || reading || saving) return;
      reading = true;
      const expected = operation;
      try {
        const view = await request(path);
        if (closed || unsupported || expected !== operation) return;
        render(view);
      } catch (error) {
        if (closed || unsupported || expected !== operation) return;
        if (error?.status === 404) {
          handleUnsupported();
          return;
        }
        if (!state && page() === 'ha') {
          if (loadingEl) loadingEl.hidden = true;
          if (errorEl) {
            errorEl.textContent = '读取主备状态失败，请稍后重试。';
            errorEl.hidden = false;
          }
        }
      } finally {
        reading = false;
        scheduleNextPoll();
      }
    }

    autoCheckbox?.addEventListener('change', async () => {
      if (closed || unsupported || saving) return;
      const desired = autoCheckbox.checked;
      saving = true;
      const expected = ++operation;
      autoCheckbox.disabled = true;
      clearSavedTimer();
      if (autoSavedEl) autoSavedEl.hidden = true;
      if (autoErrorEl) {
        autoErrorEl.textContent = '';
        autoErrorEl.hidden = true;
      }
      try {
        await session();
        const view = await request(settingsPath, 'PUT', {auto_failover: desired}, 60000);
        if (closed || expected !== operation) return;
        saving = false;
        autoCheckbox.disabled = false;
        if (view && typeof view === 'object') {
          render(view);
        } else if (state) {
          state = {...state, auto_failover: desired};
          autoCheckbox.checked = desired;
        }
        if (autoSavedEl && view?.auto_failover_pending !== true) {
          autoSavedEl.hidden = false;
          savedTimer = win.setTimeout(() => {
            savedTimer = null;
            if (autoSavedEl) autoSavedEl.hidden = true;
          }, SAVED_BADGE_MS);
        }
      } catch (error) {
        if (closed || expected !== operation) return;
        saving = false;
        autoCheckbox.disabled = false;
        autoCheckbox.checked = Boolean(state?.auto_failover ?? !desired);
        autoPendingEl.hidden = state?.auto_failover_pending !== true;
        if (autoErrorEl) {
          autoErrorEl.textContent = error?.status === 403
            ? FORBIDDEN_SAVE
            : (error?.details?.message || GENERIC_SAVE);
          autoErrorEl.hidden = false;
        }
      } finally {
        saving = false;
        if (autoCheckbox) autoCheckbox.disabled = false;
        scheduleNextPoll();
      }
    });

    const onPage = event => {
      if (closed || unsupported) return;
      if (event.detail === 'ha') {
        void ensureVersion();
        if (state) render(state);
        void refresh();
      } else {
        clearSavedTimer();
        if (autoSavedEl) autoSavedEl.hidden = true;
        if (autoErrorEl) {
          autoErrorEl.textContent = '';
          autoErrorEl.hidden = true;
        }
        scheduleNextPoll();
      }
    };

    const onVersion = event => {
      if (closed) return;
      if (typeof event?.detail === 'string' && event.detail) {
        knownVersion = event.detail;
        renderJoinCommands();
      }
    };

    const onVisibility = () => {
      if (closed || unsupported || doc.hidden) return;
      if (page() === 'ha') void refresh();
    };

    const onPageHide = () => {
      closed = true;
      operation++;
      clearPollTimer();
      clearSavedTimer();
    };

    doc.addEventListener('dashboard:page', onPage);
    doc.addEventListener('dashboard:version', onVersion);
    doc.addEventListener('visibilitychange', onVisibility);
    win.addEventListener('pagehide', onPageHide);

    renderJoinCommands();
    if (page() === 'ha') void ensureVersion();
    void refresh();

    return {
      refresh,
      render,
      close: () => {
        onPageHide();
        doc.removeEventListener('dashboard:page', onPage);
        doc.removeEventListener('dashboard:version', onVersion);
        doc.removeEventListener('visibilitychange', onVisibility);
        win.removeEventListener('pagehide', onPageHide);
        autoPendingEl.remove();
      },
    };
  }

  const api = {
    attach,
    formatJoinCommand,
    formatLocalTime,
    formatRelativeAge,
    formatUploadedBytes,
    calcLostMinutes,
    formatDowntime,
    describeEvent,
    describeOnStandbyBanner,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  globalThis.ProbeHASettings = api;
})();
