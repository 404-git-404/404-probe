package ha

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/buildinfo"
	"404-probe/internal/storage"
)

var (
	daemonTick              = 5 * time.Second
	serverRetryDelay        = 30 * time.Second
	daemonWatchdogTick      = 10 * time.Second
	daemonBeatLimit         = 45 * time.Second
	daemonServerStartBudget = 16 * time.Minute
	daemonInstallBudget     = uploadCeiling + 10*time.Minute
	daemonRetireBudget      = 5 * time.Minute
	notifySystemdFunc       = NotifySystemd
)

const (
	ExitNotHolder = 71
	ExitOffline   = 72
	ExitFenced    = 73
	ExitWrongTerm = 74
	ExitDuplicate = 75
	ExitRetired   = 76
	ExitColdStart = 77
	ExitOldData   = 78
)

type DaemonOptions struct {
	Config   Config
	Version  string
	Database string
	Runtime  string
	Work     string
	Services Services
	Logger   *slog.Logger
	Install  func(context.Context, string, string, uint64) error
	Retire   func(context.Context, uint64) error
	OwnerUID int
	// Instance overrides the boot identity; tests use it to simulate reboots.
	Instance func() (string, error)
}

type Daemon struct {
	DaemonOptions
	leases  *LeaseStore
	replica string
	origin  string
	server  string
	tunnel  string
	now     func() (moment, error)
	records ownerFile
	// watching is the lease observation after a restart, if one is running.
	watching *observation

	mu         sync.Mutex // serializes daemon role changes and local unit operations
	stopSync   context.CancelFunc
	syncDone   chan struct{}
	last       Lease
	lastETag   string
	firstSeen  time.Duration
	nextStart  time.Time
	reason     string
	forceToken string
	forceETag  string
	// A standby that could not read the lease watches it again for a while
	// before taking over, so that a primary coming back from the same outage
	// is not replaced.
	lostRead  bool
	recovered time.Duration
	watched   bool // recovered is set
	// remembered is the membership last written to disk.
	remembered membership

	loopRef   time.Time
	lastBeat  atomic.Int64
	busyUntil atomic.Int64
}

// membership is what this machine last saw of the pair, for when R2 is gone.
type membership struct {
	Holder  string `json:"holder"`
	Standby string `json:"standby,omitempty"`
	Term    uint64 `json:"term"`
}

const membershipFile = "last-lease.json"

var (
	// recoveryWatch is the extra observation after R2 could not be read.
	recoveryWatch = time.Minute
	// A copy this much older than the primary's last renewal is not promoted
	// without a person deciding.
	staleDataLimit = 30 * time.Minute
)

type observation struct {
	term  uint64
	token string
	since time.Duration
}

var (
	errObserving  = errors.New("机器重启过，正在观察租约，约 45 秒")
	errOldOnline  = errors.New("旧主机仍在线")
	errTryAgain   = errors.New("租约刚改变，稍后重试")
	errNotStandby = errors.New("本机不是登记的备机")
)

type promotion struct {
	Term      uint64    `json:"term"`
	From      string    `json:"from"`
	Kind      string    `json:"kind"`
	FromAt    time.Time `json:"from_at"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Recorded  bool      `json:"recorded,omitempty"`
}

func NewDaemon(opts DaemonOptions) (*Daemon, error) {
	store, err := OpenLeaseStore(opts.Config)
	if err != nil {
		return nil, err
	}
	opts.Config.Term = 0
	if opts.Runtime == "" {
		opts.Runtime = RuntimeDirectory
	}
	if opts.Work == "" {
		opts.Work = WorkDirectory
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Instance == nil {
		opts.Instance = bootInstance
	}
	if opts.Services == nil {
		opts.Services = Systemd{}
	}
	if opts.Install == nil || opts.Retire == nil || opts.Database == "" {
		return nil, errors.New("缺少副本安装配置")
	}
	if err := validateOrigin(opts.Config.PublicOrigin); err != nil {
		return nil, err
	}
	serverUnit, tunnelUnit := opts.Config.ServerUnit, opts.Config.TunnelUnit
	if serverUnit == "" {
		serverUnit = "404-probe-server.service"
	}
	if tunnelUnit == "" {
		tunnelUnit = "cloudflared.service"
	}
	if !unitName.MatchString(serverUnit) || !unitName.MatchString(tunnelUnit) || serverUnit == tunnelUnit {
		return nil, errors.New("无效的主备 systemd 单元")
	}
	if err := os.MkdirAll(opts.Work, 0700); err != nil {
		return nil, err
	}
	return &Daemon{DaemonOptions: opts, leases: store, replica: filepath.Join(opts.Work, "replica"),
		origin: opts.Config.PublicOrigin, server: serverUnit, tunnel: tunnelUnit, now: clockNow, loopRef: time.Now(),
		records: ownerFor(opts.Database, opts.OwnerUID)}, nil
}

func (d *Daemon) beat() {
	d.lastBeat.Store(int64(time.Since(d.loopRef)))
}

func (d *Daemon) enterLongTask(limit time.Duration) func() {
	now := int64(time.Since(d.loopRef))
	d.lastBeat.Store(now)
	until := now + int64(limit)
	prev := d.busyUntil.Load()
	for until > prev {
		if d.busyUntil.CompareAndSwap(prev, until) {
			break
		}
		prev = d.busyUntil.Load()
	}
	return func() {
		d.busyUntil.CompareAndSwap(until, prev)
		d.beat()
	}
}

func (d *Daemon) watchdogHealthy() bool {
	now := int64(time.Since(d.loopRef))
	return now-d.lastBeat.Load() <= int64(daemonBeatLimit) || now <= d.busyUntil.Load()
}

func (d *Daemon) Run(ctx context.Context) error {
	if err := d.listenControls(ctx); err != nil {
		return err
	}
	d.loopRef = time.Now()
	d.beat()
	ticker := time.NewTicker(daemonTick)
	defer ticker.Stop()
	defer func() { d.mu.Lock(); defer d.mu.Unlock(); d.stopReplica() }()
	_ = notifySystemdFunc("READY=1")
	watchCtx, cancelWatch := context.WithCancel(ctx)
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	defer func() {
		cancelWatch()
		watchWG.Wait()
	}()
	go func() {
		defer watchWG.Done()
		watch := time.NewTicker(daemonWatchdogTick)
		defer watch.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-watch.C:
				if d.watchdogHealthy() {
					_ = notifySystemdFunc("WATCHDOG=1")
				}
			}
		}
	}()
	for ctx.Err() == nil {
		d.mu.Lock()
		d.beat()
		err := d.step(ctx)
		d.beat()
		if err != nil {
			if d.reason != err.Error() {
				d.Logger.Warn("HA daemon", "error", err)
			}
			d.reason = err.Error()
		} else {
			d.reason = ""
		}
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func (d *Daemon) observe(l Lease, etag string, now moment) {
	if etag != d.lastETag {
		d.firstSeen = now.boot
	}
	d.last, d.lastETag = l, etag
}

func (d *Daemon) step(ctx context.Context) error {
	record, _, err := d.records.load()
	if err != nil {
		return err
	}
	before, err := d.now()
	if err != nil {
		return err
	}
	l, etag, err := d.leases.Read(ctx)
	d.beat()
	previous := d.last
	if err != nil {
		d.lostRead = true
	} else {
		after, clockErr := d.now()
		if clockErr != nil {
			return clockErr
		}
		d.observe(l, etag, after)
		if d.lostRead {
			d.lostRead, d.watched, d.recovered = false, true, after.boot
		}
		d.remember(l)
	}
	if blocked := record.blockedError(); blocked != nil {
		d.stopReplica()
		if stopErr := d.stopUnitPair(ctx); stopErr != nil {
			return stopErr
		}
		return blocked
	}
	if err != nil {
		d.watching = nil
		if d.localLeaseExpired(before) || (d.last.Holder == "" && !d.healthyRunningPrimary(ctx, before)) {
			_ = d.stopUnitPair(ctx)
		}
		return offline(err)
	}
	if l.Retired {
		d.stopReplica()
		if err := d.stopUnitPair(ctx); err != nil {
			return err
		}
		return ErrRetired
	}
	if l.Holder == d.Config.Node {
		d.stopReplica()
		if err := d.setMember(); err != nil {
			return err
		}
		return d.primary(ctx, l, previous, before)
	}
	d.watching = nil
	if err := d.stopUnitPair(ctx); err != nil {
		return err
	}
	if term := readTerm(d.Database); term != 0 {
		done := d.enterLongTask(daemonRetireBudget)
		err := d.Retire(ctx, term)
		done()
		if err != nil {
			return err
		}
	}
	// A claim that was sent for a later term may still be in flight.
	if record.Term != 0 && l.Term >= record.Term {
		if err := d.records.remove(); err != nil {
			return err
		}
	}
	var stale promotion
	if readLocalJSON(filepath.Join(d.Work, "promotion.json"), &stale) == nil && stale.Term <= l.Term {
		_ = removeDurably(filepath.Join(d.Work, "promotion.json"))
	}
	if l.Standby == d.Config.Node {
		if err := d.setMember(); err != nil {
			return err
		}
	} else if d.member() {
		d.stopReplica()
		return ErrRemoved
	}
	if d.stopSync == nil {
		d.startReplica(ctx)
	}
	if !l.AutoFailover || l.Standby != d.Config.Node {
		return nil
	}
	if !d.canAutoClaim(before) {
		if d.watched && before.boot-d.recovered < recoveryWatch && before.boot-d.firstSeen >= staleLease {
			return errors.New("R2 刚恢复，再观察一分钟")
		}
		return errors.New("等待租约 ETag 保持不变满五分钟")
	}
	if local, err := readReplicaProgress(d.replica); err == nil {
		if lost, known := d.lostData(ctx, l, local); known && lost >= staleDataLimit {
			return fmt.Errorf("备机数据落后 %d 分钟，没有自动接管。确认要用这份数据时运行 404-probe-install ha takeover --force（会丢掉这段时间的改动和记录）", int(lost/time.Minute))
		}
	}
	d.beat()
	if term, alone := probePublic(ctx, d.origin); term > 0 {
		return errOldOnline
	} else if alone {
		return ErrAlone
	}
	d.beat()
	d.stopReplica()
	if err := d.claim(ctx, l, etag, "auto"); err != nil {
		d.startReplica(ctx)
		return err
	}
	return nil
}

func (d *Daemon) remember(l Lease) {
	now := membership{l.Holder, l.Standby, l.Term}
	if now == d.remembered {
		return
	}
	if writeLocalJSON(filepath.Join(d.Work, membershipFile), now) == nil {
		d.remembered = now
	}
}

// lostData is how much of the old primary's data a copy does not have: the time
// from the copy's own to the primary's last renewal. A primary with nothing new
// to write is not behind, which its own last report shows.
func (d *Daemon) lostData(ctx context.Context, l Lease, local progress) (time.Duration, bool) {
	at, known := d.copyTime(ctx, l, local)
	if !known {
		return 0, false
	}
	return max(0, l.RenewedAt.Sub(at)), true
}

// copyTime is the latest moment the copy is known to have held everything the
// old primary had.
func (d *Daemon) copyTime(ctx context.Context, l Lease, local progress) (time.Time, bool) {
	if local.At.IsZero() || local.Head.Generation == "" {
		return time.Time{}, false
	}
	at := local.At
	var report nodeState
	if _, err := d.leases.read(ctx, "nodes/"+l.Holder, &report); err == nil && report.Role == "primary" && !report.Broken &&
		report.Term == l.Term && local.Head.Term == l.Term &&
		((report.Generation == local.Head.Generation && local.Sequence >= report.Sequence) ||
			(local.Head.FromGen != "" && local.Head.FromGen == report.Generation && local.Head.FromSeq >= report.Sequence)) {
		switch {
		case report.PendingBytes == 0 && report.Updated.After(at):
			at = report.Updated
		case report.PendingBytes > 0 && report.Stalled != nil && report.Stalled.After(at):
			at = *report.Stalled
		}
	}
	return at, true
}

// member remembers that this node has been part of the pair, so that losing
// both roles later means it was removed rather than still joining.
func (d *Daemon) member() bool {
	_, err := os.Stat(filepath.Join(d.Work, "member"))
	return err == nil
}

func (d *Daemon) setMember() error {
	if d.member() {
		return nil
	}
	return replaceFile(filepath.Join(d.Work, "member"), nil)
}

// takeOwnership writes this installation's token to a lease handed to it.
func (d *Daemon) takeOwnership(ctx context.Context, l Lease, etag string, record *ownerRecord) error {
	token := record.next(l, etag, l.Term)
	instance, err := d.Instance()
	if err != nil {
		return err
	}
	record.Instance = instance
	if err := d.records.save(*record); err != nil {
		return err
	}
	l.OwnerToken = token
	l.Counter++
	l.RenewedAt = time.Now().UTC()
	err = d.leases.writeLease(ctx, etag, l)
	if errors.Is(err, backup.ErrObjectPrecondition) {
		return errTryAgain
	}
	return err
}

// ownStoppedPrimary proves, while the Server is not running, that this
// installation is still the one that wrote the lease, and waits out a restart.
func (d *Daemon) ownStoppedPrimary(ctx context.Context) (Lease, ownerRecord, error) {
	// Read again now that the Server cannot be writing.
	l, etag, err := d.leases.Read(ctx)
	if err != nil {
		d.watching = nil
		return l, ownerRecord{}, offline(err)
	}
	if l.Holder != d.Config.Node || l.Retired {
		return l, ownerRecord{}, errTryAgain
	}
	record, _, err := d.records.load()
	if err != nil {
		return l, record, err
	}
	if err := record.blockedError(); err != nil {
		return l, record, err
	}
	if l.OwnerToken == "" {
		if err := d.takeOwnership(ctx, l, etag, &record); err != nil {
			return l, record, err
		}
		l, _, err = d.leases.Read(ctx)
		if err != nil {
			return l, record, offline(err)
		}
		if l.Holder != d.Config.Node || l.Retired {
			return l, record, errTryAgain
		}
	}
	if !record.owns(l) {
		return l, record, d.block(record)
	}
	instance, err := d.Instance()
	if err != nil {
		return l, record, err
	}
	if record.Instance == instance {
		d.watching = nil
		return l, record, nil
	}
	// Another copy of this machine would write within one renewal period.
	now, err := d.now()
	if err != nil {
		return l, record, err
	}
	if d.watching == nil || d.watching.term != l.Term || d.watching.token != l.OwnerToken {
		d.watching = &observation{l.Term, l.OwnerToken, now.boot}
	}
	if now.boot-d.watching.since < observeLimit {
		return l, record, errObserving
	}
	d.watching = nil
	record.Instance = instance
	return l, record, d.records.save(record)
}

// block stops this installation until a forced takeover or ha leave.
func (d *Daemon) block(record ownerRecord) error {
	record.Blocked = blockedDuplicate
	if err := d.records.save(record); err != nil {
		return err
	}
	return ErrDuplicate
}

func (d *Daemon) canAutoClaim(now moment) bool {
	return d.last.AutoFailover && d.lastETag != "" && now.boot-d.firstSeen >= staleLease &&
		(!d.watched || now.boot-d.recovered >= recoveryWatch)
}

func (d *Daemon) localLeaseExpired(now moment) bool {
	var primary PrimaryState
	return readLocalJSON(filepath.Join(d.Runtime, "primary.json"), &primary) == nil && primary.Armed &&
		now.boot-time.Duration(primary.LastBootNS) >= leaseLimit
}

func (d *Daemon) localLeaseExpiredForTerm(now moment, term uint64) bool {
	var primary PrimaryState
	return readLocalJSON(filepath.Join(d.Runtime, "primary.json"), &primary) == nil &&
		primary.Term == term && primary.Armed &&
		now.boot-time.Duration(primary.LastBootNS) >= leaseLimit
}

func (d *Daemon) healthyRunningPrimary(ctx context.Context, now moment) bool {
	state, err := d.Services.State(ctx, d.server)
	if err != nil || !state.Active {
		return false
	}
	var primary PrimaryState
	if err := readLocalJSON(filepath.Join(d.Runtime, "primary.json"), &primary); err != nil || primary.Term == 0 {
		return false
	}
	if readTerm(d.Database) != primary.Term {
		return false
	}
	return !primary.Armed || now.boot-time.Duration(primary.LastBootNS) < leaseLimit
}

func (d *Daemon) stopUnitPair(ctx context.Context) error {
	var failed []string
	for _, unit := range []string{d.tunnel, d.server} {
		d.beat()
		state, err := d.Services.State(ctx, unit)
		if err != nil || !state.Stopped {
			if err := d.Services.Stop(ctx, unit); err != nil {
				return err
			}
			state, err = d.Services.State(ctx, unit)
			if err != nil {
				return err
			}
			if !state.Stopped {
				return fmt.Errorf("单元未完全停止 %s", unit)
			}
		}
		if state.Failed {
			failed = append(failed, unit)
		}
		d.beat()
	}
	if len(failed) > 0 {
		if resetter, ok := d.Services.(interface {
			ResetFailed(context.Context, ...string) error
		}); ok {
			d.beat()
			_ = resetter.ResetFailed(ctx, failed...)
			d.beat()
		}
	}
	return nil
}

func (d *Daemon) startReplica(ctx context.Context) {
	if d.stopSync != nil {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	d.stopSync = stop
	d.syncDone = make(chan struct{})
	done := d.syncDone
	go func() {
		defer close(done)
		if err := RunStandby(ctx, d.Config, d.replica, d.Version, d.Logger); err != nil && ctx.Err() == nil {
			d.Logger.Warn("HA standby", "error", err)
		}
	}()
}

func (d *Daemon) stopReplica() {
	if d.stopSync != nil {
		d.stopSync()
		<-d.syncDone
		d.stopSync = nil
	}
}

func (d *Daemon) preparedReplica(ctx context.Context, l Lease) (*standby, error) {
	defer d.enterLongTask(daemonInstallBudget)()
	config := d.Config
	config.Term = 0 // the following replica is checked against head, not the local term
	s, err := newStandby(config, d.replica, d.Version)
	if err != nil {
		return nil, err
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	if err := s.catchUp(ctx); err != nil {
		return nil, err
	}
	if ready, err := hasReplica(ctx, s); err != nil || !ready {
		return nil, errors.Join(errors.New("副本不可用"), err)
	}
	if d.Version != l.Version {
		if cmp, ok := buildinfo.CompareReleaseVersions(d.Version, l.Version); !ok || cmp < 0 {
			return nil, errors.New("本程序版本低于当班机")
		}
	}
	if s.local.Head.Schema > storage.SupportedSchemaVersion() || l.Schema > storage.SupportedSchemaVersion() {
		return nil, errors.New("副本 schema 高于本程序支持的版本")
	}
	if err := verifyReplica(ctx, s.database(), s.local.Head.Schema); err != nil {
		return nil, err
	}
	return s, nil
}

func (d *Daemon) claim(ctx context.Context, l Lease, etag, kind string) error {
	if _, err := d.preparedReplica(ctx, l); err != nil {
		return err
	}
	if err := d.writePromotion(promotion{Term: l.Term + 1, From: l.Holder, Kind: kind, FromAt: l.RenewedAt}); err != nil {
		return err
	}
	record, _, err := d.records.load()
	if err != nil {
		return err
	}
	token := record.next(l, etag, l.Term+1)
	if record.Instance, err = d.Instance(); err != nil {
		return err
	}
	record.Blocked = ""
	if err := d.records.save(record); err != nil {
		return err
	}
	err = d.leases.transfer(ctx, l, etag, d.Config.Node, nil, token, time.Now())
	if errors.Is(err, backup.ErrObjectPrecondition) {
		_ = removeDurably(filepath.Join(d.Work, "promotion.json"))
	}
	return err
}

func (d *Daemon) writePromotion(p promotion) error {
	return writeLocalJSON(filepath.Join(d.Work, "promotion.json"), p)
}

func (d *Daemon) primary(ctx context.Context, l, previous Lease, now moment) error {
	var p promotion
	_ = readLocalJSON(filepath.Join(d.Work, "promotion.json"), &p)
	if l.Released != nil && (p.Term != l.Term || p.Kind != "manual" || !p.FromAt.Equal(l.Released.DrainAt)) {
		p = promotion{Term: l.Term, From: previous.Holder, Kind: "manual", FromAt: l.Released.DrainAt}
		if p.From == "" || p.From == l.Holder {
			p.From = d.otherNode(ctx)
		}
		if err := d.writePromotion(p); err != nil {
			return err
		}
	}
	state, err := d.Services.State(ctx, d.server)
	if err != nil {
		return err
	}
	if state.Active && d.localLeaseExpiredForTerm(now, l.Term) {
		if stopErr := d.stopUnitPair(ctx); stopErr != nil {
			return stopErr
		}
		return ErrFenced
	}
	if !state.Active || readTerm(d.Database) != l.Term {
		if err := d.stopUnitPair(ctx); err != nil {
			return err
		}
		fresh, record, err := d.ownStoppedPrimary(ctx)
		if err != nil {
			return err
		}
		l = fresh
		if readTerm(d.Database) != l.Term {
			if err := d.install(ctx, l); err != nil {
				return err
			}
		}
		if time.Now().Before(d.nextStart) {
			return errors.New("等待重试启动 Server")
		}
		// The local connector is stopped, so an answer comes from elsewhere.
		// A planned handoff stopped the other connector before transferring.
		planned := l.Released != nil && !record.Served
		d.beat()
		if !planned {
			switch term, alone := probePublic(ctx, d.origin); {
			case term == l.Term:
				// Only the same term means another copy of this installation.
				if !record.Served && p.Term == l.Term && (p.Kind == "auto" || p.Kind == "force") {
					return errOldOnline
				}
				return d.block(record)
			case term > 0:
				return errOldOnline
			case alone:
				return ErrAlone
			}
		}
		d.beat()
		d.nextStart = time.Now().Add(serverRetryDelay)
		done := d.enterLongTask(daemonServerStartBudget)
		err = d.Services.Start(ctx, d.server)
		done()
		if err != nil {
			return err
		}
	}
	if _, err := os.Stat(serveMarker(d.Runtime)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	state, err = d.Services.State(ctx, d.tunnel)
	if err != nil {
		return err
	}
	if !state.Active {
		d.beat()
		// A planned handoff stopped the other connector before transferring.
		if p.Term != l.Term || p.Kind != "manual" {
			switch term, alone := probePublic(ctx, d.origin); {
			case alone:
				return ErrAlone
			case term > 0 && p.Term == l.Term:
				return errOldOnline
			}
		}
		d.beat()
		if err := d.Services.Start(ctx, d.tunnel); err != nil {
			return err
		}
	}
	if p.Term == l.Term && p.Kind != "" && !p.Recorded {
		return d.recordPromotion(ctx, p)
	}
	return nil
}

func (d *Daemon) otherNode(ctx context.Context) string {
	objects, err := d.leases.objects.List(ctx, "nodes/")
	if err != nil {
		return ""
	}
	for _, object := range objects {
		name := filepath.Base(object.Name)
		if name != d.Config.Node && nodeName.MatchString(name) {
			return name
		}
	}
	return ""
}

func (d *Daemon) recordPromotion(ctx context.Context, p promotion) error {
	if p.StartedAt.IsZero() {
		p.StartedAt = time.Now().UTC()
		if err := d.writePromotion(p); err != nil {
			return err
		}
	}
	entries, etag, err := d.leases.events(ctx)
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.To == d.Config.Node && item.At.Equal(p.StartedAt) {
			p.Recorded = true
			return d.writePromotion(p)
		}
	}
	reason := map[string]string{"auto": "primary_lost", "manual": "planned", "force": "forced"}[p.Kind]
	event := Event{p.StartedAt, p.Kind, p.From, d.Config.Node, reason, max(0, int64(p.StartedAt.Sub(p.FromAt)/time.Second))}
	if err := d.leases.write(ctx, "events", etag, append([]Event{event}, entries[:min(19, len(entries))]...)); err != nil {
		return err
	}
	p.Recorded = true
	return d.writePromotion(p)
}

func (d *Daemon) install(ctx context.Context, l Lease) error {
	defer d.enterLongTask(daemonInstallBudget)()
	s, err := d.preparedReplica(ctx, l)
	if err != nil {
		return err
	}
	path := filepath.Join(d.Work, "install.json")
	var sealed sealedPosition
	if err := readLocalJSON(path, &sealed); err != nil || sealed.Term != l.Term {
		sealed, err = s.seal(ctx, d.leases, l)
		if err != nil {
			return err
		}
		if err := writeLocalJSON(path, sealed); err != nil {
			return err
		}
	}
	if s.local.Head.Generation != sealed.Gen || s.local.Sequence != sealed.Seq {
		return errors.New("副本与已封口位置不符")
	}
	if l.Released != nil && (sealed.Gen != l.Released.Gen || sealed.Seq < l.Released.Seq) {
		return errors.New("封口位置早于计划交接位置")
	}
	if err := verifyReplica(ctx, s.database(), s.local.Head.Schema); err != nil {
		return err
	}
	config := replicaConfigPath(d.replica, s.local.Head.Term)
	if err := d.Install(ctx, s.database(), config, l.Term); err != nil {
		return err
	}
	if err := WriteDatabaseTerm(d.Database, l.Term); err != nil {
		return err
	}
	return removeDurably(path)
}

func (d *Daemon) status(ctx context.Context) string {
	l := d.last
	if l.Holder == "" {
		if d.reason != "" {
			return "租约不可用：" + d.reason
		}
		return "租约不可用"
	}
	role := "备机"
	if l.Holder == d.Config.Node {
		role = "当班机"
	}
	standby := l.Standby
	switch standby {
	case "":
		standby = "无"
		if role == "备机" {
			role = "未登记"
		}
	default:
		if role == "备机" && standby != d.Config.Node {
			role = "未登记"
		}
	}
	auto := "关"
	if l.AutoFailover {
		auto = "开"
	}
	result := fmt.Sprintf("本机 %s (%s)\n当班机 %s\n备机 %s\n任期 %d\n自动切换 %s",
		displayName(d.Config.Node, l), role, displayName(l.Holder, l), displayName(standby, l), l.Term, auto)
	if d.reason != "" {
		result += "\n状态 " + d.reason
	}
	var primary PrimaryState
	if l.Holder == d.Config.Node && readLocalJSON(filepath.Join(d.Runtime, "primary.json"), &primary) == nil && primary.Sync.BaseError != "" && primary.Sync.BaseError != d.reason {
		result += "\n状态 " + primary.Sync.BaseError
	}
	var local progress
	// The machine on duty keeps the progress of the copy it was promoted from;
	// only a standby is behind anything.
	if err := readLocalJSON(filepath.Join(d.replica, "progress.json"), &local); err == nil && l.Holder != d.Config.Node {
		result += fmt.Sprintf("\n副本 %s/%d，落后 %d 秒", local.Head.Generation, local.Sequence, lagSeconds(time.Now(), local.At))
	}
	if events, _, err := d.leases.events(ctx); err == nil {
		for _, e := range events[:min(5, len(events))] {
			result += fmt.Sprintf("\n%s %s %s → %s", e.At.Format(time.RFC3339), e.Kind, displayName(e.From, l), displayName(e.To, l))
		}
	}
	return result
}
