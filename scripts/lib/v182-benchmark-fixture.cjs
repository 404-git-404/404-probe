// Synthetic v1.8.2 "points" benchmark payloads (interface: 第 3 项计分改版), computed from the
// published baseline constants. Shared by the browser suites; not used by production code.
'use strict';

const GiB = 2 ** 30;
const BASE = {
  cpu_single: 5762.1, cpu_multi: 10890.6, mem_speed: 20.51, mem_size_gib: 4,
  disk_rand_read: 128.7, disk_rand_write: 34.4, disk_seq_read: 1490.2, disk_seq_write: 438.3,
};
const WEIGHT = {cpu_multi: 40, mem_size: 20, memory: 15, cpu_single: 10, disk_random: 10, disk_seq: 5};
const LABEL = {cpu_multi: '多核', mem_size: '内存容量', memory: '内存带宽', cpu_single: '单核', disk_random: '4K 读写', disk_seq: '顺序读写'};
const ORDER = ['cpu_multi', 'mem_size', 'memory', 'cpu_single', 'disk_random', 'disk_seq'];

// Raw measurements of the six test machines (v182-CC-审CX1-报告.md) plus a synthetic 4C8G.
const MACHINES = {
  '9950x-4c8g': {name: '9950X 4C8G', threads: 4, memGiB: 8, single: 5762.1, multi: 23380, eff: 0.93, mem: 20.51, rr: 128.7, rri: 31413, rw: 34.4, rwi: 8397, sr: 1490.2, sw: 438.3, steal: 0, days: 7, points: 1559},
  '9950x-2c4g': {name: '9950X 2C4G', threads: 2, memGiB: 4, single: 5762.1, multi: 10890.6, eff: 0.94507, mem: 20.51, rr: 128.7, rri: 31413, rw: 34.4, rwi: 8397, sr: 1490.2, sw: 438.3, steal: 0, days: 7, points: 1000},
  '9700x-1c2g': {name: '9700X 1C2G', threads: 1, memGiB: 2, single: 6486.3, multi: 6567.7, eff: 1.013, mem: 24.30, rr: 83.8, rri: 20461, rw: 113.0, rwi: 27590, sr: 4161.6, sw: 3391.1, steal: 0, days: 7, points: 858},
  'server-3c2g': {name: 'Server 机 3C2G', threads: 3, memGiB: 2, single: 1336.0, multi: 3800.7, eff: 0.948, mem: 19.05, rr: 200.3, rri: 48913, rw: 189.5, rwi: 46276, sr: 1340.2, sw: 1125.1, steal: 0, days: 7, points: 569},
  '2274g-1c1g': {name: '2274G 1C1G', threads: 1, memGiB: 1, single: 2792.6, multi: 2830.1, eff: 1.013, mem: 13.83, rr: 86.0, rri: 20993, rw: 85.9, rwi: 20976, sr: 385.0, sw: 417.2, steal: 0, days: 7, points: 396},
  '8260-2c2g': {name: '8260 2C2G', threads: 2, memGiB: 2, single: 2023.4, multi: 3863.6, eff: 0.955, mem: 1.66, rr: 59.3, rri: 14467, rw: 19.7, rwi: 4815, sr: 165.8, sw: 73.2, steal: 0, days: 7, points: 301},
  '8168-2c2g': {name: '8168 2C2G', threads: 2, memGiB: 2, single: 770.5, multi: 1459.0, eff: 0.947, mem: 1.52, rr: 12.8, rri: 3125, rw: 6.4, rwi: 1553, sr: 96.5, sw: 57.7, steal: 0, days: 7, points: 158},
};

const ratioOf = (value, base) => (Number.isFinite(value) && value > 0 ? value / base : null);
const avg = (a, b) => (a != null && b != null ? (a + b) / 2 : (a ?? b));

// o: machine spec, optionally with `status` overrides {metricKey: 'timeout' | 'unsupported' | 'no_data'}.
function buildBenchmark(o, extra = {}) {
  const status = o.status || {};
  const half = (key, value, base) => {
    const s = status[key] || '';
    if (s === 'timeout') return {s, value: null, ratio: 0.01};
    if (s) return {s, value: null, ratio: null};
    return {s: '', value, ratio: ratioOf(value, base)};
  };
  const single = half('cpu_single', o.single, BASE.cpu_single);
  const multi = half('cpu_multi', o.multi, BASE.cpu_multi);
  const mem = half('mem_speed', o.mem, BASE.mem_speed);
  const size = status.mem_size ? {s: status.mem_size, value: null, ratio: null}
    : {s: '', value: o.memGiB * GiB, ratio: o.memGiB / BASE.mem_size_gib};
  const rr = half('disk_rand_read', o.rr, BASE.disk_rand_read);
  const rw = half('disk_rand_write', o.rw, BASE.disk_rand_write);
  const sr = half('disk_seq_read', o.sr, BASE.disk_seq_read);
  const sw = half('disk_seq_write', o.sw, BASE.disk_seq_write);
  const axisRatio = {
    cpu_multi: multi.ratio, mem_size: size.ratio, memory: mem.ratio, cpu_single: single.ratio,
    disk_random: avg(rr.ratio, rw.ratio), disk_seq: avg(sr.ratio, sw.ratio),
  };
  const present = ORDER.filter(k => axisRatio[k] != null);
  const wsum = present.reduce((s, k) => s + WEIGHT[k], 0);
  const stealNull = o.steal == null;
  const factor = stealNull ? 1 : Math.min(1, Math.max(0.5, 1 - o.steal / 40));
  const geo = present.reduce((s, k) => s + WEIGHT[k] * Math.log(axisRatio[k]), 0) / (wsum || 1);
  const performance = present.length ? Math.round(1000 * Math.exp(geo) * factor) : null;
  const metric = (h, unit, extraFields = {}) => ({
    value: h.value, unit, ratio: h.ratio, points: h.ratio == null ? null : Math.round(1000 * h.ratio), status: h.s, ...extraFields,
  });
  const bench = {
    enabled: true,
    state: 'ok',
    container: false,
    performance,
    baseline: {label: '9950X 2 核 4G', points: 1000},
    partial: present.length < ORDER.length,
    next_manual_at: null,
    radar: ORDER.map(k => ({
      key: k, label: LABEL[k], ratio: axisRatio[k],
      points: axisRatio[k] == null ? null : Math.round(1000 * axisRatio[k]),
      weight: axisRatio[k] == null ? 0 : Math.round(WEIGHT[k] / wsum * 1000) / 10,
    })),
    stability: stealNull ? null : {steal_percent: o.steal, days: o.days ?? 7, factor: Math.round(factor * 1000) / 1000},
    metrics: {
      cpu_single: metric(single, 'workloads/s'),
      cpu_multi: metric(multi, 'workloads/s', {threads: o.threads, efficiency: o.eff}),
      cpu_steal: stealNull ? {value: null, unit: '%', status: 'unsupported', days: 0}
        : {value: o.steal, unit: '%', status: '', days: o.days ?? 7},
      mem_speed: metric(mem, 'GB/s', {threads: o.threads}),
      mem_size: metric(size, 'bytes'),
      disk_rand_read: metric(rr, 'MB/s', {iops: rr.s ? null : o.rri}),
      disk_rand_write: metric(rw, 'MB/s', {iops: rw.s ? null : o.rwi}),
      disk_seq_read: metric(sr, 'MB/s'),
      disk_seq_write: metric(sw, 'MB/s'),
    },
    latest: {format: 5, run_id: 'fmt5-' + o.name, measured_at: Date.now() - 8 * 60000, duration_ms: 14200, skipped: [], legacy: false, trigger: 'schedule'},
    history: [],
    ...extra,
  };
  return bench;
}

module.exports = {GiB, BASE, MACHINES, buildBenchmark};
