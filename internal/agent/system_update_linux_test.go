package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/systemchecks"
)

func TestSystemUpdateReportResponseQueuesRequestAndAcknowledgesResult(t *testing.T) {
	operation := strings.Repeat("a", 32)
	request := protocol.SystemUpdateRequest{OperationID: operation, RequestedAt: time.Now().UnixMilli()}
	replies := make(chan protocol.ReportResponse, 2)
	replies <- protocol.ReportResponse{Accepted: true, Capabilities: protocol.ReportCapabilities{SystemUpdate: true}, SystemUpdateRequest: &request}
	replies <- protocol.ReportResponse{Accepted: true, Capabilities: protocol.ReportCapabilities{SystemUpdate: true}, SystemUpdateAck: operation}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/report" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		response := <-replies
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	runner, err := New(Config{ServerURL: server.URL, AllowInsecureHTTP: true, AgentID: "agent", Token: "fixture",
		Interval: time.Second, Timeout: time.Second, StatePath: filepath.Join(dir, "epoch")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := protocol.Report{SystemUpdate: protocol.SystemUpdateAvailable}
	response, err := runner.post(t.Context(), report, false)
	if err != nil {
		t.Fatal(err)
	}
	runner.observeSystemUpdate(report, response)
	data, err := os.ReadFile(filepath.Join(dir, systemchecks.SystemUpdateRequestFile))
	if err != nil {
		t.Fatal(err)
	}
	var stored protocol.SystemUpdateRequest
	if err := protocol.DecodeUpgradeJSON(data, &stored); err != nil || stored != request {
		t.Fatalf("queued request %+v error %v", stored, err)
	}
	report.SystemUpdateResult = &protocol.SystemUpdateResult{OperationID: operation}
	response, err = runner.post(t.Context(), report, false)
	if err != nil {
		t.Fatal(err)
	}
	runner.observeSystemUpdate(report, response)
	if runner.systemUpdates.acked != operation {
		t.Fatal("Agent did not retain the acknowledgement")
	}
}

func TestSystemUpdateCapabilityFlipClearsCachedSystemSample(t *testing.T) {
	replies := make(chan protocol.ReportResponse, 2)
	settings := &protocol.SystemCheckSettings{}
	replies <- protocol.ReportResponse{Accepted: true, SystemCheckSettings: settings, Capabilities: protocol.ReportCapabilities{SystemUpdate: false}}
	replies <- protocol.ReportResponse{Accepted: true, SystemCheckSettings: settings, Capabilities: protocol.ReportCapabilities{SystemUpdate: true}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := <-replies
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	runner, err := New(Config{ServerURL: server.URL, AllowInsecureHTTP: true, AgentID: "agent", Token: "fixture",
		Interval: time.Second, Timeout: time.Second, StatePath: filepath.Join(dir, "epoch")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var seq uint64
	if ok, err := runner.sendReport(t.Context(), &seq); err != nil || !ok {
		t.Fatalf("first report: ok=%v err=%v", ok, err)
	}
	if runner.systemSettings == nil {
		t.Fatal("first report did not negotiate system check settings")
	}
	// Warm the collector with the negotiated, normalized settings so the next
	// report reuses the same sample and does not start another collection.
	var sample *protocol.SystemChecks
	for deadline := time.Now().Add(5 * time.Second); sample == nil; time.Sleep(5 * time.Millisecond) {
		sample = runner.systemCollector.Snapshot(t.Context(), *runner.systemSettings, dir, systemchecks.DefaultRootState, "127.0.0.1")
		if time.Now().After(deadline) {
			t.Fatal("initial system check snapshot did not finish")
		}
	}
	runner.lastSystemSample = sample
	if ok, err := runner.sendReport(t.Context(), &seq); err != nil || !ok {
		t.Fatalf("second report: ok=%v err=%v", ok, err)
	}
	if !runner.systemUpdates.supported {
		t.Fatal("system update capability was not enabled")
	}
	if runner.lastSystemSample != nil {
		t.Fatal("cached system sample was not cleared when system update capability flipped")
	}
}
