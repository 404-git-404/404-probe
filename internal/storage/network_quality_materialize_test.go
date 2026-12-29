package storage

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestQualityMaterializationMatchesSynchronousWriter(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "deferred.db")
	s, agent, legacy, fixtureTime := qualityFixture(t, path)
	seam := fixtureTime.Truncate(24 * time.Hour).Add(24 * time.Hour)
	now := seam.Add(6 * time.Minute)
	capabilities := a1Capabilities()
	capabilities.Semantics = protocol.QualityStagedSemantics
	a1Report(t, s, agent, 2, seam.Add(-7*time.Hour), capabilities, "debian 13")
	cfg, err := s.UpdateQualityConfigV2(ctx, agent, a1LaneConfig(legacy.Revision), qualityTestResolver, seam.Add(-7*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	tcp := a1Target(t, cfg, "telecom", "ipv4", "tcp")
	icmp := a1Target(t, cfg, "telecom", "ipv4", "icmp")
	refPath := filepath.Join(t.TempDir(), "synchronous.db")
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", refPath); err != nil {
		t.Fatal(err)
	}
	ref, err := Open(ctx, refPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()

	epoch, session := int64(1), "quality_session"
	apply := func(samples []protocol.QualitySample, gaps []protocol.QualityGap, sampleState string, targets map[string]protocol.QualityTarget) {
		t.Helper()
		batch := protocol.QualityBatch{Version: 2, Epoch: strconv.FormatInt(epoch, 10), SessionID: session, Samples: samples, Gaps: gaps}
		ack, err := s.SaveQualityBatch(ctx, agent, batch, now)
		if err != nil || len(ack.Results) != len(samples) || len(ack.Gaps) != len(gaps) {
			t.Fatalf("upload: ack=%+v err=%v", ack, err)
		}
		tx, err := ref.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for i, sample := range samples {
			if ack.Results[i][2] != sampleState {
				t.Fatalf("sample %s: %v", sample.Sequence, ack.Results[i])
			}
			wire, err := json.Marshal(sample)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(wire)
			if err := referenceQualityRollupTx(ctx, tx, agent, epoch, session, 0, sample, targets[sample.TargetID], digest[:], len(wire)); err != nil {
				t.Fatal(err)
			}
		}
		for i, gap := range gaps {
			if ack.Gaps[i][2] != "committed" {
				t.Fatal(ack.Gaps[i])
			}
			if err := referenceQualityGapRollupTx(ctx, tx, agent, gap); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO quality_gaps(agent_id,epoch,session_id,start_at,end_at,reason)
				VALUES(?,?,?,?,?,?)`, agent, epoch, session, gap.Start, gap.End, gap.Reason); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	targets := map[string]protocol.QualityTarget{tcp.ID: tcp, icmp.ID: icmp}
	firstGap := protocol.QualityGap{Start: seam.Add(2 * time.Minute).UnixMilli(), End: seam.Add(3 * time.Minute).UnixMilli(), Reason: "queue_drop"}
	apply(nil, []protocol.QualityGap{firstGap}, "", targets)
	acrossDay := []protocol.QualitySample{
		a2TCP(tcp, cfg.Revision, 1, seam.Add(-55*time.Second), 10.13, "success"),
		a2TCP(tcp, cfg.Revision, 3, seam.Add(5*time.Second), 40.01, "success"),
		a2TCP(tcp, cfg.Revision, 2, seam.Add(-25*time.Second), 20.09, "success"),
	}
	apply(acrossDay, nil, "committed", targets)
	apply(acrossDay, nil, "duplicate", targets)
	apply([]protocol.QualitySample{
		a2Echo(icmp, cfg.Revision, 4, seam.Add(4*time.Minute+44*time.Second), []float64{30.07, -1, 80}),
		a2Echo(icmp, cfg.Revision, 5, seam.Add(5*time.Minute+14*time.Second), []float64{35.5, 45, 50}),
		a2TCP(tcp, cfg.Revision, 6, now.Add(-6*time.Hour+time.Second), 14.25, "success"),
		qualitySample(tcp, cfg.Revision, 7, seam.Add(-3*time.Minute), 5.25, "success"),
	}, nil, "committed", targets)
	apply(nil, []protocol.QualityGap{{Start: seam.UnixMilli(), End: seam.UnixMilli(), Reason: "restart"}}, "", targets)
	epoch, session = 2, "restarted_session"
	changeAt := now.Add(10 * time.Second)
	for _, store := range []*Store{s, ref} {
		report := validReport(agent, uint64(epoch), session, "restarted-boot", 1, 1, 1)
		report.NetworkQuality, report.NetworkQualityV2 = true, capabilities
		if _, accepted, _, err := store.ProcessReport(ctx, agent, report, changeAt); err != nil || !accepted {
			t.Fatalf("restart: %v %v", accepted, err)
		}
	}
	update := a1LaneConfig(cfg.Revision)
	update.Lanes[0].Port = 81
	next, err := s.UpdateQualityConfigV2(ctx, agent, update, qualityTestResolver, changeAt)
	if err != nil {
		t.Fatal(err)
	}
	refNext, err := ref.UpdateQualityConfigV2(ctx, agent, update, qualityTestResolver, changeAt)
	if err != nil {
		t.Fatal(err)
	}
	newTCP := a1Target(t, next, "telecom", "ipv4", "tcp")
	refTCP := a1Target(t, refNext, "telecom", "ipv4", "tcp")
	if newTCP.ID == tcp.ID || refTCP.ID != newTCP.ID {
		t.Fatalf("target identity on reconfiguration: old=%s changed=%s reference=%s", tcp.ID, newTCP.ID, refTCP.ID)
	}
	now = changeAt.Add(2 * time.Minute)
	targets[newTCP.ID] = newTCP
	failed := a2TCP(newTCP, next.Revision, 1, changeAt.Add(5*time.Second), 200, "refused")
	details, err := protocol.DecodeQualityDetails(failed.Details)
	if err != nil {
		t.Fatal(err)
	}
	details.ConnectTimeoutMS = protocol.QualityTCPDefaultTimeoutMS
	failed.Details = details.Encode()
	apply([]protocol.QualitySample{failed, a2Echo(icmp, next.Revision, 2, changeAt.Add(35*time.Second), []float64{15, 20, 30})},
		nil, "committed", targets)
	var coarse int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quality_buckets WHERE resolution<>60000`).Scan(&coarse); err != nil || coarse != 0 {
		t.Fatalf("upload wrote %d coarse buckets, err=%v", coarse, err)
	}
	card, err := s.QualityCardHistory(ctx, agent, tcp.ID, now)
	if err != nil || len(card.Groups) < 1 {
		t.Fatalf("immediate card: %+v err=%v", card, err)
	}
	fleet := func(store *Store) NetworkFleet {
		t.Helper()
		data, err := store.NetworkFleet(ctx, agent, "ipv4", "", now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), now, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := fleet(s)

	// Close after one day commits. The second day has only the durable mark.
	var first qualitySeriesDay
	if err := s.db.QueryRowContext(ctx, `SELECT series_id,day_start FROM quality_fleet_dirty ORDER BY day_start,series_id LIMIT 1`).Scan(&first.series, &first.day); err != nil {
		t.Fatal(err)
	}
	if consumed, n, err := s.refreshNetworkFleetBatch(ctx, []qualitySeriesDay{first}); err != nil || consumed != 1 || n != 1 {
		t.Fatalf("first day: consumed=%d refreshed=%d err=%v", consumed, n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, err := s.RefreshNetworkFleet(ctx); err != nil || n == 0 {
		t.Fatalf("recovery refresh: %d %v", n, err)
	}
	if after := fleet(s); !reflect.DeepEqual(before, after) {
		t.Fatal("fleet changed after materializing the committed minute data")
	}
	matchQualityBucketRows(t, s, ref, `SELECT series_id,resolution,bucket_start,data FROM quality_buckets ORDER BY 1,2,3`)

	// Build the reference overview directly from the synchronous hour rows.
	tx, err := ref.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	keys, err := tx.QueryContext(ctx, `SELECT series_id,day_start FROM quality_fleet_dirty`)
	if err != nil {
		t.Fatal(err)
	}
	var days []qualitySeriesDay
	for keys.Next() {
		var day qualitySeriesDay
		if err := keys.Scan(&day.series, &day.day); err != nil {
			keys.Close()
			t.Fatal(err)
		}
		days = append(days, day)
	}
	err = keys.Err()
	keys.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range days {
		if err := materializeNetworkFleetDay(ctx, tx, day); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"data", "last_data", "evening"} {
		matchQualityBucketRows(t, s, ref, `SELECT series_id,resolution,bucket_start,`+column+` FROM quality_fleet_rollups WHERE `+column+` IS NOT NULL ORDER BY 1,2,3`)
	}
}

func matchQualityBucketRows(t *testing.T, a, b *Store, query string) {
	t.Helper()
	read := func(s *Store) map[[3]int64]qualityBucketData {
		t.Helper()
		rows, err := s.db.QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := make(map[[3]int64]qualityBucketData)
		for rows.Next() {
			var key [3]int64
			var wire []byte
			if err := rows.Scan(&key[0], &key[1], &key[2], &wire); err != nil {
				t.Fatal(err)
			}
			bucket, err := qualityDecodeBucket(wire)
			if err != nil {
				t.Fatal(err)
			}
			out[key] = bucket
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got, want := read(a), read(b)
	if len(got) != len(want) {
		t.Errorf("%s: row count got %d want %d", query, len(got), len(want))
	}
	for key, v := range want {
		g, ok := got[key]
		if !ok {
			t.Errorf("%s: no row %v", query, key)
			continue
		}
		checkSum := func(got, want float64) {
			t.Helper()
			if math.Abs(got-want) > 8e-15*max(1, math.Abs(want)) {
				t.Errorf("%v: sum got %.17g want %.17g", key, got, want)
			}
		}
		checkSum(g.RTTSum, v.RTTSum)
		checkSum(g.JitterSum, v.JitterSum)
		g.RTTSum, g.JitterSum = v.RTTSum, v.JitterSum
		if !reflect.DeepEqual(g, v) {
			t.Errorf("%s: %v got %+v want %+v", query, key, g, v)
		}
	}
}

func TestQualityMaterializationSurvivesFailedRefreshAndRetention(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "pending.db")
	s, id, cfg, now := qualityFixture(t, path)
	target := cfg.Targets[0]
	sample := qualitySample(target, cfg.Revision, 1, now.Add(-time.Minute), 12.5, "success")
	if ack := qualitySave(t, s, id, now, sample); ack.Results[0][2] != "committed" {
		t.Fatal(ack)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A marker-deletion failure rolls back both coarse resolutions.
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_refresh BEFORE DELETE ON quality_fleet_dirty
		BEGIN SELECT RAISE(ABORT,'test refresh interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CleanupQualityBatch(ctx, now.Add(25*time.Hour)); err == nil {
		t.Fatal("cleanup ignored the failed refresh")
	}
	check := func(q string, want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRowContext(ctx, q).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: got %d, want %d: %v", q, count, want, err)
		}
	}
	check(`SELECT COUNT(*) FROM quality_buckets WHERE resolution=60000`, 1)
	check(`SELECT COUNT(*) FROM quality_buckets WHERE resolution<>60000`, 0)
	check(`SELECT COUNT(*) FROM quality_fleet_dirty`, 1)
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_refresh"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CleanupQualityBatch(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(`SELECT COUNT(*) FROM quality_buckets WHERE resolution=60000`, 0)
	check(`SELECT COUNT(*) FROM quality_buckets WHERE resolution<>60000`, 2)
	check(`SELECT COUNT(*) FROM quality_fleet_dirty`, 0)
	check(`SELECT COUNT(*) FROM quality_fleet_rollups`, 0) // Legacy v2 metrics have no overview.
	b := s1Bucket(t, s, target.ID, qualityHourMS, sample.StartedAt)
	if b.Stats.Count != 1 || b.RTTSum != 12.5 {
		t.Fatal(b)
	}
	var integrity string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity: %s %v", integrity, err)
	}
}

func TestQualityMaterializationWithUploadBackupRotationAndDeletion(t *testing.T) {
	ctx := t.Context()
	s, id, cfg, now := qualityFixture(t, filepath.Join(t.TempDir(), "live.db"))
	target := cfg.Targets[0]
	initial := qualitySample(target, cfg.Revision, 1, now.Add(-3*time.Minute), 25, "success")
	if ack := qualitySave(t, s, id, now, initial); ack.Results[0][2] != "committed" {
		t.Fatal(ack)
	}
	snapshot := filepath.Join(t.TempDir(), "before-refresh.db")
	version, err := s.BackupSnapshot(ctx, snapshot)
	if err != nil || version != 57 {
		t.Fatalf("snapshot: version=%d err=%v", version, err)
	}
	restored, err := Open(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if n, err := restored.RefreshNetworkFleet(ctx); err != nil || n != 1 {
		t.Fatalf("refresh restored mark: %d %v", n, err)
	}
	initialHour := s1Bucket(t, restored, target.ID, qualityHourMS, initial.StartedAt)
	if initialHour.Stats.Count != 1 {
		t.Fatal(initialHour)
	}

	newSample := qualitySample(target, cfg.Revision, 2, now.Add(-time.Minute), 50, "success")
	refresh := make(chan error, 1)
	go func() {
		_, err := s.RefreshNetworkFleet(ctx)
		refresh <- err
	}()
	if ack := qualitySave(t, s, id, now, newSample); ack.Results[0][2] != "committed" {
		t.Fatal(ack)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if raw, _, err := qualityRotateTx(ctx, tx, id, false, newSample.StartedAt); err != nil || raw != 1 {
		t.Fatalf("rotate raw before aggregation: count=%d err=%v", raw, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-refresh; err != nil {
		t.Fatal(err)
	}
	b := s1Bucket(t, s, target.ID, qualityHourMS, newSample.StartedAt)
	if b.Stats.Count != 2 || b.RTTSum != 75 {
		t.Fatal(b)
	}
	third := qualitySample(target, cfg.Revision, 3, now.Add(-time.Second), 40, "success")
	if ack := qualitySave(t, s, id, now, third); ack.Results[0][2] != "committed" {
		t.Fatal(ack)
	}
	var name string
	if err := s.db.QueryRowContext(ctx, "SELECT name FROM agents WHERE id=?", id).Scan(&name); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := s.RefreshNetworkFleet(ctx)
		refresh <- err
	}()
	if err := s.DeleteOfflineAgent(ctx, id, name, now.Add(time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := <-refresh; err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM quality_fleet_dirty) +
		(SELECT COUNT(*) FROM quality_buckets) + (SELECT COUNT(*) FROM quality_fleet_rollups)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("deletion left %d rows: %v", left, err)
	}
	if len(s.qualityRollupHours) != 0 {
		t.Fatal("deletion left obsolete hour hints")
	}
}
