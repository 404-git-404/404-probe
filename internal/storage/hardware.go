package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"404-probe/internal/benchmark"
	"404-probe/internal/protocol"
)

const benchmarkHistoryLimit = 8
const BenchmarkScoreWindow = 60 * 24 * time.Hour

var ErrBenchmarkDisabled = errors.New("benchmark is disabled")
var ErrBenchmarkUnsupported = errors.New("Agent does not support benchmarks")
var ErrBenchmarkRateLimited = errors.New("benchmark is rate limited")

type AgentHardware struct {
	protocol.HardwareInfo
	DiskMedia      []protocol.DiskMediaProbe `json:"disk_media"`
	Virtualization string                    `json:"virtualization"`
	UpdatedAt      int64                     `json:"-"`
}

type AgentBenchmarks struct {
	Enabled      bool
	NextManualAt int64
	History      []protocol.BenchmarkResult
	Container    *bool
	Steal        BenchmarkSteal
}

type BenchmarkSteal struct {
	Average *float64
	Days    float64
}

const benchmarkStealSelect = `SUM(steal_sum)/NULLIF(SUM(steal_samples),0),
	count(CASE WHEN steal_samples > 0 THEN 1 END)`

func benchmarkSteal(average sql.NullFloat64, minutes int64) BenchmarkSteal {
	if !average.Valid {
		return BenchmarkSteal{}
	}
	days := float64(minutes) / (24 * 60)
	return BenchmarkSteal{Average: &average.Float64, Days: min(7, math.Round(days*10)/10)}
}

func systemChecksAtReceipt(checks *protocol.SystemChecks, received time.Time) *protocol.SystemChecks {
	if checks == nil {
		return nil
	}
	copy := *checks
	copy.DiskMedia = slices.Clone(checks.DiskMedia)
	for i := range copy.DiskMedia {
		copy.DiskMedia[i].MeasuredAt = min(copy.DiskMedia[i].MeasuredAt, received.UnixMilli())
	}
	return &copy
}

func saveHardwareTx(ctx context.Context, tx *sql.Tx, report protocol.Report, received time.Time) (bool, error) {
	var resend bool
	if h := report.Hardware; h != nil {
		if h.Payload == nil {
			if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM agent_hardware WHERE agent_id=? AND digest=?)`, report.AgentID, h.Digest).Scan(&resend); err != nil {
				return false, err
			}
		} else {
			payload, err := json.Marshal(h.Payload)
			if err != nil {
				return false, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO agent_hardware(agent_id,digest,payload_json,updated_at) VALUES(?,?,?,?)
				ON CONFLICT(agent_id) DO UPDATE SET digest=excluded.digest,updated_at=excluded.updated_at,
				payload_json=json_set(excluded.payload_json,'$.disk_media',json_extract(agent_hardware.payload_json,'$.disk_media'),
				'$.virtualization',json_extract(agent_hardware.payload_json,'$.virtualization'))`, report.AgentID, h.Digest, string(payload), received.UnixMilli())
			if err != nil {
				return false, err
			}
		}
	}
	if checks := report.SystemChecks; checks != nil && (len(report.Disks) > 0 || report.Hardware != nil) {
		media := checks.DiskMedia
		if checks.RootStatus == protocol.CheckDisabled || checks.RootStatus == protocol.CheckUnsupported {
			media = nil
		}
		encoded, err := json.Marshal(media)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_hardware SET payload_json=json_set(payload_json,'$.disk_media',json(?),'$.virtualization',?) WHERE agent_id=?`, string(encoded), checks.Virtualization, report.AgentID)
		if err != nil {
			return false, err
		}
	}
	return resend, nil
}

func saveBenchmarkTx(ctx context.Context, tx *sql.Tx, id string, result *protocol.BenchmarkResult, received time.Time) error {
	if result == nil {
		return nil
	}
	saved := *result
	saved.MeasuredAt = min(saved.MeasuredAt, received.UnixMilli())
	payload, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO agent_benchmarks(agent_id,run_id,measured_at,payload_json) VALUES(?,?,?,?)
		ON CONFLICT(agent_id,run_id) DO NOTHING`, id, saved.RunID, saved.MeasuredAt, string(payload)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM agent_benchmarks WHERE id IN (
		SELECT id FROM agent_benchmarks WHERE agent_id=? ORDER BY measured_at DESC,id DESC LIMIT -1 OFFSET ?)`, id, benchmarkHistoryLimit); err != nil {
		return err
	}
	if result.Trigger == "manual" {
		_, err = tx.ExecContext(ctx, `UPDATE agent_benchmark_requests SET nonce=NULL WHERE agent_id=? AND nonce=?`, id, result.RunID)
	}
	return err
}

func readBenchmarkHistory(ctx context.Context, tx *sql.Tx, id string, minTime, maxTime int64, limit int) ([]protocol.BenchmarkResult, error) {
	rows, err := tx.QueryContext(ctx, `SELECT payload_json FROM agent_benchmarks WHERE agent_id=? AND measured_at BETWEEN ? AND ? ORDER BY measured_at DESC,id DESC LIMIT ?`, id, minTime, maxTime, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []protocol.BenchmarkResult
	for rows.Next() {
		var raw string
		var result protocol.BenchmarkResult
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			return nil, err
		}
		history = append(history, result)
	}
	return history, rows.Err()
}

func (s *Store) ReadAgentHardware(ctx context.Context, id string, now time.Time) (*AgentHardware, AgentBenchmarks, error) {
	var benchmarks AgentBenchmarks
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, benchmarks, err
	}
	defer tx.Rollback()
	var raw sql.NullString
	var updated, requested sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT h.payload_json,h.updated_at,a.benchmark_enabled,r.requested_at FROM agents a
		LEFT JOIN agent_hardware h ON h.agent_id=a.id LEFT JOIN agent_benchmark_requests r ON r.agent_id=a.id WHERE a.id=?`, id).
		Scan(&raw, &updated, &benchmarks.Enabled, &requested)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrAgentNotFound
	}
	if err != nil {
		return nil, benchmarks, err
	}
	var hardware *AgentHardware
	if raw.Valid {
		hardware = &AgentHardware{UpdatedAt: updated.Int64}
		if err := json.Unmarshal([]byte(raw.String), hardware); err != nil {
			return nil, benchmarks, err
		}
		benchmarks.Container = &hardware.Container
	}
	if requested.Valid {
		benchmarks.NextManualAt = time.UnixMilli(requested.Int64).Add(benchmark.ManualCooldown).UnixMilli()
	}
	benchmarks.History, err = readBenchmarkHistory(ctx, tx, id, 0, 1<<63-1, benchmarkHistoryLimit)
	if err != nil {
		return nil, benchmarks, err
	}
	var average sql.NullFloat64
	var minutes int64
	err = tx.QueryRowContext(ctx, `SELECT `+benchmarkStealSelect+`
		FROM minute_metrics WHERE agent_id=? AND bucket BETWEEN ? AND ?`,
		id, now.Add(-DeviceScoreWindow).Truncate(time.Minute).UnixMilli(),
		now.Truncate(time.Minute).UnixMilli()).Scan(&average, &minutes)
	benchmarks.Steal = benchmarkSteal(average, minutes)
	return hardware, benchmarks, err
}

func (s *Store) RequestBenchmark(ctx context.Context, id string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := requireActiveAgentTx(ctx, tx, id); err != nil {
		// Paused and revoked Agents have their own errors wrapping ErrUnauthorized.
		if err == ErrUnauthorized {
			return 0, ErrAgentNotFound
		}
		return 0, err
	}
	var enabled, supported bool
	var requested sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT a.benchmark_enabled, h.agent_id IS NOT NULL, r.requested_at FROM agents a
		LEFT JOIN agent_hardware h ON h.agent_id=a.id LEFT JOIN agent_benchmark_requests r ON r.agent_id=a.id WHERE a.id=?`, id).
		Scan(&enabled, &supported, &requested)
	if err != nil {
		return 0, err
	}
	if requested.Valid {
		next := time.UnixMilli(requested.Int64).Add(benchmark.ManualCooldown)
		if now.Before(next) {
			return next.UnixMilli(), ErrBenchmarkRateLimited
		}
	}
	if !enabled {
		return 0, ErrBenchmarkDisabled
	}
	if !supported {
		return 0, ErrBenchmarkUnsupported
	}
	var token [16]byte
	rand.Read(token[:])
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_benchmark_requests(agent_id,nonce,requested_at) VALUES(?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET nonce=excluded.nonce,requested_at=excluded.requested_at`, id, hex.EncodeToString(token[:]), now.UnixMilli())
	if err != nil {
		return 0, err
	}
	return now.Add(benchmark.ManualCooldown).UnixMilli(), tx.Commit()
}
