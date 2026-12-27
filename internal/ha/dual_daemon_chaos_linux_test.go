package ha

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

const (
	chaosChildEnv = "PROBE_GM_CHAOS_SERVER_CHILD"
	chaosBootEnv  = "PROBE_GM_CHAOS_BOOT"
)

// applyChaosScale scales all HA timers proportionally by factor (e.g. 60 => 1 real second = 1 simulated minute).
func applyChaosScale(factor int) func() {
	origLeaseTimeout := leaseTimeout
	origRenewEvery := renewEvery
	origRenewRetry := renewRetry
	origLeaseLimit := leaseLimit
	origStaleLease := staleLease
	origSyncInterval := syncInterval
	origStatusInterval := statusInterval
	origPollInterval := pollInterval
	origStandbyPoll := standbyPoll
	origWatchTick := watchTick
	origWatchdogEvery := watchdogEvery
	origSettingsOffline := settingsOfflineLimit
	origHandoffPoll := handoffPoll
	origHandoffDeadline := handoffDeadline
	origStopTunnel := stopTunnelTimeout
	origRollbackRetry := rollbackRetry
	origDaemonTick := daemonTick
	origServerRetry := serverRetryDelay
	origDaemonWatchTick := daemonWatchdogTick
	origDaemonBeatLimit := daemonBeatLimit
	origHandoffWaitLimit := handoffWaitLimit
	origHandoffWaitPoll := handoffWaitPoll
	origHandoffFresh := handoffPrimaryFresh
	origForceLimit := forceObserveLimit
	origForcePoll := forceObservePoll
	origDrainStop := drainStopTimeout
	origControlUID := controlPeerUID
	origObserve, origFresh, origLeaseRetry := observeLimit, freshLimit, leaseRetry
	origRecovery, origStale, origKeyReady := recoveryWatch, staleDataLimit, r2KeyReadyLimit
	origLostWatch, origLostPoll, origLostSettle, origLostPause := r2LostWatch, r2LostPoll, r2LostSettle, r2LostPause

	d := time.Duration(factor)
	leaseTimeout = max(150*time.Millisecond, (10*time.Second)/d)
	renewEvery = (30 * time.Second) / d
	renewRetry = (5 * time.Second) / d
	leaseLimit = (4 * time.Minute) / d
	staleLease = (5 * time.Minute) / d
	syncInterval = (10 * time.Second) / d
	statusInterval = (time.Minute) / d
	pollInterval = max(15*time.Millisecond, time.Second/d)
	standbyPoll = (5 * time.Second) / d
	watchTick = max(15*time.Millisecond, time.Second/d)
	watchdogEvery = 5
	settingsOfflineLimit = time.Minute / d
	handoffPoll = (10 * time.Second) / d
	handoffDeadline = (3 * time.Minute) / d
	stopTunnelTimeout = max(400*time.Millisecond, (30*time.Second)/d)
	rollbackRetry = (5 * time.Second) / d
	daemonTick = (5 * time.Second) / d
	serverRetryDelay = (30 * time.Second) / d
	daemonWatchdogTick = (10 * time.Second) / d
	daemonBeatLimit = max(500*time.Millisecond, (45*time.Second)/d)
	handoffWaitLimit = (5 * time.Minute) / d
	handoffWaitPoll = (2 * time.Second) / d
	handoffPrimaryFresh = (90 * time.Second) / d
	forceObserveLimit = (2 * time.Minute) / d
	forceObservePoll = (2 * time.Second) / d
	drainStopTimeout = max(350*time.Millisecond, (25*time.Second)/d)
	controlPeerUID = os.Geteuid()
	observeLimit = (45 * time.Second) / d
	freshLimit = time.Minute / d
	leaseRetry = (2 * time.Second) / d
	recoveryWatch = time.Minute / d
	staleDataLimit = (30 * time.Minute) / d
	r2KeyReadyLimit = max(15*time.Second, (2*time.Minute)/d)
	r2LostWatch, r2LostPoll = time.Minute/d, (5*time.Second)/d
	r2LostSettle, r2LostPause = max(100*time.Millisecond, (10*time.Second)/d), max(20*time.Millisecond, (3*time.Second)/d)

	return func() {
		recoveryWatch, staleDataLimit, r2KeyReadyLimit = origRecovery, origStale, origKeyReady
		r2LostWatch, r2LostPoll, r2LostSettle, r2LostPause = origLostWatch, origLostPoll, origLostSettle, origLostPause
		leaseTimeout = origLeaseTimeout
		renewEvery = origRenewEvery
		renewRetry = origRenewRetry
		leaseLimit = origLeaseLimit
		staleLease = origStaleLease
		syncInterval = origSyncInterval
		statusInterval = origStatusInterval
		pollInterval = origPollInterval
		standbyPoll = origStandbyPoll
		watchTick = origWatchTick
		watchdogEvery = origWatchdogEvery
		settingsOfflineLimit = origSettingsOffline
		handoffPoll = origHandoffPoll
		handoffDeadline = origHandoffDeadline
		stopTunnelTimeout = origStopTunnel
		rollbackRetry = origRollbackRetry
		daemonTick = origDaemonTick
		serverRetryDelay = origServerRetry
		daemonWatchdogTick = origDaemonWatchTick
		daemonBeatLimit = origDaemonBeatLimit
		handoffWaitLimit = origHandoffWaitLimit
		handoffWaitPoll = origHandoffWaitPoll
		handoffPrimaryFresh = origHandoffFresh
		forceObserveLimit = origForceLimit
		forceObservePoll = origForcePoll
		drainStopTimeout = origDrainStop
		controlPeerUID = origControlUID
		observeLimit, freshLimit, leaseRetry = origObserve, origFresh, origLeaseRetry
	}
}

type chaosServerSpec struct {
	Config    Config `json:"config"`
	Database  string `json:"database"`
	Runtime   string `json:"runtime"`
	ConfigDir string `json:"config_dir"`
	Listen    string `json:"listen"`
	Scale     int    `json:"scale"`
	HangFile  string `json:"hang_file"`
	ClockFile string `json:"clock_file,omitempty"`
}

func readWallClockOffset(path string) time.Duration {
	if path == "" {
		return 0
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	ns, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return time.Duration(ns)
}

func chaosClockNow(clockFile string) func() (moment, error) {
	return func() (moment, error) {
		m, err := clockNow()
		if err != nil {
			return m, err
		}
		m.wall = m.wall.Add(readWallClockOffset(clockFile))
		return m, nil
	}
}

func TestDualDaemonServerChild(t *testing.T) {
	specPath := os.Getenv(chaosChildEnv)
	if specPath == "" {
		t.Skip("chaos child process only")
	}
	var spec chaosServerSpec
	if err := readLocalJSON(specPath, &spec); err != nil {
		fmt.Fprintf(os.Stderr, "read spec: %v\n", err)
		os.Exit(1)
	}
	restore := applyChaosScale(spec.Scale)
	defer restore()
	if boot := os.Getenv(chaosBootEnv); boot != "" {
		bootInstance = func() (string, error) { return boot, nil }
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 2)
	// Handle SIGTERM cleanly like cmd/server/main.go.
	go func() {
		<-sigCh
		cancel()
	}()
	// Register signal notification via os/signal.
	registerChildSignal(sigCh)

	var authority *Authority
	var err error
	if spec.ClockFile != "" {
		if rmErr := removeMarker(spec.Runtime); rmErr != nil {
			os.Exit(1)
		}
		_ = os.Remove(filepath.Join(spec.Runtime, "primary.json"))
		objects, openErr := OpenLeaseStore(spec.Config)
		if openErr != nil {
			os.Exit(1)
		}
		l, etag, readErr := objects.Read(ctx)
		if readErr != nil {
			os.Exit(chaosExitCode(ErrLeaseOffline))
		}
		switch {
		case l.Retired:
			os.Exit(chaosExitCode(ErrRetired))
		case l.Holder != spec.Config.Node:
			os.Exit(chaosExitCode(ErrNotHolder))
		case readTerm(spec.Database) == 0 || readTerm(spec.Database) != l.Term:
			os.Exit(chaosExitCode(ErrDatabaseTerm))
		}
		authority, err = startAuthority(ctx, objects, l, etag, spec.Database, spec.Runtime, fixtureVersion, storage.SupportedSchemaVersion(), chaosClockNow(spec.ClockFile))
	} else {
		authority, err = StartAuthority(ctx, spec.Config, spec.Database, spec.Runtime, fixtureVersion, storage.SupportedSchemaVersion())
	}
	if err != nil {
		os.Exit(chaosExitCode(err))
	}
	defer authority.Close()
	spec.Config.Term = authority.Lease().Term

	store, err := storage.OpenHA(ctx, spec.Database)
	if err != nil {
		os.Exit(1)
	}
	defer store.Close()

	// Ensure chaos_writes table exists (stored in real SQLite, replicated via WAL segments!).
	if err := ensureChaosTable(ctx, store); err != nil {
		os.Exit(1)
	}

	// Each acknowledged write stands for a device report one minute later.
	if err := authority.WatchDatabase(ctx, func(ctx context.Context) (int64, error) {
		rows, err := readChaosRows(ctx, store)
		if err != nil || len(rows) == 0 {
			return 0, err
		}
		return rows[len(rows)-1] * time.Minute.Milliseconds(), nil
	}); err != nil {
		os.Exit(chaosExitCode(err))
	}

	envPath := filepath.Join(spec.ConfigDir, backup.EnvironmentName)
	configPaths := map[string]string{backup.EnvironmentName: envPath}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	primary, err := StartPrimary(ctx, spec.Config, store, fixtureVersion, configPaths, logger, authority)
	if err != nil {
		os.Exit(1)
	}
	defer func() { _ = primary.Close() }()
	authority.SetSyncStatus(primary.Status)

	if err := authority.ListenSettings(ctx); err != nil {
		os.Exit(1)
	}
	go authority.RunHandoffs(ctx, primary, func(c context.Context) error {
		return StopTunnel(c, spec.Runtime)
	})

	// Background SQLite writer simulating CleanupLoop/SchedulerLoop non-HTTP writes.
	var pauseBG atomic.Bool
	var bgMu sync.Mutex
	go func() {
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		var n int64
		for {
			select {
			case <-ctx.Done():
				return
			case <-authority.Done():
				return
			case <-tick.C:
				if pauseBG.Load() || !authority.Serving() {
					continue
				}
				bgMu.Lock()
				if !pauseBG.Load() && authority.Serving() {
					n++
					wctx, wcancel := context.WithTimeout(ctx, 100*time.Millisecond)
					_ = writeChaosBG(wctx, store, spec.Config.Node, spec.Config.Term, n)
					wcancel()
				}
				bgMu.Unlock()
			}
		}
	}()

	// Watch for hang-injection file: if created, stop sending WATCHDOG=1 by hanging the process (SIGSTOP self or blocking).
	if spec.HangFile != "" {
		go func() {
			for {
				if _, err := os.Stat(spec.HangFile); err == nil {
					_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Millisecond):
				}
			}
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/ha/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !authority.Serving() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]uint64{"term": authority.Lease().Term})
	})
	mux.HandleFunc("POST /write", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Seq   int64  `json:"seq"`
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Seq <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !authority.Serving() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := writeChaosRow(r.Context(), store, body.Seq, body.Token, spec.Config.Node, spec.Config.Term); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "node": spec.Config.Node, "term": spec.Config.Term, "seq": body.Seq})
	})
	mux.HandleFunc("GET /records", func(w http.ResponseWriter, r *http.Request) {
		rows, err := readChaosRows(r.Context(), store)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"node": spec.Config.Node, "term": spec.Config.Term, "rows": rows})
	})
	mux.HandleFunc("POST /checkpoint", func(w http.ResponseWriter, r *http.Request) {
		pauseBG.Store(true)
		bgMu.Lock()
		bgMu.Unlock()
		if r.URL.Query().Get("hold") != "1" {
			defer pauseBG.Store(false)
		}
		// Publish pending WAL and truncate checkpoint so main DB file is self-contained.
		for range 4 {
			primary.poll(r.Context())
			if _, err := store.CheckpointWAL(r.Context()); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := primary.runPublish(r.Context()); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			health, err := store.CheckpointWAL(r.Context())
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			st := primary.Status()
			if st.Generation != "" && st.PendingBytes == 0 && health.WALBytes == 0 {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(st)
				return
			}
		}
		status := primary.Status()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status)
	})
	mux.HandleFunc("POST /resume-bg", func(w http.ResponseWriter, _ *http.Request) {
		pauseBG.Store(false)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /auto", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Auto bool `json:"auto_failover"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		err := authority.SetAuto(r.Context(), body.Auto)
		if errors.Is(err, ErrPending) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authority.Serving() {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	})

	listener, err := net.Listen("tcp", spec.Listen)
	if err != nil {
		os.Exit(1)
	}
	defer listener.Close()

	if err := authority.MarkServing(); err != nil {
		os.Exit(chaosExitCode(err))
	}
	if err := NotifySystemd("READY=1"); err != nil {
		os.Exit(1)
	}

	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.Serve(listener) }()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			os.Exit(1)
		}
	case <-ctx.Done():
		_ = authority.PauseServing()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_ = httpServer.Shutdown(shutCtx)
		shutCancel()
	case <-authority.Done():
		_ = time.AfterFunc(250*time.Millisecond, func() { os.Exit(ExitFenced) })
		_ = authority.PauseServing()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 180*time.Millisecond)
		_ = httpServer.Shutdown(shutCtx)
		shutCancel()
		cancel()
		_ = primary.Close()
		_ = store.Close()
		authority.Close()
		os.Exit(ExitFenced)
	}
}

func registerChildSignal(ch chan<- os.Signal) {
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
}

func chaosExitCode(err error) int {
	switch {
	case errors.Is(err, ErrDuplicate):
		return ExitDuplicate
	case errors.Is(err, ErrDatabaseOld):
		return ExitOldData
	case errors.Is(err, ErrColdStart):
		return ExitColdStart
	case errors.Is(err, ErrNotHolder):
		return ExitNotHolder
	case errors.Is(err, ErrLeaseOffline):
		return ExitOffline
	case errors.Is(err, ErrFenced):
		return ExitFenced
	case errors.Is(err, ErrDatabaseTerm):
		return ExitWrongTerm
	default:
		return 1
	}
}

func ensureChaosTable(ctx context.Context, store *storage.Store) error {
	return store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS chaos_writes (
				seq INTEGER PRIMARY KEY,
				token TEXT NOT NULL,
				node TEXT NOT NULL,
				term INTEGER NOT NULL
			);
			CREATE TABLE IF NOT EXISTS chaos_bg (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				node TEXT NOT NULL,
				term INTEGER NOT NULL,
				n INTEGER NOT NULL
			);`)
		return err
	})
}

func writeChaosRow(ctx context.Context, store *storage.Store, seq int64, token, node string, term uint64) error {
	return store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO chaos_writes(seq, token, node, term) VALUES (?, ?, ?, ?)`, seq, token, node, term)
		return err
	})
}

func writeChaosBG(ctx context.Context, store *storage.Store, node string, term uint64, n int64) error {
	return store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO chaos_bg(node, term, n) VALUES (?, ?, ?)`, node, term, n)
		return err
	})
}

func readChaosRows(ctx context.Context, store *storage.Store) ([]int64, error) {
	var out []int64
	err := store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `SELECT seq FROM chaos_writes ORDER BY seq ASC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			if err := rows.Scan(&seq); err != nil {
				return err
			}
			out = append(out, seq)
		}
		return rows.Err()
	})
	return out, err
}

func readChaosRowsFromFile(ctx context.Context, dbPath string) ([]int64, error) {
	// Open without immutable=1 so SQLite replays any -wal sidecar archived alongside the fenced DB.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT seq FROM chaos_writes ORDER BY seq ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, err
		}
		out = append(out, seq)
	}
	return out, rows.Err()
}

// --- Shared Chaos R2 with per-node fault injection & cross-term delayed writes ---

type chaosNodeFault struct {
	offline   bool
	timeout   bool
	loseReply bool
	delayPut  bool
}

type chaosR2 struct {
	mu          sync.Mutex
	objects     map[string]fakeObject
	faults      map[string]chaosNodeFault
	revoked     map[string]bool // access keys
	delayed     []delayedPut
	lateApplied int
	late412     int
}

func newChaosR2() *chaosR2 {
	return &chaosR2{
		objects: make(map[string]fakeObject),
		faults:  make(map[string]chaosNodeFault),
		revoked: make(map[string]bool),
	}
}

func (r *chaosR2) setFault(node string, f chaosNodeFault) {
	r.mu.Lock()
	r.faults[node] = f
	r.mu.Unlock()
}

func (r *chaosR2) clearFaults() {
	r.mu.Lock()
	clear(r.faults)
	r.mu.Unlock()
}

func (r *chaosR2) deliverDelayed(maxCount int) (applied, rejected int) {
	r.mu.Lock()
	if len(r.delayed) == 0 {
		r.mu.Unlock()
		return 0, 0
	}
	n := len(r.delayed)
	if maxCount > 0 && maxCount < n {
		n = maxCount
	}
	pending := r.delayed[:n]
	r.delayed = append([]delayedPut(nil), r.delayed[n:]...)
	for _, p := range pending {
		cur, exists := r.objects[p.key]
		if failsPrecondition(p.condition, cur, exists) {
			r.late412++
			rejected++
			continue
		}
		r.objects[p.key] = p.object
		r.lateApplied++
		applied++
	}
	r.mu.Unlock()
	return applied, rejected
}

func (r *chaosR2) handlerFor(node string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		f := r.faults[node]
		_, credential, _ := strings.Cut(req.Header.Get("Authorization"), "Credential=")
		accessKey, _, _ := strings.Cut(credential, "/")
		revoked := r.revoked[accessKey]
		r.mu.Unlock()

		if revoked {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if f.offline {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if f.timeout {
			select {
			case <-req.Context().Done():
			case <-time.After(leaseTimeout + 100*time.Millisecond):
			}
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}

		key := strings.TrimPrefix(req.URL.Path, "/test-bucket/")
		if req.Method == http.MethodGet && req.URL.Query().Get("list-type") == "2" {
			prefix := req.URL.Query().Get("prefix")
			r.mu.Lock()
			type object struct {
				Key          string
				ETag         string
				LastModified time.Time
			}
			page := struct {
				XMLName  xml.Name `xml:"ListBucketResult"`
				Contents []object
			}{}
			for name, data := range r.objects {
				if strings.HasPrefix(name, prefix) {
					page.Contents = append(page.Contents, object{name, data.etag, time.Now().UTC()})
				}
			}
			r.mu.Unlock()
			_ = xml.NewEncoder(w).Encode(page)
			return
		}

		var body []byte
		if req.Method == http.MethodPut {
			var err error
			body, err = io.ReadAll(req.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}

		r.mu.Lock()
		defer r.mu.Unlock()
		// Re-check offline under lock.
		f = r.faults[node]
		if f.offline {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		cur, exists := r.objects[key]
		if req.Method != http.MethodPut && failsPrecondition(req.Header, cur, exists) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}

		switch req.Method {
		case http.MethodGet, http.MethodHead:
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", cur.etag)
			if stored := cur.headers.Get(storedHeader); stored != "" {
				w.Header().Set("Last-Modified", stored)
			}
			for k, vals := range cur.headers {
				if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
					w.Header()[k] = vals
				}
			}
			if req.Method == http.MethodGet {
				_, _ = w.Write(cur.data)
			}
		case http.MethodPut:
			obj := fakeObject{data: body, etag: `"` + digest(body) + `"`, headers: req.Header.Clone()}
			obj.headers.Set(storedHeader, time.Now().UTC().Format(http.TimeFormat))
			if f.delayPut {
				// Capture into delayed queue (can be delivered seconds/minutes later, across terms!).
				r.delayed = append(r.delayed, delayedPut{key: key, condition: req.Header.Clone(), object: obj})
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			if failsPrecondition(req.Header, cur, exists) {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			r.objects[key] = obj
			if f.loseReply {
				// Reply lost after commit!
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			w.Header().Set("ETag", obj.etag)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(r.objects, key)
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

// --- Fake Systemd implementing Section 3.1 templates (BindsTo, marker check, TimeoutStopSec, WatchdogSec) ---

type overlapTracker struct {
	mu                sync.Mutex
	activeConnectors  map[string]bool
	activeServers     map[string]bool
	connectorOverlaps int
	serverOverlaps    int
	overlapDetail     string
	history           []string
	// markers maps a machine to its serving marker: a fenced process that has
	// not exited yet has removed it and can no longer serve.
	markers map[string]string
}

// note keeps the recent unit changes and test steps for a failure report.
// The caller holds o.mu.
func (o *overlapTracker) note(text string) {
	o.history = append(o.history, time.Now().Format("05.000 ")+text)
	o.history = o.history[max(0, len(o.history)-60):]
}

func (o *overlapTracker) step(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.note(text)
}

func newOverlapTracker() *overlapTracker {
	return &overlapTracker{
		activeConnectors: make(map[string]bool),
		activeServers:    make(map[string]bool),
		markers:          make(map[string]string),
	}
}

func (o *overlapTracker) setConnector(node string, active bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.note(fmt.Sprintf("%s connector %t", node, active))
	if active {
		o.activeConnectors[node] = true
		if len(o.activeConnectors) > 1 {
			o.connectorOverlaps++
			o.overlapDetail = fmt.Sprintf("connector overlap: %v\n%s", o.activeConnectors, strings.Join(o.history, "\n"))
		}
	} else {
		delete(o.activeConnectors, node)
	}
}

func (o *overlapTracker) setServer(node string, active bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.note(fmt.Sprintf("%s server %t", node, active))
	if active {
		o.activeServers[node] = true
		serving := 0
		for other := range o.activeServers {
			if _, err := os.Stat(o.markers[other]); err == nil || other == node {
				serving++
			}
		}
		if serving > 1 {
			o.serverOverlaps++
			o.overlapDetail = fmt.Sprintf("server overlap: %v\n%s", o.activeServers, strings.Join(o.history, "\n"))
		}
	} else {
		delete(o.activeServers, node)
	}
}

func (o *overlapTracker) activeNodes() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for k := range o.activeConnectors {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

type fakeSystemd struct {
	mu           sync.Mutex
	node         string
	specPath     string
	runtime      string
	hangFile     string
	listenAddr   string
	watchdogSec  time.Duration
	stopTimeout  time.Duration
	tracker      *overlapTracker
	serverStarts int

	serverCmd    *exec.Cmd
	serverActive bool
	serverDone   chan struct{}
	notifyConn   *net.UnixConn
	notifyPath   string
	lastWD       atomic.Int64

	tunnelActive bool
	tunnelStarts int
	wdKills      int
	boot         atomic.Int64
}

func (s *fakeSystemd) instance() (string, error) {
	return fmt.Sprintf("%s-boot-%d", s.node, s.boot.Load()), nil
}

func newFakeSystemd(node, specPath, runtime, hangFile, listenAddr string, scale int, tracker *overlapTracker) *fakeSystemd {
	d := time.Duration(scale)
	return &fakeSystemd{
		node:        node,
		specPath:    specPath,
		runtime:     runtime,
		hangFile:    hangFile,
		listenAddr:  listenAddr,
		watchdogSec: max(220*time.Millisecond, (15*time.Second)/d),
		stopTimeout: max(250*time.Millisecond, (20*time.Second)/d),
		tracker:     tracker,
	}
}

func (s *fakeSystemd) State(_ context.Context, unit string) (ServiceState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch unit {
	case "404-probe-server.service":
		active := s.serverActive && s.serverCmd != nil
		stopped := s.serverCmd == nil
		return ServiceState{Active: active, Stopped: stopped}, nil
	case "cloudflared.service":
		return ServiceState{Active: s.tunnelActive, Stopped: !s.tunnelActive}, nil
	default:
		return ServiceState{}, errors.New("unknown unit")
	}
}

func (s *fakeSystemd) Start(ctx context.Context, unit string) error {
	switch unit {
	case "404-probe-server.service":
		return s.startServer(ctx)
	case "cloudflared.service":
		return s.startTunnel()
	default:
		return errors.New("unknown unit")
	}
}

func (s *fakeSystemd) startServer(ctx context.Context) error {
	s.mu.Lock()
	if s.serverCmd != nil {
		active := s.serverActive
		s.mu.Unlock()
		if active {
			return nil
		}
		return errors.New("server already starting")
	}
	_ = os.Remove(s.hangFile)
	notifyPath := filepath.Join(os.TempDir(), fmt.Sprintf("gm-notify-%s-%s.sock", s.node, crand.Text()[:8]))
	_ = os.Remove(notifyPath)
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notifyPath, Net: "unixgram"})
	if err != nil {
		s.mu.Unlock()
		return err
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDualDaemonServerChild$")
	instance, _ := s.instance()
	cmd.Env = append(os.Environ(), chaosChildEnv+"="+s.specPath, "NOTIFY_SOCKET="+notifyPath, chaosBootEnv+"="+instance)
	if err := cmd.Start(); err != nil {
		conn.Close()
		_ = os.Remove(notifyPath)
		s.mu.Unlock()
		return err
	}
	done := make(chan struct{})
	ready := make(chan struct{})
	s.serverCmd = cmd
	s.serverDone = done
	s.notifyConn = conn
	s.notifyPath = notifyPath
	s.lastWD.Store(time.Now().UnixNano())
	s.mu.Unlock()

	// Notify reader goroutine: handles READY=1 and WATCHDOG=1.
	go func() {
		buf := make([]byte, 256)
		readyClosed := false
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			msg := string(buf[:n])
			if strings.Contains(msg, "READY=1") && !readyClosed {
				readyClosed = true
				s.lastWD.Store(time.Now().UnixNano())
				close(ready)
			}
			if strings.Contains(msg, "WATCHDOG=1") {
				s.lastWD.Store(time.Now().UnixNano())
			}
		}
	}()

	// Process reaper goroutine: enforces BindsTo (Server exit immediately stops cloudflared!).
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		if s.serverCmd == cmd {
			s.serverCmd = nil
			s.serverActive = false
			if s.tunnelActive {
				s.tunnelActive = false
				s.tracker.setConnector(s.node, false)
			}
			s.tracker.setServer(s.node, false)
		}
		_ = conn.Close()
		_ = os.Remove(notifyPath)
		close(done)
		s.mu.Unlock()
	}()

	// Wait for READY=1 (Type=notify).
	select {
	case <-ready:
		s.mu.Lock()
		if s.serverCmd == cmd {
			s.serverActive = true
			s.serverStarts++
			s.tracker.setServer(s.node, true)
		}
		s.mu.Unlock()
		// Launch WatchdogSec monitor (mirrors WatchdogSec=15 + WatchdogSignal=SIGKILL).
		go func() {
			tick := time.NewTicker(s.watchdogSec / 4)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-tick.C:
					last := time.Unix(0, s.lastWD.Load())
					if time.Since(last) > s.watchdogSec {
						s.mu.Lock()
						if s.serverCmd == cmd {
							s.wdKills++
							_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
						}
						s.mu.Unlock()
						return
					}
				}
			}
		}()
		return nil
	case <-done:
		return errors.New("server exited before READY=1")
	case <-ctx.Done():
		_ = s.Stop(context.Background(), "404-probe-server.service")
		return ctx.Err()
	case <-time.After(5 * time.Second):
		_ = s.Stop(context.Background(), "404-probe-server.service")
		return errors.New("server start timeout")
	}
}

func (s *fakeSystemd) startTunnel() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Enforce BindsTo=server.service + ConditionPathExists & ExecCondition on /run/.../serving!
	if !s.serverActive || s.serverCmd == nil {
		return errors.New("cloudflared BindsTo failed: server not active")
	}
	if _, err := os.Stat(serveMarker(s.runtime)); err != nil {
		return errors.New("cloudflared ExecCondition failed: serving marker absent")
	}
	if !s.tunnelActive {
		s.tunnelActive = true
		s.tunnelStarts++
		s.tracker.setConnector(s.node, true)
	}
	return nil
}

func (s *fakeSystemd) Stop(_ context.Context, unit string) error {
	switch unit {
	case "cloudflared.service":
		s.mu.Lock()
		if s.tunnelActive {
			s.tunnelActive = false
			s.tracker.setConnector(s.node, false)
		}
		s.mu.Unlock()
		return nil
	case "404-probe-server.service":
		s.mu.Lock()
		// BindsTo: stopping Server always stops tunnel first.
		if s.tunnelActive {
			s.tunnelActive = false
			s.tracker.setConnector(s.node, false)
		}
		cmd := s.serverCmd
		done := s.serverDone
		s.mu.Unlock()
		if cmd == nil {
			return nil
		}
		_ = syscall.Kill(cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
			return nil
		case <-time.After(s.stopTimeout):
			_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
			<-done
			return nil
		}
	default:
		return errors.New("unknown unit")
	}
}

func (s *fakeSystemd) killServerSIGKILL() bool {
	s.mu.Lock()
	cmd := s.serverCmd
	done := s.serverDone
	s.mu.Unlock()
	if cmd == nil {
		return false
	}
	_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
	<-done
	return true
}

func (s *fakeSystemd) hangServer() bool {
	s.mu.Lock()
	active := s.serverActive && s.serverCmd != nil
	s.mu.Unlock()
	if !active {
		return false
	}
	_ = os.WriteFile(s.hangFile, []byte("1"), 0600)
	return true
}

// --- Full simulated machine (real Daemon + fakeSystemd + real Server subprocess) ---

type chaosMachine struct {
	t         *testing.T
	name      string
	faultKey  string // the R2 endpoint this machine was built with
	dir       string
	dbPath    string
	runtime   string
	work      string
	configDir string
	specPath  string
	hangFile  string
	clockFile string
	listen    string
	cfg       Config
	systemd   *fakeSystemd

	mu         sync.Mutex
	daemon     *Daemon
	daemonStop context.CancelFunc
	daemonDone chan struct{}
}

func newChaosMachine(t *testing.T, name, baseDir string, cfg Config, scale int, tracker *overlapTracker) *chaosMachine {
	t.Helper()
	dir := filepath.Join(baseDir, name)
	runtime := filepath.Join(dir, "run")
	work := filepath.Join(dir, "work")
	configDir := filepath.Join(dir, "etc")
	for _, d := range []string{dir, runtime, work, configDir} {
		must(t, os.MkdirAll(d, 0700))
	}
	must(t, os.WriteFile(filepath.Join(configDir, backup.EnvironmentName), []byte("PROBE_404_WEB_PUBLIC_ORIGIN="+cfg.PublicOrigin+"\n"), 0600))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	listen := ln.Addr().String()
	_ = ln.Close()

	dbPath := filepath.Join(dir, "404-probe.db")
	specPath := filepath.Join(dir, "server-spec.json")
	hangFile := filepath.Join(dir, "hang")
	clockFile := filepath.Join(dir, "clock-offset")
	must(t, writeJSON(specPath, chaosServerSpec{
		Config: cfg, Database: dbPath, Runtime: runtime, ConfigDir: configDir,
		Listen: listen, Scale: scale, HangFile: hangFile, ClockFile: clockFile,
	}))

	m := &chaosMachine{
		t: t, name: name, dir: dir, dbPath: dbPath, runtime: runtime, work: work,
		configDir: configDir, specPath: specPath, hangFile: hangFile, clockFile: clockFile, listen: listen,
		cfg: cfg, systemd: newFakeSystemd(name, specPath, runtime, hangFile, listen, scale, tracker),
	}
	tracker.mu.Lock()
	tracker.markers[name] = serveMarker(runtime)
	tracker.mu.Unlock()
	return m
}

// copyDisk copies what a disk image of the machine would carry. Run-time state
// and the replica cache are left out.
func copyDisk(t *testing.T, from, to string) {
	t.Helper()
	skip := map[string]bool{"run": true, filepath.Join("work", "replica"): true, "server-spec.json": true, "hang": true, "clock-offset": true, "etc": true}
	// Remove what the image replaces.
	for _, name := range []string{"404-probe.db", "404-probe.db-wal", "404-probe.db-shm", "404-probe.db.ha-term", "404-probe.db.ha-owner", "ha-pending"} {
		must(t, os.RemoveAll(filepath.Join(to, name)))
	}
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		name, err := filepath.Rel(from, path)
		if err != nil || name == "." {
			return err
		}
		if skip[name] {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(to, name), 0700)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, name), data, 0600)
	})
	must(t, err)
}

// rename gives a winning clone its node's machine name. Its daemon and Server
// keep running, so only the bookkeeping changes.
func (m *chaosMachine) rename(name string, tracker *overlapTracker) {
	tracker.mu.Lock()
	tracker.markers[name] = tracker.markers[m.name]
	for _, active := range []map[string]bool{tracker.activeConnectors, tracker.activeServers} {
		if active[m.name] {
			delete(active, m.name)
			active[name] = true
		}
	}
	tracker.mu.Unlock()
	m.systemd.mu.Lock()
	m.systemd.node = name
	m.systemd.mu.Unlock()
	m.name = name
}

func (m *chaosMachine) startDaemon() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.daemon != nil {
		return nil
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	d, err := NewDaemon(DaemonOptions{
		Config: m.cfg, Version: fixtureVersion, Database: m.dbPath,
		Runtime: m.runtime, Work: m.work, Services: m.systemd, Logger: logger,
		OwnerUID: os.Geteuid(), Instance: m.systemd.instance,
		Install: func(_ context.Context, replica, config string, _ uint64) error {
			if _, err := ReadReplicaConfig(config); err != nil {
				return err
			}
			data, err := os.ReadFile(replica)
			if err != nil {
				return err
			}
			if err := replaceFile(m.dbPath, data); err != nil {
				return err
			}
			_ = os.Remove(m.dbPath + "-wal")
			_ = os.Remove(m.dbPath + "-shm")
			_ = os.RemoveAll(filepath.Join(filepath.Dir(m.dbPath), "ha-pending"))
			return nil
		},
		Retire: func(_ context.Context, term uint64) error {
			fenced := filepath.Join(m.work, "fenced", strconv.FormatUint(term, 10))
			_ = os.RemoveAll(fenced)
			if err := os.MkdirAll(fenced, 0700); err != nil {
				return err
			}
			for _, src := range []string{m.dbPath, m.dbPath + "-wal", m.dbPath + "-shm"} {
				_ = os.Rename(src, filepath.Join(fenced, filepath.Base(src)))
			}
			return removeDurably(termMarker(m.dbPath))
		},
	})
	if err != nil {
		return err
	}
	if m.clockFile != "" {
		d.now = chaosClockNow(m.clockFile)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.daemon = d
	m.daemonStop = cancel
	m.daemonDone = done
	go func() {
		defer close(done)
		// Run only fails to start. Dropped, that error leaves a machine without
		// a daemon and the session fails much later with no cause.
		if err := d.Run(ctx); err != nil {
			m.t.Errorf("daemon of %s did not run: %v", m.cfg.Node, err)
		}
	}()
	// Wait briefly until control.sock is listening.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(m.runtime, "control.sock")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

func (m *chaosMachine) stopDaemon() {
	m.mu.Lock()
	stop := m.daemonStop
	done := m.daemonDone
	m.daemon = nil
	m.daemonStop = nil
	m.daemonDone = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
		<-done
		m.waitSocketsRemoved()
	}
}

// waitSocketsRemoved waits for the control sockets of a stopped daemon. Run
// returns before its listeners have closed, and a daemon started meanwhile
// either finds them in use or races with their removal.
func (m *chaosMachine) waitSocketsRemoved() {
	deadline := time.Now().Add(5 * time.Second)
	for _, name := range []string{"control.sock", "drain.sock"} {
		path := filepath.Join(m.runtime, name)
		for {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				break
			}
			if time.Now().After(deadline) {
				m.t.Errorf("daemon of %s stopped but %s is still there", m.cfg.Node, name)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func (m *chaosMachine) powerOff() {
	m.stopDaemon()
	m.systemd.killServerSIGKILL()
	_ = m.systemd.Stop(context.Background(), "cloudflared.service")
	m.systemd.boot.Add(1)
	_ = os.RemoveAll(m.runtime) // /run does not survive a reboot
	_ = os.MkdirAll(m.runtime, 0700)
}

func (m *chaosMachine) stallDaemon(d time.Duration) {
	m.mu.Lock()
	daemon := m.daemon
	m.mu.Unlock()
	if daemon == nil {
		return
	}
	go func() {
		daemon.mu.Lock()
		time.Sleep(d)
		daemon.mu.Unlock()
	}()
}

// --- Connector-routed client proxy & continuous writer ---

type chaosStats struct {
	mu            sync.Mutex
	rounds        int
	planned       int
	autoFailover  int
	forceTakeover int
	forceBlocked  int
	r2Disconnects int
	r2Timeouts    int
	r2ReplyLost   int
	r2Delayed     int
	lateApplied   int
	late412       int
	serverKills   int
	daemonKills   int
	powerCycles   int
	daemonStalls  int
	serverHangs   int
	replaced      int
	forgotten     int
	retired       int
	primaryClones int
	standbyClones int
	restores      int
	clockJumps    int
	autoToggles   int
	ackedWrites   int
	pageChecks    int
	singleServer  int
	r2Outages     int
	keyRotations  int
	leftWithoutR2 int
	// Sessions whose standby also left while R2 was gone.
	standbyLeftWithoutR2 int
}

func (s *chaosStats) add(fn func(*chaosStats)) {
	s.mu.Lock()
	fn(s)
	s.mu.Unlock()
}

func runChaosSession(t *testing.T, sessionID int, seed uint64, rounds int, scale int, stats *chaosStats) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, uint64(sessionID+1)*7919))
	baseDir, err := os.MkdirTemp("", fmt.Sprintf("gm-chaos-%d-*", sessionID))
	must(t, err)
	defer os.RemoveAll(baseDir)

	r2 := newChaosR2()
	r2A := httptest.NewServer(r2.handlerFor("nodeA"))
	defer r2A.Close()
	r2B := httptest.NewServer(r2.handlerFor("nodeB"))
	defer r2B.Close()

	keyPath := filepath.Join(baseDir, "ha.key")
	pub, err := Keygen(keyPath)
	must(t, err)

	tracker := newOverlapTracker()
	machines := map[string]*chaosMachine{}
	var machinesMu sync.Mutex
	machine := func(key string) *chaosMachine {
		machinesMu.Lock()
		defer machinesMu.Unlock()
		return machines[key]
	}
	byNode := func(node string) *chaosMachine {
		machinesMu.Lock()
		defer machinesMu.Unlock()
		for key, m := range machines {
			if m.cfg.Node == node && !strings.Contains(key, "~") {
				return m
			}
		}
		return nil
	}

	// Public connector router: ONLY routes to whichever machine has cloudflared active!
	// With single set, a Server outside the pair answers instead.
	var single atomic.Bool
	var router *httptest.Server
	router = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if single.Load() {
			http.NotFound(w, req)
			return
		}
		active := tracker.activeNodes()
		if len(active) == 0 {
			w.WriteHeader(statusNoConnector)
			return
		}
		if len(active) > 1 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		target := machine(active[0])
		if target == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		proxyReq, err := http.NewRequestWithContext(req.Context(), req.Method, "http://"+target.listen+req.URL.RequestURI(), req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		proxyReq.Header = req.Header.Clone()
		client := &http.Client{Timeout: 500 * time.Millisecond}
		resp, err := client.Do(proxyReq)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			w.Header()[k] = vals
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer router.Close()

	accessKey := "ak"
	makeCfg := func(node, endpoint string) Config {
		return Config{
			Node: node,
			R2: backup.R2Config{
				Destination: backup.Destination{Endpoint: endpoint, Bucket: "test-bucket", Prefix: "ha"},
				Credentials: backup.Credentials{AccessKey: accessKey, SecretKey: "sk"},
			},
			Recipients:   []string{pub},
			IdentityFile: keyPath,
			PublicOrigin: router.URL,
		}
	}

	var servers []*httptest.Server
	defer func() {
		for _, server := range servers {
			server.Close()
		}
	}()
	newMachine := func(key, node string) *chaosMachine {
		endpoint := httptest.NewServer(r2.handlerFor(key))
		servers = append(servers, endpoint)
		m := newChaosMachine(t, key, baseDir, makeCfg(node, endpoint.URL), scale, tracker)
		m.faultKey = key
		machinesMu.Lock()
		machines[key] = m
		machinesMu.Unlock()
		return m
	}
	destroy := func(m *chaosMachine) {
		m.powerOff()
		machinesMu.Lock()
		delete(machines, m.name)
		machinesMu.Unlock()
		must(t, os.RemoveAll(m.dir))
	}
	defer func() {
		machinesMu.Lock()
		all := slices.Collect(maps.Values(machines))
		machinesMu.Unlock()
		for _, m := range all {
			m.powerOff()
		}
	}()
	mA := newMachine("nodeA", "nodeA")
	mB := newMachine("nodeB", "nodeB")

	// Initialize term 1 on nodeA with an empty SQLite DB and initial lease.
	initStore, err := storage.OpenHA(context.Background(), mA.dbPath)
	must(t, err)
	must(t, ensureChaosTable(context.Background(), initStore))
	must(t, initStore.Close())
	must(t, WriteDatabaseTerm(mA.dbPath, 1))

	leases, err := OpenLeaseStore(makeCfg("nodeA", r2A.URL))
	must(t, err)
	must(t, leases.Create(context.Background(), fixtureVersion, storage.SupportedSchemaVersion(), true, time.Now()))

	must(t, mA.startDaemon())
	must(t, mB.startDaemon())

	register := func(m *chaosMachine) {
		deadline := time.Now().Add(20 * time.Second)
		for {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := Control(rctx, m.runtime, ControlRequest{Action: "register"})
			cancel()
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: %s did not register: %v", seed, sessionID, m.name, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	waitForSteady := func(ctx context.Context, expectedHolder string) (Lease, *chaosMachine, *chaosMachine) {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			l, _, err := leases.Read(ctx)
			if err == nil && (expectedHolder == "" || l.Holder == expectedHolder) {
				active := tracker.activeNodes()
				p, standby := byNode(l.Holder), byNode(l.Standby)
				if p != nil && standby != nil && len(active) == 1 && active[0] == p.name {
					// Check standby has caught up to current term.
					var prog progress
					if readLocalJSON(filepath.Join(standby.work, "replica", "progress.json"), &prog) == nil &&
						prog.Head.Term == l.Term && !prog.Rebuild && prog.Head.Generation != "" {
						return l, p, standby
					}
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		l, _, _ := leases.Read(ctx)
		details := ""
		machinesMu.Lock()
		for key, m := range machines {
			record, _, _ := ownerFor(m.dbPath, 0).load()
			reason := ""
			if m.daemon != nil {
				m.daemon.mu.Lock()
				reason = m.daemon.reason
				m.daemon.mu.Unlock()
			}
			details += fmt.Sprintf("\n%s node=%s running=%t blocked=%q reason=%q", key, m.cfg.Node, m.daemon != nil, record.Blocked, reason)
		}
		machinesMu.Unlock()
		t.Fatalf("seed=%d session=%d: cluster did not converge (expected=%q, lease=%+v, active=%v)%s", seed, sessionID, expectedHolder, l, tracker.activeNodes(), details)
		return Lease{}, nil, nil
	}

	// waitForHolder registers nothing: it waits for the first Server to serve.
	for deadline := time.Now().Add(20 * time.Second); !slices.Equal(tracker.activeNodes(), []string{"nodeA"}); time.Sleep(40 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("seed=%d session=%d: first primary did not start", seed, sessionID)
		}
	}
	register(mB)

	// Continuous writing client goroutine.
	var nextSeq atomic.Int64
	var clientPaused atomic.Bool
	var ackMu sync.Mutex
	var acked []int64
	clientStop := make(chan struct{})
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		httpClient := &http.Client{Timeout: 400 * time.Millisecond}
		for {
			select {
			case <-clientStop:
				return
			default:
			}
			if clientPaused.Load() {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			seq := nextSeq.Add(1)
			payload, _ := json.Marshal(map[string]any{"seq": seq, "token": fmt.Sprintf("w-%d", seq)})
			resp, err := httpClient.Post(router.URL+"/write", "application/json", bytes.NewReader(payload))
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ackMu.Lock()
					acked = append(acked, seq)
					ackMu.Unlock()
					stats.add(func(s *chaosStats) { s.ackedWrites++ })
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	defer func() {
		close(clientStop)
		<-clientDone
	}()

	getRecords := func(m *chaosMachine) []int64 {
		httpClient := &http.Client{Timeout: 2 * time.Second}
		resp, err := httpClient.Get("http://" + m.listen + "/records")
		must(t, err)
		defer resp.Body.Close()
		var body struct {
			Rows []int64 `json:"rows"`
		}
		must(t, json.NewDecoder(resp.Body).Decode(&body))
		return body.Rows
	}

	verifyByteEqual := func(ctx context.Context, p, s *chaosMachine, term uint64) {
		clientPaused.Store(true)
		defer clientPaused.Store(false)
		httpClient := &http.Client{Timeout: 3 * time.Second}
		defer func() {
			resp, err := httpClient.Post("http://"+p.listen+"/resume-bg", "application/json", nil)
			if err == nil {
				resp.Body.Close()
			}
		}()
		// Wait briefly for any in-flight HTTP write to complete, then pause BG + checkpoint primary.
		time.Sleep(60 * time.Millisecond)
		var status Status
		var ok bool
		for range 20 {
			resp, err := httpClient.Post("http://"+p.listen+"/checkpoint?hold=1", "application/json", nil)
			if err == nil {
				if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&status) == nil && status.Generation != "" && status.PendingBytes == 0 {
					resp.Body.Close()
					ok = true
					break
				}
				resp.Body.Close()
			}
			time.Sleep(60 * time.Millisecond)
		}
		if !ok {
			t.Fatalf("seed=%d session=%d: checkpoint failed on %s", seed, sessionID, p.name)
		}
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			var prog progress
			if readLocalJSON(filepath.Join(s.work, "replica", "progress.json"), &prog) == nil &&
				prog.Head.Term == term && prog.Head.Generation == status.Generation &&
				prog.Sequence == status.Uploaded && !prog.Rebuild && prog.Applying == 0 {
				pBytes, err1 := os.ReadFile(p.dbPath)
				sBytes, err2 := os.ReadFile(filepath.Join(s.work, "replica", backup.DatabaseName))
				if err1 == nil && err2 == nil && len(pBytes) > 0 && bytes.Equal(pBytes, sBytes) {
					stats.add(func(st *chaosStats) { st.pageChecks++ })
					return
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		walInfo, _ := os.Stat(p.dbPath + "-wal")
		walSize := int64(-1)
		if walInfo != nil {
			walSize = walInfo.Size()
		}
		pInfo, _ := os.Stat(p.dbPath)
		sInfo, _ := os.Stat(filepath.Join(s.work, "replica", backup.DatabaseName))
		t.Fatalf("seed=%d session=%d: standby %s replica did not converge byte-for-byte with primary %s (term=%d gen=%s seq=%d wal=%d pSize=%v sSize=%v)",
			seed, sessionID, s.name, p.name, term, status.Generation, status.Uploaded, walSize, pInfo, sInfo)
	}

	ctx := context.Background()
	curLease, prim, stby := waitForSteady(ctx, "nodeA")

	setAuto := func(on bool) {
		if curLease.AutoFailover == on {
			return
		}
		actx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, err := Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: on})
		must(t, err)
		stats.add(func(s *chaosStats) { s.autoToggles++ })
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			if l, _, err := leases.Read(ctx); err == nil && l.AutoFailover == on {
				curLease = l
				return
			}
		}
		t.Fatalf("seed=%d session=%d: auto failover did not become %t", seed, sessionID, on)
	}
	waitBlocked := func(m *chaosMachine) {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			if record, _, err := ownerFor(m.dbPath, 0).load(); err == nil && record.Blocked != "" {
				return
			}
		}
		record, _, err := ownerFor(m.dbPath, 0).load()
		l, _, _ := leases.Read(ctx)
		t.Fatalf("seed=%d session=%d: %s was not blocked: record=%+v err=%v lease=%+v", seed, sessionID, m.name, record, err, l)
	}
	nextMachine, nextClone := 0, 0
	cloneOf := func(m *chaosMachine) *chaosMachine {
		nextClone++
		c := newMachine(fmt.Sprintf("%s~%d", m.name, nextClone), m.cfg.Node)
		c.systemd.boot.Store(1000)
		copyDisk(t, m.dir, c.dir)
		return c
	}
	// The standby leaves and another machine joins in its place.
	replaceStandby := func() {
		stby.stopDaemon()
		own, err := OpenLeaseStore(stby.cfg)
		must(t, err)
		if rng.IntN(2) == 0 {
			r2.setFault(stby.faultKey, chaosNodeFault{loseReply: true})
			time.AfterFunc(100*time.Millisecond, r2.clearFaults)
		}
		rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		outcome, err := own.Revoke(rctx)
		cancel()
		r2.clearFaults()
		if err != nil || outcome != MemberDone {
			t.Fatalf("seed=%d session=%d: standby leave: %s %v", seed, sessionID, outcome, err)
		}
		destroy(stby)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
			l, _, err := leases.Read(ctx)
			if err == nil && l.Standby == "" && !l.AutoFailover {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: auto failover stayed on without a standby: %+v", seed, sessionID, l)
			}
		}
		nextMachine++
		key := fmt.Sprintf("node%d", nextMachine)
		m := newMachine(key, key)
		must(t, m.startDaemon())
		register(m)
		stats.add(func(s *chaosStats) { s.replaced++ })
	}
	// The primary removes the standby via forget-standby; the old standby must
	// stop syncing, report ErrRemoved, and never take over.
	forgetStandby := func() {
		oldStby := stby
		fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := Control(fctx, prim.runtime, ControlRequest{Action: "forget", Node: oldStby.cfg.Node})
		cancel()
		if err != nil {
			t.Fatalf("seed=%d session=%d: forget-standby failed: %v", seed, sessionID, err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
			l, _, err := leases.Read(ctx)
			if err == nil && l.Standby == "" && !l.AutoFailover {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: forget-standby did not clear standby/auto: %+v", seed, sessionID, l)
			}
		}
		for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(40 * time.Millisecond) {
			oldStby.daemon.mu.Lock()
			reason := oldStby.daemon.reason
			oldStby.daemon.mu.Unlock()
			if reason == ErrRemoved.Error() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: forgotten standby did not report ErrRemoved (got %q)", seed, sessionID, reason)
			}
		}
		destroy(oldStby)
		nextMachine++
		key := fmt.Sprintf("node%d", nextMachine)
		m := newMachine(key, key)
		must(t, m.startDaemon())
		register(m)
		stats.add(func(s *chaosStats) { s.forgotten++ })
	}
	// A copy of the running primary must never serve.
	clonePrimary := func() {
		c := cloneOf(prim)
		must(t, c.startDaemon())
		waitBlocked(c)
		c.systemd.mu.Lock()
		servers, tunnels := c.systemd.serverStarts, c.systemd.tunnelStarts
		c.systemd.mu.Unlock()
		if tunnels != 0 {
			t.Fatalf("seed=%d session=%d: a clone of the primary published (servers=%d tunnels=%d)", seed, sessionID, servers, tunnels)
		}
		destroy(c)
		stats.add(func(s *chaosStats) { s.primaryClones++ })
	}
	// Two copies of the standby race to take over; only one may go on.
	cloneStandby := func() {
		setAuto(true)
		old := prim
		c := cloneOf(stby)
		must(t, c.startDaemon())
		time.Sleep(time.Duration(rng.IntN(300)) * time.Millisecond)
		old.powerOff()
		var winner, loser *chaosMachine
		for deadline := time.Now().Add(20 * time.Second); winner == nil; time.Sleep(40 * time.Millisecond) {
			switch active := tracker.activeNodes(); {
			case slices.Equal(active, []string{stby.name}):
				winner, loser = stby, c
			case slices.Equal(active, []string{c.name}):
				winner, loser = c, stby
			case time.Now().After(deadline):
				t.Fatalf("seed=%d session=%d: neither standby copy took over", seed, sessionID)
			}
		}
		waitBlocked(loser)
		if winner == c {
			// Keep the winner under the node's own name.
			destroy(stby)
			machinesMu.Lock()
			delete(machines, c.name)
			machinesMu.Unlock()
			c.rename(stby.name, tracker)
			machinesMu.Lock()
			machines[c.name] = c
			machinesMu.Unlock()
		} else {
			destroy(loser)
		}
		newRows := getRecords(winner)
		ackMu.Lock()
		acked = pruneAckedToPresent(acked, newRows)
		ackMu.Unlock()
		must(t, old.startDaemon())
		stats.add(func(s *chaosStats) { s.standbyClones++ })
	}
	// Restoring an older snapshot of the primary blocks it until a forced takeover.
	restoreSnapshot := func() {
		setAuto(false)
		snapshot := t.TempDir()
		copyDisk(t, prim.dir, snapshot)
		time.Sleep(3 * renewEvery)
		prim.powerOff()
		copyDisk(t, snapshot, prim.dir)
		must(t, prim.startDaemon())
		waitBlocked(prim)
		if active := tracker.activeNodes(); len(active) != 0 {
			t.Fatalf("seed=%d session=%d: a restored snapshot served: %v", seed, sessionID, active)
		}
		var prep ControlResponse
		var err error
		for attempt := 0; attempt < 5; attempt++ {
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			prep, err = Control(fctx, prim.runtime, ControlRequest{Action: "force-prepare"})
			cancel()
			if err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("seed=%d session=%d: reclaim prepare: %v", seed, sessionID, err)
		}
		fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err = Control(fctx, prim.runtime, ControlRequest{Action: "force", Token: prep.Token})
		cancel()
		if err != nil {
			t.Fatalf("seed=%d session=%d: reclaim: %v", seed, sessionID, err)
		}
		curLease, prim, stby = waitForSteady(ctx, prim.cfg.Node)
		newRows := getRecords(prim)
		ackMu.Lock()
		acked = pruneAckedToPresent(acked, newRows)
		ackMu.Unlock()
		stats.add(func(s *chaosStats) { s.restores++ })
	}

	noServerAnywhere := func(what string) {
		tracker.mu.Lock()
		connectors, servers := len(tracker.activeConnectors), len(tracker.activeServers)
		tracker.mu.Unlock()
		if connectors != 0 || servers != 0 {
			t.Fatalf("seed=%d session=%d: %s: connectors=%d servers=%d", seed, sessionID, what, connectors, servers)
		}
	}
	notBlocked := func(what string) {
		for _, m := range []*chaosMachine{prim, stby} {
			if record, _, err := ownerFor(m.dbPath, 0).load(); err != nil || record.Blocked != "" {
				t.Fatalf("seed=%d session=%d: %s: %s is blocked: %q %v", seed, sessionID, what, m.name, record.Blocked, err)
			}
		}
	}
	// After a takeover that may have lost the unsent tail, only what survived
	// is expected from then on.
	survivors := func() {
		rows := getRecords(prim)
		ackMu.Lock()
		acked = pruneAckedToPresent(acked, rows)
		ackMu.Unlock()
	}
	// The pair was rolled back elsewhere: a single Server answers while the
	// primary restarts. Neither machine may serve beside it.
	singleOnAddress := func() {
		setAuto(true)
		old, term := prim, curLease.Term
		old.powerOff()
		single.Store(true)
		must(t, old.startDaemon())
		time.Sleep(staleLease + 2*recoveryWatch)
		noServerAnywhere("beside a single Server")
		if l, _, err := leases.Read(ctx); err != nil || l.Holder != old.name || l.Term != term {
			t.Fatalf("seed=%d session=%d: the lease moved beside a single Server: %+v %v", seed, sessionID, l, err)
		}
		notBlocked("beside a single Server")
		single.Store(false)
		curLease, prim, stby = waitForSteady(ctx, "")
		survivors()
		stats.add(func(s *chaosStats) { s.singleServer++ })
	}
	// R2 is unreachable for both, long enough for the primary to stop itself.
	// Whichever sees it again first, a healthy primary keeps the role.
	r2Outage := func() {
		setAuto(true)
		old, other, term := prim, stby, curLease.Term
		r2.setFault(old.faultKey, chaosNodeFault{offline: true})
		r2.setFault(other.faultKey, chaosNodeFault{offline: true})
		time.Sleep(staleLease + recoveryWatch)
		if rng.IntN(2) == 0 {
			r2.setFault(other.faultKey, chaosNodeFault{})
			time.Sleep(recoveryWatch / 4)
		}
		r2.clearFaults()
		curLease, prim, stby = waitForSteady(ctx, old.name)
		if curLease.Term != term {
			t.Fatalf("seed=%d session=%d: an R2 outage moved the term from %d to %d", seed, sessionID, term, curLease.Term)
		}
		notBlocked("after an R2 outage")
		survivors()
		stats.add(func(s *chaosStats) { s.r2Outages++ })
	}
	// The key expires; ha r2-key puts a new one on each machine.
	keys := 0
	rotateKey := func() {
		setAuto(true)
		old, other := prim, stby
		keys++
		fresh := fmt.Sprintf("ak%d-%d", sessionID, keys)
		r2.mu.Lock()
		r2.revoked[accessKey] = true
		r2.mu.Unlock()
		time.Sleep(leaseLimit + time.Second)
		primaryFirst := rng.IntN(2) == 0
		order := []*chaosMachine{old, other}
		if !primaryFirst {
			order = []*chaosMachine{other, old}
		}
		for _, m := range order {
			setup := chaosSetup(t, m, &chaosConsole{secret: fresh}, nil)
			kctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := setup.R2Key(kctx)
			cancel()
			if err != nil {
				t.Fatalf("seed=%d session=%d: r2-key on %s: %v", seed, sessionID, m.name, err)
			}
		}
		accessKey = fresh
		var err error
		leases, err = OpenLeaseStore(makeCfg("nodeA", r2A.URL))
		must(t, err)
		holder := ""
		if primaryFirst {
			holder = old.name // the standby could not read while it was alone
		}
		curLease, prim, stby = waitForSteady(ctx, holder)
		notBlocked("after r2-key")
		survivors()
		stats.add(func(s *chaosStats) { s.keyRotations++ })
	}

	for round := 0; round < rounds; round++ {
		// Allow a few writes before switching.
		time.Sleep(80 * time.Millisecond)

		// Snapshot overlap invariant before round.
		tracker.mu.Lock()
		if tracker.connectorOverlaps > 0 || tracker.serverOverlaps > 0 {
			detail := tracker.overlapDetail
			tracker.mu.Unlock()
			t.Fatalf("seed=%d session=%d round=%d: overlap detected: %s", seed, sessionID, round, detail)
		}
		tracker.mu.Unlock()

		// Optional random auto_failover toggle before the round's switch.
		if rng.IntN(3) == 0 {
			desired := !curLease.AutoFailover
			cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, _ = Control(cctx, prim.runtime, ControlRequest{Action: "auto", Auto: desired})
			cancel()
			stats.add(func(s *chaosStats) { s.autoToggles++ })
			time.Sleep(100 * time.Millisecond)
			curLease, _, _ = leases.Read(ctx)
		}

		// Optional pre-switch fault injection on primary or standby.
		switch rng.IntN(6) {
		case 0:
			r2.setFault(prim.faultKey, chaosNodeFault{delayPut: true})
			stats.add(func(s *chaosStats) { s.r2Delayed++ })
			time.Sleep(180 * time.Millisecond)
			r2.clearFaults()
		case 1:
			r2.setFault(prim.faultKey, chaosNodeFault{loseReply: true})
			stats.add(func(s *chaosStats) { s.r2ReplyLost++ })
			time.Sleep(180 * time.Millisecond)
			r2.clearFaults()
		case 2:
			// Randomly kill standby daemon & restart it mid-sync.
			stby.stopDaemon()
			stats.add(func(s *chaosStats) { s.daemonKills++ })
			time.Sleep(100 * time.Millisecond)
			must(t, stby.startDaemon())
		case 3:
			// Randomly SIGKILL primary Server during normal operation (Daemon must recover Server + tunnel without overlap).
			if prim.systemd.killServerSIGKILL() {
				stats.add(func(s *chaosStats) { s.serverKills++ })
				curLease, prim, stby = waitForSteady(ctx, prim.name)
			}
		case 4:
			// Randomly kill & restart primary daemon while primary Server is healthy!
			prim.stopDaemon()
			stats.add(func(s *chaosStats) { s.daemonKills++ })
			time.Sleep(80 * time.Millisecond)
			must(t, prim.startDaemon())
		}

		if event := rng.IntN(13); event < 8 {
			curLease, prim, stby = waitForSteady(ctx, "")
			tracker.step(fmt.Sprintf("round %d event %d prim=%s standby=%s", round, event, prim.name, stby.name))
			[]func(){replaceStandby, forgetStandby, clonePrimary, cloneStandby, restoreSnapshot, singleOnAddress, r2Outage, rotateKey}[event]()
			curLease, prim, stby = waitForSteady(ctx, "")
			verifyByteEqual(ctx, prim, stby, curLease.Term)
		}

		// Choose switch type for this round: 0=planned, 1=auto, 2=force.
		switchKind := round % 3
		if round >= 3 {
			switchKind = rng.IntN(3)
		}

		tracker.step(fmt.Sprintf("round %d switch %d", round, switchKind))
		switch switchKind {
		case 0: // Planned handoff (zero data loss!)
			// Ensure steady primary & standby before planned handoff.
			curLease, prim, stby = waitForSteady(ctx, "")
			if rng.IntN(4) == 0 {
				// Inject brief R2 timeout during handoff -> may cancel/rollback, then retry cleanly!
				r2.setFault(prim.faultKey, chaosNodeFault{timeout: true})
				stats.add(func(s *chaosStats) { s.r2Timeouts++ })
				go func() {
					time.Sleep(250 * time.Millisecond)
					r2.clearFaults()
				}()
			}
			// Pause client right as we wait for planned handoff? NO! Keep client writing continuously
			// through the connector! Every write that gets 200 OK before/during drain MUST be in new DB!
			ackMu.Lock()
			ackedBefore := append([]int64(nil), acked...)
			ackMu.Unlock()
			_ = ackedBefore

			var handoffErr error
			for attempt := 0; attempt < 3; attempt++ {
				hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
				_, handoffErr = Control(hctx, stby.runtime, ControlRequest{Action: "takeover"})
				hcancel()
				if handoffErr == nil {
					break
				}
				r2.clearFaults()
				curLease, prim, stby = waitForSteady(ctx, "")
			}
			if handoffErr != nil {
				t.Fatalf("seed=%d session=%d round=%d: planned handoff failed: %v", seed, sessionID, round, handoffErr)
			}
			// Deliver some delayed writes now and optionally hold others across future terms!
			maxDel := 0
			if rng.IntN(2) == 0 {
				maxDel = 2
			}
			app, rej := r2.deliverDelayed(maxDel)
			stats.add(func(s *chaosStats) { s.lateApplied += app; s.late412 += rej; s.planned++ })

			oldTerm := curLease.Term
			oldHolder := prim.name
			curLease, prim, stby = waitForSteady(ctx, stby.name)
			if curLease.Term <= oldTerm || prim.name == oldHolder {
				t.Fatalf("seed=%d session=%d round=%d: planned handoff did not advance term", seed, sessionID, round)
			}
			// ZERO DATA LOSS CHECK: every write that got HTTP 200 OK MUST be in the new primary DB!
			// Pause client briefly to capture exact acked list vs DB rows without race against an in-flight write.
			clientPaused.Store(true)
			time.Sleep(60 * time.Millisecond)
			ackMu.Lock()
			mustHave := append([]int64(nil), acked...)
			ackMu.Unlock()
			rows := getRecords(prim)
			clientPaused.Store(false)
			rowSet := make(map[int64]bool, len(rows))
			for _, id := range rows {
				rowSet[id] = true
			}
			for _, id := range mustHave {
				if !rowSet[id] {
					t.Fatalf("seed=%d session=%d round=%d: PLANNED HANDOFF LOST ACKED WRITE seq=%d (new primary=%s term=%d)",
						seed, sessionID, round, id, prim.name, curLease.Term)
				}
			}

		case 1: // Auto failover
			// Ensure auto_failover is ON first.
			curLease, prim, stby = waitForSteady(ctx, "")
			if !curLease.AutoFailover {
				actx, acancel := context.WithTimeout(ctx, 3*time.Second)
				_, err := Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: true})
				acancel()
				must(t, err)
				stats.add(func(s *chaosStats) { s.autoToggles++ })
				// Wait for lease to confirm auto_failover=true.
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					if l, _, err := leases.Read(ctx); err == nil && l.AutoFailover {
						curLease = l
						break
					}
					time.Sleep(30 * time.Millisecond)
				}
			}
			// Record old primary's committed rows snapshot before fault (plus we'll check fenced DB after!).
			oldTerm := curLease.Term
			oldPrim := prim
			newTarget := stby

			// Pick an auto-failover failure mode!
			mode := rng.IntN(5)
			switch mode {
			case 0: // Primary disconnected from R2 (self-fence at 4m, standby claims at 5m)
				r2.setFault(oldPrim.faultKey, chaosNodeFault{offline: true})
				stats.add(func(s *chaosStats) { s.r2Disconnects++ })
			case 1: // Primary R2 timeout + daemon stalled (proves self-fence + systemd BindsTo works without daemon!)
				r2.setFault(oldPrim.faultKey, chaosNodeFault{timeout: true})
				oldPrim.stallDaemon(staleLease + time.Second)
				stats.add(func(s *chaosStats) { s.r2Timeouts++; s.daemonStalls++ })
			case 2: // Full primary power-off (both Daemon and Server SIGKILLed)
				oldPrim.powerOff()
				stats.add(func(s *chaosStats) { s.powerCycles++; s.serverKills++; s.daemonKills++ })
			case 3: // Server hung (SIGSTOP -> WatchdogSec SIGKILLs Server + BindsTo stops tunnel) + Daemon stopped
				oldPrim.stopDaemon()
				oldPrim.systemd.hangServer()
				stats.add(func(s *chaosStats) { s.serverHangs++; s.daemonKills++ })
			case 4: // Primary R2 delayed writes + then disconnected
				r2.setFault(oldPrim.faultKey, chaosNodeFault{delayPut: true})
				stats.add(func(s *chaosStats) { s.r2Delayed++ })
				time.Sleep(250 * time.Millisecond)
				r2.setFault(oldPrim.faultKey, chaosNodeFault{offline: true})
				stats.add(func(s *chaosStats) { s.r2Disconnects++ })
			}

			// Wait for newTarget to win lease and start serving!
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				l, _, err := leases.Read(ctx)
				if err == nil && l.Holder == newTarget.name && l.Term > oldTerm {
					active := tracker.activeNodes()
					if len(active) == 1 && active[0] == newTarget.name {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
			}
			// Deliver cross-term delayed writes (some now, some held even longer across multiple terms).
			maxDel := 0
			if rng.IntN(2) == 0 {
				maxDel = 2
			}
			app, rej := r2.deliverDelayed(maxDel)
			stats.add(func(s *chaosStats) { s.lateApplied += app; s.late412 += rej; s.autoFailover++ })

			// Capture new primary's rows right after takeover (before client adds more writes, or pause briefly).
			clientPaused.Store(true)
			time.Sleep(50 * time.Millisecond)
			newRows := getRecords(newTarget)
			// Restore old primary (clear R2 fault, restart daemon) so it retires old DB to fenced/ and becomes standby!
			r2.clearFaults()
			must(t, oldPrim.startDaemon())
			curLease, prim, stby = waitForSteady(ctx, newTarget.name)
			clientPaused.Store(false)

			// STRICT PREFIX CHECK:
			// Compare newRows against old primary's fenced DB (the exact state of old primary before retirement)!
			fencedDB := filepath.Join(oldPrim.work, "fenced", strconv.FormatUint(oldTerm, 10), "404-probe.db")
			if oldRows, err := readChaosRowsFromFile(ctx, fencedDB); err == nil {
				assertStrictPrefix(t, seed, sessionID, round, "auto", oldRows, newRows)
			}
			// Also sync acked slice to what survived in newRows (loss after un-synced tail is allowed on auto failover,
			// so subsequent planned handoffs only assert writes acknowledged after this point!).
			ackMu.Lock()
			acked = pruneAckedToPresent(acked, newRows)
			ackMu.Unlock()

		case 2: // Force takeover
			curLease, prim, stby = waitForSteady(ctx, "")
			if curLease.AutoFailover {
				actx, acancel := context.WithTimeout(ctx, 3*time.Second)
				_, err := Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: false})
				acancel()
				must(t, err)
				stats.add(func(s *chaosStats) { s.autoToggles++ })
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					if l, _, err := leases.Read(ctx); err == nil && !l.AutoFailover {
						curLease = l
						break
					}
					time.Sleep(30 * time.Millisecond)
				}
			}
			oldTerm := curLease.Term
			oldPrim := prim
			newTarget := stby

			// Randomly verify 5.1 public probe rejects force takeover while old primary is still serving!
			if rng.IntN(3) == 0 {
				r2.setFault(oldPrim.faultKey, chaosNodeFault{offline: true})
				pctx, pcancel := context.WithTimeout(ctx, 4*time.Second)
				_, err := Control(pctx, newTarget.runtime, ControlRequest{Action: "force-prepare"})
				pcancel()
				if err != nil && strings.Contains(err.Error(), "旧主机仍在线") {
					stats.add(func(s *chaosStats) { s.forceBlocked++ })
				}
				r2.clearFaults()
			}

			// Power off old primary cleanly (operator confirmed old machine is off!).
			oldPrim.powerOff()
			stats.add(func(s *chaosStats) { s.powerCycles++ })

			fctx, fcancel := context.WithTimeout(ctx, 8*time.Second)
			prep, err := Control(fctx, newTarget.runtime, ControlRequest{Action: "force-prepare"})
			fcancel()
			if err != nil {
				t.Fatalf("seed=%d session=%d round=%d: force-prepare failed: %v", seed, sessionID, round, err)
			}
			fctx2, fcancel2 := context.WithTimeout(ctx, 5*time.Second)
			_, err = Control(fctx2, newTarget.runtime, ControlRequest{Action: "force", Token: prep.Token})
			fcancel2()
			if err != nil {
				t.Fatalf("seed=%d session=%d round=%d: force takeover failed: %v", seed, sessionID, round, err)
			}
			maxDel := 0
			if rng.IntN(2) == 0 {
				maxDel = 2
			}
			app, rej := r2.deliverDelayed(maxDel)
			stats.add(func(s *chaosStats) { s.lateApplied += app; s.late412 += rej; s.forceTakeover++ })

			// Wait for newTarget to become active, capture rows, restart oldPrim, verify strict prefix!
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				active := tracker.activeNodes()
				if len(active) == 1 && active[0] == newTarget.name {
					break
				}
				time.Sleep(40 * time.Millisecond)
			}
			clientPaused.Store(true)
			time.Sleep(50 * time.Millisecond)
			newRows := getRecords(newTarget)
			must(t, oldPrim.startDaemon())
			curLease, prim, stby = waitForSteady(ctx, newTarget.name)
			clientPaused.Store(false)

			fencedDB := filepath.Join(oldPrim.work, "fenced", strconv.FormatUint(oldTerm, 10), "404-probe.db")
			if oldRows, err := readChaosRowsFromFile(ctx, fencedDB); err == nil {
				assertStrictPrefix(t, seed, sessionID, round, "force", oldRows, newRows)
			}
			ackMu.Lock()
			acked = pruneAckedToPresent(acked, newRows)
			ackMu.Unlock()
		}

		// Verify page-for-page / byte-for-byte consistency after recovery!
		verifyByteEqual(ctx, prim, stby, curLease.Term)

		// Verify zero overlap throughout the round!
		tracker.mu.Lock()
		if tracker.connectorOverlaps > 0 || tracker.serverOverlaps > 0 {
			detail := tracker.overlapDetail
			tracker.mu.Unlock()
			t.Fatalf("seed=%d session=%d round=%d: overlap detected: %s", seed, sessionID, round, detail)
		}
		tracker.mu.Unlock()

		stats.add(func(s *chaosStats) { s.rounds++ })
	}

	// Session finale: retire the cluster and verify both primary and standby
	// stop serving/syncing and report ErrRetired.
	curLease, prim, stby = waitForSteady(ctx, "")
	clientPaused.Store(true)

	// Half the sessions end with R2 gone for good instead of a retirement.
	if rng.IntN(2) == 0 {
		auto := rng.IntN(2) == 0
		setAuto(auto)
		old, other := prim, stby
		// Half the time the standby leaves too, before or after the primary.
		standbyLeaves := rng.IntN(2) == 0
		standbyFirst := standbyLeaves && rng.IntN(2) == 0
		r2.mu.Lock()
		before := string(r2.objects["ha/lease"].data)
		r2.mu.Unlock()
		var said []string
		leave := func(m *chaosMachine) (*Setup, error) {
			console := &chaosConsole{node: ShortName(other.cfg.Node)}
			setup := chaosSetup(t, m, console, func() { single.Store(true) })
			setup.R2Lost = true
			setup.Helper = func(context.Context, ...string) error { return nil }
			setup.Command = func(context.Context, string, ...string) (string, error) { return "", nil }
			lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			err := setup.Leave(lctx)
			said = console.printed
			return setup, err
		}
		// Refused on both while R2 answers.
		for _, m := range []*chaosMachine{old, other} {
			if setup, err := leave(m); !errors.Is(err, errR2Readable) || !setup.configured() {
				t.Fatalf("seed=%d session=%d: r2-lost went ahead with R2 readable on %s: %v", seed, sessionID, m.name, err)
			}
		}
		standbyLeave := func() {
			before := tracker.activeNodes()
			setup, err := leave(other)
			if err != nil || setup.configured() {
				t.Fatalf("seed=%d session=%d: r2-lost on the standby: %v", seed, sessionID, err)
			}
			if !strings.Contains(strings.Join(said, "\n"), "forget-standby") {
				t.Fatalf("seed=%d session=%d: the standby was not told what is left: %v", seed, sessionID, said)
			}
			if active := tracker.activeNodes(); fmt.Sprint(active) != fmt.Sprint(before) {
				t.Fatalf("seed=%d session=%d: the standby's leave changed who serves: %v to %v", seed, sessionID, before, active)
			}
			if state, err := other.systemd.State(ctx, serverUnitName); err != nil || !state.Stopped {
				t.Fatalf("seed=%d session=%d: the standby's Server runs after its leave: %+v %v", seed, sessionID, state, err)
			}
			stats.add(func(s *chaosStats) { s.standbyLeftWithoutR2++ })
		}
		r2.setFault(old.faultKey, chaosNodeFault{offline: true})
		r2.setFault(other.faultKey, chaosNodeFault{offline: true})
		time.Sleep(leaseLimit + time.Second)
		if standbyFirst {
			standbyLeave()
		} else if !standbyLeaves {
			other.powerOff() // the operator confirms it is off
		}
		setup, err := leave(old)
		if err != nil || setup.configured() {
			t.Fatalf("seed=%d session=%d: r2-lost: %v", seed, sessionID, err)
		}
		r2.mu.Lock()
		after := string(r2.objects["ha/lease"].data)
		r2.mu.Unlock()
		if after != before {
			t.Fatalf("seed=%d session=%d: r2-lost wrote the lease", seed, sessionID)
		}
		if standbyLeaves && !standbyFirst {
			standbyLeave()
		}
		// R2 works again. A standby that stayed in the pair comes back.
		r2.clearFaults()
		if !standbyLeaves {
			must(t, other.startDaemon())
		}
		time.Sleep(staleLease + 3*recoveryWatch)
		noServerAnywhere("after r2-lost")
		// The forced path refuses as well.
		if !standbyLeaves {
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, err = Control(fctx, other.runtime, ControlRequest{Action: "force-prepare"})
			cancel()
			if err == nil {
				t.Fatalf("seed=%d session=%d: the other machine may still force a takeover", seed, sessionID)
			}
		}
		r2.mu.Lock()
		after = string(r2.objects["ha/lease"].data)
		r2.mu.Unlock()
		if after != before {
			t.Fatalf("seed=%d session=%d: the other machine took the lease from a single Server", seed, sessionID)
		}
		stats.add(func(s *chaosStats) { s.leftWithoutR2++ })
		return
	}
	prim.stopDaemon()
	_ = prim.systemd.Stop(ctx, "cloudflared.service")
	_ = prim.systemd.Stop(ctx, "404-probe-server.service")
	ownStore, err := OpenLeaseStore(prim.cfg)
	must(t, err)
	rec, _, err := ownerFor(prim.dbPath, 0).load()
	must(t, err)
	outcome, err := ownStore.Retire(ctx, rec.owns)
	if err != nil || outcome != MemberRetired {
		t.Fatalf("seed=%d session=%d: cluster retire failed: outcome=%s err=%v", seed, sessionID, outcome, err)
	}
	must(t, prim.startDaemon())
	for _, m := range []*chaosMachine{prim, stby} {
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(40 * time.Millisecond) {
			m.daemon.mu.Lock()
			reason := m.daemon.reason
			m.daemon.mu.Unlock()
			if reason == ErrRetired.Error() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: %s did not report ErrRetired after retire (got %q)", seed, sessionID, m.name, reason)
			}
		}
	}
	if active := tracker.activeNodes(); len(active) != 0 {
		t.Fatalf("seed=%d session=%d: nodes still active after retire: %v", seed, sessionID, active)
	}
	stats.add(func(s *chaosStats) { s.retired++ })
}

// assertStrictPrefix checks that every row in newRows that existed <= max(oldRows)
// forms an exact prefix of oldRows (no gaps, no regression, no post-seal corruption).
func assertStrictPrefix(t *testing.T, seed uint64, session, round int, kind string, oldRows, newRows []int64) {
	t.Helper()
	if len(oldRows) == 0 {
		return
	}
	maxOld := oldRows[len(oldRows)-1]
	// Filter newRows to those <= maxOld (rows written before/during old term).
	var prefix []int64
	for _, id := range newRows {
		if id <= maxOld {
			prefix = append(prefix, id)
		}
	}
	if len(prefix) > len(oldRows) {
		t.Fatalf("seed=%d session=%d round=%d (%s): new DB has more old-range rows than old DB (%d > %d)",
			seed, session, round, kind, len(prefix), len(oldRows))
	}
	for i := range prefix {
		if prefix[i] != oldRows[i] {
			t.Fatalf("seed=%d session=%d round=%d (%s): prefix mismatch at idx=%d: new=%d old=%d",
				seed, session, round, kind, i, prefix[i], oldRows[i])
		}
	}
}

func pruneAckedToPresent(acked, present []int64) []int64 {
	set := make(map[int64]bool, len(present))
	for _, id := range present {
		set[id] = true
	}
	out := acked[:0]
	for _, id := range acked {
		if set[id] {
			out = append(out, id)
		}
	}
	return out
}

func TestDualDaemonChaos(t *testing.T) {
	rounds := 3
	workers := 1
	if v := os.Getenv("GM_CHAOS_ROUNDS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			rounds = parsed
		}
	}
	if v := os.Getenv("GM_CHAOS_WORKERS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			workers = parsed
		}
	}
	seed := uint64(20261222)
	if v := os.Getenv("GM_CHAOS_SEED"); v != "" {
		if parsed, err := strconv.ParseUint(v, 10, 64); err == nil {
			seed = parsed
		}
	}

	const scale = 60
	restore := applyChaosScale(scale)
	defer restore()

	// Each session is one pair from setup to leaving it, so more sessions cover
	// the endings more often; workers limits how many run at once.
	sessions := workers
	if v := os.Getenv("GM_CHAOS_SESSIONS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			sessions = parsed
		}
	}

	t.Logf("starting dual-daemon chaos test: seed=%d rounds=%d workers=%d sessions=%d scale=1/%d", seed, rounds, workers, sessions, scale)

	stats := &chaosStats{}
	perSession := rounds / sessions
	rem := rounds % sessions

	var wg sync.WaitGroup
	slots := make(chan struct{}, workers)
	for w := 0; w < sessions; w++ {
		n := perSession
		if w < rem {
			n++
		}
		if n == 0 {
			continue
		}
		wg.Add(1)
		go func(id, count int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			runChaosSession(t, id, seed, count, scale, stats)
		}(w, n)
	}
	wg.Wait()

	t.Logf("PASS dual-daemon chaos: seed=%d rounds=%d switches(planned=%d auto=%d force=%d force_blocked=%d) faults(r2_off=%d r2_to=%d r2_lost=%d r2_delay=%d late_ok=%d late_412=%d srv_kill=%d dmn_kill=%d pwr=%d dmn_stall=%d srv_hang=%d auto_toggle=%d) acked_writes=%d byte_equal_checks=%d events(standby_replaced=%d standby_forgotten=%d primary_clone=%d standby_clone=%d restored=%d retired=%d)",
		seed, stats.rounds, stats.planned, stats.autoFailover, stats.forceTakeover, stats.forceBlocked,
		stats.r2Disconnects, stats.r2Timeouts, stats.r2ReplyLost, stats.r2Delayed, stats.lateApplied, stats.late412,
		stats.serverKills, stats.daemonKills, stats.powerCycles, stats.daemonStalls, stats.serverHangs, stats.autoToggles,
		stats.ackedWrites, stats.pageChecks,
		stats.replaced, stats.forgotten, stats.primaryClones, stats.standbyClones, stats.restores, stats.retired)
	t.Logf("events(single_server=%d r2_outage=%d r2_key=%d leave_r2_lost=%d standby_r2_lost=%d)", stats.singleServer, stats.r2Outages, stats.keyRotations, stats.leftWithoutR2, stats.standbyLeftWithoutR2)
}

func (m *chaosMachine) setWallClockOffset(d time.Duration) error {
	return replaceFile(m.clockFile, []byte(strconv.FormatInt(int64(d), 10)))
}

// runNoFalsePositiveSession runs a legitimate 2-node cluster with zero clones
// under power cuts, R2 outages, reply losses, delayed writes, and wall-clock
// jumps. ANY occurrence of Blocked on either node fails the test immediately.
func runNoFalsePositiveSession(t *testing.T, sessionID int, seed uint64, rounds int, scale int, stats *chaosStats) {
	rng := rand.New(rand.NewPCG(seed, uint64(sessionID+1000)))
	baseDir, err := os.MkdirTemp("", fmt.Sprintf("gm-nofp-%d-*", sessionID))
	must(t, err)
	defer os.RemoveAll(baseDir)

	idFile := filepath.Join(baseDir, "identity.txt")
	pub, err := Keygen(idFile)
	must(t, err)

	r2 := newChaosR2()
	tracker := newOverlapTracker()
	machines := map[string]*chaosMachine{}
	var machinesMu sync.Mutex
	machine := func(key string) *chaosMachine {
		machinesMu.Lock()
		defer machinesMu.Unlock()
		return machines[key]
	}
	byNode := func(node string) *chaosMachine {
		machinesMu.Lock()
		defer machinesMu.Unlock()
		for _, m := range machines {
			if m.cfg.Node == node {
				return m
			}
		}
		return nil
	}

	var router *httptest.Server
	router = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		active := tracker.activeNodes()
		if len(active) == 0 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if len(active) > 1 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		target := machine(active[0])
		if target == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		proxyReq, err := http.NewRequestWithContext(req.Context(), req.Method, "http://"+target.listen+req.URL.RequestURI(), req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		proxyReq.Header = req.Header.Clone()
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(proxyReq)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer router.Close()

	makeCfg := func(node, endpoint string) Config {
		return Config{
			Node: node, PublicOrigin: router.URL, IdentityFile: idFile, Recipients: []string{pub},
			R2: backup.R2Config{
				Destination: backup.Destination{Endpoint: endpoint, Bucket: "bucket", Prefix: "nofp"},
				Credentials: backup.Credentials{AccessKey: "k", SecretKey: "s"},
			},
		}
	}

	var servers []*httptest.Server
	defer func() {
		for _, s := range servers {
			s.Close()
		}
	}()
	newMachine := func(key, node string) *chaosMachine {
		ep := httptest.NewServer(r2.handlerFor(key))
		servers = append(servers, ep)
		m := newChaosMachine(t, key, baseDir, makeCfg(node, ep.URL), scale, tracker)
		m.faultKey = key
		machinesMu.Lock()
		machines[key] = m
		machinesMu.Unlock()
		return m
	}
	defer func() {
		machinesMu.Lock()
		all := slices.Collect(maps.Values(machines))
		machinesMu.Unlock()
		for _, m := range all {
			m.powerOff()
		}
	}()

	mA := newMachine("nodeA", "nodeA")
	mB := newMachine("nodeB", "nodeB")

	initStore, err := storage.OpenHA(context.Background(), mA.dbPath)
	must(t, err)
	must(t, ensureChaosTable(context.Background(), initStore))
	must(t, initStore.Close())
	must(t, WriteDatabaseTerm(mA.dbPath, 1))

	obsServer := httptest.NewServer(r2.handlerFor("observer"))
	defer obsServer.Close()
	leases, err := OpenLeaseStore(makeCfg("nodeA", obsServer.URL))
	must(t, err)
	must(t, leases.Create(context.Background(), fixtureVersion, storage.SupportedSchemaVersion(), false, time.Now()))

	must(t, mA.startDaemon())
	must(t, mB.startDaemon())

	assertNoBlocked := func(round int, phase string) {
		machinesMu.Lock()
		all := slices.Collect(maps.Values(machines))
		machinesMu.Unlock()
		for _, m := range all {
			record, found, err := ownerFor(m.dbPath, 0).load()
			if err == nil && found && record.Blocked != "" {
				t.Fatalf("FALSE POSITIVE BLOCKED! seed=%d session=%d round=%d phase=%s machine=%s record=%+v",
					seed, sessionID, round, phase, m.name, record)
			}
			if m.daemon != nil {
				m.daemon.mu.Lock()
				reason := m.daemon.reason
				m.daemon.mu.Unlock()
				if reason == ErrDuplicate.Error() || reason == ErrDatabaseOld.Error() {
					t.Fatalf("FALSE POSITIVE REASON! seed=%d session=%d round=%d phase=%s machine=%s reason=%q",
						seed, sessionID, round, phase, m.name, reason)
				}
			}
		}
	}

	register := func(m *chaosMachine) {
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := Control(rctx, m.runtime, ControlRequest{Action: "register"})
			cancel()
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed=%d session=%d: %s did not register: %v", seed, sessionID, m.name, err)
			}
		}
	}

	waitForSteady := func(ctx context.Context, round int) (Lease, *chaosMachine, *chaosMachine) {
		for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			assertNoBlocked(round, "waiting-steady")
			l, _, err := leases.Read(ctx)
			if err == nil {
				p, s := byNode(l.Holder), byNode(l.Standby)
				active := tracker.activeNodes()
				if p != nil && s != nil && len(active) == 1 && active[0] == p.name {
					var prog progress
					if readLocalJSON(filepath.Join(s.work, "replica", "progress.json"), &prog) == nil &&
						prog.Head.Term == l.Term && !prog.Rebuild && prog.Head.Generation != "" {
						return l, p, s
					}
				}
			}
		}
		assertNoBlocked(round, "steady-timeout")
		l, _, _ := leases.Read(ctx)
		t.Fatalf("seed=%d session=%d round=%d: did not converge (lease=%+v active=%v)", seed, sessionID, round, l, tracker.activeNodes())
		return Lease{}, nil, nil
	}

	for deadline := time.Now().Add(20 * time.Second); !slices.Equal(tracker.activeNodes(), []string{"nodeA"}); time.Sleep(40 * time.Millisecond) {
		assertNoBlocked(-1, "initial-start")
		if time.Now().After(deadline) {
			t.Fatalf("seed=%d session=%d: initial primary did not start", seed, sessionID)
		}
	}
	register(mB)

	// Continuous writer goroutine.
	var nextSeq atomic.Int64
	writerCtx, stopWriter := context.WithCancel(context.Background())
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		client := &http.Client{Timeout: 800 * time.Millisecond}
		for writerCtx.Err() == nil {
			seq := nextSeq.Add(1)
			payload, _ := json.Marshal(map[string]any{"seq": seq, "token": fmt.Sprintf("nf-%d", seq)})
			req, _ := http.NewRequestWithContext(writerCtx, http.MethodPost, router.URL+"/write", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					stats.add(func(s *chaosStats) { s.ackedWrites++ })
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()
	defer func() {
		stopWriter()
		writerWG.Wait()
	}()

	ctx := context.Background()
	curLease, prim, stby := waitForSteady(ctx, -1)

	for round := 0; round < rounds; round++ {
		time.Sleep(50 * time.Millisecond)
		assertNoBlocked(round, "start")

		// Pick a legitimate non-clone fault scenario.
		switch rng.IntN(9) {
		case 0: // Primary power cut + reboot (triggers 45s cold-start observation!)
			if curLease.AutoFailover {
				actx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_, _ = Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: false})
				cancel()
				stats.add(func(s *chaosStats) { s.autoToggles++ })
				time.Sleep(120 * time.Millisecond)
			}
			prim.powerOff()
			stats.add(func(s *chaosStats) { s.powerCycles++ })
			time.Sleep(time.Duration(100+rng.IntN(200)) * time.Millisecond)
			must(t, prim.startDaemon())
		case 1: // Prolonged R2 outage with AutoFailover=false -> R2 recovers (must stay primary, zero Blocked!)
			if curLease.AutoFailover {
				actx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_, _ = Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: false})
				cancel()
				stats.add(func(s *chaosStats) { s.autoToggles++ })
				time.Sleep(120 * time.Millisecond)
			}
			r2.setFault(prim.faultKey, chaosNodeFault{offline: true})
			stats.add(func(s *chaosStats) { s.r2Disconnects++ })
			time.Sleep(leaseLimit + 200*time.Millisecond)
			r2.clearFaults()
		case 2: // Prolonged R2 outage with AutoFailover=true -> self-fence + standby auto-takes over -> old primary recovers!
			if !curLease.AutoFailover {
				actx, cancel := context.WithTimeout(ctx, 3*time.Second)
				_, _ = Control(actx, prim.runtime, ControlRequest{Action: "auto", Auto: true})
				cancel()
				stats.add(func(s *chaosStats) { s.autoToggles++ })
				time.Sleep(120 * time.Millisecond)
			}
			r2.setFault(prim.faultKey, chaosNodeFault{offline: true})
			stats.add(func(s *chaosStats) { s.r2Disconnects++; s.autoFailover++ })
			oldPrim := prim
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
				if l, _, err := leases.Read(ctx); err == nil && l.Holder != oldPrim.cfg.Node {
					break
				}
			}
			r2.clearFaults()
		case 3: // R2 reply loss + delayed PUTs + Server SIGKILL + Daemon restart!
			r2.setFault(prim.faultKey, chaosNodeFault{loseReply: true})
			stats.add(func(s *chaosStats) { s.r2ReplyLost++ })
			time.Sleep(220 * time.Millisecond)
			r2.setFault(prim.faultKey, chaosNodeFault{delayPut: true})
			stats.add(func(s *chaosStats) { s.r2Delayed++ })
			time.Sleep(180 * time.Millisecond)
			if rng.IntN(2) == 0 {
				prim.systemd.killServerSIGKILL()
				stats.add(func(s *chaosStats) { s.serverKills++ })
			} else {
				prim.stopDaemon()
				stats.add(func(s *chaosStats) { s.daemonKills++ })
				time.Sleep(80 * time.Millisecond)
				must(t, prim.startDaemon())
			}
			r2.clearFaults()
			app, rej := r2.deliverDelayed(0)
			stats.add(func(s *chaosStats) { s.lateApplied += app; s.late412 += rej })
		case 4: // Wall-clock jump backward or forward (±20m..±2h) on primary and/or standby!
			jump := time.Duration(20+rng.IntN(100)) * time.Minute
			if rng.IntN(2) == 0 {
				jump = -jump
			}
			must(t, prim.setWallClockOffset(jump))
			if rng.IntN(2) == 0 {
				must(t, stby.setWallClockOffset(-jump))
			}
			stats.add(func(s *chaosStats) { s.clockJumps++ })
			time.Sleep(300 * time.Millisecond)
			// Return clocks to normal so RenewedAt stays fresh for subsequent planned handoffs.
			must(t, prim.setWallClockOffset(0))
			must(t, stby.setWallClockOffset(0))
		case 5: // Planned handoff under R2 timeout/reply-loss faults!
			if rng.IntN(2) == 0 {
				r2.setFault(prim.faultKey, chaosNodeFault{timeout: true})
				stats.add(func(s *chaosStats) { s.r2Timeouts++ })
				go func() {
					time.Sleep(200 * time.Millisecond)
					r2.clearFaults()
				}()
			}
			hctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			_, err := Control(hctx, stby.runtime, ControlRequest{Action: "takeover"})
			cancel()
			r2.clearFaults()
			if err == nil {
				stats.add(func(s *chaosStats) { s.planned++ })
			}
		case 6: // Standby power cut + revoke + re-register while primary is renewing with reply loss!
			r2.setFault(prim.faultKey, chaosNodeFault{loseReply: true})
			stats.add(func(s *chaosStats) { s.r2ReplyLost++ })
			stby.powerOff()
			stats.add(func(s *chaosStats) { s.powerCycles++ })
			own, err := OpenLeaseStore(stby.cfg)
			must(t, err)
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, _ = own.Revoke(rctx)
			cancel()
			r2.clearFaults()
			must(t, stby.startDaemon())
			register(stby)
			stats.add(func(s *chaosStats) { s.replaced++ })
		case 7: // Both machines lose power simultaneously and reboot together!
			prim.powerOff()
			stby.powerOff()
			stats.add(func(s *chaosStats) { s.powerCycles += 2 })
			time.Sleep(150 * time.Millisecond)
			must(t, prim.startDaemon())
			must(t, stby.startDaemon())
		case 8: // Both machines experience full R2 outage simultaneously, then R2 returns!
			r2.setFault(prim.faultKey, chaosNodeFault{offline: true})
			r2.setFault(stby.faultKey, chaosNodeFault{offline: true})
			stats.add(func(s *chaosStats) { s.r2Disconnects += 2 })
			time.Sleep(leaseLimit + 150*time.Millisecond)
			r2.clearFaults()
		}

		// Deliver any remaining delayed PUTs and wait for clean steady state.
		app, rej := r2.deliverDelayed(0)
		stats.add(func(s *chaosStats) { s.lateApplied += app; s.late412 += rej })
		curLease, prim, stby = waitForSteady(ctx, round)
		assertNoBlocked(round, "end")

		tracker.mu.Lock()
		if tracker.connectorOverlaps > 0 || tracker.serverOverlaps > 0 {
			detail := tracker.overlapDetail
			tracker.mu.Unlock()
			t.Fatalf("seed=%d session=%d round=%d: overlap detected: %s", seed, sessionID, round, detail)
		}
		tracker.mu.Unlock()

		stats.add(func(s *chaosStats) { s.rounds++ })
	}
}

func TestDualDaemonNoFalsePositiveBlocked(t *testing.T) {
	rounds := 3
	workers := 1
	if v := os.Getenv("GM_NOFP_ROUNDS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			rounds = parsed
		}
	}
	if v := os.Getenv("GM_NOFP_WORKERS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			workers = parsed
		}
	}
	seed := uint64(20261223)
	if v := os.Getenv("GM_NOFP_SEED"); v != "" {
		if parsed, err := strconv.ParseUint(v, 10, 64); err == nil {
			seed = parsed
		}
	}

	const scale = 60
	restore := applyChaosScale(scale)
	defer restore()

	t.Logf("starting zero-false-positive chaos test: seed=%d rounds=%d workers=%d scale=1/%d", seed, rounds, workers, scale)
	stats := &chaosStats{}
	perWorker := rounds / workers
	rem := rounds % workers

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		n := perWorker
		if w < rem {
			n++
		}
		if n == 0 {
			continue
		}
		wg.Add(1)
		go func(id, count int) {
			defer wg.Done()
			runNoFalsePositiveSession(t, id, seed, count, scale, stats)
		}(w, n)
	}
	wg.Wait()

	t.Logf("PASS zero-false-positive chaos: seed=%d rounds=%d blocked=0 faults(pwr=%d r2_off=%d r2_to=%d r2_lost=%d r2_delay=%d late_ok=%d late_412=%d clk_jump=%d srv_kill=%d dmn_kill=%d planned=%d auto=%d revoke_reg=%d auto_toggle=%d) acked_writes=%d",
		seed, stats.rounds, stats.powerCycles, stats.r2Disconnects, stats.r2Timeouts, stats.r2ReplyLost,
		stats.r2Delayed, stats.lateApplied, stats.late412, stats.clockJumps, stats.serverKills, stats.daemonKills,
		stats.planned, stats.autoFailover, stats.replaced, stats.autoToggles, stats.ackedWrites)
}
