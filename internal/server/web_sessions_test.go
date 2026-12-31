package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

const (
	webSessionsTestPath = "/api/v1/web/sessions"
	webConfirmTestPath  = "/api/v1/web/confirm-password"
	webRestoreTestPath  = "/api/v1/web/backup/restore"
)

func submitSessionLogin(t *testing.T, app *App, password, agent string, fields url.Values) *httptest.ResponseRecorder {
	t.Helper()
	cookie, csrf, _ := webLoginPage(t, app)
	form := url.Values{"csrf_token": {csrf}, "password": {password}}
	for field, values := range fields {
		form[field] = values
	}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	r.Host = app.webAuth.publicOrigin.Host
	r.Header.Set("Origin", app.webAuth.publicOrigin.String())
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("User-Agent", agent)
	r.AddCookie(cookie)
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, r)
	return response
}

func requestWebSessionMutation(app *App, path, body, csrf, confirm string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Host = app.webAuth.publicOrigin.Host
	r.Header.Set("Origin", app.webAuth.publicOrigin.String())
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-CSRF-Token", csrf)
	if confirm != "" {
		r.Header.Set("X-Confirm-Token", confirm)
	}
	r.Header.Set("Content-Type", "application/json")
	if path == "/logout" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r.AddCookie(cookie)
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, r)
	return response
}

func newRememberedTestSession(t *testing.T, app *App) (*http.Cookie, *webSession) {
	t.Helper()
	ctx := context.Background()
	r := httptest.NewRequest(http.MethodGet, "/login", nil)
	r.Host = app.webAuth.publicOrigin.Host
	target, err := app.webAuth.allowedTarget(r)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := app.webAuth.currentCredential(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plain, session, err := app.webAuth.createBrowserSession(ctx, app.now(), target, credential, true, "phone", "iPhone · Safari")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: app.webAuth.sessionCookieName(), Value: plain}, session
}

func assertSessionRows(t *testing.T, store *storage.Store, count int) []storage.WebSession {
	t.Helper()
	rows, err := store.WebSessions(context.Background())
	if err != nil || len(rows) != count {
		t.Fatalf("remembered rows=%d, want %d (error=%v)", len(rows), count, err)
	}
	return rows
}

func activeWebSession(t *testing.T, app *App, cookie *http.Cookie, want int) string {
	t.Helper()
	response := webRequest(app, http.MethodGet, webSessionPath, nil, cookie)
	if response.Code != want {
		t.Fatalf("read session returned %d, want %d", response.Code, want)
	}
	return response.Body.String()
}

func TestWebRememberedLoginFormDeviceAndNoSecretDisclosure(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	var logs bytes.Buffer
	app.logger = slog.New(slog.NewTextHandler(&logs, nil))
	_, _, page := webLoginPage(t, app)
	if !strings.Contains(page.Body.String(), `name="remember"`) || strings.Contains(page.Body.String(), "checked") {
		t.Fatal("remember checkbox must start unchecked")
	}
	for _, fields := range []url.Values{
		{"extra": {"1"}}, {"remember": {"1", "1"}}, {"remember": {"0"}}, {"multi_touch": {"true"}},
	} {
		if response := submitSessionLogin(t, app, "test-password", "", fields); response.Code != http.StatusBadRequest {
			t.Fatalf("extra or invalid form fields accepted: status %d", response.Code)
		}
	}
	remember := url.Values{"remember": {"1"}, "multi_touch": {"1"}}
	const ipadUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15) AppleWebKit/605.1 Version/17.0 Safari/605.1"
	wrong := submitSessionLogin(t, app, "synthetic-wrong-secret", ipadUA, remember)
	if wrong.Code != http.StatusUnauthorized || !strings.Contains(wrong.Body.String(), `value="1" checked`) {
		t.Fatal("wrong password did not retain the checkbox")
	}
	response := submitSessionLogin(t, app, "test-password", ipadUA, remember)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("login status %d", response.Code)
	}
	cookie := sessionCookieFromResponse(t, app, response)
	if cookie.MaxAge != int(webRememberedLifetime.Seconds()) || !cookie.Expires.Equal(app.now().Add(webRememberedLifetime)) ||
		!cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatal("unexpected persistent cookie attributes")
	}
	row := assertSessionRows(t, store, 1)[0]
	if row.DeviceType != "tablet" || row.DeviceName != "iPad · Safari" || string(row.TokenHash) != webTokenKey(cookie.Value) ||
		row.PasswordCheck != webPasswordCheck(storage.WebCredential{PasswordHash: webTestPasswordHash(t)}) {
		t.Fatal("wrong stored session metadata")
	}
	view := activeWebSession(t, app, cookie, http.StatusOK)
	list := webRequest(app, http.MethodGet, webSessionsTestPath, nil, cookie)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), row.ID) ||
		!strings.Contains(view, `"remembered":true`) {
		t.Fatal("persisted session missing from response")
	}
	csrf := rememberedCSRF(cookie.Value)
	for _, output := range []string{logs.String(), wrong.Body.String(), list.Body.String(), view} {
		for _, secret := range []string{cookie.Value, hex.EncodeToString(row.TokenHash), row.PasswordCheck, webTestPasswordHash(t), "test-password", "synthetic-wrong-secret", ipadUA} {
			if strings.Contains(output, secret) {
				t.Fatal("secret or raw User-Agent disclosed")
			}
		}
	}
	if strings.Contains(list.Body.String(), csrf) || row.ID == csrf || row.ID == cookie.Value || !validWebToken(row.ID) {
		t.Fatal("session list contains token material")
	}

	app.webAuth.panelOrigin = app.webAuth.publicOrigin.String()
	_, _, directNearby := webLoginPage(t, app)
	if strings.Contains(directNearby.Body.String(), `name="remember"`) {
		t.Fatal("direct request with the nearby host received the checkbox")
	}
	if rejected := submitSessionLogin(t, app, "test-password", "", remember); rejected.Code != http.StatusBadRequest {
		t.Fatalf("nearby remember flag accepted: %d", rejected.Code)
	}
}

func TestWebSessionDeviceNames(t *testing.T) {
	for _, tc := range []struct {
		ua, want string
		touch    bool
	}{
		{"iPhone CriOS/119 Mobile Safari/605", "iPhone · Chrome", true},
		{"iPhone EdgiOS/119 Mobile Safari/605", "iPhone · Edge", true},
		{"iPhone FxiOS/119 Mobile Safari/605", "iPhone · Firefox", true},
		{"iPad Version/17 Safari/605", "iPad · Safari", false},
		{"Linux Android Mobile Chrome/125 Safari/605", "Android · Chrome", true},
		{"Windows Chrome/125 Safari/605 Edg/125", "Windows · Edge", false},
		{"Macintosh Version/17 Safari/605", "Mac · Safari", false},
		{"Macintosh Version/17 Safari/605", "iPad · Safari", true},
		{"Linux Firefox/129", "Linux · Firefox", false},
		{"Synthetic Request", "其他设备 · 其他浏览器", false},
	} {
		if _, name := webDeviceName(tc.ua, tc.touch); name != tc.want {
			t.Errorf("%s: %s, want %s", tc.ua, name, tc.want)
		}
	}
}

func TestWebRememberedSessionLifetimeLimitsAndHourlyTouch(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	now := app.now()
	app.now = func() time.Time { return now }
	ordinaryFirst, ordinarySession := passwordTestSession(t, app)
	first, firstSession := newRememberedTestSession(t, app)
	now = now.Add(time.Second)
	second, secondSession := newRememberedTestSession(t, app)
	for i := 2; i < webSessionLimit; i++ {
		now = now.Add(time.Second)
		newRememberedTestSession(t, app)
	}
	activeWebSession(t, app, first, http.StatusOK)
	// Touching the oldest remembered session saves it from LRU eviction.
	now = now.Add(time.Second)
	newRememberedTestSession(t, app)
	activeWebSession(t, app, second, http.StatusUnauthorized)
	select {
	case <-secondSession.done:
	default:
		t.Fatal("eviction did not end the remembered session")
	}
	activeWebSession(t, app, ordinaryFirst, http.StatusOK)
	for i := 0; i < webSessionLimit; i++ {
		now = now.Add(time.Second)
		passwordTestSession(t, app)
	}
	activeWebSession(t, app, ordinaryFirst, http.StatusUnauthorized)
	select {
	case <-ordinarySession.done:
	default:
		t.Fatal("ordinary session limit did not evict the oldest")
	}
	rows := assertSessionRows(t, store, webSessionLimit)
	getSeen := func(rows []storage.WebSession) int64 {
		t.Helper()
		for _, row := range rows {
			if row.ID == firstSession.id {
				return row.Seen
			}
		}
		t.Fatal("could not find first remembered session")
		return 0
	}
	if getSeen(rows) != firstSession.createdAt.UnixMilli() {
		t.Fatal("last-used write was not throttled")
	}
	now = firstSession.createdAt.Add(time.Hour)
	activeWebSession(t, app, first, http.StatusOK)
	if getSeen(assertSessionRows(t, store, webSessionLimit)) != now.UnixMilli() {
		t.Fatal("hourly touch not written")
	}
	now = firstSession.expiresAt.Add(-time.Millisecond)
	activeWebSession(t, app, first, http.StatusOK)
	now = now.Add(time.Millisecond)
	activeWebSession(t, app, first, http.StatusUnauthorized)
	if rows, err := store.WebSessions(context.Background()); err != nil {
		t.Fatal(err)
	} else {
		for _, row := range rows {
			if row.ID == firstSession.id {
				t.Fatal("expired session was retained")
			}
		}
	}
}

func diskWebSessionApp(t *testing.T, path string, now time.Time) (*App, *storage.Store) {
	t.Helper()
	store, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	app, err := NewApp(store, time.Minute, nil, WithClock(func() time.Time { return now }),
		WithWebAuthentication(WebAuthenticationConfig{PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Shutdown)
	return app, store
}

func sessionTestCopy(t *testing.T, from, to string) {
	t.Helper()
	db, err := sql.Open("sqlite", from)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("VACUUM INTO ?", to); err != nil {
		t.Fatal(err)
	}
}

func TestWebRememberedRestartDatabaseCopyAndRestoreSanitization(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	db := filepath.Join(dir, "original.db")
	original, store := diskWebSessionApp(t, db, now)
	kept, keepSession := newRememberedTestSession(t, original)
	revoked, revokeSession := newRememberedTestSession(t, original)
	ordinary, _ := passwordTestSession(t, original)
	backupDB := filepath.Join(dir, "old-backup.db")
	sessionTestCopy(t, db, backupDB)
	response := requestWebSessionMutation(original, webSessionsTestPath+"/revoke",
		`{"id":"`+revokeSession.id+`"}`, keepSession.csrfToken, "", kept)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"current_ended":false`) {
		t.Fatalf("revoke other status %d", response.Code)
	}
	assertSessionRows(t, store, 1)
	copyDB := filepath.Join(dir, "alternate.db")
	sessionTestCopy(t, db, copyDB)
	alternate, _ := diskWebSessionApp(t, copyDB, now.Add(time.Hour))
	if view := activeWebSession(t, alternate, kept, http.StatusOK); !strings.Contains(view, keepSession.csrfToken) {
		t.Fatal("copied database produced a different CSRF token")
	}
	activeWebSession(t, alternate, revoked, http.StatusUnauthorized)
	activeWebSession(t, alternate, ordinary, http.StatusUnauthorized)

	original.Shutdown()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _ := diskWebSessionApp(t, db, now.Add(time.Hour))
	activeWebSession(t, restarted, kept, http.StatusOK)
	activeWebSession(t, restarted, revoked, http.StatusUnauthorized)

	// Both installed restore entry points sanitize their offline replacement
	// database. Reopening the untouched original also models a rollback.
	if err := storage.PauseBackupForRestore(ctx, backupDB, storage.SupportedSchemaVersion()); err != nil {
		t.Fatal(err)
	}
	restored, restoredStore := diskWebSessionApp(t, backupDB, now.Add(time.Hour))
	assertSessionRows(t, restoredStore, 0)
	activeWebSession(t, restored, kept, http.StatusUnauthorized)
	activeWebSession(t, restored, revoked, http.StatusUnauthorized)
	activeWebSession(t, restarted, kept, http.StatusOK)

	expired, expiredStore := diskWebSessionApp(t, copyDB+"-expired", now)
	cookie, _ := newRememberedTestSession(t, expired)
	expired.Shutdown()
	if err := expiredStore.Close(); err != nil {
		t.Fatal(err)
	}
	later, cleanStore := diskWebSessionApp(t, copyDB+"-expired", now.Add(webRememberedLifetime))
	assertSessionRows(t, cleanStore, 0)
	activeWebSession(t, later, cookie, http.StatusUnauthorized)
}

func TestWebRememberedRevokeAllAndDatabaseFailures(t *testing.T) {
	db := filepath.Join(t.TempDir(), "server.db")
	app, store := diskWebSessionApp(t, db, time.Unix(1_800_000_000, 0))
	sqlDB, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	sqlExec := func(query string) {
		t.Helper()
		if _, err := sqlDB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	sqlExec(`CREATE TRIGGER fail_session_insert BEFORE INSERT ON web_sessions BEGIN SELECT RAISE(ABORT,'test insert'); END`)
	response := submitSessionLogin(t, app, "test-password", "", url.Values{"remember": {"1"}})
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "登录失败，请稍后重试") {
		t.Fatalf("failed insert status %d", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == app.webAuth.sessionCookieName() {
			t.Fatal("failed insert generated an authentication cookie")
		}
	}
	assertSessionRows(t, store, 0)
	sqlExec("DROP TRIGGER fail_session_insert")
	kept, session := newRememberedTestSession(t, app)
	other, _ := newRememberedTestSession(t, app)
	ordinary, _ := passwordTestSession(t, app)

	sqlExec(`CREATE TRIGGER fail_session_touch BEFORE UPDATE ON web_sessions BEGIN SELECT RAISE(ABORT,'test update'); END`)
	session.lastTouchAttempt = app.now().Add(-time.Hour)
	activeWebSession(t, app, kept, http.StatusOK)
	sqlExec("DROP TRIGGER fail_session_touch")

	sqlExec(`CREATE TRIGGER fail_session_delete BEFORE DELETE ON web_sessions BEGIN SELECT RAISE(ABORT,'test delete'); END`)
	logoutBody := url.Values{"csrf_token": {session.csrfToken}}.Encode()
	for _, item := range []struct{ path, body string }{
		{"/logout", logoutBody},
		{webSessionsTestPath + "/revoke", `{"id":"` + session.id + `"}`},
		{webSessionsTestPath + "/revoke", `{"all":true}`},
	} {
		response := requestWebSessionMutation(app, item.path, item.body, session.csrfToken, "", kept)
		if response.Code != http.StatusInternalServerError || len(response.Result().Cookies()) != 0 {
			t.Fatalf("failed revoke %s returned status %d or cleared a cookie", item.path, response.Code)
		}
		activeWebSession(t, app, kept, http.StatusOK)
	}
	activeWebSession(t, app, ordinary, http.StatusOK)
	assertSessionRows(t, store, 2)
	sqlExec("DROP TRIGGER fail_session_delete")

	response = requestWebSessionMutation(app, webSessionsTestPath+"/revoke", `{"all":true}`, session.csrfToken, "", kept)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"current_ended":true`) {
		t.Fatalf("revoke all returned %d", response.Code)
	}
	assertSessionRows(t, store, 0)
	for _, cookie := range []*http.Cookie{kept, other, ordinary} {
		activeWebSession(t, app, cookie, http.StatusUnauthorized)
	}
}

func TestWebRememberedRevocationClosesSSE(t *testing.T) {
	app, store, _ := newWebAuthenticationTestApp(t)
	defer store.Close()
	current, currentSession := newRememberedTestSession(t, app)
	other, otherSession := newRememberedTestSession(t, app)
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/web/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = app.webAuth.publicOrigin.Host
	r.AddCookie(other)
	stream, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("event stream status %d", stream.StatusCode)
	}
	response := requestWebSessionMutation(app, webSessionsTestPath+"/revoke",
		`{"id":"`+otherSession.id+`"}`, currentSession.csrfToken, "", current)
	if response.Code != http.StatusOK {
		t.Fatalf("revoke returned %d", response.Code)
	}
	if _, err := io.Copy(io.Discard, stream.Body); err != nil {
		t.Fatalf("event stream did not close cleanly: %v", err)
	}
	activeWebSession(t, app, other, http.StatusUnauthorized)
}

func TestWebRememberedPasswordChangeAndDomainPolicy(t *testing.T) {
	for _, change := range []string{"password", "domain policy"} {
		t.Run(change, func(t *testing.T) {
			app, store, _ := newWebAuthenticationTestApp(t)
			defer store.Close()
			cookie, session := newRememberedTestSession(t, app)
			if change == "password" {
				const next = "example changed password"
				response := passwordChange(t, app, cookie, session.csrfToken, "test-password", next, next)
				if response.Code != http.StatusNoContent {
					t.Fatalf("password change returned %d", response.Code)
				}
			} else if _, _, err := store.AddWebDomainSuffix(context.Background(), "probe.test", app.now()); err != nil {
				t.Fatal(err)
			}
			assertSessionRows(t, store, 0)
			activeWebSession(t, app, cookie, http.StatusUnauthorized)
		})
	}
}

func TestWebRememberedPasswordConfirmation(t *testing.T) {
	app, store, agentID := newWebAuthenticationTestApp(t)
	defer store.Close()
	now := app.now()
	app.now = func() time.Time { return now }
	first, session := newRememberedTestSession(t, app)
	second, other := newRememberedTestSession(t, app)
	ordinary, ordinarySession := passwordTestSession(t, app)
	deletePath := "/api/v1/web/agents/" + agentID + "/delete"
	for _, route := range []string{deletePath, webRestoreTestPath} {
		expectPasswordError(t, requestWebSessionMutation(app, route, "{}", session.csrfToken, "", first), http.StatusForbidden, "password_required")
		if r := requestWebSessionMutation(app, route, "{}", ordinarySession.csrfToken, "", ordinary); strings.Contains(r.Body.String(), "password_required") {
			t.Fatal("ordinary session received a password challenge")
		}
	}
	confirm := func(password string) *httptest.ResponseRecorder {
		return requestWebSessionMutation(app, webConfirmTestPath, `{"password":"`+password+`"}`, session.csrfToken, "", first)
	}
	newToken := func() string {
		t.Helper()
		r := confirm("test-password")
		var result struct{ Token string }
		if err := json.Unmarshal(r.Body.Bytes(), &result); r.Code != 200 || err != nil || !validWebToken(result.Token) {
			t.Fatalf("confirmation returned %d, decode=%v", r.Code, err)
		}
		return result.Token
	}
	token := newToken()
	expectPasswordError(t, requestWebSessionMutation(app, deletePath, "{}", other.csrfToken, token, second), 403, "password_required")
	now = now.Add(webConfirmPasswordTTL)
	expectPasswordError(t, requestWebSessionMutation(app, deletePath, "{}", session.csrfToken, token, first), 403, "password_required")
	for _, route := range []string{deletePath, webRestoreTestPath} {
		token = newToken()
		if r := requestWebSessionMutation(app, route, "{}", session.csrfToken, token, first); strings.Contains(r.Body.String(), "password_required") {
			t.Fatal("valid confirmation did not reach handler")
		}
		expectPasswordError(t, requestWebSessionMutation(app, route, "{}", session.csrfToken, token, first), 403, "password_required")
	}
	if wrong := expectPasswordError(t, confirm("wrong"), 400, "wrong_current"); wrong.Remaining != 4 {
		t.Fatal("unexpected confirmation attempts remaining")
	}
	newToken()
	for i := 4; i >= 0; i-- {
		var r *httptest.ResponseRecorder
		if i%2 == 0 {
			r = confirm("wrong")
		} else {
			r = passwordChange(t, app, first, session.csrfToken, "wrong", "a different password", "a different password")
		}
		if i == 0 {
			expectPasswordError(t, r, 401, "locked_out")
		} else if got := expectPasswordError(t, r, 400, "wrong_current"); got.Remaining != i {
			t.Fatalf("remaining = %d, want %d", got.Remaining, i)
		}
	}
	assertSessionRows(t, store, 1)
	activeWebSession(t, app, first, http.StatusUnauthorized)
	activeWebSession(t, app, second, http.StatusOK)
}

func TestWebRememberedRestoreCheckpointFullAndRollback(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	dir := t.TempDir()
	db := filepath.Join(dir, "rollback.db")
	app, store := diskWebSessionApp(t, db, now)
	remembered := make([]*http.Cookie, 0, webSessionLimit)
	ordinary := make([]*http.Cookie, 0, webSessionLimit)
	for i := 0; i < webSessionLimit; i++ {
		cookie, _ := newRememberedTestSession(t, app)
		remembered = append(remembered, cookie)
		cookie, _ = passwordTestSession(t, app)
		ordinary = append(ordinary, cookie)
	}
	// Long, distinct origins exercise the 16 KiB checkpoint bound.
	app.webAuth.mu.Lock()
	for i, cookie := range ordinary {
		session := app.webAuth.sessions[webTokenKey(cookie.Value)]
		session.origin = "https://" + strings.Repeat("a.", 112) + string(rune('a'+i)) + ".test"
	}
	app.webAuth.mu.Unlock()
	checkpoint := filepath.Join(dir, "session-checkpoint.json")
	if err := app.webAuth.writeRestoreSessions(checkpoint, now); err != nil {
		t.Fatal(err)
	}
	var saved []restoreWebSession
	if err := backup.ReadRestoreSessions(checkpoint, &saved); err != nil || len(saved) != 2*webSessionLimit {
		t.Fatalf("full checkpoint has %d rows, error %v", len(saved), err)
	}
	for _, entry := range saved {
		if entry.Remembered && (entry.CSRF != "" || entry.ID != "") {
			t.Fatal("remembered checkpoint contained unnecessary token material")
		}
	}
	for _, cookie := range remembered {
		if !app.webAuth.validCheckpointSession("probe.test", cookie.Value, checkpoint, now) ||
			app.webAuth.validCheckpointSession("other.test", cookie.Value, checkpoint, now) ||
			app.webAuth.validCheckpointSession("probe.test", cookie.Value, checkpoint, now.Add(webRememberedLifetime)) {
			t.Fatal("incorrect polling access while a restore is restarting")
		}
	}
	app.Shutdown()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _ := diskWebSessionApp(t, db, now)
	restarted.webAuth.resumeRestoreSessions(checkpoint, now)
	if count, _ := restarted.webAuth.oldestOwnSessionLocked(false); count != webSessionLimit {
		t.Fatalf("ordinary sessions after rollback %d", count)
	}
	if count, _ := restarted.webAuth.oldestOwnSessionLocked(true); count != webSessionLimit {
		t.Fatalf("remembered sessions after rollback %d", count)
	}
	for _, cookie := range remembered {
		activeWebSession(t, restarted, cookie, http.StatusOK)
	}
}
