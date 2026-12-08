package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

// Reboot states stored on the system update row the reboot follows.
const (
	RebootRequested = "requested" // waiting for the Agent to acknowledge
	RebootRebooting = "rebooting" // acknowledged, waiting for a new boot
	RebootSucceeded = "succeeded" // the Agent reported from a new boot
	RebootTimeout   = "timeout"   // no report from a new boot within 10 minutes
	RebootRejected  = "rejected"  // the Agent refused before rebooting
	RebootFailed    = "failed"    // never acknowledged, or the Updater failed
)

// RebootErrorNoResponse marks a request the Agent never acknowledged.
const RebootErrorNoResponse = "no_response"

var (
	ErrRebootNotFound   = errors.New("reboot operation not found")
	ErrRebootTransition = errors.New("reboot state transition is not allowed")
)

// RebootConflict names the first unmet reboot condition.
type RebootConflict string

func (c RebootConflict) Error() string { return string(c) }

const (
	RebootBlockedOffline         RebootConflict = "offline"
	RebootBlockedPaused          RebootConflict = "paused"
	RebootBlockedServerLocal     RebootConflict = "server_local"
	RebootBlockedNotAllowed      RebootConflict = "not_allowed"
	RebootBlockedUnavailable     RebootConflict = "not_available"
	RebootBlockedUnsupported     RebootConflict = "unsupported"
	RebootBlockedNoUpdate        RebootConflict = "no_reboot_update"
	RebootBlockedAlreadyRebooted RebootConflict = "already_rebooted"
	RebootBlockedBusy            RebootConflict = "busy"
	RebootBlockedNotRequired     RebootConflict = "not_required"
)

type RebootStatus struct {
	OperationID string  `json:"operation_id"`
	State       string  `json:"state"`
	RequestedAt int64   `json:"requested_at"`
	AckedAt     *int64  `json:"acked_at"`
	FinishedAt  *int64  `json:"finished_at"`
	ErrorCode   *string `json:"error_code"`
}

func (r RebootStatus) Active() bool { return r.State == RebootRequested || r.State == RebootRebooting }

// consumed reports whether this attempt reached the machine. A rejected or
// unacknowledged attempt leaves the update's single reboot available.
func (r RebootStatus) consumed() bool {
	return r.State == RebootRebooting || r.State == RebootSucceeded || r.State == RebootTimeout
}

const rebootColumns = `reboot_operation_id,reboot_state,COALESCE(reboot_requested_at,0),reboot_acked_at,reboot_finished_at,reboot_error_code`

type rebootScan struct {
	operation, state sql.NullString
	requested        int64
	acked, finished  sql.NullInt64
	errorCode        sql.NullString
}

func (r *rebootScan) targets() []any {
	return []any{&r.operation, &r.state, &r.requested, &r.acked, &r.finished, &r.errorCode}
}

func (r rebootScan) status() *RebootStatus {
	if !r.operation.Valid || !r.state.Valid {
		return nil
	}
	status := RebootStatus{OperationID: r.operation.String, State: r.state.String, RequestedAt: r.requested}
	if r.acked.Valid {
		status.AckedAt = &r.acked.Int64
	}
	if r.finished.Valid {
		status.FinishedAt = &r.finished.Int64
	}
	if r.errorCode.Valid {
		status.ErrorCode = &r.errorCode.String
	}
	return &status
}

// rebootAt applies the timeouts an expiry sweep has not written yet.
func rebootAt(status RebootStatus, now time.Time) *RebootStatus {
	switch status.State {
	case RebootRequested:
		if deadline := status.RequestedAt + protocol.RebootAckTimeout.Milliseconds(); now.UnixMilli() >= deadline {
			code := RebootErrorNoResponse
			status.State, status.FinishedAt, status.ErrorCode = RebootFailed, &deadline, &code
		}
	case RebootRebooting:
		start := status.RequestedAt
		if status.AckedAt != nil {
			start = *status.AckedAt
		}
		if deadline := start + protocol.RebootRecoveryTimeout.Milliseconds(); now.UnixMilli() >= deadline {
			status.State, status.FinishedAt = RebootTimeout, &deadline
		}
	}
	return &status
}

// RebootEligibility is what the Server knows about a reboot request besides
// the stored records: the in-memory system checks and the Server-local Agent.
type RebootEligibility struct {
	ServerLocal    bool
	RebootRequired bool
}

// RequestReboot checks every stored reboot condition in one transaction and
// records the request on the latest panel system update.
func (s *Store) RequestReboot(ctx context.Context, id string, now time.Time, offlineTimeout time.Duration, eligibility RebootEligibility) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := expireRebootsTx(ctx, tx, now, id); err != nil {
		return "", err
	}
	var revoked, paused, allowed, capable bool
	var lastSeen sql.NullInt64
	var capability, bootID string
	err = tx.QueryRowContext(ctx, `SELECT a.revoked,a.disabled_at IS NOT NULL,a.system_update_allowed,st.last_seen,
		COALESCE(json_extract(st.host_health_json,'$.system_update_capability'),''),COALESCE(st.boot_id,''),COALESCE(m.reboot,0)
		FROM agents a LEFT JOIN agent_state st ON st.agent_id=a.id
		LEFT JOIN agent_management_capabilities m ON m.agent_id=a.id AND m.epoch=st.epoch AND m.session_id=st.session_id
		WHERE a.id=?`, id).Scan(&revoked, &paused, &allowed, &lastSeen, &capability, &bootID, &capable)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAgentNotFound
	}
	if err != nil {
		return "", err
	}
	latest, update, err := latestSystemUpdateTx(ctx, tx, id, now)
	if err != nil {
		return "", err
	}
	switch {
	case revoked:
		return "", ErrAgentNotFound
	case paused:
		return "", RebootBlockedPaused
	case !lastSeen.Valid || lastSeen.Int64 <= 0 || lastSeen.Int64 < now.Add(-offlineTimeout).UnixMilli():
		return "", RebootBlockedOffline
	case eligibility.ServerLocal:
		return "", RebootBlockedServerLocal
	case !allowed:
		return "", RebootBlockedNotAllowed
	case capability != protocol.SystemUpdateAvailable:
		return "", RebootBlockedUnavailable
	case !capable:
		return "", RebootBlockedUnsupported
	}
	if blocked := rebootUpdateBlocker(update); blocked != "" {
		return "", blocked
	}
	if !eligibility.RebootRequired {
		return "", RebootBlockedNotRequired
	}
	operation, err := auth.NewID()
	if err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_operation_id=?,reboot_state=?,reboot_requested_at=?,
		reboot_acked_at=NULL,reboot_finished_at=NULL,reboot_error_code=NULL,reboot_boot_id=?
		WHERE id=? AND COALESCE(reboot_state,'') NOT IN ('requested','rebooting','succeeded','timeout')`,
		operation, RebootRequested, now.UnixMilli(), bootID, latest)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return "", err
		}
		return "", RebootBlockedBusy
	}
	return operation, tx.Commit()
}

// rebootUpdateBlocker applies the update-related conditions: the latest panel
// update succeeded and needs a reboot, and it has not been followed by one.
func rebootUpdateBlocker(update *SystemUpdateStatus) RebootConflict {
	switch {
	case update == nil || update.State != "succeeded" || !update.RebootRequired:
		if update != nil && update.Active() {
			return RebootBlockedBusy
		}
		return RebootBlockedNoUpdate
	case update.Reboot != nil && update.Reboot.Active():
		return RebootBlockedBusy
	case update.Reboot != nil && update.Reboot.consumed():
		return RebootBlockedAlreadyRebooted
	}
	return ""
}

// RebootBlocker is the condition check used by views. It must match the
// checks of RequestReboot.
func RebootBlocker(online, paused, serverLocal, allowed bool, capability string, capable bool, update *SystemUpdateStatus, rebootRequired bool) RebootConflict {
	switch {
	case paused:
		return RebootBlockedPaused
	case !online:
		return RebootBlockedOffline
	case serverLocal:
		return RebootBlockedServerLocal
	case !allowed:
		return RebootBlockedNotAllowed
	case capability != protocol.SystemUpdateAvailable:
		return RebootBlockedUnavailable
	case !capable:
		return RebootBlockedUnsupported
	}
	if blocked := rebootUpdateBlocker(update); blocked != "" {
		return blocked
	}
	if !rebootRequired {
		return RebootBlockedNotRequired
	}
	return ""
}

func latestSystemUpdateTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (int64, *SystemUpdateStatus, error) {
	var row int64
	update, err := scanSystemUpdate(tx.QueryRowContext(ctx, `SELECT id,`+systemUpdateColumns+` FROM agent_system_updates
		WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 1`, id), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	update = systemUpdateAt(update, now)
	return row, &update, nil
}

// rebootReportTx completes a reboot when the Agent reports from a new boot and
// hands a pending request to an Agent that can execute it. A timed-out reboot
// is only completed late on the Agent's latest system update; older history
// keeps its timeout.
func rebootReportTx(ctx context.Context, tx *sql.Tx, state *State, report protocol.Report, now time.Time) error {
	id := state.AgentID
	if report.BootID != "" {
		result, err := tx.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_state=?,reboot_finished_at=?
			WHERE agent_id=? AND reboot_boot_id<>? AND (reboot_state='rebooting' OR (reboot_state='timeout' AND id=(
				SELECT latest.id FROM agent_system_updates latest WHERE latest.agent_id=? ORDER BY latest.requested_at DESC,latest.id DESC LIMIT 1)))`,
			RebootSucceeded, now.UnixMilli(), id, report.BootID, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 0 {
			state.RebootChanged = true
		}
	}
	if report.Management == nil || !report.Management.Reboot {
		return nil
	}
	var request protocol.RebootRequest
	err := tx.QueryRowContext(ctx, `SELECT reboot_operation_id FROM agent_system_updates
		WHERE agent_id=? AND reboot_state='requested' AND reboot_requested_at>? ORDER BY reboot_requested_at DESC LIMIT 1`,
		id, now.Add(-protocol.RebootAckTimeout).UnixMilli()).Scan(&request.OperationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		state.RebootRequest = &request
	}
	return err
}

// MarkRebootStatus records the Agent's answer to a reboot request. The answer
// must come from the Agent session currently reporting for this Agent.
func (s *Store) MarkRebootStatus(ctx context.Context, agentID, operationID string, request protocol.RebootStatusRequest, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var epoch int64
	var session string
	err = tx.QueryRowContext(ctx, `SELECT epoch,session_id FROM agent_state WHERE agent_id=?`, agentID).Scan(&epoch, &session)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if uint64(epoch) != request.AgentEpoch || session != request.SessionID {
		return ErrUnauthorized
	}
	var row int64
	var current rebootScan
	err = tx.QueryRowContext(ctx, `SELECT id,`+rebootColumns+` FROM agent_system_updates WHERE agent_id=? AND reboot_operation_id=?`,
		agentID, operationID).Scan(append([]any{&row}, current.targets()...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRebootNotFound
	}
	if err != nil {
		return err
	}
	status := rebootAt(*current.status(), now)
	nowMS := now.UnixMilli()
	switch {
	case request.Status == protocol.RebootStatusRebooting && status.State == RebootRebooting:
		return nil // repeated acknowledgement
	case request.Status == protocol.RebootStatusRebooting && status.State == RebootRequested:
		_, err = tx.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_state=?,reboot_acked_at=? WHERE id=?`, RebootRebooting, nowMS, row)
	case request.Status != protocol.RebootStatusRebooting && (status.State == RebootRequested || status.State == RebootRebooting):
		state := RebootRejected
		if request.Status == protocol.RebootStatusFailed {
			state = RebootFailed
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_state=?,reboot_finished_at=?,reboot_error_code=? WHERE id=?`,
			state, nowMS, request.ErrorCode, row)
	case request.Status != protocol.RebootStatusRebooting && (status.State == RebootRejected || status.State == RebootFailed) &&
		status.ErrorCode != nil && *status.ErrorCode == request.ErrorCode:
		return nil // repeated answer
	default:
		return ErrRebootTransition
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func expireRebootsTx(ctx context.Context, db systemUpdateExecer, now time.Time, id string) error {
	nowMS := now.UnixMilli()
	ack, recovery := protocol.RebootAckTimeout.Milliseconds(), protocol.RebootRecoveryTimeout.Milliseconds()
	filter, args := "", []any{}
	if id != "" {
		filter, args = " AND agent_id=?", []any{id}
	}
	if _, err := db.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_state=?,reboot_error_code=?,reboot_finished_at=reboot_requested_at+?
		WHERE reboot_state='requested' AND reboot_requested_at<=?`+filter,
		append([]any{RebootFailed, RebootErrorNoResponse, ack, nowMS - ack}, args...)...); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE agent_system_updates SET reboot_state=?,reboot_finished_at=COALESCE(reboot_acked_at,reboot_requested_at)+?
		WHERE reboot_state='rebooting' AND COALESCE(reboot_acked_at,reboot_requested_at)<=?`+filter,
		append([]any{RebootTimeout, recovery, nowMS - recovery}, args...)...)
	return err
}

// ExpireReboots persists reboot timeouts and returns the Agents whose reboot
// state changed, so their cards can be refreshed.
func (s *Store) ExpireReboots(ctx context.Context, now time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	nowMS := now.UnixMilli()
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT agent_id FROM agent_system_updates
		WHERE reboot_state='requested' AND reboot_requested_at<=? OR reboot_state='rebooting' AND COALESCE(reboot_acked_at,reboot_requested_at)<=?`,
		nowMS-protocol.RebootAckTimeout.Milliseconds(), nowMS-protocol.RebootRecoveryTimeout.Milliseconds())
	if err != nil {
		return nil, err
	}
	var changed []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		changed = append(changed, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if err := expireRebootsTx(ctx, tx, now, ""); err != nil {
		return nil, err
	}
	return changed, tx.Commit()
}
