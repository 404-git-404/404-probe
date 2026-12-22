package ha

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"404-probe/internal/backup"
)

var (
	leaseTimeout = 10 * time.Second
	renewEvery   = 30 * time.Second
	renewRetry   = 5 * time.Second
	leaseLimit   = 4 * time.Minute
	staleLease   = 5 * time.Minute
)

var (
	ErrNotHolder    = errors.New("本机不是当班机")
	ErrLeaseOffline = errors.New("现在连不上 R2，暂时不能修改")
	ErrFenced       = errors.New("主备租约已失效")
	ErrDatabaseTerm = errors.New("本地库尚未安装到当前任期")
	ErrRebuild      = errors.New("正在重建同步，请几分钟后再试")
)

type Position struct {
	Gen     string    `json:"gen"`
	Seq     uint64    `json:"seq"`
	DrainAt time.Time `json:"drain_at"`
}

type Lease struct {
	Format       int       `json:"format"`
	Home         string    `json:"home"`
	Holder       string    `json:"holder"`
	Term         uint64    `json:"term"`
	Counter      uint64    `json:"counter"`
	AutoFailover bool      `json:"auto_failover"`
	RenewedAt    time.Time `json:"renewed_at"`
	Version      string    `json:"version"`
	Schema       int       `json:"schema"`
	Released     *Position `json:"released,omitempty"`
}

type handoff struct {
	To          string    `json:"to"`
	Term        uint64    `json:"term"`
	Nonce       string    `json:"nonce"`
	RequestedAt time.Time `json:"requested_at"`
}

type Event struct {
	At              time.Time `json:"at"`
	Kind            string    `json:"kind"`
	From            string    `json:"from"`
	To              string    `json:"to"`
	Reason          string    `json:"reason"`
	DowntimeSeconds int64     `json:"downtime_seconds"`
}

type LeaseStore struct{ settings }

func OpenLeaseStore(config Config) (*LeaseStore, error) {
	s, err := configure(config)
	if err != nil {
		return nil, err
	}
	return &LeaseStore{s}, nil
}

func (l Lease) valid() bool {
	return l.Format == formatVersion && nodeName.MatchString(l.Home) && nodeName.MatchString(l.Holder) &&
		l.Term > 0 && !l.RenewedAt.IsZero() && l.Version != "" && l.Schema > 0 &&
		(l.Released == nil || generationName.MatchString(l.Released.Gen) &&
			l.Released.Seq <= maxSequence && !l.Released.DrainAt.IsZero())
}

func (s *LeaseStore) Read(ctx context.Context) (Lease, string, error) {
	var l Lease
	etag, err := s.read(ctx, "lease", &l)
	if err != nil {
		return Lease{}, "", err
	}
	if !l.valid() {
		return Lease{}, "", errors.New("主备租约格式无效")
	}
	return l, etag, nil
}

func (s *LeaseStore) read(ctx context.Context, key string, value any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	meta, err := getJSON(ctx, s.settings, key, value)
	if err != nil {
		return "", err
	}
	if etag := meta.Get("ETag"); etag != "" {
		return etag, nil
	}
	return "", errors.New("R2 对象缺少 ETag")
}

func condition(etag string) http.Header {
	if etag == "" {
		return http.Header{"If-None-Match": {"*"}}
	}
	return http.Header{"If-Match": {etag}}
}

func (s *LeaseStore) write(ctx context.Context, key, etag string, value any) error {
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	return putJSON(ctx, s.settings, key, condition(etag), value)
}

func (s *LeaseStore) Create(ctx context.Context, version string, schema int, auto bool, now time.Time) error {
	l := Lease{Format: formatVersion, Home: s.Node, Holder: s.Node, Term: 1,
		AutoFailover: auto, RenewedAt: now.UTC(), Version: version, Schema: schema}
	if !l.valid() {
		return errors.New("主备租约格式无效")
	}
	return s.write(ctx, "lease", "", l)
}

func (s *LeaseStore) Delete(ctx context.Context, etag string) error {
	if etag == "" {
		return errors.New("删除主备租约需要 ETag")
	}
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	return s.objects.Delete(ctx, "lease", etag)
}

func (s *LeaseStore) transfer(ctx context.Context, l Lease, etag, to string, released *Position, now time.Time) error {
	if etag == "" || l.Term == math.MaxUint64 || !nodeName.MatchString(to) || l.Holder == to {
		return errors.New("无法转移主备租约")
	}
	l.Holder, l.Term, l.Counter, l.Released = to, l.Term+1, 0, released
	l.RenewedAt = now.UTC()
	return s.write(ctx, "lease", etag, l)
}

func (s *LeaseStore) events(ctx context.Context) ([]Event, string, error) {
	entries := []Event{}
	etag, err := s.read(ctx, "events", &entries)
	if errors.Is(err, backup.ErrObjectMissing) {
		return entries, "", nil
	}
	return entries, etag, err
}
