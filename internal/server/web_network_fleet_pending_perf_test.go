package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestNetworkFleetPendingUploadsTiming(t *testing.T) {
	if os.Getenv("S3A_SYNTHETIC") != "1" {
		t.Skip("set S3A_SYNTHETIC=1 for the 30-device fleet pending-upload timing fixture")
	}
	for _, hour := range []int{4, 23} {
		networkFleetPendingTiming(t, hour)
	}
}

func networkFleetPendingTiming(t *testing.T, hour int) {
	ctx := context.Background()
	now := time.Date(2026, 11, 22, hour, 47, 15, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "s.db")
	s, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := NewApp(s, 30*time.Second, nil, WithWebAuthentication(WebAuthenticationConfig{PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test"}))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown()
	a.now = func() time.Time { return now }
	id, token, err := seedNetworkStatusTemplate(ctx, s, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg := qualityServerConfig(t, a, s, id, token)
	var samples []protocol.QualitySample
	for i := range 12 {
		at := now.Add(time.Duration(30*i+2) * time.Second)
		x := userTCPSample(t, cfg, "telecom", int64(1+i), at, float64(40+i)*1.25, "success")
		x.DurationMS += 10
		x.FinishedAt += 10
		samples = append(samples, x)
	}
	a.now = func() time.Time { return now.Add(6 * time.Minute) }
	w := postAgentUpgrade(t, a, token, "/api/v1/agent/network-quality", protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: "session", Samples: samples})
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	a.now = func() time.Time { return now }
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ex := func(q string, args ...any) {
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e, q)
		}
	}
	var wire, mwire []byte
	if err := db.QueryRow(`SELECT data FROM quality_buckets WHERE resolution=3600000 LIMIT 1`).Scan(&wire); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT data FROM quality_buckets WHERE resolution=60000 LIMIT 1`).Scan(&mwire); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 30; i++ {
		x := fmt.Sprintf("%032x", i)
		ex(`INSERT INTO agents(id,name,token_hash,created_at,updated_at) VALUES(?,?,?,?,?)`, x, x, x, now.Add(-31*24*time.Hour).UnixMilli(), now.UnixMilli())
	}
	ex(`INSERT INTO quality_config(agent_id,revision,enabled,ipv6,choices,updated_at,objects_configured) SELECT id,0,0,0,'[]',created_at,1 FROM agents WHERE true ON CONFLICT(agent_id) DO UPDATE SET objects_configured=1`)
	for i, slot := range networkTimingSlots()[:3] {
		ex(`INSERT INTO quality_slot_settings(agent_id,slot,kind,region,isp,host,port,slot_enabled,ipv4_tcp,ipv4_icmp,ipv6_tcp,ipv6_icmp,updated_revision,position,show_on_card)
			SELECT id,?1,'custom','x',?1,'synthetic.example',443,1,1,1,1,1,0,?2,1 FROM agents WHERE true ON CONFLICT(agent_id,slot) DO UPDATE SET position=excluded.position`, slot, i)
		for _, proto := range []string{"tcp", "icmp"} {
			lane := slot + "/ipv4/" + proto
			ex(`INSERT INTO quality_targets(id,agent_id,fingerprint,payload,created_at) SELECT id||?,id,?,json_object('slot',?,'family','ipv4','protocol',?,'host','synthetic.example','source','user'),created_at FROM agents`, lane, lane, slot, proto)
		}
	}
	ex(`INSERT OR IGNORE INTO quality_series(agent_id,target_id,semantics) SELECT agent_id,id,? FROM quality_targets`, protocol.QualityStagedSemantics)
	for _, r := range [][2]int64{{60000, 1440}, {300000, 2016}, {3600000, 720}} {
		edge := now.UnixMilli() / r[0] * r[0]
		d := wire
		if r[0] == 60000 {
			d = mwire
		}
		ex(`WITH RECURSIVE stamp(at) AS (VALUES(?1) UNION ALL SELECT at+?2 FROM stamp WHERE at+?2<?3) INSERT OR IGNORE INTO quality_buckets SELECT s.id,?2,stamp.at,?4 FROM quality_series s CROSS JOIN stamp`, edge-r[1]*r[0], r[0], edge+r[0], d)
	}
	for {
		n, err := s.RefreshNetworkFleet(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	run := func(name string) {
		u := networkFleetPath + "?view=card&family=ipv4&protocol=tcp&" + fmt.Sprintf("start=%d&end=%d", now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli())
		var el []time.Duration
		for range 5 {
			st := time.Now()
			resp := webAgentResponse(t, a, http.MethodGet, u)
			el = append(el, time.Since(st))
			if resp.Code != 200 {
				t.Fatal(resp.Code, resp.Body)
			}
			var out storage.NetworkFleet
			if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || len(out.Machines) != 30 || len(out.Machines[0].Lines) != 3 {
				t.Fatalf("unexpected fleet response: machines=%d err=%v", len(out.Machines), err)
			}
		}
		sort.Slice(el, func(i, j int) bool { return el[i] < el[j] })
		t.Logf("UTC %02d:47 %s min=%s median=%s max=%s", hour, name, el[0], el[2], el[4])
	}
	run("idle (no uploads pending)")
	ex(`INSERT INTO quality_fleet_dirty(series_id,day_start) SELECT id,? FROM quality_series WHERE true ON CONFLICT DO NOTHING`, now.UnixMilli()/86400000*86400000)
	run("live (today marked)")
}
