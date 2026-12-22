package protocol

import (
	"errors"
	"math"
)

const (
	// BackfillHeader marks a normal report from an Agent that has to backfill.
	// The reply then carries backfill_since. The Agent sends nothing extra
	// before the report.
	BackfillHeader      = "X-404-Probe-Backfill"
	MetricsBackfillPath = "/api/v1/agent/metrics/backfill"

	MaxMetricsBackfillBytes         = 256 << 10
	MaxMetricsBackfillMinutes       = 65
	MaxMetricsBackfillMinuteSamples = 6000
	MaxMetricsBackfillRespBytes     = 16 << 10

	maxBackfillPercent = 100.01
	// Far beyond any real clock, small enough that shifting a bucket by the
	// clock difference cannot overflow.
	maxBackfillTimestamp = int64(1) << 50
)

// MetricsBackfillMinute is one whole minute aggregated by the Agent. It matches
// a minute_metrics row, except that traffic is the increment inside the minute.
type MetricsBackfillMinute struct {
	Bucket       int64   `json:"bucket"`
	Samples      int     `json:"samples"`
	CPUSum       float64 `json:"cpu_sum"`
	RAMSum       float64 `json:"ram_sum"`
	SwapSum      float64 `json:"swap_sum"`
	DiskSum      float64 `json:"disk_sum"`
	Load1Sum     float64 `json:"load1_sum"`
	Load5Sum     float64 `json:"load5_sum"`
	Load15Sum    float64 `json:"load15_sum"`
	RXRateSum    float64 `json:"rx_rate_sum"`
	TXRateSum    float64 `json:"tx_rate_sum"`
	RateSamples  int     `json:"rate_samples"`
	StealSum     float64 `json:"steal_sum"`
	StealSamples int     `json:"steal_samples"`
	RXDelta      uint64  `json:"rx_delta"`
	TXDelta      uint64  `json:"tx_delta"`
}

type MetricsBackfillRequest struct {
	Epoch     uint64 `json:"epoch"`
	SessionID string `json:"session_id"`
	// AgentNow is the Agent's clock at send time. Buckets use the Agent's clock;
	// the Server shifts them by the difference in whole minutes.
	AgentNow int64                   `json:"agent_now"`
	Minutes  []MetricsBackfillMinute `json:"minutes"`
}

type MetricsBackfillResponse struct {
	Accepted        bool `json:"accepted"`
	InsertedBuckets int  `json:"inserted_buckets"`
	InsertedSamples int  `json:"inserted_samples"`
	SkippedBuckets  int  `json:"skipped_buckets"`
	RejectedBuckets int  `json:"rejected_buckets"`
}

func (r MetricsBackfillRequest) Validate() error {
	if r.Epoch == 0 || r.Epoch > math.MaxInt64 {
		return errors.New("epoch is invalid")
	}
	if !validID(r.SessionID, 128) {
		return errors.New("session_id is required and must be reasonably sized")
	}
	if r.AgentNow <= 0 || r.AgentNow > maxBackfillTimestamp {
		return errors.New("agent_now is invalid")
	}
	if len(r.Minutes) == 0 || len(r.Minutes) > MaxMetricsBackfillMinutes {
		return errors.New("minutes count must be between 1 and 65")
	}
	for i, m := range r.Minutes {
		if m.Bucket <= 0 || m.Bucket > maxBackfillTimestamp || m.Bucket%60000 != 0 {
			return errors.New("bucket must be the start of a minute")
		}
		if i > 0 && m.Bucket <= r.Minutes[i-1].Bucket {
			return errors.New("minutes must be unique and ordered from oldest to newest")
		}
		if m.Samples < 1 || m.Samples > MaxMetricsBackfillMinuteSamples {
			return errors.New("samples must be between 1 and 6000")
		}
		if m.RateSamples < 0 || m.RateSamples > m.Samples || m.StealSamples < 0 || m.StealSamples > m.Samples {
			return errors.New("rate_samples and steal_samples cannot exceed samples")
		}
		for _, v := range []float64{m.CPUSum, m.RAMSum, m.SwapSum, m.DiskSum} {
			if !validSum(v) || v > float64(m.Samples)*maxBackfillPercent {
				return errors.New("percent sums must be finite and within the sample count")
			}
		}
		if !validSum(m.StealSum) || m.StealSum > float64(m.StealSamples)*maxBackfillPercent {
			return errors.New("steal_sum must be finite and within the sample count")
		}
		for _, v := range []float64{m.Load1Sum, m.Load5Sum, m.Load15Sum, m.RXRateSum, m.TXRateSum} {
			if !validSum(v) {
				return errors.New("load and rate sums must be finite and non-negative")
			}
		}
		if m.RXDelta > math.MaxInt64 || m.TXDelta > math.MaxInt64 {
			return errors.New("traffic delta exceeds SQLite integer range")
		}
	}
	return nil
}

func validSum(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }
