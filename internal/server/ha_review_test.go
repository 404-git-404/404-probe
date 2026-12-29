package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/storage"
)

func TestHAWebEndpointsAndErrorShapes(t *testing.T) {
	store, err := storage.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	app, err := NewApp(store, 30*time.Second, nil, WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	}))
	if err != nil {
		t.Fatal(err)
	}

	// Non-HA mode: /api/v1/ha/ping returns 404 with Cache-Control: no-store.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ha/ping", nil)
	res := httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusNotFound || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("non-HA ping: status=%d cache=%q", res.Code, res.Header().Get("Cache-Control"))
	}

	// Unauthenticated GET /api/v1/web/ha returns 401.
	req = httptest.NewRequest(http.MethodGet, "https://probe.test/api/v1/web/ha", nil)
	res = httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/web/ha: status=%d", res.Code)
	}

	// Authenticated GET /api/v1/web/ha returns {"enabled":false}.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/web/ha", nil)
	addTestWebSession(t, app, req)
	res = httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /api/v1/web/ha: status=%d cache=%q body=%s", res.Code, res.Header().Get("Cache-Control"), res.Body.String())
	}
	var disabled map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &disabled); err != nil || len(disabled) != 1 || disabled["enabled"] != false {
		t.Fatalf("unexpected non-HA body: %s", res.Body.String())
	}

	// PUT /api/v1/web/ha/settings without CSRF returns 403.
	req = httptest.NewRequest(http.MethodPut, "https://probe.test/api/v1/web/ha/settings", bytes.NewBufferString(`{"auto_failover":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://probe.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	addTestWebSession(t, app, req)
	req.Header.Del("X-CSRF-Token")
	res = httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("PUT without CSRF: status=%d", res.Code)
	}

	// PUT /api/v1/web/ha/settings in non-HA mode returns 404 structured error object (error.message).
	req = httptest.NewRequest(http.MethodPut, "https://probe.test/api/v1/web/ha/settings", bytes.NewBufferString(`{"auto_failover":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://probe.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	session := addTestWebSession(t, app, req)
	req.Header.Set("X-CSRF-Token", session.csrfToken)
	res = httptest.NewRecorder()
	app.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("non-HA PUT settings: status=%d body=%s", res.Code, res.Body.String())
	}
	var errBody struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &errBody); err != nil || errBody.Error.Code != "ha_disabled" || errBody.Error.Message == "" {
		t.Fatalf("expected structured job error body, got %s", res.Body.String())
	}

	// In HA mode, POST /api/v1/web/backup/restore returns 409 structured error with exact Chinese message.
	haApp, err := NewApp(store, 30*time.Second, nil,
		WithWebAuthentication(WebAuthenticationConfig{PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test"}),
		WithHAAuthority(&ha.Authority{}),
	)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "https://probe.test/api/v1/web/backup/restore", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://probe.test")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	haSession := addTestWebSession(t, haApp, req)
	req.Header.Set("X-CSRF-Token", haSession.csrfToken)
	res = httptest.NewRecorder()
	haApp.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("HA restore: status=%d body=%s", res.Code, res.Body.String())
	}
	errBody = struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{}
	if err := json.Unmarshal(res.Body.Bytes(), &errBody); err != nil ||
		errBody.Error.Code != "ha_restore_disabled" || errBody.Error.Message != "主备模式下不能在面板恢复备份" {
		t.Fatalf("HA restore error shape mismatch: %s", res.Body.String())
	}
}

type nestedUnwrapWriter struct{ http.ResponseWriter }

func (w nestedUnwrapWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestTransportWriterUnwrapsNestedWrappers(t *testing.T) {
	base := httptest.NewRecorder()
	wrapped := &trafficWriter{ResponseWriter: nestedUnwrapWriter{ResponseWriter: base}}
	if got := transportWriter(wrapped); got != base {
		t.Fatalf("transportWriter returned %T, want base %T", got, base)
	}
}
