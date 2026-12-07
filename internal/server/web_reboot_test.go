package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestWebRebootConditionsRequestAckAndCompletion(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	path := webAgentPathPrefix + id
	var sequence uint64
	epoch, session, boot := uint64(1), "session", "boot"
	rebootRequired, capable := true, true
	send := func(result *protocol.SystemUpdateResult) protocol.ReportResponse {
		t.Helper()
		sequence++
		report := reportFor(id, sequence)
		report.Epoch, report.SessionID, report.BootID = epoch, session, boot
		report.SystemUpdate, report.SystemUpdateResult = protocol.SystemUpdateAvailable, result
		report.Management = &protocol.AgentManagementCapabilities{Reboot: capable}
		report.SystemChecks = &protocol.SystemChecks{Supported: true, RebootStatus: protocol.CheckOK, RebootRequired: rebootRequired}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(protocol.SystemCheckHeader, "1")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		var response protocol.ReportResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || !response.Accepted {
			t.Fatalf("report: %d %s", w.Code, w.Body)
		}
		return response
	}
	detail := func() webSystemUpdateDetail {
		t.Helper()
		view, err := a.webAgentDetail(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return view.SystemUpdate
	}
	agentStatus := func(op, status, code string) int {
		t.Helper()
		body, _ := json.Marshal(protocol.RebootStatusRequest{ProtocolVersion: 1, AgentEpoch: epoch, SessionID: session, Status: status, ErrorCode: code})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/agent/reboots/"+op+"/status", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w.Code
	}

	if response := send(nil); !response.Capabilities.Reboot {
		t.Fatal("the Server did not advertise the reboot capability")
	}
	for _, tc := range []struct {
		login, csrf bool
		status      int
	}{{false, false, 401}, {true, false, 403}, {true, true, 409}} {
		if w := organizationHTTP(t, a, "POST", path+"/reboot", `{}`, tc.login, tc.csrf); w.Code != tc.status {
			t.Fatalf("POST reboot login=%v csrf=%v: %d %s", tc.login, tc.csrf, w.Code, w.Body)
		}
	}
	if view := detail(); view.RebootAvailable || view.RebootBlocked != string(storage.RebootBlockedNotAllowed) || !view.RebootRequired {
		t.Fatalf("before allowing: %+v", view.webSystemUpdateSummary)
	}
	if w := organizationHTTP(t, a, "PUT", path+"/checks/system-update", `{"enabled":true}`, true, true); w.Code != 200 {
		t.Fatalf("allow: %d %s", w.Code, w.Body)
	}
	if w := organizationHTTP(t, a, "POST", path+"/reboot", `{}`, true, true); w.Code != 409 || !strings.Contains(w.Body.String(), `"reboot_no_reboot_update"`) {
		t.Fatalf("without an update: %d %s", w.Code, w.Body)
	}
	op, err := a.requestSystemUpdate(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UnixMilli()
	send(&protocol.SystemUpdateResult{OperationID: op, State: "succeeded", StartedAt: &now, FinishedAt: &now, RebootRequired: true})
	rebootRequired = false
	send(nil)
	if w := organizationHTTP(t, a, "POST", path+"/reboot", `{}`, true, true); w.Code != 409 || !strings.Contains(w.Body.String(), `"reboot_not_required"`) {
		t.Fatalf("without /run/reboot-required: %d %s", w.Code, w.Body)
	}
	rebootRequired = true
	send(nil)
	if view := detail(); !view.RebootAvailable || view.RebootBlocked != "" || view.Reboot != nil {
		t.Fatalf("eligible: %+v", view.webSystemUpdateSummary)
	}
	w := organizationHTTP(t, a, "POST", path+"/reboot", `{}`, true, true)
	var accepted struct {
		OperationID string `json:"operation_id"`
	}
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &accepted) != nil || len(accepted.OperationID) != 32 {
		t.Fatalf("request: %d %s", w.Code, w.Body)
	}
	if view := detail(); view.RebootAvailable || view.Reboot == nil || view.Reboot.State != storage.RebootRequested {
		t.Fatalf("requested: %+v", view.webSystemUpdateSummary)
	}
	if response := send(nil); response.RebootRequest == nil || response.RebootRequest.OperationID != accepted.OperationID {
		t.Fatalf("report response reboot request = %+v", response.RebootRequest)
	}
	if code := agentStatus(accepted.OperationID, protocol.RebootStatusRebooting, ""); code != http.StatusNoContent {
		t.Fatalf("acknowledgement: %d", code)
	}
	if code := agentStatus(strings.Repeat("0", 32), protocol.RebootStatusRebooting, ""); code != http.StatusNotFound {
		t.Fatalf("unknown operation: %d", code)
	}
	if code := agentStatus(accepted.OperationID, "rebooting", "not_required"); code != http.StatusBadRequest {
		t.Fatalf("invalid status: %d", code)
	}
	if view := detail(); view.Reboot == nil || view.Reboot.State != storage.RebootRebooting || view.Reboot.AckedAt == nil {
		t.Fatalf("rebooting: %+v", view.webSystemUpdateSummary)
	}
	data, err := store.ReadDashboardData(t.Context(), a.now(), a.offlineTimeout, false)
	if err != nil || len(data.Records) != 1 || data.Records[0].LastSystemUpdate == nil || data.Records[0].LastSystemUpdate.Reboot == nil || !data.Records[0].RebootCapable {
		t.Fatalf("dashboard record: %+v %v", data.Records, err)
	}
	epoch, session, boot, sequence = 2, "session-2", "boot-2", 0
	rebootRequired = false
	send(nil)
	if view := detail(); view.Reboot == nil || view.Reboot.State != storage.RebootSucceeded || view.Reboot.FinishedAt == nil || view.RebootAvailable {
		t.Fatalf("completed: %+v", view.webSystemUpdateSummary)
	}
	if view := detail(); len(view.History) != 1 || view.History[0].Reboot == nil || view.History[0].Reboot.State != storage.RebootSucceeded {
		t.Fatalf("history: %+v", view.History)
	}
}
