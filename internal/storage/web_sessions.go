package storage

import (
	"context"
	"database/sql"
)

// WebSession is the durable part of a remembered browser session. The byte
// slice contains the SHA-256 digest of the cookie value.
type WebSession struct {
	ID, DeviceType, DeviceName, Origin, PasswordCheck string
	TokenHash                                         []byte
	Created, Seen, Expires, PolicyRevision            int64
}

func migrateWebSessions59(ctx context.Context, tx *sql.Tx) error {
	// Credential writes from both the Server and the reset command go through
	// these triggers. The deletion rolls back with the credential change.
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS web_sessions (
			id TEXT PRIMARY KEY, token_hash BLOB UNIQUE NOT NULL CHECK(length(token_hash)=32),
			device_type TEXT NOT NULL, device_name TEXT NOT NULL,
			created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL, expires_at INTEGER NOT NULL,
			origin TEXT NOT NULL, policy_revision INTEGER NOT NULL, password_check TEXT NOT NULL
		)`,
		`CREATE TRIGGER IF NOT EXISTS web_sessions_credential_insert
			AFTER INSERT ON web_admin_credential BEGIN DELETE FROM web_sessions; END`,
		`CREATE TRIGGER IF NOT EXISTS web_sessions_credential_update
			AFTER UPDATE ON web_admin_credential BEGIN DELETE FROM web_sessions; END`,
		`CREATE TRIGGER IF NOT EXISTS web_sessions_policy_update
			AFTER UPDATE OF revision ON web_domain_policy
			WHEN OLD.revision <> NEW.revision BEGIN DELETE FROM web_sessions; END`,
		`INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(59,unixepoch()*1000)`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) WebSessions(ctx context.Context) ([]WebSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, token_hash, device_type, device_name,
		created_at, last_seen, expires_at, origin, policy_revision, password_check FROM web_sessions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []WebSession
	for rows.Next() {
		var session WebSession
		if err := rows.Scan(&session.ID, &session.TokenHash, &session.DeviceType, &session.DeviceName,
			&session.Created, &session.Seen, &session.Expires, &session.Origin, &session.PolicyRevision, &session.PasswordCheck); err != nil {
			return nil, err
		}
		result = append(result, session)
	}
	return result, rows.Err()
}

// SaveWebSession inserts a remembered session and removes evicted sessions
// atomically so the memory and database limits stay in step.
func (s *Store) SaveWebSession(ctx context.Context, session WebSession, credentialRevision int64, evicted []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	policy, err := getWebDomainPolicy(ctx, tx)
	if err != nil {
		return err
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM web_admin_credential WHERE id=1),0)`).Scan(&revision); err != nil {
		return err
	}
	if session.PolicyRevision != policy.Revision || credentialRevision != revision {
		return ErrWebCredentialConflict
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at<=? OR policy_revision<>? OR password_check<>?`,
		session.Created, session.PolicyRevision, session.PasswordCheck); err != nil {
		return err
	}
	for _, id := range evicted {
		if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE id=?`, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO web_sessions(id, token_hash, device_type, device_name,
		created_at, last_seen, expires_at, origin, policy_revision, password_check) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		session.ID, session.TokenHash, session.DeviceType, session.DeviceName, session.Created,
		session.Seen, session.Expires, session.Origin, session.PolicyRevision, session.PasswordCheck); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteWebSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM web_sessions WHERE id=?`, id)
	return err
}

func (s *Store) ClearWebSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM web_sessions`)
	return err
}

func (s *Store) TouchWebSession(ctx context.Context, id string, seen int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE web_sessions SET last_seen=? WHERE id=? AND last_seen<?`, seen, id, seen)
	return err
}
