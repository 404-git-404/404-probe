package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"404-probe/internal/auth"
)

const reattachTTL = 24 * time.Hour

var (
	ErrReattachInvalid = errors.New("invalid reattach token")
	ErrReattachUsed    = errors.New("used reattach token")
	ErrReattachExpired = errors.New("expired reattach token")
	ErrReattachRevoked = errors.New("revoked reattach token")
	ErrAgentReattached = fmt.Errorf("agent reattached: %w", ErrAgentRevoked)
)

type RetiredAgentCredential struct {
	Cause   error
	Version string
}

func (e *RetiredAgentCredential) Error() string { return e.Cause.Error() }
func (e *RetiredAgentCredential) Unwrap() error { return e.Cause }

func (s *Store) AgentReattachExpiry(ctx context.Context, id string, now time.Time) (*int64, error) {
	var expiry *int64
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT expires_at FROM agent_reattach_tokens
		WHERE agent_id=a.id AND state='active' AND expires_at>?) FROM visible_agents a WHERE a.id=? AND a.revoked=0`,
		now.UnixMilli(), id).Scan(&expiry)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrAgentNotFound
	}
	return expiry, err
}

func (s *Store) RevokeAgentReattachToken(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_reattach_tokens SET state='revoked'
		WHERE agent_id=? AND state='active' AND expires_at>?`, id, now.UnixMilli())
	return err
}

func (s *Store) CreateAgentReattachToken(ctx context.Context, id string, now time.Time) (string, int64, error) {
	token, digest, err := auth.NewToken()
	if err != nil {
		return "", 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback()
	// Old expired records remain distinguishable from explicitly voided commands.
	if _, err := tx.ExecContext(ctx, `UPDATE agent_reattach_tokens SET state='revoked' WHERE agent_id=? AND state='active' AND expires_at>?`, id, now.UnixMilli()); err != nil {
		return "", 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_reattach_tokens SET state='expired' WHERE agent_id=? AND state='active'`, id); err != nil {
		return "", 0, err
	}
	expires := now.Add(reattachTTL).UnixMilli()
	result, err := tx.ExecContext(ctx, `INSERT INTO agent_reattach_tokens(token_hash,agent_id,expires_at,state)
		SELECT ?,id,?,'active' FROM visible_agents WHERE id=? AND revoked=0`, digest, expires, id)
	if err != nil {
		return "", 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", 0, err
	}
	if n == 0 {
		return "", 0, ErrAgentNotFound
	}
	return token, expires, tx.Commit()
}

func (s *Store) RedeemAgentReattachToken(ctx context.Context, token string, now time.Time) (string, string, error) {
	credential, newHash, err := auth.NewToken()
	if err != nil {
		return "", "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	digest := auth.Hash(token)
	var id, state string
	var expiry int64
	err = tx.QueryRowContext(ctx, `SELECT agent_id,state,expires_at FROM agent_reattach_tokens WHERE token_hash=?`, digest).Scan(&id, &state, &expiry)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", ErrReattachInvalid
	case err != nil:
		return "", "", err
	case state == "used":
		return "", "", ErrReattachUsed
	case state == "revoked":
		return "", "", ErrReattachRevoked
	case expiry <= now.UnixMilli() || state == "expired":
		return "", "", ErrReattachExpired
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO deleted_agent_credentials(token_hash,replaced,agent_version)
		SELECT a.token_hash,1,COALESCE(s.agent_version,'') FROM visible_agents a
		LEFT JOIN agent_state s ON a.id=s.agent_id WHERE a.id=? AND a.revoked=0
		AND NOT EXISTS(SELECT 1 FROM agent_removal_operations o WHERE o.agent_id=a.id)`, id)
	if err != nil {
		return "", "", err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", "", err
	}
	if n == 0 {
		return "", "", ErrReattachRevoked
	}
	stamp := now.UnixMilli()
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET token_hash=?,reattached_at=?,updated_at=?,
		paused_contact_at=0,disk_fault_acknowledged_at=?,machine_id_hash='',machine_id_seen=0 WHERE id=?`,
		newHash, stamp, stamp, stamp, id); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_reattach_traffic(agent_id,rx_total,tx_total)
		SELECT agent_id,rx_total,tx_total FROM agent_state WHERE agent_id=?
		ON CONFLICT(agent_id) DO UPDATE SET rx_total=excluded.rx_total,tx_total=excluded.tx_total`, id); err != nil {
		return "", "", err
	}
	for _, table := range []string{"agent_state", "agent_hardware", "agent_security_baselines", "agent_singbox_structures",
		"agent_startup_disk_failures", "agent_management_capabilities", "agent_benchmark_requests", "agent_security_capabilities"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+sqliteIdentifier(table)+" WHERE agent_id=?", id); err != nil {
			return "", "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ended_at=MAX(started_at,?) WHERE agent_id=? AND ended_at IS NULL`, stamp, id); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET active=0 WHERE agent_id=?`, id); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_presence_events(agent_id,at,kind)
		SELECT agent_id,MIN(offline_at,?),'offline' FROM agent_presence WHERE agent_id=?`, stamp, id); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_presence WHERE agent_id=?`, id); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_reattach_tokens SET state='used' WHERE token_hash=?`, digest); err != nil {
		return "", "", err
	}
	return id, credential, tx.Commit()
}

func restoreReattachedTrafficTx(ctx context.Context, tx *sql.Tx, state *State) error {
	err := tx.QueryRowContext(ctx, `DELETE FROM agent_reattach_traffic WHERE agent_id=? RETURNING rx_total,tx_total`, state.AgentID).
		Scan(&state.RXTotal, &state.TXTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
