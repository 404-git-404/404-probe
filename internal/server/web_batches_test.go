package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestLostContactThirtyDayBoundary(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		days                    time.Duration
		paused, revoked, online bool
		want                    int
	}{
		{29 * 24 * time.Hour, false, false, false, 0},
		{30*24*time.Hour - time.Millisecond, false, false, false, 0},
		{30 * 24 * time.Hour, false, false, false, 30},
		{30*24*time.Hour + 23*time.Hour, false, false, false, 30},
		{35 * 24 * time.Hour, true, false, false, 0},
		{35 * 24 * time.Hour, false, true, false, 0},
		{35 * 24 * time.Hour, false, false, true, 0},
	} {
		record := storage.AgentSnapshot{State: &storage.State{LastSeen: now.Add(-tc.days).UnixMilli()}, Online: tc.online}
		record.Agent.Revoked = tc.revoked
		if tc.paused {
			at := now.UnixMilli()
			record.Agent.DisabledAt = &at
		}
		got := lostContactDays(record, now)
		if tc.want == 0 && got != nil || tc.want != 0 && (got == nil || *got != tc.want) {
			t.Fatalf("lost contact for %+v = %v", tc, got)
		}
	}
}

func TestWebSystemUpdatePermissionsReportAndStatus(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	path := webAgentPathPrefix + id
	for _, tc := range []struct {
		method, route, body string
		login, csrf         bool
		status              int
	}{
		{"POST", path + "/system-update", `{}`, false, false, 401},
		{"POST", path + "/system-update", `{}`, true, false, 403},
		{"GET", path + "/checks/system-update", "", false, false, 401},
		{"GET", path + "/checks/system-update", "", true, false, 405},
		{"PUT", path + "/checks/system-update", `{"enabled":true}`, true, true, 200},
		{"POST", path + "/system-update", `{}`, true, true, 409},
		{"DELETE", "/api/v1/web/upgrade-all", "", false, false, 401},
		{"DELETE", "/api/v1/web/system-updates/batch/cancel", "", true, false, 405},
		{"POST", "/api/v1/web/system-updates/batch/cancel", "", true, false, 403},
	} {
		w := organizationHTTP(t, a, tc.method, tc.route, tc.body, tc.login, tc.csrf)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d != %d: %s", tc.method, tc.route, w.Code, tc.status, w.Body)
		}
	}
	report := reportFor(id, 1)
	if w := postReport(t, a, token, report); w.Code != http.StatusOK {
		t.Fatalf("legacy report: %d %s", w.Code, w.Body)
	}
	view, err := a.webAgentDetail(t.Context(), id)
	if err != nil || view.SystemUpdate.Capability != protocol.SystemUpdateUnsupported {
		t.Fatalf("legacy detail: %+v %v", view.SystemUpdate, err)
	}
	report.Sequence++
	report.SystemUpdate = protocol.SystemUpdateAvailable
	if w := postReport(t, a, token, report); w.Code != http.StatusOK {
		t.Fatalf("capability report: %d %s", w.Code, w.Body)
	}
	batchPath := "/api/v1/web/system-updates/batch"
	response := organizationHTTP(t, a, "POST", batchPath, `{"agent_ids":["`+id+`"]}`, true, true)
	if response.Code != 202 {
		t.Fatalf("start: %d %s", response.Code, response.Body)
	}
	conflict := organizationHTTP(t, a, "POST", batchPath, `{"agent_ids":["`+id+`"]}`, true, true)
	if conflict.Code != 409 {
		t.Fatalf("conflict: %d %s", conflict.Code, conflict.Body)
	}
	var history []storage.SystemUpdateStatus
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		_, history, err = store.ReadSystemUpdateHistory(t.Context(), id, a.now())
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("started update was not found: %+v %v", history, err)
		}
		if len(history) == 1 {
			break
		}
	}
	now := a.now().UnixMilli()
	report.Sequence++
	report.SystemUpdateResult = &protocol.SystemUpdateResult{
		OperationID: history[0].OperationID, State: "succeeded", StartedAt: &now, FinishedAt: &now,
	}
	w := postReport(t, a, token, report)
	var ack protocol.ReportResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &ack) != nil || ack.SystemUpdateAck != history[0].OperationID {
		t.Fatalf("result ack: %d %s", w.Code, w.Body)
	}
	awaitBatchState(t, &a.batches, batchSystemUpdate, func(b batchStatus) bool { return b.State == "finished" })
	w = organizationHTTP(t, a, "GET", batchPath, "", true, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("batch state: %d %s", w.Code, w.Body)
	}
	t.Logf("system_update API response %s", w.Body)
	w = organizationHTTP(t, a, "GET", "/api/v1/web/system-updates", "", true, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"last":{"operation_id":`) {
		t.Fatalf("system update list: %d %s", w.Code, w.Body)
	}
}

func TestWebUpgradeAllSkipReasonsAndSharedOperation(t *testing.T) {
	a, store, id := newWebAuthenticationTestApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	a.buildInfo = buildinfo.Info{Version: "v1.7.0", Commit: strings.Repeat("a", 40)}
	target := a.serverUpgradeTarget()
	now := a.now().UnixMilli()
	for _, expected := range []string{"paused", "offline", "server_local", "up_to_date", "unsupported"} {
		record := storage.AgentSnapshot{State: &storage.State{AgentVersion: "v1.6.1", AgentUpgradeCapable: true}, Online: true}
		record.Agent.ID = id
		local := ""
		switch expected {
		case "paused":
			record.Agent.DisabledAt = &now
		case "offline":
			record.Online = false
		case "server_local":
			local = id
		case "up_to_date":
			record.State.AgentVersion = target.Version
		case "unsupported":
			record.State.AgentUpgradeCapable = false
		}
		if got := a.upgradeAllSkipReason(record, target, local); got != expected {
			t.Fatalf("reason %q, want %q", got, expected)
		}
	}
	report := reportFor(id, 1)
	report.AgentVersion, report.AgentUpgradeCapable, report.AgentUpgradeV2 = "v1.6.1", true, true
	if _, accepted, _, err := store.ProcessReport(t.Context(), id, report, a.now()); err != nil || !accepted {
		t.Fatalf("report: %v %v", accepted, err)
	}
	path := "/api/v1/web/upgrade-all"
	w := organizationHTTP(t, a, "GET", path+"/preview", "", true, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"action":"upgrade"`) {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	w = organizationHTTP(t, a, "POST", path, `{}`, true, true)
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	var op *storage.UpgradeOperation
	for deadline := time.Now().Add(3 * time.Second); op == nil; time.Sleep(time.Millisecond) {
		var err error
		op, err = store.GetLatestUpgrade(t.Context(), id)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("durable upgrade operation: %+v, %v", op, err)
		}
	}
	if op.TargetVersion != a.buildInfo.Version || op.Status != storage.UpgradeRequested {
		t.Fatalf("unexpected single upgrade: %+v", op)
	}
	w = organizationHTTP(t, a, "GET", path, "", true, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"running"`) {
		t.Fatalf("batch state: %d %s", w.Code, w.Body)
	}
	t.Logf("upgrade_all API response %s", w.Body)
}
