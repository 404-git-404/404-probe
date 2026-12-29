//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func newPreviousExitRunner(t *testing.T, url, path string) *Runner {
	t.Helper()
	r, err := NewWithReportCollector(Config{
		ServerURL: url, AgentID: "agent", Token: "fixture", StatePath: path, Interval: time.Minute,
		Timeout: time.Second, AllowInsecureHTTP: true,
	}, nil, reportCollectorFunc(func(context.Context) (protocol.Report, error) {
		return protocol.Report{Hostname: "host", OS: "linux", Arch: "amd64", BootID: "boot", Uptime: 60, RAMTotal: 1, DiskTotal: 1}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPreviousExitAgentSubprocess(t *testing.T) {
	url := os.Getenv("PROBE_EXIT_FIXTURE_URL")
	if url == "" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	r := newPreviousExitRunner(t, url, os.Getenv("PROBE_EXIT_FIXTURE_STATE"))
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPreviousExitMarkerReportsCleanAndForcedStopToLegacyServer(t *testing.T) {
	reports := make(chan string, 4)
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/report" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, err := io.ReadAll(r.Body)
		var report protocol.Report
		decoder := json.NewDecoder(strings.NewReader(string(body)))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&report) != nil || report.AgentID != "agent" ||
			strings.Contains(string(body), "previous_exit") || strings.Contains(string(body), "unclean") {
			http.Error(w, "legacy report rejected", http.StatusBadRequest)
			return
		}
		reports <- r.Header.Get(protocol.AgentPreviousExitHeader)
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	defer legacy.Close()
	path := filepath.Join(t.TempDir(), "epoch")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want   string
		signal os.Signal
	}{
		{"", syscall.SIGTERM},
		{protocol.AgentExitClean, syscall.SIGKILL},
		{protocol.AgentExitUnclean, syscall.SIGTERM},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPreviousExitAgentSubprocess$")
		cmd.Env = append(os.Environ(), "PROBE_EXIT_FIXTURE_URL="+legacy.URL, "PROBE_EXIT_FIXTURE_STATE="+path)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		var got string
		select {
		case got = <-reports:
			if err := cmd.Process.Signal(tc.signal); err != nil {
				cancel()
				_ = cmd.Wait()
				t.Fatal(err)
			}
		case <-ctx.Done():
			_ = cmd.Wait()
			cancel()
			t.Fatal("no report accepted by legacy Server")
		}
		err := cmd.Wait()
		cancel()
		if tc.signal == syscall.SIGTERM && err != nil {
			t.Fatalf("normal stop: %v", err)
		}
		if tc.signal == syscall.SIGKILL && err == nil {
			t.Fatal("forced stop exited cleanly")
		}
		if got != tc.want {
			t.Fatalf("previous exit=%q want %q", got, tc.want)
		}
	}
}

func TestPreviousExitUnreadableOrCorruptMarkerDoesNotBlockReports(t *testing.T) {
	for _, mode := range []string{"corrupt", "unwritable directory"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "unwritable directory" && os.Geteuid() == 0 {
				t.Skip("requires an unprivileged user")
			}
			reports := make(chan string, 1)
			legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/report" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				reports <- r.Header.Get(protocol.AgentPreviousExitHeader)
				_, _ = io.WriteString(w, `{"accepted":true}`)
			}))
			defer legacy.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, "epoch")
			r := newPreviousExitRunner(t, legacy.URL, path)
			if err := os.WriteFile(path+".exit", []byte("corrupt marker"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "unwritable directory" {
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0700)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.Run(ctx) }()
			select {
			case got := <-reports:
				cancel()
				if err := <-done; err != nil || got != "" {
					t.Fatalf("report header=%q err=%v", got, err)
				}
			case <-ctx.Done():
				<-done
				t.Fatal("no Agent report")
			}
		})
	}
}

func TestPreviousExitHeaderSentOnlyUntilAccepted(t *testing.T) {
	headers := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/report" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		headers <- r.Header.Get(protocol.AgentPreviousExitHeader)
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "epoch")
	if err := os.WriteFile(path+".exit", []byte("clean 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r := newPreviousExitRunner(t, srv.URL, path)
	markStopped := r.trackPreviousExit()
	defer markStopped()
	var seq uint64
	if accepted, err := r.sendReport(t.Context(), &seq); err != nil || !accepted {
		t.Fatalf("first report accepted=%v err=%v", accepted, err)
	}
	if accepted, err := r.sendReport(t.Context(), &seq); err != nil || !accepted {
		t.Fatalf("second report accepted=%v err=%v", accepted, err)
	}
	if first := <-headers; first != protocol.AgentExitClean {
		t.Fatalf("first report header=%q want %q", first, protocol.AgentExitClean)
	}
	if second := <-headers; second != "" {
		t.Fatalf("second report header=%q want empty", second)
	}
}

func TestPreviousExitHungLockDoesNotBlockShutdown(t *testing.T) {
	reports := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/report" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case reports <- struct{}{}:
		default:
		}
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "epoch")
	r := newPreviousExitRunner(t, srv.URL, path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-reports:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("no initial report")
	}
	// Hold an exclusive flock on epoch.lock to simulate a hung disk during shutdown.
	lock, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	})
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run error=%v", err)
		}
		if elapsed := time.Since(started); elapsed > 3500*time.Millisecond {
			t.Fatalf("shutdown took %v, want <= 3.5s", elapsed)
		}
	case <-time.After(3500 * time.Millisecond):
		t.Fatal("Agent shutdown blocked on hung exit marker write")
	}
}
