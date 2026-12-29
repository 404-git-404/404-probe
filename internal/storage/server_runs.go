package storage

import (
	"context"
	"time"
)

func (s *Store) StartServerRun(ctx context.Context, now time.Time) (int64, error) {
	return s.StartServerRunAt(ctx, now, now)
}

func (s *Store) StartServerRunAt(ctx context.Context, startedAt, lastAliveAt time.Time) (int64, error) {
	startedMS := startedAt.UnixMilli()
	aliveMS := max(startedMS, lastAliveAt.UnixMilli())
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO server_runs(started_at,last_alive_at)
		VALUES(?,?) RETURNING id`, startedMS, aliveMS).Scan(&id)
	return id, err
}

func (s *Store) TouchServerRun(ctx context.Context, id int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE server_runs SET last_alive_at=MAX(last_alive_at,?) WHERE id=?`, now.UnixMilli(), id)
	return err
}

func (s *Store) PruneServerRuns(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM server_runs WHERE last_alive_at<?`, now.Add(-QualityHistoryRetention).UnixMilli())
	return err
}
