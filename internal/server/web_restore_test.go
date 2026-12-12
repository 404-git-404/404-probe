package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"404-probe/internal/backup"
	"filippo.io/age"
)

type restorePanicBody string

func (b restorePanicBody) Read([]byte) (int, error) { panic(string(b)) }
func (restorePanicBody) Close() error               { return nil }

func TestRestoreAPIAuthenticationErrorsAndPrivateKeyLogs(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	plain, session, err := app.webAuth.createSessionForTarget(app.now(), app.webAuth.publicOrigin.String(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: app.webAuth.sessionCookieName(), Value: plain}
	var logs bytes.Buffer
	app.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	key, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	const restorePath = "/api/v1/web/backup/restore"
	for _, suffix := range []string{"/restore/status", "/objects"} {
		if w := webRequest(app, "GET", "/api/v1/web/backup"+suffix, nil, nil); w.Code != 401 {
			t.Fatalf("unauthenticated %s: HTTP %d", suffix, w.Code)
		}
	}
	if w := webRequest(app, "GET", restorePath+"/status", nil, cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "\"state\":\"idle\"") {
		t.Fatalf("idle status: HTTP %d", w.Code)
	}
	if w := webRequest(app, "GET", "/api/v1/web/backup/objects", nil, cookie); w.Code != 400 {
		t.Fatalf("R2 not configured: HTTP %d", w.Code)
	}
	for _, tt := range []struct {
		name, body, csrf, code string
		want                   int
	}{
		{"without CSRF", "{}", "", "forbidden", 403},
		{"invalid key", `{"object":"o","private_key":"` + key.String() + `broken"}`, session.csrfToken, "invalid_private_key", 400},
		{"invalid JSON", `{"private_key":"` + key.String() + `"`, session.csrfToken, "invalid_request", 400},
		{"too large", `{"private_key":"` + key.String() + strings.Repeat(" ", 8192) + `"}`, session.csrfToken, "request_too_large", 413},
		{"valid key", `{"object":"snapshot","private_key":"` + key.String() + `"}`, session.csrfToken, "restore_unsupported", 503},
		{"panic", "", session.csrfToken, "r2_error", 500},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, restorePath, strings.NewReader(tt.body))
			r.Host = app.webAuth.publicOrigin.Host
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", app.webAuth.publicOrigin.String())
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.Header.Set("X-CSRF-Token", tt.csrf)
			r.AddCookie(cookie)
			if tt.name == "panic" {
				r.Body = restorePanicBody(key.String())
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want || !strings.Contains(w.Body.String(), tt.code) {
				var result struct {
					Error struct{ Code string }
				}
				_ = json.Unmarshal(w.Body.Bytes(), &result)
				t.Fatalf("HTTP %d code=%q, want %d %s", w.Code, result.Error.Code, tt.want, tt.code)
			}
			if strings.Contains(w.Body.String(), key.String()) || strings.Contains(logs.String(), key.String()) {
				t.Fatal("age private key appeared in the response or application log")
			}
		})
	}
}

func TestRestoreRequestErrorCodes(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code string
		want int
	}{
		{backup.ErrRestoreObject, "object_not_found", 404},
		{backup.ErrRestoreRunning, "restore_running", 409},
		{backup.ErrUpgradePending, "upgrade_pending", 409},
		{backup.ErrRestoreLowSpace, "low_space", 507},
		{backup.ErrR2NotConfigured, "r2_not_configured", 400},
	} {
		w := httptest.NewRecorder()
		writeRestoreError(w, tt.err)
		if w.Code != tt.want || !strings.Contains(w.Body.String(), `"`+tt.code+`"`) {
			t.Fatalf("response=%d %s", w.Code, w.Body)
		}
	}
}

func TestRestoreOutcomePublicResponseAndRateLimit(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	now := time.Unix(1_800_000_000, 0)
	app.now = func() time.Time { return now }
	call := func(peer, forwarded string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/web/backup/restore/outcome", nil)
		r.Host = app.webAuth.publicOrigin.Host
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("outcome response: HTTP %d, headers %v, %q", w.Code, w.Header(), w.Body.String())
		}
		if want == http.StatusTooManyRequests {
			if w.Header().Get("Retry-After") != "1" || w.Body.Len() != 0 {
				t.Fatal("rate-limited request returned an outcome")
			}
		} else if got := strings.TrimSpace(w.Body.String()); got != `{"state":"none"}` {
			t.Fatalf("outcome exposed additional fields: %s", got)
		}
	}
	call("192.0.2.8:1111", "", http.StatusOK)
	call("[::ffff:192.0.2.8]:2222", "", http.StatusOK)
	call("192.0.2.8:3333", "198.51.100.9", http.StatusTooManyRequests)
	call("[2001:db8::8]:3333", "", http.StatusOK)
	now = now.Add(time.Second - time.Millisecond)
	call("192.0.2.8:4444", "", http.StatusTooManyRequests)
	now = now.Add(time.Millisecond)
	call("192.0.2.8:5555", "", http.StatusOK)
}
