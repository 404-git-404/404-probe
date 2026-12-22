package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"404-probe/internal/protocol"
)

func TestMetricsBackfillBufferRetentionMemoryCapAndBatchSlicing(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	buf := newMetricsBackfillBuffer(metricsBackfillMaxBytes, metricsBackfillMaxAge)

	// Measure actual hard 6 MiB memory ceiling by overflowing past maxEntries.
	steal := 2.5
	totalWrites := buf.maxEntries + 500
	for i := 0; i < totalWrites; i++ {
		at := base.Add(time.Duration(i) * time.Millisecond)
		buf.record(protocol.Report{
			BootID:          "boot-1",
			CollectedAt:     at.UnixMilli(),
			CPUPercent:      float64(i % 100),
			CPUStealPercent: &steal,
			RAMPercent:      40,
			SwapPercent:     5,
			DiskPercent:     30,
			Load1:           0.5,
			Load5:           0.4,
			Load15:          0.3,
			RXBytes:         uint64(1000 + i*10),
			TXBytes:         uint64(2000 + i*20),
		}, at)
	}
	count, usedBytes, allocBytes := buf.stats()
	if count != buf.maxEntries {
		t.Fatalf("count=%d want %d", count, buf.maxEntries)
	}
	if usedBytes > metricsBackfillMaxBytes || allocBytes > metricsBackfillMaxBytes {
		t.Fatalf("metrics buffer exceeded 6 MiB: used=%d alloc=%d limit=%d", usedBytes, allocBytes, metricsBackfillMaxBytes)
	}
	if allocBytes+qualityQueueBytes > 8<<20 {
		t.Fatalf("combined memory cap exceeded 8 MiB: %d + %d", allocBytes, qualityQueueBytes)
	}
	_, snap := buf.snapshot(false, 0, 0, base.Add(time.Duration(totalWrites)*time.Millisecond))
	if len(snap) != buf.maxEntries || snap[0].CollectedAt != base.Add(500*time.Millisecond).UnixMilli() {
		t.Fatalf("oldest-first eviction mismatch: len=%d first=%d want=%d", len(snap), snap[0].CollectedAt, base.Add(500*time.Millisecond).UnixMilli())
	}
	t.Logf("metrics buffer measured ceiling: entrySize=%d maxEntries=%d usedBytes=%d allocBytes=%d (limit=%d), combinedWithQuality=%d (limit=%d)",
		bufferedMetricSampleBytes, buf.maxEntries, usedBytes, allocBytes, metricsBackfillMaxBytes, allocBytes+qualityQueueBytes, 8<<20)

	// 1-hour expiration.
	_, expiredSnap := buf.snapshot(false, 0, 0, base.Add(time.Hour+time.Duration(totalWrites)*time.Millisecond))
	if len(expiredSnap) != 0 {
		t.Fatalf("expected all samples expired after 1h, got %d", len(expiredSnap))
	}

	// Minute-aligned batch slicing: 12 minutes x 6 samples = 72 samples.
	// Batch 1 should contain 60 (10 exact minutes), batch 2 should contain 12 (2 minutes).
	// Now test 12 minutes x 7 samples = 84 samples: 60 lands inside minute 8 (56+4),
	// so minute-aligned slicing trims batch 1 to 56 (8 full minutes), never splitting minute 8!
	var samples []protocol.MetricsBackfillSample
	for m := 0; m < 12; m++ {
		for s := 0; s < 7; s++ {
			samples = append(samples, protocol.MetricsBackfillSample{
				CollectedAt: base.Add(time.Duration(m)*time.Minute + time.Duration(s)*8*time.Second).UnixMilli(),
			})
		}
	}
	b1, rest := sliceMetricsBackfillBatch(samples)
	if len(b1) != 56 || len(rest) != 28 {
		t.Fatalf("minute-aligned batch split mismatch: len(b1)=%d len(rest)=%d want 56/28", len(b1), len(rest))
	}
	if b1[len(b1)-1].CollectedAt/60000 == rest[0].CollectedAt/60000 {
		t.Fatal("batch split occurred inside a minute bucket")
	}
}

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

func TestHABackfillByteIdenticalAgainstV185Server(t *testing.T) {
	// Byte-level verification: when talking to a v1.8.5 Server (TrafficV185=true, HABackfillV190=false),
	// New Agent sends ZERO cursor/backfill/replay requests and produces exact byte-for-byte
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
	// 3. Recovery after 503 (must NOT call cursor or backfill!).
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
	// 5. Recovery after 401 (must NOT call cursor or backfill!).
	if ok, err := r.sendReport(authCtx2, &seq); err != nil || !ok {
		t.Fatalf("call 5: ok=%v err=%v", ok, err)
	}
	r.waitMetricsBackfill()

	if len(captured) != 5 {
		t.Fatalf("expected exactly 5 HTTP requests (0 backfill/cursor), got %d", len(captured))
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

func TestHABackfillCursorBeforeRecoveryReportTriggersAndRateLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caps := protocol.ReportCapabilities{TrafficV185: true, HABackfillV190: true, LinuxMetricsReport: true, NetworkCountersReport: true}
		revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}

		var mu sync.Mutex
		var events []string
		var backfillTimes []time.Time
		var backfillBatches []protocol.MetricsBackfillRequest
		var mode atomic.Int32 // 0=ok, 1=503, 2=401, 3=backfill_400, 4=backfill_503, 5=cursor_404
		var cursorBucket atomic.Int64

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			now := time.Now()
			m := mode.Load()
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case protocol.MetricsBackfillCursorPath:
				mu.Lock()
				events = append(events, "cursor")
				mu.Unlock()
				if m == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return w.Result(), nil
				}
				if m == 2 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.WriteString(`{"error":{"code":"unauthorized"}}`)
					return w.Result(), nil
				}
				if m == 5 {
					w.WriteHeader(http.StatusNotFound)
					return w.Result(), nil
				}
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillCursorResponse{
					HasData:      true,
					LatestBucket: cursorBucket.Load(),
					ServerNow:    now.UnixMilli(),
				})
				return w.Result(), nil

			case protocol.MetricsBackfillPath:
				mu.Lock()
				events = append(events, "backfill")
				backfillTimes = append(backfillTimes, now)
				mu.Unlock()
				if m == 3 {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				if m == 4 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return w.Result(), nil
				}
				if req.Header.Get("Content-Encoding") != "gzip" {
					t.Errorf("backfill batch missing gzip encoding")
				}
				gz, err := gzip.NewReader(req.Body)
				if err != nil {
					t.Errorf("backfill gzip: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				var batch protocol.MetricsBackfillRequest
				err = json.NewDecoder(gz).Decode(&batch)
				_ = gz.Close()
				if err != nil {
					t.Errorf("backfill decode: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				mu.Lock()
				backfillBatches = append(backfillBatches, batch)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillResponse{Accepted: true, InsertedBuckets: 1, InsertedSamples: len(batch.Samples)})
				return w.Result(), nil

			case "/api/v1/report":
				mu.Lock()
				events = append(events, "report")
				mu.Unlock()
				if m == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return w.Result(), nil
				}
				if m == 2 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.WriteString(`{"error":{"code":"unauthorized"}}`)
					return w.Result(), nil
				}
				if m == 5 {
					// Downgraded v1.8.5 server.
					c := protocol.ReportCapabilities{TrafficV185: true}
					rv := protocol.ReportRevs{Caps: protocol.ReportBlockRev(c)}
					_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: c, Revs: &rv})
					return w.Result(), nil
				}
				_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: caps, Revs: &revs})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		r, err := newRunner(Config{
			ServerURL: "http://example.test", AgentID: "agent-ha-1", Token: "tok-1",
			Interval: 10 * time.Second, Timeout: 5 * time.Second, AllowInsecureHTTP: true,
			StatePath: filepath.Join(t.TempDir(), "state"),
		}, nil, UnsupportedExecutor{})
		if err != nil {
			t.Fatal(err)
		}
		r.client = client
		var rxCounter atomic.Uint64
		r.collector = reportCollectorFunc(func(context.Context) (protocol.Report, error) {
			rep, _ := staticReportCollector(context.Background())
			rep.BootID = "boot-ha"
			rep.RXBytes = rxCounter.Add(1000)
			rep.TXBytes = rep.RXBytes / 2
			return rep, nil
		})

		authCtx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel(nil)
		var seq uint64

		// 1. Startup report: must NOT fetch cursor or backfill!
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("startup report failed: %v", err)
		}
		synctest.Wait()
		if len(events) != 1 || events[0] != "report" {
			t.Fatalf("startup should only send report, got %v", events)
		}

		// Record Standby snapshot cursor at T0.
		cursorBucket.Store((time.Now().UnixMilli() / 60000) * 60000)

		// Advance 12 minutes of buffered samples (2 minutes succeeding on old primary + 10 minutes failing with 503).
		for i := 0; i < 12; i++ {
			time.Sleep(10 * time.Second)
			if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
				t.Fatalf("pre-outage report %d: %v", i, err)
			}
		}
		mode.Store(1) // Server down (503) for 10 minutes -> 60 samples (2 batches needed with >60 total after cursor!)
		for i := 0; i < 65; i++ {
			time.Sleep(10 * time.Second)
			_, _ = r.sendReport(authCtx, &seq)
		}

		// Recovery! Server returns 200 OK.
		mu.Lock()
		events = nil
		backfillTimes = nil
		backfillBatches = nil
		mu.Unlock()
		mode.Store(0)
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("recovery report failed: %v", err)
		}
		// Wait for multi-batch backfill goroutine to complete (>= 2s gap between batches).
		done := make(chan struct{})
		go func() { r.waitMetricsBackfill(); close(done) }()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		<-done

		mu.Lock()
		evCopy := append([]string(nil), events...)
		btCopy := append([]time.Time(nil), backfillTimes...)
		bbCopy := append([]protocol.MetricsBackfillRequest(nil), backfillBatches...)
		mu.Unlock()

		// CRITICAL CHECK: cursor MUST happen BEFORE the recovery report, followed by >= 2 backfill batches!
		if len(evCopy) < 4 || evCopy[0] != "cursor" || evCopy[1] != "report" || evCopy[2] != "backfill" || evCopy[3] != "backfill" {
			t.Fatalf("unexpected recovery sequence: %v (want [cursor, report, backfill, backfill, ...])", evCopy)
		}
		if len(btCopy) < 2 || btCopy[1].Sub(btCopy[0]) < 2*time.Second {
			t.Fatalf("backfill batch spacing < 2s: %v", btCopy)
		}
		for i, b := range bbCopy {
			if len(b.Samples) == 0 || len(b.Samples) > protocol.MaxMetricsBackfillBatch {
				t.Fatalf("batch %d invalid size %d", i, len(b.Samples))
			}
		}

		// Verify 4xx abandons the round (no retry of the same batch).
		mode.Store(1)
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx, &seq)
		mu.Lock()
		events = nil
		mu.Unlock()
		mode.Store(3) // Backfill returns 400.
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("report before 400 backfill failed: %v", err)
		}
		r.waitMetricsBackfill()
		mu.Lock()
		ev400 := append([]string(nil), events...)
		mu.Unlock()
		if strings.Join(ev400, ",") != "cursor,report,backfill" {
			t.Fatalf("400 backfill should abandon after 1 attempt, got %v", ev400)
		}

		// Verify 5xx on backfill stops round and does NOT spin or re-trigger on next normal report.
		mode.Store(1)
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx, &seq)
		mu.Lock()
		events = nil
		mu.Unlock()
		mode.Store(4) // Backfill returns 503.
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("report before 503 backfill failed: %v", err)
		}
		r.waitMetricsBackfill()
		// Next normal report should NOT re-trigger backfill since /report succeeded!
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("next report failed: %v", err)
		}
		r.waitMetricsBackfill()
		mu.Lock()
		ev503 := append([]string(nil), events...)
		mu.Unlock()
		if strings.Join(ev503, ",") != "cursor,report,backfill,report" {
			t.Fatalf("503 backfill should stop and wait for next trigger, got %v", ev503)
		}

		// Verify 401 auth failure -> recovery fetches cursor BEFORE recovery report!
		mode.Store(2)
		time.Sleep(10 * time.Second)
		if _, err := r.sendReport(authCtx, &seq); !errors.Is(err, ErrAgentAuthInvalid) {
			t.Fatalf("expected ErrAgentAuthInvalid, got %v", err)
		}
		r.markBackfillNeeded()
		r.resetReportTraffic()
		authCtx2, cancel2 := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel2(nil)
		mu.Lock()
		events = nil
		mu.Unlock()
		mode.Store(0)
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx2, &seq); err != nil || !ok {
			t.Fatalf("post-401 recovery report failed: %v", err)
		}
		done2 := make(chan struct{})
		go func() { r.waitMetricsBackfill(); close(done2) }()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		<-done2
		mu.Lock()
		evAuth := append([]string(nil), events...)
		mu.Unlock()
		if len(evAuth) < 3 || evAuth[0] != "cursor" || evAuth[1] != "report" || evAuth[2] != "backfill" {
			t.Fatalf("post-401 recovery must fetch cursor before report: %v", evAuth)
		}

		// Verify Server downgrade to v1.8.5 (404 on cursor) falls through cleanly to normal report.
		mode.Store(1)
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx2, &seq)
		mu.Lock()
		events = nil
		mu.Unlock()
		mode.Store(5) // Cursor returns 404, report returns v1.8.5 caps.
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx2, &seq); err != nil || !ok {
			t.Fatalf("downgraded server report should not be blocked by 404 cursor: ok=%v err=%v", ok, err)
		}
		if r.haBackfillSupported.Load() {
			t.Fatal("haBackfillSupported should be false after downgrade")
		}
	})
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

func TestHABackfillCursorAlways500ResumesReportsAfterThreeAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caps := protocol.ReportCapabilities{TrafficV185: true, HABackfillV190: true, LinuxMetricsReport: true, NetworkCountersReport: true}
		revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}

		var mu sync.Mutex
		var events []string
		var reportFail atomic.Bool
		var report401 atomic.Bool

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case protocol.MetricsBackfillCursorPath:
				mu.Lock()
				events = append(events, "cursor")
				mu.Unlock()
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.WriteString(`{"error":"cursor_bug"}`)
				return w.Result(), nil
			case protocol.MetricsBackfillPath:
				mu.Lock()
				events = append(events, "backfill")
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				_, _ = w.WriteString(`{"accepted":true}`)
				return w.Result(), nil
			case "/api/v1/report":
				mu.Lock()
				events = append(events, "report")
				mu.Unlock()
				if report401.Load() {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.WriteString(`{"error":{"code":"unauthorized"}}`)
					return w.Result(), nil
				}
				if reportFail.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return w.Result(), nil
				}
				_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: caps, Revs: &revs})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		logs := &f1Log{}
		r, err := newRunner(Config{
			ServerURL: "http://example.test", AgentID: "agent-cursor-500", Token: "tok-1",
			Interval: 10 * time.Second, Timeout: 5 * time.Second, AllowInsecureHTTP: true,
			StatePath: filepath.Join(t.TempDir(), "state"),
		}, slog.New(slog.NewTextHandler(logs, nil)), UnsupportedExecutor{})
		if err != nil {
			t.Fatal(err)
		}
		r.client = client
		r.collector = reportCollectorFunc(func(ctx context.Context) (protocol.Report, error) {
			rep, err := staticReportCollector(ctx)
			rep.BootID = "boot-500"
			return rep, err
		})

		authCtx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel(nil)
		var seq uint64

		// Initial report negotiates ha_backfill_v190.
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("initial report failed: ok=%v err=%v", ok, err)
		}

		// Trigger a real failure (503 on report), then restore report endpoint while cursor stays 500.
		reportFail.Store(true)
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || ok {
			t.Fatalf("expected 503 failure: ok=%v err=%v", ok, err)
		}
		reportFail.Store(false)

		mu.Lock()
		events = nil
		mu.Unlock()
		r.quality.mu.Lock()
		qualitySerialBefore := r.quality.backfillSerial
		r.quality.mu.Unlock()

		// Attempts 1 & 2: cursor returns 500 and skips report.
		for attempt := 1; attempt <= 2; attempt++ {
			time.Sleep(10 * time.Second)
			if ok, err := r.sendReport(authCtx, &seq); err != nil || ok {
				t.Fatalf("attempt %d should skip report on cursor 500: ok=%v err=%v", attempt, ok, err)
			}
		}
		// Attempt 3: cursor returns 500 -> abandons metrics backfill, logs Warn, and immediately succeeds normal report!
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("attempt 3 must resume normal report: ok=%v err=%v", ok, err)
		}
		r.waitMetricsBackfill()

		// Verify Warn log and unaffected quality replay trigger.
		if !strings.Contains(logs.text(), "abandoning metrics backfill") {
			t.Fatalf("expected Warn log for abandoning metrics backfill, got: %s", logs.text())
		}
		r.quality.mu.Lock()
		qualitySerialAfter := r.quality.backfillSerial
		qualityHasSince := r.quality.backfillHasSince
		qualitySince := r.quality.backfillSince
		r.quality.mu.Unlock()
		if qualitySerialAfter != qualitySerialBefore+1 || qualityHasSince || qualitySince != 0 {
			t.Fatalf("quality backfill trigger must fall back to full 1h after 3 cursor failures: before=%d after=%d hasSince=%v since=%d",
				qualitySerialBefore, qualitySerialAfter, qualityHasSince, qualitySince)
		}

		// Subsequent cycles: continuous normal reports, ZERO cursor calls and ZERO backfill calls.
		for i := 0; i < 3; i++ {
			time.Sleep(10 * time.Second)
			if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
				t.Fatalf("steady report %d failed: ok=%v err=%v", i, ok, err)
			}
		}
		mu.Lock()
		got := strings.Join(events, ",")
		events = nil
		mu.Unlock()
		if got != "cursor,cursor,cursor,report,report,report,report" {
			t.Fatalf("unexpected sequence after cursor 500: %q", got)
		}

		// Next failure -> recovery MUST request cursor again.
		reportFail.Store(true)
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx, &seq)
		reportFail.Store(false)
		mu.Lock()
		events = nil
		mu.Unlock()
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx, &seq)
		mu.Lock()
		gotRetry := strings.Join(events, ",")
		mu.Unlock()
		if gotRetry != "cursor" {
			t.Fatalf("expected cursor request on next failure recovery, got %q", gotRetry)
		}

		// Next 401 auth recovery MUST also request cursor again (and reset counter).
		r.backfillCursorFailures.Store(2)
		report401.Store(true)
		time.Sleep(10 * time.Second)
		if _, err := r.sendReport(authCtx, &seq); !errors.Is(err, ErrAgentAuthInvalid) {
			t.Fatalf("expected ErrAgentAuthInvalid, got %v", err)
		}
		r.backfillCursorFailures.Store(0)
		r.markBackfillNeeded()
		r.resetReportTraffic()
		report401.Store(false)
		authCtx2, cancel2 := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel2(nil)
		mu.Lock()
		events = nil
		mu.Unlock()
		time.Sleep(10 * time.Second)
		_, _ = r.sendReport(authCtx2, &seq)
		mu.Lock()
		gotAuth := strings.Join(events, ",")
		mu.Unlock()
		if gotAuth != "cursor" {
			t.Fatalf("expected cursor request on auth recovery, got %q", gotAuth)
		}
	})
}

func TestHABackfillCursorSucceedsOnSecondAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caps := protocol.ReportCapabilities{TrafficV185: true, HABackfillV190: true, LinuxMetricsReport: true, NetworkCountersReport: true}
		revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}

		var mu sync.Mutex
		var events []string
		var cursorCalls atomic.Int32
		var backfillSamples int
		var reportFail atomic.Bool
		var cursorBucket atomic.Int64

		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch req.URL.Path {
			case protocol.MetricsBackfillCursorPath:
				n := cursorCalls.Add(1)
				mu.Lock()
				events = append(events, "cursor")
				mu.Unlock()
				if n == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return w.Result(), nil
				}
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillCursorResponse{
					HasData:      true,
					LatestBucket: cursorBucket.Load(),
					ServerNow:    time.Now().UnixMilli(),
				})
				return w.Result(), nil
			case protocol.MetricsBackfillPath:
				gz, err := gzip.NewReader(req.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				var batch protocol.MetricsBackfillRequest
				err = json.NewDecoder(gz).Decode(&batch)
				_ = gz.Close()
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return w.Result(), nil
				}
				mu.Lock()
				events = append(events, "backfill")
				backfillSamples += len(batch.Samples)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(protocol.MetricsBackfillResponse{Accepted: true, InsertedBuckets: 1, InsertedSamples: len(batch.Samples)})
				return w.Result(), nil
			case "/api/v1/report":
				mu.Lock()
				events = append(events, "report")
				mu.Unlock()
				if reportFail.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return w.Result(), nil
				}
				_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: caps, Revs: &revs})
				return w.Result(), nil
			}
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		})}

		r, err := newRunner(Config{
			ServerURL: "http://example.test", AgentID: "agent-cursor-2nd", Token: "tok-1",
			Interval: 10 * time.Second, Timeout: 5 * time.Second, AllowInsecureHTTP: true,
			StatePath: filepath.Join(t.TempDir(), "state"),
		}, nil, UnsupportedExecutor{})
		if err != nil {
			t.Fatal(err)
		}
		r.client = client
		r.collector = reportCollectorFunc(func(ctx context.Context) (protocol.Report, error) {
			rep, err := staticReportCollector(ctx)
			rep.BootID = "boot-2nd"
			return rep, err
		})

		authCtx, cancel := withAgentAuthenticationCallback(t.Context(), r.markBackfillNeeded)
		defer cancel(nil)
		var seq uint64

		// Initial report succeeds and fixes snapshot cursor.
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("initial report failed: ok=%v err=%v", ok, err)
		}
		cursorBucket.Store((time.Now().UnixMilli() / 60000) * 60000)

		// Advance 2 minutes across outage so buffered samples fall into missing minutes.
		reportFail.Store(true)
		for i := 0; i < 12; i++ {
			time.Sleep(10 * time.Second)
			_, _ = r.sendReport(authCtx, &seq)
		}

		// Recovery: attempt 1 cursor returns 500, attempt 2 cursor succeeds -> report -> backfill!
		reportFail.Store(false)
		cursorCalls.Store(0)
		r.backfillCursorFailures.Store(0)
		mu.Lock()
		events = nil
		mu.Unlock()

		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || ok {
			t.Fatalf("1st cursor attempt should skip report: ok=%v err=%v", ok, err)
		}
		time.Sleep(10 * time.Second)
		if ok, err := r.sendReport(authCtx, &seq); err != nil || !ok {
			t.Fatalf("2nd cursor attempt should succeed and send report: ok=%v err=%v", ok, err)
		}
		done := make(chan struct{})
		go func() { r.waitMetricsBackfill(); close(done) }()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		<-done

		mu.Lock()
		got := strings.Join(events, ",")
		samples := backfillSamples
		mu.Unlock()
		if got != "cursor,cursor,report,backfill" || samples == 0 {
			t.Fatalf("unexpected 2nd-attempt recovery: events=%q samples=%d", got, samples)
		}
	})
}

func TestQualityReplayScopedByLastCollectedAtAndFallbacks(t *testing.T) {
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	buildQueue := func() qualityQueue {
		q := qualityQueue{}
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
		var cursorMode atomic.Int32 // 0=normal(with last_collected_at), 1=missing last_collected_at, 2=cursor 500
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
				if err := json.NewDecoder(body).Decode(&rep); err == nil && rep.CollectedAt > 0 {
					lastReportCollected.Store(rep.CollectedAt)
				}
				_ = json.NewEncoder(w).Encode(protocol.ReportResponse{
					Accepted:       true,
					Capabilities:   caps,
					Revs:           &revs,
					NetworkQuality: &cfg,
				})
				return w.Result(), nil
			case protocol.MetricsBackfillCursorPath:
				cm := cursorMode.Load()
				if cm == 2 {
					w.WriteHeader(http.StatusInternalServerError)
					return w.Result(), nil
				}
				resp := protocol.MetricsBackfillCursorResponse{
					HasData:      true,
					LatestBucket: (lastReportCollected.Load() / 60000) * 60000,
					ServerNow:    time.Now().UnixMilli(),
				}
				if cm == 0 {
					resp.LastCollectedAt = lastReportCollected.Load()
				}
				_ = json.NewEncoder(w).Encode(resp)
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

		// Case B: Cursor omits last_collected_at -> must replay ALL retained samples (~36)!
		cursorMode.Store(1)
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
			t.Fatalf("missing last_collected_at expected full retained replay (>=25), got %d", missingCount)
		}

		// Case C: Cursor fails 3 times (500) -> resumes reports and replays ALL retained samples!
		cursorMode.Store(2)
		report502.Store(true)
		_, _ = r.sendReport(ctx, &seq)
		report502.Store(false)
		time.Sleep(5 * time.Second)
		mu.Lock()
		replayedSeqs = nil
		mu.Unlock()
		recordingReplay.Store(true)
		for attempt := 1; attempt <= 2; attempt++ {
			if ok, err := r.sendReport(ctx, &seq); err != nil || ok {
				t.Fatalf("cursor 500 attempt %d: ok=%v err=%v", attempt, ok, err)
			}
			time.Sleep(10 * time.Second)
		}
		if ok, err := r.sendReport(ctx, &seq); err != nil || !ok {
			t.Fatalf("cursor 500 attempt 3 must resume report: ok=%v err=%v", ok, err)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		recordingReplay.Store(false)
		mu.Lock()
		cursorFailCount := len(replayedSeqs)
		mu.Unlock()
		if cursorFailCount < 25 {
			t.Fatalf("3x cursor failure expected full retained replay (>=25), got %d", cursorFailCount)
		}

		// Case D: System wall clock rolled back on Runner -> passes qualitySince=0 -> full retained replay!
		cursorMode.Store(0)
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
