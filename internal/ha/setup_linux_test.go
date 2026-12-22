package ha

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"404-probe/internal/backup"
)

const testSecretKey = "s3cret-r2-key-0123456789abcdef0123456789abcdef"

var testTunnelToken = base64.StdEncoding.EncodeToString([]byte(`{"a":"acct","t":"tunnel-1","s":"c2VjcmV0"}`))

type killed struct{}

// prefixedR2 gives each configured prefix its own view of one bucket.
type prefixedR2 struct {
	world  *setupWorld
	prefix string
}

func (p prefixedR2) Head(ctx context.Context, key string) (http.Header, error) {
	return p.world.r2.Head(ctx, p.prefix+"/"+key)
}
func (p prefixedR2) Get(ctx context.Context, key string) (io.ReadCloser, http.Header, error) {
	return p.world.r2.Get(ctx, p.prefix+"/"+key)
}
func (p prefixedR2) Put(ctx context.Context, key string, h http.Header, r io.Reader, n int64, d string) error {
	p.world.tick()
	return p.world.r2.Put(ctx, p.prefix+"/"+key, h, r, n, d)
}
func (p prefixedR2) Delete(ctx context.Context, key, etag string) error {
	p.world.tick()
	return p.world.r2.Delete(ctx, p.prefix+"/"+key, etag)
}
func (p prefixedR2) List(ctx context.Context, prefix string) ([]backup.ListedObject, error) {
	objects, err := p.world.r2.List(ctx, p.prefix+"/"+prefix)
	for i := range objects {
		objects[i].Name = strings.TrimPrefix(objects[i].Name, p.prefix+"/")
	}
	return objects, err
}

// setupWorld is one bucket and the step counter that interrupts commands.
type setupWorld struct {
	t      *testing.T
	r2     *simulatedR2
	steps  int
	killAt int
	quiet  bool // the daemon's own writes do not count as command steps
	// idle: nothing has been written for an hour; ahead is how many segments
	// the primary reports beyond the standby's copy.
	idle  bool
	ahead uint64
}

func (w *setupWorld) tick() {
	if w.quiet {
		return
	}
	w.steps++
	if w.steps == w.killAt {
		panic(killed{})
	}
}

type setupUnit struct{ enabled, active bool }

type setupMachine struct {
	world   *setupWorld
	root    string
	units   map[string]*setupUnit
	answers map[string]string
	secret  string
	printed []string
	shown   []string
	helpers []string
	argv    []string
}

func newSetupWorld(t *testing.T) *setupWorld {
	ready, base, retire := initReadyLimit, initBaseLimit, initRetireLimit
	initReadyLimit, initBaseLimit, initRetireLimit = 5*time.Second, 5*time.Second, 5*time.Second
	t.Cleanup(func() { initReadyLimit, initBaseLimit, initRetireLimit = ready, base, retire })
	return &setupWorld{t: t, r2: &simulatedR2{items: map[string]simulatedRequest{}}}
}

func (w *setupWorld) machine() *setupMachine {
	m := &setupMachine{world: w, root: w.t.TempDir(), units: map[string]*setupUnit{}, answers: map[string]string{}}
	m.write("/etc/os-release", "ID=debian\n", 0644)
	must(w.t, os.MkdirAll(m.at("/run/systemd/system"), 0755))
	must(w.t, os.MkdirAll(m.at(RuntimeDirectory), 0755))
	return m
}

func (m *setupMachine) at(path string) string { return Paths{m.root}.at(path) }

func (m *setupMachine) write(path, data string, mode os.FileMode) {
	must(m.world.t, os.MkdirAll(filepath.Dir(m.at(path)), 0755))
	must(m.world.t, os.WriteFile(m.at(path), []byte(data), mode))
}

func (m *setupMachine) exists(path string) bool {
	_, err := os.Lstat(m.at(path))
	return err == nil
}

func (m *setupMachine) unit(name string) *setupUnit {
	if m.units[name] == nil {
		m.units[name] = &setupUnit{}
	}
	return m.units[name]
}

func (m *setupMachine) Exists(_ context.Context, name string) (bool, error) {
	return m.exists(systemdDir + "/" + name), nil
}
func (m *setupMachine) need(name string) error {
	if !m.exists(systemdDir + "/" + name) {
		return errors.New("no such unit " + name)
	}
	return nil
}
func (m *setupMachine) State(_ context.Context, name string) (ServiceState, error) {
	if err := m.need(name); err != nil {
		return ServiceState{}, err
	}
	if name == serverUnitName && m.unit(daemonUnitName).active && !m.unit(name).active && m.exists(haConfigFile) {
		m.daemon(context.Background()) // the daemon loop brings the Server back
	}
	active := m.unit(name).active
	return ServiceState{Active: active, Stopped: !active}, nil
}
func (m *setupMachine) Enabled(_ context.Context, name string) (bool, error) {
	return m.unit(name).enabled, m.need(name)
}
func (m *setupMachine) SetEnabled(_ context.Context, name string, on bool) error {
	m.world.tick()
	m.unit(name).enabled = on
	return m.need(name)
}
func (m *setupMachine) Reload(context.Context) error { m.world.tick(); return nil }
func (m *setupMachine) Definition(_ context.Context, name string) (string, error) {
	raw, err := os.ReadFile(m.at(systemdDir + "/" + name))
	if err != nil {
		return "", err
	}
	drop, _ := os.ReadFile(m.at(systemdDir + "/" + name + ".d/10-ha.conf"))
	return string(raw) + "\n" + string(drop), nil
}
func (m *setupMachine) Stop(_ context.Context, name string) error {
	m.world.tick()
	if err := m.need(name); err != nil {
		return err
	}
	m.unit(name).active = false
	return nil
}
func (m *setupMachine) Start(ctx context.Context, name string) error {
	m.world.tick()
	if err := m.need(name); err != nil {
		return err
	}
	m.unit(name).active = true
	if name == daemonUnitName {
		m.daemon(ctx)
	}
	return nil
}

func (m *setupMachine) store() *LeaseStore {
	config, err := LoadConfig(m.at(haConfigFile))
	must(m.world.t, err)
	store, err := m.open(config)
	must(m.world.t, err)
	return store
}

func (m *setupMachine) open(config Config) (*LeaseStore, error) {
	settings, err := configure(config)
	if err != nil {
		return nil, err
	}
	settings.objects = prefixedR2{m.world, config.R2.Prefix}
	return &LeaseStore{settings}, nil
}

func (m *setupMachine) configured() bool {
	_, err := os.Stat(m.at(haConfigFile))
	return err == nil
}

// daemon does what the HA daemon would do right after starting.
func (m *setupMachine) daemon(ctx context.Context) {
	t := m.world.t
	was := m.world.quiet
	m.world.quiet = true
	defer func() { m.world.quiet = was }()
	store := m.store()
	l, etag, err := store.Read(ctx)
	if err != nil {
		return // R2 is down; the real daemon would try again
	}
	switch {
	case l.Retired:
	case l.Holder == store.Node:
		records := ownerFor(m.at(serverDatabase), 0)
		record, _, err := records.load()
		must(t, err)
		if l.OwnerToken != "" && !record.owns(l) {
			return
		}
		token := record.next(l, etag, l.Term)
		must(t, records.save(record))
		l.OwnerToken, l.RenewedAt = token, time.Now().UTC()
		l.Counter++
		if store.writeLease(ctx, etag, l) != nil {
			return
		}
		m.unit(serverUnitName).active, m.unit(tunnelUnitName).active = true, true
		must(t, writeLocalJSON(m.at(RuntimeDirectory+"/primary.json"), PrimaryState{Sync: Status{Generation: "20260101T000000Z-abcd", PendingBytes: 430620}}))
	default:
		head, _, err := readHead(ctx, store.settings)
		must(t, err)
		must(t, os.MkdirAll(m.at(WorkDirectory+"/replica"), 0700))
		at := time.Now()
		if m.world.idle {
			at = at.Add(-time.Hour)
			must(t, putJSON(ctx, store.settings, "nodes/"+l.Holder, nil, nodeState{Role: "primary", Updated: time.Now(),
				Generation: head.Generation, Sequence: m.world.ahead}))
		}
		must(t, writeLocalJSON(m.at(WorkDirectory+"/replica/progress.json"), progress{Head: head, At: at}))
	}
}

func (m *setupMachine) Printf(format string, args ...any) {
	m.printed = append(m.printed, fmt.Sprintf(format, args...))
}
func (m *setupMachine) Ask(prompt string) (string, error) {
	m.world.tick()
	for part, answer := range m.answers {
		if strings.Contains(prompt, part) {
			return answer, nil
		}
	}
	return "", errors.New("unexpected question: " + prompt)
}
func (m *setupMachine) Secret(string) (string, error) { return m.secret, nil }
func (m *setupMachine) ShowSecret(text string) error {
	m.shown = append(m.shown, text)
	return nil
}

const serverExec = "/usr/local/bin/404-probe-server serve --listen 127.0.0.1:8080 --db /var/lib/404-probe/404-probe.db --web-public-origin ${PROBE_404_WEB_PUBLIC_ORIGIN}"

func (m *setupMachine) installServer() {
	m.write(serverUnitFile, "[Service]\nExecStart="+serverExec+"\n", 0644)
	m.write(serverEnvFile, "PROBE_404_WEB_PUBLIC_ORIGIN=https://panel.example\n", 0640)
	m.write(systemdDir+"/"+restoreUnitName, "[Path]\n", 0644)
}

func (m *setupMachine) helper(_ context.Context, args ...string) error {
	m.world.tick()
	m.helpers = append(m.helpers, args[0])
	m.argv = append(m.argv, strings.Join(args, " "))
	switch args[0] {
	case "internal-standby-server":
		m.installServer()
	case "internal-remove-standby-server":
		for _, path := range []string{serverUnitFile, serverEnvFile, systemdDir + "/" + restoreUnitName} {
			_ = os.Remove(m.at(path))
		}
	}
	return nil
}

func (m *setupMachine) setup() *Setup {
	return &Setup{
		Paths: Paths{m.root}, Units: m, Console: m, Version: "v1.9.0", Schema: 57,
		Helper: m.helper,
		Command: func(_ context.Context, name string, args ...string) (string, error) {
			m.argv = append(m.argv, name+" "+strings.Join(args, " "))
			if name == "sh" {
				return "/usr/bin/cloudflared\n", nil
			}
			return "--token-file value", nil
		},
		// The daemon keeps running even if the command that started it is killed.
		Probe: func(ctx context.Context, _ string) bool {
			if m.unit(daemonUnitName).active {
				m.daemon(ctx)
			}
			return m.configured() && m.unit(serverUnitName).active && m.unit(tunnelUnitName).active
		},
		Alone: func(context.Context, string) bool {
			return !m.configured() && m.unit(serverUnitName).active && m.unit(tunnelUnitName).active
		},
		FreeSpace: func(string, int64) error { return nil },
		OpenStore: m.open,
		Ask: func(ctx context.Context, _ string, request ControlRequest) (ControlResponse, error) {
			store := m.store()
			switch request.Action {
			case "register":
				outcome, err := store.Register(ctx)
				if err == nil && outcome != MemberDone {
					err = errors.New(outcome)
				}
				return ControlResponse{}, err
			case "forget":
				l, etag, err := store.Read(ctx)
				if err != nil || l.Standby != request.Node {
					return ControlResponse{}, ErrStandbyGone
				}
				l.Standby, l.AutoFailover = "", false
				l.Counter++
				return ControlResponse{}, store.writeLease(ctx, etag, l)
			}
			return ControlResponse{}, errors.New("unexpected control " + request.Action)
		},
	}
}

func (w *setupWorld) primary() *setupMachine {
	m := w.machine()
	m.installServer()
	m.write(tunnelUnitFile, "[Service]\nExecStart=/usr/bin/cloudflared --no-autoupdate tunnel run --token "+testTunnelToken+"\n", 0644)
	m.write(serverDatabase, "database", 0600)
	m.write(localAgentEnv, "x\n", 0600)
	m.write("/root/r2", "account_id=https://r2.invalid\nbucket=test-bucket\naccess_key=0123456789abcdef0123456789abcdef\nsecret_key="+testSecretKey+"\nprefix=ha-test\n", 0600)
	for _, name := range []string{serverUnitName, tunnelUnitName, restoreUnitName} {
		m.units[name] = &setupUnit{true, true}
	}
	m.answers["继续吗"] = "y"
	return m
}

func (m *setupMachine) init(ctx context.Context) error {
	return m.setup().Init(ctx, InitOptions{Name: "alpha", R2File: m.at("/root/r2")})
}

// run reports whether the command was interrupted.
func (w *setupWorld) run(killAt int, command func() error) (interrupted bool, err error) {
	defer func() {
		w.killAt = 0
		if p := recover(); p != nil {
			if _, ok := p.(killed); !ok {
				panic(p)
			}
			interrupted = true
		}
	}()
	w.steps, w.killAt = 0, killAt
	return false, command()
}

func (w *setupWorld) leases() []Lease {
	var out []Lease
	for key, item := range w.r2.items {
		if strings.HasSuffix(key, "/lease") {
			var l Lease
			must(w.t, json.Unmarshal(item.data, &l))
			out = append(out, l)
		}
	}
	return out
}

func (w *setupWorld) live() (live []Lease) {
	for _, l := range w.leases() {
		if !l.Retired {
			live = append(live, l)
		}
	}
	return live
}

func (m *setupMachine) single() string {
	switch {
	case *m.unit(serverUnitName) != setupUnit{true, true} || *m.unit(tunnelUnitName) != setupUnit{true, true}:
		return fmt.Sprintf("server %+v tunnel %+v", *m.unit(serverUnitName), *m.unit(tunnelUnitName))
	case !m.unit(restoreUnitName).enabled:
		return "restore watcher disabled"
	case m.exists(haConfigFile) || m.exists(systemdDir+"/"+daemonUnitName) || m.exists(systemdDir+"/"+serverUnitName+".d/10-ha.conf") || m.exists(serverDatabase+".ha-owner") || m.exists(serverDatabase+".ha-term"):
		return "HA files remain"
	case !m.exists(serverDatabase):
		return "database missing"
	}
	return ""
}

func (m *setupMachine) paired() string {
	switch {
	case !m.exists(haConfigFile) || !m.exists(systemdDir+"/"+daemonUnitName) || !m.exists(systemdDir+"/"+serverUnitName+".d/10-ha.conf") || !m.exists(systemdDir+"/"+tunnelUnitName+".d/10-ha.conf"):
		return "HA files missing"
	case m.unit(serverUnitName).enabled || m.unit(tunnelUnitName).enabled:
		return "server or tunnel still starts by itself"
	case *m.unit(daemonUnitName) != setupUnit{true, true}:
		return "daemon not running"
	}
	return ""
}

func noSecrets(t *testing.T, m *setupMachine, secrets ...string) {
	t.Helper()
	// Command lines show up in ps.
	text := strings.Join(m.printed, "\n") + "\n" + strings.Join(m.argv, "\n")
	must(t, filepath.WalkDir(m.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		relative := filepath.ToSlash(strings.TrimPrefix(path, m.root))
		if relative == haConfigFile || relative == haIdentityFile || relative == tunnelTokenFile || relative == "/root/r2" || relative == tunnelUnitFile {
			return nil
		}
		raw, err := os.ReadFile(path)
		text += "\n" + string(raw)
		return err
	}))
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("secret %.8s… appears in output or a state file", secret)
		}
	}
}

// seedReplica publishes what a joining standby downloads.
func (w *setupWorld) seedReplica(primary *setupMachine) {
	config, err := LoadConfig(primary.at(haConfigFile))
	must(w.t, err)
	now := time.Now().UTC()
	head := Head{Format: formatVersion, Generation: "20260101T000000Z-abcd", Term: 1, Base: true, BaseSize: 4096,
		BaseSHA: digest([]byte("b")), PageSize: 4096, Schema: 57, Created: now, Published: now}
	data, err := json.Marshal(head)
	must(w.t, err)
	w.r2.items[config.R2.Prefix+"/head"] = simulatedRequest{"head", http.Header{}, data}
	w.r2.items[config.R2.Prefix+"/"+baseKey(head.Generation)] = simulatedRequest{"base", http.Header{}, []byte("base")}
}

func pair(t *testing.T) (*setupWorld, *setupMachine, string) {
	t.Helper()
	w := newSetupWorld(t)
	primary := w.primary()
	must(t, primary.init(context.Background()))
	if len(primary.shown) != 1 {
		t.Fatalf("join code shown %d times", len(primary.shown))
	}
	w.seedReplica(primary)
	return w, primary, primary.shown[0]
}

func (w *setupWorld) standby(code string) *setupMachine {
	m := w.machine()
	m.secret = code
	return m
}

func (m *setupMachine) join(ctx context.Context) error {
	return m.setup().Join(ctx, JoinOptions{Name: "beta"})
}

func (m *setupMachine) node(t *testing.T) string {
	t.Helper()
	config, err := LoadConfig(m.at(haConfigFile))
	must(t, err)
	return config.Node
}

func (m *setupMachine) removed() string {
	switch {
	case m.exists(haConfigDir) || m.exists(serverUnitFile) || m.exists(tunnelUnitFile) || m.exists(tunnelTokenFile) || m.exists(systemdDir+"/"+daemonUnitName) || m.exists(systemdDir+"/"+tunnelUnitName+".d"):
		return "standby files remain"
	case m.unit(daemonUnitName).active || m.unit(tunnelUnitName).active || m.unit(serverUnitName).active:
		return "services still running"
	}
	return ""
}

func TestSetupInit(t *testing.T) {
	ctx := context.Background()
	w, primary, code := pair(t)
	if reason := primary.paired(); reason != "" {
		t.Fatal(reason)
	}
	leases := w.live()
	if len(leases) != 1 || leases[0].Holder != primary.node(t) || leases[0].Home != leases[0].Holder || leases[0].Standby != "" {
		t.Fatalf("lease %+v", leases)
	}
	definition, err := primary.Definition(ctx, serverUnitName)
	must(t, err)
	args := execStart(definition)
	if flagValue(args, "--ha-config") != haConfigFile || flagValue(args, "--listen") != "127.0.0.1:8080" {
		t.Fatalf("drop-in ExecStart %v", args)
	}
	decoded, err := decodeJoinCode(code)
	must(t, err)
	if decoded.TunnelID != "tunnel-1" || decoded.TunnelToken != testTunnelToken || decoded.Primary != primary.node(t) || !strings.HasPrefix(decoded.Prefix, "ha-test/") || len(code) > joinCodeLimit {
		t.Fatalf("join code %d bytes, %+v", len(code), decoded.Primary)
	}
	identity, err := primary.setup().readIdentity()
	must(t, err)
	noSecrets(t, primary, testSecretKey, identity, testTunnelToken, code)
	if err := primary.init(ctx); err == nil {
		t.Fatal("second init accepted")
	}
}

// Every interruption leaves a machine that the same command finishes, or one
// that is exactly the single machine it was.
func TestSetupInitInterrupted(t *testing.T) {
	ctx := context.Background()
	for k := 1; ; k++ {
		w := newSetupWorld(t)
		primary := w.primary()
		interrupted, err := w.run(k, func() error { return primary.init(ctx) })
		if !interrupted {
			must(t, err)
			t.Logf("init interrupted at %d steps", k-1)
			return
		}
		if primary.unit(daemonUnitName).active == false && primary.single() == "" && len(w.live()) != 0 && primary.exists(haConfigFile) {
			t.Fatalf("step %d: single machine with a live lease", k)
		}
		err = primary.init(ctx)
		if err != nil && primary.paired() != "" {
			// A rerun may give up only by restoring the machine completely.
			err = primary.init(ctx)
		}
		must(t, err)
		if reason := primary.paired(); reason != "" {
			t.Fatalf("step %d: %s", k, reason)
		}
		if live := w.live(); len(live) != 1 || live[0].Holder != primary.node(t) {
			t.Fatalf("step %d: live leases %+v", k, live)
		}
	}
}

// A failed switch restores the single machine and retires what it created.
func TestSetupInitFailure(t *testing.T) {
	ctx := context.Background()
	old := initReadyLimit
	initReadyLimit = 10 * time.Millisecond
	defer func() { initReadyLimit = old }()
	w := newSetupWorld(t)
	primary := w.primary()
	setup := primary.setup()
	setup.Probe = func(context.Context, string) bool { return false }
	if err := setup.Init(ctx, InitOptions{Name: "alpha", R2File: primary.at("/root/r2")}); err == nil {
		t.Fatal("init succeeded without the panel")
	}
	if reason := primary.single(); reason != "" {
		t.Fatal(reason)
	}
	if leases := w.leases(); len(leases) != 1 || !leases[0].Retired {
		t.Fatalf("lease %+v", leases)
	}
	// The next init cleans up what the retired cluster left.
	w.r2.items["ha-test/"+strings.TrimPrefix(firstPrefix(w), "ha-test/")+"/config/x"] = simulatedRequest{"x", http.Header{}, []byte("x")}
	leftover := firstPrefix(w) + "/config/x"
	must(t, primary.init(ctx))
	if _, ok := w.r2.items[leftover]; ok {
		t.Fatal("retired cluster objects were not removed")
	}
	if len(w.leases()) != 2 {
		t.Fatal("the retired lease must stay")
	}
}

func firstPrefix(w *setupWorld) string {
	var keys []string
	for key := range w.r2.items {
		if prefix, found := strings.CutSuffix(key, "/lease"); found {
			keys = append(keys, prefix)
		}
	}
	slices.Sort(keys)
	return keys[0]
}

func TestSetupInitDeclined(t *testing.T) {
	w := newSetupWorld(t)
	primary := w.primary()
	primary.answers["继续吗"] = "n"
	if err := primary.init(context.Background()); !errors.Is(err, errDeclined) {
		t.Fatal(err)
	}
	if reason := primary.single(); reason != "" || len(w.leases()) != 0 {
		t.Fatal(reason, w.leases())
	}
}

// A panel that no Agent reports to publishes no segments after its base.
func TestSetupJoinIdlePrimary(t *testing.T) {
	limit := joinSyncLimit
	joinSyncLimit = 3 * time.Second
	t.Cleanup(func() { joinSyncLimit = limit })
	w, _, code := pair(t)
	w.idle, w.ahead = true, 1
	behind := w.standby(code)
	if err := behind.join(context.Background()); err == nil {
		t.Fatal("joined with an old copy that is behind the primary")
	}
	w.ahead = 0
	beta := w.standby(code)
	must(t, beta.join(context.Background()))
	if reason := beta.paired(); reason != "" {
		t.Fatal(reason)
	}
}

func TestSetupJoin(t *testing.T) {
	ctx := context.Background()
	w, primary, code := pair(t)
	beta := w.standby(code)
	must(t, beta.join(ctx))
	if reason := beta.paired(); reason != "" {
		t.Fatal(reason)
	}
	if beta.unit(serverUnitName).active || beta.unit(tunnelUnitName).active {
		t.Fatal("standby serves")
	}
	if l := w.live()[0]; l.Standby != beta.node(t) || l.Holder != primary.node(t) {
		t.Fatalf("lease %+v", l)
	}
	identity, err := beta.setup().readIdentity()
	must(t, err)
	noSecrets(t, beta, testSecretKey, identity, testTunnelToken, code)

	// Refusals leave the machine and the lease alone.
	version := func(s *Setup) { s.Version = "v1.9.1" }
	for name, change := range map[string]func(*setupMachine, *Setup){
		"standby exists": func(*setupMachine, *Setup) {},
		"version":        func(_ *setupMachine, s *Setup) { version(s) },
		"damaged":        func(m *setupMachine, _ *Setup) { m.secret = code[:len(code)-1] },
		"truncated":      func(m *setupMachine, _ *Setup) { m.secret = code[:len(code)/2] },
		"format":         func(m *setupMachine, _ *Setup) { m.secret = "404HA9-" + code[7:] },
		"server present": func(m *setupMachine, _ *Setup) { m.write(serverDatabase, "db", 0600) },
	} {
		other := w.standby(code)
		setup := other.setup()
		change(other, setup)
		before := w.live()[0]
		err := setup.Join(ctx, JoinOptions{Name: "gamma"})
		if err == nil || other.exists(haConfigFile) || other.exists(systemdDir+"/"+daemonUnitName) || w.live()[0].Standby != before.Standby {
			t.Fatalf("%s: %v", name, err)
		}
		noSecrets(t, other, testSecretKey, identity, testTunnelToken, code)
		if strings.Contains(err.Error(), testSecretKey) || strings.Contains(err.Error(), testTunnelToken) || strings.Contains(err.Error(), code[10:40]) {
			t.Fatalf("%s: error reveals a secret", name)
		}
	}
	same := w.standby(code)
	if err := same.setup().Join(ctx, JoinOptions{Name: "alpha"}); err == nil {
		t.Fatal("primary's name accepted")
	}
}

func TestSetupJoinInterrupted(t *testing.T) {
	ctx := context.Background()
	for k := 1; ; k++ {
		w, primary, code := pair(t)
		beta := w.standby(code)
		interrupted, err := w.run(k, func() error { return beta.join(ctx) })
		if !interrupted {
			must(t, err)
			t.Logf("join interrupted at %d steps", k-1)
			return
		}
		must(t, beta.join(ctx))
		if reason := beta.paired(); reason != "" {
			t.Fatalf("step %d: %s", k, reason)
		}
		if beta.unit(serverUnitName).active || beta.unit(tunnelUnitName).active {
			t.Fatalf("step %d: standby serves", k)
		}
		if l := w.live()[0]; l.Standby != beta.node(t) || l.Holder != primary.node(t) {
			t.Fatalf("step %d: lease %+v", k, l)
		}
	}
}

func joined(t *testing.T) (*setupWorld, *setupMachine, *setupMachine) {
	t.Helper()
	w, primary, code := pair(t)
	beta := w.standby(code)
	must(t, beta.join(context.Background()))
	for _, m := range []*setupMachine{primary, beta} {
		m.answers["继续吗"] = "y"
	}
	return w, primary, beta
}

func TestSetupStandbyLeaveInterrupted(t *testing.T) {
	ctx := context.Background()
	for k := 1; ; k++ {
		w, primary, beta := joined(t)
		interrupted, err := w.run(k, func() error { return beta.setup().Leave(ctx) })
		if !interrupted {
			must(t, err)
		} else if err := beta.setup().Leave(ctx); err != nil && beta.removed() != "" {
			t.Fatalf("step %d: %v", k, err)
		}
		if reason := beta.removed(); reason != "" {
			t.Fatalf("step %d: %s", k, reason)
		}
		if l := w.live()[0]; l.Standby != "" || l.Holder != primary.node(t) {
			t.Fatalf("step %d: lease %+v", k, l)
		}
		if !interrupted {
			t.Logf("standby leave interrupted at %d steps", k-1)
			return
		}
	}
}

// After leaving, the panel no longer answers as a pair; that is not a failure.
func TestSetupPrimaryLeaveSeesSingleServer(t *testing.T) {
	_, primary, _ := joined(t)
	must(t, primary.setup().Leave(context.Background()))
	if output := strings.Join(primary.printed, "\n"); strings.Contains(output, "访问不到") {
		t.Fatal(output)
	}
}

func TestSetupPrimaryLeaveInterrupted(t *testing.T) {
	ctx := context.Background()
	for k := 1; ; k++ {
		w, primary, _ := joined(t)
		interrupted, err := w.run(k, func() error { return primary.setup().Leave(ctx) })
		if !interrupted {
			must(t, err)
		} else if len(w.live()) == 0 && primary.single() != "" || len(w.live()) != 0 {
			must(t, primary.setup().Leave(ctx))
		}
		if reason := primary.single(); reason != "" {
			t.Fatalf("step %d: %s", k, reason)
		}
		if len(w.live()) != 0 {
			t.Fatalf("step %d: lease still live", k)
		}
		if !interrupted {
			for key := range w.r2.items {
				if !strings.HasSuffix(key, "/lease") {
					t.Fatalf("object left behind: %s", key)
				}
			}
			t.Logf("primary leave interrupted at %d steps", k-1)
			return
		}
	}
}

// With R2 unreachable nothing is deleted and the machine goes back to work.
func TestSetupLeaveOffline(t *testing.T) {
	ctx := context.Background()
	old, retry := leaveLeaseLimit, leaseRetry
	leaveLeaseLimit, leaseRetry = 100*time.Millisecond, time.Millisecond
	defer func() { leaveLeaseLimit, leaseRetry = old, retry }()
	for _, side := range []string{"primary", "standby"} {
		for _, fault := range []string{"offline", "drop", "lose-reply"} {
			w, primary, beta := joined(t)
			m := map[string]*setupMachine{"primary": primary, "standby": beta}[side]
			setup := m.setup()
			// The first read still works; the trouble starts at the write.
			setup.Console = &faultAfterConfirm{m, w, fault}
			err := setup.Leave(ctx)
			w.r2.fault = ""
			// Only retiring can recognise its own write after a lost reply.
			if fault != "lose-reply" || side == "standby" {
				if err == nil {
					t.Fatalf("%s %s: left without a confirmed write", side, fault)
				}
				if reason := m.paired(); reason != "" {
					t.Fatalf("%s %s: %s", side, fault, reason)
				}
				if err := m.setup().Leave(ctx); err != nil {
					t.Fatalf("%s %s: retry: %v", side, fault, err)
				}
			} else {
				must(t, err)
			}
			if side == "primary" && (m.single() != "" || len(w.live()) != 0) || side == "standby" && (m.removed() != "" || w.live()[0].Standby != "") {
				t.Fatalf("%s %s: %s %s", side, fault, m.single(), m.removed())
			}
		}
	}
}

type faultAfterConfirm struct {
	*setupMachine
	world *setupWorld
	fault string
}

func (f *faultAfterConfirm) Ask(prompt string) (string, error) {
	answer, err := f.setupMachine.Ask(prompt)
	f.world.r2.fault = f.fault
	return answer, err
}

// A copy of a node only cleans itself up; the lease belongs to the original.
func TestSetupLeaveCopy(t *testing.T) {
	ctx := context.Background()
	w, primary, _ := joined(t)
	clone := w.machine()
	must(t, filepath.WalkDir(primary.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := clone.root + strings.TrimPrefix(path, primary.root)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, info.Mode().Perm())
	}))
	for name, unit := range primary.units {
		copied := *unit
		clone.units[name] = &copied
	}
	// The original has renewed since the copy was made.
	w.quiet = true
	primary.daemon(ctx)
	w.quiet = false
	before := w.live()[0]
	clone.units[serverUnitName].active = false
	clone.units[daemonUnitName].active = false
	old := leaveLeaseLimit
	leaveLeaseLimit = 10 * time.Millisecond
	defer func() { leaveLeaseLimit = old }()
	clone.answers["local"] = "local"
	must(t, clone.setup().Leave(ctx))
	after := w.live()
	if len(after) != 1 || after[0].Holder != before.Holder || after[0].Standby != before.Standby || after[0].OwnerToken != before.OwnerToken {
		t.Fatalf("copy wrote the lease: %+v", after)
	}
	if clone.unit(serverUnitName).enabled || clone.unit(serverUnitName).active || clone.unit(tunnelUnitName).enabled || clone.unit(tunnelUnitName).active {
		t.Fatal("copy left a service that can start")
	}
	if clone.exists(haConfigFile) || !clone.exists(serverDatabase) {
		t.Fatal("copy cleanup removed the database or kept the configuration")
	}
}

func TestSetupForgetStandby(t *testing.T) {
	ctx := context.Background()
	w, primary, beta := joined(t)
	primary.answers["节点名"] = "wrong"
	if err := primary.setup().ForgetStandby(ctx); !errors.Is(err, errDeclined) || w.live()[0].Standby == "" {
		t.Fatal(err)
	}
	primary.answers["节点名"] = "beta"
	must(t, primary.setup().ForgetStandby(ctx))
	if w.live()[0].Standby != "" {
		t.Fatal("standby still listed")
	}
	// The removed machine can leave and join again as a new node.
	old := beta.node(t)
	must(t, beta.setup().Leave(ctx))
	beta.secret = primary.shown[0]
	must(t, beta.join(ctx))
	if beta.node(t) == old || w.live()[0].Standby != beta.node(t) {
		t.Fatal("rejoin did not register a new node")
	}
}

func TestSetupJoinCode(t *testing.T) {
	_, primary, code := pair(t)
	decoded, err := decodeJoinCode("  " + code + "\n")
	must(t, err)
	_ = primary
	for i := 0; i < len(code); i += 7 {
		for _, broken := range []string{code[:i], code[:i] + "A" + code[i+1:]} {
			if broken == code {
				continue
			}
			got, err := decodeJoinCode(broken)
			if err == nil && got != decoded {
				t.Fatalf("altered code accepted at %d", i)
			}
			if err != nil && i > 20 && strings.Contains(err.Error(), code[i-10:i]) {
				t.Fatal("error echoes the code")
			}
		}
	}
}

// takeoverAfterConfirm moves the lease to the standby once the question that
// precedes a leave has been answered.
type takeoverAfterConfirm struct {
	*setupMachine
	t       *testing.T
	standby *setupMachine
}

func (c *takeoverAfterConfirm) Ask(prompt string) (string, error) {
	answer, err := c.setupMachine.Ask(prompt)
	store := c.standby.store()
	l, etag, readErr := store.Read(context.Background())
	must(c.t, readErr)
	must(c.t, store.transfer(context.Background(), l, etag, c.standby.node(c.t), nil, "takeover", time.Now()))
	return answer, err
}

// A takeover that lands while either machine is leaving stops the leave.
func TestSetupLeaveDuringTakeover(t *testing.T) {
	ctx := context.Background()
	for _, side := range []string{"primary", "standby"} {
		w, primary, beta := joined(t)
		m := map[string]*setupMachine{"primary": primary, "standby": beta}[side]
		setup := m.setup()
		setup.Console = &takeoverAfterConfirm{m, t, beta}
		if err := setup.Leave(ctx); err == nil {
			t.Fatalf("%s left although the lease had moved", side)
		}
		l := w.live()
		if len(l) != 1 || l[0].Retired || l[0].Holder != beta.node(t) || l[0].Term != 2 {
			t.Fatalf("%s: lease %+v", side, l)
		}
		if !m.exists(haConfigFile) || !m.unit(daemonUnitName).active {
			t.Fatalf("%s: the pair was taken apart", side)
		}
		if side == "primary" && m.unit(serverUnitName).enabled {
			t.Fatal("the former primary became a single machine")
		}
	}
}

// A handoff that is waiting when the primary leaves ends with the pair.
func TestSetupLeaveWithHandoffWaiting(t *testing.T) {
	ctx := context.Background()
	w, primary, beta := joined(t)
	request := handoff{To: beta.node(t), Term: 1, Nonce: "n", RequestedAt: time.Now().UTC()}
	must(t, beta.store().write(ctx, "handoff", "", request))
	must(t, primary.setup().Leave(ctx))
	if reason := primary.single(); reason != "" || len(w.live()) != 0 {
		t.Fatalf("primary: %s", reason)
	}
	var left handoff
	if _, err := beta.store().read(ctx, "handoff", &left); err == nil {
		t.Fatal("the handoff request outlived the pair")
	}
	must(t, beta.setup().Leave(ctx))
	if reason := beta.removed(); reason != "" {
		t.Fatalf("standby after primary: %s", reason)
	}
}
