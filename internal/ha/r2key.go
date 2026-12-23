package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"404-probe/internal/backup"
)

var (
	r2KeyReadyLimit = 2 * time.Minute
	// ha leave --r2-lost: how long R2 must stay unreadable, how long the edge
	// is given to drop this connector, and the pause between the three probes.
	r2LostWatch  = time.Minute
	r2LostPoll   = 5 * time.Second
	r2LostSettle = 10 * time.Second
	r2LostPause  = 3 * time.Second
)

var errR2Readable = errors.New("现在能读到 R2，请用 404-probe-install ha leave（密钥失效用 ha r2-key），什么都没有改动")

// Cloudflare's answer when a tunnel has no connector.
const statusNoConnector = 530

var statusClient = http.Client{Timeout: 10 * time.Second, CheckRedirect: pingClient.CheckRedirect}

// publicStatus is the HTTP status the public address answers a ping with.
func publicStatus(ctx context.Context, origin string) (int, error) {
	endpoint, err := url.JoinPath(origin, "api/v1/ha/ping")
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Cache-Control", "no-store")
	res, err := statusClient.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

// R2Key replaces this machine's R2 access key. Nothing changes unless the new
// key reads this pair's lease and writes this node's own report.
func (s *Setup) R2Key(ctx context.Context) error {
	s.defaults()
	if !s.configured() {
		return errors.New("这台机器没有开启主备")
	}
	config, err := s.loadConfig()
	if err != nil {
		return err
	}
	var keys [2]string
	for i, prompt := range []string{"新的 R2 Access Key ID（输入不显示）：", "新的 R2 Secret Access Key（输入不显示）："} {
		if keys[i], err = s.Console.Secret(prompt); err != nil {
			return err
		}
		if keys[i] = strings.TrimSpace(keys[i]); keys[i] == "" {
			return errors.New("没有输入密钥，什么都没有改动")
		}
	}
	next := config
	next.R2.AccessKey, next.R2.SecretKey = keys[0], keys[1]
	store, err := s.OpenStore(next)
	if err != nil {
		return errors.New("这个密钥的格式不对，什么都没有改动")
	}
	l, _, err := store.Read(ctx)
	switch {
	case errors.Is(err, backup.ErrObjectDenied):
		return errors.New("新密钥无效或没有权限，什么都没有改动")
	case errors.Is(err, backup.ErrObjectMissing):
		return errors.New("用新密钥看不到这套主备的租约，请确认账户和存储桶，什么都没有改动")
	case err != nil:
		return errors.New("现在读不到 R2，什么都没有改动，请稍后重试")
	}
	if err := verifyNodeWrite(ctx, store, config.Node); err != nil {
		return fmt.Errorf("新密钥写不进 R2，什么都没有改动：%w", offline(err))
	}

	// The stored file keeps its relative identity path and its permissions.
	path := s.Paths.at(haConfigFile)
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	raw, err := readLimitedFile(path, configLimit)
	if err != nil {
		return err
	}
	var saved Config
	if err := json.Unmarshal(raw, &saved); err != nil {
		return errors.New("主备配置文件无法识别，什么都没有改动")
	}
	saved.R2.AccessKey, saved.R2.SecretKey = keys[0], keys[1]
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if err := s.writeFile(haConfigFile, data, info.Mode().Perm()); err != nil {
		return err
	}

	work := context.WithoutCancel(ctx)
	primary := l.Holder == config.Node && !l.Retired
	s.Console.Printf("新密钥已经保存，正在重启主备服务")
	if err := s.Units.Stop(work, daemonUnitName); err != nil {
		return fmt.Errorf("密钥已经换好，但守护进程没有停下，请运行 systemctl restart 404-probe-ha：%w", err)
	}
	restartServer := primary && !s.stopped(work, serverUnitName)
	if restartServer {
		s.Console.Printf("面板会停几秒")
		if err := s.Units.Stop(work, serverUnitName); err != nil {
			return errors.Join(fmt.Errorf("密钥已经换好，但 Server 没有停下：%w", err), s.Units.Start(work, daemonUnitName))
		}
	}
	if err := s.Units.Start(work, daemonUnitName); err != nil {
		return fmt.Errorf("密钥已经换好，但守护进程没有启动（journalctl -u 404-probe-ha）：%w", err)
	}
	if primary {
		if err := s.waitFor(ctx, r2KeyReadyLimit, "等待面板恢复", func() bool { return s.Probe(ctx, config.PublicOrigin) }); err != nil {
			s.Console.Printf("面板还没有从公网恢复，用 404-probe-install ha status 查看原因")
		}
	}
	s.Console.Printf("这台机器已经改用新密钥。另一台也要运行一次 404-probe-install ha r2-key。")
	s.Console.Printf("旧的加入码里是旧密钥，已经作废；需要时在当班机运行 404-probe-install ha join-code 重新生成。")
	return nil
}

// verifyNodeWrite rewrites this node's own report with what it already says.
func verifyNodeWrite(ctx context.Context, store *LeaseStore, node string) error {
	var current json.RawMessage
	etag, err := store.read(ctx, "nodes/"+node, &current)
	var value any = current
	if errors.Is(err, backup.ErrObjectMissing) {
		etag, value = "", nodeState{}
	} else if err != nil {
		return err
	}
	// Losing the race against the node's own report still proves the permission.
	if err := store.write(ctx, "nodes/"+node, etag, value); !errors.Is(err, backup.ErrObjectPrecondition) {
		return err
	}
	return nil
}

// leaveWithoutR2 ends this machine's part in the pair when R2 is gone for
// good. It never writes the lease. A standby only deletes its own files. The
// last primary becomes a single machine, so it has to establish by other means
// that nothing else is serving.
func (s *Setup) leaveWithoutR2(ctx context.Context, config Config, store *LeaseStore, record installation) error {
	s.Console.Printf("先确认 R2 确实读不到，需要一分钟")
	for started := time.Now(); ; {
		_, _, err := store.Read(ctx)
		if err == nil {
			return errR2Readable
		}
		if time.Since(started) >= r2LostWatch {
			if offline(err) == ErrR2Denied {
				s.Console.Printf("%v。如果只是令牌过期或换过密钥，改用 404-probe-install ha r2-key，不用退出主备：在下面的确认处直接回车即可取消。", ErrR2Denied)
			}
			break
		}
		if !pause(ctx, r2LostPoll) {
			return ctx.Err()
		}
	}
	database := s.Paths.at(serverDatabase)
	var last membership
	known := readLocalJSON(s.work(membershipFile), &last) == nil
	if s.standbyWithoutR2(ctx, config, last, known) {
		return s.leaveStandbyWithoutR2(ctx, store, record)
	}
	owner, found, err := ownerFor(database, 0).load()
	if err != nil {
		return err
	}
	if !found || owner.Blocked != "" || owner.Term == 0 || readTerm(database) != owner.Term ||
		known && (last.Holder != config.Node || last.Term != owner.Term) {
		return errors.New("本机记录显示它不是最后的当班机，什么都没有改动。请在最后当班的那台运行")
	}

	daemonWas, tunnelWas := s.active(ctx, daemonUnitName), s.active(ctx, tunnelUnitName)
	work := context.WithoutCancel(ctx)
	// The Server keeps running until the checks pass: without R2 it could not
	// be started again if they fail.
	restore := func(cause error) error {
		var errs []error
		if tunnelWas {
			errs = append(errs, s.Units.Start(work, tunnelUnitName))
		}
		if daemonWas {
			errs = append(errs, s.Units.Start(work, daemonUnitName))
		}
		if err := errors.Join(errs...); err != nil {
			return errors.Join(cause, errors.New("原来的服务没有全部启动，请检查 systemctl status cloudflared 404-probe-ha"), err)
		}
		return cause
	}
	for _, unit := range []string{daemonUnitName, tunnelUnitName} {
		if err := s.stopIfPresent(work, unit); err != nil {
			return restore(err)
		}
	}
	s.Console.Printf("已暂停本机的 cloudflared，确认公网地址上没有别的连接器")
	wait := r2LostSettle
	for range 3 {
		if !pause(ctx, wait) {
			return restore(ctx.Err())
		}
		wait = r2LostPause
		status, err := s.Status(ctx, config.PublicOrigin)
		if err != nil {
			return restore(errors.New("本机访问不到公网地址，不能确认另一台没有在服务，已恢复原样"))
		}
		if status != statusNoConnector {
			return restore(fmt.Errorf("公网地址上还有回答（HTTP %d），可能另一台在服务，已恢复原样", status))
		}
	}

	if known && last.Standby != "" {
		name := ShortName(last.Standby)
		answer, err := s.Console.Ask(fmt.Sprintf("请确认 %s 已经关机、卸载，或已经在那台退出主备，然后输入它的节点名：", name))
		if answer = strings.TrimSpace(answer); err != nil || answer != name && answer != last.Standby {
			return restore(errDeclined)
		}
	} else {
		answer, err := s.Console.Ask("本机记录里没有另一台。确认没有别的机器还在用这套主备，请输入 yes：")
		if err != nil || strings.TrimSpace(answer) != "yes" {
			return restore(errDeclined)
		}
	}
	// R2 or another connector may have come back while waiting for input.
	if _, _, err := store.Read(ctx); err == nil {
		return restore(errR2Readable)
	}
	status, err := s.Status(ctx, config.PublicOrigin)
	if err != nil {
		return restore(errors.New("本机访问不到公网地址，不能确认另一台没有在服务，已恢复原样"))
	}
	if status != statusNoConnector {
		return restore(fmt.Errorf("公网地址上还有回答（HTTP %d），可能另一台在服务，已恢复原样", status))
	}
	if err := s.stopIfPresent(work, serverUnitName); err != nil {
		return restore(err)
	}
	return s.leaveRestore(work, leaveState{Stage: leaveRestore, Record: record, R2Lost: true}, nil)
}

// standbyWithoutR2 reports whether this machine can only be a standby: it runs
// neither the Server nor the connector, and the last lease it saw named another
// holder. Without that record it must hold no trace of having been on duty.
func (s *Setup) standbyWithoutR2(ctx context.Context, config Config, last membership, known bool) bool {
	if !s.stopped(ctx, serverUnitName) || !s.stopped(ctx, tunnelUnitName) {
		return false
	}
	if known && last.Holder != "" {
		return last.Holder != config.Node
	}
	database := s.Paths.at(serverDatabase)
	for _, path := range []string{database, ownerFor(database, 0).path, termMarker(database)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

// stopped is true only when a unit certainly runs nothing.
func (s *Setup) stopped(ctx context.Context, unit string) bool {
	exists, err := s.Units.Exists(ctx, unit)
	if err != nil || !exists {
		return err == nil
	}
	state, err := s.Units.State(ctx, unit)
	return err == nil && state.Stopped
}

// leaveStandbyWithoutR2 removes a standby that cannot give up its slot in the
// lease. It neither probes the public address nor touches the primary.
func (s *Setup) leaveStandbyWithoutR2(ctx context.Context, store *LeaseStore, record installation) error {
	if err := s.confirmLocal("这台是备机。只清理本机，不改 R2；会删除副本数据和 Server 程序，保留本机 Agent。"); err != nil {
		return err
	}
	work := context.WithoutCancel(ctx)
	// R2 may have come back while this waited, and the daemon may have taken
	// over. With the daemon stopped nothing can change any more.
	daemonWas := s.active(ctx, daemonUnitName)
	if err := s.stopIfPresent(work, daemonUnitName); err != nil {
		return err
	}
	var refused error
	if _, _, err := store.Read(ctx); err == nil {
		refused = errR2Readable
	} else if !s.stopped(ctx, serverUnitName) || !s.stopped(ctx, tunnelUnitName) {
		refused = errors.New("本机的 Server 或 cloudflared 在运行，什么都没有改动")
	}
	if refused != nil {
		if daemonWas {
			if err := s.Units.Start(work, daemonUnitName); err != nil {
				return errors.Join(refused, errors.New("主备守护进程没有启动，请检查 journalctl -u 404-probe-ha"), err)
			}
		}
		return refused
	}
	return s.leaveLocal(work, leaveState{Record: record, R2Lost: true})
}
