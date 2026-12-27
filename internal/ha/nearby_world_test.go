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

type world struct {
	t        *testing.T
	pair     *ha.NearbyPairing
	cf       *nearbytest.Cloudflare
	machines map[string]*box
	primary  *box

	standbyIdle bool // its timer does not run
	noLocation  bool
	agentDown   func() bool
	pauses      int
	ticking     bool
}

// box is one machine.
type box struct {
	w        *world
	node     string
	root     string
	listen   string // of its panel program
	server   string // of its Server
	lat, lon float64
	city     string

	mu           sync.Mutex
	active       map[string]bool
	enabled      map[string]bool
	restarts     map[string]int
	account      bool
	serverPanel  bool
	panelVersion string
	failStart    string // a unit that does not start
	oldFlag      bool   // cloudflared without --token-file
	output       *script
	env          *nearby.Env
}

// script answers questions and keeps what was said.
type script struct {
	mu      sync.Mutex
	answers []string
	asked   []string
	said    strings.Builder
	secrets int
}

func (s *script) Printf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(&s.said, format+"\n", args...)
}
func (s *script) Ask(prompt string) (string, error) {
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
func (s *script) Secret(string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets++
	return nearbytest.Token, nil
}
func (s *script) ShowSecret(string) error { return nil }
func (s *script) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.said.String()
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, pair: ha.NewNearbyPairing(t), cf: nearbytest.New(), machines: map[string]*box{}}
	w.primary = w.addMachine(nodeLAX, "127.0.0.1:18974", "127.0.0.1:8080", 34.05, -118.24, "Los Angeles")
	w.addMachine(nodeFRA, "127.0.0.1:18975", "127.0.0.1:8081", 50.11, 8.68, "Frankfurt")
	w.pair.SetLease(nodeLAX, nodeFRA)
	w.fresh()
	w.primary.active["404-probe-server.service"] = true
	return w
}

// fresh writes both machines' reports as their daemons would.
func (w *world) fresh() {
	for node := range w.machines {
		w.pair.Report(node, nearbyVersion, 0, 0)
	}
}

func (w *world) addMachine(node, listen, server string, lat, lon float64, city string) *box {
	w.t.Helper()
	m := &box{w: w, node: node, root: w.t.TempDir(), listen: listen, server: server, lat: lat, lon: lon, city: city,
		active: map[string]bool{}, enabled: map[string]bool{}, restarts: map[string]int{}, panelVersion: nearbyVersion,
		output: &script{}}
	w.machines[node] = m
	w.pair.Install(m.root, node, agentOrigin)
	m.write("/etc/systemd/system/cloudflared.service",
		"[Service]\nExecStart=/usr/local/bin/cloudflared --no-autoupdate tunnel run --token "+nearbytest.TunnelToken(nearbytest.ExistingID)+"\n")
	m.write("/etc/systemd/system/404-probe-server.service",
		"[Service]\nExecStart=/usr/local/bin/404-probe-server serve --listen "+server+" --web-public-origin "+agentOrigin+"\n")
	m.env = &nearby.Env{Paths: ha.Paths{Root: m.root}, Units: m, Console: m.output, Version: nearbyVersion, Listen: listen,
		API: "https://api.cloudflare.test" + nearbytest.APIPrefix, HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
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
	return m
}

func (w *world) standby() *box { return w.machines[nodeFRA] }

func (w *world) tick(ctx context.Context, from *box) {
	w.pauses++
	if w.ticking || w.standbyIdle || from != w.primary || w.pauses%3 != 0 {
		return
	}
	w.ticking = true
	defer func() { w.ticking = false }()
	_ = w.standby().env.Sync(ctx)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (m *box) path(path string) string { return filepath.Join(m.root, filepath.FromSlash(path)) }

func (m *box) write(path, content string) {
	m.w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(path)), 0755); err != nil {
		m.w.t.Fatal(err)
	}
	if err := os.WriteFile(m.path(path), []byte(content), 0644); err != nil {
		m.w.t.Fatal(err)
	}
}

func (m *box) read(path string) string {
	data, _ := os.ReadFile(m.path(path))
	return string(data)
}

// The fake systemd.
func (m *box) State(_ context.Context, unit string) (ha.ServiceState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ha.ServiceState{Active: m.active[unit], Stopped: !m.active[unit]}, nil
}
func (m *box) Exists(_ context.Context, unit string) (bool, error) {
	_, err := os.Stat(m.path("/etc/systemd/system/" + unit))
	return err == nil, nil
}
func (m *box) Start(ctx context.Context, unit string) error {
	if ok, _ := m.Exists(ctx, unit); !ok {
		return errors.New("unit not found")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failStart == unit {
		return errors.New("start failed")
	}
	m.active[unit] = true
	if unit == "404-probe-server.service" {
		m.serverPanel = m.read("/etc/systemd/system/404-probe-server.service.d/20-panel.conf") != "" &&
			m.read("/etc/404-probe/panel-server.json") != ""
	}
	return nil
}
func (m *box) Stop(_ context.Context, unit string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[unit] = false
	return nil
}
func (m *box) Restart(ctx context.Context, unit string) error {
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
func (m *box) Enabled(_ context.Context, unit string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled[unit], nil
}
func (m *box) SetEnabled(_ context.Context, unit string, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled[unit] = on
	return nil
}
func (m *box) Reload(context.Context) error { return nil }
func (m *box) Definition(_ context.Context, unit string) (string, error) {
	text := m.read("/etc/systemd/system/" + unit)
	if text == "" {
		return "", errors.New("no such unit")
	}
	return text, nil
}

func (m *box) on(unit string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[unit]
}

func answer(status int, node, body string) *http.Response {
	recorder := httptest.NewRecorder()
	if node != "" {
		recorder.Header().Set(panelproto.HeaderNode, node)
	}
	recorder.WriteHeader(status)
	_, _ = io.WriteString(recorder, body)
	return recorder.Result()
}

// serve answers a request made on the machine from.
func (w *world) serve(from *box, r *http.Request) (*http.Response, error) {
	host := r.URL.Host
	switch {
	case host == "api.cloudflare.test":
		recorder := httptest.NewRecorder()
		w.cf.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	case host == from.listen:
		return from.panel(r)
	case host == from.server:
		if !from.on("404-probe-server.service") {
			return nil, errors.New("connection refused")
		}
		from.mu.Lock()
		defer from.mu.Unlock()
		if r.URL.Path == panelproto.RevokePath && from.serverPanel && panelproto.Signed(r) {
			return answer(204, "", ""), nil
		}
		return answer(404, "", ""), nil
	}
	return w.public(from, host, r)
}

// public follows DNS, Worker routes and tunnels as configured at Cloudflare.
func (w *world) public(from *box, host string, r *http.Request) (*http.Response, error) {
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
		return answer(503, "", "unavailable"), nil
	}
	id, ok := strings.CutSuffix(target, ".cfargotunnel.com")
	if !ok {
		return answer(522, "", ""), nil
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
		return answer(530, "", ""), nil
	case service == "http_status:404":
		return answer(404, "", ""), nil
	case id == nearbytest.ExistingID:
		if host == nearbytest.AgentHost && w.agentDown != nil && w.agentDown() {
			return answer(502, "", ""), nil
		}
		return answer(200, "", "main server"), nil
	}
	for _, m := range w.machines {
		if m.on("404-probe-panel-tunnel.service") && m.read("/etc/404-probe-panel/tunnel.token") == nearbytest.TunnelToken(id)+"\n" {
			response, err := m.panel(r)
			if err != nil {
				return answer(502, "", ""), nil
			}
			return response, nil
		}
	}
	return answer(530, "", ""), nil
}

// panel is the machine's panel program, when its unit runs.
func (m *box) panel(r *http.Request) (*http.Response, error) {
	if !m.on("404-probe-panel.service") {
		return nil, errors.New("connection refused")
	}
	var config panelproto.Config
	if err := json.Unmarshal([]byte(m.read("/etc/404-probe-panel/panel.json")), &config); err != nil {
		return nil, errors.New("connection refused")
	}
	if r.Header.Get(panelproto.HeaderWorkerKey) != panelproto.WorkerKeyText(config.WorkerKey) {
		return answer(403, config.Node, ""), nil
	}
	switch r.URL.Path {
	case "/healthz":
		return answer(204, config.Node, ""), nil
	case panel.InfoPath:
		m.mu.Lock()
		info := panel.Info{Node: config.Node, Version: m.panelVersion, Time: time.Now(), Connected: true}
		m.mu.Unlock()
		if !m.w.noLocation {
			info.Location = &panel.Location{Latitude: m.lat, Longitude: m.lon, City: m.city}
		}
		data, _ := json.Marshal(info)
		return answer(200, config.Node, string(data)), nil
	case "/login":
		return answer(200, config.Node, "login"), nil
	}
	return answer(404, config.Node, ""), nil
}

// files is every file on a machine but the HA configuration it started with.
func (m *box) files() map[string]string {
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
func (m *box) clean() {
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
func (w *world) on(answers ...string) error {
	w.t.Helper()
	if answers == nil {
		answers = []string{"panel.example.com", "洛杉矶", "法兰克福", "y", "", ""}
	}
	w.fresh()
	w.primary.output.mu.Lock()
	w.primary.output.answers = answers
	w.primary.output.mu.Unlock()
	return w.primary.env.On(context.Background(), nearby.Options{})
}

func (w *world) off(local bool) error {
	w.t.Helper()
	w.fresh()
	w.primary.output.mu.Lock()
	w.primary.output.answers = []string{"y"}
	w.primary.output.mu.Unlock()
	return w.primary.env.Off(context.Background(), nearby.Options{Local: local})
}

// secretsKept fails when the token or a connector token shows up anywhere it
// must not.
func (w *world) secretsKept() {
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
