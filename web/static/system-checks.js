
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
    const note = '这些包需要删除或替换其他软件包才能升级，自动更新不会处理';
    const list = Array.isArray(names) ? names.filter(Boolean) : [];
    return list.length ? `${list.join('、')}\n${note}` : note;
  }

  const REBOOT_CONFLICT_ERRORS = {
    reboot_offline: '设备离线，不能重启',
    reboot_busy: '系统更新或重启正在进行',
    reboot_already_rebooted: '这次系统更新之后已经重启过',
    reboot_not_required: '机器已经不需要重启',
  };

  function rebootConflictText(code) {
    const c = typeof code === 'string' ? code.trim() : '';
    if (c && Object.hasOwn(REBOOT_CONFLICT_ERRORS, c)) return REBOOT_CONFLICT_ERRORS[c];
    return c ? `现在不能重启（${c}）` : '现在不能重启';
  }

  function formatRebootStatus(reboot, online) {
    if (!reboot || typeof reboot !== 'object' || !reboot.state) return null;
    const state = reboot.state;
    const code = typeof reboot.error_code === 'string' ? reboot.error_code.trim() : '';
    if (state === 'requested' || state === 'rebooting') {
      return {text: '重启中，等待 Agent 重新连接', tone: 'neutral', state};
    }
    if (state === 'succeeded') {
      const at = reboot.finished_at ? formatBaselineTime(reboot.finished_at) : '';
      return {text: at ? `上次重启：成功 · ${at}` : '上次重启：成功', tone: 'ok', state};
    }
    if (state === 'timeout') {
      return online
        ? {text: '上次重启未完成：机器没有重启', tone: 'muted', state}
        : {text: '重启后未恢复连接', tone: 'danger', state};
    }
    if (state === 'rejected') {
      return {
        text: code === 'not_required'
          ? '上次重启被拒绝：机器已经不需要重启'
          : (code ? `上次重启被拒绝（${code}）` : '上次重启被拒绝'),
        tone: 'muted',
        state,
      };
    }
    if (state === 'failed') {
      if (code === 'no_response') return {text: '上次重启失败：Agent 没有响应', tone: 'danger', state};
      if (code === 'updater_failed') return {text: '上次重启失败：无法安排重启', tone: 'danger', state};
      return {text: code ? `上次重启失败（${code}）` : '上次重启失败', tone: 'danger', state};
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

    const box = element(doc, 'section', 'details-box system-wide sb-section');
    box.id = 'system-security-baseline';
    box.dataset.section = 'security-baseline';
    box.dataset.status = status;

    const heading = element(doc, 'div', 'details-box-head');
    heading.append(element(doc, 'h2', '', '安全基线'));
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
        `正常 · 基线建立于 ${formatBaselineTime(sb.baseline_at)} · 最后采集 ${formatBaselineTime(sb.snapshot_at)}`));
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

      const listEl = element(doc, 'ul', 'sb-change-list');
      const initialChanges = cachedDetail && Array.isArray(cachedDetail.changes) ? cachedDetail.changes : changes;
      for (const item of initialChanges) listEl.append(renderBaselineChange(doc, item));
      box.append(listEl);

      // When summary changes are truncated at 20, fetch the full change list for the detail view.
      if (changeCount > initialChanges.length && agent?.agent_id) {
        const loadingNote = element(doc, 'p', 'details-note sb-changes-loading', `正在加载全部 ${changeCount} 项变化…`);
        box.append(loadingNote);
        loadDetail().then(detail => {
          if (!listEl.isConnected) return;
          loadingNote.remove();
          if (Array.isArray(detail?.changes)) {
            listEl.replaceChildren(...detail.changes.map(item => renderBaselineChange(doc, item)));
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
        statusRow.append(element(doc, 'span', 'details-note sb-status-text', '未开启（需要 root 采集）'));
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

  function systemPane(doc, agent, now, hydrate, options = {}) {
    clearSystemTimers();
    const frame = doc.createDocumentFragment();
    const checks = agent?.online ? agent.system_checks : null;
    const unsupported = checks && !checks.supported;
    const pending = checks ? '' : '暂无系统检查数据';
    const supportNote = unsupported ? statusText.unsupported : pending;
    const header = element(doc, 'div', 'system-summary');
    const grid = element(doc, 'div', 'details-grid system-grid');
    const note = (parent, text) => parent.append(element(doc, 'p', 'details-note', text));
    const code = text => element(doc, 'code', '', text);
    const section = (name, wide, badge) => {
      const box = element(doc, 'section', 'details-box' + (wide ? ' system-wide' : ''));
      const heading = element(doc, 'div', 'details-box-head');
      heading.append(element(doc, 'h2', '', name));
      if (badge) heading.append(badge);
      box.append(heading);
      grid.append(box);
      return box;
    };
    const fact = (box, label, value, tone) => {
      const row = element(doc, 'div', 'details-fact');
      row.append(element(doc, 'span', 'details-label', label), tone ? pill(doc, value, tone) : element(doc, 'span', '', value));
      box.append(row);
      return row;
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
    const failedUnits = checks?.failed_units || [];
    const stopped = (checks?.services || []).filter(s => s.state !== 'active' && !ignored.has(key('service', watchedUnit(s.name)))).length;
    const failed = failedUnits.filter(unit => !ignored.has(key('service', unit))).length;
    const timeWarning = !!attention.time;
    const timeIgnored = ignored.has(key('time', 'time'));
    const restarts = checks?.service_restarts || [];
    const alarmRestarts = restarts.filter(s => !ignored.has(key('service_restart', s.unit)));
    const serviceDanger = stopped > 0 || failed > 0 || alarmRestarts.some(s => s.count >= 3);
    const baselineError = !agent?.revoked && !agent?.disabled_at && agent?.security_baseline?.collection_status === 'error';
    const warnings = Number(expiring > 0) + Number(timeWarning) + Number(alarmRestarts.length > 0 && !serviceDanger) + Number(baselineError);
    const baselineChanged = !agent?.revoked && !agent?.disabled_at && agent?.security_baseline?.status === 'changed';
    const dangers = Number(expired > 0) + Number(serviceDanger) + Number(!!attention.dns) + Number(baselineChanged);
    if (!supportNote) {
      if (warnings) header.append(pill(doc, warnings + ' 项提醒', 'warning'));
      if (dangers) header.append(pill(doc, dangers + ' 项异常', 'danger'));
      if (!warnings && !dangers) header.append(pill(doc, '无告警', 'ok'));
      const age = checks.root_collected_at ? ' · ' + root.Card.agoText(checks.root_collected_at) : '';
      const rootStatus = element(doc, 'span', 'details-note system-root-status', 'root 采集：');
      rootStatus.append(element(doc, 'strong', '', (checks.root_status === 'ok' ? '已开启' : reason(checks.root_status)) + age));
      header.append(rootStatus);
    }
    frame.append(header, grid);

    const certBadge = expired ? pill(doc, expired + ' 张已过期', 'danger') :
      expiring ? pill(doc, expiring + ' 张 7 天内到期', 'warning') : null;
    const certificateBox = section('证书', true, certBadge);
    if (supportNote) note(certificateBox, supportNote);
    else if (certs.length) {
      const table = element(doc, 'table', 'system-certificates');
      const head = element(doc, 'tr');
      for (const label of ['域名', '到期', '剩余', '文件']) {
        const th = element(doc, 'th', '', label);
        th.scope = 'col';
        head.append(th);
      }
      const thead = element(doc, 'thead');
      thead.append(head);
      const body = element(doc, 'tbody');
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
      table.append(thead, body);
      const scroll = element(doc, 'div', 'system-table-scroll');
      scroll.append(table);
      certificateBox.append(scroll);
    } else note(certificateBox, '未发现域名证书');
    if (!supportNote) {
      note(certificateBox, '自动扫描 /etc、/usr/local/etc 和“管理”里添加的目录。7 天内到期为黄，已过期为红。');
      if (checks.limited) note(certificateBox, '已达到扫描上限，显示当前取得的结果。');
      if (checks.unreadable_count) {
        const notice = element(doc, 'p', 'system-access-note', '有 ' + checks.unreadable_count + ' 个目录没有权限读取');
        if (checks.unreadable?.length) notice.append('（', code(checks.unreadable.join('、')), '）');
        notice.append('。');
        if (checks.root_status === 'disabled') notice.append('以 root 运行一次 ', code(setup), ' 可补全。');
        certificateBox.append(notice);
      }
    }

    const serviceBadge = stopped ? pill(doc, stopped + ' 个未运行', 'danger') :
      failed ? pill(doc, failed + ' 个失败单元', 'danger') :
      alarmRestarts.length ? pill(doc, serviceDanger ? '反复重启' : '偶发重启', serviceDanger ? 'danger' : 'warning') : null;
    const services = section('服务', false, serviceBadge);
    if (supportNote) note(services, supportNote);
    else {
      for (const service of checks.services || []) {
        const row = fact(services, service.name, service.state === 'active' ? '运行中' : '未运行', service.state === 'active' ? 'ok' : 'danger');
        if (service.state !== 'active') action(row, row, 'service', watchedUnit(service.name));
      }
      if (checks.service_status !== 'ok') note(services, reason(checks.service_status));
      else if (!checks.services?.length) note(services, '未设置关注的服务');
      if (!failedUnits.length && checks.service_status === 'ok') fact(services, '失败的单元', '无');
      for (const unit of failedUnits) {
        const row = fact(services, '失败的单元', unit, 'danger');
        action(row, row, 'service', unit);
      }
      for (const service of restarts) {
        const recurring = service.count >= 3;
        const row = fact(services, service.unit, (recurring ? '反复重启' : '偶发重启') + ' · 最近 10 分钟重启 ' + service.count + ' 次',
          recurring ? 'danger' : 'warning');
        action(row, row, 'service_restart', service.unit);
      }
      note(services, '关注的服务在“管理”里设置。');
    }

    const clock = section('时间同步', false, timeWarning ? pill(doc, '提醒', 'warning') :
      !timeIgnored && checks?.ntp_status === 'ok' ? pill(doc, '正常', 'ok') : null);
    if (supportNote) note(clock, supportNote);
    else {
      fact(clock, 'NTP', checks.ntp_status !== 'ok' ? reason(checks.ntp_status) : checks.ntp_synchronized ? '已同步' : '未同步');
      const offset = fact(clock, '与 Server 相差', (Math.abs(checks.time_offset_ms) / 1000).toFixed(1) + ' 秒');
      action(clock, offset, 'time', 'time');
      note(clock, '未同步，或与 Server 相差超过 5 秒为黄。');
    }

    const dns = checks?.local_dns;
    const dnsBox = section('本机 DNS', true, attention.dns ? pill(doc, 'DNS 异常', 'danger') : null);
    if (!dns) note(dnsBox, agent?.online ? 'Agent 版本不支持' : pending);
    else if (dns.status === 'not_applicable') note(dnsBox, 'resolv.conf 里没有本机 DNS 服务器');
    else if (dns.status === 'error') note(dnsBox, '无法读取本机 DNS 配置');
    else {
      const results = {ok: '正常', timeout: '超时', connection_refused: '拒绝连接', server_error: '服务器错误', no_record: '正常（该名称无 A 记录）'};
      for (const server of dns.servers || []) {
        const id = key('dns', server.address), failing = active.has(id);
        const working = server.result === 'ok' || server.result === 'no_record';
        const row = fact(dnsBox, server.address, results[server.result] || '未知', failing ? 'danger' : working ? 'ok' : null);
        const checkedAt = new Date(server.checked_at);
        if (Number.isFinite(checkedAt.getTime())) {
          const checked = element(doc, 'time', 'details-note', checkedAt.toLocaleString());
          checked.dateTime = checkedAt.toISOString();
          row.append(checked);
        }
        action(row, row, 'dns', server.address);
      }
    }

    const su = agent?.system_update;
    if (su === undefined) {
      const packages = section('系统更新', false, pill(doc, '仅显示'));
      if (supportNote) note(packages, supportNote);
      else {
        const p = checks.packages;
        fact(packages, '待更新软件包', p?.status === 'ok' ? p.upgradable + ' 个（其中安全更新 ' + p.security + ' 个）' : reason(p?.status));
        const stable = agent.debian_stable_major, major = checks.debian_major;
        if (major) fact(packages, '新的大版本', stable ? (stable > major ? 'Debian ' + stable + ' 可用（当前 Debian ' + major + '）' : '无（当前 Debian ' + major + '）') : '版本信息尚未取得');
      }
    } else if (su && (su.capability !== 'unsupported' || su.reboot)) {
      const rawHistory = Array.isArray(su.history) ? su.history : [];
      const latestRaw = rawHistory[0] || null;
      const visibleHistory = rawHistory.filter(entry => !isCooldownSkippedEntry(entry));
      const latest = visibleHistory[0] || null;
      const isRunning = Boolean(su.running || latestRaw?.state === 'running' || latestRaw?.state === 'requested');
      const isRebooting = su.reboot?.state === 'requested' || su.reboot?.state === 'rebooting';
      const headerBadge = isRunning ? pill(doc, '更新中', 'server') : (isRebooting ? pill(doc, '重启中') : null);
      const packages = section('系统更新', false, headerBadge);
      packages.dataset.section = 'system-update';
      packages.dataset.capability = su.capability || '';

      const upgradable = typeof su.upgradable === 'number'
        ? su.upgradable
        : (checks?.packages?.status === 'ok' ? checks.packages.upgradable : null);
      const security = typeof su.security === 'number'
        ? su.security
        : (checks?.packages?.status === 'ok' ? checks.packages.security : 0);
      const listsUpdatedText = su.lists_updated_at ? ` · 软件源更新于 ${formatMMDDHHMM(su.lists_updated_at)}` : '';
      if (upgradable != null) {
        fact(packages, '待更新软件包', `${upgradable} 个（其中安全更新 ${security} 个）${listsUpdatedText}`);
      } else if (checks?.packages) {
        fact(packages, '待更新软件包', `${reason(checks.packages.status)}${listsUpdatedText}`);
      }
      if (typeof su.held_back === 'number' && su.held_back > 0) {
        const heldRow = element(doc, 'div', 'details-fact su-held-back-fact');
        heldRow.append(element(doc, 'span', 'details-label', ''));
        const heldText = element(doc, 'span', 'su-held-back-text', `另有 ${su.held_back} 个需要手动处理`);
        heldText.title = heldBackTooltip(su.held_back_names);
        heldRow.append(heldText);
        packages.append(heldRow);
      }

      const actionRow = element(doc, 'div', 'details-fact su-action-fact');
      actionRow.append(element(doc, 'span', 'details-label', '更新状态'));
      const actionContent = element(doc, 'div', 'su-detail-row');
      const getNow = typeof options.serverNow === 'function' ? () => options.serverNow() ?? Date.now() : () => Date.now();
      const nextAllowedAt = Math.max(
        typeof su.next_allowed_at === 'number' ? su.next_allowed_at : 0,
        systemUpdateCooldowns.get(agent.agent_id) || 0
      );
      const bindCooldownButton = (btn, label) => {
        const syncBtn = () => {
          const remaining = nextAllowedAt > 0 ? nextAllowedAt - getNow() : 0;
          if (remaining > 0) {
            btn.disabled = true;
            btn.dataset.cooldown = 'true';
            btn.textContent = formatRemainingMinSec(remaining);
            return true;
          }
          delete btn.dataset.cooldown;
          btn.disabled = false;
          btn.textContent = label;
          return false;
        };
        if (syncBtn()) {
          cooldownUpdateTimer = setInterval(() => {
            if (!btn.isConnected || !syncBtn()) {
              if (cooldownUpdateTimer != null) {
                clearInterval(cooldownUpdateTimer);
                cooldownUpdateTimer = null;
              }
            }
          }, 1000);
        }
      };

      if (su.reboot_required) {
        actionContent.append(pill(doc, '需要重启', 'warning'));
      }

      if (isRunning) {
        const startedAt = (latestRaw?.started_at > 0 ? latestRaw.started_at : latestRaw?.requested_at) || now;
        const runSpan = element(doc, 'span', 'su-running-inline', `更新中 · 已用 ${formatElapsedMinSec(startedAt, getNow())}`);
        actionContent.append(runSpan);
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
        actionContent.append(setupBox);
      } else if (!su.allowed) {
        const muted = element(doc, 'span', 'su-muted-inline', '未允许 · ');
        const openMgmt = element(doc, 'button', 'su-link-btn', '去管理打开');
        openMgmt.type = 'button';
        openMgmt.addEventListener('click', () => options.onOpenManagement?.());
        actionContent.append(muted, openMgmt);
      } else if (su.capability === 'available') {
        const canInstall = upgradable == null || upgradable > 0;
        if (canInstall) {
          const installBtn = element(doc, 'button', 'su-install-btn primary-action su-cooldown-btn', '安装');
          installBtn.type = 'button';
          installBtn.dataset.focusKey = 'system-update-install';
          bindCooldownButton(installBtn, '安装');
          installBtn.addEventListener('click', () => {
            if (installBtn.disabled) return;
            options.onOpenSystemUpdate?.(agent, installBtn);
          });
          actionContent.append(installBtn);
        } else if (su.reboot_available === true) {
          const rebootBtn = element(doc, 'button', 'su-reboot-btn su-cooldown-btn', '重启');
          rebootBtn.type = 'button';
          rebootBtn.dataset.focusKey = 'system-update-reboot';
          bindCooldownButton(rebootBtn, '重启');
          rebootBtn.addEventListener('click', () => {
            if (rebootBtn.disabled) return;
            options.onOpenReboot?.(agent, rebootBtn);
          });
          actionContent.append(rebootBtn);
        }
      }
      if (actionContent.childNodes.length > 0) {
        actionRow.append(actionContent);
        packages.append(actionRow);
      }

      const errText = root.BatchOperations?.systemUpdateErrorText || (c => c || '更新失败');

      if (latest && latest.state !== 'running' && latest.state !== 'requested') {
        const resultRow = element(doc, 'div', 'su-last-result');
        resultRow.dataset.state = latest.state || '';
        const atStr = latest.finished_at || latest.started_at ? ` · ${formatBaselineTime(latest.finished_at || latest.started_at)}` : '';
        if (latest.state === 'unknown') {
          resultRow.append(element(doc, 'span', '', '结果未知（超过 35 分钟没有回报）'));
        } else if (latest.state === 'succeeded') {
          resultRow.append(element(doc, 'span', '', `上次结果：成功（升级 ${latest.upgraded_count ?? 0} 个）${atStr}`));
        } else if (latest.state === 'skipped') {
          resultRow.append(element(doc, 'span', '', `上次结果：已跳过（${errText(latest.error_code)}）${atStr}`));
        } else if (latest.state === 'failed') {
          resultRow.append(element(doc, 'span', '', `上次结果：失败（${errText(latest.error_code)}）${atStr}`));
        }
        packages.append(resultRow);
      }

      const rebootStatus = formatRebootStatus(su.reboot, Boolean(agent?.online));
      if (rebootStatus) {
        const rebootRow = element(doc, 'div', 'su-reboot-status', rebootStatus.text);
        rebootRow.dataset.tone = rebootStatus.tone;
        rebootRow.dataset.state = rebootStatus.state;
        packages.append(rebootRow);
      }

      if (latest && latest.state !== 'running' && latest.state !== 'requested' && typeof latest.log_tail === 'string' && latest.log_tail.length > 0) {
        const logDetails = element(doc, 'details', 'su-log-details');
        logDetails.append(element(doc, 'summary', '', '查看上次输出'));
        const pre = element(doc, 'pre', 'su-log-tail');
        const truncate = root.BatchOperations?.truncateLogTail || (s => s);
        pre.append(element(doc, 'code', '', truncate(latest.log_tail)));
        logDetails.append(pre);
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
            mainText = `失败（${errText(entry.error_code)}）${entryAt}`;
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

      const stable = agent.debian_stable_major, major = checks?.debian_major;
      if (major) {
        fact(packages, '新的大版本', stable ? (stable > major ? 'Debian ' + stable + ' 可用（当前 Debian ' + major + '）' : '无（当前 Debian ' + major + '）') : '版本信息尚未取得');
      }
    }

    const reboot = section('需要重启', false, pill(doc, '仅显示'));
    if (supportNote) note(reboot, supportNote);
    else {
      fact(reboot, '状态', checks.reboot_status === 'ok' ? checks.reboot_required ? '需要重启' : '无需重启' : reason(checks.reboot_status));
      if (checks.reboot_status === 'ok' && checks.reboot_required && checks.reboot_packages?.length) {
        fact(reboot, '原因', checks.reboot_packages.join('、') + (checks.reboot_packages_truncated ? ' 等' : ''));
      }
      const uptime = agent.state?.uptime;
      if (Number.isFinite(uptime)) fact(reboot, '已运行', Math.floor(uptime / 86400) + ' 天 ' + Math.floor(uptime % 86400 / 3600) + ' 时');
    }

    const machine = section('机器', true);
    fact(machine, '虚拟化', supportNote || virtualization(checks.virtualization));

    grid.append(renderSecurityBaselineSection(doc, agent, options));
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

  function settingsEditor(doc, save, canEdit) {
    const node = element(doc, 'div', 'details-grid system-settings');
    const editors = [];
    let agent, saving = false;

    function editor(field, title, description, defaults, placeholder, label) {
      const section = element(doc, 'section', 'details-box');
      const heading = element(doc, 'div', 'details-box-head');
      heading.append(element(doc, 'h2', '', title));
      const content = element(doc, 'div', 'system-settings-content');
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
      content.append(element(doc, 'p', 'details-note', description), chips, form, error);
      section.append(heading, content);
      node.append(section);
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
          signature = next;
        }
        input.disabled = add.disabled = !enabled;
        for (const button of chips.querySelectorAll('button')) button.disabled = !enabled;
      };
    }
    editors.push(editor('certificate_directories', '系统检查 · 证书目录', '默认扫描以下目录（含 5 层子目录）。证书放在别处时，可以添加绝对路径。', ['/etc', '/usr/local/etc'], '/root/certs', '添加证书目录'));
    editors.push(editor('watched_services', '系统检查 · 关注的服务', '这些服务未运行时标红，计入“需要关注”。', [], '服务名，例如 caddy', '添加关注的服务'));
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
    REBOOT_CONFLICT_ERRORS, rebootConflictText, formatRebootStatus, formatHistoryRebootNote,
    shortFingerprint, shortSHA256, isDisabledBaselineReason, describeBaselineError, formatBaselineTime,
    baselineChangeTone, formatBaselineChange, renderBaselineChange, baselineHoverLines,
    renderBaselineInventory, renderSecurityBaselineSection,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  root.SystemChecks = api;
})(globalThis);
