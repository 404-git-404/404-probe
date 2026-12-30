package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	fleet := func(store *Store, window time.Duration) NetworkFleet {
		t.Helper()
		data, err := store.NetworkFleet(ctx, agent, "ipv4", "", now.Add(-window).UnixMilli(), now.UnixMilli(), now, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// Recent samples within the last ten minutes are visible immediately before
	// periodic rollups run; older backfills appear once materialized.
	recentBefore := fleet(s, 10*time.Minute)

	// Close after one day commits. The second day has only the durable mark.
	var first qualitySeriesDay
	if err := s.db.QueryRowContext(ctx, `SELECT series_id,day_start FROM quality_fleet_dirty ORDER BY day_start,series_id LIMIT 1`).Scan(&first.series, &first.day); err != nil {
		t.Fatal(err)
	}
	if consumed, n, err := s.refreshNetworkFleetBatch(ctx, []qualitySeriesDay{first}, nil); err != nil || consumed != 1 || n != 1 {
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
	if recentAfter := fleet(s, 10*time.Minute); !reflect.DeepEqual(recentBefore, recentAfter) {
		t.Fatal("recent 10-minute fleet changed after materializing committed minute data")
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
	if err != nil || version != currentSchemaVersion {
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

func TestQualityMaterializationRetentionBoundaryRestartNoWarnSpam(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "boundary.db")
	s, id, cfg, fixtureNow := qualityFixture(t, path)
	target := cfg.Targets[0]
	day1 := fixtureNow.Truncate(24 * time.Hour).Add(24 * time.Hour)
	seq := int64(1)
	for m := range 60 {
		at := day1.Add(2*time.Hour + time.Duration(m)*time.Minute + 15*time.Second)
		sample := qualitySample(target, cfg.Revision, seq, at, 20.0+float64(m%5), "success")
		seq++
		if ack := qualitySave(t, s, id, at.Add(time.Second), sample); ack.Results[0][2] != "committed" {
			t.Fatalf("minute %d: %v", m, ack)
		}
	}
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	// Prune leading minutes 02:00..02:31 of day1 while keeping 02:32..02:59.
	day2 := day1.Add(24*time.Hour + 2*time.Hour + 32*time.Minute)
	for {
		_, more, err := s.CleanupQualityBatch(ctx, day2)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	// Backfill a valid sample (<6h old) on day1 so day1 is dirty across restart.
	lateAt := day1.Add(22*time.Hour + 10*time.Second)
	late := qualitySample(target, cfg.Revision, seq, lateAt, 33.0, "success")
	if ack := qualitySave(t, s, id, day2, late); ack.Results[0][2] != "committed" {
		t.Fatalf("late: %v", ack)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "retain larger network quality bucket") {
		t.Fatalf("unexpected retention-boundary warning:\n%s", buf.String())
	}
	hour02 := s1Bucket(t, s, target.ID, qualityHourMS, day1.Add(2*time.Hour).UnixMilli())
	if hour02.Stats.Count != 60 {
		t.Fatalf("hour 02:00 count = %d, want 60", hour02.Stats.Count)
	}
	five0230 := s1Bucket(t, s, target.ID, 5*qualityMinuteMS, day1.Add(2*time.Hour+30*time.Minute).UnixMilli())
	if five0230.Stats.Count != 5 {
		t.Fatalf("5m 02:30 count = %d, want 5", five0230.Stats.Count)
	}
	hour22 := s1Bucket(t, s, target.ID, qualityHourMS, day1.Add(22*time.Hour).UnixMilli())
	if hour22.Stats.Count != 1 {
		t.Fatalf("hour 22:00 count = %d, want 1", hour22.Stats.Count)
	}

	// An unexpected larger coarse bucket whose FirstTime is NOT before the
	// earliest retained minute still logs a warning, bounded per refresh pass.
	buf.Reset()
	inflated := hour22
	inflated.Stats.Count = 50
	wire, err := qualityEncodeBucket(inflated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE quality_buckets SET data=? WHERE resolution IN (300000,3600000) AND bucket_start=?`,
		wire, day1.Add(22*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO quality_fleet_dirty(series_id,day_start)
		SELECT id,? FROM quality_series`, day1.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	logs := buf.String()
	if strings.Count(logs, "retain larger network quality bucket") != 1 || !strings.Contains(logs, "suppressed=1") {
		t.Fatalf("expected one detailed warning and one summary line, got:\n%s", logs)
	}
}

func TestQualityMaterializationRandomizedMatchesReference(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			testQualityMaterializationRandomizedSeed(t, seed)
		})
	}
}

func testQualityMaterializationRandomizedSeed(t *testing.T, seed uint64) {
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(seed, seed*31+7))
	path := filepath.Join(t.TempDir(), "deferred.db")
	s, agent, legacy, fixtureTime := qualityFixture(t, path)
	seam := fixtureTime.Truncate(24 * time.Hour).Add(24 * time.Hour)
	capabilities := a1Capabilities()
	capabilities.Semantics = protocol.QualityStagedSemantics
	a1Report(t, s, agent, 2, seam.Add(-7*time.Hour), capabilities, "debian 13")
	cfg, err := s.UpdateQualityConfigV2(ctx, agent, a1LaneConfig(legacy.Revision), qualityTestResolver, seam.Add(-7*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	tcp1 := a1Target(t, cfg, "telecom", "ipv4", "tcp")
	icmp1 := a1Target(t, cfg, "telecom", "ipv4", "icmp")
	refPath := filepath.Join(t.TempDir(), "ref.db")
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", refPath); err != nil {
		t.Fatal(err)
	}
	ref, err := Open(ctx, refPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()

	targets := map[string]protocol.QualityTarget{tcp1.ID: tcp1, icmp1.ID: icmp1}
	epoch, session := int64(1), "quality_session"
	var seq int64
	now := seam.Add(25 * time.Minute)

	apply := func(samples []protocol.QualitySample, gaps []protocol.QualityGap, at time.Time) {
		t.Helper()
		batch := protocol.QualityBatch{Version: 2, Epoch: strconv.FormatInt(epoch, 10), SessionID: session, Samples: samples, Gaps: gaps}
		ack, err := s.SaveQualityBatch(ctx, agent, batch, at)
		if err != nil {
			t.Fatalf("upload: %v", err)
		}
		tx, err := ref.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for i, sample := range samples {
			state := ack.Results[i][2]
			if state != "committed" && state != "duplicate" {
				t.Fatalf("sample %d (%s): %v", i, sample.Sequence, ack.Results[i])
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
			state := ack.Gaps[i][2]
			if state != "committed" && state != "duplicate" {
				t.Fatalf("gap %d: %v", i, ack.Gaps[i])
			}
			if state == "duplicate" {
				continue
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

	// Build a pool of samples spanning UTC midnight, 5m/1h edges, and 5h backfill.
	var pool []protocol.QualitySample
	offsets := []time.Duration{-5 * time.Hour, -2 * time.Hour, -12 * time.Minute, -5 * time.Minute, -2 * time.Minute, -45 * time.Second, -15 * time.Second, 15 * time.Second, 45 * time.Second, 4 * time.Minute, 6 * time.Minute, 18 * time.Minute, 21 * time.Minute}
	for _, base := range offsets {
		for k := range 3 {
			at := seam.Add(base + time.Duration(k*30)*time.Second)
			if at.After(now) {
				continue
			}
			seq++
			rtt := 10.0 + float64(rng.IntN(200))*0.13
			switch rng.IntN(5) {
			case 0:
				sample := a2TCP(tcp1, cfg.Revision, seq, at, rtt, "success")
				if rng.IntN(2) == 0 {
					d, _ := protocol.DecodeQualityDetails(sample.Details)
					d.ConnectTimeoutMS = protocol.QualityTCPDefaultTimeoutMS
					sample.Details = d.Encode()
				}
				pool = append(pool, sample)
			case 1:
				sample := a2TCP(tcp1, cfg.Revision, seq, at, rtt, "timeout")
				d, _ := protocol.DecodeQualityDetails(sample.Details)
				d.ConnectTimeoutMS = protocol.QualityTCPDefaultTimeoutMS
				sample.Details = d.Encode()
				pool = append(pool, sample)
			case 2:
				pool = append(pool, a2Echo(icmp1, cfg.Revision, seq, at, []float64{rtt, -1, rtt + 5.25}))
			case 3:
				pool = append(pool, qualitySample(tcp1, cfg.Revision, seq, at, rtt, "success"))
			default:
				sample := a2TCP(tcp1, cfg.Revision, seq, at, rtt, "success")
				sample.ResolvedIP = "198.51.100.2"
				pool = append(pool, sample)
			}
		}
	}
	rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	if len(pool) > 4 {
		pool = append(pool, pool[0], pool[len(pool)/2])
	}
	gaps := []protocol.QualityGap{
		{Start: seam.Add(-90 * time.Second).UnixMilli(), End: seam.Add(30 * time.Second).UnixMilli(), Reason: "queue_drop"},
		{Start: seam.Add(5 * time.Minute).UnixMilli(), End: seam.Add(5 * time.Minute).UnixMilli(), Reason: "restart"},
		{Start: seam.Add(-5*time.Hour + 2*time.Minute).UnixMilli(), End: seam.Add(-5*time.Hour + 4*time.Minute).UnixMilli(), Reason: "unknown_gap"},
	}
	apply(nil, gaps[:1], now)
	mid := len(pool) / 2
	apply(pool[:mid], nil, now)
	// Interleave a partial refresh and simulated restart mid-stream.
	if _, _, err := s.RefreshNetworkFleetBudget(ctx, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	apply(pool[mid:], gaps[1:], now)

	// Reconfigure target and restart Agent session, then upload recent samples.
	epoch, session = 2, "rand_s2"
	changeAt := now.Add(time.Minute)
	for _, store := range []*Store{s, ref} {
		report := validReport(agent, uint64(epoch), session, "boot-2", 1, 1, 1)
		report.NetworkQuality, report.NetworkQualityV2 = true, capabilities
		if _, accepted, _, err := store.ProcessReport(ctx, agent, report, changeAt); err != nil || !accepted {
			t.Fatalf("restart: %v %v", accepted, err)
		}
	}
	update := a1LaneConfig(cfg.Revision)
	update.Lanes[0].Port = 8081
	next, err := s.UpdateQualityConfigV2(ctx, agent, update, qualityTestResolver, changeAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ref.UpdateQualityConfigV2(ctx, agent, update, qualityTestResolver, changeAt); err != nil {
		t.Fatal(err)
	}
	tcp2 := a1Target(t, next, "telecom", "ipv4", "tcp")
	targets[tcp2.ID] = tcp2
	now = changeAt.Add(3 * time.Minute)
	var afterChange []protocol.QualitySample
	for k := range 4 {
		at := changeAt.Add(time.Duration(k*30+10) * time.Second)
		sample := a2TCP(tcp2, next.Revision, int64(k+1), at, 18.5+float64(k), "success")
		d, _ := protocol.DecodeQualityDetails(sample.Details)
		d.ConnectTimeoutMS = protocol.QualityTCPDefaultTimeoutMS
		sample.Details = d.Encode()
		afterChange = append(afterChange, sample)
	}
	apply(afterChange, nil, now)

	// Check immediate reads BEFORE RefreshNetworkFleet match reference:
	// 1) 1-hour card / 5m rollup synthesized from 1m buckets matches ref's synchronous 5m buckets.
	windowStart := now.UnixMilli()/300000*300000 - 11*300000
	windowEnd := now.UnixMilli()/300000*300000 + 300000 - 1
	cardBefore := make(map[string]QualityHistoryRollup, 3)
	for _, targetID := range []string{tcp1.ID, tcp2.ID, icmp1.ID} {
		gotCard, err := s.QualityCardHistory(ctx, agent, targetID, now)
		if err != nil {
			t.Fatal(err)
		}
		cardBefore[targetID] = gotCard
		got5m, err := s.qualityReadBuckets(ctx, agent, targetID, qualityMinuteMS, 300000, windowStart, windowEnd)
		if err != nil {
			t.Fatal(err)
		}
		want5m, err := ref.qualityStoredBuckets(ctx, agent, targetID, 300000, windowStart, windowEnd)
		if err != nil {
			t.Fatal(err)
		}
		gaps, err := s.qualityStoredGaps(ctx, agent, windowStart, windowEnd)
		if err != nil {
			t.Fatal(err)
		}
		if len(got5m) != len(want5m) {
			t.Fatalf("5m semantics count for %s: got %d want %d", targetID, len(got5m), len(want5m))
		}
		for sem, wantByTime := range want5m {
			gotByTime := got5m[sem]
			if len(gotByTime) != len(wantByTime) {
				t.Fatalf("5m buckets for %s/%s: got %d want %d", targetID, sem, len(gotByTime), len(wantByTime))
			}
			for at, wantB := range wantByTime {
				gotB, ok := gotByTime[at]
				if !ok {
					t.Fatalf("missing 5m bucket %s/%s/%d", targetID, sem, at)
				}
				setQualityBucketGaps(&gotB, at, 300000, gaps)
				if math.Abs(gotB.RTTSum-wantB.RTTSum) > 8e-15*max(1, math.Abs(wantB.RTTSum)) ||
					math.Abs(gotB.JitterSum-wantB.JitterSum) > 8e-15*max(1, math.Abs(wantB.JitterSum)) {
					t.Fatalf("5m sum mismatch %s/%s/%d: got (%g,%g) want (%g,%g)", targetID, sem, at, gotB.RTTSum, gotB.JitterSum, wantB.RTTSum, wantB.JitterSum)
				}
				gotB.RTTSum, gotB.JitterSum = wantB.RTTSum, wantB.JitterSum
				if !reflect.DeepEqual(gotB, wantB) {
					t.Fatalf("5m bucket mismatch %s/%s/%d:\ngot  %+v\nwant %+v", targetID, sem, at, gotB, wantB)
				}
			}
		}
	}
	gotHist, err := s.NetworkHistory(ctx, agent, NetworkLine{"telecom", "ipv4", "tcp"}, now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), now)
	if err != nil {
		t.Fatal(err)
	}
	wantHist, err := ref.NetworkHistory(ctx, agent, NetworkLine{"telecom", "ipv4", "tcp"}, now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotHist, wantHist) {
		t.Fatalf("immediate 24h NetworkHistory mismatch:\ngot  %+v\nwant %+v", gotHist, wantHist)
	}

	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	for targetID, before := range cardBefore {
		after, err := s.QualityCardHistory(ctx, agent, targetID, now)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("QualityCardHistory changed after refresh for %s", targetID)
		}
	}
	matchQualityBucketRows(t, s, ref, `SELECT series_id,resolution,bucket_start,data FROM quality_buckets ORDER BY 1,2,3`)

	tx, err := ref.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT series_id,day_start FROM quality_fleet_dirty`)
	if err != nil {
		t.Fatal(err)
	}
	var days []qualitySeriesDay
	for rows.Next() {
		var d qualitySeriesDay
		if err := rows.Scan(&d.series, &d.day); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		days = append(days, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range days {
		if err := materializeNetworkFleetDay(ctx, tx, day); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM quality_fleet_dirty`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"data", "last_data", "evening"} {
		matchQualityBucketRows(t, s, ref, `SELECT series_id,resolution,bucket_start,`+column+` FROM quality_fleet_rollups WHERE `+column+` IS NOT NULL ORDER BY 1,2,3`)
	}
	gotFleet, err := s.NetworkFleet(ctx, agent, "ipv4", "", now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wantFleet, err := ref.NetworkFleet(ctx, agent, "ipv4", "", now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli(), now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Reference DB bypasses SaveQualityBatch's clock-estimate table.
	gotFleet.Machines[0].QualityClockOffsetMS, wantFleet.Machines[0].QualityClockOffsetMS = nil, nil
	gotFleet.Machines[0].QualityClockSkewed, wantFleet.Machines[0].QualityClockSkewed = false, false
	if !reflect.DeepEqual(gotFleet, wantFleet) {
		gotJSON, _ := json.Marshal(gotFleet)
		wantJSON, _ := json.Marshal(wantFleet)
		t.Fatalf("24h NetworkFleet mismatch after refresh:\ngot  %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestRefreshNetworkFleetBudgetAndConcurrentUpload(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "budget.db")
	s, id, cfg, now := qualityFixture(t, path)
	target := cfg.Targets[0]
	sample := qualitySample(target, cfg.Revision, 1, now.Add(-time.Minute), 15.5, "success")
	if ack := qualitySave(t, s, id, now, sample); ack.Results[0][2] != "committed" {
		t.Fatal(ack)
	}
	var series int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM quality_series LIMIT 1`).Scan(&series); err != nil {
		t.Fatal(err)
	}
	baseDay := now.Truncate(24 * time.Hour)
	for i := 1; i <= 40; i++ {
		day := baseDay.Add(-time.Duration(i) * 24 * time.Hour).UnixMilli()
		if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO quality_fleet_dirty(series_id,day_start) VALUES(?,?)`, series, day); err != nil {
			t.Fatal(err)
		}
	}
	n, more, err := s.RefreshNetworkFleetBudget(ctx, time.Nanosecond)
	if err != nil || n == 0 || !more {
		t.Fatalf("budgeted pass: refreshed=%d more=%t err=%v", n, more, err)
	}
	for i := 1; i <= 40; i++ {
		day := baseDay.Add(-time.Duration(i) * 24 * time.Hour).UnixMilli()
		if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO quality_fleet_dirty(series_id,day_start) VALUES(?,?)`, series, day); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var uploads atomic.Int32
	refreshDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 5 {
			u := qualitySample(target, cfg.Revision, int64(10+i), now.Add(-time.Duration(5-i)*time.Second), 20+float64(i), "success")
			if ack := qualitySave(t, s, id, now, u); ack.Results[0][2] != "committed" {
				t.Errorf("concurrent upload %d: %v", i, ack)
				return
			}
			uploads.Add(1)
		}
	}()
	go func() {
		_, err := s.RefreshNetworkFleet(ctx)
		refreshDone <- err
	}()
	wg.Wait()
	if err := <-refreshDone; err != nil {
		t.Fatal(err)
	}
	if uploads.Load() != 5 {
		t.Fatalf("uploads=%d, want 5", uploads.Load())
	}
	if _, err := s.RefreshNetworkFleet(ctx); err != nil {
		t.Fatal(err)
	}
	var dirtyLeft int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quality_fleet_dirty`).Scan(&dirtyLeft); err != nil || dirtyLeft != 0 {
		t.Fatalf("dirty left=%d err=%v", dirtyLeft, err)
	}
}
