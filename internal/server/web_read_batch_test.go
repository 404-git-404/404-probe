package server

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func webBatchTestURL(paths ...string) string {
	q := url.Values{"p": paths}
	return "/api/v1/web/batch?" + q.Encode()
}

func TestWebReadBatch(t *testing.T) {
	a, store, id, _ := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	now := time.Now()
	a.now = func() time.Time { return now }
	base := webAgentPathPrefix + id
	paths := []string{
		base + "/resources/history?hours=24",
		base + "/network-quality/v3/history?target_id=" + strings.Repeat("1", 32) + "&view=1day",
		base + "/network-quality/v4/config",
		base + "/network-quality/v5/card?family=ipv4",
		base + "/network-quality/v5/card?family=invalid",
	}
	handler := a.Handler()
	r := httptest.NewRequest(http.MethodGet, webBatchTestURL(paths...), nil)
	addTestWebSession(t, a, r)
	r.Header.Set("Accept-Encoding", "br, gzip;q=0.75")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" ||
		w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d headers=%v", w.Code, w.Header())
	}
	gz, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var results []webBatchResult
	if err := json.NewDecoder(gz).Decode(&results); err != nil || len(results) != len(paths) {
		t.Fatalf("decoded %d items: %v", len(results), err)
	}
	for i, path := range paths {
		direct := webAgentResponse(t, a, http.MethodGet, path)
		var actual, expected any
		if err := json.Unmarshal(results[i].Body, &actual); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(direct.Body.Bytes(), &expected); err != nil {
			t.Fatal(err)
		}
		actualJSON, _ := json.Marshal(actual)
		expectedJSON, _ := json.Marshal(expected)
		if results[i].Status != direct.Code || string(actualJSON) != string(expectedJSON) {
			t.Fatalf("item %d = %d %s, want %d %s", i, results[i].Status, actualJSON, direct.Code, expectedJSON)
		}
	}
}

func TestWebReadBatchRequestValidation(t *testing.T) {
	a, store, id, _ := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	base := webAgentPathPrefix + id
	valid := base + "/resources/history?hours=24"
	forty := make([]string, 40)
	for i := range forty {
		forty[i] = base + "/network-quality/v3/history?target_id=" + fmt.Sprintf("%032x", i) + "&view=1day"
	}
	handler := a.Handler()
	for _, tc := range []struct {
		name, endpoint string
		status         int
		body           io.Reader
		authenticated  bool
	}{
		{"unauthenticated", webBatchTestURL(valid), 401, nil, false},
		{"bare", "/api/v1/web/batch", 400, nil, true},
		{"unexpected outer key", webBatchTestURL(valid) + "&other=1", 400, nil, true},
		{"request body", webBatchTestURL(valid), 400, strings.NewReader("body"), true},
		{"40 paths", webBatchTestURL(forty...), 200, nil, true},
		{"41 paths", webBatchTestURL(append(forty, valid)...), 400, nil, true},
		{"different hours", webBatchTestURL(base + "/resources/history?hours=1"), 400, nil, true},
		{"different view", webBatchTestURL(base + "/network-quality/v3/history?target_id=1&view=1hour"), 400, nil, true},
		{"duplicate hours", webBatchTestURL(valid + "&hours=24"), 400, nil, true},
		{"nested batch", webBatchTestURL(webBatchTestURL(valid)), 400, nil, true},
		{"unlisted endpoint", webBatchTestURL(valid, base+"/system-update"), 400, nil, true},
		{"absolute URL", webBatchTestURL("https://example.test" + valid), 400, nil, true},
		{"fragment", webBatchTestURL(valid + "#notes"), 400, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.endpoint, tc.body)
			r.Host = a.webAuth.publicOrigin.Host
			if tc.authenticated {
				addTestWebSession(t, a, r)
			}
			r.Header.Set("Accept-Encoding", "gzip;q=0")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status || w.Header().Get("Content-Encoding") != "" {
				t.Fatalf("status=%d encoding=%q result=%s", w.Code, w.Header().Get("Content-Encoding"), w.Body)
			}
		})
	}
}

// Forty slow reads with four workers need twenty seconds. The browser gives up
// after ten, so the reply has to leave earlier with whatever has been read.
func TestWebReadBatchAnswersBeforeTheBrowserGivesUp(t *testing.T) {
	a, store, id, _ := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	now := time.Now()
	var slow atomic.Bool
	var reading atomic.Int32
	a.now = func() time.Time {
		if slow.Load() {
			reading.Add(1)
			defer reading.Add(-1)
			time.Sleep(2 * time.Second)
		}
		return now
	}
	base := webAgentPathPrefix + id
	paths := make([]string, 40)
	for i := range paths {
		paths[i] = base + "/resources/history?hours=24"
		if i%2 == 1 {
			paths[i] = base + "/network-quality/v5/card?family=ipv4"
		}
	}
	handler := a.Handler()
	r := httptest.NewRequest(http.MethodGet, webBatchTestURL(paths...), nil)
	addTestWebSession(t, a, r)
	w := httptest.NewRecorder()
	slow.Store(true)
	started := time.Now()
	handler.ServeHTTP(w, r)
	elapsed := time.Since(started)
	slow.Store(false)
	if n := reading.Load(); n != 0 {
		t.Fatalf("%d reads still running after the reply", n)
	}
	var results []webBatchResult
	if err := json.Unmarshal(w.Body.Bytes(), &results); w.Code != http.StatusOK || err != nil || len(results) != len(paths) {
		t.Fatalf("status=%d items=%d err=%v", w.Code, len(results), err)
	}
	read, unread := 0, 0
	for i, result := range results {
		switch {
		case result.Status == http.StatusOK:
			read++
		case result.Status == http.StatusServiceUnavailable && strings.Contains(string(result.Body), `"code":"retryable"`):
			unread++
		default:
			t.Fatalf("item %d = %d %s", i, result.Status, result.Body)
		}
	}
	// Sign-in also asks for the time once, hence the slack above the limit.
	if elapsed > 16*time.Second || read == 0 || unread == 0 {
		t.Fatalf("elapsed=%v read=%d unread=%d", elapsed, read, unread)
	}
}
