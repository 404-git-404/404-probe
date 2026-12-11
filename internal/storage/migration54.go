package storage

import (
	"context"
	"database/sql"
)

func migrateV182Tx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		ALTER TABLE minute_metrics ADD COLUMN steal_sum REAL NOT NULL DEFAULT 0;
		ALTER TABLE minute_metrics ADD COLUMN steal_samples INTEGER NOT NULL DEFAULT 0;
		INSERT INTO schema_migrations(version,applied_at) VALUES(54,unixepoch()*1000);
	`)
	return err
}
