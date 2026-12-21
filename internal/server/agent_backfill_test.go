package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/agent"
	"404-probe/internal/protocol"
)

func TestAgentMetricsBackfillEndpointsAuthGzipAndTrafficMeter(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return base.Add(10 * time.Minute) }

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

	// Cursor GET before recovery report returns 15:00:00.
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
	if !cursor.HasData || cursor.LatestBucket != base.UnixMilli() {
		t.Fatalf("cursor=%+v want has_data=true latest_bucket=%d", cursor, base.UnixMilli())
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
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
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
	time.Sleep(150 * time.Millisecond)
	clockMS.Store(time.Now().UnixMilli())
	failMode.Store(false)
	time.Sleep(250 * time.Millisecond)

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Verify server received cursor request after outage and traffic meter recorded it.
	rows := a.httpTraffic.rows
	if rows[trafficKey{"GET " + protocol.MetricsBackfillCursorPath, "remote_agent"}].Requests == 0 {
		t.Fatalf("expected cursor request after outage, firstBucket=%d rows=%+v", firstBucket, rows)
	}
}
