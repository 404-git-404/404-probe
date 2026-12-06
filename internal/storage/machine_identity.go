package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

func MachineIDHash(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id := strings.ToLower(strings.TrimSpace(string(data)))
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != 16 || id == "00000000000000000000000000000000" {
		return ""
	}
	hash := sha256.Sum256([]byte(id))
	return hex.EncodeToString(hash[:])
}

func (s *Store) SetServerMachineIDHash(hash string) { s.serverMachineID.Store(&hash) }

type agentIdentityReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) readServerLocalAgent(ctx context.Context, db agentIdentityReader) (string, int, error) {
	var id string
	var matches int
	if hash := s.serverMachineID.Load(); hash != nil && *hash != "" {
		err := db.QueryRowContext(ctx, `SELECT id,COUNT(*) OVER() FROM visible_agents
			WHERE machine_id_hash=? AND machine_id_hash<>'' AND revoked=0 ORDER BY machine_id_seen DESC,id LIMIT 1`, *hash).Scan(&id, &matches)
		if !errors.Is(err, sql.ErrNoRows) {
			return id, matches, err
		}
	}
	err := db.QueryRowContext(ctx, `SELECT a.id FROM server_local_agent l JOIN visible_agents a ON a.id=l.agent_id
		WHERE l.singleton=1 AND a.machine_id_hash='' AND a.revoked=0 AND a.reattached_at IS NULL`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, 0, err
}

func (s *Store) ServerLocalMatch(ctx context.Context) (string, int, error) {
	return s.readServerLocalAgent(ctx, s.db)
}

func observeMachineIDTx(ctx context.Context, tx *sql.Tx, id, hash string, now int64) error {
	if hash == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE agents SET machine_id_hash=?,machine_id_seen=MAX(?,1+COALESCE(
		(SELECT MAX(machine_id_seen) FROM agents WHERE machine_id_hash=? AND machine_id_hash<>''),0)) WHERE id=?`,
		hash, now, hash, id)
	return err
}
