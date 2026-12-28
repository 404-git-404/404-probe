package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// TrafficPoint holds download and upload averages followed by download and
// upload peaks. All four values are bytes per second.
type TrafficPoint [4]int64

type TrafficPeak struct {
	Rate int64 `json:"rate"`
	At   int64 `json:"at"`
}

type TrafficRange struct {
	Start        int64           `json:"start"`
	End          int64           `json:"end"`
	First        int64           `json:"first"`
	ResolutionMS int64           `json:"resolution_ms"`
	Points       []*TrafficPoint `json:"points"`
	RXTotal      *int64          `json:"rx_total"`
	TXTotal      *int64          `json:"tx_total"`
	RXPeak       *TrafficPeak    `json:"rx_peak"`
	TXPeak       *TrafficPeak    `json:"tx_peak"`
}

func (s *Store) TrafficRange(ctx context.Context, id string, start, end int64, now time.Time) (TrafficRange, error) {
	first, res, count, err := networkStatusGrid(start, end, now)
	if err != nil {
		return TrafficRange{}, err
	}
	out := TrafficRange{Start: start, End: end, First: first, ResolutionMS: res, Points: make([]*TrafficPoint, count)}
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
	if err := out.readRates(ctx, tx, id); err != nil {
		return out, err
	}
	if err := out.readTotals(ctx, tx, id); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// Materialize the valid minute rows overlapping [Start, End) once so the
// grouped points and the two range peaks share one scan of minute_metrics and
// never disagree on the partial first or last segment. Compare unrounded
// averages when selecting peak times, breaking ties in favor of the earliest
// minute.
const trafficRangeRates = `WITH minutes AS MATERIALIZED (
	SELECT bucket, rx_rate_sum AS rx, tx_rate_sum AS tx,
		COALESCE(rate_samples,samples) AS n
	FROM minute_metrics
	WHERE agent_id=?1 AND bucket>=?2 AND bucket<?3 AND COALESCE(rate_samples,samples)>0
), rx_peak AS (
	SELECT bucket, rx/n AS rate FROM minutes ORDER BY rate DESC, bucket LIMIT 1
), tx_peak AS (
	SELECT bucket, tx/n AS rate FROM minutes ORDER BY rate DESC, bucket LIMIT 1
)
SELECT (bucket-?4)/?5, CAST(ROUND(SUM(rx)/SUM(n)) AS INTEGER), CAST(ROUND(SUM(tx)/SUM(n)) AS INTEGER),
	CAST(ROUND(MAX(rx/n)) AS INTEGER), CAST(ROUND(MAX(tx/n)) AS INTEGER)
FROM minutes GROUP BY 1
UNION ALL
SELECT NULL,
	(SELECT CAST(ROUND(rate) AS INTEGER) FROM rx_peak), (SELECT bucket FROM rx_peak),
	(SELECT CAST(ROUND(rate) AS INTEGER) FROM tx_peak), (SELECT bucket FROM tx_peak)`

func (out *TrafficRange) readRates(ctx context.Context, tx *sql.Tx, id string) error {
	startBucket := out.Start / qualityMinuteMS * qualityMinuteMS
	rows, err := tx.QueryContext(ctx, trafficRangeRates, id, startBucket, out.End, out.First, out.ResolutionMS)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var index sql.NullInt64
		var values [4]sql.NullInt64
		if err := rows.Scan(&index, &values[0], &values[1], &values[2], &values[3]); err != nil {
			return err
		}
		if index.Valid {
			out.Points[index.Int64] = &TrafficPoint{values[0].Int64, values[1].Int64, values[2].Int64, values[3].Int64}
		} else if values[0].Valid {
			out.RXPeak = &TrafficPeak{Rate: values[0].Int64, At: values[1].Int64}
			out.TXPeak = &TrafficPeak{Rate: values[2].Int64, At: values[3].Int64}
		}
	}
	return rows.Err()
}

func (out *TrafficRange) readTotals(ctx context.Context, tx *sql.Tx, id string) error {
	var first, last, rx, txBytes int64
	err := tx.QueryRowContext(ctx, `
		SELECT a.bucket, b.bucket, b.rx_total-a.rx_total, b.tx_total-a.tx_total
		FROM (
			SELECT bucket,rx_total,tx_total FROM minute_metrics
			WHERE agent_id=?1 AND bucket>=?2 AND bucket<?3 ORDER BY bucket LIMIT 1
		) AS a CROSS JOIN (
			SELECT bucket,rx_total,tx_total FROM minute_metrics
			WHERE agent_id=?1 AND bucket>=?2 AND bucket<?3 ORDER BY bucket DESC LIMIT 1
		) AS b`, id, out.Start, out.End).Scan(&first, &last, &rx, &txBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if last > first && rx >= 0 && txBytes >= 0 {
		out.RXTotal, out.TXTotal = &rx, &txBytes
	}
	return nil
}
