package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/auth"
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
	var hypervisor string
	var rebootPackages []string
	send := func(result *protocol.SystemUpdateResult) protocol.ReportResponse {
		t.Helper()
		sequence++
		report := reportFor(id, sequence)
		report.Epoch, report.SessionID, report.BootID = epoch, session, boot
		report.SystemUpdate, report.SystemUpdateResult = protocol.SystemUpdateAvailable, result
		report.Management = &protocol.AgentManagementCapabilities{Reboot: capable}
		report.SystemChecks = &protocol.SystemChecks{
			Supported: true, RebootStatus: protocol.CheckOK, RebootRequired: rebootRequired,
			Hypervisor: hypervisor, RebootPackages: rebootPackages,
		}
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(protocol.SystemCheckHeader, "1")
		r.Header.Set(protocol.TrafficOfferHeader, "1")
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

	if response := send(nil); !response.Capabilities.Reboot || !response.Capabilities.SystemUpdateV190 {
		t.Fatalf("missing reboot or system_update_v190 capabilities: %+v", response.Capabilities)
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

	// Without /run/reboot-required, reboot is still blocked with reboot_not_required.
	rebootRequired = false
	send(nil)
	if w := organizationHTTP(t, a, "POST", path+"/reboot", `{}`, true, true); w.Code != 409 || !strings.Contains(w.Body.String(), `"reboot_not_required"`) {
		t.Fatalf("without /run/reboot-required: %d %s", w.Code, w.Body)
	}

	// With /run/reboot-required (even with zero panel update history), reboot is available!
	rebootRequired = true
	send(nil)
	if view := detail(); !view.RebootAvailable || view.RebootBlocked != "" || view.Reboot != nil {
		t.Fatalf("eligible without panel update: %+v", view.webSystemUpdateSummary)
	}

	// PVE host detection: explicit hypervisor field, v1.8.5 package fallback, and normal host.
	if view := detail(); view.Hypervisor != "" {
		t.Fatalf("normal machine reported hypervisor = %q", view.Hypervisor)
	}
	rebootPackages = []string{"proxmox-kernel-6.8.12-4-pve"}
	send(nil)
	if view := detail(); view.Hypervisor != "pve" {
		t.Fatalf("v1.8.5 proxmox-kernel fallback did not detect pve: %+v", view.webSystemUpdateSummary)
	}
	rebootPackages = []string{"pve-kernel-6.2"}
	send(nil)
	if view := detail(); view.Hypervisor != "pve" {
		t.Fatalf("v1.8.5 pve-kernel fallback did not detect pve: %+v", view.webSystemUpdateSummary)
	}
	rebootPackages = []string{"linux-image-6.12.5-amd64"}
	hypervisor = "pve"
	send(nil)
	if view := detail(); view.Hypervisor != "pve" {
		t.Fatalf("explicit hypervisor=pve not exposed: %+v", view.webSystemUpdateSummary)
	}
	hypervisor = ""
	send(nil)
	if view := detail(); view.Hypervisor != "" {
		t.Fatalf("normal kernel package reported hypervisor = %q", view.Hypervisor)
	}

	// Also verify panel update followed by reboot still marks the update history as rebooted.
	op, err := a.requestSystemUpdate(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UnixMilli()
	send(&protocol.SystemUpdateResult{OperationID: op, State: "succeeded", StartedAt: &now, FinishedAt: &now, RebootRequired: true})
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
	if err != nil || len(data.Records) != 1 || data.Records[0].LastReboot == nil || !data.Records[0].RebootCapable {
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

func TestWebRebootSurvivesServerDowntime15Minutes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pve-downtime.db")
	store, err := storage.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := auth.NewID()
	token, hash, _ := auth.NewToken()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if err := store.AddAgent(t.Context(), id, "pve-host", hash, t0); err != nil {
		t.Fatal(err)
	}
	var currentTime atomic.Int64
	currentTime.Store(t0.UnixMilli())
	clock := func() time.Time { return time.UnixMilli(currentTime.Load()) }
	withClock := Option(func(a *App) error { a.now = clock; return nil })
	webAuth := WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	})

	app1, err := NewApp(store, time.Minute, nil, withClock, webAuth)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSystemUpdateAllowed(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	postReport := func(a *App, epoch uint64, session, boot string, seq uint64, rebootReq bool) {
		t.Helper()
		rep := reportFor(id, seq)
		rep.CollectedAt = clock().UnixMilli()
		rep.Epoch, rep.SessionID, rep.BootID = epoch, session, boot
		rep.SystemUpdate = protocol.SystemUpdateAvailable
		rep.Management = &protocol.AgentManagementCapabilities{Reboot: true}
		rep.SystemChecks = &protocol.SystemChecks{Supported: true, RebootStatus: protocol.CheckOK, RebootRequired: rebootReq, Hypervisor: "pve"}
		raw, _ := json.Marshal(rep)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(protocol.SystemCheckHeader, "1")
		r.Header.Set(protocol.TrafficOfferHeader, "1")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("report: %d %s", w.Code, w.Body)
		}
	}
	postReport(app1, 1, "s1", "boot-1", 1, true)
	w := organizationHTTP(t, app1, "POST", webAgentPathPrefix+id+"/reboot", `{}`, true, true)
	var accepted struct {
		OperationID string `json:"operation_id"`
	}
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &accepted) != nil {
		t.Fatalf("request reboot: %d %s", w.Code, w.Body)
	}
	ackBody, _ := json.Marshal(protocol.RebootStatusRequest{ProtocolVersion: 1, AgentEpoch: 1, SessionID: "s1", Status: protocol.RebootStatusRebooting})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/agent/reboots/"+accepted.OperationID+"/status", bytes.NewReader(ackBody))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	wAck := httptest.NewRecorder()
	app1.Handler().ServeHTTP(wAck, r)
	if wAck.Code != http.StatusNoContent {
		t.Fatalf("ack reboot: %d %s", wAck.Code, wAck.Body)
	}

	// Shut down Server (PVE host powering off) and bring it back 15 minutes later.
	app1.Shutdown()
	currentTime.Store(t0.Add(15 * time.Minute).UnixMilli())
	app2, err := NewApp(store, time.Minute, nil, withClock, webAuth)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { app2.Shutdown(); store.Close() }()

	// ExpireReboots right after Server starts must NOT time out the in-flight reboot.
	app2.expireReboots()
	view, err := app2.webAgentDetail(t.Context(), id)
	if err != nil || view.SystemUpdate.Reboot == nil || view.SystemUpdate.Reboot.State != storage.RebootRebooting {
		t.Fatalf("reboot after 15m Server downtime = %+v, err = %v (want rebooting)", view.SystemUpdate.Reboot, err)
	}

	// Agent reconnects from new boot 1 minute after Server started -> succeeds!
	currentTime.Store(t0.Add(16 * time.Minute).UnixMilli())
	postReport(app2, 2, "s2", "boot-2", 1, false)
	view, err = app2.webAgentDetail(t.Context(), id)
	if err != nil || view.SystemUpdate.Reboot == nil || view.SystemUpdate.Reboot.State != storage.RebootSucceeded {
		t.Fatalf("reboot after PVE host came back = %+v, err = %v (want succeeded)", view.SystemUpdate.Reboot, err)
	}
}
