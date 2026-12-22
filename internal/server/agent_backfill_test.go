package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/agent"
	"404-probe/internal/auth"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestAgentMetricsBackfillEndpointsAuthGzipAndTrafficMeter(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return base.Add(10 * time.Minute) }

	// Cursor before any report omits last_collected_at and latest_bucket.
	emptyCursorReq := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillCursorPath, nil)
	emptyCursorReq.Header.Set("Authorization", "Bearer "+token)
	emptyCursorW := httptest.NewRecorder()
	a.Handler().ServeHTTP(emptyCursorW, emptyCursorReq)
	if emptyCursorW.Code != http.StatusOK || strings.Contains(emptyCursorW.Body.String(), "last_collected_at") {
		t.Fatalf("empty cursor=%d body=%s", emptyCursorW.Code, emptyCursorW.Body.String())
	}

	// Seed an initial report at 15:00:10.
	report := reportFor(id, 1)
	report.CollectedAt = base.Add(10 * time.Second).UnixMilli()
	report.BootID = "boot-1"
	report.RXBytes = 1000
	report.TXBytes = 2000
	a.now = func() time.Time { return base.Add(10 * time.Second) }
	if w := postWithHeaders(t, a, token, "/api/v1/report", report, map[string]string{protocol.TrafficOfferHeader: "1"}); w.Code != http.StatusOK {
		t.Fatalf("initial report: %d %s", w.Code, w.Body.String())
	} else {
		resp := decodeReportResponse(t, w)
		if !resp.Capabilities.HABackfillV190 || !resp.Capabilities.TrafficV185 {
			t.Fatalf("expected ha_backfill_v190 and traffic_v185: %+v", resp.Capabilities)
		}
	}

	// Cursor GET before recovery report returns 15:00:00 and last_collected_at 15:00:10.
	a.now = func() time.Time { return base.Add(8*time.Minute + 10*time.Second) }
	a.httpTraffic.reset(a.now())

	cursorReq := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillCursorPath, nil)
	cursorReq.Header.Set("Authorization", "Bearer "+token)
	cursorW := httptest.NewRecorder()
	a.Handler().ServeHTTP(cursorW, cursorReq)
	if cursorW.Code != http.StatusOK {
		t.Fatalf("cursor status=%d body=%s", cursorW.Code, cursorW.Body.String())
	}
	var cursor protocol.MetricsBackfillCursorResponse
	if err := json.Unmarshal(cursorW.Body.Bytes(), &cursor); err != nil {
		t.Fatal(err)
	}
	if !cursor.HasData || cursor.LatestBucket != base.UnixMilli() || cursor.LastCollectedAt != report.CollectedAt {
		t.Fatalf("cursor=%+v want has_data=true latest_bucket=%d last_collected_at=%d", cursor, base.UnixMilli(), report.CollectedAt)
	}

	// Wrong methods must return 405.
	badMethod := httptest.NewRequest(http.MethodPost, protocol.MetricsBackfillCursorPath, nil)
	badMethodW := httptest.NewRecorder()
	a.Handler().ServeHTTP(badMethodW, badMethod)
	if badMethodW.Code != http.StatusMethodNotAllowed {
		t.Fatalf("cursor POST=%d want 405", badMethodW.Code)
	}
	badMethod2 := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillPath, nil)
	badMethod2W := httptest.NewRecorder()
	a.Handler().ServeHTTP(badMethod2W, badMethod2)
	if badMethod2W.Code != http.StatusMethodNotAllowed {
		t.Fatalf("backfill GET=%d want 405", badMethod2W.Code)
	}

	// Send gzipped backfill batch for missing minutes 15:01 and 15:02.
	rxRate := 100.0
	txRate := 200.0
	payload := protocol.MetricsBackfillRequest{
		Epoch:     report.Epoch,
		SessionID: report.SessionID,
		BootID:    report.BootID,
		Samples: []protocol.MetricsBackfillSample{
			{CollectedAt: base.Add(1*time.Minute + 10*time.Second).UnixMilli(), CPUPercent: 15, RAMPercent: 40, SwapPercent: 5, DiskPercent: 20, Load1: 0.5, Load5: 0.4, Load15: 0.3, RXRate: &rxRate, TXRate: &txRate, RXBytes: 2000, TXBytes: 4000},
			{CollectedAt: base.Add(2*time.Minute + 10*time.Second).UnixMilli(), CPUPercent: 25, RAMPercent: 45, SwapPercent: 5, DiskPercent: 20, Load1: 0.6, Load5: 0.5, Load15: 0.4, RXRate: &rxRate, TXRate: &txRate, RXBytes: 3000, TXBytes: 6000},
		},
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	zipped := trafficGzip(t, plain)
	w := trafficPost(t, a, protocol.MetricsBackfillPath, token, "gzip", zipped, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("backfill status=%d body=%s", w.Code, w.Body.String())
	}
	var resp protocol.MetricsBackfillResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Accepted || resp.InsertedBuckets != 2 || resp.InsertedSamples != 2 {
		t.Fatalf("backfill resp=%+v", resp)
	}

	// Verify /api/v1/web/debug/traffic meters both endpoints accurately.
	page := qualityWebRequest(t, a, http.MethodGet, trafficDebugPath, "")
	if page.Code != http.StatusOK {
		t.Fatalf("debug traffic=%d %s", page.Code, page.Body.String())
	}
	var snapshot struct {
		Rows []trafficRow `json:"rows"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	var seenCursor, seenBackfill bool
	for _, row := range snapshot.Rows {
		if row.Route == "GET "+protocol.MetricsBackfillCursorPath && row.Client == "remote_agent" {
			seenCursor = row.Requests == 1 && row.Status2xx == 1
		}
		if row.Route == "POST "+protocol.MetricsBackfillPath && row.Client == "remote_agent" {
			seenBackfill = row.Requests == 1 && row.Status2xx == 1 &&
				row.RequestWireBytes == uint64(len(zipped)) &&
				row.RequestBodyBytes == uint64(len(plain)) &&
				row.ResponseBodyBytes == uint64(w.Body.Len())
		}
	}
	if !seenCursor || !seenBackfill {
		t.Fatalf("missing traffic debug entries: cursor=%v backfill=%v rows=%+v", seenCursor, seenBackfill, snapshot.Rows)
	}

	// Verify gzip limits, bad CRC, unsupported encoding, unknown JSON fields, and auth-before-gzip.
	badCRC := append([]byte(nil), zipped...)
	badCRC[len(badCRC)-8] ^= 1
	for _, tc := range []struct {
		name   string
		token  string
		coding string
		wire   []byte
		want   int
	}{
		{"over 1MiB decoded", token, "gzip", trafficGzip(t, bytes.Repeat([]byte(" "), protocol.MaxMetricsBackfillBytes+1)), http.StatusRequestEntityTooLarge},
		{"corrupt gzip", token, "gzip", []byte("not-gzip"), http.StatusBadRequest},
		{"bad crc", token, "gzip", badCRC, http.StatusBadRequest},
		{"unsupported encoding", token, "br", plain, http.StatusUnsupportedMediaType},
		{"unknown field", token, "", []byte(`{"epoch":1,"session_id":"s","boot_id":"b","extra":1,"samples":[]}`), http.StatusBadRequest},
		{"unauth before encoding", "bad-token", "br", plain, http.StatusUnauthorized},
		{"unauth before oversize gzip", "bad-token", "gzip", trafficGzip(t, bytes.Repeat([]byte(" "), protocol.MaxMetricsBackfillBytes+1)), http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := trafficPost(t, a, protocol.MetricsBackfillPath, tc.token, tc.coding, tc.wire, nil)
			if got.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", got.Code, tc.want, got.Body.String())
			}
		})
	}
}

func TestHABackfillV185AgentCompatibilityWithNewServer(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()

	// Simulate a v1.8.5 Agent that sends TrafficOfferHeader and decodes ReportResponse
	// using v1.8.5's ReportCapabilities (which does NOT have ha_backfill_v190).
	report := reportFor(id, 1)
	w := postWithHeaders(t, a, token, "/api/v1/report", report, map[string]string{protocol.TrafficOfferHeader: "1"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"ha_backfill_v190":true`) {
		t.Fatalf("new server did not advertise ha_backfill_v190: %s", w.Body.String())
	}
	// v1.8.5 Agent uses standard json.Unmarshal (ignoring unknown capability fields) and echoes revs.Caps.
	var v185Reply struct {
		Accepted     bool `json:"accepted"`
		Capabilities struct {
			TrafficV185 bool `json:"traffic_v185"`
		} `json:"capabilities"`
		Revs *protocol.ReportRevs `json:"revs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v185Reply); err != nil {
		t.Fatalf("v1.8.5 decoder failed: %v", err)
	}
	if !v185Reply.Accepted || !v185Reply.Capabilities.TrafficV185 || v185Reply.Revs == nil || v185Reply.Revs.Caps == "" {
		t.Fatalf("unexpected v1.8.5 reply: %+v", v185Reply)
	}

	// Second report with KnownRevsHeader elides capabilities cleanly just like v1.8.5.
	report.Sequence = 2
	w2 := postWithHeaders(t, a, token, "/api/v1/report", report, map[string]string{
		protocol.TrafficOfferHeader: "1",
		protocol.KnownRevsHeader:    v185Reply.Revs.Header(),
	})
	if w2.Code != http.StatusOK || strings.Contains(w2.Body.String(), `"capabilities"`) {
		t.Fatalf("second report should elide unchanged capabilities: %d %s", w2.Code, w2.Body.String())
	}
}

type staticCollectorFunc func(context.Context) (protocol.Report, error)

func (f staticCollectorFunc) Collect(ctx context.Context) (protocol.Report, error) {
	return f(ctx)
}

func TestHABackfillEndToEndNewAgentWithNewServer(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()

	var failMode atomic.Bool
	reportFailed := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			if r.URL.Path == "/api/v1/report" {
				select {
				case reportFailed <- struct{}{}:
				default:
				}
			}
			return
		}
		a.Handler().ServeHTTP(w, r)
	}))
	defer ts.Close()

	var clockMS atomic.Int64
	base := time.Now().Truncate(time.Minute).Add(-10 * time.Minute)
	clockMS.Store(base.Add(10 * time.Second).UnixMilli())
	a.now = func() time.Time { return time.UnixMilli(clockMS.Load()) }

	var rx atomic.Uint64
	rx.Store(1_000_000)
	runner, err := agent.NewWithReportCollector(agent.Config{
		ServerURL:         ts.URL,
		AgentID:           id,
		Token:             token,
		Interval:          40 * time.Millisecond,
		JobInterval:       time.Minute,
		Timeout:           2 * time.Second,
		AllowInsecureHTTP: true,
		StatePath:         filepath.Join(t.TempDir(), "state"),
	}, nil, staticCollectorFunc(func(context.Context) (protocol.Report, error) {
		n := rx.Add(10_000)
		return protocol.Report{
			Hostname:    "e2e-node",
			OS:          "debian 13",
			Arch:        "amd64",
			BootID:      "boot-e2e",
			Uptime:      100,
			CPUPercent:  22.5,
			RAMUsed:     400,
			RAMTotal:    1000,
			RAMPercent:  40,
			SwapUsed:    10,
			SwapTotal:   100,
			SwapPercent: 10,
			DiskUsed:    300,
			DiskTotal:   1000,
			DiskPercent: 30,
			Load1:       0.5,
			Load5:       0.4,
			Load15:      0.3,
			RXBytes:     n,
			TXBytes:     n / 2,
		}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	// Wait for first report to commit at base.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, ok, err := s.LatestMinuteMetricBucket(t.Context(), id)
		if err == nil && ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	firstBucket, ok, err := s.LatestMinuteMetricBucket(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("initial report never committed: ok=%v err=%v", ok, err)
	}

	// Simulate brief outage so Agent marks backfillNeeded, then recover.
	failMode.Store(true)
	select {
	case <-reportFailed:
	case <-time.After(5 * time.Second):
		t.Fatal("Agent did not send a report during the outage")
	}
	clockMS.Store(time.Now().UnixMilli())
	failMode.Store(false)

	// The meter updates after the handler returns, which can outlive the client reading the response.
	key := trafficKey{"GET " + protocol.MetricsBackfillCursorPath, "remote_agent"}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.httpTraffic.mu.Lock()
		observed := a.httpTraffic.rows[key].Status2xx > 0
		a.httpTraffic.mu.Unlock()
		if observed {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected a successful cursor request recorded after the outage, firstBucket=%d", firstBucket)
}

func TestHABackfillQualityStandbySnapshot3MinRollback(t *testing.T) {
	// Simulates switching Server to a 3-minute-old database snapshot:
	// - Primary and Standby share 12 minutes of history (00:00..12:00, 24 quality samples).
	// - Primary receives 3 more minutes (12:00..15:00, 6 more quality samples) while Standby stays at 12:00.
	// - On failover at 15:00, Standby cursor returns last_collected_at = 12:00.
	// - Replaying retained quality samples acked after (last_collected_at - 2m = 10:00) sends only
	//   10:00..15:00 (10 samples: 4 overlap deduplicated + 6 missing committed) and skips 00:00..10:00.
	base := time.Now().Truncate(time.Minute).Add(-20 * time.Minute)
	tmpDir := t.TempDir()
	primaryStore, err := storage.Open(t.Context(), filepath.Join(tmpDir, "primary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer primaryStore.Close()
	id, err := auth.NewID()
	if err != nil {
		t.Fatal(err)
	}
	token, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := primaryStore.AddAgent(t.Context(), id, "test", hash, base); err != nil {
		t.Fatal(err)
	}
	primaryApp, err := NewApp(primaryStore, 30*time.Second, nil, WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer primaryApp.Shutdown()

	now := base
	primaryApp.now = func() time.Time { return now }
	cfg := qualityServerConfig(t, primaryApp, primaryStore, id, token)

	snapPath := filepath.Join(tmpDir, "standby.db")

	type retainedSample struct {
		ackedWall int64
		sample    protocol.QualitySample
	}
	var retained []retainedSample
	reportSeq := uint64(2)
	sampleSeq := int64(1)

	postReport := func(app *App, at time.Time) {
		t.Helper()
		now = at
		r := userReport(id, reportSeq)
		reportSeq++
		r.CollectedAt = at.UnixMilli()
		w := postWithHeaders(t, app, token, "/api/v1/report", r, map[string]string{
			protocol.TrafficOfferHeader:     "1",
			protocol.QualityVersionHeader:   "2",
			protocol.QualitySemanticsHeader: protocol.QualityStagedSemantics,
			protocol.QualityTargetsHeader:   protocol.QualityTargetsUserV1,
			protocol.QualityObjectsHeader:   "1",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("report at %v: %d %s", at, w.Code, w.Body.String())
		}
	}
	postQuality := func(app *App, at time.Time, samples []protocol.QualitySample) protocol.QualityBatchResponse {
		t.Helper()
		now = at
		batch := protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: userReport(id, 1).SessionID, Samples: samples}
		wire, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		for k, v := range userHeaders {
			h.Set(k, v)
		}
		w := trafficPost(t, app, "/api/v1/agent/network-quality", token, "", wire, h)
		if w.Code != http.StatusOK {
			t.Fatalf("quality at %v: %d %s", at, w.Code, w.Body.String())
		}
		var ack protocol.QualityBatchResponse
		if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil {
			t.Fatal(err)
		}
		return ack
	}

	// Phase 1: 00:00..12:00 (24 quality samples, 1 every 30s).
	for i := 0; i < 24; i++ {
		at := base.Add(time.Duration(i+1) * 30 * time.Second)
		postReport(primaryApp, at)
		s := userTCPSample(t, cfg, "telecom", sampleSeq, at, 12.0, "success")
		sampleSeq++
		ack := postQuality(primaryApp, at, []protocol.QualitySample{s})
		if len(ack.Results) != 1 || ack.Results[0][2] != "committed" {
			t.Fatalf("phase1 ack=%+v", ack)
		}
		retained = append(retained, retainedSample{ackedWall: at.UnixMilli(), sample: s})
	}
	snapshotCollectedAt := base.Add(12 * time.Minute).UnixMilli()

	// Snapshot primaryStore at T=12m using SQLite BackupSnapshot.
	if _, err := primaryStore.BackupSnapshot(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}

	// Phase 2: 12:00..15:00 on Primary ONLY (6 more quality samples, missing from Standby snapshot).
	for i := 24; i < 30; i++ {
		at := base.Add(time.Duration(i+1) * 30 * time.Second)
		postReport(primaryApp, at)
		s := userTCPSample(t, cfg, "telecom", sampleSeq, at, 14.0, "success")
		sampleSeq++
		ack := postQuality(primaryApp, at, []protocol.QualitySample{s})
		if len(ack.Results) != 1 || ack.Results[0][2] != "committed" {
			t.Fatalf("phase2 ack=%+v", ack)
		}
		retained = append(retained, retainedSample{ackedWall: at.UnixMilli(), sample: s})
	}

	// Phase 3: Open Standby from the 3-minute-old snapshot at T=15:05.
	standbyStore, err := storage.Open(t.Context(), snapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer standbyStore.Close()
	standbyApp, err := NewApp(standbyStore, 30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer standbyApp.Shutdown()
	now = base.Add(15*time.Minute + 5*time.Second)
	standbyApp.now = func() time.Time { return now }

	// Fetch cursor BEFORE recovery report: must return last_collected_at == T=12:00!
	cursorReq := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillCursorPath, nil)
	cursorReq.Header.Set("Authorization", "Bearer "+token)
	cursorW := httptest.NewRecorder()
	standbyApp.Handler().ServeHTTP(cursorW, cursorReq)
	if cursorW.Code != http.StatusOK {
		t.Fatalf("standby cursor=%d %s", cursorW.Code, cursorW.Body.String())
	}
	var cursor protocol.MetricsBackfillCursorResponse
	if err := json.Unmarshal(cursorW.Body.Bytes(), &cursor); err != nil {
		t.Fatal(err)
	}
	if cursor.LastCollectedAt != snapshotCollectedAt {
		t.Fatalf("standby cursor last_collected_at=%d want %d", cursor.LastCollectedAt, snapshotCollectedAt)
	}

	// Recovery normal report at T=15:05.
	postReport(standbyApp, now)

	// Replay ONLY retained samples with ackedWall > cursor.LastCollectedAt - 2m (10:00).
	cutoff := cursor.LastCollectedAt - int64(2*time.Minute/time.Millisecond)
	var replaySamples []protocol.QualitySample
	for _, r := range retained {
		if r.ackedWall > cutoff {
			replaySamples = append(replaySamples, r.sample)
		}
	}
	// Expect 4 overlap (10:30, 11:00, 11:30, 12:00) + 6 missing (12:30..15:00) = 10 samples (skipping 20 older samples).
	if len(replaySamples) != 10 {
		t.Fatalf("replay count=%d want 10 (4 overlap + 6 missing)", len(replaySamples))
	}
	ack := postQuality(standbyApp, now, replaySamples)
	duplicates, committed := 0, 0
	for _, res := range ack.Results {
		switch res[2] {
		case "duplicate":
			duplicates++
		case "committed":
			committed++
		default:
			t.Fatalf("unexpected ack status %+v", res)
		}
	}
	if duplicates != 4 || committed != 6 {
		t.Fatalf("standby replay results: duplicates=%d committed=%d want 4/6", duplicates, committed)
	}
}

func TestHABackfillQualityStandbySnapshotMidReplayDisconnectRealStore(t *testing.T) {
	// End-to-end against real SQLite store + BackupSnapshot:
	// Standby is 3 minutes behind Primary with 80 quality samples in the replay window
	// (split across 2 real QualityBatchLimit=64 batches: 64 + 16).
	// Batch 1 commits, Batch 2 is interrupted (simulated disconnect), and a subsequent
	// resumed batch sends the remaining 16 samples -> all missing samples recovered with 0 duplicates.
	base := time.Now().Truncate(time.Minute).Add(-20 * time.Minute)
	tmpDir := t.TempDir()
	primaryStore, err := storage.Open(t.Context(), filepath.Join(tmpDir, "primary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer primaryStore.Close()
	id, err := auth.NewID()
	if err != nil {
		t.Fatal(err)
	}
	token, hash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := primaryStore.AddAgent(t.Context(), id, "test", hash, base); err != nil {
		t.Fatal(err)
	}
	primaryApp, err := NewApp(primaryStore, 30*time.Second, nil, WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer primaryApp.Shutdown()

	now := base
	primaryApp.now = func() time.Time { return now }
	cfg := qualityServerConfig(t, primaryApp, primaryStore, id, token)
	snapPath := filepath.Join(tmpDir, "standby-mid.db")

	var retained []protocol.QualitySample
	var retainedAckWall []int64
	reportSeq := uint64(2)
	sampleSeq := int64(1)

	postReport := func(app *App, at time.Time) {
		t.Helper()
		now = at
		r := userReport(id, reportSeq)
		reportSeq++
		r.CollectedAt = at.UnixMilli()
		w := postWithHeaders(t, app, token, "/api/v1/report", r, map[string]string{
			protocol.TrafficOfferHeader:     "1",
			protocol.QualityVersionHeader:   "2",
			protocol.QualitySemanticsHeader: protocol.QualityStagedSemantics,
			protocol.QualityTargetsHeader:   protocol.QualityTargetsUserV1,
			protocol.QualityObjectsHeader:   "1",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("report at %v: %d %s", at, w.Code, w.Body.String())
		}
	}
	postQuality := func(app *App, at time.Time, samples []protocol.QualitySample) protocol.QualityBatchResponse {
		t.Helper()
		now = at
		batch := protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: userReport(id, 1).SessionID, Samples: samples}
		wire, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		for k, v := range userHeaders {
			h.Set(k, v)
		}
		w := trafficPost(t, app, "/api/v1/agent/network-quality", token, "", wire, h)
		if w.Code != http.StatusOK {
			t.Fatalf("quality at %v: %d %s", at, w.Code, w.Body.String())
		}
		var ack protocol.QualityBatchResponse
		if err := json.Unmarshal(w.Body.Bytes(), &ack); err != nil {
			t.Fatal(err)
		}
		return ack
	}

	// Phase 1: 00:00..07:00 on Primary (84 samples, every 5s -> 2 batches of 42).
	for i := 1; i <= 84; i++ {
		at := base.Add(time.Duration(i) * 5 * time.Second)
		if i%12 == 0 {
			postReport(primaryApp, at)
		}
		s := userTCPSample(t, cfg, "telecom", sampleSeq, at, 12.0, "success")
		sampleSeq++
		retained = append(retained, s)
		retainedAckWall = append(retainedAckWall, at.UnixMilli())
	}
	postQuality(primaryApp, base.Add(7*time.Minute), retained[:42])
	postQuality(primaryApp, base.Add(7*time.Minute), retained[42:84])
	snapAt := base.Add(7 * time.Minute)
	if _, err := primaryStore.BackupSnapshot(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}

	// Phase 2: 07:00..10:00 on Primary only (36 more samples, plus 20 extra at 2s intervals = 56 missing samples
	// so total in [05:00..10:00] is 24 overlap + 56 missing = 80 samples > QualityBatchLimit 64!).
	var phase2 []protocol.QualitySample
	for i := 1; i <= 56; i++ {
		at := snapAt.Add(time.Duration(i) * 3 * time.Second)
		if i%10 == 0 || i == 56 {
			postReport(primaryApp, at)
		}
		s := userTCPSample(t, cfg, "telecom", sampleSeq, at, 15.0, "success")
		sampleSeq++
		retained = append(retained, s)
		retainedAckWall = append(retainedAckWall, at.UnixMilli())
		phase2 = append(phase2, s)
	}
	postQuality(primaryApp, snapAt.Add(3*time.Minute), phase2)

	// Phase 3: Open Standby from 3-minute-old snapshot at T=10:05.
	standbyStore, err := storage.Open(t.Context(), snapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer standbyStore.Close()
	standbyApp, err := NewApp(standbyStore, 30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer standbyApp.Shutdown()
	now = base.Add(10*time.Minute + 5*time.Second)
	standbyApp.now = func() time.Time { return now }

	// Fetch cursor BEFORE recovery report -> last_collected_at == 07:00.
	cursorReq := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillCursorPath, nil)
	cursorReq.Header.Set("Authorization", "Bearer "+token)
	cursorW := httptest.NewRecorder()
	standbyApp.Handler().ServeHTTP(cursorW, cursorReq)
	if cursorW.Code != http.StatusOK {
		t.Fatalf("standby cursor=%d %s", cursorW.Code, cursorW.Body.String())
	}
	var cursor protocol.MetricsBackfillCursorResponse
	if err := json.Unmarshal(cursorW.Body.Bytes(), &cursor); err != nil {
		t.Fatal(err)
	}
	if cursor.LastCollectedAt != snapAt.UnixMilli() {
		t.Fatalf("cursor last_collected_at=%d want %d", cursor.LastCollectedAt, snapAt.UnixMilli())
	}
	postReport(standbyApp, now)

	// Build replay window (ackedWall > 05:00) = 80 samples -> Batch 1 (64) + Batch 2 (16).
	cutoff := cursor.LastCollectedAt - int64(2*time.Minute/time.Millisecond)
	var window []protocol.QualitySample
	for i, s := range retained {
		if retainedAckWall[i] > cutoff {
			window = append(window, s)
		}
	}
	if len(window) != 80 {
		t.Fatalf("window=%d want 80", len(window))
	}
	// Batch 1 (64 samples: 24 duplicate + 40 committed).
	ack1 := postQuality(standbyApp, now, window[:protocol.QualityBatchLimit])
	dup1, com1 := 0, 0
	for _, res := range ack1.Results {
		if res[2] == "duplicate" {
			dup1++
		} else if res[2] == "committed" {
			com1++
		} else {
			t.Fatalf("batch1 unexpected ack: %+v", res)
		}
	}
	if dup1 != 24 || com1 != 40 {
		t.Fatalf("batch1 dup=%d com=%d want 24/40", dup1, com1)
	}

	// Simulate another normal report advancing Standby's last_collected_at to T=10:15 before Batch 2 resumes.
	now = base.Add(10*time.Minute + 15*time.Second)
	postReport(standbyApp, now)

	// Resumed Batch 2 (remaining 16 missing samples) commits cleanly with 0 duplicates.
	ack2 := postQuality(standbyApp, now, window[protocol.QualityBatchLimit:])
	com2 := 0
	for _, res := range ack2.Results {
		if res[2] != "committed" {
			t.Fatalf("batch2 expected committed, got %+v", res)
		}
		com2++
	}
	if com2 != 16 {
		t.Fatalf("batch2 committed=%d want 16", com2)
	}

	// Verify Standby SQLite has all 140 unique quality_raw rows and quality_minute SUM(count)==140 with 0 duplicates.
	db, err := sql.Open("sqlite", snapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var totalRaw, uniqueRaw, minuteSum int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*), COUNT(DISTINCT seq) FROM quality_raw WHERE agent_id=?`, id).Scan(&totalRaw, &uniqueRaw); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT COALESCE(SUM(count), 0) FROM quality_minute WHERE agent_id=?`, id).Scan(&minuteSum); err != nil {
		t.Fatal(err)
	}
	if totalRaw != 140 || uniqueRaw != 140 || minuteSum != 140 {
		t.Fatalf("standby quality counts raw=%d unique=%d minute_sum=%d want 140/140/140", totalRaw, uniqueRaw, minuteSum)
	}
}
