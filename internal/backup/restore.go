package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"404-probe/internal/storage"
	"filippo.io/age"
)

const (
	RestoreStateDir         = "/var/lib/404-probe"
	RestoreStaging          = "restore-staging"
	RestoreRequestFile      = "request.json"
	RestoreResultFile       = "restore-result.json"
	UpgradePending          = "/var/lib/404-probe-upgrade/pending"
	RestoreRecovery         = "/var/lib/404-probe-backup-recovery"
	restoreRetention        = 10 * time.Minute
	RestoreHelperTimeout    = 30 * time.Minute
	restoreOutcomeRetention = 30 * time.Minute
	restoreOutcomeFile      = "restore-outcome.json"
)

var (
	ErrR2NotConfigured    = errors.New("save the R2 connection settings first")
	ErrRestoreRunning     = errors.New("a backup or restore operation is already running")
	ErrRestoreUnsupported = errors.New("panel restore requires the installed systemd helper; use database restore-backup")
	ErrInvalidPrivateKey  = errors.New("enter one age X25519 private key")
	ErrRestoreObject      = errors.New("backup object not found")
	ErrUpgradePending     = errors.New("resolve the pending Server upgrade before restoring")
	ErrRestoreLowSpace    = errors.New("restore staging needs free space of at least three times the backup size")
	ErrRestoreStaging     = errors.New("could not prepare restore staging")
)

// RestoreRequest is the versioned handoff. The only source path the helper
// derives from it is the validated ID within the fixed staging directory.
type RestoreRequest struct {
	ID         string `json:"restore_id"`
	Object     string `json:"object"`
	StartedAt  int64  `json:"started_at"`
	TotalBytes int64  `json:"total_bytes"`
}

func (r RestoreRequest) Valid() bool {
	id, err := hex.DecodeString(r.ID)
	return err == nil && len(id) == 16 && strings.ToLower(r.ID) == r.ID &&
		r.StartedAt > 0 && r.TotalBytes > 0 && r.TotalBytes <= maxObjectBytes &&
		len(r.Object) <= 1024 && !strings.ContainsAny(r.Object, "\\\x00\r\n\t") &&
		!hasDotSegment(r.Object) && objectPattern.MatchString(filepath.Base(r.Object))
}

type RestoreHandoff struct {
	Version int `json:"version"`
	RestoreRequest
}

type RestoreStatus struct {
	State string `json:"state"`
	RestoreRequest
	UpdatedAt  int64   `json:"updated_at"`
	Downloaded int64   `json:"downloaded_bytes"`
	ErrorCode  *string `json:"error_code"`
	Message    *string `json:"message"`
}

func RestoreResult(request RestoreRequest, code, previous string, now time.Time) RestoreStatus {
	s := RestoreStatus{State: "succeeded", RestoreRequest: request, UpdatedAt: now.UnixMilli(), Downloaded: request.TotalBytes}
	if code != "" {
		s.fail(code, previous)
	}
	return s
}

func (s *RestoreStatus) fail(code, previous string) {
	message := map[string]string{
		"decrypt_failed":  "the age private key cannot decrypt this backup",
		"verify_failed":   "the backup failed verification",
		"schema_too_new":  "the backup requires a newer Server",
		"download_failed": "the backup download failed",
		"timeout":         "the download and verification exceeded the time limit",
		"helper_failed":   "the restore helper could not apply the backup",
		"helper_timeout":  "the restore helper did not report a result in time",
		"rollback_failed": "the restore and rollback failed; original Server files are in " + previous,
	}[code]
	s.State, s.ErrorCode, s.Message = "failed", &code, &message
}

type restoreOutcome struct {
	State   string `json:"state"`
	EndedAt int64  `json:"ended_at"`
}

type restoreControl struct {
	dir        string
	supported  func(context.Context) bool
	pending    func() bool
	space      func(string, int64) error
	limit      time.Duration
	status     RestoreStatus
	outcome    restoreOutcome
	preparing  bool
	handoff    bool
	handoffAt  time.Time
	restarting bool
	rolledBack bool
	readAt     time.Time
	workers    sync.WaitGroup
}

// EnableInstalledRestore is wired only for the installer's database path.
func (m *Manager) EnableInstalledRestore() {
	m.enableRestore(RestoreStateDir, installedRestoreSupported, func() bool {
		_, err := os.Lstat(UpgradePending)
		return !errors.Is(err, os.ErrNotExist)
	}, restoreSpace)
}

func (m *Manager) enableRestore(dir string, supported func(context.Context) bool, pending func() bool, space func(string, int64) error) {
	m.restore.dir, m.restore.supported, m.restore.pending, m.restore.space = dir, supported, pending, space
	m.restore.limit = time.Hour
	_ = readRestoreJSON(filepath.Join(dir, restoreOutcomeFile), &m.restore.outcome, 256)
	m.refreshRestore()
	m.restore.restarting = m.restore.handoff
	if !m.restore.handoff {
		m.removeAbandonedRestoreWork()
	}
}

func (m *Manager) removeAbandonedRestoreWork() {
	dir := filepath.Join(m.restore.dir, RestoreStaging)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	keepSessions := "sessions-" + m.restore.status.ID + ".json"
	for _, entry := range entries {
		name := entry.Name()
		id := strings.TrimSuffix(strings.TrimPrefix(name, "sessions-"), ".json")
		decoded, err := hex.DecodeString(id)
		if len(decoded) == 16 && err == nil && name != keepSessions || strings.HasPrefix(name, ".download-") {
			_ = root.RemoveAll(name)
		}
	}
}

func (m *Manager) restoreBusy() bool {
	m.refreshRestore()
	r := &m.restore
	return r.preparing || r.handoff || r.status.State == "downloading" || r.status.State == "verifying"
}

func (m *Manager) Restore(ctx, parent context.Context, object string, identity *age.X25519Identity) (string, error) {
	m.mu.Lock()
	r := &m.restore
	switch {
	case m.restoreBusy() || m.running || m.testing:
		m.mu.Unlock()
		return "", ErrRestoreRunning
	case r.dir == "":
		m.mu.Unlock()
		return "", ErrRestoreUnsupported
	}
	config := m.state.R2Config
	r.preparing = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		r.preparing = false
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if !r.supported(ctx) {
		return "", ErrRestoreUnsupported
	}
	if r.pending() {
		return "", ErrUpgradePending
	}
	if !config.configured() {
		return "", ErrR2NotConfigured
	}
	client, err := newR2(config)
	if err != nil {
		return "", err
	}
	size, digest, err := client.restoreObject(ctx, object)
	if err != nil {
		return "", err
	}
	stage := filepath.Join(r.dir, RestoreStaging)
	if err := os.Mkdir(stage, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", ErrRestoreStaging
	}
	info, err := os.Lstat(stage)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", ErrRestoreStaging
	}
	if r.space(stage, 3*size) != nil {
		return "", ErrRestoreLowSpace
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if parent.Err() != nil {
		return "", ErrRestoreStaging
	}
	if err := os.Remove(filepath.Join(r.dir, RestoreResultFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", ErrRestoreStaging
	}
	if r.status.ID != "" {
		_ = os.Remove(filepath.Join(stage, "sessions-"+r.status.ID+".json"))
	}
	now := m.clock().UnixMilli()
	request := RestoreRequest{ID: hex.EncodeToString(randBytes()), Object: object, StartedAt: now, TotalBytes: size}
	r.status = RestoreStatus{State: "downloading", RestoreRequest: request, UpdatedAt: now}
	r.readAt, r.restarting, r.rolledBack = time.Time{}, false, false
	r.workers.Go(func() { m.stageRestore(parent, config, request, digest, identity) })
	return request.ID, nil
}

func (m *Manager) stageRestore(parent context.Context, config R2Config, request RestoreRequest, digest string, identity age.Identity) {
	ctx, cancel := context.WithTimeout(parent, m.restore.limit)
	defer cancel()
	stage := filepath.Join(m.restore.dir, RestoreStaging)
	dest := filepath.Join(stage, request.ID)
	code := "download_failed"
	defer func() {
		if recover() != nil {
			code = "verify_failed"
		}
		if code == "" {
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
		_ = os.RemoveAll(dest)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.restore.status.fail(code, "")
		m.restore.status.UpdatedAt = m.clock().UnixMilli()
		m.rememberRestoreOutcome()
	}()

	file, err := os.CreateTemp(stage, ".download-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	source, err := Download(ctx, config, request.Object)
	if err != nil {
		return
	}
	defer source.Close()
	hash := sha256.New()
	progress := &restoreProgress{m: m, dst: io.MultiWriter(file, hash)}
	n, err := io.Copy(progress, io.LimitReader(source, request.TotalBytes+1))
	m.mu.Lock()
	m.restore.status.Downloaded = min(n, request.TotalBytes)
	m.restore.status.UpdatedAt = m.clock().UnixMilli()
	m.mu.Unlock()
	if err != nil || n != request.TotalBytes || hex.EncodeToString(hash.Sum(nil)) != digest {
		return
	}
	code = "verify_failed"
	m.mu.Lock()
	m.restore.status.State = "verifying"
	m.mu.Unlock()
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return
	}
	if _, err := Extract(ctx, file, identity, dest); err != nil {
		switch {
		case errors.Is(err, ErrDecrypt):
			code = "decrypt_failed"
		case errors.Is(err, storage.ErrUnsupportedSchemaVersion):
			code = "schema_too_new"
		}
		return
	}
	// SQLite may create an empty WAL and a shared-memory file while verifying
	// a standalone archive database whose header uses WAL mode. Neither file
	// is part of the archive or the handoff to the helper.
	for _, suffix := range []string{"-wal", "-shm"} {
		path := filepath.Join(dest, DatabaseName+suffix)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || suffix == "-wal" && info.Size() != 0 || os.Remove(path) != nil {
			return
		}
	}
	for _, name := range RequiredStagedFiles() {
		info, err := os.Lstat(filepath.Join(dest, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	// Keep the status update and publication together. The helper may stop
	// the Server as soon as the atomic rename wakes the path unit.
	m.mu.Lock()
	defer m.mu.Unlock()
	code = "helper_failed"
	if err := withRestoreStageLock(stage, func() error {
		return WriteRestoreJSON(stage, RestoreRequestFile, RestoreHandoff{1, request}, -1, -1)
	}); err != nil {
		return
	}
	m.restore.handoff = true
	m.restore.handoffAt = m.clock()
	m.restore.status.State = "restoring"
	m.restore.status.UpdatedAt = m.restore.handoffAt.UnixMilli()
	code = ""
}

type restoreProgress struct {
	m     *Manager
	dst   io.Writer
	bytes int64
	last  time.Time
}

func (p *restoreProgress) Write(data []byte) (int, error) {
	n, err := p.dst.Write(data)
	p.bytes += int64(n)
	now := p.m.clock()
	if now.Sub(p.last) >= 250*time.Millisecond {
		p.m.mu.Lock()
		s := &p.m.restore.status
		s.Downloaded, s.UpdatedAt = min(p.bytes, s.TotalBytes), now.UnixMilli()
		p.m.mu.Unlock()
		p.last = now
	}
	return n, err
}

// refreshRestore runs with the Manager lock held or before it is published.
// The helper normally removes the marker after publishing a result. Keep a
// known handoff pending until its result can be read or its deadline expires.
func (m *Manager) refreshRestore() {
	r := &m.restore
	if r.dir == "" || r.preparing || r.status.State == "downloading" || r.status.State == "verifying" {
		return
	}
	stage := filepath.Join(r.dir, RestoreStaging)
	requestPath := filepath.Join(stage, RestoreRequestFile)
	if info, err := os.Lstat(requestPath); !errors.Is(err, os.ErrNotExist) {
		r.handoff = true
		if r.status.State != "restoring" {
			var request RestoreHandoff
			if readRestoreJSON(requestPath, &request, 4096) == nil && request.Version == 1 && request.Valid() {
				r.status = RestoreStatus{State: "restoring", RestoreRequest: request.RestoreRequest,
					UpdatedAt: m.clock().UnixMilli(), Downloaded: request.TotalBytes}
			}
		}
		if info != nil && info.Mode().IsRegular() && r.status.State == "restoring" {
			r.handoffAt = info.ModTime()
			if !m.clock().Before(r.handoffAt.Add(RestoreHelperTimeout)) {
				m.expireRestoreHandoff(stage, requestPath, info)
			}
		}
		return
	}
	if r.status.State != "restoring" {
		r.handoff = false
	}
	if !r.handoff && r.status.State != "" {
		return
	}
	if result, ok := readRestoreResult(r.dir, r.status.ID); ok {
		r.handoff = false
		r.status = result
		m.rememberRestoreOutcome()
		r.rolledBack = result.ErrorCode != nil && *result.ErrorCode == "helper_failed"
		_ = os.RemoveAll(filepath.Join(stage, result.ID))
		if !r.rolledBack {
			_ = os.Remove(filepath.Join(stage, "sessions-"+result.ID+".json"))
		}
	} else if r.handoff && !m.clock().Before(r.handoffAt.Add(RestoreHelperTimeout)) {
		m.expireRestoreHandoff(stage, requestPath, nil)
	}
}

func readRestoreResult(dir, id string) (RestoreStatus, bool) {
	var result RestoreStatus
	err := readRestoreJSON(filepath.Join(dir, RestoreResultFile), &result, 4096)
	return result, err == nil && result.Valid() && result.UpdatedAt >= result.StartedAt &&
		(id == "" || result.ID == id) && (result.State == "succeeded" || result.State == "failed")
}

func (m *Manager) expireRestoreHandoff(stage, requestPath string, marker fs.FileInfo) {
	r := &m.restore
	err := withRestoreStageLock(stage, func() error {
		current, err := os.Lstat(requestPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// Recheck the observed marker (or its absence) under the helper's lock.
		if marker == nil && current != nil || marker != nil && (current == nil || !os.SameFile(marker, current)) {
			return nil
		}
		if _, ok := readRestoreResult(r.dir, r.status.ID); ok {
			return nil
		}
		if current != nil {
			if err := os.Remove(requestPath); err != nil {
				return err
			}
		}
		r.handoff, r.restarting, r.rolledBack = false, false, false
		r.status.fail("helper_timeout", "")
		r.status.UpdatedAt = m.clock().UnixMilli()
		m.rememberRestoreOutcome()
		return errors.Join(os.RemoveAll(filepath.Join(stage, r.status.ID)),
			removeRestoreSession(filepath.Join(stage, "sessions-"+r.status.ID+".json")))
	})
	if err != nil && m.logger != nil {
		m.logger.Warn("could not clean up expired restore staging", "error", err)
	}
}

func removeRestoreSession(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) rememberRestoreOutcome() {
	r := &m.restore
	if r.status.UpdatedAt < r.outcome.EndedAt || r.status.UpdatedAt == r.outcome.EndedAt && r.outcome.State == r.status.State {
		return
	}
	r.outcome = restoreOutcome{r.status.State, r.status.UpdatedAt}
	if err := WriteRestoreJSON(r.dir, restoreOutcomeFile, r.outcome, -1, -1); err != nil && m.logger != nil {
		m.logger.Warn("could not record restore outcome", "error", err)
	}
}

// RestoreOutcome reports the outcome of the latest restore independently of
// whether the signed-in browser has already read the detailed status.
func (m *Manager) RestoreOutcome() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshRestore()
	r := &m.restore
	if r.preparing || r.handoff || r.status.State == "downloading" || r.status.State == "verifying" {
		return "none"
	}
	outcome := r.outcome
	age := m.clock().Sub(time.UnixMilli(outcome.EndedAt))
	if age >= 0 && age < restoreOutcomeRetention && (outcome.State == "succeeded" || outcome.State == "failed") {
		return outcome.State
	}
	return "none"
}

func (m *Manager) RestoreStatus(read bool) (RestoreStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshRestore()
	r := &m.restore
	if r.restarting && r.handoff {
		return r.status, true
	}
	now := m.clock()
	if r.status.State == "succeeded" || r.status.State == "failed" {
		if r.readAt.IsZero() && read {
			r.readAt = now
		} else if !r.readAt.IsZero() && now.Sub(r.readAt) >= restoreRetention {
			if r.dir != "" {
				_ = os.Remove(filepath.Join(r.dir, RestoreResultFile))
			}
			r.status = RestoreStatus{}
		}
	}
	if r.status.State == "" {
		return RestoreStatus{State: "idle"}, false
	}
	return r.status, false
}

func readRestoreJSON(path string, value any, limit int64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > limit {
		return errors.New("invalid restore state file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("restore state file changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return errors.New("could not read restore state file")
	}
	return json.Unmarshal(data, value)
}

// WriteRestoreJSON publishes a private complete file through a same-directory
// rename. A reader sees the old record or the entire new one.
func WriteRestoreJSON(dir, name string, value any, uid, gid int) error {
	f, err := os.CreateTemp(dir, ".restore-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(value); err != nil {
		return err
	}
	if uid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// SessionCheckpointPath is available only for a validated handoff or result.
func (m *Manager) SessionCheckpointPath(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == "" || id != m.restore.status.ID || m.restore.dir == "" {
		return ""
	}
	return filepath.Join(m.restore.dir, RestoreStaging, "sessions-"+id+".json")
}

func (m *Manager) RestoreHandoffForShutdown() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshRestore()
	if m.restore.handoff && !m.restore.restarting {
		return m.restore.status.ID
	}
	return ""
}

func (m *Manager) RestoreAllowsSessionResume(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.restore.rolledBack && m.restore.status.ID == id
}

func ReadRestoreSessions(path string, value any) error {
	return readRestoreJSON(path, value, 16<<10)
}
