package server

import (
	"bytes"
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
		next := reportFor(id, uint64(i+2))
		next.CollectedAt = now.UnixMilli()
		body, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		for _, value := range tc.values {
			req.Header.Add(protocol.AgentPreviousExitHeader, value)
		}
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("report status=%d body=%s", rec.Code, rec.Body.String())
		}
		response := get(path)
		var out storage.AgentOutages
		if err := json.Unmarshal(response.Body.Bytes(), &out); response.Code != 200 || err != nil ||
			out.Count != i+1 || len(out.Details) != i+1 || out.Details[0].Reason != tc.reason {
			t.Fatalf("outages status=%d body=%s err=%v", response.Code, response.Body.String(), err)
		}
	}
}
