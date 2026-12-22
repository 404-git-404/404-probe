package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

// Reboot states stored in agent_reboots.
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
	RebootBlockedOffline     RebootConflict = "offline"
	RebootBlockedPaused      RebootConflict = "paused"
	RebootBlockedServerLocal RebootConflict = "server_local"
	RebootBlockedNotAllowed  RebootConflict = "not_allowed"
	RebootBlockedUnavailable RebootConflict = "not_available"
	RebootBlockedUnsupported RebootConflict = "unsupported"
	RebootBlockedBusy        RebootConflict = "busy"
	RebootBlockedNotRequired RebootConflict = "not_required"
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

const agentRebootColumns = `operation_id,state,requested_at,acked_at,finished_at,error_code`

type rebootRowScan struct {
	operation, state string
	requested        int64
	acked, finished  sql.NullInt64
	errorCode        sql.NullString
}

func (r *rebootRowScan) targets() []any {
	return []any{&r.operation, &r.state, &r.requested, &r.acked, &r.finished, &r.errorCode}
}

func (r rebootRowScan) status() RebootStatus {
	status := RebootStatus{OperationID: r.operation, State: r.state, RequestedAt: r.requested}
	if r.acked.Valid {
		status.AckedAt = &r.acked.Int64
	}
	if r.finished.Valid {
		status.FinishedAt = &r.finished.Int64
	}
	if r.errorCode.Valid {
		status.ErrorCode = &r.errorCode.String
	}
	return status
}

// SetRebootRecoveryFloor records when this Server process started so downtime
// (for instance when the Server runs inside a container on a rebooting PVE
// host) does not count against an in-flight reboot's 10-minute recovery window.
func (s *Store) SetRebootRecoveryFloor(at time.Time) {
	if at.IsZero() {
		s.rebootRecoveryFloor.Store(0)
		return
	}
	s.rebootRecoveryFloor.Store(at.UnixMilli())
}

func (s *Store) rebootFloorMS(nowMS int64) int64 {
	floor := s.rebootRecoveryFloor.Load()
	if floor > 0 && floor <= nowMS {
		return floor
	}
	return 0
}

// rebootAt applies the timeouts an expiry sweep has not written yet.
func rebootAt(status RebootStatus, now time.Time, floorMS int64) *RebootStatus {
	nowMS := now.UnixMilli()
	switch status.State {
	case RebootRequested:
		if deadline := status.RequestedAt + protocol.RebootAckTimeout.Milliseconds(); nowMS >= deadline {
			code := RebootErrorNoResponse
			status.State, status.FinishedAt, status.ErrorCode = RebootFailed, &deadline, &code
		}
	case RebootRebooting:
		start := status.RequestedAt
		if status.AckedAt != nil {
			start = *status.AckedAt
		}
		if floorMS > start && floorMS <= nowMS {
			start = floorMS
		}
		if deadline := start + protocol.RebootRecoveryTimeout.Milliseconds(); nowMS >= deadline {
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
// inserts a new row into agent_reboots (retaining the latest 5 per Agent).
func (s *Store) RequestReboot(ctx context.Context, id string, now time.Time, offlineTimeout time.Duration, eligibility RebootEligibility) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	floorMS := s.rebootFloorMS(now.UnixMilli())
	if err := expireRebootsTx(ctx, tx, now, floorMS, id); err != nil {
		return "", err
	}
	if err := expireSystemUpdates(ctx, tx, now, id); err != nil {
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
	var updateActive, rebootActive bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_system_updates WHERE agent_id=? AND state IN ('requested','running')),
		EXISTS(SELECT 1 FROM agent_reboots WHERE agent_id=? AND state IN ('requested','rebooting'))`, id, id).Scan(&updateActive, &rebootActive); err != nil {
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
	case updateActive || rebootActive:
		return "", RebootBlockedBusy
	case !eligibility.RebootRequired:
		return "", RebootBlockedNotRequired
	}
	operation, err := auth.NewID()
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_reboots(agent_id,operation_id,state,requested_at,boot_id) VALUES(?,?,?,?,?)`,
		id, operation, RebootRequested, now.UnixMilli(), bootID); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return "", RebootBlockedBusy
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_reboots WHERE agent_id=? AND id NOT IN
		(SELECT id FROM agent_reboots WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 5)`, id, id); err != nil {
		return "", err
	}
	return operation, tx.Commit()
}

// RebootBlocker is the condition check used by views. It must match the
// checks of RequestReboot.
func RebootBlocker(online, paused, serverLocal, allowed bool, capability string, capable, updateActive bool, latestReboot *RebootStatus, rebootRequired bool) RebootConflict {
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
	case updateActive || (latestReboot != nil && latestReboot.Active()):
		return RebootBlockedBusy
	case !rebootRequired:
		return RebootBlockedNotRequired
	}
	return ""
}

// LatestReboot returns the Agent's most recent panel reboot record, if any.
func (s *Store) LatestReboot(ctx context.Context, id string, now time.Time) (*RebootStatus, error) {
	var scan rebootRowScan
	err := s.db.QueryRowContext(ctx, `SELECT `+agentRebootColumns+` FROM agent_reboots
		WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 1`, id).Scan(scan.targets()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rebootAt(scan.status(), now, s.rebootFloorMS(now.UnixMilli())), nil
}

func latestRebootsTx(ctx context.Context, db systemUpdateQuerier, now time.Time, floorMS int64) (map[string]*RebootStatus, error) {
	rows, err := db.QueryContext(ctx, `SELECT agent_id,`+agentRebootColumns+` FROM (
		SELECT r.*,ROW_NUMBER() OVER (PARTITION BY r.agent_id ORDER BY r.requested_at DESC,r.id DESC) AS rank
		FROM agent_reboots r JOIN agents a ON a.id=r.agent_id WHERE a.revoked=0
	) WHERE rank=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	last := make(map[string]*RebootStatus)
	for rows.Next() {
		var id string
		var scan rebootRowScan
		if err := rows.Scan(append([]any{&id}, scan.targets()...)...); err != nil {
			return nil, err
		}
		last[id] = rebootAt(scan.status(), now, floorMS)
	}
	return last, rows.Err()
}

func attachHistoryRebootsTx(ctx context.Context, tx *sql.Tx, id string, history []SystemUpdateStatus, now time.Time, floorMS int64) error {
	if len(history) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+agentRebootColumns+` FROM agent_reboots
		WHERE agent_id=? ORDER BY requested_at DESC,id DESC LIMIT 5`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var reboots []RebootStatus
	for rows.Next() {
		var scan rebootRowScan
		if err := rows.Scan(scan.targets()...); err != nil {
			return err
		}
		reboots = append(reboots, *rebootAt(scan.status(), now, floorMS))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(reboots) == 0 {
		return nil
	}
	for i := range history {
		u := &history[i]
		if u.FinishedAt == nil || u.Active() {
			continue
		}
		// A reboot cannot be requested while the update runs, so the update's
		// request time bounds the window. Both are Server times; finished_at
		// comes from the machine clock.
		low := u.RequestedAt
		var succeeded, fallback *RebootStatus
		for j := range reboots {
			r := &reboots[j]
			if r.RequestedAt < low {
				continue
			}
			if i > 0 && r.RequestedAt >= history[i-1].RequestedAt {
				continue
			}
			if r.State == RebootSucceeded && succeeded == nil {
				copy := *r
				succeeded = &copy
			}
			if fallback == nil {
				copy := *r
				fallback = &copy
			}
		}
		if succeeded != nil {
			u.Reboot = succeeded
		} else if fallback != nil {
			u.Reboot = fallback
		}
	}
	return nil
}

// rebootReportTx completes a reboot when the Agent reports from a new boot and
// hands a pending request to an Agent that can execute it. A timed-out reboot
// is only completed late when it is the Agent's latest reboot and no newer
// panel system update was requested after it.
func rebootReportTx(ctx context.Context, tx *sql.Tx, state *State, report protocol.Report, now time.Time) error {
	id := state.AgentID
	if report.BootID != "" {
		result, err := tx.ExecContext(ctx, `UPDATE agent_reboots SET state=?,finished_at=?
			WHERE agent_id=? AND boot_id<>'' AND boot_id<>? AND (
				state='rebooting' OR (
					state='timeout' AND id=(
						SELECT latest.id FROM agent_reboots latest WHERE latest.agent_id=? ORDER BY latest.requested_at DESC,latest.id DESC LIMIT 1
					) AND NOT EXISTS(
						SELECT 1 FROM agent_system_updates u WHERE u.agent_id=agent_reboots.agent_id AND u.requested_at>agent_reboots.requested_at
					)
				)
			)`,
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
	err := tx.QueryRowContext(ctx, `SELECT operation_id FROM agent_reboots
		WHERE agent_id=? AND state='requested' AND requested_at>? ORDER BY requested_at DESC,id DESC LIMIT 1`,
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
	var current rebootRowScan
	err = tx.QueryRowContext(ctx, `SELECT id,`+agentRebootColumns+` FROM agent_reboots WHERE agent_id=? AND operation_id=?`,
		agentID, operationID).Scan(append([]any{&row}, current.targets()...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRebootNotFound
	}
	if err != nil {
		return err
	}
	status := rebootAt(current.status(), now, s.rebootFloorMS(now.UnixMilli()))
	nowMS := now.UnixMilli()
	switch {
	case request.Status == protocol.RebootStatusRebooting && status.State == RebootRebooting:
		return nil // repeated acknowledgement
	case request.Status == protocol.RebootStatusRebooting && status.State == RebootRequested:
		_, err = tx.ExecContext(ctx, `UPDATE agent_reboots SET state=?,acked_at=? WHERE id=?`, RebootRebooting, nowMS, row)
	case request.Status != protocol.RebootStatusRebooting && (status.State == RebootRequested || status.State == RebootRebooting):
		state := RebootRejected
		if request.Status == protocol.RebootStatusFailed {
			state = RebootFailed
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_reboots SET state=?,finished_at=?,error_code=? WHERE id=?`,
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

func expireRebootsTx(ctx context.Context, db systemUpdateExecer, now time.Time, floorMS int64, id string) error {
	nowMS := now.UnixMilli()
	ack, recovery := protocol.RebootAckTimeout.Milliseconds(), protocol.RebootRecoveryTimeout.Milliseconds()
	filter, args := "", []any{}
	if id != "" {
		filter, args = " AND agent_id=?", []any{id}
	}
	if _, err := db.ExecContext(ctx, `UPDATE agent_reboots SET state=?,error_code=?,finished_at=requested_at+?
		WHERE state='requested' AND requested_at<=?`+filter,
		append([]any{RebootFailed, RebootErrorNoResponse, ack, nowMS - ack}, args...)...); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE agent_reboots SET state=?,finished_at=MAX(COALESCE(acked_at,requested_at),?)+?
		WHERE state='rebooting' AND MAX(COALESCE(acked_at,requested_at),?)<=?`+filter,
		append([]any{RebootTimeout, floorMS, recovery, floorMS, nowMS - recovery}, args...)...)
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
	floorMS := s.rebootFloorMS(nowMS)
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT agent_id FROM agent_reboots
		WHERE state='requested' AND requested_at<=? OR state='rebooting' AND MAX(COALESCE(acked_at,requested_at),?)<=?`,
		nowMS-protocol.RebootAckTimeout.Milliseconds(), floorMS, nowMS-protocol.RebootRecoveryTimeout.Milliseconds())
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
	if err := expireRebootsTx(ctx, tx, now, floorMS, ""); err != nil {
		return nil, err
	}
	return changed, tx.Commit()
}
