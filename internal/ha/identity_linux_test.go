package ha

import (
	"context"
	"errors"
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
