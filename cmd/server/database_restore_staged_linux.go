package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
	"golang.org/x/sys/unix"
)

func restoreStagedCommand(args []string) (err error) {
	if len(args) != 0 || os.Geteuid() != 0 {
		return errors.New("database restore-staged requires root and takes no arguments")
	}
	uid, gid, err := restoreServiceUser()
	if err != nil {
		return err
	}
	state, err := openOwnedRestoreDir(unix.AT_FDCWD, backup.RestoreStateDir, uid)
	if err != nil {
		return err
	}
	defer state.Close()
	stage, err := openOwnedRestoreDir(int(state.Fd()), backup.RestoreStaging, uid)
	if err != nil {
		return err
	}
	defer stage.Close()
	unlock, err := backup.LockRestoreHandoffDir(stage)
	if err != nil {
		return err
	}
	request, writtenAt, err := readStagedRestoreRequest(stage, uid)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		err = errors.Join(err, unix.Unlinkat(int(stage.Fd()), backup.RestoreRequestFile, 0))
	}
	unlock()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	// An older helper must never publish into or unlink a replacement handoff.
	updateCurrent := func(update func() error) error {
		unlock, err := backup.LockRestoreHandoffDir(stage)
		if err != nil {
			return err
		}
		defer unlock()
		current, _, err := readStagedRestoreRequest(stage, uid)
		if err != nil || current.ID != request.ID {
			return os.ErrNotExist
		}
		return update()
	}
	defer func() {
		unlinkErr := updateCurrent(func() error {
			return unix.Unlinkat(int(stage.Fd()), backup.RestoreRequestFile, 0)
		})
		if !errors.Is(unlinkErr, os.ErrNotExist) {
			err = errors.Join(err, unlinkErr)
		}
	}()

	publish := func(code, previous string) error {
		return updateCurrent(func() error {
			result := backup.RestoreResult(request.RestoreRequest, code, previous, time.Now())
			return backup.WriteRestoreJSON(backup.RestoreStateDir, backup.RestoreResultFile, result, uid, gid)
		})
	}
	defer func() {
		if err == nil {
			return // The success record was written before starting Server.
		}
		var rollbackErr *restoreRollbackError
		if errors.As(err, &rollbackErr) {
			err = errors.Join(err, publish("rollback_failed", rollbackErr.previous))
		} else {
			err = errors.Join(err, publish("helper_failed", ""))
		}
	}()

	parent, err := restoreWorkDirectory()
	if err != nil {
		return err
	}
	defer os.RemoveAll(parent)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithDeadline(ctx, writtenAt.Add(backup.RestoreHelperTimeout))
	defer cancel()
	if err := sealStagedRestore(ctx, stage, request.ID, parent, uid); err != nil {
		return err
	}
	verification, err := storage.VerifyReadOnly(ctx, filepath.Join(parent, backup.DatabaseName))
	if err != nil {
		return errors.New("staged restore database failed schema or integrity verification")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return restoreInstalledBackup(ctx, parent, "systemd", verification.SchemaVersion, restoreInstallHooks{result: publish}, os.Stdout)
}

func openOwnedRestoreDir(parent int, name string, uid int) (*os.File, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open staged restore directory: %w", err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || int(stat.Uid) != uid || stat.Mode&07777 != 0700 {
		unix.Close(fd)
		return nil, errors.New("staged restore directory has an unsafe owner or mode")
	}
	return os.NewFile(uintptr(fd), name), nil
}

func openStagedRestoreFile(dir *os.File, name string, uid int, limit int64) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, stat, err
	}
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode != unix.S_IFREG|0600 ||
		int(stat.Uid) != uid || stat.Nlink != 1 || stat.Size <= 0 || stat.Size > limit {
		unix.Close(fd)
		return nil, stat, errors.New("staged restore file has an unsafe type, owner, mode or size")
	}
	return os.NewFile(uintptr(fd), name), stat, nil
}

func readStagedRestoreRequest(stage *os.File, uid int) (backup.RestoreHandoff, time.Time, error) {
	var request backup.RestoreHandoff
	const limit = 4096
	file, stat, err := openStagedRestoreFile(stage, backup.RestoreRequestFile, uid, limit)
	if err != nil {
		return request, time.Time{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &request) != nil || request.Version != 1 || !request.Valid() {
		return request, time.Time{}, errors.New("invalid staged restore request")
	}
	return request, time.Unix(stat.Mtim.Unix()), nil
}

func sealStagedRestore(ctx context.Context, stage *os.File, id, dest string, uid int) error {
	dir, err := openOwnedRestoreDir(int(stage.Fd()), id, uid)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.Readdirnames(6)
	if err != nil || len(entries) < 4 || len(entries) > 5 {
		return errors.New("staged restore has an invalid file set")
	}
	required := make(map[string]bool)
	for _, name := range backup.RequiredStagedFiles() {
		required[name] = true
	}
	for _, name := range entries {
		limit := backup.StagedFileLimit(name)
		if limit == 0 {
			return errors.New("unexpected staged restore file")
		}
		if err := sealStagedFile(ctx, dir, name, dest, uid, limit); err != nil {
			return err
		}
		delete(required, name)
	}
	if len(required) != 0 {
		return errors.New("staged restore is missing required files")
	}
	return nil
}

func sealStagedFile(ctx context.Context, dir *os.File, name, dest string, uid int, limit int64) error {
	file, before, err := openStagedRestoreFile(dir, name, uid, limit)
	if err != nil {
		return fmt.Errorf("open staged %s: %w", name, err)
	}
	defer file.Close()
	if err := storage.CheckBackupSpace(dest, before.Size); err != nil {
		return err
	}
	out, err := os.OpenFile(filepath.Join(dest, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(restoreReader{ctx, file}, before.Size+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	var after unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &after); err != nil || n != before.Size ||
		before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim {
		return errors.New("staged restore file changed during verification")
	}
	return nil
}
