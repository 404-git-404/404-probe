package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func TestLockDatabaseWriterErrorHandling(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")

	t.Run("non-HA ignores unsupported flock", func(t *testing.T) {
		origFlock := lockDatabaseFlock
		lockDatabaseFlock = func(int, int) error { return unix.EOPNOTSUPP }
		t.Cleanup(func() { lockDatabaseFlock = origFlock })

		store, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("non-HA Open failed when flock is unsupported: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("non-HA ignores directory open error", func(t *testing.T) {
		origOpen := lockDatabaseDirOpen
		lockDatabaseDirOpen = func(string) (*os.File, error) { return nil, os.ErrPermission }
		t.Cleanup(func() { lockDatabaseDirOpen = origOpen })

		release, err := lockDatabaseWriter(path, false)
		if err != nil {
			t.Fatalf("non-HA lockDatabaseWriter failed when dir open failed: %v", err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("non-HA still rejects HA exclusive lock", func(t *testing.T) {
		origFlock := lockDatabaseFlock
		lockDatabaseFlock = func(int, int) error { return unix.EWOULDBLOCK }
		t.Cleanup(func() { lockDatabaseFlock = origFlock })

		store, err := Open(ctx, path)
		if err == nil {
			store.Close()
			t.Fatal("non-HA Open succeeded despite EWOULDBLOCK")
		}
		if !strings.Contains(err.Error(), "incompatible Server writer") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("HA rejects unsupported flock", func(t *testing.T) {
		origFlock := lockDatabaseFlock
		lockDatabaseFlock = func(int, int) error { return unix.EOPNOTSUPP }
		t.Cleanup(func() { lockDatabaseFlock = origFlock })

		store, err := OpenHA(ctx, path)
		if err == nil {
			store.Close()
			t.Fatal("OpenHA succeeded when flock is unsupported")
		}
		if !errors.Is(err, unix.EOPNOTSUPP) {
			t.Fatalf("expected EOPNOTSUPP, got %v", err)
		}
	})

	t.Run("HA rejects directory open error", func(t *testing.T) {
		origOpen := lockDatabaseDirOpen
		lockDatabaseDirOpen = func(string) (*os.File, error) { return nil, os.ErrPermission }
		t.Cleanup(func() { lockDatabaseDirOpen = origOpen })

		store, err := OpenHA(ctx, path)
		if err == nil {
			store.Close()
			t.Fatal("OpenHA succeeded when dir open failed")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("expected permission error, got %v", err)
		}
	})
}
