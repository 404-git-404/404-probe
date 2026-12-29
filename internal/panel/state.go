package panel

// What outlives a restart: the password hash (so a login still works while the
// Server on duty is gone), the logouts and the card reads browsers ask for.
// No data is kept on disk.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

const (
	credentialFile = "credential.json"
	revokedFile    = "revoked.json"
	cardsFile      = "cards.json"
	stateLimit     = 1 << 20
)

type stateFiles struct {
	dir string
	mu  sync.Mutex
}

func openState(dir string) (*stateFiles, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("open panel state directory: %w", err)
	}
	return &stateFiles{dir: dir}, nil
}

var errStateDamaged = errors.New("damaged")

// load leaves value alone when the file is not there. An unreadable file is an
// error; one whose content is broken is errStateDamaged, and value is then not
// to be used.
func (s *stateFiles) load(name string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.Open(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, stateLimit+1))
	if err != nil {
		return err
	}
	if len(data) > stateLimit || json.Unmarshal(data, value) != nil {
		return fmt.Errorf("panel state file %s is %w", name, errStateDamaged)
	}
	return nil
}

// remove throws a file away.
func (s *stateFiles) remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.Remove(filepath.Join(s.dir, name))
}

// save replaces the file in one step, readable by this user only.
func (s *stateFiles) save(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.CreateTemp(s.dir, "."+name+"-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, name))
}
