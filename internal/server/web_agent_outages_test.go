package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestAgentOutagesAPIAndPreviousExitHeader(t *testing.T) {
	app, store, id, token := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	now := time.Now().Add(time.Second)
	app.now = func() time.Time { return now }
	path := webAgentPathPrefix + id + "/outages"

	get := func(url string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, url, nil)
		addTestWebSession(t, app, request)
		response := httptest.NewRecorder()
		app.Handler().ServeHTTP(response, request)
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("cache headers: %v", response.Header())
		}
		return response
	}
	unsigned := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = app.webAuth.publicOrigin.Host
	app.Handler().ServeHTTP(unsigned, request)
	if unsigned.Code != http.StatusUnauthorized {
		t.Fatalf("without login status=%d", unsigned.Code)
	}
	for _, tc := range []struct {
		path string
		want int
	}{
		{path + "?window=30d", 400},
		{webAgentPathPrefix + "not-an-id/outages", 400},
		{webAgentPathPrefix + fmt.Sprintf("%%%02x", id[0]) + id[1:] + "/outages", 400},
		{webAgentPathPrefix + strings.Repeat("f", 32) + "/outages", 404},
	} {
		if response := get(tc.path); response.Code != tc.want {
			t.Fatalf("%s status=%d body=%s", tc.path, response.Code, response.Body.String())
		}
	}
	first := reportFor(id, 1)
	first.CollectedAt = now.UnixMilli()
	if response := postReport(t, app, token, first); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	send := func(report protocol.Report, values []string) {
		t.Helper()
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		for _, value := range values {
			req.Header.Add(protocol.AgentPreviousExitHeader, value)
		}
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("report status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	for i, tc := range []struct {
		values []string
		reason string
	}{
		{[]string{protocol.AgentExitClean}, "shutdown"},
		{[]string{protocol.AgentExitUnclean}, "power_loss"},
		{[]string{"unknown"}, "host_reboot"},
		{[]string{protocol.AgentExitClean, protocol.AgentExitClean}, "host_reboot"},
	} {
		now = now.Add(3 * time.Minute)
		next := reportFor(id, 1)
		next.Epoch = uint64(i + 2)
		next.SessionID = fmt.Sprintf("session-%d", i+2)
		next.BootID = fmt.Sprintf("boot-%d", i+2)
		next.CollectedAt = now.UnixMilli()
		send(next, tc.values)
		response := get(path)
		var out storage.AgentOutages
		if err := json.Unmarshal(response.Body.Bytes(), &out); response.Code != 200 || err != nil ||
			out.Count != i+1 || len(out.Details) != i+1 || out.Details[0].Reason != tc.reason {
			t.Fatalf("outages status=%d body=%s err=%v", response.Code, response.Body.String(), err)
		}
	}

	// A later network outage within the same Agent session must not be misclassified
	// as shutdown or power_loss even if the header is still present.
	now = now.Add(3 * time.Minute)
	same := reportFor(id, 2)
	same.Epoch = 5
	same.SessionID = "session-5"
	same.BootID = "boot-5"
	same.CollectedAt = now.UnixMilli()
	send(same, []string{protocol.AgentExitUnclean})
	response := get(path)
	var out storage.AgentOutages
	if err := json.Unmarshal(response.Body.Bytes(), &out); response.Code != 200 || err != nil ||
		out.Count != 5 || len(out.Details) != 5 || out.Details[0].Reason != "network" {
		t.Fatalf("same-session outage status=%d body=%s err=%v", response.Code, response.Body.String(), err)
	}
}

func TestPresenceTrackingRetriesAfterInitialFailure(t *testing.T) {
	app, store, id, token := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	now := t0
	app.now = func() time.Time { return now }

	// Seed an Agent report right before the prior Server stopped, and a prior Server run.
	first := reportFor(id, 1)
	first.Uptime = 3600
	first.CollectedAt = t0.Add(-2*time.Minute - 10*time.Second).UnixMilli()
	now = t0.Add(-2*time.Minute - 10*time.Second)
	if response := postReport(t, app, token, first); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	priorID, err := store.StartServerRun(t.Context(), t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TouchServerRun(t.Context(), priorID, t0.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	now = t0
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := app.StartPresenceTracking(canceled); err == nil {
		t.Fatal("expected initial StartPresenceTracking with canceled context to fail")
	}
	if app.currentServerRunID() != 0 {
		t.Fatalf("serverRunID=%d after failure, want 0", app.currentServerRunID())
	}

	// Retry 20 seconds later: must succeed and preserve original start time t0.
	now = t0.Add(20 * time.Second)
	lastHeartbeat := t0
	app.maintainServerRun(t.Context(), now, &lastHeartbeat)
	if app.currentServerRunID() == 0 {
		t.Fatal("expected maintainServerRun retry to record server run")
	}
	// Agent reconnecting at t0+25s must be attributed to panel_stopped.
	now = t0.Add(25 * time.Second)
	second := reportFor(id, 2)
	second.Uptime = 3755
	second.CollectedAt = now.UnixMilli()
	if response := postReport(t, app, token, second); response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	out, err := store.AgentOutages(t.Context(), id, now.Add(time.Second))
	if err != nil || out.PanelCount != 1 || out.Count != 0 {
		t.Fatalf("outages after retried start: %+v err=%v", out, err)
	}

	now = t0.Add(2 * time.Minute)
	app.maintainServerRun(t.Context(), now, &lastHeartbeat)
	now = t0.Add(2*time.Minute + 15*time.Second)
	app.FinishPresenceTracking()
}
