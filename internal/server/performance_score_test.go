package server

import (
	"math"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestPerformancePointsMeasuredMachines(t *testing.T) {
	now := time.Now()
	// Benchmark measurements from the CX1 review. The capacities are the
	// nominal GiB values used by the release plan for these estimates.
	for _, tc := range []struct {
		name                                                          string
		gib                                                           uint64
		single, multi, memory, randRead, randWrite, seqRead, seqWrite float64
		want                                                          int64
	}{
		{"9950X", 4, 5762.1, 10890.6, 20.51, 128.7, 34.4, 1490.2, 438.3, 1000},
		{"9700X", 2, 6486.3, 6567.7, 24.30, 83.8, 113.0, 4161.6, 3391.1, 858},
		{"Server", 2, 1336.0, 3800.7, 19.05, 200.3, 189.5, 1340.2, 1125.1, 569},
		{"2274G", 1, 2792.6, 2830.1, 13.83, 86.0, 85.9, 385.0, 417.2, 396},
		{"8260", 2, 2023.4, 3863.6, 1.66, 59.3, 19.7, 165.8, 73.2, 301},
		{"8168", 2, 770.5, 1459.0, 1.52, 12.8, 6.4, 96.5, 57.7, 158},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := protocol.BenchmarkResult{
				Format: protocol.BenchmarkFormat, MeasuredAt: now.UnixMilli(),
				CPUSingle: &tc.single, CPUMulti: &tc.multi, MemGBPS: &tc.memory,
				DiskRandReadMBPS: &tc.randRead, DiskRandWriteMBPS: &tc.randWrite,
				DiskSeqReadMBPS: &tc.seqRead, DiskSeqWriteMBPS: &tc.seqWrite,
			}
			input := storage.AgentBenchmarks{Enabled: true, History: []protocol.BenchmarkResult{run}}
			_, _, _, points, _ := scoreBenchmarks(input, tc.gib<<30, now)
			if points == nil || math.Abs(float64(*points-tc.want)) > 2 {
				t.Fatalf("points = %v, want %d ±2", points, tc.want)
			}
			t.Logf("points = %d", *points)
			if tc.want == 1000 && *points != 1000 {
				t.Fatalf("baseline points = %d, want exactly 1000", *points)
			}
		})
	}
}

func TestPerformancePointsDoubleAndStability(t *testing.T) {
	now := time.Now()
	run := protocol.BenchmarkResult{
		Format: protocol.BenchmarkFormat, MeasuredAt: now.UnixMilli(),
		CPUSingle: floatValue(5762.1 * 2), CPUMulti: floatValue(10890.6 * 2), MemGBPS: floatValue(20.51 * 2),
		DiskRandReadMBPS: floatValue(128.7 * 2), DiskRandWriteMBPS: floatValue(34.4 * 2),
		DiskSeqReadMBPS: floatValue(1490.2 * 2), DiskSeqWriteMBPS: floatValue(438.3 * 2),
	}
	for _, tc := range []struct {
		name   string
		steal  *float64
		factor float64
		points int64
	}{
		{"unavailable", nil, 1, 2000},
		{"zero", floatValue(0), 1, 2000},
		{"20 percent", floatValue(20), .5, 1000},
		{"over 20 percent", floatValue(37), .5, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := storage.AgentBenchmarks{Enabled: true, History: []protocol.BenchmarkResult{run},
				Steal: storage.BenchmarkSteal{Average: tc.steal, Days: 7}}
			metrics, radar, stability, points, _ := scoreBenchmarks(input, 8<<30, now)
			if points == nil || *points != tc.points {
				t.Fatalf("points = %v, want %d", points, tc.points)
			}
			if tc.steal == nil && stability != nil || tc.steal != nil &&
				(stability == nil || stability.Factor != tc.factor || stability.StealPercent != *tc.steal || stability.Days != 7) {
				t.Fatalf("stability = %+v", stability)
			}
			for _, axis := range radar {
				if axis.Ratio == nil || *axis.Ratio != 2 || axis.Points == nil || *axis.Points != 2000 {
					t.Fatalf("doubled axis = %+v", axis)
				}
			}
			if size := metrics["mem_size"]; size.Value == nil || *size.Value != 8<<30 || size.Unit != "bytes" {
				t.Fatalf("memory capacity metric = %+v", size)
			}
		})
	}
}

func TestResourcePerformancePointConversion(t *testing.T) {
	for points, want := range map[int64]float64{0: 0, 10: 0, 100: 0, 1000: 50, 10_000: 100, 100_000: 100} {
		if got := resourcePerformance(points); got != want {
			t.Errorf("resource performance for %d = %v, want %v", points, got, want)
		}
	}
}
