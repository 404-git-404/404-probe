package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func migrateV180Tx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		ALTER TABLE agents ADD COLUMN deleting INTEGER NOT NULL DEFAULT 0 CHECK(deleting IN (0,1));
		ALTER TABLE agents ADD COLUMN machine_id_hash TEXT NOT NULL DEFAULT '';
		ALTER TABLE agents ADD COLUMN machine_id_seen INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE agents ADD COLUMN reattached_at INTEGER;
		ALTER TABLE agent_management_capabilities ADD COLUMN remote_uninstall INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE agent_state ADD COLUMN hardware_usage_json TEXT;
		ALTER TABLE deleted_agent_credentials ADD COLUMN replaced INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE deleted_agent_credentials ADD COLUMN agent_version TEXT NOT NULL DEFAULT '';
		CREATE INDEX idx_agents_machine_id ON agents(machine_id_hash,machine_id_seen DESC) WHERE machine_id_hash<>'';
		CREATE VIEW visible_agents AS SELECT * FROM agents WHERE deleting=0;
		CREATE TABLE agent_disk_events (
			id INTEGER PRIMARY KEY,
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			reason TEXT NOT NULL,
			device TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			ended_at INTEGER,
			probe_ms INTEGER NOT NULL DEFAULT 0,
			ext4_errors INTEGER NOT NULL DEFAULT 0,
			startup_failure INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX idx_disk_events_agent ON agent_disk_events(agent_id,ended_at DESC,started_at DESC);
		INSERT INTO agent_disk_events(agent_id,kind,reason,device,started_at,startup_failure)
			SELECT agent_id,'fault','write_error','',received_at,1 FROM agent_startup_disk_failures;
		INSERT INTO agent_disk_events(agent_id,kind,reason,device,started_at,probe_ms)
			SELECT s.agent_id,
			       CASE WHEN j.value='stalled' THEN 'stall' ELSE 'fault' END,
			       CASE j.value WHEN 'stalled' THEN 'stall' WHEN 'write_eio' THEN 'write_error'
			           WHEN 'read_eio' THEN 'read_error' ELSE j.value END,
			       '',
			       CASE WHEN j.value='stalled' THEN COALESCE(
			           NULLIF(CAST(json_extract(s.host_health_json,'$.current.disk.stalled_since') AS INTEGER),0),
			           json_extract(s.host_health_json,'$.current.disk.started_at'))
			           ELSE json_extract(s.host_health_json,'$.current.disk.started_at') END,
			       COALESCE(json_extract(s.host_health_json,'$.current.disk.probe_ms'),0)
			FROM agent_state s JOIN json_each(CASE WHEN json_valid(s.host_health_json) THEN s.host_health_json END,'$.current.disk.reasons') j
			WHERE json_valid(s.host_health_json) AND json_extract(s.host_health_json,'$.current.disk.started_at')>0
			    AND j.value IN ('stalled','read_only','write_eio','read_eio','read_back_mismatch');
		CREATE INDEX idx_disk_events_expiry ON agent_disk_events(ended_at) WHERE ended_at IS NOT NULL;
		CREATE TABLE panel_agent_deletions (
			operation_id TEXT PRIMARY KEY,
			agent_id TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			mode TEXT NOT NULL,
			stage TEXT NOT NULL CHECK(stage IN ('waiting_agent','deleting','done')),
			created_at INTEGER NOT NULL,
			wait_ended_at INTEGER,
			finished_at INTEGER,
			epoch INTEGER NOT NULL,
			session_id TEXT NOT NULL,
			ack_hash BLOB,
			total_rows INTEGER,
			deleted_rows INTEGER NOT NULL DEFAULT 0,
			table_position INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE panel_uninstall_notices (
			operation_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);
		CREATE TABLE agent_reattach_traffic (
			agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
			rx_total INTEGER NOT NULL,
			tx_total INTEGER NOT NULL
		);
		CREATE TABLE agent_reattach_tokens (
			token_hash BLOB PRIMARY KEY,
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			expires_at INTEGER NOT NULL,
			state TEXT NOT NULL CHECK(state IN ('active','used','revoked','expired'))
		) WITHOUT ROWID;
		CREATE UNIQUE INDEX idx_reattach_one_active ON agent_reattach_tokens(agent_id) WHERE state='active';
	`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.name FROM pragma_table_list t
		WHERE t.schema='main' AND t.type='table'
		AND EXISTS(SELECT 1 FROM pragma_table_info(t.name) WHERE name='agent_id')
		AND NOT EXISTS(SELECT 1 FROM pragma_index_list(t.name) i JOIN pragma_index_info(i.name) c
			WHERE i.partial=0 AND c.seqno=0 AND c.name='agent_id')`)
	if err != nil {
		return err
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			rows.Close()
			return err
		}
		tables = append(tables, table)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, table := range tables {
		statement := fmt.Sprintf("CREATE INDEX %s ON %s(agent_id)", sqliteIdentifier("idx_v180_"+table+"_agent"), sqliteIdentifier(table))
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(52,unixepoch()*1000)`)
	return err
}

func sqliteIdentifier(name string) string {
	return "\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\""
}
