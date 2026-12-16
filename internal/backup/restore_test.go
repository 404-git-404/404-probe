package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"404-probe/internal/storage"
	"filippo.io/age"
)

func TestPanelRestoreWorker(t *testing.T) {
	skipPanelRestoreOnWindows(t)
	dir := t.TempDir()
	store, err := storage.Open(t.Context(), filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var logs bytes.Buffer
	m, err := NewManager(t.Context(), store, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var supported, pending, lowSpace bool
	m.enableRestore(dir, func(context.Context) bool { return supported }, func() bool { return pending }, func(_ string, needed int64) error {
		if needed <= 0 || needed%3 != 0 {
			t.Fatal("incorrect restore space requirement")
		}
		if lowSpace {
			return ErrRestoreLowSpace
		}
		return nil
	})
	remote := &fakeR2{objects: make(map[string]fakeObject)}
	mode := make(chan string, 1)
	entered, release := make(chan struct{}, 1), make(chan struct{}, 1)
	r2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path != "/fixtures" {
			select {
			case behavior := <-mode:
				switch behavior {
				case "block":
					entered <- struct{}{}
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				case "timeout":
					<-r.Context().Done()
					return
				case "download":
					http.Error(w, identity.String(), http.StatusBadGateway)
					return
				}
			default:
			}
		}
		remote.ServeHTTP(w, r)
	}))
	defer r2.Close()
	defer m.restore.workers.Wait()
	config := R2Config{Destination: Destination{Endpoint: r2.URL, Bucket: "fixtures", Prefix: "panel"}, Credentials: Credentials{fakeAccess, fakeSecret}}
	key := "panel/" + archiveName(time.Now(), 54)
	start := func(object string, id *age.X25519Identity) (string, error) {
		return m.Restore(t.Context(), t.Context(), object, id)
	}
	checkStart := func(object string, want error) {
		t.Helper()
		if _, err := start(object, identity); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	checkStart(key, ErrRestoreUnsupported)
	supported, pending = true, true
	checkStart(key, ErrUpgradePending)
	pending = false
	checkStart(key, ErrR2NotConfigured)
	edit := Edit{Settings: Settings{R2Config: config, Enabled: true, Keep: 7, DailyAt: "04:00", Recipient: identity.Recipient().String()}, KeySaved: true}
	if _, err := m.Save(t.Context(), edit); err != nil {
		t.Fatal(err)
	}
	checkStart("another/"+filepath.Base(key), ErrRestoreObject)
	checkStart(key, ErrRestoreObject)
	snapshot := filepath.Join(t.TempDir(), DatabaseName)
	version, err := store.BackupSnapshot(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, body []byte, digest string) {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		remote.objects[name] = fakeObject{body, digest}
	}
	archive := func(schema int) []byte {
		t.Helper()
		var data bytes.Buffer
		paths := map[string]string{DatabaseName: snapshot}
		for _, name := range []string{EnvironmentName, ControlTokenName, PasswordHashName} {
			paths[name] = filepath.Join(dir, name)
			if err := os.WriteFile(paths[name], []byte("synthetic fixture"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeArchive(&data, identity.Recipient(), schema, paths); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}
	data := archive(version)
	put(key, data, sha256Hex(data))
	old := "panel/" + archiveName(time.Now().Add(-time.Hour), 54)
	put(old, data, sha256Hex(data))
	put("panel/"+archiveName(time.Now().Add(time.Hour), 54), data, "")
	objects, err := m.Objects(t.Context())
	if err != nil || len(objects) != 2 || objects[0].Name != key || objects[0].Size != int64(len(data)) || objects[1].Name != old {
		t.Fatalf("objects=%+v err=%v", objects, err)
	}

	lowSpace = true
	checkStart(key, ErrRestoreLowSpace)
	lowSpace = false
	runFailure := func(id *age.X25519Identity, want string) {
		t.Helper()
		restoreID, err := start(key, id)
		if err != nil {
			t.Fatal(err)
		}
		m.restore.workers.Wait()
		status, _ := m.RestoreStatus(true)
		if status.State != "failed" || status.ID != restoreID || status.ErrorCode == nil || *status.ErrorCode != want {
			t.Fatalf("status=%+v, want %s", status, want)
		}
		payload, err := json.Marshal(status)
		if err != nil || strings.Contains(string(payload)+logs.String(), identity.String()) ||
			strings.Contains(string(payload)+logs.String(), wrongKey.String()) {
			t.Fatal("private key appeared in the restore response or log")
		}
	}
	runFailure(wrongKey, "decrypt_failed")
	mode <- "download"
	runFailure(identity, "download_failed")
	m.restore.limit = 100 * time.Millisecond
	mode <- "timeout"
	runFailure(identity, "timeout")
	m.restore.limit = time.Hour
	put(key, data[:len(data)/2], sha256Hex(data[:len(data)/2]))
	runFailure(identity, "verify_failed")
	db, err := sql.Open("sqlite", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO schema_migrations(version,applied_at) VALUES(999,0)")
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	newer := archive(999)
	put(key, newer, sha256Hex(newer))
	runFailure(identity, "schema_too_new")

	put(key, data, sha256Hex(data))
	mode <- "block"
	id, err := start(key, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer close(release)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	checkStart(key, ErrRestoreRunning)
	if _, err := m.Save(t.Context(), Edit{}); !errors.Is(err, ErrRestoreRunning) {
		t.Fatalf("save while restoring: %v", err)
	}
	if err := m.Test(t.Context(), config); !errors.Is(err, ErrRestoreRunning) {
		t.Fatalf("test while restoring: %v", err)
	}
	if _, err := m.Start(); !errors.Is(err, ErrRestoreRunning) {
		t.Fatalf("backup while restoring: %v", err)
	}
	now := time.Now().Add(48 * time.Hour)
	previous, _ := dailySlots(now, m.state.DailyAt)
	if _, scheduled := m.scheduled(t.Context(), now); scheduled || m.state.Scheduled != previous.UnixMilli() {
		t.Fatal("scheduled backup did not skip the due slot")
	}
	status, _ := m.RestoreStatus(false)
	if status.State != "downloading" || status.ID != id || status.TotalBytes != int64(len(data)) {
		t.Fatalf("in-flight status=%+v", status)
	}
	release <- struct{}{}
	m.restore.workers.Wait()
	status, _ = m.RestoreStatus(false)
	if status.State != "restoring" || status.ID != id {
		t.Fatalf("handoff status=%+v", status)
	}
	entries, err := os.ReadDir(filepath.Join(dir, RestoreStaging, id))
	if err != nil || len(entries) != len(RequiredStagedFiles()) {
		t.Fatalf("staged archive includes files created by verification: %v, %v", entries, err)
	}
}

func TestRestoreReadsTerminalResultAtStartup(t *testing.T) {
	skipPanelRestoreOnWindows(t)
	for _, code := range []string{"", "helper_failed", "rollback_failed"} {
		t.Run(code, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			request := RestoreRequest{hex.EncodeToString(randBytes()), archiveName(now, 54), now.UnixMilli(), 120}
			stage := filepath.Join(dir, RestoreStaging)
			if err := os.MkdirAll(filepath.Join(stage, request.ID), 0700); err != nil {
				t.Fatal(err)
			}
			if err := WriteRestoreJSON(stage, RestoreRequestFile, RestoreHandoff{1, request}, -1, -1); err != nil {
				t.Fatal(err)
			}
			previous := "/var/lib/404-probe-backup-recovery/previous-test"
			want := RestoreResult(request, code, previous, now)
			if err := WriteRestoreJSON(dir, RestoreResultFile, want, -1, -1); err != nil {
				t.Fatal(err)
			}
			m := &Manager{clock: func() time.Time { return now }}
			m.enableRestore(dir, nil, nil, nil)
			if status, restarting := m.RestoreStatus(true); status.State != "restoring" || !restarting {
				t.Fatalf("unconfirmed startup status=%+v restarting=%t", status, restarting)
			}
			if err := os.Remove(filepath.Join(stage, RestoreRequestFile)); err != nil {
				t.Fatal(err)
			}
			status, restarting := m.RestoreStatus(true)
			if status.ID != request.ID || status.State != want.State || restarting || !sameErrorCode(status.ErrorCode, code) {
				t.Fatalf("result=%+v restarting=%t", status, restarting)
			}
			if code == "rollback_failed" && (status.Message == nil || !strings.Contains(*status.Message, previous)) {
				t.Fatal("rollback failure did not locate the original data")
			}
			if _, err := os.Stat(filepath.Join(stage, request.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging was not cleaned: %v", err)
			}
			now = now.Add(10 * time.Minute)
			if status, _ := m.RestoreStatus(true); status.State != "idle" {
				t.Fatalf("expired result=%+v", status)
			}
		})
	}
}

func sameErrorCode(got *string, want string) bool {
	if want == "" {
		return got == nil
	}
	return got != nil && *got == want
}

// Panel restore exists only for the Linux systemd installation. It relies on
// Unix file modes (0600/0700), which Windows does not report.
func skipPanelRestoreOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("panel restore uses Unix file modes and runs only on Linux")
	}
}

func TestRestoreHelperTimeoutAndPublicOutcome(t *testing.T) {
	skipPanelRestoreOnWindows(t)
	for _, withResult := range []bool{false, true} {
		t.Run(fmt.Sprint("helper-result-", withResult), func(t *testing.T) {
			dir := t.TempDir()
			handoffAt := time.Now().Truncate(time.Second)
			now := handoffAt.Add(RestoreHelperTimeout - time.Millisecond)
			request := RestoreRequest{
				ID: hex.EncodeToString(randBytes()), Object: archiveName(handoffAt, 54),
				StartedAt: handoffAt.Add(-20 * time.Minute).UnixMilli(), TotalBytes: 120,
			}
			stage := filepath.Join(dir, RestoreStaging)
			stagedBackup := filepath.Join(stage, request.ID)
			marker := filepath.Join(stage, RestoreRequestFile)
			if err := os.MkdirAll(stagedBackup, 0700); err != nil {
				t.Fatal(err)
			}
			if err := WriteRestoreJSON(stage, RestoreRequestFile, RestoreHandoff{1, request}, -1, -1); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(marker, handoffAt, handoffAt); err != nil {
				t.Fatal(err)
			}
			if withResult {
				result := RestoreResult(request, "", "", now)
				if err := WriteRestoreJSON(dir, RestoreResultFile, result, -1, -1); err != nil {
					t.Fatal(err)
				}
			}
			m := &Manager{clock: func() time.Time { return now }}
			m.enableRestore(dir, nil, nil, nil)
			if status, restarting := m.RestoreStatus(false); status.State != "restoring" || !restarting || m.RestoreOutcome() != "none" {
				t.Fatalf("before timeout: %+v, restarting=%t", status, restarting)
			}
			now = handoffAt.Add(RestoreHelperTimeout)
			want := "failed"
			if withResult {
				if status, restarting := m.RestoreStatus(false); status.State != "restoring" || !restarting {
					t.Fatalf("in-progress helper with result was timed out: %+v", status)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				want = "succeeded"
			}
			status, restarting := m.RestoreStatus(true)
			if status.State != want || restarting || !withResult && !sameErrorCode(status.ErrorCode, "helper_timeout") {
				t.Fatalf("terminal status: %+v, restarting=%t", status, restarting)
			}
			for _, path := range []string{marker, stagedBackup} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging was not removed: %v", err)
				}
			}
			m.mu.Lock()
			busy := m.restoreBusy()
			m.mu.Unlock()
			if busy {
				t.Fatal("restore still holds backup operations")
			}
			if got := m.RestoreOutcome(); got != want {
				t.Fatalf("outcome = %q, want %q", got, want)
			}
			endedAt := time.UnixMilli(status.UpdatedAt)
			now = now.Add(restoreRetention)
			if status, _ := m.RestoreStatus(true); status.State != "idle" {
				t.Fatalf("detailed status retained: %+v", status)
			}
			restarted := &Manager{clock: func() time.Time { return now }}
			restarted.enableRestore(dir, nil, nil, nil)
			if got := restarted.RestoreOutcome(); got != want {
				t.Fatalf("outcome after detailed status expiry and restart = %q", got)
			}
			now = endedAt.Add(restoreOutcomeRetention - time.Millisecond)
			if got := restarted.RestoreOutcome(); got != want {
				t.Fatalf("outcome inside 30-minute window = %q", got)
			}
			now = endedAt.Add(restoreOutcomeRetention)
			if got := restarted.RestoreOutcome(); got != "none" {
				t.Fatalf("expired outcome = %q", got)
			}
		})
	}
}

func TestRestoreWaitsForResultAfterHandoffMarkerDisappears(t *testing.T) {
	skipPanelRestoreOnWindows(t)
	for _, want := range []string{"succeeded", "helper_failed", "helper_timeout"} {
		t.Run(want, func(t *testing.T) {
			dir := t.TempDir()
			stage := filepath.Join(dir, RestoreStaging)
			handoffAt := time.Now().Truncate(time.Second)
			now := handoffAt
			request := RestoreRequest{
				ID: hex.EncodeToString(randBytes()), Object: archiveName(now, 55),
				StartedAt: now.Add(-time.Second).UnixMilli(), TotalBytes: 120,
			}
			stagedBackup := filepath.Join(stage, request.ID)
			if err := os.MkdirAll(stagedBackup, 0700); err != nil {
				t.Fatal(err)
			}
			if err := WriteRestoreJSON(stage, RestoreRequestFile, RestoreHandoff{1, request}, -1, -1); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(stage, RestoreRequestFile)
			if err := os.Chtimes(marker, handoffAt, handoffAt); err != nil {
				t.Fatal(err)
			}

			// The newly started Server has seen the marker, but the helper's
			// matching result is not readable after the marker disappears.
			m := &Manager{clock: func() time.Time { return now }}
			m.enableRestore(dir, nil, nil, nil)
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			now = handoffAt.Add(RestoreHelperTimeout - time.Millisecond)
			if got := m.RestoreOutcome(); got != "none" {
				t.Fatalf("outcome while waiting = %q", got)
			}
			if status, restarting := m.RestoreStatus(true); status.State != "restoring" || !restarting || !m.restoreBusy() {
				t.Fatalf("pending handoff = %+v, restarting = %t", status, restarting)
			}
			if _, err := os.Stat(stagedBackup); err != nil {
				t.Fatalf("staging was removed before the deadline: %v", err)
			}

			code := ""
			if want == "helper_failed" {
				code = want
			}
			if want != "helper_timeout" {
				result := RestoreResult(request, code, "", now)
				if err := WriteRestoreJSON(dir, RestoreResultFile, result, -1, -1); err != nil {
					t.Fatal(err)
				}
			} else {
				now = handoffAt.Add(RestoreHelperTimeout)
				code = want
			}
			state := "succeeded"
			if code != "" {
				state = "failed"
			}
			if got := m.RestoreOutcome(); got != state {
				t.Fatalf("terminal outcome = %q, want %q", got, state)
			}
			if status, restarting := m.RestoreStatus(true); status.State != state ||
				status.ID != request.ID || restarting || !sameErrorCode(status.ErrorCode, code) || m.restoreBusy() {
				t.Fatalf("terminal status = %+v, restarting = %t", status, restarting)
			}
			if _, err := os.Stat(stagedBackup); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging survived completion: %v", err)
			}
		})
	}
}

func TestRestoreOutcomeHidesPreviousFailureDuringNewRestore(t *testing.T) {
	skipPanelRestoreOnWindows(t)
	dir := t.TempDir()
	stage := filepath.Join(dir, RestoreStaging)
	now := time.Now()
	request := RestoreRequest{hex.EncodeToString(randBytes()), archiveName(now, 55), now.UnixMilli(), 120}
	previous := restoreOutcome{"failed", now.Add(-time.Minute).UnixMilli()}
	if err := WriteRestoreJSON(dir, restoreOutcomeFile, previous, -1, -1); err != nil {
		t.Fatal(err)
	}
	m := &Manager{clock: func() time.Time { return now }}
	m.enableRestore(dir, nil, nil, nil)
	if got := m.RestoreOutcome(); got != "failed" {
		t.Fatalf("previous outcome = %q", got)
	}
	for _, state := range []string{"downloading", "verifying"} {
		m.restore.status = RestoreStatus{State: state, RestoreRequest: request}
		if got := m.RestoreOutcome(); got != "none" {
			t.Fatalf("outcome while %s = %q", state, got)
		}
	}

	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteRestoreJSON(stage, RestoreRequestFile, RestoreHandoff{1, request}, -1, -1); err != nil {
		t.Fatal(err)
	}
	m = &Manager{clock: func() time.Time { return now }}
	m.enableRestore(dir, nil, nil, nil)
	if got := m.RestoreOutcome(); got != "none" {
		t.Fatalf("outcome during restart = %q", got)
	}

	if err := WriteRestoreJSON(dir, RestoreResultFile, RestoreResult(request, "", "", now), -1, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(stage, RestoreRequestFile)); err != nil {
		t.Fatal(err)
	}
	if got := m.RestoreOutcome(); got != "succeeded" {
		t.Fatalf("new outcome = %q", got)
	}
}
