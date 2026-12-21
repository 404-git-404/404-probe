package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestSingleNodeWALMatches185(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	want := path + "?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_pragma=wal_autocheckpoint%281000%29&_pragma=journal_size_limit%2867108864%29"
	if got := sqliteOpenDSN(path); got != want {
		t.Fatalf("default write DSN changed: %s", got)
	}
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	checkWALPragma(t, ctx, store, 1000)
	health, err := store.CheckpointWAL(ctx)
	if err != nil || health.CheckpointBusy != 0 || health.LogFrames == 0 || health.LogFrames != health.CheckpointedFrames || health.WALBytes == 0 {
		t.Fatalf("default checkpoint stopped behaving as PASSIVE: %+v %v", health, err)
	}
}

func TestHAExclusiveWriterAndDisabledAutocheckpoint(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	regular, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if ha, err := OpenHA(ctx, path); err == nil {
		ha.Close()
		regular.Close()
		t.Fatal("HA opened while a regular writer was present")
	}
	if err := regular.Close(); err != nil {
		t.Fatal(err)
	}
	ha, err := OpenHA(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ha.Close()
	if regular, err := Open(ctx, path); err == nil {
		regular.Close()
		t.Fatal("ordinary writer opened in the active HA data directory")
	} else if !strings.Contains(err.Error(), "incompatible Server writer") {
		t.Fatal(err)
	}
	checkWALPragma(t, ctx, ha, 0)
	// Force replacement of the driver's physical connection.
	ha.db.SetMaxIdleConns(0)
	checkWALPragma(t, ctx, ha, 0)
}

func checkWALPragma(t *testing.T, ctx context.Context, store *Store, want int) {
	t.Helper()
	err := store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		var autocheckpoint int
		if err := conn.QueryRowContext(ctx, "PRAGMA wal_autocheckpoint").Scan(&autocheckpoint); err != nil {
			return err
		}
		if autocheckpoint != want {
			t.Fatalf("wal_autocheckpoint = %d, want %d", autocheckpoint, want)
		}
		_, err := conn.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS ha_wal_test (data BLOB); INSERT INTO ha_wal_test VALUES(randomblob(4096))")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
