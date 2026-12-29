//go:build linux

package ha_test

// Nearby access on a running pair: the HA daemons and their Servers of the
// two-machine tests, the panel programs that "ha nearby" starts in processes of
// their own, and a fake R2 and Cloudflare.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/ha"
	"404-probe/internal/nearby"
	"404-probe/internal/nearby/nearbytest"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	"404-probe/internal/storage"
)

const (
	envPanelInternet = "PROBE_PANEL_INTERNET"
	envPanelVersion  = "PROBE_PANEL_VERSION"
	testNodeHeader   = "X-Test-Node"
	nearbyPanel      = "https://panel.example.com"
)

// toInternet sends a panel program's public requests to the test's own
// server, saying which machine asks.
func toInternet(address, node string) http.RoundTripper {
	target, err := url.Parse(address)
	if err != nil {
		panic(err)
	}
	return nbTransport(func(r *http.Request) (*http.Response, error) {
		sent := r.Clone(r.Context())
		sent.URL.Scheme, sent.URL.Host, sent.Host = target.Scheme, target.Host, target.Host
		sent.Header.Set(testNodeHeader, node)
		return http.DefaultTransport.RoundTrip(sent)
	})
}

// realBox runs one machine's processes.
type realBox struct {
	t        *testing.T
	pair     *ha.PanelPair
	box      *nbBox
	internet string
	setup    string
	address  string // where the panel program really listens

	mu      sync.Mutex
	program *exec.Cmd
	starts  int
}

func (r *realBox) started(unit string) {
	if unit != "404-probe-panel.service" {
		return
	}
	var config panelproto.Config
	if err := json.Unmarshal([]byte(r.box.read("/etc/404-probe-panel/panel.json")), &config); err != nil {
		r.t.Errorf("%s: panel.json: %v", r.box.node, err)
		return
	}
	// What the file says, with the test's addresses in place of the public ones.
	r.address = freeAddress(r.t)
	config.Listen, config.Server, config.AgentOrigin = r.address, r.pair.Server(r.box.node), r.pair.Router
	config.StateDir = filepath.Join(r.box.root, "panel-state")
	data, _ := json.Marshal(programSetup{Config: config, Debug: freeAddress(r.t)})
	if err := os.WriteFile(r.setup, data, 0600); err != nil {
		r.t.Error(err)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), envPanelProgram+"="+r.setup, envPanelInternet+"="+r.internet, envPanelVersion+"="+ha.FixtureVersion)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		r.t.Error(err)
		return
	}
	r.mu.Lock()
	r.program = cmd
	r.starts++
	r.mu.Unlock()
}

func (r *realBox) stopped(unit string) {
	if unit == "404-probe-panel.service" {
		r.kill()
	}
}

func (r *realBox) kill() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.program != nil {
		_ = r.program.Process.Kill()
		_ = r.program.Wait()
		r.program = nil
	}
}

func (r *realBox) process() (pid, starts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.program != nil {
		pid = r.program.Process.Pid
	}
	return pid, r.starts
}

func (r *realBox) serverActive() bool {
	holder, _, err := r.pair.Lease()
	return err == nil && holder == r.box.node
}

func (r *realBox) restartServer() {
	if !r.pair.KillServer(r.box.node) {
		r.t.Errorf("%s: no Server to restart", r.box.node)
	}
}

func forward(request *http.Request, base string) (*http.Response, error) {
	target, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	sent := request.Clone(request.Context())
	sent.URL.Scheme, sent.URL.Host, sent.Host, sent.RequestURI = "http", target.Host, request.URL.Host, ""
	if request.GetBody != nil {
		if sent.Body, err = request.GetBody(); err != nil {
			return nil, err
		}
	}
	return direct.Do(sent)
}

func (r *realBox) panel(request *http.Request) (*http.Response, error) {
	return forward(request, "http://"+r.address)
}

func (r *realBox) server(request *http.Request) (*http.Response, error) {
	return forward(request, r.pair.Server(r.box.node))
}

// browser is one visitor of the new panel address, near the first machine.
type browser struct {
	w       *nbWorld
	cookies map[string]string
	csrf    string
}

func (b *browser) do(method, path, contentType string, body []byte) (int, []byte) {
	request, err := http.NewRequest(method, nearbyPanel+path, bytes.NewReader(body))
	if err != nil {
		b.w.t.Fatal(err)
	}
	if method != http.MethodGet {
		request.Header.Set("Origin", nearbyPanel)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		// The Worker writes this.
		request.Header.Set(panelproto.HeaderWorkerAt, strconv.FormatInt(time.Now().UnixMilli(), 10))
		request.Header.Set("Content-Type", contentType)
	}
	for name, value := range b.cookies {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	request.Header.Set("X-CSRF-Token", b.csrf)
	response, err := b.w.public(b.w.machines["nodeA"], request.URL.Host, request)
	if err != nil {
		return 0, nil
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil
	}
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 {
			delete(b.cookies, cookie.Name)
		} else {
			b.cookies[cookie.Name] = cookie.Value
		}
	}
	return response.StatusCode, data
}

func (b *browser) login() int {
	_, page := b.do(http.MethodGet, "/login", "", nil)
	found := loginToken.FindSubmatch(page)
	if found == nil {
		return 0
	}
	form := url.Values{"csrf_token": {string(found[1])}, "password": {firstSecret}}
	status, _ := b.do(http.MethodPost, "/login", "application/x-www-form-urlencoded", []byte(form.Encode()))
	if status == http.StatusSeeOther {
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		_, data := b.do(http.MethodGet, "/api/v1/web/session", "", nil)
		_ = json.Unmarshal(data, &session)
		b.csrf = session.CSRF
	}
	return status
}

func (b *browser) rename(name string) (int, []byte) {
	data, _ := json.Marshal(map[string]string{"name": name})
	return b.do(http.MethodPut, "/api/v1/web/agents/"+agents[0]+"/name", "application/json", data)
}

func TestNearbyRunningPair(t *testing.T) {
	dir := t.TempDir()
	roots := map[string]string{"nodeA": t.TempDir(), "nodeB": t.TempDir()}
	hash, err := auth.HashPassword([]byte(firstSecret))
	if err != nil {
		t.Fatal(err)
	}
	setup := filepath.Join(dir, "server.json")
	data, _ := json.Marshal(serverSetup{PasswordHash: hash, Log: filepath.Join(dir, "executed"), NearbyRoots: roots})
	if err := os.WriteFile(setup, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envServerChild, setup)
	pair := ha.NewPanelPair(t, 30, func(ctx context.Context, store *storage.Store) error {
		return store.AddAgent(ctx, agents[0], "agent0", bytes.Repeat([]byte{1}, 32), time.Now())
	})

	w := &nbWorld{t: t, pair: pair, cf: nearbytest.New(), machines: map[string]*nbBox{}, second: "nodeB"}
	where := map[string]panel.Location{"nodeA": {Latitude: 34.05, Longitude: -118.24, City: "Los Angeles"},
		"nodeB": {Latitude: 50.11, Longitude: 8.68, City: "Frankfurt"}}
	internet := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, r *http.Request) {
		at, ok := where[r.Header.Get(testNodeHeader)]
		if !ok || r.URL.Path != panel.WherePath {
			response.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(response).Encode(map[string]string{"city": at.City,
			"latitude": fmt.Sprint(at.Latitude), "longitude": fmt.Sprint(at.Longitude)})
	}))
	t.Cleanup(internet.Close)

	boxes := map[string]*realBox{}
	for i, node := range []string{"nodeA", "nodeB"} {
		m := &nbBox{w: w, node: node, root: roots[node], listen: fmt.Sprintf("127.0.0.1:%d", 18974+i),
			server: strings.TrimPrefix(pair.Server(node), "http://"), lat: where[node].Latitude, lon: where[node].Longitude,
			active: map[string]bool{}, enabled: map[string]bool{}, restarts: map[string]int{}, output: &nbConsole{}}
		w.machines[node] = m
		r := &realBox{t: t, pair: pair, box: m, internet: internet.URL, setup: filepath.Join(dir, "panel-"+node+".json")}
		boxes[node], m.real = r, r
		t.Cleanup(r.kill)
		w.wire(m)
		m.env.Version = ha.FixtureVersion
		// Here time really has to pass for processes to get anywhere.
		m.env.Pause = func(ctx context.Context, _ time.Duration) bool {
			time.Sleep(150 * time.Millisecond)
			w.tick(ctx, m)
			return ctx.Err() == nil
		}
	}
	w.primary = w.machines["nodeA"]
	before := w.cf.Snapshot()
	syncNode := func(node string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return w.machines[node].env.Sync(ctx)
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s\n%s", what, w.primary.output.text())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	// Turning it on, on the machine on duty only: the standby follows by itself.
	w.primary.output.answers = []string{"panel.example.com", "", "", "y", "", ""}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := w.primary.env.On(ctx, nearby.Options{}); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	for node, r := range boxes {
		if pid, _ := r.process(); pid == 0 {
			t.Fatalf("%s: no panel program", node)
		}
	}
	user := &browser{w: w, cookies: map[string]string{}}
	if status := user.login(); status != http.StatusSeeOther {
		t.Fatalf("login through the new address: %d", status)
	}
	if status, body := user.rename("before"); status != http.StatusOK {
		t.Fatalf("change before the takeover: %d %s", status, body)
	}

	// R2 cannot be read: nothing is touched.
	pidA, _ := boxes["nodeA"].process()
	pidB, _ := boxes["nodeB"].process()
	files := w.machines["nodeB"].read("/etc/404-probe-panel/panel.json")
	pair.SetOffline(true)
	for _, node := range []string{"nodeA", "nodeB"} {
		if err := syncNode(node); err == nil {
			t.Errorf("%s: sync read R2 while it was down", node)
		}
	}
	pair.SetOffline(false)
	afterA, _ := boxes["nodeA"].process()
	afterB, _ := boxes["nodeB"].process()
	if afterA != pidA || afterB != pidB || w.machines["nodeB"].read("/etc/404-probe-panel/panel.json") != files {
		t.Errorf("an unreadable R2 changed the machines: %d->%d, %d->%d", pidA, afterA, pidB, afterB)
	}

	// The standby takes over; the new address keeps working, with nothing to do.
	if err := pair.Takeover(); err != nil {
		t.Fatal(err)
	}
	eventually("the panel address after the takeover", func() bool {
		status, _ := user.do(http.MethodGet, "/api/v1/web/session", "", nil)
		return status == http.StatusOK
	})
	eventually("a change after the takeover", func() bool {
		status, _ := user.rename("after")
		return status == http.StatusOK
	})
	// Each program takes a moment to reach the new machine on duty; until then
	// its sync says just that. Anything else is an error at once.
	for _, node := range []string{"nodeB", "nodeA"} {
		var err error
		eventually(node+" connected to the new machine on duty", func() bool {
			err = syncNode(node)
			return err == nil || !strings.Contains(err.Error(), "面板程序还没连上当班机")
		})
		if err != nil {
			t.Errorf("%s: sync after the takeover: %v", node, err)
		}
	}

	// Turning it off on the new machine on duty leaves nothing behind.
	w.primary, w.second = w.machines["nodeB"], "nodeA"
	w.primary.output.answers = []string{"y"}
	if err := w.primary.env.Off(ctx, nearby.Options{}); err != nil {
		t.Fatalf("off: %v\n%s", err, w.primary.output.text())
	}
	for _, node := range []string{"nodeA", "nodeB"} {
		if err := syncNode(node); err != nil {
			t.Errorf("%s: sync after off: %v", node, err)
		}
		w.machines[node].clean()
		if pid, _ := boxes[node].process(); pid != 0 {
			t.Errorf("%s: the panel program still runs", node)
		}
	}
	if after := w.cf.Snapshot(); after != before {
		t.Errorf("Cloudflare is not as before:\n%s\n---\n%s", before, after)
	}
	pair.WaitSteady()
}
