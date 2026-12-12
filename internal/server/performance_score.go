package server

import (
	"math"
	"slices"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const (
	benchmarkBaselineLabel         = "9950X 2 核 4G"
	benchmarkBaselinePoints        = 1000
	benchmarkBaselineCPUSingle     = 5762.1
	benchmarkBaselineCPUMulti      = 10890.6
	benchmarkBaselineMemoryGBPS    = 20.51
	benchmarkBaselineMemoryBytes   = 4 << 30
	benchmarkBaselineRandReadMBPS  = 128.7
	benchmarkBaselineRandWriteMBPS = 34.4
	benchmarkBaselineSeqReadMBPS   = 1490.2
	benchmarkBaselineSeqWriteMBPS  = 438.3
	benchmarkTimeoutRatio          = 0.01
)

type benchmarkBaseline struct {
	Label  string `json:"label"`
	Points int    `json:"points"`
}

type benchmarkStability struct {
	StealPercent float64 `json:"steal_percent"`
	Days         float64 `json:"days"`
	Factor       float64 `json:"factor"`
}

type BenchmarkMetricPoints struct {
	Ratio  *float64 `json:"ratio"`
	Points *int64   `json:"points"`
}

type benchmarkMetric struct {
	*BenchmarkMetricPoints
	Value      *float64 `json:"value"`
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
	Ratio  *float64 `json:"ratio"`
	Points *int64   `json:"points"`
	Weight float64  `json:"weight"`
}

type ResourceScore struct {
	Performance      *int64   `json:"performance"`
	Headroom         *float64 `json:"headroom"`
	PerformanceState string   `json:"performance_state"`
	Partial          bool     `json:"partial"`
}

func floatValue(v float64) *float64 { return &v }

func benchmarkPoints(ratio *float64) *int64 {
	if ratio == nil {
		return nil
	}
	points := math.Round(benchmarkBaselinePoints * *ratio)
	// The protocol accepts arbitrary positive finite measurements.
	if points >= float64(math.MaxInt64) {
		limit := int64(math.MaxInt64)
		return &limit
	}
	result := int64(points)
	return &result
}

func resourcePerformance(points int64) float64 {
	switch {
	case points <= benchmarkBaselinePoints/10:
		return 0
	case points >= benchmarkBaselinePoints*10:
		return 100
	default:
		return 50 + 50*math.Log10(float64(points)/benchmarkBaselinePoints)
	}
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

func benchmarkDiskRatio(read, write *float64) *float64 {
	if read == nil {
		return write
	}
	if write == nil {
		return read
	}
	return floatValue(*read/2 + *write/2)
}

func scoreBenchmarks(inputs storage.AgentBenchmarks, memoryBytes uint64, now time.Time) (map[string]benchmarkMetric, []benchmarkRadarAxis, *benchmarkStability, *int64, bool) {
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
		{"cpu_single", "workloads/s", benchmarkBaselineCPUSingle, func(r protocol.BenchmarkResult) *float64 { return r.CPUSingle }},
		{"cpu_multi", "workloads/s", benchmarkBaselineCPUMulti, func(r protocol.BenchmarkResult) *float64 { return r.CPUMulti }},
		{"mem_speed", "GB/s", benchmarkBaselineMemoryGBPS, func(r protocol.BenchmarkResult) *float64 { return r.MemGBPS }},
		{"disk_rand_read", "MB/s", benchmarkBaselineRandReadMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandReadMBPS }},
		{"disk_rand_write", "MB/s", benchmarkBaselineRandWriteMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskRandWriteMBPS }},
		{"disk_seq_read", "MB/s", benchmarkBaselineSeqReadMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskSeqReadMBPS }},
		{"disk_seq_write", "MB/s", benchmarkBaselineSeqWriteMBPS, func(r protocol.BenchmarkResult) *float64 { return r.DiskSeqWriteMBPS }},
	}
	metrics := make(map[string]benchmarkMetric, len(specs)+2)
	measured := false
	for _, spec := range specs {
		metric := benchmarkMetric{BenchmarkMetricPoints: &BenchmarkMetricPoints{}, Unit: spec.unit, Value: benchmarkMedian(current, spec.value)}
		switch {
		case metric.Value == nil:
			metric.Status = benchmarkMetricStatus(current, spec.key)
			if metric.Status == "timeout" {
				metric.Ratio = floatValue(benchmarkTimeoutRatio)
			}
		default:
			// Preserve a positive ratio even for subnormal input.
			metric.Ratio = floatValue(max(math.SmallestNonzeroFloat64, *metric.Value/spec.reference))
		}
		metric.Points = benchmarkPoints(metric.Ratio)
		measured = measured || metric.Ratio != nil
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

	size := benchmarkMetric{BenchmarkMetricPoints: &BenchmarkMetricPoints{}, Unit: "bytes", Status: "no_data"}
	if memoryBytes > 0 {
		size.Value, size.Status = floatValue(float64(memoryBytes)), ""
		if measured {
			size.Ratio = floatValue(float64(memoryBytes) / benchmarkBaselineMemoryBytes)
			size.Points = benchmarkPoints(size.Ratio)
		}
	}
	metrics["mem_size"] = size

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
	factor := 1.0
	var stability *benchmarkStability
	if inputs.Steal.Average != nil && !container {
		steal.Status, steal.Value, steal.Days = "", inputs.Steal.Average, &inputs.Steal.Days
		factor = max(0.5, min(1, 1-*steal.Value/40))
		stability = &benchmarkStability{*steal.Value, *steal.Days, factor}
	}
	metrics["cpu_steal"] = steal

	radar := []benchmarkRadarAxis{
		{Key: "cpu_multi", Label: "多核", Ratio: multi.Ratio, Weight: 40},
		{Key: "mem_size", Label: "内存容量", Ratio: size.Ratio, Weight: 20},
		{Key: "memory", Label: "内存带宽", Ratio: memory.Ratio, Weight: 15},
		{Key: "cpu_single", Label: "单核", Ratio: single.Ratio, Weight: 10},
		{Key: "disk_random", Label: "4K 读写", Ratio: benchmarkDiskRatio(read.Ratio, write.Ratio), Weight: 10},
		{Key: "disk_seq", Label: "顺序读写", Ratio: benchmarkDiskRatio(metrics["disk_seq_read"].Ratio, metrics["disk_seq_write"].Ratio), Weight: 5},
	}
	var weightedLog, weight float64
	for i := range radar {
		axis := &radar[i]
		if axis.Ratio == nil {
			axis.Weight = 0
		} else {
			axis.Points = benchmarkPoints(axis.Ratio)
			weightedLog += axis.Weight * math.Log(*axis.Ratio)
			weight += axis.Weight
		}
	}
	var performance *int64
	partial := false
	if weight > 0 {
		for i := range radar {
			radar[i].Weight = 100 * radar[i].Weight / weight
		}
		performance = benchmarkPoints(floatValue(math.Exp(weightedLog/weight) * factor))
		for key, metric := range metrics {
			partial = partial || key == "cpu_steal" && stability == nil || key != "cpu_steal" && metric.Ratio == nil
		}
	}
	return metrics, radar, stability, performance, partial
}
