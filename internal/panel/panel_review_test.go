package panel_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func (c *cluster) postReport(t *testing.T, id string, seq uint64, cpu float64, collectedAt int64, egress *protocol.PublicEgress) {
	t.Helper()
	report := protocol.Report{
		AgentID: id, Epoch: 1, SessionID: "session", Sequence: seq, CollectedAt: collectedAt,
		Hostname: "host", OS: "linux", Arch: "amd64", BootID: "boot", Uptime: 100 + seq,
		CPUPercent: cpu, Load1: 1, Load5: 1, Load15: 1,
		RAMUsed: 1, RAMTotal: 2, RAMPercent: 50,
		DiskUsed: 1, DiskTotal: 2, DiskPercent: 50,
		RXBytes: 1000 * seq, TXBytes: 2000 * seq,
		PublicEgress: egress,
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.server.URL+"/api/v1/report", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer token-"+id)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("report seq=%d: %d %s", seq, resp.StatusCode, raw)
	}
}

func (c *cluster) directLogin(t *testing.T) *browser {
	t.Helper()
	b := c.browser()
	b.origin = c.server.URL
	page := b.send(b.request(c.server.URL, http.MethodGet, "/login", "", nil))
	found := loginToken.FindSubmatch(page.body)
	if page.status != http.StatusOK || found == nil {
		t.Fatalf("direct login page: %d %s", page.status, page.body)
	}
	form := url.Values{"csrf_token": {string(found[1])}, "password": {password}}.Encode()
	got := b.send(b.request(c.server.URL, http.MethodPost, "/login", "application/x-www-form-urlencoded", []byte(form)))
	if got.status != http.StatusSeeOther {
		t.Fatalf("direct login: %d %s", got.status, got.body)
	}
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	sessResp := b.send(b.request(c.server.URL, http.MethodGet, "/api/v1/web/session", "", nil))
	if sessResp.status != http.StatusOK || json.Unmarshal(sessResp.body, &session) != nil || session.CSRF == "" {
		t.Fatalf("direct session: %d %s", sessResp.status, sessResp.body)
	}
	b.csrf = session.CSRF
	return b
}

// Regression 1: unauthenticated or bad-CSRF non-GET /api/v1/web/ requests must
// not broadcast invalidate; authenticated+CSRF-verified mutations (whether they
// succeed or fail, direct or via panel) must always invalidate.
func TestUnauthenticatedAndInvalidCSRFDoNotInvalidate(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la", noRefresh), c.panel("hk", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	eventually(t, "both channels", func() bool { return b.get(other, "/api/v1/web/session").status == http.StatusOK })

	// Warm dashboard cache on both panels.
	b.get(a, "/")
	b.get(other, "/")
	if _, got := b.names(a); got.status != http.StatusOK {
		t.Fatalf("warm a: %d", got.status)
	}
	if _, got := b.names(other); got.status != http.StatusOK {
		t.Fatalf("warm other: %d", got.status)
	}
	before := c.reached("GET", "/api/v1/web/dashboard")

	path := "/api/v1/web/agents/" + agentA + "/name"

	// 1) Unauthenticated PUT directly to Server.
	req, _ := http.NewRequest(http.MethodPut, c.server.URL+path, strings.NewReader(`{"name":"anon"}`))
	req.Header.Set("Content-Type", "application/json")
	if got := b.send(req); got.status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PUT: %d", got.status)
	}

	// 2) Fake panel signature PUT directly to Server.
	req, _ = http.NewRequest(http.MethodPut, c.server.URL+path, strings.NewReader(`{"name":"forged"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(panelproto.HeaderSignature, "AAAA")
	if got := b.send(req); got.status != http.StatusForbidden {
		t.Fatalf("forged panel PUT: %d", got.status)
	}

	// 3) Direct logged-in browser with wrong CSRF token and with wrong Origin.
	direct := c.directLogin(t)
	badCSRF := direct.request(c.server.URL, http.MethodPut, path, "application/json", []byte(`{"name":"badcsrf"}`))
	badCSRF.Header.Set("X-CSRF-Token", "wrong-token")
	if got := direct.send(badCSRF); got.status != http.StatusForbidden {
		t.Fatalf("bad csrf PUT: %d", got.status)
	}
	badOrigin := direct.request(c.server.URL, http.MethodPut, path, "application/json", []byte(`{"name":"badorigin"}`))
	badOrigin.Header.Set("Origin", "https://evil.example")
	if got := direct.send(badOrigin); got.status != http.StatusForbidden {
		t.Fatalf("bad origin PUT: %d", got.status)
	}

	// Give any spurious channel invalidate time to arrive.
	time.Sleep(250 * time.Millisecond)

	// Both panels must still serve dashboard from hand without hitting Server.
	b.get(a, "/")
	b.get(other, "/")
	if _, got := b.names(a); got.status != http.StatusOK {
		t.Fatalf("read a after rejected mutations: %d", got.status)
	}
	if _, got := b.names(other); got.status != http.StatusOK {
		t.Fatalf("read other after rejected mutations: %d", got.status)
	}
	if got := c.reached("GET", "/api/v1/web/dashboard"); got != before {
		t.Fatalf("rejected mutations invalidated panels: dashboard reads %d -> %d", before, got)
	}

	// 4) Direct authenticated + valid CSRF failing mutation (400) MUST invalidate.
	failDirect := direct.request(c.server.URL, http.MethodPut, path, "application/json", []byte(`{"name":""}`))
	if got := direct.send(failDirect); got.status != http.StatusBadRequest {
		t.Fatalf("direct failing PUT: %d %s", got.status, got.body)
	}
	eventually(t, "both panels invalidated by direct failing mutation", func() bool {
		b.get(a, "/")
		b.get(other, "/")
		b.names(a)
		b.names(other)
		return c.reached("GET", "/api/v1/web/dashboard") >= before+2
	})

	// 5) Direct authenticated + valid CSRF succeeding mutation MUST invalidate and show new name.
	okDirect := direct.request(c.server.URL, http.MethodPut, path, "application/json", []byte(`{"name":"from-direct"}`))
	if got := direct.send(okDirect); got.status != http.StatusOK {
		t.Fatalf("direct rename: %d %s", got.status, got.body)
	}
	eventually(t, "both panels read direct rename", func() bool {
		b.get(a, "/")
		b.get(other, "/")
		na, _ := b.names(a)
		no, _ := b.names(other)
		return na[agentA] == "from-direct" && no[agentA] == "from-direct"
	})

	// 6) Panel-forwarded authenticated + valid CSRF failing mutation MUST invalidate both panels.
	beforePanelFail := c.reached("GET", "/api/v1/web/dashboard")
	if got := b.change(a, http.MethodPut, path, map[string]string{"name": ""}); got.status != http.StatusBadRequest {
		t.Fatalf("panel failing PUT: %d %s", got.status, got.body)
	}
	b.get(a, "/")
	b.names(a)
	if c.reached("GET", "/api/v1/web/dashboard") <= beforePanelFail {
		t.Fatal("forwarding panel did not invalidate after failing mutation")
	}
	eventually(t, "other panel invalidated by panel failing mutation", func() bool {
		b.get(other, "/")
		b.names(other)
		return c.reached("GET", "/api/v1/web/dashboard") >= beforePanelFail+2
	})
}

func makeSkinPayload(name, accent string) map[string]any {
	return map[string]any{
		"format":  "404-probe-skin",
		"version": 1,
		"name":    name,
		"light":   map[string]string{"--color-accent": accent},
		"dark":    map[string]string{"--color-accent": accent},
	}
}

// Regression 2: /skin.css is served from hand when valid, refreshed in the
// background, invalidated on mutations and channel reconnect, forwarded on
// version mismatch, and never loosens other unauthenticated reads.
func TestSkinCSSCachedAndInvalidated(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la", noRefresh), c.panel("hk", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	eventually(t, "both channels", func() bool { return b.get(other, "/api/v1/web/session").status == http.StatusOK })

	createSkin := func(name, accent string) string {
		got := b.change(a, http.MethodPost, "/api/v1/web/skins", makeSkinPayload(name, accent))
		if got.status != http.StatusCreated {
			t.Fatalf("create skin %s: %d %s", name, got.status, got.body)
		}
		var out struct {
			Skin struct {
				ID string `json:"id"`
			} `json:"skin"`
		}
		if err := json.Unmarshal(got.body, &out); err != nil || out.Skin.ID == "" {
			t.Fatalf("parse skin: %v %s", err, got.body)
		}
		return out.Skin.ID
	}
	skin1 := createSkin("skin-one", "#112233")
	skin2 := createSkin("skin-two", "#445566")
	if got := b.change(a, http.MethodPut, "/api/v1/web/skins/active", map[string]string{"id": skin1}); got.status != http.StatusNoContent {
		t.Fatalf("activate skin1: %d %s", got.status, got.body)
	}

	// The Server queues a notice to drop kept results for each of those changes,
	// and it can arrive after the change was answered. A logout made on the other
	// panel travels to a on the same channel, behind them: once a refuses that
	// session, a has applied every notice.
	leaving := c.browser()
	leaving.mustLogin(a)
	left := leaving.clone()
	if got := leaving.form(other, "/logout", url.Values{"csrf_token": {leaving.csrf}}); got.status != http.StatusSeeOther {
		t.Fatalf("logout: %d %s", got.status, got.body)
	}
	eventually(t, "a caught up with the Server", func() bool {
		return left.get(a, "/api/v1/web/session").status == http.StatusUnauthorized
	})

	// Unauthenticated visitor (Worker key only, no session cookie).
	anon := c.browser()
	before := c.reached("GET", "/skin.css")
	first := anon.get(a, "/skin.css")
	if first.status != http.StatusOK || !strings.Contains(string(first.body), "#112233") {
		t.Fatalf("first skin: %d %s", first.status, first.body)
	}
	if c.reached("GET", "/skin.css") != before+1 {
		t.Fatalf("first skin read count: %d -> %d", before, c.reached("GET", "/skin.css"))
	}

	// Second read (and cache-busted query /skin.css?v=123) must come from hand without hitting Server.
	second := anon.get(a, "/skin.css")
	queryRead := anon.get(a, "/skin.css?v=123")
	if second.status != http.StatusOK || !strings.Contains(string(second.body), "#112233") ||
		queryRead.status != http.StatusOK || !strings.Contains(string(queryRead.body), "#112233") {
		t.Fatalf("cached skin mismatch: %d %q / %d %q", second.status, second.body, queryRead.status, queryRead.body)
	}
	if etag := second.header.Get("ETag"); etag != "" {
		req := anon.request(a.server.URL, http.MethodGet, "/skin.css", "", nil)
		req.Header.Set("If-None-Match", etag)
		if cond := anon.send(req); cond.status != http.StatusNotModified {
			t.Fatalf("conditional /skin.css: %d, want 304", cond.status)
		}
	}
	if c.reached("GET", "/skin.css") != before+1 {
		t.Fatalf("cached /skin.css went upstream: %d -> %d", before+1, c.reached("GET", "/skin.css"))
	}

	// Warm other panel too.
	if got := anon.get(other, "/skin.css"); got.status != http.StatusOK || !strings.Contains(string(got.body), "#112233") {
		t.Fatalf("other panel skin1: %d %s", got.status, got.body)
	}

	// Changing active skin invalidates both panels.
	if got := b.change(a, http.MethodPut, "/api/v1/web/skins/active", map[string]string{"id": skin2}); got.status != http.StatusNoContent {
		t.Fatalf("activate skin2: %d %s", got.status, got.body)
	}
	afterChange := anon.get(a, "/skin.css?v=456")
	if afterChange.status != http.StatusOK || !strings.Contains(string(afterChange.body), "#445566") {
		t.Fatalf("skin after change on a: %d %s", afterChange.status, afterChange.body)
	}
	eventually(t, "other panel skin invalidated", func() bool {
		got := anon.get(other, "/skin.css")
		return got.status == http.StatusOK && strings.Contains(string(got.body), "#445566")
	})

	// Channel reconnect invalidates /skin.css.
	readsBeforeReconnect := c.reached("GET", "/skin.css")
	_, lossesBefore := a.program.Connection()
	c.server.CloseClientConnections()
	eventually(t, "reconnected", func() bool {
		connected, losses := a.program.Connection()
		return connected && losses > lossesBefore
	})
	if got := anon.get(a, "/skin.css"); got.status != http.StatusOK || !strings.Contains(string(got.body), "#445566") {
		t.Fatalf("skin after reconnect: %d %s", got.status, got.body)
	}
	if c.reached("GET", "/skin.css") <= readsBeforeReconnect {
		t.Fatal("channel reconnect did not invalidate /skin.css")
	}

	// Version mismatch forwards /skin.css every time.
	mismatch := c.panel("eu", noRefresh, func(o *panel.Options) { o.Version = "v0.0.0-other" })
	eventually(t, "mismatch connected", func() bool { connected, _ := mismatch.program.Connection(); return connected })
	beforeMismatch := c.reached("GET", "/skin.css")
	for range 3 {
		if got := anon.get(mismatch, "/skin.css"); got.status != http.StatusOK || !strings.Contains(string(got.body), "#445566") {
			t.Fatalf("mismatch skin: %d %s", got.status, got.body)
		}
	}
	if c.reached("GET", "/skin.css") != beforeMismatch+3 {
		t.Fatalf("version mismatch cached /skin.css: %d -> %d", beforeMismatch, c.reached("GET", "/skin.css"))
	}
	// HEAD on /skin.css and /style.css during version mismatch must succeed (200), not 503.
	for _, p := range []string{"/skin.css", "/style.css"} {
		if got := anon.send(anon.request(mismatch.server.URL, http.MethodHead, p, "", nil)); got.status != http.StatusOK {
			t.Fatalf("HEAD %s on mismatch: %d", p, got.status)
		}
	}

	// Other unauthenticated reads remain refused.
	for _, p := range []string{"/api/v1/web/dashboard", "/api/v1/web/skins", "/api/v1/web/agents/" + agentA} {
		if got := anon.get(a, p); got.status != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: %d, want 401", p, got.status)
		}
	}
	for _, p := range []string{"/skin.css/extra", "/skin.css/../api/v1/web/dashboard"} {
		req := anon.request(a.server.URL, http.MethodGet, "/", "", nil)
		req.URL.Path = p
		if got := anon.send(req); got.status != http.StatusNotFound {
			t.Fatalf("unauthenticated %s: %d, want 404", p, got.status)
		}
	}
}

// Regression 3: cached dashboard and detail overlay live telemetry fields from
// the latest SSE report without reverting live numbers, without overwriting
// non-telemetry fields, without letting older events overwrite newer results,
// and clearing remembered events on channel reconnect.
func TestLiveTelemetryOverlayNoRegression(t *testing.T) {
	c := newCluster(t)
	if _, err := c.store.SetPublicEgressEnabled(t.Context(), agentA, true, time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)

	t1 := time.Now().Add(-5 * time.Second).UnixMilli()
	egress1 := &protocol.PublicEgress{
		Version: 1,
		IPv4:    protocol.EgressObservation{Family: "ipv4", Status: "available", IP: "8.8.8.8", CheckedAt: t1, ValidUntil: t1 + protocol.EgressSuccessTTL.Milliseconds(), Reason: "verified"},
		IPv6:    protocol.UnknownEgress("ipv6", "not_checked"),
	}
	c.postReport(t, agentA, 1, 21.5, t1, egress1)

	// Warm cached dashboard and detail at seq=1.
	b.get(a, "/")
	if _, got := b.names(a); got.status != http.StatusOK {
		t.Fatalf("warm dashboard: %d", got.status)
	}
	if got := b.get(a, "/api/v1/web/agents/"+agentA); got.status != http.StatusOK {
		t.Fatalf("warm detail: %d", got.status)
	}
	dashReads := c.reached("GET", "/api/v1/web/dashboard")
	detailReads := c.reached("GET", "/api/v1/web/agents/"+agentA)

	// Open SSE stream so we know when panel has received seq=2.
	stream, cancel := b.events(a)
	defer cancel()
	waitEvent(t, stream, "panel", `"upstream":"ok"`)

	t2 := time.Now().UnixMilli()
	egress2 := &protocol.PublicEgress{
		Version: 1,
		IPv4:    protocol.EgressObservation{Family: "ipv4", Status: "available", IP: "1.1.1.1", CheckedAt: t2, ValidUntil: t2 + protocol.EgressSuccessTTL.Milliseconds(), Reason: "verified"},
		IPv6:    protocol.UnknownEgress("ipv6", "not_checked"),
	}
	c.postReport(t, agentA, 2, 87.25, t2, egress2)
	waitEvent(t, stream, "agent", "87.25")

	// Read cached dashboard and detail from hand (no new Server reads).
	b.get(a, "/")
	dashResp := b.get(a, "/api/v1/web/dashboard")
	detailResp := b.get(a, "/api/v1/web/agents/"+agentA)
	if c.reached("GET", "/api/v1/web/dashboard") != dashReads || c.reached("GET", "/api/v1/web/agents/"+agentA) != detailReads {
		t.Fatalf("expected from-hand reads: dash %d->%d detail %d->%d",
			dashReads, c.reached("GET", "/api/v1/web/dashboard"),
			detailReads, c.reached("GET", "/api/v1/web/agents/"+agentA))
	}

	// Dashboard must reflect seq=2 live CPU and collected_at, without leaking raw IP.
	if strings.Contains(string(dashResp.body), "1.1.1.1") || strings.Contains(string(dashResp.body), "8.8.8.8") {
		t.Fatalf("unmasked egress IP leaked into cached dashboard: %s", dashResp.body)
	}
	var dash struct {
		Items []struct {
			AgentID  string `json:"agent_id"`
			Name     string `json:"name"`
			LastSeen int64  `json:"last_seen"`
			State    struct {
				CPUPercent  float64 `json:"cpu_percent"`
				CollectedAt int64   `json:"collected_at"`
			} `json:"state"`
		} `json:"items"`
	}
	if err := json.Unmarshal(dashResp.body, &dash); err != nil {
		t.Fatal(err)
	}
	foundA := false
	for _, item := range dash.Items {
		if item.AgentID == agentA {
			foundA = true
			if item.State.CPUPercent != 87.25 || item.State.CollectedAt != t2 || item.Name != "alpha" {
				t.Fatalf("cached dashboard regressed: cpu=%v collected=%d (want %d) name=%q", item.State.CPUPercent, item.State.CollectedAt, t2, item.Name)
			}
		}
	}
	if !foundA {
		t.Fatal("agentA missing from dashboard")
	}

	// Detail must reflect seq=2 live CPU, collected_at, and updated egress IP.
	var detail struct {
		Name     string `json:"name"`
		LastSeen int64  `json:"last_seen"`
		State    struct {
			CPUPercent   float64 `json:"cpu_percent"`
			CollectedAt  int64   `json:"collected_at"`
			PublicEgress struct {
				IPv4 struct {
					IP string `json:"ip"`
				} `json:"ipv4"`
			} `json:"public_egress"`
		} `json:"state"`
	}
	if err := json.Unmarshal(detailResp.body, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.State.CPUPercent != 87.25 || detail.State.CollectedAt != t2 || detail.Name != "alpha" || detail.State.PublicEgress.IPv4.IP != "1.1.1.1" {
		t.Fatalf("cached detail regressed: %+v (want cpu=87.25 collected=%d ip=1.1.1.1)", detail, t2)
	}
	// Channel reconnect clears remembered events and invalidates cache.
	_, lossesBefore := a.program.Connection()
	c.server.CloseClientConnections()
	eventually(t, "reconnected after telemetry", func() bool {
		connected, losses := a.program.Connection()
		return connected && losses > lossesBefore
	})
	if got := b.get(a, "/api/v1/web/agents/"+agentA); got.status != http.StatusOK {
		t.Fatalf("detail after reconnect: %d", got.status)
	}
	if c.reached("GET", "/api/v1/web/agents/"+agentA) <= detailReads {
		t.Fatal("detail was not re-read after reconnect")
	}
}

func TestSkinCSSBackgroundRefresh(t *testing.T) {
	c := newCluster(t)
	createSkin := func(name, accent string) string {
		colors := map[string]string{"--color-accent": accent}
		skin, err := c.store.CreateSkin(t.Context(), storage.Skin{Name: name, Light: colors, Dark: colors}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return skin.ID
	}
	s1 := createSkin("bg-one", "#aaaaaa")
	s2 := createSkin("bg-two", "#bbbbbb")
	// Set the initial value before the panel subscribes so no activation from
	// fixture setup can invalidate the cache during the stale-read assertion.
	if err := c.store.SetActiveSkin(t.Context(), s1); err != nil {
		t.Fatal(err)
	}
	var offset atomic.Int64
	a := c.panel("la", noRefresh, func(o *panel.Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	})
	eventually(t, "panel connected", func() bool { connected, _ := a.program.Connection(); return connected })
	anon := c.browser()
	if got := anon.get(a, "/skin.css"); got.status != http.StatusOK || !strings.Contains(string(got.body), "#aaaaaa") {
		t.Fatalf("warm s1: %d %s", got.status, got.body)
	}
	// Change skin directly in storage (no HTTP invalidate) and advance panel clock past softAge (5s).
	if err := c.store.SetActiveSkin(t.Context(), s2); err != nil {
		t.Fatal(err)
	}
	offset.Store(int64(6 * time.Second))
	// Must return cached s1 immediately and trigger background refresh to s2.
	if got := anon.get(a, "/skin.css"); got.status != http.StatusOK || !strings.Contains(string(got.body), "#aaaaaa") {
		t.Fatalf("immediate cached read: %d %s", got.status, got.body)
	}
	eventually(t, "background skin refresh", func() bool {
		got := anon.get(a, "/skin.css")
		return got.status == http.StatusOK && strings.Contains(string(got.body), "#bbbbbb")
	})
}

func TestReviewAuditFixes(t *testing.T) {
	c := newCluster(t)
	var offset atomic.Int64
	a := c.panel("la", noRefresh, func(o *panel.Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	})
	mismatch := c.panel("eu", noRefresh, func(o *panel.Options) { o.Version = "v0.0.0-other" })
	// Wait for channel connection with real clock, then log in with panel clock
	// 6 minutes in the past so Created/Seen are 6m old; restore clock to real time
	// so authenticate() triggers a 5-minute cookie renewal on the password change.
	eventually(t, "a connected", func() bool { connected, _ := a.program.Connection(); return connected })
	offset.Store(int64(-6 * time.Minute))
	b := c.browser()
	b.mustLogin(a)
	offset.Store(0)
	eventually(t, "mismatch connected", func() bool { connected, _ := mismatch.program.Connection(); return connected })

	// 1) POST / returns 405 on both normal and version-mismatch panels.
	bOther := c.browser()
	bOther.mustLogin(a)
	for name, n := range map[string]*node{"normal": a, "mismatch": mismatch} {
		if got := bOther.send(bOther.request(n.server.URL, http.MethodPost, "/", "application/json", []byte("{}"))); got.status != http.StatusMethodNotAllowed {
			t.Fatalf("POST / on %s: %d, want 405", name, got.status)
		}
	}

	// 2) Password change on session b (whose cookie is 6m old and triggers renewal
	// inside authenticate) must emit only one clearing Set-Cookie header.
	got := b.change(a, http.MethodPost, "/api/v1/web/settings/password", map[string]string{
		"current_password": password, "new_password": newPassword, "confirm_password": newPassword,
	})
	if got.status != http.StatusNoContent {
		t.Fatalf("password change: %d %s", got.status, got.body)
	}
	cookies := got.header.Values("Set-Cookie")
	if len(cookies) != 1 || !strings.Contains(cookies[0], "Max-Age=0") {
		t.Fatalf("expected single clearing Set-Cookie after renewal, got %v", cookies)
	}
}

// Delay link test: continuous reporting across a delayed link between Server
// and panel; repeatedly opening pages and details must never see live sample
// timestamps move backwards.
func TestLiveNumbersNeverRegressUnderDelay(t *testing.T) {
	c := newCluster(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	const oneWay = 75 * time.Millisecond
	targetAddr := strings.TrimPrefix(c.server.URL, "http://")
	go func() {
		pipe := func(from, to net.Conn) {
			type chunk struct {
				data []byte
				due  time.Time
			}
			q := make(chan chunk, 4096)
			done := make(chan struct{})
			go func() {
				defer close(done)
				for ch := range q {
					time.Sleep(time.Until(ch.due))
					if _, err := to.Write(ch.data); err != nil {
						break
					}
				}
				for range q {
				}
			}()
			buf := make([]byte, 32<<10)
			for {
				n, err := from.Read(buf)
				if n > 0 {
					q <- chunk{bytes.Clone(buf[:n]), time.Now().Add(oneWay)}
				}
				if err != nil {
					break
				}
			}
			close(q)
			<-done
			_ = from.Close()
			_ = to.Close()
		}
		for {
			cli, err := listener.Accept()
			if err != nil {
				return
			}
			srv, err := net.Dial("tcp", targetAddr)
			if err != nil {
				_ = cli.Close()
				continue
			}
			go pipe(cli, srv)
			go pipe(srv, cli)
		}
	}()

	cfg := c.config
	cfg.Node = "delayed"
	cfg.AgentOrigin = "http://" + listener.Addr().String()
	cfg.StateDir = t.TempDir()
	a := c.start(panel.Options{
		Config: cfg, Version: c.version.Version, Commit: c.version.Commit, Logger: quiet(),
		PingEvery: 500 * time.Millisecond, ChannelTimeout: 3 * time.Second, Tick: time.Hour,
		PageWindow: 5 * time.Second, DetailFresh: time.Minute,
	})
	b := c.browser()
	b.mustLogin(a)

	// Post initial report so agentA has state before loop starts.
	baseTime := time.Now().UnixMilli()
	c.postReport(t, agentA, 1, 10, baseTime, nil)

	stream, cancel := b.events(a)
	defer cancel()
	waitEvent(t, stream, "panel", `"upstream":"ok"`)

	var maxEventSeen atomic.Int64
	var maxEventCollected atomic.Int64
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for ev := range stream {
			if ev[0] != "agent" {
				continue
			}
			var payload struct {
				AgentID  string `json:"agent_id"`
				LastSeen int64  `json:"last_seen"`
				State    struct {
					CollectedAt int64 `json:"collected_at"`
				} `json:"state"`
			}
			if json.Unmarshal([]byte(ev[1]), &payload) == nil && payload.AgentID == agentA {
				for {
					cur := maxEventSeen.Load()
					if payload.LastSeen <= cur || maxEventSeen.CompareAndSwap(cur, payload.LastSeen) {
						break
					}
				}
				for {
					cur := maxEventCollected.Load()
					if payload.State.CollectedAt <= cur || maxEventCollected.CompareAndSwap(cur, payload.State.CollectedAt) {
						break
					}
				}
			}
		}
	}()

	stopReports := make(chan struct{})
	var reportWG sync.WaitGroup
	reportWG.Add(1)
	go func() {
		defer reportWG.Done()
		for seq := uint64(2); ; seq++ {
			select {
			case <-stopReports:
				return
			case <-time.After(80 * time.Millisecond):
			}
			ts := baseTime + int64(seq)*100
			c.postReport(t, agentA, seq, float64(seq%100), ts, nil)
		}
	}()
	defer func() {
		close(stopReports)
		reportWG.Wait()
		cancel()
		<-streamDone
	}()

	// Wait until at least 3 live events have arrived over SSE.
	eventually(t, "live events", func() bool { return maxEventCollected.Load() >= baseTime+400 })

	var lastDashCollected, lastDetailCollected int64
	for i := range 20 {
		seenBefore := maxEventCollected.Load()
		b.get(a, "/")
		dashResp := b.get(a, "/api/v1/web/dashboard")
		if dashResp.status != http.StatusOK {
			t.Fatalf("round %d dashboard: %d", i, dashResp.status)
		}
		var dash struct {
			Items []struct {
				AgentID string `json:"agent_id"`
				State   struct {
					CollectedAt int64 `json:"collected_at"`
				} `json:"state"`
			} `json:"items"`
		}
		if err := json.Unmarshal(dashResp.body, &dash); err != nil {
			t.Fatal(err)
		}
		for _, item := range dash.Items {
			if item.AgentID == agentA {
				if item.State.CollectedAt < seenBefore || item.State.CollectedAt < lastDashCollected {
					t.Fatalf("round %d dashboard regressed: got %d, sse_before=%d prev=%d",
						i, item.State.CollectedAt, seenBefore, lastDashCollected)
				}
				lastDashCollected = item.State.CollectedAt
			}
		}

		seenBeforeDetail := maxEventCollected.Load()
		detailResp := b.get(a, "/api/v1/web/agents/"+agentA)
		if detailResp.status != http.StatusOK {
			t.Fatalf("round %d detail: %d", i, detailResp.status)
		}
		var detail struct {
			State struct {
				CollectedAt int64 `json:"collected_at"`
			} `json:"state"`
		}
		if err := json.Unmarshal(detailResp.body, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.State.CollectedAt < seenBeforeDetail || detail.State.CollectedAt < lastDetailCollected {
			t.Fatalf("round %d detail regressed: got %d, sse_before=%d prev=%d",
				i, detail.State.CollectedAt, seenBeforeDetail, lastDetailCollected)
		}
		lastDetailCollected = detail.State.CollectedAt
	}
}
