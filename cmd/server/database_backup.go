package main

import (
	"404-probe/internal/storage"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/ha"
	"filippo.io/age"
)

const (
	installedDatabase = "/var/lib/404-probe/404-probe.db"
	installedConfig   = "/etc/404-probe"
)

type restoreFile struct {
	name, target             string
	mode                     os.FileMode
	uid, gid                 int
	replacement              bool
	existed                  bool
	previousMode             os.FileMode
	previousUID, previousGID int
}

type restoreInstallHooks struct {
	confirm func([]restoreFile) error
	result  func(code, previous string) error
}

func confirmInstalledRestore(input *bufio.Reader, output io.Writer, paths []restoreFile) error {
	if _, err := fmt.Fprintln(output, "The Server will stop. Its current database, SQLite sidecars and configuration will be saved before replacement."); err != nil {
		return err
	}
	for _, entry := range paths {
		if entry.replacement {
			fmt.Fprintln(output, "  Replace", entry.target)
		} else {
			fmt.Fprintln(output, "  Clear if present", entry.target)
		}
	}
	if _, err := fmt.Fprint(output, "Scheduled backups will be paused after restore. Type RESTORE to continue: "); err != nil {
		return err
	}
	answer, err := input.ReadString('\n')
	if (err != nil && !errors.Is(err, io.EOF)) || strings.TrimSpace(answer) != "RESTORE" {
		return errors.New("restore cancelled before stopping the Server")
	}
	return nil
}

func restoreBackupCommand(args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("database restore-backup", flag.ContinueOnError)
	keyPath := flags.String("key", "", "age X25519 private key file")
	local := flags.String("file", "", "local .tar.zst.age backup")
	remote := flags.String("from-r2", "", "full R2 object name, including prefix")
	r2Path := flags.String("r2-config", "", "private R2 credentials JSON file for --from-r2")
	database := flags.String("db", "", "database to read saved R2 credentials from when only extracting")
	extract := flags.String("extract-to", "", "extract and verify into a new directory without replacing the installed Server")
	limit := flags.Duration("timeout", time.Hour, "time limit for download, extraction and verification")
	installedInit := flags.String("installed-init", "", "installed service manager (set by 404-probe-install)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *keyPath == "" || (*local == "") == (*remote == "") || *limit <= 0 ||
		(*remote == "" && (*r2Path != "" || *database != "")) || (*r2Path != "" && *database != "") ||
		(*installedInit != "" && *database != "") {
		return errors.New("usage: database restore-backup --key PATH (--file PATH | --from-r2 NAME [--r2-config PATH]) [--extract-to NEW_DIRECTORY]")
	}
	if *extract == "" && *installedInit == "" {
		return errors.New("use 404-probe-install for a service restore, or supply --extract-to")
	}
	if *extract == "" {
		if _, err := os.Lstat(ha.ConfigPath); !errors.Is(err, os.ErrNotExist) {
			return errors.New("主备模式下不能恢复备份。先运行 404-probe-install ha leave 变回单机，恢复后再重新开通主备")
		}
	}
	identityFile, err := readRestoreInput(*keyPath, 4096, true)
	if err != nil {
		return fmt.Errorf("read age private key: %w", err)
	}
	keys, err := age.ParseIdentities(strings.NewReader(string(identityFile)))
	if err != nil || len(keys) != 1 {
		return errors.New("expected a file containing one age X25519 private key")
	}
	identity, ok := keys[0].(*age.X25519Identity)
	if !ok {
		return errors.New("expected an age X25519 private key")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	verifyCtx, cancel := context.WithTimeout(ctx, *limit)
	defer cancel()
	var source io.ReadCloser
	if *local != "" {
		source, err = os.Open(*local)
	} else {
		var config backup.R2Config
		if *r2Path != "" {
			config, err = readRestoreR2(*r2Path)
		} else {
			if *database == "" {
				*database = installedDatabase
			}
			config, err = backup.StoredR2(verifyCtx, *database)
		}
		if err == nil {
			source, err = backup.Download(verifyCtx, config, *remote)
		}
	}
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	defer source.Close()
	dir := *extract
	if dir == "" {
		parent, err := restoreWorkDirectory()
		if err != nil {
			return err
		}
		defer os.RemoveAll(parent)
		dir = filepath.Join(parent, "verified")
	}
	verification, err := backup.Extract(verifyCtx, source, identity, dir)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(output, "Verified backup: schema %d, SQLite integrity %s.\n", verification.SchemaVersion, verification.Integrity); err != nil {
		return err
	}
	if *extract != "" {
		_, err := fmt.Fprintf(output, "Extracted to %s.\n", dir)
		return err
	}
	hooks := restoreInstallHooks{confirm: func(paths []restoreFile) error {
		return confirmInstalledRestore(bufio.NewReader(input), output, paths)
	}}
	return restoreInstalledBackup(ctx, dir, *installedInit, verification.SchemaVersion, hooks, output)
}

func readRestoreR2(path string) (backup.R2Config, error) {
	var config backup.R2Config
	data, err := readRestoreInput(path, 8<<10, true)
	if err != nil {
		return config, fmt.Errorf("read R2 credential file: %w", err)
	}
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&config) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return config, errors.New("invalid R2 credential JSON")
	}
	return config, nil
}

func readRestoreInput(path string, maxSize int64, private bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, errors.New("expected a small regular file")
	}
	if private && !privateRestoreFile(info) {
		return nil, errors.New("key and credential files must be private (chmod 600)")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("input file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if int64(len(data)) > maxSize {
		return nil, errors.New("input file is too large")
	}
	return data, err
}

func backupNowCommand(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("database backup-now", flag.ContinueOnError)
	database := flags.String("db", installedDatabase, "existing SQLite database path")
	config := flags.String("config", installedConfig, "installed Server configuration directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: database backup-now [--db PATH] [--config DIRECTORY]")
	}
	info, err := os.Lstat(*database)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("an installed Server database is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	if _, err := backup.StoredR2(ctx, *database); err != nil {
		return errors.New("R2 backup is not configured. In the panel, open Settings > Offsite Backup, save the R2 connection settings and save an age key")
	}
	store, err := storage.Open(ctx, *database)
	if err != nil {
		return err
	}
	defer store.Close()
	paths := map[string]string{
		backup.EnvironmentName:  filepath.Join(*config, backup.EnvironmentName),
		backup.ControlTokenName: filepath.Join(*config, backup.ControlTokenName),
		backup.PasswordHashName: filepath.Join(*config, backup.PasswordHashName),
	}
	update := filepath.Join(store.StateDirectory(), backup.UpdateCheckName)
	if _, err := os.Lstat(update); err == nil {
		paths[backup.UpdateCheckName] = update
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	manager, err := backup.NewManager(ctx, store, paths, slog.Default())
	if err != nil {
		return err
	}
	object, size, err := manager.UploadNow(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Uploaded %s (%d bytes).\n", object, size)
	return err
}
