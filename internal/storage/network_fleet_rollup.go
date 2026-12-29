package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"404-probe/internal/protocol"
)

const (
	networkFleetShortMS     = 3 * qualityHourMS
	networkFleetDayMS       = 24 * qualityHourMS
	networkFleetMaxStale    = 10 * time.Minute
	networkFleetBatchSeries = 16
	networkFleetBatchWork   = 20 * time.Millisecond
)

func migrateNetworkFleet43Tx(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE quality_fleet_rollups (
			series_id INTEGER NOT NULL REFERENCES quality_series(id) ON DELETE CASCADE,
			resolution INTEGER NOT NULL CHECK(resolution IN (10800000,86400000)),
			bucket_start INTEGER NOT NULL,data BLOB NOT NULL,evening BLOB,
			last_start INTEGER NOT NULL,last_data BLOB NOT NULL,
			PRIMARY KEY(series_id,resolution,bucket_start)
		) WITHOUT ROWID`,
		`CREATE TABLE quality_fleet_dirty (
			series_id INTEGER NOT NULL REFERENCES quality_series(id) ON DELETE CASCADE,
			day_start INTEGER NOT NULL,
			dirty_since INTEGER NOT NULL DEFAULT (CAST(unixepoch('subsec')*1000 AS INTEGER)),
			PRIMARY KEY(series_id,day_start)
		) WITHOUT ROWID`,
		`CREATE INDEX quality_fleet_dirty_order ON quality_fleet_dirty(dirty_since,series_id,day_start)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO quality_fleet_dirty(series_id,day_start)
		SELECT DISTINCT b.series_id,b.bucket_start/86400000*86400000 FROM quality_series s
		CROSS JOIN quality_buckets b ON b.series_id=s.id AND b.resolution=3600000
		WHERE s.semantics=?`, protocol.QualityStagedSemantics); err != nil {
		return err
	}
	for _, event := range []struct{ name, action, row string }{
		{"quality_fleet_hour_insert", "INSERT", "NEW"},
		{"quality_fleet_hour_update", "UPDATE OF data", "NEW"},
		{"quality_fleet_hour_delete", "DELETE", "OLD"},
	} {
		stmt := fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON quality_buckets
			WHEN %s.resolution=3600000 AND EXISTS (
				SELECT 1 FROM quality_series WHERE id=%s.series_id AND semantics='%s'
			) BEGIN
				INSERT INTO quality_fleet_dirty(series_id,day_start)
				VALUES(%s.series_id,%s.bucket_start/%d*%d) ON CONFLICT DO NOTHING;
			END`, event.name, event.action, event.row, event.row, protocol.QualityStagedSemantics,
			event.row, event.row, networkFleetDayMS, networkFleetDayMS)
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(43,?)`, time.Now().UnixMilli())
	return err
}

type networkFleetRollup struct {
	whole, evening qualityBucketData
	lastAt         int64
	lastWire       []byte
}

func (r *networkFleetRollup) add(at int64, bucket qualityBucketData, wire []byte, daily bool) {
	if r.whole.Histogram == nil {
		r.whole = qualityNewBucket()
	}
	qualityMergeBucket(&r.whole, bucket)
	if daily && networkEvening(at) {
		if r.evening.Histogram == nil {
			r.evening = qualityNewBucket()
		}
		qualityMergeBucket(&r.evening, bucket)
	}
	r.lastAt, r.lastWire = at, wire
}

// RefreshNetworkFleet processes the markers present at the start of this pass.
// Series-days share a bounded transaction, releasing the writer between batches.
func (s *Store) RefreshNetworkFleet(ctx context.Context) (int, error) {
	total, _, err := s.refreshNetworkFleet(ctx, 0, 0)
	return total, err
}

// RefreshNetworkFleetBudget bounds a catch-up pass by wall-clock budget,
// stopping cleanly between committed batches and reporting whether more
// markers remain.
func (s *Store) RefreshNetworkFleetBudget(ctx context.Context, budget time.Duration) (int, bool, error) {
	return s.refreshNetworkFleet(ctx, 0, budget)
}

func (s *Store) refreshNetworkFleet(ctx context.Context, expiringBefore int64, budget time.Duration) (int, bool, error) {
	started := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT d.series_id,d.day_start FROM quality_fleet_dirty d
		WHERE ?=0 OR (d.day_start<? AND EXISTS (
			SELECT 1 FROM quality_buckets b WHERE b.series_id=d.series_id AND b.resolution=60000
			AND b.bucket_start>=d.day_start AND b.bucket_start<MIN(d.day_start+86400000,?)
		)) ORDER BY d.dirty_since,d.series_id,d.day_start`, expiringBefore, expiringBefore, expiringBefore)
	if err != nil {
		return 0, false, err
	}
	var keys []qualitySeriesDay
	for rows.Next() {
		var key qualitySeriesDay
		if err := rows.Scan(&key.series, &key.day); err != nil {
			rows.Close()
			return 0, false, err
		}
		keys = append(keys, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, false, err
	}
	if expiringBefore == 0 {
		// Deleting an Agent can cascade its markers before the worker sees
		// them. Keep hints only for markers in the current writer snapshot.
		s.qualityRollupMu.Lock()
		active := make(qualityDirtyHours, min(len(keys), len(s.qualityRollupHours)))
		for _, key := range keys {
			if hours, ok := s.qualityRollupHours[key]; ok {
				active[key] = hours
			}
		}
		s.qualityRollupHours = active
		s.qualityRollupMu.Unlock()
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	var warn qualityRetainWarn
	defer warn.flush()
	total := 0
	for len(keys) != 0 {
		consumed, refreshed, err := s.refreshNetworkFleetBatch(ctx, keys, &warn)
		if err != nil {
			return total, len(keys) != 0, err
		}
		total += refreshed
		keys = keys[consumed:]
		if budget > 0 && len(keys) != 0 && time.Since(started) >= budget {
			return total, true, nil
		}
	}
	return total, false, nil
}

// Time the work after obtaining the writer and leave time for the commit.
// Completing a series-day and deleting its marker share the transaction.
func (s *Store) refreshNetworkFleetBatch(ctx context.Context, keys []qualitySeriesDay, warn *qualityRetainWarn) (int, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	started := time.Now()
	defer tx.Rollback()
	s.qualityRollupMu.Lock()
	defer s.qualityRollupMu.Unlock()
	var consumed, refreshed int
	for _, key := range keys[:min(networkFleetBatchSeries, len(keys))] {
		updated, err := s.materializeNetworkFleetSeriesDay(ctx, tx, key, warn)
		if err != nil {
			return 0, 0, err
		}
		consumed++
		if updated {
			refreshed++
		}
		if time.Since(started) >= networkFleetBatchWork {
			break
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	for _, key := range keys[:consumed] {
		delete(s.qualityRollupHours, key)
	}
	return consumed, refreshed, nil
}

func (s *Store) materializeNetworkFleetSeriesDay(ctx context.Context, tx *sql.Tx, key qualitySeriesDay, warn *qualityRetainWarn) (bool, error) {
	var agent, semantics string
	err := tx.QueryRowContext(ctx, `SELECT s.agent_id,s.semantics FROM quality_fleet_dirty d
		JOIN quality_series s ON s.id=d.series_id WHERE d.series_id=? AND d.day_start=?`, key.series, key.day).Scan(&agent, &semantics)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := materializeQualityHoursTx(ctx, tx, key, agent, s.qualityRollupHours[key], warn); err != nil {
		return false, err
	}
	if semantics == protocol.QualityStagedSemantics || semantics == protocol.QualityTCPLossSemantics {
		if err := materializeNetworkFleetDay(ctx, tx, key); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM quality_fleet_dirty WHERE series_id=? AND day_start=?`, key.series, key.day)
	return err == nil, err
}

func materializeNetworkFleetDay(ctx context.Context, tx *sql.Tx, key qualitySeriesDay) error {
	rows, err := tx.QueryContext(ctx, `SELECT bucket_start,data FROM quality_buckets
		WHERE series_id=? AND resolution=3600000 AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start`,
		key.series, key.day, key.day+networkFleetDayMS)
	if err != nil {
		return err
	}
	var day [1 + networkFleetDayMS/networkFleetShortMS]networkFleetRollup
	for rows.Next() {
		var at int64
		var wire []byte
		if err := rows.Scan(&at, &wire); err != nil {
			rows.Close()
			return err
		}
		b, err := qualityDecodeBucket(wire)
		if err != nil {
			rows.Close()
			return err
		}
		day[0].add(at, b, wire, true)
		day[1+(at-key.day)/networkFleetShortMS].add(at, b, wire, false)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for i, rollup := range day {
		width, start := networkFleetDayMS, key.day
		if i > 0 {
			width, start = networkFleetShortMS, key.day+int64(i-1)*networkFleetShortMS
		}
		if rollup.lastWire == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM quality_fleet_rollups WHERE series_id=? AND resolution=? AND bucket_start=?`, key.series, width, start); err != nil {
				return err
			}
			continue
		}
		wire, err := qualityEncodeBucket(rollup.whole)
		if err != nil {
			return err
		}
		var evening []byte
		if rollup.evening.Stats.Count > 0 {
			evening, err = qualityEncodeBucket(rollup.evening)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO quality_fleet_rollups(series_id,resolution,bucket_start,data,evening,last_start,last_data)
			VALUES(?,?,?,?,?,?,?) ON CONFLICT(series_id,resolution,bucket_start) DO UPDATE SET
			data=excluded.data,evening=excluded.evening,last_start=excluded.last_start,last_data=excluded.last_data
			WHERE data IS NOT excluded.data OR evening IS NOT excluded.evening
				OR last_start IS NOT excluded.last_start OR last_data IS NOT excluded.last_data`,
			key.series, width, start, wire, evening, rollup.lastAt, rollup.lastWire); err != nil {
			return err
		}
	}
	return nil
}
