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
	forget   string // the standby to remove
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

	ownerMu        sync.Mutex // guards owner; never held while checking deadlines
	owner          ownerRecord
	records        ownerFile
	agentSeen      atomic.Int64
	agentSeenReady atomic.Bool
	latest         func(context.Context) (int64, error) // set before agentSeenReady
	denied         atomic.Bool                          // R2 refused the last renewal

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
		return nil, offline(err)
	}
	if l.Retired {
		return nil, ErrRetired
	}
	if l.Holder != config.Node {
		return nil, ErrNotHolder
	}
	if term := readTerm(database); term == 0 || term != l.Term {
		return nil, ErrDatabaseTerm
	}
	return startAuthority(ctx, objects, l, etag, database, runtime, version, schema, clockNow)
}

func startAuthority(ctx context.Context, objects *LeaseStore, l Lease, etag, database, runtime, version string, schema int, now func() (moment, error)) (*Authority, error) {
	a := &Authority{store: objects, lease: l, etag: etag, runtime: runtime, version: version, schema: schema,
		records: ownerFor(database, 0),
		desired: l.AutoFailover, armed: l.AutoFailover, now: now, started: time.Now().UTC(), mutate: make(chan mutation), wake: make(chan struct{}, 1), done: make(chan struct{})}
	if err := a.admit(l); err != nil {
		return nil, err
	}
	if err := a.renew(ctx); err != nil {
		switch {
		case errors.Is(err, ErrDuplicate):
			return nil, ErrDuplicate
		case errors.Is(err, ErrFenced):
			return nil, ErrNotHolder
		}
		return nil, offline(err)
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

// admit decides from the local record whether this Server may run at all.
func (a *Authority) admit(l Lease) error {
	record, found, err := a.records.load()
	if err != nil {
		return err
	}
	if err := record.blockedError(); err != nil {
		return err
	}
	instance, err := bootInstance()
	if err != nil {
		return err
	}
	if found && record.Instance != instance {
		return ErrColdStart
	}
	record.Instance = instance
	a.owner = record
	if l.OwnerToken != "" && !record.owns(l) {
		return a.block(blockedDuplicate)
	}
	return nil
}

// block records that this installation must not continue and returns why.
func (a *Authority) block(reason string) error {
	a.ownerMu.Lock()
	defer a.ownerMu.Unlock()
	a.owner.Blocked = reason
	return errors.Join(a.owner.blockedError(), a.records.save(a.owner))
}

// WatchDatabase refuses a database older than this installation has recorded,
// then keeps the newest device report time available to lease renewal.
func (a *Authority) WatchDatabase(ctx context.Context, latest func(context.Context) (int64, error)) error {
	seen, err := latest(ctx)
	if err != nil {
		return err
	}
	a.ownerMu.Lock()
	recorded := a.owner.AgentSeen
	a.ownerMu.Unlock()
	if seen > 0 && recorded-seen > oldDataLimit.Milliseconds() {
		err := a.block(blockedOldData)
		a.Fence()
		return err
	}
	a.agentSeen.Store(seen)
	a.latest = latest
	a.agentSeenReady.Store(true)
	a.workers.Go(func() {
		ticker := time.NewTicker(renewEvery)
		defer ticker.Stop()
		for {
			select {
			case <-a.done:
				return
			case <-ticker.C:
			}
			query, cancel := context.WithTimeout(ctx, leaseTimeout)
			seen, err := latest(query)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				a.agentSeen.Store(seen)
			}
		}
	})
	return nil
}

// sampleAgentSeen refreshes the newest report time just before it is recorded,
// so that a deleted device or a corrected clock is not remembered. The single
// database connection may be busy; then the cached value stands.
func (a *Authority) sampleAgentSeen(ctx context.Context) {
	if !a.agentSeenReady.Load() {
		return
	}
	query, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if seen, err := a.latest(query); err == nil {
		a.agentSeen.Store(seen)
	}
}

// SaveAgentSeen records the newest report time while the database is still
// open, for a Server that is about to stop.
func (a *Authority) SaveAgentSeen() {
	a.sampleAgentSeen(context.Background())
	a.ownerMu.Lock()
	defer a.ownerMu.Unlock()
	if !a.agentSeenReady.Load() || a.owner.Blocked != "" {
		return
	}
	onDisk, found, err := a.records.load()
	if err != nil || !found || onDisk.Term != a.owner.Term || onDisk.Blocked != "" {
		return
	}
	a.owner.AgentSeen = a.agentSeen.Load()
	_ = a.records.save(a.owner)
}

// Fresh reports whether a recent renewal still authorizes publishing to R2.
func (a *Authority) Fresh() bool {
	now, err := a.now()
	a.mu.RLock()
	defer a.mu.RUnlock()
	return err == nil && !a.fenced && a.last.elapsed(now) <= freshLimit
}

// Confirm renews the lease with a request sent after this call.
func (a *Authority) Confirm(ctx context.Context) error {
	return a.submit(mutation{ctx: ctx})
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
	a.workers.Go(a.markServed)
	return nil
}

func (a *Authority) markServed() {
	a.ownerMu.Lock()
	defer a.ownerMu.Unlock()
	if !a.owner.Served && a.owner.Blocked == "" {
		a.owner.Served = true
		_ = a.records.save(a.owner) // the next renewal saves it again
	}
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
	if l.Retired {
		a.Fence()
		return errors.Join(ErrFenced, ErrRetired)
	}
	if l.Holder != previous.Holder || l.Term != previous.Term {
		a.Fence()
		return ErrFenced
	}
	a.ownerMu.Lock()
	mine := l.OwnerToken == "" || a.owner.owns(l)
	a.ownerMu.Unlock()
	if l.Holder == a.store.Node && !mine {
		// Another copy of this installation wrote the lease in this term.
		err := a.block(blockedDuplicate)
		a.Fence()
		return errors.Join(ErrFenced, err)
	}
	a.etag = etag
	a.mu.Lock()
	a.lease = l
	a.armed = a.armed || l.AutoFailover
	a.mu.Unlock()
	return nil
}

func (a *Authority) renew(ctx context.Context) error {
	err := a.renewForgetting(ctx, "")
	a.denied.Store(errors.Is(err, backup.ErrObjectDenied))
	return err
}

func (a *Authority) renewForgetting(ctx context.Context, forget string) error {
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
		if forget != "" {
			switch l.Standby {
			case "":
				return nil
			case forget:
				l.Standby = ""
			default:
				return ErrStandbyGone
			}
		}
		if l.Standby == "" && desired {
			// Nothing can take over, so turn the switch off. The self fence
			// stays armed until this write is confirmed.
			desired = false
			a.mu.Lock()
			a.desired = false
			a.mu.Unlock()
		}
		a.sampleAgentSeen(ctx)
		sent, err := a.now()
		if err != nil {
			return err
		}
		if l.OwnerToken, err = a.token(l, a.etag); err != nil {
			return err
		}
		l.Counter++
		l.AutoFailover, l.Released = desired, nil
		l.RenewedAt, l.Version, l.Schema = sent.wall.UTC(), a.version, a.schema
		err = a.store.writeLease(ctx, a.etag, l)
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

// token stores the next owner token before it can reach R2.
func (a *Authority) token(l Lease, etag string) (string, error) {
	a.ownerMu.Lock()
	defer a.ownerMu.Unlock()
	if a.owner.Blocked != "" {
		return "", errors.Join(ErrFenced, a.owner.blockedError())
	}
	token := a.owner.next(l, etag, l.Term)
	if a.agentSeenReady.Load() {
		a.owner.AgentSeen = a.agentSeen.Load()
	}
	return token, a.records.save(a.owner)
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
		if *request.desired && a.Lease().Standby == "" {
			a.etag = ""
			if err := a.refresh(ctx); err != nil {
				return offline(err)
			}
			if a.Lease().Standby == "" {
				return ErrNoStandby
			}
		}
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
	if request.forget != "" {
		return a.applyForget(ctx, request.forget)
	}
	if request.pos == nil {
		return a.renew(request.ctx)
	}
	// The standby check and the transfer use one read.
	a.etag = ""
	if err := a.refresh(request.ctx); err != nil {
		return err
	}
	if a.Lease().Standby != request.request.To {
		return ErrStandbyGone
	}
	err := a.store.transfer(request.ctx, a.Lease(), a.etag, request.request.To, request.pos, "", time.Now())
	a.etag = ""
	if err == nil {
		a.Fence()
		return ErrFenced
	}
	return err
}

// applyForget clears the standby slot with the next renewal, which also turns
// automatic takeover off.
func (a *Authority) applyForget(ctx context.Context, standby string) error {
	a.etag = ""
	if err := a.refresh(ctx); err != nil {
		return offline(err)
	}
	if a.Lease().Standby != standby {
		return ErrStandbyGone
	}
	now, err := a.now()
	a.mu.Lock()
	if err != nil || a.last.elapsed(now) > settingsOfflineLimit || !a.serving || a.fenced {
		a.mu.Unlock()
		return ErrLeaseOffline
	}
	a.mu.Unlock()
	err = a.renewForgetting(ctx, standby)
	if err != nil && !errors.Is(err, ErrFenced) && !errors.Is(err, ErrStandbyGone) {
		return errors.New("结果还没确认，请用 ha status 核对后重试")
	}
	return err
}

// Forget removes a standby; only the Server on duty may write that.
func (a *Authority) Forget(ctx context.Context, standby string) error {
	return a.submit(mutation{ctx: ctx, forget: standby})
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
