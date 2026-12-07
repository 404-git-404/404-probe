package storage

import (
	"context"
	"database/sql"
)

// Migration 53 records a panel reboot on the system update it follows. One
// update row holds at most one reboot that reached the machine.
func migrateV181Tx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		ALTER TABLE agent_system_updates ADD COLUMN reboot_operation_id TEXT;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_state TEXT;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_requested_at INTEGER;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_acked_at INTEGER;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_finished_at INTEGER;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_error_code TEXT;
		ALTER TABLE agent_system_updates ADD COLUMN reboot_boot_id TEXT;
		CREATE UNIQUE INDEX idx_system_updates_reboot_operation ON agent_system_updates(reboot_operation_id)
			WHERE reboot_operation_id IS NOT NULL;
		ALTER TABLE agent_management_capabilities ADD COLUMN reboot INTEGER NOT NULL DEFAULT 0;
		INSERT INTO schema_migrations(version,applied_at) VALUES(53,unixepoch()*1000);
	`)
	return err
}
