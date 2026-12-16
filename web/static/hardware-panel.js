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
    disk_rand_odirect_unsupported: '无法绕过缓存',
    disk_error: '磁盘读写出错',
    disk_rand_read_no_samples: '未能完成采样',
    disk_rand_read_timeout: '超时',
    disk_rand_write_no_samples: '未能完成采样',
    disk_rand_write_timeout: '超时',
    disk_seq_read_no_samples: '未能完成采样',
    disk_seq_write_no_samples: '未能完成采样',
    priority_unavailable: '无法降低进程优先级',
    timeout: '测试超时',
    unsupported: '当前系统不支持',
  };

  // Per-axis logarithmic radar ranges (multipliers relative to the 1,000-point baseline).
  // Position p = clamp(0, 100, 100 * ln(ratio / min) / ln(max / min)), radius = p / 100.
  const RADAR_RANGES = {
    cpu_multi: {min: 0.05, max: 64},
    mem_size: {min: 1 / 16, max: 64},
    memory: {min: 1 / 20.51, max: 300 / 20.51},
    cpu_single: {min: 0.1, max: 1.3},
    disk_random: {min: 0.01, max: 30},
    disk_seq: {min: 0.02, max: 20},
  };
  const RADAR_RINGS = [25, 50, 75, 100];
  const RADAR_OUTER_RING = 100;
  const POINTS_PER_RATIO = 1000;
  const GIB = 2 ** 30;

  const DEFAULT_RADAR_AXES = [
    {key: 'cpu_multi', label: '多核'},
    {key: 'mem_size', label: '内存容量'},
    {key: 'memory', label: '内存带宽'},
    {key: 'cpu_single', label: '单核'},
    {key: 'disk_random', label: '4K 读写'},
    {key: 'disk_seq', label: '顺序读写'},
  ];

  const RADAR_METRIC_MAP = {
    cpu_single: ['cpu_single'],
    cpu_multi: ['cpu_multi'],
    mem_size: ['mem_size'],
    memory: ['mem_speed'],
    disk_random: ['disk_rand_read', 'disk_rand_write'],
    disk_seq: ['disk_seq_read', 'disk_seq_write'],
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

  function formatInt(value) {
    if (!finite(value)) return '—';
    return new Intl.NumberFormat('en-US', {maximumFractionDigits: 0}).format(Math.round(value));
  }

  function formatOps(value) {
    if (!finite(value)) return '—';
    return `${formatInt(value)} 份/秒`;
  }

  function formatIops(value) {
    if (!finite(value)) return '—';
    return `${formatInt(value)} IOPS`;
  }

  function formatMbps(value) {
    if (!finite(value)) return '—';
    const digits = Math.abs(value) < 10 ? 2 : 1;
    return `${value.toFixed(digits)} MB/s`;
  }

  function formatSteal(value) {
    if (!finite(value)) return '—';
    return `${value.toFixed(1)}%`;
  }

  function formatDaysSuffix(days) {
    if (!finite(days)) return '';
    const rounded = Math.round(days * 10) / 10;
    if (rounded >= 7) return '';
    const text = Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1);
    return `（${text} 天）`;
  }

  function formatEfficiency(efficiency) {
    if (!finite(efficiency)) return '';
    return `效率 ${Math.round(efficiency * 100)}%`;
  }

  function formatIntScore(value) {
    if (!finite(value)) return '—';
    return String(Math.round(value));
  }

  function formatPoints(value) {
    if (!finite(value)) return '—';
    return new Intl.NumberFormat('en-US', {maximumFractionDigits: 0}).format(Math.round(value));
  }

  function formatGiB(bytes) {
    if (!finite(bytes) || bytes <= 0) return '—';
    return `${Number((bytes / GIB).toFixed(2))} GiB`;
  }

  function formatFactor(value) {
    if (!finite(value)) return '—';
    return `×${new Intl.NumberFormat('en-US', {minimumFractionDigits: 2, maximumFractionDigits: 2}).format(value)}`;
  }

  function radarPosition(axisKey, ratio) {
    if (!finite(ratio)) return null;
    const range = Object.hasOwn(RADAR_RANGES, axisKey) ? RADAR_RANGES[axisKey] : null;
    if (!range || !(range.min > 0) || !(range.max > range.min)) return null;
    if (ratio <= range.min) return 0;
    if (ratio >= range.max) return 100;
    const p = (100 * Math.log(ratio / range.min)) / Math.log(range.max / range.min);
    return Math.max(0, Math.min(100, p));
  }

  function radarRadiusFraction(axisKey, ratio) {
    const pos = radarPosition(axisKey, ratio);
    return pos == null ? 0 : pos / 100;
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
    return `${minutes}:${String(seconds).padStart(2, '0')}`;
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

  function isContainerHardware(agent, hw = agent?.hardware) {
    const details = hw?.details || {};
    const rawVirt = details.virtualization || hw?.virtualization || agent?.system_checks?.virtualization || '';
    return Boolean(
      hw?.container === true ||
      hw?.benchmark?.container === true ||
      hw?.cpu_host === true ||
      agent?.state?.host_health?.disk?.container === true ||
      String(rawVirt).toLowerCase() === 'container' ||
      /^(lxc|docker|podman|openvz|systemd-nspawn)$/i.test(String(rawVirt))
    );
  }

  function isPhysicalDiskUnmounted(disk) {
    if (!disk || disk.unused) return true;
    const volumes = Array.isArray(disk.volumes) ? disk.volumes : [];
    if (!volumes.length) return true;
    return !volumes.some(v => Array.isArray(v?.mounts) && v.mounts.some(m => typeof m === 'string' && m.length > 0));
  }

  function findContainerRootDisk(agent, hw, usageByMount) {
    const legacyDisks = Array.isArray(hw?.disks) ? hw.disks : [];
    const rootLegacy = legacyDisks.find(d => d?.mount === '/') || legacyDisks[0] || null;
    const rootUsage = usageByMount?.get('/') || null;
    const state = agent?.state || {};
    const total = finite(rootLegacy?.total) && rootLegacy.total > 0
      ? rootLegacy.total
      : finite(rootUsage?.total) && rootUsage.total > 0
        ? rootUsage.total
        : finite(state.disk_total) && state.disk_total > 0
          ? state.disk_total
          : null;
    const used = finite(rootLegacy?.used)
      ? rootLegacy.used
      : finite(rootUsage?.used)
        ? rootUsage.used
        : finite(state.disk_used)
          ? state.disk_used
          : null;
    const fs = rootLegacy?.fs || '';
    if (total == null && used == null && !rootLegacy) return null;
    return {
      mount: rootLegacy?.mount || '/',
      fs: fs || '—',
      total,
      used,
    };
  }

  function formatVirtualization(raw) {
    if (!raw) return '—';
    const lower = String(raw).toLowerCase();
    if (Object.hasOwn(VIRT_LABELS, lower)) return VIRT_LABELS[lower];
    return root.SystemChecks?.virtualization?.(raw) || String(raw);
  }

  function formatCpuMultiMetric(metric) {
    if (!finite(metric?.value)) return null;
    const subParts = [];
    if (finite(metric.threads) && metric.threads > 0) subParts.push(`${Math.round(metric.threads)} 线程`);
    if (finite(metric.efficiency)) subParts.push(formatEfficiency(metric.efficiency));
    return {
      main: formatOps(metric.value),
      sub: subParts.length ? ` · ${subParts.join(' · ')}` : '',
    };
  }

  function formatDiskRandMetric(metric) {
    if (metric?.status === 'timeout') return '超时';
    if (metric?.status === 'unsupported' || metric?.status === 'no_data' || !finite(metric?.value)) return '未测';
    const mbps = formatMbps(metric.value);
    return finite(metric.iops) ? `${mbps} · ${formatIops(metric.iops)}` : mbps;
  }

  function formatDiskSeqMetric(metric) {
    if (metric?.status === 'timeout') return '超时';
    if (metric?.status === 'unsupported' || metric?.status === 'no_data' || !finite(metric?.value)) return '未测';
    return formatMbps(metric.value);
  }

  function radarTooltipLines(axisKey, metrics) {
    const m = metrics || {};
    const single = (item, fmt) => {
      if (item?.status === 'timeout') return ['超时'];
      if (item?.status === 'unsupported' || item?.status === 'no_data' || !finite(item?.value)) return ['未测'];
      return [fmt(item)];
    };
    switch (axisKey) {
      case 'cpu_single':
        return single(m.cpu_single, item => formatOps(item.value));
      case 'cpu_multi':
        return single(m.cpu_multi, item => {
          const formatted = formatCpuMultiMetric(item);
          return formatted ? `${formatted.main}${formatted.sub}` : '未测';
        });
      case 'mem_size':
        return single(m.mem_size, item => formatGiB(item.value));
      case 'memory':
        return single(m.mem_speed, item => formatFixed1(item.value, 'GB/s'));
      case 'disk_random':
        return [
          `读 ${formatDiskRandMetric(m.disk_rand_read)}`,
          `写 ${formatDiskRandMetric(m.disk_rand_write)}`,
        ];
      case 'disk_seq':
        return [
          `读 ${formatDiskSeqMetric(m.disk_seq_read)}`,
          `写 ${formatDiskSeqMetric(m.disk_seq_write)}`,
        ];
      default:
        return ['未测'];
    }
  }

  function resolveRadarAxes(bench) {
    const given = Array.isArray(bench?.radar) ? bench.radar : [];
    if (given.length > 0) {
      return given.map(axis => {
        const points = finite(axis?.points) ? axis.points : null;
        const ratio = finite(axis?.ratio) && axis.ratio > 0
          ? axis.ratio
          : (points != null && points > 0 ? points / POINTS_PER_RATIO : null);
        return {
          key: String(axis?.key || ''),
          label: String(axis?.label || ''),
          ratio,
          points,
          weight: finite(axis?.weight) ? axis.weight : 0,
        };
      });
    }
    return DEFAULT_RADAR_AXES.map(axis => ({key: axis.key, label: axis.label, ratio: null, points: null, weight: 0}));
  }

  function mediaLabel(media) {
    if (!media) return {text: '未开 root 采集', muted: true};
    const latency = `随机读 ${formatMsFromUs(media.median_us)}`;
    if (media.kind === 'ssd') return {text: `固态 · ${latency}`, muted: false};
    if (media.kind === 'hdd') return {text: `机械盘 · ${latency}`, muted: false};
    return {text: latency, muted: false};
  }

  function mediaProbeDisplay(probe, disk, agent) {
    if (probe) {
      switch (probe.status) {
        case 'ssd':
          return {main: '固态', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
        case 'hdd':
          return {main: '机械盘', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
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
              return {main: '固态', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
            }
            if (probe.median_us >= 10000 || (probe.median_us >= 3000 && finite(seq) && seq > 0 && probe.median_us / seq >= 8)) {
              return {main: '机械盘', sub: ` · ${formatMsFromUs(probe.median_us)}`, muted: false};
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
    return (!entry?.format || entry.format < 4) &&
      (key === 'disk_rand_write' || finite(entry?.disk_seq_write_mbps)) &&
      skipped.includes(`${key}_no_samples`);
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
          content.replaceChildren(el(doc, 'p', 'details-note', '近 30 天没有记录'));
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
        delete btn.dataset.cooldown;
        btn.disabled = true;
        btn.textContent = '请求中…';
      } else if (remaining > 0) {
        btn.disabled = true;
        btn.dataset.cooldown = 'true';
        btn.textContent = formatCountdown(remaining);
      } else {
        delete btn.dataset.cooldown;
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

      const isContainer = isContainerHardware(agent, hw);
      let specText;
      if (isContainer) {
        const threads = details.cpu_threads > 0 ? details.cpu_threads : (hw.cpu_cores || agent?.state?.cpu_cores || 0);
        specText = threads > 0 ? `${threads} 线程` : '—';
      } else {
        const specParts = [];
        if (details.cpu_sockets > 0) specParts.push(`${details.cpu_sockets} 插槽`);
        if (details.physical_cores > 0) specParts.push(`${details.physical_cores} 核`);
        if (details.cpu_threads > 0) specParts.push(`${details.cpu_threads} 线程`);
        const fallbackCores = hw.cpu_cores || agent?.state?.cpu_cores;
        specText = specParts.length ? specParts.join(' · ') : (fallbackCores ? `${fallbackCores} 核` : '—');
      }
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
      const isContainer = isContainerHardware(agent, hw);
      const allPhysicalDisks = Array.isArray(details.physical_disks) ? details.physical_disks : [];
      const physicalDisks = isContainer
        ? allPhysicalDisks.filter(d => !isPhysicalDiskUnmounted(d))
        : allPhysicalDisks;
      const legacyDisks = Array.isArray(hw.disks) ? hw.disks : [];
      const usageByMount = buildUsageMap(agent, hw);
      const containerRoot = isContainer && !physicalDisks.length ? findContainerRootDisk(agent, hw, usageByMount) : null;
      const mediaByDevice = buildMediaMap(hw);
      const alertState = M?.diskAlertState ? M.diskAlertState(agent, nowMs()) : {active: [], last: null, count30d: 0};

      const box = el(doc, 'section', 'details-box hw-disks-box');
      const head = el(doc, 'div', 'details-box-head');
      const headLeft = el(doc, 'div', 'hw-disks-head-left');
      headLeft.append(el(doc, 'h2', '', '磁盘'));

      const {used: totalUsed, total: totalCap} = summarizeMountedUsage(physicalDisks, usageByMount);
      let summaryText = '暂无磁盘信息';
      if (physicalDisks.length) {
        const unusedCount = isContainer ? 0 : physicalDisks.filter(d => d.unused).length;
        const countPart = unusedCount > 0 ? `${physicalDisks.length} 块（${unusedCount} 块未用）` : `${physicalDisks.length} 块`;
        summaryText = totalCap > 0
          ? `${countPart} · 已挂载合计 ${formatBytes(totalUsed)} / ${formatBytes(totalCap)}`
          : countPart;
      } else if (containerRoot) {
        summaryText = finite(containerRoot.total) && containerRoot.total > 0
          ? `根分区 · ${formatBytes(containerRoot.used)} / ${formatBytes(containerRoot.total)}`
          : '根分区';
      } else if (!isContainer && legacyDisks.length) {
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

      if (!physicalDisks.length && !containerRoot && (isContainer || !legacyDisks.length)) {
        box.append(el(doc, 'p', 'details-note', '暂未采集到磁盘数据'));
        if (isContainer) {
          box.append(el(doc, 'p', 'details-note hw-container-note', '容器内显示的是存储池容量'));
        }
        return box;
      }

      const wrap = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-disks-table');
      const thead = el(doc, 'thead');
      const headRow = el(doc, 'tr');
      const cols = physicalDisks.length
        ? ['盘 / 挂载点', '容量', '已用', '文件系统', '型号 · 接口', '盘型']
        : containerRoot
          ? ['挂载点', '文件系统', '容量', '已用']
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
      } else if (containerRoot) {
        const tr = el(doc, 'tr', 'hw-disk-root-row');
        const mountTd = el(doc, 'td', 'hw-disk-mount');
        mountTd.append(el(doc, 'code', '', containerRoot.mount || '/'));
        const fsTd = el(doc, 'td', containerRoot.fs === '—' ? 'hw-muted' : '', containerRoot.fs || '—');
        const capTd = el(doc, 'td', 'hw-num', formatBytes(containerRoot.total));
        const cell = renderUsageCell(doc, {used: containerRoot.used, total: containerRoot.total});
        if (cell.over) tr.dataset.overThreshold = 'true';
        tr.append(mountTd, fsTd, capTd, cell.td);
        tbody.append(tr);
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
      if (isContainer) {
        box.append(el(doc, 'p', 'details-note hw-container-note', '容器内显示的是存储池容量'));
      }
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
      const isContainer = isContainerHardware(agent, hw);

      const grid = el(doc, 'div', 'hw-kv-grid');
      if (isContainer) {
        kvRow(grid, '虚拟化', virtText, {muted: virtText === '—'});
        box.append(grid);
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

    function renderBenchmarkHistory(bench) {
      const history = Array.isArray(bench.history) ? bench.history.slice(0, 8) : [];
      if (!history.length) return null;
      const details = el(doc, 'details', 'hw-history');
      details.append(el(doc, 'summary', '', `最近 ${history.length} 次`));
      const scroll = el(doc, 'div', 'hw-table-scroll');
      const table = el(doc, 'table', 'hw-history-table');
      const thead = el(doc, 'thead');
      const htr = el(doc, 'tr');
      for (const col of ['时间', '用时', '单核', '多核', '内存带宽', '4K 读', '4K 写', '顺序读', '顺序写', '备注']) {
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
        const randReadUs = finite(entry.disk_rand_read_p90_us) ? entry.disk_rand_read_p90_us : entry.disk_rand_read_us;
        const randWriteUs = finite(entry.disk_rand_write_p90_us) ? entry.disk_rand_write_p90_us : entry.disk_rand_write_us;
        const randReadText = finite(entry.disk_rand_read_mbps)
          ? formatMbps(entry.disk_rand_read_mbps)
          : finite(randReadUs)
            ? formatMsFromUs(randReadUs)
            : (isRandomDiskTimeout(entry, 'disk_rand_read') ? '超时' : '—');
        const randWriteText = finite(entry.disk_rand_write_mbps)
          ? formatMbps(entry.disk_rand_write_mbps)
          : finite(randWriteUs)
            ? formatMsFromUs(randWriteUs)
            : (isRandomDiskTimeout(entry, 'disk_rand_write') ? '超时' : '—');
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
          el(doc, 'td', 'hw-num', formatDuration(entry.duration_ms)),
          el(doc, 'td', 'hw-num', finite(entry.cpu_single) ? formatOps(entry.cpu_single) : '—'),
          el(doc, 'td', 'hw-num', finite(entry.cpu_multi) ? formatOps(entry.cpu_multi) : '—'),
          el(doc, 'td', 'hw-num', finite(entry.mem_gbps) ? formatFixed1(entry.mem_gbps, 'GB/s') : '—'),
          el(doc, 'td', 'hw-num', randReadText),
          el(doc, 'td', 'hw-num', randWriteText),
          el(doc, 'td', 'hw-num', finite(entry.disk_seq_read_mbps) ? formatMbps(entry.disk_seq_read_mbps) : '—'),
          el(doc, 'td', 'hw-num', finite(entry.disk_seq_write_mbps) ? formatMbps(entry.disk_seq_write_mbps) : '—'),
          noteTd
        );
        tbody.append(tr);
      }
      table.append(thead, tbody);
      scroll.append(table);
      details.append(scroll);
      return details;
    }

    function svgEl(tag, attrs) {
      const node = doc.createElementNS('http://www.w3.org/2000/svg', tag);
      if (attrs) {
        for (const [k, v] of Object.entries(attrs)) {
          if (v != null) node.setAttribute(k, String(v));
        }
      }
      return node;
    }

    function renderBenchmarkRadar(bench, onAxisHover) {
      const col = el(doc, 'div', 'hw-bench-radar-col');
      const plot = el(doc, 'div', 'hw-radar-plot');

      // Geometry leaves room for the "name points" labels inside the viewBox, so none is ever clipped.
      const W = 340;
      const H = 248;
      const cx = 170;
      const cy = 124;
      const R = 98;
      const axes = resolveRadarAxes(bench);
      const count = axes.length || 6;
      const angleAt = idx => -Math.PI / 2 + idx * ((Math.PI * 2) / count);
      const pointAt = (idx, ratio) => {
        const a = angleAt(idx);
        return [cx + R * ratio * Math.cos(a), cy + R * ratio * Math.sin(a)];
      };
      const fmtPt = ([x, y]) => `${x.toFixed(1)},${y.toFixed(1)}`;

      const svg = svgEl('svg', {
        class: 'hw-radar-svg',
        viewBox: `0 0 ${W} ${H}`,
        role: 'img',
        'aria-label': '性能雷达图',
      });

      const gridGroup = svgEl('g', {class: 'hw-radar-grids', 'aria-hidden': 'true'});
      for (const level of RADAR_RINGS) {
        const frac = level / 100;
        const pts = [];
        for (let i = 0; i < count; i++) pts.push(fmtPt(pointAt(i, frac)));
        const classes = ['hw-radar-grid'];
        if (level === RADAR_OUTER_RING) classes.push('is-outer');
        gridGroup.append(svgEl('polygon', {
          class: classes.join(' '),
          'data-level': level,
          points: pts.join(' '),
        }));
      }
      for (let i = 0; i < count; i++) {
        const [ox, oy] = pointAt(i, 1);
        gridGroup.append(svgEl('line', {
          class: 'hw-radar-spoke',
          x1: cx.toFixed(1),
          y1: cy.toFixed(1),
          x2: ox.toFixed(1),
          y2: oy.toFixed(1),
        }));
      }
      svg.append(gridGroup);

      const positions = axes.map(axis => radarPosition(axis.key, axis.ratio));
      const polyCoords = axes.map((axis, i) => pointAt(i, positions[i] == null ? 0 : positions[i] / 100));
      const poly = svgEl('polygon', {
        class: 'hw-radar-poly',
        points: polyCoords.map(fmtPt).join(' '),
      });
      svg.append(poly);

      const tooltip = el(doc, 'div', 'hw-radar-tooltip');
      tooltip.setAttribute('role', 'tooltip');
      tooltip.hidden = true;

      let activeGroup = null;

      function hideTooltip() {
        if (activeGroup) {
          activeGroup.classList.remove('is-active');
          activeGroup = null;
        }
        tooltip.hidden = true;
        onAxisHover?.(null);
      }

      function showTooltip(group, axis, position, anchorX, anchorY) {
        if (activeGroup && activeGroup !== group) {
          activeGroup.classList.remove('is-active');
        }
        activeGroup = group;
        group.classList.add('is-active');

        const head = el(doc, 'div', 'hw-radar-tip-head');
        const posText = position != null ? `${Math.round(position)} / 100` : '—';
        head.append(
          el(doc, 'span', 'hw-radar-tip-label', axis.label),
          el(doc, 'span', 'hw-radar-tip-score', posText)
        );
        const lines = radarTooltipLines(axis.key, bench.metrics);
        const body = el(doc, 'div', 'hw-radar-tip-body');
        lines.forEach((line, idx) => {
          body.append(el(doc, 'div', 'hw-radar-tip-line', idx === 0 ? `实测 ${line}` : line));
        });
        body.append(el(doc, 'div', 'hw-radar-tip-line hw-radar-tip-points', `积分 ${formatPoints(axis.points)}`));
        tooltip.dataset.radarKey = axis.key;
        tooltip.replaceChildren(head, body);
        tooltip.hidden = false;

        const colRect = col.getBoundingClientRect();
        const svgRect = svg.getBoundingClientRect();
        const tipRect = tooltip.getBoundingClientRect();
        if (colRect.width > 0 && svgRect.width > 0 && svgRect.height > 0) {
          const px = (svgRect.left - colRect.left) + (anchorX / W) * svgRect.width;
          const py = (svgRect.top - colRect.top) + (anchorY / H) * svgRect.height;
          const pad = 6;
          const left = Math.max(pad, Math.min(px - tipRect.width / 2, colRect.width - tipRect.width - pad));
          const above = py - tipRect.height - 12;
          const below = py + 14;
          const top = above >= pad
            ? above
            : Math.min(below, Math.max(pad, colRect.height - tipRect.height - pad));
          tooltip.style.left = `${Math.round(left)}px`;
          tooltip.style.top = `${Math.round(top)}px`;
        }
        onAxisHover?.(axis.key);
      }

      const axesGroup = svgEl('g', {class: 'hw-radar-axes'});
      for (let i = 0; i < count; i++) {
        const axis = axes[i];
        const position = positions[i];
        const [ox, oy] = pointAt(i, 1);
        const [vx, vy] = polyCoords[i];
        const hasScore = position != null;
        const posInt = hasScore ? Math.round(position) : null;
        const group = svgEl('g', {
          class: hasScore ? 'hw-radar-axis' : 'hw-radar-axis is-null',
          'data-radar-key': axis.key,
          'data-axis-index': i,
          'data-position': hasScore ? String(posInt) : 'null',
          'data-points': finite(axis.points) ? String(Math.round(axis.points)) : 'null',
          'data-ratio': finite(axis.ratio) ? String(axis.ratio) : 'null',
          'data-vertex-x': vx.toFixed(1),
          'data-vertex-y': vy.toFixed(1),
          tabindex: '0',
        });

        let lx = cx;
        let ly;
        let anchor = 'middle';
        const rectW = 96;
        const rectH = 24;
        let rectX;
        let rectY;
        const cosA = Math.cos(angleAt(i));
        const sinA = Math.sin(angleAt(i));
        if (Math.abs(cosA) < 0.05) {
          ly = sinA < 0 ? cy - R - 9 : cy + R + 18;
          rectX = lx - rectW / 2;
        } else {
          // Side labels sit above (upper corners) or below (lower corners) the corner, leaning outward.
          anchor = cosA > 0 ? 'start' : 'end';
          lx = cosA > 0 ? ox - 12 : ox + 12;
          ly = sinA < 0 ? oy - 10 : oy + 18;
          rectX = cosA > 0 ? lx - 4 : lx - rectW + 4;
        }
        rectY = ly - 15;

        if (hasScore) {
          group.append(svgEl('circle', {
            class: 'hw-radar-hit',
            cx: vx.toFixed(1),
            cy: vy.toFixed(1),
            r: '16',
          }));
        }
        group.append(svgEl('circle', {
          class: 'hw-radar-hit',
          cx: ox.toFixed(1),
          cy: oy.toFixed(1),
          r: '18',
        }));
        group.append(svgEl('rect', {
          class: 'hw-radar-hit',
          x: rectX.toFixed(1),
          y: rectY.toFixed(1),
          width: String(rectW),
          height: String(rectH),
          rx: '4',
        }));
        if (hasScore) {
          group.append(svgEl('circle', {
            class: 'hw-radar-dot',
            cx: vx.toFixed(1),
            cy: vy.toFixed(1),
            r: '3.4',
          }));
        }

        const textEl = svgEl('text', {
          class: 'hw-radar-axis-text',
          x: lx.toFixed(1),
          y: ly.toFixed(1),
          'text-anchor': anchor,
        });
        const labelSpan = svgEl('tspan', {class: 'hw-radar-label'});
        labelSpan.textContent = axis.label;
        const scoreSpan = svgEl('tspan', {
          class: hasScore ? 'hw-radar-score' : 'hw-radar-score is-null',
        });
        scoreSpan.textContent = ` ${hasScore ? String(posInt) : '—'}`;
        textEl.append(labelSpan, scoreSpan);
        group.append(textEl);

        const tipAnchorX = hasScore ? (ox + vx) / 2 : ox;
        const tipAnchorY = hasScore ? (oy + vy) / 2 : oy;
        group.addEventListener('mouseenter', () => showTooltip(group, axis, position, tipAnchorX, tipAnchorY));
        group.addEventListener('focus', () => showTooltip(group, axis, position, tipAnchorX, tipAnchorY));
        group.addEventListener('mouseleave', () => {
          if (activeGroup === group) hideTooltip();
        });
        group.addEventListener('blur', () => {
          if (activeGroup === group) hideTooltip();
        });
        axesGroup.append(group);
      }
      svg.append(axesGroup);
      plot.append(svg);
      col.append(plot);
      col.append(el(doc, 'div', 'hw-radar-caption', '外圈 = 当前顶级水平'));

      const foot = el(doc, 'div', 'hw-radar-foot');
      const perfWrap = el(doc, 'div', 'hw-radar-perf');
      perfWrap.append(
        el(doc, 'span', 'hw-score-caption', '性能分'),
        el(doc, 'span', 'hw-score-big', formatPoints(bench.performance))
      );
      foot.append(perfWrap);
      const stab = bench.stability;
      if (stab && finite(stab.factor)) {
        const stabWrap = el(doc, 'div', 'hw-radar-stability');
        stabWrap.append(
          el(doc, 'div', '', `CPU 稳定 ${formatFactor(stab.factor)}`),
          el(doc, 'div', '', `steal ${formatSteal(stab.steal_percent)}${formatDaysSuffix(stab.days)}`)
        );
        foot.append(stabWrap);
      }
      col.append(foot);
      col.append(tooltip);
      return col;
    }

    function renderBenchmarkBox(agent, hw) {
      const bench = hw.benchmark || {enabled: true, state: 'scoring', history: []};
      const rawState = bench.state || 'scoring';
      const state = bench.enabled === false ? 'disabled' : (rawState === 'pending' ? 'scoring' : rawState);
      const box = el(doc, 'section', 'details-box hw-bench-box');
      box.dataset.benchState = state;

      const head = el(doc, 'div', 'details-box-head hw-bench-head');
      const headText = el(doc, 'div', 'hw-bench-heading');
      const titleGroup = el(doc, 'div', 'hw-bench-title-group');
      titleGroup.append(el(doc, 'h2', '', '性能实测'));

      if (bench.container) {
        titleGroup.append(el(doc, 'span', 'hw-badge hw-badge-muted', '容器'));
      }
      if (state === 'ok' && bench.partial) {
        titleGroup.append(el(doc, 'span', 'hw-badge hw-badge-warn', '部分项未测'));
      }
      headText.append(titleGroup);
      const latest = bench.latest;
      if (state !== 'disabled' && latest && finite(latest.measured_at)) {
        headText.append(el(
          doc,
          'div',
          'details-note hw-bench-meta',
          `${formatTime(latest.measured_at)} 测试 · 用时 ${formatDuration(latest.duration_ms)}`
        ));
      }
      head.append(headText);

      let retestBtn = null;
      let feedbackNode = null;
      if (state !== 'disabled' && state !== 'unsupported') {
        const actions = el(doc, 'div', 'hw-bench-actions');
        feedbackNode = el(doc, 'span', 'hw-bench-feedback');
        feedbackNode.setAttribute('role', 'status');
        feedbackNode.setAttribute('aria-live', 'polite');
        retestBtn = el(doc, 'button', 'hw-retest-btn su-cooldown-btn', '重新测试');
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
              requestMessageMap.set(id, {text: '已请求', tone: 'ok'});
            } else if (res?.status === 429) {
              requestMessageMap.set(id, {text: '每小时只能测一次', tone: 'warn'});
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

      if (state === 'scoring') {
        const scoringWrap = el(doc, 'div', 'hw-bench-empty hw-bench-scoring');
        scoringWrap.append(el(doc, 'span', 'hw-bench-state-title', '评分中，空闲时自动测试'));
        box.append(scoringWrap);
        const histNode = renderBenchmarkHistory(bench);
        if (histNode) box.append(histNode);
        return box;
      }

      if (state === 'unsupported') {
        const unsupWrap = el(doc, 'div', 'hw-bench-empty');
        unsupWrap.append(el(doc, 'span', 'hw-bench-state-title', '不支持性能测试'));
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
        const histNode = renderBenchmarkHistory(bench);
        if (histNode) box.append(histNode);
        return box;
      }

      // state === 'ok'
      const body = el(doc, 'div', 'hw-bench-body');
      const rowByKey = new Map();
      const left = renderBenchmarkRadar(bench, hoveredAxisKey => {
        const highlightKeys = hoveredAxisKey ? new Set(RADAR_METRIC_MAP[hoveredAxisKey] || []) : null;
        for (const [key, row] of rowByKey.entries()) {
          row.classList.toggle('is-radar-highlight', Boolean(highlightKeys && highlightKeys.has(key)));
        }
      });

      const right = el(doc, 'div', 'hw-bench-subscores');

      const metrics = bench.metrics || {};
      const items = [
        {
          key: 'cpu_multi',
          label: '多核',
          raw: m => formatCpuMultiMetric(m),
        },
        {
          key: 'cpu_single',
          label: '单核',
          raw: m => (finite(m?.value) ? {main: formatOps(m.value), sub: ''} : null),
        },
        {
          key: 'mem_speed',
          label: '内存带宽',
          raw: m => (finite(m?.value) ? {main: formatFixed1(m.value, 'GB/s'), sub: ''} : null),
        },
        {
          key: 'mem_size',
          label: '内存容量',
          raw: m => (finite(m?.value) && m.value > 0 ? {main: formatGiB(m.value), sub: ''} : null),
        },
        {
          key: 'disk_rand_read',
          label: '4K 随机读',
          raw: m => (finite(m?.value)
            ? {main: formatMbps(m.value), sub: finite(m.iops) ? ` · ${formatIops(m.iops)}` : ''}
            : null),
        },
        {
          key: 'disk_rand_write',
          label: '4K 随机写',
          raw: m => (finite(m?.value)
            ? {main: formatMbps(m.value), sub: finite(m.iops) ? ` · ${formatIops(m.iops)}` : ''}
            : null),
        },
        {
          key: 'disk_seq_read',
          label: '顺序读',
          raw: m => (finite(m?.value) ? {main: formatMbps(m.value), sub: ''} : null),
        },
        {
          key: 'disk_seq_write',
          label: '顺序写',
          raw: m => (finite(m?.value) ? {main: formatMbps(m.value), sub: ''} : null),
        },
      ];

      for (const item of items) {
        const metric = metrics[item.key] || null;
        const status = metric?.status || '';
        const points = finite(metric?.points) ? metric.points : null;
        const raw = item.raw(metric);

        let value = '未测';
        let valueClass = 'hw-subscore-raw is-muted';
        let score = '—';
        let extra = '';
        const row = el(doc, 'div', 'hw-subscore-row');
        row.dataset.subitem = item.key;
        if (status === 'timeout') {
          row.classList.add('is-timeout');
          value = '超时';
          valueClass = 'hw-subscore-raw is-timeout';
          score = formatPoints(points);
        } else if (status === 'unsupported' || status === 'no_data' || raw == null) {
          row.classList.add('is-skipped');
        } else {
          value = raw.main;
          valueClass = 'hw-subscore-raw';
          extra = String(raw.sub || '').replace(/^ · /, '');
          score = formatPoints(points);
        }
        const top = el(doc, 'div', 'hw-subscore-top');
        top.append(
          el(doc, 'span', 'hw-subscore-label', item.label),
          el(doc, 'span', score === '—' ? 'hw-subscore-val is-muted' : 'hw-subscore-val', score)
        );
        const valueNode = el(doc, 'span', valueClass, value);
        const extraNode = el(doc, 'span', 'hw-subscore-raw-sub', extra);
        valueNode.title = value;
        if (extra) extraNode.title = extra;
        row.append(top, valueNode, extraNode);
        rowByKey.set(item.key, row);
        right.append(row);
      }

      body.append(left, right);
      box.append(body);

      const histNode = renderBenchmarkHistory(bench);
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
        agent.state?.disk_total,
        agent.state?.disk_used,
        agent.state?.volume_usage,
        agent.state?.host_health?.disk?.container,
        agent.disk_alert,
        agent.system_checks?.virtualization,
        agent.system_checks?.root_status,
        agent.hardware,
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
          el(doc, 'p', 'details-note', agent.detail_loaded ? '暂无硬件数据（需升级 Agent）' : '正在读取硬件信息…')
        );
        container.replaceChildren(emptyBox);
        return;
      }

      const nodes = [renderBenchmarkBox(agent, hw)];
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
    formatInt,
    formatOps,
    formatIops,
    formatMbps,
    formatSteal,
    formatDaysSuffix,
    formatEfficiency,
    formatIntScore,
    formatPoints,
    formatGiB,
    formatFactor,
    RADAR_RANGES,
    radarPosition,
    radarRadiusFraction,
    formatMs,
    formatMsFromUs,
    formatFixed1,
    formatCountdown,
    formatFrequency,
    formatNicSpeed,
    mediaLabel,
    mediaProbeDisplay,
    describeSkip,
    historyNote,
    radarTooltipLines,
    resolveRadarAxes,
    pickVolumeMounts,
    summarizeMountedUsage,
    isContainerHardware,
    isPhysicalDiskUnmounted,
    findContainerRootDisk,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.HardwarePanel = api;
})(globalThis);
