package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestBenchmarkStartupRemovesTemporaryFilesAndKeepsState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "benchmark.json")
	state := benchmarkReports{path: path, state: benchmarkState{LastRun: time.Now().Round(0)}}
	if err := state.save(); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".benchmark-stale", ".benchmark-state-stale", "other"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, ".benchmark-directory"), 0700); err != nil {
		t.Fatal(err)
	}
	runner := Runner{config: Config{StatePath: filepath.Join(dir, "agent.epoch")}}
	runner.openBenchmarkState()
	if !runner.benchmark.state.LastRun.Equal(state.state.LastRun) {
		t.Fatalf("loaded state = %+v", runner.benchmark.state)
	}
	for _, name := range []string{".benchmark-stale", ".benchmark-state-stale"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale file %q: %v", name, err)
		}
	}
	for _, name := range []string{"benchmark.json", ".benchmark-directory", "other"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("kept path %q: %v", name, err)
		}
	}
}

func TestLegacyBenchmarkStateSchedulesFromStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benchmark.json")
	now := time.Now()
	old := benchmarkReports{path: path, state: benchmarkState{
		Format: 3, LastRun: now.Add(-time.Minute), LastManual: now, ManualNonce: "old-manual",
		ScheduledFor: now.Add(benchmarkCadence), RetryAt: now.Add(benchmarkCadence),
		Pending: &protocol.BenchmarkResult{Format: 3, RunID: "old-run", Trigger: "manual", MeasuredAt: now.UnixMilli(), DurationMS: 41_000},
	}}
	if err := old.save(); err != nil {
		t.Fatal(err)
	}
	var reports benchmarkReports
	if err := reports.open(path); err != nil {
		t.Fatal(err)
	}
	state := reports.state
	if state.Format != 3 || state.Pending == nil || !state.LastRun.Equal(old.state.LastRun) ||
		!state.LastManual.Equal(now) || state.ManualNonce != "old-manual" || !state.RetryAt.IsZero() {
		t.Fatalf("legacy result and manual cooldown were not preserved: %+v", state)
	}
	if state.ScheduledFor.Before(now.Add(benchmarkDelayMin)) || state.ScheduledFor.After(time.Now().Add(benchmarkDelayMin+benchmarkDelayRange)) {
		t.Fatalf("upgrade schedule = %v", state.ScheduledFor)
	}
	var beforeFirstResult benchmarkReports
	if err := beforeFirstResult.open(path); err != nil {
		t.Fatal(err)
	}
	if !beforeFirstResult.state.ScheduledFor.Equal(state.ScheduledFor) || beforeFirstResult.state.Format != 3 {
		t.Fatal("restart while awaiting the first Format 4 result changed its schedule")
	}
	state.ScheduledFor = now.Add(benchmarkDelayMin)
	if run, _, _ := state.scheduled(state.ScheduledFor, true, benchmarkJitter); run {
		t.Fatal("upgrade ran during the last manual run's cooldown")
	}
	if run, _, changed := state.scheduled(now.Add(time.Hour), false, benchmarkJitter); run || !changed {
		t.Fatal("upgrade ignored idle gating after cooldown")
	}

	runner := Runner{benchmark: reports}
	runner.benchmark.result = make(chan protocol.BenchmarkResult, 1)
	runner.benchmark.result <- protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, RunID: "new-run", Trigger: "schedule", MeasuredAt: now.UnixMilli()}
	runner.collectFinishedBenchmark()
	var restarted benchmarkReports
	if err := restarted.open(path); err != nil {
		t.Fatal(err)
	}
	if restarted.state.Format != protocol.BenchmarkFormat || restarted.state.Pending.RunID != "new-run" ||
		!restarted.state.ScheduledFor.Equal(runner.benchmark.state.ScheduledFor) ||
		restarted.state.ScheduledFor.Before(now.Add(benchmarkCadence)) {
		t.Fatalf("new result did not prevent rescheduling on restart: %+v", restarted.state)
	}
}

func TestBenchmarkProcessDeadlineKillsAndReapsChild(t *testing.T) {
	const readyEnv = "PROBE_404_TEST_BENCHMARK_CHILD_READY"
	if path := os.Getenv(readyEnv); path != "" {
		if err := os.WriteFile(path, []byte("started"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	}
	path := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBenchmarkProcessDeadlineKillsAndReapsChild$")
	cmd.Env = append(os.Environ(), readyEnv+"="+path)
	select {
	case result := <-startBenchmarkCommand(cmd):
		var exit *exec.ExitError
		if _, err := os.Stat(path); err != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.As(result.err, &exit) || cmd.ProcessState == nil || cmd.ProcessState.Success() {
			t.Fatalf("ready=%v context=%v child=%v wait=%v output=%q", err, ctx.Err(), cmd.ProcessState, result.err, result.output)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("benchmark child was not reaped after the deadline")
	}
}

func TestBenchmarkManualLoadUsesCurrentLoadBeforeIdleWindow(t *testing.T) {
	now := time.Now()
	reports := benchmarkReports{cores: 2, samples: []cpuObservation{{now.Add(-time.Second), 99}, {now, 99}}}
	if reports.idle(now, 1.39) || reports.highLoad(1.39) || !reports.highLoad(1.4) {
		t.Fatal("manual high-load flag must use the current load boundary even before five minutes of samples")
	}
}

func TestHardwareDigestResendsFullDocumentOnChangeOrRequest(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	tracked := hardwareReports{}
	info := protocol.HardwareInfo{CPUModel: "QEMU Virtual CPU", CPUCores: 2}
	read := func() protocol.HardwareInfo { return info }
	if got := tracked.prepare(now, read); got != nil {
		t.Fatalf("legacy server received hardware: %+v", got)
	}
	response := protocol.ReportResponse{Capabilities: protocol.ReportCapabilities{HardwareReport: true}}
	tracked.accepted(nil, response, now)
	first := tracked.prepare(now, read)
	if first == nil || first.Payload == nil {
		t.Fatalf("startup hardware: %+v", first)
	}
	tracked.accepted(first, response, now)
	if tracked.prepare(now.Add(hardwareInterval-time.Millisecond), read) != nil {
		t.Fatal("sent hardware before six-hour check")
	}
	now = now.Add(hardwareInterval)
	digestOnly := tracked.prepare(now, read)
	if digestOnly == nil || digestOnly.Payload != nil || digestOnly.Digest != first.Digest {
		t.Fatalf("unchanged hardware: %+v", digestOnly)
	}
	response.HardwareRequested = true
	tracked.accepted(digestOnly, response, now)
	resend := tracked.prepare(now, read)
	if resend == nil || resend.Payload == nil || resend.Digest != first.Digest {
		t.Fatalf("requested hardware: %+v", resend)
	}
	response.HardwareRequested = false
	tracked.accepted(resend, response, now)
	info.CPUCores++
	changed := tracked.prepare(now.Add(hardwareInterval), read)
	if changed == nil || changed.Payload == nil || changed.Digest == first.Digest {
		t.Fatalf("changed hardware: %+v", changed)
	}
}

func TestHardwareReportsDiskChangeBeforeFullCadence(t *testing.T) {
	runner := Runner{reportV180: true, reportIO: &reportIO{}, hardware: hardwareReports{supported: true}}
	response := protocol.ReportResponse{Capabilities: protocol.ReportCapabilities{AgentV180: true, HardwareReport: true}}
	current := &hardwareSample{info: protocol.HardwareInfo{Details: &protocol.HardwareDetails{Arch: "amd64"}},
		diskDigest: sha256.Sum256([]byte("initial"))}
	runner.reportIO.hardware.Store(current)
	var first protocol.Report
	runner.prepareHardware(&first, 2)
	if first.Hardware == nil {
		t.Fatal("startup did not send hardware")
	}
	runner.hardware.accepted(first.Hardware, response, time.Now())
	next := &hardwareSample{info: protocol.HardwareInfo{Details: &protocol.HardwareDetails{Arch: "amd64",
		PhysicalDisks: []protocol.PhysicalDisk{{Device: "vdb", Unused: true, Empty: true}}}},
		diskDigest: sha256.Sum256([]byte("changed"))}
	runner.reportIO.hardware.Store(next)
	var update protocol.Report
	runner.prepareHardware(&update, 2)
	if update.Hardware == nil || update.Hardware.Payload == nil ||
		update.Hardware.Payload.Details.PhysicalDisks[0].Device != "vdb" {
		t.Fatalf("disk change was not reported: %+v", update.Hardware)
	}
}

func TestBenchmarkScheduleIdleRetryAndRestart(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	for range 100 {
		if delay := benchmarkJitter(); delay < 5*time.Minute || delay > time.Hour {
			t.Fatalf("startup delay = %v", delay)
		}
	}
	jitter := func() time.Duration { return 10 * time.Minute }
	var initial benchmarkState
	if run, _, changed := initial.scheduled(now, true, jitter); run || !changed || initial.ScheduledFor.Sub(now) != jitter() {
		t.Fatalf("initial schedule = %+v", initial)
	}
	reports := benchmarkReports{cores: 2}
	reports.observeCPU(initial.ScheduledFor.Add(-5*time.Minute), 30)
	reports.observeCPU(initial.ScheduledFor, 49)
	if !reports.idle(initial.ScheduledFor, 1.39) || reports.idle(initial.ScheduledFor, 1.4) {
		t.Fatal("idle load boundary incorrect")
	}
	reports.samples[1].percent = 50
	if reports.idle(initial.ScheduledFor, 0) {
		t.Fatal("50% CPU should delay the run")
	}
	if run, _, changed := initial.scheduled(initial.ScheduledFor, false, jitter); run || !changed || initial.RetryAt.Sub(initial.ScheduledFor) != 30*time.Minute {
		t.Fatalf("busy schedule = %+v", initial)
	}
	if run, high, _ := initial.scheduled(initial.ScheduledFor.Add(48*time.Hour), false, jitter); !run || !high {
		t.Fatal("a 48-hour deferral should run with high_load")
	}
	path := filepath.Join(t.TempDir(), "benchmark.json")
	reports.open(path)
	reports.state.Format = protocol.BenchmarkFormat
	reports.state.LastRun = now
	if err := reports.save(); err != nil {
		t.Fatal(err)
	}
	var restarted benchmarkReports
	restarted.open(path)
	if run, _, _ := restarted.state.scheduled(now.Add(time.Minute), true, jitter); run || !restarted.state.ScheduledFor.Equal(now.Add(benchmarkCadence+jitter())) {
		t.Fatalf("restart scheduled an immediate benchmark: %+v", restarted.state)
	}
}

func TestBenchmarkManualCooldownAndResultAcknowledgement(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	request := &protocol.BenchmarkRequest{Nonce: "00112233445566778899aabbccddeeff"}
	other := &protocol.BenchmarkRequest{Nonce: "33112233445566778899aabbccddeeff"}
	path := filepath.Join(t.TempDir(), "agent.epoch")
	runner := Runner{config: Config{StatePath: path}, hardware: hardwareReports{supported: true}}
	runner.benchmark.open(filepath.Join(filepath.Dir(path), "benchmark.json"))
	state := &runner.benchmark.state
	if !state.acceptManual(now, request) {
		t.Fatal("first request refused")
	}
	state.LastManual, state.ManualNonce = now, request.Nonce
	if state.acceptManual(now.Add(time.Hour-time.Millisecond), other) || state.acceptManual(now.Add(time.Hour), request) || !state.acceptManual(now.Add(time.Hour), other) {
		t.Fatal("manual cooldown or nonce deduplication failed")
	}
	state.Pending = &protocol.BenchmarkResult{RunID: request.Nonce, Trigger: "manual", MeasuredAt: now.UnixMilli()}
	var report protocol.Report
	runner.prepareHardware(&report, 2)
	if report.Benchmark != state.Pending {
		t.Fatal("unacknowledged result was omitted")
	}
	response := protocol.ReportResponse{Capabilities: protocol.ReportCapabilities{HardwareReport: true}, BenchmarkAck: other.Nonce}
	runner.observeBenchmark(context.Background(), report, response, now)
	if state.Pending == nil {
		t.Fatal("an unrelated acknowledgement cleared the result")
	}
	response.BenchmarkAck = request.Nonce
	runner.observeBenchmark(context.Background(), report, response, now)
	report = protocol.Report{}
	runner.prepareHardware(&report, 2)
	if report.Benchmark != nil || state.Pending != nil {
		t.Fatal("acknowledged result was reported again")
	}
}
