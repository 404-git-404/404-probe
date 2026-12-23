package ha

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Primary ha leave --r2-lost must re-verify R2 and the public address after the
// operator answers the confirmation prompt, so a peer that took over while the
// prompt waited cannot end up paired with a restored single Server.
func TestSetupPrimaryLeaveWithoutR2RechecksAfterConfirmation(t *testing.T) {
	r2Lost(t)
	ctx := context.Background()
	w, primary, beta := joined(t)
	peer := beta.node(t)
	node := primary.node(t)
	term := w.live()[0].Term
	must(t, writeLocalJSON(primary.at(WorkDirectory+"/"+membershipFile), membership{node, peer, term}))
	primary.answers["节点名"] = ShortName(peer)

	t.Run("R2 recovers during prompt", func(t *testing.T) {
		w.r2.fault = "offline"
		s := primary.setup()
		s.R2Lost = true
		s.Status = func(context.Context, string) (int, error) { return statusNoConnector, nil }
		s.Console = askHook{primary, func() { w.r2.fault = "" }}
		err := s.Leave(ctx)
		if !errors.Is(err, errR2Readable) {
			t.Fatalf("got %v, want %v", err, errR2Readable)
		}
		if primary.paired() != "" || !primary.unit(daemonUnitName).active || !primary.unit(tunnelUnitName).active || !primary.unit(serverUnitName).active {
			t.Fatalf("primary not restored: %q", primary.paired())
		}
		if live := w.live(); len(live) != 1 || live[0].Retired || live[0].Holder != node {
			t.Fatalf("lease altered unexpectedly: %+v", live)
		}
	})

	t.Run("peer appears on public address during prompt", func(t *testing.T) {
		w.r2.fault = "offline"
		var publicCode atomic.Int32
		publicCode.Store(statusNoConnector)
		s := primary.setup()
		s.R2Lost = true
		s.Status = func(context.Context, string) (int, error) { return int(publicCode.Load()), nil }
		s.Console = askHook{primary, func() { publicCode.Store(http.StatusOK) }}
		err := s.Leave(ctx)
		if err == nil || !strings.Contains(err.Error(), "HTTP 200") {
			t.Fatalf("got %v, want HTTP 200 refusal", err)
		}
		if primary.paired() != "" || !primary.unit(daemonUnitName).active || !primary.unit(tunnelUnitName).active || !primary.unit(serverUnitName).active {
			t.Fatalf("primary not restored: %q", primary.paired())
		}
	})
}

type activatingServerUnits struct {
	UnitControl
	serverStopped bool
	stops         []string
}

func (u *activatingServerUnits) State(ctx context.Context, unit string) (ServiceState, error) {
	if unit == serverUnitName && !u.serverStopped {
		return ServiceState{Active: false, Stopped: false}, nil
	}
	return u.UnitControl.State(ctx, unit)
}

func (u *activatingServerUnits) Stop(ctx context.Context, unit string) error {
	u.stops = append(u.stops, unit)
	if unit == serverUnitName {
		u.serverStopped = true
	}
	return u.UnitControl.Stop(ctx, unit)
}

// ha r2-key must still stop a primary Server that is mid-start (activating),
// otherwise it could keep running with the old R2 key.
func TestSetupR2KeyStopsActivatingPrimaryServer(t *testing.T) {
	ctx := context.Background()
	_, primary, _ := joined(t)
	primary.secret = "new-access-key-0123456789abcdef"
	s := primary.setup()
	units := &activatingServerUnits{UnitControl: s.Units}
	s.Units = units
	s.Probe = func(context.Context, string) bool { return true }
	must(t, s.R2Key(ctx))
	stoppedServer := false
	for _, unit := range units.stops {
		if unit == serverUnitName {
			stoppedServer = true
		}
	}
	if !stoppedServer {
		t.Fatalf("activating primary server was not stopped: %v", units.stops)
	}
}

// SaveAgentSeen must not resurrect a removed record or overwrite a newer term
// or Blocked flag written after the Server gave up ownership.
func TestSaveAgentSeenDoesNotOverwriteNewerOrRemovedOwner(t *testing.T) {
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		name  string
		alter func(t *testing.T, f fixture, rec ownerFile)
		check func(t *testing.T, rec ownerFile)
	}{
		{
			name: "removed",
			alter: func(t *testing.T, _ fixture, rec ownerFile) {
				must(t, rec.remove())
			},
			check: func(t *testing.T, rec ownerFile) {
				_, found, err := rec.load()
				must(t, err)
				if found {
					t.Fatal("SaveAgentSeen resurrected removed .ha-owner")
				}
			},
		},
		{
			name: "newer term",
			alter: func(t *testing.T, _ fixture, rec ownerFile) {
				r, found, err := rec.load()
				must(t, err)
				if !found {
					t.Fatal("missing initial .ha-owner")
				}
				r.Term++
				r.Confirmed = "newer-token"
				must(t, rec.save(r))
			},
			check: func(t *testing.T, rec ownerFile) {
				r, found, err := rec.load()
				must(t, err)
				if !found || r.Confirmed != "newer-token" {
					t.Fatalf("SaveAgentSeen overwrote newer term record: %+v", r)
				}
			},
		},
		{
			name: "blocked on disk",
			alter: func(t *testing.T, _ fixture, rec ownerFile) {
				r, found, err := rec.load()
				must(t, err)
				if !found {
					t.Fatal("missing initial .ha-owner")
				}
				r.Blocked = blockedDuplicate
				must(t, rec.save(r))
			},
			check: func(t *testing.T, rec ownerFile) {
				r, found, err := rec.load()
				must(t, err)
				if !found || r.Blocked != blockedDuplicate {
					t.Fatalf("SaveAgentSeen cleared Blocked flag: %+v", r)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var offset atomic.Int64
			a, _ := fixtureAuthority(t, f, false, &offset)
			seen := now
			must(t, a.WatchDatabase(f.ctx, func(context.Context) (int64, error) { return seen, nil }))
			a.Close()
			seen = now - time.Hour.Milliseconds()
			rec := ownerFor(f.db, 0)
			tc.alter(t, f, rec)
			a.SaveAgentSeen()
			tc.check(t, rec)
		})
	}
}

// lostData must not falsely block automatic takeover when an idle primary had
// a fresh pending write right before failing, or had just rotated cleanly before
// its next metadata report; it must still block when stalled past the limit.
func TestLostDataIdlePendingAndPostRotation(t *testing.T) {
	f := newFixture(t)
	f.replica.PublicOrigin = "https://probe.test"
	leases, err := OpenLeaseStore(f.replica)
	must(t, err)
	d, err := NewDaemon(DaemonOptions{
		Config: f.replica, Version: fixtureVersion, Database: filepath.Join(f.dir, "standby.db"),
		Runtime: filepath.Join(f.dir, "run"), Work: filepath.Join(f.dir, "work"),
		Services: &promotionServices{units: map[string]bool{}},
		Install:  func(context.Context, string, string, uint64) error { return nil },
		Retire:   func(context.Context, uint64) error { return nil },
	})
	must(t, err)

	now := time.Now().UTC().Truncate(time.Second)
	l := Lease{Holder: f.primary.Node, Standby: f.replica.Node, Term: 2, RenewedAt: now}
	baseLocal := progress{
		Head:     Head{Generation: "20261222T100000Z-aaaa", Term: 2},
		Sequence: 5,
		At:       now.Add(-2 * time.Hour),
	}

	writeReport := func(st nodeState) {
		must(t, putJSON(f.ctx, leases.settings, "nodes/"+f.primary.Node, nil, st))
	}

	t.Run("idle primary with 5s pending write", func(t *testing.T) {
		stalled := now.Add(-5 * time.Second)
		writeReport(nodeState{
			Role: "primary", Term: 2, Generation: baseLocal.Head.Generation, Sequence: 5,
			PendingBytes: 4096, Stalled: &stalled, Updated: now,
		})
		lost, known := d.lostData(f.ctx, l, baseLocal)
		if !known || lost >= staleDataLimit {
			t.Fatalf("got lost=%v known=%v, want < %v", lost, known, staleDataLimit)
		}
	})

	t.Run("primary stalled for 45 minutes still blocks", func(t *testing.T) {
		stalled := now.Add(-45 * time.Minute)
		writeReport(nodeState{
			Role: "primary", Term: 2, Generation: baseLocal.Head.Generation, Sequence: 5,
			PendingBytes: 4096, Stalled: &stalled, Updated: now,
		})
		lost, known := d.lostData(f.ctx, l, baseLocal)
		if !known || lost < staleDataLimit {
			t.Fatalf("got lost=%v known=%v, want >= %v", lost, known, staleDataLimit)
		}
	})

	t.Run("idle primary rotated cleanly before next metadata report", func(t *testing.T) {
		writeReport(nodeState{
			Role: "primary", Term: 2, Generation: "20261222T100000Z-aaaa", Sequence: 5,
			PendingBytes: 0, Updated: now.Add(-20 * time.Second),
		})
		rotatedLocal := progress{
			Head: Head{
				Generation: "20261222T120000Z-bbbb", Term: 2,
				FromGen: "20261222T100000Z-aaaa", FromSeq: 5,
			},
			Sequence: 0,
			At:       now.Add(-40 * time.Minute),
		}
		lost, known := d.lostData(f.ctx, l, rotatedLocal)
		if !known || lost >= staleDataLimit {
			t.Fatalf("got lost=%v known=%v, want < %v", lost, known, staleDataLimit)
		}
	})
}

// probePublic should probe at most 3 times (not 6) when no connector answers.
func TestProbePublicSendsThreeRequestsWhenIdle(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(statusNoConnector)
	}))
	defer srv.Close()
	term, alone := probePublic(context.Background(), srv.URL)
	if term != 0 || alone {
		t.Fatalf("got term=%d alone=%v", term, alone)
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("probePublic sent %d requests, want 3", got)
	}
}

// A successful rotation clears previous BaseError even if ctx was cancelled
// immediately afterward (e.g. a handoff paused the publisher right after save).
func TestPublishSuccessClearsBaseErrorWhenContextCancelled(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	p.noteRotation(true, os.ErrDeadlineExceeded)
	p.mu.Lock()
	p.rebuildAt = time.Time{} // allow immediate retry
	p.mu.Unlock()
	if p.Status().BaseError == "" {
		t.Fatal("expected BaseError to be set")
	}
	pubCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	p.objects = &interceptObjectStore{
		objectStore: p.objects,
		afterPut: func(key string) {
			if key == "head" {
				cancel()
			}
		},
	}
	must(t, p.publish(pubCtx))
	if status := p.Status(); status.BaseError != "" {
		t.Fatalf("BaseError not cleared after successful rotation with cancelled ctx: %q", status.BaseError)
	}
	p.mu.Lock()
	failures := p.rebuildFailures
	p.mu.Unlock()
	if failures != 0 {
		t.Fatalf("rebuildFailures = %d, want 0", failures)
	}
}
