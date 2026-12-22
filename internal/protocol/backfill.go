package protocol

import (
	"errors"
	"math"
)

const (
	MetricsBackfillCursorPath   = "/api/v1/agent/metrics/backfill/cursor"
	MetricsBackfillPath         = "/api/v1/agent/metrics/backfill"
	MaxMetricsBackfillBytes     = 1 << 20
	MaxMetricsBackfillBatch     = 60
	MaxMetricsBackfillRespBytes = 16 << 10
)

type MetricsBackfillCursorResponse struct {
	HasData         bool  `json:"has_data"`
	LatestBucket    int64 `json:"latest_bucket,omitempty"`
	LastCollectedAt int64 `json:"last_collected_at,omitempty"`
	ServerNow       int64 `json:"server_now"`
}

type MetricsBackfillSample struct {
	CollectedAt     int64    `json:"collected_at"`
	CPUPercent      float64  `json:"cpu_percent"`
	CPUStealPercent *float64 `json:"cpu_steal_percent,omitempty"`
	RAMPercent      float64  `json:"ram_percent"`
	SwapPercent     float64  `json:"swap_percent"`
	DiskPercent     float64  `json:"disk_percent"`
	Load1           float64  `json:"load1"`
	Load5           float64  `json:"load5"`
	Load15          float64  `json:"load15"`
	RXRate          *float64 `json:"rx_rate,omitempty"`
	TXRate          *float64 `json:"tx_rate,omitempty"`
	RXBytes         uint64   `json:"rx_bytes"`
	TXBytes         uint64   `json:"tx_bytes"`
}

type MetricsBackfillRequest struct {
	Epoch     uint64                  `json:"epoch"`
	SessionID string                  `json:"session_id"`
	BootID    string                  `json:"boot_id"`
	Samples   []MetricsBackfillSample `json:"samples"`
}

type MetricsBackfillResponse struct {
	Accepted        bool `json:"accepted"`
	InsertedBuckets int  `json:"inserted_buckets"`
	InsertedSamples int  `json:"inserted_samples"`
	SkippedExisting int  `json:"skipped_existing"`
	RejectedWindow  int  `json:"rejected_window"`
}

func (r MetricsBackfillRequest) Validate() error {
	if r.Epoch == 0 || r.Epoch > math.MaxInt64 {
		return errors.New("epoch is invalid")
	}
	if !validID(r.SessionID, 128) || !validID(r.BootID, 256) {
		return errors.New("session_id and boot_id are required and must be reasonably sized")
	}
	if len(r.Samples) == 0 || len(r.Samples) > MaxMetricsBackfillBatch {
		return errors.New("samples count must be between 1 and 60")
	}
	const maxInt64 = uint64(math.MaxInt64)
	for i, s := range r.Samples {
		if s.CollectedAt <= 0 {
			return errors.New("collected_at is invalid")
		}
		if i > 0 && s.CollectedAt < r.Samples[i-1].CollectedAt {
			return errors.New("samples must be ordered from oldest to newest")
		}
		for _, v := range []float64{s.CPUPercent, s.RAMPercent, s.SwapPercent, s.DiskPercent} {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100.01 {
				return errors.New("percent values must be finite and between 0 and 100")
			}
		}
		if s.CPUStealPercent != nil && (math.IsNaN(*s.CPUStealPercent) || math.IsInf(*s.CPUStealPercent, 0) || *s.CPUStealPercent < 0 || *s.CPUStealPercent > 100.01) {
			return errors.New("optional percent values must be finite and between 0 and 100")
		}
		for _, v := range []float64{s.Load1, s.Load5, s.Load15} {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return errors.New("load values must be finite and non-negative")
			}
		}
		for _, rate := range []*float64{s.RXRate, s.TXRate} {
			if rate != nil && (math.IsNaN(*rate) || math.IsInf(*rate, 0) || *rate < 0) {
				return errors.New("network rates must be finite and non-negative")
			}
		}
		if s.RXBytes > maxInt64 || s.TXBytes > maxInt64 {
			return errors.New("traffic counter exceeds SQLite integer range")
		}
	}
	return nil
}
