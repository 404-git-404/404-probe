package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestQualityQueueRetainedAckedOneHourAndEvictionPriority(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	q := qualityQueue{}
	for i := 0; i < 3; i++ {
		if err := q.append(n2bSample(base.Add(time.Duration(i)*time.Second).UnixMilli()), base); err != nil {
			t.Fatal(err)
		}
	}
	u, err := q.pack("1", "sess")
	if err != nil {
		t.Fatal(err)
	}
	// seq 1 committed -> retained; seq 2 duplicate -> retained; seq 3 invalid -> NOT retained.
	ack := protocol.QualityBatchResponse{Results: []protocol.QualityAck{
		{"0", "1", "committed"},
		{"1", "2", "duplicate"},
		{"2", "3", "invalid"},
	}}
	complete, err := q.acknowledgeAt(u, ack, base.Add(5*time.Second), func(string) {})
	if err != nil || !complete {
		t.Fatalf("ack failed: complete=%v err=%v", complete, err)
	}
	if len(q.rows) != 0 || len(q.retained) != 2 || q.retained[0].seq != "1" || q.retained[1].seq != "2" {
		t.Fatalf("retained mismatch: rows=%d retained=%d", len(q.rows), len(q.retained))
	}
	// Still retained at 59m59s; expired at 1h.
	if snap := q.snapshotRetained(base.Add(time.Hour + 4*time.Second)); len(snap) != 2 {
		t.Fatalf("expected retained before 1h expiry, got %d", len(snap))
	}
	if snap := q.snapshotRetained(base.Add(time.Hour + 5*time.Second)); len(snap) != 0 || q.retainedBytes != 0 {
		t.Fatalf("expected retained expired at 1h, got %d bytes=%d", len(snap), q.retainedBytes)
	}

	// Eviction priority: retained (acked) rows MUST be dropped before unacked rows,
	// and dropping retained rows MUST NOT create queue_drop gaps.
	q = qualityQueue{}
	for i := 0; i < 10; i++ {
		if err := q.append(n2bSample(base.UnixMilli()), base); err != nil {
			t.Fatal(err)
		}
	}
	u, err = q.pack("1", "sess")
	if err != nil {
		t.Fatal(err)
	}
	var acks []protocol.QualityAck
	for i := 0; i < 10; i++ {
		acks = append(acks, protocol.QualityAck{strconv.Itoa(i), strconv.Itoa(i + 1), "committed"})
	}
	if _, err := q.acknowledgeAt(u, protocol.QualityBatchResponse{Results: acks}, base, func(string) {}); err != nil {
		t.Fatal(err)
	}
	// Now fill up to qualityQueueRows (6000) with unacked rows.
	// The 10 retained rows must be evicted first with zero gaps.
	for i := 0; i < qualityQueueRows; i++ {
		if err := q.append(n2bSample(base.Add(time.Second).UnixMilli()), base.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if len(q.retained) != 0 || q.retainedBytes != 0 {
		t.Fatalf("retained not evicted first: len=%d bytes=%d", len(q.retained), q.retainedBytes)
	}
	if len(q.rows) != qualityQueueRows || len(q.gaps) != 0 {
		t.Fatalf("evicting retained should preserve all 6000 unacked rows with zero gaps: rows=%d gaps=%d", len(q.rows), len(q.gaps))
	}
	// One more row MUST evict an unacked row and record a queue_drop gap.
	if err := q.append(n2bSample(base.Add(2*time.Second).UnixMilli()), base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(q.rows) != qualityQueueRows || len(q.gaps) != 1 || q.gaps[0].gap.Reason != "queue_drop" {
		t.Fatalf("unacked overflow did not emit queue_drop gap: rows=%d gaps=%+v", len(q.rows), q.gaps)
	}
}

func TestHABackfillClearOnlyWakesQualityWorkerWithPendingReplay(t *testing.T) {
	r := Runner{quality: newQualityControl()}
	r.clearBackfillPending()
	select {
	case <-r.quality.wake:
		t.Fatal("empty backfill state woke the quality worker")
	default:
	}

	r.triggerQualityBackfill(1)
	<-r.quality.wake
	r.clearBackfillPending()
	select {
	case <-r.quality.wake:
	default:
		t.Fatal("clearing a queued replay did not wake the quality worker")
	}
	r.clearBackfillPending()
	select {
	case <-r.quality.wake:
		t.Fatal("cleared backfill state woke the quality worker again")
	default:
	}
}

func TestHABackfillByteIdenticalAgainstV185Server(t *testing.T) {
	// Byte-level verification: when talking to a v1.8.5 Server (TrafficV185=true, HABackfillV190=false),
	// New Agent sends ZERO backfill/replay requests and no backfill header and produces exact byte-for-byte
	// identical /api/v1/report requests across normal operation, 503 failure + recovery, and 401 recovery.
	capsV185 := protocol.ReportCapabilities{
		TrafficV185: true, OutboundGraph: true, NetworkQuality: true,
		LinuxMetricsReport: true, NetworkCountersReport: true,
	}
	revsV185 := protocol.ReportRevs{Caps: protocol.ReportBlockRev(capsV185)}

	type capturedReq struct {
		method  string
		path    string
		headers http.Header
		body    []byte
	}
	var mu sync.Mutex
	var captured []capturedReq
	var calls int

	fixedTime := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		decoded := raw
		if req.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil, err
			}
			decoded, err = io.ReadAll(gz)
			_ = gz.Close()
			if err != nil {
				return nil, err
			}
		}
		mu.Lock()
		calls++
		callNum := calls
		captured = append(captured, capturedReq{
			method:  req.Method,
			path:    req.URL.Path,
			headers: req.Header.Clone(),
			body:    decoded,
		})
		mu.Unlock()

		if req.URL.Path != "/api/v1/report" {
			t.Errorf("unexpected request to non-v1.8.5 path %s %s", req.Method, req.URL.Path)
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		}
		w := httptest.NewRecorder()
		switch callNum {
		case 1:
			_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: capsV185, Revs: &revsV185})
		case 2:
			// Simulate transient 503 outage.
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.WriteString(`{"error":"unavailable"}`)
		case 3:
			// Recovery after 503 -> still v1.8.5 Server without ha_backfill_v190.
			_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Revs: &revsV185})
		case 4:
			// Simulate 401 auth failure.
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.WriteString(`{"error":{"code":"unauthorized"}}`)
		case 5:
			// Recovery after 401.
			_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: capsV185, Revs: &revsV185})
		}
		return w.Result(), nil
	})}

	r, err := newRunner(Config{
		ServerURL: "http://example.test", AgentID: "agent-v185-compat", Token: "tok-v185",
		Interval: 10 * time.Second, Timeout: 5 * time.Second, AllowInsecureHTTP: true,
		StatePath: filepath.Join(t.TempDir(), "state"),
	}, nil, UnsupportedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	r.client = client
	r.collector = reportCollectorFunc(staticReportCollector)
	step := 0
	r.nowFunc = func() time.Time {
		step++
		return fixedTime.Add(time.Duration(step) * 10 * time.Second)
	}

	var seq uint64
	authCtx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
	defer cancel(nil)

	// 1. Initial report (negotiates traffic_v185 only).
	if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
		t.Fatalf("call 1: ok=%v err=%v", ok, err)
	}
	// 2. 503 failure.
	if ok, err := r.sendReport(authCtx, &seq); err != nil || ok {
		t.Fatalf("call 2: ok=%v err=%v", ok, err)
	}
	// 3. Recovery after 503 (must NOT backfill!).
	if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
		t.Fatalf("call 3: ok=%v err=%v", ok, err)
	}
	// 4. 401 failure -> resets traffic cache.
	if _, err := r.sendReport(authCtx, &seq); !errors.Is(err, ErrAgentAuthInvalid) {
		t.Fatalf("call 4: err=%v want ErrAgentAuthInvalid", err)
	}
	r.markBackfillNeeded()
	r.resetReportTraffic()
	authCtx2, cancel2 := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
	defer cancel2(nil)
	// 5. Recovery after 401 (must NOT backfill!).
	if ok, err := r.sendReport(authCtx2, &seq); err != nil || !ok {
		t.Fatalf("call 5: ok=%v err=%v", ok, err)
	}
	r.waitMetricsBackfill()

	if len(captured) != 5 {
		t.Fatalf("expected exactly 5 HTTP requests (0 backfill), got %d", len(captured))
	}
	// Verify call 1 (initial) and call 5 (post-401 reset) have byte-identical headers and v1.8.5 body structure.
	if !reflect.DeepEqual(captured[0].headers, captured[4].headers) {
		t.Fatalf("post-401 headers differed from initial v1.8.5 headers:\n got: %v\nwant: %v", captured[4].headers, captured[0].headers)
	}
	// Verify call 2 and call 3 (compressed v1.8.5) have exact v1.8.5 packed headers and identical decoded schema.
	if !reflect.DeepEqual(captured[1].headers, captured[2].headers) {
		t.Fatalf("post-503 recovery headers differed from v1.8.5 steady-state headers:\n got: %v\nwant: %v", captured[2].headers, captured[1].headers)
	}
	for i, c := range captured {
		if c.headers.Get(protocol.BackfillHeader) != "" {
			t.Fatalf("req %d asked a v1.8.5 Server for backfill_since", i+1)
		}
		if c.path != "/api/v1/report" {
			t.Fatalf("req %d went to %s", i+1, c.path)
		}
		var strict protocol.Report
		dec := json.NewDecoder(bytes.NewReader(c.body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&strict); err != nil {
			t.Fatalf("req %d body rejected by strict v1.8.5 decoder: %v", i+1, err)
		}
	}
}

func TestHABackfillQualityReplayOnRecoveryAndAuthRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := n2bConfig()
		var mu sync.Mutex
		var uploadedSeqs []string

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == "/api/v1/agent/network-quality" {
				var body io.Reader = req.Body
				if req.Header.Get("Content-Encoding") == "gzip" {
					gz, err := gzip.NewReader(req.Body)
					if err != nil {
						return nil, err
					}
					defer gz.Close()
					body = gz
				}
				var batch protocol.QualityBatch
				if err := json.NewDecoder(body).Decode(&batch); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				var results []protocol.QualityAck
				var gaps []protocol.QualityAck
				mu.Lock()
				for i, s := range batch.Samples {
					uploadedSeqs = append(uploadedSeqs, batch.SessionID+":"+s.Sequence)
					results = append(results, protocol.QualityAck{strconv.Itoa(i), s.Sequence, "committed"})
				}
				for i := range batch.Gaps {
					gaps = append(gaps, protocol.QualityAck{strconv.Itoa(i), "", "committed"})
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(protocol.QualityBatchResponse{Results: results, Gaps: gaps})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		r := f1Runner(t, "tok", &f1Log{})
		r.client = client
		r.haBackfillSupported.Store(true)
		r.quality.random = func() float64 { return 0 }
		r.quality.allowed = true
		r.quality.install(cfg)
		r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
			lat := 10.0
			return qualityProbeResult{outcome: "success", ip: "127.0.0.1", latency: &lat}
		}

		// Start quality worker and wait for at least 1 sample to be probed and committed.
		ctx1, cancel1 := context.WithCancel(t.Context())
		done1 := make(chan struct{})
		go func() { defer close(done1); r.runQualityWorker(ctx1) }()
		time.Sleep(35 * time.Second)
		synctest.Wait()

		mu.Lock()
		initialUploads := append([]string(nil), uploadedSeqs...)
		mu.Unlock()
		if len(initialUploads) == 0 {
			t.Fatal("expected initial quality upload")
		}

		// Trigger backfill while worker is running (5xx recovery case): must replay committed seq!
		r.triggerQualityBackfill(0)
		synctest.Wait()
		mu.Lock()
		afterReplay := append([]string(nil), uploadedSeqs...)
		mu.Unlock()
		if len(afterReplay) <= len(initialUploads) {
			t.Fatalf("expected retained quality sample to be replayed, before=%v after=%v", initialUploads, afterReplay)
		}
		if afterReplay[len(afterReplay)-1] != initialUploads[0] {
			t.Fatalf("replayed identity mismatch: got %q want %q", afterReplay[len(afterReplay)-1], initialUploads[0])
		}

		// Simulate 401 auth loss (ctx1 cancelled without stopQuality), then restart worker + trigger backfill!
		cancel1()
		<-done1

		r.triggerQualityBackfill(0)
		ctx2, cancel2 := context.WithCancel(t.Context())
		done2 := make(chan struct{})
		go func() { defer close(done2); r.runQualityWorker(ctx2) }()
		synctest.Wait()

		mu.Lock()
		afterAuthReplay := append([]string(nil), uploadedSeqs...)
		mu.Unlock()
		if len(afterAuthReplay) <= len(afterReplay) {
			t.Fatalf("expected retained quality sample to survive 401 and replay on recovery: before=%v after=%v", afterReplay, afterAuthReplay)
		}
		cancel2()
		<-done2
	})
}

func TestQualityReplayScopedByLastCollectedAtAndFallbacks(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	buildQueue := func() *qualityQueue {
		q := &qualityQueue{}
		// 120 samples over 60 minutes (1 every 30s), acknowledged immediately at each sample time.
		for i := 1; i <= 120; i++ {
			at := base.Add(time.Duration(i) * 30 * time.Second)
			sample := n2bSample(at.UnixMilli())
			sample.ResolvedIP = "1.1.1.1"
			lat := 12.5
			sample.Outcome = "success"
			sample.LatencyMS = &lat
			sample.DurationMS = 12.5
			if err := q.append(sample, at); err != nil {
				t.Fatal(err)
			}
			u, err := q.pack("1", "sess-scope")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.acknowledgeAt(u, protocol.QualityBatchResponse{
				Results: []protocol.QualityAck{{"0", strconv.Itoa(i), "committed"}},
			}, at, func(string) {}); err != nil {
				t.Fatal(err)
			}
		}
		return q
	}

	// 1. Single 502 recovery with no Server data loss: last_collected_at is 15:59:50, recovery at 16:00:05.
	// Cutoff is 15:57:50 -> only samples acked strictly after 15:57:50 (15:58:00, 15:58:30, 15:59:00, 15:59:30, 16:00:00 = 5 samples)
	// should be replayed instead of all 120 retained samples!
	q := buildQueue()
	recoverAt := base.Add(60*time.Minute + 5*time.Second)
	lastCollected := base.Add(59*time.Minute + 50*time.Second).UnixMilli()
	scoped := q.snapshotRetainedSince(recoverAt, lastCollected)
	full := q.snapshotRetainedSince(recoverAt, 0)
	if len(full) != 120 {
		t.Fatalf("full retained count=%d want 120 (all 120 rows within 1h at +60m05s)", len(full))
	}
	if len(scoped) != 5 || scoped[0].seq != "116" || scoped[len(scoped)-1].seq != "120" {
		t.Fatalf("scoped single-502 replay mismatch: len=%d first=%s last=%s", len(scoped), scoped[0].seq, scoped[len(scoped)-1].seq)
	}
	// Measure raw JSON & gzip wire byte reduction between full 1h replay and cursor-scoped replay.
	measureBatchBytes := func(rows []qualityRow) (rawBytes int, gzipBytes int) {
		var buf bytes.Buffer
		buf.WriteString(`{"version":2,"epoch":"1","session_id":"sess-scope","samples":[`)
		for i, r := range rows {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.Write(r.raw)
		}
		buf.WriteString(`]}`)
		raw := buf.Bytes()
		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		_, _ = gw.Write(raw)
		_ = gw.Close()
		return len(raw), gzBuf.Len()
	}
	fullJSONBytes, fullGzipBytes := measureBatchBytes(full)
	scopedJSONBytes, scopedGzipBytes := measureBatchBytes(scoped)
	t.Logf("single-502 quality replay comparison (1 target, 30s interval, 1h retention): before=%d rows (%d JSON bytes, %d gzip bytes) -> after=%d rows (%d JSON bytes, %d gzip bytes)",
		len(full), fullJSONBytes, fullGzipBytes, len(scoped), scopedJSONBytes, scopedGzipBytes)

	// 2. Standby snapshot 3 minutes behind (last_collected_at = 15:57:00):
	// Cutoff is 15:55:00 -> replays 15:55:30..16:00:00 (10 samples: 4 overlap + 6 missing).
	qSnap := buildQueue()
	snapCollected := base.Add(57 * time.Minute).UnixMilli()
	snapReplay := qSnap.snapshotRetainedSince(recoverAt, snapCollected)
	if len(snapReplay) != 10 || snapReplay[0].seq != "111" || snapReplay[len(snapReplay)-1].seq != "120" {
		t.Fatalf("3m-snapshot replay mismatch: len=%d first=%s last=%s", len(snapReplay), snapReplay[0].seq, snapReplay[len(snapReplay)-1].seq)
	}

	// 3. Missing last_collected_at (0): falls back to full 1-hour replay.
	qMissing := buildQueue()
	missingReplay := qMissing.snapshotRetainedSince(recoverAt, 0)
	if len(missingReplay) != 120 {
		t.Fatalf("missing last_collected_at should replay full 1h (120), got %d", len(missingReplay))
	}

	// 4. System wall clock rolled back:
	// 4a. Wall clock rolled back by 10 minutes right before recovery (now < last_collected_at).
	qRoll1 := buildQueue()
	rolledBackNow := base.Add(50 * time.Minute)
	roll1Replay := qRoll1.snapshotRetainedSince(rolledBackNow, lastCollected)
	if len(roll1Replay) != 120 {
		t.Fatalf("wall clock rollback (now < last_collected_at) should fall back to full retained (120), got %d", len(roll1Replay))
	}

	// 4b. Wall clock rolled back earlier, then later caught up past last_collected_at:
	// wallClock tracker must remember the rollback for the 1-hour retention window.
	qRoll2 := buildQueue()
	qRoll2.expire(base.Add(55 * time.Minute)) // wall went backwards from 16:00 to 15:55!
	caughtUpNow := base.Add(60*time.Minute + 5*time.Second)
	roll2Replay := qRoll2.snapshotRetainedSince(caughtUpNow, lastCollected)
	if len(roll2Replay) != 120 {
		t.Fatalf("wall clock rollback remembered across catch-up should fall back to full retained (120), got %d", len(roll2Replay))
	}

	// 4c. Monotonic-vs-wall drift detection: acked with real monotonic time.Now(),
	// but ackedWall drifted backwards relative to monotonic elapsed time -> falls back to full 1h!
	qMono := qualityQueue{}
	monoStart := time.Now()
	if err := qMono.append(n2bSample(monoStart.UnixMilli()), monoStart); err != nil {
		t.Fatal(err)
	}
	uMono, err := qMono.pack("1", "sess-mono")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qMono.acknowledgeAt(uMono, protocol.QualityBatchResponse{
		Results: []protocol.QualityAck{{"0", "1", "committed"}},
	}, monoStart, func(string) {}); err != nil {
		t.Fatal(err)
	}
	// Simulate wall clock stepping backwards by 5 minutes while monotonic clock advanced 10 minutes
	// (monoElapsed = 10m, wallElapsed = 5m -> monoElapsed - wallElapsed = 5m > 1s!).
	// Note: in Go, monoStart.Add(10*time.Minute) advances BOTH wall and mono by 10m;
	// setting r.ackedWall forward by 5m produces identical (monoElapsed - wallElapsed == +5m).
	qMono.retained[0].ackedWall = monoStart.Add(5 * time.Minute).UnixMilli()
	monoLater := monoStart.Add(10 * time.Minute)
	monoReplay := qMono.snapshotRetainedSince(monoLater, monoStart.Add(9*time.Minute).UnixMilli())
	if len(monoReplay) != 1 {
		t.Fatalf("monotonic-vs-wall rollback drift must fall back to full retained, got %d", len(monoReplay))
	}
}

func TestHABackfillSingle502ScopedQualityReplayAndFallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := n2bConfig()
		caps := protocol.ReportCapabilities{TrafficV185: true, HABackfillV190: true, NetworkQuality: true, LinuxMetricsReport: true, NetworkCountersReport: true}
		revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}

		var mu sync.Mutex
		var replayedSeqs []string
		var recordingReplay atomic.Bool
		var report502 atomic.Bool
		var omitSince atomic.Bool
		var lastReportCollected atomic.Int64

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case "/api/v1/report":
				if report502.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return w.Result(), nil
				}
				var body io.Reader = req.Body
				if req.Header.Get("Content-Encoding") == "gzip" {
					gz, err := gzip.NewReader(req.Body)
					if err != nil {
						return nil, err
					}
					defer gz.Close()
					body = gz
				}
				var rep protocol.Report
				response := protocol.ReportResponse{
					Accepted:       true,
					Capabilities:   caps,
					Revs:           &revs,
					NetworkQuality: &cfg,
				}
				if err := json.NewDecoder(body).Decode(&rep); err == nil && rep.CollectedAt > 0 {
					previous := lastReportCollected.Swap(rep.CollectedAt)
					if req.Header.Get(protocol.BackfillHeader) == "1" && !omitSince.Load() {
						response.BackfillSince = previous
					}
				}
				_ = json.NewEncoder(w).Encode(response)
				return w.Result(), nil
			case protocol.MetricsBackfillPath:
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillResponse{Accepted: true})
				return w.Result(), nil
			case "/api/v1/agent/network-quality/config":
				_ = json.NewEncoder(w).Encode(cfg)
				return w.Result(), nil
			case "/api/v1/agent/network-quality":
				var body io.Reader = req.Body
				if req.Header.Get("Content-Encoding") == "gzip" {
					gz, err := gzip.NewReader(req.Body)
					if err != nil {
						return nil, err
					}
					defer gz.Close()
					body = gz
				}
				var batch protocol.QualityBatch
				if err := json.NewDecoder(body).Decode(&batch); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				var results, gaps []protocol.QualityAck
				mu.Lock()
				for i, s := range batch.Samples {
					if recordingReplay.Load() {
						replayedSeqs = append(replayedSeqs, s.Sequence)
					}
					results = append(results, protocol.QualityAck{strconv.Itoa(i), s.Sequence, "committed"})
				}
				for i := range batch.Gaps {
					gaps = append(gaps, protocol.QualityAck{strconv.Itoa(i), "", "committed"})
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(protocol.QualityBatchResponse{Results: results, Gaps: gaps})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		r := f1Runner(t, "tok-502", &f1Log{})
		r.client = client
		r.collector = reportCollectorFunc(func(ctx context.Context) (protocol.Report, error) {
			rep, err := staticReportCollector(ctx)
			rep.BootID = "boot-502"
			return rep, err
		})
		r.quality.random = func() float64 { return 0 }
		r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
			lat := 10.0
			return qualityProbeResult{outcome: "success", ip: "127.0.0.1", latency: &lat}
		}

		ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel(nil)
		var seq uint64

		// Run quality worker alongside periodic reports for 15 minutes (~36 quality samples committed).
		wCtx, wCancel := context.WithCancel(ctx)
		wDone := make(chan struct{})
		go func() { defer close(wDone); r.runQualityWorker(wCtx) }()

		for i := 0; i < 90; i++ {
			if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
				t.Fatalf("report %d failed: ok=%v err=%v", i, ok, err)
			}
			time.Sleep(10 * time.Second)
		}
		synctest.Wait()

		// Case A: Single 502 then immediate recovery -> must replay ONLY samples in last ~2 minutes!
		report502.Store(true)
		_, _ = r.sendReport(ctx, &seq)
		report502.Store(false)
		time.Sleep(5 * time.Second)
		mu.Lock()
		replayedSeqs = nil
		mu.Unlock()
		recordingReplay.Store(true)
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("502 recovery report failed: ok=%v err=%v", ok, err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		recordingReplay.Store(false)
		mu.Lock()
		scopedCount := len(replayedSeqs)
		scopedList := append([]string(nil), replayedSeqs...)
		mu.Unlock()
		if scopedCount == 0 || scopedCount > 8 {
			t.Fatalf("single-502 scoped replay expected ~4-6 samples (<=8), got %d: %v", scopedCount, scopedList)
		}

		// Case B: the reply omits backfill_since -> must replay ALL retained samples (~36)!
		omitSince.Store(true)
		report502.Store(true)
		_, _ = r.sendReport(ctx, &seq)
		report502.Store(false)
		time.Sleep(5 * time.Second)
		mu.Lock()
		replayedSeqs = nil
		mu.Unlock()
		recordingReplay.Store(true)
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("missing-field recovery report failed: ok=%v err=%v", ok, err)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		recordingReplay.Store(false)
		mu.Lock()
		missingCount := len(replayedSeqs)
		mu.Unlock()
		if missingCount < 25 {
			t.Fatalf("missing backfill_since expected full retained replay (>=25), got %d", missingCount)
		}

		// Case C: a report that asked got no reply -> the Server may have moved past the
		// gap, so the replay reaches back 10 minutes before the last confirmed report.
		omitSince.Store(false)
		report502.Store(true)
		_, _ = r.sendReport(ctx, &seq)
		time.Sleep(5 * time.Second)
		_, _ = r.sendReport(ctx, &seq)
		report502.Store(false)
		time.Sleep(5 * time.Second)
		mu.Lock()
		replayedSeqs = nil
		mu.Unlock()
		recordingReplay.Store(true)
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("lost-reply recovery report failed: ok=%v err=%v", ok, err)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		recordingReplay.Store(false)
		mu.Lock()
		lostCount := len(replayedSeqs)
		mu.Unlock()
		if lostCount < 20 || lostCount >= missingCount {
			t.Fatalf("lost reply expected about 12 minutes (20 <= n < %d), got %d", missingCount, lostCount)
		}

		// Case D: System wall clock rolled back on Runner -> passes qualitySince=0 -> full retained replay!
		// Simulate wall clock rollback observed by Runner (step back 10 minutes).
		nowT := time.Now()
		r.wallClock.observe(nowT)
		r.wallClock.observe(nowT.Add(-10 * time.Minute).Round(0))
		report502.Store(true)
		_, _ = r.sendReport(ctx, &seq)
		report502.Store(false)
		time.Sleep(5 * time.Second)
		mu.Lock()
		replayedSeqs = nil
		mu.Unlock()
		recordingReplay.Store(true)
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("clock-rollback recovery report failed: ok=%v err=%v", ok, err)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		recordingReplay.Store(false)
		mu.Lock()
		rollbackCount := len(replayedSeqs)
		mu.Unlock()
		if rollbackCount < 25 {
			t.Fatalf("wall clock rollback expected full retained replay (>=25), got %d", rollbackCount)
		}

		wCancel()
		<-wDone
		r.waitMetricsBackfill()
	})
}

func TestHABackfillQuality3MinSnapshotMidReplayDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := n2bConfig()
		caps := protocol.ReportCapabilities{TrafficV185: true, HABackfillV190: true, NetworkQuality: true, LinuxMetricsReport: true, NetworkCountersReport: true}
		revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}

		var mu sync.Mutex
		committedSeqs := map[string]int{} // simulates Server receipts dedup
		var replayBatchCalls int
		var firstReplaySeq string
		var failSecondReplay atomic.Bool
		var snapshotCollectedAt atomic.Int64
		var lastCollected atomic.Int64
		var useSnapshot atomic.Bool
		var report502 atomic.Bool
		batch1Done := make(chan struct{}, 2)

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case "/api/v1/report":
				if report502.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return w.Result(), nil
				}
				var body io.Reader = req.Body
				if req.Header.Get("Content-Encoding") == "gzip" {
					gz, err := gzip.NewReader(req.Body)
					if err != nil {
						return nil, err
					}
					defer gz.Close()
					body = gz
				}
				var rep protocol.Report
				response := protocol.ReportResponse{Accepted: true, Capabilities: caps, Revs: &revs, NetworkQuality: &cfg}
				if err := json.NewDecoder(body).Decode(&rep); err == nil && rep.CollectedAt > 0 {
					previous := lastCollected.Swap(rep.CollectedAt)
					if req.Header.Get(protocol.BackfillHeader) == "1" {
						if useSnapshot.Swap(false) {
							previous = snapshotCollectedAt.Load()
						}
						response.BackfillSince = previous
					}
				}
				_ = json.NewEncoder(w).Encode(response)
				return w.Result(), nil
			case protocol.MetricsBackfillPath:
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillResponse{Accepted: true})
				return w.Result(), nil
			case "/api/v1/agent/network-quality/config":
				_ = json.NewEncoder(w).Encode(cfg)
				return w.Result(), nil
			case "/api/v1/agent/network-quality":
				var body io.Reader = req.Body
				if req.Header.Get("Content-Encoding") == "gzip" {
					gz, err := gzip.NewReader(req.Body)
					if err != nil {
						return nil, err
					}
					defer gz.Close()
					body = gz
				}
				var batch protocol.QualityBatch
				if err := json.NewDecoder(body).Decode(&batch); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				isReplayBatch := len(batch.Samples) > 0 && qualitySeqInt(batch.Samples[0].Sequence) <= 200
				mu.Lock()
				var callNum int
				if isReplayBatch {
					replayBatchCalls++
					callNum = replayBatchCalls
					if callNum == 1 {
						firstReplaySeq = batch.Samples[0].Sequence
					}
					if failSecondReplay.Load() && callNum == 2 {
						mu.Unlock()
						w.WriteHeader(http.StatusBadGateway)
						return w.Result(), nil
					}
				}
				results := make([]protocol.QualityAck, 0, len(batch.Samples))
				for i, s := range batch.Samples {
					status := "committed"
					if committedSeqs[s.Sequence] > 0 {
						status = "duplicate"
					} else {
						committedSeqs[s.Sequence] = 1
					}
					results = append(results, protocol.QualityAck{strconv.Itoa(i), s.Sequence, status})
				}
				gaps := make([]protocol.QualityAck, len(batch.Gaps))
				for i := range batch.Gaps {
					gaps[i] = protocol.QualityAck{strconv.Itoa(i), "", "committed"}
				}
				mu.Unlock()
				if isReplayBatch && callNum == 1 {
					select {
					case batch1Done <- struct{}{}:
					default:
					}
				}
				_ = json.NewEncoder(w).Encode(protocol.QualityBatchResponse{Results: results, Gaps: gaps})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		r := f1Runner(t, "tok-qmid", &f1Log{})
		r.client = client
		r.backfillBatchInterval = 2 * time.Second
		r.quality.random = func() float64 { return 0 }
		r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
			lat := 10.0
			return qualityProbeResult{outcome: "success", ip: "127.0.0.1", latency: &lat}
		}

		ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel(nil)
		var seq uint64

		// Initial accepted report to negotiate HA backfill & install quality config.
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("init report failed: ok=%v err=%v", ok, err)
		}

		// Seed 100 retained samples in control.retained spanning 10 minutes (every 6s):
		// - Samples 1..70 (00:06..07:00): already committed on Standby snapshot (snapshot at T=07:00).
		// - Samples 71..100 (07:06..10:00): committed on Primary only (3 minutes missing on Standby!).
		// Cutoff = 07:00 - 2m = 05:00 -> samples 51..100 (50 samples)... Let's make 120 samples spanning 10m (every 5s):
		// - 1..84 (00:05..07:00) on Standby snapshot, 85..120 (07:05..10:00) missing on Standby.
		//Wait: 5:00..10:00 at 5s interval = 60 samples; at 3s interval = 100 samples (> QualityBatchLimit 64 -> 2 batches: 64 + 36)!
		base := time.Now()
		time.Sleep(10 * time.Minute)
		now := time.Now()
		snapAt := base.Add(7 * time.Minute) // 3 minutes before now!
		snapshotCollectedAt.Store(snapAt.UnixMilli())

		seedQueue := qualityQueue{}
		for i := 1; i <= 200; i++ {
			at := base.Add(time.Duration(i) * 3 * time.Second) // 200 * 3s = 10m
			sample := n2bSample(at.UnixMilli())
			lat := 11.0
			sample.Outcome = "success"
			sample.ResolvedIP = "1.1.1.1"
			sample.LatencyMS = &lat
			sample.DurationMS = 11.0
			if err := seedQueue.append(sample, at); err != nil {
				t.Fatal(err)
			}
			u, err := seedQueue.pack("1", r.sessionID, 2)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := seedQueue.acknowledgeAt(u, protocol.QualityBatchResponse{
				Results: []protocol.QualityAck{{"0", strconv.Itoa(i), "committed"}},
			}, at, func(string) {}); err != nil {
				t.Fatal(err)
			}
			if !at.After(snapAt) {
				committedSeqs[strconv.Itoa(i)] = 1 // Standby snapshot already has 1..140 (00:03..07:00).
			}
		}
		// Simulate a retryable acknowledgement (quota/storage_pressure) for
		// sequences 101 and 165 and their successful confirmation after 200.
		var lateRows []qualityRow
		retained := seedQueue.retained[:0]
		for _, row := range seedQueue.retained {
			if row.seq == "101" || row.seq == "165" {
				row.ackedAt = now
				row.ackedWall = now.UnixMilli()
				lateRows = append(lateRows, row)
			} else {
				retained = append(retained, row)
			}
		}
		seedQueue.retained = append(retained, lateRows...)
		// Install retained rows into control before starting worker.
		r.quality.mu.Lock()
		r.quality.retained = append([]qualityRow(nil), seedQueue.retained...)
		r.quality.retainedBytes = seedQueue.retainedBytes
		r.quality.sequence = seedQueue.sequence
		r.quality.mu.Unlock()
		_ = now

		wCtx, wCancel := context.WithCancel(ctx)
		wDone := make(chan struct{})
		go func() { defer close(wDone); r.runQualityWorker(wCtx) }()
		synctest.Wait()

		// Simulate failover to 3-minute-old Standby snapshot:
		// Cutoff = 07:00 - 2m = 05:00 -> samples 101..200 (100 samples: 40 overlap 101..140 + 60 missing 141..200).
		// Splits into Batch 1 (64 samples: 101..164) and Batch 2 (36 samples: 165..200)!
		// Inject 502 on Batch 2!
		useSnapshot.Store(true)
		failSecondReplay.Store(true)
		r.markBackfillNeeded()
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("failover recovery report failed: ok=%v err=%v", ok, err)
		}
		// Wait for Batch 1 (200 OK) + 2s gap + Batch 2 (502).
		<-batch1Done
		time.Sleep(4 * time.Second)
		synctest.Wait()
		mu.Lock()
		first := firstReplaySeq
		mu.Unlock()
		if first != "101" {
			t.Fatalf("first replay sequence = %s, want 101 despite late confirmation", first)
		}

		// Verify Batch 2 failed, pending start point advanced to seq 165, and retry is armed!
		r.quality.mu.Lock()
		pActive := r.quality.replayPendingActive
		pMinSeq := r.quality.replayPendingMinSeq
		pFails := r.quality.replayPendingFailures
		r.quality.mu.Unlock()
		if !pActive || pMinSeq != 165 || pFails != 1 {
			t.Fatalf("after batch2 502: active=%v minSeq=%d fails=%d want true/165/1", pActive, pMinSeq, pFails)
		}

		// Now heal Server and send next normal report (the reply would name T=10:00 by now).
		failSecondReplay.Store(false)
		time.Sleep(5 * time.Second)
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("post-502 normal report failed: ok=%v err=%v", ok, err)
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()

		// Verify ALL 200 samples (including all 60 missing samples 141..200) are committed with zero duplicates!
		mu.Lock()
		for i := 1; i <= 200; i++ {
			if committedSeqs[strconv.Itoa(i)] != 1 {
				t.Fatalf("missing sample seq=%d after resumed quality replay", i)
			}
		}
		mu.Unlock()
		r.quality.mu.Lock()
		pActiveAfter := r.quality.replayPendingActive
		r.quality.mu.Unlock()
		if pActiveAfter {
			t.Fatalf("replayPendingActive should be false after completion")
		}

		wCancel()
		<-wDone
		r.waitMetricsBackfill()
	})
}

func TestHABackfillClearsPendingOn4xxAndLifecycleStates(t *testing.T) {
	seedPending := func(r *Runner) {
		r.backfillMu.Lock()
		r.metricsPendingActive = true
		r.metricsPendingSince = 1700000040000
		r.metricsPendingFailures = 2
		r.backfillMu.Unlock()
		r.quality.mu.Lock()
		r.quality.replayPendingActive = true
		r.quality.replayPendingMinSeq = 42
		r.quality.replayPendingFailures = 2
		r.quality.mu.Unlock()
	}
	assertCleared := func(t *testing.T, r *Runner, label string) {
		t.Helper()
		r.backfillMu.Lock()
		mActive := r.metricsPendingActive
		r.backfillMu.Unlock()
		r.quality.mu.Lock()
		qActive := r.quality.replayPendingActive
		r.quality.mu.Unlock()
		if mActive || qActive {
			t.Fatalf("%s: expected both pending start points cleared, got metrics=%v quality=%v", label, mActive, qActive)
		}
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"disabled", http.StatusLocked, `{"error":{"code":"agent_disabled"}}`},
		{"revoked", http.StatusUnauthorized, `{"error":{"code":"agent_revoked"}}`},
		{"deleted", http.StatusUnauthorized, `{"error":{"code":"agent_deleted"}}`},
		{"reattached", http.StatusUnauthorized, `{"error":{"code":"agent_reattached"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f1Runner(t, "tok-life", &f1Log{})
			r.hadAcceptedReport.Store(true)
			r.haBackfillSupported.Store(true)
			r.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.WriteString(tc.body)
				return w.Result(), nil
			})}
			seedPending(r)
			authCtx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
			defer cancel(nil)
			var seq uint64
			_, _ = r.sendReport(authCtx, &seq)
			assertCleared(t, r, tc.name)
		})
	}

	// Verify non-401 4xx (400 Bad Request) on quality replay clears replayPendingActive!
	synctest.Test(t, func(t *testing.T) {
		cfg := n2bConfig()
		r := f1Runner(t, "tok-q400", &f1Log{})
		r.quality.random = func() float64 { return 0 }
		r.hadAcceptedReport.Store(true)
		r.haBackfillSupported.Store(true)
		r.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == "/api/v1/agent/network-quality" {
				w.WriteHeader(http.StatusBadRequest)
				return w.Result(), nil
			}
			_ = json.NewEncoder(w).Encode(cfg)
			return w.Result(), nil
		})}
		now := time.Now()
		seedQ := qualityQueue{}
		s := n2bSample(now.UnixMilli())
		s.Outcome = "success"
		_ = seedQ.append(s, now)
		u, _ := seedQ.pack("1", r.sessionID, 2)
		_, _ = seedQ.acknowledgeAt(u, protocol.QualityBatchResponse{
			Results: []protocol.QualityAck{{"0", "1", "committed"}},
		}, now, func(string) {})
		r.quality.mu.Lock()
		r.quality.allowed = true
		r.quality.config = &cfg
		r.quality.retained = append([]qualityRow(nil), seedQ.retained...)
		r.quality.retainedBytes = seedQ.retainedBytes
		r.quality.sequence = seedQ.sequence
		r.quality.mu.Unlock()

		wCtx, wCancel := context.WithCancel(t.Context())
		wDone := make(chan struct{})
		go func() { defer close(wDone); r.runQualityWorker(wCtx) }()
		synctest.Wait()

		r.triggerQualityBackfill(0)
		time.Sleep(2 * time.Second)
		synctest.Wait()

		r.quality.mu.Lock()
		qActive := r.quality.replayPendingActive
		r.quality.mu.Unlock()
		if qActive || r.qualityBackfillRetry.Load() {
			t.Fatalf("400 Bad Request on quality replay must clear pending start point and not retry: active=%v retry=%v",
				qActive, r.qualityBackfillRetry.Load())
		}
		wCancel()
		<-wDone
	})
}

func TestMetricsBackfillBufferAggregatesByMinute(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	buffer := &metricsBackfillBuffer{}
	steal := 2.0
	const step = 500 * time.Millisecond
	// 70 minutes of 500ms samples, 500 and 250 bytes each.
	for i := range 70 * 120 {
		at := base.Add(time.Duration(i) * step)
		buffer.record(protocol.Report{BootID: "boot", CollectedAt: at.UnixMilli(), CPUPercent: 10, RAMPercent: 20,
			CPUStealPercent: &steal, RXBytes: uint64(500 * i), TXBytes: uint64(250 * i)}, at)
	}
	if len(buffer.minutes) != metricsBackfillMinutes {
		t.Fatalf("retained minutes=%d", len(buffer.minutes))
	}
	now := base.Add(69*time.Minute + 59*time.Second)
	got := buffer.snapshot(0, now)
	if len(got) != metricsBackfillMinutes-1 || got[0].Bucket != base.Add(5*time.Minute).UnixMilli() ||
		got[len(got)-1].Bucket != base.Add(68*time.Minute).UnixMilli() {
		t.Fatalf("snapshot len=%d first=%d last=%d", len(got), got[0].Bucket, got[len(got)-1].Bucket)
	}
	want := protocol.MetricsBackfillMinute{Bucket: base.Add(5 * time.Minute).UnixMilli(), Samples: 120, CPUSum: 1200, RAMSum: 2400,
		RXRateSum: 120 * 1000, TXRateSum: 120 * 500, RateSamples: 120, StealSum: 240, StealSamples: 120, RXDelta: 120 * 500, TXDelta: 120 * 250}
	if got[0] != want {
		t.Fatalf("minute=%+v want %+v", got[0], want)
	}
	request := protocol.MetricsBackfillRequest{Epoch: 1, SessionID: "s", AgentNow: now.UnixMilli(), Minutes: got}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(request)
	if err != nil || len(wire) > protocol.MaxMetricsBackfillBytes {
		t.Fatalf("one hour is %d bytes: %v", len(wire), err)
	}
	// since keeps the whole minute it falls in.
	since := base.Add(60*time.Minute + 45*time.Second).UnixMilli()
	if got := buffer.snapshot(since, now); len(got) != 9 || got[0].Bucket != base.Add(60*time.Minute).UnixMilli() {
		t.Fatalf("since snapshot=%d first=%d", len(got), got[0].Bucket)
	}
	// Set back 10 minutes: what was recorded after the new time cannot be placed.
	back := base.Add(60 * time.Minute)
	for _, m := range buffer.snapshot(0, back) {
		if m.Bucket >= back.UnixMilli() {
			t.Fatalf("future minute %d in snapshot", m.Bucket)
		}
	}
	if last := buffer.minutes[len(buffer.minutes)-1].Bucket; last > back.UnixMilli()+60000 {
		t.Fatalf("future minute %d retained", last)
	}
}

func TestMetricsBackfillBufferKeepsUnsendableSampleTraffic(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	buffer := &metricsBackfillBuffer{}
	for i, cpu := range []float64{10, math.NaN(), 101, 30} {
		at := base.Add(time.Duration(i) * time.Second)
		buffer.record(protocol.Report{BootID: "boot", CollectedAt: at.UnixMilli(), CPUPercent: cpu, RXBytes: uint64(100 * i)}, at)
	}
	got := buffer.snapshot(0, base.Add(time.Minute))
	if len(got) != 1 || got[0].Samples != 2 || got[0].CPUSum != 40 || got[0].RXDelta != 300 {
		t.Fatalf("minutes=%+v", got)
	}
	buffer.reset()
	if got := buffer.snapshot(0, base.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("after reset=%+v", got)
	}
}

func TestBackfillSinceStartPoint(t *testing.T) {
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	ms := func(before time.Duration) int64 { return now.Add(-before).UnixMilli() }
	for _, tc := range []struct {
		name  string
		reply int64
		lost  bool
		last  int64
		want  int64
	}{
		{"reply only", ms(time.Minute), false, ms(30 * time.Minute), ms(time.Minute)},
		{"reply omitted", 0, false, ms(time.Minute), 0},
		{"reply omitted and lost", 0, true, ms(time.Minute), 0},
		{"lost reply", ms(time.Second), true, ms(5 * time.Minute), ms(15 * time.Minute)},
		{"lost reply, earlier reply", ms(time.Hour), true, ms(5 * time.Minute), ms(time.Hour)},
		{"reply from the future", ms(-time.Minute), false, 0, 0},
	} {
		r := &Runner{}
		if got := r.backfillSince(now, tc.reply, tc.lost, tc.last); got != tc.want {
			t.Errorf("%s: since=%d want %d", tc.name, got, tc.want)
		}
	}
	r := &Runner{}
	r.wallClock.observe(now)
	r.wallClock.observe(now.Add(-10 * time.Minute))
	if got := r.backfillSince(now, ms(time.Minute), false, 0); got != 0 {
		t.Fatalf("after a clock rollback since=%d want the full hour", got)
	}
}

func TestReportMayBeStored(t *testing.T) {
	for err, want := range map[error]bool{
		context.DeadlineExceeded:                             true,
		errors.New("connection reset by peer"):               true,
		reportHTTPStatusError{status: http.StatusBadGateway}: true,
		reportHTTPStatusError{status: http.StatusBadRequest}: false,
		ErrAgentAuthInvalid:                                  false,
		ErrAgentRevoked:                                      false,
		ErrAgentDisabled:                                     false,
	} {
		if got := reportMayBeStored(err); got != want {
			t.Errorf("%v: %v want %v", err, got, want)
		}
	}
}

// --- A Server over real storage -------------------------------------------

type backfillMode int32

const (
	serverReplicated   backfillMode = iota // both databases; the standby is current
	serverUnreplicated                     // old primary only: the standby lags
	serverDown                             // no answer; truth still records the sample
	serverLostReply                        // the standby stores the report, the reply is lost
	serverStandby                          // the standby serves
)

// backfillServer keeps truth, which has every sample as if nothing had ever
// failed, and standby, which is what the Agent ends up talking to.
type backfillServer struct {
	t              *testing.T
	truth, standby *storage.Store
	skew           time.Duration // Agent clock minus Server clock
	clock          atomic.Int64  // Server clock, ms
	mode           atomic.Int32

	mu       sync.Mutex
	requests []protocol.MetricsBackfillRequest
	replies  []protocol.MetricsBackfillResponse
}

const backfillAgentID = "agent-backfill"

func (s *backfillServer) now() time.Time { return time.UnixMilli(s.clock.Load()).UTC() }

func decodeAgentBody(req *http.Request, into any) (int, error) {
	var body io.Reader = req.Body
	if req.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(req.Body)
		if err != nil {
			return 0, err
		}
		defer gz.Close()
		body = gz
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return 0, err
	}
	return len(raw), json.Unmarshal(raw, into)
}

func (s *backfillServer) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	mode := backfillMode(s.mode.Load())
	switch req.URL.Path {
	case "/api/v1/report":
		var report protocol.Report
		if _, err := decodeAgentBody(req, &report); err != nil {
			return nil, err
		}
		store := func(db *storage.Store) storage.State {
			state, accepted, reason, err := db.ProcessReport(context.Background(), backfillAgentID, report, s.now())
			if err != nil || !accepted {
				s.t.Errorf("report %d: accepted=%v reason=%s err=%v", report.Sequence, accepted, reason, err)
			}
			return state
		}
		state := store(s.truth)
		switch mode {
		case serverDown:
			w.WriteHeader(http.StatusServiceUnavailable)
			return w.Result(), nil
		case serverReplicated:
			state = store(s.standby)
		case serverLostReply:
			store(s.standby)
			return nil, errors.New("connection reset by peer")
		case serverStandby:
			state = store(s.standby)
		}
		response := protocol.ReportResponse{Accepted: true, Capabilities: protocol.ReportCapabilities{
			HABackfillV190: true, LinuxMetricsReport: true, NetworkCountersReport: true}}
		if req.Header.Get(protocol.BackfillHeader) == "1" {
			response.BackfillSince = state.PreviousCollectedAt
		}
		_ = json.NewEncoder(w).Encode(response)
	case protocol.MetricsBackfillPath:
		var backfill protocol.MetricsBackfillRequest
		size, err := decodeAgentBody(req, &backfill)
		if err != nil {
			return nil, err
		}
		if size > protocol.MaxMetricsBackfillBytes {
			s.t.Errorf("backfill body is %d bytes", size)
		}
		response, err := s.standby.BackfillMinuteMetrics(req.Context(), backfillAgentID, backfill, s.now())
		if err != nil {
			s.t.Errorf("backfill: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return w.Result(), nil
		}
		s.mu.Lock()
		s.requests = append(s.requests, backfill)
		s.replies = append(s.replies, response)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
	return w.Result(), nil
}

type backfillPhase struct {
	until time.Duration
	mode  backfillMode
}

type backfillRun struct {
	base   time.Time
	server *backfillServer
}

// runBackfillScenario reports every interval through the phases; the last one
// lasts until its end and must be a working standby.
func runBackfillScenario(t *testing.T, interval, skew time.Duration, counters func(elapsed time.Duration, sample int) []protocol.NetworkInterfaceCounter, phases ...backfillPhase) backfillRun {
	t.Helper()
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	server := &backfillServer{t: t, skew: skew}
	for _, db := range []**storage.Store{&server.truth, &server.standby} {
		store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "probe.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		if err := store.AddAgent(t.Context(), backfillAgentID, "node", auth.Hash("tok"), base); err != nil {
			t.Fatal(err)
		}
		*db = store
	}
	r, err := newRunner(Config{ServerURL: "https://server.test", AgentID: backfillAgentID, Token: "tok", Interval: interval,
		Timeout: 5 * time.Second, StatePath: filepath.Join(t.TempDir(), "epoch")},
		slog.New(slog.NewTextHandler(&f1Log{}, nil)), UnsupportedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	r.client = &http.Client{Transport: server}
	r.nowFunc = func() time.Time { return server.now().Add(skew) }
	sample := 0
	var elapsed time.Duration
	r.collector = reportCollectorFunc(func(context.Context) (protocol.Report, error) {
		report := protocol.Report{Hostname: "node", OS: "debian 13", Arch: "amd64", BootID: "boot", Uptime: 100,
			CPUPercent: float64(10 + sample%50), RAMUsed: 400, RAMTotal: 1000, RAMPercent: 40, SwapTotal: 100,
			DiskUsed: 300, DiskTotal: 1000, DiskPercent: 30, Load1: 0.5}
		interfaces := []protocol.NetworkInterfaceCounter{{Name: "eth0", RXBytes: uint64(1000 * sample), TXBytes: uint64(500 * sample)}}
		if counters != nil {
			interfaces = counters(elapsed, sample)
		}
		for _, counter := range interfaces {
			report.RXBytes += counter.RXBytes
			report.TXBytes += counter.TXBytes
		}
		report.NetworkCounters = &protocol.NetworkCounterSet{Version: 1, Interfaces: interfaces}
		return report, nil
	})
	ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
	t.Cleanup(func() { cancel(nil) })
	var sequence uint64
	phase := 0
	for elapsed = interval / 2; elapsed < phases[len(phases)-1].until; elapsed += interval {
		for elapsed >= phases[phase].until {
			phase++
		}
		mode := phases[phase].mode
		// A lost reply happens once.
		if mode == serverLostReply {
			phases[phase].mode = serverStandby
		}
		server.mode.Store(int32(mode))
		server.clock.Store(base.Add(elapsed).UnixMilli())
		sample++
		accepted, err := r.sendReport(ctx, &sequence)
		if err != nil || accepted == (mode == serverDown || mode == serverLostReply) {
			t.Fatalf("report at %s: accepted=%v err=%v", elapsed, accepted, err)
		}
		r.waitMetricsBackfill()
	}
	return backfillRun{base: base, server: server}
}

// assertMatchesTruth compares every minute the standby shows with a run that
// never failed, and the 24h usage of windows starting before and in the gap.
func (run backfillRun) assertMatchesTruth(t *testing.T, offsets ...time.Duration) {
	t.Helper()
	ctx := t.Context()
	want, err := run.server.truth.History(ctx, backfillAgentID, run.base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := run.server.standby.History(ctx, backfillAgentID, run.base)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("minutes=%d want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Timestamp != want[i].Timestamp || got[i].RXTotal != want[i].RXTotal || got[i].TXTotal != want[i].TXTotal ||
			math.Abs(got[i].CPU-want[i].CPU) > 1e-6 || math.Abs(got[i].RAMPercent-want[i].RAMPercent) > 1e-6 {
			t.Fatalf("minute %d: %+v want %+v", i, got[i], want[i])
		}
	}
	for _, offset := range offsets {
		window := run.base.Add(24*time.Hour + offset)
		usage, ok, err := run.server.truth.GetUsage24h(ctx, backfillAgentID, window)
		if err != nil || !ok || usage.RX == 0 {
			t.Fatalf("truth usage from %s: %+v %v %v", offset, usage, ok, err)
		}
		filled, ok, err := run.server.standby.GetUsage24h(ctx, backfillAgentID, window)
		if err != nil || !ok || filled != usage {
			t.Fatalf("usage from %s: %+v %v %v want %+v", offset, filled, ok, err, usage)
		}
	}
}

func (run backfillRun) oneRequest(t *testing.T, inserted int) protocol.MetricsBackfillRequest {
	t.Helper()
	run.server.mu.Lock()
	defer run.server.mu.Unlock()
	if len(run.server.requests) != 1 {
		t.Fatalf("backfill requests=%d want 1", len(run.server.requests))
	}
	if reply := run.server.replies[0]; reply.InsertedBuckets != inserted || reply.RejectedBuckets != 0 {
		t.Fatalf("reply=%+v want %d inserted", reply, inserted)
	}
	return run.server.requests[0]
}

func TestHABackfillFillsAnHourInOneRequest(t *testing.T) {
	run := runBackfillScenario(t, 10*time.Second, 0, nil,
		backfillPhase{2 * time.Minute, serverReplicated},
		backfillPhase{20 * time.Minute, serverUnreplicated},
		backfillPhase{64 * time.Minute, serverDown},
		backfillPhase{66 * time.Minute, serverStandby})
	// The reply's backfill_since reaches further back than the lost-reply margin.
	// Minutes 2..63 are missing; minute 1, where the standby stops, is sent and skipped.
	request := run.oneRequest(t, 62)
	if len(request.Minutes) != 63 {
		t.Fatalf("minutes sent=%d", len(request.Minutes))
	}
	run.assertMatchesTruth(t, 0, 30*time.Minute)
}

func TestHABackfillSubsecondIntervalKeepsMinutesWhole(t *testing.T) {
	run := runBackfillScenario(t, 500*time.Millisecond, 0, nil,
		backfillPhase{time.Minute, serverReplicated},
		backfillPhase{4 * time.Minute, serverDown},
		backfillPhase{5 * time.Minute, serverStandby})
	for _, minute := range run.oneRequest(t, 3).Minutes[1:] {
		if minute.Samples != 120 {
			t.Fatalf("minute %d has %d samples", minute.Bucket, minute.Samples)
		}
	}
	run.assertMatchesTruth(t, 0, 2*time.Minute)
}

func TestHABackfillWithAgentClockOff(t *testing.T) {
	for _, skew := range []time.Duration{5 * time.Minute, -5 * time.Minute} {
		t.Run(skew.String(), func(t *testing.T) {
			run := runBackfillScenario(t, 10*time.Second, skew, nil,
				backfillPhase{2 * time.Minute, serverReplicated},
				backfillPhase{4 * time.Minute, serverUnreplicated},
				backfillPhase{12 * time.Minute, serverDown},
				backfillPhase{14 * time.Minute, serverStandby})
			run.oneRequest(t, 10)
			run.assertMatchesTruth(t, 0, 5*time.Minute)
		})
	}
}

// The standby stored the first report it got but the Agent never heard back, so
// its next backfill_since is already past the gap.
func TestHABackfillFillsTheGapAfterALostReply(t *testing.T) {
	run := runBackfillScenario(t, 10*time.Second, 0, nil,
		backfillPhase{2 * time.Minute, serverReplicated},
		backfillPhase{4 * time.Minute, serverUnreplicated},
		backfillPhase{8 * time.Minute, serverDown},
		backfillPhase{8*time.Minute + 10*time.Second, serverLostReply},
		backfillPhase{10 * time.Minute, serverStandby})
	run.oneRequest(t, 6)
	run.assertMatchesTruth(t, 0, 5*time.Minute)
}

// eth1 appears and disappears, and wg0 restarts its counter, all inside the gap.
// Neither carries traffic the standby's own totals miss.
func TestHABackfillUsageAcrossInterfaceChurn(t *testing.T) {
	run := runBackfillScenario(t, 10*time.Second, 0, func(elapsed time.Duration, sample int) []protocol.NetworkInterfaceCounter {
		interfaces := []protocol.NetworkInterfaceCounter{{Name: "eth0", RXBytes: uint64(1000 * sample), TXBytes: uint64(500 * sample)}}
		if elapsed > 4*time.Minute && elapsed < 6*time.Minute {
			interfaces = append(interfaces, protocol.NetworkInterfaceCounter{Name: "eth1", RXBytes: 5_000_000, TXBytes: 5_000_000})
		}
		wg := uint64(700_000)
		if elapsed > 7*time.Minute {
			wg = 3
		}
		return append(interfaces, protocol.NetworkInterfaceCounter{Name: "wg0", RXBytes: wg, TXBytes: wg})
	},
		backfillPhase{2 * time.Minute, serverReplicated},
		backfillPhase{10 * time.Minute, serverDown},
		backfillPhase{12 * time.Minute, serverStandby})
	run.oneRequest(t, 8)
	run.assertMatchesTruth(t, 0, 3*time.Minute, 5*time.Minute)
}

// --- A broken backfill never touches normal reports -----------------------

// seedRetainedQuality retains rows acknowledged rows, every apart. A positive
// every needs a synctest clock.
func seedRetainedQuality(t *testing.T, r *Runner, rows int, every time.Duration) {
	t.Helper()
	queue := qualityQueue{}
	for i := 1; i <= rows; i++ {
		if i > 1 && every > 0 {
			time.Sleep(every)
		}
		now := time.Now()
		sample := n2bSample(now.UnixMilli())
		sample.Outcome = "success"
		if err := queue.append(sample, now); err != nil {
			t.Fatal(err)
		}
		upload, err := queue.pack("1", r.sessionID, 2)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := queue.acknowledgeAt(upload, protocol.QualityBatchResponse{
			Results: []protocol.QualityAck{{"0", strconv.Itoa(i), "committed"}},
		}, now, func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	r.quality.mu.Lock()
	r.quality.retained = queue.retained
	r.quality.retainedBytes = queue.retainedBytes
	r.quality.sequence = queue.sequence
	r.quality.mu.Unlock()
}

func TestHABackfillFailuresLeaveNormalReportsAlone(t *testing.T) {
	for _, broken := range []string{"401", "500", "hang"} {
		t.Run(broken, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := n2bConfig()
				caps := protocol.ReportCapabilities{HABackfillV190: true, NetworkQuality: true}
				var mu sync.Mutex
				var accepted []time.Time
				var down atomic.Bool
				var metricsCalls, replayCalls atomic.Int32
				fail := func(req *http.Request) (*http.Response, error) {
					switch broken {
					case "401":
						return f1Response(http.StatusUnauthorized, `{"error":{"code":"unauthorized"}}`), nil
					case "500":
						return f1Response(http.StatusInternalServerError, ""), nil
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				r := f1Runner(t, "tok-broken", &f1Log{})
				r.client = &http.Client{Timeout: 5 * time.Second, Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					switch req.URL.Path {
					case "/api/v1/report":
						if down.Load() {
							w.WriteHeader(http.StatusServiceUnavailable)
							return w.Result(), nil
						}
						mu.Lock()
						accepted = append(accepted, time.Now())
						mu.Unlock()
						_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: caps, NetworkQuality: &cfg})
					case protocol.MetricsBackfillPath:
						metricsCalls.Add(1)
						return fail(req)
					case "/api/v1/agent/network-quality/config":
						_ = json.NewEncoder(w).Encode(cfg)
					case "/api/v1/agent/network-quality":
						if req.Context().Value(backfillRequestKey{}) == true {
							replayCalls.Add(1)
							return fail(req)
						}
						_ = json.NewEncoder(w).Encode(protocol.QualityBatchResponse{})
					default:
						w.WriteHeader(http.StatusNotFound)
					}
					return w.Result(), nil
				})}
				r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
					return qualityProbeResult{outcome: "canceled"}
				}
				r.quality.random = func() float64 { return 0.999 } // the longest replay wait
				seedRetainedQuality(t, r, 3, 0)
				ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
				defer cancel(nil)
				workerCtx, stopWorker := context.WithCancel(ctx)
				workerDone := make(chan struct{})
				go func() { defer close(workerDone); r.runQualityWorker(workerCtx) }()

				loopCtx, stopLoop := context.WithCancel(ctx)
				loopDone := make(chan error, 1)
				var sequence uint64
				go func() { loopDone <- r.runReportLoop(loopCtx, &sequence, true) }()
				// A 3 minute outage, then 3 minutes with every backfill request failing.
				time.Sleep(65 * time.Second)
				down.Store(true)
				time.Sleep(3 * time.Minute)
				down.Store(false)
				mu.Lock()
				first := len(accepted)
				mu.Unlock()
				time.Sleep(3 * time.Minute)
				stopLoop()
				if err := <-loopDone; err != nil {
					t.Fatalf("report loop: %v", err)
				}
				stopWorker()
				<-workerDone
				r.waitMetricsBackfill()

				mu.Lock()
				after := accepted[first:]
				mu.Unlock()
				if len(after) != 18 {
					t.Fatalf("accepted reports after recovery=%d want 18", len(after))
				}
				for i := 1; i < len(after); i++ {
					if gap := after[i].Sub(after[i-1]); gap != r.config.Interval {
						t.Fatalf("report %d came after %s", i, gap)
					}
				}
				if failure := authenticationFailure(ctx); failure != nil {
					t.Fatalf("authentication was cancelled: %v", failure)
				}
				if metricsCalls.Load() != maxBackfillRetryAttempts || replayCalls.Load() != maxBackfillRetryAttempts {
					t.Fatalf("metrics=%d replay=%d attempts, want %d each", metricsCalls.Load(), replayCalls.Load(), maxBackfillRetryAttempts)
				}
			})
		})
	}
}

// A newer replay replaces the running one only after it has exited.
func TestHABackfillQualityReplayKeepsOneFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := f1Runner(t, "tok-flight", &f1Log{})
		r.quality.random = func() float64 { return 0 }
		r.haBackfillSupported.Store(true)
		r.quality.allowed = true
		config := n2bConfig()
		r.quality.config = &config
		seedRetainedQuality(t, r, 1, 0)
		r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
			return qualityProbeResult{outcome: "canceled"}
		}
		release := make(chan struct{})
		var starts atomic.Int32
		r.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/v1/agent/network-quality" && req.Context().Value(backfillRequestKey{}) == true {
				starts.Add(1)
				<-req.Context().Done()
				<-release
				return nil, req.Context().Err()
			}
			return f1Response(http.StatusOK, "{}"), nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() { defer close(stopped); r.runQualityWorker(ctx) }()
		for range 13 {
			r.triggerQualityBackfill(0)
			synctest.Wait()
		}
		got := starts.Load()
		cancel()
		close(release)
		<-stopped
		if got != 1 {
			t.Fatalf("started %d replays while the first was still exiting", got)
		}
	})
}

// The metrics request: what keeps and what drops the start point.
func TestHABackfillMetricsFailureHandling(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		calls     int // after three more reports
		supported bool
	}{
		{"502 then accepted", http.StatusBadGateway, "", 2, true},
		{"401 then accepted", http.StatusUnauthorized, "", 2, true},
		{"400 abandons", http.StatusBadRequest, "", 1, true},
		{"404 abandons", http.StatusNotFound, "", 1, true}, // the next report advertises it again
		{"disabled abandons", http.StatusLocked, `{"error":{"code":"agent_disabled"}}`, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var down atomic.Bool
				var mu sync.Mutex
				var requests []protocol.MetricsBackfillRequest
				r := f1Runner(t, "tok-fail", &f1Log{})
				r.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/api/v1/report":
						if down.Load() {
							return f1Response(http.StatusServiceUnavailable, ""), nil
						}
						return f1Response(http.StatusOK, `{"accepted":true,"capabilities":{"ha_backfill_v190":true}}`), nil
					case protocol.MetricsBackfillPath:
						var request protocol.MetricsBackfillRequest
						if _, err := decodeAgentBody(req, &request); err != nil {
							return nil, err
						}
						mu.Lock()
						requests = append(requests, request)
						first := len(requests) == 1
						mu.Unlock()
						if first {
							return f1Response(tc.status, tc.body), nil
						}
						return f1Response(http.StatusOK, `{"accepted":true}`), nil
					}
					return f1Response(http.StatusNotFound, ""), nil
				})}
				ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
				defer cancel(nil)
				var sequence uint64
				send := func() {
					_, _ = r.sendReport(ctx, &sequence)
					r.waitMetricsBackfill()
					time.Sleep(30 * time.Second)
				}
				send()
				down.Store(true)
				for range 6 {
					send()
				}
				down.Store(false)
				for range 4 {
					send()
				}
				if len(requests) != tc.calls {
					t.Fatalf("requests=%d want %d", len(requests), tc.calls)
				}
				if tc.calls == 2 && requests[1].Minutes[0].Bucket != requests[0].Minutes[0].Bucket {
					t.Fatalf("retry moved the start point: %d then %d", requests[0].Minutes[0].Bucket, requests[1].Minutes[0].Bucket)
				}
				if r.metricsPendingActive || r.haBackfillSupported.Load() != tc.supported || authenticationFailure(ctx) != nil {
					t.Fatalf("pending=%v supported=%v auth=%v", r.metricsPendingActive, r.haBackfillSupported.Load(), authenticationFailure(ctx))
				}
			})
		})
	}
}

// --- A replay round starts after a random wait -----------------------------

// replayRecorder is a quality Server that notes when each replay batch arrives.
type replayRecorder struct {
	mu      sync.Mutex
	replays []time.Time
	first   []string // first sequence of each replay batch
	uploads []time.Time
	fail    atomic.Bool
}

func (s *replayRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path != "/api/v1/agent/network-quality" {
		return f1Response(http.StatusNotFound, ""), nil
	}
	var batch protocol.QualityBatch
	if _, err := decodeAgentBody(req, &batch); err != nil {
		return nil, err
	}
	s.mu.Lock()
	replay := req.Context().Value(backfillRequestKey{}) == true
	if replay {
		s.replays = append(s.replays, time.Now())
		first := ""
		if len(batch.Samples) > 0 {
			first = batch.Samples[0].Sequence
		}
		s.first = append(s.first, first)
	} else {
		s.uploads = append(s.uploads, time.Now())
	}
	s.mu.Unlock()
	if replay && s.fail.Load() {
		return f1Response(http.StatusInternalServerError, ""), nil
	}
	ack := protocol.QualityBatchResponse{Results: []protocol.QualityAck{}, Gaps: []protocol.QualityAck{}}
	for i, sample := range batch.Samples {
		ack.Results = append(ack.Results, protocol.QualityAck{strconv.Itoa(i), sample.Sequence, "committed"})
	}
	for i := range batch.Gaps {
		ack.Gaps = append(ack.Gaps, protocol.QualityAck{strconv.Itoa(i), "", "committed"})
	}
	body, err := json.Marshal(ack)
	if err != nil {
		return nil, err
	}
	return f1Response(http.StatusOK, string(body)), nil
}

func (s *replayRecorder) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.replays)
}

// replayRunner has a running quality worker, rows retained samples and a random
// source the test sets. It must be called inside synctest.
func replayRunner(t *testing.T, rows int) (r *Runner, server *replayRecorder, draw func(float64), start func() (stop func())) {
	t.Helper()
	server = &replayRecorder{}
	r = f1Runner(t, "tok-delay", &f1Log{})
	r.client = &http.Client{Transport: server}
	r.haBackfillSupported.Store(true)
	r.hadAcceptedReport.Store(true)
	var bits atomic.Uint64
	draw = func(x float64) { bits.Store(math.Float64bits(x)) }
	r.quality.random = func() float64 { return math.Float64frombits(bits.Load()) }
	r.quality.allowed = true
	config := n2bConfig()
	r.quality.config = &config
	r.quality.probe = func(context.Context, protocol.QualityTarget) qualityProbeResult {
		return qualityProbeResult{outcome: "canceled"}
	}
	seedRetainedQuality(t, r, rows, 0)
	start = func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); r.runQualityWorker(ctx) }()
		synctest.Wait()
		return func() { cancel(); <-done }
	}
	return r, server, draw, start
}

func TestHABackfillQualityReplayStartsAfterARandomDelay(t *testing.T) {
	for _, x := range []float64{0, 0.25, 0.999999} {
		synctest.Test(t, func(t *testing.T) {
			r, server, draw, start := replayRunner(t, 100) // two batches
			draw(x)
			stop := start()
			defer stop()
			want := time.Duration(x * float64(qualityReplayMaxDelay))
			if want < 0 || want >= 10*time.Second {
				t.Fatalf("delay %s is outside 0..10s", want)
			}
			triggered := time.Now()
			r.triggerQualityBackfill(0)
			time.Sleep(20 * time.Second)
			synctest.Wait()
			if server.count() != 2 {
				t.Fatalf("replay batches=%d", server.count())
			}
			// The wait is before the round; batches inside it keep their own gap.
			if first, gap := server.replays[0].Sub(triggered), server.replays[1].Sub(server.replays[0]); first != want || gap != qualityReplayBatchGap {
				t.Fatalf("x=%v: first after %s (want %s), gap %s", x, first, want, gap)
			}
			// Ordinary uploads are not held back by it.
			if len(server.uploads) == 0 || server.uploads[0].After(triggered) {
				t.Fatalf("ordinary upload times=%v", server.uploads)
			}
		})
	}
}

// A retry and a newer round each draw their own wait.
func TestHABackfillQualityReplayDrawsAgainEachRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, server, draw, start := replayRunner(t, 3)
		server.fail.Store(true)
		draw(0.2)
		stop := start()
		defer stop()
		check := func(label string, trigger func(), x float64) {
			t.Helper()
			before, at := server.count(), time.Now()
			draw(x)
			trigger()
			time.Sleep(15 * time.Second)
			synctest.Wait()
			want := time.Duration(x * float64(qualityReplayMaxDelay))
			if server.count() != before+1 || server.replays[before].Sub(at) != want {
				t.Fatalf("%s: batches=%d->%d first after %s want %s", label, before, server.count(), server.replays[len(server.replays)-1].Sub(at), want)
			}
		}
		check("first", func() { r.triggerQualityBackfill(0) }, 0.2)
		check("retry", r.triggerQualityBackfillRetry, 0.7)
		check("second retry", r.triggerQualityBackfillRetry, 0.3)

		// Superseded while waiting: only the newer round's wait counts.
		draw(0.9)
		r.triggerQualityBackfillRetry()
		time.Sleep(2 * time.Second)
		check("superseding", func() { r.triggerQualityBackfill(0) }, 0.5)
	})
}

func TestHABackfillQualityReplayWaitIsCancelledAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"disabled", http.StatusLocked, `{"error":{"code":"agent_disabled"}}`},
		{"revoked", http.StatusUnauthorized, `{"error":{"code":"agent_revoked"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, server, draw, start := replayRunner(t, 3)
				draw(0.999)
				stop := start()
				defer stop()
				r.triggerQualityBackfill(0)
				time.Sleep(3 * time.Second)
				quality := r.client
				r.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return f1Response(tc.status, tc.body), nil
				})}
				ctx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
				defer cancel(nil)
				var sequence uint64
				_, _ = r.sendReport(ctx, &sequence)
				synctest.Wait()
				r.client = quality
				r.quality.mu.Lock()
				pending := r.quality.replayPendingActive
				r.quality.mu.Unlock()
				time.Sleep(time.Minute)
				synctest.Wait()
				if pending || server.count() != 0 {
					t.Fatalf("pending=%v replays=%d", pending, server.count())
				}
			})
		})
	}
	t.Run("exit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, server, draw, start := replayRunner(t, 3)
			draw(0.999)
			stop := start()
			r.triggerQualityBackfill(0)
			time.Sleep(3 * time.Second)
			at := time.Now()
			stop()
			if time.Since(at) != 0 || server.count() != 0 {
				t.Fatalf("exit took %s, replays=%d", time.Since(at), server.count())
			}
		})
	})
}

// A second outage during the wait must not move the start point forward.
func TestHABackfillQualityReplayKeepsStartPointAcrossOutageDuringWait(t *testing.T) {
	for _, restart := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r, server, draw, start := replayRunner(t, 0)
			seedRetainedQuality(t, r, 3, 5*time.Minute)
			draw(0.8)
			stop := start()
			r.triggerQualityBackfill(0)
			time.Sleep(3 * time.Second)
			if restart { // a 401 on a normal request: the worker exits and comes back
				stop()
				stop = start()
			}
			// The next recovery reaches only the last row, less than the round still
			// waiting.
			time.Sleep(time.Second)
			at := time.Now()
			r.triggerQualityBackfill(at.UnixMilli())
			time.Sleep(20 * time.Second)
			synctest.Wait()
			stop()
			if server.count() != 1 || server.first[0] != "1" || server.replays[0].Sub(at) != 8*time.Second {
				t.Fatalf("restart=%v: replays=%d first=%v", restart, server.count(), server.first)
			}
		})
	}
}

// A mid-outage wall clock jump (forward or backward) must drop pre-jump minutes
// instead of mixing old and new minutes or shifting pre-jump minutes into the
// wrong Server buckets.
func TestMetricsBackfillBufferDropsPreJumpMinutesOnClockStep(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		jump time.Duration
	}{
		{"backward 5m", -5 * time.Minute},
		{"forward 5m", 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := &metricsBackfillBuffer{}
			var tracker wallClockTracker
			// 10 minutes before the jump (CPU=10, 100B per 10s).
			var rx uint64
			for i := range 60 {
				mono := time.Duration(i) * 10 * time.Second
				wall := base.Add(mono)
				rx += 100
				tracker.observeWithMono(wall, true, mono.Milliseconds())
				buf.recordWithMono(protocol.Report{
					BootID:      "boot",
					CollectedAt: wall.UnixMilli(),
					CPUPercent:  10,
					RXBytes:     rx,
				}, wall, true, mono)
			}
			// Jump the wall clock while monotonic keeps advancing by 10s; record 3 post-jump minutes (CPU=80).
			for i := 60; i < 78; i++ {
				mono := time.Duration(i) * 10 * time.Second
				wall := base.Add(mono).Add(tc.jump)
				rx += 100
				tracker.observeWithMono(wall, true, mono.Milliseconds())
				buf.recordWithMono(protocol.Report{
					BootID:      "boot",
					CollectedAt: wall.UnixMilli(),
					CPUPercent:  80,
					RXBytes:     rx,
				}, wall, true, mono)
			}
			finalMono := 78 * 10 * time.Second
			finalWall := base.Add(finalMono).Add(tc.jump)
			if !tracker.untrustedWithMono(finalWall, true, finalMono.Milliseconds(), qualityRetainedAge) {
				t.Fatalf("expected wall clock to be marked untrusted after %s jump", tc.jump)
			}
			got := buf.snapshot(0, finalWall)
			if len(got) != 3 {
				t.Fatalf("expected only the 3 post-jump minutes, got %d: %+v", len(got), got)
			}
			firstPostJump := base.Add(10*time.Minute + tc.jump).UnixMilli()
			for idx, m := range got {
				wantBucket := firstPostJump + int64(idx)*60000
				if m.Bucket != wantBucket || m.Samples != 6 || math.Abs(m.CPUSum/float64(m.Samples)-80) > 1e-6 || m.RXDelta != 600 {
					t.Fatalf("post-jump minute %d: %+v want bucket=%d samples=6 cpu=80 rx_delta=600", idx, m, wantBucket)
				}
			}
		})
	}
}
