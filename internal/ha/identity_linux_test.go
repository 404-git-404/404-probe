package ha

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// copyInstallation copies what a disk image carries for one database.
func copyInstallation(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{".ha-term", ".ha-owner"} {
		raw, err := os.ReadFile(from + suffix)
		must(t, err)
		must(t, os.WriteFile(to+suffix, raw, 0600))
	}
}

func restartAuthority(f fixture, runtime, database string) (*Authority, error) {
	if err := os.MkdirAll(runtime, 0700); err != nil {
		return nil, err
	}
	leases, err := OpenLeaseStore(f.primary)
	if err != nil {
		return nil, err
	}
	l, etag, err := leases.Read(f.ctx)
	if err != nil {
		return nil, err
	}
	return startAuthority(f.ctx, leases, l, etag, database, runtime, fixtureVersion, l.Schema, clockNow)
}

// Whichever copy writes second finds a token that is not in its record.
func TestCopiedInstallationCannotServeBesideTheOneThatKeptWriting(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	original, _ := fixtureAuthority(t, f, false, &offset)
	must(t, WriteDatabaseTerm(f.db, 1))
	clone := filepath.Join(f.dir, "clone.db")
	copyInstallation(t, f.db, clone)

	must(t, original.Confirm(f.ctx))
	must(t, original.Confirm(f.ctx))
	if _, err := restartAuthority(f, filepath.Join(f.dir, "clone-run"), clone); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("stale copy started: %v", err)
	}
	record, _, err := ownerFor(clone, 0).load()
	must(t, err)
	if record.Blocked != blockedDuplicate {
		t.Fatalf("copy not blocked for good: %+v", record)
	}
	must(t, original.Confirm(f.ctx))
	if !original.Serving() {
		t.Fatal("the original stopped serving")
	}
}

// The accepted limit: a copy taken just now, started while the original cannot
// write, takes over its identity. The original then stops as soon as it can
// read the lease again.
func TestOriginalStopsWhenItsCopyWroteFirst(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	original, _ := fixtureAuthority(t, f, false, &offset)
	clone := filepath.Join(f.dir, "clone.db")
	must(t, WriteDatabaseTerm(f.db, 1))
	copyInstallation(t, f.db, clone)

	copied, err := restartAuthority(f, filepath.Join(f.dir, "clone-run"), clone)
	must(t, err)
	defer copied.Close()
	if err := original.Confirm(f.ctx); !errors.Is(err, ErrFenced) {
		t.Fatalf("original kept renewing over its copy: %v", err)
	}
	record, _, err := ownerFor(f.db, 0).load()
	must(t, err)
	if original.Serving() || record.Blocked != blockedDuplicate {
		t.Fatalf("original still serving or not blocked: %+v", record)
	}
}

func TestLostRecordAndRebootAreNotStartedByTheServer(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, false, &offset)
	a.Close()
	record, found, err := ownerFor(f.db, 0).load()
	must(t, err)
	if !found {
		t.Fatal("no record was stored")
	}

	rebooted := record
	rebooted.Instance = "another-boot"
	must(t, ownerFor(f.db, 0).save(rebooted))
	if _, err := restartAuthority(f, f.dir, f.db); !errors.Is(err, ErrColdStart) {
		t.Fatalf("started after a reboot without the daemon: %v", err)
	}
	must(t, ownerFor(f.db, 0).remove())
	if _, err := restartAuthority(f, f.dir, f.db); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("started without a record: %v", err)
	}
}

func TestOlderDatabaseIsRefused(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, false, &offset)
	current := time.Now().UnixMilli()
	report := func(value int64) func(context.Context) (int64, error) {
		return func(context.Context) (int64, error) { return value, nil }
	}
	must(t, a.WatchDatabase(f.ctx, report(current)))
	must(t, a.Confirm(f.ctx))
	a.Close()

	// Within the margin, as after an ordinary crash.
	again, err := restartAuthority(f, f.dir, f.db)
	must(t, err)
	must(t, again.WatchDatabase(f.ctx, report(current-time.Minute.Milliseconds())))
	must(t, again.Confirm(f.ctx))
	again.Close()

	old, err := restartAuthority(f, f.dir, f.db)
	must(t, err)
	if err := old.WatchDatabase(f.ctx, report(current-time.Hour.Milliseconds())); !errors.Is(err, ErrDatabaseOld) {
		t.Fatalf("restored database accepted: %v", err)
	}
	if old.Serving() {
		t.Fatal("serving a restored database")
	}
	old.Close()
	if _, err := restartAuthority(f, f.dir, f.db); !errors.Is(err, ErrDatabaseOld) {
		t.Fatalf("the refusal did not persist: %v", err)
	}
}

func TestDeletedDeviceLowersRecordedAgentSeen(t *testing.T) {
	savedRenew := renewEvery
	renewEvery = 20 * time.Millisecond
	t.Cleanup(func() { renewEvery = savedRenew })

	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, false, &offset)
	current := time.Now().UnixMilli()
	var reported atomic.Int64
	reported.Store(current)
	report := func(context.Context) (int64, error) { return reported.Load(), nil }

	must(t, a.WatchDatabase(f.ctx, report))
	must(t, a.Confirm(f.ctx))
	record, _, err := ownerFor(f.db, 0).load()
	must(t, err)
	if record.AgentSeen != current {
		t.Fatalf("AgentSeen = %d, want %d", record.AgentSeen, current)
	}

	// Simulate deleting the most recent device: the remaining device was last seen 2h ago.
	older := current - 2*time.Hour.Milliseconds()
	reported.Store(older)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a.agentSeen.Load() == older {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.agentSeen.Load() != older {
		t.Fatalf("WatchDatabase did not lower agentSeen: got %d, want %d", a.agentSeen.Load(), older)
	}
	must(t, a.Confirm(f.ctx))
	record, _, err = ownerFor(f.db, 0).load()
	must(t, err)
	if record.AgentSeen != older {
		t.Fatalf("recorded AgentSeen did not decrease: got %d, want %d", record.AgentSeen, older)
	}
	a.Close()

	// Restarting with the lower MAX(last_seen) must succeed.
	again, err := restartAuthority(f, f.dir, f.db)
	must(t, err)
	must(t, again.WatchDatabase(f.ctx, report))
	must(t, again.Confirm(f.ctx))

	// Deleting the last device (MAX=0) also lowers AgentSeen to 0.
	reported.Store(0)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if again.agentSeen.Load() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, again.Confirm(f.ctx))
	record, _, err = ownerFor(f.db, 0).load()
	must(t, err)
	if record.AgentSeen != 0 {
		t.Fatalf("recorded AgentSeen after all devices deleted = %d, want 0", record.AgentSeen)
	}
	again.Close()

	// Verify startup check still rejects a genuinely restored older database even though
	// initial renew runs before WatchDatabase.
	record.AgentSeen = older
	must(t, ownerFor(f.db, 0).save(record))
	restored, err := restartAuthority(f, f.dir, f.db)
	must(t, err)
	if err := restored.WatchDatabase(f.ctx, func(context.Context) (int64, error) {
		return older - time.Hour.Milliseconds(), nil
	}); !errors.Is(err, ErrDatabaseOld) {
		t.Fatalf("restored older database after initial renew was accepted: %v", err)
	}
	restored.Close()
}

type resetTrackingServices struct {
	states     map[string]ServiceState
	stopErr    map[string]error
	stopAfter  map[string]ServiceState
	stopOrder  []string
	resetCalls [][]string
}

func (s *resetTrackingServices) State(_ context.Context, unit string) (ServiceState, error) {
	return s.states[unit], nil
}

func (s *resetTrackingServices) Start(_ context.Context, _ string) error { return nil }

func (s *resetTrackingServices) Stop(_ context.Context, unit string) error {
	s.stopOrder = append(s.stopOrder, unit)
	if err := s.stopErr[unit]; err != nil {
		return err
	}
	if next, ok := s.stopAfter[unit]; ok {
		s.states[unit] = next
	} else {
		s.states[unit] = ServiceState{Stopped: true}
	}
	return nil
}

func (s *resetTrackingServices) ResetFailed(_ context.Context, units ...string) error {
	s.resetCalls = append(s.resetCalls, append([]string(nil), units...))
	for _, u := range units {
		st := s.states[u]
		st.Failed = false
		s.states[u] = st
	}
	return nil
}

func TestStopUnitPairResetsFailedOnlyAfterBothStopped(t *testing.T) {
	f := newFixture(t)
	cfg := f.replica
	cfg.PublicOrigin = "https://panel.example.test"
	svc := &resetTrackingServices{
		states: map[string]ServiceState{
			"cloudflared.service":      {Active: true, Stopped: false},
			"404-probe-server.service": {Active: false, Stopped: true, Failed: true},
		},
		stopAfter: map[string]ServiceState{
			"cloudflared.service": {Active: false, Stopped: true, Failed: true},
		},
	}
	d, err := NewDaemon(DaemonOptions{
		Config: cfg, Version: fixtureVersion, Database: filepath.Join(f.dir, "b.db"),
		Runtime: filepath.Join(f.dir, "run"), Work: filepath.Join(f.dir, "work"), Services: svc,
		Install: func(context.Context, string, string, uint64) error { return nil },
		Retire:  func(context.Context, uint64) error { return nil },
	})
	must(t, err)
	must(t, d.stopUnitPair(f.ctx))
	if len(svc.resetCalls) != 1 || len(svc.resetCalls[0]) != 2 ||
		svc.resetCalls[0][0] != "cloudflared.service" || svc.resetCalls[0][1] != "404-probe-server.service" {
		t.Fatalf("unexpected ResetFailed calls: %#v", svc.resetCalls)
	}
	// Second call when both units are already clean/inactive must not call ResetFailed again.
	must(t, d.stopUnitPair(f.ctx))
	if len(svc.resetCalls) != 1 {
		t.Fatalf("ResetFailed called unnecessarily on clean units: %#v", svc.resetCalls)
	}

	// If stopping server fails, ResetFailed must not run even if cloudflared is failed.
	svc2 := &resetTrackingServices{
		states: map[string]ServiceState{
			"cloudflared.service":      {Stopped: true, Failed: true},
			"404-probe-server.service": {Active: true, Stopped: false},
		},
		stopErr: map[string]error{"404-probe-server.service": errors.New("stop failed")},
	}
	d.Services = svc2
	if err := d.stopUnitPair(f.ctx); err == nil {
		t.Fatal("expected stopUnitPair error when server stop fails")
	}
	if len(svc2.resetCalls) != 0 {
		t.Fatalf("ResetFailed called before both units stopped: %#v", svc2.resetCalls)
	}
}

// An old primary reading a newer term held by the same node (e.g. after reclaim
// or failover-and-return) must fence cleanly without writing Blocked to .ha-owner.
func TestRefreshNewerTermDoesNotFalseBlockOwnerRecord(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	oldPrimary, _ := fixtureAuthority(t, f, false, &offset)
	must(t, oldPrimary.Confirm(f.ctx))

	// Advance R2 to term 2 held by the same node with a new token (simulating reclaim).
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	cur, etag, err := leases.Read(f.ctx)
	must(t, err)
	must(t, leases.transfer(f.ctx, cur, etag, f.primary.Node, nil, "term2-token", time.Now()))
	// Persist the legitimate term 2 record on disk before the stale term 1 process refreshes.
	term2Record := ownerRecord{Term: 2, Confirmed: "term2-token", Instance: "boot-new"}
	must(t, ownerFor(f.db, 0).save(term2Record))

	if err := oldPrimary.refresh(f.ctx); !errors.Is(err, ErrFenced) || errors.Is(err, ErrDuplicate) {
		t.Fatalf("stale term refresh: got %v, want plain ErrFenced without ErrDuplicate", err)
	}
	onDisk, _, err := ownerFor(f.db, 0).load()
	must(t, err)
	if onDisk.Blocked != "" || onDisk.Term != 2 || onDisk.Confirmed != "term2-token" {
		t.Fatalf("stale refresh corrupted term 2 owner record: %+v", onDisk)
	}
}

// If another node takes over or retires the cluster between takeOwnership and
// its follow-up read, ownStoppedPrimary must retry instead of setting Blocked.
func TestOwnStoppedPrimaryDoesNotFalseBlockWhenLeaseMovedAfterTakeOwnership(t *testing.T) {
	f := newFixture(t)
	cfg := f.primary
	cfg.PublicOrigin = "https://panel.example.test"
	leases, err := OpenLeaseStore(cfg)
	must(t, err)
	// Start with an empty OwnerToken lease (as after ha init or planned handoff).
	must(t, leases.Create(f.ctx, fixtureVersion, 57, false, time.Now()))

	db := filepath.Join(f.dir, "a.db")
	d, err := NewDaemon(DaemonOptions{
		Config: cfg, Version: fixtureVersion, Database: db,
		Runtime: filepath.Join(f.dir, "run"), Work: filepath.Join(f.dir, "work"),
		Services: &promotionServices{units: map[string]bool{}},
		Install:  func(context.Context, string, string, uint64) error { return nil },
		Retire:   func(context.Context, uint64) error { return nil },
	})
	must(t, err)

	// Intercept: right after takeOwnership writes the lease, retire it before the re-read.
	origStore := d.leases.objects
	var retiredOnce atomic.Bool
	d.leases.objects = &interceptObjectStore{
		objectStore: origStore,
		afterPut: func(key string) {
			if key == "lease" && retiredOnce.CompareAndSwap(false, true) {
				cur, tag, rerr := leases.Read(f.ctx)
				if rerr == nil {
					cur.Retired = true
					cur.Standby = ""
					cur.AutoFailover = false
					cur.Counter++
					_ = leases.writeLease(f.ctx, tag, cur)
				}
			}
		},
	}

	_, _, err = d.ownStoppedPrimary(f.ctx)
	if !errors.Is(err, errTryAgain) {
		t.Fatalf("ownStoppedPrimary err = %v, want errTryAgain", err)
	}
	record, _, err := ownerFor(db, 0).load()
	must(t, err)
	if record.Blocked != "" {
		t.Fatalf("ownStoppedPrimary falsely blocked node: %+v", record)
	}
}

type interceptObjectStore struct {
	objectStore
	afterPut func(key string)
	onPut    func(key string)
}

func (s *interceptObjectStore) Put(ctx context.Context, key string, headers http.Header, body io.Reader, size int64, sha string) error {
	if s.onPut != nil {
		s.onPut(key)
	}
	err := s.objectStore.Put(ctx, key, headers, body, size, sha)
	if err == nil && s.afterPut != nil {
		s.afterPut(key)
	}
	return err
}

// Forget encountering a 412 precondition failure must still clear Standby on
// retry instead of silently re-writing the old Standby back.
func TestForgetRetriesAfter412AndStillClearsStandby(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	// Inject a concurrent ETag change right before Forget's first lease PUT
	// (simulating a standby write that bumped ETag while Standby is still set).
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	var armed, bumped atomic.Bool
	a, _ := fixtureAuthority(t, f, true, &offset, func(store *LeaseStore) {
		store.objects = &interceptObjectStore{
			objectStore: store.objects,
			onPut: func(key string) {
				if key == "lease" && armed.Load() && bumped.CompareAndSwap(false, true) {
					cur, tag, rerr := leases.Read(f.ctx)
					if rerr == nil {
						cur.Counter++
						_ = leases.writeLease(f.ctx, tag, cur)
					}
				}
			},
		}
	})
	must(t, a.Confirm(f.ctx))
	armed.Store(true)

	must(t, a.Forget(f.ctx, f.replica.Node))
	after, _, err := leases.Read(f.ctx)
	must(t, err)
	if !bumped.Load() {
		t.Fatal("the concurrent change was never made")
	}
	if after.Standby != "" || after.AutoFailover {
		t.Fatalf("Forget returned nil after 412 but Standby was not cleared: %+v", after)
	}
}

func TestRevokeCancelsAnAcceptedHandoff(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, false, &offset)
	b, err := OpenLeaseStore(f.replica)
	must(t, err)
	// The primary has accepted the request; the standby then leaves.
	outcome, err := b.Revoke(f.ctx)
	must(t, err)
	if outcome != MemberDone {
		t.Fatal(outcome)
	}
	err = a.submit(mutation{ctx: f.ctx, request: handoff{To: b.Node}, pos: &Position{"20300101T000000Z-0001", 1, time.Now()}})
	if !errors.Is(err, ErrStandbyGone) {
		t.Fatalf("handed over to a node that left: %v", err)
	}
	l, _, err := b.Read(f.ctx)
	must(t, err)
	if l.Holder != f.primary.Node || !a.Serving() {
		t.Fatalf("primary gave up: %+v", l)
	}
}

// A claim whose reply was lost is superseded before revoke reports success.
func TestRevokeSupersedesADelayedClaim(t *testing.T) {
	f := newFixture(t)
	var offset atomic.Int64
	a, _ := fixtureAuthority(t, f, true, &offset)
	b, err := OpenLeaseStore(f.replica)
	must(t, err)
	before, etag, err := b.Read(f.ctx)
	must(t, err)
	a.Fence()
	f.r2.delayNextPut("test/lease")
	if err := b.transfer(f.ctx, before, etag, b.Node, nil, "claim-token", time.Now()); err == nil {
		t.Fatal("expected an unknown claim result")
	}
	outcome, err := b.Revoke(f.ctx)
	must(t, err)
	if outcome != MemberDone {
		t.Fatal(outcome)
	}
	if code := f.r2.finishDelayedPut(t); code != http.StatusPreconditionFailed {
		t.Fatalf("the earlier claim still landed: %d", code)
	}
	l, _, err := b.Read(f.ctx)
	must(t, err)
	if l.Holder != f.primary.Node || l.Standby != "" {
		t.Fatalf("lease after revoke: %+v", l)
	}
}

func TestSameNameIsADifferentNode(t *testing.T) {
	one, err := NewNodeID("tokyo")
	must(t, err)
	two, err := NewNodeID("tokyo")
	must(t, err)
	if one == two || ShortName(one) != "tokyo" {
		t.Fatal(one, two)
	}
	if got := displayName(one, Lease{Holder: one, Standby: "osaka-00000000"}); got != "tokyo" {
		t.Fatal(got)
	}
	if got := displayName(one, Lease{Holder: two, Standby: one}); got != one {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "-x", "a b", string(make([]byte, 60))} {
		if _, err := NewNodeID(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
