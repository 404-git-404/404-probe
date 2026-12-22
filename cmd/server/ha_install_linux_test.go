//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"404-probe/internal/ha"
)

func TestRetireHADatabaseHandlesPreExistingArchiveAndCrashResume(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "fenced", "1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, "fenced", "2"), 0700); err != nil {
		t.Fatal(err)
	}
	// Put a stale WAL in fenced/2 that should be wiped when term 2 is freshly retired.
	if err := os.WriteFile(filepath.Join(workDir, "fenced", "2", "404-probe.db-wal"), []byte("stale-wal"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dataDir, "404-probe.db")
	if err := os.WriteFile(db, []byte("term2-db-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ha.WriteDatabaseTerm(db, 2); err != nil {
		t.Fatal(err)
	}

	if err := retireHADatabase(context.Background(), db, workDir, 2); err != nil {
		t.Fatalf("retireHADatabase: %v", err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source db still exists: %v", err)
	}
	if _, err := os.Stat(db + ".ha-term"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ha-term still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, "fenced", "1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("older fenced/1 was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, "fenced", "2", "404-probe.db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale WAL in fenced/2 survived fresh retire: %v", err)
	}
	archived, err := os.ReadFile(filepath.Join(workDir, "fenced", "2", "404-probe.db"))
	if err != nil || string(archived) != "term2-db-bytes" {
		t.Fatalf("archived db mismatch: %q %v", archived, err)
	}

	// Simulate crash resume: db already moved into fenced/2, only .ha-term left behind.
	// Re-running retireHADatabase(term=2) MUST preserve archived db and clean .ha-term!
	if err := ha.WriteDatabaseTerm(db, 2); err != nil {
		t.Fatal(err)
	}
	if err := retireHADatabase(context.Background(), db, workDir, 2); err != nil {
		t.Fatalf("crash-resume retireHADatabase: %v", err)
	}
	archived, err = os.ReadFile(filepath.Join(workDir, "fenced", "2", "404-probe.db"))
	if err != nil || string(archived) != "term2-db-bytes" {
		t.Fatalf("crash-resume wiped archived db: %q %v", archived, err)
	}
	if _, err := os.Stat(db + ".ha-term"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("crash-resume left .ha-term: %v", err)
	}
}
