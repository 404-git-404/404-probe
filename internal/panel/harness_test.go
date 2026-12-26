package panel_test

// A real Server behind a gate that can be cut, held or replaced, one or two
// panel programs in front of it, and a browser that keeps its cookies whichever
// of them it talks to, as behind the Worker.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	appserver "404-probe/internal/server"
	"404-probe/internal/storage"
)

const (
	panelOrigin = "http://localhost:18999"
	password    = "correct horse battery"
	newPassword = "staple battery horse!"
	agentA      = "0123456789abcdef0123456789abcdef"
	agentB      = "fedcba9876543210fedcba9876543210"
)

type intercept func(w http.ResponseWriter, r *http.Request, next http.Handler) bool

type cluster struct {
	t       *testing.T
	store   *storage.Store
	app     *appserver.App
	server  *httptest.Server
	config  panelproto.Config
	version panelproto.Hello // what the Server says it runs

	down      atomic.Bool // every request to the Server fails
	local     atomic.Bool // the ping says this machine is on duty
	intercept atomic.Pointer[intercept]

	mu   sync.Mutex
	seen map[string]int // "METHOD path" -> requests that reached the Server
}

func key() panelproto.Key {
	k := make(panelproto.Key, 32)
	_, _ = rand.Read(k)
	return k
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func newCluster(t *testing.T) *cluster {
	t.Helper()
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for id, name := range map[string]string{agentA: "alpha", agentB: "beta"} {
		hash := sha256.Sum256([]byte("token-" + id))
		if err := store.AddAgent(ctx, id, name, hash[:], time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := auth.HashPassword([]byte(password))
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{t: t, store: store, seen: map[string]int{}}
	c.server = httptest.NewUnstartedServer(nil)
	serverURL := "http://" + c.server.Listener.Addr().String()
	c.config = panelproto.Config{Node: "server", Label: "Test", Listen: "127.0.0.1:0", Server: serverURL, AgentOrigin: serverURL,
		PanelOrigin: panelOrigin, WorkerKey: key(), PeerKey: key(), SessionKey: key()}
	c.app, err = appserver.NewApp(store, time.Minute, quiet(),
		appserver.WithWebAuthentication(appserver.WebAuthenticationConfig{PasswordHash: hash, PublicOrigin: serverURL, AllowInsecureHTTP: true}),
		appserver.WithPanel(c.config), appserver.WithPanelTiming(100*time.Millisecond, 30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	handler := c.app.Handler()
	c.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.serve(w, r, handler) })
	c.server.Start()
	c.version = c.build()
	t.Cleanup(func() {
		c.app.Shutdown()
		c.server.CloseClientConnections()
		c.server.Close()
	})
	return c
}

func (c *cluster) serve(w http.ResponseWriter, r *http.Request, handler http.Handler) {
	if c.down.Load() {
		panic(http.ErrAbortHandler)
	}
	if r.URL.Path == "/api/v1/ha/ping" {
		if c.local.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		handler.ServeHTTP(w, r)
		return
	}
	c.mu.Lock()
	c.seen[r.Method+" "+r.URL.Path]++
	c.mu.Unlock()
	if f := c.intercept.Load(); f != nil && (*f)(w, r, handler) {
		return
	}
	if r.URL.Path == panelproto.BatchPath && panelproto.Signed(r) {
		c.batch(w, r, handler)
		return
	}
	handler.ServeHTTP(w, r)
}

// batch stands in for the Server's batch read, which arrives with the merge.
func (c *cluster) batch(w http.ResponseWriter, r *http.Request, handler http.Handler) {
	number := func(name string) time.Time {
		n, _ := strconv.ParseInt(r.Header.Get(name), 10, 64)
		if n == 0 {
			return time.Time{}
		}
		return time.UnixMilli(n)
	}
	identity := panelproto.Identity{Role: r.Header.Get(panelproto.HeaderRole), Session: r.Header.Get(panelproto.HeaderSession),
		CSRF: r.Header.Get(panelproto.HeaderCSRF), Created: number(panelproto.HeaderCreated), Credential: r.Header.Get(panelproto.HeaderCredential)}
	results := []map[string]any{}
	for _, path := range r.URL.Query()["p"] {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		panelproto.Sign(request, c.config.PeerKey, identity, nil, time.Now())
		record := httptest.NewRecorder()
		handler.ServeHTTP(record, request)
		results = append(results, map[string]any{"status": record.Code, "body": json.RawMessage(record.Body.Bytes())})
	}
	w.Header().Set(panelproto.HeaderServer, "1")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(results)
}

func (c *cluster) hook(f intercept) { c.intercept.Store(&f) }

// cut makes the Server unreachable, existing connections included.
func (c *cluster) cut() {
	c.down.Store(true)
	c.server.CloseClientConnections()
}

func (c *cluster) reached(method, path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[method+" "+path]
}

type node struct {
	program *panel.Program
	server  *httptest.Server
	stop    func()
	state   string
}

func (c *cluster) panel(name string, change ...func(*panel.Options)) *node {
	c.t.Helper()
	config := c.config
	config.Node, config.StateDir = name, c.t.TempDir()
	options := panel.Options{Config: config, Version: c.version.Version, Commit: c.version.Commit, Logger: quiet(),
		PingEvery: 200 * time.Millisecond, ChannelTimeout: time.Second, Tick: 50 * time.Millisecond}
	for _, f := range change {
		f(&options)
	}
	return c.start(options)
}

func (c *cluster) restartConfig(name, state string) panelproto.Config {
	config := c.config
	config.Node, config.StateDir = name, state
	return config
}

// build asks the Server which version it says it is.
func (c *cluster) build() panelproto.Hello {
	request, _ := http.NewRequest(http.MethodGet, c.server.URL+panelproto.StreamPath, nil)
	panelproto.Sign(request, c.config.PeerKey, panelproto.Identity{Role: panelproto.RoleChannel}, nil, time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := http.DefaultClient.Do(request.WithContext(ctx))
	var hello panelproto.Hello
	if err != nil {
		return hello
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			_ = json.Unmarshal([]byte(data), &hello)
			return hello
		}
	}
	return hello
}

func (c *cluster) start(options panel.Options) *node {
	c.t.Helper()
	program, err := panel.New(options)
	if err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		program.Run(ctx)
	}()
	n := &node{program: program, server: httptest.NewServer(program.Handler()), state: options.Config.StateDir}
	var once sync.Once
	n.stop = func() {
		once.Do(func() {
			program.Close()
			cancel()
			<-done
			n.server.CloseClientConnections()
			n.server.Close()
		})
	}
	c.t.Cleanup(n.stop)
	return n
}

type browser struct {
	t         *testing.T
	workerKey string
	origin    string

	mu      sync.Mutex
	cookies map[string]string
	csrf    string
}

func (c *cluster) browser() *browser {
	return &browser{t: c.t, workerKey: panelproto.WorkerKeyText(c.config.WorkerKey), origin: panelOrigin, cookies: map[string]string{}}
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

func (a answer) code() string {
	var value struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(a.body, &value)
	return value.Error.Code
}

func (b *browser) request(base, method, path, contentType string, body []byte) *http.Request {
	b.t.Helper()
	request, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	request.Header.Set(panelproto.HeaderWorkerKey, b.workerKey)
	if method != http.MethodGet && method != http.MethodHead {
		request.Header.Set("Origin", b.origin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set(panelproto.HeaderWorkerAt, strconv.FormatInt(time.Now().UnixMilli(), 10))
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	b.mu.Lock()
	for name, value := range b.cookies {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	if b.csrf != "" {
		request.Header.Set("X-CSRF-Token", b.csrf)
	}
	b.mu.Unlock()
	return request
}

var noRedirect = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (b *browser) send(request *http.Request) answer {
	b.t.Helper()
	response, err := noRedirect.Do(request)
	if err != nil {
		b.t.Error(err)
		return answer{header: http.Header{}}
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	b.mu.Lock()
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 {
			delete(b.cookies, cookie.Name)
		} else {
			b.cookies[cookie.Name] = cookie.Value
		}
	}
	b.mu.Unlock()
	return answer{response.StatusCode, response.Header, body}
}

func (b *browser) get(n *node, path string) answer {
	b.t.Helper()
	return b.send(b.request(n.server.URL, http.MethodGet, path, "", nil))
}

func (b *browser) change(n *node, method, path string, body any) answer {
	b.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.send(b.request(n.server.URL, method, path, "application/json", data))
}

func (b *browser) rename(n *node, agent, name string) answer {
	b.t.Helper()
	return b.change(n, http.MethodPut, "/api/v1/web/agents/"+agent+"/name", map[string]string{"name": name})
}

func (b *browser) form(n *node, path string, values url.Values) answer {
	b.t.Helper()
	return b.send(b.request(n.server.URL, http.MethodPost, path, "application/x-www-form-urlencoded", []byte(values.Encode())))
}

var loginToken = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// login opens the login page on one panel and submits it on another.
func (b *browser) login(page, submit *node, secret string) answer {
	b.t.Helper()
	form := b.get(page, "/login")
	found := loginToken.FindSubmatch(form.body)
	if form.status != http.StatusOK || found == nil {
		return form
	}
	result := b.form(submit, "/login", url.Values{"csrf_token": {string(found[1])}, "password": {secret}})
	if result.status == http.StatusSeeOther {
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(b.get(submit, "/api/v1/web/session").body, &session)
		b.mu.Lock()
		b.csrf = session.CSRF
		b.mu.Unlock()
	}
	return result
}

func (b *browser) mustLogin(n *node) {
	b.t.Helper()
	eventually(b.t, "login", func() bool { return b.login(n, n, password).status == http.StatusSeeOther })
}

func (b *browser) clone() *browser {
	b.mu.Lock()
	defer b.mu.Unlock()
	other := &browser{t: b.t, workerKey: b.workerKey, origin: b.origin, csrf: b.csrf, cookies: map[string]string{}}
	for name, value := range b.cookies {
		other.cookies[name] = value
	}
	return other
}

// names reads the overview and returns agent names by ID.
func (b *browser) names(n *node) (map[string]string, answer) {
	b.t.Helper()
	got := b.get(n, "/api/v1/web/dashboard")
	var dashboard struct {
		Items []struct {
			ID   string `json:"agent_id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	_ = json.Unmarshal(got.body, &dashboard)
	names := map[string]string{}
	for _, item := range dashboard.Items {
		names[item.ID] = item.Name
	}
	return names, got
}

func (b *browser) detailName(n *node, id string) string {
	b.t.Helper()
	var detail struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(b.get(n, "/api/v1/web/agents/"+id).body, &detail)
	return detail.Name
}

func (b *browser) panelState(n *node) (upstream string, writable bool, dataAt int64) {
	b.t.Helper()
	var state struct {
		Enabled  bool   `json:"enabled"`
		Upstream string `json:"upstream"`
		Writable bool   `json:"writable"`
		DataAt   int64  `json:"data_at"`
	}
	_ = json.Unmarshal(b.get(n, "/api/v1/web/panel").body, &state)
	return state.Upstream, state.Writable, state.DataAt
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// events follows a browser's event stream; the channel closes with the stream.
func (b *browser) events(n *node) (<-chan [2]string, func()) {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request := b.request(n.server.URL, http.MethodGet, "/api/v1/web/events", "", nil).WithContext(ctx)
	response, err := http.DefaultClient.Do(request)
	if err != nil || response.StatusCode != http.StatusOK {
		cancel()
		b.t.Fatalf("event stream: %v %v", err, response)
	}
	out := make(chan [2]string, 256)
	go func() {
		defer close(out)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		event := ""
		for scanner.Scan() {
			if name, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
				event = name
			} else if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				out <- [2]string{event, data}
			}
		}
	}()
	b.t.Cleanup(cancel)
	return out, cancel
}

func waitEvent(t *testing.T, events <-chan [2]string, name, contains string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event, open := <-events:
			if !open {
				t.Fatalf("stream closed before %s %s", name, contains)
			}
			if event[0] == name && strings.Contains(event[1], contains) {
				return
			}
		case <-timeout:
			t.Fatalf("no %s event with %s", name, contains)
		}
	}
}

func waitClosed(t *testing.T, events <-chan [2]string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, open := <-events:
			if !open {
				return
			}
		case <-timeout:
			t.Fatal("the event stream stayed open")
		}
	}
}
