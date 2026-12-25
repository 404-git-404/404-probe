package server

import (
	"context"
	"time"

	"404-probe/internal/storage"
)

const (
	sqliteWALHealthInterval      = 5 * time.Minute
	sqliteWALHealthTimeout       = 10 * time.Second
	sqliteWALWarnBytes     int64 = 128 << 20
	sqliteWALWarnFrames          = 4096
	sqliteWALWarnBusyCount       = 3
	sqliteWALWarningInterval     = time.Hour
)

type sqliteWALAlertEvent uint8

const (
	sqliteWALAlertNone sqliteWALAlertEvent = iota
	sqliteWALAlertWarn
	sqliteWALAlertRecovered
)

// sqliteWALAlertState keeps repeated warnings bounded, ignores transient busy
// checkpoints (such as a concurrent reader or HA TRUNCATE collision that clears
// on the next sample), and emits one recovery event when unhealthy returns to normal.
type sqliteWALAlertState struct {
	active          bool
	lastWarningAt   time.Time
	consecutiveBusy int
}

func (s *sqliteWALAlertState) observe(now time.Time, warning bool) sqliteWALAlertEvent {
	if warning {
		if !s.active || now.Before(s.lastWarningAt) || now.Sub(s.lastWarningAt) >= sqliteWALWarningInterval {
			s.active = true
			s.lastWarningAt = now
			return sqliteWALAlertWarn
		}
		return sqliteWALAlertNone
	}
	if s.active {
		s.active = false
		s.lastWarningAt = time.Time{}
		return sqliteWALAlertRecovered
	}
	return sqliteWALAlertNone
}

func (s *sqliteWALAlertState) observeSample(now time.Time, health storage.WALHealth, err error) sqliteWALAlertEvent {
	if health.CheckpointBusy != 0 {
		s.consecutiveBusy++
	} else {
		s.consecutiveBusy = 0
	}
	severe := sqliteWALHealthSevere(health, err)
	warning := severe || s.consecutiveBusy >= sqliteWALWarnBusyCount
	if !warning && s.active && health.CheckpointBusy != 0 {
		return sqliteWALAlertNone
	}
	return s.observe(now, warning)
}

func sqliteWALHealthSevere(health storage.WALHealth, err error) bool {
	return err != nil || health.RemainingFrames >= sqliteWALWarnFrames || health.WALBytes >= sqliteWALWarnBytes
}

func sqliteWALHealthNeedsWarning(health storage.WALHealth, err error) bool {
	return sqliteWALHealthSevere(health, err)
}

func (a *App) checkWALHealth() {
	ctx, cancel := context.WithTimeout(a.shutdown, sqliteWALHealthTimeout)
	started := time.Now()
	health, err := a.store.CheckpointWAL(ctx)
	elapsed := time.Since(started)
	cancel()
	if a.shutdown.Err() != nil {
		return
	}
	a.walHealthAlertMu.Lock()
	event := a.walHealthAlert.observeSample(a.now(), health, err)
	a.walHealthAlertMu.Unlock()
	if event == sqliteWALAlertNone {
		return
	}
	fields := []any{
		"db_bytes", health.DatabaseBytes,
		"wal_bytes", health.WALBytes,
		"shm_bytes", health.SHMBytes,
		"busy", health.CheckpointBusy,
		"log_frames", health.LogFrames,
		"checkpointed_frames", health.CheckpointedFrames,
		"remaining_frames", health.RemainingFrames,
		"elapsed_ms", elapsed.Milliseconds(),
	}
	switch event {
	case sqliteWALAlertWarn:
		if err != nil {
			fields = append(fields, "error", err)
		}
		a.logger.Warn("SQLite WAL checkpoint health warning", fields...)
	case sqliteWALAlertRecovered:
		a.logger.Info("SQLite WAL checkpoint health recovered", fields...)
	}
}
