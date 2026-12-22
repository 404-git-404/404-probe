package ha

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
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
}

type ControlResponse struct {
	Text    string `json:"text,omitempty"`
	Error   string `json:"error,omitempty"`
	Peer    string `json:"peer,omitempty"`
	Token   string `json:"token,omitempty"`
	Lag     int64  `json:"lag_seconds,omitempty"`
	Pending bool   `json:"pending,omitempty"`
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
				call, cancel := context.WithTimeout(ctx, 6*time.Minute)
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
		if request.Action != "auto" {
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
	case "auto":
		l, _, err := d.leases.Read(ctx)
		if err != nil {
			return ControlResponse{}, ErrLeaseOffline
		}
		if l.Holder != d.Config.Node {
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
	default:
		return ControlResponse{}, errors.New("未知主备控制命令")
	}
}

func (d *Daemon) manual(ctx context.Context) (ControlResponse, error) {
	l, _, err := d.leases.Read(ctx)
	if err != nil {
		return ControlResponse{}, err
	}
	if l.Holder == d.Config.Node {
		return ControlResponse{}, errors.New("本机已经是当班机")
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
		return ControlResponse{}, err
	}
	if l.Holder == d.Config.Node || l.AutoFailover {
		return ControlResponse{}, errors.New("强制接管需要本机为备机，且自动切换已关闭")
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
	if publicServing(ctx, d.origin) {
		return ControlResponse{}, errors.New("旧主机仍在线，请使用不带 --force 的命令")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopReplica()
	s, err := d.preparedReplica(ctx, l)
	if err != nil {
		return ControlResponse{}, err
	}
	d.forceToken, d.forceETag = rand.Text(), tag
	return ControlResponse{Peer: l.Holder, Token: d.forceToken, Lag: d.replicaLag(ctx, l, s.local)}, nil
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
	if publicServing(ctx, d.origin) {
		return ControlResponse{}, errors.New("旧主机仍在线，请使用不带 --force 的命令")
	}
	d.stopReplica()
	if err := d.claim(ctx, l, etag, "force"); err != nil {
		return ControlResponse{}, err
	}
	return ControlResponse{Text: "已取得租约，正在封口并安装副本"}, nil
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

func publicServing(ctx context.Context, origin string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	endpoint, err := url.JoinPath(origin, "api/v1/ha/ping")
	if err != nil {
		return false
	}
	for i := 0; i < 3; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return false
		}
		req.Header.Set("Cache-Control", "no-store")
		res, err := client.Do(req)
		if err != nil {
			continue
		}
		var reply struct {
			Term uint64 `json:"term"`
		}
		decoder := json.NewDecoder(io.LimitReader(res.Body, 1024))
		decoder.DisallowUnknownFields()
		valid := res.StatusCode == http.StatusOK && decoder.Decode(&reply) == nil && reply.Term > 0 && decoder.Decode(new(any)) == io.EOF
		res.Body.Close()
		if valid {
			return true
		}
	}
	return false
}
