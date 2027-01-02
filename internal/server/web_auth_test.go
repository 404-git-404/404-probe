package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/storage"
)

var webLoginTokenPattern = regexp.MustCompile(`name="csrf_token" value="([A-Za-z0-9_-]+)"`)

func newWebAuthenticationTestApp(t *testing.T) (*App, *storage.Store, string) {
	t.Helper()
	app, store, agentID, _ := testApp(t)
	now := time.Unix(1_800_000_000, 0)
	app.now = func() time.Time { return now }
	return app, store, agentID
}

func webLoginPage(t *testing.T, app *App) (*http.Cookie, string, *httptest.ResponseRecorder) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/login", nil)
	request.Host = app.webAuth.publicOrigin.Host
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("login page status=%d body=%s", response.Code, response.Body.String())
	}
	match := webLoginTokenPattern.FindStringSubmatch(response.Body.String())
	if len(match) != 2 || !validWebToken(match[1]) {
		t.Fatalf("missing login token: %s", response.Body.String())
	}
	var loginCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == app.webAuth.loginCookieName() {
			loginCookie = cookie
		}
	}
	if loginCookie == nil || loginCookie.Value != match[1] {
		t.Fatalf("login cookie=%v token=%q", loginCookie, match[1])
	}
	return loginCookie, match[1], response
}

func postWebLogin(t *testing.T, app *App, password, origin string) *httptest.ResponseRecorder {
	t.Helper()
	loginCookie, token, _ := webLoginPage(t, app)
	form := url.Values{"csrf_token": {token}, "password": {password}}
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	request.Host = app.webAuth.publicOrigin.Host
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", origin)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.AddCookie(loginCookie)
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	return response
}

func sessionCookieFromResponse(t *testing.T, app *App, response *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == app.webAuth.sessionCookieName() && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("missing session cookie: %v", response.Header().Values("Set-Cookie"))
	return nil
}

func webRequest(app *App, method, path string, body io.Reader, cookie *http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, body)
	if app.webAuth != nil {
		request.Host = app.webAuth.publicOrigin.Host
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	return response
}

func TestWebAuthenticationDisabledIsFailClosed(t *testing.T) {
	store, err := storage.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app, err := NewApp(store, 30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/login", "/api/v1/agents", "/api/v1/web/agents", "/api/v1/web/schedules", "/api/v1/web/jobs", "/api/v1/web/events"} {
		response := webRequest(app, http.MethodGet, path, nil, nil)
		if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("path=%s status=%d cache=%q", path, response.Code, response.Header().Get("Cache-Control"))
		}
	}
}

func TestWebLoginPagePreservesSameOriginForFormSubmission(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()

	_, _, response := webLoginPage(t, app)
	if policy := response.Header().Get("Referrer-Policy"); policy != "same-origin" {
		t.Fatalf("Referrer-Policy=%q want same-origin", policy)
	}
}

func TestWebLoginThemeBootstrapIsPublicOnlyForAllowedTarget(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	_, _, page := webLoginPage(t, app)
	html := page.Body.String()
	boot := strings.Index(html, `<script src="/theme.js"></script>`)
	if boot < 0 || boot > strings.Index(html, `<link rel="stylesheet"`) {
		t.Fatal("login theme must resolve synchronously before CSS")
	}
	for _, host := range []string{app.webAuth.publicOrigin.Host, "untrusted.invalid"} {
		r := httptest.NewRequest(http.MethodGet, "/theme.js", nil)
		r.Host = host
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, r)
		if host == app.webAuth.publicOrigin.Host {
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "404-probe.theme.v1") || len(w.Result().Cookies()) != 0 {
				t.Fatalf("unauthenticated appearance bootstrap status=%d", w.Code)
			}
		} else if w.Code != http.StatusForbidden {
			t.Fatalf("untrusted theme target status=%d", w.Code)
		}
	}
}

func TestHomeScreenAssetsArePublicAtTheConfiguredOrigin(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	_, _, page := webLoginPage(t, app)
	for _, tag := range []string{`rel="manifest" href="/manifest.webmanifest"`, `rel="apple-touch-icon"`, `name="apple-mobile-web-app-capable" content="yes"`} {
		if !strings.Contains(page.Body.String(), tag) {
			t.Errorf("login page missing %s", tag)
		}
	}
	for path, mime := range map[string]string{
		"/manifest.webmanifest": "application/manifest+json",
		"/icons/icon-180.png":   "image/png",
		"/icons/icon-192.png":   "image/png",
		"/icons/icon-512.png":   "image/png",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			got := webRequest(app, method, path, nil, nil)
			if got.Code != http.StatusOK || got.Header().Get("Content-Type") != mime {
				t.Errorf("%s %s: status %d, mime %q", method, path, got.Code, got.Header().Get("Content-Type"))
			}
		}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Host = "untrusted.invalid"
		rejected := httptest.NewRecorder()
		app.Handler().ServeHTTP(rejected, request)
		if rejected.Code != http.StatusForbidden {
			t.Errorf("untrusted request for %s: status %d", path, rejected.Code)
		}
	}
	for _, path := range []string{"/icons/", "/icons/extra.png", "/other.webmanifest"} {
		if got := webRequest(app, http.MethodGet, path, nil, nil); got.Code != http.StatusSeeOther {
			t.Errorf("%s: status %d", path, got.Code)
		}
	}
}

func TestWebRootRedirectContractAndStaleSessionRecovery(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	root := webRequest(app, http.MethodGet, "/", nil, nil)
	if root.Code != http.StatusSeeOther || root.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous root status=%d location=%q", root.Code, root.Header().Get("Location"))
	}
	login := webRequest(app, http.MethodGet, "/login", nil, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("follow login status=%d", login.Code)
	}
	authenticated := postWebLogin(t, app, "test-password", "https://probe.test")
	cookie := sessionCookieFromResponse(t, app, authenticated)
	dashboard := webRequest(app, http.MethodGet, "/", nil, cookie)
	if dashboard.Code != http.StatusOK || !strings.Contains(dashboard.Body.String(), `id="agents"`) {
		t.Fatalf("dashboard status=%d body=%s", dashboard.Code, dashboard.Body.String())
	}
	loginAgain := webRequest(app, http.MethodGet, "/login", nil, cookie)
	if loginAgain.Code != http.StatusSeeOther || loginAgain.Header().Get("Location") != "/" {
		t.Fatalf("authenticated login status=%d location=%q", loginAgain.Code, loginAgain.Header().Get("Location"))
	}
	stale := &http.Cookie{Name: app.webAuth.sessionCookieName(), Value: "stale-session"}
	recovered := webRequest(app, http.MethodGet, "/", nil, stale)
	if recovered.Code != http.StatusSeeOther || recovered.Header().Get("Location") != "/login" || !clearsCookie(recovered, app.webAuth.sessionCookieName()) {
		t.Fatalf("stale root status=%d location=%q cookies=%v", recovered.Code, recovered.Header().Get("Location"), recovered.Result().Cookies())
	}
	favicon := webRequest(app, http.MethodGet, "/favicon.ico", nil, stale)
	if favicon.Code != http.StatusNoContent || len(favicon.Result().Cookies()) != 0 {
		t.Fatalf("favicon status=%d cookies=%v", favicon.Code, favicon.Result().Cookies())
	}
}

func clearsCookie(response *httptest.ResponseRecorder, name string) bool {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name && cookie.Value == "" && cookie.MaxAge < 0 {
			return true
		}
	}
	return false
}

func TestWebLoginFaviconDoesNotRotateCSRFToken(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()

	loginCookie, token, _ := webLoginPage(t, app)
	favicon := webRequest(app, http.MethodGet, "/favicon.ico", nil, loginCookie)
	if favicon.Code != http.StatusNoContent || favicon.Header().Get("Location") != "" {
		t.Fatalf("favicon status=%d location=%q body=%s", favicon.Code, favicon.Header().Get("Location"), favicon.Body.String())
	}
	if cookies := favicon.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("favicon unexpectedly changed cookies: %v", cookies)
	}

	form := url.Values{"csrf_token": {token}, "password": {"wrong"}}
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	request.Host = app.webAuth.publicOrigin.Host
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://probe.test")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.AddCookie(loginCookie)
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "密码不正确。") || strings.Contains(response.Body.String(), "登录失败") {
		t.Fatalf("login status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestWebLoginSessionProofAndCookieSecurity(t *testing.T) {
	app, store, agentID := newWebAuthenticationTestApp(t)
	defer store.Close()
	response := postWebLogin(t, app, "test-password", "https://probe.test")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("login status=%d location=%q body=%s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	cookie := sessionCookieFromResponse(t, app, response)
	if cookie.Name != "__Host-404-probe-session" || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" ||
		cookie.Domain != "" || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != int(webSessionAbsoluteTimeout.Seconds()) {
		t.Fatalf("session cookie=%+v", cookie)
	}
	proof := webRequest(app, http.MethodGet, "/api/v1/web/agents", nil, cookie)
	if proof.Code != http.StatusOK || proof.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(proof.Body.String(), agentID) || strings.Contains(proof.Body.String(), "token") {
		t.Fatalf("proof status=%d cache=%q body=%s", proof.Code, proof.Header().Get("Cache-Control"), proof.Body.String())
	}
	sessionResponse := webRequest(app, http.MethodGet, "/api/v1/web/session", nil, cookie)
	var sessionView struct {
		Principal string `json:"principal"`
		CSRFToken string `json:"csrf_token"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if sessionResponse.Code != http.StatusOK || json.Unmarshal(sessionResponse.Body.Bytes(), &sessionView) != nil ||
		sessionView.Principal != "admin" || !validWebToken(sessionView.CSRFToken) || sessionView.ExpiresAt <= app.now().UnixMilli() {
		t.Fatalf("session status=%d body=%s", sessionResponse.Code, sessionResponse.Body.String())
	}
	for _, header := range []string{"Content-Security-Policy", "Permissions-Policy", "Strict-Transport-Security", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if sessionResponse.Header().Get(header) == "" {
			t.Fatalf("missing security header %s", header)
		}
	}
	if policy := sessionResponse.Header().Get("Referrer-Policy"); policy != "same-origin" {
		t.Fatalf("Referrer-Policy=%q want same-origin", policy)
	}
}

func TestWebAuthenticationPrecedesQueryValidation(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	unauthenticated := webRequest(app, http.MethodGet, "/api/v1/web/agents?unknown=x", nil, nil)
	if unauthenticated.Code != http.StatusUnauthorized || !strings.Contains(unauthenticated.Body.String(), "authentication required") {
		t.Fatalf("unauthenticated status=%d body=%s", unauthenticated.Code, unauthenticated.Body.String())
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/web/agents?unknown=x", nil)
	addTestWebSession(t, app, request)
	authenticated := httptest.NewRecorder()
	app.Handler().ServeHTTP(authenticated, request)
	if authenticated.Code != http.StatusBadRequest || !strings.Contains(authenticated.Body.String(), "invalid_query") {
		t.Fatalf("authenticated status=%d body=%s", authenticated.Code, authenticated.Body.String())
	}
}

func TestWebLoginRejectsOriginCSRFAndReplays(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	wrongOrigin := postWebLogin(t, app, "test-password", "https://attacker.test")
	if wrongOrigin.Code != http.StatusForbidden {
		t.Fatalf("wrong origin status=%d body=%s", wrongOrigin.Code, wrongOrigin.Body.String())
	}
	nullOrigin := postWebLogin(t, app, "test-password", "null")
	if nullOrigin.Code != http.StatusForbidden {
		t.Fatalf("null origin status=%d body=%s", nullOrigin.Code, nullOrigin.Body.String())
	}
	loginCookie, token, _ := webLoginPage(t, app)
	form := url.Values{"csrf_token": {token}, "password": {"wrong"}}
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	request.Host = app.webAuth.publicOrigin.Host
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://probe.test")
	request.AddCookie(loginCookie)
	first := httptest.NewRecorder()
	app.Handler().ServeHTTP(first, request)
	if first.Code != http.StatusUnauthorized || strings.Contains(first.Body.String(), "wrong") {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	replay := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	replay.Host = app.webAuth.publicOrigin.Host
	replay.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replay.Header.Set("Origin", "https://probe.test")
	replay.AddCookie(loginCookie)
	replayed := httptest.NewRecorder()
	app.Handler().ServeHTTP(replayed, replay)
	if replayed.Code != http.StatusForbidden {
		t.Fatalf("replay status=%d body=%s", replayed.Code, replayed.Body.String())
	}
	if !strings.Contains(replayed.Body.String(), "登录请求已过期，请重新登录。") ||
		len(webLoginTokenPattern.FindStringSubmatch(replayed.Body.String())) != 2 {
		t.Fatalf("replay did not recover to a fresh login form: %s", replayed.Body.String())
	}
}

func TestWebLoginRecoversAfterServerRestart(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()

	oldCookie, oldToken, _ := webLoginPage(t, app)
	app.webAuth.mu.Lock()
	app.webAuth.loginTokens = make(map[string]webLoginToken)
	app.webAuth.mu.Unlock()

	oldForm := url.Values{"csrf_token": {oldToken}, "password": {"test-password"}}
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(oldForm.Encode()))
	request.Host = app.webAuth.publicOrigin.Host
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://probe.test")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.AddCookie(oldCookie)
	recovered := httptest.NewRecorder()
	app.Handler().ServeHTTP(recovered, request)

	if recovered.Code != http.StatusForbidden || recovered.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(recovered.Body.String(), "登录请求已过期，请重新登录。") ||
		strings.Contains(recovered.Body.String(), "test-password") {
		t.Fatalf("restart recovery status=%d content-type=%q body=%s", recovered.Code,
			recovered.Header().Get("Content-Type"), recovered.Body.String())
	}
	match := webLoginTokenPattern.FindStringSubmatch(recovered.Body.String())
	if len(match) != 2 || match[1] == oldToken {
		t.Fatalf("restart recovery did not issue a fresh token: %s", recovered.Body.String())
	}
	var freshCookie *http.Cookie
	for _, cookie := range recovered.Result().Cookies() {
		if cookie.Name == app.webAuth.loginCookieName() && cookie.Value == match[1] {
			freshCookie = cookie
		}
	}
	if freshCookie == nil {
		t.Fatalf("restart recovery did not issue a matching login cookie: %v", recovered.Header().Values("Set-Cookie"))
	}

	freshForm := url.Values{"csrf_token": {match[1]}, "password": {"test-password"}}
	retry := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(freshForm.Encode()))
	retry.Host = app.webAuth.publicOrigin.Host
	retry.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	retry.Header.Set("Origin", "https://probe.test")
	retry.Header.Set("Sec-Fetch-Site", "same-origin")
	retry.AddCookie(freshCookie)
	result := httptest.NewRecorder()
	app.Handler().ServeHTTP(result, retry)
	if result.Code != http.StatusSeeOther || result.Header().Get("Location") != "/" {
		t.Fatalf("fresh login status=%d location=%q body=%s", result.Code, result.Header().Get("Location"), result.Body.String())
	}
}

func TestWebLogoutCSRFAndImmediateInvalidation(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	login := postWebLogin(t, app, "test-password", "https://probe.test")
	cookie := sessionCookieFromResponse(t, app, login)
	session := app.webAuth.authenticate(cookie.Value, app.now())
	bad := url.Values{"csrf_token": {"wrong"}}
	badRequest := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(bad.Encode()))
	badRequest.Host = app.webAuth.publicOrigin.Host
	badRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRequest.Header.Set("Origin", "https://probe.test")
	badRequest.AddCookie(cookie)
	badResponse := httptest.NewRecorder()
	app.Handler().ServeHTTP(badResponse, badRequest)
	if badResponse.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF status=%d body=%s", badResponse.Code, badResponse.Body.String())
	}
	form := url.Values{"csrf_token": {session.csrfToken}}
	request := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(form.Encode()))
	request.Host = app.webAuth.publicOrigin.Host
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://probe.test")
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/login" {
		t.Fatalf("logout status=%d body=%s", response.Code, response.Body.String())
	}
	select {
	case <-session.done:
	default:
		t.Fatal("logout did not cancel session streams")
	}
	if after := webRequest(app, http.MethodGet, "/api/v1/web/agents", nil, cookie); after.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session status=%d", after.Code)
	}
}

func TestWebLogoutClosesAuthenticatedSSE(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	plain, session, err := app.webAuth.createSession(app.now())
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: app.webAuth.sessionCookieName(), Value: plain}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	eventRequest, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/web/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	eventRequest.Host = app.webAuth.publicOrigin.Host
	eventRequest.AddCookie(cookie)
	events, err := client.Do(eventRequest)
	if err != nil || events.StatusCode != http.StatusOK {
		t.Fatalf("events status=%v err=%v", events, err)
	}
	eventsDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(io.Discard, events.Body)
		eventsDone <- copyErr
	}()
	form := url.Values{"csrf_token": {session.csrfToken}}
	logoutRequest, err := http.NewRequest(http.MethodPost, server.URL+"/logout", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	logoutRequest.Host = app.webAuth.publicOrigin.Host
	logoutRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	logoutRequest.Header.Set("Origin", "https://probe.test")
	logoutRequest.AddCookie(cookie)
	logout, err := client.Do(logoutRequest)
	if err != nil {
		t.Fatal(err)
	}
	logout.Body.Close()
	if logout.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout status=%d", logout.StatusCode)
	}
	select {
	case <-eventsDone:
	case <-time.After(time.Second):
		events.Body.Close()
		t.Fatal("SSE remained open after logout")
	}
	events.Body.Close()
}

func TestWebSessionIdleAbsoluteExpiryAndLimit(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	base := app.now()
	plain, idle, err := app.webAuth.createSession(base)
	if err != nil {
		t.Fatal(err)
	}
	if app.webAuth.authenticate(plain, base.Add(webSessionIdleTimeout)) != nil {
		t.Fatal("idle-expired session accepted")
	}
	select {
	case <-idle.done:
	default:
		t.Fatal("idle expiry did not cancel session")
	}
	plain, absolute, err := app.webAuth.createSession(base)
	if err != nil {
		t.Fatal(err)
	}
	app.webAuth.mu.Lock()
	absolute.lastSeen = base.Add(webSessionAbsoluteTimeout - time.Minute)
	app.webAuth.mu.Unlock()
	if app.webAuth.authenticate(plain, base.Add(webSessionAbsoluteTimeout)) != nil {
		t.Fatal("absolute-expired session accepted")
	}
	for index := 0; index < webSessionLimit+1; index++ {
		if _, _, err := app.webAuth.createSession(base.Add(time.Duration(index) * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	app.webAuth.mu.Lock()
	count := len(app.webAuth.sessions)
	app.webAuth.mu.Unlock()
	if count != webSessionLimit {
		t.Fatalf("sessions=%d want %d", count, webSessionLimit)
	}
}

func TestWebLoginWrongPasswordsNeverLockOut(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	origin := app.webAuth.publicOrigin.String()
	for index := 0; index < 100; index++ {
		response := postWebLogin(t, app, "wrong-password", origin)
		if response.Code != http.StatusUnauthorized || response.Header().Get("Retry-After") != "" {
			t.Fatalf("attempt %d: status=%d retry-after=%q", index, response.Code, response.Header().Get("Retry-After"))
		}
	}
	response := postWebLogin(t, app, "test-password", origin)
	if response.Code != http.StatusSeeOther || sessionCookieFromResponse(t, app, response) == nil {
		t.Fatalf("correct password after 100 failures: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestWebLoginRequestBodyLimit(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	for _, size := range []int{webLoginFormBytes, webLoginFormBytes + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			cookie, token, _ := webLoginPage(t, app)
			// Empty form segments add bytes without adding or changing form fields.
			body := url.Values{"csrf_token": {token}, "password": {"test-password"}}.Encode()
			body += strings.Repeat("&", size-len(body))
			if len(body) != size {
				t.Fatalf("body bytes=%d, want %d", len(body), size)
			}
			request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
			request.Host = app.webAuth.publicOrigin.Host
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Origin", app.webAuth.publicOrigin.String())
			request.Header.Set("Sec-Fetch-Site", "same-origin")
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			app.Handler().ServeHTTP(response, request)
			want := http.StatusSeeOther
			if size > webLoginFormBytes {
				want = http.StatusBadRequest
			}
			if response.Code != want {
				t.Fatalf("login body bytes=%d: status=%d, want %d", size, response.Code, want)
			}
		})
	}
}

func TestWebLoginHashConcurrencyCapReturnsBusyWithoutHashing(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	origin := app.webAuth.publicOrigin.String()
	for index := 0; index < webPasswordCheckSlots; index++ {
		if !app.webAuth.beginPasswordCheck() {
			t.Fatalf("slot %d unavailable", index)
		}
	}
	if app.webAuth.beginPasswordCheck() {
		t.Fatal("a third slot was granted")
	}
	// Even the right password is refused while every slot is taken, and it is not queued.
	response := postWebLogin(t, app, "test-password", origin)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "1" || !strings.Contains(response.Body.String(), "busy") {
		t.Fatalf("busy response status=%d retry-after=%q body=%s", response.Code, response.Header().Get("Retry-After"), response.Body.String())
	}
	if len(response.Result().Cookies()) == 0 {
		t.Fatal("busy response must still hand out a fresh login token")
	}
	app.webAuth.endPasswordCheck()
	response = postWebLogin(t, app, "test-password", origin)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("login after a slot was released: status=%d body=%s", response.Code, response.Body.String())
	}
	app.webAuth.endPasswordCheck()
}

func TestWebLoginControlBoundary(t *testing.T) {
	controlToken, controlHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	controlStore, err := storage.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer controlStore.Close()
	controlApp, err := NewApp(controlStore, 30*time.Second, nil, WithControlTokenHash(controlHash), WithWebAuthentication(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/control/agents", nil)
	addTestWebSession(t, controlApp, request)
	response := httptest.NewRecorder()
	controlApp.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), controlToken) {
		t.Fatalf("Web session crossed Control boundary: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestWebAuthenticationConfigurationRejectsUnsafeOrigins(t *testing.T) {
	for _, test := range []WebAuthenticationConfig{
		{PasswordHash: "bad", PublicOrigin: "https://probe.test"},
		{PasswordHash: webTestPasswordHash(t), PublicOrigin: "http://probe.example"},
		{PasswordHash: webTestPasswordHash(t), PublicOrigin: "http://127.0.0.1", AllowInsecureHTTP: false},
		{PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test/path"},
	} {
		if _, err := newWebAuthenticator(test); err == nil {
			t.Fatalf("accepted config %+v", test)
		}
	}
	development, err := newWebAuthenticator(WebAuthenticationConfig{
		PasswordHash: webTestPasswordHash(t), PublicOrigin: "http://127.0.0.1:8080", AllowInsecureHTTP: true,
	})
	if err != nil || development.secureCookie || development.sessionCookieName() == "__Host-404-probe-session" {
		t.Fatalf("loopback development config=%+v err=%v", development, err)
	}
}
