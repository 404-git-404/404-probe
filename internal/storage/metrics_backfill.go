package storage

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"404-probe/internal/protocol"
)

const (
	metricsBackfillMaxPast   = 65 * time.Minute
	metricsBackfillMaxFuture = 2 * time.Minute
)

var ErrMetricsBackfillStaleSession = errors.New("metrics backfill session is stale")

// BackfillMinuteMetrics inserts missing whole-minute buckets into
// minute_metrics without modifying agent_state, agent_plans,
// agent_traffic_baselines, agent_presence*, or alerts. Any minute bucket that
// already exists is skipped completely to prevent double counting.
//
// Buckets arrive in the Agent's clock and are shifted by the difference to now,
// in whole minutes. Traffic totals continue from the bucket before by the
// Agent's increment and never pass the bucket after.
func (s *Store) BackfillMinuteMetrics(ctx context.Context, agentID string, req protocol.MetricsBackfillRequest, now time.Time) (protocol.MetricsBackfillResponse, error) {
	var out protocol.MetricsBackfillResponse
	if err := req.Validate(); err != nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := requireActiveAgentTx(ctx, tx, agentID); err != nil {
		return out, err
	}
	if err := requireNoAgentRemovalTx(ctx, tx, agentID); err != nil {
		return out, err
	}

	var stateEpoch, stateRXTotal, stateTXTotal int64
	var stateSessionID string
	err = tx.QueryRowContext(ctx, `SELECT epoch,session_id,rx_total,tx_total FROM agent_state WHERE agent_id=?`, agentID).
		Scan(&stateEpoch, &stateSessionID, &stateRXTotal, &stateTXTotal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err == nil && (req.Epoch < uint64(stateEpoch) || (req.Epoch == uint64(stateEpoch) && req.SessionID != stateSessionID)) {
		return out, ErrMetricsBackfillStaleSession
	}

	shift := int64(math.Round(float64(now.UnixMilli()-req.AgentNow)/60000)) * 60000
	oldest := now.Add(-metricsBackfillMaxPast).UnixMilli() / 60000 * 60000
	newest := now.Add(metricsBackfillMaxFuture).UnixMilli()
	for _, minute := range req.Minutes {
		bucket := minute.Bucket + shift
		if bucket < oldest || bucket > newest {
			out.RejectedBuckets++
			continue
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM minute_metrics WHERE agent_id=? AND bucket=?)`, agentID, bucket).Scan(&exists); err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		if exists {
			out.SkippedBuckets++
			continue
		}
		prevRX, prevTX, hasPrev, err := readAdjacentMinuteTotalsTx(ctx, tx, agentID, bucket, true)
		if err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		nextRX, nextTX, hasNext, err := readAdjacentMinuteTotalsTx(ctx, tx, agentID, bucket, false)
		if err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		rxTotal := backfillTotal(minute.RXDelta, stateRXTotal, hasPrev, prevRX, hasNext, nextRX)
		txTotal := backfillTotal(minute.TXDelta, stateTXTotal, hasPrev, prevTX, hasNext, nextTX)

		if _, err := tx.ExecContext(ctx, `INSERT INTO minute_metrics(
			agent_id,bucket,samples,cpu_sum,ram_sum,swap_sum,disk_sum,
			load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,
			rx_total,tx_total,rate_samples,steal_sum,steal_samples
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			agentID, bucket, minute.Samples, minute.CPUSum, minute.RAMSum, minute.SwapSum, minute.DiskSum,
			minute.Load1Sum, minute.Load5Sum, minute.Load15Sum, minute.RXRateSum, minute.TXRateSum,
			rxTotal, txTotal, minute.RateSamples, minute.StealSum, minute.StealSamples); err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		out.InsertedBuckets++
		out.InsertedSamples += minute.Samples
	}

	if err := tx.Commit(); err != nil {
		return protocol.MetricsBackfillResponse{}, err
	}
	out.Accepted = true
	return out, nil
}

func readAdjacentMinuteTotalsTx(ctx context.Context, tx *sql.Tx, agentID string, bucket int64, before bool) (int64, int64, bool, error) {
	query := `SELECT rx_total,tx_total FROM minute_metrics WHERE agent_id=? AND bucket>? ORDER BY bucket ASC LIMIT 1`
	if before {
		query = `SELECT rx_total,tx_total FROM minute_metrics WHERE agent_id=? AND bucket<? ORDER BY bucket DESC LIMIT 1`
	}
	var rx, txTotal int64
	err := tx.QueryRowContext(ctx, query, agentID, bucket).Scan(&rx, &txTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	return max(0, rx), max(0, txTotal), true, nil
}

// backfillTotal is the cumulative counter stored for an inserted bucket.
// delta has been validated to fit in an int64.
func backfillTotal(delta uint64, stateTotal int64, hasPrev bool, prevTotal int64, hasNext bool, nextTotal int64) int64 {
	ceiling := max(0, stateTotal)
	if !hasPrev {
		if hasNext {
			return nextTotal
		}
		return ceiling
	}
	total := int64(math.MaxInt64)
	if int64(delta) <= total-prevTotal {
		total = prevTotal + int64(delta)
	}
	if hasNext {
		if total > nextTotal {
			total = nextTotal
		}
	} else if total > ceiling {
		total = max(prevTotal, ceiling)
	}
	return total
}
