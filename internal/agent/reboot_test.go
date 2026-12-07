package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/updater"
)

func TestAcceptRebootAcknowledgesBeforeSchedulingOnce(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "reboot-required")
	previous := rebootRequiredPath
	rebootRequiredPath = marker
	t.Cleanup(func() { rebootRequiredPath = previous })

	socketDir, err := os.MkdirTemp("", "reboot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "u.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var updaterAccepts atomic.Bool
	updaterAccepts.Store(true)
	events := make(chan string, 16)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			body, _ := io.ReadAll(connection)
			var request updater.Request
			_ = json.Unmarshal(body, &request)
			events <- "updater:" + string(request.Action)
			response := updater.Response{Accepted: updaterAccepts.Load()}
			if !response.Accepted {
				response.Error = "refused"
			}
			_ = json.NewEncoder(connection).Encode(response)
			connection.Close()
		}
	}()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body protocol.RebootStatusRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Validate() != nil || body.AgentEpoch != 3 || body.SessionID != "session" {
			t.Errorf("invalid reboot status %+v %v", body, err)
		}
		operation := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/reboots/"), "/status")
		events <- "server:" + operation[:4] + ":" + body.Status + ":" + body.ErrorCode
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	r := &Runner{config: Config{ServerURL: server.URL, Token: "token", Timeout: time.Second, UpdaterSocket: socket},
		client: server.Client(), logger: slog.New(slog.NewTextHandler(io.Discard, nil)), epoch: 3, sessionID: "session"}
	expect := func(want ...string) {
		t.Helper()
		for _, w := range want {
			select {
			case got := <-events:
				if got != w {
					t.Fatalf("event %q, want %q", got, w)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("missing event %q", w)
			}
		}
		select {
		case got := <-events:
			t.Fatalf("unexpected event %q", got)
		case <-time.After(200 * time.Millisecond):
		}
	}

	if err := os.WriteFile(marker, []byte("*** System restart required ***\n"), 0644); err != nil {
		t.Fatal(err)
	}
	first := protocol.RebootRequest{OperationID: "aaaa" + strings.Repeat("0", 28)}
	r.acceptReboot(t.Context(), first)
	expect("server:aaaa:rebooting:", "updater:reboot")
	r.acceptReboot(t.Context(), first)
	expect()

	r.acceptReboot(t.Context(), protocol.RebootRequest{OperationID: "invalid"})
	expect()

	updaterAccepts.Store(false)
	r.acceptReboot(t.Context(), protocol.RebootRequest{OperationID: "bbbb" + strings.Repeat("0", 28)})
	expect("server:bbbb:rebooting:", "updater:reboot", "updater:reboot", "updater:reboot", "server:bbbb:failed:updater_failed")

	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	r.acceptReboot(t.Context(), protocol.RebootRequest{OperationID: "cccc" + strings.Repeat("0", 28)})
	expect("server:cccc:rejected:not_required")

	r.config.LocalServerAgent = true
	r.acceptReboot(t.Context(), protocol.RebootRequest{OperationID: "dddd" + strings.Repeat("0", 28)})
	expect()
}
