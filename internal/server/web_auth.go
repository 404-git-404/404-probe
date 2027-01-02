package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/panelproto"
	"404-probe/internal/storage"
	"404-probe/internal/webdomain"
)

const (
	webSessionIdleTimeout     = 30 * time.Minute
	webSessionAbsoluteTimeout = 12 * time.Hour
	webSessionLimit           = 16
	webRememberedLifetime     = 30 * 24 * time.Hour
	webLoginTokenTTL          = 10 * time.Minute
	webLoginTokenLimit        = 128
	webLoginBodyBytes         = 2 << 10
	// Form encoding can use three bytes per password byte plus the CSRF field.
	webLoginFormBytes = 3*auth.WebPasswordMaxBytes + 192
	// Login never locks out. Login and password changes share the hashing cap.
	webPasswordCheckSlots = 2
)

var loginTemplate = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="color-scheme" content="light dark"><meta name="viewport" content="width=device-width,initial-scale=1">

  <link rel="manifest" href="/manifest.webmanifest">
  <link rel="apple-touch-icon" sizes="180x180" href="/icons/icon-180.png">
  <meta name="apple-mobile-web-app-capable" content="yes">
  <meta name="apple-mobile-web-app-title" content="404-probe">
  <meta name="apple-mobile-web-app-status-bar-style" content="default">
  <meta name="theme-color" content="#1b1c3c">
<title>404-probe · 登录</title><script src="/theme.js"></script><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/skin.css"></head>
<body><main class="login"><article class="login-card"><h1>404-probe</h1><p>管理员登录</p>
{{if .Failed}}<div class="login-error" role="alert">密码不正确。</div>{{end}}
{{if .Unchecked}}<div class="login-error" role="alert">登录失败，请稍后重试。</div>{{end}}
{{if .Expired}}<div class="login-error" role="alert">登录请求已过期，请重新登录。</div>{{end}}
{{if .Busy}}<div class="login-error" role="alert" data-error="busy">服务器正忙，请稍后重试。</div>{{end}}
<form method="post" action="/login"><input type="text" autocomplete="username" value="404-probe" hidden tabindex="-1" aria-hidden="true"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
<label for="password">密码</label><input id="password" name="password" type="password" maxlength="1024" required autocomplete="current-password" autofocus>
{{if .AllowRemember}}<label class="login-remember"><input type="checkbox" name="remember" value="1" {{.RememberAttribute}}>在这台设备上保持登录 30 天</label>{{end}}
{{if .DeviceHint}}<input type="hidden" name="multi_touch" value="0">{{end}}
<button type="submit">登录</button></form></article></main></body></html>`))

type WebAuthenticationConfig struct {
	PasswordHash       string
	PasswordFileSHA256 string
	PublicOrigin       string
	AllowInsecureHTTP  bool
}

type webAuthenticator struct {
	passwordHash       string
	passwordFileSHA256 string
	publicOrigin       *url.URL
	panelOrigin        string // the nearby panel's address, accepted besides the public one
	secureCookie       bool
	store              *storage.Store

	mu            sync.Mutex
	sessions      map[string]*webSession
	loginTokens   map[string]webLoginToken
	passwordSlots chan struct{}
}

type webSession struct {
	key              string
	id               string
	deviceType       string
	deviceName       string
	remembered       bool
	expiresAt        time.Time
	lastTouchAttempt time.Time
	confirmKey       string
	confirmExpires   time.Time
	csrfToken        string
	createdAt        time.Time
	lastSeen         time.Time
	done             chan struct{}
	origin           string
	policyRev        int64
	credRev          int64
	passwordFailures int
	clockSearchMu    sync.Mutex
	clockSearch      [2]time.Time
}

type webLoginToken struct {
	expiresAt time.Time
	origin    string
	policyRev int64
}

type webAllowedTarget struct {
	origin    *url.URL
	policyRev int64
	credRev   int64
	nearby    bool
}

type webSessionContextKey struct{}
type webTargetContextKey struct{}

type webLoginPageView struct {
	CSRFToken         string
	AllowRemember     bool
	Remember          bool
	RememberAttribute template.HTMLAttr
	DeviceHint        bool
	Failed            bool
	Unchecked         bool // the password could not be compared
	Expired           bool
	Busy              bool
}

func WithWebAuthentication(config WebAuthenticationConfig) Option {
	return func(app *App) error {
		if app.webAuth != nil {
			return errors.New("Web authentication is already configured")
		}
		authenticator, err := newWebAuthenticator(config, app.store)
		if err != nil {
			return err
		}
		app.webAuth = authenticator
		return nil
	}
}

func newWebAuthenticator(config WebAuthenticationConfig, stores ...*storage.Store) (*webAuthenticator, error) {
	if err := auth.ParsePasswordHash(config.PasswordHash); err != nil {
		return nil, errors.New("Web password hash is invalid")
	}
	origin, err := parseWebPublicOrigin(config.PublicOrigin, config.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	var store *storage.Store
	if len(stores) != 0 {
		store = stores[0]
	}
	return &webAuthenticator{
		passwordHash: config.PasswordHash, publicOrigin: origin, secureCookie: origin.Scheme == "https", store: store,
		passwordFileSHA256: config.PasswordFileSHA256,
		sessions:           make(map[string]*webSession), loginTokens: make(map[string]webLoginToken),
		passwordSlots: make(chan struct{}, webPasswordCheckSlots),
	}, nil
}

func parseWebPublicOrigin(value string, allowInsecure bool) (*url.URL, error) {
	return webdomain.ParsePublicOrigin(value, allowInsecure)
}

func webLoopbackHost(host string) bool {
	return webdomain.LoopbackHost(host)
}

func (a *App) webRoutes(mux *http.ServeMux, static *staticAssets) {
	a.networkTargetRoutes(mux)
	a.skinRoutes(mux)
	a.organizationRoutes(mux)
	a.backupRoutes(mux)
	a.webSessionRoutes(mux)
	mux.Handle("GET /api/v1/web/debug/traffic", a.requireWebSession(http.HandlerFunc(a.handleTrafficDebug), true))
	mux.Handle("GET /api/v1/web/batch", a.requireWebSession(http.HandlerFunc(a.handleWebReadBatch), true))
	mux.Handle("POST /api/v1/web/debug/traffic/reset", a.requireWebMutation(http.HandlerFunc(a.handleResetTrafficDebug)))
	mux.Handle("PUT /api/v1/web/settings/update-check", a.requireWebMutation(http.HandlerFunc(a.handlePutUpdateCheck)))
	mux.Handle("POST /api/v1/web/settings/password", a.requireWebMutation(http.HandlerFunc(a.handleChangeWebPassword)))
	mux.Handle("GET /api/v1/web/settings/youtube-ad-free-regions", a.requireWebSession(http.HandlerFunc(a.handleYouTubeAdFreeRegions), true))
	mux.Handle("GET /api/v1/web/clock", a.requireWebSession(http.HandlerFunc(a.handleGetClock), true))
	mux.Handle("PUT /api/v1/web/clock", a.requireWebMutation(http.HandlerFunc(a.handlePutClock)))
	mux.Handle("GET /api/v1/web/clock/search", a.requireWebSession(http.HandlerFunc(a.handleClockSearch), true))
	mux.Handle("PUT /api/v1/web/settings/youtube-ad-free-regions", a.requireWebMutation(http.HandlerFunc(a.handleYouTubeAdFreeRegions)))
	mux.Handle("POST /api/v1/web/expenses/estimate", a.requireWebMutation(http.HandlerFunc(a.handleExpenseEstimate)))
	// The panel program answers this itself; a Server reached directly is not one.
	mux.Handle("GET /api/v1/web/panel", a.requireWebSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
	}), true))
	mux.Handle("GET /api/v1/web/dashboard", a.requireWebSession(http.HandlerFunc(a.handleDashboard), true))
	mux.Handle("GET /api/v1/web/scores", a.requireWebSession(http.HandlerFunc(a.handleDeviceScores), true))
	mux.Handle("GET /login", a.requireWebTarget(http.HandlerFunc(a.handleWebLoginPage)))
	mux.Handle("POST /login", a.requireWebTarget(http.HandlerFunc(a.handleWebLogin)))
	mux.Handle("GET /favicon.ico", a.requireWebTarget(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("POST /logout", a.requireWebSession(http.HandlerFunc(a.handleWebLogout), true))
	mux.Handle("GET /api/v1/web/session", a.requireWebSession(http.HandlerFunc(a.handleWebSession), true))
	mux.Handle("GET /api/v1/web/version", a.requireWebSession(http.HandlerFunc(a.handleGetWebVersion), true))
	mux.Handle("POST /api/v1/web/agents", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebAgent)))
	mux.Handle("POST /api/v1/web/agent-enrollments", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebAgentEnrollment)))
	mux.Handle("POST /api/v1/web/agent-enrollments/{enrollment_id}/revoke", a.requireWebMutation(http.HandlerFunc(a.handleRevokeWebAgentEnrollment)))
	mux.Handle("GET /api/v1/web/agents", a.requireWebSession(http.HandlerFunc(a.handleGetWebAgents), true))
	mux.Handle("/api/v1/web/agents", a.requireWebSession(http.HandlerFunc(a.handleWebAgentCollectionMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/history", a.requireWebSession(http.HandlerFunc(a.handleGetWebAgentHistory), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/resources/history", a.requireWebSession(http.HandlerFunc(a.handleResourceHistory), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/resources/history", a.requireWebSession(http.HandlerFunc(a.handleResourceHistoryMethod), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/traffic/recent", a.requireWebSession(http.HandlerFunc(a.handleTrafficRecent), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/traffic/recent", a.requireWebSession(http.HandlerFunc(a.handleTrafficRecentMethod), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/history", a.requireWebSession(http.HandlerFunc(a.handleWebAgentHistoryMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/plan", a.requireWebSession(http.HandlerFunc(a.handleGetWebAgentPlan), true))
	mux.Handle("PUT /api/v1/web/agents/{agent_id}/plan", a.requireWebMutation(http.HandlerFunc(a.handlePutWebAgentPlan)))
	mux.Handle("/api/v1/web/agents/{agent_id}/plan", a.requireWebSession(http.HandlerFunc(a.handleWebAgentPlanMethodNotAllowed), true))
	for _, action := range []string{"preview", "apply", "undo"} {
		path := "/api/v1/web/agents/{agent_id}/plan/renewal/" + action
		mux.Handle("POST "+path, a.requireWebMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleWebPlanRenewal(w, r, action) })))
		mux.Handle(path, a.requireWebSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleWebPlanRenewalMethod(w, r, action) }), true))
	}
	mux.Handle("POST /api/v1/web/agents/{agent_id}/traffic/reset", a.requireWebMutation(http.HandlerFunc(a.handleResetWebAgentTraffic)))
	mux.Handle("/api/v1/web/agents/{agent_id}/traffic/reset", a.requireWebSession(http.HandlerFunc(a.handleWebAgentTrafficMethodNotAllowed), true))
	mux.Handle("PUT /api/v1/web/agents/{agent_id}/name", a.requireWebMutation(http.HandlerFunc(a.handlePutWebAgentName)))
	mux.Handle("PUT /api/v1/web/agents/{agent_id}/system-checks", a.requireWebMutation(http.HandlerFunc(a.handlePutSystemCheckSettings)))
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		mux.Handle(method+" /api/v1/web/agents/{agent_id}/system-check-ignores", a.requireWebMutation(http.HandlerFunc(a.handleSystemCheckIgnore)))
	}
	mux.Handle("/api/v1/web/agents/{agent_id}/name", a.requireWebSession(http.HandlerFunc(a.handleWebAgentNameMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/outbounds/switch", a.requireWebMutation(http.HandlerFunc(a.handleWebSelectorSwitch)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/outbound-traffic", a.requireWebSession(http.HandlerFunc(a.handleOutboundTraffic), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/outbound-delay", a.requireWebMutation(http.HandlerFunc(a.handleStartOutboundDelay)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/outbound-delay/{request_id}", a.requireWebSession(http.HandlerFunc(a.handleGetOutboundDelay), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/outbounds/switch", a.requireWebSession(http.HandlerFunc(a.handleWebSelectorSwitchMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/upgrade", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebUpgrade)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/upgrade", a.requireWebSession(http.HandlerFunc(a.handleGetWebUpgrade), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/upgrade-targets", a.requireWebSession(http.HandlerFunc(a.handleWebUpgradeTargets), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/google-status", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebGoogleStatus)))
	a.registerWebBatchRoute(mux, "/api/v1/web/agents/{agent_id}/checks/{check}", nil, a.handleSetWebAgentCheck, http.MethodPut)
	a.registerBatchRoutes(mux)
	a.registerV180WebRoutes(mux)
	mux.Handle("PUT /api/v1/web/agents/{agent_id}/disk-fault-acknowledgement", a.requireWebMutation(http.HandlerFunc(a.handleAcknowledgeWebDiskFault)))
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		mux.Handle(method+" /api/v1/web/agents/{agent_id}/youtube-region", a.requireWebMutation(http.HandlerFunc(a.handleWebYouTubeRegion)))
	}
	mux.Handle("/api/v1/web/agents/{agent_id}/youtube-region", a.requireWebSession(http.HandlerFunc(a.handleWebYouTubeRegion), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/google-status", a.requireWebSession(http.HandlerFunc(a.handleWebGoogleStatusMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/public-egress", a.requireWebMutation(http.HandlerFunc(a.handleSetWebPublicEgress)))
	mux.Handle("/api/v1/web/agents/{agent_id}/public-egress", a.requireWebSession(http.HandlerFunc(a.handleWebPublicEgressMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/public-egress/check", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebPublicEgressCheck)))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/benchmark", a.requireWebMutation(http.HandlerFunc(a.handleRequestBenchmark)))
	mux.Handle("/api/v1/web/agents/{agent_id}/benchmark", a.requireWebSession(http.HandlerFunc(a.handleBenchmarkMethodNotAllowed), true))
	mux.Handle("/api/v1/web/agents/{agent_id}/public-egress/check", a.requireWebSession(http.HandlerFunc(a.handleWebPublicEgressMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/revoke", a.requireWebMutation(http.HandlerFunc(a.handleRevokeWebAgent)))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/delete", a.requireWebMutation(a.requireWebPasswordConfirmation(http.HandlerFunc(a.handleDeleteWebAgent))))
	mux.Handle("/api/v1/web/agents/{agent_id}/revoke", a.requireWebSession(http.HandlerFunc(a.handleWebAgentRevokeMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/remove", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebAgentRemoval)))
	mux.Handle("/api/v1/web/agents/{agent_id}/remove", a.requireWebSession(http.HandlerFunc(a.handleWebAgentRemovalMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/country-code/refresh", a.requireWebMutation(http.HandlerFunc(a.handleCreateWebAgentCountryCodeLookup)))
	mux.Handle("/api/v1/web/agents/{agent_id}/country-code/refresh", a.requireWebSession(http.HandlerFunc(a.handleWebAgentCountryCodeLookupMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/disable", a.requireWebMutation(http.HandlerFunc(a.handleDisableWebAgent)))
	mux.Handle("/api/v1/web/agents/{agent_id}/disable", a.requireWebSession(http.HandlerFunc(a.handleWebAgentStateMethodNotAllowed), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/enable", a.requireWebMutation(http.HandlerFunc(a.handleEnableWebAgent)))
	mux.Handle("/api/v1/web/agents/{agent_id}/enable", a.requireWebSession(http.HandlerFunc(a.handleWebAgentStateMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}", a.requireWebSession(http.HandlerFunc(a.handleGetWebAgent), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/security-baseline", a.requireWebSession(http.HandlerFunc(a.handleSecurityBaseline), true))
	mux.Handle("PUT /api/v1/web/agents/{agent_id}/security-baseline-acknowledgement", a.requireWebMutation(http.HandlerFunc(a.handleSecurityBaselineAcknowledgement)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/singbox-structure", a.requireWebSession(http.HandlerFunc(a.handleSingboxStructure), true))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/outbound-graph", a.requireWebSession(http.HandlerFunc(a.handleOutboundGraph), true))
	mux.Handle("/api/v1/web/agents/{agent_id}", a.requireWebSession(http.HandlerFunc(a.handleWebAgentMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/schedules", a.requireWebSession(http.HandlerFunc(a.handleGetWebSchedules), true))
	mux.Handle("/api/v1/web/schedules", a.requireWebSession(http.HandlerFunc(a.handleWebScheduleCollectionMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/schedules/{schedule_id}", a.requireWebSession(http.HandlerFunc(a.handleGetWebSchedule), true))
	mux.Handle("/api/v1/web/schedules/{schedule_id}", a.requireWebSession(http.HandlerFunc(a.handleWebScheduleMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/jobs", a.requireWebSession(http.HandlerFunc(a.handleGetWebJobs), true))
	mux.Handle("/api/v1/web/jobs", a.requireWebSession(http.HandlerFunc(a.handleWebJobCollectionMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/jobs/{job_id}", a.requireWebSession(http.HandlerFunc(a.handleGetWebJob), true))
	mux.Handle("/api/v1/web/jobs/{job_id}", a.requireWebSession(http.HandlerFunc(a.handleWebJobMethodNotAllowed), true))
	mux.Handle("GET /api/v1/web/events", a.requireWebSession(http.HandlerFunc(a.handleEvents), true))
	mux.Handle("/api/v1/web/events", a.requireWebSession(http.HandlerFunc(a.handleWebEventsMethodNotAllowed), true))
	mux.Handle("/api/v1/web/", a.requireWebSession(http.NotFoundHandler(), true))
	mux.Handle("/api/v1/agents", a.requireWebSession(http.NotFoundHandler(), true))
	mux.Handle("/api/v1/agents/", a.requireWebSession(http.NotFoundHandler(), true))
	mux.Handle("/api/v1/events", a.requireWebSession(http.NotFoundHandler(), true))
	mux.Handle("/api/v1/events/", a.requireWebSession(http.NotFoundHandler(), true))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		setWebNoStore(w)
		http.NotFound(w, r)
	})
	mux.Handle("GET /style.css", a.requireWebTarget(static))
	mux.Handle("GET /theme.js", a.requireWebTarget(static))
	mux.Handle("GET /sw.js", a.requireWebTarget(static))
	publicStatic := a.requireWebTarget(static)
	privateStatic := a.requireWebSession(static, false)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if panelproto.HomeScreenAsset(r.URL.Path) {
			publicStatic.ServeHTTP(w, r)
			return
		}
		privateStatic.ServeHTTP(w, r)
	})
}

func (a *App) requireWebTarget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.webAuth == nil || panelRequest(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		target, err := a.webAuth.allowedTarget(r)
		if err != nil {
			setWebNoStore(w)
			writeJobError(w, http.StatusForbidden, "forbidden", "Web request host is not allowed")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), webTargetContextKey{}, target)))
	})
}

func (w *webAuthenticator) allowedTarget(r *http.Request) (*webAllowedTarget, error) {
	target, err := webdomain.TargetOrigin(w.publicOrigin.Scheme, r.Host)
	if err != nil {
		return nil, err
	}
	if target.Scheme == "http" && !webdomain.LoopbackHost(target.Hostname()) {
		return nil, errors.New("insecure Web targets are allowed only on loopback")
	}
	policy := storage.WebDomainPolicy{Mode: storage.WebDomainModeExact}
	var credRev int64
	if w.store != nil {
		policy, credRev, err = w.store.WebAuthenticationPolicy(r.Context())
		if err != nil {
			return nil, err
		}
	}
	if w.panelOrigin != "" && target.String() == w.panelOrigin {
		return &webAllowedTarget{origin: target, policyRev: policy.Revision, credRev: credRev, nearby: true}, nil
	}
	if policy.Mode == storage.WebDomainModeExact {
		if target.String() != w.publicOrigin.String() {
			return nil, errors.New("Web request host does not match the exact public origin")
		}
		return &webAllowedTarget{origin: target, policyRev: policy.Revision, credRev: credRev}, nil
	}
	for _, item := range policy.Suffixes {
		if webdomain.MatchesSuffix(target.Hostname(), item.Suffix) {
			return &webAllowedTarget{origin: target, policyRev: policy.Revision, credRev: credRev}, nil
		}
	}
	return nil, errors.New("Web request host does not match an allowed domain suffix")
}

func webTargetFromContext(r *http.Request) *webAllowedTarget {
	target, _ := r.Context().Value(webTargetContextKey{}).(*webAllowedTarget)
	return target
}

func (w *webAuthenticator) sessionOriginAllowed(ctx context.Context, session *webSession) bool {
	if session == nil {
		return false
	}
	parsed, err := webdomain.ParseRequestOrigin(session.origin)
	if err != nil || parsed.Scheme != w.publicOrigin.Scheme {
		return false
	}
	request := (&http.Request{Host: parsed.Host}).WithContext(ctx)
	target, err := w.allowedTarget(request)
	return err == nil && target.matchesSession(session)
}

func (t *webAllowedTarget) matchesSession(session *webSession) bool {
	return session != nil && session.origin == t.origin.String() && session.policyRev == t.policyRev && session.credRev == t.credRev && !(t.nearby && session.remembered)
}

func (a *App) requireWebMutation(next http.Handler) http.Handler {
	return a.requireWebSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := webSessionFromContext(r.Context())
		originValues := r.Header.Values("Origin")
		fetchSiteValues := r.Header.Values("Sec-Fetch-Site")
		csrfValues := r.Header.Values("X-CSRF-Token")
		if session == nil || len(originValues) != 1 || len(fetchSiteValues) != 1 || fetchSiteValues[0] != "same-origin" ||
			!a.webAuth.sameOriginRequest(r) || len(csrfValues) != 1 ||
			subtle.ConstantTimeCompare([]byte(csrfValues[0]), []byte(session.csrfToken)) != 1 {
			writeJobError(w, http.StatusForbidden, "forbidden", "request rejected")
			return
		}
		if a.panel != nil {
			// Authenticated and CSRF-verified change: invalidate both panels
			// whether the handler succeeds or fails.
			defer a.panel.broadcast(panelproto.EventInvalidate, struct{}{})
		}
		next.ServeHTTP(w, r)
	}), true)
}

func (a *App) requireWebSession(next http.Handler, api bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setWebNoStore(w)
		if a.webAuth == nil {
			http.NotFound(w, r)
			return
		}
		if panelRequest(r.Context()) {
			// Already authenticated by the signed identity.
			next.ServeHTTP(w, r)
			return
		}
		target, err := a.webAuth.allowedTarget(r)
		if err != nil {
			writeJobError(w, http.StatusForbidden, "forbidden", "Web request host is not allowed")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), webTargetContextKey{}, target))
		cookie, err := r.Cookie(a.webAuth.sessionCookieName())
		if err != nil {
			a.writeWebUnauthenticated(w, r, api)
			return
		}
		session := a.webAuth.authenticateForTarget(r.Context(), cookie.Value, a.now(), target)
		if !target.matchesSession(session) {
			// An older background response can arrive after a password change
			// has revoked all sessions. Clear stale cookies on page loads.
			if !api {
				a.webAuth.clearSessionCookie(w)
			}
			a.writeWebUnauthenticated(w, r, api)
			return
		}
		ctx := context.WithValue(r.Context(), webSessionContextKey{}, session)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) writeWebUnauthenticated(w http.ResponseWriter, r *http.Request, api bool) {
	if api {
		writeJobError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (a *App) handleWebLoginPage(w http.ResponseWriter, r *http.Request) {
	setWebNoStore(w)
	if a.webAuth == nil {
		http.NotFound(w, r)
		return
	}
	target := webTargetFromContext(r)
	if target == nil {
		writeJobError(w, http.StatusForbidden, "forbidden", "Web request host is not allowed")
		return
	}
	if cookie, err := r.Cookie(a.webAuth.sessionCookieName()); err == nil {
		if session := a.webAuth.authenticateForTarget(r.Context(), cookie.Value, a.now(), target); target.matchesSession(session) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		a.webAuth.clearSessionCookie(w)
	}
	a.renderWebLogin(w, r, http.StatusOK, false, false)
}

func (a *App) handleWebLogin(w http.ResponseWriter, r *http.Request) {
	setWebNoStore(w)
	if a.webAuth == nil {
		http.NotFound(w, r)
		return
	}
	target := webTargetFromContext(r)
	if target == nil || !a.webAuth.sameOriginRequest(r) {
		writeJobError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid login request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, webLoginFormBytes)
	if err := r.ParseForm(); err != nil || !validWebLoginForm(r.PostForm, !target.nearby) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid login request")
		return
	}
	remember := r.PostForm.Get("remember") == "1"
	loginCookie, err := r.Cookie(a.webAuth.loginCookieName())
	if err != nil || !a.webAuth.consumeLoginToken(loginCookie.Value, r.PostForm.Get("csrf_token"), target.origin.String(), target.policyRev, a.now()) {
		a.renderWebLoginPage(w, r, http.StatusForbidden, webLoginPageView{Expired: true, Remember: remember})
		return
	}
	if !a.webAuth.beginPasswordCheck() {
		w.Header().Set("Retry-After", "1")
		a.renderWebLoginPage(w, r, http.StatusTooManyRequests, webLoginPageView{Busy: true, Remember: remember})
		return
	}
	credential, err := a.webAuth.currentCredential(r.Context())
	valid := err == nil && credential.Revision == target.credRev && auth.VerifyPassword(credential.PasswordHash, []byte(r.PostForm.Get("password")))
	a.webAuth.endPasswordCheck()
	if !valid {
		// Only a password that was compared is called wrong.
		if err != nil || credential.Revision != target.credRev {
			a.renderWebLoginPage(w, r, http.StatusUnauthorized, webLoginPageView{Unchecked: true, Remember: remember})
			return
		}
		a.renderWebLoginPage(w, r, http.StatusUnauthorized, webLoginPageView{Failed: true, Remember: remember})
		return
	}
	now := a.now()
	device, name := webDeviceName(r.UserAgent(), r.PostForm.Get("multi_touch") == "1")
	plain, session, err := a.webAuth.createBrowserSession(r.Context(), now, target, credential, remember, device, name)
	if err != nil {
		a.renderWebLoginPage(w, r, http.StatusInternalServerError, webLoginPageView{Unchecked: true, Remember: remember})
		return
	}
	a.webAuth.setSessionCookie(w, plain, now, session.remembered)
	a.webAuth.clearLoginCookie(w)
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

func (a *App) renderWebLogin(w http.ResponseWriter, r *http.Request, status int, failed, expired bool) {
	a.renderWebLoginPage(w, r, status, webLoginPageView{Failed: failed, Expired: expired})
}

func (a *App) renderWebLoginPage(w http.ResponseWriter, r *http.Request, status int, view webLoginPageView) {
	target := webTargetFromContext(r)
	if target == nil {
		writeJobError(w, http.StatusForbidden, "forbidden", "Web request host is not allowed")
		return
	}
	token, err := a.webAuth.issueLoginToken(target.origin.String(), target.policyRev, a.now())
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not create login request")
		return
	}
	a.webAuth.setLoginCookie(w, token, a.now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	view.CSRFToken = token
	view.AllowRemember = !target.nearby
	if view.Remember {
		view.RememberAttribute = template.HTMLAttr("checked")
	}
	view.DeviceHint = true
	_ = loginTemplate.Execute(w, view)
}

func (a *App) handleWebLogout(w http.ResponseWriter, r *http.Request) {
	session := webSessionFromContext(r.Context())
	if session == nil || !a.webAuth.sameOriginRequest(r) {
		writeJobError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid logout request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, webLoginBodyBytes)
	if err := r.ParseForm(); err != nil || !exactWebForm(r.PostForm, "csrf_token") ||
		subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf_token")), []byte(session.csrfToken)) != 1 {
		writeJobError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	if err := a.webAuth.revokeSession(r.Context(), session); err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not end session")
		return
	}
	a.webAuth.clearSessionCookie(w)
	a.clearPanelCookie(w, webTargetFromContext(r))
	w.Header().Set("Location", "/login")
	w.WriteHeader(http.StatusSeeOther)
}

func (a *App) handleWebSession(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "invalid session query")
		return
	}
	session := webSessionFromContext(r.Context())
	deadline := a.webAuth.sessionDeadline(session)
	view := struct {
		Principal   string `json:"principal"`
		CSRFToken   string `json:"csrf_token"`
		ExpiresAt   int64  `json:"expires_at"`
		AgentOrigin string `json:"agent_origin,omitempty"`
		Remembered  bool   `json:"remembered"`
	}{Principal: "admin", CSRFToken: session.csrfToken, ExpiresAt: deadline.UnixMilli(), Remembered: session.remembered}
	if target := webTargetFromContext(r); a.panel != nil && target != nil && a.agentOrigin(target) != target.origin.String() {
		view.AgentOrigin = a.agentOrigin(target)
	}
	writeJSON(w, http.StatusOK, view)
}

func validWebLoginForm(values url.Values, allowRemember bool) bool {
	names := []string{"csrf_token", "password"}
	if v, ok := values["remember"]; ok {
		if !allowRemember || len(v) != 1 || v[0] != "1" {
			return false
		}
		names = append(names, "remember")
	}
	if v, ok := values["multi_touch"]; ok {
		if len(v) != 1 || v[0] != "0" && v[0] != "1" {
			return false
		}
		names = append(names, "multi_touch")
	}
	return exactWebForm(values, names...)
}

func exactWebForm(values url.Values, names ...string) bool {
	if len(values) != len(names) {
		return false
	}
	for _, name := range names {
		entries, ok := values[name]
		if !ok || len(entries) != 1 || entries[0] == "" {
			return false
		}
	}
	return true
}

func webSessionFromContext(ctx context.Context) *webSession {
	session, _ := ctx.Value(webSessionContextKey{}).(*webSession)
	return session
}

func (w *webAuthenticator) sameOriginRequest(r *http.Request) bool {
	fetchSites := r.Header.Values("Sec-Fetch-Site")
	if len(fetchSites) > 1 || (len(fetchSites) == 1 && fetchSites[0] != "same-origin") {
		return false
	}
	if len(r.Header.Values("Origin")) != 1 {
		return false
	}
	target := webTargetFromContext(r)
	if target == nil {
		var err error
		target, err = w.allowedTarget(r)
		if err != nil {
			return false
		}
	}
	origin, err := webdomain.ParseRequestOrigin(r.Header.Get("Origin"))
	return err == nil && origin.String() == target.origin.String()
}

func (w *webAuthenticator) issueLoginToken(origin string, policyRev int64, now time.Time) (string, error) {
	plain, err := randomWebToken()
	if err != nil {
		return "", err
	}
	key := webTokenKey(plain)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneLoginTokensLocked(now)
	if len(w.loginTokens) >= webLoginTokenLimit {
		w.removeOldestLoginTokenLocked()
	}
	w.loginTokens[key] = webLoginToken{expiresAt: now.Add(webLoginTokenTTL), origin: origin, policyRev: policyRev}
	return plain, nil
}

func (w *webAuthenticator) consumeLoginToken(cookie, form, origin string, policyRev int64, now time.Time) bool {
	if subtle.ConstantTimeCompare([]byte(cookie), []byte(form)) != 1 || !validWebToken(form) {
		return false
	}
	key := webTokenKey(form)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneLoginTokensLocked(now)
	token, ok := w.loginTokens[key]
	delete(w.loginTokens, key)
	return ok && token.origin == origin && token.policyRev == policyRev && now.Before(token.expiresAt)
}

func (w *webAuthenticator) createSession(now time.Time) (string, *webSession, error) {
	var policyRev, credRev int64
	if w.store != nil {
		policy, rev, err := w.store.WebAuthenticationPolicy(context.Background())
		if err != nil {
			return "", nil, err
		}
		policyRev = policy.Revision
		credRev = rev
	}
	return w.createSessionForTarget(now, w.publicOrigin.String(), policyRev, credRev)
}

func newWebSession(now time.Time, origin string, policyRev, credRev int64) (string, *webSession, error) {
	plain, err := randomWebToken()
	if err != nil {
		return "", nil, err
	}
	csrf, err := randomWebToken()
	if err != nil {
		return "", nil, err
	}
	id, err := randomWebToken()
	if err != nil {
		return "", nil, err
	}
	session := &webSession{id: id, key: webTokenKey(plain), csrfToken: csrf, createdAt: now, lastSeen: now, done: make(chan struct{}), origin: origin, policyRev: policyRev, credRev: credRev}
	return plain, session, nil
}

func (w *webAuthenticator) createSessionForTarget(now time.Time, origin string, policyRev, credRev int64) (string, *webSession, error) {
	target, err := webdomain.ParseRequestOrigin(origin)
	if err != nil {
		return "", nil, err
	}
	device, name := webDeviceName("", false)
	return w.createBrowserSession(context.Background(), now, &webAllowedTarget{origin: target, policyRev: policyRev},
		storage.WebCredential{Revision: credRev}, false, device, name)
}

func (w *webAuthenticator) createBrowserSession(ctx context.Context, now time.Time, target *webAllowedTarget,
	credential storage.WebCredential, remember bool, device, name string) (string, *webSession, error) {
	plain, session, err := newWebSession(now, target.origin.String(), target.policyRev, credential.Revision)
	if err != nil {
		return "", nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneSessionsLocked(now)
	session.deviceType, session.deviceName = device, name
	session.remembered = remember
	if remember {
		session.expiresAt = now.Add(webRememberedLifetime).Truncate(time.Millisecond)
		session.csrfToken = rememberedCSRF(plain)
		session.lastTouchAttempt = now
	}
	count, oldest := w.oldestOwnSessionLocked(remember)
	if count < webSessionLimit {
		oldest = nil
	}
	if remember {
		var evicted []string
		if oldest != nil {
			evicted = []string{oldest.id}
		}
		row := session.storageRow(credential)
		if err := w.store.SaveWebSession(ctx, row, credential.Revision, evicted); err != nil {
			return "", nil, err
		}
	}
	if oldest != nil {
		w.removeSessionLocked(oldest)
	}
	w.sessions[session.key] = session
	return plain, session, nil
}

func (w *webAuthenticator) authenticateForTarget(ctx context.Context, plain string, now time.Time, target *webAllowedTarget) *webSession {
	if !validWebToken(plain) {
		return nil
	}
	key := webTokenKey(plain)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneSessionsLocked(now)
	session := w.sessions[key]
	if session == nil {
		return nil
	}
	if target != nil && !target.matchesSession(session) {
		if session.remembered && (target.policyRev > session.policyRev || target.credRev > session.credRev) {
			_ = w.revokeSessionLocked(ctx, session)
		}
		return nil
	}
	if session.passwordFailures >= webPasswordAttemptLimit {
		_ = w.revokeSessionLocked(ctx, session)
		return nil
	}
	if session.remembered {
		if session.csrfToken == "" {
			session.csrfToken = rememberedCSRF(plain)
		}
		if now.Sub(session.lastTouchAttempt) >= time.Hour {
			session.lastTouchAttempt = now
			_ = w.store.TouchWebSession(ctx, session.id, now.UnixMilli())
		}
	}
	session.lastSeen = now
	return session
}

func (w *webAuthenticator) authenticate(plain string, now time.Time) *webSession {
	return w.authenticateForTarget(context.Background(), plain, now, nil)
}

func rememberedCSRF(plain string) string {
	mac := hmac.New(sha256.New, []byte(plain))
	mac.Write([]byte("404-probe/web-session/csrf/v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (w *webAuthenticator) sessionDeadline(session *webSession) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return sessionDeadline(session)
}

func (w *webAuthenticator) sessionStillActive(ctx context.Context, session *webSession, now time.Time) (time.Time, bool) {
	if !w.sessionOriginAllowed(ctx, session) {
		_ = w.revokeSession(ctx, session)
		return time.Time{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	current := w.sessions[session.key]
	if current != session || !now.Before(sessionDeadline(session)) {
		if current == session {
			w.expireSessionLocked(session)
		}
		return time.Time{}, false
	}
	return sessionDeadline(session), true
}

func sessionDeadline(session *webSession) time.Time {
	if session.remembered {
		return session.expiresAt
	}
	absolute := session.createdAt.Add(webSessionAbsoluteTimeout)
	idle := session.lastSeen.Add(webSessionIdleTimeout)
	if idle.Before(absolute) {
		return idle
	}
	return absolute
}

func (w *webAuthenticator) revokeSession(ctx context.Context, session *webSession) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.revokeSessionLocked(ctx, session)
}

func (w *webAuthenticator) revokeSessionLocked(ctx context.Context, session *webSession) error {
	if w.sessions[session.key] != session {
		return nil
	}
	if session.remembered {
		if err := w.store.DeleteWebSession(ctx, session.id); err != nil {
			return err
		}
	}
	w.removeSessionLocked(session)
	return nil
}

func (w *webAuthenticator) shutdown() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, session := range w.sessions {
		close(session.done)
	}
	clear(w.sessions)
	clear(w.loginTokens)
}

// beginPasswordCheck takes a hashing slot without waiting; false means every slot is busy.
func (w *webAuthenticator) beginPasswordCheck() bool {
	select {
	case w.passwordSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (w *webAuthenticator) endPasswordCheck() { <-w.passwordSlots }

func (w *webAuthenticator) pruneSessionsLocked(now time.Time) {
	for _, session := range w.sessions {
		if !now.Before(sessionDeadline(session)) {
			w.expireSessionLocked(session)
		}
	}
}

func (w *webAuthenticator) expireSessionLocked(session *webSession) {
	// Expiry is final even if SQLite cannot be cleaned up until the next start.
	if session.remembered {
		_ = w.store.DeleteWebSession(context.Background(), session.id)
	}
	w.removeSessionLocked(session)
}

func (w *webAuthenticator) oldestOwnSessionLocked(remembered bool) (int, *webSession) {
	var oldest *webSession
	var oldestAt time.Time
	count := 0
	for key, session := range w.sessions {
		if strings.HasPrefix(key, panelSessionPrefix) || session.remembered != remembered {
			continue
		}
		count++
		at := session.createdAt
		if remembered {
			at = session.lastSeen
		}
		if oldest == nil || at.Before(oldestAt) || at.Equal(oldestAt) && session.createdAt.Before(oldest.createdAt) {
			oldest, oldestAt = session, at
		}
	}
	return count, oldest
}

func (w *webAuthenticator) removeSessionLocked(session *webSession) {
	delete(w.sessions, session.key)
	select {
	case <-session.done:
	default:
		close(session.done)
	}
}

func (w *webAuthenticator) pruneLoginTokensLocked(now time.Time) {
	for key, token := range w.loginTokens {
		if !now.Before(token.expiresAt) {
			delete(w.loginTokens, key)
		}
	}
}

func (w *webAuthenticator) removeOldestLoginTokenLocked() {
	oldestKey := ""
	var oldest time.Time
	for key, token := range w.loginTokens {
		if oldestKey == "" || token.expiresAt.Before(oldest) {
			oldestKey, oldest = key, token.expiresAt
		}
	}
	delete(w.loginTokens, oldestKey)
}

func (w *webAuthenticator) sessionCookieName() string {
	if w.secureCookie {
		return "__Host-404-probe-session"
	}
	return "404-probe-dev-session"
}

func (w *webAuthenticator) loginCookieName() string {
	if w.secureCookie {
		return "__Host-404-probe-login"
	}
	return "404-probe-dev-login"
}

func (w *webAuthenticator) setSessionCookie(writer http.ResponseWriter, value string, now time.Time, remembered bool) {
	lifetime := webSessionAbsoluteTimeout
	if remembered {
		lifetime = webRememberedLifetime
	}
	http.SetCookie(writer, &http.Cookie{Name: w.sessionCookieName(), Value: value, Path: "/", Secure: w.secureCookie,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(lifetime.Seconds()), Expires: now.Add(lifetime)})
}

func (w *webAuthenticator) clearSessionCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{Name: w.sessionCookieName(), Path: "/", Secure: w.secureCookie,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1, Expires: time.Unix(1, 0)})
}

func (w *webAuthenticator) setLoginCookie(writer http.ResponseWriter, value string, now time.Time) {
	http.SetCookie(writer, &http.Cookie{Name: w.loginCookieName(), Value: value, Path: "/", Secure: w.secureCookie,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(webLoginTokenTTL.Seconds()), Expires: now.Add(webLoginTokenTTL)})
}

func (w *webAuthenticator) clearLoginCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{Name: w.loginCookieName(), Path: "/", Secure: w.secureCookie,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1, Expires: time.Unix(1, 0)})
}

func randomWebToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func validWebToken(value string) bool {
	if len(value) != 43 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == 32 && base64.RawURLEncoding.EncodeToString(decoded) == value
}

func webTokenKey(value string) string {
	hash := sha256.Sum256([]byte(value))
	return string(hash[:])
}

func setWebNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}
