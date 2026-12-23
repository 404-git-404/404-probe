package ha

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/backup"
)

func TestHeadConfirmationResolvesADeferredRotation(t *testing.T) {
	for _, name := range []string{"confirmation-wins", "rotation-wins", "restart-before-confirmation"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			store, p := f.start()
			defer store.Close()
			must(t, p.publish(f.ctx))
			old := p.journal.state.Head
			p.now = func() time.Time { return old.Published.Add(baseInterval) }
			f.r2.delayNextPut("test/head")
			if err := p.publish(f.ctx); err == nil {
				t.Fatal("rotation PUT should have an unknown outcome")
			}
			if p.checkedHead {
				t.Fatal("ambiguous rotation left publisher free to send segments")
			}
			if name == "rotation-wins" {
				if code := f.r2.finishDelayedPut(t); code != http.StatusOK {
					t.Fatalf("rotation did not win before confirmation: %d", code)
				}
			}
			if name == "restart-before-confirmation" {
				var err error
				p, err = newPrimary(f.ctx, f.primary, store, p.version, p.paths, p.log)
				must(t, err)
			}
			p.now = func() time.Time { return old.Published.Add(time.Minute) }
			must(t, writeTest(f.ctx, store, 1))
			_, err := store.CheckpointWAL(f.ctx)
			must(t, err)
			must(t, p.publish(f.ctx))
			if name == "rotation-wins" {
				if !p.journal.state.Head.Base || p.journal.state.Head.Generation == old.Generation {
					t.Fatal("publisher did not rebuild the stream after a delayed rotation won")
				}
				if f.r2.puts["test/"+segmentKey(old.Generation, 1)] != 0 {
					t.Fatal("publisher extended the superseded generation")
				}
			} else {
				if code := f.r2.finishDelayedPut(t); code != http.StatusPreconditionFailed {
					t.Fatalf("deferred rotation survived confirmation: %d", code)
				}
				if p.journal.state.Head.Generation != old.Generation || p.journal.state.Sequence != 1 {
					t.Fatal("publisher should continue the confirmed generation")
				}
			}
			_, err = store.CheckpointWAL(f.ctx)
			must(t, err)
			s := f.standby("replica")
			f.drain(s)
			f.compare(s.database())
		})
	}
}

func TestConfigConfirmationRejectsLateOverwrite(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	env := filepath.Join(f.dir, backup.EnvironmentName)
	p.paths = map[string]string{backup.EnvironmentName: env}
	first := []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://first.invalid\n")
	must(t, os.WriteFile(env, first, 0600))
	must(t, p.publish(f.ctx))
	f.r2.delayNextPut("test/" + configKey(p.Term))
	must(t, os.WriteFile(env, []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://delayed.invalid\n"), 0600))
	if err := p.uploadConfig(f.ctx); err == nil {
		t.Fatal("configuration PUT should have an unknown outcome")
	}
	must(t, os.WriteFile(env, first, 0600))
	must(t, p.uploadConfig(f.ctx))
	if code := f.r2.finishDelayedPut(t); code != http.StatusPreconditionFailed {
		t.Fatalf("old configuration survived the conditional rewrite: %d", code)
	}
	s := f.standby("replica")
	must(t, s.fetchConfig(f.ctx))
	data, err := os.ReadFile(filepath.Join(s.dir, "config-1.json"))
	must(t, err)
	var bundle configPackage
	must(t, json.Unmarshal(data, &bundle))
	if string(bundle.Files[backup.EnvironmentName]) != string(first) {
		t.Fatal("replica configuration did not retain the chosen content")
	}
}

func TestHeadPublicationWaitsForItsTermConfig(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	env := filepath.Join(f.dir, backup.EnvironmentName)
	p.paths = map[string]string{backup.EnvironmentName: env}
	must(t, os.WriteFile(env, []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://old.invalid\n"), 0600))
	must(t, p.publish(f.ctx))
	must(t, store.Close())

	f.primary.Term = 2
	store, p = f.start()
	defer store.Close()
	p.paths = map[string]string{backup.EnvironmentName: env}
	chosen := []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://new.invalid\n")
	must(t, os.WriteFile(env, chosen, 0600))
	f.r2.delayNextPut("test/" + configKey(2))
	if err := p.publish(f.ctx); err == nil {
		t.Fatal("unexpected success while term 2 configuration is unavailable")
	}
	head, _, err := readHead(f.ctx, p.settings)
	must(t, err)
	if head.Term != 1 {
		t.Fatalf("published head term %d without its configuration", head.Term)
	}
	if code := f.r2.finishDelayedPut(t); code != http.StatusOK {
		t.Fatalf("delayed configuration PUT: %d", code)
	}
	retryNow(p)
	must(t, p.publish(f.ctx))
	head, _, err = readHead(f.ctx, p.settings)
	must(t, err)
	if head.Term != 2 {
		t.Fatalf("head still has term %d", head.Term)
	}
	s := f.standby("replica")
	must(t, s.fetchConfig(f.ctx))
	if _, err := os.Stat(filepath.Join(s.dir, "config-1.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replica followed the wrong term's configuration: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, "config-2.json"))
	must(t, err)
	var bundle configPackage
	must(t, json.Unmarshal(data, &bundle))
	if string(bundle.Files[backup.EnvironmentName]) != string(chosen) {
		t.Fatal("replica loaded a different term's configuration")
	}
}

func TestStandbyRejectsRotationBehindAppliedPosition(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	must(t, writeTest(f.ctx, store, 1))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	published, etag, err := readHead(f.ctx, p.settings)
	must(t, err)
	before := s.local
	if before.Sequence == 0 {
		t.Fatal("replica did not apply a segment")
	}
	gen, err := nextGeneration(published.Published, published.Generation)
	must(t, err)
	stale := published
	stale.Generation, stale.Base = gen, false
	stale.FromGen, stale.FromSeq = published.Generation, before.Sequence-1
	must(t, putJSON(f.ctx, p.settings, "head", http.Header{"If-Match": {etag}}, stale))
	s.headAt = time.Time{}
	if _, err := s.step(f.ctx); err == nil || err.Error() != "HA head starts before the applied replica position" {
		t.Fatalf("expected a backwards-rotation error, got %v", err)
	}
	if after := s.local; after.Head.Generation != before.Head.Generation || after.Sequence != before.Sequence {
		t.Fatal("replica position changed after rejecting the stale rotation")
	}
}

func TestRepeatedReplicaCorruptionRequestsFreshBase(t *testing.T) {
	for _, name := range []string{"segment", "base", "missing base"} {
		t.Run(name, func(t *testing.T) {
			base := name != "segment"
			f := newFixture(t)
			store, p := f.start()
			defer store.Close()
			must(t, p.publish(f.ctx))
			old := p.journal.state.Head
			s := f.standby("replica")
			key := baseKey(old.Generation)
			if !base {
				f.drain(s)
				must(t, writeTest(f.ctx, store, 1))
				_, err := store.CheckpointWAL(f.ctx)
				must(t, err)
				must(t, p.publish(f.ctx))
				key = segmentKey(old.Generation, 1)
			}
			f.r2.mu.Lock()
			if name == "missing base" {
				delete(f.r2.objects, "test/"+key)
			} else {
				object := f.r2.objects["test/"+key]
				object.data[len(object.data)-1] ^= 1
			}
			f.r2.mu.Unlock()
			tryCorrupt := func() *badReplicaObject {
				t.Helper()
				more, err := s.step(f.ctx)
				var bad *badReplicaObject
				if more || !errors.As(err, &bad) || !errors.Is(err, errReplicaCorrupt) {
					t.Fatalf("expected corrupt %s, got progress=%v error=%v", name, more, err)
				}
				return bad
			}
			retry, err := s.recoverObject(tryCorrupt())
			must(t, err)
			if !retry || s.fault.needsBase() {
				t.Fatal("first failure should rebuild")
			}
			if _, err := os.Stat(s.database()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("first failure did not discard the local image")
			}
			s = f.standby("replica")
			if !base {
				// A transient base fault while rebuilding must not erase
				// the outstanding failure for the segment.
				f.r2.mu.Lock()
				b := f.r2.objects["test/"+baseKey(old.Generation)].data
				b[len(b)-1] ^= 1
				f.r2.mu.Unlock()
				retry, err := s.recoverObject(tryCorrupt())
				must(t, err)
				if !retry {
					t.Fatal("first base failure should retry")
				}
				f.r2.mu.Lock()
				b[len(b)-1] ^= 1
				f.r2.mu.Unlock()
				more, err := s.step(f.ctx)
				must(t, err)
				if !more || s.local.Sequence != 0 {
					t.Fatal("local replica did not reload the current base")
				}
			}
			retry, err = s.recoverObject(tryCorrupt())
			must(t, err)
			if retry || !s.fault.needsBase() {
				t.Fatal("second failure should request a new generation")
			}
			must(t, s.report(f.ctx))
			var node nodeState
			must(t, json.Unmarshal(f.r2.objects["test/nodes/replica"].data, &node))
			if !node.NeedsBase || node.Generation != old.Generation {
				t.Fatalf("recovery state not visible to primary: %+v", node)
			}
			must(t, p.checkReplicaRepair(f.ctx, old))
			must(t, p.publish(f.ctx))
			next := p.journal.state.Head
			if next.Generation == old.Generation || !next.Base || next.RepairAt == nil {
				t.Fatalf("repair must publish a base-only head: %+v", next)
			}
			s = f.standby("replica")
			f.drain(s)
			if s.fault.needsBase() || s.local.Head.Generation != next.Generation {
				t.Fatal("standby did not recover from replacement generation")
			}
			_, err = store.CheckpointWAL(f.ctx)
			must(t, err)
			f.compare(s.database())
			must(t, putJSON(f.ctx, s.settings, "nodes/"+s.Node, nil, nodeState{
				Role: "standby", NeedsBase: true, Generation: next.Generation, Term: next.Term,
			}))
			p, err = newPrimary(f.ctx, f.primary, store, "test", nil, p.log)
			must(t, err)
			must(t, p.checkReplicaRepair(f.ctx, next))
			must(t, p.publish(f.ctx))
			if p.Status().Generation != next.Generation {
				t.Fatal("repair cooldown did not survive restart")
			}
			p.now = func() time.Time { return next.RepairAt.Add(time.Hour) }
			must(t, p.publish(f.ctx))
			if p.Status().Generation == next.Generation {
				t.Fatal("repair request was ignored after cooldown")
			}
		})
	}
}

func TestStandbyRejectsHeadWithLowerTermBeforeReplay(t *testing.T) {
	f := newFixture(t)
	f.primary.Term = 2
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	must(t, writeTest(f.ctx, store, 1))
	p.poll(f.ctx)
	must(t, p.publish(f.ctx))
	head := p.journal.state.Head
	head.Term = 1
	must(t, putJSON(f.ctx, p.settings, "head", nil, head))
	s = f.standby("replica")
	for range 2 {
		more, err := s.step(f.ctx)
		if more || err == nil || errors.Is(err, errReplicaCorrupt) {
			t.Fatalf("stale head should block without rebuilding: %v %v", more, err)
		}
	}
	if s.local.Sequence != 0 || s.local.Head.Term != 2 || s.fault.needsBase() ||
		f.r2.gets["test/"+segmentKey(head.Generation, 1)] != 1 { // Only the original end-of-stream GET.
		t.Fatal("lower-term head changed replica state")
	}
}

func TestStandbyInterruptedDownloadIsTransientNotCorrupt(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	gen := p.Status().Generation
	baseGetsBefore := f.r2.gets["test/"+baseKey(gen)]

	must(t, writeTest(f.ctx, store, 1))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))

	f.r2.mu.Lock()
	f.r2.dropGetKey = "test/" + segmentKey(gen, 1)
	f.r2.mu.Unlock()

	more, err := s.step(f.ctx)
	if more || err == nil {
		t.Fatalf("expected download error, got more=%v err=%v", more, err)
	}
	var bad *badReplicaObject
	if errors.As(err, &bad) || errors.Is(err, errReplicaCorrupt) {
		t.Fatalf("mid-download disconnect misclassified as corrupt object: %v", err)
	}
	if !errors.Is(err, errDownloadInterrupted) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("unexpected download error text: %v", err)
	}
	if s.fault.needsBase() || len(s.fault.Failures) != 0 {
		t.Fatalf("transient disconnect recorded replica fault: %+v", s.fault)
	}
	ready, err := ReplicaReady(s.dir)
	must(t, err)
	if !ready {
		t.Fatal("transient disconnect invalidated healthy local replica")
	}

	// Next step succeeds and replays the segment without re-downloading the base.
	f.drain(s)
	if f.r2.gets["test/"+baseKey(gen)] != baseGetsBefore {
		t.Fatalf("standby re-downloaded base after transient disconnect: %d -> %d", baseGetsBefore, f.r2.gets["test/"+baseKey(gen)])
	}
	f.compare(s.database())
}

func TestAbortedBrokenRotateClearsTracking(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()

	f.r2.mu.Lock()
	f.r2.failBasePut = true
	f.r2.mu.Unlock()

	if err := p.publish(f.ctx); err == nil {
		t.Fatal("expected initial base upload to fail")
	}
	p.mu.Lock()
	tracking := p.journal.tracking
	broken := p.journal.state.Broken
	pending := p.journal.state.Bytes
	p.mu.Unlock()
	if tracking || !broken || pending != 0 {
		t.Fatalf("aborted broken rotate left tracking active: tracking=%v broken=%v pending=%d", tracking, broken, pending)
	}
	// Polling while still broken should not accumulate useless chunks.
	must(t, writeTest(f.ctx, store, 1))
	p.poll(f.ctx)
	if p.Status().PendingBytes != 0 {
		t.Fatalf("poll accumulated %d pending bytes while stream is broken", p.Status().PendingBytes)
	}
	// Once R2 recovers, rotate succeeds and standby matches.
	retryNow(p)
	must(t, p.publish(f.ctx))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	f.compare(s.database())
}

// retryNow lets a failed rotation be tried again without waiting.
func retryNow(p *Primary) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rotateAt, p.rebuildAt = time.Time{}, time.Time{}
}
