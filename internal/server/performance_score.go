package server

import (
	"math"
	"slices"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

// Five idle WSL2 Debian measurements on the i5-14600K, rounded to two significant figures.
const (
	cpuSingleFull     = 11_000
	cpuSingleZero     = cpuSingleFull / 10
	cpuMultiFull      = cpuSingleFull * 8
	cpuMultiZero      = cpuSingleZero
	memSpeedFull      = 9.5
	memSpeedZero      = memSpeedFull / 10
	memSizeFull       = 16 << 30
	memSizeZero       = 512 << 20
	diskRandReadFull  = 100
	diskRandReadZero  = 10_000
	diskRandWriteFull = 200
	diskRandWriteZero = 30_000
	diskSeqReadFull   = 1500
	diskSeqReadZero   = 20
	diskSeqWriteFull  = 1000
	diskSeqWriteZero  = 10
)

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

func logarithmicScore(value, zero, full float64) float64 {
	if value <= 0 {
		return 0
	}
	return 100 * max(0, min(1, math.Log(value/zero)/math.Log(full/zero)))
}

func singleBenchmarkScore(result protocol.BenchmarkResult, ramTotal uint64) (*float64, *performanceSubscores, bool) {
	var out performanceSubscores
	var score float64
	var weight int
	for _, part := range []struct {
		input      *float64
		output     **float64
		weight     int
		zero, full float64
	}{
		{result.CPUSingle, &out.CPUSingle, 25, cpuSingleZero, cpuSingleFull},
		{result.CPUMulti, &out.CPUMulti, 25, cpuMultiZero, cpuMultiFull},
		{result.MemGBPS, &out.MemSpeed, 10, memSpeedZero, memSpeedFull},
		{result.DiskRandReadUS, &out.DiskRandRead, 12, diskRandReadZero, diskRandReadFull},
		{result.DiskRandWriteUS, &out.DiskRandWrite, 12, diskRandWriteZero, diskRandWriteFull},
		{result.DiskSeqReadMBPS, &out.DiskSeqRead, 3, diskSeqReadZero, diskSeqReadFull},
		{result.DiskSeqWriteMBPS, &out.DiskSeqWrite, 3, diskSeqWriteZero, diskSeqWriteFull},
	} {
		if part.input != nil && *part.input > 0 {
			value := logarithmicScore(*part.input, part.zero, part.full)
			*part.output = &value
			score += float64(part.weight) * value
			weight += part.weight
		}
	}
	if weight == 0 {
		return nil, &out, true
	}
	if ramTotal > 0 {
		value := logarithmicScore(float64(ramTotal), memSizeZero, memSizeFull)
		out.MemSize = &value
		score += 10 * value
		weight += 10
	}
	score /= float64(weight)
	return &score, &out, weight != 100
}

// History is newest first. Evaluate up to three eligible measurements before
// taking the median of the scores that could be calculated.
func benchmarkPerformance(history []protocol.BenchmarkResult, ramTotal uint64, now time.Time) (*float64, bool) {
	cutoff := now.Add(-storage.BenchmarkScoreWindow).UnixMilli()
	scores := make([]float64, 0, 3)
	partial := false
	considered := 0
	for _, result := range history {
		if result.MeasuredAt < cutoff || result.MeasuredAt > now.UnixMilli() {
			continue
		}
		considered++
		score, _, missing := singleBenchmarkScore(result, ramTotal)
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
