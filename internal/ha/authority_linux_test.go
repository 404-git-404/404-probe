package ha

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/storage"
)

const fixtureVersion = "v1.9.0"

func clockAt(offset *atomic.Int64) func() (moment, error) {
	return func() (moment, error) {
		n := time.Duration(offset.Load())
		return moment{wall: time.Unix(1800000000, 0).Add(n), boot: n}, nil
	}
}

func registerStandby(t *testing.T, config Config) {
	t.Helper()
	leases, err := OpenLeaseStore(config)
	must(t, err)
	outcome, err := leases.Register(t.Context())
	must(t, err)
	if outcome != MemberDone {
		t.Fatalf("register standby: %s", outcome)
	}
}

// clockFromNow is clockAt anchored at the present, for a test whose lease times
// are compared with the times of data written on the real clock.
func clockFromNow(offset *atomic.Int64) func() (moment, error) {
	start := time.Now()
	return func() (moment, error) {
		n := time.Duration(offset.Load())
		return moment{wall: start.Add(n), boot: n}, nil
	}
}

// prepare changes the store before the Authority's background work reads it.
func fixtureAuthority(t *testing.T, f fixture, auto bool, offset *atomic.Int64, prepare ...func(*LeaseStore)) (*Authority, *LeaseStore) {
	t.Helper()
	return fixtureAuthorityClock(t, f, auto, clockAt(offset), prepare...)
}

func fixtureAuthorityClock(t *testing.T, f fixture, auto bool, clock func() (moment, error), prepare ...func(*LeaseStore)) (*Authority, *LeaseStore) {
	t.Helper()
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	must(t, leases.Create(f.ctx, fixtureVersion, storage.SupportedSchemaVersion(), auto, time.Now()))
	registerStandby(t, f.replica)
	l, etag, err := leases.Read(f.ctx)
	must(t, err)
	for _, change := range prepare {
		change(leases)
	}
	a, err := startAuthority(f.ctx, leases, l, etag, f.db, f.dir, fixtureVersion, l.Schema, clock)
	must(t, err)
	t.Cleanup(a.Close)
	must(t, a.MarkServing())
	return a, leases
}

func TestSettingsPendingUsesLatestValueUntilConfirmation(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, false, &offset)
	f.r2.delayNextPut("test/lease")
	if err := a.SetAuto(f.ctx, true); !errors.Is(err, ErrPending) {
		t.Fatalf("expected pending enable, got %v", err)
	}
	if view := a.Dashboard(); !view.Pending || !view.AutoFailover || !a.state().Armed {
		t.Fatalf("pending state: %+v", view)
	}
	if err := a.SetAuto(f.ctx, false); err != nil {
		t.Fatalf("confirm newer disable: %v", err)
	}
	if code := f.r2.finishDelayedPut(t); code != http.StatusPreconditionFailed {
		t.Fatalf("earlier enable survived newer disable: %d", code)
	}
	l, _, err := leases.Read(f.ctx)
	must(t, err)
	if view := a.Dashboard(); view.Pending || view.AutoFailover || l.AutoFailover || a.state().Armed {
		t.Fatalf("confirmed state: %+v", view)
	}
	offset.Store(int64(61 * time.Second))
	if err := a.SetAuto(f.ctx, true); !errors.Is(err, ErrLeaseOffline) {
		t.Fatalf("expected explicit offline response, got %v", err)
	}
	check, _, err := leases.Read(f.ctx)
	must(t, err)
	if check.Counter != l.Counter {
		t.Fatal("stale settings issued a PUT")
	}
}

func TestUnknownEnableFencesBeforeStandbyCanClaim(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, false, &offset)
	f.r2.delayNextPut("test/lease")
	if err := a.SetAuto(f.ctx, true); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if code := f.r2.finishDelayedPut(t); code != http.StatusOK {
		t.Fatalf("late enable: %d", code)
	}
	offset.Store(int64(leaseLimit))
	if a.Valid() {
		t.Fatal("late enable did not arm the local fence")
	}
	if _, err := os.Stat(serveMarker(f.dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("serving marker survived fence")
	}
	l, _, err := leases.Read(f.ctx)
	must(t, err)
	if !l.AutoFailover {
		t.Fatal("remote enable not applied")
	}
}

func TestHandoffRollsBackAfterUnconfirmedTunnelStop(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, false, &offset)
	l, _, err := leases.Read(f.ctx)
	must(t, err)
	drainFailure := errors.New("connector stop unconfirmed")
	err = a.handoff(f.ctx, p, handoff{To: f.replica.Node}, "absent", func(context.Context) error {
		if a.Serving() {
			t.Fatal("old Server was still serving")
		}
		if _, err := os.Stat(serveMarker(f.dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("connector marker present during handoff")
		}
		return drainFailure
	})
	if !errors.Is(err, drainFailure) {
		t.Fatalf("handoff: %v", err)
	}
	after, _, err := leases.Read(f.ctx)
	must(t, err)
	if !a.Serving() || after.Holder != l.Holder || after.Term != l.Term || after.Counter <= l.Counter {
		t.Fatal("rollback did not renew before restoring service")
	}
	must(t, writeTest(f.ctx, store, 1))
}

type promotionServices struct {
	units map[string]bool
	start func(string) error
}

func (m *promotionServices) State(_ context.Context, unit string) (ServiceState, error) {
	active := m.units[unit]
	return ServiceState{Active: active, Stopped: !active}, nil
}

func (m *promotionServices) Start(_ context.Context, unit string) error {
	if err := m.start(unit); err != nil {
		return err
	}
	m.units[unit] = true
	return nil
}

func (m *promotionServices) Stop(_ context.Context, unit string) error {
	delete(m.units, unit)
	return nil
}

func TestAutomaticAndPlannedInstallAdvanceTheReplica(t *testing.T) {
	for _, kind := range []string{"auto", "manual", "force"} {
		t.Run(kind, func(t *testing.T) {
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
			// The automatic claim compares the lease's renewal with the copy's
			// own time, so both have to come from the same clock.
			var offset atomic.Int64
			clock := clockFromNow(&offset)
			a, leases := fixtureAuthorityClock(t, f, kind == "auto", clock)
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			runtime := filepath.Join(f.dir, "b-run")
			f.replica.PublicOrigin = "http://127.0.0.1:1"
			must(t, os.Mkdir(runtime, 0700))
			bdb := filepath.Join(f.dir, "b.db")
			services := &promotionServices{units: make(map[string]bool)}
			var b *Authority
			services.start = func(unit string) error {
				if unit == "404-probe-server.service" {
					b, err = StartAuthority(ctx, f.replica, bdb, runtime, fixtureVersion, p.schema)
					if err != nil {
						return err
					}
					t.Cleanup(b.Close)
					return b.MarkServing()
				}
				if b == nil || !b.Serving() || a.Serving() {
					return errors.New("connector start without exclusive authority")
				}
				return nil
			}
			d, err := NewDaemon(DaemonOptions{Config: f.replica, Version: fixtureVersion, Database: bdb, Runtime: runtime,
				Work: filepath.Join(f.dir, "b-work"), Services: services, Logger: slog.Default(),
				Install: func(_ context.Context, db, config string, term uint64) error {
					if term != 2 {
						return errors.New("unexpected term")
					}
					if _, err := ReadReplicaConfig(config); err != nil {
						return err
					}
					data, err := os.ReadFile(db)
					if err != nil {
						return err
					}
					return os.WriteFile(bdb, data, 0600)
				}, Retire: func(context.Context, uint64) error { return nil }})
			// Public probes fail closed on 200 and permit connection refusal.
			if err != nil {
				t.Fatal(err)
			}
			d.now = clock
			defer d.stopReplica()
			if err := d.step(ctx); err != nil && kind != "auto" {
				t.Fatal(err)
			}
			position := p.Status()
			switch kind {
			case "auto":
				// The claim checks how far behind the copy is only once the
				// replica has recorded its progress; wait so it always does.
				for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					if local, err := readReplicaProgress(d.replica); err == nil && !local.At.IsZero() {
						break
					} else if time.Now().After(deadline) {
						t.Fatal("the replica recorded no progress")
					}
				}
				offset.Store(int64(staleLease))
				if a.Valid() {
					t.Fatal("A retained serving after expiry")
				}
				must(t, d.step(ctx))
			case "manual":
				must(t, a.PauseServing())
				err = a.submit(mutation{ctx: ctx, request: handoff{To: f.replica.Node}, pos: &Position{position.Generation, position.Uploaded, time.Now()}})
				if !errors.Is(err, ErrFenced) {
					t.Fatal(err)
				}
			case "force":
				a.Fence()
				l, etag, err := leases.Read(ctx)
				must(t, err)
				d.stopReplica()
				must(t, d.claim(ctx, l, etag, "force"))
			}
			must(t, d.step(ctx))
			if b == nil || !services.units["cloudflared.service"] || readTerm(bdb) != 2 {
				t.Fatal("new term did not start")
			}
			f.compare(bdb)
			oldSegment := segmentKey(position.Generation, position.Uploaded+1)
			meta, err := leases.objects.Head(ctx, oldSegment)
			must(t, err)
			if meta.Get(sealHeader) != strconv.Itoa(2) {
				t.Fatal("old generation was not sealed")
			}
			entries, _, err := leases.events(ctx)
			must(t, err)
			if len(entries) != 1 || entries[0].Kind != kind {
				t.Fatalf("events: %+v", entries)
			}
		})
	}
}
