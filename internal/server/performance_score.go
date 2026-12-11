package server

import (
	"math"
	"slices"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

type benchmarkMetric struct {
	Value      *float64 `json:"value"`
	Score      *float64 `json:"score"`
	Unit       string   `json:"unit"`
	Status     string   `json:"status"`
	Threads    *int     `json:"threads,omitempty"`
	Efficiency *float64 `json:"efficiency,omitempty"`
	Days       *float64 `json:"days,omitempty"`
	IOPS       *float64 `json:"iops,omitempty"`
}

type benchmarkRadarAxis struct {
	Key    string   `json:"key"`
	Label  string   `json:"label"`
	Score  *float64 `json:"score"`
	Weight float64  `json:"weight"`
}

type ResourceScore struct {
	Performance      *float64 `json:"performance"`
	Headroom         *float64 `json:"headroom"`
	PerformanceState string   `json:"performance_state"`
	Partial          bool     `json:"partial"`
}

func floatValue(v float64) *float64 { return &v }

func linearBenchmarkScore(value, reference float64) float64 {
	return min(100, 100*(value/reference))
}

func logarithmicBenchmarkScore(value, reference float64) float64 {
	return max(0, min(100, 100*(1+math.Log10(value/reference)/3)))
}

func benchmarkMedian(history []protocol.BenchmarkResult, value func(protocol.BenchmarkResult) *float64) *float64 {
	var newest [3]float64
	n := 0
	for _, result := range history {
		if v := value(result); v != nil {
			newest[n] = *v
			n++
			if n == len(newest) {
				break
			}
		}
	}
	if n == 0 {
		return nil
	}
	slices.Sort(newest[:n])
	lower, upper := newest[(n-1)/2], newest[n/2]
	return floatValue(lower + (upper-lower)/2)
}

func benchmarkThreads(history []protocol.BenchmarkResult, value func(protocol.BenchmarkResult) int) *int {
	for _, result := range history {
		if threads := value(result); threads > 0 {
			return &threads
		}
	}
	return nil
}

func benchmarkMetricStatus(history []protocol.BenchmarkResult, key string) string {
	for _, result := range history {
		switch {
		case slices.Contains(result.Skipped, key+"_timeout"):
			return "timeout"
		case slices.Contains(result.Skipped, "unsupported"),
			(key == "disk_rand_read" || key == "disk_rand_write") && slices.Contains(result.Skipped, "disk_rand_odirect_unsupported"),
			(key == "disk_seq_read" || key == "disk_seq_write") && slices.Contains(result.Skipped, "direct_io_unsupported"):
			return "unsupported"
		}
	}
	return "no_data"
}

func benchmarkMeasured(metrics map[string]benchmarkMetric) bool {
	for _, metric := range metrics {
		if metric.Score != nil {
			return true
		}
	}
	return false
}

func benchmarkDiskScore(read, write *float64) *float64 {
	if read == nil {
		return write
	}
	if write == nil {
		return read
	}
	return floatValue((*read + *write) / 2)
}

func scoreBenchmarks(inputs storage.AgentBenchmarks, now time.Time) (map[string]benchmarkMetric, []benchmarkRadarAxis, *float64, bool) {
	current := make([]protocol.BenchmarkResult, 0, len(inputs.History))
	if inputs.Enabled {
		cutoff := now.Add(-storage.BenchmarkScoreWindow).UnixMilli()
		for _, result := range inputs.History {
			if result.Format == protocol.BenchmarkFormat && result.MeasuredAt >= cutoff && result.MeasuredAt <= now.UnixMilli() {
				current = append(current, result)
			}
		}
	}
	specs := [...]struct {
		key, unit string
		reference float64
		value     func(protocol.BenchmarkResult) *float64
	}{
		{"cpu_single", "workloads/s", protocol.BenchmarkReferenceCPUSingle, func(r protocol.BenchmarkResult) *float64 { return r.CPUSingle }},
		{"cpu_multi", "workloads/s", protocol.BenchmarkReferenceCPUMulti, func(r protocol.BenchmarkResult) *float64 { return r.CPUMulti }},
		{"mem_speed", "GB/s", protocol.BenchmarkReferenceMemoryGBPS, func(r protocol.BenchmarkResult) *float64 { return r.MemGBPS }},
		{"disk_rand_read", "MB/s", protocol.BenchmarkReferenceRandReadMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandReadMBPS }},
		{"disk_rand_write", "MB/s", protocol.BenchmarkReferenceRandWriteMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandWriteMBPS }},
		{"disk_seq_read", "MB/s", protocol.BenchmarkReferenceSeqReadMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskSeqReadMBPS }},
		{"disk_seq_write", "MB/s", protocol.BenchmarkReferenceSeqWriteMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskSeqWriteMBPS }},
	}
	metrics := make(map[string]benchmarkMetric, len(specs)+1)
	for _, spec := range specs {
		metric := benchmarkMetric{Unit: spec.unit, Value: benchmarkMedian(current, spec.value)}
		switch {
		case metric.Value == nil:
			metric.Status = benchmarkMetricStatus(current, spec.key)
			if metric.Status == "timeout" {
				metric.Score = floatValue(0)
			}
		case spec.key == "cpu_single":
			metric.Score = floatValue(linearBenchmarkScore(*metric.Value, spec.reference))
		default:
			metric.Score = floatValue(logarithmicBenchmarkScore(*metric.Value, spec.reference))
		}
		metrics[spec.key] = metric
	}

	single, multi := metrics["cpu_single"], metrics["cpu_multi"]
	multi.Threads = benchmarkThreads(current, func(r protocol.BenchmarkResult) int { return r.CPUThreads })
	if single.Value != nil && multi.Value != nil && multi.Threads != nil {
		efficiency := *multi.Value / (*single.Value * float64(*multi.Threads))
		if !math.IsInf(efficiency, 0) && !math.IsNaN(efficiency) {
			multi.Efficiency = &efficiency
		}
	}
	metrics["cpu_multi"] = multi

	memory := metrics["mem_speed"]
	memory.Threads = benchmarkThreads(current, func(r protocol.BenchmarkResult) int { return r.MemThreads })
	metrics["mem_speed"] = memory

	read, write := metrics["disk_rand_read"], metrics["disk_rand_write"]
	read.IOPS = benchmarkMedian(current, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandReadIOPS })
	write.IOPS = benchmarkMedian(current, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandWriteIOPS })
	metrics["disk_rand_read"], metrics["disk_rand_write"] = read, write

	steal := benchmarkMetric{Unit: "%", Status: "unsupported", Days: floatValue(0)}
	container := false
	if inputs.Container != nil {
		container = *inputs.Container
	} else {
		for _, result := range inputs.History {
			if result.Format == protocol.BenchmarkFormat {
				container = result.Container
				break
			}
		}
	}
	if inputs.Steal.Average != nil && !container {
		steal.Status, steal.Value, steal.Days = "", inputs.Steal.Average, &inputs.Steal.Days
		// Steal alone must not turn a run that measured nothing into a performance score.
		if benchmarkMeasured(metrics) {
			steal.Score = floatValue(max(0, min(100, 100*(1-*steal.Value/20))))
		}
	}
	metrics["cpu_steal"] = steal

	radar := []benchmarkRadarAxis{
		{"cpu_single", "单核", single.Score, 20},
		{"cpu_multi", "多核", multi.Score, 25},
		{"cpu_stable", "CPU 稳定", steal.Score, 10},
		{"memory", "内存", memory.Score, 10},
		{"disk_random", "4K 读写", benchmarkDiskScore(read.Score, write.Score), 25},
		{"disk_seq", "顺序读写", benchmarkDiskScore(metrics["disk_seq_read"].Score, metrics["disk_seq_write"].Score), 10},
	}
	var weighted, weight float64
	for i := range radar {
		axis := &radar[i]
		if axis.Score == nil {
			axis.Weight = 0
		} else {
			weighted += axis.Weight * *axis.Score
			weight += axis.Weight
		}
	}
	if weight == 0 {
		return metrics, radar, nil, false
	}
	for i := range radar {
		radar[i].Weight = 100 * radar[i].Weight / weight
	}
	partial := false
	for _, metric := range metrics {
		partial = partial || metric.Score == nil
	}
	return metrics, radar, floatValue(weighted / weight), partial
}
