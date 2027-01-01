package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestWebSessionsMigration58To59AndRepeat(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.db.Exec(`DROP TRIGGER web_sessions_credential_insert;
		DROP TRIGGER web_sessions_credential_update; DROP TRIGGER web_sessions_policy_update;
		DROP TABLE web_sessions; DELETE FROM schema_migrations WHERE version=59`); err != nil {
		t.Fatal(err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != 58 {
		t.Fatalf("fixture schema %d, error %v", version, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 2; i++ {
		if err := migrateWebSessions59(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=59`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("found %d migrations for schema 59, error %v", count, err)
	}
	row := WebSession{ID: "test", TokenHash: make([]byte, 32), Origin: "https://probe.test",
		Created: 1, Seen: 1, Expires: 100, PasswordCheck: "synthetic-check"}
	if err := store.SaveWebSession(ctx, row, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`CREATE TRIGGER test_fail_clear BEFORE DELETE ON web_sessions BEGIN SELECT RAISE(ABORT,'test delete'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceWebCredential(ctx, 0, "test-hash", "test-file-digest", time.Now()); err == nil {
		t.Fatal("credential write succeeded even though session deletion failed")
	}
	if credential, err := store.WebCredential(ctx); err != nil || credential.Revision != 0 {
		t.Fatalf("credential update was not rolled back, error %v", err)
	}
	if rows, err := store.WebSessions(ctx); err != nil || len(rows) != 1 {
		t.Fatalf("session was not preserved, error %v", err)
	}
}
