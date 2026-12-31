package panelproto

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testKey(b byte) Key { return Key(strings.Repeat(string(rune(b)), 32)) }

func TestSignatures(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	verifier := &Verifier{Key: testKey('k'), Now: func() time.Time { return now }}
	body := []byte(`{"name":"x"}`)
	signed := func(method string, identity Identity, at time.Time) *http.Request {
		r := httptest.NewRequest(method, "/api/v1/web/agents/a/name?x=1", nil)
		Sign(r, testKey('k'), identity, body, at)
		return r
	}
	identity := Identity{Role: RoleUser, Session: "s", CSRF: "c", Created: now.Add(-time.Hour), Credential: "0-ab", SentAt: now}
	r := signed(http.MethodPut, identity, now)
	got, err := verifier.Verify(r, body)
	if err != nil || got.Role != RoleUser || got.Session != "s" || got.CSRF != "c" || !got.Created.Equal(identity.Created) || got.Credential != "0-ab" {
		t.Fatalf("verify = %+v, %v", got, err)
	}
	if _, err := verifier.Verify(r, body); !errors.Is(err, ErrReplayed) {
		t.Fatalf("second use = %v", err)
	}
	for name, change := range map[string]func(*http.Request){
		"method":     func(r *http.Request) { r.Method = http.MethodPost },
		"path":       func(r *http.Request) { r.URL.Path += "x" },
		"query":      func(r *http.Request) { r.URL.RawQuery = "x=2" },
		"session":    func(r *http.Request) { r.Header.Set(HeaderSession, "other") },
		"sent":       func(r *http.Request) { r.Header.Set(HeaderSentAt, "1800000000001") },
		"credential": func(r *http.Request) { r.Header.Add(HeaderCredential, "1-cd") },
		"signature":  func(r *http.Request) { r.Header.Set(HeaderSignature, "AAAA") },
	} {
		r := signed(http.MethodPut, identity, now)
		change(r)
		if _, err := verifier.Verify(r, body); !errors.Is(err, ErrSignature) {
			t.Errorf("changed %s: %v", name, err)
		}
	}
	if _, err := verifier.Verify(signed(http.MethodPut, identity, now), []byte("{}")); !errors.Is(err, ErrSignature) {
		t.Errorf("changed body: %v", err)
	}

	age := func(method string, sent, at time.Duration) error {
		identity := identity
		identity.SentAt = now.Add(-sent)
		_, err := verifier.Verify(signed(method, identity, now.Add(-at)), body)
		return err
	}
	for _, c := range []struct {
		name       string
		method     string
		sent, sign time.Duration
		ok         bool
	}{
		{"change at the limit", http.MethodPut, MutationMaxAge, 0, true},
		{"change too long after the Worker", http.MethodPut, MutationMaxAge + time.Millisecond, 0, false},
		{"change from the future", http.MethodPut, -MutationMaxAge - time.Millisecond, 0, false},
		{"change with an old signature", http.MethodPut, 0, MutationMaxAge + time.Millisecond, false},
		{"change signed in the future", http.MethodPut, 0, -MutationMaxAge - time.Millisecond, false},
		{"read within the clock tolerance", http.MethodGet, 0, ReadMaxAge, true},
		{"old read", http.MethodGet, 0, ReadMaxAge + time.Millisecond, false},
		{"signed in the future", http.MethodGet, 0, -ReadMaxAge - time.Millisecond, false},
	} {
		if err := age(c.method, c.sent, c.sign); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrExpired) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	missing := identity
	missing.SentAt = time.Time{}
	if _, err := verifier.Verify(signed(http.MethodPut, missing, now), body); !errors.Is(err, ErrExpired) {
		t.Errorf("a browser change without its time: %v", err)
	}
}

func TestPaths(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for raw, ok := range map[string]bool{
		"/": true, "/api/v1/web/dashboard": true, "/assets/x/y.js": true,
		"/a/../b": false, "/a/%2e%2e/b": false, "/a%2fb": false, "/a//b": false, "//a": false, "/a/.": false, "/a%5cb": false, "/a%00": false, "/a%252e": false,
	} {
		u, err := url.ParseRequestURI(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, got := CleanPath(u); got != ok {
			t.Errorf("CleanPath(%q) = %v", raw, got)
		}
	}
	agent := "/api/v1/web/agents/" + id
	for target, kind := range map[string]Kind{
		"/api/v1/web/dashboard": Dashboard, "/api/v1/web/dashboard?ids=" + id: NotKept,
		agent: Detail, agent + "?x=1": NotKept, "/api/v1/web/agents/short": NotKept,
		agent + "/resources/history?hours=24": Card, agent + "/resources/history?hours=168": NotKept, agent + "/resources/history": NotKept,
		agent + "/network-quality/v3/history?view=1day&target_id=" + id: Card, agent + "/network-quality/v3/history?target_id=" + id + "&view=7day": NotKept,
		agent + "/network-quality/v4/config": Card, agent + "/network-quality/v5/card?family=ipv6": Card,
		agent + "/network-quality/v5/card?family=ipv6&family=ipv4": NotKept, agent + "/outbound-traffic": NotKept,
	} {
		path, query, _ := strings.Cut(target, "?")
		read, ok := Kept(path, query)
		if ok != (kind != NotKept) || ok && read.Kind != kind {
			t.Errorf("Kept(%q) = %+v, %v", target, read, ok)
		}
	}
	// The same read written differently is one key.
	a, _ := Kept(agent+"/network-quality/v3/history", "view=1day&target_id="+id)
	b, _ := Kept(agent+"/network-quality/v3/history", "target_id="+id+"&view=1day")
	if a.Key != b.Key {
		t.Errorf("keys differ: %q %q", a.Key, b.Key)
	}

	card := agent + "/resources/history?hours=24"
	batch := func(entries ...string) bool {
		q := url.Values{"p": entries}
		_, ok := BatchReads(q.Encode())
		return ok
	}
	many := make([]string, BatchLimit+1)
	for i := range many {
		many[i] = card
	}
	if !batch(card) || !batch(many[:BatchLimit]...) || batch(many...) || batch() || batch(agent) || batch("/api/v1/web/settings") ||
		batch("https://elsewhere"+card) || batch("//elsewhere"+card) || batch(card+"#x") || batch(agent+"/network-quality/v4/config?") || batch(agent+"/resources%2fhistory?hours=24") {
		t.Error("BatchReads accepted or refused the wrong entries")
	}
	if _, ok := BatchReads("p=" + url.QueryEscape(card) + "&q=1"); ok {
		t.Error("another parameter was accepted")
	}
}

func TestEventKinds(t *testing.T) {
	if id, telemetry := Telemetry([]byte(`{"agent_id":"a","state":{},"traffic":{}}`)); !telemetry || id != "a" {
		t.Errorf("sample: %q %v", id, telemetry)
	}
	for _, key := range []string{"created_at", "revoked", "management", "outbounds", "google_status", "security", "plan"} {
		if _, telemetry := Telemetry([]byte(`{"agent_id":"a","` + key + `":null}`)); telemetry {
			t.Errorf("%s was taken for a sample", key)
		}
	}
	for data, want := range map[string]string{`{"event":"organization"}`: "organization", `{"event":"dashboard"}`: "dashboard", `{"agent_id":"a"}`: "agent", `{"event":"other"}`: "agent"} {
		if got := PageEvent([]byte(data)); got != want {
			t.Errorf("PageEvent(%s) = %q", data, got)
		}
	}
	if CredentialVersion(0, "a") == CredentialVersion(0, "b") || CredentialVersion(0, "a") == CredentialVersion(1, "a") {
		t.Error("credential versions collide")
	}
}

func TestConfigFile(t *testing.T) {
	good := Config{Node: "la", Label: "洛杉矶", Listen: "127.0.0.1:8790", Server: "http://127.0.0.1:8080", AgentOrigin: "https://agents.example",
		PanelOrigin: "https://panel.example", WorkerKey: testKey('w'), PeerKey: testKey('p'), SessionKey: testKey('s'), StateDir: t.TempDir()}
	write := func(c Config, mode os.FileMode) string {
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "panel.json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, mode := range []os.FileMode{0600, 0640, 0400} {
		c, err := Load(write(good, mode))
		if err != nil || c.ValidatePanel() != nil {
			t.Fatalf("%o: %v", mode, err)
		}
	}
	if runtime.GOOS != "windows" {
		for _, mode := range []os.FileMode{0644, 0660, 0604, 0601} {
			if _, err := Load(write(good, mode)); err == nil {
				t.Errorf("mode %o was accepted", mode)
			}
		}
	}
	for name, change := range map[string]func(*Config){
		"public listen":      func(c *Config) { c.Listen = "0.0.0.0:8790" },
		"any listen":         func(c *Config) { c.Listen = ":8790" },
		"remote Server":      func(c *Config) { c.Server = "http://192.0.2.1:8080" },
		"plain panel":        func(c *Config) { c.PanelOrigin = "http://panel.example" },
		"same address":       func(c *Config) { c.PanelOrigin = c.AgentOrigin },
		"no peer key":        func(c *Config) { c.PeerKey = nil },
		"no worker key":      func(c *Config) { c.WorkerKey = nil },
		"no session key":     func(c *Config) { c.SessionKey = nil },
		"no name":            func(c *Config) { c.Label = "" },
		"relative directory": func(c *Config) { c.StateDir = "state" },
	} {
		c := good
		change(&c)
		if err := c.ValidatePanel(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestGroupRevocationIncludesPreviouslyUnseenSessions(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	group := RevokeAllSessions(now)
	revoked := map[string]int64{group.Session: group.Expires}
	if !SessionRevoked(revoked, "unseen", now.Add(-time.Minute), now) ||
		SessionRevoked(revoked, "new-login", now.Add(time.Millisecond), now.Add(time.Millisecond)) ||
		SessionRevoked(revoked, "expired-marker", now, time.UnixMilli(group.Expires)) {
		t.Fatal("group revocation did not observe the session and expiry boundaries")
	}
}
