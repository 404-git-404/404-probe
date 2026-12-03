/* Device Details -> Hardware tab: CPU/machine/virt, multi-disk table, and benchmark view. */
(function (root) {
  'use strict';

  const WEEK_MS = 7 * 86400 * 1000;
  const DISK_ALERT_THRESHOLD = 90;

  const SKIP_REASONS = {
    cpu_single_no_samples: '未能完成采样',
    cpu_multi_no_samples: '未能完成采样',
    mem_low: '可用内存不足 128 MiB',
    disk_space: '剩余空间不足 1 GiB',
    direct_io_unsupported: '无法绕过缓存',
    disk_error: '磁盘读写出错',
    disk_rand_read_no_samples: '未能完成采样',
    disk_rand_write_no_samples: '未能完成采样',
    disk_seq_read_no_samples: '未能完成采样',
    disk_seq_write_no_samples: '未能完成采样',
    priority_unavailable: '无法降低进程优先级',
    timeout: '测试超时',
    unsupported: '当前系统不支持',
  };

  function el(doc, tag, className, text) {
    const node = doc.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  function finite(value) {
    return typeof value === 'number' && Number.isFinite(value);
  }

  function formatCPUFlag(flag, arch) {
    const key = String(flag || '').toLowerCase();
    if (key === 'aes') return /^arm/i.test(arch || '') ? 'AES' : 'AES-NI';
    if (key === 'avx2') return 'AVX2';
    if (key === 'avx512f' || key === 'avx-512' || key === 'avx512') return 'AVX-512';
    if (key === 'sha2') return 'SHA2';
    return String(flag || '');
  }

  function formatBytes(value) {
    if (!finite(value) || value < 0) return '—';
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
    let n = value;
    let index = 0;
    while (n >= 1024 && index < units.length - 1) {
      n /= 1024;
      index++;
    }
    const digits = index === 0 ? 0 : n >= 100 ? 0 : n >= 10 ? 1 : 2;
    return `${n.toFixed(digits)} ${units[index]}`;
  }

  function formatOps(value) {
    if (!finite(value)) return '—';
    return `${new Intl.NumberFormat('en-US', {maximumFractionDigits: 0}).format(Math.round(value))} 份/秒`;
  }

  function formatMsFromUs(us) {
    if (!finite(us) || us < 0) return '—';
    const ms = us / 1000;
    if (ms === 0) return '0 ms';
    if (ms >= 100) return `${Math.round(ms)} ms`;
    if (ms >= 10) return `${Number(ms.toPrecision(2))} ms`;
    return `${ms.toPrecision(2)} ms`;
  }

  function formatFixed1(value, unit) {
    if (!finite(value)) return '—';
    return `${value.toFixed(1)} ${unit}`;
  }

  function formatScore(value) {
    if (!finite(value)) return '—';
    return new Intl.NumberFormat('zh-CN', {maximumFractionDigits: 1}).format(Math.floor(value * 10 + 1e-8) / 10);
  }

  function formatTime(ms) {
    if (!finite(ms) || ms <= 0) return '—';
    const d = new Date(ms);
    if (!Number.isFinite(d.getTime())) return '—';
    const pad = n => String(n).padStart(2, '0');
    const yearPrefix = d.getFullYear() !== new Date().getFullYear() ? `${d.getFullYear()}-` : '';
    return `${yearPrefix}${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function formatDuration(ms) {
    if (!finite(ms) || ms <= 0) return '—';
    return `${(ms / 1000).toFixed(1)} 秒`;
  }

  function formatCountdown(ms) {
    const totalSeconds = Math.max(0, Math.ceil(ms / 1000));
    const minutes = Math.floor(totalSeconds / 60);
    const seconds = totalSeconds % 60;
    return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')} 后可再测`;
  }

  function mediaLabel(media) {
    if (!media) return {text: '未开 root 采集', muted: true};
    const latency = `随机读 ${formatMsFromUs(media.median_us)}`;
    if (media.kind === 'ssd') return {text: `固态（推测） · ${latency}`, muted: false};
    if (media.kind === 'hdd') return {text: `机械盘（推测） · ${latency}`, muted: false};
    return {text: latency, muted: false};
  }

  function describeSkip(code) {
    if (!code) return '未测';
    return SKIP_REASONS[code] || String(code);
  }

  function skipReasonForSubitem(key, skipped) {
    const list = Array.isArray(skipped) ? skipped : [];
    const directMap = {
      cpu_single: ['cpu_single_no_samples', 'priority_unavailable', 'timeout'],
      cpu_multi: ['cpu_multi_no_samples', 'priority_unavailable', 'timeout'],
      mem_speed: ['mem_low', 'priority_unavailable', 'timeout'],
      mem_size: ['mem_low'],
      disk_rand_read: ['disk_rand_read_no_samples', 'disk_space', 'direct_io_unsupported', 'disk_error', 'priority_unavailable', 'timeout'],
      disk_rand_write: ['disk_rand_write_no_samples', 'disk_space', 'direct_io_unsupported', 'disk_error', 'priority_unavailable', 'timeout'],
      disk_seq_read: ['disk_seq_read_no_samples', 'disk_space', 'direct_io_unsupported', 'disk_error', 'priority_unavailable', 'timeout'],
      disk_seq_write: ['disk_seq_write_no_samples', 'disk_space', 'direct_io_unsupported', 'disk_error', 'priority_unavailable', 'timeout'],
    };
    for (const candidate of directMap[key] || []) {
      if (list.includes(candidate)) return describeSkip(candidate);
    }
    if (list.length > 0) return describeSkip(list[0]);
    return '数据不可用';
  }

  function historyNote(entry) {
    const notes = [];
    if (entry?.trigger === 'manual') notes.push('手动');
    if (entry?.high_load) notes.push('负载较高时测得');
    return notes.length ? notes.join(' · ') : '—';
  }

  function create({
    document: doc = root.document,
    serverNow = () => Date.now(),
    onOpenManagement = () => {},
    onRequestBenchmark = async () => ({ok: false}),
    canWrite = () => false,
  } = {}) {
    const container = el(doc, 'div', 'hw-pane');
    let currentAgent = null;
    let lastSignature = '';
    let cooldownTimer = null;
    let manualNextAtMap = new Map();
    let requestMessageMap = new Map();
    let requestingId = null;

    function nowMs() {
      const n = serverNow();
      return finite(n) && n > 0 ? n : Date.now();
    }

    function clearTimer() {
      if (cooldownTimer != null) {
        clearInterval(cooldownTimer);
        cooldownTimer = null;
      }
    }

    function effectiveNextManualAt(agent) {
      const id = agent?.agent_id || '';
      const fromServer = agent?.hardware?.benchmark?.next_manual_at || 0;
      const fromAction = manualNextAtMap.get(id) || 0;
      return Math.max(fromServer, fromAction);
    }

    function updateRetestButton(btn, feedbackNode, agent) {
      if (!btn) return;
      const id = agent?.agent_id || '';
      const nextAt = effectiveNextManualAt(agent);
      const remaining = nextAt > 0 ? nextAt - nowMs() : 0;
      const busy = requestingId === id;
      const offlineOrBlocked = !agent?.online || !!agent?.disabled_at || !!agent?.revoked || !canWrite(agent);

      if (busy) {
        btn.disabled = true;
        btn.textContent = '请求中…';
      } else if (remaining > 0) {
        btn.disabled = true;
        btn.textContent = formatCountdown(remaining);
      } else {
        btn.disabled = offlineOrBlocked;
        btn.textContent = '重新测试';
      }

      if (feedbackNode) {
        const msg = requestMessageMap.get(id);
        feedbackNode.textContent = msg?.text || '';
        feedbackNode.dataset.tone = msg?.tone || '';
        feedbackNode.hidden = !msg?.text;
      }
    }

    function renderSummaryBox(agent, hw) {
      const box = el(doc, 'section', 'details-box hw-summary-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '处理器与机器'));
      if (hw.collected_at) {
        head.append(el(doc, 'span', 'details-note', `采集于 ${formatTime(hw.collected_at)}`));
      }
      box.append(head);

      const grid = el(doc, 'div', 'hw-info-grid');
      const arch = agent?.state?.arch || '';
      const cpuName = hw.cpu_model ? `${hw.cpu_model}${hw.cpu_host ? '（宿主机）' : ''}` : '—';
      const cores = hw.cpu_cores || agent?.state?.cpu_cores;
      const cpuRow = el(doc, 'div', 'details-fact hw-fact');
      cpuRow.append(el(doc, 'span', 'details-label', '处理器'));
      const cpuVal = el(doc, 'div', 'hw-cpu-value');
      const cpuLine = el(doc, 'div', 'hw-cpu-line');
      cpuLine.append(el(doc, 'strong', 'hw-cpu-model', cpuName));
      if (cores) cpuLine.append(el(doc, 'span', 'details-note', `${cores} 核`));
      cpuVal.append(cpuLine);
      const flags = Array.isArray(hw.cpu_flags) ? hw.cpu_flags : [];
      if (flags.length) {
        const flagWrap = el(doc, 'div', 'hw-flags');
        for (const flag of flags) {
          flagWrap.append(el(doc, 'span', 'hw-flag-chip', formatCPUFlag(flag, arch)));
        }
        cpuVal.append(flagWrap);
      }
      cpuRow.append(cpuVal);

      const machineText = [hw.vendor, hw.product].filter(Boolean).join(' ') || '—';
      const machineRow = el(doc, 'div', 'details-fact hw-fact');
      machineRow.append(el(doc, 'span', 'details-label', '机器'), el(doc, 'span', '', machineText));

      const rawVirt = hw.virtualization || agent?.system_checks?.virtualization;
      const virtText = rawVirt ? (root.SystemChecks?.virtualization(rawVirt) || rawVirt) : '—';
      const virtRow = el(doc, 'div', 'details-fact hw-fact');
      virtRow.append(el(doc, 'span', 'details-label', '虚拟化'), el(doc, 'span', '', virtText));

      grid.append(cpuRow, machineRow, virtRow);
      box.append(grid);
      return box;
    }

    function renderDisksBox(hw) {
      const disks = Array.isArray(hw.disks) ? hw.disks : [];
      const box = el(doc, 'section', 'details-box hw-disks-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '磁盘'));
      let totalUsed = 0;
      let totalCap = 0;
      for (const d of disks) {
        if (finite(d.used)) totalUsed += d.used;
        if (finite(d.total)) totalCap += d.total;
      }
      const summaryText = disks.length
        ? `${disks.length} 块 · 合计已用 ${formatBytes(totalUsed)} / ${formatBytes(totalCap)}`
        : '暂无磁盘信息';
      head.append(el(doc, 'span', 'details-note hw-disks-summary', summaryText));
      box.append(head);

      if (!disks.length) {
        box.append(el(doc, 'p', 'details-note', '暂未采集到挂载磁盘数据'));
        return box;
      }

      const wrap = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-disks-table');
      const thead = el(doc, 'thead');
      const headRow = el(doc, 'tr');
      for (const col of ['挂载点', '容量', '已用', '文件系统', '型号', '盘型']) {
        const th = el(doc, 'th', '', col);
        th.scope = 'col';
        headRow.append(th);
      }
      thead.append(headRow);
      const tbody = el(doc, 'tbody');

      for (const disk of disks) {
        const tr = el(doc, 'tr');
        const pct = disk.total > 0 ? Math.min(100, Math.max(0, (disk.used / disk.total) * 100)) : 0;
        const over = pct >= DISK_ALERT_THRESHOLD;
        if (over) tr.dataset.overThreshold = 'true';

        const mountTd = el(doc, 'td', 'hw-disk-mount');
        mountTd.append(el(doc, 'code', '', disk.mount || '—'));

        const capTd = el(doc, 'td', 'hw-num', formatBytes(disk.total));

        const usedTd = el(doc, 'td', 'hw-disk-used');
        const usedWrap = el(doc, 'div', 'hw-disk-usage');
        const barTrack = el(doc, 'span', 'hw-bar-track');
        const barFill = el(doc, 'i', 'hw-bar-fill');
        barFill.style.width = `${pct.toFixed(1)}%`;
        barTrack.append(barFill);
        const usedText = el(doc, 'span', 'hw-disk-usage-text', `${formatBytes(disk.used)} (${pct.toFixed(1)}%)`);
        usedWrap.append(barTrack, usedText);
        usedTd.append(usedWrap);

        const fsTd = el(doc, 'td', '', disk.fs || '—');
        const modelTd = el(doc, 'td', 'hw-disk-model', disk.model || '—');

        const media = mediaLabel(disk.media);
        const mediaTd = el(doc, 'td', media.muted ? 'hw-disk-media is-muted' : 'hw-disk-media', media.text);

        tr.append(mountTd, capTd, usedTd, fsTd, modelTd, mediaTd);
        tbody.append(tr);
      }

      table.append(thead, tbody);
      wrap.append(table);
      box.append(wrap);
      return box;
    }

    function renderBenchmarkBox(agent, hw) {
      const bench = hw.benchmark || {enabled: true, state: 'pending', history: []};
      const state = bench.enabled === false ? 'disabled' : (bench.state || 'pending');
      const box = el(doc, 'section', 'details-box hw-bench-box');
      box.dataset.benchState = state;

      const head = el(doc, 'div', 'details-box-head hw-bench-head');
      const titleGroup = el(doc, 'div', 'hw-bench-title-group');
      titleGroup.append(el(doc, 'h2', '', '性能实测'));

      if (bench.container) {
        titleGroup.append(el(doc, 'span', 'hw-badge hw-badge-muted', '容器，仅供参考'));
      }
      if (state === 'ok' && bench.partial) {
        titleGroup.append(el(doc, 'span', 'hw-badge hw-badge-warn', '部分项未测'));
      }
      head.append(titleGroup);

      let retestBtn = null;
      let feedbackNode = null;
      if (state !== 'disabled' && state !== 'unsupported') {
        const actions = el(doc, 'div', 'hw-bench-actions');
        feedbackNode = el(doc, 'span', 'hw-bench-feedback');
        feedbackNode.setAttribute('role', 'status');
        feedbackNode.setAttribute('aria-live', 'polite');
        retestBtn = el(doc, 'button', 'hw-retest-btn', '重新测试');
        retestBtn.type = 'button';
        retestBtn.dataset.focusKey = 'hw-retest';
        retestBtn.addEventListener('click', async () => {
          const id = agent.agent_id;
          if (requestingId === id || retestBtn.disabled) return;
          requestingId = id;
          requestMessageMap.delete(id);
          updateRetestButton(retestBtn, feedbackNode, agent);
          try {
            const res = await onRequestBenchmark(id);
            if (res?.next_manual_at) {
              manualNextAtMap.set(id, res.next_manual_at);
            }
            if (res?.ok) {
              requestMessageMap.set(id, {text: '已请求，几分钟内更新', tone: 'ok'});
            } else if (res?.status === 429) {
              requestMessageMap.set(id, {text: '每小时最多手动重测一次', tone: 'warn'});
            } else {
              requestMessageMap.set(id, {text: res?.message || '请求失败，请稍后重试', tone: 'error'});
            }
          } catch {
            requestMessageMap.set(id, {text: '请求失败，请稍后重试', tone: 'error'});
          } finally {
            requestingId = null;
            updateRetestButton(retestBtn, feedbackNode, currentAgent || agent);
            ensureCooldownTimer(retestBtn, feedbackNode);
          }
        });
        updateRetestButton(retestBtn, feedbackNode, agent);
        ensureCooldownTimer(retestBtn, feedbackNode);
        actions.append(feedbackNode, retestBtn);
        head.append(actions);
      }
      box.append(head);

      const latest = bench.latest;
      if (state !== 'disabled' && latest && finite(latest.measured_at)) {
        const nextDue = latest.measured_at + WEEK_MS;
        const metaLine = el(
          doc,
          'div',
          'details-note hw-bench-meta',
          `测试时间 ${formatTime(latest.measured_at)} · 用时 ${formatDuration(latest.duration_ms)} · 预计下次 ${formatTime(nextDue)}`
        );
        box.append(metaLine);
      }

      if (state === 'disabled') {
        const disabledWrap = el(doc, 'div', 'hw-bench-empty');
        disabledWrap.append(el(doc, 'span', 'hw-bench-state-title', '性能测试已关闭'));
        const goMgmt = el(doc, 'button', 'hw-link-btn', '前往“管理”开启');
        goMgmt.type = 'button';
        goMgmt.addEventListener('click', () => onOpenManagement());
        disabledWrap.append(goMgmt);
        box.append(disabledWrap);
        return box;
      }

      if (state === 'pending') {
        const pendingWrap = el(doc, 'div', 'hw-bench-pending');
        pendingWrap.append(
          el(doc, 'div', 'hw-score-big is-pending', '待测'),
          el(doc, 'p', 'details-note hw-bench-pending-note', 'Agent 启动后会在负载较低时自动运行首次性能实测，也可点击右上角“重新测试”立即触发。')
        );
        box.append(pendingWrap);
        return box;
      }

      if (state === 'unsupported') {
        const unsupWrap = el(doc, 'div', 'hw-bench-empty');
        unsupWrap.append(
          el(doc, 'span', 'hw-bench-state-title', '此机器不支持'),
          el(doc, 'span', 'details-note', '当前系统或运行环境不支持性能实测。')
        );
        box.append(unsupWrap);
        return box;
      }

      if (state === 'failed') {
        const reasons = (latest?.skipped || []).map(describeSkip).join('、') || '未能取得有效采样';
        const failWrap = el(doc, 'div', 'hw-bench-empty');
        failWrap.append(
          el(doc, 'span', 'hw-bench-state-title is-danger', '测试失败'),
          el(doc, 'span', 'details-note', `原因：${reasons}`)
        );
        box.append(failWrap);
        return box;
      }

      // state === 'ok'
      const body = el(doc, 'div', 'hw-bench-body');
      const left = el(doc, 'div', 'hw-bench-score-col');
      const perfValue = finite(bench.performance) ? formatScore(bench.performance) : '—';
      left.append(
        el(doc, 'div', 'hw-score-big', perfValue),
        el(doc, 'div', 'hw-score-caption', '性能分')
      );

      const scoreModel = root.DeviceScores?.forAgent?.(agent);
      const resPart = scoreModel?.overall?.parts?.find(p => p.key === 'resources');
      const formula = el(doc, 'div', 'hw-score-formula');
      formula.append(el(doc, 'div', 'hw-formula-rule', '资源 = 性能 × 60% + 余量 × 40%'));
      if (finite(resPart?.score) && finite(resPart?.performance) && finite(resPart?.headroom)) {
        formula.append(el(
          doc,
          'div',
          'hw-formula-calc',
          `${formatScore(resPart.score)} = ${formatScore(resPart.performance)} × 60% + ${formatScore(resPart.headroom)} × 40%`
        ));
      }
      left.append(formula);

      const right = el(doc, 'div', 'hw-bench-subscores');
      const subscores = bench.subscores || {};
      const ramTotal = agent?.state?.ram_total;
      const items = [
        {key: 'cpu_single', label: 'CPU 单核', raw: finite(latest?.cpu_single) ? formatOps(latest.cpu_single) : null, score: subscores.cpu_single},
        {key: 'cpu_multi', label: 'CPU 多核', raw: finite(latest?.cpu_multi) ? formatOps(latest.cpu_multi) : null, score: subscores.cpu_multi},
        {key: 'mem_speed', label: '内存速度', raw: finite(latest?.mem_gbps) ? formatFixed1(latest.mem_gbps, 'GB/s') : null, score: subscores.mem_speed},
        {key: 'mem_size', label: '内存容量', raw: finite(ramTotal) && ramTotal > 0 ? formatBytes(ramTotal) : null, score: subscores.mem_size},
        {key: 'disk_rand_read', label: '随机读延迟', raw: finite(latest?.disk_rand_read_us) ? formatMsFromUs(latest.disk_rand_read_us) : null, score: subscores.disk_rand_read},
        {key: 'disk_rand_write', label: '随机写延迟', raw: finite(latest?.disk_rand_write_us) ? formatMsFromUs(latest.disk_rand_write_us) : null, score: subscores.disk_rand_write},
        {key: 'disk_seq_read', label: '顺序读', raw: finite(latest?.disk_seq_read_mbps) ? formatFixed1(latest.disk_seq_read_mbps, 'MB/s') : null, score: subscores.disk_seq_read},
        {key: 'disk_seq_write', label: '顺序写', raw: finite(latest?.disk_seq_write_mbps) ? formatFixed1(latest.disk_seq_write_mbps, 'MB/s') : null, score: subscores.disk_seq_write},
      ];

      for (const item of items) {
        const row = el(doc, 'div', 'hw-subscore-row');
        row.dataset.subitem = item.key;
        row.append(el(doc, 'span', 'hw-subscore-label', item.label));
        if (item.raw != null && finite(item.score)) {
          const pct = Math.max(0, Math.min(100, item.score));
          const track = el(doc, 'span', 'hw-subscore-track');
          const fill = el(doc, 'i');
          fill.style.width = `${pct.toFixed(1)}%`;
          track.append(fill);
          row.append(
            el(doc, 'span', 'hw-subscore-raw', item.raw),
            track,
            el(doc, 'span', 'hw-subscore-val', formatScore(item.score))
          );
        } else {
          row.classList.add('is-skipped');
          row.append(el(doc, 'span', 'hw-subscore-skip', `未测 · ${skipReasonForSubitem(item.key, latest?.skipped)}`));
        }
        right.append(row);
      }

      body.append(left, right);
      box.append(body);

      const history = Array.isArray(bench.history) ? bench.history.slice(0, 8) : [];
      if (history.length) {
        const details = el(doc, 'details', 'hw-history');
        details.append(el(doc, 'summary', '', `最近 ${history.length} 次实测记录`));
        const scroll = el(doc, 'div', 'hw-table-scroll');
        const table = el(doc, 'table', 'hw-history-table');
        const thead = el(doc, 'thead');
        const htr = el(doc, 'tr');
        for (const col of ['时间', '用时', 'CPU 单核', 'CPU 多核', '内存速度', '随机读', '随机写', '顺序读', '顺序写', '备注']) {
          const th = el(doc, 'th', '', col);
          th.scope = 'col';
          htr.append(th);
        }
        thead.append(htr);
        const tbody = el(doc, 'tbody');
        for (const entry of history) {
          const tr = el(doc, 'tr');
          tr.append(
            el(doc, 'td', 'hw-nowrap', formatTime(entry.measured_at)),
            el(doc, 'td', 'hw-num', formatDuration(entry.duration_ms)),
            el(doc, 'td', 'hw-num', finite(entry.cpu_single) ? formatOps(entry.cpu_single) : '—'),
            el(doc, 'td', 'hw-num', finite(entry.cpu_multi) ? formatOps(entry.cpu_multi) : '—'),
            el(doc, 'td', 'hw-num', finite(entry.mem_gbps) ? formatFixed1(entry.mem_gbps, 'GB/s') : '—'),
            el(doc, 'td', 'hw-num', finite(entry.disk_rand_read_us) ? formatMsFromUs(entry.disk_rand_read_us) : '—'),
            el(doc, 'td', 'hw-num', finite(entry.disk_rand_write_us) ? formatMsFromUs(entry.disk_rand_write_us) : '—'),
            el(doc, 'td', 'hw-num', finite(entry.disk_seq_read_mbps) ? formatFixed1(entry.disk_seq_read_mbps, 'MB/s') : '—'),
            el(doc, 'td', 'hw-num', finite(entry.disk_seq_write_mbps) ? formatFixed1(entry.disk_seq_write_mbps, 'MB/s') : '—'),
            el(doc, 'td', 'hw-history-note', historyNote(entry))
          );
          tbody.append(tr);
        }
        table.append(thead, tbody);
        scroll.append(table);
        details.append(scroll);
        box.append(details);
      }

      return box;
    }

    function ensureCooldownTimer(btn, feedbackNode) {
      clearTimer();
      if (!currentAgent || !btn || !btn.isConnected) return;
      const nextAt = effectiveNextManualAt(currentAgent);
      if (nextAt <= nowMs()) return;
      cooldownTimer = setInterval(() => {
        if (!btn.isConnected || !currentAgent) {
          clearTimer();
          return;
        }
        updateRetestButton(btn, feedbackNode, currentAgent);
        if (effectiveNextManualAt(currentAgent) <= nowMs()) {
          clearTimer();
        }
      }, 1000);
    }

    function update(agent) {
      currentAgent = agent || null;
      if (!agent) {
        clearTimer();
        container.replaceChildren();
        lastSignature = '';
        return;
      }
      const id = agent.agent_id;
      const scoreModel = root.DeviceScores?.forAgent?.(agent);
      const resPart = scoreModel?.overall?.parts?.find(p => p.key === 'resources');
      const sig = JSON.stringify([
        id,
        agent.online,
        agent.disabled_at,
        agent.revoked,
        agent.state?.arch,
        agent.state?.cpu_cores,
        agent.state?.ram_total,
        agent.system_checks?.virtualization,
        agent.hardware,
        resPart?.score,
        resPart?.performance,
        resPart?.headroom,
        manualNextAtMap.get(id) || 0,
        requestMessageMap.get(id) || null,
        requestingId === id,
        canWrite(agent),
      ]);
      if (sig === lastSignature) return;
      lastSignature = sig;
      clearTimer();

      const hw = agent.hardware;
      if (!hw) {
        const emptyBox = el(doc, 'section', 'details-box hw-empty-box');
        emptyBox.append(
          el(doc, 'h2', '', '硬件信息'),
          el(doc, 'p', 'details-note', agent.detail_loaded ? '暂无硬件采集数据（需要支持硬件上报的 Agent 版本）' : '正在读取硬件信息…')
        );
        container.replaceChildren(emptyBox);
        return;
      }

      container.replaceChildren(
        renderSummaryBox(agent, hw),
        renderDisksBox(hw),
        renderBenchmarkBox(agent, hw)
      );
      const btn = container.querySelector('.hw-retest-btn');
      const fb = container.querySelector('.hw-bench-feedback');
      if (btn) ensureCooldownTimer(btn, fb);
    }

    function destroy() {
      clearTimer();
      currentAgent = null;
      lastSignature = '';
    }

    return {node: container, update, destroy};
  }

  const api = {
    create,
    formatCPUFlag,
    formatBytes,
    formatOps,
    formatMsFromUs,
    formatFixed1,
    formatScore,
    formatCountdown,
    mediaLabel,
    describeSkip,
    historyNote,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.HardwarePanel = api;
})(globalThis);
