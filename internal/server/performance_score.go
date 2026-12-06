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
	Reference  *float64 `json:"reference"`
	TopPercent *float64 `json:"top_percent"`
	Unit       string   `json:"unit"`
	Status     string   `json:"status,omitempty"`
}

type performanceSubscores struct {
	CPUSingle     *float64 `json:"cpu_single"`
	CPUMulti      *float64 `json:"cpu_multi"`
	MemSpeed      *float64 `json:"mem_speed"`
	MemSize       *float64 `json:"mem_size"`
	DiskRandRead  *float64 `json:"disk_rand_read"`
	DiskRandWrite *float64 `json:"disk_rand_write"`
	DiskSeqRead   *float64 `json:"disk_seq_read"`
	DiskSeqWrite  *float64 `json:"disk_seq_write"`
}

type ResourceScore struct {
	Performance      *float64 `json:"performance"`
	Headroom         *float64 `json:"headroom"`
	PerformanceState string   `json:"performance_state"`
	Partial          bool     `json:"partial"`
}

func floatValue(v float64) *float64 { return &v }

const (
	cpuSingleWeight     = 15
	cpuMultiWeight      = 25
	memSizeWeight       = 25
	memSpeedWeight      = 5
	diskRandReadWeight  = 12
	diskRandWriteWeight = 12
	diskSeqReadWeight   = 3
	diskSeqWriteWeight  = 3
	performanceWeight   = cpuSingleWeight + cpuMultiWeight + memSizeWeight + memSpeedWeight +
		diskRandReadWeight + diskRandWriteWeight + diskSeqReadWeight + diskSeqWriteWeight
)

func benchmarkMetrics(result protocol.BenchmarkResult, ramTotal uint64) (map[string]benchmarkMetric, *performanceSubscores, *float64, bool) {
	if result.Format != protocol.BenchmarkFormat {
		return nil, nil, nil, false
	}
	var out performanceSubscores
	var score float64
	var weight int
	inputs := [...]struct {
		name, unit    string
		input         *float64
		output        **float64
		weight        int
		reference     float64
		lowerIsBetter bool
	}{
		{"cpu_single", "workloads/s", result.CPUSingle, &out.CPUSingle, cpuSingleWeight, protocol.BenchmarkReferenceCPUSingle, false},
		{"cpu_multi", "workloads/s", result.CPUMulti, &out.CPUMulti, cpuMultiWeight, protocol.BenchmarkReferenceCPUMulti, false},
		{"mem_size", "bytes", floatValue(float64(ramTotal)), &out.MemSize, memSizeWeight, protocol.BenchmarkReferenceMemoryBytes, false},
		{"mem_speed", "GB/s", result.MemGBPS, &out.MemSpeed, memSpeedWeight, protocol.BenchmarkReferenceMemoryGBPS, false},
		{"disk_rand_read", "ms", benchmarkMillis(result.DiskRandReadP90US), &out.DiskRandRead, diskRandReadWeight, protocol.BenchmarkReferenceRandReadP90US / 1000.0, true},
		{"disk_rand_write", "ms", benchmarkMillis(result.DiskRandWriteP90US), &out.DiskRandWrite, diskRandWriteWeight, protocol.BenchmarkReferenceRandWriteP90US / 1000.0, true},
		{"disk_seq_read", "MB/s", result.DiskSeqReadMBPS, &out.DiskSeqRead, diskSeqReadWeight, protocol.BenchmarkReferenceSeqReadMBPS, false},
		{"disk_seq_write", "MB/s", result.DiskSeqWriteMBPS, &out.DiskSeqWrite, diskSeqWriteWeight, protocol.BenchmarkReferenceSeqWriteMBPS, false},
	}
	metrics := make(map[string]benchmarkMetric, len(inputs))
	measured := false
	for _, part := range inputs {
		m := benchmarkMetric{Unit: part.unit, Reference: floatValue(part.reference)}
		switch {
		case part.input != nil && *part.input > 0:
			m.Value = part.input
			ratio := *part.input / part.reference
			if part.lowerIsBetter {
				ratio = part.reference / *part.input
			}
			m.TopPercent = floatValue(min(math.MaxFloat64, 100*ratio))
			m.Score = floatValue(min(100, *m.TopPercent))
			*part.output = m.Score
			score += float64(part.weight) * *m.Score
			weight += part.weight
			measured = measured || part.name != "mem_size"
		case part.lowerIsBetter && randomDiskTimedOut(result, part.name):
			m.Status, m.Score = "timeout", floatValue(0)
			*part.output = m.Score
			weight += part.weight
			measured = true
		}
		metrics[part.name] = m
	}
	if !measured {
		return metrics, &out, nil, true
	}
	return metrics, &out, floatValue(score / float64(weight)), weight != performanceWeight
}

func randomDiskTimedOut(result protocol.BenchmarkResult, name string) bool {
	if slices.Contains(result.Skipped, name+"_timeout") {
		return true
	}
	// Earlier format 3 reports used no_samples for expired slices and for
	// random reads without any written blocks. A sequential write sample
	// establishes that the historical random read had data to read.
	return (name == "disk_rand_write" || result.DiskSeqWriteMBPS != nil) &&
		slices.Contains(result.Skipped, name+"_no_samples")
}

func benchmarkMillis(us *float64) *float64 {
	if us == nil {
		return nil
	}
	return floatValue(*us / 1000)
}

// Take the median of up to three current-format measurements in the scoring window.
func benchmarkPerformance(history []protocol.BenchmarkResult, ramTotal uint64, now time.Time) (*float64, bool) {
	cutoff := now.Add(-storage.BenchmarkScoreWindow).UnixMilli()
	scores := make([]float64, 0, 3)
	partial := false
	considered := 0
	for _, result := range history {
		if result.Format != protocol.BenchmarkFormat || result.MeasuredAt < cutoff || result.MeasuredAt > now.UnixMilli() {
			continue
		}
		considered++
		_, _, score, missing := benchmarkMetrics(result, ramTotal)
		if score != nil {
			scores = append(scores, *score)
			partial = partial || missing
		}
		if considered == 3 {
			break
		}
	}
	if len(scores) == 0 {
		return nil, false
	}
	slices.Sort(scores)
	median := (scores[len(scores)/2] + scores[(len(scores)-1)/2]) / 2
	return &median, partial
}
