package server

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func fleetDataApp(t *testing.T, now time.Time) (*App, *storage.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet.db")
	s, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a, err := NewApp(s, 30*time.Second, nil, WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Shutdown)
	a.now = func() time.Time { return now }
	return a, s, path
}

func TestFleetDataRoutes(t *testing.T) {
	now := time.Date(2026, 11, 22, 13, 47, 15, 0, time.UTC)
	a, s, _ := fleetDataApp(t, now)
	id, _, err := seedNetworkStatusTemplate(t.Context(), s, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{trafficFleetPath + "?window=24h", networkFleetPath + "?view=curves&window=24h"} {
		anonymous := httptest.NewRecorder()
		a.Handler().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "https://probe.test"+url, nil))
		if anonymous.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: %d", url, anonymous.Code)
		}
		if res := webAgentResponse(t, a, http.MethodGet, url); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), id) {
			t.Fatalf("%s: %d %s", url, res.Code, res.Body)
		}
	}
	for _, url := range []string{trafficFleetPath, trafficFleetPath + "?window=2h", trafficFleetPath + "?window=24h&agent_id=" + id, networkFleetPath + "?view=curve&window=24h"} {
		if res := webAgentResponse(t, a, http.MethodGet, url); res.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", url, res.Code)
		}
	}
}

// TestFleetDataTimings measures the reads of a 28-device page with 30 days of
// history. Set V230_FLEET=1; it writes 1.2 million minute rows.
func TestFleetDataTimings(t *testing.T) {
	if os.Getenv("V230_FLEET") != "1" {
		t.Skip("set V230_FLEET=1 for the 28-device, 30-day timing fixture")
	}
	const devices = 28
	now := time.Date(2026, 11, 22, 13, 47, 15, 0, time.UTC)
	a, s, path := fleetDataApp(t, now)
	id, token, err := seedNetworkStatusTemplate(t.Context(), s, now)
	if err != nil {
		t.Fatal(err)
	}
	// The seeder copies one real hourly bucket to every line: upload one.
	cfg := qualityServerConfig(t, a, s, id, token)
	var samples []protocol.QualitySample
	for i := range 12 {
		at := now.Add(time.Duration(30*i+2) * time.Second)
		sample := userTCPSample(t, cfg, "telecom", int64(1+i), at, float64(40+i)*1.25, "success")
		sample.DurationMS += 10
		sample.FinishedAt += 10
		samples = append(samples, sample)
	}
	a.now = func() time.Time { return now.Add(6 * time.Minute) }
	upload := postAgentUpgrade(t, a, token, "/api/v1/agent/network-quality", protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: "session", Samples: samples})
	if upload.Code != http.StatusOK {
		t.Fatalf("seed batch: %d %s", upload.Code, upload.Body)
	}
	a.now = func() time.Time { return now }
	if _, err := s.RefreshNetworkFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedNetworkStatusFleet(t, path, id, now, devices)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`WITH RECURSIVE stamp(at) AS (VALUES(?1) UNION ALL SELECT at+60000 FROM stamp WHERE at+60000<=?2)
		INSERT OR IGNORE INTO minute_metrics(agent_id,bucket,samples,rate_samples,rx_rate_sum,tx_rate_sum,rx_total,tx_total,cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum)
		SELECT a.id,stamp.at,6,6,abs(random())%100000,abs(random())%50000,stamp.at/10,stamp.at/20,0,0,0,0,0,0,0 FROM agents a CROSS JOIN stamp`,
		now.Add(-30*24*time.Hour).UnixMilli()/60000*60000, now.UnixMilli()/60000*60000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshNetworkFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	measure := func(name, url string, limit time.Duration) {
		t.Helper()
		var elapsed []time.Duration
		var size int
		// The first read warms the page cache; the four after it are the hot reads.
		for range 5 {
			start := time.Now()
			res := webAgentResponse(t, a, http.MethodGet, url)
			elapsed = append(elapsed, time.Since(start))
			if res.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, res.Code, res.Body)
			}
			size = res.Body.Len()
		}
		hot := slices.Clone(elapsed[1:])
		slices.Sort(hot)
		t.Logf("%s first=%s hot median=%s max=%s body=%d", name, elapsed[0], hot[len(hot)/2], hot[len(hot)-1], size)
		if limit > 0 && hot[len(hot)/2] > limit {
			t.Errorf("%s: hot read over %s", name, limit)
		}
	}
	for _, window := range []string{"1h", "24h", "7d", "30d"} {
		measure("curves-"+window, networkFleetPath+"?view=curves&family=ipv4&protocol=tcp&window="+window, 500*time.Millisecond)
		measure("traffic-"+window, trafficFleetPath+"?window="+window, 500*time.Millisecond)
	}
	measure("fleet-card-1h", networkFleetPath+"?view=card&family=ipv4&protocol=tcp&window=1h", 0)

	// One round of the page: every device's configuration and card, 40 reads to a batch.
	rows, err := db.Query(`SELECT id FROM agents ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for rows.Next() {
		var agent string
		if err := rows.Scan(&agent); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, webAgentPathPrefix+agent+"/network-quality/v4/config", webAgentPathPrefix+agent+"/network-quality/v5/card?family=ipv4")
	}
	rows.Close()
	var rounds []time.Duration
	size, packed := 0, 0
	for range 5 {
		var spent time.Duration
		size, packed = 0, 0
		// The page sends its two batches one after the other at worst.
		for batch := range slices.Chunk(paths, 40) {
			start := time.Now()
			res := webAgentResponse(t, a, http.MethodGet, "/api/v1/web/batch?"+url.Values{"p": batch}.Encode())
			spent += time.Since(start)
			var out []webBatchResult
			if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &out) != nil || len(out) != len(batch) {
				t.Fatalf("batch: %d %.200s", res.Code, res.Body)
			}
			for _, item := range out {
				if item.Status != http.StatusOK {
					t.Fatalf("batch item: %d %.300s", item.Status, item.Body)
				}
			}
			size += res.Body.Len()
			var buffer bytes.Buffer
			gz := gzip.NewWriter(&buffer)
			gz.Write(res.Body.Bytes())
			gz.Close()
			packed += buffer.Len()
		}
		rounds = append(rounds, spent)
	}
	slices.Sort(rounds)
	t.Logf("one round of %d reads: median=%s max=%s bytes=%d gzip=%d", len(paths), rounds[2], rounds[4], size, packed)
	if rounds[2] > time.Second {
		t.Errorf("one round over a second")
	}
}
