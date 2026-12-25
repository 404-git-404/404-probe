package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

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
				if name == backup.UpdateCheckName {
					if err := removeRestoreFile(filepath.Join(filepath.Dir(database), name)); err != nil {
						return err
					}
				}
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
		return retireHADatabase(ctx, database, work, term)
	}
	return uid, install, retire, nil
}

func retireHADatabase(ctx context.Context, database, work string, term uint64) error {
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
	// Remove older fenced archives first so they do not starve the 3 GiB check
	// for the current term.
	entries, err := os.ReadDir(fenced)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if generation, err := strconv.ParseUint(entry.Name(), 10, 64); err == nil && entry.IsDir() && generation != term {
			if err := os.RemoveAll(filepath.Join(fenced, entry.Name())); err != nil {
				return err
			}
		}
	}
	archive := filepath.Join(fenced, strconv.FormatUint(term, 10))
	sources := []string{database, database + "-wal", database + "-shm"}
	var totalBytes int64
	dbPresent := false
	for i, src := range sources {
		info, statErr := os.Stat(src)
		if statErr == nil {
			totalBytes += info.Size()
			if i == 0 {
				dbPresent = true
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}
	sameFS := sameFilesystem(filepath.Dir(database), fenced)
	needed := int64(0)
	if !sameFS {
		needed = totalBytes
	}
	keep := storage.CheckHAWorkingSpace(fenced, 3<<30, needed) == nil
	if keep {
		if dbPresent {
			// Freshly retiring this term: clear any stale directory/files at the target
			// so an orphaned -wal/-shm cannot pair with the retired database.
			if err := os.RemoveAll(archive); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(archive, 0700); err != nil {
			return err
		}
	}
	for _, src := range sources {
		if !keep {
			if err := removeRestoreFile(src); err != nil {
				return err
			}
			continue
		}
		dst := filepath.Join(archive, filepath.Base(src))
		err := os.Rename(src, dst)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if errors.Is(err, syscall.EXDEV) {
			if storage.CheckHAWorkingSpace(fenced, 3<<30, totalBytes) != nil {
				keep = false
				_ = os.RemoveAll(archive)
				if rmErr := removeRestoreFile(src); rmErr != nil {
					return rmErr
				}
				continue
			}
			if copyErr := installRestoreFile(ctx, src, dst, 0600, os.Geteuid(), os.Getegid()); copyErr != nil {
				return copyErr
			}
			if rmErr := removeRestoreFile(src); rmErr != nil {
				return rmErr
			}
			continue
		}
		return err
	}
	if keep {
		if err := syncRestoreDir(archive); err != nil {
			return err
		}
	} else {
		if err := os.RemoveAll(archive); err != nil {
			return err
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

func sameFilesystem(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return false
	}
	sa, okA := ia.Sys().(*syscall.Stat_t)
	sb, okB := ib.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Dev == sb.Dev
}
