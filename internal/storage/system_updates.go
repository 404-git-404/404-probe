package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

const SystemUpdateTimeout = 35 * time.Minute

const systemUpdateColumns = `operation_id,state,requested_at,started_at,finished_at,
	COALESCE(upgraded_count,0),COALESCE(packages_json,'[]'),COALESCE(reboot_required,0),COALESCE(log_tail,''),error_code`

type SystemUpdateStatus struct {
	protocol.SystemUpdateResult
	RequestedAt int64 `json:"requested_at"`
	// Reboot is the panel reboot that followed this update, if any.
	Reboot *RebootStatus `json:"reboot,omitempty"`
}

func (s SystemUpdateStatus) Active() bool { return s.State == "requested" || s.State == "running" }

type SystemUpdateMetadata struct {
	Capability string                 `json:"system_update_capability,omitempty"`
	Packages   *protocol.PackageCheck `json:"system_update_packages,omitempty"`
}

type storedHostState struct {
	*HostHealthState
	SystemUpdateMetadata
}

func decodeStoredHostState(raw sql.NullString, state *State) error {
	if !raw.Valid {
		return nil
	}
	var saved storedHostState
	if err := json.Unmarshal([]byte(raw.String), &saved); err != nil {
		return err
	}
	state.HostHealth, state.SystemUpdate = saved.HostHealthState, saved.SystemUpdateMetadata
	return nil
}

type SystemUpdateConflict string

func (c SystemUpdateConflict) Error() string { return string(c) }

type SystemUpdateCooldownError struct {
	NextAllowedAt int64
}

func (SystemUpdateCooldownError) Error() string { return "system_update_cooldown" }

func NextSystemUpdateAllowedAt(lastRequested int64, now time.Time) *int64 {
	next := lastRequested + protocol.SystemUpdateCooldown.Milliseconds()
	if lastRequested > 0 && next > now.UnixMilli() {
		return &next
	}
	return nil
}

const packageCheckFutureSkew = 5 * time.Minute

// A timestamped package check from the updater can arrive before the normal
// root-export collector has exchanged its next snapshot. A stored check more
// than 5 minutes ahead of Server time means the machine clock was wrong: a
// timestamped check that is no longer ahead, or lies far before the stored one,
// replaces it. While the clock stays ahead, checks keep their own order so that
// a stale root export cannot replace a finished update.
func newestPackageCheck(current, candidate *protocol.PackageCheck, now time.Time) *protocol.PackageCheck {
	if candidate == nil {
		return current
	}
	if current == nil {
		return candidate
	}
	limit := now.Add(packageCheckFutureSkew).UnixMilli()
	if current.CheckedAt > limit && candidate.CheckedAt > 0 &&
		(candidate.CheckedAt <= limit || current.CheckedAt-candidate.CheckedAt > time.Hour.Milliseconds()) {
		return candidate
	}
	if candidate.CheckedAt < current.CheckedAt {
		return current
	}
	return candidate
}

func (s *Store) SetSystemUpdateAllowed(ctx context.Context, id string, allowed bool) error {
	result, err := s.db.ExecContext(ctx, `UPDATE agents SET system_update_allowed=? WHERE id=? AND revoked=0`, allowed, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return ErrAgentNotFound
	}
	return nil
}

func (s *Store) RequestSystemUpdate(ctx context.Context, id string, now time.Time, offlineTimeout time.Duration) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var revoked, paused, allowed bool
	var lastSeen sql.NullInt64
	var capability string
	err = tx.QueryRowContext(ctx, `SELECT a.revoked,a.disabled_at IS NOT NULL,a.system_update_allowed,st.last_seen,
		COALESCE(json_extract(st.host_health_json,'$.system_update_capability'),'')
		FROM agents a LEFT JOIN agent_state st ON st.agent_id=a.id WHERE a.id=?`, id).
		Scan(&revoked, &paused, &allowed, &lastSeen, &capability)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAgentNotFound
	}
	if err != nil {
		return "", err
	}
	switch {
	case revoked:
		return "", ErrAgentNotFound
	case paused:
		return "", SystemUpdateConflict("paused")
	case !lastSeen.Valid || lastSeen.Int64 <= 0 || lastSeen.Int64 < now.Add(-offlineTimeout).UnixMilli():
		return "", SystemUpdateConflict("offline")
	case !allowed:
		return "", SystemUpdateConflict("not_allowed")
	case capability != protocol.SystemUpdateAvailable:
		return "", SystemUpdateConflict("not_available")
	}
	// A machine waiting for a panel reboot gets no new update first.
	if err := expireRebootsTx(ctx, tx, now, s.rebootFloorMS(now.UnixMilli()), id); err != nil {
		return "", err
	}
	var rebooting bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_reboots WHERE agent_id=? AND state IN ('requested','rebooting'))`, id).Scan(&rebooting); err != nil {
		return "", err
	}
	if rebooting {
		return "", SystemUpdateConflict("rebooting")
	}
	nowMS := now.UnixMilli()
	var lastRequested int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(requested_at),0) FROM agent_system_updates WHERE agent_id=?`, id).Scan(&lastRequested); err != nil {
		return "", err
	}
	if next := NextSystemUpdateAllowedAt(lastRequested, now); next != nil {
		return "", SystemUpdateCooldownError{NextAllowedAt: *next}
	}
	if err := expireSystemUpdates(ctx, tx, now, id); err != nil {
		return "", err
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_system_updates WHERE agent_id=? AND state IN ('requested','running'))`, id).Scan(&busy); err != nil {
		return "", err
	}
	if busy {
		return "", SystemUpdateConflict("busy")
	}
	operation, err := auth.NewID()
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_system_updates(agent_id,operation_id,state,requested_at) VALUES(?,?,'requested',?)`, id, operation, nowMS); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_system_updates WHERE agent_id=? AND id NOT IN
		(SELECT id FROM agent_system_updates WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 5)`, id, id); err != nil {
		return "", err
	}
	return operation, tx.Commit()
}

type systemUpdateExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func expireSystemUpdates(ctx context.Context, db systemUpdateExecer, now time.Time, id string) error {
	query := `UPDATE agent_system_updates SET state='unknown',error_code='timeout',finished_at=requested_at+?
		WHERE state IN ('requested','running') AND requested_at<=?`
	args := []any{SystemUpdateTimeout.Milliseconds(), now.Add(-SystemUpdateTimeout).UnixMilli()}
	if id != "" {
		query += " AND agent_id=?"
		args = append(args, id)
	}
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

func (s *Store) ExpireSystemUpdates(ctx context.Context, now time.Time) error {
	return expireSystemUpdates(ctx, s.db, now, "")
}

func updateSystemUpdateReport(ctx context.Context, tx *sql.Tx, state *State, report protocol.Report, now time.Time, allowed bool) error {
	id := state.AgentID
	if err := expireSystemUpdates(ctx, tx, now, id); err != nil {
		return err
	}
	if r := report.SystemUpdateResult; r != nil {
		if r.State == "running" {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_system_updates SET state='running',started_at=? WHERE agent_id=? AND operation_id=? AND state='requested'`, r.StartedAt, id, r.OperationID); err != nil {
				return err
			}
		} else {
			packages, err := json.Marshal(r.Packages)
			if err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `UPDATE agent_system_updates SET state=?,started_at=?,finished_at=?,upgraded_count=?,
				packages_json=?,reboot_required=?,log_tail=?,error_code=? WHERE agent_id=? AND operation_id=? AND state IN ('requested','running')`,
				systemUpdateResultState(r.State, r.ErrorCode), r.StartedAt, r.FinishedAt, r.UpgradedCount, string(packages), r.RebootRequired, r.LogTail, r.ErrorCode, id, r.OperationID)
			if err != nil {
				return err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if changed != 0 {
				state.SystemUpdateChanged = true
				state.SystemUpdate.Packages = newestPackageCheck(state.SystemUpdate.Packages, r.PackageCheck, now)
			}
			// A stale or already committed result is safe for the Agent to forget.
			state.SystemUpdateAck = r.OperationID
		}
	}
	if !allowed || report.SystemUpdate != protocol.SystemUpdateAvailable {
		return nil
	}
	var request protocol.SystemUpdateRequest
	err := tx.QueryRowContext(ctx, `SELECT operation_id,requested_at FROM agent_system_updates WHERE agent_id=? AND state='requested' LIMIT 1`, id).
		Scan(&request.OperationID, &request.RequestedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		state.SystemUpdateRequest = &request
	}
	return err
}

// scanSystemUpdate reads systemUpdateColumns after any prefix columns.
func scanSystemUpdate(row dashboardScanner, prefix ...any) (SystemUpdateStatus, error) {
	var update SystemUpdateStatus
	var packages string
	targets := append(prefix, &update.OperationID, &update.State, &update.RequestedAt, &update.StartedAt, &update.FinishedAt,
		&update.UpgradedCount, &packages, &update.RebootRequired, &update.LogTail, &update.ErrorCode)
	err := row.Scan(targets...)
	if err != nil {
		return update, err
	}
	if err := json.Unmarshal([]byte(packages), &update.Packages); err != nil {
		return update, err
	}
	if update.Packages == nil {
		update.Packages = []string{}
	}
	return update, nil
}

func (s *Store) SystemUpdate(ctx context.Context, operation string, now time.Time) (SystemUpdateStatus, error) {
	update, err := scanSystemUpdate(s.db.QueryRowContext(ctx, `SELECT `+systemUpdateColumns+` FROM agent_system_updates WHERE operation_id=?`, operation))
	return systemUpdateAt(update, now), err
}

func systemUpdateResultState(state string, code *string) string {
	if state == "failed" && code != nil && *code == "rate_limited" {
		return "skipped"
	}
	return state
}

func systemUpdateAt(update SystemUpdateStatus, now time.Time) SystemUpdateStatus {
	update.State = systemUpdateResultState(update.State, update.ErrorCode)
	deadline := update.RequestedAt + SystemUpdateTimeout.Milliseconds()
	if update.Active() && now.UnixMilli() >= deadline {
		timeout := "timeout"
		update.State, update.ErrorCode, update.FinishedAt = "unknown", &timeout, &deadline
	}
	return update
}

func (s *Store) ReadSystemUpdateHistory(ctx context.Context, id string, now time.Time) (bool, []SystemUpdateStatus, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT system_update_allowed FROM agents WHERE id=?`, id).Scan(&allowed); err != nil {
		return false, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+systemUpdateColumns+` FROM agent_system_updates WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 5`, id)
	if err != nil {
		return false, nil, err
	}
	history := []SystemUpdateStatus{}
	for rows.Next() {
		update, err := scanSystemUpdate(rows)
		if err != nil {
			rows.Close()
			return false, nil, err
		}
		history = append(history, systemUpdateAt(update, now))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, nil, err
	}
	if err := attachHistoryRebootsTx(ctx, tx, id, history, now, s.rebootFloorMS(now.UnixMilli())); err != nil {
		return false, nil, err
	}
	return allowed, history, nil
}

type systemUpdateQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func recentSystemUpdates(ctx context.Context, db systemUpdateQuerier, now time.Time) (map[string][]SystemUpdateStatus, error) {
	// Only the newest record is shown in full; older ones bound the apt history
	// matching, so their package lists and logs (up to 64 KiB) stay unread.
	rows, err := db.QueryContext(ctx, `SELECT agent_id,`+systemUpdateColumns+` FROM (
		SELECT agent_id,id,operation_id,state,requested_at,started_at,finished_at,upgraded_count,
			CASE WHEN rank=1 THEN packages_json END AS packages_json,reboot_required,
			CASE WHEN rank=1 THEN log_tail END AS log_tail,error_code
		FROM (
			SELECT u.*,ROW_NUMBER() OVER (PARTITION BY u.agent_id ORDER BY u.requested_at DESC,u.id DESC) AS rank
			FROM agent_system_updates u JOIN agents a ON a.id=u.agent_id WHERE a.revoked=0
		)
	) ORDER BY agent_id,requested_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byAgent := make(map[string][]SystemUpdateStatus)
	for rows.Next() {
		var id string
		update, err := scanSystemUpdate(rows, &id)
		if err != nil {
			return nil, err
		}
		byAgent[id] = append(byAgent[id], systemUpdateAt(update, now))
	}
	return byAgent, rows.Err()
}
