package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

// A v1.8.1 Agent keeps reporting format 3 results to a v1.8.2 Server. The
// Server must store them, acknowledge them and show "scoring" without scoring.
func TestFormat3AgentResultIsAcceptedAndShownAsScoring(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	now := a.now()
	path := "/api/v1/web/agents/" + id
	seq := uint64(0)
	send := func(edit func(*protocol.Report)) protocol.ReportResponse {
		t.Helper()
		seq++
		report := reportFor(id, seq)
		report.CollectedAt = now.UnixMilli()
		edit(&report)
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(protocol.SystemCheckHeader, "1")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		response := decodeReportResponse(t, w)
		if w.Code != http.StatusOK || !response.Accepted {
			t.Fatalf("report %d: %d %s", seq, w.Code, w.Body.String())
		}
		return response
	}
	info := protocol.HardwareInfo{CPUModel: "QEMU Virtual CPU", CPUCores: 2, Vendor: "QEMU", Product: "Standard PC"}
	send(func(r *protocol.Report) { r.Hardware = &protocol.HardwareReport{Payload: &info, Digest: info.Digest()} })

	single, multi, mem, readUS, writeUS, seqRead, seqWrite := 230.0, 450.0, 1.9, 450.0, 2800.0, 180.0, 45.0
	ack := send(func(r *protocol.Report) {
		r.Benchmark = &protocol.BenchmarkResult{Format: 3, RunID: "old-agent-run", MeasuredAt: now.UnixMilli(), DurationMS: 41_000, Trigger: "schedule",
			CPUSingle: &single, CPUMulti: &multi, MemGBPS: &mem, DiskRandReadUS: &readUS, DiskRandWriteUS: &writeUS,
			DiskSeqReadMBPS: &seqRead, DiskSeqWriteMBPS: &seqWrite, Skipped: []string{}}
	})
	if ack.BenchmarkAck != "old-agent-run" {
		t.Fatalf("format 3 result was not acknowledged: %+v", ack)
	}
	detail := organizationHTTP(t, a, "GET", path, "", true, false)
	view := webAgentDetailView{}
	if detail.Code != http.StatusOK || json.Unmarshal(detail.Body.Bytes(), &view) != nil || view.Hardware == nil {
		t.Fatalf("detail: %d %s", detail.Code, detail.Body.String())
	}
	benchmark := view.Hardware.Benchmark
	if benchmark.State != "scoring" || benchmark.Performance != nil || benchmark.Latest != nil ||
		len(benchmark.History) != 1 || !benchmark.History[0].Legacy || len(benchmark.Radar) != 6 {
		t.Fatalf("format 3 benchmark view: %+v", benchmark)
	}
	for _, axis := range benchmark.Radar {
		if axis.Ratio != nil || axis.Weight != 0 {
			t.Fatalf("legacy result scored: %+v", axis)
		}
	}
	scores, err := a.calculateDeviceScores(t.Context(), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if parts := scores.Items[id].Overall.Parts; len(parts) != 3 || parts[2].PerformanceState == "ok" || parts[2].Performance != nil {
		t.Fatalf("legacy result contributed to the resource score: %+v", parts)
	}
}

// A run that measured nothing (hard timeout) must not leave steal as the only
// scored angle, which would report a perfect performance score for the device.
func TestStealAloneDoesNotScoreAFailedRun(t *testing.T) {
	now := time.Now()
	failed := protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, MeasuredAt: now.UnixMilli(), Skipped: []string{"timeout"}}
	input := storage.AgentBenchmarks{Enabled: true, History: []protocol.BenchmarkResult{failed},
		Steal: storage.BenchmarkSteal{Average: floatValue(0), Days: 3}}
	metrics, radar, stability, score, _ := scoreBenchmarks(input, benchmarkBaselineMemoryBytes, now)
	if score != nil || radar[1].Ratio != nil || radar[1].Weight != 0 || stability == nil || metrics["cpu_steal"].Value == nil || metrics["cpu_steal"].BenchmarkMetricPoints != nil {
		t.Fatalf("steal-only score: metrics=%+v radar=%+v score=%v", metrics["cpu_steal"], radar, score)
	}
	if view := newWebHardware(nil, input, nil, now).Benchmark; view.State != "failed" || view.Performance != nil {
		t.Fatalf("failed run view: %+v", view)
	}
}
