package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
)

// OpenHA disables automatic checkpoints even when database/sql creates a new
// physical connection. The caller must install the replication hook before
// starting any Server goroutines.
func OpenHA(ctx context.Context, path string) (*Store, error) {
	if sqliteDatabasePath(path) == "" || strings.ContainsAny(path, "?\x00") || strings.HasPrefix(path, "file:") {
		return nil, errors.New("HA requires a plain on-disk database path")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		path = canonical
	}
	return openDatabaseMode(ctx, path, minimumUpgradeSchemaVersion, true)
}

func (s *Store) HAPath() string { return s.databasePath }

func LockHADataDirectory(path string) (func() error, error) { return lockDatabaseWriter(path, true) }

func (s *Store) SetHACheckpoint(hook func(context.Context) (WALHealth, error)) {
	s.checkpointHook.Store(&hook)
}

// WithWALWriter reserves the only write connection. Do not call Store methods
// that acquire this connection inside fn. HA handoff deliberately holds it
// across the final bounded upload after closing its request gate.
func (s *Store) WithWALWriter(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(conn)
}

func (s *Store) TruncateWAL(ctx context.Context, writer *sql.Conn) (WALHealth, error) {
	// A reader can pin the WAL. Avoid blocking the write connection for the
	// normal busy timeout. Retry on the next replication poll.
	if _, err := writer.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return WALHealth{}, err
	}
	var health WALHealth
	err := writer.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&health.CheckpointBusy, &health.LogFrames, &health.CheckpointedFrames)
	_, restoreErr := writer.ExecContext(context.WithoutCancel(ctx), "PRAGMA busy_timeout=5000")
	health.RemainingFrames = max(0, health.LogFrames-health.CheckpointedFrames)
	return s.walHealthSizes(health, errors.Join(err, restoreErr))
}

func (s *Store) ObserveWAL(health WALHealth) (WALHealth, error) {
	return s.walHealthSizes(health, nil)
}

// ErrHADiskSpace means that replication would eat into the reserved free space.
var ErrHADiskSpace = errors.New("insufficient disk space for HA replication")

func CheckHAWorkingSpace(path string, reserve, needed int64) error {
	free, _, err := qualityFilesystem(path)
	if err != nil {
		return err
	}
	if free < reserve || needed > free-reserve {
		return ErrHADiskSpace
	}
	return nil
}

// LatestAgentReport is the newest device report in milliseconds, or 0. A HA
// primary compares it with its own record to notice a restored database.
func (s *Store) LatestAgentReport(ctx context.Context) (int64, error) {
	var seen sql.NullInt64
	err := s.db.QueryRowContext(ctx, "SELECT MAX(last_seen) FROM agent_state").Scan(&seen)
	return seen.Int64, err
}
