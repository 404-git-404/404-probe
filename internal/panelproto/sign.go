package panelproto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Headers of a request from a panel program to a Server. Browser cookies never
// cross; the signed identity replaces them.
const (
	HeaderRole       = "X-404-Panel-Role"
	HeaderSession    = "X-404-Panel-Session"
	HeaderCSRF       = "X-404-Panel-Csrf"
	HeaderCreated    = "X-404-Panel-Created"
	HeaderCredential = "X-404-Panel-Credential"
	HeaderSentAt     = "X-404-Panel-Sent-At"
	HeaderTime       = "X-404-Panel-Time"
	HeaderNonce      = "X-404-Panel-Nonce"
	HeaderBody       = "X-404-Panel-Body"
	HeaderSignature  = "X-404-Panel-Signature"
	// HeaderServer marks an answer that came from a Server which understood the
	// panel request, as opposed to Cloudflare or anything else on the way.
	HeaderServer = "X-404-Panel-Server"
)

// Roles of a signed request.
const (
	RoleChannel    = "channel"    // the stream and the logout notices
	RoleUser       = "user"       // on behalf of a logged-in browser
	RoleBackground = "background" // the panel's own reads of what it keeps
)

const (
	// MutationMaxAge is how old a change may be, counted from when the Worker
	// sent it, and how old its signature may be.
	MutationMaxAge = 30 * time.Second
	// ReadMaxAge tolerates the clock difference HA itself allows.
	ReadMaxAge = time.Minute
)

// Identity is what a request is signed for.
type Identity struct {
	Role       string
	Session    string
	CSRF       string
	Created    time.Time
	Credential string
	SentAt     time.Time // zero unless the request changes something
}

var identityHeaders = []string{HeaderRole, HeaderSession, HeaderCSRF, HeaderCreated, HeaderCredential, HeaderSentAt, HeaderTime, HeaderNonce, HeaderBody}

func millis(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return strconv.FormatInt(t.UnixMilli(), 10)
}

func signature(key []byte, method, requestURI string, header http.Header) []byte {
	mac := hmac.New(sha256.New, key)
	var text strings.Builder
	text.WriteString("404-panel-v1\n" + method + "\n" + requestURI)
	for _, name := range identityHeaders {
		text.WriteString("\n" + header.Get(name))
	}
	mac.Write([]byte(text.String()))
	return mac.Sum(nil)
}

// Signed reports whether a request claims a panel identity at all.
func Signed(r *http.Request) bool { return r.Header.Get(HeaderSignature) != "" }

// Sign adds the identity to a request whose body is exactly body.
func Sign(r *http.Request, key []byte, identity Identity, body []byte, now time.Time) {
	nonce := make([]byte, 18)
	_, _ = rand.Read(nonce) // never fails
	hash := sha256.Sum256(body)
	for name, value := range map[string]string{
		HeaderRole: identity.Role, HeaderSession: identity.Session, HeaderCSRF: identity.CSRF,
		HeaderCreated: millis(identity.Created), HeaderCredential: identity.Credential, HeaderSentAt: millis(identity.SentAt),
		HeaderTime: millis(now), HeaderNonce: base64.RawURLEncoding.EncodeToString(nonce), HeaderBody: hex.EncodeToString(hash[:]),
	} {
		r.Header.Set(name, value)
	}
	r.Header.Set(HeaderSignature, base64.RawURLEncoding.EncodeToString(signature(key, r.Method, r.URL.RequestURI(), r.Header)))
}

var (
	ErrSignature = errors.New("panel signature is not valid")
	ErrExpired   = errors.New("panel request is too old")
	ErrReplayed  = errors.New("panel request was already used")
)

// Verifier checks signed requests and remembers their nonces.
type Verifier struct {
	Key    []byte
	Now    func() time.Time
	MaxAge time.Duration // of a change; MutationMaxAge unless a test shortens it

	mu     sync.Mutex
	nonces map[string]time.Time
	sweep  time.Time
}

const nonceLimit = 1 << 16

// Verify takes the whole body so that a request held on the way is judged by
// when its last byte arrived, not its first.
func (v *Verifier) Verify(r *http.Request, body []byte) (Identity, error) {
	var identity Identity
	for _, name := range append([]string{HeaderSignature}, identityHeaders...) {
		values := r.Header.Values(name)
		if len(values) > 1 || len(values) == 1 && (len(values[0]) > 256 || strings.ContainsAny(values[0], "\r\n")) {
			return identity, ErrSignature
		}
	}
	got, err := base64.RawURLEncoding.DecodeString(r.Header.Get(HeaderSignature))
	if err != nil || !hmac.Equal(got, signature(v.Key, r.Method, r.URL.RequestURI(), r.Header)) {
		return identity, ErrSignature
	}
	hash := sha256.Sum256(body)
	if r.Header.Get(HeaderBody) != hex.EncodeToString(hash[:]) {
		return identity, ErrSignature
	}
	parse := func(name string) (time.Time, bool) {
		value := r.Header.Get(name)
		if value == "" {
			return time.Time{}, true
		}
		n, err := strconv.ParseInt(value, 10, 64)
		return time.UnixMilli(n), err == nil && n > 0
	}
	signed, ok1 := parse(HeaderTime)
	created, ok2 := parse(HeaderCreated)
	sent, ok3 := parse(HeaderSentAt)
	nonce := r.Header.Get(HeaderNonce)
	identity = Identity{Role: r.Header.Get(HeaderRole), Session: r.Header.Get(HeaderSession), CSRF: r.Header.Get(HeaderCSRF),
		Created: created, Credential: r.Header.Get(HeaderCredential), SentAt: sent}
	if !ok1 || !ok2 || !ok3 || signed.IsZero() || len(nonce) < 16 {
		return identity, ErrSignature
	}
	now := v.Now()
	maxAge, sinceSigned := ReadMaxAge, now.Sub(signed)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if maxAge = v.MaxAge; maxAge == 0 {
			maxAge = MutationMaxAge
		}
		if identity.Role == RoleUser && (sent.IsZero() || now.Sub(sent) > maxAge || sent.Sub(now) > maxAge) {
			return identity, ErrExpired
		}
	}
	if sinceSigned > maxAge || sinceSigned < -maxAge {
		return identity, ErrExpired
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.nonces == nil {
		v.nonces = make(map[string]time.Time)
	}
	if now.Sub(v.sweep) > 10*time.Second || len(v.nonces) >= nonceLimit {
		v.sweep = now
		for name, until := range v.nonces {
			if now.After(until) {
				delete(v.nonces, name)
			}
		}
	}
	if _, used := v.nonces[nonce]; used {
		return identity, ErrReplayed
	}
	if len(v.nonces) >= nonceLimit {
		return identity, ErrReplayed
	}
	// Kept past the last moment the same signature could be accepted.
	v.nonces[nonce] = signed.Add(2 * ReadMaxAge)
	return identity, nil
}
