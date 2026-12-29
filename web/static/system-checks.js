
(function(root) {
  'use strict';

  const day = 86400000;
  const setup = '404-probe-install setup-root-collector';
  const copyTimers = new WeakMap();
  const systemUpdateCooldowns = new Map();
  let runningUpdateTimer = null;
  let cooldownUpdateTimer = null;

  function clearSystemTimers() {
    if (runningUpdateTimer != null) {
      clearInterval(runningUpdateTimer);
      runningUpdateTimer = null;
    }
    if (cooldownUpdateTimer != null) {
      clearInterval(cooldownUpdateTimer);
      cooldownUpdateTimer = null;
    }
  }

  function recordSystemUpdateCooldown(agentId, nextAllowedAt) {
    if (!agentId || typeof nextAllowedAt !== 'number' || !Number.isFinite(nextAllowedAt) || nextAllowedAt <= 0) return;
    const prev = systemUpdateCooldowns.get(agentId) || 0;
    if (nextAllowedAt > prev) systemUpdateCooldowns.set(agentId, nextAllowedAt);
  }

  function getSystemUpdateCooldown(agentId) {
    if (!agentId) return 0;
    return systemUpdateCooldowns.get(agentId) || 0;
  }

  function isCooldownSkippedEntry(entry) {
    if (!entry || entry.state !== 'skipped') return false;
    const code = entry.error_code || entry.reason || '';
    return code === 'rate_limited' || code === 'system_update_cooldown';
  }

  function formatElapsedMinSec(startedAt, nowMs) {
    const totalSeconds = Math.max(0, Math.floor((nowMs - startedAt) / 1000));
    const minutes = Math.floor(totalSeconds / 60);
    const seconds = totalSeconds % 60;
    return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`;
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

  const REBOOT_CONFLICT_ERRORS = {
    reboot_offline: '设备离线，不能重启',
    reboot_paused: '监控已暂停，不能重启',
    reboot_server_local: 'Server 本机不能从面板重启',
    reboot_not_allowed: '未允许面板更新和重启',
    reboot_not_available: '未开启系统更新能力，不能重启',
    reboot_unsupported: '当前 Agent 不支持面板重启',
    reboot_busy: '系统更新或重启正在进行',
    reboot_not_required: '机器已经不需要重启',
  };

  const REBOOT_BLOCKED_TOOLTIPS = {
    paused: '监控已暂停，无法从面板重启',
    offline: '设备离线，无法从面板重启',
    server_local: 'Server 本机不能从面板重启',
    not_allowed: '未允许面板更新和重启',
    not_available: '未开启系统更新能力，无法从面板重启',
    unsupported: '当前 Agent 不支持面板重启',
    busy: '系统更新或重启正在进行',
  };

  function rebootBlockedTooltip(code) {
    const c = typeof code === 'string' ? code.trim() : '';
    if (!c) return '';
    if (Object.hasOwn(REBOOT_BLOCKED_TOOLTIPS, c)) return REBOOT_BLOCKED_TOOLTIPS[c];
    return '当前无法从面板重启';
  }

  function isPVEHostAgent(agent) {
    if (!agent || typeof agent !== 'object') return false;
    if (agent.hypervisor === 'pve' || agent.system_update?.hypervisor === 'pve' || agent.system_checks?.hypervisor === 'pve') {
      return true;
    }
    const pkgs = agent.system_checks?.reboot_packages;
    if (Array.isArray(pkgs)) {
      return pkgs.some(pkg => typeof pkg === 'string' && (pkg.startsWith('proxmox-kernel') || pkg.startsWith('pve-kernel')));
    }
    return false;
  }

  function estimateBootedAt(uptimeSeconds, online, lastSeenMs, nowMs) {
    if (typeof uptimeSeconds !== 'number' || !Number.isFinite(uptimeSeconds) || uptimeSeconds < 0) return 0;
    const ref = online
      ? (typeof nowMs === 'number' && Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now())
      : (typeof lastSeenMs === 'number' && Number.isFinite(lastSeenMs) && lastSeenMs > 0 ? lastSeenMs : 0);
    if (!ref) return 0;
    return ref - uptimeSeconds * 1000;
  }

  function isUpdateFailureStale(failedAt, bootedAt, upgradable) {
    if (typeof upgradable === 'number' && upgradable === 0) return true;
    if (bootedAt > 0 && typeof failedAt === 'number' && failedAt > 0 && failedAt < bootedAt) return true;
    return false;
  }

  function isRebootFailureStale(failedAt, bootedAt) {
    return bootedAt > 0 && typeof failedAt === 'number' && failedAt > 0 && failedAt < bootedAt;
  }

  function panelUpdateFailure(entry, formatError) {
    const reason = entry.failure_reason;
    const packages = Array.isArray(reason?.packages) ? reason.packages : [];
    const first = packages[0];
    const name = packages.length > 1 ? `${first} 等 ${packages.length} 个` : first;
    let detail = formatError(entry.error_code);
    if (reason?.category === 'lock') detail = '系统正在进行其他更新';
    if (first && reason?.category === 'install') detail = `安装 ${name} 出错`;
    if (first && reason?.category === 'download') detail = `${name} 下载失败${reason.detail ? `：${reason.detail}` : ''}`;
    const count = entry.upgraded_count ?? 0;
    return count > 0
      ? {state: 'partial', tone: 'warn', text: `部分成功（装了 ${count} 个，${detail}）`}
      : {state: 'failed', tone: 'danger', text: `失败（${detail}）`};
  }

  function resolveLastUpdateResult(panelEntry, hostUpdate, {bootedAt = 0, upgradable = null, errText = null, mode = 'detail'} = {}) {
    const formatErr = typeof errText === 'function' ? errText : (c => c || '更新失败');
    const panelActive = Boolean(panelEntry && (panelEntry.state === 'running' || panelEntry.state === 'requested'));
    const panelTs = panelEntry ? (panelEntry.finished_at || panelEntry.started_at || panelEntry.requested_at || 0) : 0;
    const hostTs = hostUpdate && typeof hostUpdate.finished_at === 'number' && hostUpdate.finished_at > 0 ? hostUpdate.finished_at : 0;

    if (!panelActive && hostTs > 0 && hostTs > panelTs) {
      const sourceLabel = hostUpdate.source === 'auto' ? '自动' : '手动';
      const at = formatBaselineTime(hostUpdate.finished_at);
      const count = hostUpdate.upgraded_count ?? 0;
      if (hostUpdate.failed) {
        const stale = isUpdateFailureStale(hostTs, bootedAt, upgradable);
        return {
          kind: 'host',
          state: 'failed',
          stale,
          tone: stale ? 'muted' : 'danger',
          text: `失败（${count}）· ${at} · ${sourceLabel}`,
          timestamp: hostTs,
        };
      }
      return {
        kind: 'host',
        state: 'succeeded',
        stale: false,
        tone: 'ok',
        text: `成功（${count}）· ${at} · ${sourceLabel}`,
        timestamp: hostTs,
      };
    }

    if (!panelEntry || !panelEntry.state) return null;
    const state = panelEntry.state;
    if (state === 'running' || state === 'requested') {
      return mode === 'list' ? {kind: 'panel', state, stale: false, tone: 'accent', text: '更新中', timestamp: panelTs} : null;
    }
    const ts = panelEntry.finished_at || panelEntry.started_at || 0;
    const atSuffix = ts ? ` · ${formatBaselineTime(ts)}` : '';
    if (state === 'succeeded') {
      return {
        kind: 'panel',
        state,
        stale: false,
        tone: 'ok',
        text: mode === 'list'
          ? `成功（${panelEntry.upgraded_count ?? 0}）${atSuffix}`
          : `成功（${panelEntry.upgraded_count ?? 0} 个）${atSuffix}`,
        timestamp: panelTs,
      };
    }
    if (state === 'failed') {
      const stale = isUpdateFailureStale(panelTs, bootedAt, upgradable);
      const failure = panelUpdateFailure(panelEntry, formatErr);
      return {
        kind: 'panel',
        state: failure.state,
        stale,
        tone: stale ? 'muted' : failure.tone,
        text: failure.text + (mode === 'detail' ? atSuffix : ''),
        timestamp: panelTs,
      };
    }
    if (state === 'skipped') {
      return {
        kind: 'panel',
        state,
        stale: false,
        tone: 'muted',
        text: mode === 'list'
          ? `已跳过（${formatErr(panelEntry.error_code)}）`
          : `已跳过（${formatErr(panelEntry.error_code)}）${atSuffix}`,
        timestamp: panelTs,
      };
    }
    if (state === 'unknown') {
      return {kind: 'panel', state, stale: false, tone: 'warn', text: '结果未知', timestamp: panelTs};
    }
    return mode === 'list' ? {kind: 'panel', state, stale: false, tone: '', text: state, timestamp: panelTs} : null;
  }

  function rebootConflictText(code) {
    const c = typeof code === 'string' ? code.trim() : '';
    if (c && Object.hasOwn(REBOOT_CONFLICT_ERRORS, c)) return REBOOT_CONFLICT_ERRORS[c];
    return c ? `现在不能重启（${c}）` : '现在不能重启';
  }

  function formatRebootStatus(reboot, online, bootedAt = 0) {
    if (!reboot || typeof reboot !== 'object' || !reboot.state) return null;
    const state = reboot.state;
    const code = typeof reboot.error_code === 'string' ? reboot.error_code.trim() : '';
    if (state === 'requested' || state === 'rebooting') {
      return {text: '重启中…', tone: 'neutral', state, stale: false};
    }
    if (state === 'succeeded') {
      const at = reboot.finished_at ? formatBaselineTime(reboot.finished_at) : '';
      return {text: at ? `上次重启：成功 · ${at}` : '上次重启：成功', tone: 'ok', state, stale: false};
    }
    if (state === 'timeout') {
      return online
        ? {text: '上次重启未完成', tone: 'muted', state, stale: false}
        : {text: '重启后未恢复连接', tone: 'danger', state, stale: false};
    }
    if (state === 'rejected') {
      return {
        text: code === 'not_required'
          ? '上次重启被拒绝：已不需要重启'
          : (code ? `上次重启被拒绝（${code}）` : '上次重启被拒绝'),
        tone: 'muted',
        state,
        stale: false,
      };
    }
    if (state === 'failed') {
      const failedAt = reboot.finished_at || reboot.acked_at || reboot.requested_at || 0;
      const stale = isRebootFailureStale(failedAt, bootedAt);
      const tone = stale ? 'muted' : 'danger';
      if (code === 'no_response') return {text: '上次重启失败：Agent 没有响应', tone, state, stale};
      if (code === 'updater_failed') return {text: '上次重启失败：无法安排重启', tone, state, stale};
      return {text: code ? `上次重启失败（${code}）` : '上次重启失败', tone, state, stale};
    }
    return null;
  }

  function formatHistoryRebootNote(reboot) {
    if (!reboot || typeof reboot !== 'object' || !reboot.state) return '';
    if (reboot.state === 'succeeded') return '已重启';
    if (reboot.state === 'timeout') return '重启后未恢复连接';
    return '重启未完成';
  }
  const BASELINE_DISABLED_REASONS = new Set([
    '', 'disabled', 'not_enabled', 'not_collected',
    'root_collection_disabled', 'root_disabled', 'unsupported',
  ]);
  const BASELINE_ERROR_CATEGORIES = {
    passwd: '用户列表', ssh_keys: 'SSH 密钥', ports: '监听端口',
    sudo_members: 'sudo 成员', sudoers_files: 'sudoers 文件',
  };
  const BASELINE_ERROR_REASONS = {
    timeout: '超时', too_large: '超出上限', not_found: '找不到', read_failed: '读取失败',
    not_regular: '不是普通文件', unsafe_path: '链接超出允许的路径',
  };
  const BASELINE_VERBS = {added: '新增', removed: '删除', modified: '修改'};
  const BASELINE_GROUP_ORDER = ['sudo', 'wheel', 'admin'];
  const statusText = {
    ok: '正常', disabled: '未开启', unsupported: '不支持',
    not_installed: '未安装', not_running: '未运行', error: '采集出错'
  };
  const virtNames = {none: '物理机', kvm: 'KVM', qemu: 'QEMU', lxc: 'LXC', 'lxc-libvirt': 'LXC'};
  const virtualization = value => virtNames[value] || value || '未知';

  function element(doc, tag, classes, text) {
    const node = doc.createElement(tag);
    if (classes) node.className = classes;
    if (text != null) node.textContent = text;
    return node;
  }

  function shortFingerprint(fp) {
    const text = String(fp ?? '');
    const chars = Array.from(text);
    return chars.length > 16 ? chars.slice(0, 16).join('') + '…' : text;
  }

  function shortSHA256(hash) {
    const text = String(hash ?? '');
    return Array.from(text).slice(0, 12).join('');
  }

  function isDisabledBaselineReason(reason) {
    return BASELINE_DISABLED_REASONS.has(String(reason ?? '').trim());
  }

  // Reason codes come from the Agent as "category:reason" pairs joined by commas,
  // or as a whole-snapshot code. Always returns plain text; callers must not use innerHTML.
  function describeBaselineError(reason) {
    const raw = String(reason ?? '').trim();
    if (!raw) return '采集出错';
    if (raw === 'too_large') return '采集出错：快照超出上限';
    if (raw === 'invalid_export') return '采集出错：导出文件损坏';
    const parts = raw.split(',').map(part => part.trim());
    const items = [];
    for (const part of parts) {
      const [category, why, ...extra] = part.split(':');
      if (extra.length || !Object.hasOwn(BASELINE_ERROR_CATEGORIES, category)
        || !Object.hasOwn(BASELINE_ERROR_REASONS, why)) {
        return `采集出错（原因代码：${raw}）`;
      }
      items.push(BASELINE_ERROR_CATEGORIES[category] + BASELINE_ERROR_REASONS[why]);
    }
    return `采集出错：${items.join('、')}`;
  }

  function formatBaselineTime(value) {
    if (!value) return '未知';
    const d = new Date(value);
    if (!Number.isFinite(d.getTime())) return '未知';
    const p = n => String(n).padStart(2, '0');
    return (d.getFullYear() !== new Date().getFullYear() ? d.getFullYear() + '-' : '') +
      p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
  }

  function baselineChangeTone(change) {
    return change === 'removed' ? 'muted' : 'warning';
  }

  function formatBaselineChange(entry) {
    const kind = entry?.kind || '';
    const change = entry?.change || 'added';
    const verb = BASELINE_VERBS[change] || change;
    const item = entry?.item;
    if (kind === 'ssh_key') {
      const user = String(item?.user ?? '');
      const type = String(item?.type ?? '');
      const fp = shortFingerprint(item?.fingerprint);
      const comment = String(item?.comment ?? '');
      return `${verb} SSH 密钥：${user} · ${type} · ${fp}${comment ? `（${comment}）` : ''}`;
    }
    if (kind === 'port') {
      const proto = String(item?.protocol ?? '');
      const port = item?.port != null ? String(item.port) : '';
      const procs = Array.isArray(item?.processes) ? item.processes.filter(Boolean).map(String) : [];
      return `${verb}监听端口：${proto} ${port}${procs.length ? `（${procs.join('、')}）` : ''}`;
    }
    if (kind === 'uid0') {
      const user = typeof item === 'string' ? item : String(item?.user ?? item?.name ?? '');
      return `${verb} UID 0 用户：${user}`;
    }
    if (kind === 'sudo_member') {
      const group = String(item?.group ?? '');
      const user = String(item?.user ?? '');
      return `${verb} ${group} 组成员：${user}`;
    }
    if (kind === 'sudoers_file') {
      const filePath = String(item?.path ?? '');
      return `${verb} sudoers 文件：${filePath}`;
    }
    return `${verb} ${kind}：${typeof item === 'string' ? item : JSON.stringify(item ?? '')}`;
  }

  function renderBaselineChange(doc, entry) {
    const kind = entry?.kind || '';
    const change = entry?.change || 'added';
    const verb = BASELINE_VERBS[change] || change;
    const item = entry?.item;
    const row = element(doc, 'li', 'sb-change-item');
    row.dataset.kind = kind;
    row.dataset.change = change;
    row.dataset.tone = baselineChangeTone(change);
    const verbNode = element(doc, 'span', 'sb-change-verb', verb);
    verbNode.dataset.change = change;
    verbNode.dataset.tone = baselineChangeTone(change);
    row.append(verbNode);
    const val = text => element(doc, 'code', 'sb-val', String(text ?? ''));
    if (kind === 'ssh_key') {
      const fullFp = String(item?.fingerprint ?? '');
      const fpNode = element(doc, 'code', 'sb-val sb-fp', shortFingerprint(fullFp));
      if (fullFp) fpNode.title = fullFp;
      row.append(doc.createTextNode(' SSH 密钥：'), val(item?.user), doc.createTextNode(' · '), val(item?.type), doc.createTextNode(' · '), fpNode);
      const comment = String(item?.comment ?? '');
      if (comment) {
        row.append(doc.createTextNode('（'), element(doc, 'span', 'sb-comment', comment), doc.createTextNode('）'));
      }
    } else if (kind === 'port') {
      const proto = String(item?.protocol ?? '');
      const port = item?.port != null ? String(item.port) : '';
      const procs = Array.isArray(item?.processes) ? item.processes.filter(Boolean).map(String) : [];
      row.append(doc.createTextNode('监听端口：'), val(`${proto} ${port}`));
      if (procs.length) {
        row.append(doc.createTextNode('（'));
        procs.forEach((proc, idx) => {
          if (idx > 0) row.append(doc.createTextNode('、'));
          row.append(val(proc));
        });
        row.append(doc.createTextNode('）'));
      }
    } else if (kind === 'uid0') {
      const user = typeof item === 'string' ? item : String(item?.user ?? item?.name ?? '');
      row.append(doc.createTextNode(' UID 0 用户：'), val(user));
    } else if (kind === 'sudo_member') {
      row.append(doc.createTextNode(' '), val(item?.group), doc.createTextNode(' 组成员：'), val(item?.user));
    } else if (kind === 'sudoers_file') {
      row.append(doc.createTextNode(' sudoers 文件：'), val(item?.path));
    } else {
      row.append(doc.createTextNode(` ${kind}：`), val(typeof item === 'string' ? item : JSON.stringify(item ?? '')));
    }
    return row;
  }

  function baselineHoverLines(changes, changeCount, limit = 5) {
    const list = Array.isArray(changes) ? changes : [];
    const total = Math.max(Number.isFinite(changeCount) ? changeCount : 0, list.length);
    const shown = list.slice(0, limit);
    const lines = shown.map(formatBaselineChange);
    const remaining = total - shown.length;
    if (remaining > 0) lines.push(`还有 ${remaining} 项`);
    return lines.length ? lines : ['安全基线变化'];
  }

  function copyCommandWithFeedback(doc, button, text) {
    const win = doc.defaultView || root;
    const prev = copyTimers.get(button);
    const baseLabel = prev?.label || button.textContent || '复制';
    if (prev) win.clearTimeout(prev.timer);
    const finish = ok => {
      button.textContent = ok ? '已复制' : '复制失败';
      const timer = win.setTimeout(() => {
        button.textContent = baseLabel;
        copyTimers.delete(button);
      }, 1500);
      copyTimers.set(button, {label: baseLabel, timer});
    };
    const clipboard = win.navigator?.clipboard;
    if (!clipboard?.writeText) {
      finish(false);
      return;
    }
    Promise.resolve(clipboard.writeText(text)).then(() => finish(true), () => finish(false));
  }

  function pill(doc, text, tone) {
    const node = element(doc, 'span', 'system-pill', text);
    if (tone) node.dataset.tone = tone;
    return node;
  }

  function badges(doc, agent) {
    return root.DashboardModel.systemBadges(agent).map(([text, tone]) => pill(doc, text, tone));
  }

  async function writeIgnore(id, kind, item, ignored) {
    const session = await root.AgentState.fetchJSON('/api/v1/web/session', {fetcher: root.fetch});
    if (!session.csrf_token) throw new Error('会话已失效');
    return root.Management.write('/api/v1/web/agents/' + encodeURIComponent(id) + '/system-check-ignores', {
      method: ignored ? 'DELETE' : 'PUT', csrf: session.csrf_token, payload: {kind, item},
    });
  }

  function renderBaselineInventory(doc, current) {
    const wrap = element(doc, 'div', 'sb-inventory-groups');
    if (!current || typeof current !== 'object') {
      wrap.append(element(doc, 'p', 'details-note sb-inventory-empty', '暂无当前清单数据'));
      return wrap;
    }
    const groupBox = (key, title, count) => {
      const box = element(doc, 'div', 'sb-inventory-group');
      box.dataset.group = key;
      const head = element(doc, 'h3', 'sb-inventory-heading');
      head.textContent = `${title}（${count}）`;
      box.append(head);
      wrap.append(box);
      return box;
    };
    const appendEmpty = box => box.append(element(doc, 'p', 'details-note sb-inventory-empty', '无'));

    const sshKeys = Array.isArray(current.ssh_keys) ? current.ssh_keys : [];
    const sshBox = groupBox('ssh_keys', 'SSH 密钥', sshKeys.length);
    if (!sshKeys.length) appendEmpty(sshBox);
    else {
      const ul = element(doc, 'ul', 'sb-inventory-list');
      for (const item of sshKeys) {
        const li = element(doc, 'li', 'sb-inventory-item');
        li.append(
          element(doc, 'code', 'sb-val', String(item?.user ?? '')),
          doc.createTextNode(' · '),
          element(doc, 'code', 'sb-val', String(item?.type ?? '')),
          doc.createTextNode(' · '),
          element(doc, 'code', 'sb-val sb-fp-full', String(item?.fingerprint ?? ''))
        );
        const comment = String(item?.comment ?? '');
        if (comment) {
          li.append(doc.createTextNode(' · '), element(doc, 'span', 'sb-comment', comment));
        }
        ul.append(li);
      }
      sshBox.append(ul);
    }

    const ports = Array.isArray(current.ports) ? current.ports : [];
    const portBox = groupBox('ports', '监听端口', ports.length);
    if (!ports.length) appendEmpty(portBox);
    else {
      const ul = element(doc, 'ul', 'sb-inventory-list');
      for (const item of ports) {
        const li = element(doc, 'li', 'sb-inventory-item');
        const proto = String(item?.protocol ?? '');
        const port = item?.port != null ? String(item.port) : '';
        li.append(element(doc, 'code', 'sb-val', `${proto} ${port}`));
        const procs = Array.isArray(item?.processes) ? item.processes.filter(Boolean).map(String) : [];
        if (procs.length) {
          li.append(doc.createTextNode(' · '));
          procs.forEach((proc, idx) => {
            if (idx > 0) li.append(doc.createTextNode('、'));
            li.append(element(doc, 'code', 'sb-val', proc));
          });
        }
        ul.append(li);
      }
      portBox.append(ul);
    }

    const uid0 = Array.isArray(current.uid0) ? current.uid0 : [];
    const uid0Box = groupBox('uid0', 'UID 0 用户', uid0.length);
    if (!uid0.length) appendEmpty(uid0Box);
    else {
      const ul = element(doc, 'ul', 'sb-inventory-list sb-inventory-inline');
      for (const entry of uid0) {
        const user = typeof entry === 'string' ? entry : String(entry?.user ?? entry?.name ?? '');
        const li = element(doc, 'li', 'sb-inventory-item');
        li.append(element(doc, 'code', 'sb-val', user));
        ul.append(li);
      }
      uid0Box.append(ul);
    }

    const sudoMembers = Array.isArray(current.sudo_members) ? current.sudo_members : [];
    const sudoBox = groupBox('sudo_members', 'sudo / wheel / admin 成员', sudoMembers.length);
    if (!sudoMembers.length) appendEmpty(sudoBox);
    else {
      const byGroup = new Map();
      for (const m of sudoMembers) {
        const group = String(m?.group ?? '');
        const user = String(m?.user ?? '');
        if (!byGroup.has(group)) byGroup.set(group, []);
        byGroup.get(group).push(user);
      }
      const groupNames = [...byGroup.keys()].sort((a, b) => {
        const ia = BASELINE_GROUP_ORDER.indexOf(a);
        const ib = BASELINE_GROUP_ORDER.indexOf(b);
        if (ia !== -1 || ib !== -1) return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
        return a.localeCompare(b);
      });
      const ul = element(doc, 'ul', 'sb-inventory-list');
      for (const group of groupNames) {
        const li = element(doc, 'li', 'sb-inventory-item');
        li.append(element(doc, 'code', 'sb-val', group), doc.createTextNode('：'));
        const users = byGroup.get(group) || [];
        users.forEach((user, idx) => {
          if (idx > 0) li.append(doc.createTextNode('、'));
          li.append(element(doc, 'code', 'sb-val', user));
        });
        ul.append(li);
      }
      sudoBox.append(ul);
    }

    const sudoersFiles = Array.isArray(current.sudoers_files) ? current.sudoers_files : [];
    const sudoersBox = groupBox('sudoers_files', 'sudoers 文件', sudoersFiles.length);
    if (!sudoersFiles.length) appendEmpty(sudoersBox);
    else {
      const ul = element(doc, 'ul', 'sb-inventory-list');
      for (const item of sudoersFiles) {
        const li = element(doc, 'li', 'sb-inventory-item');
        const fullHash = String(item?.sha256 ?? '');
        const hashNode = element(doc, 'code', 'sb-val sb-sha', shortSHA256(fullHash));
        if (fullHash) hashNode.title = fullHash;
        li.append(element(doc, 'code', 'sb-val', String(item?.path ?? '')), doc.createTextNode(' · '), hashNode);
        ul.append(li);
      }
      sudoersBox.append(ul);
    }
    return wrap;
  }

  function renderSecurityBaselineSection(doc, agent, options = {}) {
    const sb = agent?.security_baseline || {status: 'unavailable', reason: 'not_collected'};
    const status = sb.status || 'unavailable';
    const changes = Array.isArray(sb.changes) ? sb.changes : [];
    const changeCount = Number.isFinite(sb.change_count) ? sb.change_count : changes.length;
    const digest = sb.snapshot_digest || '';
    const cache = options.baselineCache || null;
    const cacheKey = `${agent?.agent_id || ''}:${digest}`;
    const cachedDetail = cache && cache.get(cacheKey) || null;
    const readDetail = options.readSecurityBaseline || (id =>
      root.AgentState.fetchJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/security-baseline`, {fetcher: root.fetch}));
    let detailRequest;
    function loadDetail() {
      const existing = cache?.get(cacheKey);
      if (existing) return Promise.resolve(existing);
      detailRequest ||= Promise.resolve().then(() => readDetail(agent.agent_id)).then(detail => {
        if (detail && (!detail.snapshot_digest || detail.snapshot_digest === digest)) cache?.set(cacheKey, detail);
        return detail;
      }).finally(() => { detailRequest = null; });
      return detailRequest;
    }

    const box = element(doc, 'section', 'details-box sb-section');
    box.id = 'system-security-baseline';
    box.dataset.section = 'security-baseline';
    box.dataset.status = status;

    const heading = element(doc, 'div', 'details-box-head');
    heading.append(element(doc, 'h2', '', '安全基线'));
    // Change rows go into a two-column table; the cells keep the same text as the list item.
    const changeRow = entry => {
      const item = renderBaselineChange(doc, entry);
      const row = element(doc, 'tr', item.className);
      Object.assign(row.dataset, item.dataset);
      const verb = element(doc, 'td', 'sb-change-cell-verb');
      verb.append(item.firstChild);
      const rest = element(doc, 'td');
      rest.append(...item.childNodes);
      row.append(verb, rest);
      return row;
    };
    if (status === 'changed') heading.append(pill(doc, '安全基线变化', 'danger'));
    else if (status === 'ok') heading.append(pill(doc, '正常', 'ok'));
    else if (status === 'stale') heading.append(pill(doc, '数据已过期', 'warning'));
    box.append(heading);
    if (sb.collection_status === 'error' && ['ok', 'changed', 'stale'].includes(status)) {
      box.append(element(doc, 'div', 'sb-status-error', describeBaselineError(sb.reason)));
    }

    const statusRow = element(doc, 'div', 'sb-status-row');
    if (status === 'ok') {
      statusRow.append(element(doc, 'span', 'sb-status-text',
        `正常 · 最后采集 ${formatBaselineTime(sb.snapshot_at)}`));
      box.append(statusRow);
    } else if (status === 'changed') {
      const countText = element(doc, 'span', 'sb-status-changed', `有 ${changeCount} 项变化`);
      const ackBtn = element(doc, 'button', 'sb-ack-btn', '知道了');
      ackBtn.type = 'button';
      ackBtn.dataset.focusKey = 'security-baseline-ack';
      const feedback = element(doc, 'span', 'sb-ack-feedback', options.baselineFeedback || '');
      feedback.setAttribute('role', 'status');
      feedback.setAttribute('aria-live', 'polite');
      ackBtn.addEventListener('click', async () => {
        if (ackBtn.disabled) return;
        ackBtn.disabled = true;
        feedback.textContent = '';
        try {
          if (!options.acknowledgeSecurityBaseline) throw new Error('暂不支持确认操作');
          const res = await options.acknowledgeSecurityBaseline(agent.agent_id, digest);
          if (res && !res.ok) {
            feedback.textContent = res.message || '操作失败，请稍后重试';
          }
        } catch {
          feedback.textContent = '操作失败，请稍后重试';
        } finally {
          if (ackBtn.isConnected) ackBtn.disabled = false;
        }
      });
      statusRow.append(countText, ackBtn, feedback);
      box.append(statusRow);

      const changeTable = element(doc, 'table', 'sys-table sb-change-table');
      const headRow = element(doc, 'tr');
      for (const label of ['变化', '内容']) {
        const th = element(doc, 'th', '', label);
        th.scope = 'col';
        headRow.append(th);
      }
      const thead = element(doc, 'thead');
      thead.append(headRow);
      const listEl = element(doc, 'tbody', 'sb-change-list');
      const initialChanges = cachedDetail && Array.isArray(cachedDetail.changes) ? cachedDetail.changes : changes;
      for (const item of initialChanges) listEl.append(changeRow(item));
      changeTable.append(thead, listEl);
      box.append(changeTable);

      // When summary changes are truncated at 20, fetch the full change list for the detail view.
      if (changeCount > initialChanges.length && agent?.agent_id) {
        const loadingNote = element(doc, 'p', 'details-note sb-changes-loading', `正在加载全部 ${changeCount} 项变化…`);
        box.append(loadingNote);
        loadDetail().then(detail => {
          if (!listEl.isConnected) return;
          loadingNote.remove();
          if (Array.isArray(detail?.changes)) {
            listEl.replaceChildren(...detail.changes.map(changeRow));
          }
        }, () => {
          if (loadingNote.isConnected) loadingNote.textContent = `还有 ${changeCount - initialChanges.length} 项变化，加载失败`;
        });
      }
    } else if (status === 'pending') {
      statusRow.append(element(doc, 'span', 'details-note sb-status-text', '等待首次采集'));
      box.append(statusRow);
    } else if (status === 'stale') {
      statusRow.append(element(doc, 'span', 'details-note sb-status-text',
        `数据已过期 · 最后采集 ${formatBaselineTime(sb.snapshot_at)}`));
      box.append(statusRow);
    } else {
      const reason = String(sb.reason ?? '').trim();
      if (status === 'error' || sb.collection_status === 'error' || (reason && !isDisabledBaselineReason(reason))) {
        statusRow.append(element(doc, 'span', 'sb-status-error', describeBaselineError(reason)));
        box.append(statusRow);
      } else {
        statusRow.append(element(doc, 'span', 'details-note sb-status-text', '未开启'));
        box.append(statusRow);
        const setupRow = element(doc, 'div', 'sb-setup-row');
        setupRow.append(element(doc, 'span', 'details-note', '在这台机器上以 root 运行：'));
        const cmdRow = element(doc, 'div', 'sb-cmd-row');
        const cmdCode = element(doc, 'code', '', setup);
        cmdCode.dataset.root = 'true';
        const copyBtn = element(doc, 'button', 'sb-cmd-copy', '复制');
        copyBtn.type = 'button';
        copyBtn.setAttribute('aria-label', '复制命令 ' + setup);
        copyBtn.addEventListener('click', () => copyCommandWithFeedback(doc, copyBtn, setup));
        cmdRow.append(cmdCode, copyBtn);
        setupRow.append(cmdRow);
        box.append(setupRow);
      }
    }

    if (sb.skipped_count > 0) {
      const skipped = element(doc, 'details', 'sb-inventory sb-skipped');
      const summary = element(doc, 'summary', '', `跳过了 ${sb.skipped_count} 个读不了的文件`);
      const body = element(doc, 'div', 'sb-inventory-body');
      skipped.append(summary, body);
      box.append(skipped);
      let loaded = false;
      skipped.addEventListener('toggle', async () => {
        if (!skipped.open || loaded) return;
        loaded = true;
        body.textContent = '正在加载跳过的文件…';
        try {
          const detail = await loadDetail();
          const entries = detail?.current?.skipped || [];
          const list = element(doc, 'ul', 'sb-change-list');
          for (const entry of entries) {
            const reason = BASELINE_ERROR_REASONS[entry.reason] || '读取失败';
            list.append(element(doc, 'li', 'sb-change-item', `${entry.user} · ${entry.path} · ${reason}`));
          }
          body.replaceChildren(list);
          if (entries.length < sb.skipped_count) body.append(element(doc, 'p', 'details-note', `已列出前 ${entries.length} 个文件`));
        } catch {
          body.textContent = '加载失败，收起后可重试';
          loaded = false;
        }
      });
    }
    if (sb.truncated) box.append(element(doc, 'div', 'details-note', `超过上限，只比对了前 ${sb.truncated_count ?? 0} 项`));

    if (status === 'ok' || status === 'changed' || status === 'stale') {
      const details = element(doc, 'details', 'sb-inventory');
      const summary = element(doc, 'summary', '', '当前清单');
      const body = element(doc, 'div', 'sb-inventory-body');
      details.append(summary, body);
      let loaded = false;
      let loading = false;

      function populate(detail) {
        loaded = true;
        body.replaceChildren(renderBaselineInventory(doc, detail?.current));
      }

      async function loadInventory() {
        if (loaded || loading || !agent?.agent_id) return;
        const existing = cache && cache.get(cacheKey);
        if (existing) {
          populate(existing);
          return;
        }
        loading = true;
        body.replaceChildren(element(doc, 'p', 'details-note sb-inventory-loading', '正在加载当前清单…'));
        try {
          const detail = await loadDetail();
          if (!body.isConnected) return;
          populate(detail);
        } catch {
          if (!body.isConnected) return;
          const errRow = element(doc, 'div', 'sb-inventory-error');
          errRow.append(element(doc, 'span', '', '加载失败，请重试'));
          const retryBtn = element(doc, 'button', 'sb-inventory-retry', '重试');
          retryBtn.type = 'button';
          retryBtn.addEventListener('click', () => void loadInventory());
          errRow.append(retryBtn);
          body.replaceChildren(errRow);
        } finally {
          loading = false;
        }
      }

      const openState = options.inventoryOpenState || null;
      if (openState && openState.has(agent?.agent_id)) {
        details.open = true;
        void loadInventory();
      }
      details.addEventListener('toggle', () => {
        if (openState && agent?.agent_id) {
          if (details.open) openState.add(agent.agent_id);
          else openState.delete(agent.agent_id);
        }
        if (details.open && !loaded) void loadInventory();
      });
      box.append(details);
    }

    return box;
  }

  // One status tile per topic, in the order of the v1.8.3 design. Each click jumps to its card.
  const SYSTEM_TILES = [
    ['certificate', '证书'], ['service', '服务'], ['time', '时间同步'],
    ['dns', '本机 DNS'], ['update', '系统更新'], ['baseline', '安全基线'],
  ];
  // Time sync and local DNS share one card.
  const TILE_CARD = {certificate: 'certificate', service: 'service', time: 'clock', dns: 'clock', update: 'update', baseline: 'baseline'};
  const FLASH_MS = 1000;
  const flashTimers = new WeakMap();

  function jumpToCard(doc, page, key) {
    const card = page.querySelector(`[data-sys-card="${TILE_CARD[key]}"]`);
    if (!card) return;
    const win = doc.defaultView || root;
    const reduced = win.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches;
    card.scrollIntoView?.({behavior: reduced ? 'auto' : 'smooth', block: 'start'});
    win.clearTimeout?.(flashTimers.get(card));
    card.classList.add('sys-flash');
    flashTimers.set(card, win.setTimeout(() => card.classList.remove('sys-flash'), FLASH_MS));
  }

  function baselineSummary(agent) {
    const sb = agent?.security_baseline || {status: 'unavailable', reason: 'not_collected'};
    const status = sb.status || 'unavailable';
    if (status === 'changed') {
      const count = Number.isFinite(sb.change_count) ? sb.change_count : (sb.changes || []).length;
      return {tone: 'danger', text: `${count} 项变化`};
    }
    if (sb.collection_status === 'error') return {tone: 'warning', text: '采集出错'};
    if (status === 'ok') return {tone: 'ok', text: '无变化'};
    if (status === 'stale') return {tone: 'warning', text: '数据已过期'};
    if (status === 'pending') return {tone: 'off', text: '等待首次采集'};
    const reason = String(sb.reason ?? '').trim();
    if (status === 'error' || (reason && !isDisabledBaselineReason(reason))) return {tone: 'warning', text: '采集出错'};
    return {tone: 'off', text: '未开启'};
  }

  function systemPane(doc, agent, now, hydrate, options = {}) {
    clearSystemTimers();
    const frame = doc.createDocumentFragment();
    const checks = agent?.online ? agent.system_checks : null;
    const unsupported = checks && !checks.supported;
    const pending = checks ? '' : '暂无数据';
    const supportNote = unsupported ? statusText.unsupported : pending;
    const page = element(doc, 'div', 'sys-page');
    const header = element(doc, 'div', 'system-summary');
    const cards = element(doc, 'div', 'sys-cards');
    const pair = element(doc, 'div', 'sys-pair');
    page.append(header, cards);
    cards.append(pair);
    const note = (parent, text) => parent.append(element(doc, 'p', 'details-note', text));
    const code = text => element(doc, 'code', '', text);
    const heading = (name, ...side) => {
      const head = element(doc, 'div', 'details-box-head');
      const wrap = element(doc, 'div', 'sys-head-side');
      wrap.append(...side.filter(Boolean));
      head.append(element(doc, 'h2', '', name), wrap);
      return head;
    };
    const card = (parent, key, name, ...side) => {
      const box = element(doc, 'section', 'details-box');
      box.dataset.sysCard = key;
      box.append(heading(name, ...side));
      parent.append(box);
      return box;
    };
    const fact = (box, label, value, tone) => {
      const row = element(doc, 'div', 'details-fact');
      const content = typeof value === 'string'
        ? (tone ? pill(doc, value, tone) : element(doc, 'span', '', value)) : value;
      row.append(element(doc, 'span', 'details-label', label), content);
      box.append(row);
      return row;
    };
    const table = (box, className, columns) => {
      const node = element(doc, 'table', 'sys-table ' + className);
      const head = element(doc, 'tr');
      for (const label of columns) {
        const th = element(doc, 'th', '', label);
        th.scope = 'col';
        head.append(th);
      }
      const thead = element(doc, 'thead');
      thead.append(head);
      const body = element(doc, 'tbody');
      node.append(thead, body);
      const scroll = element(doc, 'div', 'system-table-scroll');
      scroll.append(node);
      box.append(scroll);
      return body;
    };
    const attention = agent?.system_attention || {};
    const key = (kind, item) => JSON.stringify([kind, item]);
    const active = new Set((attention.items || []).map(({kind, item}) => key(kind, item)));
    const ignored = new Set((attention.ignored || []).map(({kind, item}) => key(kind, item)));
    const seenActions = new Set();
    function action(row, target, kind, item) {
      const id = key(kind, item);
      const muted = ignored.has(id);
      if (muted) row.classList.add('system-ignore-muted');
      if ((!active.has(id) && !muted) || seenActions.has(id)) return;
      seenActions.add(id);
      const controls = element(doc, 'span', 'system-ignore-actions');
      if (muted) controls.append(element(doc, 'span', 'system-ignore-label', '已忽略'));
      const label = muted ? '取消忽略' : '忽略';
      const button = element(doc, 'button', 'system-ignore-button', label);
      button.type = 'button';
      const subject = kind === 'time' ? '时间同步' : kind === 'service_restart' ? item + ' 重启' : item;
      button.setAttribute('aria-label', label + ' ' + subject);
      const error = element(doc, 'span', 'system-ignore-error');
      error.setAttribute('role', 'status');
      button.addEventListener('click', async () => {
        button.disabled = true;
        error.textContent = '';
        let saved = false;
        try {
          await writeIgnore(agent.agent_id, kind, item, muted);
          saved = true;
          const result = await hydrate(agent.agent_id);
          if (result?.[0]?.status === 'rejected') throw result[0].reason;
        } catch (err) {
          error.textContent = saved ? '已保存，刷新失败' :
            err?.status === 400 ? '保存失败，请检查忽略条数或项目格式' : '保存失败，请重试';
        } finally {
          button.disabled = false;
        }
      });
      controls.append(button, error);
      target.append(controls);
    }
    const reason = status => statusText[status] || '未知';
    const certs = checks?.certificates || [];
    const alarmCerts = certs.filter(c => !ignored.has(key('certificate', c.path)));
    const expired = alarmCerts.filter(c => c.expires_at <= now).length;
    const expiring = alarmCerts.filter(c => c.expires_at > now && c.expires_at - now <= 7 * day).length;
    const watchedUnit = name => name.endsWith('.service') ? name : name + '.service';
    const watched = checks?.services || [];
    const failedUnits = checks?.failed_units || [];
    const stopped = watched.filter(s => s.state !== 'active' && !ignored.has(key('service', watchedUnit(s.name)))).length;
    const failed = failedUnits.filter(unit => !ignored.has(key('service', unit))).length;
    const timeWarning = !!attention.time;
    const timeIgnored = ignored.has(key('time', 'time'));
    const restarts = checks?.service_restarts || [];
    const alarmRestarts = restarts.filter(s => !ignored.has(key('service_restart', s.unit)));
    const serviceDanger = stopped > 0 || failed > 0 || alarmRestarts.some(s => s.count >= 3);
    const dns = checks?.local_dns;
    const offsetText = checks ? (Math.abs(checks.time_offset_ms) / 1000).toFixed(1) + ' 秒' : '';
    const summaries = {};
    const noData = {tone: 'off', text: unsupported ? statusText.unsupported : '无数据'};

    // Certificates, services, time sync and DNS come from the live checks.
    if (supportNote || !certs.length) summaries.certificate = noData;
    else {
      const shown = alarmCerts.length ? alarmCerts : certs;
      const nearest = Math.ceil((Math.min(...shown.map(c => c.expires_at)) - now) / day);
      summaries.certificate = expired
        ? {tone: 'danger', text: `${certs.length} 个 · ${expired} 个已过期`}
        : {tone: expiring ? 'warning' : 'ok', text: `${certs.length} 个 · ${nearest <= 0 ? '有已过期' : '最近 ' + nearest + ' 天'}`};
    }
    if (supportNote) summaries.service = noData;
    else if (stopped) summaries.service = {tone: 'danger', text: `${stopped} 个未运行`};
    else if (failed) summaries.service = {tone: 'danger', text: `${failed} 个失败单元`};
    else if (alarmRestarts.length) summaries.service = serviceDanger ? {tone: 'danger', text: '反复重启'} : {tone: 'warning', text: '偶发重启'};
    else if (checks.service_status !== 'ok') {
      summaries.service = {tone: checks.service_status === 'error' ? 'warning' : 'off', text: reason(checks.service_status)};
    } else {
      const running = watched.filter(s => s.state === 'active').length;
      summaries.service = {tone: 'ok', text: running ? `${running} 个正常` : '无失败单元'};
    }
    if (supportNote) summaries.time = noData;
    else if (timeWarning) summaries.time = {tone: 'warning', text: checks.ntp_status === 'ok' && !checks.ntp_synchronized ? '未同步' : `相差 ${offsetText}`};
    else if (checks.ntp_status !== 'ok') summaries.time = {tone: checks.ntp_status === 'error' ? 'warning' : 'off', text: reason(checks.ntp_status)};
    else if (!checks.ntp_synchronized) summaries.time = {tone: timeIgnored ? 'off' : 'warning', text: timeIgnored ? '未同步（已忽略）' : '未同步'};
    else summaries.time = {tone: 'ok', text: `相差 ${offsetText}`};

    const dnsResults = {ok: '解析正常', timeout: '超时', connection_refused: '拒绝连接', server_error: '服务器错误', no_record: '解析正常（无 A 记录）'};
    const dnsServers = dns?.status === 'error' || dns?.status === 'not_applicable' ? [] : (dns?.servers || []);
    const dnsWorking = server => server.result === 'ok' || server.result === 'no_record';
    const dnsBroken = dnsServers.filter(server => !dnsWorking(server) && !ignored.has(key('dns', server.address)));
    if (!dns) summaries.dns = noData;
    else if (dns.status === 'not_applicable') summaries.dns = {tone: 'off', text: '未使用'};
    else if (dns.status === 'error') summaries.dns = {tone: 'warning', text: '无法读取配置'};
    else if (attention.dns) summaries.dns = {tone: 'danger', text: 'DNS 异常'};
    else if (dnsBroken.length) summaries.dns = {tone: 'warning', text: dnsResults[dnsBroken[0].result] || '未知'};
    else if (dnsServers.some(dnsWorking)) summaries.dns = {tone: 'ok', text: '正常'};
    else summaries.dns = noData;

    const okPill = () => pill(doc, '正常', 'ok');
    const certBadge = expired ? pill(doc, expired + ' 张已过期', 'danger') :
      expiring ? pill(doc, expiring + ' 张 7 天内到期', 'warning') :
      !supportNote && certs.length ? okPill() : null;
    const serviceBadge = stopped ? pill(doc, stopped + ' 个未运行', 'danger') :
      failed ? pill(doc, failed + ' 个失败单元', 'danger') :
      alarmRestarts.length ? pill(doc, serviceDanger ? '反复重启' : '偶发重启', serviceDanger ? 'danger' : 'warning') :
      !supportNote && checks.service_status === 'ok' ? okPill() : null;

    // Services: one table row per watched service, failed unit and restarting unit.
    const services = card(cards, 'service', '服务', serviceBadge);
    if (supportNote) note(services, supportNote);
    else {
      const rows = [];
      const restartByUnit = new Map(restarts.map(entry => [entry.unit, entry]));
      for (const service of watched) {
        const unit = watchedUnit(service.name);
        const restart = restartByUnit.get(unit) || null;
        restartByUnit.delete(unit);
        rows.push({name: service.name, running: service.state === 'active', unit, restart});
      }
      for (const unit of failedUnits) {
        const restart = restartByUnit.get(unit) || null;
        restartByUnit.delete(unit);
        rows.push({name: unit, failedUnit: true, unit, restart});
      }
      for (const restart of restartByUnit.values()) rows.push({name: restart.unit, unit: restart.unit, restart});
      if (rows.length) {
        const body = table(services, 'sys-services', ['服务', '状态', '最近 10 分钟重启']);
        for (const item of rows) {
          const row = element(doc, 'tr');
          row.dataset.unit = item.unit;
          const state = element(doc, 'td');
          const count = element(doc, 'td');
          if (item.failedUnit) state.append(pill(doc, '失败的单元', 'danger'));
          else if (item.running != null) state.append(pill(doc, item.running ? '运行中' : '未运行', item.running ? 'ok' : 'danger'));
          else state.append(element(doc, 'span', 'sys-muted', '—'));
          if (item.restart) {
            const recurring = item.restart.count >= 3;
            count.append(pill(doc, `${item.restart.count} 次 · ${recurring ? '反复重启' : '偶发重启'}`, recurring ? 'danger' : 'warning'));
          } else count.append(element(doc, 'span', '', '0'));
          row.append(element(doc, 'td', '', item.name), state, count);
          if (item.failedUnit) action(row, state, 'service', item.unit);
          else if (item.running === false) action(row, state, 'service', item.unit);
          if (item.restart) action(row, count, 'service_restart', item.restart.unit);
          body.append(row);
        }
      }
      if (checks.service_status !== 'ok') note(services, reason(checks.service_status));
      else if (!watched.length) note(services, '未设置关注的服务');
      if (!failedUnits.length && checks.service_status === 'ok') note(services, '失败的单元：无');
    }

    const certificateBox = card(cards, 'certificate', '证书', certBadge);
    if (supportNote) note(certificateBox, supportNote);
    else if (certs.length) {
      const body = table(certificateBox, 'system-certificates', ['域名', '到期', '剩余', '文件']);
      for (const cert of certs) {
        const row = element(doc, 'tr');
        const delta = cert.expires_at - now;
        const left = delta <= 0 ? '已过期' : Math.ceil(delta / day) + ' 天';
        const tone = delta <= 0 ? 'danger' : delta <= 7 * day ? 'warning' : 'ok';
        const remains = element(doc, 'td');
        remains.append(pill(doc, left, tone));
        const file = element(doc, 'td');
        file.append(code(cert.path));
        row.append(element(doc, 'td', '', cert.domains), element(doc, 'td', '', new Date(cert.expires_at).toISOString().slice(0, 10)), remains, file);
        if (tone !== 'ok') action(row, file, 'certificate', cert.path);
        body.append(row);
      }
    } else note(certificateBox, '未发现证书');
    if (!supportNote) {
      if (checks.unreadable_count) {
        const notice = element(doc, 'p', 'system-access-note', checks.unreadable_count + ' 个目录无权读取');
        if (checks.unreadable?.length) notice.append('：', code(checks.unreadable.join('、')));
        if (checks.root_status === 'disabled') notice.append('。以 root 运行一次 ', code(setup), ' 可补全。');
        certificateBox.append(notice);
      }
    }

    // System update and reboot share one card (v1.8.3).
    const su = agent?.system_update;
    const suShown = Boolean(su && (su.capability !== 'unsupported' || su.reboot));
    const rawHistory = suShown && Array.isArray(su.history) ? su.history : [];
    const latestRaw = rawHistory[0] || null;
    const visibleHistory = rawHistory.filter(entry => !isCooldownSkippedEntry(entry));
    const latest = visibleHistory[0] || null;
    const isRunning = suShown && Boolean(su.running || latestRaw?.state === 'running' || latestRaw?.state === 'requested');
    const isRebooting = suShown && (su.reboot?.state === 'requested' || su.reboot?.state === 'rebooting');
    const packageInfo = checks?.packages;
    const upgradable = typeof su?.upgradable === 'number'
      ? su.upgradable
      : (packageInfo?.status === 'ok' ? packageInfo.upgradable : null);
    const security = typeof su?.security === 'number'
      ? su.security
      : (packageInfo?.status === 'ok' ? packageInfo.security : 0);
    const rebootNeeded = Boolean(su?.reboot_required || (checks?.reboot_status === 'ok' && checks.reboot_required));
    const getNow = typeof options.serverNow === 'function' ? () => options.serverNow() ?? Date.now() : () => Date.now();
    const uptimeVal = agent?.state?.uptime;
    const bootedAt = estimateBootedAt(uptimeVal, Boolean(agent?.online), agent?.last_seen || agent?.state?.collected_at, now);
    const rebootStatus = suShown ? formatRebootStatus(su.reboot, Boolean(agent?.online), bootedAt) : null;
    const errText = root.BatchOperations?.systemUpdateErrorText || (c => c || '更新失败');
    const lastResult = suShown ? resolveLastUpdateResult(latest, su.last_host_update, {bootedAt, upgradable, errText, mode: 'detail'}) : null;
    const updateFailureActive = Boolean(lastResult && lastResult.state === 'failed' && !lastResult.stale);
    const updatePartial = lastResult?.state === 'partial' && !lastResult.stale;
    const rebootFailureActive = Boolean(rebootStatus && rebootStatus.tone === 'danger');

    if (rebootStatus?.tone === 'danger' && !agent?.online) summaries.update = {tone: 'danger', text: '重启后未恢复连接'};
    else if (!agent?.online) summaries.update = noData;
    else if (isRunning) summaries.update = {tone: 'warning', text: '更新中'};
    else if (isRebooting) summaries.update = {tone: 'warning', text: '重启中'};
    else if (rebootNeeded) summaries.update = {tone: 'warning', text: upgradable ? `${upgradable} 个 · 需要重启` : '需要重启'};
    else if (su?.capability === 'needs_setup') summaries.update = {tone: 'off', text: '未开启'};
    else if (upgradable == null) summaries.update = noData;
    else if (updateFailureActive || rebootFailureActive) {
      summaries.update = {tone: 'warning', text: updateFailureActive ? '上次更新失败' : '上次重启失败'};
    } else if (updatePartial) summaries.update = {tone: 'warning', text: '上次更新部分成功'};
    else summaries.update = {tone: security > 0 ? 'warning' : 'ok', text: upgradable ? `${upgradable} 个待更新` : '已是最新'};

    let installBtn = null, rebootBtn = null;
    if (suShown && !isRunning) {
      if (su.reboot_available === true) {
        rebootBtn = element(doc, 'button', 'su-reboot-btn', '重启');
        rebootBtn.type = 'button';
        rebootBtn.dataset.focusKey = 'system-update-reboot';
        rebootBtn.addEventListener('click', () => {
          if (rebootBtn.disabled) return;
          options.onOpenReboot?.(agent, rebootBtn);
        });
      }
      if (su.capability === 'available' && su.allowed && (upgradable == null || upgradable > 0)) {
        installBtn = element(doc, 'button', 'su-install-btn primary-action su-cooldown-btn', '安装');
        installBtn.type = 'button';
        installBtn.dataset.focusKey = 'system-update-install';
        installBtn.addEventListener('click', () => {
          if (installBtn.disabled) return;
          options.onOpenSystemUpdate?.(agent, installBtn);
        });
      }
    }
    const updateBadge = isRunning ? pill(doc, '更新中', 'server') : isRebooting ? pill(doc, '重启中') :
      rebootNeeded ? pill(doc, '需要重启', 'warning') : null;
    if (updateBadge && rebootNeeded && !isRunning && !isRebooting && su && !su.reboot_available && su.reboot_blocked) {
      const tip = rebootBlockedTooltip(su.reboot_blocked);
      if (tip) updateBadge.title = tip;
    }
    const packages = card(pair, 'update', '系统更新', updateBadge, rebootBtn, installBtn);
    if (suShown) {
      packages.dataset.section = 'system-update';
      packages.dataset.capability = su.capability || '';
    }

    if (!suShown && supportNote) note(packages, supportNote);
    else {
      if (upgradable != null) fact(packages, '待更新', `${upgradable} 个（安全 ${security}）`);
      else if (packageInfo) fact(packages, '待更新', reason(packageInfo.status));
      if (typeof su?.held_back === 'number' && su.held_back > 0) {
        const heldRow = element(doc, 'div', 'details-fact su-held-back-fact');
        heldRow.append(element(doc, 'span', 'details-label', ''));
        const heldText = element(doc, 'span', 'su-held-back-text', `另有 ${su.held_back} 个需要手动处理`);
        heldText.title = heldBackTooltip(su.held_back_names);
        heldRow.append(heldText);
        packages.append(heldRow);
      }
      // Listed whenever a reboot is needed, whether or not the panel can do it.
      if (rebootNeeded && checks?.reboot_packages?.length) {
        fact(packages, '重启原因', checks.reboot_packages.join('、') + (checks.reboot_packages_truncated ? ' 等' : '')).classList.add('su-reboot-reason');
      }
    }
    const uptime = agent?.state?.uptime;
    if (!supportNote && Number.isFinite(uptime)) {
      fact(packages, '已运行', Math.floor(uptime / 86400) + ' 天 ' + Math.floor(uptime % 86400 / 3600) + ' 时');
    }

    if (suShown) {
      // Why nothing can be installed from here, or the progress of a running update.
      const statusContent = element(doc, 'div', 'su-detail-row');
      if (isRunning) {
        const startedAt = (latestRaw?.started_at > 0 ? latestRaw.started_at : latestRaw?.requested_at) || now;
        const runSpan = element(doc, 'span', 'su-running-inline', `更新中 · 已用 ${formatElapsedMinSec(startedAt, getNow())}`);
        statusContent.append(runSpan);
        runningUpdateTimer = setInterval(() => {
          if (!runSpan.isConnected) {
            clearSystemTimers();
            return;
          }
          runSpan.textContent = `更新中 · 已用 ${formatElapsedMinSec(startedAt, getNow())}`;
        }, 1000);
      } else if (su.capability === 'needs_setup') {
        const setupBox = element(doc, 'div', 'sb-setup-row');
        setupBox.append(element(doc, 'span', 'details-note', '需先在机器上以 root 运行：'));
        const cmdRow = element(doc, 'div', 'sb-cmd-row');
        const cmdCode = element(doc, 'code', '', setup);
        cmdCode.dataset.root = 'true';
        const copyBtn = element(doc, 'button', 'sb-cmd-copy', '复制');
        copyBtn.type = 'button';
        copyBtn.setAttribute('aria-label', '复制命令 ' + setup);
        copyBtn.addEventListener('click', () => copyCommandWithFeedback(doc, copyBtn, setup));
        cmdRow.append(cmdCode, copyBtn);
        setupBox.append(cmdRow);
        statusContent.append(setupBox);
      } else if (!su.allowed) {
        const muted = element(doc, 'span', 'su-muted-inline', '未允许 · ');
        const openMgmt = element(doc, 'button', 'su-link-btn', '去管理打开');
        openMgmt.type = 'button';
        openMgmt.addEventListener('click', () => options.onOpenManagement?.());
        statusContent.append(muted, openMgmt);
      }
      if (statusContent.childNodes.length > 0) {
        fact(packages, '更新状态', statusContent).classList.add('su-action-fact');
      }

      // The cooldown only applies to installing; "重启" follows reboot_available alone.
      if (installBtn) {
        const nextAllowedAt = Math.max(
          typeof su.next_allowed_at === 'number' ? su.next_allowed_at : 0,
          systemUpdateCooldowns.get(agent.agent_id) || 0
        );
        const syncBtn = () => {
          const remaining = nextAllowedAt > 0 ? nextAllowedAt - getNow() : 0;
          if (remaining > 0) {
            installBtn.disabled = true;
            installBtn.dataset.cooldown = 'true';
            installBtn.textContent = formatRemainingMinSec(remaining);
            return true;
          }
          delete installBtn.dataset.cooldown;
          installBtn.disabled = false;
          installBtn.textContent = '安装';
          return false;
        };
        if (syncBtn()) {
          cooldownUpdateTimer = setInterval(() => {
            if (!installBtn.isConnected || !syncBtn()) {
              if (cooldownUpdateTimer != null) {
                clearInterval(cooldownUpdateTimer);
                cooldownUpdateTimer = null;
              }
            }
          }, 1000);
        }
      }

      if (lastResult && lastResult.text) {
        const resultRow = fact(packages, '上次结果', lastResult.text);
        resultRow.classList.add('su-last-result');
        resultRow.dataset.state = lastResult.state;
        if (lastResult.stale) resultRow.dataset.stale = 'true';
      }

      if (rebootStatus) {
        const valueText = rebootStatus.text.replace(/^上次重启(?:：)?/, '') || rebootStatus.text;
        const rebootRow = fact(packages, '上次重启', valueText);
        rebootRow.classList.add('su-reboot-status');
        rebootRow.dataset.tone = rebootStatus.tone;
        rebootRow.dataset.state = rebootStatus.state;
        if (rebootStatus.stale) rebootRow.dataset.stale = 'true';
      }

      if (lastResult?.kind === 'panel' && latest && latest.state !== 'running' && latest.state !== 'requested' && typeof latest.log_tail === 'string' && latest.log_tail.length > 0) {
        const logDetails = element(doc, 'details', 'su-log-details');
        logDetails.append(element(doc, 'summary', '', '查看上次输出'));
        const pre = element(doc, 'pre', 'su-log-tail');
        const truncate = root.BatchOperations?.truncateLogTail || (s => s);
        pre.append(element(doc, 'code', '', truncate(latest.log_tail)));
        logDetails.append(pre);
        logDetails.addEventListener('toggle', () => {
          if (logDetails.open) pre.scrollTop = pre.scrollHeight;
        });
        packages.append(logDetails);
      }

      if (visibleHistory.length > 0) {
        const historyDetails = element(doc, 'details', 'su-history-details');
        historyDetails.append(element(doc, 'summary', '', `最近 ${visibleHistory.length} 次更新记录`));
        const list = element(doc, 'ul', 'su-history-list');
        for (const entry of visibleHistory) {
          const li = element(doc, 'li', 'su-history-item');
          li.dataset.state = entry?.state || '';
          const ts = entry?.finished_at || entry?.started_at || entry?.requested_at;
          const entryAt = ts ? ` · ${formatBaselineTime(ts)}` : '';
          let mainText = '';
          if (entry?.state === 'succeeded') {
            mainText = `成功（升级 ${entry.upgraded_count ?? 0} 个）${entryAt}`;
          } else if (entry?.state === 'skipped') {
            mainText = `已跳过（${errText(entry.error_code)}）${entryAt}`;
          } else if (entry?.state === 'failed') {
            const failure = panelUpdateFailure(entry, errText);
            li.dataset.state = failure.state;
            mainText = failure.text + entryAt;
          } else if (entry?.state === 'unknown') {
            mainText = `结果未知${entryAt}`;
          } else if (entry?.state === 'running' || entry?.state === 'requested') {
            mainText = `更新中${entryAt}`;
          } else {
            mainText = `${entry?.state || '未知'}${entryAt}`;
          }
          li.append(element(doc, 'span', 'su-history-main', mainText));
          const rebootNote = formatHistoryRebootNote(entry?.reboot);
          if (rebootNote) {
            li.append(element(doc, 'span', 'su-history-reboot', rebootNote));
          }
          list.append(li);
        }
        historyDetails.append(list);
        packages.append(historyDetails);
      }
    }

    const clockBadge = timeWarning ? pill(doc, '提醒', 'warning') :
      !timeIgnored && checks?.ntp_status === 'ok' ? okPill() : null;
    const clock = card(pair, 'clock', '时间同步', clockBadge);
    if (supportNote) note(clock, supportNote);
    else {
      fact(clock, 'NTP', checks.ntp_status !== 'ok' ? reason(checks.ntp_status) : checks.ntp_synchronized ? '已同步' : '未同步');
      const offset = fact(clock, '与 Server', '相差 ' + offsetText);
      action(clock, offset, 'time', 'time');
    }

    const dnsHead = heading('本机 DNS', attention.dns ? pill(doc, 'DNS 异常', 'danger') : summaries.dns.tone === 'ok' ? okPill() : null);
    dnsHead.classList.add('sys-subhead');
    const dnsBox = element(doc, 'div', 'sys-dns');
    dnsBox.append(dnsHead);
    clock.append(dnsBox);
    if (!dns) note(dnsBox, agent?.online ? '需升级 Agent' : pending);
    else if (dns.status === 'not_applicable') note(dnsBox, '未使用本机 DNS');
    else if (dns.status === 'error') note(dnsBox, '无法读取本机 DNS 配置');
    else {
      for (const server of dns.servers || []) {
        const id = key('dns', server.address), failing = active.has(id);
        const value = element(doc, 'span', 'sys-dns-value');
        const checkedAt = new Date(server.checked_at);
        if (Number.isFinite(checkedAt.getTime())) {
          const checked = element(doc, 'time', '', formatBaselineTime(checkedAt.getTime()));
          checked.dateTime = checkedAt.toISOString();
          checked.title = checkedAt.toLocaleString();
          value.append(checked, ' ');
        }
        const result = dnsResults[server.result] || '未知';
        value.append(failing ? pill(doc, result, 'danger') : element(doc, 'span', '', result));
        const row = fact(dnsBox, server.address, value);
        action(row, row, 'dns', server.address);
      }
    }

    const baseline = renderSecurityBaselineSection(doc, agent, options);
    baseline.dataset.sysCard = 'baseline';
    cards.append(baseline);
    summaries.baseline = baselineSummary(agent);

    // Machine facts come last.
    const machine = card(cards, 'machine', '机器');
    fact(machine, '虚拟化', supportNote || virtualization(checks.virtualization));
    const stable = agent?.debian_stable_major, major = checks?.debian_major;
    if (major) {
      fact(machine, '新的大版本', stable ? (stable > major ? 'Debian ' + stable + ' 可用（当前 Debian ' + major + '）' : '无（当前 Debian ' + major + '）') : '版本信息尚未取得');
    }

    for (const [tileKey, label] of SYSTEM_TILES) {
      const summary = summaries[tileKey];
      const tile = element(doc, 'button', 'sys-tile');
      tile.type = 'button';
      tile.dataset.tile = tileKey;
      tile.dataset.tone = summary.tone;
      const top = element(doc, 'span', 'sys-tile-name');
      const dot = element(doc, 'span', 'sys-dot');
      dot.setAttribute('aria-hidden', 'true');
      top.append(dot, label);
      const value = element(doc, 'span', 'sys-tile-value', summary.text);
      value.title = summary.text;
      tile.append(top, value);
      tile.addEventListener('click', () => jumpToCard(doc, page, tileKey));
      header.append(tile);
    }
    frame.append(page);
    return frame;
  }

  function fail2banPane(doc, agent) {
    const section = element(doc, 'section', 'details-box system-fail2ban');
    const result = agent?.online ? agent.system_checks?.fail2ban : null;
    section.append(element(doc, 'h2', '', 'fail2ban 封锁 IP'));
    const text = result?.status === 'ok' ? (result.jail_count || 0) + ' 个 jail' : statusText[result?.status] || '暂无采集数据';
    const status = element(doc, 'p', 'details-note', text);
    if (result?.status === 'disabled') status.append('。以 root 运行 ', element(doc, 'code', '', setup), ' 开启。');
    section.append(status);
    if (result?.status === 'ok') for (const jail of result.jails || []) {
      const details = element(doc, 'details', 'system-jail');
      const shown = jail.ips?.length || 0;
      details.append(element(doc, 'summary', '', jail.name + ' · 封锁 ' + jail.total + ' 个' + (shown < jail.total ? ' · 显示 ' + shown + ' 个' : '')));
      if (shown) details.append(element(doc, 'p', 'system-jail-ips', jail.ips.join(' · ')));
      section.append(details);
    }
    return section;
  }

  // Common service names offered as one-click additions under the watched services.
  const QUICK_SERVICES = ['ssh', 'sing-box', 'xray', 'smartdns', 'fail2ban', 'caddy', 'nginx', 'docker', 'cloudflared', 'chrony'];

  function settingsEditor(doc, save, canEdit) {
    const node = element(doc, 'section', 'details-box system-settings');
    const head = element(doc, 'div', 'details-box-head');
    head.append(element(doc, 'h2', '', '系统检查'));
    node.append(head);
    const editors = [];
    let agent, saving = false;

    function editor(field, title, description, defaults, suggestions, placeholder, label) {
      const row = element(doc, 'div', 'details-action-row system-setting-row');
      row.dataset.setting = field;
      const content = element(doc, 'div', 'system-settings-content');
      const name = element(doc, 'strong', '', title);
      name.title = description;
      const chips = element(doc, 'div', 'system-chips');
      const form = element(doc, 'form', 'system-add');
      const input = element(doc, 'input');
      input.placeholder = placeholder;
      input.setAttribute('aria-label', label);
      input.maxLength = field === 'watched_services' ? 120 : 384;
      const add = element(doc, 'button', '', '添加');
      add.type = 'submit';
      const error = element(doc, 'p', 'details-note system-settings-error');
      error.setAttribute('role', 'status');
      const value = () => agent?.system_check_settings?.[field] || [];
      async function change(list, clear) {
        if (saving || !canEdit(agent)) return;
        saving = true;
        error.textContent = '';
        update(agent);
        try {
          const message = await save(agent, {...agent.system_check_settings, [field]: list});
          error.textContent = message || '';
          if (!message && clear) input.value = '';
        } finally {
          saving = false;
          update(agent);
        }
      }
      form.addEventListener('submit', event => {
        event.preventDefault();
        const text = input.value.trim();
        if (text) void change([...value(), text], true);
      });
      form.append(input, add);
      content.append(name, chips, error);
      row.append(content, form);
      node.append(row);
      let signature;
      return enabled => {
        const items = value();
        const next = JSON.stringify(items);
        if (next !== signature) {
          chips.replaceChildren();
          for (const value of defaults) chips.append(element(doc, 'code', 'system-chip', value));
          for (const item of items) {
            const chip = element(doc, 'span', 'system-chip', item);
            const remove = element(doc, 'button', '', '×');
            remove.type = 'button';
            remove.setAttribute('aria-label', '移除 ' + item);
            remove.addEventListener('click', () => void change(value().filter(entry => entry !== item), false));
            chip.append(remove);
            chips.append(chip);
          }
          // A suggestion disappears once that service (with or without ".service") is watched.
          const watched = new Set(items.map(item => String(item).replace(/\.service$/, '')));
          for (const service of suggestions) {
            if (watched.has(service)) continue;
            const chip = element(doc, 'button', 'system-chip system-chip-add', '+ ' + service);
            chip.type = 'button';
            chip.dataset.service = service;
            chip.setAttribute('aria-label', '关注 ' + service);
            chip.addEventListener('click', () => void change([...value(), service], false));
            chips.append(chip);
          }
          chips.hidden = !chips.childNodes.length;
          signature = next;
        }
        input.disabled = add.disabled = !enabled;
        for (const button of chips.querySelectorAll('button')) button.disabled = !enabled;
      };
    }
    editors.push(editor('certificate_directories', '证书目录', '默认扫描 /etc、/usr/local/etc；证书在别处时添加绝对路径', ['/etc', '/usr/local/etc'], [], '/root/certs', '添加证书目录'));
    editors.push(editor('watched_services', '关注的服务', '未运行时标红', [], QUICK_SERVICES, '其他服务名', '添加关注的服务'));
    function update(latest) {
      agent = latest;
      const enabled = !!agent?.system_check_settings && !saving && canEdit(agent);
      for (const refresh of editors) refresh(enabled);
    }
    return {node, update};
  }

  const api = {
    badges, systemPane, fail2banPane, settingsEditor, virtualization, clearSystemTimers,
    recordSystemUpdateCooldown, getSystemUpdateCooldown, isCooldownSkippedEntry,
    formatRemainingMinSec, formatMMDDHHMM, heldBackTooltip,
    REBOOT_CONFLICT_ERRORS, REBOOT_BLOCKED_TOOLTIPS, rebootConflictText, rebootBlockedTooltip, isPVEHostAgent,
    estimateBootedAt, isUpdateFailureStale, isRebootFailureStale, resolveLastUpdateResult,
    formatRebootStatus, formatHistoryRebootNote,
    shortFingerprint, shortSHA256, isDisabledBaselineReason, describeBaselineError, formatBaselineTime,
    baselineChangeTone, formatBaselineChange, renderBaselineChange, baselineHoverLines,
    renderBaselineInventory, renderSecurityBaselineSection,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  root.SystemChecks = api;
})(globalThis);
