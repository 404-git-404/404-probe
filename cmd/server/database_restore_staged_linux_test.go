package main

import (
	"os"
	"path/filepath"
	"testing"

	"404-probe/internal/backup"
	"golang.org/x/sys/unix"
)

func TestRestoreStagedRejectsUnsafeDirectoryAndFileSet(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	uid := os.Getuid()
	parent, err := openOwnedRestoreDir(unix.AT_FDCWD, base, uid)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	source := filepath.Join(base, "verified")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if dir, err := openOwnedRestoreDir(int(parent.Fd()), "verified", uid+1); err == nil {
		dir.Close()
		t.Fatal("accepted other owner's staging directory")
	}
	if err := os.Symlink(source, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if dir, err := openOwnedRestoreDir(int(parent.Fd()), "link", uid); err == nil {
		dir.Close()
		t.Fatal("accepted symlinked staging directory")
	}
	for _, name := range backup.RequiredStagedFiles() {
		if err := os.WriteFile(filepath.Join(source, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := sealStagedRestore(t.Context(), parent, "verified", t.TempDir(), uid); err != nil {
		t.Fatalf("private staged files rejected: %v", err)
	}
	if err := os.Link(filepath.Join(source, backup.DatabaseName), filepath.Join(base, "extra-link")); err != nil {
		t.Fatal(err)
	}
	if err := sealStagedRestore(t.Context(), parent, "verified", t.TempDir(), uid); err == nil {
		t.Fatal("accepted a hard-linked staged database")
	}
	if err := os.Remove(filepath.Join(base, "extra-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, backup.DatabaseName+"-wal"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sealStagedRestore(t.Context(), parent, "verified", t.TempDir(), uid); err == nil {
		t.Fatal("accepted an unexpected SQLite sidecar")
	}
	if err := os.Remove(filepath.Join(source, backup.DatabaseName+"-wal")); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(source, backup.UpdateCheckName)
	f, err := os.OpenFile(oversized, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(backup.StagedFileLimit(backup.UpdateCheckName) + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if err := sealStagedRestore(t.Context(), parent, "verified", t.TempDir(), uid); err == nil {
		t.Fatal("accepted an oversized staged configuration file")
	}
}
