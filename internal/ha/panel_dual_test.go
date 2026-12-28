//go:build linux

package ha_test

// The nearby panel on two HA machines: real Servers started by the fake systemd,
// one panel program next to each in a process of its own, and links between them
// that can be cut, slowed or made to deliver a change late.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	appserver "404-probe/internal/server"
	"404-probe/internal/storage"
)

const (
	envServerChild  = "PROBE_PANEL_SERVER_CHILD"
	envPanelProgram = "PROBE_PANEL_PROGRAM"

	panelOrigin = "http://localhost:18999"
	firstSecret = "correct horse battery"
	nextSecret  = "staple battery horse!"
	// Changes may be this old here, instead of 30 s, so that late ones happen.
	maxAge = 2 * time.Second
)

var agents = []string{"0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"}

type serverSetup struct {
	PeerKey      panelproto.Key `json:"peer_key"`
	PasswordHash string         `json:"password_hash"`
	Log          string         `json:"log"`
	// Set: the panel configuration is whatever lies below each machine's root.
	NearbyRoots map[string]string `json:"nearby_roots,omitempty"`
}

type programSetup struct {
	Config panelproto.Config `json:"config"`
	Debug  string            `json:"debug"`
}

// execution is one change a Server carried out.
type execution struct {
	Agent string `json:"agent"`
	Name  string `json:"name"`
	Sent  int64  `json:"sent"`
	Done  int64  `json:"done"`
	Node  string `json:"node"`
}

func init() {
	if path := os.Getenv(envPanelProgram); path != "" {
		runProgram(path)
	}
	if spec, ok := ha.PanelChildSpec(); ok && os.Getenv(envServerChild) != "" {
		ha.RunPanelServerChild(spec, buildServer)
	}
}

func readFile(path string, value any) {
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, value)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

var renamePath = regexp.MustCompile(`^/api/v1/web/agents/([0-9a-f]{32})/name$`)

// renameOrder holds one lock per device in each Server process.
var renameOrder sync.Map

func buildServer(child ha.PanelChild) (http.Handler, func(), error) {
	var setup serverSetup
	readFile(os.Getenv(envServerChild), &setup)
	options := []appserver.Option{
		appserver.WithHAAuthority(child.Authority), appserver.WithHAStatus(child.Primary.Status),
		appserver.WithWebAuthentication(appserver.WebAuthenticationConfig{PasswordHash: setup.PasswordHash, PublicOrigin: child.PublicOrigin, AllowInsecureHTTP: true}),
	}
	config := panelproto.Config{Node: child.Node, AgentOrigin: child.PublicOrigin, PanelOrigin: panelOrigin, PeerKey: setup.PeerKey}
	if setup.NearbyRoots == nil {
		options = append(options, appserver.WithPanel(config))
	} else if written, err := panelproto.Load(filepath.Join(setup.NearbyRoots[child.Node], "etc", "404-probe", "panel-server.json")); err == nil {
		// The addresses are those of the test network.
		written.AgentOrigin = child.PublicOrigin
		options = append(options, appserver.WithPanel(written))
	}
	if len(options) > 3 { // a panel was added, so its timing can be
		options = append(options, appserver.WithPanelTiming(100*time.Millisecond, maxAge))
	}
	app, err := appserver.NewApp(child.Store, time.Minute, slog.New(slog.DiscardHandler), options...)
	if err != nil {
		return nil, nil, err
	}
	handler := app.Handler()
	record := func(entry execution) {
		data, _ := json.Marshal(entry)
		file, err := os.OpenFile(setup.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = file.Write(append(data, '\n'))
			_ = file.Close()
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/report" || strings.HasPrefix(r.URL.Path, "/api/v1/agent/") {
			record(execution{Agent: "report", Name: r.URL.Path, Node: child.Node})
		}
		// A write a handover test marks as late has passed the request gate and
		// is still on its way until this Server is as far as the test says.
		if until := r.Header.Get(headerLate); until != "" {
			writer := &statusWriter{ResponseWriter: w}
			record(execution{Agent: passedGate, Name: r.URL.Path, Node: child.Node})
			defer func() { // also when the gate drops the answer
				record(execution{Agent: carriedOut, Name: r.URL.Path, Sent: int64(writer.status), Node: child.Node})
			}()
			r.Body = &lateBody{ReadCloser: r.Body, wait: func() { holdBack(child.Authority, until) }}
			handler.ServeHTTP(writer, r)
			return
		}
		found := renamePath.FindStringSubmatch(r.URL.Path)
		if r.Method != http.MethodPut || found == nil {
			handler.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var request struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(body, &request)
		if strings.HasPrefix(request.Name, latePrefix) {
			record(execution{Agent: passedGate, Name: r.URL.Path, Node: child.Node})
			holdBack(child.Authority, untilNotServing)
			status := &statusWriter{ResponseWriter: w}
			defer func() {
				record(execution{Agent: carriedOut, Name: r.URL.Path, Sent: int64(status.status), Node: child.Node})
			}()
			handler.ServeHTTP(status, r)
			return
		}
		sent, _ := strconv.ParseInt(r.Header.Get(panelproto.HeaderSentAt), 10, 64)
		writer := &statusWriter{ResponseWriter: w}
		// The log is what a later read is judged against, so it must be in the
		// order the Server saved: two changes of one device wait for each other
		// from saving until they are written down.
		order, _ := renameOrder.LoadOrStore(found[1], new(sync.Mutex))
		lock := order.(*sync.Mutex)
		lock.Lock()
		defer lock.Unlock()
		handler.ServeHTTP(writer, r)
		if writer.status == http.StatusOK {
			// Written before the answer leaves, which is when this returns.
			record(execution{Agent: found[1], Name: request.Name, Sent: sent, Done: time.Now().UnixMilli(), Node: child.Node})
		}
	}), app.Shutdown, nil
}

func runProgram(path string) {
	var setup programSetup
	readFile(path, &setup)
	build := buildinfo.Current()
	version := build.Version
	if value := os.Getenv(envPanelVersion); value != "" {
		version = value
	}
	var public http.RoundTripper
	if internet := os.Getenv(envPanelInternet); internet != "" {
		public = toInternet(internet, setup.Config.Node)
	}
	program, err := panel.New(panel.Options{Config: setup.Config, Version: version, Commit: build.Commit, Logger: slog.New(slog.DiscardHandler),
		Public: public, WhereRetry: 100 * time.Millisecond,
		PingEvery: 200 * time.Millisecond, ChannelTimeout: 700 * time.Millisecond, Tick: 100 * time.Millisecond, MaxMutationAge: maxAge,
		PageWindow: time.Second, DetailFresh: 2 * time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	debug := func(w http.ResponseWriter, _ *http.Request) {
		connected, losses := program.Connection()
		_ = json.NewEncoder(w).Encode(channelState{connected, losses})
	}
	go func() { _ = http.ListenAndServe(setup.Debug, http.HandlerFunc(debug)) }()
	go program.Run(context.Background())
	err = http.ListenAndServe(setup.Config.Listen, program.Handler())
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

type channelState struct {
	Connected bool   `json:"connected"`
	Losses    uint64 `json:"losses"`
}

// link forwards TCP connections and misbehaves on demand.
type link struct {
	listener net.Listener
	target   string

	mu    sync.Mutex
	down  bool
	delay time.Duration
	hold  time.Duration // applies once, to the next change that passes
	conns map[net.Conn]struct{}
	held  sync.WaitGroup
}

func newLink(t *testing.T, target string) *link {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &link{listener: listener, target: strings.TrimPrefix(target, "http://"), conns: map[net.Conn]struct{}{}}
	go l.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		l.cut()
		l.held.Wait()
	})
	return l
}

func (l *link) url() string { return "http://" + l.listener.Addr().String() }

func (l *link) track(conn net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		_ = conn.Close()
		return false
	}
	l.conns[conn] = struct{}{}
	return true
}

func (l *link) drop(conn net.Conn) {
	l.mu.Lock()
	delete(l.conns, conn)
	l.mu.Unlock()
	_ = conn.Close()
}

func (l *link) serve() {
	for {
		client, err := l.listener.Accept()
		if err != nil {
			return
		}
		go func() {
			if !l.track(client) {
				return
			}
			server, err := net.DialTimeout("tcp", l.target, time.Second)
			if err != nil {
				l.drop(client)
				return
			}
			if !l.track(server) {
				l.drop(client)
				return
			}
			var held atomic.Bool
			go l.pipe(client, server, &held, true)
			go l.pipe(server, client, &held, false)
		}()
	}
}

type chunk struct {
	data []byte
	due  time.Time
}

func (l *link) pipe(from, to net.Conn, held *atomic.Bool, toServer bool) {
	queue := make(chan chunk, 1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for c := range queue {
			time.Sleep(time.Until(c.due))
			if _, err := to.Write(c.data); err != nil {
				break
			}
		}
		for range queue {
		}
	}()
	buffer := make([]byte, 64<<10)
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			data := bytes.Clone(buffer[:n])
			l.mu.Lock()
			delay, hold := l.delay, time.Duration(0)
			if toServer && (bytes.HasPrefix(data, []byte("PUT ")) || bytes.HasPrefix(data, []byte("POST /api/v1/web/"))) {
				hold, l.hold = l.hold, 0
			}
			l.mu.Unlock()
			if hold > 0 {
				l.stall(from, to, held, data, hold)
				break
			}
			queue <- chunk{data, time.Now().Add(delay)}
		}
		if err != nil {
			break
		}
	}
	close(queue)
	<-done
	l.drop(from)
	if !held.Load() {
		l.drop(to)
	}
}

// stall gives the sender up at once and delivers its change later.
func (l *link) stall(client, server net.Conn, held *atomic.Bool, data []byte, hold time.Duration) {
	held.Store(true)
	_ = client.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	rest, _ := io.ReadAll(client)
	data = append(data, rest...)
	_ = client.Close()
	l.held.Add(1)
	go func() {
		defer l.held.Done()
		time.Sleep(hold)
		// Over a connection of its own: a cut meanwhile does not lose it.
		late, err := net.DialTimeout("tcp", l.target, time.Second)
		if err != nil {
			return
		}
		defer late.Close()
		_, _ = late.Write(data)
		_ = late.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = late.Read(make([]byte, 1024))
	}()
	_ = server.Close()
}

func (l *link) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = true
	for conn := range l.conns {
		_ = conn.Close()
	}
	clear(l.conns)
}

func (l *link) restore() {
	l.mu.Lock()
	l.down, l.delay, l.hold = false, 0, 0
	l.mu.Unlock()
}

func (l *link) set(delay, hold time.Duration) {
	l.mu.Lock()
	l.delay, l.hold = delay, hold
	l.mu.Unlock()
}

type program struct {
	node          string
	url, debug    string
	local, remote *link
	setup         string

	mu  sync.Mutex
	cmd *exec.Cmd
}

func freeAddress(t *testing.T) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func (p *program) start(t *testing.T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), envPanelProgram+"="+p.setup)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Error(err)
		return
	}
	p.cmd = cmd
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", strings.TrimPrefix(p.url, "http://"), 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Error("panel program did not start")
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (p *program) kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}
}

var direct = &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (p *program) state() channelState {
	var state channelState
	response, err := direct.Get(p.debug)
	if err != nil {
		return state
	}
	defer response.Body.Close()
	_ = json.NewDecoder(response.Body).Decode(&state)
	return state
}

type world struct {
	t        *testing.T
	pair     *ha.PanelPair
	config   panelproto.Config
	programs map[string]*program
	log      string

	mu     sync.Mutex
	secret string
}

func newWorld(t *testing.T) *world {
	dir := t.TempDir()
	random := func() panelproto.Key {
		key := make(panelproto.Key, 32)
		_, _ = rand.Read(key)
		return key
	}
	hash, err := auth.HashPassword([]byte(firstSecret))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, programs: map[string]*program{}, log: filepath.Join(dir, "executed"), secret: firstSecret}
	w.config = panelproto.Config{Label: "Test", PanelOrigin: panelOrigin, WorkerKey: random(), PeerKey: random(), SessionKey: random()}
	setup := filepath.Join(dir, "server.json")
	data, _ := json.Marshal(serverSetup{PeerKey: w.config.PeerKey, PasswordHash: hash, Log: w.log})
	if err := os.WriteFile(setup, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envServerChild, setup)
	w.pair = ha.NewPanelPair(t, 30, func(ctx context.Context, store *storage.Store) error {
		for i, id := range agents {
			token := sha256.Sum256([]byte("token-" + id))
			if err := store.AddAgent(ctx, id, fmt.Sprintf("agent%d", i), token[:], time.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	for _, node := range []string{"nodeA", "nodeB"} {
		p := &program{node: node, local: newLink(t, w.pair.Server(node)), remote: newLink(t, w.pair.Router)}
		config := w.config
		config.Node, config.Listen, config.Server, config.AgentOrigin = node, freeAddress(t), p.local.url(), p.remote.url()
		config.StateDir = filepath.Join(dir, "panel-"+node)
		debug := freeAddress(t)
		p.url, p.debug, p.setup = "http://"+config.Listen, "http://"+debug, filepath.Join(dir, "panel-"+node+".json")
		data, _ := json.Marshal(programSetup{Config: config, Debug: debug})
		if err := os.WriteFile(p.setup, data, 0600); err != nil {
			t.Fatal(err)
		}
		w.programs[node] = p
		p.start(t)
		t.Cleanup(p.kill)
	}
	w.calm()
	return w
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			w.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// calm lifts every fault and waits until both panels hear the Server on duty.
func (w *world) calm() {
	w.t.Helper()
	for _, p := range w.programs {
		p.local.restore()
		p.remote.restore()
	}
	w.pair.WaitSteady()
	// A panel moves its channel to the local Server a ping after that one takes
	// over: wait until neither has moved for longer than that.
	var since time.Time
	var seen [2]uint64
	w.eventually("steady channels", func() bool {
		a, b := w.programs["nodeA"].state(), w.programs["nodeB"].state()
		if !a.Connected || !b.Connected || since.IsZero() || seen != [2]uint64{a.Losses, b.Losses} {
			since, seen = time.Now(), [2]uint64{a.Losses, b.Losses}
			return false
		}
		return time.Since(since) > 600*time.Millisecond
	})
}

func (w *world) password() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.secret
}

// client is one browser's cookies.
type client struct {
	w       *world
	mu      sync.Mutex
	cookies map[string]string
	csrf    string
}

func (w *world) client() *client { return &client{w: w, cookies: map[string]string{}} }

func (c *client) clone() *client {
	c.mu.Lock()
	defer c.mu.Unlock()
	other := &client{w: c.w, cookies: map[string]string{}, csrf: c.csrf}
	for name, value := range c.cookies {
		other.cookies[name] = value
	}
	return other
}

type reply struct {
	status int
	body   []byte
}

func (c *client) do(p *program, method, path, contentType string, body []byte, sent time.Time) reply {
	request, err := http.NewRequest(method, p.url+path, bytes.NewReader(body))
	if err != nil {
		c.w.t.Error(err)
		return reply{}
	}
	request.Header.Set(panelproto.HeaderWorkerKey, panelproto.WorkerKeyText(c.w.config.WorkerKey))
	if method != http.MethodGet {
		request.Header.Set("Origin", panelOrigin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set(panelproto.HeaderWorkerAt, strconv.FormatInt(sent.UnixMilli(), 10))
		request.Header.Set("Content-Type", contentType)
	}
	c.mu.Lock()
	for name, value := range c.cookies {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	request.Header.Set("X-CSRF-Token", c.csrf)
	c.mu.Unlock()
	response, err := direct.Do(request)
	if err != nil {
		return reply{} // the program was killed
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return reply{}
	}
	c.mu.Lock()
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
		} else {
			c.cookies[cookie.Name] = cookie.Value
		}
	}
	c.mu.Unlock()
	return reply{response.StatusCode, data}
}

func (c *client) get(p *program, path string) reply {
	return c.do(p, http.MethodGet, path, "", nil, time.Time{})
}

var loginToken = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func (c *client) login(p *program, secret string) int {
	c.mu.Lock()
	clear(c.cookies)
	c.csrf = ""
	c.mu.Unlock()
	found := loginToken.FindSubmatch(c.get(p, "/login").body)
	if found == nil {
		return 0
	}
	form := url.Values{"csrf_token": {string(found[1])}, "password": {secret}}
	status := c.do(p, http.MethodPost, "/login", "application/x-www-form-urlencoded", []byte(form.Encode()), time.Now()).status
	if status == http.StatusSeeOther {
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(c.get(p, "/api/v1/web/session").body, &session)
		c.mu.Lock()
		c.csrf = session.CSRF
		c.mu.Unlock()
	}
	return status
}

func (c *client) logout(p *program) int {
	c.mu.Lock()
	form := url.Values{"csrf_token": {c.csrf}}
	c.mu.Unlock()
	return c.do(p, http.MethodPost, "/logout", "application/x-www-form-urlencoded", []byte(form.Encode()), time.Now()).status
}

func (c *client) rename(p *program, agent, name string, sent time.Time) reply {
	data, _ := json.Marshal(map[string]string{"name": name})
	return c.do(p, http.MethodPut, "/api/v1/web/agents/"+agent+"/name", "application/json", data, sent)
}

// name reads one agent's name from the overview or from its detail.
func (c *client) name(p *program, agent string, detail bool) (string, int) {
	if detail {
		got := c.get(p, "/api/v1/web/agents/"+agent)
		var value struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(got.body, &value)
		return value.Name, got.status
	}
	got := c.get(p, "/api/v1/web/dashboard")
	var value struct {
		Items []struct {
			ID   string `json:"agent_id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	_ = json.Unmarshal(got.body, &value)
	for _, item := range value.Items {
		if item.ID == agent {
			return item.Name, got.status
		}
	}
	return "", got.status
}

func (c *client) session(p *program) int { return c.get(p, "/api/v1/web/session").status }

func (c *client) changePassword(p *program, current, next string) int {
	data, _ := json.Marshal(map[string]string{"current_password": current, "new_password": next, "confirm_password": next})
	return c.do(p, http.MethodPost, "/api/v1/web/settings/password", "application/json", data, time.Now()).status
}

func (w *world) executions() []execution {
	data, err := os.ReadFile(w.log)
	if err != nil {
		return nil
	}
	var list []execution
	for _, line := range bytes.Split(data, []byte("\n")) {
		var entry execution
		if json.Unmarshal(line, &entry) == nil {
			list = append(list, entry)
		}
	}
	return list
}

func (w *world) other(p *program) *program {
	if p.node == "nodeA" {
		return w.programs["nodeB"]
	}
	return w.programs["nodeA"]
}

func TestPanelTwoMachines(t *testing.T) {
	w := newWorld(t)
	a, b := w.programs["nodeA"], w.programs["nodeB"]
	user := w.client()
	if status := user.login(a, firstSecret); status != http.StatusSeeOther {
		t.Fatalf("login: %d", status)
	}
	if status := user.session(b); status != http.StatusOK {
		t.Fatalf("the other machine does not accept the session: %d", status)
	}
	check := func(p *program, agent, want string) {
		t.Helper()
		for _, detail := range []bool{false, true} {
			if got, status := user.name(p, agent, detail); got != want {
				t.Fatalf("%s: name %q (%d), want %q", p.node, got, status, want)
			}
		}
	}
	eventual := func(p *program, agent, want string) {
		t.Helper()
		w.eventually(p.node+" to show "+want, func() bool {
			one, _ := user.name(p, agent, false)
			two, _ := user.name(p, agent, true)
			return one == want && two == want
		})
	}
	change := func(p *program, name string) {
		t.Helper()
		if got := user.rename(p, agents[0], name, time.Now()); got.status != http.StatusOK {
			t.Fatalf("rename through %s: %d %s", p.node, got.status, got.body)
		}
		check(p, agents[0], name)
		eventual(w.other(p), agents[0], name)
	}
	change(a, "from the machine on duty")
	change(b, "from the standby")

	// The duty moves over and back; sessions and saved values go with it.
	for i, name := range []string{"after the switch", "after switching back"} {
		_, before, _ := w.pair.Lease()
		if err := w.pair.Takeover(); err != nil {
			t.Fatal(err)
		}
		w.calm()
		if _, term, _ := w.pair.Lease(); term != before+1 {
			t.Fatalf("switch %d: term %d after %d", i, term, before)
		}
		eventual(a, agents[0], []string{"from the standby", "after the switch"}[i])
		if status := user.session(a); status != http.StatusOK {
			t.Fatalf("session after switch %d: %d", i, status)
		}
		change(a, name)
		change(b, name+" again")
		if _, term, _ := w.pair.Lease(); term != before+1 {
			t.Fatal("the panel programs moved the duty")
		}
		if i == 0 {
			change(a, "from the standby")
			change(a, "after the switch")
		}
	}

	// Without its Server a panel shows the last data and changes nothing.
	b.local.cut()
	b.remote.cut()
	w.eventually("b to notice", func() bool { return !b.state().Connected })
	change0, _ := user.name(b, agents[0], false)
	if change0 == "" {
		t.Fatal("no kept data while lost")
	}
	if got := user.rename(b, agents[0], "while lost", time.Now()); got.status != http.StatusServiceUnavailable || !strings.Contains(string(got.body), "panel_upstream_lost") {
		t.Fatalf("change while lost: %d %s", got.status, got.body)
	}
	stolen := user.clone()
	if status := user.logout(b); status != http.StatusSeeOther {
		t.Fatalf("logout while lost: %d", status)
	}
	if status := stolen.session(b); status != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", status)
	}
	b.kill()
	b.start(t)
	if status := stolen.session(b); status != http.StatusUnauthorized {
		t.Fatalf("after logout and a restart: %d", status)
	}
	w.calm()
	w.eventually("the other machine to hear of the logout", func() bool { return stolen.session(a) == http.StatusUnauthorized })

	// A new password ends the old sessions everywhere, also after a switch.
	if status := user.login(a, firstSecret); status != http.StatusSeeOther {
		t.Fatalf("login: %d", status)
	}
	old := user.clone()
	if status := user.changePassword(a, firstSecret, nextSecret); status != http.StatusNoContent {
		t.Fatalf("change password: %d", status)
	}
	if status := old.session(a); status != http.StatusUnauthorized {
		t.Fatalf("old session: %d", status)
	}
	w.eventually("the other machine to drop the old session", func() bool { return old.session(b) == http.StatusUnauthorized })
	if err := w.pair.Takeover(); err != nil {
		t.Fatal(err)
	}
	w.calm()
	for _, p := range []*program{a, b} {
		if status := old.session(p); status != http.StatusUnauthorized {
			t.Fatalf("old session after a switch: %d", status)
		}
		if status := w.client().login(p, firstSecret); status != http.StatusUnauthorized {
			t.Fatalf("old password: %d", status)
		}
		w.eventually("the new password", func() bool { return user.login(p, nextSecret) == http.StatusSeeOther })
	}
	for _, entry := range w.executions() {
		if entry.Agent == "report" {
			t.Fatalf("a report path reached the Server: %+v", entry)
		}
	}
}

func envInt(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return fallback
}

// TestPanelChaos throws faults at both panels while writers and readers work.
// PANEL_CHAOS_ROUNDS and PANEL_CHAOS_SEED size and repeat a run.
func TestPanelChaos(t *testing.T) {
	rounds, seed := envInt("PANEL_CHAOS_ROUNDS", 12), envInt("PANEL_CHAOS_SEED", 20261225)
	w := newWorld(t)
	list := []*program{w.programs["nodeA"], w.programs["nodeB"]}
	rng := mrand.New(mrand.NewPCG(uint64(seed), 1))

	user := w.client()
	var userMu sync.RWMutex // held for writing while the password changes
	if user.login(list[0], w.password()) != http.StatusSeeOther {
		t.Fatal("login")
	}
	relogin := func(p *program) {
		userMu.Lock()
		defer userMu.Unlock()
		if user.session(p) == http.StatusUnauthorized {
			user.login(p, w.password())
		}
	}

	var stats struct {
		confirmed, unknown, refused, expired, checked, staleAllowed atomic.Int64
		kills, cuts, delays, holds, switches, serverKills           int
		logouts, passwords                                          int
	}
	// position in the log of each executed value
	position := func() map[string]int {
		at := map[string]int{}
		for i, entry := range w.executions() {
			at[entry.Name] = i + 1
		}
		return at
	}
	var confirmedMu sync.Mutex
	confirmed := map[string]string{} // panel+agent -> last value confirmed through it
	var unsettled sync.Map           // values whose outcome the writer does not know

	// check reads from p and holds the answer against the last change confirmed
	// through p. A panel that lost its channel may give what it had.
	check := func(p *program, agent string, detail bool, who string) {
		confirmedMu.Lock()
		want := confirmed[p.node+agent]
		confirmedMu.Unlock()
		if want == "" {
			return
		}
		before := p.state()
		got, status := user.name(p, agent, detail)
		after := p.state()
		if status != http.StatusOK {
			return
		}
		if !before.Connected || !after.Connected || before.Losses != after.Losses {
			stats.staleAllowed.Add(1)
			return
		}
		stats.checked.Add(1)
		if got == want {
			return
		}
		// Asked before the log is read: a writer that has its answer by now has
		// its change in the log. The other way round, an answer arriving between
		// the two looks made a newer value pass for one that was never saved.
		_, pending := unsettled.Load(got)
		at := position()
		if at[got] > at[want] {
			return
		}
		if pending && at[got] == 0 {
			return
		}
		t.Errorf("seed %d: %s read %q (executed %d) from %s after %q (executed %d) was confirmed there; detail=%v",
			seed, who, got, at[got], p.node, want, at[want], detail)
	}

	stop := make(chan struct{})
	var work sync.WaitGroup
	for index, agent := range agents {
		work.Go(func() {
			r := mrand.New(mrand.NewPCG(uint64(seed), uint64(10+index)))
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				case <-time.After(time.Duration(r.IntN(120)) * time.Millisecond):
				}
				p := list[r.IntN(2)]
				name := fmt.Sprintf("a%d-%06d", index, n)
				sent := time.Now()
				if r.IntN(12) == 0 { // held by the Worker on the way
					sent = sent.Add(-maxAge - 500*time.Millisecond)
				}
				if r.IntN(3) == 0 {
					user.get(p, "/") // opens the window in which kept results are given
				}
				unsettled.Store(name, true)
				userMu.RLock()
				got := user.rename(p, agent, name, sent)
				userMu.RUnlock()
				switch got.status {
				case http.StatusOK:
					stats.confirmed.Add(1)
					unsettled.Delete(name)
					if time.Since(sent) > maxAge+5*time.Second {
						t.Errorf("seed %d: %q confirmed %v after it was sent", seed, name, time.Since(sent))
					}
					confirmedMu.Lock()
					confirmed[p.node+agent] = name
					confirmedMu.Unlock()
					check(p, agent, r.IntN(2) == 0, "the writer")
				case http.StatusConflict:
					stats.expired.Add(1)
				case http.StatusUnauthorized:
					relogin(p)
				case http.StatusServiceUnavailable:
					stats.refused.Add(1)
				default:
					stats.unknown.Add(1)
				}
			}
		})
	}
	for reader := range 3 {
		work.Go(func() {
			r := mrand.New(mrand.NewPCG(uint64(seed), uint64(20+reader)))
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Duration(r.IntN(80)) * time.Millisecond):
				}
				p := list[r.IntN(2)]
				if r.IntN(8) == 0 {
					user.get(p, "/")
				}
				if r.IntN(40) == 0 {
					if got := user.do(p, http.MethodPost, "/api/v1/report", "application/json", []byte("{}"), time.Now()); got.status != 0 && got.status != http.StatusNotFound {
						t.Errorf("seed %d: report through a panel: %d", seed, got.status)
					}
				}
				check(p, agents[r.IntN(2)], r.IntN(2) == 0, "a reader")
			}
		})
	}

	// gone holds sessions that must never work again.
	var gone []*client
	_, firstTerm, err := w.pair.Lease()
	if err != nil {
		t.Fatal(err)
	}
	for round := range rounds {
		p := list[rng.IntN(2)]
		pause := time.Duration(100+rng.IntN(500)) * time.Millisecond
		switch kind := rng.IntN(100); {
		case kind < 22: // the channel and requests of one panel break
			stats.cuts++
			p.local.cut()
			p.remote.cut()
			if rng.IntN(2) == 0 { // and someone logs out there meanwhile
				c := w.client()
				userMu.RLock()
				status := c.login(p, w.password())
				userMu.RUnlock()
				if status == http.StatusSeeOther {
					stolen := c.clone()
					if c.logout(p) == http.StatusSeeOther {
						stats.logouts++
						gone = append(gone, stolen)
					}
				}
			}
			time.Sleep(pause + time.Duration(rng.IntN(600))*time.Millisecond)
		case kind < 40:
			stats.delays++
			delay := time.Duration(20+rng.IntN(300)) * time.Millisecond
			p.local.set(delay, 0)
			p.remote.set(delay, 0)
			time.Sleep(pause * 2)
		case kind < 60: // a change is stuck and arrives later, sometimes too late
			stats.holds++
			hold := time.Duration(200+rng.IntN(3000)) * time.Millisecond
			p.local.set(0, hold)
			p.remote.set(0, hold)
			time.Sleep(pause * 2)
		case kind < 74:
			stats.kills++
			p.kill()
			time.Sleep(pause / 2)
			p.start(t)
			time.Sleep(pause)
		case kind < 80:
			holder, _, _ := w.pair.Lease()
			if w.pair.KillServer(holder) {
				stats.serverKills++
			}
			time.Sleep(pause)
		case kind < 86:
			w.calm()
			if err := w.pair.Takeover(); err != nil {
				t.Fatalf("seed %d round %d: %v", seed, round, err)
			}
			stats.switches++
		case kind < 90:
			w.calm()
			userMu.Lock()
			current, next := w.password(), nextSecret
			if current == nextSecret {
				next = firstSecret
			}
			c := w.client()
			if c.login(p, current) == http.StatusSeeOther {
				old := c.clone()
				if status := c.changePassword(p, current, next); status != http.StatusNoContent {
					t.Errorf("seed %d round %d: password change: %d", seed, round, status)
				} else {
					w.mu.Lock()
					w.secret = next
					w.mu.Unlock()
					stats.passwords++
					if status := old.session(p); status == http.StatusOK {
						t.Errorf("seed %d round %d: old session works where the password changed", seed, round)
					}
					gone = append(gone, old)
					w.eventually("the new password", func() bool { return user.login(p, next) == http.StatusSeeOther })
					w.eventually("the other panel", func() bool { return w.client().login(w.other(p), next) == http.StatusSeeOther })
				}
			}
			userMu.Unlock()
		default:
			time.Sleep(pause)
		}
		for _, q := range list {
			q.local.restore()
			q.remote.restore()
		}
		if round%10 == 9 || round == rounds-1 {
			w.calm()
			for _, stolen := range gone {
				for _, q := range list {
					w.eventually("an ended session to be refused on "+q.node, func() bool { return stolen.session(q) == http.StatusUnauthorized })
				}
			}
			if len(gone) > 6 {
				gone = gone[len(gone)-6:]
			}
		}
		if t.Failed() {
			break
		}
	}
	close(stop)
	work.Wait()
	w.calm()
	time.Sleep(maxAge + time.Second) // anything still on its way has arrived

	seen := map[string]bool{}
	late := int64(0)
	for _, entry := range w.executions() {
		if entry.Agent == "report" {
			t.Errorf("seed %d: a report path reached a Server: %+v", seed, entry)
			continue
		}
		if seen[entry.Name] {
			t.Errorf("seed %d: %q was carried out twice", seed, entry.Name)
		}
		seen[entry.Name] = true
		late = max(late, entry.Done-entry.Sent)
	}
	if late > (maxAge + 500*time.Millisecond).Milliseconds() {
		t.Errorf("seed %d: a change ran %d ms after it was sent", seed, late)
	}
	// Both panels settle on the same, newest values.
	for _, agent := range agents {
		var last string
		for _, entry := range w.executions() {
			if entry.Agent == agent {
				last = entry.Name
			}
		}
		// A Server killed between saving and logging leaves a value the log
		// does not have; it is newer than the last logged one.
		var settled string
		for _, p := range list {
			w.eventually(p.node+" to settle", func() bool {
				one, _ := user.name(p, agent, false)
				two, _ := user.name(p, agent, true)
				if one == "" && user.session(p) == http.StatusUnauthorized {
					user.login(p, w.password())
				}
				if one == "" || one != two || settled != "" && one != settled {
					return false
				}
				if _, pending := unsettled.Load(one); one != last && !(pending && position()[one] == 0) {
					return false
				}
				settled = one
				return true
			})
		}
	}
	_, term, err := w.pair.Lease()
	if err != nil || term != firstTerm+uint64(stats.switches) {
		t.Errorf("seed %d: term %d after %d with %d switches (%v)", seed, term, firstTerm, stats.switches, err)
	}
	t.Logf("panel chaos: seed=%d rounds=%d cuts=%d delays=%d holds=%d panel_kills=%d server_kills=%d switches=%d logouts=%d passwords=%d; changes confirmed=%d unknown=%d refused=%d expired=%d executed=%d max_age_ms=%d; reads checked=%d while_lost=%d",
		seed, rounds, stats.cuts, stats.delays, stats.holds, stats.kills, stats.serverKills, stats.switches, stats.logouts, stats.passwords,
		stats.confirmed.Load(), stats.unknown.Load(), stats.refused.Load(), stats.expired.Load(), len(seen), late, stats.checked.Load(), stats.staleAllowed.Load())
}
