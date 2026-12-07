/* Device Details -> Hardware tab: CPU, memory, physical disk tree + disk alerts, physical NICs, board/firmware, and benchmark view. */
(function (root) {
  'use strict';

  const WEEK_MS = 7 * 86400 * 1000;
  const DISK_ALERT_THRESHOLD = 90;

  const SKIP_REASONS = {
    cpu_single_no_samples: '未能完成采样',
    cpu_multi_no_samples: '未能完成采样',
    mem_low: '可用内存不足 32 MiB',
    disk_space: '剩余空间不足 1 GiB',
    direct_io_unsupported: '无法绕过缓存',
    disk_error: '磁盘读写出错',
    disk_rand_read_no_samples: '未能完成采样',
    disk_rand_read_timeout: '超时（单次超过 750 ms）',
    disk_rand_write_no_samples: '未能完成采样',
    disk_rand_write_timeout: '超时（单次超过 750 ms）',
    disk_seq_read_no_samples: '未能完成采样',
    disk_seq_write_no_samples: '未能完成采样',
    priority_unavailable: '无法降低进程优先级',
    timeout: '测试超时',
    unsupported: '当前系统不支持',
  };

  const BENCH_WEIGHTS = {
    cpu_single: 15,
    cpu_multi: 25,
    mem_size: 25,
    mem_speed: 5,
    disk_rand_read: 12,
    disk_rand_write: 12,
    disk_seq_read: 3,
    disk_seq_write: 3,
  };

  const BENCH_REF_INFO = {
    cpu_single: {hardware: 'Ryzen 9 9950X', fallbackRef: 6749.0991822256965, unit: 'workloads/s'},
    cpu_multi: {hardware: 'Threadripper PRO 9995WX', fallbackRef: 441112.9855707541, unit: 'workloads/s'},
    mem_size: {hardware: '内存容量 256 GiB', fallbackRef: 274877906944, unit: 'bytes'},
    mem_speed: {hardware: 'DDR5-6400 桌面平台', fallbackRef: 21.67630102953913, unit: 'GB/s'},
    disk_rand_read: {hardware: 'PCIe 5.0 NVMe', fallbackRef: 0.05, unit: 'ms', lowerIsBetter: true},
    disk_rand_write: {hardware: 'PCIe 5.0 NVMe', fallbackRef: 0.02, unit: 'ms', lowerIsBetter: true},
    disk_seq_read: {hardware: 'PCIe 5.0 NVMe', fallbackRef: 14000, unit: 'MB/s'},
    disk_seq_write: {hardware: 'PCIe 5.0 NVMe', fallbackRef: 12000, unit: 'MB/s'},
  };

  const SWAP_TYPE_LABELS = {
    file: '文件',
    partition: '分区',
    zram: 'zram',
  };

  const VIRT_LABELS = {
    kvm: 'KVM',
    qemu: 'QEMU',
    xen: 'Xen',
    vmware: 'VMware',
    virtualbox: 'VirtualBox',
    'hyper-v': 'Hyper-V',
    'virtual machine': '虚拟机',
    bhyve: 'bhyve',
    parallels: 'Parallels',
    'amazon ec2': 'Amazon EC2',
    wsl: 'WSL',
    vm: '虚拟机',
    container: '容器',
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

  function formatMs(ms) {
    if (!finite(ms) || ms < 0) return '—';
    if (ms === 0) return '0 ms';
    if (ms >= 100) return `${Math.round(ms)} ms`;
    if (ms >= 10) return `${Number(ms.toPrecision(2))} ms`;
    if (ms < 0.1) return `${Number(ms.toFixed(2))} ms`;
    return `${ms.toPrecision(2)} ms`;
  }

  function formatMsFromUs(us) {
    if (!finite(us) || us < 0) return '—';
    return formatMs(us / 1000);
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

  function formatSecondsDuration(seconds) {
    if (!finite(seconds) || seconds <= 0) return '—';
    const s = Math.round(seconds);
    if (s < 60) return `${s} 秒`;
    const mins = Math.floor(s / 60);
    const rem = s % 60;
    return rem > 0 && mins < 10 ? `${mins} 分 ${rem} 秒` : `${mins} 分钟`;
  }

  function formatCountdown(ms) {
    const totalSeconds = Math.max(0, Math.ceil(ms / 1000));
    const minutes = Math.floor(totalSeconds / 60);
    const seconds = totalSeconds % 60;
    return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')} 后可再测`;
  }

  function formatFrequency(mhz) {
    if (!finite(mhz) || mhz <= 0) return '—';
    if (mhz >= 1000) return `${(mhz / 1000).toFixed(2)} GHz`;
    return `${Math.round(mhz)} MHz`;
  }

  function formatNicSpeed(mbps) {
    if (!finite(mbps) || mbps <= 0) return '—';
    if (mbps >= 1000) {
      const gbps = mbps / 1000;
      return `${Number.isInteger(gbps) ? gbps : gbps.toFixed(1)} Gb/s`;
    }
    return `${mbps} Mb/s`;
  }

  function formatVirtualization(raw) {
    if (!raw) return '—';
    const lower = String(raw).toLowerCase();
    if (Object.hasOwn(VIRT_LABELS, lower)) return VIRT_LABELS[lower];
    return root.SystemChecks?.virtualization?.(raw) || String(raw);
  }

  function formatReferenceValue(key, refValue) {
    if (!finite(refValue) || refValue <= 0) return '—';
    switch (key) {
      case 'cpu_single':
      case 'cpu_multi':
        return formatOps(refValue);
      case 'mem_size':
        return formatBytes(refValue);
      case 'mem_speed':
        return formatFixed1(refValue, 'GB/s');
      case 'disk_rand_read':
      case 'disk_rand_write':
        return formatMs(refValue);
      case 'disk_seq_read':
      case 'disk_seq_write':
        return `${new Intl.NumberFormat('en-US', {maximumFractionDigits: 0}).format(Math.round(refValue))} MB/s`;
      default:
        return String(refValue);
    }
  }

  function scoreTooltipText(key, metric) {
    const info = BENCH_REF_INFO[key];
    if (!info) return '';
    const refVal = finite(metric?.reference) && metric.reference > 0 ? metric.reference : info.fallbackRef;
    const refStr = formatReferenceValue(key, refVal);
    const lines = [
      key === 'mem_size'
        ? `参考：${refStr}`
        : `参考硬件：${info.hardware}（${refStr}）`,
    ];
    if (finite(metric?.top_percent) && metric.top_percent > 100) {
      lines.push(`实测为顶级的 ${Math.round(metric.top_percent)}%`);
    }
    return lines.join('\n');
  }

  function mediaLabel(media) {
    if (!media) return {text: '未开 root 采集', muted: true};
    const latency = `随机读 ${formatMsFromUs(media.median_us)}`;
    if (media.kind === 'ssd') return {text: `固态（推测） · ${latency}`, muted: false};
    if (media.kind === 'hdd') return {text: `机械盘（推测） · ${latency}`, muted: false};
    return {text: latency, muted: false};
  }

  function mediaProbeDisplay(probe, disk, agent) {
    if (probe) {
      switch (probe.status) {
        case 'ssd':
          return {main: '固态（推测）', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
        case 'hdd':
          return {main: '机械盘（推测）', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
        case 'latency_only':
          return {main: `延迟 ${formatMsFromUs(probe.median_us)}`, sub: '', muted: false};
        case 'unmounted':
          return {main: '未挂载，无法判断', sub: '', muted: true};
        case 'read_only':
          return {main: '只读，无法判断', sub: '', muted: true};
        case 'insufficient_space':
          return {main: '空间不足，未判断', sub: '', muted: true};
        case 'write_too_slow':
          return {main: '写入过慢，未判断', sub: '', muted: true};
        case 'unavailable':
          return {main: '无法判断', sub: '', muted: true};
        default:
          if (finite(probe.median_us) && probe.median_us > 0) {
            const seq = probe.seq_median_us;
            if (probe.median_us <= 1000) {
              return {main: '固态（推测）', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
            }
            if (probe.median_us >= 10000 || (probe.median_us >= 3000 && finite(seq) && seq > 0 && probe.median_us / seq >= 8)) {
              return {main: '机械盘（推测）', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
            }
            return {main: `延迟 ${formatMsFromUs(probe.median_us)}`, sub: '', muted: false};
          }
          return {main: '无法判断', sub: '', muted: true};
      }
    }
    if (disk?.unused) return {main: '未挂载，无法判断', sub: '', muted: true};
    const rootStatus = agent?.system_checks?.root_status;
    if (rootStatus && rootStatus !== 'ok') return {main: '未开 root 采集', sub: '', muted: true};
    if (!rootStatus && !(agent?.hardware?.disk_media?.length)) return {main: '未开 root 采集', sub: '', muted: true};
    return {main: '等待判断', sub: '', muted: true};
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
    if (entry?.legacy) notes.push('旧测法 · 不计分');
    if (entry?.trigger === 'manual') notes.push('手动');
    if (entry?.high_load) notes.push('负载较高时测得');
    return notes.length ? notes.join(' · ') : '—';
  }

  function isRandomDiskTimeout(entry, key) {
    const skipped = Array.isArray(entry?.skipped) ? entry.skipped : [];
    if (skipped.includes(`${key}_timeout`)) return true;
    return (key === 'disk_rand_write' || finite(entry?.disk_seq_write_mbps)) && skipped.includes(`${key}_no_samples`);
  }

  function computeEntryScore(entry, ramTotal, metricsRef) {
    if (!entry || entry.legacy) return null;
    const refOf = key => {
      const r = metricsRef?.[key]?.reference;
      return finite(r) && r > 0 ? r : BENCH_REF_INFO[key].fallbackRef;
    };
    const pairs = [
      ['cpu_single', entry.cpu_single, false],
      ['cpu_multi', entry.cpu_multi, false],
      ['mem_size', finite(ramTotal) && ramTotal > 0 ? ramTotal : null, false],
      ['mem_speed', entry.mem_gbps, false],
      ['disk_rand_read', finite(entry.disk_rand_read_p90_us) ? entry.disk_rand_read_p90_us / 1000 : null, true],
      ['disk_rand_write', finite(entry.disk_rand_write_p90_us) ? entry.disk_rand_write_p90_us / 1000 : null, true],
      ['disk_seq_read', entry.disk_seq_read_mbps, false],
      ['disk_seq_write', entry.disk_seq_write_mbps, false],
    ];
    let weighted = 0;
    let totalW = 0;
    let measured = false;
    for (const [key, val, lower] of pairs) {
      const w = BENCH_WEIGHTS[key];
      const ref = refOf(key);
      if (finite(val) && val > 0 && ref > 0) {
        const ratio = lower ? ref / val : val / ref;
        const sc = Math.min(100, Math.max(0, ratio * 100));
        weighted += w * sc;
        totalW += w;
        if (key !== 'mem_size') measured = true;
      } else if (lower && isRandomDiskTimeout(entry, key)) {
        totalW += w;
        measured = true;
      }
    }
    if (!measured || totalW <= 0) return null;
    return weighted / totalW;
  }

  function diskAlertIconSVG(doc, size = 16) {
    const NS = 'http://www.w3.org/2000/svg';
    const svg = doc.createElementNS(NS, 'svg');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('width', String(size));
    svg.setAttribute('height', String(size));
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('class', 'hw-disk-alert-svg');
    const tri = doc.createElementNS(NS, 'path');
    tri.setAttribute('d', 'M8 1.2 15.2 14.4H.8z');
    tri.setAttribute('class', 'hw-disk-alert-tri');
    const bang = doc.createElementNS(NS, 'path');
    bang.setAttribute('d', 'M8 6v3.8M8 11.8v.2');
    bang.setAttribute('class', 'hw-disk-alert-bang');
    bang.setAttribute('stroke-width', '1.7');
    bang.setAttribute('stroke-linecap', 'round');
    svg.append(tri, bang);
    return svg;
  }

  function buildUsageMap(agent, hw) {
    const map = new Map();
    const usages = Array.isArray(agent?.state?.volume_usage) ? agent.state.volume_usage : [];
    for (const u of usages) {
      if (u?.mount) map.set(u.mount, {used: u.used_bytes, total: u.total_bytes});
    }
    const legacyDisks = Array.isArray(hw?.disks) ? hw.disks : [];
    for (const d of legacyDisks) {
      if (d?.mount && !map.has(d.mount)) {
        map.set(d.mount, {used: d.used, total: d.total});
      }
    }
    return map;
  }

  function hasUsableCapacity(usage) {
    return Boolean(usage && ((finite(usage.total) && usage.total > 0) || (finite(usage.used) && usage.used > 0)));
  }

  function pickVolumeMounts(mounts) {
    const unique = [];
    const seen = new Set();
    for (const raw of Array.isArray(mounts) ? mounts : []) {
      if (typeof raw !== 'string' || !raw || seen.has(raw)) continue;
      seen.add(raw);
      unique.push(raw);
    }
    if (!unique.length) return {primary: null, others: []};
    let primary = unique[0];
    for (let i = 1; i < unique.length; i++) {
      const m = unique[i];
      if (m === '/') {
        primary = m;
        break;
      }
      if (primary !== '/' && m.length < primary.length) {
        primary = m;
      }
    }
    const others = unique.filter(m => m !== primary);
    return {primary, others};
  }

  function findVolumeUsage(picked, usageByMount) {
    if (!picked?.primary || !usageByMount) return null;
    const ordered = [picked.primary, ...(picked.others || [])];
    for (const m of ordered) {
      const u = usageByMount.get(m);
      if (hasUsableCapacity(u)) return u;
    }
    return usageByMount.get(picked.primary) || null;
  }

  function summarizeMountedUsage(physicalDisks, usageByMount) {
    let used = 0;
    let total = 0;
    if (!usageByMount || typeof usageByMount.entries !== 'function' || usageByMount.size === 0) {
      return {used, total};
    }

    const claimedMounts = new Set();
    const disks = Array.isArray(physicalDisks) ? physicalDisks : [];
    for (const disk of disks) {
      const volumes = Array.isArray(disk?.volumes) ? disk.volumes : [];
      for (const vol of volumes) {
        if (!vol) continue;
        const {primary, others} = pickVolumeMounts(vol.mounts);
        if (!primary) continue;
        const ordered = [primary, ...others];
        let matched = null;
        for (const m of ordered) {
          if (claimedMounts.has(m)) continue;
          const u = usageByMount.get(m);
          if (hasUsableCapacity(u)) {
            matched = u;
            break;
          }
        }
        for (const m of ordered) {
          claimedMounts.add(m);
        }
        if (matched) {
          if (finite(matched.used)) used += matched.used;
          if (finite(matched.total)) total += matched.total;
        }
      }
    }

    const seenUnclaimed = new Set();
    for (const [mount, u] of usageByMount.entries()) {
      if (claimedMounts.has(mount)) continue;
      if (!u || (!finite(u.used) && !finite(u.total))) continue;
      const key = `${finite(u.used) ? u.used : ''}:${finite(u.total) ? u.total : ''}`;
      if (seenUnclaimed.has(key)) continue;
      seenUnclaimed.add(key);
      if (finite(u.used)) used += u.used;
      if (finite(u.total)) total += u.total;
    }

    return {used, total};
  }

  function buildMediaMap(hw) {
    const map = new Map();
    const list = Array.isArray(hw?.disk_media) ? hw.disk_media : [];
    for (const probe of list) {
      if (!probe?.device) continue;
      const dev = String(probe.device).replace(/^\/dev\//, '');
      map.set(dev, probe);
    }
    return map;
  }

  function buildVolumeDepths(disk) {
    const children = (Array.isArray(disk?.volumes) ? disk.volumes : []).filter(v => v && v.kind !== 'disk');
    const byName = new Map(children.map(v => [v.device, v]));
    const parentSet = new Set(children.map(v => v.parent).filter(Boolean));
    const depthOf = vol => {
      let depth = 1;
      let cur = vol.parent;
      const seen = new Set([vol.device]);
      while (cur && cur !== disk.device && !seen.has(cur)) {
        seen.add(cur);
        const parentVol = byName.get(cur);
        if (!parentVol) break;
        depth++;
        cur = parentVol.parent;
      }
      return depth;
    };
    const visible = [];
    for (const vol of children) {
      const hasMounts = Array.isArray(vol.mounts) && vol.mounts.length > 0;
      const hasFS = Boolean(vol.fs);
      const hasChildren = parentSet.has(vol.device);
      if (!hasMounts && !hasFS && !hasChildren) continue;
      visible.push({vol, depth: depthOf(vol), hasChildren});
    }
    return visible;
  }

  function renderUsageCell(doc, usage) {
    const td = el(doc, 'td', 'hw-disk-used');
    if (!usage || !finite(usage.total) || usage.total <= 0) {
      td.textContent = '—';
      return {td, over: false};
    }
    const used = finite(usage.used) ? usage.used : 0;
    const pct = Math.min(100, Math.max(0, (used / usage.total) * 100));
    const over = pct >= DISK_ALERT_THRESHOLD;
    const wrap = el(doc, 'div', 'hw-disk-usage');
    const track = el(doc, 'span', 'hw-bar-track');
    const fill = el(doc, 'i', 'hw-bar-fill');
    fill.style.width = `${pct.toFixed(1)}%`;
    track.append(fill);
    const pctStr = pct >= 10 ? `${Math.round(pct)}%` : `${pct.toFixed(1)}%`;
    const text = el(doc, 'span', 'hw-disk-usage-text', `${formatBytes(used)} · ${pctStr}`);
    wrap.append(track, text);
    td.append(wrap);
    return {td, over};
  }

  function create({
    document: doc = root.document,
    serverNow = () => Date.now(),
    onOpenManagement = () => {},
    onRequestBenchmark = async () => ({ok: false}),
    onAcknowledgeDiskFault = async () => ({ok: false}),
    diskAckError = () => '',
    readDiskEvents = null,
    canWrite = () => false,
    canEditDisk = null,
  } = {}) {
    const container = el(doc, 'div', 'hw-pane');
    let currentAgent = null;
    let lastSignature = '';
    let cooldownTimer = null;
    let manualNextAtMap = new Map();
    let requestMessageMap = new Map();
    let requestingId = null;
    let ackingId = null;
    let eventsDialog = null;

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

    function closeEventsDialog() {
      if (eventsDialog) {
        try { eventsDialog.close(); } catch { /* noop */ }
        eventsDialog.remove();
        eventsDialog = null;
      }
    }

    async function openDiskEventsDialog(agent, trigger) {
      if (!agent?.agent_id || typeof readDiskEvents !== 'function') return;
      closeEventsDialog();
      const dialog = el(doc, 'dialog', 'dashboard-dialog hw-disk-events-dialog');
      const content = el(doc, 'div', 'shell-content hw-events-content');
      content.append(el(doc, 'p', 'details-note', '正在加载告警记录…'));
      const actions = el(doc, 'div', 'shell-actions');
      const closeBtn = el(doc, 'button', '', '关闭');
      closeBtn.type = 'button';
      actions.append(closeBtn);
      dialog.append(content, actions);
      doc.body.append(dialog);
      eventsDialog = dialog;

      const shell = root.DialogShell?.attach(dialog, {
        size: 'medium',
        title: '磁盘告警记录',
        subtitle: agent.name || agent.state?.hostname || '',
        guard: false,
        onclose() {
          if (eventsDialog === dialog) eventsDialog = null;
          dialog.remove();
        },
      });
      closeBtn.addEventListener('click', () => shell ? shell.close() : dialog.close());
      if (shell) shell.open(trigger);
      else dialog.showModal();

      try {
        const res = await readDiskEvents(agent.agent_id);
        if (!dialog.isConnected) return;
        const items = Array.isArray(res?.items) ? res.items : [];
        if (!items.length) {
          content.replaceChildren(el(doc, 'p', 'details-note', '最近 30 天内没有磁盘告警记录。'));
          return;
        }
        const M = root.DashboardModel;
        const now = nowMs();
        const scroll = el(doc, 'div', 'hw-table-scroll');
        const table = el(doc, 'table', 'hw-disks-table hw-events-table');
        const thead = el(doc, 'thead');
        const htr = el(doc, 'tr');
        for (const col of ['时间', '盘名', '原因', '时长']) {
          const th = el(doc, 'th', '', col);
          th.scope = 'col';
          htr.append(th);
        }
        thead.append(htr);
        const tbody = el(doc, 'tbody');
        for (const ev of items) {
          const tr = el(doc, 'tr');
          const active = ev.ended_at == null;
          const timeTd = el(doc, 'td', 'hw-nowrap');
          timeTd.append(el(doc, 'span', '', formatTime(ev.started_at)));
          if (active) {
            const pill = el(doc, 'span', 'hw-disk-stall-badge hw-event-live', '进行中');
            timeTd.append(pill);
          }
          const devTd = el(doc, 'td', 'hw-nowrap');
          devTd.append(el(doc, 'code', '', ev.device || '—'));
          const reasonStr = M?.diskEventReasonText
            ? M.diskEventReasonText(ev, agent, {active, now})
            : (ev.reason || '磁盘异常');
          const reasonTd = el(doc, 'td', '', reasonStr);
          let durText = '—';
          if (ev.reason === 'slow' && finite(ev.probe_ms) && ev.probe_ms > 0) {
            durText = `${Math.max(1, Math.round(ev.probe_ms / 1000))} 秒`;
          } else if (finite(ev.duration_seconds) && ev.duration_seconds > 0) {
            durText = formatSecondsDuration(ev.duration_seconds);
          } else if (active && finite(ev.started_at) && ev.started_at > 0) {
            durText = formatSecondsDuration(Math.max(1, Math.floor((now - ev.started_at) / 1000)));
          }
          const durTd = el(doc, 'td', 'hw-num', durText);
          tr.append(timeTd, devTd, reasonTd, durTd);
          tbody.append(tr);
        }
        table.append(thead, tbody);
        scroll.append(table);
        content.replaceChildren(scroll);
      } catch {
        if (dialog.isConnected) {
          content.replaceChildren(el(doc, 'div', 'dashboard-dialog-error', '加载告警记录失败，请关闭后重试。'));
        }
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

    function kvRow(grid, label, valueNodeOrText, {bold = false, muted = false} = {}) {
      grid.append(el(doc, 'span', 'hw-kv-label', label));
      if (typeof valueNodeOrText === 'string') {
        const cls = bold ? 'hw-kv-value is-bold' : muted ? 'hw-kv-value is-muted' : 'hw-kv-value';
        grid.append(el(doc, 'span', cls, valueNodeOrText));
      } else {
        grid.append(valueNodeOrText);
      }
    }

    function renderCPUBox(agent, hw) {
      const details = hw.details || {};
      const box = el(doc, 'section', 'details-box hw-cpu-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '处理器'));
      box.append(head);

      const grid = el(doc, 'div', 'hw-kv-grid');
      const arch = details.arch || agent?.state?.arch || '';
      const cpuName = hw.cpu_model ? `${hw.cpu_model}${hw.cpu_host ? '（宿主机）' : ''}` : '—';
      kvRow(grid, '型号', cpuName, {bold: Boolean(hw.cpu_model), muted: !hw.cpu_model});
      kvRow(grid, '架构', arch || '—', {muted: !arch});

      const specParts = [];
      if (details.cpu_sockets > 0) specParts.push(`${details.cpu_sockets} 插槽`);
      if (details.physical_cores > 0) specParts.push(`${details.physical_cores} 核`);
      if (details.cpu_threads > 0) specParts.push(`${details.cpu_threads} 线程`);
      const fallbackCores = hw.cpu_cores || agent?.state?.cpu_cores;
      const specText = specParts.length ? specParts.join(' · ') : (fallbackCores ? `${fallbackCores} 核` : '—');
      kvRow(grid, '规格', specText, {muted: specText === '—'});

      const freqText = formatFrequency(details.frequency_mhz);
      kvRow(grid, '主频', freqText, {muted: freqText === '—'});

      const cacheParts = [];
      if (details.l1d_bytes > 0) cacheParts.push(`L1d ${formatBytes(details.l1d_bytes)}`);
      if (details.l2_bytes > 0) cacheParts.push(`L2 ${formatBytes(details.l2_bytes)}`);
      if (details.l3_bytes > 0) cacheParts.push(`L3 ${formatBytes(details.l3_bytes)}`);
      const cacheText = cacheParts.length ? cacheParts.join(' · ') : '—';
      kvRow(grid, '缓存', cacheText, {muted: cacheText === '—'});

      const flags = Array.isArray(hw.cpu_flags) ? hw.cpu_flags : [];
      if (flags.length) {
        const flagWrap = el(doc, 'div', 'hw-flags');
        for (const flag of flags) {
          flagWrap.append(el(doc, 'span', 'hw-flag-chip', formatCPUFlag(flag, arch)));
        }
        kvRow(grid, '特性', flagWrap);
      } else {
        kvRow(grid, '特性', '—', {muted: true});
      }

      box.append(grid);
      return box;
    }

    function renderMemoryBox(agent, hw) {
      const state = agent?.state || {};
      const details = hw.details || {};
      const box = el(doc, 'section', 'details-box hw-memory-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '内存'));
      box.append(head);

      const grid = el(doc, 'div', 'hw-kv-grid');
      const ramTotalText = finite(state.ram_total) && state.ram_total > 0 ? formatBytes(state.ram_total) : '—';
      kvRow(grid, '总量', ramTotalText, {bold: ramTotalText !== '—', muted: ramTotalText === '—'});

      const ramAvailText = finite(state.ram_available_bytes) ? formatBytes(state.ram_available_bytes) : '—';
      kvRow(grid, '可用', ramAvailText, {muted: ramAvailText === '—'});

      let swapText = '—';
      if (finite(state.swap_total)) {
        swapText = state.swap_total === 0
          ? '无 Swap'
          : `${formatBytes(state.swap_total)} · 已用 ${formatBytes(state.swap_used || 0)}`;
      }
      kvRow(grid, 'Swap', swapText, {muted: swapText === '—' || swapText === '无 Swap'});

      const swapTypes = Array.isArray(details.swap_types) ? details.swap_types : [];
      if (finite(state.swap_total) && state.swap_total > 0 && swapTypes.length) {
        const typeNames = swapTypes.map(t => SWAP_TYPE_LABELS[t] || t).join(' · ');
        kvRow(grid, '类型', typeNames, {muted: true});
      }

      box.append(grid);
      return box;
    }

    function renderDisksBox(agent, hw) {
      const M = root.DashboardModel;
      const details = hw.details || {};
      const physicalDisks = Array.isArray(details.physical_disks) ? details.physical_disks : [];
      const legacyDisks = Array.isArray(hw.disks) ? hw.disks : [];
      const usageByMount = buildUsageMap(agent, hw);
      const mediaByDevice = buildMediaMap(hw);
      const alertState = M?.diskAlertState ? M.diskAlertState(agent, nowMs()) : {active: [], last: null, count30d: 0};

      const box = el(doc, 'section', 'details-box hw-disks-box');
      const head = el(doc, 'div', 'details-box-head');
      const headLeft = el(doc, 'div', 'hw-disks-head-left');
      headLeft.append(el(doc, 'h2', '', '磁盘'));

      const {used: totalUsed, total: totalCap} = summarizeMountedUsage(physicalDisks, usageByMount);
      let summaryText = '暂无磁盘信息';
      if (physicalDisks.length) {
        const unusedCount = physicalDisks.filter(d => d.unused).length;
        const countPart = unusedCount > 0 ? `${physicalDisks.length} 块（${unusedCount} 块未用）` : `${physicalDisks.length} 块`;
        summaryText = totalCap > 0
          ? `${countPart} · 已挂载合计 ${formatBytes(totalUsed)} / ${formatBytes(totalCap)}`
          : countPart;
      } else if (legacyDisks.length) {
        summaryText = `${legacyDisks.length} 块 · 已挂载合计 ${formatBytes(totalUsed)} / ${formatBytes(totalCap)}`;
      }
      headLeft.append(el(doc, 'span', 'details-note hw-disks-summary', summaryText));
      head.append(headLeft);

      if (!alertState.last && alertState.count30d > 0 && typeof readDiskEvents === 'function') {
        const historyBtn = el(doc, 'button', 'hw-link-btn hw-disk-events-link', `告警记录（${alertState.count30d}）`);
        historyBtn.type = 'button';
        historyBtn.addEventListener('click', () => openDiskEventsDialog(agent, historyBtn));
        head.append(historyBtn);
      }
      box.append(head);

      // Top alert banner when disk_alert.last is present
      if (alertState.last) {
        const banner = el(doc, 'div', 'hw-disk-alert-banner');
        banner.append(diskAlertIconSVG(doc, 16));
        const headline = M?.diskEventHeadline
          ? M.diskEventHeadline(alertState.last, agent, {active: false, now: nowMs()})
          : '磁盘曾出错';
        banner.append(el(doc, 'span', 'hw-disk-alert-title', headline));
        if (alertState.count30d > 0) {
          banner.append(el(doc, 'span', 'hw-disk-alert-count', `30 天内共 ${alertState.count30d} 次`));
        }
        if (typeof readDiskEvents === 'function') {
          const eventsLink = el(doc, 'button', 'hw-link-btn hw-disk-events-link', '告警记录');
          eventsLink.type = 'button';
          eventsLink.addEventListener('click', () => openDiskEventsDialog(agent, eventsLink));
          banner.append(eventsLink);
        }
        const spacer = el(doc, 'span', 'hw-flex-spacer');
        const errMsg = diskAckError(agent);
        const ackFeedback = el(doc, 'span', 'hw-disk-ack-feedback', errMsg || '');
        ackFeedback.setAttribute('aria-live', 'polite');
        ackFeedback.hidden = !errMsg;

        const ackBtn = el(doc, 'button', 'disk-fault-ack hw-disk-ack-btn', ackingId === agent.agent_id ? '处理中…' : '知道了');
        ackBtn.type = 'button';
        ackBtn.dataset.focusKey = 'hw-disk-ack';
        const editable = typeof canEditDisk === 'function' ? canEditDisk(agent) : canWrite(agent);
        ackBtn.disabled = !editable || ackingId === agent.agent_id;
        ackBtn.addEventListener('click', async () => {
          if (ackBtn.disabled) return;
          ackingId = agent.agent_id;
          ackBtn.disabled = true;
          ackBtn.textContent = '处理中…';
          ackFeedback.hidden = true;
          try {
            const res = await onAcknowledgeDiskFault(agent);
            if (!res?.ok && ackFeedback.isConnected) {
              ackFeedback.textContent = res?.message || '保存失败，请重试';
              ackFeedback.hidden = false;
            }
          } finally {
            ackingId = null;
            if (ackBtn.isConnected) {
              ackBtn.disabled = !(typeof canEditDisk === 'function' ? canEditDisk(currentAgent || agent) : canWrite(currentAgent || agent));
              ackBtn.textContent = '知道了';
            }
          }
        });
        banner.append(spacer, ackFeedback, ackBtn);
        box.append(banner);
      }

      if (!physicalDisks.length && !legacyDisks.length) {
        box.append(el(doc, 'p', 'details-note', '暂未采集到磁盘数据'));
        return box;
      }

      const wrap = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-disks-table');
      const thead = el(doc, 'thead');
      const headRow = el(doc, 'tr');
      const cols = physicalDisks.length
        ? ['盘 / 挂载点', '容量', '已用', '文件系统', '型号 · 接口', '盘型（root 采集）']
        : ['挂载点', '容量', '已用', '文件系统', '型号', '盘型'];
      for (const col of cols) {
        const th = el(doc, 'th', '', col);
        th.scope = 'col';
        headRow.append(th);
      }
      thead.append(headRow);
      const tbody = el(doc, 'tbody');

      if (physicalDisks.length) {
        const rootDev = M?.rootDiskDevice ? M.rootDiskDevice(agent) : '';
        const activeStalls = (alertState.active || []).filter(e => e && e.reason === 'stall');
        const stallForDisk = disk => {
          for (const ev of activeStalls) {
            if (ev.device && ev.device === disk.device) return ev;
            if (!ev.device && (ev.root === true || ev.root === undefined) && rootDev && rootDev === disk.device) return ev;
            if (!ev.device && (ev.root === true || ev.root === undefined) && physicalDisks.length === 1) return ev;
          }
          return null;
        };

        for (let idx = 0; idx < physicalDisks.length; idx++) {
          const disk = physicalDisks[idx];
          const diskVol = (Array.isArray(disk.volumes) ? disk.volumes : []).find(v => v && v.kind === 'disk');
          const children = buildVolumeDepths(disk);
          const directPick = pickVolumeMounts(diskVol?.mounts);
          const directOnly = Boolean(directPick.primary) && children.length === 0;

          const tr = el(doc, 'tr', 'hw-disk-phys-row');
          if (idx > 0) tr.classList.add('hw-disk-group-start');
          if (directOnly && directPick.others.length) {
            tr.title = `同一分区还挂载在：${directPick.others.join('、')}`;
          }

          const nameTd = el(doc, 'td', 'hw-disk-phys-name');
          const nameWrap = el(doc, 'span', 'hw-disk-name-wrap');
          nameWrap.append(el(doc, 'code', 'hw-disk-dev', disk.device || '—'));
          if (directOnly) {
            nameWrap.append(el(doc, 'span', 'hw-disk-mount-path', directPick.primary));
          }
          const stallEv = stallForDisk(disk);
          if (stallEv) {
            const mins = M?.diskMinutes ? M.diskMinutes(stallEv, nowMs()) : Math.max(1, Math.round((stallEv.duration_seconds || 60) / 60));
            nameWrap.append(el(doc, 'span', 'hw-disk-stall-badge', `卡住 ${mins} 分钟`));
          }
          nameTd.append(nameWrap);

          const capTd = el(doc, 'td', 'hw-num hw-disk-phys-cap', formatBytes(disk.size_bytes));

          let usedTd;
          let fsTd;
          if (disk.unused) {
            const foundFS = (Array.isArray(disk.volumes) ? disk.volumes : []).map(v => v?.fs).find(Boolean) || '';
            const unusedText = disk.empty || !foundFS ? '未挂载 · 空盘' : `未挂载（${foundFS}）`;
            usedTd = el(doc, 'td', 'hw-disk-unused', unusedText);
            fsTd = el(doc, 'td', 'hw-muted', foundFS || '—');
          } else if (directOnly) {
            const usage = findVolumeUsage(directPick, usageByMount);
            const cell = renderUsageCell(doc, usage);
            usedTd = cell.td;
            if (cell.over) tr.dataset.overThreshold = 'true';
            fsTd = el(doc, 'td', '', diskVol?.fs || '—');
          } else {
            usedTd = el(doc, 'td', '');
            fsTd = el(doc, 'td', '');
          }

          let modelPart = disk.model || '';
          if (disk.vendor && modelPart && !modelPart.toLowerCase().startsWith(disk.vendor.toLowerCase())) {
            modelPart = `${disk.vendor} ${modelPart}`;
          } else if (!modelPart && disk.vendor) {
            modelPart = disk.vendor;
          }
          const modelIface = `${modelPart || '—'} · ${disk.interface || '—'}`;
          const modelTd = el(doc, 'td', 'hw-disk-model', modelIface);

          const mediaDisp = mediaProbeDisplay(mediaByDevice.get(disk.device), disk, agent);
          const mediaTd = el(doc, 'td', mediaDisp.muted ? 'hw-disk-media is-muted' : 'hw-disk-media');
          mediaTd.append(el(doc, 'span', '', mediaDisp.main));
          if (mediaDisp.sub) mediaTd.append(el(doc, 'span', 'hw-muted', mediaDisp.sub));

          tr.append(nameTd, capTd, usedTd, fsTd, modelTd, mediaTd);
          tbody.append(tr);

          // Child partition & LVM/dm volume rows
          for (const {vol, depth, hasChildren} of children) {
            const picked = pickVolumeMounts(vol.mounts);
            const mount = picked.primary;
            const ctr = el(doc, 'tr', 'hw-disk-child-row');
            if (picked.others.length) {
              ctr.title = `同一分区还挂载在：${picked.others.join('、')}`;
            }
            const cNameTd = el(doc, 'td', 'hw-disk-child-name');
            cNameTd.style.paddingLeft = `${9 + depth * 18}px`;
            cNameTd.append(el(doc, 'span', 'hw-disk-tree-branch', `└ ${vol.device}`));
            if (mount) {
              cNameTd.append(el(doc, 'span', 'hw-disk-mount-path', ` ${mount}`));
            }

            const usage = mount ? findVolumeUsage(picked, usageByMount) : null;
            const cCapTd = el(doc, 'td', 'hw-num hw-muted', usage && finite(usage.total) ? formatBytes(usage.total) : '—');

            let cUsedTd;
            let cFsTd;
            if (mount) {
              const cell = renderUsageCell(doc, usage);
              cUsedTd = cell.td;
              if (cell.over) ctr.dataset.overThreshold = 'true';
              cFsTd = el(doc, 'td', '', vol.fs || '—');
            } else if (vol.fs === 'LVM2_member' || hasChildren) {
              cUsedTd = el(doc, 'td', 'hw-muted', 'LVM 物理卷');
              cFsTd = el(doc, 'td', '', '');
            } else {
              cUsedTd = el(doc, 'td', 'hw-muted', vol.fs ? `未挂载（${vol.fs}）` : '未挂载');
              cFsTd = el(doc, 'td', 'hw-muted', vol.fs || '—');
            }

            ctr.append(cNameTd, cCapTd, cUsedTd, cFsTd, el(doc, 'td', ''), el(doc, 'td', ''));
            tbody.append(ctr);
          }
        }
      } else {
        // Legacy v1.7.0 disk table fallback
        for (const disk of legacyDisks) {
          const tr = el(doc, 'tr');
          const mountTd = el(doc, 'td', 'hw-disk-mount');
          mountTd.append(el(doc, 'code', '', disk.mount || '—'));
          const capTd = el(doc, 'td', 'hw-num', formatBytes(disk.total));
          const cell = renderUsageCell(doc, {used: disk.used, total: disk.total});
          if (cell.over) tr.dataset.overThreshold = 'true';
          const fsTd = el(doc, 'td', '', disk.fs || '—');
          const modelTd = el(doc, 'td', 'hw-disk-model', disk.model || '—');
          const media = mediaLabel(disk.media);
          const mediaTd = el(doc, 'td', media.muted ? 'hw-disk-media is-muted' : 'hw-disk-media', media.text);
          tr.append(mountTd, capTd, cell.td, fsTd, modelTd, mediaTd);
          tbody.append(tr);
        }
      }

      table.append(thead, tbody);
      wrap.append(table);
      box.append(wrap);
      return box;
    }

    function renderNICsBox(hw) {
      const details = hw.details || {};
      const nics = Array.isArray(details.physical_nics) ? details.physical_nics : [];
      const box = el(doc, 'section', 'details-box hw-nics-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '网卡'));
      box.append(head);

      if (!nics.length) {
        box.append(el(doc, 'p', 'details-note', hw.details ? '未检测到物理网卡' : '—'));
        return box;
      }

      const wrap = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-nics-table');
      const thead = el(doc, 'thead');
      const htr = el(doc, 'tr');
      for (const col of ['名称', '驱动', '速率', 'MTU', '状态']) {
        const th = el(doc, 'th', '', col);
        th.scope = 'col';
        htr.append(th);
      }
      thead.append(htr);
      const tbody = el(doc, 'tbody');
      for (const nic of nics) {
        const tr = el(doc, 'tr');
        const nameTd = el(doc, 'td', 'hw-nowrap');
        nameTd.append(el(doc, 'code', '', nic.name || '—'));
        const driverTd = el(doc, 'td', '', nic.driver || '—');
        const speedTd = el(doc, 'td', 'hw-num', formatNicSpeed(nic.speed_mbps));
        const mtuTd = el(doc, 'td', 'hw-num', nic.mtu > 0 ? String(nic.mtu) : '—');
        const rawState = String(nic.state || '').toLowerCase();
        const stateText = rawState === 'up' ? '已连接' : rawState === 'down' ? '未连接' : (nic.state || '—');
        const stateTd = el(doc, 'td', 'hw-nic-state', stateText);
        if (rawState === 'up') stateTd.dataset.state = 'up';
        else if (rawState === 'down' || !rawState) stateTd.dataset.state = 'down';
        tr.append(nameTd, driverTd, speedTd, mtuTd, stateTd);
        tbody.append(tr);
      }
      table.append(thead, tbody);
      wrap.append(table);
      box.append(wrap);
      return box;
    }

    function renderBoardBox(agent, hw) {
      const details = hw.details || {};
      const box = el(doc, 'section', 'details-box hw-board-box');
      const head = el(doc, 'div', 'details-box-head');
      head.append(el(doc, 'h2', '', '主板 / 固件'));
      box.append(head);

      const rawVirt = details.virtualization || hw.virtualization || agent?.system_checks?.virtualization || '';
      const virtText = formatVirtualization(rawVirt);
      const isContainer = Boolean(
        hw.benchmark?.container ||
        hw.cpu_host === true ||
        String(rawVirt).toLowerCase() === 'container' ||
        /^(lxc|docker|podman|openvz|systemd-nspawn)$/i.test(String(rawVirt))
      );

      const grid = el(doc, 'div', 'hw-kv-grid');
      if (isContainer) {
        kvRow(grid, '虚拟化', virtText, {muted: virtText === '—'});
        box.append(grid, el(doc, 'p', 'details-note hw-container-note', '容器内看不到主板信息'));
        return box;
      }

      const vendor = hw.vendor || '—';
      const product = hw.product || '—';
      const board = [details.baseboard_vendor, details.baseboard_model].filter(Boolean).join(' ') || '—';
      const bios = [details.bios_vendor, details.bios_version, details.bios_date].filter(Boolean).join(' · ') || '—';
      kvRow(grid, '厂商', vendor, {muted: vendor === '—'});
      kvRow(grid, '型号', product, {muted: product === '—'});
      kvRow(grid, '主板', board, {muted: board === '—'});
      kvRow(grid, 'BIOS', bios, {muted: bios === '—'});
      kvRow(grid, '虚拟化', virtText, {muted: virtText === '—'});
      box.append(grid);
      return box;
    }

    function renderBenchmarkHistory(bench, ramTotal) {
      const history = Array.isArray(bench.history) ? bench.history.slice(0, 8) : [];
      if (!history.length) return null;
      const details = el(doc, 'details', 'hw-history');
      details.append(el(doc, 'summary', '', `最近 ${history.length} 次`));
      const scroll = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-history-table');
      const thead = el(doc, 'thead');
      const htr = el(doc, 'tr');
      for (const col of ['时间', '性能', '用时', 'CPU 单核', 'CPU 多核', '内存速度', '随机读', '随机写', '顺序读', '顺序写', '备注']) {
        const th = el(doc, 'th', '', col);
        th.scope = 'col';
        htr.append(th);
      }
      thead.append(htr);
      const tbody = el(doc, 'tbody');
      for (const entry of history) {
        const tr = el(doc, 'tr');
        const isLegacy = Boolean(entry.legacy);
        if (isLegacy) tr.classList.add('is-legacy');
        const perfScore = isLegacy ? null : computeEntryScore(entry, ramTotal, bench.metrics);
        const randReadUs = finite(entry.disk_rand_read_p90_us) ? entry.disk_rand_read_p90_us : entry.disk_rand_read_us;
        const randWriteUs = finite(entry.disk_rand_write_p90_us) ? entry.disk_rand_write_p90_us : entry.disk_rand_write_us;
        const noteTd = el(doc, 'td', 'hw-history-note');
        if (isLegacy) {
          noteTd.append(el(doc, 'span', 'hw-legacy-pill', '旧测法 · 不计分'));
          const extra = [];
          if (entry.trigger === 'manual') extra.push('手动');
          if (entry.high_load) extra.push('负载较高时测得');
          if (extra.length) noteTd.append(el(doc, 'span', 'hw-legacy-extra', ` · ${extra.join(' · ')}`));
        } else {
          noteTd.textContent = historyNote(entry);
        }
        tr.append(
          el(doc, 'td', 'hw-nowrap', formatTime(entry.measured_at)),
          el(doc, 'td', 'hw-num', isLegacy || !finite(perfScore) ? '—' : formatScore(perfScore)),
          el(doc, 'td', 'hw-num', formatDuration(entry.duration_ms)),
          el(doc, 'td', 'hw-num', finite(entry.cpu_single) ? formatOps(entry.cpu_single) : '—'),
          el(doc, 'td', 'hw-num', finite(entry.cpu_multi) ? formatOps(entry.cpu_multi) : '—'),
          el(doc, 'td', 'hw-num', finite(entry.mem_gbps) ? formatFixed1(entry.mem_gbps, 'GB/s') : '—'),
          el(doc, 'td', 'hw-num', finite(randReadUs) ? formatMsFromUs(randReadUs) : (isRandomDiskTimeout(entry, 'disk_rand_read') ? '超时' : '—')),
          el(doc, 'td', 'hw-num', finite(randWriteUs) ? formatMsFromUs(randWriteUs) : (isRandomDiskTimeout(entry, 'disk_rand_write') ? '超时' : '—')),
          el(doc, 'td', 'hw-num', finite(entry.disk_seq_read_mbps) ? formatFixed1(entry.disk_seq_read_mbps, 'MB/s') : '—'),
          el(doc, 'td', 'hw-num', finite(entry.disk_seq_write_mbps) ? formatFixed1(entry.disk_seq_write_mbps, 'MB/s') : '—'),
          noteTd
        );
        tbody.append(tr);
      }
      table.append(thead, tbody);
      scroll.append(table);
      details.append(scroll);
      return details;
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
      const ramTotal = agent?.state?.ram_total;
      if (state !== 'disabled' && latest && finite(latest.measured_at)) {
        const nextDue = latest.measured_at + WEEK_MS;
        const metaLine = el(
          doc,
          'div',
          'details-note hw-bench-meta',
          `最近测试 ${formatTime(latest.measured_at)} · 用时 ${formatDuration(latest.duration_ms)} · 下次约 ${formatTime(nextDue)}`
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
          el(doc, 'p', 'details-note hw-bench-pending-note', 'Agent 启动或升级后会在负载较低时自动运行首次新版性能实测，也可点击右上角“重新测试”立即触发。')
        );
        box.append(pendingWrap);
        const histNode = renderBenchmarkHistory(bench, ramTotal);
        if (histNode) box.append(histNode);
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
        const histNode = renderBenchmarkHistory(bench, ramTotal);
        if (histNode) box.append(histNode);
        return box;
      }

      // state === 'ok'
      const body = el(doc, 'div', 'hw-bench-body');
      const left = el(doc, 'div', 'hw-bench-score-col');
      const perfValue = finite(bench.performance) ? formatScore(bench.performance) : '—';
      left.append(
        el(doc, 'div', 'hw-score-caption', '性能分'),
        el(doc, 'div', 'hw-score-big', perfValue),
        el(doc, 'div', 'details-note', '取最近 3 次的中位数')
      );

      const scoreModel = root.DeviceScores?.forAgent?.(agent);
      const resPart = scoreModel?.overall?.parts?.find(p => p.key === 'resources');
      const formula = el(doc, 'div', 'hw-score-formula');
      if (finite(resPart?.score)) {
        const resLine = el(doc, 'div', 'hw-formula-res');
        resLine.append(el(doc, 'span', '', '资源 '), el(doc, 'strong', '', formatScore(resPart.score)));
        formula.append(resLine);
      }
      formula.append(el(doc, 'div', 'hw-formula-rule', '= 性能 × 30% + 余量 × 70%'));
      if (finite(resPart?.score) && finite(resPart?.performance) && finite(resPart?.headroom)) {
        formula.append(el(
          doc,
          'div',
          'hw-formula-calc',
          `${formatScore(resPart.score)} = ${formatScore(resPart.performance)} × 30% + ${formatScore(resPart.headroom)} × 70%`
        ));
      }
      left.append(formula);

      const right = el(doc, 'div', 'hw-bench-subscores');
      const headerRow = el(doc, 'div', 'hw-subscore-row hw-subscore-head');
      headerRow.append(
        el(doc, 'span', 'hw-subscore-colhead', '子项'),
        el(doc, 'span', 'hw-subscore-colhead hw-align-right', '实测值'),
        el(doc, 'span', 'hw-subscore-colhead', ''),
        el(doc, 'span', 'hw-subscore-colhead hw-align-right', '分数')
      );
      right.append(
        headerRow,
        el(doc, 'div', 'hw-subscore-note', '分数 = 相当于顶级硬件的百分比，最高 100')
      );

      const metrics = bench.metrics || {};
      const subscores = bench.subscores || {};
      const threads = hw.details?.cpu_threads || hw.cpu_cores || agent?.state?.cpu_cores;
      const items = [
        {
          key: 'cpu_single',
          label: 'CPU 单核',
          raw: () => {
            const v = metrics.cpu_single?.value ?? latest?.cpu_single;
            return finite(v) ? {main: formatOps(v), sub: ''} : null;
          },
        },
        {
          key: 'cpu_multi',
          label: 'CPU 多核',
          raw: () => {
            const v = metrics.cpu_multi?.value ?? latest?.cpu_multi;
            return finite(v) ? {main: formatOps(v), sub: threads ? ` · ${threads} 线程` : ''} : null;
          },
        },
        {
          key: 'mem_size',
          label: '内存容量',
          raw: () => {
            const v = metrics.mem_size?.value ?? ramTotal;
            return finite(v) && v > 0 ? {main: formatBytes(v), sub: ''} : null;
          },
        },
        {
          key: 'mem_speed',
          label: '内存速度',
          raw: () => {
            const v = metrics.mem_speed?.value ?? latest?.mem_gbps;
            const buf = finite(latest?.mem_buffer_bytes) && latest.mem_buffer_bytes > 0
              ? ` · 缓冲 ${formatBytes(latest.mem_buffer_bytes)}`
              : '';
            return finite(v) ? {main: formatFixed1(v, 'GB/s'), sub: buf} : null;
          },
        },
        {
          key: 'disk_rand_read',
          label: '随机读',
          raw: () => {
            const m = metrics.disk_rand_read;
            const p90 = finite(m?.value) ? m.value : (finite(latest?.disk_rand_read_p90_us) ? latest.disk_rand_read_p90_us / 1000 : null);
            const med = finite(latest?.disk_rand_read_us) ? formatMsFromUs(latest.disk_rand_read_us) : '';
            if (p90 != null) return {main: `P90 ${formatMs(p90)}`, sub: med ? ` · 中位 ${med}` : ''};
            if (med) return {main: med, sub: ''};
            return null;
          },
        },
        {
          key: 'disk_rand_write',
          label: '随机写',
          raw: () => {
            const m = metrics.disk_rand_write;
            const p90 = finite(m?.value) ? m.value : (finite(latest?.disk_rand_write_p90_us) ? latest.disk_rand_write_p90_us / 1000 : null);
            const med = finite(latest?.disk_rand_write_us) ? formatMsFromUs(latest.disk_rand_write_us) : '';
            if (p90 != null) return {main: `P90 ${formatMs(p90)}`, sub: med ? ` · 中位 ${med}` : ''};
            if (med) return {main: med, sub: ''};
            return null;
          },
        },
        {
          key: 'disk_seq_read',
          label: '顺序读',
          raw: () => {
            const v = metrics.disk_seq_read?.value ?? latest?.disk_seq_read_mbps;
            return finite(v) ? {main: formatFixed1(v, 'MB/s'), sub: ''} : null;
          },
        },
        {
          key: 'disk_seq_write',
          label: '顺序写',
          raw: () => {
            const v = metrics.disk_seq_write?.value ?? latest?.disk_seq_write_mbps;
            return finite(v) ? {main: formatFixed1(v, 'MB/s'), sub: ''} : null;
          },
        },
      ];

      for (const item of items) {
        const row = el(doc, 'div', 'hw-subscore-row');
        row.dataset.subitem = item.key;
        row.append(el(doc, 'span', 'hw-subscore-label', item.label));

        const metric = metrics[item.key] || null;
        const isTimeout = metric?.status === 'timeout';
        const score = finite(metric?.score) ? metric.score : (finite(subscores[item.key]) ? subscores[item.key] : null);
        const raw = item.raw();
        const tip = scoreTooltipText(item.key, metric);

        if (isTimeout) {
          row.classList.add('is-timeout');
          const rawEl = el(doc, 'span', 'hw-subscore-raw is-timeout', '超时（单次超过 750 ms）');
          const track = el(doc, 'span', 'hw-subscore-track');
          const fill = el(doc, 'i');
          fill.style.width = '0%';
          track.append(fill);
          const valEl = el(doc, 'span', 'hw-subscore-val', '0');
          if (tip) valEl.title = tip;
          row.append(rawEl, track, valEl);
        } else if (raw != null && finite(score)) {
          const pct = Math.max(0, Math.min(100, score));
          const rawEl = el(doc, 'span', 'hw-subscore-raw');
          rawEl.append(el(doc, 'span', '', raw.main));
          if (raw.sub) rawEl.append(el(doc, 'span', 'hw-subscore-raw-sub', raw.sub));
          const track = el(doc, 'span', 'hw-subscore-track');
          const fill = el(doc, 'i');
          fill.style.width = `${pct.toFixed(1)}%`;
          track.append(fill);
          const valEl = el(doc, 'span', 'hw-subscore-val', formatScore(score));
          if (tip) {
            valEl.title = tip;
            valEl.classList.add('has-tip');
          }
          row.append(rawEl, track, valEl);
        } else {
          row.classList.add('is-skipped');
          row.append(el(doc, 'span', 'hw-subscore-skip', `未测 · ${skipReasonForSubitem(item.key, latest?.skipped)}`));
        }
        right.append(row);
      }

      body.append(left, right);
      box.append(body);

      box.append(el(
        doc,
        'p',
        'details-note hw-bench-ref-note',
        '参考硬件：单核 Ryzen 9 9950X · 多核 Threadripper PRO 9995WX · 内存 DDR5-6400 桌面平台（容量 256 GiB）· 磁盘 PCIe 5.0 NVMe。参考值为估算。'
      ));

      const histNode = renderBenchmarkHistory(bench, ramTotal);
      if (histNode) box.append(histNode);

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
        closeEventsDialog();
        container.replaceChildren();
        lastSignature = '';
        return;
      }
      const id = agent.agent_id;
      const scoreModel = root.DeviceScores?.forAgent?.(agent);
      const resPart = scoreModel?.overall?.parts?.find(p => p.key === 'resources');
      const editableDisk = typeof canEditDisk === 'function' ? canEditDisk(agent) : canWrite(agent);
      const sig = JSON.stringify([
        id,
        agent.online,
        agent.disabled_at,
        agent.revoked,
        agent.state?.arch,
        agent.state?.cpu_cores,
        agent.state?.ram_total,
        agent.state?.ram_available_bytes,
        agent.state?.swap_total,
        agent.state?.swap_used,
        agent.state?.volume_usage,
        agent.disk_alert,
        agent.system_checks?.virtualization,
        agent.system_checks?.root_status,
        agent.hardware,
        resPart?.score,
        resPart?.performance,
        resPart?.headroom,
        manualNextAtMap.get(id) || 0,
        requestMessageMap.get(id) || null,
        requestingId === id,
        ackingId === id,
        diskAckError(agent),
        canWrite(agent),
        editableDisk,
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

      const nodes = [];
      if (hw.collected_at) {
        nodes.push(el(doc, 'div', 'details-note hw-collected-meta', `硬件信息 · ${formatTime(hw.collected_at)} 上报`));
      }
      const topRow = el(doc, 'div', 'hw-two-col');
      topRow.append(renderCPUBox(agent, hw), renderMemoryBox(agent, hw));
      nodes.push(topRow);
      nodes.push(renderDisksBox(agent, hw));
      const bottomRow = el(doc, 'div', 'hw-two-col');
      bottomRow.append(renderNICsBox(hw), renderBoardBox(agent, hw));
      nodes.push(bottomRow);
      nodes.push(renderBenchmarkBox(agent, hw));

      container.replaceChildren(...nodes);
      const btn = container.querySelector('.hw-retest-btn');
      const fb = container.querySelector('.hw-bench-feedback');
      if (btn) ensureCooldownTimer(btn, fb);
    }

    function destroy() {
      clearTimer();
      closeEventsDialog();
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
    formatMs,
    formatMsFromUs,
    formatFixed1,
    formatScore,
    formatCountdown,
    formatFrequency,
    formatNicSpeed,
    mediaLabel,
    mediaProbeDisplay,
    describeSkip,
    historyNote,
    scoreTooltipText,
    computeEntryScore,
    pickVolumeMounts,
    summarizeMountedUsage,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.HardwarePanel = api;
})(globalThis);
