package storage

import (
	"context"
	"database/sql"
	"time"
)

func migrateHardware51Tx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		ALTER TABLE agent_state ADD COLUMN disks_json TEXT;
		ALTER TABLE agents ADD COLUMN benchmark_enabled INTEGER NOT NULL DEFAULT 1 CHECK(benchmark_enabled IN (0,1));
		ALTER TABLE agents ADD COLUMN system_update_allowed INTEGER NOT NULL DEFAULT 0 CHECK(system_update_allowed IN (0,1));
		CREATE TABLE agent_hardware (
			agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
			digest TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE agent_benchmarks (
			id INTEGER PRIMARY KEY,
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			run_id TEXT NOT NULL,
			measured_at INTEGER NOT NULL,
			payload_json TEXT NOT NULL,
			UNIQUE(agent_id,run_id)
		);
		CREATE INDEX idx_agent_benchmarks_latest ON agent_benchmarks(agent_id,measured_at DESC,id DESC);
		CREATE TABLE agent_benchmark_requests (
			agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
			nonce TEXT,
			requested_at INTEGER NOT NULL
		);
		CREATE TABLE agent_system_updates (
			id INTEGER PRIMARY KEY,
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			operation_id TEXT NOT NULL UNIQUE,
			state TEXT NOT NULL,
			requested_at INTEGER NOT NULL,
			started_at INTEGER,
			finished_at INTEGER,
			upgraded_count INTEGER,
			packages_json TEXT,
			reboot_required INTEGER,
			log_tail TEXT,
			error_code TEXT
		);
		INSERT INTO schema_migrations(version, applied_at) VALUES(51,?);
	`, time.Now().UnixMilli())
	return err
}
