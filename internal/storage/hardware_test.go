package storage

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func TestHardwareMigrationFromSchema50PreservesLatestReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema50.db")
	s, id, _ := testStore(t, path)
	now := time.Now().Truncate(time.Millisecond)
	legacy := validReport(id, 1, "session", "boot", 1, 100, 200)
	if _, accepted, reason, err := s.ProcessReport(t.Context(), id, legacy, now); err != nil || !accepted {
		t.Fatalf("legacy report: %v %q %v", accepted, reason, err)
	}
	rewindHardwareFixture(t, s.db)
	if version, err := s.SchemaVersion(t.Context()); err != nil || version != 50 {
		t.Fatalf("fixture schema = %d, %v", version, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openDatabase(t.Context(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if version, err := s.SchemaVersion(t.Context()); err != nil || version != currentSchemaVersion || minimumUpgradeSchemaVersion != 56 {
		t.Fatalf("schema = %d floor = %d, %v", version, minimumUpgradeSchemaVersion, err)
	}
	state, err := s.GetAgentSnapshot(t.Context(), id, now, time.Minute)
	if err != nil || state.State == nil || state.State.DiskTotal != legacy.DiskTotal || state.State.Disks != nil {
		t.Fatalf("migrated state %+v, %v", state.State, err)
	}
	var benchmark, systemUpdate int
	if err := s.db.QueryRow(`SELECT benchmark_enabled,system_update_allowed FROM agents WHERE id=?`, id).Scan(&benchmark, &systemUpdate); err != nil || benchmark != 1 || systemUpdate != 0 {
		t.Fatalf("new defaults: benchmark %d, systemUpdate %d, error %v", benchmark, systemUpdate, err)
	}
}

func TestReadDeviceScoreBenchmarksBatchesScoringWindowPerAgentAndHonorsSwitch(t *testing.T) {
	s, first, _ := testStore(t, filepath.Join(t.TempDir(), "score-benchmarks.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	second := strings.Repeat("a", 32)
	_, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddAgent(ctx, second, "second", hash, now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second} {
		for i, age := range []time.Duration{61 * 24 * time.Hour, 2 * time.Hour, time.Hour, time.Hour, 0} {
			report := validReport(id, 1, "session", "boot", uint64(i+1), 100, 200)
			report.Benchmark = &protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, RunID: fmt.Sprintf("run-%d", i), Trigger: "schedule", MeasuredAt: now.Add(-age).UnixMilli()}
			if _, accepted, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !accepted {
				t.Fatalf("report: %v %q %v", accepted, reason, err)
			}
		}
	}
	results, err := s.ReadDeviceScoreBenchmarks(ctx, now)
	if err != nil || len(results) != 2 {
		t.Fatalf("benchmark batch = %+v, %v", results, err)
	}
	for _, id := range []string{first, second} {
		entry := results[id]
		if !entry.Enabled || len(entry.History) != 4 || entry.History[0].RunID != "run-4" || entry.History[1].RunID != "run-3" || entry.History[2].RunID != "run-2" || entry.History[3].RunID != "run-1" {
			t.Fatalf("agent batch = %+v", entry)
		}
	}
	if err := s.SetAgentCheckEnabled(ctx, second, BenchmarkCheck, false); err != nil {
		t.Fatal(err)
	}
	results, err = s.ReadDeviceScoreBenchmarks(ctx, now.Add(BenchmarkScoreWindow+time.Millisecond))
	if err != nil || !results[first].Enabled || len(results[first].History) != 0 || results[second].Enabled || len(results[second].History) != 0 {
		t.Fatalf("expired or disabled batch = %+v, %v", results, err)
	}
}

func TestBenchmarkHistoryKeepsEightUniqueLatestMeasurementsPerAgent(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "history.db"))
	defer s.Close()
	now := time.Now().Truncate(time.Millisecond)
	for seq := uint64(1); seq <= 11; seq++ {
		report := validReport(id, 1, "session", "boot", seq, 100, 200)
		index := min(seq, 10)
		result := protocol.BenchmarkResult{RunID: fmt.Sprintf("run-%02d", index), MeasuredAt: now.Add(time.Duration(index) * time.Millisecond).UnixMilli(), Trigger: "schedule"}
		report.Benchmark = &result
		if _, accepted, reason, err := s.ProcessReport(t.Context(), id, report, now.Add(time.Second)); err != nil || !accepted {
			t.Fatalf("report %d: %v %q %v", seq, accepted, reason, err)
		}
	}
	_, benchmarks, err := s.ReadAgentHardware(t.Context(), id, now.Add(time.Second))
	if err != nil || len(benchmarks.History) != 8 || benchmarks.History[0].RunID != "run-10" || benchmarks.History[7].RunID != "run-03" {
		t.Fatalf("benchmark history %+v, error %v", benchmarks.History, err)
	}
}

func TestBenchmarkStealSchema54AndSampleWeightedWindow(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "steal.db")
	s, id, _ := testStore(t, path)
	now := time.Now().Truncate(time.Minute)
	rewindV182Fixture(t, s.db)
	_, err := s.db.Exec(`INSERT INTO minute_metrics(agent_id,bucket,samples,cpu_sum,ram_sum,
		swap_sum,disk_sum,load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,rx_total,tx_total)
		VALUES(?,?,1,30,0,0,0,0,0,0,0,0,0,0)`, id, now.Add(-time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openDatabase(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var oldCPU, oldSteal float64
	var oldSamples int
	if err := s.db.QueryRow(`SELECT cpu_sum,steal_sum,steal_samples FROM minute_metrics`).Scan(&oldCPU, &oldSteal, &oldSamples); err != nil ||
		oldCPU != 30 || oldSteal != 0 || oldSamples != 0 {
		t.Fatalf("old row on migration: cpu=%v steal=%v samples=%d err=%v", oldCPU, oldSteal, oldSamples, err)
	}
	if _, hardware, err := s.ReadAgentHardware(ctx, id, now); err != nil || hardware.Steal.Average != nil || hardware.Steal.Days != 0 {
		t.Fatalf("historical rows counted as steal samples: %+v, %v", hardware.Steal, err)
	}
	zero, twelve, three, outOfWindow := 0.0, 12.0, 3.0, 80.0
	for i, sample := range []struct {
		at    time.Time
		value *float64
	}{
		{now.Add(-DeviceScoreWindow - time.Minute), &outOfWindow},
		{now.Add(-time.Minute), &zero},
		{now.Add(-time.Minute).Add(time.Second), &twelve},
		{now.Add(-time.Minute).Add(2 * time.Second), nil},
		{now, &three},
		{now.Add(time.Minute), &outOfWindow},
	} {
		report := validReport(id, 1, "session", "boot", uint64(i+1), 100, 200)
		report.CollectedAt = sample.at.UnixMilli()
		report.CPUStealPercent = sample.value
		if _, accepted, reason, err := s.ProcessReport(ctx, id, report, sample.at); err != nil || !accepted {
			t.Fatalf("steal report %d: %v %q %v", i, accepted, reason, err)
		}
	}
	check := func(steal BenchmarkSteal, err error) {
		t.Helper()
		if err != nil || steal.Average == nil || *steal.Average != 5 || steal.Days != 0 {
			t.Fatalf("steal=%+v, err=%v, want average 5 across two minutes", steal, err)
		}
	}
	_, hardware, err := s.ReadAgentHardware(ctx, id, now)
	check(hardware.Steal, err)
	inputs, err := s.ReadDeviceScoreInputs(ctx, id, now)
	check(inputs.Steal, err)
}

func TestBenchmarkStealRoundsObservedMinuteCoverage(t *testing.T) {
	for _, tc := range []struct {
		minutes int64
		want    float64
	}{
		{71, 0}, {72, .1}, {1440 + 144, 1.1}, {7 * 1440, 7}, {7*1440 + 1, 7},
	} {
		got := benchmarkSteal(sql.NullFloat64{Float64: 0, Valid: true}, tc.minutes)
		if got.Average == nil || *got.Average != 0 || got.Days != tc.want {
			t.Errorf("%d minutes: %+v, want observed zero and %v days", tc.minutes, got, tc.want)
		}
	}
}
