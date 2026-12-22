package storage

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var (
	lockDatabaseDirOpen = os.Open
	lockDatabaseFlock   = unix.Flock
)

// Flock on the data directory is independent of SQLite's file locks and adds
// no sidecar in single-node mode. Legacy writers can still coexist. An HA
// writer excludes other 404-probe processes that open this data directory.
func lockDatabaseWriter(path string, exclusive bool) (func() error, error) {
	if path == "" {
		return func() error { return nil }, nil
	}
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		path = canonical
	}
	dir, err := lockDatabaseDirOpen(filepath.Dir(path))
	if err != nil {
		if !exclusive {
			return func() error { return nil }, nil
		}
		return nil, err
	}
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	for {
		err = lockDatabaseFlock(int(dir.Fd()), mode|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("database directory already has an incompatible Server writer")
		}
		if !exclusive {
			return func() error { return nil }, nil
		}
		return nil, err
	}
	return dir.Close, nil
}
