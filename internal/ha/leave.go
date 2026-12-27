package ha

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"404-probe/internal/backup"
)

const leaveStateFile = "leave.json"

const (
	leaveRestore = "restore" // the lease is retired; this becomes a single machine
	leaveRemove  = "remove"  // only this machine's files are left to delete
)

// leaveState is written once nothing but local work remains.
type leaveState struct {
	Stage  string       `json:"stage"`
	Record installation `json:"installation"`
	// R2Lost leaves R2 untouched, also on a rerun.
	R2Lost bool `json:"r2_lost,omitempty"`
}

var (
	leaveLeaseLimit  = 2 * time.Minute
	leaveReportLimit = 150 * time.Second
	reportFresh      = 3 * time.Minute
)

// Leave ends this machine's part in the pair. On the primary it ends the pair
// and turns the machine back into a single one.
func (s *Setup) Leave(ctx context.Context) error {
	s.defaults()
	var interrupted installation
	if found, err := s.loadState(joinStateFile, &interrupted); err != nil {
		return err
	} else if found && interrupted.Done {
		if err := removeDurably(s.work(joinStateFile)); err != nil {
			return err
		}
	} else if found {
		if err := s.joinUndo(context.WithoutCancel(ctx), &interrupted); err != nil {
			return fmt.Errorf("清理没做完的加入失败：%w", err)
		}
		s.Console.Printf("已清理没做完的加入")
		return os.RemoveAll(s.work(joinStateFile))
	}
	var initialising initState
	if found, err := s.loadState(initStateFile, &initialising); err != nil {
		return err
	} else if found && initialising.Switched {
		if err := removeDurably(s.work(initStateFile)); err != nil {
			return err
		}
	} else if found {
		return errors.New("初始化还没做完，先运行 404-probe-install ha init（它会继续或恢复原状）")
	}
	var state leaveState
	resuming, err := s.loadState(leaveStateFile, &state)
	if err != nil {
		return err
	}
	var record installation
	if _, err := s.loadState(installedFile, &record); err != nil {
		return err
	}
	if resuming {
		s.Console.Printf("接着完成上次没做完的退出")
		switch state.Stage {
		case leaveRestore:
			return s.leaveRestore(context.WithoutCancel(ctx), state, nil)
		case leaveRemove:
			return s.leaveLocal(context.WithoutCancel(ctx), state)
		}
		return errors.New("退出记录无法识别：" + s.work(leaveStateFile))
	}
	if !s.configured() {
		return errors.New("这台机器没有开启主备")
	}
	config, err := s.loadConfig()
	if err != nil {
		return err
	}
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	owner, _, err := ownerFor(s.Paths.at(serverDatabase), 0).load()
	if err != nil {
		return err
	}
	if owner.Blocked != "" {
		return s.leaveCopy(ctx, record, "这台机器被判定为另一份相同的安装（或数据比记录旧）")
	}
	if s.R2Lost {
		return s.leaveWithoutR2(ctx, config, store, record)
	}
	l, _, err := store.Read(ctx)
	switch {
	case errors.Is(err, backup.ErrObjectMissing):
		return s.leaveCopy(ctx, record, "R2 上已经没有这套主备的租约")
	case err != nil:
		return unreadable(err, "现在读不到 R2，什么都没有改动，请稍后重新运行 ha leave")
	case l.Holder != config.Node:
		return s.leaveStandby(ctx, config, store, record)
	case l.Retired:
		if owner.owns(l) {
			// An earlier leave's write landed late.
			return s.leaveRestore(context.WithoutCancel(ctx), leaveState{Stage: leaveRestore, Record: record}, store)
		}
		return s.leaveCopy(ctx, record, "这套主备已经由另一份安装解除")
	}
	if s.Nearby != nil {
		if err := s.Nearby.Guard(ctx); err != nil {
			return err
		}
	}
	return s.leavePrimary(ctx, store, record)
}

// leavePrimary retires the pair. Only the installation that is demonstrably on
// duty may do that; anything else could be a copy.
func (s *Setup) leavePrimary(ctx context.Context, store *LeaseStore, record installation) error {
	records := ownerFor(s.Paths.at(serverDatabase), 0)
	var l Lease
	onDuty := func() bool {
		owner, _, err := records.load()
		if err != nil || !s.active(ctx, serverUnitName) {
			return false
		}
		l, _, err = store.Read(ctx)
		return err == nil && l.Holder == store.Node && !l.Retired && owner.owns(l) && time.Since(l.RenewedAt).Abs() < 2*time.Minute
	}
	ready := onDuty()
	// A single Server on the address means the pair was rolled back elsewhere:
	// starting anything here would make a second one.
	if !ready && !s.active(ctx, serverUnitName) && s.Alone(ctx, store.PublicOrigin) {
		return s.leaveCopy(ctx, record, ErrAlone.Error())
	}
	if !ready {
		// An interrupted or failed leave stops everything. The daemon only
		// starts the Server again if this installation still owns the lease.
		if !s.active(ctx, daemonUnitName) {
			_ = s.Units.Start(ctx, daemonUnitName)
		}
		s.Console.Printf("等待本机恢复当班")
		ready = s.waitFor(ctx, leaveLeaseLimit, "仍在等待", onDuty) == nil
	}
	if !ready {
		s.Console.Printf("面板现在没有在本机正常当班。如果只是暂时故障，请先取消，恢复后（ha status 正常）再运行 ha leave。")
		return s.leaveCopy(ctx, record, "不能确认租约是这台写的")
	}
	if l.Standby != "" {
		s.Console.Printf("备机 %s 会停止同步，之后请在备机上也运行 ha leave。", ShortName(l.Standby))
	}
	if !s.confirm("面板会停几十秒，然后这台恢复为单机。继续吗？[y/N] ") {
		return errDeclined
	}
	work := context.WithoutCancel(ctx)
	for _, unit := range []string{daemonUnitName, tunnelUnitName, serverUnitName} {
		if err := s.stopIfPresent(work, unit); err != nil {
			_ = s.Units.Start(work, daemonUnitName)
			return err
		}
	}
	if err := s.retire(ctx, store); err != nil {
		if startErr := s.Units.Start(work, daemonUnitName); startErr != nil {
			return errors.Join(err, errors.New("主备守护进程没有启动，请检查 journalctl -u 404-probe-ha"), startErr)
		}
		return err
	}
	return s.leaveRestore(work, leaveState{Stage: leaveRestore, Record: record}, store)
}

// retire marks the lease as ended, proving each time that this installation
// wrote it last. The token is recorded first, so a reply that gets lost can
// still be recognised.
func (s *Setup) retire(ctx context.Context, store *LeaseStore) error {
	ctx, cancel := context.WithTimeout(ctx, leaveLeaseLimit)
	defer cancel()
	uid, _, err := s.account()
	if err != nil {
		return err
	}
	records := ownerFor(s.Paths.at(serverDatabase), uid)
	for {
		owner, _, err := records.load()
		if err != nil {
			return err
		}
		l, etag, err := store.Read(ctx)
		if errors.Is(err, backup.ErrObjectDenied) {
			return ErrR2Denied
		}
		if err == nil {
			switch {
			case l.Holder != store.Node || !owner.owns(l):
				return errors.New("租约已经被另一台接手，没有解除。用 ha status 查看现在谁在当班")
			case l.Retired:
				return nil
			}
			token := owner.next(l, etag, l.Term)
			if err := records.save(owner); err != nil {
				return err
			}
			l.OwnerToken, l.Retired, l.AutoFailover, l.Standby, l.Released = token, true, false, "", nil
			l.Counter++
			if err = store.writeLease(ctx, etag, l); err == nil {
				return nil
			}
		}
		if !pause(ctx, leaseRetry) {
			return errors.New("连不上 R2，没能确认解除。面板会照常恢复，请稍后重新运行 ha leave")
		}
	}
}

// leaveRestore turns a retired primary back into a single machine. store is nil
// when an earlier run already got this far.
func (s *Setup) leaveRestore(ctx context.Context, state leaveState, store *LeaseStore) error {
	record := state.Record
	if err := s.saveState(leaveStateFile, state); err != nil {
		return err
	}
	if store == nil && !state.R2Lost && s.configured() {
		if config, err := s.loadConfig(); err == nil {
			store, _ = s.OpenStore(config)
		}
	}
	origin, _ := s.publicOrigin()
	// A machine that joined has no earlier state; it gets the installer default.
	restore := record.Restore || record.Standby
	if err := s.restoreSingle(ctx, true, true, restore); err != nil {
		return fmt.Errorf("恢复单机没有完成：%w。处理后重新运行 404-probe-install ha leave", err)
	}
	if origin != "" && s.waitFor(ctx, initRetireLimit, "等待面板从公网恢复", func() bool { return s.Alone(ctx, origin) }) != nil {
		s.Console.Printf("单机服务已经启动，但公网地址还访问不到，请检查 systemctl status 404-probe-server cloudflared")
	}
	if _, err := os.Stat(s.Paths.at(localAgentEnv)); err == nil {
		if err := s.Helper(ctx, "internal-local-agent-loopback"); err != nil {
			s.Console.Printf("本机 Agent 还连着公网地址，不影响使用")
		}
	}
	if store != nil {
		cleanup, cancel := context.WithTimeout(ctx, leaveLeaseLimit)
		defer cancel()
		if err := deleteCluster(cleanup, store); err != nil {
			s.Console.Printf("R2 上的副本数据没有删完；下次用同一前缀 ha init 时会再清理")
		}
	}
	_ = os.Remove(s.work(installedFile))
	if err := removeDurably(s.work(leaveStateFile)); err != nil {
		return err
	}
	if state.R2Lost {
		s.Console.Printf("已退出主备，这台恢复为单机。R2 上的租约没有改动：另一台不要再开主备，在那台运行 404-probe-install ha leave --r2-lost（R2 已经恢复时用 ha leave）。")
		return nil
	}
	s.Console.Printf("已退出主备，这台恢复为单机。如果有备机，请在备机上也运行 ha leave。")
	return nil
}

// deleteCluster removes everything but the retired lease, which stays so that
// no old copy can ever start the pair again.
func deleteCluster(ctx context.Context, store *LeaseStore) error {
	objects, err := store.objects.List(ctx, "")
	if err != nil {
		return err
	}
	for _, object := range objects {
		if object.Name == "lease" {
			continue
		}
		if err := store.objects.Delete(ctx, object.Name, ""); err != nil && !errors.Is(err, backup.ErrObjectMissing) {
			return err
		}
	}
	return nil
}

// leaveStandby gives up the standby slot before anything is deleted.
func (s *Setup) leaveStandby(ctx context.Context, config Config, store *LeaseStore, record installation) error {
	copied, err := s.copiedStandby(ctx, config, store)
	if err != nil {
		return err
	}
	if copied {
		return s.leaveCopy(ctx, record, "另一台一模一样的机器正在使用这个备机身份")
	}
	if !s.confirm("这台会退出主备：删除副本数据和 Server 程序，保留本地 Agent。继续吗？[y/N] ") {
		return errDeclined
	}
	work := context.WithoutCancel(ctx)
	restart := func(cause error) error {
		if err := s.Units.Start(work, daemonUnitName); err != nil {
			return errors.Join(cause, errors.New("主备守护进程没有启动，请检查 journalctl -u 404-probe-ha"))
		}
		return cause
	}
	if err := s.stopIfPresent(work, daemonUnitName); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, leaveLeaseLimit)
	defer cancel()
	outcome, err := store.Revoke(bounded)
	if err != nil {
		return restart(unreadable(err, "连不上 R2，什么都没有删。请稍后重新运行 ha leave"))
	}
	if outcome == MemberHolder {
		return restart(errors.New("这台机器已经成为当班机，没有退出。现在运行 ha leave 会解除整套主备"))
	}
	return s.leaveLocal(work, leaveState{Record: record})
}

// copiedStandby reports whether another boot reports under this node's id. A
// standby that was just restarted first waits for its own report.
func (s *Setup) copiedStandby(ctx context.Context, config Config, store *LeaseStore) (bool, error) {
	instance, err := bootInstance()
	if err != nil {
		return false, err
	}
	var node nodeState
	read := func() bool {
		node = nodeState{}
		_, err := getJSON(ctx, store.settings, "nodes/"+config.Node, &node)
		return errors.Is(err, backup.ErrObjectMissing) ||
			err == nil && (node.Instance == "" || node.Instance == instance || time.Since(node.Updated) > reportFresh)
	}
	if !read() {
		if !s.active(ctx, daemonUnitName) {
			_ = s.Units.Start(ctx, daemonUnitName)
		}
		s.Console.Printf("等待本机上报一次状态（约 1 分钟）")
		if s.waitFor(ctx, leaveReportLimit, "仍在等待", read) != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !read() {
			if node.Instance == "" {
				return false, errors.New("现在读不到 R2，什么都没有改动，请稍后重新运行 ha leave")
			}
			return true, nil
		}
	}
	var seen time.Time
	err = readLocalJSON(filepath.Join(s.work("replica"), foreignReport), &seen)
	return err == nil && time.Since(seen) < 10*time.Minute, nil
}

// leaveCopy cleans up this machine without writing the lease, and leaves the
// Server and the connector stopped: another installation may be serving.
func (s *Setup) leaveCopy(ctx context.Context, record installation, why string) error {
	if err := s.confirmLocal(why + "。只能清理本机，不改 R2；清理后本机的 Server 和 cloudflared 保持停止，数据库保留在 /var/lib/404-probe。"); err != nil {
		return err
	}
	return s.leaveLocal(context.WithoutCancel(ctx), leaveState{Record: record})
}

// confirmLocal asks before only this machine is cleaned up.
func (s *Setup) confirmLocal(effect string) error {
	s.Console.Printf("%s", effect)
	answer, err := s.Console.Ask("只清理本机，请输入 local 确认：")
	if err != nil {
		return err
	}
	if strings.TrimSpace(answer) != "local" {
		return errDeclined
	}
	return nil
}

// leaveLocal deletes what this machine has of the pair, without R2.
func (s *Setup) leaveLocal(ctx context.Context, state leaveState) error {
	state.Stage = leaveRemove
	if err := s.saveState(leaveStateFile, state); err != nil {
		return err
	}
	// The connector stays off: this machine has no Server to back it.
	record := state.Record
	record.Tunnel = false
	if state.R2Lost {
		s.R2Lost = true
	}
	if err := s.removeStandbyFiles(ctx, record); err != nil {
		return fmt.Errorf("清理没有完成：%w。处理后重新运行 404-probe-install ha leave", err)
	}
	if err := removeDurably(s.work(leaveStateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.Console.Printf("本机已退出主备。本地 Agent 保留。")
	if kept, err := os.ReadDir(s.work("fenced")); err == nil && len(kept) != 0 {
		s.Console.Printf("以前让出当班时留下的数据库仍在 %s/fenced，确认不需要后可以删除。", WorkDirectory)
	}
	if state.R2Lost {
		s.Console.Printf("当班机上如果还没处理，运行 404-probe-install ha leave --r2-lost；如果以后 R2 又恢复了，在当班机运行 404-probe-install ha forget-standby。")
	}
	return nil
}

func (s *Setup) confirm(prompt string) bool {
	answer, err := s.Console.Ask(prompt)
	return err == nil && strings.EqualFold(answer, "y")
}

// ForgetStandby removes a standby that cannot run ha leave itself. The Server
// on duty writes the lease; this only asks it to.
func (s *Setup) ForgetStandby(ctx context.Context) error {
	s.defaults()
	if !s.configured() {
		return errors.New("这台机器没有开启主备")
	}
	config, err := s.loadConfig()
	if err != nil {
		return err
	}
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	l, _, err := store.Read(ctx)
	switch {
	case err != nil:
		return unreadable(err, "现在读不到 R2，稍后再试")
	case l.Retired:
		return ErrRetired
	case l.Holder != config.Node:
		return errors.New("请在当班机上运行 404-probe-install ha forget-standby")
	case l.Standby == "":
		return ErrNoStandby
	}
	name := ShortName(l.Standby)
	s.Console.Printf("移除后，%s 不能再接管，自动切换会关闭。那台机器需要运行 ha leave 才能重新加入。", name)
	answer, err := s.Console.Ask(fmt.Sprintf("请输入备机节点名 %s 确认：", name))
	if err != nil {
		return err
	}
	if answer != name && answer != l.Standby {
		return errDeclined
	}
	if _, err := s.Ask(ctx, s.Paths.at(RuntimeDirectory), ControlRequest{Action: "forget", Node: l.Standby}); err != nil {
		return fmt.Errorf("没有移除：%w。确认面板正常后重试", err)
	}
	s.Console.Printf("已移除备机 %s。请在那台机器上运行 404-probe-install ha leave。", name)
	if s.Nearby != nil {
		s.Nearby.Forgot(ctx, l.Standby)
	}
	return nil
}
