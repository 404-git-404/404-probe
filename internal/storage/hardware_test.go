package storage

import (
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
	if version, err := s.SchemaVersion(t.Context()); err != nil || version != currentSchemaVersion || minimumUpgradeSchemaVersion != 51 {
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

func TestReadDeviceScoreBenchmarksBatchesThreePerAgentAndHonorsSwitch(t *testing.T) {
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
		if !entry.Enabled || len(entry.History) != 3 || entry.History[0].RunID != "run-4" || entry.History[1].RunID != "run-3" || entry.History[2].RunID != "run-2" {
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
