package benchmark

import (
	"errors"
	"io/fs"
	"os"
	"strings"
)

const diskTemporaryPrefix = ".benchmark-"
const StateTemporaryPrefix = ".benchmark-state-"

// CleanupTemporaryFiles removes regular scratch files left by an interrupted
// benchmark. State files are only cleaned on Agent startup.
func CleanupTemporaryFiles(dir string, includeState bool) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	var cleanupErr error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, diskTemporaryPrefix) || (!includeState && strings.HasPrefix(name, StateTemporaryPrefix)) || !entry.Type().IsRegular() {
			continue
		}
		info, err := root.Lstat(name)
		if err == nil && info.Mode().IsRegular() && ownsBenchmarkTemporaryFile(info) {
			err = root.Remove(name)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return cleanupErr
}
