package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"404-probe/internal/protocol"
)

type qualitySeriesDay struct {
	series, day int64
}

// Bit zero represents the first UTC hour. The database owns the queue.
// A missing mask makes the worker check all source hours on that day.
type qualityDirtyHours map[qualitySeriesDay]uint32

func (h qualityDirtyHours) mark(series, at int64) {
	day := at / networkFleetDayMS * networkFleetDayMS
	h[qualitySeriesDay{series, day}] |= 1 << ((at - day) / qualityHourMS)
}

func (s *Store) commitQualityRollupTx(ctx context.Context, tx *sql.Tx, dirty qualityDirtyHours) error {
	if len(dirty) == 0 {
		return tx.Commit()
	}
	s.qualityRollupMu.Lock()
	defer s.qualityRollupMu.Unlock()
	for key, hours := range dirty {
		result, err := tx.ExecContext(ctx, `INSERT INTO quality_fleet_dirty(series_id,day_start) VALUES(?,?)
			ON CONFLICT DO NOTHING`, key.series, key.day)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			if known, ok := s.qualityRollupHours[key]; ok {
				hours |= known
			} else {
				// The existing marker can have work from before startup.
				hours = (1 << 24) - 1
			}
		}
		dirty[key] = hours
	}
	// Both worker and upload acquire the writer before the mutex. The worker
	// cannot see this commit and mistake an older mask for the committed one.
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.qualityRollupHours == nil {
		s.qualityRollupHours = make(qualityDirtyHours)
	}
	for key, hours := range dirty {
		s.qualityRollupHours[key] = hours
	}
	return nil
}

type qualityMinuteGroup struct {
	hour qualityBucketData
	five [12]qualityBucketData
}

func (g *qualityMinuteGroup) add(hour, at int64, minute qualityBucketData) {
	if g.hour.Histogram == nil {
		g.hour = qualityNewBucket()
	}
	qualityMergeBucket(&g.hour, minute)
	five := &g.five[(at-hour)/(5*qualityMinuteMS)]
	if five.Histogram == nil {
		*five = qualityNewBucket()
	}
	qualityMergeBucket(five, minute)
}

func readQualityMinuteHour(ctx context.Context, tx *sql.Tx, series, hour int64) (qualityMinuteGroup, error) {
	var out qualityMinuteGroup
	rows, err := tx.QueryContext(ctx, `SELECT bucket_start,data FROM quality_buckets
		WHERE series_id=? AND resolution=60000 AND bucket_start>=? AND bucket_start<? ORDER BY bucket_start`,
		series, hour, hour+qualityHourMS)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		var wire []byte
		if err := rows.Scan(&at, &wire); err != nil {
			return out, err
		}
		b, err := qualityDecodeBucket(wire)
		if err != nil {
			return out, err
		}
		out.add(hour, at, b)
	}
	return out, rows.Err()
}

func readQualityBucketGaps(ctx context.Context, tx *sql.Tx, agent string, start, end int64) ([]protocol.QualityGap, error) {
	rows, err := tx.QueryContext(ctx, `SELECT start_at,end_at FROM quality_gaps WHERE agent_id=?
		AND start_at<? AND end_at>=? AND reason NOT LIKE 'storage_pruned:%'`, agent, end, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []protocol.QualityGap
	for rows.Next() {
		var gap protocol.QualityGap
		if err := rows.Scan(&gap.Start, &gap.End); err != nil {
			return nil, err
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}

func materializeQualityHoursTx(ctx context.Context, tx *sql.Tx, key qualitySeriesDay, agent string, hours uint32) error {
	gaps, err := readQualityBucketGaps(ctx, tx, agent, key.day, key.day+networkFleetDayMS)
	if err != nil {
		return err
	}
	for i := range 24 {
		if hours != 0 && hours&(1<<i) == 0 {
			continue
		}
		at := key.day + int64(i)*qualityHourMS
		group, err := readQualityMinuteHour(ctx, tx, key.series, at)
		if err != nil {
			return err
		}
		if group.hour.Histogram == nil {
			continue
		}
		if err := saveQualityMaterializedBucket(ctx, tx, key.series, at, qualityHourMS, group.hour, gaps); err != nil {
			return err
		}
		for j, bucket := range group.five {
			if bucket.Histogram == nil {
				continue
			}
			if err := saveQualityMaterializedBucket(ctx, tx, key.series, at+int64(j)*5*qualityMinuteMS, 5*qualityMinuteMS, bucket, gaps); err != nil {
				return err
			}
		}
	}
	return nil
}

func setQualityBucketGaps(b *qualityBucketData, at, resolution int64, gaps []protocol.QualityGap) {
	b.Gaps = 0
	for _, gap := range gaps {
		if qualityGapOverlaps(at, at+resolution, gap) {
			b.Gaps = 1
			break
		}
	}
}

func saveQualityMaterializedBucket(ctx context.Context, tx *sql.Tx, series, at, resolution int64, b qualityBucketData, gaps []protocol.QualityGap) error {
	setQualityBucketGaps(&b, at, resolution, gaps)
	wire, err := qualityEncodeBucket(b)
	if err != nil {
		return err
	}
	var prior []byte
	err = tx.QueryRowContext(ctx, `SELECT data FROM quality_buckets WHERE series_id=? AND resolution=? AND bucket_start=?`, series, resolution, at).Scan(&prior)
	if err == nil {
		if bytes.Equal(prior, wire) {
			return nil
		}
		old, err := qualityDecodeBucket(prior)
		if err != nil {
			return err
		}
		if old.Stats.Count > b.Stats.Count {
			slog.Warn("retain larger network quality bucket", "series", series, "start", at,
				"resolution", resolution, "retained", old.Stats.Count, "rebuilt", b.Stats.Count)
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO quality_buckets VALUES(?,?,?,?)
		ON CONFLICT(series_id,resolution,bucket_start) DO UPDATE SET data=excluded.data`, series, resolution, at, wire)
	return err
}
