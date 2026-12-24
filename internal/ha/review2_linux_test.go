package ha

// Regressions for the second review round of the primary/standby feature.

import (
	"bytes"
	"context"
	"database/sql"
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

// publicAddress is the public URL, answering as whoever serves it.
type publicAddress struct {
	answer atomic.Value // "nobody", "single", or a term
	url    string
}

func newPublicAddress(t *testing.T, answer string) *publicAddress {
	t.Helper()
	p := &publicAddress{}
	p.answer.Store(answer)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch answer := p.answer.Load().(string); answer {
		case "nobody":
			w.WriteHeader(statusNoConnector)
		case "single":
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte(`{"term":` + answer + `}`))
		}
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

// holder is a primary that still holds the lease, with both services stopped.
func holder(t *testing.T, f fixture, origin string, served bool, term uint64) (*Daemon, *promotionServices) {
	t.Helper()
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	must(t, leases.Create(f.ctx, fixtureVersion, storage.SupportedSchemaVersion(), false, time.Now()))
	l, etag, err := leases.Read(f.ctx)
	must(t, err)
	instance, err := bootInstance()
	must(t, err)
	record := ownerRecord{Term: term, Instance: instance}
	l.Term = term
	l.OwnerToken = record.next(l, etag, term)
	record.Served = served
	l.Counter++
	must(t, ownerFor(f.db, 0).save(record))
	must(t, leases.writeLease(f.ctx, etag, l))
	must(t, WriteDatabaseTerm(f.db, term))
	f.primary.PublicOrigin = origin
	runtime := filepath.Join(f.dir, "run")
	must(t, os.MkdirAll(runtime, 0700))
	services := &promotionServices{units: map[string]bool{}}
	services.start = func(unit string) error {
		if unit == serverUnitName {
			return os.WriteFile(serveMarker(runtime), nil, 0600)
		}
		return nil
	}
	d, err := NewDaemon(DaemonOptions{Config: f.primary, Version: fixtureVersion, Database: f.db, Runtime: runtime,
		Work: filepath.Join(f.dir, "work"), Services: services, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return errors.New("unexpected install") },
		Retire:  func(context.Context, uint64) error { return errors.New("unexpected retire") }})
	must(t, err)
	return d, services
}

func blocked(t *testing.T, database string) string {
	t.Helper()
	record, _, err := ownerFor(database, 0).load()
	must(t, err)
	return record.Blocked
}

// A pair never joins a single Server, and comes back once that one is gone.
func TestSingleServerOnTheAddressKeepsThePrimaryOut(t *testing.T) {
	for _, served := range []bool{true, false} {
		public := newPublicAddress(t, "single")
		f := newFixture(t)
		d, services := holder(t, f, public.url, served, 2)
		for range 3 {
			if err := d.step(f.ctx); !errors.Is(err, ErrAlone) {
				t.Fatalf("served=%v: %v", served, err)
			}
		}
		if len(services.units) != 0 || blocked(t, f.db) != "" {
			t.Fatalf("served=%v: units %v blocked %q", served, services.units, blocked(t, f.db))
		}
		public.answer.Store("nobody")
		must(t, d.step(f.ctx))
		if !services.units[serverUnitName] || !services.units[tunnelUnitName] {
			t.Fatalf("served=%v: %v", served, services.units)
		}
		// The same holds for the connector alone.
		delete(services.units, tunnelUnitName)
		public.answer.Store("single")
		if err := d.step(f.ctx); !errors.Is(err, ErrAlone) || services.units[tunnelUnitName] {
			t.Fatalf("served=%v connector: %v %v", served, err, services.units)
		}
	}
}

// Only the current term proves a second copy; an older one is a primary that
// has not stopped yet.
func TestOlderTermOnTheAddressOnlyDelays(t *testing.T) {
	public := newPublicAddress(t, "1")
	f := newFixture(t)
	d, services := holder(t, f, public.url, true, 2)
	for range 3 {
		if err := d.step(f.ctx); !errors.Is(err, errOldOnline) {
			t.Fatal(err)
		}
	}
	if len(services.units) != 0 || blocked(t, f.db) != "" {
		t.Fatalf("units %v blocked %q", services.units, blocked(t, f.db))
	}
	public.answer.Store("nobody")
	must(t, d.step(f.ctx))
	if !services.units[serverUnitName] || !services.units[tunnelUnitName] {
		t.Fatalf("%v", services.units)
	}

	public = newPublicAddress(t, "2")
	f = newFixture(t)
	d, services = holder(t, f, public.url, true, 2)
	if err := d.step(f.ctx); !errors.Is(err, ErrDuplicate) {
		t.Fatal(err)
	}
	public.answer.Store("nobody")
	if err := d.step(f.ctx); !errors.Is(err, ErrDuplicate) || len(services.units) != 0 || blocked(t, f.db) == "" {
		t.Fatalf("the same term must stay blocked: %v %v", err, services.units)
	}
}

// Deleting the last reporting device, or a corrected clock, is not old data.
func TestNewestReportMayGoBackwardsAcrossARestart(t *testing.T) {
	now := time.Now().UnixMilli()
	for name, step := range map[string]struct{ before, after int64 }{
		"deleted-last-active-device": {now, now - time.Hour.Milliseconds()},
		"clock-was-ahead":            {now + 3*time.Hour.Milliseconds(), now},
	} {
		for _, stop := range []string{"renewal", "shutdown"} {
			t.Run(name+"/"+stop, func(t *testing.T) {
				f := newFixture(t)
				var offset atomic.Int64
				a, _ := fixtureAuthority(t, f, false, &offset)
				seen := step.before
				latest := func(context.Context) (int64, error) { return seen, nil }
				must(t, a.WatchDatabase(f.ctx, latest))
				must(t, a.Confirm(f.ctx))
				seen = step.after
				if stop == "renewal" {
					must(t, a.Confirm(f.ctx))
				} else {
					a.SaveAgentSeen()
				}
				a.Close()
				again, err := restartAuthority(f, f.dir, f.db)
				must(t, err)
				defer again.Close()
				must(t, again.WatchDatabase(f.ctx, latest))
				if blocked(t, f.db) != "" {
					t.Fatal("blocked")
				}
			})
		}
	}
}

// replicating is a primary with a database larger than one staging request,
// whose clock the test moves.
func replicating(t *testing.T, megabytes int) (fixture, *storage.Store, *Primary, *time.Duration) {
	t.Helper()
	f := newFixture(t)
	store, p := f.start()
	t.Cleanup(func() { _ = store.Close() })
	skew := new(time.Duration)
	p.now = func() time.Time { return time.Now().Add(*skew) }
	must(t, store.WithWALWriter(f.ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(f.ctx, "INSERT INTO ha_test VALUES(100000, zeroblob(?))", megabytes<<20)
		return err
	}))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	return f, store, p, skew
}

func (f fixture) follows(store *storage.Store, p *Primary) {
	f.t.Helper()
	_, err := store.CheckpointWAL(f.ctx)
	must(f.t, err)
	must(f.t, p.publish(f.ctx))
	s := f.standby("follower")
	f.drain(s)
	f.compare(s.database())
}

// A due rotation that cannot succeed must not stop the segments.
func TestSegmentsContinueWhileRotationFails(t *testing.T) {
	for _, tc := range []struct {
		name, shown string
		size        int
		arrange     func(*Primary) func()
	}{
		{"no space", "更换底库失败：磁盘空间不足", 12, func(p *Primary) func() {
			space := p.space
			p.space = func(needed int64) error {
				if needed > 8<<20 {
					return storage.ErrHADiskSpace
				}
				return nil
			}
			return func() { p.space = space }
		}},
		{"copy too slow", "更换底库失败：复制数据库超时", 1, func(*Primary) func() {
			limit := copyTimeout
			copyTimeout = time.Nanosecond
			return func() { copyTimeout = limit }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, store, p, skew := replicating(t, tc.size)
			generation := p.Status().Generation
			restore := tc.arrange(p)
			defer func() { restore() }()
			*skew = 13 * time.Hour
			attempts, uploaded := 0, p.Status().Uploaded
			for i := range 36 { // six hours
				must(t, writeTest(f.ctx, store, i))
				p.poll(f.ctx)
				*skew += 10 * time.Minute
				if err := p.publish(f.ctx); err != nil {
					attempts++
					must(t, p.publish(f.ctx)) // the next tick
				}
				status := p.Status()
				if status.Uploaded <= uploaded || status.Generation != generation {
					t.Fatalf("round %d: segments stopped: %+v", i, status)
				}
				uploaded = status.Uploaded
				if status.BaseError != tc.shown {
					t.Fatalf("round %d: shown %q", i, status.BaseError)
				}
			}
			if attempts < 9 || attempts > 13 {
				t.Fatalf("%d rotation attempts in six hours, want one in thirty minutes", attempts)
			}
			restore()
			restore = func() {}
			*skew += rotateRetry
			must(t, p.publish(f.ctx))
			if status := p.Status(); status.Generation == generation || status.BaseError != "" {
				t.Fatalf("rotation did not recover: %+v", status)
			}
			f.follows(store, p)
		})
	}
}

// Without a usable generation the rotation is retried sooner.
func TestRebuildBacksOff(t *testing.T) {
	f, store, p, skew := replicating(t, 12)
	space := p.space
	var tried []time.Duration
	var at time.Duration
	p.space = func(needed int64) error {
		if needed > 8<<20 {
			tried = append(tried, at)
			return storage.ErrHADiskSpace
		}
		return nil
	}
	p.mu.Lock()
	must(t, p.journal.breakStream())
	p.mu.Unlock()
	for at = 0; at <= 38*time.Minute; at += 10 * time.Second {
		*skew = at
		if err := p.publish(f.ctx); !errors.Is(err, storage.ErrHADiskSpace) {
			t.Fatalf("at %s: %v", at, err)
		}
	}
	want := []time.Duration{0, 1, 3, 8, 18, 28, 38}
	if len(tried) != len(want) {
		t.Fatalf("attempts at %v", tried)
	}
	for i := range want {
		if tried[i] != want[i]*time.Minute {
			t.Fatalf("attempts at %v", tried)
		}
	}
	p.space = space
	*skew += 10 * time.Minute
	must(t, p.publish(f.ctx))
	if p.rebuildFailures != 0 || p.Status().BaseError != "" {
		t.Fatalf("backoff not cleared: %+v", p.Status())
	}
	f.follows(store, p)
}

// A head write with an unknown outcome is settled before anything else is
// uploaded to the old generation.
func TestRotationWithUnknownHeadOutcome(t *testing.T) {
	segments := func(f fixture, generation string) int {
		f.r2.mu.Lock()
		defer f.r2.mu.Unlock()
		n := 0
		for key := range f.r2.objects {
			if strings.HasPrefix(key, "test/gen/"+generation+"/seg/") || strings.HasPrefix(key, "test/"+generation+"/seg/") {
				n++
			}
		}
		return n
	}
	for _, applied := range []bool{true, false} {
		f, store, p, skew := replicating(t, 1)
		must(t, writeTest(f.ctx, store, 1))
		p.poll(f.ctx)
		must(t, p.publish(f.ctx))
		old := p.Status().Generation
		before := segments(f, old)
		if before == 0 {
			t.Fatal("no segment to count")
		}
		must(t, writeTest(f.ctx, store, 2))
		p.poll(f.ctx)
		*skew = 13 * time.Hour
		f.r2.mu.Lock()
		if applied {
			f.r2.loseKey = "test/head"
		} else {
			f.r2.delayPutKey = "test/head"
		}
		f.r2.mu.Unlock()
		if err := p.publish(f.ctx); err == nil {
			t.Fatalf("applied=%v: the rotation reported success", applied)
		}
		uploadedByRotation := segments(f, old)
		must(t, p.publish(f.ctx))
		head, _, err := readHead(f.ctx, p.settings)
		must(t, err)
		if applied {
			if head.Generation == old || segments(f, old) != uploadedByRotation {
				t.Fatalf("a segment went to the replaced generation: head %s, %d then %d", head.Generation, uploadedByRotation, segments(f, old))
			}
		} else {
			if head.Generation != old {
				t.Fatalf("head moved: %s", head.Generation)
			}
			if code := f.r2.finishDelayedPut(t); code != http.StatusPreconditionFailed {
				t.Fatalf("the late head write was not refused: %d", code)
			}
		}
		f.follows(store, p)
	}
}

// pairOnClock is an armed pair whose replica is driven by the test.
type pairOnClock struct {
	f      fixture
	store  *storage.Store
	p      *Primary
	a      *Authority
	leases *LeaseStore
	d      *Daemon
	offset atomic.Int64
	public *publicAddress
}

func newPairOnClock(t *testing.T) *pairOnClock {
	t.Helper()
	c := &pairOnClock{f: newFixture(t), public: newPublicAddress(t, "nobody")}
	f := c.f
	c.store, c.p = f.start()
	t.Cleanup(func() { _ = c.store.Close() })
	c.p.now = func() time.Time { return time.Unix(1800000000, 0).Add(time.Duration(c.offset.Load())) }
	must(t, c.p.publish(f.ctx))
	c.a, c.leases = fixtureAuthority(t, f, true, &c.offset)
	f.replica.PublicOrigin = c.public.url
	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	services := &promotionServices{units: map[string]bool{}, start: func(string) error { return nil }}
	d, err := NewDaemon(DaemonOptions{Config: f.replica, Version: fixtureVersion, Database: filepath.Join(f.dir, "b.db"), Runtime: runtime,
		Work: filepath.Join(f.dir, "b-work"), Services: services, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return errors.New("not reached") },
		Retire:  func(context.Context, uint64) error { return nil }})
	must(t, err)
	d.now = clockAt(&c.offset)
	t.Cleanup(d.stopReplica)
	c.d = d
	return c
}

func (c *pairOnClock) at(d time.Duration) { c.offset.Store(int64(d)) }

// follow brings the replica up to what is on R2.
func (c *pairOnClock) follow() {
	s, err := newStandby(c.f.replica, c.d.replica, fixtureVersion)
	must(c.f.t, err)
	must(c.f.t, s.load())
	c.f.drain(s)
}

// step is one daemon round; the background replication is not part of it.
func (c *pairOnClock) step() error {
	err := c.d.step(c.f.ctx)
	c.d.stopReplica()
	return err
}

func (c *pairOnClock) holder() string {
	l, _, err := c.leases.Read(c.f.ctx)
	must(c.f.t, err)
	return l.Holder
}

// report is what the primary publishes about itself every minute.
func (c *pairOnClock) report(pending int64) {
	status := c.p.Status()
	must(c.f.t, putJSON(c.f.ctx, c.p.settings, "nodes/"+c.f.primary.Node, nil, nodeState{Role: "primary", Term: 1,
		Generation: status.Generation, Sequence: status.Uploaded, PendingBytes: pending, Updated: c.p.now().UTC()}))
}

// A copy far behind the old primary is only used when a person says so.
func TestStaleCopyIsNotPromotedAutomatically(t *testing.T) {
	// The test's clock stands still during the observation before a forced takeover.
	limit, poll := forceObserveLimit, forceObservePoll
	forceObserveLimit, forceObservePoll = 0, time.Millisecond
	t.Cleanup(func() { forceObserveLimit, forceObservePoll = limit, poll })
	c := newPairOnClock(t)
	must(t, writeTest(c.f.ctx, c.store, 1))
	c.p.poll(c.f.ctx)
	must(t, c.p.publish(c.f.ctx))
	c.follow()
	// The primary keeps renewing and writing, but nothing reaches R2.
	for minute := 10; minute <= 40; minute += 10 {
		c.at(time.Duration(minute) * time.Minute)
		must(t, c.a.Confirm(c.f.ctx))
		must(t, writeTest(c.f.ctx, c.store, minute))
		c.p.poll(c.f.ctx)
		c.report(c.p.Status().PendingBytes)
	}
	_ = c.step()
	if _, err := c.d.command(c.f.ctx, ControlRequest{Action: "force-prepare"}); err == nil || !strings.Contains(err.Error(), "自动切换开着") {
		t.Fatalf("forced before the standby had declined: %v", err)
	}
	c.at(45*time.Minute + time.Second)
	for range 2 {
		if err := c.step(); err == nil || !strings.Contains(err.Error(), "备机数据落后 40 分钟，没有自动接管") {
			t.Fatal(err)
		}
	}
	if c.holder() != c.f.primary.Node {
		t.Fatal("a stale copy was promoted")
	}
	prepared, err := c.d.command(c.f.ctx, ControlRequest{Action: "force-prepare"})
	must(t, err)
	if prepared.Lag != 40*60 {
		t.Fatalf("told the operator %d seconds", prepared.Lag)
	}
	_, err = c.d.command(c.f.ctx, ControlRequest{Action: "force", Token: prepared.Token})
	must(t, err)
	if c.holder() != c.f.replica.Node {
		t.Fatal("forced takeover did not happen")
	}
}

// A primary with nothing new to write leaves the copy current however old its
// last segment is.
func TestIdlePrimaryIsNotBehind(t *testing.T) {
	c := newPairOnClock(t)
	must(t, writeTest(c.f.ctx, c.store, 1))
	c.p.poll(c.f.ctx)
	must(t, c.p.publish(c.f.ctx))
	c.follow()
	for minute := 10; minute <= 90; minute += 10 {
		c.at(time.Duration(minute) * time.Minute)
		must(t, c.a.Confirm(c.f.ctx))
		c.report(0)
	}
	_ = c.step()
	c.at(95*time.Minute + time.Second)
	must(t, c.step())
	if c.holder() != c.f.replica.Node {
		t.Fatal("an up to date copy was not promoted")
	}
}

// After R2 was unreachable the standby watches again before it takes over.
func TestStandbyWatchesAgainAfterR2Outage(t *testing.T) {
	for _, alive := range []bool{false, true} {
		c := newPairOnClock(t)
		c.follow()
		_ = c.step() // the first sight of the lease starts the ordinary wait
		offline := func(v bool) { c.f.r2.mu.Lock(); c.f.r2.offline = v; c.f.r2.mu.Unlock() }
		offline(true)
		c.at(5*time.Minute + time.Second)
		if err := c.step(); !errors.Is(err, ErrLeaseOffline) {
			t.Fatal(err)
		}
		offline(false)
		if err := c.step(); err == nil || !strings.Contains(err.Error(), "R2 刚恢复") {
			t.Fatalf("alive=%v: %v", alive, err)
		}
		if alive {
			// The primary notices the recovery a little later.
			c.at(5*time.Minute + 31*time.Second)
			state := c.a
			state.mu.Lock()
			state.etag = ""
			state.mu.Unlock()
			current, etag, err := c.leases.Read(c.f.ctx)
			must(t, err)
			current.Counter++
			must(t, c.leases.writeLease(c.f.ctx, etag, current))
		}
		c.at(6 * time.Minute)
		if err := c.step(); err == nil {
			t.Fatalf("alive=%v: taken over after %s", alive, "59s")
		}
		c.at(6*time.Minute + 2*time.Second)
		err := c.step()
		if alive {
			if err == nil || c.holder() != c.f.primary.Node {
				t.Fatalf("a primary that came back was replaced: %v", err)
			}
		} else if err != nil || c.holder() != c.f.replica.Node {
			t.Fatalf("a dead primary was not replaced: %v", err)
		}
	}
}

// Damage on the standby's disk shows when a generation changes.
func TestRotationReplacesADamagedReplica(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, store.WithWALWriter(f.ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(f.ctx, "INSERT INTO ha_test VALUES(777, zeroblob(3000))")
		return err
	}))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	file, err := os.OpenFile(s.database(), os.O_RDWR, 0)
	must(t, err)
	info, err := file.Stat()
	must(t, err)
	_, err = file.WriteAt([]byte{0x5a}, info.Size()-100)
	must(t, errors.Join(err, file.Close()))
	p.now = func() time.Time { return time.Now().Add(13 * time.Hour) }
	must(t, p.publish(f.ctx))
	var logged bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&logged, nil))
	s.headAt = time.Time{}
	f.drain(s)
	f.compare(s.database())
	if s.local.Head.Generation != p.Status().Generation || !strings.Contains(logged.String(), "downloaded again") {
		t.Fatalf("generation %s, log %q", s.local.Head.Generation, logged.String())
	}
}

// A copy that has applied everything there is reports no lag, however old.
func TestCaughtUpStandbyReportsNoLag(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	p.now = func() time.Time { return time.Now().Add(-time.Hour) }
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	s.report(f.ctx)
	var report nodeState
	_, err := getJSON(f.ctx, s.settings, "nodes/"+s.Node, &report)
	must(t, err)
	if report.LagSeconds != 0 || time.Since(report.Generated) < 59*time.Minute {
		t.Fatalf("%+v", report)
	}
}

// A rejected key is not an outage, and every report says so.
func TestDeniedKeyIsNamed(t *testing.T) {
	f, store, p, skew := replicating(t, 1)
	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, false, &offset)
	f.r2.mu.Lock()
	f.r2.denied = true
	f.r2.mu.Unlock()

	*skew = 13 * time.Hour
	err := p.publish(f.ctx)
	if !errors.Is(err, backup.ErrObjectDenied) || errorText(err) != "R2 密钥无效或没有权限" {
		t.Fatalf("publish: %v", err)
	}
	_ = store
	if err := a.renew(f.ctx); err == nil || !a.denied.Load() || a.Dashboard().Active.Problem != "R2 密钥无效或没有权限" {
		t.Fatalf("renewal: %v %+v", err, a.Dashboard().Active)
	}
	etag := a.etag
	_, err = startAuthority(f.ctx, leases, a.Lease(), etag, f.db, f.dir, fixtureVersion, storage.SupportedSchemaVersion(), clockAt(&offset))
	if !errors.Is(err, ErrR2Denied) || !errors.Is(err, ErrLeaseOffline) {
		t.Fatalf("start: %v", err)
	}
	runtime := filepath.Join(f.dir, "d-run")
	f.primary.PublicOrigin = "http://127.0.0.1:1"
	must(t, os.Mkdir(runtime, 0700))
	d, err := NewDaemon(DaemonOptions{Config: f.primary, Version: fixtureVersion, Database: f.db, Runtime: runtime,
		Work: filepath.Join(f.dir, "d-work"), Services: &promotionServices{units: map[string]bool{}}, Logger: slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return errors.New("not reached") },
		Retire:  func(context.Context, uint64) error { return nil }})
	must(t, err)
	if err := d.step(f.ctx); !errors.Is(err, ErrR2Denied) || err.Error() != "R2 密钥无效或没有权限" {
		t.Fatalf("daemon: %v", err)
	}
	d.reason = ErrR2Denied.Error()
	if text := d.status(f.ctx); !strings.Contains(text, "R2 密钥无效或没有权限") {
		t.Fatalf("status: %q", text)
	}
}

// denyingStore answers like R2 does for a key it does not accept.
type denyingStore struct{}

func (denyingStore) Head(context.Context, string) (http.Header, error) {
	return nil, backup.ErrObjectDenied
}
func (denyingStore) Get(context.Context, string) (io.ReadCloser, http.Header, error) {
	return nil, nil, backup.ErrObjectDenied
}
func (denyingStore) Put(context.Context, string, http.Header, io.Reader, int64, string) error {
	return backup.ErrObjectDenied
}
func (denyingStore) Delete(context.Context, string, string) error { return backup.ErrObjectDenied }
func (denyingStore) List(context.Context, string) ([]backup.ListedObject, error) {
	return nil, backup.ErrObjectDenied
}

func TestSetupR2Key(t *testing.T) {
	ctx := context.Background()
	const fresh = "abcdefabcdefabcdefabcdefabcdefab"
	_, primary, beta := joined(t)
	for _, m := range []*setupMachine{primary, beta} {
		setup := func(accepted string) *Setup {
			s := m.setup()
			s.OpenStore = func(config Config) (*LeaseStore, error) {
				store, err := m.open(config)
				if err == nil && config.R2.AccessKey != accepted {
					store.objects = denyingStore{}
				}
				return store, err
			}
			return s
		}
		m.secret = fresh
		before, err := os.ReadFile(m.at(haConfigFile))
		must(t, err)
		info, err := os.Stat(m.at(haConfigFile))
		must(t, err)
		original, err := LoadConfig(m.at(haConfigFile))
		must(t, err)
		calls := len(m.argv)
		err = setup("another").R2Key(ctx)
		if err == nil || !strings.Contains(err.Error(), "什么都没有改动") {
			t.Fatal(err)
		}
		after, err := os.ReadFile(m.at(haConfigFile))
		must(t, err)
		if !bytes.Equal(before, after) || len(m.argv) != calls {
			t.Fatal("a rejected key changed something")
		}

		printed := len(m.printed)
		must(t, setup(fresh).R2Key(ctx))
		config, err := LoadConfig(m.at(haConfigFile))
		must(t, err)
		now, err := os.Stat(m.at(haConfigFile))
		must(t, err)
		if config.R2.AccessKey != fresh || config.R2.SecretKey != fresh || config.IdentityFile != original.IdentityFile ||
			config.Node != original.Node || config.R2.Prefix != original.R2.Prefix || now.Mode() != info.Mode() {
			t.Fatal("configuration not replaced as expected")
		}
		output := strings.Join(m.printed[printed:], "\n")
		if !strings.Contains(output, "另一台也要运行一次") || !strings.Contains(output, "join-code") || strings.Contains(output, fresh) {
			t.Fatal(output)
		}
		if m.unit(daemonUnitName).active != true {
			t.Fatal("daemon not restarted")
		}
	}
	if !primary.unit(serverUnitName).active || !primary.unit(tunnelUnitName).active {
		t.Fatal("the primary is not serving again")
	}
}

func r2Lost(t *testing.T) {
	t.Helper()
	watch, poll, settle, gap := r2LostWatch, r2LostPoll, r2LostSettle, r2LostPause
	r2LostWatch, r2LostPoll, r2LostSettle, r2LostPause = 20*time.Millisecond, 5*time.Millisecond, time.Millisecond, time.Millisecond
	t.Cleanup(func() { r2LostWatch, r2LostPoll, r2LostSettle, r2LostPause = watch, poll, settle, gap })
}

func TestSetupLeaveWithoutR2(t *testing.T) {
	ctx := context.Background()
	r2Lost(t)
	w, primary, beta := joined(t)
	node, peer := primary.node(t), beta.node(t)
	var term uint64 = w.live()[0].Term
	must(t, writeLocalJSON(primary.at(WorkDirectory+"/"+membershipFile), membership{node, peer, term}))
	lease := w.leaseObject
	before := lease()

	answer := func(status int, err error) *Setup {
		s := primary.setup()
		s.R2Lost = true
		s.Status = func(context.Context, string) (int, error) { return status, err }
		return s
	}
	units := func() [3]bool {
		return [3]bool{primary.unit(daemonUnitName).active, primary.unit(tunnelUnitName).active, primary.unit(serverUnitName).active}
	}
	running := units()
	unchanged := func(name, contains string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("%s: %v", name, err)
		}
		if units() != running || !primary.exists(haConfigFile) || lease() != before {
			t.Fatalf("%s: not left as it was: %v", name, units())
		}
	}
	primary.answers["节点名"] = ShortName(peer)
	unchanged("R2 readable", "现在能读到 R2", answer(statusNoConnector, nil).Leave(ctx))
	w.r2.fault = "offline"
	unchanged("another connector", "HTTP 503", answer(http.StatusServiceUnavailable, nil).Leave(ctx))
	unchanged("single server elsewhere", "HTTP 404", answer(http.StatusNotFound, nil).Leave(ctx))
	unchanged("no network", "访问不到公网地址", answer(0, errors.New("no route")).Leave(ctx))
	primary.answers["节点名"] = "wrong"
	unchanged("wrong name", errDeclined.Error(), answer(statusNoConnector, nil).Leave(ctx))
	w.r2.fault = "denied"
	primary.printed = nil
	unchanged("refused key", errDeclined.Error(), answer(statusNoConnector, nil).Leave(ctx))
	if output := strings.Join(primary.printed, "\n"); !strings.Contains(output, "ha r2-key") {
		t.Fatal("no hint about the key: " + output)
	}
	w.r2.fault = "offline"

	// A primary that was replaced stays as it is.
	must(t, writeLocalJSON(primary.at(WorkDirectory+"/"+membershipFile), membership{peer, node, term + 1}))
	unchanged("replaced", "不是最后的当班机", answer(statusNoConnector, nil).Leave(ctx))
	must(t, writeLocalJSON(primary.at(WorkDirectory+"/"+membershipFile), membership{node, peer, term}))

	primary.answers["节点名"] = ShortName(peer)
	must(t, answer(statusNoConnector, nil).Leave(ctx))
	if reason := primary.single(); reason != "" {
		t.Fatal(reason)
	}
	if lease() != before {
		t.Fatal("the lease was written")
	}
	if output := strings.Join(primary.printed, "\n"); !strings.Contains(output, "另一台不要再开主备") || strings.Contains(output, "systemctl disable") {
		t.Fatal(output)
	}
}

// lostStandby is a pair whose R2 is gone, seen from its standby. recorded
// leaves the last lease in the standby's records, as its daemon does.
func lostStandby(t *testing.T, recorded bool) (*setupWorld, *setupMachine, *setupMachine) {
	t.Helper()
	r2Lost(t)
	w, primary, beta := joined(t)
	beta.write(localAgentEnv, "x\n", 0600)
	beta.answers["local"] = "local"
	if recorded {
		must(t, writeLocalJSON(beta.at(WorkDirectory+"/"+membershipFile), membership{primary.node(t), beta.node(t), w.live()[0].Term}))
	}
	w.r2.fault = "offline"
	return w, primary, beta
}

// standbyLost is the command on the standby. It must not look at the public
// address at all.
func standbyLost(t *testing.T, m *setupMachine) *Setup {
	s := m.setup()
	s.R2Lost = true
	s.Status = func(context.Context, string) (int, error) {
		t.Error("the standby probed the public address")
		return 0, errors.New("unused")
	}
	s.Alone = func(context.Context, string) bool {
		t.Error("the standby probed the public address")
		return false
	}
	s.Probe = s.Alone
	return s
}

func (w *setupWorld) leaseObject() string {
	return string(w.r2.items[w.prefix()+"/lease"].data)
}

// askHook runs something while a command waits for an answer.
type askHook struct {
	*setupMachine
	before func()
}

func (h askHook) Ask(prompt string) (string, error) {
	h.before()
	return h.setupMachine.Ask(prompt)
}

func TestSetupStandbyLeaveWithoutR2(t *testing.T) {
	ctx := context.Background()
	for _, recorded := range []bool{true, false} {
		w, primary, beta := lostStandby(t, recorded)
		lease := w.leaseObject()
		on := func(m *setupMachine) [3]setupUnit {
			return [3]setupUnit{*m.unit(daemonUnitName), *m.unit(serverUnitName), *m.unit(tunnelUnitName)}
		}
		primaryWas, standbyWas := on(primary), on(beta)
		unchanged := func(name string, want, err error) {
			t.Helper()
			if !errors.Is(err, want) || on(beta) != standbyWas || beta.paired() != "" || w.leaseObject() != lease {
				t.Fatalf("%v %s: %v, standby %+v %s", recorded, name, err, on(beta), beta.paired())
			}
		}
		w.r2.fault = ""
		unchanged("R2 readable", errR2Readable, standbyLost(t, beta).Leave(ctx))
		w.r2.fault = "offline"
		beta.answers["local"] = "no"
		unchanged("declined", errDeclined, standbyLost(t, beta).Leave(ctx))
		beta.answers["local"] = "local"
		returned := standbyLost(t, beta)
		returned.Console = askHook{beta, func() { w.r2.fault = "" }}
		unchanged("R2 back at the question", errR2Readable, returned.Leave(ctx))
		w.r2.fault = "offline"

		beta.printed = nil
		must(t, standbyLost(t, beta).Leave(ctx))
		if reason := beta.removed(); reason != "" {
			t.Fatal(reason)
		}
		if !beta.exists(localAgentEnv) || beta.exists(WorkDirectory+"/replica") || beta.exists(WorkDirectory+"/"+leaveStateFile) {
			t.Fatal("not cleaned up as expected")
		}
		if on(primary) != primaryWas || w.leaseObject() != lease {
			t.Fatal("the primary or the lease was touched")
		}
		output := strings.Join(beta.printed, "\n")
		for _, part := range []string{"删除副本数据和 Server 程序", "保留本机 Agent", "ha leave --r2-lost", "ha forget-standby"} {
			if !strings.Contains(output, part) {
				t.Fatalf("%s missing: %s", part, output)
			}
		}
		if strings.Contains(output, "数据库保留") {
			t.Fatal(output)
		}
		// The same machine joins another pair.
		other, _, code := pair(t)
		beta.world, beta.secret = other, code
		must(t, beta.join(ctx))
		if reason := beta.paired(); reason != "" {
			t.Fatal(reason)
		}
	}
}

// Anything that could be on duty takes the primary's path, which refuses a
// machine without the records of one.
func TestSetupStandbyLeaveWithoutR2RefusesOnDuty(t *testing.T) {
	ctx := context.Background()
	for name, onDuty := range map[string]func(*setupWorld, *setupMachine){
		"server running": func(_ *setupWorld, m *setupMachine) { m.unit(serverUnitName).active = true },
		"tunnel running": func(_ *setupWorld, m *setupMachine) { m.unit(tunnelUnitName).active = true },
		"last holder": func(w *setupWorld, m *setupMachine) {
			must(w.t, writeLocalJSON(m.at(WorkDirectory+"/"+membershipFile), membership{m.node(w.t), "", w.live()[0].Term + 1}))
		},
		"database, no record": func(w *setupWorld, m *setupMachine) {
			must(w.t, os.Remove(m.at(WorkDirectory+"/"+membershipFile)))
			m.write(serverDatabase, "database", 0600)
		},
		"term, no record": func(w *setupWorld, m *setupMachine) {
			must(w.t, os.Remove(m.at(WorkDirectory+"/"+membershipFile)))
			m.write(serverDatabase+".ha-term", "2", 0644)
		},
	} {
		w, _, beta := lostStandby(t, true)
		onDuty(w, beta)
		s := beta.setup()
		s.R2Lost = true
		err := s.Leave(ctx)
		if err == nil || !strings.Contains(err.Error(), "不是最后的当班机") || !beta.exists(haConfigFile) {
			t.Fatalf("%s: %v", name, err)
		}
		if beta.exists(WorkDirectory + "/" + leaveStateFile) {
			t.Fatalf("%s: a cleanup was recorded", name)
		}
	}
	// A takeover that happens while the question is open stops the cleanup.
	_, _, beta := lostStandby(t, true)
	s := standbyLost(t, beta)
	s.Console = askHook{beta, func() { beta.unit(serverUnitName).active = true }}
	if err := s.Leave(ctx); err == nil || !strings.Contains(err.Error(), "在运行") || !beta.exists(haConfigFile) || !beta.unit(daemonUnitName).active {
		t.Fatal(err)
	}
}

// Cut off at any step, running ha leave again finishes, without R2.
func TestSetupStandbyLeaveWithoutR2Interrupted(t *testing.T) {
	ctx := context.Background()
	for k := 1; ; k++ {
		w, _, beta := lostStandby(t, true)
		lease := w.leaseObject()
		interrupted, err := w.run(k, func() error { return standbyLost(t, beta).Leave(ctx) })
		switch {
		case !interrupted:
			must(t, err)
		case beta.exists(WorkDirectory + "/" + leaveStateFile):
			beta.printed = nil
			must(t, beta.setup().Leave(ctx))
			if output := strings.Join(beta.printed, "\n"); !strings.Contains(output, "ha forget-standby") {
				t.Fatalf("step %d: %s", k, output)
			}
		default:
			// Nothing was deleted yet; the same command starts over.
			must(t, standbyLost(t, beta).Leave(ctx))
		}
		if reason := beta.removed(); reason != "" {
			t.Fatalf("step %d: %s", k, reason)
		}
		if w.leaseObject() != lease {
			t.Fatalf("step %d: the lease was written", k)
		}
		if !interrupted {
			t.Logf("standby leave without R2 interrupted at %d steps", k-1)
			return
		}
	}
}

// Without its own note of the lease, a primary is still recognised by its
// database.
func TestSetupPrimaryLeaveWithoutR2AndWithoutARecord(t *testing.T) {
	r2Lost(t)
	w, primary, _ := joined(t)
	w.r2.fault = "offline"
	primary.unit(serverUnitName).active, primary.unit(tunnelUnitName).active = false, false
	primary.answers["yes"] = "yes"
	s := primary.setup()
	s.R2Lost = true
	s.Status = func(context.Context, string) (int, error) { return statusNoConnector, nil }
	must(t, s.Leave(context.Background()))
	if reason := primary.single(); reason != "" {
		t.Fatal(reason)
	}
}

// prefix is the pair's prefix in the simulated bucket.
func (w *setupWorld) prefix() string {
	for key := range w.r2.items {
		if rest, found := strings.CutSuffix(key, "/lease"); found {
			return rest
		}
	}
	return ""
}

// The pair was rolled back elsewhere: leaving must not start a second Server.
func TestSetupPrimaryLeaveBesideASingleServer(t *testing.T) {
	_, primary, _ := joined(t)
	dir := filepath.Dir(serverDatabase)
	primary.write(dir+"/ha-pending/chunk", "unsent", 0600)
	primary.write(dir+"/ha-handoff-seen.json", "{}", 0600)
	primary.unit(serverUnitName).active = false
	primary.unit(tunnelUnitName).active = false
	primary.unit(daemonUnitName).active = false
	primary.answers["local"] = "local"
	setup := primary.setup()
	setup.Probe = func(context.Context, string) bool { return false }
	setup.Alone = func(context.Context, string) bool { return true }
	before := len(primary.argv)
	must(t, setup.Leave(context.Background()))
	if primary.unit(serverUnitName).active || primary.unit(tunnelUnitName).active || primary.unit(daemonUnitName).active {
		t.Fatalf("something was started: %v", primary.argv[before:])
	}
	output := strings.Join(primary.printed, "\n")
	if !strings.Contains(output, "公网地址上已有一台单机 Server 在服务") {
		t.Fatal(output)
	}
	if primary.exists(haConfigFile) || !primary.exists(serverDatabase) || primary.exists(dir+"/ha-pending") || primary.exists(dir+"/ha-handoff-seen.json") {
		t.Fatal("not cleaned up as expected")
	}
}

// An ordinary leave removes what replication kept beside the database.
func TestSetupLeaveRemovesSyncState(t *testing.T) {
	_, primary, beta := joined(t)
	dir := filepath.Dir(serverDatabase)
	for _, m := range []*setupMachine{primary, beta} {
		m.write(dir+"/ha-pending/chunk", "unsent", 0600)
		m.write(dir+"/ha-handoff-seen.json", "{}", 0600)
	}
	must(t, primary.setup().Leave(context.Background()))
	must(t, beta.setup().Leave(context.Background()))
	for name, m := range map[string]*setupMachine{"primary": primary, "standby": beta} {
		if m.exists(dir+"/ha-pending") || m.exists(dir+"/ha-handoff-seen.json") {
			t.Fatalf("%s kept the unsent data", name)
		}
	}
}

// A primary that only lost R2 stops renewing but serves and writes on. Its last
// renewal then makes the copy look current, so the copy's age has to be told.
func TestForceTellsHowOldTheCopyIs(t *testing.T) {
	limit, poll := forceObserveLimit, forceObservePoll
	forceObserveLimit, forceObservePoll = 0, time.Millisecond
	t.Cleanup(func() { forceObserveLimit, forceObservePoll = limit, poll })
	c := newPairOnClock(t)
	must(t, c.a.SetAuto(c.f.ctx, false))
	must(t, writeTest(c.f.ctx, c.store, 1))
	c.p.poll(c.f.ctx)
	must(t, c.p.publish(c.f.ctx))
	c.follow()
	c.at(10 * time.Minute)
	must(t, c.a.Confirm(c.f.ctx))
	c.report(0)
	// Nothing reaches R2 from here; an hour later the old primary is switched off.
	c.at(70 * time.Minute)
	prepared, err := c.d.command(c.f.ctx, ControlRequest{Action: "force-prepare"})
	must(t, err)
	if prepared.Lag != 0 || prepared.CopyAge != 3600 {
		t.Fatalf("told the operator lag %d seconds, copy age %d seconds", prepared.Lag, prepared.CopyAge)
	}
}
