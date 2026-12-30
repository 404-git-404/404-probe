//go:build linux

package ha_test

// Two machines with fake systemd, the fake R2, the fake Cloudflare and the
// public addresses that follow from what is configured there.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/nearby"
	"404-probe/internal/nearby/nearbytest"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
)

const (
	nearbyVersion = "v2.0.0"
	agentOrigin   = "https://" + nearbytest.AgentHost
	nodeLAX       = "lax-0000000a"
	nodeFRA       = "fra-0000000b"
)

// nbPairing is the pair behind the two machines: the simulated one here, or
// the running one of nearby_dual_test.go.
type nbPairing interface {
	Install(root, node, origin string)
	SetLease(holder, standby string)
	Report(node, version string, clock, age time.Duration)
	SetOffline(offline bool)
	Objects() []string
	Stored() []byte
}

type nbWorld struct {
	t        *testing.T
	pair     nbPairing
	cf       *nearbytest.Cloudflare
	machines map[string]*nbBox
	primary  *nbBox
	second   string // the other machine's name

	standbyIdle bool // its timer does not run
	noLocation  bool
	agentDown   func() bool
	pauses      int
	ticking     bool
}

// box is one machine.
type nbBox struct {
	w        *nbWorld
	node     string
	root     string
	listen   string // of its panel program
	server   string // of its Server
	lat, lon float64
	city     string

	mu                 sync.Mutex
	active             map[string]bool
	enabled            map[string]bool
	restarts           map[string]int
	account            bool
	serverPanel        bool
	serverRefusesPanel bool
	serverPaused       bool // handing duty over: everything is 503
	serverStatus       int  // if non-zero, override Server HTTP status
	panelVersion       string
	failStart          string // a unit that does not start
	real               nbReal // nil: nothing really runs
	oldFlag            bool   // cloudflared without --token-file
	output             *nbConsole
	env                *nearby.Env
}

// nbReal stands in for the simulation where processes really run.
type nbReal interface {
	started(unit string)
	stopped(unit string)
	serverActive() bool
	restartServer()
	panel(r *http.Request) (*http.Response, error)
	server(r *http.Request) (*http.Response, error)
}

// nbConsole answers questions and keeps what was said.
type nbConsole struct {
	mu      sync.Mutex
	answers []string
	asked   []string
	said    strings.Builder
	secrets int
}

func (s *nbConsole) Printf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(&s.said, format+"\n", args...)
}
func (s *nbConsole) Ask(prompt string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, prompt)
	if len(s.answers) == 0 {
		return "", errors.New("已取消")
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer, nil
}
func (s *nbConsole) Secret(string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets++
	return nearbytest.Token, nil
}
func (s *nbConsole) ShowSecret(string) error { return nil }
func (s *nbConsole) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.said.String()
}

func newNBWorld(t *testing.T) *nbWorld {
	t.Helper()
	w := &nbWorld{t: t, pair: ha.NewNearbyPairing(t), cf: nearbytest.New(), machines: map[string]*nbBox{}, second: nodeFRA}
	w.primary = w.addMachine(nodeLAX, "127.0.0.1:18974", "127.0.0.1:8080", 34.05, -118.24, "Los Angeles")
	w.addMachine(nodeFRA, "127.0.0.1:18975", "127.0.0.1:8081", 50.11, 8.68, "Frankfurt")
	w.pair.SetLease(nodeLAX, nodeFRA)
	w.fresh()
	w.primary.active["404-probe-server.service"] = true
	return w
}

// fresh writes both machines' reports as their daemons would.
func (w *nbWorld) fresh() {
	for node := range w.machines {
		w.pair.Report(node, nearbyVersion, 0, 0)
	}
}

func (w *nbWorld) addMachine(node, listen, server string, lat, lon float64, city string) *nbBox {
	w.t.Helper()
	m := &nbBox{w: w, node: node, root: w.t.TempDir(), listen: listen, server: server, lat: lat, lon: lon, city: city,
		active: map[string]bool{}, enabled: map[string]bool{}, restarts: map[string]int{}, panelVersion: nearbyVersion,
		output: &nbConsole{}}
	w.machines[node] = m
	w.wire(m)
	return m
}

// wire gives a machine its configuration, its units and the commands' view of it.
func (w *nbWorld) wire(m *nbBox) {
	w.t.Helper()
	node, listen, server := m.node, m.listen, m.server
	w.pair.Install(m.root, node, agentOrigin)
	m.write("/etc/systemd/system/cloudflared.service",
		"[Service]\nExecStart=/usr/local/bin/cloudflared --no-autoupdate tunnel run --token "+nearbytest.TunnelToken(nearbytest.ExistingID)+"\n")
	m.write("/etc/systemd/system/404-probe-server.service",
		"[Service]\nExecStart=/usr/local/bin/404-probe-server serve --listen "+server+" --web-public-origin "+agentOrigin+"\n")
	m.env = &nearby.Env{Paths: ha.Paths{Root: m.root}, Units: m, Console: m.output, Version: nearbyVersion, Listen: listen,
		API: "https://api.cloudflare.test" + nearbytest.APIPrefix, HTTP: &http.Client{Transport: nbTransport(func(r *http.Request) (*http.Response, error) {
			return w.serve(m, r)
		})},
		Helper: func(_ context.Context, args ...string) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.account = args[1] == "add"
			return nil
		},
		Command: func(_ context.Context, name string, args ...string) (string, error) {
			if m.oldFlag {
				return "--token value", nil
			}
			return "--token value\n--token-file value", nil
		},
		Group: func(string) (int, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !m.account {
				return 0, errors.New("unknown user")
			}
			return os.Getgid(), nil
		},
		// Every pause is time passing: the other machine's timer fires.
		Pause: func(ctx context.Context, _ time.Duration) bool {
			w.tick(ctx, m)
			return ctx.Err() == nil
		}}
}

func (w *nbWorld) standby() *nbBox { return w.machines[w.second] }

func (w *nbWorld) tick(ctx context.Context, from *nbBox) {
	w.pauses++
	if w.ticking || w.standbyIdle || from != w.primary || w.pauses%3 != 0 {
		return
	}
	w.ticking = true
	defer func() { w.ticking = false }()
	_ = w.standby().env.Sync(ctx)
}

type nbTransport func(*http.Request) (*http.Response, error)

func (f nbTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (m *nbBox) path(path string) string { return filepath.Join(m.root, filepath.FromSlash(path)) }

func (m *nbBox) write(path, content string) {
	m.w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(path)), 0755); err != nil {
		m.w.t.Fatal(err)
	}
	if err := os.WriteFile(m.path(path), []byte(content), 0644); err != nil {
		m.w.t.Fatal(err)
	}
}

func (m *nbBox) read(path string) string {
	data, _ := os.ReadFile(m.path(path))
	return string(data)
}

// The fake systemd.
func (m *nbBox) State(_ context.Context, unit string) (ha.ServiceState, error) {
	if m.real != nil && unit == "404-probe-server.service" {
		active := m.real.serverActive()
		return ha.ServiceState{Active: active, Stopped: !active}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return ha.ServiceState{Active: m.active[unit], Stopped: !m.active[unit]}, nil
}
func (m *nbBox) Exists(_ context.Context, unit string) (bool, error) {
	_, err := os.Stat(m.path("/etc/systemd/system/" + unit))
	return err == nil, nil
}
func (m *nbBox) Start(ctx context.Context, unit string) error {
	if ok, _ := m.Exists(ctx, unit); !ok {
		return errors.New("unit not found")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failStart == unit {
		return errors.New("start failed")
	}
	if m.real != nil && !m.active[unit] {
		m.real.started(unit)
	}
	m.active[unit] = true
	if unit == "404-probe-server.service" {
		m.serverPanel = !m.serverRefusesPanel &&
			m.read("/etc/systemd/system/404-probe-server.service.d/20-panel.conf") != "" &&
			m.read("/etc/404-probe/panel-server.json") != ""
	}
	return nil
}
func (m *nbBox) Stop(_ context.Context, unit string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.real != nil && m.active[unit] {
		m.real.stopped(unit)
	}
	m.active[unit] = false
	return nil
}
func (m *nbBox) Restart(ctx context.Context, unit string) error {
	if m.real != nil && unit == "404-probe-server.service" {
		m.restarts[unit]++
		m.real.restartServer()
		return nil
	}
	if err := m.Stop(ctx, unit); err != nil {
		return err
	}
	m.mu.Lock()
	m.restarts[unit]++
	if unit == "404-probe-panel.service" {
		m.panelVersion = m.env.Version
	}
	m.mu.Unlock()
	return m.Start(ctx, unit)
}
func (m *nbBox) Enabled(_ context.Context, unit string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled[unit], nil
}
func (m *nbBox) SetEnabled(_ context.Context, unit string, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled[unit] = on
	return nil
}
func (m *nbBox) Reload(context.Context) error { return nil }
func (m *nbBox) Definition(_ context.Context, unit string) (string, error) {
	text := m.read("/etc/systemd/system/" + unit)
	if text == "" {
		return "", errors.New("no such unit")
	}
	return text, nil
}

func (m *nbBox) on(unit string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[unit]
}

func nbAnswer(status int, node, body string) *http.Response {
	recorder := httptest.NewRecorder()
	if node != "" {
		recorder.Header().Set(panelproto.HeaderNode, node)
	}
	recorder.WriteHeader(status)
	_, _ = io.WriteString(recorder, body)
	return recorder.Result()
}

// serve answers a request made on the machine from.
func (w *nbWorld) serve(from *nbBox, r *http.Request) (*http.Response, error) {
	host := r.URL.Host
	switch {
	case host == "api.cloudflare.test":
		recorder := httptest.NewRecorder()
		w.cf.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	case host == from.listen:
		return from.panel(r)
	case host == from.server:
		if from.real != nil {
			return from.real.server(r)
		}
		if !from.on("404-probe-server.service") {
			return nil, errors.New("connection refused")
		}
		from.mu.Lock()
		defer from.mu.Unlock()
		if from.serverPaused {
			return nbAnswer(503, "", ""), nil
		}
		if from.serverStatus != 0 {
			return nbAnswer(from.serverStatus, "", ""), nil
		}
		if r.URL.Path == panelproto.RevokePath && from.serverPanel && panelproto.Signed(r) {
			return nbAnswer(204, "", ""), nil
		}
		return nbAnswer(404, "", ""), nil
	}
	return w.public(from, host, r)
}

// public follows DNS, Worker routes and tunnels as configured at Cloudflare.
func (w *nbWorld) public(from *nbBox, host string, r *http.Request) (*http.Response, error) {
	w.cf.Lock()
	var target string
	for _, record := range w.cf.Records {
		if record.Name == host {
			target = record.Content
		}
	}
	var replicas []struct {
		Node, URL string
		Lat, Lon  *float64
	}
	workerKey := ""
	for _, route := range w.cf.Routes {
		if worker := w.cf.Workers[route.Script]; route.Pattern == host+"/*" && worker != nil {
			_ = json.Unmarshal([]byte(worker.Var("REPLICAS")), &replicas)
			workerKey = worker.Var("WORKER_KEY")
		}
	}
	w.cf.Unlock()
	if target == "" {
		return nil, errors.New("no such host")
	}
	if replicas != nil {
		far := func(i int) float64 {
			if replicas[i].Lat == nil {
				return math.MaxFloat64
			}
			return math.Hypot(*replicas[i].Lat-from.lat, *replicas[i].Lon-from.lon)
		}
		order := []int{}
		for i := range replicas {
			order = append(order, i)
		}
		sort.SliceStable(order, func(a, b int) bool { return far(order[a]) < far(order[b]) })
		for _, i := range order {
			forward := r.Clone(r.Context())
			forward.URL.Host = strings.TrimPrefix(replicas[i].URL, "https://")
			forward.Header.Set(panelproto.HeaderWorkerKey, workerKey)
			response, err := w.public(from, forward.URL.Host, forward)
			if err == nil && response.Header.Get(panelproto.HeaderNode) != "" {
				return response, nil
			}
		}
		return nbAnswer(503, "", "unavailable"), nil
	}
	id, ok := strings.CutSuffix(target, ".cfargotunnel.com")
	if !ok {
		return nbAnswer(522, "", ""), nil
	}
	w.cf.Lock()
	service := ""
	if tunnel := w.cf.Tunnels[id]; tunnel != nil && tunnel.Config != nil {
		for _, rule := range tunnel.Config["ingress"].([]any) {
			entry := rule.(map[string]any)
			if name, _ := entry["hostname"].(string); name == host || name == "" {
				service, _ = entry["service"].(string)
				break
			}
		}
	}
	w.cf.Unlock()
	switch {
	case service == "":
		return nbAnswer(530, "", ""), nil
	case service == "http_status:404":
		return nbAnswer(404, "", ""), nil
	case id == nearbytest.ExistingID:
		if host == nearbytest.AgentHost && w.agentDown != nil && w.agentDown() {
			return nbAnswer(502, "", ""), nil
		}
		return nbAnswer(200, "", "main server"), nil
	}
	for _, m := range w.machines {
		if m.on("404-probe-panel-tunnel.service") && m.read("/etc/404-probe-panel/tunnel.token") == nearbytest.TunnelToken(id)+"\n" {
			response, err := m.panel(r)
			if err != nil {
				return nbAnswer(502, "", ""), nil
			}
			return response, nil
		}
	}
	return nbAnswer(530, "", ""), nil
}

// panel is the machine's panel program, when its unit runs.
func (m *nbBox) panel(r *http.Request) (*http.Response, error) {
	if !m.on("404-probe-panel.service") {
		return nil, errors.New("connection refused")
	}
	if m.real != nil {
		return m.real.panel(r)
	}
	var config panelproto.Config
	if err := json.Unmarshal([]byte(m.read("/etc/404-probe-panel/panel.json")), &config); err != nil {
		return nil, errors.New("connection refused")
	}
	if r.Header.Get(panelproto.HeaderWorkerKey) != panelproto.WorkerKeyText(config.WorkerKey) {
		return nbAnswer(403, config.Node, ""), nil
	}
	switch r.URL.Path {
	case "/healthz":
		return nbAnswer(204, config.Node, ""), nil
	case panel.InfoPath:
		m.mu.Lock()
		info := panel.Info{Node: config.Node, Version: m.panelVersion, Time: time.Now(), Connected: true}
		m.mu.Unlock()
		if !m.w.noLocation {
			info.Location = &panel.Location{Latitude: m.lat, Longitude: m.lon, City: m.city}
		}
		data, _ := json.Marshal(info)
		return nbAnswer(200, config.Node, string(data)), nil
	case "/login":
		return nbAnswer(200, config.Node, "login"), nil
	}
	return nbAnswer(404, config.Node, ""), nil
}

// files is every file on a machine but the HA configuration it started with.
func (m *nbBox) files() map[string]string {
	found := map[string]string{}
	_ = filepath.WalkDir(m.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, _ := filepath.Rel(m.root, path)
		if data, err := os.ReadFile(path); err == nil {
			found["/"+filepath.ToSlash(name)] = string(data)
		}
		return nil
	})
	return found
}

// clean fails unless nothing of the panel program is left on the machine.
func (m *nbBox) clean() {
	m.w.t.Helper()
	for path := range m.files() {
		if strings.Contains(path, "404-probe-panel") || strings.Contains(path, "20-panel") || strings.Contains(path, "panel-server") {
			m.w.t.Errorf("%s: %s is left", m.node, path)
		}
	}
	if m.on("404-probe-panel.service") || m.on("404-probe-panel-tunnel.service") || m.account {
		m.w.t.Errorf("%s: units or account are left", m.node)
	}
}

// on runs "nearby on" with the answers a user would give the first time.
func (w *nbWorld) on(answers ...string) error {
	w.t.Helper()
	if answers == nil {
		answers = []string{"panel.example.com", "洛杉矶", "法兰克福", "y"}
	}
	w.fresh()
	w.primary.output.mu.Lock()
	w.primary.output.answers = answers
	w.primary.output.mu.Unlock()
	return w.primary.env.On(context.Background(), nearby.Options{})
}

func (w *nbWorld) off(local bool) error {
	w.t.Helper()
	w.fresh()
	w.primary.output.mu.Lock()
	w.primary.output.answers = []string{"y"}
	w.primary.output.mu.Unlock()
	return w.primary.env.Off(context.Background(), nearby.Options{Local: local})
}

// secretsKept fails when the token or a connector token shows up anywhere it
// must not.
func (w *nbWorld) secretsKept() {
	w.t.Helper()
	w.cf.Lock()
	var connectors []string
	for id := range w.cf.Tunnels {
		if id != nearbytest.ExistingID {
			connectors = append(connectors, nearbytest.TunnelToken(id))
		}
	}
	workerKey := ""
	for _, worker := range w.cf.Workers {
		if worker.Var("WORKER_KEY") != "" {
			workerKey = worker.Var("WORKER_KEY")
		}
	}
	w.cf.Unlock()
	secrets := append(connectors, nearbytest.Token, base64.StdEncoding.EncodeToString([]byte(nearbytest.Token)))
	if workerKey != "" {
		secrets = append(secrets, workerKey)
	}
	for _, m := range w.machines {
		for _, secret := range secrets {
			if strings.Contains(m.output.text(), secret) {
				w.t.Errorf("%s: a secret was printed", m.node)
			}
		}
		for path, content := range m.files() {
			if strings.Contains(content, nearbytest.Token) {
				w.t.Errorf("%s: the Cloudflare token is in %s", m.node, path)
			}
			for _, connector := range connectors {
				if path != "/etc/404-probe-panel/tunnel.token" && strings.Contains(content, connector) {
					w.t.Errorf("%s: a connector token is in %s", m.node, path)
				}
			}
		}
	}
	stored := string(w.pair.Stored())
	for _, secret := range secrets {
		if strings.Contains(stored, secret) {
			w.t.Error("a secret is on R2 unsealed")
		}
	}
}
