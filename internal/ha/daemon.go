package ha

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/storage"
)

const (
	ExitNotHolder = 71
	ExitOffline   = 72
	ExitFenced    = 73
	ExitWrongTerm = 74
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
}

type Daemon struct {
	DaemonOptions
	leases  *LeaseStore
	replica string
	origin  string
	server  string
	tunnel  string
	now     func() (moment, error)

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
}

type promotion struct {
	Term      uint64    `json:"term"`
	From      string    `json:"from"`
	Kind      string    `json:"kind"`
	FromAt    time.Time `json:"from_at"`
	StartedAt time.Time `json:"started_at,omitempty"`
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
		origin: opts.Config.PublicOrigin, server: serverUnit, tunnel: tunnelUnit, now: clockNow}, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	if err := d.listenControls(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	defer func() { d.mu.Lock(); defer d.mu.Unlock(); d.stopReplica() }()
	_ = NotifySystemd("READY=1")
	go func() {
		watch := time.NewTicker(10 * time.Second)
		defer watch.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-watch.C:
				_ = NotifySystemd("WATCHDOG=1")
			}
		}
	}()
	for ctx.Err() == nil {
		d.mu.Lock()
		err := d.step(ctx)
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
	now, err := d.now()
	if err != nil {
		return err
	}
	l, etag, err := d.leases.Read(ctx)
	if err != nil {
		if d.last.Holder == "" || d.localLeaseExpired(now) {
			_ = d.stopUnitPair(ctx)
		}
		return ErrLeaseOffline
	}
	previous := d.last
	d.observe(l, etag, now)
	if l.Holder == d.Config.Node {
		d.stopReplica()
		return d.primary(ctx, l, previous)
	}
	if err := d.stopUnitPair(ctx); err != nil {
		return err
	}
	if term := readTerm(d.Database); term != 0 {
		if err := d.Retire(ctx, term); err != nil {
			return err
		}
	}
	if d.stopSync == nil {
		d.startReplica(ctx)
	}
	if !l.AutoFailover {
		return nil
	}
	if !d.canAutoClaim(now) {
		return errors.New("等待租约 ETag 保持不变满五分钟")
	}
	if publicServing(ctx, d.origin) {
		return errors.New("旧主机仍在线")
	}
	d.stopReplica()
	if err := d.claim(ctx, l, etag, "auto"); err != nil {
		d.startReplica(ctx)
		return err
	}
	return nil
}

func (d *Daemon) canAutoClaim(now moment) bool {
	return d.last.AutoFailover && d.lastETag != "" && now.boot-d.firstSeen >= staleLease
}

func (d *Daemon) localLeaseExpired(now moment) bool {
	var primary PrimaryState
	return readLocalJSON(filepath.Join(d.Runtime, "primary.json"), &primary) == nil && primary.Armed &&
		now.boot-time.Duration(primary.LastBootNS) >= leaseLimit
}

func (d *Daemon) stopUnitPair(ctx context.Context) error {
	for _, unit := range []string{d.tunnel, d.server} {
		state, err := d.Services.State(ctx, unit)
		if err != nil || !state.Stopped {
			if err := d.Services.Stop(ctx, unit); err != nil {
				return err
			}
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
	return d.leases.transfer(ctx, l, etag, d.Config.Node, nil, time.Now())
}

func (d *Daemon) writePromotion(p promotion) error {
	return writeLocalJSON(filepath.Join(d.Work, "promotion.json"), p)
}

func (d *Daemon) primary(ctx context.Context, l, previous Lease) error {
	var p promotion
	_ = readLocalJSON(filepath.Join(d.Work, "promotion.json"), &p)
	if p.Term != l.Term && l.Released != nil {
		p = promotion{Term: l.Term, From: previous.Holder, Kind: "manual", FromAt: l.Released.DrainAt}
		if p.From == "" || p.From == l.Holder {
			p.From = d.otherNode(ctx)
		}
		if err := d.writePromotion(p); err != nil {
			return err
		}
	}
	if readTerm(d.Database) != l.Term {
		if err := d.stopUnitPair(ctx); err != nil {
			return err
		}
		if err := d.install(ctx, l); err != nil {
			return err
		}
	}
	state, err := d.Services.State(ctx, d.server)
	if err != nil {
		return err
	}
	if !state.Active {
		if err := d.Services.Stop(ctx, d.tunnel); err != nil {
			return err
		}
		if time.Now().Before(d.nextStart) {
			return errors.New("等待重试启动 Server")
		}
		d.nextStart = time.Now().Add(30 * time.Second)
		if err := d.Services.Start(ctx, d.server); err != nil {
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
		if p.Term == l.Term && p.Kind != "manual" && publicServing(ctx, d.origin) {
			return errors.New("旧主机仍在线")
		}
		if err := d.Services.Start(ctx, d.tunnel); err != nil {
			return err
		}
	}
	if p.Term == l.Term && p.Kind != "" {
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
			return nil
		}
	}
	reason := map[string]string{"auto": "primary_lost", "manual": "planned", "force": "forced"}[p.Kind]
	event := Event{p.StartedAt, p.Kind, p.From, d.Config.Node, reason, max(0, int64(p.StartedAt.Sub(p.FromAt)/time.Second))}
	return d.leases.write(ctx, "events", etag, append([]Event{event}, entries[:min(19, len(entries))]...))
}

func (d *Daemon) install(ctx context.Context, l Lease) error {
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
		return "租约不可用"
	}
	role := "备机"
	if l.Holder == d.Config.Node {
		role = "当班机"
	}
	result := fmt.Sprintf("本机 %s (%s)\n当班机 %s\n任期 %d\n自动切换 %s", d.Config.Node, role, l.Holder, l.Term, strconv.FormatBool(l.AutoFailover))
	if d.reason != "" {
		result += "\n状态 " + d.reason
	}
	var local progress
	if err := readLocalJSON(filepath.Join(d.replica, "progress.json"), &local); err == nil {
		result += fmt.Sprintf("\n副本 %s/%d，落后 %d 秒", local.Head.Generation, local.Sequence, lagSeconds(time.Now(), local.At))
	}
	if events, _, err := d.leases.events(ctx); err == nil {
		for _, e := range events[:min(5, len(events))] {
			result += fmt.Sprintf("\n%s %s %s → %s", e.At.Format(time.RFC3339), e.Kind, e.From, e.To)
		}
	}
	return result
}
