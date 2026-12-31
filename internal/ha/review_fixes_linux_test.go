package ha

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

type slowReadStore struct {
	objectStore
	onRead func()
}

func (s slowReadStore) Get(ctx context.Context, key string) (io.ReadCloser, http.Header, error) {
	if s.onRead != nil && key == "lease" {
		s.onRead()
	}
	return s.objectStore.Get(ctx, key)
}

func TestETagFirstSeenUsesPostReadAndThresholdUsesPreRead(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()

	var boot atomic.Int64
	boot.Store(int64(time.Hour))
	clock := clockAt(&boot)
	p.now = func() time.Time {
		now, _ := clock()
		return now.wall
	}
	must(t, p.publish(f.ctx))
	a, _ := fixtureAuthority(t, f, true, &boot)
	_ = a

	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	bdb := filepath.Join(f.dir, "b.db")
	f.replica.PublicOrigin = "http://127.0.0.1:1"
	services := &promotionServices{units: make(map[string]bool), start: func(string) error { return nil }}
	d, err := NewDaemon(DaemonOptions{
		Config: f.replica, Version: fixtureVersion, Database: bdb, Runtime: runtime,
		Work: filepath.Join(f.dir, "b-work"), Services: services, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return nil },
		Retire:  func(context.Context, uint64) error { return nil },
	})
	must(t, err)
	defer d.stopReplica()

	// Each lease GET advances virtual boot time by 10 seconds to simulate a slow R2 read.
	d.leases.objects = slowReadStore{
		objectStore: d.leases.objects,
		onRead:      func() { boot.Add(int64(10 * time.Second)) },
	}
	d.now = clock

	// Initial read starts at 1h00m00s and finishes at 1h00m10s.
	// firstSeen MUST be recorded at post-read (1h00m10s), NOT pre-read (1h00m00s).
	_ = d.step(f.ctx)
	if d.firstSeen != time.Hour+10*time.Second {
		t.Fatalf("firstSeen = %v, want %v (post-read time)", d.firstSeen, time.Hour+10*time.Second)
	}

	// Advance to 1h05m05s (5s shy of 5m after firstSeen=1h00m10s).
	// Even though the read ends at 1h05m15s (> firstSeen + 5m), canAutoClaim MUST use pre-read (1h05m05s) and NOT claim!
	boot.Store(int64(time.Hour + 5*time.Minute + 5*time.Second))
	err = d.step(f.ctx)
	if err == nil || !strings.Contains(err.Error(), "五分钟") {
		t.Fatalf("claimed too early across slow read: %v", err)
	}
	l, _, err := d.leases.Read(f.ctx)
	must(t, err)
	if l.Holder != f.primary.Node {
		t.Fatalf("lease holder changed early: %+v", l)
	}

	// Advance to 1h05m10s (pre-read is now exactly firstSeen + 5m). Claim MUST succeed now.
	boot.Store(int64(time.Hour + 5*time.Minute + 10*time.Second))
	must(t, d.step(f.ctx))
	l, _, err = d.leases.Read(f.ctx)
	must(t, err)
	if l.Holder != f.replica.Node || l.Term != 2 {
		t.Fatalf("expected claim after full 5m pre-read elapsed, got %+v", l)
	}
}

func TestPromotionJSONFailedClaimCleanedAndPlannedOverridesAndStopsReadingEvents(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	must(t, writeTest(f.ctx, store, 1))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	_, err = store.CheckpointWAL(f.ctx)
	must(t, err)

	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, true, &offset)
	l, staleETag, err := leases.Read(f.ctx)
	must(t, err)

	// Advance lease ETag so claim with staleETag fails with 412.
	must(t, a.renew(f.ctx))

	// Public origin returns 200 OK; planned handoff MUST NOT probe it!
	ping200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"term":1}`))
	}))
	defer ping200.Close()

	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	work := filepath.Join(f.dir, "b-work")
	bdb := filepath.Join(f.dir, "b.db")
	f.replica.PublicOrigin = ping200.URL
	var b *Authority
	services := &promotionServices{units: make(map[string]bool)}
	services.start = func(unit string) error {
		if unit == "404-probe-server.service" {
			b, err = StartAuthority(f.ctx, f.replica, bdb, runtime, fixtureVersion, p.schema)
			if err != nil {
				return err
			}
			t.Cleanup(b.Close)
			return b.MarkServing()
		}
		return nil
	}
	d, err := NewDaemon(DaemonOptions{
		Config: f.replica, Version: fixtureVersion, Database: bdb, Runtime: runtime,
		Work: work, Services: services, Logger: slog.Default(),
		Install: func(_ context.Context, db, _ string, _ uint64) error {
			data, err := os.ReadFile(db)
			if err != nil {
				return err
			}
			return os.WriteFile(bdb, data, 0600)
		},
		Retire: func(context.Context, uint64) error { return nil },
	})
	must(t, err)
	defer d.stopReplica()

	// Part 1: Failed claim (412) MUST delete promotion.json.
	err = d.claim(f.ctx, l, staleETag, "auto")
	if !errors.Is(err, backup.ErrObjectPrecondition) {
		t.Fatalf("expected 412 on stale claim, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(work, "promotion.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("promotion.json survived 412 claim failure: %v", statErr)
	}

	// Part 2: Even if a stale "auto" promotion.json for term 2 was left on disk
	// (e.g. from an earlier timed-out claim), planned handoff (l.Released != nil)
	// MUST overwrite it as "manual", skip the publicServing probe, and record kind="manual".
	must(t, d.writePromotion(promotion{Term: 2, From: f.primary.Node, Kind: "auto", FromAt: time.Now().Add(-10 * time.Minute).UTC()}))
	pos := p.Status()
	drainAt := time.Now().UTC().Truncate(time.Second)
	must(t, a.PauseServing())
	err = a.submit(mutation{ctx: f.ctx, request: handoff{To: f.replica.Node}, pos: &Position{pos.Generation, pos.Uploaded, drainAt}})
	if !errors.Is(err, ErrFenced) {
		t.Fatalf("planned transfer: %v", err)
	}
	must(t, d.step(f.ctx))
	if !services.units["cloudflared.service"] {
		t.Fatal("planned handoff did not start tunnel (may have probed publicServing due to stale promotion.json)")
	}
	entries, _, err := leases.events(f.ctx)
	must(t, err)
	if len(entries) != 1 || entries[0].Kind != "manual" || entries[0].Reason != "planned" {
		t.Fatalf("expected manual/planned event, got %+v", entries)
	}

	// Part 3: Subsequent primary steps MUST NOT keep reading R2 "events".
	// The new primary's Server reads them once in the background for its
	// dashboard; let that finish before counting.
	for deadline := time.Now().Add(30 * time.Second); b.dashboard.Load() == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the new primary never refreshed its dashboard")
		}
	}
	f.r2.mu.Lock()
	beforeGets := f.r2.gets["test/events"]
	f.r2.mu.Unlock()
	for range 5 {
		must(t, d.step(f.ctx))
	}
	f.r2.mu.Lock()
	afterGets := f.r2.gets["test/events"]
	f.r2.mu.Unlock()
	if afterGets != beforeGets {
		t.Fatalf("primary kept reading events after recording promotion: gets %d -> %d", beforeGets, afterGets)
	}
}

func TestManualHandoffDetectsCancellationImmediately(t *testing.T) {
	origPoll, origLimit := handoffWaitPoll, handoffWaitLimit
	handoffWaitPoll = 20 * time.Millisecond
	handoffWaitLimit = 10 * time.Second
	t.Cleanup(func() {
		handoffWaitPoll = origPoll
		handoffWaitLimit = origLimit
	})

	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))

	var offset atomic.Int64
	_, leases := fixtureAuthority(t, f, false, &offset)

	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	f.replica.PublicOrigin = "http://127.0.0.1:1"
	services := &promotionServices{units: make(map[string]bool), start: func(string) error { return nil }}
	d, err := NewDaemon(DaemonOptions{
		Config: f.replica, Version: fixtureVersion, Database: filepath.Join(f.dir, "b.db"),
		Runtime: runtime, Work: filepath.Join(f.dir, "b-work"), Services: services, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return nil },
		Retire:  func(context.Context, uint64) error { return nil },
	})
	must(t, err)
	defer d.stopReplica()

	// Catch up replica first so manual() passes lag/ready checks.
	_, err = d.preparedReplica(f.ctx, Lease{Holder: f.primary.Node, Term: 1, Version: fixtureVersion, Schema: storage.SupportedSchemaVersion()})
	must(t, err)

	// Simulate primary keeping handoff for 120ms ("just written, not yet processed")
	// and then deleting handoff (primary rolled back and cancelled).
	go func() {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			var h handoff
			etag, err := leases.read(f.ctx, "handoff", &h)
			if err == nil {
				time.Sleep(120 * time.Millisecond)
				_ = leases.objects.Delete(f.ctx, "handoff", etag)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	started := time.Now()
	_, err = d.manual(f.ctx)
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "当班机取消了交接") {
		t.Fatalf("expected immediate cancellation error, got %v (elapsed %v)", err, elapsed)
	}
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("unexpected cancellation detection latency: %v", elapsed)
	}
}

func TestDaemonWatchdogStopsWhenStuckAndFeedsDuringLongTask(t *testing.T) {
	origTick, origBeat, origNotify := daemonWatchdogTick, daemonBeatLimit, notifySystemdFunc
	daemonWatchdogTick = 15 * time.Millisecond
	daemonBeatLimit = 60 * time.Millisecond
	var kicks atomic.Int32
	notifySystemdFunc = func(msg string) error {
		if msg == "WATCHDOG=1" {
			kicks.Add(1)
		}
		return nil
	}
	t.Cleanup(func() {
		daemonWatchdogTick = origTick
		daemonBeatLimit = origBeat
		notifySystemdFunc = origNotify
	})

	f := newFixture(t)
	f.replica.PublicOrigin = "http://127.0.0.1:1"
	d, err := NewDaemon(DaemonOptions{
		Config: f.replica, Version: fixtureVersion, Database: filepath.Join(f.dir, "b.db"),
		Runtime: filepath.Join(f.dir, "run"), Work: filepath.Join(f.dir, "work"),
		Services: &promotionServices{units: make(map[string]bool), start: func(string) error { return nil }},
		Logger:   slog.Default(),
		Install:  func(context.Context, string, string, uint64) error { return nil },
		Retire:   func(context.Context, uint64) error { return nil },
	})
	must(t, err)

	// Healthy initially.
	d.beat()
	if !d.watchdogHealthy() {
		t.Fatal("fresh daemon should be watchdog-healthy")
	}

	// Simulate main loop stuck beyond daemonBeatLimit without a long task.
	time.Sleep(80 * time.Millisecond)
	if d.watchdogHealthy() {
		t.Fatal("stuck main loop should fail watchdog health check")
	}

	// Entering a long task restores watchdog health for its budget.
	done := d.enterLongTask(300 * time.Millisecond)
	time.Sleep(80 * time.Millisecond)
	if !d.watchdogHealthy() {
		t.Fatal("active long task should keep watchdog healthy")
	}
	done()
	if !d.watchdogHealthy() {
		t.Fatal("leaving long task should refresh beat")
	}
}

func TestRuntimeDirRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	must(t, os.Mkdir(target, 0700))
	link := filepath.Join(dir, "runtime-link")
	must(t, os.Symlink(target, link))
	if err := ensureRuntimeDir(link, -1); err == nil {
		t.Fatal("ensureRuntimeDir accepted a symlink")
	}
	fresh := filepath.Join(dir, "runtime-dir")
	must(t, ensureRuntimeDir(fresh, -1))
	info, err := os.Lstat(fresh)
	must(t, err)
	if info.Mode().Perm() != 0755 {
		t.Fatalf("runtime dir mode = %o, want 0755", info.Mode().Perm())
	}
}

func TestDaemonPrimaryStopsOnExpiredPrimaryJSONAndSurvivesRestartR2Blip(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	offset.Store(int64(time.Hour))
	a, _ := fixtureAuthority(t, f, true, &offset)
	defer a.Close()

	runtime := filepath.Join(f.dir, "run")
	must(t, os.Mkdir(runtime, 0700))
	db := filepath.Join(f.dir, "primary.db")
	must(t, WriteDatabaseTerm(db, 1))
	must(t, writeLocalJSON(filepath.Join(runtime, "primary.json"), PrimaryState{
		Term: 1, Counter: 1, LastBootNS: int64(time.Hour), Auto: true, Armed: true, Serving: true,
	}))
	f.primary.PublicOrigin = "http://127.0.0.1:1"
	services := &promotionServices{
		units: map[string]bool{"404-probe-server.service": true, "cloudflared.service": true},
		start: func(string) error { return nil },
	}
	d, err := NewDaemon(DaemonOptions{
		Config: f.primary, Version: fixtureVersion, Database: db, Runtime: runtime,
		Work: filepath.Join(f.dir, "work"), Services: services, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return nil },
		Retire:  func(context.Context, uint64) error { return nil },
	})
	must(t, err)
	d.now = clockAt(&offset)

	// 1. Daemon just restarted (d.last.Holder == ""), R2 briefly offline, primary.json is fresh:
	// MUST NOT stop healthy running Server/tunnel.
	f.r2.mu.Lock()
	f.r2.offline = true
	f.r2.mu.Unlock()
	err = d.step(f.ctx)
	if !errors.Is(err, ErrLeaseOffline) {
		t.Fatalf("expected ErrLeaseOffline, got %v", err)
	}
	if !services.units["404-probe-server.service"] || !services.units["cloudflared.service"] {
		t.Fatal("daemon killed healthy primary during brief R2 blip on daemon restart")
	}

	// 2. R2 comes back online, but primary.json is >= 4 minutes stale while Armed:
	// Daemon MUST stop both units even though R2 lease still shows self.
	f.r2.mu.Lock()
	f.r2.offline = false
	f.r2.mu.Unlock()
	offset.Store(int64(time.Hour + leaseLimit))
	err = d.step(f.ctx)
	if !errors.Is(err, ErrFenced) {
		t.Fatalf("expected ErrFenced when primary.json expired, got %v", err)
	}
	if services.units["404-probe-server.service"] || services.units["cloudflared.service"] {
		t.Fatal("daemon failed to stop units when primary.json showed lease expired")
	}
}

func TestSetAutoReturnsPendingWhenCallerCancelsAfterAcceptance(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, false, &offset)
	f.r2.delayNextPut("test/lease")

	shortCtx, cancel := context.WithTimeout(f.ctx, 80*time.Millisecond)
	defer cancel()
	err := a.SetAuto(shortCtx, true)
	if !errors.Is(err, ErrPending) {
		t.Fatalf("expected ErrPending after acceptance + caller cancel, got %v", err)
	}
	if code := f.r2.finishDelayedPut(t); code != http.StatusOK {
		t.Fatalf("finishDelayedPut = %d", code)
	}
	if view := a.Dashboard(); !view.AutoFailover {
		data, _ := json.Marshal(view)
		t.Fatalf("accepted desired auto_failover not reflected: %s", data)
	}
}
