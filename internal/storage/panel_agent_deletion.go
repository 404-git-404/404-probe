package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/buildinfo"
	"404-probe/internal/protocol"
)

const (
	DeletePanelOnly       = "panel_only"
	DeleteRemoteUninstall = "remote_uninstall"
	agentUninstallWait    = 5 * time.Minute
	deletionDoneLifetime  = 30 * time.Second
	deletionBatchSize     = 2000
)

var ErrAgentDeletionWaiting = errors.New("agent is waiting for remote uninstall")
var ErrAgentDeleteModeChanged = errors.New("agent delete mode changed")
var ErrDeletionNotWaiting = errors.New("deletion is not waiting for Agent")

func IsAgentV180(version string) bool {
	if !buildinfo.IsReleaseVersion(version) {
		return false
	}
	core, _, _ := strings.Cut(version, "-")
	order, ok := buildinfo.CompareVersions(core, "v1.8.0")
	return ok && order >= 0
}

func AgentDeleteMode(online, remote bool, version string) string {
	if online && remote && IsAgentV180(version) {
		return DeleteRemoteUninstall
	}
	return DeletePanelOnly
}

type PanelAgentDeletion struct {
	OperationID string  `json:"operation_id"`
	Name        string  `json:"name"`
	Mode        string  `json:"delete_mode"`
	Stage       string  `json:"stage"`
	WaitSeconds int64   `json:"wait_seconds"`
	Progress    float64 `json:"progress_percent"`
}

type UninstallNotice struct {
	OperationID string `json:"operation_id"`
	Name        string `json:"name"`
	CreatedAt   int64  `json:"created_at"`
}

func (s *Store) StartPanelAgentDeletion(ctx context.Context, id, operation, confirmedName, expectedMode string, now time.Time, offline time.Duration) (PanelAgentDeletion, error) {
	out := PanelAgentDeletion{OperationID: operation}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var version, session string
	var epoch, lastSeen int64
	var isActive, remote bool
	err = tx.QueryRowContext(ctx, `SELECT a.name,a.revoked=0 AND a.disabled_at IS NULL,COALESCE(st.last_seen,0),
		COALESCE(st.agent_version,''),COALESCE(st.epoch,0),COALESCE(st.session_id,''),COALESCE(c.remote_uninstall,0)
		FROM visible_agents a LEFT JOIN agent_state st ON st.agent_id=a.id
		LEFT JOIN agent_management_capabilities c ON c.agent_id=a.id AND c.epoch=st.epoch AND c.session_id=st.session_id
		WHERE a.id=?`, id).Scan(&out.Name, &isActive, &lastSeen, &version, &epoch, &session, &remote)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrAgentNotFound
	}
	if err != nil {
		return out, err
	}
	local, _, err := s.readServerLocalAgent(ctx, tx)
	if err != nil {
		return out, err
	}
	if local == id {
		return out, ErrAgentServerLocal
	}
	if out.Name != confirmedName {
		return out, ErrAgentNameMismatch
	}
	stamp := now.UnixMilli()
	out.Mode = AgentDeleteMode(isActive && lastSeen > 0 && lastSeen >= now.Add(-offline).UnixMilli(), remote, version)
	if expectedMode != "" && out.Mode != expectedMode {
		return out, ErrAgentDeleteModeChanged
	}
	out.Stage = "waiting_agent"
	if _, err := tx.ExecContext(ctx, `INSERT INTO panel_agent_deletions(operation_id,agent_id,name,mode,stage,created_at,epoch,session_id)
		VALUES(?,?,?,?,?,?,?,?)`, operation, id, out.Name, out.Mode, out.Stage, stamp, epoch, session); err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET deleting=1,revoked=1,updated_at=? WHERE id=?`, stamp, id); err != nil {
		return out, err
	}
	// An older receipt can no longer trigger the previous cascade once
	// the device is owned by this deletion operation.
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_removal_operations WHERE agent_id=?`, id); err != nil {
		return out, err
	}
	if out.Mode == DeletePanelOnly {
		if err := beginPanelDeletionTx(ctx, tx, operation, stamp, false, false); err != nil {
			return out, err
		}
		out.Stage = "deleting"
	}
	return out, tx.Commit()
}

func beginPanelDeletionTx(ctx context.Context, tx *sql.Tx, operation string, stamp int64, manual, acknowledged bool) error {
	var id, name string
	err := tx.QueryRowContext(ctx, `UPDATE panel_agent_deletions SET stage='deleting',wait_ended_at=?,
		ack_hash=CASE WHEN ? THEN (SELECT token_hash FROM agents WHERE id=panel_agent_deletions.agent_id) END
		WHERE operation_id=? AND stage='waiting_agent' RETURNING agent_id,name`, stamp, acknowledged, operation).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeletionNotWaiting
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO deleted_agent_credentials(token_hash,agent_version)
		SELECT a.token_hash,COALESCE(s.agent_version,'') FROM agents a LEFT JOIN agent_state s ON s.agent_id=a.id WHERE a.id=?`, id); err != nil {
		return err
	}
	if manual {
		_, err = tx.ExecContext(ctx, `INSERT INTO panel_uninstall_notices(operation_id,name,created_at) VALUES(?,?,?)`, operation, name, stamp)
	}
	return err
}

func (s *Store) SkipAgentUninstall(ctx context.Context, operation string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := beginPanelDeletionTx(ctx, tx, operation, now.UnixMilli(), true, false); err != nil {
		return err
	}
	return tx.Commit()
}

// Heartbeat delivery is fenced to the current waiting credential and epoch.
// It does not ingest metrics or resurrect the hidden device.
func (s *Store) DeliverPanelUninstall(ctx context.Context, id string, report protocol.Report, now time.Time) (*protocol.AgentUninstallRequest, error) {
	if id != report.AgentID || report.Epoch > math.MaxInt64 {
		return nil, ErrUnauthorized
	}
	if report.Management == nil || !report.Management.RemoteUninstall || !IsAgentV180(report.AgentVersion) {
		return nil, nil
	}
	var request protocol.AgentUninstallRequest
	err := s.db.QueryRowContext(ctx, `UPDATE panel_agent_deletions SET epoch=?,session_id=?
		WHERE agent_id=? AND stage='waiting_agent' AND created_at>? AND
		(epoch<? OR (epoch=? AND session_id=?)) RETURNING operation_id`,
		report.Epoch, report.SessionID, id, now.Add(-agentUninstallWait).UnixMilli(), report.Epoch, report.Epoch, report.SessionID).Scan(&request.OperationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &request, err
}

func (s *Store) AcknowledgePanelUninstall(ctx context.Context, id, operation, session string, epoch uint64, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var currentSession string
	var stage string
	var currentEpoch uint64
	var created int64
	err = tx.QueryRowContext(ctx, `SELECT epoch,session_id,stage,created_at FROM panel_agent_deletions WHERE operation_id=? AND agent_id=?`,
		operation, id).Scan(&currentEpoch, &currentSession, &stage, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAgentRemovalNotFound
	}
	if err != nil {
		return err
	}
	if stage != "waiting_agent" || created <= now.Add(-agentUninstallWait).UnixMilli() {
		return ErrDeletionNotWaiting
	}
	if currentEpoch != epoch || currentSession != session {
		return ErrUnauthorized
	}
	if err := beginPanelDeletionTx(ctx, tx, operation, now.UnixMilli(), false, true); err != nil {
		return err
	}
	return tx.Commit()
}

// Completed acknowledgements may be replayed only by the exact original
// credential and session, until the progress row expires.
func (s *Store) PanelUninstallAcknowledged(ctx context.Context, operation, token, session string, epoch uint64) (bool, error) {
	var acknowledged bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM panel_agent_deletions
		WHERE operation_id=? AND ack_hash=? AND epoch=? AND session_id=?)`,
		operation, auth.Hash(token), epoch, session).Scan(&acknowledged)
	return acknowledged, err
}

func (s *Store) PanelAgentDeletions(ctx context.Context, now time.Time) ([]PanelAgentDeletion, []UninstallNotice, error) {
	deletions := []PanelAgentDeletion{}
	notices := []UninstallNotice{}
	rows, err := s.db.QueryContext(ctx, `SELECT operation_id,name,mode,stage,
		MAX(0,(MIN(COALESCE(wait_ended_at,?),created_at+300000)-created_at)/1000),
		CASE WHEN stage='done' THEN 100.0 WHEN total_rows>0 THEN MIN(100.0,100.0*deleted_rows/total_rows) ELSE 0.0 END
		FROM panel_agent_deletions WHERE finished_at IS NULL OR finished_at>? ORDER BY created_at,operation_id`,
		now.UnixMilli(), now.Add(-deletionDoneLifetime).UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var d PanelAgentDeletion
		if err := rows.Scan(&d.OperationID, &d.Name, &d.Mode, &d.Stage, &d.WaitSeconds, &d.Progress); err != nil {
			rows.Close()
			return nil, nil, err
		}
		deletions = append(deletions, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT operation_id,name,created_at FROM panel_uninstall_notices ORDER BY created_at,operation_id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n UninstallNotice
		if err := rows.Scan(&n.OperationID, &n.Name, &n.CreatedAt); err != nil {
			return nil, nil, err
		}
		notices = append(notices, n)
	}
	return deletions, notices, rows.Err()
}

func (s *Store) AcknowledgeUninstallNotice(ctx context.Context, operation string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM panel_uninstall_notices WHERE operation_id=?`, operation)
	return err
}

type deletionTable struct {
	name      string
	predicate string
	key       string
}

func (s *Store) deletionTables(ctx context.Context) ([]deletionTable, error) {
	// Empty the large indirect children before touching their parents.
	tables := []deletionTable{
		{"probe_results", "job_id IN (SELECT id FROM probe_jobs WHERE agent_id=?)", "rowid"},
		{"quality_facts", "session_key IN (SELECT id FROM quality_sessions WHERE agent_id=?)", "rowid"},
		{"quality_receipts", "session_key IN (SELECT id FROM quality_sessions WHERE agent_id=?)", "(session_key,seq)"},
		{"quality_retired", "session_key IN (SELECT id FROM quality_sessions WHERE agent_id=?)", "session_key"},
		{"quality_buckets", "series_id IN (SELECT id FROM quality_series WHERE agent_id=?)", "(series_id,resolution,bucket_start)"},
		{"quality_fleet_rollups", "series_id IN (SELECT id FROM quality_series WHERE agent_id=?)", ""},
		{"quality_fleet_dirty", "series_id IN (SELECT id FROM quality_series WHERE agent_id=?)", ""},
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.name, t.wr,
		(SELECT group_concat(quoted,',') FROM
			(SELECT '"'||replace(name,'"','""')||'"' AS quoted FROM pragma_table_info(t.name) WHERE pk>0 ORDER BY pk))
		FROM pragma_table_list t
		WHERE t.schema='main' AND t.type='table' AND t.name<>'panel_agent_deletions'
		AND (EXISTS(SELECT 1 FROM pragma_table_info(t.name) WHERE name='agent_id') OR t.name IN ('quality_fleet_rollups','quality_fleet_dirty'))
		ORDER BY CASE t.name WHEN 'probe_schedules' THEN 2 WHEN 'quality_targets' THEN 2 WHEN 'quality_usage' THEN 3 ELSE 1 END,t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var withoutRowID bool
		var primary sql.NullString
		if err := rows.Scan(&name, &withoutRowID, &primary); err != nil {
			return nil, err
		}
		key := "rowid"
		if withoutRowID {
			key = primary.String
			if strings.Contains(key, ",") {
				key = "(" + key + ")"
			}
		}
		pos := slices.IndexFunc(tables, func(t deletionTable) bool { return t.name == name })
		if pos >= 0 {
			tables[pos].key = key
		} else {
			tables = append(tables, deletionTable{name, "agent_id=?", key})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(tables, func(t deletionTable) bool { return t.key == "" }), nil
}

// AdvancePanelDeletion commits one bounded batch. The table position and
// counts commit with the mutation so a restarted process can resume.
func (s *Store) AdvancePanelDeletion(ctx context.Context, now time.Time) (bool, error) {
	var operation string
	err := s.db.QueryRowContext(ctx, `SELECT operation_id FROM panel_agent_deletions
		WHERE stage='waiting_agent' AND created_at<=? ORDER BY created_at LIMIT 1`, now.Add(-agentUninstallWait).UnixMilli()).Scan(&operation)
	if err == nil {
		err = s.SkipAgentUninstall(ctx, operation, now)
		if errors.Is(err, ErrDeletionNotWaiting) {
			err = nil
		}
		return true, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var id string
	var total sql.NullInt64
	var position int
	err = s.db.QueryRowContext(ctx, `SELECT operation_id,agent_id,total_rows,table_position
		FROM panel_agent_deletions WHERE stage='deleting' ORDER BY created_at,operation_id LIMIT 1`).
		Scan(&operation, &id, &total, &position)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.db.ExecContext(ctx, `DELETE FROM panel_agent_deletions WHERE finished_at<=?`, now.Add(-deletionDoneLifetime).UnixMilli())
		return false, err
	}
	if err != nil {
		return false, err
	}
	plan := s.deletePlan.Load()
	if plan == nil {
		tables, err := s.deletionTables(ctx)
		if err != nil {
			return false, err
		}
		s.deletePlan.Store(&tables)
		plan = &tables
	}
	tables := *plan
	if !total.Valid {
		count := int64(1) // agents row, deleted last.
		reader := s.db
		if s.networkStatusDB != nil {
			reader = s.networkStatusDB
		}
		for _, table := range tables {
			var n int64
			query := "SELECT COUNT(*) FROM " + sqliteIdentifier(table.name) + " WHERE " + table.predicate
			if err := reader.QueryRowContext(ctx, query, id).Scan(&n); err != nil {
				return false, err
			}
			count += n
		}
		_, err := s.db.ExecContext(ctx, `UPDATE panel_agent_deletions SET total_rows=? WHERE operation_id=? AND total_rows IS NULL`, count, operation)
		return true, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Recheck the durable cursor in case this batch was already advanced.
	var currentPosition int
	if err := tx.QueryRowContext(ctx, `SELECT table_position FROM panel_agent_deletions WHERE operation_id=? AND stage='deleting'`, operation).Scan(&currentPosition); err != nil || currentPosition != position {
		return false, err
	}
	if position >= len(tables) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agents WHERE id=? AND deleting=1`, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE panel_agent_deletions SET stage='done',finished_at=?,deleted_rows=total_rows WHERE operation_id=?`, now.UnixMilli(), operation); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	table := tables[position]
	name := sqliteIdentifier(table.name)
	keyList := strings.TrimSuffix(strings.TrimPrefix(table.key, "("), ")")
	limit := deletionBatchSize
	// The large histories have several indexes or rollup triggers. Smaller
	// chunks keep their writer transactions short on a single CPU.
	if strings.HasPrefix(table.name, "quality_") || table.name == "minute_metrics" ||
		table.name == "agent_security_batches" || table.name == "probe_jobs" {
		limit = 400
	}
	statement := fmt.Sprintf("DELETE FROM %s WHERE %s IN (SELECT %s FROM %s WHERE %s LIMIT %d)",
		name, table.key, keyList, name, table.predicate, limit)
	result, err := tx.ExecContext(ctx, statement, id)
	if err != nil {
		return false, fmt.Errorf("delete batch from %s: %w", table.name, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n < int64(limit) {
		position++
	}
	if _, err := tx.ExecContext(ctx, `UPDATE panel_agent_deletions SET deleted_rows=deleted_rows+?,table_position=? WHERE operation_id=?`,
		n, position, operation); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
