package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"404-probe/internal/backup"
	"404-probe/internal/ha"
	"404-probe/internal/storage"
)

func haInstaller(database, configDir, work string) (int, func(context.Context, string, string, uint64) error, func(context.Context, uint64) error, error) {
	uid, gid, err := restoreServiceUser()
	if err != nil {
		return 0, nil, nil, err
	}
	install := func(ctx context.Context, replica, config string, _ uint64) error {
		if err := os.MkdirAll(filepath.Dir(database), 0700); err != nil {
			return err
		}
		unlock, err := storage.LockHADataDirectory(database)
		if err != nil {
			return err
		}
		defer unlock()
		bundle, err := ha.ReadReplicaConfig(config)
		if err != nil {
			return err
		}
		if err := installRestoreFile(ctx, replica, database, 0600, uid, gid); err != nil {
			return err
		}
		for _, name := range backup.ConfigFileNames() {
			data, ok := bundle[name]
			if !ok {
				continue
			}
			dir, owner, mode := configDir, uid, os.FileMode(0400)
			if name == backup.UpdateCheckName {
				dir, mode = filepath.Dir(database), 0600
			}
			tmp, err := os.CreateTemp(work, ".config-*")
			if err != nil {
				return err
			}
			path := tmp.Name()
			_, writeErr := tmp.Write(data)
			err = errors.Join(writeErr, tmp.Close())
			if err == nil {
				err = installRestoreFile(ctx, path, filepath.Join(dir, name), mode, owner, gid)
			}
			_ = os.Remove(path)
			if err != nil {
				return err
			}
		}
		for _, sidecar := range []string{database + "-wal", database + "-shm"} {
			if err := removeRestoreFile(sidecar); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(filepath.Join(filepath.Dir(database), "ha-pending")); err != nil {
			return err
		}
		return syncRestoreDir(filepath.Dir(database))
	}
	retire := func(ctx context.Context, term uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		unlock, err := storage.LockHADataDirectory(database)
		if err != nil {
			return err
		}
		defer unlock()
		fenced := filepath.Join(work, "fenced")
		if err := os.MkdirAll(fenced, 0700); err != nil {
			return err
		}
		archive := filepath.Join(fenced, strconv.FormatUint(term, 10))
		keep := storage.CheckHAWorkingSpace(fenced, 3<<30, 0) == nil
		if keep {
			if err := os.MkdirAll(archive, 0700); err != nil {
				return err
			}
		}
		for _, src := range []string{database, database + "-wal", database + "-shm"} {
			if keep {
				err = os.Rename(src, filepath.Join(archive, filepath.Base(src)))
			} else {
				err = os.Remove(src)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if keep {
			if err := syncRestoreDir(archive); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(fenced)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if generation, err := strconv.ParseUint(entry.Name(), 10, 64); err == nil && entry.IsDir() && (!keep || generation != term) {
				if err := os.RemoveAll(filepath.Join(fenced, entry.Name())); err != nil {
					return err
				}
			}
		}
		if err := syncRestoreDir(fenced); err != nil {
			return err
		}
		if err := removeRestoreFile(database + ".ha-term"); err != nil {
			return err
		}
		return syncRestoreDir(filepath.Dir(database))
	}
	return uid, install, retire, nil
}
