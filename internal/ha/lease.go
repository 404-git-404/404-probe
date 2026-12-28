package ha

import (
	"context"
	"crypto/rand"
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
	// A renewal older than this no longer authorizes publishing to R2.
	freshLimit = time.Minute
	// Longer than a renewal period: an on duty primary always shows up.
	observeLimit = 45 * time.Second
	leaseRetry   = 2 * time.Second
)

var (
	ErrNotHolder    = errors.New("本机不是当班机")
	ErrLeaseOffline = errors.New("现在连不上 R2，暂时不能修改")
	ErrFenced       = errors.New("主备租约已失效")
	ErrDatabaseTerm = errors.New("本地库尚未安装到当前任期")
	ErrRebuild      = errors.New("正在重建同步，请几分钟后再试")
	ErrDuplicate    = errors.New("发现另一份相同的安装正在使用主备。如果这台是从备份还原或克隆出来的，请运行 404-probe-install ha leave")
	ErrDatabaseOld  = errors.New("本机数据库比记录旧，可能被还原过。请运行 404-probe-install ha takeover --force 从 R2 重装，或运行 404-probe-install ha leave")
	ErrRetired      = errors.New("主备已解除，请在本机运行 404-probe-install ha leave")
	ErrRemoved      = errors.New("本机已被移除，请运行 404-probe-install ha leave")
	ErrColdStart    = errors.New("机器重启过，需要主备守护进程先确认；请启动 404-probe-ha.service")
	ErrNoStandby    = errors.New("还没有备机")
	ErrStandbyGone  = errors.New("备机已经变了，交接取消")
	// ErrAlone keeps a primary from joining a Server that is not part of a pair.
	ErrAlone = errors.New("公网地址上已有一台单机 Server 在服务")
	// ErrR2Denied is an outage with a different remedy: the key is wrong.
	ErrR2Denied error = r2Denied{}
)

type r2Denied struct{}

func (r2Denied) Error() string        { return "R2 密钥无效或没有权限" }
func (r2Denied) Is(target error) bool { return target == ErrLeaseOffline }

// offline names why R2 could not be used.
func offline(err error) error {
	if errors.Is(err, backup.ErrObjectDenied) || errors.Is(err, ErrR2Denied) {
		return ErrR2Denied
	}
	return ErrLeaseOffline
}

// unreadable is offline with the message that fits where R2 was needed.
func unreadable(err error, message string) error {
	if errors.Is(err, backup.ErrObjectDenied) {
		return ErrR2Denied
	}
	return errors.New(message)
}

type Position struct {
	Gen     string    `json:"gen"`
	Seq     uint64    `json:"seq"`
	DrainAt time.Time `json:"drain_at"`
}

// Lease is the only object that decides ownership. Every write is conditional.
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
	// Standby is the only node that may take over. Empty means there is none.
	Standby string `json:"standby,omitempty"`
	// Retired is permanent: this cluster never has a primary again.
	Retired bool `json:"retired,omitempty"`
	// OwnerToken changes with every write by the primary and proves which
	// installation wrote last. Empty means a handoff is waiting to be taken.
	OwnerToken string `json:"owner_token,omitempty"`
	// WriteID keeps every body, and so every ETag, unique.
	WriteID string `json:"write_id,omitempty"`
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
		(l.Standby == "" || nodeName.MatchString(l.Standby) && l.Standby != l.Holder) &&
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

// A handover request older than this is left over: the standby gives up after
// five minutes. Its Server may have been restarted midway, so that nothing
// removed the request and the term never changed.
const handoffAbandoned = 10 * time.Minute

// HandoffPending reports whether a planned handover to the registered standby
// has been requested for lease's current term and may still be under way at
// now. The request is dated by the standby's clock, so the usual clock error is
// allowed on either side.
func (s *LeaseStore) HandoffPending(ctx context.Context, lease Lease, now time.Time) (bool, error) {
	if lease.Standby == "" {
		return false, nil
	}
	var h handoff
	_, err := s.read(ctx, "handoff", &h)
	if errors.Is(err, backup.ErrObjectMissing) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A missing time is far in the past.
	age := now.Sub(h.RequestedAt)
	if age > handoffAbandoned+clockSkewLimit || age < -clockSkewLimit {
		return false, nil
	}
	return h.Term == lease.Term && h.Nonce != "" && h.To == lease.Standby, nil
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

// writeLease is the only way the lease object is ever written.
func (s *LeaseStore) writeLease(ctx context.Context, etag string, l Lease) error {
	l.WriteID = rand.Text()
	if !l.valid() {
		return errors.New("主备租约格式无效")
	}
	return s.write(ctx, "lease", etag, l)
}

// Create publishes term 1 with no standby. The first start takes ownership.
func (s *LeaseStore) Create(ctx context.Context, version string, schema int, auto bool, now time.Time) error {
	l := Lease{Format: formatVersion, Home: s.Node, Holder: s.Node, Term: 1,
		AutoFailover: auto, RenewedAt: now.UTC(), Version: version, Schema: schema}
	return s.writeLease(ctx, "", l)
}

// transfer moves the lease to another term. The old holder becomes the standby,
// except when the holder takes its own cluster back with a new term.
func (s *LeaseStore) transfer(ctx context.Context, l Lease, etag, to string, released *Position, owner string, now time.Time) error {
	reclaim := l.Holder == to
	if etag == "" || l.Retired || l.Term == math.MaxUint64 || !nodeName.MatchString(to) || !reclaim && l.Standby != to {
		return errors.New("无法转移主备租约")
	}
	if !reclaim {
		l.Standby = l.Holder
	}
	l.Holder, l.Term, l.Counter, l.Released, l.OwnerToken = to, l.Term+1, 0, released, owner
	l.RenewedAt = now.UTC()
	return s.writeLease(ctx, etag, l)
}

// Membership outcomes of a standby's own lease writes.
const (
	MemberDone    = "done"    // the requested state is confirmed
	MemberHolder  = "holder"  // this node is the primary
	MemberRetired = "retired" // the cluster is gone
	MemberMissing = "missing" // there is no lease at all
	MemberTaken   = "taken"   // another node is registered
)

// Register makes this node the standby. It only takes an empty or own slot.
func (s *LeaseStore) Register(ctx context.Context) (string, error) {
	return s.member(ctx, func(l *Lease) (bool, string) {
		switch l.Standby {
		case s.Node:
			return false, MemberDone
		case "":
			l.Standby = s.Node
			return true, MemberDone
		}
		return false, MemberTaken
	})
}

// Revoke gives up takeover eligibility. MemberDone means that no earlier
// registration, claim or handoff can still make this node eligible: an empty
// slot is written too, which supersedes a registration still in flight.
func (s *LeaseStore) Revoke(ctx context.Context) (string, error) {
	return s.member(ctx, func(l *Lease) (bool, string) {
		if l.Standby == "" || l.Standby == s.Node {
			l.Standby = ""
			return true, MemberDone
		}
		return false, MemberDone
	})
}

// member retries an unresolved conditional write until one succeeds or a read
// shows that no write is needed.
func (s *LeaseStore) member(ctx context.Context, change func(*Lease) (bool, string)) (string, error) {
	for {
		l, etag, err := s.Read(ctx)
		switch {
		case errors.Is(err, backup.ErrObjectMissing):
			return MemberMissing, nil
		case err != nil:
		case l.Retired:
			return MemberRetired, nil
		case l.Holder == s.Node:
			return MemberHolder, nil
		default:
			write, outcome := change(&l)
			if !write {
				return outcome, nil
			}
			l.Counter++
			if err = s.writeLease(ctx, etag, l); err == nil {
				return outcome, nil
			}
		}
		if !pause(ctx, leaseRetry) {
			return "", errors.Join(offline(err), err)
		}
	}
}

// Retire permanently ends the cluster. The caller has already proved that it
// was on duty and has stopped serving. owns verifies the record on each read.
func (s *LeaseStore) Retire(ctx context.Context, owns func(Lease) bool) (string, error) {
	for {
		l, etag, err := s.Read(ctx)
		switch {
		case errors.Is(err, backup.ErrObjectMissing):
			return MemberMissing, nil
		case err != nil:
		case l.Retired:
			return MemberRetired, nil
		case l.Holder != s.Node || !owns(l):
			return MemberTaken, nil
		default:
			l.Retired, l.AutoFailover, l.Standby, l.Released = true, false, "", nil
			l.Counter++
			if err = s.writeLease(ctx, etag, l); err == nil {
				return MemberRetired, nil
			}
		}
		if !pause(ctx, leaseRetry) {
			return "", errors.Join(offline(err), err)
		}
	}
}

func (s *LeaseStore) events(ctx context.Context) ([]Event, string, error) {
	entries := []Event{}
	etag, err := s.read(ctx, "events", &entries)
	if errors.Is(err, backup.ErrObjectMissing) {
		return entries, "", nil
	}
	return entries, etag, err
}
