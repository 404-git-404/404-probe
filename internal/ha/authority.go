package ha

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/backup"
)

type PrimaryState struct {
	Term       uint64 `json:"term"`
	Counter    uint64 `json:"counter"`
	LastBootNS int64  `json:"last_success_boottime_ns"`
	Auto       bool   `json:"auto_failover"`
	Pending    bool   `json:"auto_failover_pending,omitempty"`
	Armed      bool   `json:"self_fence_armed"`
	Serving    bool   `json:"serving"`
	Sync       Status `json:"sync"`
}

type mutation struct {
	ctx      context.Context
	desired  *bool
	request  handoff
	pos      *Position
	accepted *atomic.Bool
	result   chan error
}

var (
	watchTick            = time.Second
	watchdogEvery        = 5
	settingsOfflineLimit = time.Minute
)

// Authority owns the serial lease mutation loop. Deadline checks and watchdog
// notification do not wait for R2 requests or the database.
type Authority struct {
	store   *LeaseStore
	runtime string
	version string
	schema  int
	now     func() (moment, error)

	mu        sync.RWMutex
	lease     Lease
	last      moment
	desired   bool
	pending   bool
	armed     bool
	serving   bool
	fenced    bool
	current   func() Status
	started   time.Time
	dashboard atomic.Pointer[DashboardCache]

	markerMu sync.Mutex
	etag     string // mutation loop only, after startup
	mutate   chan mutation
	wake     chan struct{}
	done     chan struct{}
	cancel   context.CancelFunc
	workers  sync.WaitGroup
}

func StartAuthority(ctx context.Context, config Config, database, runtime, version string, schema int) (*Authority, error) {
	if err := removeMarker(runtime); err != nil {
		return nil, err
	}
	_ = os.Remove(filepath.Join(runtime, "primary.json"))
	objects, err := OpenLeaseStore(config)
	if err != nil {
		return nil, err
	}
	l, etag, err := objects.Read(ctx)
	if err != nil {
		return nil, ErrLeaseOffline
	}
	if l.Holder != config.Node {
		return nil, ErrNotHolder
	}
	if term := readTerm(database); term == 0 || term != l.Term {
		return nil, ErrDatabaseTerm
	}
	return startAuthority(ctx, objects, l, etag, runtime, version, schema, clockNow)
}

func startAuthority(ctx context.Context, objects *LeaseStore, l Lease, etag, runtime, version string, schema int, now func() (moment, error)) (*Authority, error) {
	a := &Authority{store: objects, lease: l, etag: etag, runtime: runtime, version: version, schema: schema,
		desired: l.AutoFailover, armed: l.AutoFailover, now: now, started: time.Now().UTC(), mutate: make(chan mutation), wake: make(chan struct{}, 1), done: make(chan struct{})}
	if err := a.renew(ctx); err != nil {
		if errors.Is(err, ErrFenced) {
			return nil, ErrNotHolder
		}
		return nil, ErrLeaseOffline
	}
	_ = writeLocalJSON(filepath.Join(a.runtime, "primary.json"), a.state())
	ctx, a.cancel = context.WithCancel(ctx)
	a.workers.Go(func() { a.run(ctx) })
	a.workers.Go(func() { a.watch(ctx) })
	a.workers.Go(func() { a.writeState(ctx) })
	a.workers.Go(func() {
		ticker := time.NewTicker(statusInterval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			a.RefreshDashboard(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return a, nil
}

func (a *Authority) Lease() Lease {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lease
}

func (a *Authority) SetSyncStatus(status func() Status) {
	a.mu.Lock()
	a.current = status
	a.mu.Unlock()
}

func (a *Authority) Done() <-chan struct{} { return a.done }

func (a *Authority) Close() {
	a.Fence()
	a.cancel()
	a.workers.Wait()
}

func (a *Authority) Valid() bool {
	now, err := a.now()
	a.mu.RLock()
	expired := err != nil || a.armed && a.last.elapsed(now) >= leaseLimit
	fenced := a.fenced
	a.mu.RUnlock()
	if expired && !fenced {
		a.Fence()
		return false
	}
	return !fenced
}

func (a *Authority) Serving() bool {
	if !a.Valid() {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.serving && !a.fenced
}

func (a *Authority) MarkServing() error {
	if !a.Valid() {
		return ErrFenced
	}
	a.markerMu.Lock()
	defer a.markerMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fenced {
		return ErrFenced
	}
	if err := os.WriteFile(serveMarker(a.runtime), nil, 0600); err != nil {
		return err
	}
	a.serving = true
	a.signalState()
	return nil
}

func (a *Authority) PauseServing() error {
	a.markerMu.Lock()
	defer a.markerMu.Unlock()
	err := removeMarker(a.runtime)
	a.mu.Lock()
	a.serving = false
	a.mu.Unlock()
	a.signalState()
	return err
}

func (a *Authority) Fence() {
	a.mu.Lock()
	if a.fenced {
		a.mu.Unlock()
		return
	}
	a.fenced, a.serving = true, false
	close(a.done)
	a.mu.Unlock()
	_ = a.PauseServing()
}

func (a *Authority) signalState() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Authority) state() PrimaryState {
	a.mu.RLock()
	l, last, armed, pending, desired, serving, current := a.lease, a.last, a.armed, a.pending, a.desired, a.serving, a.current
	a.mu.RUnlock()
	state := PrimaryState{Term: l.Term, Counter: l.Counter, LastBootNS: int64(last.boot),
		Auto: desired, Pending: pending, Armed: armed, Serving: serving}
	if current != nil {
		state.Sync = current()
	}
	return state
}

func (a *Authority) writeState(ctx context.Context) {
	a.signalState()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
			_ = writeLocalJSON(filepath.Join(a.runtime, "primary.json"), a.state())
		}
	}
}

func (a *Authority) watch(ctx context.Context) {
	ticker := time.NewTicker(watchTick)
	defer ticker.Stop()
	for count := 0; ; count++ {
		select {
		case <-ctx.Done():
			return
		case <-a.done:
			return
		case <-ticker.C:
			if !a.Valid() {
				return
			}
			if count%watchdogEvery == 0 {
				_ = NotifySystemd("WATCHDOG=1")
			}
		}
	}
}

func (a *Authority) refresh(ctx context.Context) error {
	l, etag, err := a.store.Read(ctx)
	if err != nil {
		return err
	}
	previous := a.Lease()
	if l.Holder != previous.Holder || l.Term != previous.Term {
		a.Fence()
		return ErrFenced
	}
	a.etag = etag
	a.mu.Lock()
	a.lease = l
	a.armed = a.armed || l.AutoFailover
	a.mu.Unlock()
	return nil
}

func (a *Authority) renew(ctx context.Context) error {
	for attempts := 0; attempts < 2; attempts++ {
		if a.etag == "" {
			if err := a.refresh(ctx); err != nil {
				return err
			}
		}
		a.mu.RLock()
		l, desired, fenced := a.lease, a.desired, a.fenced
		a.mu.RUnlock()
		if fenced || l.Counter == math.MaxUint64 {
			return ErrFenced
		}
		sent, err := a.now()
		if err != nil {
			return err
		}
		l.Counter++
		l.AutoFailover, l.Released = desired, nil
		l.RenewedAt, l.Version, l.Schema = sent.wall.UTC(), a.version, a.schema
		err = a.store.write(ctx, "lease", a.etag, l)
		a.etag = ""
		if errors.Is(err, backup.ErrObjectPrecondition) {
			continue
		}
		if err != nil {
			return err
		}
		a.mu.Lock()
		a.lease, a.last, a.pending, a.armed = l, sent, false, desired
		a.mu.Unlock()
		a.signalState()
		return nil
	}
	if err := a.refresh(ctx); err != nil {
		return err
	}
	return backup.ErrObjectPrecondition
}

func (a *Authority) run(ctx context.Context) {
	timer := time.NewTimer(renewEvery)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.done:
			return
		case <-timer.C:
			if err := a.renew(ctx); err != nil {
				timer.Reset(renewRetry)
			} else {
				timer.Reset(renewEvery)
			}
		case request := <-a.mutate:
			err := a.applyMutation(ctx, request)
			request.result <- err
			if err != nil {
				timer.Reset(renewRetry)
			} else {
				timer.Reset(renewEvery)
			}
		}
	}
}

func (a *Authority) applyMutation(ctx context.Context, request mutation) error {
	if err := request.ctx.Err(); err != nil {
		return err
	}
	if request.desired != nil {
		now, err := a.now()
		a.mu.Lock()
		if err != nil || a.last.elapsed(now) > settingsOfflineLimit || !a.serving || a.fenced {
			a.mu.Unlock()
			return ErrLeaseOffline
		}
		a.desired, a.pending = *request.desired, true
		a.armed = a.armed || a.desired
		if request.accepted != nil {
			request.accepted.Store(true)
		}
		a.mu.Unlock()
		a.signalState()
		if err := a.renew(ctx); err != nil && !errors.Is(err, ErrFenced) {
			return ErrPending
		} else {
			return err
		}
	}
	if request.pos == nil {
		return a.renew(request.ctx)
	}
	if a.etag == "" {
		if err := a.refresh(request.ctx); err != nil {
			return err
		}
	}
	err := a.store.transfer(request.ctx, a.Lease(), a.etag, request.request.To, request.pos, time.Now())
	a.etag = ""
	if err == nil {
		a.Fence()
		return ErrFenced
	}
	return err
}

var ErrPending = errors.New("等待 R2 确认，会自动完成")

func (a *Authority) submit(request mutation) error {
	request.result = make(chan error, 1)
	select {
	case <-request.ctx.Done():
		return request.ctx.Err()
	case <-a.done:
		return ErrFenced
	case a.mutate <- request:
	}
	select {
	case <-request.ctx.Done():
		if request.accepted != nil && request.accepted.Load() {
			return ErrPending
		}
		return request.ctx.Err()
	case <-a.done:
		return ErrFenced
	case err := <-request.result:
		return err
	}
}

func (a *Authority) SetAuto(ctx context.Context, desired bool) error {
	return a.submit(mutation{ctx: ctx, desired: &desired, accepted: &atomic.Bool{}})
}
