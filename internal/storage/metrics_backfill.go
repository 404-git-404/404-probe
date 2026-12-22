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

type MetricsBackfillCursor struct {
	HasData         bool
	LatestBucket    int64
	LastCollectedAt int64
}

// MetricsBackfillCursor returns the newest minute_metrics bucket and
// agent_state.collected_at for an active Agent in a single read-only
// transaction so the Agent can capture a consistent cursor before its first
// post-recovery normal report advances either value.
func (s *Store) MetricsBackfillCursor(ctx context.Context, agentID string) (MetricsBackfillCursor, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MetricsBackfillCursor{}, err
	}
	defer tx.Rollback()
	if err := requireActiveAgentTx(ctx, tx, agentID); err != nil {
		return MetricsBackfillCursor{}, err
	}
	if err := requireNoAgentRemovalTx(ctx, tx, agentID); err != nil {
		return MetricsBackfillCursor{}, err
	}
	var out MetricsBackfillCursor
	var bucket int64
	err = tx.QueryRowContext(ctx, `SELECT bucket FROM minute_metrics WHERE agent_id=? ORDER BY bucket DESC LIMIT 1`, agentID).Scan(&bucket)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return MetricsBackfillCursor{}, err
	}
	if err == nil {
		out.HasData = true
		out.LatestBucket = bucket
	}
	var collectedAt int64
	err = tx.QueryRowContext(ctx, `SELECT collected_at FROM agent_state WHERE agent_id=?`, agentID).Scan(&collectedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return MetricsBackfillCursor{}, err
	}
	if err == nil && collectedAt > 0 {
		out.LastCollectedAt = collectedAt
	}
	return out, nil
}

// LatestMinuteMetricBucket returns the newest minute_metrics bucket recorded
// for an active Agent.
func (s *Store) LatestMinuteMetricBucket(ctx context.Context, agentID string) (int64, bool, error) {
	cursor, err := s.MetricsBackfillCursor(ctx, agentID)
	if err != nil {
		return 0, false, err
	}
	return cursor.LatestBucket, cursor.HasData, nil
}

type backfillBucketGroup struct {
	bucket  int64
	samples []protocol.MetricsBackfillSample
}

// BackfillMinuteMetrics inserts missing whole-minute buckets into
// minute_metrics without modifying agent_state, agent_plans,
// agent_traffic_baselines, agent_presence*, or alerts. Any minute bucket that
// already exists is skipped completely to prevent double counting.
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

	var stateEpoch, stateRawRX, stateRawTX, stateRXTotal, stateTXTotal int64
	var stateSessionID, stateBootID string
	stateExists := true
	err = tx.QueryRowContext(ctx, `SELECT epoch,session_id,boot_id,raw_rx,raw_tx,rx_total,tx_total FROM agent_state WHERE agent_id=?`, agentID).
		Scan(&stateEpoch, &stateSessionID, &stateBootID, &stateRawRX, &stateRawTX, &stateRXTotal, &stateTXTotal)
	if errors.Is(err, sql.ErrNoRows) {
		stateExists = false
	} else if err != nil {
		return out, err
	}
	if stateExists {
		if req.Epoch < uint64(stateEpoch) || (req.Epoch == uint64(stateEpoch) && req.SessionID != stateSessionID) {
			return out, ErrMetricsBackfillStaleSession
		}
	}

	minTS := now.Add(-metricsBackfillMaxPast).UnixMilli()
	maxTS := now.Add(metricsBackfillMaxFuture).UnixMilli()
	var groups []backfillBucketGroup
	for _, sample := range req.Samples {
		if sample.CollectedAt < minTS || sample.CollectedAt > maxTS {
			out.RejectedWindow++
			continue
		}
		bucket := (sample.CollectedAt / 60000) * 60000
		if len(groups) == 0 || groups[len(groups)-1].bucket != bucket {
			groups = append(groups, backfillBucketGroup{bucket: bucket, samples: []protocol.MetricsBackfillSample{sample}})
		} else {
			groups[len(groups)-1].samples = append(groups[len(groups)-1].samples, sample)
		}
	}

	sameBoot := stateExists && stateBootID == req.BootID && stateRawRX >= 0 && stateRawTX >= 0 && stateRXTotal >= 0 && stateTXTotal >= 0
	for _, group := range groups {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM minute_metrics WHERE agent_id=? AND bucket=?)`, agentID, group.bucket).Scan(&exists); err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		if exists {
			out.SkippedExisting += len(group.samples)
			continue
		}
		var cpuSum, ramSum, swapSum, diskSum, load1Sum, load5Sum, load15Sum float64
		var rxRateSum, txRateSum, stealSum float64
		var rateSamples, stealSamples int
		for _, sample := range group.samples {
			cpuSum += sample.CPUPercent
			ramSum += sample.RAMPercent
			swapSum += sample.SwapPercent
			diskSum += sample.DiskPercent
			load1Sum += sample.Load1
			load5Sum += sample.Load5
			load15Sum += sample.Load15
			if sample.RXRate != nil && sample.TXRate != nil {
				rxRateSum += *sample.RXRate
				txRateSum += *sample.TXRate
				rateSamples++
			}
			if sample.CPUStealPercent != nil {
				stealSum += *sample.CPUStealPercent
				stealSamples++
			}
		}

		prevRX, prevTX, hasPrev, err := readAdjacentMinuteTotalsTx(ctx, tx, agentID, group.bucket, true)
		if err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		nextRX, nextTX, hasNext, err := readAdjacentMinuteTotalsTx(ctx, tx, agentID, group.bucket, false)
		if err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}

		last := group.samples[len(group.samples)-1]
		rxTotal := anchorBackfillTotal(sameBoot, uint64(max(0, stateRawRX)), uint64(max(0, stateRXTotal)), last.RXBytes, hasPrev, prevRX, hasNext, nextRX)
		txTotal := anchorBackfillTotal(sameBoot, uint64(max(0, stateRawTX)), uint64(max(0, stateTXTotal)), last.TXBytes, hasPrev, prevTX, hasNext, nextTX)

		if _, err := tx.ExecContext(ctx, `INSERT INTO minute_metrics(
			agent_id,bucket,samples,cpu_sum,ram_sum,swap_sum,disk_sum,
			load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,
			rx_total,tx_total,rate_samples,steal_sum,steal_samples
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			agentID, group.bucket, len(group.samples), cpuSum, ramSum, swapSum, diskSum,
			load1Sum, load5Sum, load15Sum, rxRateSum, txRateSum,
			int64(rxTotal), int64(txTotal), rateSamples, stealSum, stealSamples); err != nil {
			return protocol.MetricsBackfillResponse{}, err
		}
		out.InsertedBuckets++
		out.InsertedSamples += len(group.samples)
	}

	if err := tx.Commit(); err != nil {
		return protocol.MetricsBackfillResponse{}, err
	}
	out.Accepted = true
	return out, nil
}

func readAdjacentMinuteTotalsTx(ctx context.Context, tx *sql.Tx, agentID string, bucket int64, before bool) (uint64, uint64, bool, error) {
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
	if rx < 0 {
		rx = 0
	}
	if txTotal < 0 {
		txTotal = 0
	}
	return uint64(rx), uint64(txTotal), true, nil
}

func anchorBackfillTotal(sameBoot bool, stateRaw, stateTotal, sampleRaw uint64, hasPrev bool, prevTotal uint64, hasNext bool, nextTotal uint64) uint64 {
	const maxInt64 = uint64(math.MaxInt64)
	var val uint64
	if sameBoot {
		if sampleRaw >= stateRaw {
			delta := sampleRaw - stateRaw
			if delta > maxInt64-stateTotal {
				val = maxInt64
			} else {
				val = stateTotal + delta
			}
		} else {
			delta := stateRaw - sampleRaw
			if stateTotal >= delta {
				val = stateTotal - delta
			} else {
				val = 0
			}
		}
	} else if hasPrev {
		val = prevTotal
	} else if hasNext {
		val = nextTotal
	} else {
		val = stateTotal
	}
	if hasPrev && hasNext && prevTotal > nextTotal {
		val = prevTotal
	} else {
		if hasPrev && val < prevTotal {
			val = prevTotal
		}
		if hasNext && val > nextTotal {
			val = nextTotal
		}
	}
	if val > maxInt64 {
		val = maxInt64
	}
	return val
}
