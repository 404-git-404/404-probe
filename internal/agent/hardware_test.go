package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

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
