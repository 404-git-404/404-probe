package storage

import (
	"context"
	"database/sql"
)

// Migration 57 moves panel reboot records into their own agent_reboots table
// so any machine reporting /run/reboot-required can be rebooted from the panel
// even without a prior panel system update. Existing reboot columns on
// agent_system_updates are kept intact for schema compatibility and copied once.
func migrateReboots57Tx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS agent_reboots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			operation_id TEXT NOT NULL UNIQUE,
			state TEXT NOT NULL,
			requested_at INTEGER NOT NULL,
			acked_at INTEGER,
			finished_at INTEGER,
			error_code TEXT,
			boot_id TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_agent_reboots_agent_requested
			ON agent_reboots(agent_id, requested_at DESC, id DESC);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_reboots_one_active
			ON agent_reboots(agent_id) WHERE state IN ('requested', 'rebooting');
		INSERT OR IGNORE INTO agent_reboots(
			agent_id, operation_id, state, requested_at, acked_at, finished_at, error_code, boot_id
		)
		SELECT agent_id, reboot_operation_id, reboot_state,
			COALESCE(reboot_requested_at, requested_at),
			reboot_acked_at, reboot_finished_at, reboot_error_code,
			COALESCE(reboot_boot_id, '')
		FROM agent_system_updates
		WHERE reboot_operation_id IS NOT NULL AND reboot_state IS NOT NULL
		ORDER BY COALESCE(reboot_requested_at, requested_at) ASC, id ASC;
		INSERT INTO schema_migrations(version, applied_at) VALUES(57, unixepoch()*1000);
	`)
	return err
}
