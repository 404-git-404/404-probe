package server

// The Server's side of the nearby panel (only with --panel-config): the channel
// the panel programs listen on, and the signed identity they forward a browser's
// requests with.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"404-probe/internal/panelproto"
)

const (
	panelHeartbeat      = 5 * time.Second
	panelCredentialPoll = time.Second
	panelBodyLimit      = 8 << 20
	panelRevokeLimit    = 64 << 10
	panelRevocations    = 1024
	// Panel sessions are kept apart from the Server's own, so that they neither
	// use up its limit nor push a direct login out.
	panelSessionPrefix = "panel:"
	panelSessionLimit  = 64
)

type panelServer struct {
	node, agentOrigin, panelOrigin string
	verifier                       panelproto.Verifier
	heartbeat                      time.Duration

	mu      sync.Mutex
	revoked map[string]int64
	streams map[chan []byte]struct{}
}

type panelRequestKey struct{}

// WithPanel turns on the nearby panel. Only the node name, the two public
// addresses and the peer key are used.
func WithPanel(config panelproto.Config) Option {
	return func(app *App) error {
		if app.panel != nil || len(config.PeerKey) != 32 || config.PanelOrigin == "" || config.AgentOrigin == "" {
			return errors.New("invalid panel configuration")
		}
		app.panel = &panelServer{node: config.Node, agentOrigin: config.AgentOrigin, panelOrigin: config.PanelOrigin,
			heartbeat: panelHeartbeat, revoked: make(map[string]int64), streams: make(map[chan []byte]struct{})}
		app.panel.verifier = panelproto.Verifier{Key: config.PeerKey, Now: func() time.Time { return app.now() }}
		return nil
	}
}

// WithPanelTiming shortens the channel heartbeat and the age limit of changes;
// only tests use it.
func WithPanelTiming(heartbeat, maxAge time.Duration) Option {
	return func(app *App) error {
		if app.panel == nil {
			return errors.New("panel timing needs a panel")
		}
		app.panel.heartbeat, app.panel.verifier.MaxAge = heartbeat, maxAge
		return nil
	}
}

// WithClock replaces the Server's clock; only tests use it, for tests of the
// panel program that need the Server to be slow or at a given time.
func WithClock(now func() time.Time) Option {
	return func(app *App) error {
		app.now = now
		return nil
	}
}

// agentOrigin is the address Agents use, for commands shown to someone who
// opened target. They must never point at the panel address.
func (a *App) agentOrigin(target *webAllowedTarget) string {
	if a.panel != nil && target.origin.String() == a.panel.panelOrigin {
		return a.panel.agentOrigin
	}
	return target.origin.String()
}

func panelRequest(ctx context.Context) bool {
	signed, _ := ctx.Value(panelRequestKey{}).(bool)
	return signed
}

func (a *App) panelRejected(w http.ResponseWriter) {
	setWebNoStore(w)
	writeJobError(w, http.StatusForbidden, "panel_rejected", "panel request rejected")
}

// panelAllows limits what each role may ask for, whatever it was signed with.
func panelAllows(r *http.Request, role string) bool {
	path, ok := panelproto.CleanPath(r.URL)
	if !ok {
		return false
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch role {
	case panelproto.RoleUser:
		if read {
			return (panelproto.Web(path) || panelproto.StaticPath(path)) && path != "/login" && path != "/logout"
		}
		return strings.HasPrefix(path, "/api/v1/web/")
	case panelproto.RoleBackground:
		if panelproto.Open(path) {
			return read && r.URL.RawQuery == ""
		}
		if path == "/api/v1/web/backup/restore/outcome" {
			return read
		}
		if r.Method != http.MethodGet {
			return false
		}
		if _, ok := panelproto.Kept(path, r.URL.RawQuery); ok {
			return true
		}
		if path == panelproto.BatchPath {
			_, ok := panelproto.BatchReads(r.URL.RawQuery)
			return ok
		}
		return false
	}
	return false
}

// panelIdentity accepts a signed request from a panel program in place of a
// browser cookie, and tells the panel programs about every change made here.
func (a *App) panelIdentity(next http.Handler) http.Handler {
	if a.panel == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/ha/panel/") {
			next.ServeHTTP(w, r)
			return
		}
		if !panelproto.Signed(r) || a.webAuth == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set(panelproto.HeaderServer, "1")
		var body []byte
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			var err error
			if body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, panelBodyLimit)); err != nil {
				a.panelRejected(w)
				return
			}
			r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		}
		identity, err := a.panel.verifier.Verify(r, body)
		if errors.Is(err, panelproto.ErrExpired) {
			setWebNoStore(w)
			writeJobError(w, http.StatusConflict, "request_expired", "请求已过期")
			return
		}
		if err != nil || !panelAllows(r, identity.Role) {
			a.panelRejected(w)
			return
		}
		target, session, err := a.panelSessionFor(r.Context(), identity)
		if errors.Is(err, errPanelSessionEnded) {
			setWebNoStore(w)
			writeJobError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		if err != nil {
			a.logger.Error("read Web authentication for a panel request", "error", err)
			setWebNoStore(w)
			writeJobError(w, http.StatusServiceUnavailable, "internal_error", "could not authenticate")
			return
		}
		ctx := context.WithValue(r.Context(), panelRequestKey{}, true)
		ctx = context.WithValue(ctx, webTargetContextKey{}, target)
		ctx = context.WithValue(ctx, webSessionContextKey{}, session)
		// The browser checks used the panel address; so do the handlers.
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

var errPanelSessionEnded = errors.New("panel session has ended")

func (a *App) panelCredential(ctx context.Context) (panelproto.Credential, int64, error) {
	credential, err := a.webAuth.currentCredential(ctx)
	if err != nil {
		return panelproto.Credential{}, 0, err
	}
	return panelproto.Credential{Version: panelproto.CredentialVersion(credential.Revision, credential.PasswordHash), Hash: credential.PasswordHash}, credential.Revision, nil
}

// panelSessionFor makes the Server's own session object for a signed identity,
// so that the permission, CSRF and origin checks run exactly as they do for a
// browser that logged in here.
func (a *App) panelSessionFor(ctx context.Context, identity panelproto.Identity) (*webAllowedTarget, *webSession, error) {
	origin, err := parseWebPublicOrigin(a.panel.panelOrigin, true)
	if err != nil {
		return nil, nil, err
	}
	policy, _, err := a.store.WebAuthenticationPolicy(ctx)
	if err != nil {
		return nil, nil, err
	}
	credential, revision, err := a.panelCredential(ctx)
	if err != nil {
		return nil, nil, err
	}
	target := &webAllowedTarget{origin: origin, policyRev: policy.Revision, credRev: revision}
	now := a.now()
	fresh := func(key, csrf string, created time.Time) *webSession {
		return &webSession{key: key, csrfToken: csrf, createdAt: created, lastSeen: now, done: make(chan struct{}),
			origin: origin.String(), policyRev: policy.Revision, credRev: revision}
	}
	if identity.Role == panelproto.RoleBackground {
		return target, fresh(panelSessionPrefix, "", now), nil
	}
	if identity.Credential != credential.Version || !validWebToken(identity.Session) || !validWebToken(identity.CSRF) ||
		identity.Created.IsZero() || now.Sub(identity.Created) >= panelproto.SessionLifetime ||
		identity.Created.Sub(now) > panelproto.ReadMaxAge || a.panel.isRevoked(identity.Session, identity.Created, now) {
		return nil, nil, errPanelSessionEnded
	}
	// The absolute timeout counts from the signed creation time, but never
	// starts in this Server's future.
	created := identity.Created
	if created.After(now) {
		created = now
	}
	key := panelSessionPrefix + identity.Session
	wa := a.webAuth
	wa.mu.Lock()
	defer wa.mu.Unlock()
	wa.pruneSessionsLocked(now)
	if a.panel.isRevoked(identity.Session, identity.Created, now) {
		return nil, nil, errPanelSessionEnded
	}
	if session := wa.sessions[key]; session != nil && session.credRev == revision && session.policyRev == policy.Revision && session.csrfToken == identity.CSRF {
		session.lastSeen = now
		return target, session, nil
	} else if session != nil {
		wa.removeSessionLocked(session)
	}
	wa.removeOldestPanelSessionLocked()
	session := fresh(key, identity.CSRF, created)
	wa.sessions[key] = session
	return target, session, nil
}

func (w *webAuthenticator) removeOldestPanelSessionLocked() {
	var oldest *webSession
	count := 0
	for key, session := range w.sessions {
		if strings.HasPrefix(key, panelSessionPrefix) {
			count++
			if oldest == nil || session.lastSeen.Before(oldest.lastSeen) {
				oldest = session
			}
		}
	}
	if count >= panelSessionLimit {
		w.removeSessionLocked(oldest)
	}
}

func (p *panelServer) isRevoked(session string, created, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return panelproto.SessionRevoked(p.revoked, session, created, now)
}

func (p *panelServer) revocations(now time.Time) []panelproto.Revocation {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := []panelproto.Revocation{}
	for session, expires := range p.revoked {
		if expires <= now.UnixMilli() {
			delete(p.revoked, session)
			continue
		}
		list = append(list, panelproto.Revocation{Session: session, Expires: expires})
	}
	return list
}

// revokePanelSessions records logouts, ends their sessions here and tells the
// other panel program.
func (a *App) revokePanelSessions(list []panelproto.Revocation) {
	now := a.now()
	latest := now.Add(panelproto.SessionLifetime + panelproto.ReadMaxAge).UnixMilli()
	added := []panelproto.Revocation{}
	a.panel.mu.Lock()
	for _, entry := range list {
		entry.Expires = min(entry.Expires, latest)
		if entry.Session != panelproto.AllSessions && !validWebToken(entry.Session) || entry.Expires <= now.UnixMilli() || a.panel.revoked[entry.Session] >= entry.Expires {
			continue
		}
		if len(a.panel.revoked) >= panelRevocations {
			for session, expires := range a.panel.revoked {
				if expires <= now.UnixMilli() {
					delete(a.panel.revoked, session)
				}
			}
		}
		a.panel.revoked[entry.Session] = entry.Expires
		added = append(added, entry)
	}
	a.panel.mu.Unlock()
	if len(added) == 0 {
		return
	}
	wa := a.webAuth
	wa.mu.Lock()
	for key, session := range wa.sessions {
		if id, ok := strings.CutPrefix(key, panelSessionPrefix); ok && a.panel.isRevoked(id, session.createdAt, now) {
			wa.removeSessionLocked(session)
		}
	}
	wa.mu.Unlock()
	a.panel.broadcast(panelproto.EventRevoked, added)
}

func panelFrame(event string, data []byte) []byte {
	frame := make([]byte, 0, len(event)+len(data)+16)
	frame = append(frame, "event: "...)
	frame = append(frame, event...)
	frame = append(frame, "\ndata: "...)
	frame = append(frame, data...)
	return append(frame, "\n\n"...)
}

// broadcast sends a channel event to every panel program. One that cannot keep
// up is cut off; reconnecting drops everything it kept.
func (p *panelServer) broadcast(event string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	frame := panelFrame(event, data)
	p.mu.Lock()
	defer p.mu.Unlock()
	for ch := range p.streams {
		select {
		case ch <- frame:
		default:
			close(ch)
			delete(p.streams, ch)
		}
	}
}

func (p *panelServer) subscribe() (chan []byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.streams) >= 8 {
		return nil, false
	}
	ch := make(chan []byte, 64)
	p.streams[ch] = struct{}{}
	return ch, true
}

func (p *panelServer) unsubscribe(ch chan []byte) {
	p.mu.Lock()
	delete(p.streams, ch)
	p.mu.Unlock()
}

func (a *App) panelRoutes(mux *http.ServeMux) {
	if a.panel == nil {
		return
	}
	mux.HandleFunc("GET "+panelproto.StreamPath, a.handlePanelStream)
	mux.HandleFunc("POST "+panelproto.RevokePath, a.handlePanelRevoke)
}

func (a *App) verifyChannel(w http.ResponseWriter, r *http.Request, body []byte) bool {
	setWebNoStore(w)
	w.Header().Set(panelproto.HeaderServer, "1")
	identity, err := a.panel.verifier.Verify(r, body)
	if err != nil || identity.Role != panelproto.RoleChannel || a.webAuth == nil {
		a.panelRejected(w)
		return false
	}
	return true
}

func (a *App) handlePanelRevoke(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, panelRevokeLimit))
	if err != nil || !a.verifyChannel(w, r, body) {
		if err != nil {
			a.panelRejected(w)
		}
		return
	}
	var list []panelproto.Revocation
	if json.Unmarshal(body, &list) != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid logout notice")
		return
	}
	a.revokePanelSessions(list)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handlePanelStream(w http.ResponseWriter, r *http.Request) {
	if !a.verifyChannel(w, r, nil) {
		return
	}
	// Subscribe before reading what the first event carries: nothing that
	// changes in between is lost.
	events, ok := a.hub.subscribe()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "too many event subscribers")
		return
	}
	defer a.hub.unsubscribe(events)
	control, ok := a.panel.subscribe()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "too many panel programs")
		return
	}
	defer a.panel.unsubscribe(control)
	credential, _, err := a.panelCredential(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read Web authentication")
		return
	}
	hello := panelproto.Hello{Version: a.buildInfo.Version, Commit: a.buildInfo.Commit, Node: a.panel.node,
		Credential: credential, Revoked: a.panel.revocations(a.now())}
	if a.haAuthority != nil {
		hello.Term = a.haAuthority.Lease().Term
	}
	data, err := json.Marshal(hello)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not start the channel")
		return
	}
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(frame []byte) bool {
		return writeSSEFrame(w, controller, frame, a.now(), sseFrameWriteTimeout) == nil
	}
	if !send(panelFrame(panelproto.EventHello, data)) {
		return
	}
	heartbeat := time.NewTicker(a.panel.heartbeat)
	defer heartbeat.Stop()
	poll := time.NewTicker(min(panelCredentialPoll, a.panel.heartbeat))
	defer poll.Stop()
	// A password change is announced on the channel before any later event.
	checkCredential := func() bool {
		current, _, err := a.panelCredential(r.Context())
		if err != nil || current.Version == credential.Version {
			return true
		}
		credential = current
		data, err := json.Marshal(current)
		return err == nil && send(panelFrame(panelproto.EventCredential, data))
	}
	for {
		select {
		case <-a.shutdown.Done():
			return
		case <-r.Context().Done():
			return
		case message, open := <-events:
			if !open {
				return
			}
			a.hub.consumed(events, len(message))
			if !send(panelFrame(panelproto.PageEvent(message), message)) {
				return
			}
		case frame, open := <-control:
			// A nil frame only asks for the credential to be read again.
			if !open || frame != nil && !send(frame) || frame == nil && !checkCredential() {
				return
			}
		case <-poll.C:
			if !checkCredential() {
				return
			}
		case <-heartbeat.C:
			// A Server that lost its duty falls silent, so the panels leave it.
			if a.haAuthority != nil && !a.haAuthority.Serving() {
				return
			}
			if !send(panelFrame(panelproto.EventHeartbeat, []byte("{}"))) {
				return
			}
		}
	}
}

// panelCredentialChanged makes every channel read the credential now.
func (a *App) panelCredentialChanged() {
	if a.panel == nil {
		return
	}
	a.panel.mu.Lock()
	defer a.panel.mu.Unlock()
	for ch := range a.panel.streams {
		select {
		case ch <- nil:
		default: // the poll catches up
		}
	}
}

// clearPanelCookie logs the browser out of the panel as well when it logs out of
// a Server it reached through the panel address (Worker failing open).
func (a *App) clearPanelCookie(w http.ResponseWriter, target *webAllowedTarget) {
	if a.panel == nil || target == nil || target.origin.String() != a.panel.panelOrigin {
		return
	}
	secure := target.origin.Scheme == "https"
	name, _ := panelproto.CookieNames(secure)
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/", Secure: secure, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1, Expires: time.Unix(1, 0)})
}
