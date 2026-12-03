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
	response, err := runner.post(t.Context(), report)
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
	response, err = runner.post(t.Context(), report)
	if err != nil {
		t.Fatal(err)
	}
	runner.observeSystemUpdate(report, response)
	if runner.systemUpdates.acked != operation {
		t.Fatal("Agent did not retain the acknowledgement")
	}
}
