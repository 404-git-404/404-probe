//go:build linux

package ha

// The two-machine environment of the dual-daemon tests, for the panel tests in
// package ha_test: a real Server and the panel programs cannot be built here,
// as the Server package imports this one. Nothing here changes HA behaviour.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

// PanelPair is two HA machines with fake systemd, one fake R2 and the public
// address that leads to whichever machine has the tunnel.
type PanelPair struct {
	t       *testing.T
	Router  string
	KeyFile string // the HA identity, as both machines hold it
	Public  string // its age recipient

	leases   *LeaseStore
	r2       *chaosR2
	nearby   atomic.Bool // true: the nearby commands cannot reach R2
	tracker  *overlapTracker
	machines map[string]*chaosMachine
	restore  func()

	mu     sync.Mutex
	routed map[*context.CancelFunc]string // request through the router -> machine
}

// NewPanelPair starts nodeA on duty and nodeB as its standby. seed fills the
// database before the first Server opens it.
func NewPanelPair(t *testing.T, scale int, seed func(context.Context, *storage.Store) error) *PanelPair {
	t.Helper()
	ctx := context.Background()
	p := &PanelPair{t: t, restore: applyChaosScale(scale), tracker: newOverlapTracker(), machines: map[string]*chaosMachine{},
		routed: map[*context.CancelFunc]string{}}
	t.Cleanup(p.restore) // registered first, so it runs after everything has stopped
	base, err := os.MkdirTemp("", "gm-panel-*")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	r2 := newChaosR2()
	p.r2 = r2
	endpoint := func(node string) string {
		server := httptest.NewServer(r2.handlerFor(node))
		t.Cleanup(server.Close)
		return server.URL
	}
	p.KeyFile = filepath.Join(base, "ha.key")
	p.Public, err = Keygen(p.KeyFile)
	must(t, err)

	router := httptest.NewServer(http.HandlerFunc(p.route))
	p.Router = router.URL
	t.Cleanup(func() {
		router.CloseClientConnections()
		router.Close()
	})
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go p.followTunnel(stop)

	config := func(node, endpoint string) Config {
		return Config{Node: node, R2: backup.R2Config{
			Destination: backup.Destination{Endpoint: endpoint, Bucket: "test-bucket", Prefix: "ha"},
			Credentials: backup.Credentials{AccessKey: "ak", SecretKey: "sk"}},
			Recipients: []string{p.Public}, IdentityFile: p.KeyFile, PublicOrigin: p.Router}
	}
	for _, node := range []string{"nodeA", "nodeB"} {
		m := newChaosMachine(t, node, base, config(node, endpoint(node)), scale, p.tracker)
		m.faultKey = node
		// This Server shuts down with cmd/server's own limits, which are not
		// scaled, so systemd's are not either (packaging/systemd/ha/server.conf).
		// Scaled ones killed a busy Server that was still finishing a request.
		m.systemd.watchdogSec, m.systemd.stopTimeout = 15*time.Second, 20*time.Second
		p.machines[node] = m
	}
	t.Cleanup(func() {
		for _, m := range p.machines {
			m.powerOff()
		}
	})
	mA, mB := p.machines["nodeA"], p.machines["nodeB"]
	store, err := storage.OpenHA(ctx, mA.dbPath)
	must(t, err)
	must(t, ensureChaosTable(ctx, store))
	must(t, seed(ctx, store))
	must(t, store.Close())
	must(t, WriteDatabaseTerm(mA.dbPath, 1))
	p.leases, err = OpenLeaseStore(config("nodeA", endpoint("lease")))
	must(t, err)
	must(t, p.leases.Create(ctx, fixtureVersion, storage.SupportedSchemaVersion(), true, time.Now()))
	must(t, mA.startDaemon())
	must(t, mB.startDaemon())
	p.wait("the first Server", func() bool { active := p.tracker.activeNodes(); return len(active) == 1 && active[0] == "nodeA" })
	p.wait("registration of the standby", func() bool {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err := Control(rctx, mB.runtime, ControlRequest{Action: "register"})
		return err == nil
	})
	p.WaitSteady()
	return p
}

func (p *PanelPair) wait(what string, ok func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			l, _, _ := p.leases.Read(context.Background())
			p.t.Fatalf("timed out waiting for %s: lease %+v, active %v", what, l, p.tracker.activeNodes())
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func (p *PanelPair) route(w http.ResponseWriter, r *http.Request) {
	active := p.tracker.activeNodes()
	if len(active) != 1 {
		w.WriteHeader(statusNoConnector)
		return
	}
	node := active[0]
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	p.mu.Lock()
	p.routed[&cancel] = node
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.routed, &cancel)
		p.mu.Unlock()
	}()
	listen := p.machines[node].listen
	proxy := &httputil.ReverseProxy{FlushInterval: -1, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", listen, pr.In.Host
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

// followTunnel drops what goes through a machine whose tunnel has stopped, as
// a stopped cloudflared does.
func (p *PanelPair) followTunnel(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(20 * time.Millisecond):
		}
		active := p.tracker.activeNodes()
		p.mu.Lock()
		for cancel, node := range p.routed {
			if len(active) != 1 || active[0] != node {
				(*cancel)()
			}
		}
		p.mu.Unlock()
	}
}

// FixtureVersion is the version both daemons report.
const FixtureVersion = fixtureVersion

// Install writes a machine's HA configuration below root, for the nearby
// commands: the same R2 and identity as the daemons, and origin as the public
// address. SetOffline cuts only this view of R2.
func (p *PanelPair) Install(root, node, origin string) {
	p.t.Helper()
	handler := p.r2.handlerFor("nearby-" + node)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.nearby.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	p.t.Cleanup(server.Close)
	paths := Paths{Root: root}
	must(p.t, os.MkdirAll(paths.at(haConfigDir), 0750))
	identity, err := os.ReadFile(p.KeyFile)
	must(p.t, err)
	must(p.t, os.WriteFile(paths.at(haIdentityFile), identity, 0600))
	must(p.t, writeLocalJSON(paths.at(haConfigFile), Config{Node: node, R2: backup.R2Config{
		Destination: backup.Destination{Endpoint: server.URL, Bucket: "test-bucket", Prefix: "ha"},
		Credentials: backup.Credentials{AccessKey: "ak", SecretKey: "sk"}},
		Recipients: []string{p.Public}, IdentityFile: paths.at(haIdentityFile), PublicOrigin: origin}))
}

// SetOffline cuts the nearby commands off R2.
func (p *PanelPair) SetOffline(offline bool) { p.nearby.Store(offline) }

// SetLease, Report, Objects and Stored belong to the simulated pair; here the
// daemons write all of it.
func (p *PanelPair) SetLease(string, string) {}

func (p *PanelPair) Report(string, string, time.Duration, time.Duration) {}

func (p *PanelPair) Objects() []string { return nil }

func (p *PanelPair) Stored() []byte { return nil }

// Server is the loopback address of a machine's Server.
func (p *PanelPair) Server(node string) string { return "http://" + p.machines[node].listen }

// Lease reads who is on duty.
func (p *PanelPair) Lease() (holder string, term uint64, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	l, _, err := p.leases.Read(ctx)
	return l.Holder, l.Term, err
}

// WaitSteady waits for one serving machine and a standby that has caught up.
func (p *PanelPair) WaitSteady() {
	p.t.Helper()
	p.wait("a steady pair", func() bool {
		l, _, err := p.leases.Read(context.Background())
		if err != nil {
			return false
		}
		active := p.tracker.activeNodes()
		standby := p.machines[l.Standby]
		if standby == nil || len(active) != 1 || active[0] != l.Holder {
			return false
		}
		var replica progress
		return readLocalJSON(filepath.Join(standby.work, "replica", "progress.json"), &replica) == nil &&
			replica.Head.Term == l.Term && !replica.Rebuild && replica.Head.Generation != ""
	})
}

// Takeover does a planned switch to the standby and waits until it has settled.
func (p *PanelPair) Takeover() error {
	l, _, err := p.leases.Read(context.Background())
	if err != nil {
		return err
	}
	standby := p.machines[l.Standby]
	if standby == nil {
		return errors.New("no standby")
	}
	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err = Control(ctx, standby.runtime, ControlRequest{Action: "takeover"})
		cancel()
		p.WaitSteady()
		if holder, _, _ := p.Lease(); holder == l.Standby {
			return nil
		}
	}
	return errors.Join(errors.New("planned takeover did not happen"), err)
}

// KillServer ends a machine's Server process; its daemon starts it again.
func (p *PanelPair) KillServer(node string) bool { return p.machines[node].systemd.killServerSIGKILL() }

// PanelChild is what the fake systemd's Server process has in hand.
type PanelChild struct {
	Node         string
	PublicOrigin string
	Store        *storage.Store
	Authority    *Authority
	Primary      *Primary
}

// PanelChildSpec is set in the process the fake systemd starts as the Server.
func PanelChildSpec() (string, bool) {
	path := os.Getenv(chaosChildEnv)
	return path, path != ""
}

// RunPanelServerChild does what "serve" does under HA, with the handler build
// returns, and ends the process.
func RunPanelServerChild(specPath string, build func(PanelChild) (http.Handler, func(), error)) {
	exit := func(code int, what string, err error) {
		_, _ = io.WriteString(os.Stderr, what+": "+err.Error()+"\n")
		os.Exit(code)
	}
	var spec chaosServerSpec
	if err := readLocalJSON(specPath, &spec); err != nil {
		exit(1, "read spec", err)
	}
	applyChaosScale(spec.Scale)
	if boot := os.Getenv(chaosBootEnv); boot != "" {
		bootInstance = func() (string, error) { return boot, nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
	registerChildSignal(signals)
	go func() {
		<-signals
		cancel()
	}()
	authority, err := StartAuthority(ctx, spec.Config, spec.Database, spec.Runtime, fixtureVersion, storage.SupportedSchemaVersion())
	if err != nil {
		exit(chaosExitCode(err), "authority", err)
	}
	spec.Config.Term = authority.Lease().Term
	store, err := storage.OpenHA(ctx, spec.Database)
	if err != nil {
		exit(1, "database", err)
	}
	if err := authority.WatchDatabase(ctx, store.LatestAgentReport); err != nil {
		exit(chaosExitCode(err), "watch", err)
	}
	paths := map[string]string{backup.EnvironmentName: filepath.Join(spec.ConfigDir, backup.EnvironmentName)}
	primary, err := StartPrimary(ctx, spec.Config, store, fixtureVersion, paths, slog.New(slog.DiscardHandler), authority)
	if err != nil {
		exit(1, "primary", err)
	}
	authority.SetSyncStatus(primary.Status)
	if err := authority.ListenSettings(ctx); err != nil {
		exit(1, "settings", err)
	}
	go authority.RunHandoffs(ctx, primary, func(c context.Context) error {
		if _, err := os.Stat(filepath.Join(spec.Runtime, refuseDrain)); err == nil {
			// Long enough for a queued write to be waiting behind the handover.
			time.Sleep(500 * time.Millisecond)
			return errors.New("test: the tunnel does not stop")
		}
		return StopTunnel(c, spec.Runtime)
	})
	handler, shutdown, err := build(PanelChild{Node: spec.Config.Node, PublicOrigin: spec.Config.PublicOrigin, Store: store,
		Authority: authority, Primary: primary})
	if err != nil {
		exit(1, "server", err)
	}
	server := &http.Server{ReadHeaderTimeout: 2 * time.Second, Handler: authority.Gate(handler)}
	listener, err := net.Listen("tcp", spec.Listen)
	if err != nil {
		exit(1, "listen", err)
	}
	if err := authority.MarkServing(); err != nil {
		exit(chaosExitCode(err), "serving", err)
	}
	if err := NotifySystemd("READY=1"); err != nil {
		exit(1, "notify", err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	stop := func(limit time.Duration) {
		_ = authority.PauseServing()
		shutdown()
		shutdownLikeServe(server, limit)
	}
	select {
	case err := <-served:
		exit(1, "serve", err)
	case <-ctx.Done():
		stop(10 * time.Second)
	case <-authority.Done():
		time.AfterFunc(10*time.Second, func() { os.Exit(ExitFenced) })
		stop(9 * time.Second)
		cancel()
		_ = primary.Close()
		_ = store.Close()
		authority.Close()
		os.Exit(ExitFenced)
	}
	_ = primary.Close()
	_ = store.Close()
	authority.Close()
	os.Exit(0)
}

// shutdownLikeServe closes a test Server in the order cmd/server does: requests
// get limit to finish, then their connections are closed. The caller cancels
// the Server's context only after that.
func shutdownLikeServe(server *http.Server, limit time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if server.Shutdown(ctx) != nil {
		_ = server.Close()
	}
}

// refuseDrain in a machine's runtime directory makes its Server's handover fail
// after the request gate has closed, so the handover is withdrawn.
const refuseDrain = "refuse-drain"

// RefuseHandover makes a machine give up every handover it starts.
func (p *PanelPair) RefuseHandover(node string) {
	p.t.Helper()
	must(p.t, os.WriteFile(filepath.Join(p.machines[node].runtime, refuseDrain), nil, 0600))
}

// RequestTakeover asks once for a planned switch and returns what "ha takeover"
// would report.
func (p *PanelPair) RequestTakeover() error {
	l, _, err := p.leases.Read(context.Background())
	if err != nil {
		return err
	}
	standby := p.machines[l.Standby]
	if standby == nil {
		return errors.New("no standby")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = Control(ctx, standby.runtime, ControlRequest{Action: "takeover"})
	return err
}

// SetAuto turns automatic takeover on or off, on the machine on duty.
func (p *PanelPair) SetAuto(on bool) {
	p.t.Helper()
	holder, _, err := p.Lease()
	must(p.t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = Control(ctx, p.machines[holder].runtime, ControlRequest{Action: "auto", Auto: on})
	must(p.t, err)
	p.wait("the switch", func() bool {
		l, _, err := p.leases.Read(context.Background())
		return err == nil && l.AutoFailover == on
	})
}

// Isolate cuts a machine off R2, daemon and Server alike.
func (p *PanelPair) Isolate(node string) {
	p.r2.setFault(p.machines[node].faultKey, chaosNodeFault{offline: true})
}

// Reconnect gives every machine R2 again.
func (p *PanelPair) Reconnect() { p.r2.clearFaults() }

// ForceTakeover is "ha takeover --force" on the standby of a machine that has
// been cut off and whose public address has gone, while its Server still runs.
func (p *PanelPair) ForceTakeover() {
	p.t.Helper()
	l, _, err := p.leases.Read(context.Background())
	must(p.t, err)
	old, standby := p.machines[l.Holder], p.machines[l.Standby]
	// Its daemon is dead, so only the Server itself can find out.
	old.stopDaemon()
	must(p.t, old.systemd.Stop(context.Background(), "cloudflared.service"))
	p.Isolate(l.Holder)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prepared, err := Control(ctx, standby.runtime, ControlRequest{Action: "force-prepare"})
	must(p.t, err)
	_, err = Control(ctx, standby.runtime, ControlRequest{Action: "force", Token: prepared.Token})
	must(p.t, err)
}

// WaitHolder waits until node is on duty and its Server serves.
func (p *PanelPair) WaitHolder(node string) {
	p.t.Helper()
	p.wait(node+" on duty", func() bool {
		l, _, err := p.leases.Read(context.Background())
		active := p.tracker.activeNodes()
		return err == nil && l.Holder == node && len(active) == 1 && active[0] == node
	})
}
