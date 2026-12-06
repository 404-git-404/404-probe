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
	Zero       float64  `json:"zero"`
	Full       float64  `json:"full"`
	Unit       string   `json:"unit"`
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
	Capped           bool     `json:"capped"`
	UncappedScore    *float64 `json:"uncapped_score"`
	Performance      *float64 `json:"performance"`
	Headroom         *float64 `json:"headroom"`
	PerformanceState string   `json:"performance_state"`
	Partial          bool     `json:"partial"`
}

func floatValue(v float64) *float64 { return &v }

func benchmarkMetrics(result protocol.BenchmarkResult, ramTotal uint64) (map[string]benchmarkMetric, *performanceSubscores, *float64, bool) {
	if result.Format != protocol.BenchmarkFormat {
		return nil, nil, nil, false
	}
	var out performanceSubscores
	var score float64
	var weight int
	inputs := []struct {
		name, unit            string
		input                 *float64
		output                **float64
		weight                int
		zero, full, reference float64
	}{
		{"cpu_single", "workloads/s", result.CPUSingle, &out.CPUSingle, 15, 300, 4000, protocol.BenchmarkReferenceCPUSingle},
		{"cpu_multi", "workloads/s", result.CPUMulti, &out.CPUMulti, 25, 300, 16000, protocol.BenchmarkReferenceCPUMulti},
		{"mem_size", "bytes", floatValue(float64(ramTotal)), &out.MemSize, 25, 256 << 20, 8 << 30, 0},
		{"mem_speed", "GB/s", result.MemGBPS, &out.MemSpeed, 5, 1, 20, protocol.BenchmarkReferenceMemoryGBPS},
		{"disk_rand_read", "ms", benchmarkMillis(result.DiskRandReadP90US), &out.DiskRandRead, 12, 20, 0.1, protocol.BenchmarkReferenceRandReadP90US / 1000.0},
		{"disk_rand_write", "ms", benchmarkMillis(result.DiskRandWriteP90US), &out.DiskRandWrite, 12, 50, 0.2, protocol.BenchmarkReferenceRandWriteP90US / 1000.0},
		{"disk_seq_read", "MB/s", result.DiskSeqReadMBPS, &out.DiskSeqRead, 3, 20, 2000, protocol.BenchmarkReferenceSeqReadMBPS},
		{"disk_seq_write", "MB/s", result.DiskSeqWriteMBPS, &out.DiskSeqWrite, 3, 10, 1500, protocol.BenchmarkReferenceSeqWriteMBPS},
	}
	metrics := make(map[string]benchmarkMetric, len(inputs))
	measured := false
	for _, part := range inputs {
		m := benchmarkMetric{Unit: part.unit, Zero: part.zero, Full: part.full}
		if part.reference > 0 {
			m.Reference = floatValue(part.reference)
		}
		if part.input != nil && *part.input > 0 {
			m.Value = part.input
			x := *part.input
			var fraction float64
			switch {
			case part.zero > part.full:
				fraction = clampScoreFraction(math.Log(part.zero/x) / math.Log(part.zero/part.full))
				m.TopPercent = floatValue(min(math.MaxFloat64, 100*part.reference/x))
			case part.name == "mem_size":
				fraction = clampScoreFraction(math.Log2(x/part.zero) / math.Log2(part.full/part.zero))
			default:
				fraction = math.Sqrt(clampScoreFraction((x - part.zero) / (part.full - part.zero)))
				m.TopPercent = floatValue(min(math.MaxFloat64, 100*(x/part.reference)))
			}
			m.Score = floatValue(100 * fraction)
			*part.output = m.Score
			score += float64(part.weight) * *m.Score
			weight += part.weight
			measured = measured || part.name != "mem_size"
		}
		metrics[part.name] = m
	}
	if !measured {
		return metrics, &out, nil, true
	}
	return metrics, &out, floatValue(score / float64(weight)), weight != 100
}

func clampScoreFraction(x float64) float64 { return max(0, min(1, x)) }

func benchmarkMillis(us *float64) *float64 {
	if us == nil {
		return nil
	}
	return floatValue(*us / 1000)
}

func capPerformance(score *float64, ramTotal uint64) (*float64, bool) {
	if score != nil && ramTotal > 0 && ramTotal < 512<<20 && *score > 50 {
		return floatValue(50), true
	}
	return score, false
}

func singleBenchmarkScore(result protocol.BenchmarkResult, ramTotal uint64) (*float64, *performanceSubscores, bool) {
	_, subscores, raw, partial := benchmarkMetrics(result, ramTotal)
	score, _ := capPerformance(raw, ramTotal)
	return score, subscores, partial
}

func benchmarkPerformance(history []protocol.BenchmarkResult, ramTotal uint64, now time.Time) (*float64, bool) {
	raw, partial := benchmarkPerformanceUncapped(history, ramTotal, now)
	score, _ := capPerformance(raw, ramTotal)
	return score, partial
}

// Take the median of up to three current-format measurements in the scoring window.
func benchmarkPerformanceUncapped(history []protocol.BenchmarkResult, ramTotal uint64, now time.Time) (*float64, bool) {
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
