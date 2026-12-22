package ha

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readLimited(in io.Reader, maximum int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(in, maximum+1))
	if int64(len(data)) > maximum {
		return nil, errors.New("HA input exceeds the size limit")
	}
	return data, err
}

func readLimitedFile(path string, maximum int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readLimited(f, maximum)
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return replaceFile(path, data)
}

func replaceFile(path string, data []byte) error {
	return replaceFileMode(path, data, 0600)
}

func replaceFileMode(path string, data []byte, mode os.FileMode) error {
	return replaceFileOwned(path, data, mode, 0)
}

// replaceFileOwned gives the new file to uid before publishing it.
func replaceFileOwned(path string, data []byte, mode os.FileMode, uid int) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	var ownerErr error
	if uid > 0 && uid != os.Geteuid() {
		ownerErr = f.Chown(uid, -1)
	}
	if err := errors.Join(writeErr, ownerErr, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func removeDurably(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}

type contextReader struct {
	context.Context
	io.Reader
}

func (r contextReader) Read(buf []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

type spaceWriter struct {
	check     func(int64) error
	out       io.Writer
	remaining int
	err       error
}

func (w *spaceWriter) Write(data []byte) (int, error) {
	if w.remaining < len(data) {
		const interval = 4 << 20
		if err := w.check(int64(max(interval, len(data)))); err != nil {
			w.err = err
			return 0, err
		}
		w.remaining = max(interval, len(data))
	}
	n, err := w.out.Write(data)
	w.err = err
	w.remaining -= n
	return n, err
}

type fileStamp struct {
	Size     int64     `json:"size"`
	Modified int64     `json:"modified_ns"`
	Identity [3]uint64 `json:"identity"`
}

func databaseStamp(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	if !info.Mode().IsRegular() {
		return fileStamp{}, fmt.Errorf("HA database is not a regular file")
	}
	return fileStamp{info.Size(), info.ModTime().UnixNano(), fileIdentity(info)}, nil
}
