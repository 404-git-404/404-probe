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
		PackageCheck: &protocol.PackageCheck{Status: protocol.CheckOK, CheckedAt: now, ListsUpdatedAt: now - 1000, HeldBack: 1, HeldBackNames: []string{"held-pkg"}},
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
	view, err = a.webAgentDetail(t.Context(), id)
	if err != nil || view.SystemUpdate.HeldBack == nil || *view.SystemUpdate.HeldBack != 1 ||
		len(view.SystemUpdate.HeldBackNames) != 1 || view.SystemUpdate.HeldBackNames[0] != "held-pkg" ||
		view.SystemUpdate.ListsUpdatedAt == nil || *view.SystemUpdate.ListsUpdatedAt != now-1000 ||
		view.SystemUpdate.NextAllowedAt == nil {
		t.Fatalf("post-update package detail: %+v %v", view.SystemUpdate, err)
	}
}

func TestWebUpgradeAllSkipReasonsAndSharedOperation(t *testing.T) {
	a, store, id := newWebAuthenticationTestApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	a.buildInfo = buildinfo.Info{Version: "v1.7.0", Commit: strings.Repeat("a", 40)}
	target := a.serverUpgradeTarget()
	now := a.now().UnixMilli()
	for _, expected := range []string{"paused", "offline", "server_local", "up_to_date", "unsupported", "upgrading"} {
		record := storage.AgentSnapshot{State: &storage.State{Epoch: 1, Sequence: 1, AgentVersion: "v1.6.1", AgentUpgradeCapable: true, AgentUpgradeV2: true}, Online: true}
		record.Agent.ID = strings.Repeat("b", 32)
		local := ""
		upgrading := false
		switch expected {
		case "paused":
			record.Agent.DisabledAt = &now
		case "offline":
			record.Online = false
		case "server_local":
			local = record.Agent.ID
		case "up_to_date":
			record.State.AgentVersion = target.Version
		case "unsupported":
			record.State.AgentUpgradeCapable = false
		case "upgrading":
			upgrading = true
		}
		if got := a.upgradeAllSkipReason(record, target, local, upgrading); got != expected {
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

func TestWebSystemUpdateSingleEndpointStatusAndErrorCodes(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	now := a.now()

	// Idle batch status responses before any batch has started.
	for _, route := range []string{"/api/v1/web/upgrade-all", "/api/v1/web/system-updates/batch"} {
		w := organizationHTTP(t, a, "GET", route, "", true, false)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"state":"idle"}` {
			t.Fatalf("GET %s idle: %d %s", route, w.Code, w.Body)
		}
		w = organizationHTTP(t, a, "POST", route+"/cancel", `{}`, true, true)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"state":"idle"}` {
			t.Fatalf("POST %s/cancel idle: %d %s", route, w.Code, w.Body)
		}
	}

	assertPost := func(agentID string, wantStatus int, wantCode string) map[string]any {
		t.Helper()
		w := organizationHTTP(t, a, "POST", webAgentPathPrefix+agentID+"/system-update", `{}`, true, true)
		if w.Code != wantStatus {
			t.Fatalf("POST system-update %s: status=%d want=%d body=%s", agentID, w.Code, wantStatus, w.Body)
		}
		var payload map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v %s", err, w.Body)
		}
		if wantCode != "" && payload["error_code"] != wantCode {
			t.Fatalf("POST system-update %s: error_code=%v want=%q body=%s", agentID, payload["error_code"], wantCode, w.Body)
		}
		return payload
	}

	// Non-existent agent -> 404 agent_not_found.
	assertPost(strings.Repeat("f", 32), http.StatusNotFound, "agent_not_found")

	// Offline agent (never reported) -> 409 offline.
	assertPost(id, http.StatusConflict, "offline")

	// Online, not allowed -> 409 not_allowed.
	report := reportFor(id, 1)
	report.SystemUpdate = protocol.SystemUpdateNeedsSetup
	if w := postReport(t, a, token, report); w.Code != http.StatusOK {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	assertPost(id, http.StatusConflict, "not_allowed")

	// Allowed, capability != available -> 409 not_available.
	if err := store.SetSystemUpdateAllowed(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	assertPost(id, http.StatusConflict, "not_available")

	// Paused agent -> 409 paused.
	if _, err := store.DisableAgent(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}
	assertPost(id, http.StatusConflict, "paused")
	if _, err := store.EnableAgent(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}

	// Available & online -> 202 with operation_id, second call -> 409 cooldown.
	report.Sequence++
	report.SystemUpdate = protocol.SystemUpdateAvailable
	if w := postReport(t, a, token, report); w.Code != http.StatusOK {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	created := assertPost(id, http.StatusAccepted, "")
	if op, _ := created["operation_id"].(string); len(op) != 32 {
		t.Fatalf("invalid operation_id: %+v", created)
	}
	blocked := assertPost(id, http.StatusConflict, "system_update_cooldown")
	_, history, err := store.ReadSystemUpdateHistory(t.Context(), id, a.now())
	if err != nil || len(history) != 1 || blocked["next_allowed_at"] != float64(history[0].RequestedAt+protocol.SystemUpdateCooldown.Milliseconds()) {
		t.Fatalf("unexpected cooldown=%+v history=%+v err=%v", blocked, history, err)
	}
	body := `{"agent_ids":["` + id + `"]}`
	w := organizationHTTP(t, a, "POST", "/api/v1/web/system-updates/batch", body, true, true)
	var batch batchStatus
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &batch) != nil || len(batch.Items) != 1 ||
		batch.FailedCount != 0 || batch.Items[0].Status != "skipped" || batch.Items[0].Reason == nil ||
		*batch.Items[0].Reason != "system_update_cooldown" || batch.Items[0].NextAllowedAt == nil ||
		float64(*batch.Items[0].NextAllowedAt) != blocked["next_allowed_at"] {
		t.Fatalf("batch cooldown: %d %s", w.Code, w.Body)
	}

	// Revoked agent -> 404 agent_not_found.
	if _, err := store.RevokeAgent(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}
	assertPost(id, http.StatusNotFound, "agent_not_found")
}

func TestUpgradeAllActiveSingleUpgradeSkippedInPreviewAndDispatch(t *testing.T) {
	a, store, id := newWebAuthenticationTestApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	a.buildInfo = buildinfo.Info{Version: "v1.7.0", Commit: strings.Repeat("a", 40)}

	report := reportFor(id, 1)
	report.AgentVersion, report.AgentUpgradeCapable, report.AgentUpgradeV2 = "v1.6.1", true, true
	if _, accepted, _, err := store.ProcessReport(t.Context(), id, report, a.now()); err != nil || !accepted {
		t.Fatalf("report: %v %v", accepted, err)
	}
	// Start an active single-agent upgrade first.
	if _, failure := a.createWebUpgrade(t.Context(), id, webUpgradeInput{}); failure != nil {
		t.Fatalf("create single upgrade: %+v", failure)
	}
	// Preview must skip this agent with skip_reason: "upgrading".
	w := organizationHTTP(t, a, "GET", "/api/v1/web/upgrade-all/preview", "", true, false)
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	var preview upgradePreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if len(preview.Items) != 1 || preview.Items[0].Action != "skip" || preview.Items[0].SkipReason == nil || *preview.Items[0].SkipReason != "upgrading" {
		t.Fatalf("preview items: %+v", preview.Items)
	}
	// Dispatch path encountering operation_conflict must return skipped/upgrading and not increment failed_count.
	result := a.runBatchUpgrade(t.Context(), id)
	if result.status != "skipped" || result.reason == nil || *result.reason != "upgrading" {
		t.Fatalf("runBatchUpgrade conflict: %+v", result)
	}
	batch, ok := a.batches.start(a.shutdown, a.now, batchStatus{
		BatchID: "conflict-batch", Kind: batchUpgradeAll, TargetVersion: "v1.7.0",
		Items: []batchItem{{AgentID: id, Name: "agent", Status: "queued"}},
	}, a.runBatchUpgrade)
	if !ok {
		t.Fatal("failed to start batch")
	}
	finished := awaitBatchState(t, &a.batches, batchUpgradeAll, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if finished.BatchID != batch.BatchID || finished.FailedCount != 0 || finished.Items[0].Status != "skipped" ||
		finished.Items[0].Reason == nil || *finished.Items[0].Reason != "upgrading" {
		t.Fatalf("unexpected conflict batch result: %+v", finished)
	}
}

func TestBatchUpgradeTimeoutReleasesSlotsAndUnblocksFutureBatches(t *testing.T) {
	a, store, id1 := newWebAuthenticationTestApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	a.buildInfo = buildinfo.Info{Version: "v1.7.0", Commit: strings.Repeat("a", 40)}
	a.batchUpgradeTimeout = 80 * time.Millisecond
	a.batchSystemUpdateTimeout = 80 * time.Millisecond
	a.batchPollInterval = 10 * time.Millisecond

	id2, id3 := strings.Repeat("2", 32), strings.Repeat("3", 32)
	if err := store.AddAgent(t.Context(), id2, "agent-two", []byte("hash-two"), a.now()); err != nil {
		t.Fatal(err)
	}
	if err := store.AddAgent(t.Context(), id3, "agent-three", []byte("hash-three"), a.now()); err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{id1, id2, id3} {
		report := reportFor(agentID, 1)
		report.AgentVersion, report.AgentUpgradeCapable, report.AgentUpgradeV2 = "v1.6.1", true, true
		report.SystemUpdate = protocol.SystemUpdateAvailable
		if _, accepted, _, err := store.ProcessReport(t.Context(), agentID, report, a.now()); err != nil || !accepted {
			t.Fatalf("report %s: %v %v", agentID, accepted, err)
		}
		if err := store.SetSystemUpdateAllowed(t.Context(), agentID, true); err != nil {
			t.Fatal(err)
		}
	}

	// Start upgrade-all across 3 agents: 2 run immediately and fill both global slots, 1 stays queued.
	w := organizationHTTP(t, a, "POST", "/api/v1/web/upgrade-all", `{}`, true, true)
	if w.Code != http.StatusAccepted {
		t.Fatalf("start upgrade-all: %d %s", w.Code, w.Body)
	}
	// Cancel while 2 upgrades are in-flight: queued 3rd item is canceled, in-flight items continue until timeout.
	w = organizationHTTP(t, a, "POST", "/api/v1/web/upgrade-all/cancel", `{}`, true, true)
	if w.Code != http.StatusOK {
		t.Fatalf("cancel upgrade-all: %d %s", w.Code, w.Body)
	}
	// Start the other batch kind (system_update) while slots are occupied by the 2 stuck upgrades.
	w = organizationHTTP(t, a, "POST", "/api/v1/web/system-updates/batch", `{"agent_ids":["`+id3+`"]}`, true, true)
	if w.Code != http.StatusAccepted {
		t.Fatalf("start system-update batch: %d %s", w.Code, w.Body)
	}

	// Once the 2 stuck upgrades hit their wait timeout, they fail with reason "timeout" and release slots.
	upgradeDone := awaitBatchState(t, &a.batches, batchUpgradeAll, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if upgradeDone.State != "canceled" || upgradeDone.FailedCount != 2 {
		t.Fatalf("upgrade batch after timeout: %+v", upgradeDone)
	}
	timedOutIDs := 0
	for _, item := range upgradeDone.Items {
		if item.Status == "failed" {
			if item.Reason == nil || *item.Reason != "timeout" {
				t.Fatalf("expected timeout reason: %+v", item)
			}
			timedOutIDs++
			// Underlying agent_upgrade_operations row must remain untouched ("requested").
			op, err := store.GetLatestUpgrade(t.Context(), item.AgentID)
			if err != nil || op == nil || op.Status != storage.UpgradeRequested {
				t.Fatalf("upgrade row modified on batch timeout: %+v err=%v", op, err)
			}
		}
	}
	if timedOutIDs != 2 {
		t.Fatalf("timedOutIDs=%d want=2 items=%+v", timedOutIDs, upgradeDone.Items)
	}

	// The other batch kind (system_update) must have been dispatched once slots freed and also finish on timeout.
	sysDone := awaitBatchState(t, &a.batches, batchSystemUpdate, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if sysDone.Items[0].Status != "failed" || sysDone.Items[0].Reason == nil || *sysDone.Items[0].Reason != "timeout" {
		t.Fatalf("system update batch did not run/timeout after slots freed: %+v", sysDone)
	}

	// Subsequent POST /api/v1/web/upgrade-all must return 202 (not 409).
	w = organizationHTTP(t, a, "POST", "/api/v1/web/upgrade-all", `{}`, true, true)
	if w.Code != http.StatusAccepted {
		t.Fatalf("second upgrade-all should succeed after timeout: %d %s", w.Code, w.Body)
	}
	secondDone := awaitBatchState(t, &a.batches, batchUpgradeAll, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if secondDone.BatchID == upgradeDone.BatchID {
		t.Fatalf("second upgrade-all reused old batch: %+v", secondDone)
	}
}

func TestUpgradeAllDrivesTerminalSucceededAndFailedStates(t *testing.T) {
	a, store, id1 := newWebAuthenticationTestApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	a.buildInfo = buildinfo.Info{Version: "v1.7.0", Commit: strings.Repeat("a", 40)}
	a.batchPollInterval = 10 * time.Millisecond

	id2 := strings.Repeat("4", 32)
	if err := store.AddAgent(t.Context(), id2, "agent-fail", []byte("hash-fail"), a.now()); err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{id1, id2} {
		report := reportFor(agentID, 1)
		report.AgentVersion, report.AgentUpgradeCapable, report.AgentUpgradeV2 = "v1.6.1", true, true
		if _, accepted, _, err := store.ProcessReport(t.Context(), agentID, report, a.now()); err != nil || !accepted {
			t.Fatalf("report %s: %v %v", agentID, accepted, err)
		}
	}

	w := organizationHTTP(t, a, "POST", "/api/v1/web/upgrade-all", `{}`, true, true)
	if w.Code != http.StatusAccepted {
		t.Fatalf("start upgrade-all: %d %s", w.Code, w.Body)
	}
	claimAndDrive := func(agentID string, succeed bool) {
		var op *storage.UpgradeOperation
		for deadline := time.Now().Add(3 * time.Second); op == nil; time.Sleep(5 * time.Millisecond) {
			var err error
			op, err = store.ClaimUpgrade(t.Context(), agentID, a.now(), 2)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("claim %s: op=%+v err=%v", agentID, op, err)
			}
		}
		if succeed {
			for _, st := range []storage.UpgradeStatus{
				storage.UpgradeDownloading, storage.UpgradeVerifying, storage.UpgradeStaging,
				storage.UpgradeInstalling, storage.UpgradeRestarting, storage.UpgradeHealthCheck, storage.UpgradeSucceeded,
			} {
				if _, err := store.UpdateUpgradeStatus(t.Context(), agentID, op.OperationID, st, "", "", a.now()); err != nil {
					t.Fatalf("transition %s -> %s: %v", agentID, st, err)
				}
			}
		} else {
			if _, err := store.UpdateUpgradeStatus(t.Context(), agentID, op.OperationID, storage.UpgradeFailed, "download_failed", "network error", a.now()); err != nil {
				t.Fatalf("fail %s: %v", agentID, err)
			}
		}
	}
	claimAndDrive(id1, true)
	claimAndDrive(id2, false)

	finished := awaitBatchState(t, &a.batches, batchUpgradeAll, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if finished.State != "finished" || finished.FailedCount != 1 {
		t.Fatalf("finished batch: %+v", finished)
	}
	seen := map[string]batchItem{}
	for _, item := range finished.Items {
		seen[item.AgentID] = item
	}
	if seen[id1].Status != "succeeded" || seen[id1].Reason != nil {
		t.Fatalf("agent 1 unexpected: %+v", seen[id1])
	}
	if seen[id2].Status != "failed" || seen[id2].Reason == nil || *seen[id2].Reason != "download_failed" {
		t.Fatalf("agent 2 unexpected: %+v", seen[id2])
	}
}
