package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func TestAgentReattachTokenLifecycle(t *testing.T) {
	app, store, id, oldCredential := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	app.now = func() time.Time { return now }
	original := reportFor(id, 1)
	original.AgentVersion = "v1.8.0"
	original.DiskStalls = []protocol.DiskStall{{Device: "sda", StartedAt: now.UnixMilli()}}
	if w := postReport(t, app, oldCredential, original); w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
		t.Fatalf("original report: %d %s", w.Code, w.Body)
	}

	issue := func() (string, int64) {
		t.Helper()
		token, expiry, err := store.CreateAgentReattachToken(ctx, id, now)
		if err != nil || expiry != now.Add(24*time.Hour).UnixMilli() {
			t.Fatalf("issue reattach token: expiry=%d err=%v", expiry, err)
		}
		return token, expiry
	}
	redeem := func(token string, status int, code string) string {
		t.Helper()
		body, err := json.Marshal(map[string]string{"token": token})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/reattach", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, req)
		if w.Code != status || code != "" && jobErrorCode(t, w) != code {
			t.Fatalf("redeem status=%d, want %d / %s", w.Code, status, code)
		}
		if status != http.StatusOK {
			return ""
		}
		var result struct {
			ID         string `json:"agent_id"`
			Credential string `json:"agent_token"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.ID != id || result.Credential == "" || result.Credential == oldCredential {
			t.Fatalf("redeem did not return a new credential for the same ID: %v", err)
		}
		return result.Credential
	}

	expired, expiry := issue()
	now = time.UnixMilli(expiry)
	redeem(expired, http.StatusGone, "reattach_expired")

	voided, _ := issue()
	w := organizationHTTP(t, app, http.MethodDelete, webAgentPathPrefix+id+"/reattach", "", true, true)
	if w.Code != http.StatusNoContent {
		t.Fatalf("void reattach token: %d %s", w.Code, w.Body)
	}
	redeem(voided, http.StatusGone, "reattach_revoked")

	superseded, _ := issue()
	token, _ := issue()
	redeem(superseded, http.StatusGone, "reattach_revoked")
	credential := redeem(token, http.StatusOK, "")
	redeem(token, http.StatusConflict, "reattach_used")
	if w := postReport(t, app, oldCredential, original); w.Code != http.StatusUnauthorized || jobErrorCode(t, w) != "agent_reattached" {
		t.Fatalf("old credential: %d %s", w.Code, w.Body)
	}
	snapshot, err := store.GetAgentSnapshot(ctx, id, now, app.offlineTimeout)
	if err != nil || snapshot.Agent.ID != id || snapshot.Agent.Name != "test" || snapshot.State != nil {
		t.Fatalf("same ID and name must survive reattach with fresh runtime state: %+v %v", snapshot, err)
	}
	alerts, err := store.ReadDiskAlerts(ctx, id, now)
	if got := alerts[id]; err != nil || len(got.Active) != 0 || got.Last != nil || got.Count30d != 1 {
		t.Fatalf("reattach should close and acknowledge old events while retaining history: %+v %v", got, err)
	}
	fresh := reportFor(id, 1)
	fresh.Epoch, fresh.SessionID, fresh.AgentVersion = 2, "reattached", "v1.8.0"
	if w := postReport(t, app, credential, fresh); w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
		t.Fatalf("new credential report: %d %s", w.Code, w.Body)
	}
}

func TestDashboardServerLocalMatchesLatestMachineID(t *testing.T) {
	app, store, firstID, firstToken := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	ctx, now := t.Context(), time.Now()
	app.now = func() time.Time { return now }
	secondID, legacyID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	const secondToken = "second-fixture-token"
	if err := store.AddAgent(ctx, secondID, "second", auth.Hash(secondToken), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RegisterServerLocalAgent(ctx, legacyID, "legacy local", auth.Hash("legacy-fixture-token"), now); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("c", 64)
	store.SetServerMachineIDHash(hash)

	check := func(want string, matches int) {
		t.Helper()
		if got, count, err := store.ServerLocalMatch(ctx); err != nil || got != want || count != matches {
			t.Fatalf("match=%q count=%d err=%v, want %q count=%d", got, count, err, want, matches)
		}
		var dashboard dashboardResponse
		w := organizationHTTP(t, app, http.MethodGet, "/api/v1/web/dashboard", "", true, false)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &dashboard) != nil || len(dashboard.Items) != 3 {
			t.Fatalf("dashboard: %d %s", w.Code, w.Body)
		}
		for _, row := range dashboard.Items {
			if row.ServerLocal != (row.AgentID == want) {
				t.Fatalf("unexpected Server badge for %q", row.AgentID)
			}
			if row.ServerLocal && matches > 0 && (len(row.DiskAlert.Active) != 1 || !row.DiskAlert.Active[0].Root) {
				t.Fatalf("matched device root alert: %+v", row.DiskAlert)
			}
		}
	}
	reportMatch := func(id, token string, seq uint64) {
		t.Helper()
		report := reportFor(id, seq)
		report.CollectedAt, report.MachineIDHash = now.UnixMilli(), hash
		if seq == 1 {
			hw := &protocol.HardwareInfo{Details: &protocol.HardwareDetails{PhysicalDisks: []protocol.PhysicalDisk{
				{Device: "sda", Volumes: []protocol.DiskVolume{{Mounts: []string{"/"}}}},
			}}}
			report.Hardware = &protocol.HardwareReport{Digest: hw.Digest(), Payload: hw}
			report.DiskStalls = []protocol.DiskStall{{Device: "sda", StartedAt: now.UnixMilli()}}
		}
		if w := postReport(t, app, token, report); w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
			t.Fatalf("machine-ID report: %d %s", w.Code, w.Body)
		}
	}
	check(legacyID, 0)
	reportMatch(firstID, firstToken, 1)
	check(firstID, 1)
	reportMatch(secondID, secondToken, 1)
	check(secondID, 2)
	reportMatch(firstID, firstToken, 2)
	check(firstID, 2)
}

// After a takeover the other machine's Server opens the same data, and the
// Server badge moves to the local Agent of that machine.
func TestServerBadgeFollowsTheMachineServing(t *testing.T) {
	app, store, firstID, firstToken := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	ctx, now := t.Context(), time.Now()
	app.now = func() time.Time { return now }
	secondID := strings.Repeat("a", 32)
	const secondToken = "second-fixture-token"
	if err := store.AddAgent(ctx, secondID, "second", auth.Hash(secondToken), now); err != nil {
		t.Fatal(err)
	}
	first, second := strings.Repeat("c", 64), strings.Repeat("d", 64)
	store.SetServerMachineIDHash(first)
	for id, device := range map[string][2]string{firstID: {firstToken, first}, secondID: {secondToken, second}} {
		report := reportFor(id, 1)
		report.CollectedAt, report.MachineIDHash = now.UnixMilli(), device[1]
		if w := postReport(t, app, device[0], report); w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
			t.Fatalf("report: %d %s", w.Code, w.Body)
		}
	}
	for _, step := range []struct{ machine, agent string }{{first, firstID}, {second, secondID}, {first, firstID}} {
		store.SetServerMachineIDHash(step.machine)
		if got, count, err := store.ServerLocalMatch(ctx); err != nil || got != step.agent || count != 1 {
			t.Fatalf("match=%q count=%d err=%v, want %q", got, count, err, step.agent)
		}
	}
}
