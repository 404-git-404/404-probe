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

	header := map[string]string{protocol.TrafficOfferHeader: "1", protocol.BackfillHeader: "1"}
	send := func(sequence uint64, at time.Time, headers map[string]string) (protocol.ReportResponse, string) {
		t.Helper()
		a.now = func() time.Time { return at }
		report := reportFor(id, sequence)
		report.CollectedAt = at.UnixMilli()
		report.BootID = "boot-1"
		report.RXBytes = 1000 * sequence
		report.TXBytes = 2000 * sequence
		w := postWithHeaders(t, a, token, "/api/v1/report", report, headers)
		if w.Code != http.StatusOK {
			t.Fatalf("report %d: %d %s", sequence, w.Code, w.Body.String())
		}
		return decodeReportResponse(t, w), w.Body.String()
	}

	// No earlier record: nothing to say, even when asked.
	response, body := send(1, base.Add(10*time.Second), header)
	if !response.Capabilities.HABackfillV190 || !response.Capabilities.TrafficV185 {
		t.Fatalf("expected ha_backfill_v190 and traffic_v185: %+v", response.Capabilities)
	}
	if strings.Contains(body, "backfill_since") {
		t.Fatalf("first report: %s", body)
	}
	// Not asked: the reply keeps its old shape.
	if _, body = send(2, base.Add(20*time.Second), map[string]string{protocol.TrafficOfferHeader: "1"}); strings.Contains(body, "backfill_since") {
		t.Fatalf("unasked report: %s", body)
	}
	// Asked: the collected_at this report replaced.
	response, _ = send(3, base.Add(8*time.Minute+10*time.Second), header)
	if response.BackfillSince != base.Add(20*time.Second).UnixMilli() {
		t.Fatalf("backfill_since=%d want %d", response.BackfillSince, base.Add(20*time.Second).UnixMilli())
	}
	a.httpTraffic.reset(a.now())

	// The cursor request is gone.
	for _, path := range []string{protocol.MetricsBackfillPath + "/cursor"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, req)
		if w.Code == http.StatusOK {
			t.Fatalf("GET %s=%d", path, w.Code)
		}
	}
	badMethod := httptest.NewRequest(http.MethodGet, protocol.MetricsBackfillPath, nil)
	badMethodW := httptest.NewRecorder()
	a.Handler().ServeHTTP(badMethodW, badMethod)
	if badMethodW.Code != http.StatusMethodNotAllowed {
		t.Fatalf("backfill GET=%d want 405", badMethodW.Code)
	}

	// Send the missing minutes 15:01 and 15:02, gzipped.
	payload := protocol.MetricsBackfillRequest{
		Epoch:     1,
		SessionID: reportFor(id, 1).SessionID,
		AgentNow:  a.now().UnixMilli(),
		Minutes: []protocol.MetricsBackfillMinute{
			{Bucket: base.Add(time.Minute).UnixMilli(), Samples: 1, CPUSum: 15, RAMSum: 40, RXRateSum: 100, TXRateSum: 200, RateSamples: 1, RXDelta: 500, TXDelta: 1000},
			{Bucket: base.Add(2 * time.Minute).UnixMilli(), Samples: 2, CPUSum: 50, RAMSum: 90, RXDelta: 500, TXDelta: 1000},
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
	if resp != (protocol.MetricsBackfillResponse{Accepted: true, InsertedBuckets: 2, InsertedSamples: 3}) {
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
	var seenBackfill bool
	for _, row := range snapshot.Rows {
		if row.Route == "POST "+protocol.MetricsBackfillPath && row.Client == "remote_agent" {
			seenBackfill = row.Requests == 1 && row.Status2xx == 1 &&
				row.RequestWireBytes == uint64(len(zipped)) &&
				row.RequestBodyBytes == uint64(len(plain)) &&
				row.ResponseBodyBytes == uint64(w.Body.Len())
		}
	}
	if !seenBackfill {
		t.Fatalf("missing traffic debug entry: rows=%+v", snapshot.Rows)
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
		{"over 256KiB decoded", token, "gzip", trafficGzip(t, bytes.Repeat([]byte(" "), protocol.MaxMetricsBackfillBytes+1)), http.StatusRequestEntityTooLarge},
		{"corrupt gzip", token, "gzip", []byte("not-gzip"), http.StatusBadRequest},
		{"bad crc", token, "gzip", badCRC, http.StatusBadRequest},
		{"unsupported encoding", token, "br", plain, http.StatusUnsupportedMediaType},
		{"unknown field", token, "", []byte(`{"epoch":1,"session_id":"s","agent_now":1,"extra":1,"minutes":[]}`), http.StatusBadRequest},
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

// postRecovery sends the report that asks for backfill_since.
func postRecovery(t *testing.T, app *App, token, id string, sequence uint64, at time.Time) int64 {
	t.Helper()
	app.now = func() time.Time { return at }
	r := userReport(id, sequence)
	r.CollectedAt = at.UnixMilli()
	w := postWithHeaders(t, app, token, "/api/v1/report", r, map[string]string{
		protocol.TrafficOfferHeader:     "1",
		protocol.BackfillHeader:         "1",
		protocol.QualityVersionHeader:   "2",
		protocol.QualitySemanticsHeader: protocol.QualityStagedSemantics,
		protocol.QualityTargetsHeader:   protocol.QualityTargetsUserV1,
		protocol.QualityObjectsHeader:   "1",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("recovery report: %d %s", w.Code, w.Body.String())
	}
	return decodeReportResponse(t, w).BackfillSince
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
	recovered := make(chan int64, 1)
	var reports atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/backfill/cursor") {
			t.Error("the Agent asked for a cursor")
		}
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
		if r.URL.Path != "/api/v1/report" {
			a.Handler().ServeHTTP(w, r)
			return
		}
		asked := r.Header.Get(protocol.BackfillHeader) == "1"
		reply := httptest.NewRecorder()
		a.Handler().ServeHTTP(reply, r)
		for name, values := range reply.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(reply.Code)
		_, _ = w.Write(reply.Body.Bytes())
		reports.Add(1)
		if asked && reply.Code == http.StatusOK {
			var response protocol.ReportResponse
			if err := json.Unmarshal(reply.Body.Bytes(), &response); err != nil {
				t.Error(err)
			}
			select {
			case recovered <- response.BackfillSince:
			default:
			}
		}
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

	// Two replies, so the Agent has certainly learned the capability.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && reports.Load() < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	if reports.Load() < 2 {
		t.Fatal("initial reports never committed")
	}
	select {
	case since := <-recovered:
		t.Fatalf("asked for backfill_since without a failure: %d", since)
	default:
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

	select {
	case since := <-recovered:
		if since < base.UnixMilli() || since > time.Now().UnixMilli() {
			t.Fatalf("backfill_since=%d", since)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no report asked for backfill_since after the outage")
	}
}

func TestHABackfillQualityStandbySnapshot3MinRollback(t *testing.T) {
	// Simulates switching Server to a 3-minute-old database snapshot:
	// - Primary and Standby share 12 minutes of history (00:00..12:00, 24 quality samples).
	// - Primary receives 3 more minutes (12:00..15:00, 6 more quality samples) while Standby stays at 12:00.
	// - On failover at 15:00, the Standby reply carries backfill_since = 12:00.
	// - Replaying retained quality samples acked after (backfill_since - 2m = 10:00) sends only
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

	// The recovery report's reply names the collected_at it replaced: T=12:00.
	since := postRecovery(t, standbyApp, token, id, reportSeq, now)
	reportSeq++
	if since != snapshotCollectedAt {
		t.Fatalf("standby backfill_since=%d want %d", since, snapshotCollectedAt)
	}

	// Replay ONLY retained samples with ackedWall > backfill_since - 2m (10:00).
	cutoff := since - int64(2*time.Minute/time.Millisecond)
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

	since := postRecovery(t, standbyApp, token, id, reportSeq, now)
	reportSeq++
	if since != snapAt.UnixMilli() {
		t.Fatalf("backfill_since=%d want %d", since, snapAt.UnixMilli())
	}

	// Build replay window (ackedWall > 05:00) = 80 samples -> Batch 1 (64) + Batch 2 (16).
	cutoff := since - int64(2*time.Minute/time.Millisecond)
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
