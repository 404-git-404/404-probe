package panel

// Login on the panel address. Sessions are signed cookies both machines accept;
// the password hash and the credential version come over the channel.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/panelproto"
	"404-probe/internal/server"
)

const (
	reissueAfter   = 5 * time.Minute
	loginTokenTTL  = 10 * time.Minute
	loginFormLimit = 3*auth.WebPasswordMaxBytes + 128
	revokedLimit   = 1024
)

type authState struct {
	credential panelproto.Credential
	// retired is a credential version a password change through this program
	// has ended, before the channel has said what replaced it.
	retired string
	changed chan struct{} // closed when credential changes
	revoked map[string]int64
}

// session is what the cookie carries, signed.
type session struct {
	ID         string `json:"i"`
	Created    int64  `json:"c"`
	Seen       int64  `json:"s"`
	Credential string `json:"v"`
}

// discardDamaged throws away a damaged state file whose content comes back by
// itself, so that it does not keep the program from starting.
func (p *Program) discardDamaged(name string, err error) error {
	if !errors.Is(err, errStateDamaged) {
		return err
	}
	p.log.Warn("discarding a damaged panel state file", "file", name)
	return p.state.remove(name)
}

func (p *Program) loadState() error {
	// The password hash comes over the channel and the card list from the
	// browsers' reads. Logouts exist nowhere else: a damaged list stops the start.
	var credential panelproto.Credential
	err := p.state.load(credentialFile, &credential)
	if err == nil && credential != (panelproto.Credential{}) &&
		(credential.Version == "" || auth.ParsePasswordHash(credential.Hash) != nil) {
		err = errStateDamaged
	}
	if err == nil {
		p.auth.credential = credential
	} else if err = p.discardDamaged(credentialFile, err); err != nil {
		return err
	}
	var revoked []panelproto.Revocation
	if err := p.state.load(revokedFile, &revoked); err != nil {
		return err
	}
	now := p.o.Now().UnixMilli()
	for _, entry := range revoked {
		if entry.Expires > now {
			p.auth.revoked[entry.Session] = entry.Expires
		}
	}
	cards := map[string]int64{}
	if err := p.state.load(cardsFile, &cards); err == nil {
		p.cache.restoreCards(cards)
	} else if err = p.discardDamaged(cardsFile, err); err != nil {
		return err
	}
	return nil
}

func (p *Program) mac(purpose string, parts ...string) []byte {
	mac := hmac.New(sha256.New, p.o.Config.SessionKey)
	mac.Write([]byte(purpose + "\n" + strings.Join(parts, "\n")))
	return mac.Sum(nil)
}

func (p *Program) csrf(id string) string {
	return base64.RawURLEncoding.EncodeToString(p.mac("csrf", id))
}

// identity is what a browser's request is forwarded as.
func (p *Program) identity(s *session) panelproto.Identity {
	return panelproto.Identity{Role: panelproto.RoleUser, Session: s.ID, CSRF: p.csrf(s.ID),
		Created: time.UnixMilli(s.Created), Credential: s.Credential}
}

func (p *Program) encodeSession(s session) string {
	data, _ := json.Marshal(s)
	payload := base64.RawURLEncoding.EncodeToString(data)
	return payload + "." + base64.RawURLEncoding.EncodeToString(p.mac("session", payload))
}

func (p *Program) decodeSession(value string) (session, bool) {
	var s session
	payload, signature, ok := strings.Cut(value, ".")
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if !ok || len(value) > 1024 || err != nil || !hmac.Equal(got, p.mac("session", payload)) {
		return s, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	return s, err == nil && json.Unmarshal(data, &s) == nil && s.ID != ""
}

// usable reports whether a session still counts; the caller holds p.mu.
func (p *Program) usableLocked(id string, created, seen int64, credential string) bool {
	now := p.o.Now()
	return !panelproto.SessionRevoked(p.auth.revoked, id, time.UnixMilli(created), now) && credential == p.auth.credential.Version && credential != p.auth.retired &&
		now.Sub(time.UnixMilli(created)) < panelproto.SessionLifetime &&
		time.UnixMilli(created).Sub(now) <= panelproto.ReadMaxAge &&
		now.Sub(time.UnixMilli(seen)) < panelproto.SessionIdle
}

func (p *Program) cookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: "/", Secure: p.secure, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		MaxAge: int(maxAge.Seconds()), Expires: p.o.Now().Add(maxAge)}
	if maxAge <= 0 {
		c.MaxAge, c.Expires = -1, time.Unix(1, 0)
	}
	http.SetCookie(w, c)
}

func (p *Program) clearSession(w http.ResponseWriter) {
	name, _ := panelproto.CookieNames(p.secure)
	p.cookie(w, name, "", 0)
}

// authenticate reads the session cookie, renews it every five minutes of use
// and notes that someone is looking.
func (p *Program) authenticate(w http.ResponseWriter, r *http.Request) *session {
	name, _ := panelproto.CookieNames(p.secure)
	cookie, err := r.Cookie(name)
	if err != nil {
		return nil
	}
	s, ok := p.decodeSession(cookie.Value)
	if !ok {
		return nil
	}
	now := p.o.Now()
	p.mu.Lock()
	ok = p.usableLocked(s.ID, s.Created, s.Seen, s.Credential)
	if ok {
		p.watched, p.active[s.ID] = now, now
	}
	p.mu.Unlock()
	if !ok {
		return nil
	}
	if now.Sub(time.UnixMilli(s.Seen)) >= reissueAfter {
		s.Seen = now.UnixMilli()
		p.cookie(w, name, p.encodeSession(s), time.UnixMilli(s.Created).Add(panelproto.SessionLifetime).Sub(now))
		p.reportBrowserSession(&s)
	}
	return &s
}

// The browser can still sign in and renew its cookie when upstream is lost.
func (p *Program) reportBrowserSession(s *session) {
	identity := p.identity(s)
	go p.fetch("/api/v1/web/session", identity)
}

// setCredential takes what the channel says is current.
func (p *Program) setCredential(credential panelproto.Credential) {
	p.mu.Lock()
	changed := p.setCredentialLocked(credential)
	p.mu.Unlock()
	if changed {
		p.credentialChanged(credential)
	}
}

func (p *Program) setCredentialLocked(credential panelproto.Credential) bool {
	if credential.Version == "" || auth.ParsePasswordHash(credential.Hash) != nil || p.auth.credential == credential {
		return false
	}
	p.auth.credential = credential
	close(p.auth.changed)
	p.auth.changed = make(chan struct{})
	return true
}

// credentialChanged keeps the new hash for a restart and ends older streams.
func (p *Program) credentialChanged(credential panelproto.Credential) {
	if err := p.state.save(credentialFile, credential); err != nil {
		p.log.Error("save the panel credential", "error", err)
	}
	p.kick(func(s *browserStream) bool { return s.session.Credential != credential.Version })
}

// retireCredential ends every session of the current password at once, after it
// was changed here, and waits a moment for the channel to bring the new one.
func (p *Program) retireCredential(version string) {
	p.mu.Lock()
	p.auth.retired = version
	changed, current := p.auth.changed, p.auth.credential.Version
	p.mu.Unlock()
	p.kick(func(s *browserStream) bool { return s.session.Credential == version })
	if current != version {
		return
	}
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
	case <-p.background.Done():
	}
}

// revocationsLocked lists the logouts still worth remembering.
func (p *Program) revocationsLocked() []panelproto.Revocation {
	now := p.o.Now().UnixMilli()
	list := []panelproto.Revocation{}
	for id, expires := range p.auth.revoked {
		if expires <= now {
			delete(p.auth.revoked, id)
			continue
		}
		list = append(list, panelproto.Revocation{Session: id, Expires: expires})
	}
	slices.SortFunc(list, func(a, b panelproto.Revocation) int { return strings.Compare(a.Session, b.Session) })
	return list
}

// revoke records logouts, keeps them on disk and ends those streams. It reports
// whether any was new.
func (p *Program) revoke(entries []panelproto.Revocation) bool {
	now := p.o.Now()
	latest := now.Add(panelproto.SessionLifetime + panelproto.ReadMaxAge).UnixMilli()
	added := false
	p.mu.Lock()
	for _, entry := range entries {
		entry.Expires = min(entry.Expires, latest)
		if entry.Session == "" || len(entry.Session) > 128 || entry.Expires <= now.UnixMilli() || p.auth.revoked[entry.Session] >= entry.Expires {
			continue
		}
		if len(p.auth.revoked) >= revokedLimit {
			p.revocationsLocked()
		}
		p.auth.revoked[entry.Session] = entry.Expires
		delete(p.pageAt, entry.Session)
		added = true
	}
	var list []panelproto.Revocation
	if added {
		list = p.revocationsLocked()
	}
	p.mu.Unlock()
	if !added {
		return false
	}
	if err := p.state.save(revokedFile, list); err != nil {
		p.log.Error("save panel logouts", "error", err)
	}
	p.kick(func(s *browserStream) bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return panelproto.SessionRevoked(p.auth.revoked, s.session.ID, time.UnixMilli(s.session.Created), now)
	})
	return true
}

func (p *Program) endSession(s *session) {
	p.revoke([]panelproto.Revocation{{Session: s.ID, Expires: time.UnixMilli(s.Created).Add(panelproto.SessionLifetime).UnixMilli()}})
}

// sameOrigin is the browser check of the Server, against the panel address.
func (p *Program) sameOrigin(r *http.Request) bool {
	sites := r.Header.Values("Sec-Fetch-Site")
	if len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" || len(r.Header.Values("Origin")) != 1 {
		return false
	}
	return r.Header.Get("Origin") == p.o.Config.PanelOrigin
}

func random32() string {
	value := make([]byte, 32)
	_, _ = rand.Read(value) // never fails
	return base64.RawURLEncoding.EncodeToString(value)
}

func (p *Program) issueLoginToken() string {
	payload := random32() + "." + strconv.FormatInt(p.o.Now().Add(loginTokenTTL).UnixMilli(), 10)
	return payload + "." + base64.RawURLEncoding.EncodeToString(p.mac("login", payload))
}

func (p *Program) validLoginToken(cookie, form string) bool {
	if subtle.ConstantTimeCompare([]byte(cookie), []byte(form)) != 1 || len(form) > 256 {
		return false
	}
	cut := strings.LastIndexByte(form, '.')
	if cut < 0 {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(form[cut+1:])
	if err != nil || !hmac.Equal(got, p.mac("login", form[:cut])) {
		return false
	}
	_, expires, ok := strings.Cut(form[:cut], ".")
	n, err := strconv.ParseInt(expires, 10, 64)
	return ok && err == nil && p.o.Now().Before(time.UnixMilli(n))
}

func (p *Program) renderLogin(w http.ResponseWriter, status int, failed, expired, busy bool) {
	token := p.issueLoginToken()
	_, loginCookie := panelproto.CookieNames(p.secure)
	p.cookie(w, loginCookie, token, loginTokenTTL)
	server.RenderLogin(w, status, token, failed, expired, busy)
}

func (p *Program) serveLogin(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if p.authenticate(w, r) != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		p.renderLogin(w, http.StatusOK, false, false, false)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !p.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid login request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginFormLimit)
	if err := r.ParseForm(); err != nil || len(r.PostForm) != 2 || len(r.PostForm["csrf_token"]) != 1 || len(r.PostForm["password"]) != 1 || r.PostForm.Get("password") == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid login request")
		return
	}
	_, loginCookie := panelproto.CookieNames(p.secure)
	token, err := r.Cookie(loginCookie)
	if err != nil || !p.validLoginToken(token.Value, r.PostForm.Get("csrf_token")) {
		p.renderLogin(w, http.StatusForbidden, false, true, false)
		return
	}
	select {
	case p.passwordSlots <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "1")
		p.renderLogin(w, http.StatusTooManyRequests, false, false, true)
		return
	}
	p.mu.Lock()
	credential, retired := p.auth.credential, p.auth.retired
	p.mu.Unlock()
	// Nothing to check against until the channel has delivered the hash.
	known := credential.Version != "" && credential.Version != retired
	valid := known && auth.VerifyPassword(credential.Hash, []byte(r.PostForm.Get("password")))
	<-p.passwordSlots
	if !known {
		w.Header().Set("Retry-After", "1")
		p.renderLogin(w, http.StatusServiceUnavailable, false, false, true)
		return
	}
	if !valid {
		p.renderLogin(w, http.StatusUnauthorized, true, false, false)
		return
	}
	now := p.o.Now().UnixMilli()
	s := session{ID: random32(), Created: now, Seen: now, Credential: credential.Version}
	name, _ := panelproto.CookieNames(p.secure)
	p.cookie(w, name, p.encodeSession(s), panelproto.SessionLifetime)
	p.cookie(w, loginCookie, "", 0)
	p.reportBrowserSession(&s)
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

func (p *Program) serveLogout(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s := p.authenticate(w, r)
	if s == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !p.sameOrigin(r) || err != nil || mediaType != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		writeError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<10)
	if err := r.ParseForm(); err != nil || len(r.PostForm) != 1 || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf_token")), []byte(p.csrf(s.ID))) != 1 {
		writeError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	// Here at once; the other machine over the Server on duty, now or when the
	// channel is back.
	p.endSession(s)
	p.sendRevocations()
	w.Header().Del("Set-Cookie") // a renewal made by authenticate
	p.clearSession(w)
	w.Header().Set("Location", "/login")
	w.WriteHeader(http.StatusSeeOther)
}

func (p *Program) serveSession(w http.ResponseWriter, r *http.Request, s *session) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "invalid_query", "invalid session query")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Principal   string `json:"principal"`
		CSRFToken   string `json:"csrf_token"`
		ExpiresAt   int64  `json:"expires_at"`
		AgentOrigin string `json:"agent_origin"`
		Remembered  bool   `json:"remembered"`
	}{"admin", p.csrf(s.ID), min(s.Created+panelproto.SessionLifetime.Milliseconds(), p.o.Now().Add(panelproto.SessionIdle).UnixMilli()), p.o.Config.AgentOrigin, false})
}
