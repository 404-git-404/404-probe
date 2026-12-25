package ha

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"404-probe/internal/backup"
)

var (
	handoffWaitLimit    = 5 * time.Minute
	handoffWaitPoll     = 2 * time.Second
	handoffPrimaryFresh = 90 * time.Second
	forceObserveLimit   = 2 * time.Minute
	forceObservePoll    = 2 * time.Second
	drainStopTimeout    = 25 * time.Second
	controlPeerUID      = 0
)

type ControlRequest struct {
	Action string `json:"action"`
	Auto   bool   `json:"auto,omitempty"`
	Token  string `json:"token,omitempty"`
	Node   string `json:"node,omitempty"`
}

type ControlResponse struct {
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Peer  string `json:"peer,omitempty"`
	Token string `json:"token,omitempty"`
	Lag   int64  `json:"lag_seconds,omitempty"`
	// CopyAge is how long ago the copy stopped being known complete. A primary
	// that only lost R2 writes on after that, and Lag cannot show it.
	CopyAge int64 `json:"copy_age_seconds,omitempty"`
	Pending bool  `json:"pending,omitempty"`
	// Reclaim means the holder itself is starting over from R2.
	Reclaim bool `json:"reclaim,omitempty"`
}

func Control(ctx context.Context, runtime string, request ControlRequest) (ControlResponse, error) {
	return controlCall(ctx, filepath.Join(runtime, "control.sock"), func(uid int) bool { return uid == controlPeerUID }, request)
}

func StopTunnel(ctx context.Context, runtime string) error {
	_, err := controlCall(ctx, filepath.Join(runtime, "drain.sock"), func(uid int) bool { return uid == controlPeerUID }, ControlRequest{Action: "drain"})
	return err
}

func controlCall(ctx context.Context, path string, allowPeer func(int) bool, request ControlRequest) (ControlResponse, error) {
	var response ControlResponse
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return response, err
	}
	defer conn.Close()
	if allowPeer != nil {
		if uid, err := peerUID(conn); err != nil || !allowPeer(uid) {
			return response, errors.New("主备守护进程的 Unix socket 身份无效")
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return response, err
	}
	if err := json.NewDecoder(io.LimitReader(conn, 32<<10)).Decode(&response); err != nil {
		return response, err
	}
	if response.Error != "" {
		return response, errors.New(response.Error)
	}
	return response, nil
}

func listenControl(ctx context.Context, path string, uid int, allowPeer func(int) bool, handle func(context.Context, ControlRequest) (ControlResponse, error)) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("主备控制路径已被占用")
		}
		peer, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			peer.Close()
			return errors.New("主备控制 socket 已在使用")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return err
	}
	if uid >= 0 && uid != os.Geteuid() {
		if err := os.Chown(path, uid, -1); err != nil {
			listener.Close()
			return err
		}
	}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if allowPeer != nil {
					if uid, err := peerUID(conn); err != nil || !allowPeer(uid) {
						return
					}
				}
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				var request ControlRequest
				decoder := json.NewDecoder(io.LimitReader(conn, 8192))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&request); err != nil {
					return
				}
				limit := 6 * time.Minute
				if request.Action == "force-prepare" || request.Action == "register" {
					limit = daemonInstallBudget // may download a whole base
				}
				call, cancel := context.WithTimeout(ctx, limit)
				defer cancel()
				reply, err := handle(call, request)
				if err != nil {
					reply.Error = err.Error()
				}
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				_ = json.NewEncoder(conn).Encode(reply)
			}()
		}
	}()
	return nil
}

func (a *Authority) ListenSettings(ctx context.Context) error {
	return listenControl(ctx, filepath.Join(a.runtime, "server.sock"), -1, func(uid int) bool { return uid == controlPeerUID }, func(ctx context.Context, request ControlRequest) (ControlResponse, error) {
		switch request.Action {
		case "auto":
		case "forget":
			return ControlResponse{Text: "已移除备机"}, a.Forget(ctx, request.Node)
		default:
			return ControlResponse{}, errors.New("未知主备控制命令")
		}
		err := a.SetAuto(ctx, request.Auto)
		if errors.Is(err, ErrPending) {
			return ControlResponse{Text: err.Error(), Pending: true}, nil
		}
		return ControlResponse{Text: "已保存自动切换设置"}, err
	})
}

func (d *Daemon) listenControls(ctx context.Context) error {
	if err := ensureRuntimeDir(d.Runtime, d.OwnerUID); err != nil {
		return err
	}
	allowServer := func(uid int) bool {
		return uid == controlPeerUID || (d.OwnerUID > 0 && uid == d.OwnerUID)
	}
	if err := listenControl(ctx, filepath.Join(d.Runtime, "drain.sock"), d.OwnerUID, allowServer, func(ctx context.Context, request ControlRequest) (ControlResponse, error) {
		if request.Action != "drain" {
			return ControlResponse{}, errors.New("未知主备控制命令")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if _, err := os.Stat(serveMarker(d.Runtime)); !errors.Is(err, os.ErrNotExist) {
			return ControlResponse{}, errors.New("Server 尚未停写")
		}
		stop, cancel := context.WithTimeout(ctx, drainStopTimeout)
		defer cancel()
		return ControlResponse{}, d.Services.Stop(stop, d.tunnel)
	}); err != nil {
		return err
	}
	return listenControl(ctx, filepath.Join(d.Runtime, "control.sock"), -1, func(uid int) bool { return uid == controlPeerUID }, d.command)
}

func (d *Daemon) command(ctx context.Context, request ControlRequest) (ControlResponse, error) {
	switch request.Action {
	case "status":
		d.mu.Lock()
		defer d.mu.Unlock()
		return ControlResponse{Text: d.status(ctx)}, nil
	case "auto", "forget":
		l, _, err := d.leases.Read(ctx)
		if err != nil {
			return ControlResponse{}, offline(err)
		}
		if l.Holder != d.Config.Node {
			if request.Action == "forget" {
				return ControlResponse{}, errors.New("请在当班机移除备机")
			}
			return ControlResponse{}, errors.New("请在当班机或面板修改自动切换")
		}
		allowServer := func(uid int) bool {
			return uid == controlPeerUID || (d.OwnerUID > 0 && uid == d.OwnerUID)
		}
		return controlCall(ctx, filepath.Join(d.Runtime, "server.sock"), allowServer, request)
	case "takeover":
		return d.manual(ctx)
	case "force-prepare":
		return d.prepareForce(ctx)
	case "force":
		return d.force(ctx, request.Token)
	case "register":
		return d.register(ctx)
	default:
		return ControlResponse{}, errors.New("未知主备控制命令")
	}
}

// register makes this node the standby once its replica is usable.
func (d *Daemon) register(ctx context.Context) (ControlResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l, _, err := d.leases.Read(ctx)
	if err != nil {
		return ControlResponse{}, offline(err)
	}
	if l.Retired {
		return ControlResponse{}, ErrRetired
	}
	d.stopReplica()
	if _, err := d.preparedReplica(ctx, l); err != nil {
		return ControlResponse{}, err
	}
	outcome, err := d.leases.Register(ctx)
	if err != nil {
		return ControlResponse{}, err
	}
	if outcome != MemberDone {
		return ControlResponse{}, errors.New("无法登记为备机：" + map[string]string{
			MemberHolder: "本机已经是当班机", MemberRetired: ErrRetired.Error(),
			MemberMissing: "R2 上没有租约", MemberTaken: "已经有另一台备机"}[outcome])
	}
	if err := d.setMember(); err != nil {
		return ControlResponse{}, err
	}
	return ControlResponse{Text: "已登记为备机"}, nil
}

func (d *Daemon) manual(ctx context.Context) (ControlResponse, error) {
	l, _, err := d.leases.Read(ctx)
	if err != nil {
		return ControlResponse{}, offline(err)
	}
	if err := d.mayTakeOver(l); err != nil {
		return ControlResponse{}, err
	}
	if time.Since(l.RenewedAt) > handoffPrimaryFresh {
		return ControlResponse{}, errors.New("旧主机最近 90 秒没有续约")
	}
	d.mu.Lock()
	d.stopReplica()
	s, err := d.preparedReplica(ctx, l)
	d.mu.Unlock()
	if err != nil {
		return ControlResponse{}, err
	}
	if age := d.replicaLag(ctx, l, s.local); age > 60 || age < 0 {
		return ControlResponse{}, errors.New("副本落后超过 60 秒或同步位置未知")
	}
	var prior handoff
	etag, err := d.leases.read(ctx, "handoff", &prior)
	if err != nil && !errors.Is(err, backup.ErrObjectMissing) {
		return ControlResponse{}, err
	}
	request := handoff{To: d.Config.Node, Term: l.Term, Nonce: rand.Text(), RequestedAt: time.Now().UTC()}
	writeErr := d.leases.write(ctx, "handoff", etag, request)
	if errors.Is(writeErr, backup.ErrObjectPrecondition) {
		return ControlResponse{}, writeErr
	}
	confirmed := writeErr == nil
	wait, cancel := context.WithTimeout(ctx, handoffWaitLimit)
	defer cancel()
	for wait.Err() == nil {
		next, _, err := d.leases.Read(wait)
		if err == nil && next.Holder == d.Config.Node && next.Term == l.Term+1 && next.Released != nil {
			return ControlResponse{Text: "已收到交出租约，正在封口并安装副本"}, nil
		}
		if err == nil && next.Retired {
			return ControlResponse{}, ErrRetired
		}
		if err == nil && next.Term != l.Term {
			return ControlResponse{}, errors.New("租约已改变，计划交接未完成")
		}
		if err == nil {
			var current handoff
			_, hErr := d.leases.read(wait, "handoff", &current)
			if hErr == nil && current.Nonce == request.Nonce && current.Term == l.Term {
				confirmed = true
			} else if confirmed && errors.Is(hErr, backup.ErrObjectMissing) {
				check, _, checkErr := d.leases.Read(wait)
				if checkErr == nil && check.Holder == d.Config.Node && check.Term == l.Term+1 && check.Released != nil {
					return ControlResponse{Text: "已收到交出租约，正在封口并安装副本"}, nil
				}
				if checkErr == nil && check.Term == l.Term && check.Holder == l.Holder {
					return ControlResponse{}, errors.New("当班机取消了交接，请稍后再试（原因见当班机日志）")
				}
			}
		}
		if !pause(wait, handoffWaitPoll) {
			break
		}
	}
	return ControlResponse{}, errors.New("五分钟内未确认交接结果")
}

// mayTakeOver allows only the registered standby to ask for the lease.
func (d *Daemon) mayTakeOver(l Lease) error {
	record, _, err := d.records.load()
	if err != nil {
		return err
	}
	if err := record.blockedError(); err != nil {
		return err
	}
	switch {
	case l.Retired:
		return ErrRetired
	case l.Holder == d.Config.Node:
		return errors.New("本机已经是当班机")
	case l.Standby != d.Config.Node:
		return errNotStandby
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (d *Daemon) prepareForce(ctx context.Context) (ControlResponse, error) {
	l, tag, err := d.leases.Read(ctx)
	if err != nil {
		return ControlResponse{}, offline(err)
	}
	if l.Retired {
		return ControlResponse{}, ErrRetired
	}
	// The holder may force too: it takes a new term and reinstalls from R2,
	// which is how a blocked installation recovers.
	reclaim := l.Holder == d.Config.Node
	if !reclaim {
		if err := d.mayTakeOver(l); err != nil {
			return ControlResponse{}, err
		}
		// With the switch on, a person only decides when the copy is too old
		// for the standby to take over by itself.
		if l.AutoFailover && !d.declinedAsStale(ctx, l) {
			return ControlResponse{}, errors.New("自动切换开着，不需要强制接管；要强制请先在当班机关闭它")
		}
	}
	start, err := d.now()
	if err != nil {
		return ControlResponse{}, err
	}
	for {
		if !pause(ctx, forceObservePoll) {
			return ControlResponse{}, ctx.Err()
		}
		before, err := d.now()
		if err != nil {
			return ControlResponse{}, err
		}
		_, observed, err := d.leases.Read(ctx)
		if err != nil || observed != tag {
			return ControlResponse{}, errors.New("两分钟内租约发生变化或无法读取")
		}
		if before.boot-start.boot >= forceObserveLimit {
			break
		}
	}
	if err := d.addressFree(ctx); err != nil {
		return ControlResponse{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopReplica()
	if reclaim {
		if err := d.stopUnitPair(ctx); err != nil {
			return ControlResponse{}, err
		}
		// Start over from R2 and nothing that was on this disk.
		if err := os.RemoveAll(d.replica); err != nil {
			return ControlResponse{}, err
		}
	}
	s, err := d.preparedReplica(ctx, l)
	if err != nil {
		return ControlResponse{}, err
	}
	d.forceToken, d.forceETag = rand.Text(), tag
	lag, age := int64(-1), int64(0)
	if at, known := d.copyTime(ctx, l, s.local); known {
		lag = wholeSeconds(l.RenewedAt.Sub(at))
		if now, err := d.now(); err == nil {
			age = wholeSeconds(now.wall.Sub(at))
		}
	}
	return ControlResponse{Peer: l.Holder, Reclaim: reclaim, Token: d.forceToken, Lag: lag, CopyAge: age}, nil
}

// wholeSeconds rounds a span up, so anything missing never shows as nothing.
func wholeSeconds(span time.Duration) int64 {
	return int64((max(0, span) + time.Second - 1) / time.Second)
}

func (d *Daemon) replicaLag(ctx context.Context, l Lease, local progress) int64 {
	var primary nodeState
	if _, err := d.leases.read(ctx, "nodes/"+l.Holder, &primary); err == nil && primary.Role == "primary" && primary.Term == l.Term &&
		primary.Generation == local.Head.Generation && primary.Sequence == local.Sequence && primary.PendingBytes == 0 && time.Since(primary.Updated) < 90*time.Second {
		return 0
	}
	return lagSeconds(time.Now(), local.At)
}

func (d *Daemon) force(ctx context.Context, token string) (ControlResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if token == "" || token != d.forceToken {
		return ControlResponse{}, errors.New("强制接管确认已失效")
	}
	d.forceToken = ""
	l, etag, err := d.leases.Read(ctx)
	if err != nil || etag != d.forceETag {
		return ControlResponse{}, errors.New("租约已改变，强制接管取消")
	}
	if err := d.addressFree(ctx); err != nil {
		return ControlResponse{}, err
	}
	d.stopReplica()
	if l.Holder == d.Config.Node {
		if err := d.stopUnitPair(ctx); err != nil {
			return ControlResponse{}, err
		}
		// Keep the doubtful database aside; the new term installs a replica.
		if term := readTerm(d.Database); term != 0 {
			done := d.enterLongTask(daemonRetireBudget)
			err := d.Retire(ctx, term)
			done()
			if err != nil {
				return ControlResponse{}, err
			}
		}
		_ = removeDurably(filepath.Join(d.Work, "install.json"))
	}
	if err := d.claim(ctx, l, etag, "force"); err != nil {
		return ControlResponse{}, err
	}
	return ControlResponse{Text: "已取得租约，正在封口并安装副本"}, nil
}

// addressFree refuses a forced takeover while anything serves the address.
func (d *Daemon) addressFree(ctx context.Context) error {
	switch term, alone := probePublic(ctx, d.origin); {
	case term > 0:
		return errors.New("旧主机仍在线，请使用不带 --force 的命令")
	case alone:
		return ErrAlone
	}
	return nil
}

// declinedAsStale reports whether the standby has waited as long as an automatic
// takeover would and held back only because its copy is too old.
func (d *Daemon) declinedAsStale(ctx context.Context, l Lease) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now, err := d.now()
	if err != nil || !d.canAutoClaim(now) {
		return false
	}
	local, err := readReplicaProgress(d.replica)
	if err != nil {
		return false
	}
	lost, known := d.lostData(ctx, l, local)
	return known && lost >= staleDataLimit
}

func validateOrigin(value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("主备 public_origin 无效")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (ip.IsLoopback() || u.Hostname() == "localhost")) {
		return errors.New("主备 public_origin 需要 HTTPS")
	}
	return nil
}
