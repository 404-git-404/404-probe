package storage

import (
	"context"
	"database/sql"
	"time"
)

// TrafficPoint holds download and upload averages followed by download and
// upload peaks. All four values are bytes per second.
type TrafficPoint [4]int64

type TrafficPeak struct {
	Rate int64 `json:"rate"`
	At   int64 `json:"at"`
}

type TrafficBucket struct {
	Start       int64  `json:"start"`
	End         int64  `json:"end"`
	RXBytes     *int64 `json:"rx_bytes"`
	TXBytes     *int64 `json:"tx_bytes"`
	IncludesGap bool   `json:"includes_gap,omitempty"`
}

type TrafficRange struct {
	Start              int64           `json:"start"`
	End                int64           `json:"end"`
	First              int64           `json:"first"`
	ResolutionMS       int64           `json:"resolution_ms"`
	Points             []*TrafficPoint `json:"points"`
	RXTotal            *int64          `json:"rx_total"`
	TXTotal            *int64          `json:"tx_total"`
	RXPeak             *TrafficPeak    `json:"rx_peak"`
	TXPeak             *TrafficPeak    `json:"tx_peak"`
	VolumeResolutionMS int64           `json:"volume_resolution_ms"`
	VolumeBuckets      []TrafficBucket `json:"volume_buckets"`
}

func trafficVolumeGrid(start, end int64) (first, resolution int64, length int) {
	resolution = (24 * time.Hour).Milliseconds()
	if end-start <= (2 * time.Hour).Milliseconds() {
		resolution = (5 * time.Minute).Milliseconds()
	} else if end-start <= (48 * time.Hour).Milliseconds() {
		resolution = time.Hour.Milliseconds()
	}
	const beijing = int64(8 * time.Hour / time.Millisecond)
	first = (start+beijing)/resolution*resolution - beijing
	length = int((end - first + resolution - 1) / resolution)
	return
}

func (s *Store) TrafficRange(ctx context.Context, id string, start, end int64, now time.Time) (TrafficRange, error) {
	first, res, count, err := networkStatusGrid(start, end, now)
	if err != nil {
		return TrafficRange{}, err
	}
	volumeFirst, volumeRes, volumeCount := trafficVolumeGrid(start, end)
	out := TrafficRange{
		Start: start, End: end, First: first, ResolutionMS: res, Points: make([]*TrafficPoint, count),
		VolumeResolutionMS: volumeRes, VolumeBuckets: make([]TrafficBucket, volumeCount),
	}
	for i := range out.VolumeBuckets {
		at := volumeFirst + int64(i)*volumeRes
		out.VolumeBuckets[i] = TrafficBucket{Start: max(start, at), End: min(end, at+volumeRes)}
	}
	db := s.trafficRangeDB
	if db == nil {
		db = s.db
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := networkAgentExists(ctx, tx, id); err != nil {
		return out, err
	}
	if err := out.readMeasurements(ctx, tx, id, volumeFirst); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// The rate grid includes the minute overlapping Start. Counter totals have
// always used only rows at or after Start, so that overlapping minute must not
// supply the first counter delta. All series use one indexed minute scan.
const trafficRangeMeasurements = `WITH minutes AS MATERIALIZED (
	SELECT bucket, rx_rate_sum AS rx, tx_rate_sum AS tx, COALESCE(rate_samples,samples) AS n,
		LAG(bucket) OVER earlier AS previous,
		rx_total - LAG(rx_total) OVER earlier AS rx_diff,
		tx_total - LAG(tx_total) OVER earlier AS tx_diff
	FROM minute_metrics
	WHERE agent_id=?1 AND bucket>=?2 AND bucket<?3
	WINDOW earlier AS (ORDER BY bucket)
), rx_peak AS (
	SELECT bucket, rx/n AS rate FROM minutes WHERE n>0 ORDER BY rate DESC, bucket LIMIT 1
), tx_peak AS (
	SELECT bucket, tx/n AS rate FROM minutes WHERE n>0 ORDER BY rate DESC, bucket LIMIT 1
), volumes AS MATERIALIZED (
	SELECT (bucket-?7)/?8 AS slot,
		COUNT(*) AS samples,
		SUM(IIF(previous>=?6, rx_diff, 0)) AS raw_rx,
		SUM(IIF(previous>=?6, tx_diff, 0)) AS raw_tx,
		SUM(IIF(previous>=?6, MAX(0,rx_diff), 0)) AS down,
		SUM(IIF(previous>=?6, MAX(0,tx_diff), 0)) AS up,
		MAX(IIF(previous>=?6 AND (previous-?7)/?8<(bucket-?7)/?8 AND bucket-previous>300000, 1, 0)) AS gap
	FROM minutes WHERE bucket>=?6 GROUP BY 1
)
SELECT 0, (bucket-?4)/?5, CAST(ROUND(SUM(rx)/SUM(n)) AS INTEGER), CAST(ROUND(SUM(tx)/SUM(n)) AS INTEGER),
	CAST(ROUND(MAX(rx/n)) AS INTEGER), CAST(ROUND(MAX(tx/n)) AS INTEGER)
FROM minutes WHERE n>0 GROUP BY 2
UNION ALL
SELECT 1, 0,
	(SELECT CAST(ROUND(rate) AS INTEGER) FROM rx_peak), (SELECT bucket FROM rx_peak),
	(SELECT CAST(ROUND(rate) AS INTEGER) FROM tx_peak), (SELECT bucket FROM tx_peak)
UNION ALL
SELECT 2, slot, down, up, gap, NULL FROM volumes
UNION ALL
SELECT 3, 0, SUM(down), SUM(up), NULL, NULL FROM volumes
HAVING SUM(samples)>1 AND SUM(raw_rx)>=0 AND SUM(raw_tx)>=0`

func (out *TrafficRange) readMeasurements(ctx context.Context, tx *sql.Tx, id string, volumeFirst int64) error {
	startMinute := out.Start / qualityMinuteMS * qualityMinuteMS
	rows, err := tx.QueryContext(ctx, trafficRangeMeasurements, id, startMinute, out.End,
		out.First, out.ResolutionMS, out.Start, volumeFirst, out.VolumeResolutionMS)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, index int
		var a, b, c, d sql.NullInt64
		if err := rows.Scan(&kind, &index, &a, &b, &c, &d); err != nil {
			return err
		}
		switch kind {
		case 0:
			out.Points[index] = &TrafficPoint{a.Int64, b.Int64, c.Int64, d.Int64}
		case 1:
			if a.Valid {
				out.RXPeak = &TrafficPeak{Rate: a.Int64, At: b.Int64}
				out.TXPeak = &TrafficPeak{Rate: c.Int64, At: d.Int64}
			}
		case 2:
			point := &out.VolumeBuckets[index]
			point.RXBytes, point.TXBytes, point.IncludesGap = &a.Int64, &b.Int64, c.Int64 != 0
		case 3:
			out.RXTotal, out.TXTotal = &a.Int64, &b.Int64
		}
	}
	return rows.Err()
}
