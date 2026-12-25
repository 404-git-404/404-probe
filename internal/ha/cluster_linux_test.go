package ha

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

type simulatedRequest struct {
	key     string
	headers http.Header
	data    []byte
}
type simulatedR2 struct {
	items    map[string]simulatedRequest
	fault    string
	inFlight []simulatedRequest
	after    func() // runs once a faulty write has been attempted
}

func (s *simulatedR2) Head(ctx context.Context, key string) (http.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.fault == "offline" {
		return nil, context.DeadlineExceeded
	}
	if s.fault == "denied" {
		return nil, backup.ErrObjectDenied
	}
	o, ok := s.items[key]
	if !ok {
		return nil, backup.ErrObjectMissing
	}
	meta := o.headers.Clone()
	meta.Set("ETag", digest(o.data))
	return meta, nil
}
func (s *simulatedR2) Get(ctx context.Context, key string) (io.ReadCloser, http.Header, error) {
	meta, err := s.Head(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	return io.NopCloser(bytes.NewReader(s.items[key].data)), meta, nil
}
func (s *simulatedR2) execute(o simulatedRequest) error {
	cur, exists := s.items[o.key]
	if o.headers.Get("If-None-Match") == "*" && exists || o.headers.Get("If-Match") != "" && (!exists || o.headers.Get("If-Match") != digest(cur.data)) {
		return backup.ErrObjectPrecondition
	}
	s.items[o.key] = o
	return nil
}
func (s *simulatedR2) Put(ctx context.Context, key string, h http.Header, r io.Reader, _ int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	o := simulatedRequest{key, h.Clone(), data}
	if o.headers == nil {
		o.headers = make(http.Header)
	}
	if s.fault != "" && s.after != nil {
		defer s.after()
	}
	switch s.fault {
	case "offline", "drop":
		return context.DeadlineExceeded
	case "hold":
		s.inFlight = append(s.inFlight, o)
		return context.DeadlineExceeded
	case "lose-reply":
		if err := s.execute(o); err != nil {
			return err
		}
		return context.DeadlineExceeded
	default:
		return s.execute(o)
	}
}
func (s *simulatedR2) Delete(ctx context.Context, key, etag string) error {
	h, err := s.Head(ctx, key)
	if err != nil {
		return err
	}
	if etag != "" && h.Get("ETag") != etag {
		return backup.ErrObjectPrecondition
	}
	delete(s.items, key)
	return nil
}
func (s *simulatedR2) List(_ context.Context, prefix string) ([]backup.ListedObject, error) {
	var out []backup.ListedObject
	for key, item := range s.items {
		if strings.HasPrefix(key, prefix) {
			out = append(out, backup.ListedObject{Name: key, ETag: digest(item.data)})
		}
	}
	return out, nil
}

// simulatedAuthority continues an installation: records is its disk.
func simulatedAuthority(t *testing.T, l Lease, etag string, s *LeaseStore, runtime string, now *moment, records ownerFile) *Authority {
	record, _, err := records.load()
	must(t, err)
	return &Authority{store: s, runtime: runtime, version: l.Version, schema: l.Schema, etag: etag, lease: l, last: *now,
		now: func() (moment, error) { return *now, nil }, desired: l.AutoFailover, armed: l.AutoFailover, serving: true,
		owner: record, records: records, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

func testDelayedObject(t *testing.T, ctx context.Context, i int, rng *rand.Rand, counts map[string]int) {
	t.Helper()
	class := []string{"head", "segment", "base", "config", "events", "handoff", "nodes", "delete"}[rng.IntN(8)]
	counts["object:"+class]++
	keys := map[string][2]string{
		"head": {"head", "head"}, "segment": {"gen/G/seg/18", "gen/G/seg/18"}, "base": {"gen/G1/base", "gen/G2/base"},
		"config": {"config/1", "config/2"}, "events": {"events", "events"}, "handoff": {"handoff", "handoff"},
		"nodes": {"nodes/A", "nodes/B"}, "delete": {"gen/G1/seg/1", "gen/G2/seg/1"},
	}
	key := keys[class]
	store := &simulatedR2{items: map[string]simulatedRequest{}}
	lease := &LeaseStore{settings: settings{objects: store}}
	etag := ""
	if class != "segment" && class != "base" {
		must(t, lease.write(ctx, key[0], "", "before"))
		meta, err := store.Head(ctx, key[0])
		must(t, err)
		etag = meta.Get("ETag")
	}
	old := func() error {
		if class == "delete" {
			return store.Delete(ctx, key[0], etag)
		}
		return lease.write(ctx, key[0], etag, "late-old")
	}
	before := rng.IntN(2) == 0
	if before {
		must(t, old())
	}
	newTag := ""
	if meta, err := store.Head(ctx, key[1]); err == nil {
		newTag = meta.Get("ETag")
	}
	if class == "segment" && before {
		key[1] = "gen/G/seg/19"
		newTag = ""
	}
	must(t, lease.write(ctx, key[1], newTag, "new"))
	if !before {
		err := old()
		if class != "delete" && key[0] == key[1] && !errors.Is(err, backup.ErrObjectPrecondition) {
			t.Fatalf("round=%d %s: old operation crossed a conditional barrier: %v", i, class, err)
		}
		counts["objects-cross-term"]++
	}
	var latest string
	_, err := lease.read(ctx, key[1], &latest)
	must(t, err)
	if latest != "new" {
		t.Fatalf("round=%d reused stale %s: %q", i, class, latest)
	}
}

// testMembership sends a standby registration, revocation or retirement
// through a faulty R2 and checks that a later confirmed state is never undone.
func testMembership(t *testing.T, ctx context.Context, i int, rng *rand.Rand, counts map[string]int) {
	t.Helper()
	store := &simulatedR2{items: map[string]simulatedRequest{}}
	a := &LeaseStore{settings: settings{Config: Config{Node: "A"}, objects: store}}
	b := &LeaseStore{settings: settings{Config: Config{Node: "B"}, objects: store}}
	now := time.Unix(1900000000, 0)
	must(t, a.Create(ctx, fixtureVersion, storage.SupportedSchemaVersion(), false, now))
	action := []string{"register", "revoke", "retire"}[rng.IntN(3)]
	if action != "register" {
		outcome, err := b.Register(ctx)
		must(t, err)
		if outcome != MemberDone {
			t.Fatalf("round=%d register: %s", i, outcome)
		}
	}
	fault := []string{"hold", "drop", "lose-reply"}[rng.IntN(3)]
	counts["member:"+action+":"+fault]++
	store.fault = fault
	// One attempt only: the retry loop would outlast the fault.
	short, cancel := context.WithCancel(ctx)
	owned := func(Lease) bool { return true }
	store.after = cancel
	switch action {
	case "register":
		_, _ = b.Register(short)
	case "revoke":
		_, _ = b.Revoke(short)
	case "retire":
		_, _ = a.Retire(short, owned)
	}
	store.fault, store.after = "", nil
	cancel()
	// Somebody then confirms a different state on top of what they read.
	var outcome string
	var err error
	switch action {
	case "register":
		outcome, err = b.Revoke(ctx)
	case "revoke":
		outcome, err = b.Revoke(ctx)
	case "retire":
		l, etag, readErr := a.Read(ctx)
		must(t, readErr)
		if !l.Retired {
			l.Counter++
			must(t, a.writeLease(ctx, etag, l))
		}
		outcome = MemberDone
	}
	must(t, err)
	before, _, err := a.Read(ctx)
	must(t, err)
	for _, op := range store.inFlight {
		if err := store.execute(op); err == nil && outcome == MemberDone {
			after, _, readErr := a.Read(ctx)
			must(t, readErr)
			// A held write may only land if nothing was written after it.
			if before.Standby != after.Standby && action != "register" || before.Retired != after.Retired && action != "retire" {
				t.Fatalf("round=%d %s: stale write changed %+v to %+v", i, action, before, after)
			}
			if action == "revoke" {
				t.Fatalf("round=%d a revoked slot was written by an old request", i)
			}
		}
		counts["member:late"]++
	}
	l, etag, err := a.Read(ctx)
	must(t, err)
	if action != "retire" && l.Standby != "" {
		t.Fatalf("round=%d %s left %q eligible", i, action, l.Standby)
	}
	if action != "retire" {
		if err := a.transfer(ctx, l, etag, "B", nil, "token", now); err == nil {
			t.Fatalf("round=%d transferred to a node that is not the standby", i)
		}
	}
}

func TestVirtualClusterLeaseFaults(t *testing.T) {
	const seed = 19051222
	const rounds = 10000
	rng := rand.New(rand.NewPCG(seed, 52107))
	runtime := t.TempDir()
	counts := map[string]int{}
	ctx := t.Context()
	for i := 0; i < rounds; i++ {
		testDelayedObject(t, ctx, i, rng, counts)
		testMembership(t, ctx, i, rng, counts)
		func() {
			store := &simulatedR2{items: map[string]simulatedRequest{}}
			aStore := &LeaseStore{settings: settings{Config: Config{Node: "A"}, objects: store}}
			bStore := &LeaseStore{settings: settings{Config: Config{Node: "B"}, objects: store}}
			clockA := moment{wall: time.Unix(1900000000, 0), boot: time.Hour}
			clockB := clockA
			kind := []string{"auto", "manual", "force", "enable"}[rng.IntN(4)]
			counts[kind]++
			must(t, aStore.Create(ctx, fixtureVersion, storage.SupportedSchemaVersion(), kind == "auto", clockA.wall))
			outcome, err := bStore.Register(ctx)
			must(t, err)
			if outcome != MemberDone {
				t.Fatalf("seed=%d round=%d register: %s", seed, i, outcome)
			}
			l, etag, err := aStore.Read(ctx)
			must(t, err)
			recordsA := ownerFile{path: filepath.Join(runtime, "a-owner")}
			recordsB := ownerFile{path: filepath.Join(runtime, "b-owner")}
			must(t, recordsA.remove())
			must(t, recordsB.remove())
			a := simulatedAuthority(t, l, etag, aStore, runtime, &clockA, recordsA)
			must(t, a.renew(ctx))
			l, etag, err = aStore.Read(ctx)
			must(t, err)
			da, db := Daemon{last: l, lastETag: etag}, Daemon{}
			da.observe(l, etag, clockA)
			db.observe(l, etag, clockB)
			fault := []string{"hold", "drop", "lose-reply", "offline", ""}[rng.IntN(5)]
			counts["R2:"+fault]++
			store.fault = fault
			switch kind {
			case "enable":
				on := true
				err = a.applyMutation(ctx, mutation{ctx: ctx, desired: &on})
				if err != nil && !errors.Is(err, ErrPending) {
					t.Fatalf("seed=%d round=%d enable: %v", seed, i, err)
				}
			case "manual":
				must(t, a.PauseServing())
				if rng.IntN(3) == 0 {
					counts["slow-or-failed-stop"]++
					store.fault = ""
					must(t, a.renew(ctx))
					must(t, a.MarkServing())
					return
				}
				_ = a.applyMutation(ctx, mutation{ctx: ctx, request: handoff{To: "B"}, pos: &Position{"20300101T000000Z-0001", 1, clockA.wall}})
			case "auto":
				_ = a.renew(ctx)
			case "force":
				if rng.IntN(3) == 0 {
					counts["force-public-200"]++
					return
				}
				a.Fence()
			}
			if rng.IntN(4) == 0 {
				counts["daemon-crash"]++
				db = Daemon{}
			}
			if rng.IntN(4) == 0 {
				counts["process-or-power-loss"]++
				a.Fence()
			}
			paused := kind != "manual" && rng.IntN(5) == 0
			if paused {
				counts["vm-pause"]++
			} else {
				clockA.boot += staleLease
			}
			if rng.IntN(2) == 0 {
				clockA.wall = clockA.wall.Add(-time.Hour)
				counts["wall-back"]++
			} else {
				clockA.wall = clockA.wall.Add(staleLease)
				counts["wall-forward"]++
			}
			store.fault = ""
			deliverLate := rng.IntN(2) == 0
			if deliverLate {
				for _, op := range store.inFlight {
					_ = store.execute(op)
				}
				counts["delivered-late"] += len(store.inFlight)
			}
			l, etag, err = bStore.Read(ctx)
			must(t, err)
			clockB.boot += staleLease
			db.observe(l, etag, clockB)
			clockB.boot += staleLease
			l, etag, err = bStore.Read(ctx)
			must(t, err)
			db.observe(l, etag, clockB)
			if l.Holder == "A" && (db.canAutoClaim(clockB) || kind == "force") {
				_ = a.Valid()
				record := ownerRecord{}
				token := record.next(l, etag, l.Term+1)
				must(t, recordsB.save(record))
				must(t, bStore.transfer(ctx, l, etag, "B", nil, token, clockB.wall))
			}
			l, etag, err = bStore.Read(ctx)
			must(t, err)
			if l.Holder == "B" {
				if a.Serving() && !paused {
					t.Fatalf("seed=%d round=%d overlapping service", seed, i)
				}
				if !deliverLate {
					for _, op := range store.inFlight {
						_ = store.execute(op)
					}
					counts["cross-term-late"] += len(store.inFlight)
				}
				// A planned release leaves the token for the new holder to set.
				b := simulatedAuthority(t, l, etag, bStore, runtime, &clockB, recordsB)
				must(t, b.renew(ctx))
				if !b.Valid() {
					t.Fatalf("seed=%d round=%d new holder invalid", seed, i)
				}
				if a.Serving() {
					_ = a.renew(ctx)
					if a.Serving() {
						t.Fatalf("seed=%d round=%d old holder did not fence on reconnection", seed, i)
					}
				}
				counts["switches"]++
			} else if kind == "manual" {
				if !a.Valid() {
					a = simulatedAuthority(t, l, etag, aStore, runtime, &clockA, recordsA)
					a.serving = false
				}
				must(t, a.renew(ctx))
				if a.Valid() {
					must(t, a.MarkServing())
				}
				counts["rollback"]++
				if !deliverLate {
					for _, operation := range store.inFlight {
						if err := store.execute(operation); !errors.Is(err, backup.ErrObjectPrecondition) {
							t.Fatalf("seed=%d round=%d release was not fenced by rollback: %v", seed, i, err)
						}
					}
				}
			}
			l, _, err = bStore.Read(ctx)
			must(t, err)
			if l.Term == 0 || l.Term > 2 {
				t.Fatalf("seed=%d round=%d term %d", seed, i, l.Term)
			}
		}()
	}
	t.Logf("seed=%d rounds=%d injections=%v", seed, rounds, counts)
}
