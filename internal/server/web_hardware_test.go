package server

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestBenchmarkWebAuthenticationErrorsAndConcurrentLimit(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	path := webAgentPathPrefix + id
	missing := webAgentPathPrefix + strings.Repeat("f", 32)
	for _, tc := range []struct {
		name, method, route, body string
		authenticated, csrf       bool
		want                      int
	}{
		{"anonymous request", "POST", path + "/benchmark", `{}`, false, false, http.StatusUnauthorized},
		{"anonymous method fallback", "GET", path + "/benchmark", "", false, false, http.StatusUnauthorized},
		{"authenticated method fallback", "GET", path + "/benchmark", "", true, false, http.StatusMethodNotAllowed},
		{"missing request", "POST", missing + "/benchmark", `{}`, true, true, http.StatusNotFound},
		{"anonymous switch", "PUT", path + "/checks/benchmark", `{"enabled":false}`, false, false, http.StatusUnauthorized},
		{"switch without CSRF", "PUT", path + "/checks/benchmark", `{"enabled":false}`, true, false, http.StatusForbidden},
		{"missing switch", "PUT", missing + "/checks/benchmark", `{"enabled":false}`, true, true, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := organizationHTTP(t, a, tc.method, tc.route, tc.body, tc.authenticated, tc.csrf)
			if w.Code != tc.want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("status=%d cache-control=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
			}
			if tc.want == http.StatusMethodNotAllowed && w.Header().Get("Allow") != http.MethodPost {
				t.Fatalf("Allow = %q", w.Header().Get("Allow"))
			}
		})
	}
	hardware := protocol.HardwareInfo{CPUModel: "fixture", CPUCores: 2}
	report := reportFor(id, 1)
	report.Hardware = &protocol.HardwareReport{Digest: hardware.Digest(), Payload: &hardware}
	if w := postReport(t, a, token, report); w.Code != http.StatusOK {
		t.Fatalf("report: %d %s", w.Code, w.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, path+"/benchmark", nil)
	session := addTestWebSession(t, a, request)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://probe.test")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("X-CSRF-Token", session.csrfToken)
	handler := a.Handler()
	responses := make(chan *httptest.ResponseRecorder, 10)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			<-start
			r := httptest.NewRequest(http.MethodPost, request.URL.String(), strings.NewReader(`{}`))
			r.Host, r.Header = request.Host, request.Header.Clone()
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			responses <- w
		})
	}
	close(start)
	wg.Wait()
	close(responses)
	var accepted, limited int
	for w := range responses {
		switch w.Code {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("unexpected response %d: %s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"next_manual_at":`) {
			t.Fatalf("response lacks next_manual_at: %s", w.Body.String())
		}
	}
	if accepted != 1 || limited != 9 {
		t.Fatalf("concurrent results: %d accepted, %d limited", accepted, limited)
	}
	if changed, err := store.DisableAgent(t.Context(), id, a.now()); err != nil || !changed {
		t.Fatalf("pause: %t %v", changed, err)
	}
	if w := organizationHTTP(t, a, "POST", path+"/benchmark", `{}`, true, true); w.Code != http.StatusConflict {
		t.Fatalf("paused request: %d %s", w.Code, w.Body.String())
	}
	if changed, err := store.RevokeAgent(t.Context(), id, a.now()); err != nil || !changed {
		t.Fatalf("revoke: %t %v", changed, err)
	}
	if w := organizationHTTP(t, a, "POST", path+"/benchmark", `{}`, true, true); w.Code != http.StatusNotFound {
		t.Fatalf("revoked request: %d %s", w.Code, w.Body.String())
	}
	if w := organizationHTTP(t, a, "PUT", path+"/checks/benchmark", `{"enabled":false}`, true, true); w.Code != http.StatusNotFound {
		t.Fatalf("revoked switch: %d %s", w.Code, w.Body.String())
	}
}

func TestBenchmarkFailedSampleDoesNotMarkCompleteMedianPartial(t *testing.T) {
	now := time.Now()
	value := 1000.0
	complete := protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, MeasuredAt: now.Add(-time.Minute).UnixMilli(), CPUSingle: &value, CPUMulti: &value,
		MemGBPS: &value, DiskRandReadMBPS: &value, DiskRandWriteMBPS: &value, DiskSeqReadMBPS: &value, DiskSeqWriteMBPS: &value}
	older := complete
	older.MeasuredAt--
	failed := protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, MeasuredAt: now.UnixMilli(), Skipped: []string{"timeout"}}
	history := []protocol.BenchmarkResult{failed, complete, older}
	input := storage.AgentBenchmarks{Enabled: true, History: history, Steal: storage.BenchmarkSteal{Average: floatValue(0), Days: 1}}
	view := newWebHardware(nil, input, nil, now)
	if view.Benchmark.State != "ok" || view.Benchmark.Performance == nil || view.Benchmark.Partial {
		t.Fatalf("benchmark=%+v", view.Benchmark)
	}
}

func TestDiskMediaClassificationAndUsageAlert(t *testing.T) {
	for _, tc := range []struct {
		far, sequential float64
		kind            string
	}{
		{9000, 500, "hdd"}, {5300, 5000, "unknown"}, {8000, 6000, "unknown"}, {300, 0, "ssd"},
		{1000, 0, "ssd"}, {1000.001, 1, "unknown"}, {2999, 100, "unknown"},
		{3000, 375, "hdd"}, {3000, 375.001, "unknown"}, {9000, 0, "unknown"},
		{9999, 9000, "unknown"}, {10000, 9000, "hdd"}, {10000, 0, "hdd"},
	} {
		var sequential *float64
		if tc.sequential > 0 {
			sequential = &tc.sequential
		}
		if kind := mediaKind(tc.far, sequential); kind != tc.kind {
			t.Fatalf("far %v us, sequential %v us: %s, want %s", tc.far, tc.sequential, kind, tc.kind)
		}
	}
	state := storage.State{DiskPercent: 52.5, Disks: []protocol.DiskUsage{{Mount: "/", Total: 100, Used: 10}, {Mount: "/data", Total: 100, Used: 95}}}
	if alert := currentDiskUsageAlert(state); alert == nil || alert.Mount == nil || *alert.Mount != "/data" || !strings.Contains(alert.Text, "/data") {
		t.Fatalf("multi-disk alert: %+v", alert)
	}
	state.Disks = state.Disks[1:]
	if alert := currentDiskUsageAlert(state); alert == nil || alert.Mount != nil || strings.Contains(alert.Text, "/data") {
		t.Fatalf("single-disk alert: %+v", alert)
	}
}

func TestBenchmarkScoreFormulas(t *testing.T) {
	for _, tc := range []struct{ value, linear, logarithmic float64 }{
		{200, 100, 100}, {100, 100, 100}, {10, 10, 200.0 / 3},
		{1, 1, 100.0 / 3}, {.1, .1, 0}, {.01, .01, 0},
	} {
		if got := linearBenchmarkScore(tc.value, 100); math.Abs(got-tc.linear) > 1e-9 {
			t.Errorf("linear score for %v = %v, want %v", tc.value, got, tc.linear)
		}
		if got := logarithmicBenchmarkScore(tc.value, 100); math.Abs(got-tc.logarithmic) > 1e-9 {
			t.Errorf("logarithmic score for %v = %v, want %v", tc.value, got, tc.logarithmic)
		}
	}
}

func TestBenchmarkPerMetricMedianEfficiencyAndResourceScore(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	result := func(age time.Duration, format, threads int, single, multi *float64) protocol.BenchmarkResult {
		return protocol.BenchmarkResult{Format: format, MeasuredAt: now.Add(-age).UnixMilli(),
			CPUSingle: single, CPUMulti: multi, CPUThreads: threads}
	}
	history := []protocol.BenchmarkResult{
		result(0, 3, 9, floatValue(900), floatValue(900)),
		result(time.Hour, 4, 2, floatValue(200), nil),
		result(2*time.Hour, 4, 8, nil, floatValue(500)),
		result(3*time.Hour, 4, 8, floatValue(100), floatValue(350)),
		result(4*time.Hour, 4, 8, floatValue(150), nil),
		result(5*time.Hour, 4, 8, floatValue(900), nil),
		result(61*24*time.Hour, 4, 8, nil, floatValue(900)),
	}
	input := storage.AgentBenchmarks{Enabled: true, History: history}
	metrics, radar, score, partial := scoreBenchmarks(input, now)
	single, multi := metrics["cpu_single"], metrics["cpu_multi"]
	if single.Value == nil || *single.Value != 150 || multi.Value == nil || *multi.Value != 425 ||
		multi.Threads == nil || *multi.Threads != 2 || multi.Efficiency == nil || *multi.Efficiency != 425.0/300 {
		t.Fatalf("single=%+v and multi=%+v", single, multi)
	}
	if score == nil || !partial || len(radar) != 6 || radar[0].Weight != 100*20.0/45 || radar[1].Weight != 100*25.0/45 ||
		radar[2].Weight != 0 || radar[2].Score != nil || metrics["cpu_steal"].Status != "unsupported" {
		t.Fatalf("radar=%+v score=%v partial=%t", radar, score, partial)
	}
	want := (20*linearBenchmarkScore(150, protocol.BenchmarkReferenceCPUSingle) +
		25*logarithmicBenchmarkScore(425, protocol.BenchmarkReferenceCPUMulti)) / 45
	if math.Abs(*score-want) > 1e-9 {
		t.Fatalf("score=%v, want %v", *score, want)
	}

	resources := &storage.DeviceResourceAverage{CPU: 50, RAM: 30, Disk: 25}
	for _, disabled := range []bool{false, true} {
		part := scoreOverall(storage.Agent{}, storage.DeviceScoreInputs{Resources: resources, BenchmarkDisabled: disabled}, now).Overall.Parts[2]
		if part.Headroom == nil || part.Score == nil || *part.Score != *part.Headroom || part.Performance != nil || (part.PerformanceState == "disabled") != disabled {
			t.Fatalf("resource fallback %+v %+v", part, part.ResourceScore)
		}
	}
	part := scoreOverall(storage.Agent{}, storage.DeviceScoreInputs{Resources: resources, Benchmarks: history}, now).Overall.Parts[2]
	if part.PerformanceState != "ok" || math.Abs(*part.Score-(0.3*want+0.7*(*part.Headroom))) > 1e-9 {
		t.Fatalf("combined resource score %+v", part)
	}
}

func TestBenchmarkRadarDiskHalvesAndMissingSteal(t *testing.T) {
	now := time.Now()
	result := protocol.BenchmarkResult{Format: 4, MeasuredAt: now.UnixMilli(),
		CPUSingle:         floatValue(protocol.BenchmarkReferenceCPUSingle),
		DiskRandWriteMBPS: floatValue(protocol.BenchmarkReferenceRandWriteMBPS), DiskRandWriteIOPS: floatValue(1200),
		DiskSeqReadMBPS: floatValue(protocol.BenchmarkReferenceSeqReadMBPS / 10.0), Skipped: []string{"disk_rand_read_timeout"}}
	input := storage.AgentBenchmarks{Enabled: true, History: []protocol.BenchmarkResult{result},
		Steal: storage.BenchmarkSteal{Average: floatValue(5), Days: 1.1}}
	metrics, radar, score, _ := scoreBenchmarks(input, now)
	read, write, steal := metrics["disk_rand_read"], metrics["disk_rand_write"], metrics["cpu_steal"]
	if read.Status != "timeout" || read.Value != nil || read.Score == nil || *read.Score != 0 ||
		write.IOPS == nil || *write.IOPS != 1200 || write.Unit != "MB/s" || write.Status != "" {
		t.Fatalf("random read=%+v write=%+v", read, write)
	}
	if steal.Value == nil || *steal.Value != 5 || steal.Score == nil || *steal.Score != 75 ||
		steal.Days == nil || *steal.Days != 1.1 || radar[2].Score != steal.Score ||
		*radar[4].Score != 50 || math.Abs(*radar[5].Score-200.0/3) > 1e-9 || score == nil {
		t.Fatalf("steal=%+v radar=%+v score=%v", steal, radar, score)
	}
	want := (20*100 + 10*75 + 25*50 + 10*(200.0/3)) / 65
	if math.Abs(*score-want) > 1e-9 {
		t.Fatalf("score=%v, want %v", *score, want)
	}

	result.Container = true
	result.DiskRandWriteMBPS, result.DiskRandWriteIOPS = nil, nil
	result.Skipped = []string{"disk_rand_odirect_unsupported"}
	input.History[0] = result
	metrics, radar, _, _ = scoreBenchmarks(input, now)
	for _, key := range []string{"cpu_steal", "disk_rand_read", "disk_rand_write"} {
		if m := metrics[key]; m.Status != "unsupported" || m.Score != nil || m.Value != nil {
			t.Fatalf("%s: %+v", key, m)
		}
	}
	if radar[2].Weight != 0 || radar[4].Weight != 0 {
		t.Fatalf("unsupported angles kept weight: %+v", radar)
	}
}

func TestBenchmarkLegacyHistoryDoesNotScore(t *testing.T) {
	now := time.Now()
	for _, format := range []int{0, 2, 3} {
		history := []protocol.BenchmarkResult{{Format: format, MeasuredAt: now.UnixMilli(), CPUSingle: floatValue(1000)}}
		view := newWebHardware(nil, storage.AgentBenchmarks{Enabled: true, History: history}, nil, now).Benchmark
		if view.State != "scoring" || view.Performance != nil || view.Latest != nil || len(view.History) != 1 || !view.History[0].Legacy ||
			len(view.Metrics) != 8 || len(view.Radar) != 6 {
			t.Fatalf("format %d: %+v", format, view)
		}
	}
}

func TestWebHardwareReportManualRequestAndCompatibility(t *testing.T) {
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
		if len(report.Disks) > 0 {
			report.DiskUsed, report.DiskTotal = 0, 0
			for _, disk := range report.Disks {
				report.DiskUsed += disk.Used
				report.DiskTotal += disk.Total
			}
			report.DiskPercent = 100 * float64(report.DiskUsed) / float64(report.DiskTotal)
		}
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
		if w.Code != http.StatusOK || !response.Accepted || !response.Capabilities.HardwareReport {
			t.Fatalf("report %d: %d %s", seq, w.Code, w.Body.String())
		}
		return response
	}
	send(func(r *protocol.Report) { r.AgentVersion = "v1.6.1" })
	detail := organizationHTTP(t, a, "GET", path, "", true, false)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `"hardware":null`) {
		t.Fatalf("legacy detail: %d %s", detail.Code, detail.Body.String())
	}
	info := protocol.HardwareInfo{CPUModel: "QEMU Virtual CPU", CPUCores: 2, CPUFlags: []string{"aes", "avx2"}, Vendor: "QEMU", Product: "Standard PC"}
	if hint := send(func(r *protocol.Report) { r.Hardware = &protocol.HardwareReport{Digest: info.Digest()} }); !hint.HardwareRequested {
		t.Fatal("Server did not request an unknown hardware digest")
	}
	disks := []protocol.DiskUsage{{Mount: "/", Source: "/dev/vda1", Device: "vda", FS: "ext4", Total: 20 << 30, Used: 7 << 30},
		{Mount: "/data", Source: "/dev/vdb1", Device: "vdb", FS: "xfs", Total: 10 << 30, Used: 9 << 30}}
	seqMedian := 110.0
	future := now.Add(2 * time.Minute).UnixMilli()
	if hint := send(func(r *protocol.Report) {
		r.Hardware = &protocol.HardwareReport{Payload: &info, Digest: info.Digest()}
		r.Disks = disks
		r.SystemChecks = &protocol.SystemChecks{Supported: true, RootStatus: protocol.CheckOK, Virtualization: "kvm",
			DiskMedia: []protocol.DiskMediaProbe{{Device: "vda", MedianUS: 180, SeqMedianUS: &seqMedian, Samples: 64, MeasuredAt: future}}}
	}); hint.HardwareRequested || hint.BenchmarkEnabled == nil || !*hint.BenchmarkEnabled {
		t.Fatalf("full hardware not accepted: %+v", hint)
	}
	if next := organizationHTTP(t, a, "POST", path+"/benchmark", `{}`, true, false); next.Code != http.StatusForbidden {
		t.Fatalf("benchmark CSRF: %d %s", next.Code, next.Body.String())
	}
	request := organizationHTTP(t, a, "POST", path+"/benchmark", `{}`, true, true)
	if request.Code != http.StatusAccepted || !strings.Contains(request.Body.String(), `"next_manual_at":`) {
		t.Fatalf("benchmark request: %d %s", request.Code, request.Body.String())
	}
	repeat := organizationHTTP(t, a, "POST", path+"/benchmark", `{}`, true, true)
	if repeat.Code != http.StatusTooManyRequests || !strings.Contains(repeat.Body.String(), `"next_manual_at":`) {
		t.Fatalf("benchmark rate limit: %d %s", repeat.Code, repeat.Body.String())
	}
	queued := send(func(r *protocol.Report) {
		r.Hardware = &protocol.HardwareReport{Digest: info.Digest()}
		r.Disks = disks
	})
	if queued.BenchmarkRequest == nil || queued.HardwareRequested {
		t.Fatalf("queued request: %+v", queued)
	}
	single, multi, mem, randRead, randWrite, seqRead, seqWrite := 230.0, 450.0, 1.9, 450.0, 280.0, 180.0, 45.0
	runID := queued.BenchmarkRequest.Nonce
	ack := send(func(r *protocol.Report) {
		r.Disks, r.RAMTotal = disks, 2<<30
		r.CPUStealPercent = floatValue(5)
		r.Benchmark = &protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, RunID: runID, MeasuredAt: future, DurationMS: 9700, Trigger: "manual",
			CPUSingle: &single, CPUMulti: &multi, CPUThreads: 2, MemGBPS: &mem, MemThreads: 2,
			DiskRandReadMBPS: &randRead, DiskRandWriteMBPS: &randWrite, DiskRandReadIOPS: floatValue(1000), DiskRandWriteIOPS: floatValue(500),
			DiskTestBytes:   256 << 20,
			DiskSeqReadMBPS: &seqRead, DiskSeqWriteMBPS: &seqWrite, Skipped: []string{}}
	})
	if ack.BenchmarkAck != runID || ack.BenchmarkRequest != nil {
		t.Fatalf("benchmark acknowledgement: %+v", ack)
	}
	detail = organizationHTTP(t, a, "GET", path, "", true, false)
	var view webAgentDetailView
	if detail.Code != http.StatusOK || json.Unmarshal(detail.Body.Bytes(), &view) != nil || view.Hardware == nil || view.Hardware.Benchmark.Performance == nil {
		t.Fatalf("new detail: %d %s", detail.Code, detail.Body.String())
	}
	if len(view.Hardware.Disks) != 2 || view.Hardware.Disks[0].Media == nil || view.Hardware.Disks[0].Media.Kind != "ssd" || view.Hardware.Disks[1].Media != nil || view.State.DiskUsageAlert == nil || !strings.Contains(view.State.DiskUsageAlert.Text, "/data") {
		t.Fatalf("missing disk and media detail: %s", detail.Body.String())
	}
	if latency := view.Hardware.Disks[0].Media.SeqMedianUS; latency == nil || *latency != seqMedian {
		t.Fatalf("sequential median missing from detail: %s", detail.Body.String())
	}
	mediaTime := view.Hardware.Disks[0].Media.MeasuredAt
	if view.SystemChecks == nil || len(view.SystemChecks.DiskMedia) != 1 || view.SystemChecks.DiskMedia[0].MeasuredAt != mediaTime || mediaTime >= future {
		t.Fatalf("disk media timestamp was not clamped consistently: %s", detail.Body.String())
	}
	if view.LastSeen == nil || view.Hardware.Benchmark.Latest.MeasuredAt != *view.LastSeen || view.Hardware.Benchmark.History[0].MeasuredAt != *view.LastSeen || *view.LastSeen >= future {
		t.Fatalf("benchmark timestamp did not match receipt: %s", detail.Body.String())
	}
	scores, err := a.calculateDeviceScores(t.Context(), a.now())
	if err != nil {
		t.Fatal(err)
	}
	scored := view.Hardware.Benchmark
	wantKeys := []string{"cpu_single", "cpu_multi", "cpu_stable", "memory", "disk_random", "disk_seq"}
	if scored.State != "ok" || len(scored.Radar) != len(wantKeys) || len(scored.Metrics) != 8 {
		t.Fatalf("missing radar or metric keys: %+v", scored)
	}
	for i, key := range wantKeys {
		if scored.Radar[i].Key != key {
			t.Fatalf("radar axis %d = %+v, want %q", i, scored.Radar[i], key)
		}
	}
	if steal := scored.Metrics["cpu_steal"]; steal.Value == nil || *steal.Value != 5 {
		t.Fatalf("steal metric: %+v", steal)
	}
	for _, key := range []string{"subscores", "mem_size", "reference", "top_percent", "disk_rand_read_us", "disk_rand_write_us"} {
		if strings.Contains(detail.Body.String(), "\""+key+"\"") {
			t.Errorf("unexpected legacy benchmark key %q", key)
		}
	}
	if parts := scores.Items[id].Overall.Parts; len(parts) != 3 || parts[2].PerformanceState != "ok" ||
		parts[2].Performance == nil || *parts[2].Performance != *scored.Performance {
		t.Fatalf("the freshly received benchmark did not contribute to scores: %+v", parts)
	}
	dashboard := organizationHTTP(t, a, "GET", "/api/v1/web/dashboard", "", true, false)
	var cards dashboardResponse
	if dashboard.Code != http.StatusOK || json.Unmarshal(dashboard.Body.Bytes(), &cards) != nil || len(cards.Items) != 1 || cards.Items[0].DiskCount != 2 || cards.Items[0].Resources.DiskUsageAlert == nil {
		t.Fatalf("dashboard disks: %d %s", dashboard.Code, dashboard.Body.String())
	}
	t.Logf("detail JSON %s", strings.TrimSpace(detail.Body.String()))
	if switched := organizationHTTP(t, a, "PUT", path+"/checks/benchmark", `{"enabled":false}`, true, true); switched.Code != http.StatusOK {
		t.Fatalf("benchmark switch: %d %s", switched.Code, switched.Body.String())
	}
	if off := send(func(r *protocol.Report) {
		r.Disks = disks
		r.SystemChecks = &protocol.SystemChecks{Supported: true, RootStatus: protocol.CheckDisabled}
	}); off.BenchmarkEnabled == nil || *off.BenchmarkEnabled {
		t.Fatalf("benchmark switch not propagated: %+v", off)
	}
	detail = organizationHTTP(t, a, "GET", path, "", true, false)
	view = webAgentDetailView{}
	if detail.Code != http.StatusOK || json.Unmarshal(detail.Body.Bytes(), &view) != nil || view.Hardware == nil || view.Hardware.Disks[0].Media != nil || view.Hardware.Benchmark.State != "unsupported" || view.Hardware.Benchmark.Performance != nil {
		t.Fatalf("disabled root and benchmark detail: %s", detail.Body.String())
	}
}
