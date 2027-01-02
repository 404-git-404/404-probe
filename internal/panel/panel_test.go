package panel_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const card = "/api/v1/web/agents/" + agentA + "/resources/history?hours=24"

func noRefresh(o *panel.Options) { o.Tick = time.Hour }

func TestTrafficRangeIsForwardedWithoutCaching(t *testing.T) {
	c := newCluster(t)
	node := c.panel("nearby", noRefresh)
	b := c.browser()
	path := "/api/v1/web/agents/" + agentA + "/traffic/range"
	first := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	for i := 1; i <= 2; i++ {
		at := first.Add(time.Duration(i) * time.Minute)
		report := protocol.Report{
			AgentID: agentA, Epoch: 1, SessionID: "session", BootID: "boot", Sequence: uint64(i),
			CollectedAt: at.UnixMilli(), Hostname: "nearby-fixture", OS: "linux", Arch: "amd64", Uptime: uint64(i * 60),
			RAMTotal: 2, RAMUsed: 1, RAMPercent: 50, DiskTotal: 2, DiskUsed: 1, DiskPercent: 50,
			RXBytes: uint64(i * 123), TXBytes: uint64(i * 45),
		}
		if _, ok, reason, err := c.store.ProcessReport(context.Background(), agentA, report, at); err != nil || !ok {
			t.Fatalf("report: %t %s %v", ok, reason, err)
		}
	}
	query := "?window=24h"
	if got := b.get(node, path+query); got.status != http.StatusUnauthorized {
		t.Fatalf("before login: %d", got.status)
	}
	eventually(t, "login", func() bool { return b.login(node, node, password).status == http.StatusSeeOther })
	before := c.reached(http.MethodGet, path)
	for range 2 {
		got := b.get(node, path+query)
		var out storage.TrafficRange
		if got.status != http.StatusOK || got.header.Get("Cache-Control") != "no-store" ||
			json.Unmarshal(got.body, &out) != nil || out.ResolutionMS != 60000 ||
			len(out.Points) < 1440 || out.Points[0] != nil || out.VolumeResolutionMS != 3600000 {
			t.Fatalf("traffic via panel: status=%d, headers=%v, resolution=%d, points=%d", got.status, got.header, out.ResolutionMS, len(out.Points))
		}
		var matched bool
		for _, bucket := range out.VolumeBuckets {
			if bucket.Start == first.UnixMilli() {
				matched = bucket.RXBytes != nil && *bucket.RXBytes == 123 && bucket.TXBytes != nil && *bucket.TXBytes == 45
			}
		}
		if !matched {
			t.Fatalf("panel did not forward the measured volume bucket: %+v", out.VolumeBuckets)
		}
	}
	if count := c.reached(http.MethodGet, path) - before; count != 2 {
		t.Fatalf("on-duty server got %d requests, want 2", count)
	}
	// When the on-duty Server is unavailable, traffic/range fails identically to network-quality/range.
	c.cut()
	eventually(t, "lost", func() bool { upstream, _, _ := b.panelState(node); return upstream == "lost" })
	trafficLost := b.get(node, path+query)
	qualityLost := b.get(node, "/api/v1/web/agents/"+agentA+"/network-quality/range?slot=telecom&family=ipv4&protocol=tcp&window=24h")
	if trafficLost.status != http.StatusServiceUnavailable || trafficLost.code() != "panel_upstream_lost" ||
		trafficLost.header.Get("Cache-Control") != "no-store" ||
		trafficLost.status != qualityLost.status || string(trafficLost.body) != string(qualityLost.body) {
		t.Fatalf("lost behavior mismatch: traffic=%d/%s quality=%d/%s", trafficLost.status, trafficLost.body, qualityLost.status, qualityLost.body)
	}
}

func TestOutagesAreForwardedWithoutCaching(t *testing.T) {
	c := newCluster(t)
	node := c.panel("nearby", noRefresh)
	b := c.browser()
	path := "/api/v1/web/agents/" + agentA + "/outages"
	if got := b.get(node, path); got.status != http.StatusUnauthorized {
		t.Fatalf("before login: %d", got.status)
	}
	b.mustLogin(node)
	before := c.reached(http.MethodGet, path)
	for range 2 {
		got := b.get(node, path)
		var out struct {
			Details []json.RawMessage `json:"details"`
		}
		if got.status != http.StatusOK || got.header.Get("Cache-Control") != "no-store" ||
			json.Unmarshal(got.body, &out) != nil || out.Details == nil {
			t.Fatalf("outages via panel: status=%d headers=%v body=%s", got.status, got.header, got.body)
		}
	}
	if count := c.reached(http.MethodGet, path) - before; count != 2 {
		t.Fatalf("on-duty server got %d requests, want 2", count)
	}
}

func TestEntranceAndLogin(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la"), c.panel("hk")
	b := c.browser()

	// Without the Worker key nothing is told, not even which paths exist.
	for _, path := range []string{"/", "/login", "/healthz", "/api/v1/report"} {
		request, _ := http.NewRequest(http.MethodGet, a.server.URL+path, nil)
		if got := b.send(request); got.status != http.StatusForbidden || got.header.Get(panelproto.HeaderNode) != "la" {
			t.Fatalf("%s without the key: %d", path, got.status)
		}
	}
	if got := b.get(a, "/healthz"); got.status != http.StatusNoContent {
		t.Fatalf("healthz: %d", got.status)
	}
	if got := b.get(a, "/"); got.status != http.StatusSeeOther {
		t.Fatalf("page without session: %d", got.status)
	}
	if got := b.get(a, "/api/v1/web/dashboard"); got.status != http.StatusUnauthorized {
		t.Fatalf("overview without session: %d", got.status)
	}
	for _, path := range []string{"/style.css", "/theme.js", "/skin.css"} {
		if got := b.get(a, path); got.status != http.StatusOK || len(got.body) == 0 && path != "/skin.css" {
			t.Fatalf("%s: %d", path, got.status)
		}
	}
	for path, mime := range map[string]string{
		"/manifest.webmanifest": "application/manifest+json",
		"/icons/icon-180.png":   "image/png",
		"/icons/icon-192.png":   "image/png",
		"/icons/icon-512.png":   "image/png",
	} {
		for _, n := range []*node{a, other} {
			got := b.get(n, path)
			if got.status != http.StatusOK || got.header.Get("Content-Type") != mime || len(got.body) == 0 {
				t.Errorf("anonymous %s: status %d, mime %q", path, got.status, got.header.Get("Content-Type"))
			}
		}
	}
	eventually(t, "the channel", func() bool { return b.login(a, a, "wrong password!!").status == http.StatusUnauthorized })
	if got := b.login(a, a, "wrong password!!"); !strings.Contains(string(got.body), "密码不正确。") || strings.Contains(string(got.body), "登录失败") {
		t.Fatalf("wrong password: %s", got.body)
	}
	// The page may come from one machine and the submission go to the other.
	eventually(t, "login", func() bool { return b.login(a, other, password).status == http.StatusSeeOther })
	for _, n := range []*node{a, other} {
		if got := b.get(n, "/"); got.status != http.StatusOK || !strings.Contains(string(got.body), "<html") {
			t.Fatalf("page: %d", got.status)
		}
		if names, got := b.names(n); got.status != http.StatusOK || names[agentA] != "alpha" || got.header.Get(panelproto.HeaderNode) == "" {
			t.Fatalf("overview: %d %v", got.status, names)
		}
	}
	var session struct {
		Agent string `json:"agent_origin"`
	}
	if _ = json.Unmarshal(b.get(a, "/api/v1/web/session").body, &session); session.Agent != c.server.URL {
		t.Fatalf("agent_origin = %q", session.Agent)
	}
	if upstream, writable, dataAt := b.panelState(a); upstream != "ok" || !writable || dataAt == 0 {
		t.Fatalf("panel state: %s %v %d", upstream, writable, dataAt)
	}
	// A browser from elsewhere cannot log in or out through the panel.
	foreign := c.browser()
	foreign.origin = "https://elsewhere.example"
	if got := foreign.login(a, a, password); got.status != http.StatusForbidden {
		t.Fatalf("login from another origin: %d", got.status)
	}
	b.origin = "https://elsewhere.example"
	if got := b.form(a, "/logout", url.Values{"csrf_token": {b.csrf}}); got.status != http.StatusForbidden {
		t.Fatalf("logout from another origin: %d", got.status)
	}
	b.origin = panelOrigin
}

func TestDashboardAssetsLoadThroughPanel(t *testing.T) {
	c := newCluster(t)
	n := c.panel("la")
	b := c.browser()
	if worker := b.get(n, "/sw.js"); worker.status != http.StatusOK || worker.header.Get("Cache-Control") != "private, no-cache" ||
		!strings.Contains(worker.header.Get("Content-Type"), "javascript") {
		t.Fatalf("dashboard worker without a session: %d %v", worker.status, worker.header)
	}
	b.mustLogin(n)

	page := b.get(n, "/")
	if page.status != http.StatusOK {
		t.Fatalf("panel page: %d", page.status)
	}
	for name, contentType := range map[string]string{
		"compact-view.js": "javascript", "compact-view.css": "text/css",
		"panel-assets.js": "javascript", "network-status.css": "text/css", "network-status.js": "javascript",
		"outbound-canvas.js": "javascript", "device-details.js": "javascript", "settings.js": "javascript",
		"dashboard-snapshot.js": "javascript", "dashboard-snapshot-db.js": "javascript", "style.css": "text/css",
		"vendor/uplot/uPlot.iife.min.js": "javascript",
	} {
		path := regexp.MustCompile(`/assets/[0-9a-f]{64}/` + regexp.QuoteMeta(name) + `"`).Find(page.body)
		if path == nil {
			t.Fatalf("missing fingerprinted %s reference in the panel page", name)
		}
		got := b.get(n, string(path[:len(path)-1]))
		if got.status != http.StatusOK || !strings.Contains(got.header.Get("Content-Type"), contentType) || len(got.body) == 0 {
			t.Fatalf("%s: status %d, content type %q, %d bytes", name, got.status, got.header.Get("Content-Type"), len(got.body))
		}
	}
	old := "/assets/" + strings.Repeat("0", 64) + "/network-status.js"
	got := b.send(b.request(n.server.URL, http.MethodHead, old, "", nil))
	if got.status != http.StatusNotFound || got.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("old asset: status %d, cache %q", got.status, got.header.Get("Cache-Control"))
	}
}

var routePattern = regexp.MustCompile(`mux\.Handle(?:Func)?\((?:method\+" |"(?:[A-Z]+ )?)(/[^"]*)"`)

// Every route the Server has is either deliberately served at the panel address
// or answered 404 there. A new route is closed until added to panelproto.Web.
func TestOnlyWebPathsAreServed(t *testing.T) {
	files, err := filepath.Glob("../server/*.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{panelproto.StreamPath: true, panelproto.RevokePath: true}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range routePattern.FindAllStringSubmatch(string(source), -1) {
			path := regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(match[1], "x")
			routes[path] = true
		}
	}
	if len(routes) < 80 {
		t.Fatalf("found only %d routes; the pattern no longer matches the sources", len(routes))
	}
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	open := regexp.MustCompile(`^(/|/(index|history|jobs|schedules|settings)\.html|/login|/logout|/style\.css|/skin\.css|/(theme|sw)\.js|/favicon\.ico|/assets/.*|/api/v1/web/.*)$`)
	closed := []string{}
	for route := range routes {
		if !open.MatchString(route) {
			closed = append(closed, route)
		}
	}
	closed = append(closed, "/api/v1/report", "/api/v1/agent/enroll", "/api/v1/control/jobs", "/api/v1/ha/ping", "/api/v1/ha/panel/stream",
		"/api/v1/web/../report", "/api/v1/web/%2e%2e/report", "/assets/..%2f..%2fapi/v1/report", "/assets/%2e%2e/api/v1/report",
		"/api/v1/web%2f..%2freport", "//api/v1/report", "/api/v1/web//dashboard", "/api/v1/web/%252e%252e/report", "/api/v1/web/..%5creport",
		"/API/v1/web/dashboard", "/login/", "/healthz/x")
	for _, path := range closed {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			before := c.reached(method, path)
			request := b.request(a.server.URL, method, "/", "application/json", []byte("{}"))
			parsed, err := url.ParseRequestURI(path)
			if err != nil {
				t.Fatal(err)
			}
			request.URL.Path, request.URL.RawPath, request.URL.RawQuery = parsed.Path, parsed.RawPath, parsed.RawQuery
			if strings.HasPrefix(path, "//") {
				request.URL.Opaque = "//" + request.URL.Host + path
			}
			if got := b.send(request); got.status != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404", method, path, got.status)
			}
			if c.reached(method, path) != before {
				t.Errorf("%s %s reached the Server", method, path)
			}
		}
	}
}

func TestSavedValuesAreReadBack(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la"), c.panel("hk")
	b := c.browser()
	b.mustLogin(a)
	b.get(a, "/")
	b.get(other, "/")
	eventually(t, "the kept results", func() bool {
		return c.reached("GET", "/api/v1/web/agents/"+agentA) >= 2 && c.reached("GET", "/api/v1/web/dashboard") >= 2
	})
	for i := range 20 {
		name := "renamed " + strconv.Itoa(i)
		b.get(a, "/") // within the window in which kept results are given
		if got := b.rename(a, agentA, name); got.status != http.StatusOK {
			t.Fatalf("rename: %d %s", got.status, got.body)
		}
		if names, _ := b.names(a); names[agentA] != name {
			t.Fatalf("round %d: the overview still says %q", i, names[agentA])
		}
		if got := b.detailName(a, agentA); got != name {
			t.Fatalf("round %d: the detail still says %q", i, got)
		}
		// The other machine hears of it over its channel.
		eventually(t, "the other panel", func() bool {
			names, _ := b.names(other)
			return names[agentA] == name && b.detailName(other, agentA) == name
		})
	}
}

// A read that left before a change must not become the kept result.
func TestOldReadStillOnItsWayIsNotKept(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	held, release := make(chan struct{}), make(chan struct{})
	var once = make(chan struct{}, 1)
	once <- struct{}{}
	c.hook(func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
		if r.URL.Path != "/api/v1/web/dashboard" {
			return false
		}
		select {
		case <-once:
		default:
			return false
		}
		record := httptest.NewRecorder()
		next.ServeHTTP(record, r) // the answer as of now
		close(held)
		<-release
		for name, values := range record.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(record.Code)
		_, _ = w.Write(record.Body.Bytes())
		return true
	})
	b.get(a, "/")
	slow := make(chan string, 1)
	reader := b.clone()
	go func() {
		names, _ := reader.names(a)
		slow <- names[agentA]
	}()
	<-held
	if got := b.rename(a, agentA, "after"); got.status != http.StatusOK {
		t.Fatalf("rename: %d %s", got.status, got.body)
	}
	if names, _ := b.names(a); names[agentA] != "after" {
		t.Fatalf("a read after the change joined the old one: %q", names[agentA])
	}
	close(release)
	if got := <-slow; got != "alpha" {
		t.Fatalf("the slow read = %q", got)
	}
	b.get(a, "/")
	if names, _ := b.names(a); names[agentA] != "after" {
		t.Fatalf("the old answer replaced the new one: %q", names[agentA])
	}
}

func TestKeptResultsAreGivenAfterAPage(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh, func(o *panel.Options) { o.PageWindow, o.DetailFresh = time.Second, 2*time.Second })
	b := c.browser()
	b.mustLogin(a)
	reads := func(path string) int { return c.reached("GET", path) }
	b.get(a, "/")
	_, first := b.names(a)
	b.get(a, "/api/v1/web/agents/"+agentA)
	b.get(a, card)
	cardPath, _, _ := strings.Cut(card, "?")
	overview, detail, graphs := reads("/api/v1/web/dashboard"), reads("/api/v1/web/agents/"+agentA), reads(cardPath)
	time.Sleep(300 * time.Millisecond)
	b.get(a, "/")
	_, second := b.names(a)
	b.get(a, "/api/v1/web/agents/"+agentA)
	b.get(a, card)
	if reads("/api/v1/web/dashboard") != overview || reads("/api/v1/web/agents/"+agentA) != detail || reads(cardPath) != graphs {
		t.Fatal("kept results were not given right after the page")
	}
	clock := func(a answer) int64 {
		var value struct {
			Now int64 `json:"server_now"`
		}
		_ = json.Unmarshal(a.body, &value)
		return value.Now
	}
	if d := clock(second) - clock(first); d < 300 || d > 5000 {
		t.Fatalf("server_now moved %d ms on a kept overview", d)
	}
	// Later the overview and the graphs are read from the Server again, a young
	// detail is still given.
	time.Sleep(1100 * time.Millisecond)
	b.names(a)
	b.get(a, card)
	b.get(a, "/api/v1/web/agents/"+agentA)
	if reads("/api/v1/web/dashboard") != overview+1 || reads(cardPath) != graphs+1 {
		t.Fatal("kept results were given long after the page")
	}
	if reads("/api/v1/web/agents/"+agentA) != detail {
		t.Fatal("a young detail was not given from hand")
	}
	// On the machine on duty everything is read from the Server.
	c.local.Store(true)
	eventually(t, "the local Server", func() bool {
		before := reads("/api/v1/web/agents/" + agentA)
		time.Sleep(300 * time.Millisecond)
		b.get(a, "/api/v1/web/agents/"+agentA)
		return reads("/api/v1/web/agents/"+agentA) == before+1
	})
}

func TestBatch(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	other := "/api/v1/web/agents/" + agentB + "/resources/history?hours=24"
	batch := panelproto.BatchPath + "?p=" + url.QueryEscape(card) + "&p=" + url.QueryEscape(other) + "&p=" + url.QueryEscape(card)
	read := func() []struct {
		Status int
		Body   json.RawMessage
	} {
		got := b.get(a, batch)
		var results []struct {
			Status int
			Body   json.RawMessage
		}
		if got.status != http.StatusOK || json.Unmarshal(got.body, &results) != nil || len(results) != 3 {
			t.Fatalf("batch: %d %s", got.status, got.body)
		}
		return results
	}
	for _, result := range read() {
		if result.Status != http.StatusOK || len(result.Body) == 0 {
			t.Fatalf("batch entry: %+v", result)
		}
	}
	b.get(a, "/")
	read()
	if n := c.reached("GET", panelproto.BatchPath); n != 1 {
		t.Fatalf("%d batch reads reached the Server, want 1", n)
	}
	if got := b.get(a, panelproto.BatchPath+"?p="+url.QueryEscape("/api/v1/web/settings")); got.status != http.StatusBadRequest {
		t.Fatalf("batch of another path: %d", got.status)
	}
	c.cut()
	eventually(t, "lost", func() bool { upstream, _, _ := b.panelState(a); return upstream == "lost" })
	batch = panelproto.BatchPath + "?p=" + url.QueryEscape(card) + "&p=" + url.QueryEscape(other) + "&p=" + url.QueryEscape("/api/v1/web/agents/"+agentB+"/network-quality/v4/config")
	results := read()
	if results[0].Status != http.StatusOK || results[1].Status != http.StatusOK || results[2].Status != http.StatusServiceUnavailable {
		t.Fatalf("batch while lost: %+v", results)
	}
}

func TestLogoutReachesBothMachines(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la"), c.panel("hk")
	b := c.browser()
	b.mustLogin(a)
	stolen := b.clone()
	eventually(t, "both", func() bool { return b.get(other, "/api/v1/web/session").status == http.StatusOK })
	stream, _ := b.events(other)
	waitEvent(t, stream, "panel", `"upstream":"ok"`)
	if got := b.form(a, "/logout", url.Values{"csrf_token": {b.csrf}}); got.status != http.StatusSeeOther {
		t.Fatalf("logout: %d %s", got.status, got.body)
	}
	if got := stolen.get(a, "/api/v1/web/session"); got.status != http.StatusUnauthorized {
		t.Fatalf("after logout on the same machine: %d", got.status)
	}
	eventually(t, "the other machine", func() bool { return stolen.get(other, "/api/v1/web/session").status == http.StatusUnauthorized })
	waitClosed(t, stream)
}

func TestLogoutWhileCutOffIsMadeUp(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la"), c.panel("hk")
	b := c.browser()
	b.mustLogin(a)
	stolen := b.clone()
	eventually(t, "both", func() bool { return b.get(other, "/api/v1/web/session").status == http.StatusOK })
	c.cut()
	eventually(t, "lost", func() bool { upstream, _, _ := b.panelState(a); return upstream == "lost" })
	if got := b.form(a, "/logout", url.Values{"csrf_token": {b.csrf}}); got.status != http.StatusSeeOther {
		t.Fatalf("logout while lost: %d", got.status)
	}
	// It is remembered over a restart of the program that took it.
	a.stop()
	restarted := c.start(panel.Options{Config: c.restartConfig("la", a.state), Version: c.version.Version, Commit: c.version.Commit,
		Logger: quiet(), PingEvery: 200 * time.Millisecond, ChannelTimeout: time.Second, Tick: time.Hour})
	if got := stolen.get(restarted, "/api/v1/web/session"); got.status != http.StatusUnauthorized {
		t.Fatalf("after restart: %d", got.status)
	}
	c.down.Store(false)
	eventually(t, "the other machine", func() bool { return stolen.get(other, "/api/v1/web/session").status == http.StatusUnauthorized })
}

func TestPasswordChangeEndsOldSessions(t *testing.T) {
	c := newCluster(t)
	a, other := c.panel("la"), c.panel("hk")
	b := c.browser()
	b.mustLogin(a)
	second := c.browser()
	second.mustLogin(other)
	got := b.change(a, http.MethodPost, "/api/v1/web/settings/password", map[string]string{"current_password": password, "new_password": newPassword, "confirm_password": newPassword})
	if got.status != http.StatusNoContent {
		t.Fatalf("change password: %d %s", got.status, got.body)
	}
	if got := second.get(a, "/api/v1/web/session"); got.status != http.StatusUnauthorized {
		t.Fatalf("old session on the machine that changed it: %d", got.status)
	}
	eventually(t, "the other machine", func() bool { return second.get(other, "/api/v1/web/session").status == http.StatusUnauthorized })
	if got := second.login(a, a, password); got.status != http.StatusUnauthorized {
		t.Fatalf("old password: %d", got.status)
	}
	for _, n := range []*node{a, other} {
		eventually(t, "the new password", func() bool { return second.login(n, n, newPassword).status == http.StatusSeeOther })
	}
}

func TestWrongCurrentPasswordsEndTheSession(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la")
	b := c.browser()
	b.mustLogin(a)
	body := map[string]string{"current_password": "not the password", "new_password": newPassword, "confirm_password": newPassword}
	for i := range 5 {
		got := b.clone().change(a, http.MethodPost, "/api/v1/web/settings/password", body)
		want := "wrong_current"
		if i == 4 {
			want = "locked_out"
		}
		if got.code() != want {
			t.Fatalf("attempt %d: %d %s", i, got.status, got.body)
		}
	}
	if got := b.get(a, "/api/v1/web/session"); got.status != http.StatusUnauthorized {
		t.Fatalf("after five wrong passwords: %d", got.status)
	}
}

func TestWhileTheServerIsGone(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la")
	b := c.browser()
	b.mustLogin(a)
	b.get(a, "/")
	eventually(t, "a kept detail", func() bool { return b.detailName(a, agentB) == "beta" })
	b.names(a)
	stream, _ := b.events(a)
	waitEvent(t, stream, "panel", `"writable":true`)
	c.cut()
	waitEvent(t, stream, "panel", `"upstream":"lost"`)
	// The stream stays; the last data stays readable.
	if names, got := b.names(a); got.status != http.StatusOK || names[agentA] != "alpha" {
		t.Fatalf("overview while lost: %d %v", got.status, names)
	}
	fresh := b.request(a.server.URL, http.MethodGet, "/api/v1/web/dashboard", "", nil)
	fresh.Header.Set("X-404-Probe-Dashboard-Fresh", "1")
	if got := b.send(fresh); got.status != http.StatusServiceUnavailable {
		t.Fatalf("fresh dashboard while lost: %d", got.status)
	}
	if got := b.detailName(a, agentB); got != "beta" {
		t.Fatalf("detail while lost: %q", got)
	}
	if got := b.get(a, "/api/v1/web/settings/password"); got.status != http.StatusServiceUnavailable || got.code() != "panel_upstream_lost" {
		t.Fatalf("other read while lost: %d %s", got.status, got.body)
	}
	got := b.rename(a, agentA, "nope")
	if got.status != http.StatusServiceUnavailable || got.code() != "panel_upstream_lost" || !strings.Contains(string(got.body), "当班机失联，暂时不能修改") {
		t.Fatalf("change while lost: %d %s", got.status, got.body)
	}
	if got := b.get(a, "/"); got.status != http.StatusOK {
		t.Fatalf("page while lost: %d", got.status)
	}
	// Logging in still works, also after a restart of the program.
	if got := c.browser().login(a, a, password); got.status != http.StatusSeeOther {
		t.Fatalf("login while lost: %d", got.status)
	}
	a.stop()
	restarted := c.start(panel.Options{Config: c.restartConfig("la", a.state), Version: c.version.Version, Commit: c.version.Commit,
		Logger: quiet(), PingEvery: 200 * time.Millisecond, ChannelTimeout: time.Second, Tick: 50 * time.Millisecond})
	if got := c.browser().login(restarted, restarted, password); got.status != http.StatusSeeOther {
		t.Fatalf("login after restart while lost: %d", got.status)
	}
	if got := b.get(restarted, "/api/v1/web/dashboard"); got.status != http.StatusServiceUnavailable {
		t.Fatalf("data survived the restart: %d", got.status)
	}
	// Recovery: streams are closed so that pages reload.
	stream, _ = b.events(restarted)
	waitEvent(t, stream, "panel", `"upstream":"lost"`)
	c.down.Store(false)
	waitClosed(t, stream)
	eventually(t, "recovery", func() bool { upstream, writable, _ := b.panelState(restarted); return upstream == "ok" && writable })
	if got := b.rename(restarted, agentA, "back"); got.status != http.StatusOK {
		t.Fatalf("change after recovery: %d %s", got.status, got.body)
	}
}

func TestEventsAreRelayed(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la")
	b := c.browser()
	b.mustLogin(a)
	stream, _ := b.events(a)
	waitEvent(t, stream, "panel", `"node":"la"`)
	if got := b.rename(a, agentA, "seen live"); got.status != http.StatusOK {
		t.Fatalf("rename: %d", got.status)
	}
	waitEvent(t, stream, "dashboard", agentA)
	// A broken channel may have missed events: the pages reconnect.
	c.server.CloseClientConnections()
	waitClosed(t, stream)
}

func TestChangesExpire(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la")
	b := c.browser()
	b.mustLogin(a)
	path := "/api/v1/web/agents/" + agentA + "/name"
	eventually(t, "the channel", func() bool { return b.rename(a, agentA, "start").status == http.StatusOK })
	before := c.reached("PUT", path)
	for name, value := range map[string]string{
		"missing": "", "old": strconv.FormatInt(time.Now().Add(-31*time.Second).UnixMilli(), 10),
		"ahead": strconv.FormatInt(time.Now().Add(31*time.Second).UnixMilli(), 10), "garbled": "soon",
	} {
		request := b.request(a.server.URL, http.MethodPut, path, "application/json", []byte(`{"name":"late"}`))
		if value == "" {
			request.Header.Del(panelproto.HeaderWorkerAt)
		} else {
			request.Header.Set(panelproto.HeaderWorkerAt, value)
		}
		if got := b.send(request); got.status != http.StatusConflict {
			t.Fatalf("%s: %d %s", name, got.status, got.body)
		}
	}
	// A body that trickles in past the limit is not sent on either.
	reader, writer := io.Pipe()
	request := b.request(a.server.URL, http.MethodPut, path, "application/json", nil)
	request.Body, request.ContentLength, request.GetBody = reader, -1, nil
	request.Header.Set(panelproto.HeaderWorkerAt, strconv.FormatInt(time.Now().Add(-29*time.Second).UnixMilli(), 10))
	go func() {
		time.Sleep(1500 * time.Millisecond)
		_, _ = writer.Write([]byte(`{"name":"late"}`))
		_ = writer.Close()
	}()
	if got := b.send(request); got.status != http.StatusConflict {
		t.Fatalf("slow body: %d %s", got.status, got.body)
	}
	if c.reached("PUT", path) != before {
		t.Fatal("an expired change reached the Server")
	}
}

func TestUnknownOutcome(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la")
	b := c.browser()
	b.mustLogin(a)
	b.get(a, "/")
	eventually(t, "the overview", func() bool { names, _ := b.names(a); return names[agentA] == "alpha" })
	c.hook(func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
		if r.Method != http.MethodPut {
			return false
		}
		next.ServeHTTP(httptest.NewRecorder(), r) // carried out,
		panic(http.ErrAbortHandler)               // and the answer lost
	})
	got := b.rename(a, agentA, "maybe")
	if got.status != http.StatusGatewayTimeout || got.code() != "outcome_unknown" || !strings.Contains(string(got.body), "没有确认成功，请刷新看一下") {
		t.Fatalf("lost answer: %d %s", got.status, got.body)
	}
	if names, _ := b.names(a); names[agentA] != "maybe" {
		t.Fatalf("after an unknown outcome the overview says %q", names[agentA])
	}
	if n := c.reached("PUT", "/api/v1/web/agents/"+agentA+"/name"); n != 1 {
		t.Fatalf("the change was sent %d times", n)
	}
}

func TestAnotherVersionPassesEverythingOn(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", func(o *panel.Options) { o.Version = "v0.0.0-other" })
	b := c.browser()
	b.mustLogin(a)
	for _, path := range []string{"/", "/style.css", "/api/v1/web/dashboard", "/api/v1/web/agents/" + agentA} {
		file, _, _ := strings.Cut(path, "?")
		before := c.reached("GET", file)
		for range 3 {
			if got := b.get(a, path); got.status != http.StatusOK {
				t.Fatalf("%s: %d %s", path, got.status, got.body)
			}
		}
		if c.reached("GET", file) != before+3 {
			t.Fatalf("%s was not passed on each time", path)
		}
	}
}

// What a panel sends cannot be used again, changed, or aimed elsewhere.
func TestSignedRequests(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	captured := make(chan *http.Request, 1)
	c.hook(func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
		if r.Method == http.MethodPut {
			if r.Header.Get("Cookie") != "" {
				t.Error("a browser cookie crossed to the Server")
			}
			select {
			case captured <- r.Clone(r.Context()):
			default:
			}
		}
		return false
	})
	eventually(t, "the channel", func() bool { return b.rename(a, agentA, "once").status == http.StatusOK })
	original := <-captured
	replay := func(change func(*http.Request)) int {
		request, _ := http.NewRequest(original.Method, c.server.URL+original.URL.RequestURI(), strings.NewReader(`{"name":"once"}`))
		request.Header = original.Header.Clone()
		change(request)
		return b.send(request).status
	}
	if got := replay(func(*http.Request) {}); got != http.StatusForbidden {
		t.Fatalf("replay: %d", got)
	}
	if got := replay(func(r *http.Request) { r.URL.Path = "/api/v1/web/agents/" + agentB + "/name" }); got != http.StatusForbidden {
		t.Fatalf("another path: %d", got)
	}
	sign := func(method, path string, identity panelproto.Identity, key panelproto.Key, at time.Time) int {
		request, _ := http.NewRequest(method, c.server.URL+path, strings.NewReader("{}"))
		panelproto.Sign(request, key, identity, []byte("{}"), at)
		return b.send(request).status
	}
	channel := panelproto.Identity{Role: panelproto.RoleChannel}
	if got := sign(http.MethodPost, panelproto.RevokePath, channel, key(), time.Now()); got != http.StatusForbidden {
		t.Fatalf("wrong key: %d", got)
	}
	background := panelproto.Identity{Role: panelproto.RoleBackground}
	for _, path := range []string{"/api/v1/report", "/api/v1/control/agents", "/api/v1/web/settings/password"} {
		if got := sign(http.MethodPost, path, background, c.config.PeerKey, time.Now()); got != http.StatusForbidden {
			t.Fatalf("background POST %s: %d", path, got)
		}
	}
	user := panelproto.Identity{Role: panelproto.RoleUser, SentAt: time.Now().Add(-time.Minute)}
	if got := sign(http.MethodPut, "/api/v1/web/agents/"+agentA+"/name", user, c.config.PeerKey, time.Now()); got != http.StatusConflict {
		t.Fatalf("a change from a minute ago: %d", got)
	}
}

// With the Worker failing open the Server answers at the panel address itself.
func TestServerAtThePanelAddress(t *testing.T) {
	c := newCluster(t)
	b := c.browser()
	direct := func(method, path, contentType string, body []byte) answer {
		request := b.request(c.server.URL, method, path, contentType, body)
		request.Host = strings.TrimPrefix(panelOrigin, "http://")
		return b.send(request)
	}
	page := direct(http.MethodGet, "/login", "", nil)
	found := loginToken.FindSubmatch(page.body)
	if found == nil {
		t.Fatalf("login page: %d %s", page.status, page.body)
	}
	got := direct(http.MethodPost, "/login", "application/x-www-form-urlencoded",
		[]byte(url.Values{"csrf_token": {string(found[1])}, "password": {password}}.Encode()))
	if got.status != http.StatusSeeOther {
		t.Fatalf("login: %d %s", got.status, got.body)
	}
	var session struct {
		Agent string `json:"agent_origin"`
	}
	if _ = json.Unmarshal(direct(http.MethodGet, "/api/v1/web/session", "", nil).body, &session); session.Agent != c.server.URL {
		t.Fatalf("agent_origin = %q", session.Agent)
	}
	if got := direct(http.MethodGet, "/api/v1/web/panel", "", nil); strings.TrimSpace(string(got.body)) != `{"enabled":false}` {
		t.Fatalf("panel state on the Server: %s", got.body)
	}
}

func TestWebSessionsNearbyGroupRevoke(t *testing.T) {
	c := newCluster(t)
	left, right := c.panel("la"), c.panel("hk")
	first, second := c.browser(), c.browser()
	first.mustLogin(left)
	second.mustLogin(right)
	unseen := c.browser()
	unseen.mustLogin(right)
	stolen := first.clone()
	if got := first.get(left, "/api/v1/web/session"); got.status != http.StatusOK ||
		!strings.Contains(string(got.body), `"remembered":false`) {
		t.Fatalf("nearby session status %d", got.status)
	}
	eventually(t, "three nearby browser logins are counted", func() bool {
		got := first.get(left, "/api/v1/web/sessions")
		return got.status == http.StatusOK && strings.Contains(string(got.body), `"id":"nearby"`) &&
			strings.Contains(string(got.body), `"current":true`) &&
			strings.Contains(string(got.body), `"nearby_count":3`)
	})
	stream, _ := second.events(right)
	waitEvent(t, stream, "panel", `"upstream":"ok"`)
	got := first.change(left, http.MethodPost, "/api/v1/web/sessions/revoke", map[string]string{"id": "nearby"})
	if got.status != http.StatusOK || !strings.Contains(string(got.body), `"current_ended":true`) {
		t.Fatalf("revoke nearby sessions status %d: %s", got.status, got.body)
	}
	waitClosed(t, stream)
	for _, browser := range []*browser{stolen, second, unseen} {
		eventually(t, "nearby browser signed out on both machines", func() bool {
			return browser.get(left, "/api/v1/web/session").status == http.StatusUnauthorized &&
				browser.get(right, "/api/v1/web/session").status == http.StatusUnauthorized
		})
	}
	fresh := c.browser()
	fresh.mustLogin(right)
	if got := fresh.get(left, "/api/v1/web/session"); got.status != http.StatusOK {
		t.Fatalf("new login after group revocation status %d", got.status)
	}
}
