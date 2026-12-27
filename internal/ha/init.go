package ha

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"404-probe/internal/backup"
)

type InitOptions struct {
	Name   string
	R2File string
}

const initStateFile = "init.json"

// initState records what the machine looked like before, so that the switch can
// be finished or undone. It holds no secret.
type initState struct {
	Node       string `json:"node"`
	Restore    bool   `json:"restore_enabled"`
	Server     bool   `json:"server_enabled"`
	Tunnel     bool   `json:"tunnel_enabled"`
	LeaseSent  bool   `json:"lease_sent,omitempty"`
	UndoNeeded bool   `json:"undo,omitempty"`
	// Switched: the pair is running; only finishing touches are left.
	Switched bool `json:"switched,omitempty"`
}

var (
	initReadyLimit  = 5 * time.Minute
	initBaseLimit   = 30 * time.Minute
	initRetireLimit = 2 * time.Minute
	clusterDir      = regexp.MustCompile(`^([0-9a-f]{8})/lease$`)
)

// Init turns a single installed Server into the first node of a pair.
func (s *Setup) Init(ctx context.Context, opts InitOptions) error {
	s.defaults()
	var state initState
	resuming, err := s.loadState(initStateFile, &state)
	if err != nil {
		return err
	}
	if resuming && state.UndoNeeded {
		if err := s.initUndo(context.WithoutCancel(ctx), &state); err != nil {
			return err
		}
		resuming = false
	}
	if !resuming {
		if s.configured() {
			return errors.New("这台机器已经开启主备，运行 404-probe-install ha status 查看")
		}
		if state, err = s.initPrepare(ctx, opts); err != nil {
			return err
		}
	} else {
		s.Console.Printf("接着完成上次没做完的初始化")
	}
	// A pair that already runs is never undone by a rerun.
	if !state.Switched {
		if err := s.initSwitch(ctx, &state); err != nil {
			s.Console.Printf("初始化没有完成：%v", err)
			s.Console.Printf("正在恢复原来的单机状态")
			if undoErr := s.initUndo(context.WithoutCancel(ctx), &state); undoErr != nil {
				return fmt.Errorf("恢复没有完成：%w。请稍后重新运行 404-probe-install ha init", undoErr)
			}
			return errors.New("已恢复为原来的单机。解决上面的问题后重新运行 404-probe-install ha init")
		}
	}
	if _, err := os.Stat(s.Paths.at(localAgentEnv)); err == nil {
		if err := s.Helper(ctx, "internal-ha-local-agent"); err != nil {
			s.Console.Printf("本机 Agent 还没有改为连公网地址，稍后运行 404-probe-install setup-local-agent")
		}
	}
	if err := removeDurably(s.work(initStateFile)); err != nil {
		return err
	}
	return s.initFinish(ctx)
}

// initPrepare checks, asks and writes the configuration. Nothing that is
// running is touched.
func (s *Setup) initPrepare(ctx context.Context, opts InitOptions) (initState, error) {
	var none initState
	if err := s.checkDebian(); err != nil {
		return none, err
	}
	if exists, err := s.Units.Exists(ctx, serverUnitName); err != nil || !exists {
		return none, errors.Join(errors.New("这台机器没有安装 Server，先完成单机安装再开启主备"), err)
	}
	if !s.active(ctx, serverUnitName) {
		return none, errors.New("Server 没有在运行，先让单机面板正常工作（systemctl status 404-probe-server）")
	}
	definition, err := s.Units.Definition(ctx, serverUnitName)
	if err != nil {
		return none, err
	}
	args := execStart(definition)
	if flagValue(args, "--listen") == "" || flagValue(args, "--db") != serverDatabase {
		return none, errors.New("Server 的服务配置不是安装器生成的样子，无法自动开启主备")
	}
	origin, err := s.publicOrigin()
	if err != nil {
		return none, err
	}
	if !strings.HasPrefix(origin, "https://") || validateOrigin(origin) != nil {
		return none, errors.New("主备需要 https 的公网地址，现在是 " + origin)
	}
	if _, err := os.Lstat(s.Paths.at(upgradePending)); !errors.Is(err, os.ErrNotExist) {
		return none, errors.New("有一次没完成的升级，先运行一次安装器把它处理完")
	}
	info, err := os.Stat(s.Paths.at(serverDatabase))
	if err != nil {
		return none, errors.New("读不到 Server 数据库")
	}
	if err := s.FreeSpace(filepath.Dir(s.Paths.at(serverDatabase)), 2*info.Size()); err != nil {
		return none, fmt.Errorf("磁盘空间不够，需要至少数据库的 2 倍再加 3 GiB（数据库现在 %d MiB）", info.Size()>>20)
	}
	if !s.active(ctx, tunnelUnitName) {
		return none, errors.New("本机没有正在运行的 cloudflared.service。Tunnel 连接器需要和 Server 装在同一台机器上（不支持 Docker 里的连接器）")
	}
	if _, _, err := s.tunnelIdentity(ctx); err != nil {
		return none, err
	}
	if _, err := os.Stat(s.Paths.at(localAgentEnv)); errors.Is(err, os.ErrNotExist) {
		answer, err := s.Console.Ask("本机还没有本地 Agent（用来监控这台机器）。现在安装吗？[Y/n] ")
		if err != nil {
			return none, err
		}
		if answer == "" || strings.EqualFold(answer, "y") {
			if err := s.Helper(ctx, "setup-local-agent"); err != nil {
				return none, errors.New("本地 Agent 安装失败，先解决后再运行 ha init")
			}
		}
	}

	name := opts.Name
	if name == "" {
		host, _ := os.Hostname()
		host, _, _ = strings.Cut(host, ".")
		name, err = s.Console.Ask(fmt.Sprintf("给这台机器起个名字（直接回车用 %s）：", host))
		if err != nil {
			return none, err
		}
		if name == "" {
			name = host
		}
	}
	node, err := NewNodeID(name)
	if err != nil {
		return none, err
	}
	r2, err := s.askR2(opts.R2File)
	if err != nil {
		return none, err
	}
	daily, err := backup.StoredR2(ctx, s.Paths.at(serverDatabase))
	userPrefix := r2.Prefix
	if err == nil && overlaps(daily.Destination, r2.Destination) {
		return none, errors.New("这个桶和前缀与每日备份重叠，请换一个前缀")
	}
	var random [4]byte
	_, _ = rand.Read(random[:])
	r2.Prefix = userPrefix + "/" + hex.EncodeToString(random[:])

	identity := s.work("new-identity.txt")
	if err := os.MkdirAll(filepath.Dir(identity), 0700); err != nil {
		return none, err
	}
	_ = os.Remove(identity)
	public, err := Keygen(identity)
	if err != nil {
		return none, err
	}
	defer os.Remove(identity)
	key, err := os.ReadFile(identity)
	if err != nil {
		return none, err
	}
	config := Config{Node: node, R2: r2, Recipients: []string{public}, PublicOrigin: origin}
	s.Console.Printf("正在检查 R2 能不能读写和做条件写入")
	probe := config
	probe.IdentityFile = identity
	store, err := s.OpenStore(probe)
	if err != nil {
		return none, err
	}
	if err := store.checkConditionalWrites(ctx); err != nil {
		return none, fmt.Errorf("R2 检查没有通过：%w", err)
	}
	if err := s.cleanRetired(ctx, config, identity, userPrefix); err != nil {
		s.Console.Printf("清理上次解除后留下的对象没有完成，不影响这次开启：%v", err)
	}

	answer, err := s.Console.Ask("接下来面板和 Agent 上报会停几十秒，切换到主备模式。继续吗？[y/N] ")
	if err != nil {
		return none, err
	}
	if !strings.EqualFold(answer, "y") {
		return none, errDeclined
	}

	state := initState{Node: node}
	if state.Server, err = s.Units.Enabled(ctx, serverUnitName); err != nil {
		return none, err
	}
	if state.Tunnel, err = s.Units.Enabled(ctx, tunnelUnitName); err != nil {
		return none, err
	}
	if exists, err := s.Units.Exists(ctx, restoreUnitName); err != nil {
		return none, err
	} else if exists {
		if state.Restore, err = s.Units.Enabled(ctx, restoreUnitName); err != nil {
			return none, err
		}
	}
	// Record first: an interrupted write of the files below is then undone.
	state.UndoNeeded = true
	if err := s.saveState(initStateFile, state); err != nil {
		return none, err
	}
	if err := s.writeConfig(config, strings.TrimSpace(string(key))); err != nil {
		return none, err
	}
	state.UndoNeeded = false
	return state, s.saveState(initStateFile, state)
}

func (s *Setup) checkDebian() error {
	raw, err := readLimitedFile(s.Paths.at("/etc/os-release"), configLimit)
	if err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if value, ok := strings.CutPrefix(line, "ID="); ok && strings.Trim(value, "\"'") == "debian" {
				if _, err := os.Stat(s.Paths.at("/run/systemd/system")); err == nil {
					return nil
				}
			}
		}
	}
	return errors.New("主备模式只支持使用 systemd 的 Debian")
}

// initSwitch is safe to repeat from the start after any interruption.
func (s *Setup) initSwitch(ctx context.Context, state *initState) error {
	config, err := s.loadConfig()
	if err != nil {
		return err
	}
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	definition, err := s.Units.Definition(ctx, serverUnitName)
	if err != nil {
		return err
	}
	database := s.Paths.at(serverDatabase)
	daemonRunning := s.active(ctx, daemonUnitName)
	if !daemonRunning {
		if err := s.Units.Stop(ctx, tunnelUnitName); err != nil {
			return err
		}
		if err := s.Units.Stop(ctx, serverUnitName); err != nil {
			return err
		}
	}
	if readTerm(database) == 0 {
		if err := WriteDatabaseTerm(database, 1); err != nil {
			return err
		}
	}
	l, _, err := store.Read(ctx)
	if errors.Is(err, backup.ErrObjectMissing) {
		state.LeaseSent = true
		if err := s.saveState(initStateFile, state); err != nil {
			return err
		}
		createErr := store.Create(ctx, s.Version, s.Schema, false, time.Now())
		// The reply may be lost; what counts is what is there now.
		if l, _, err = store.Read(ctx); err != nil {
			return errors.Join(errors.New("无法在 R2 上建立租约"), createErr, err)
		}
	} else if err != nil {
		return fmt.Errorf("读不到 R2 租约：%w", offline(err))
	}
	if l.Home != state.Node || l.Retired {
		return errors.New("R2 这个位置上已经有别的主备数据")
	}
	if err := s.writeUnits(ctx, execStart(definition)); err != nil {
		return err
	}
	for _, unit := range []string{serverUnitName, tunnelUnitName} {
		if err := s.Units.SetEnabled(ctx, unit, false); err != nil {
			return err
		}
	}
	if exists, err := s.Units.Exists(ctx, restoreUnitName); err != nil {
		return err
	} else if exists {
		if err := s.Units.SetEnabled(ctx, restoreUnitName, false); err != nil {
			return err
		}
		if err := s.Units.Stop(ctx, restoreUnitName); err != nil {
			return err
		}
	}
	if err := s.Units.SetEnabled(ctx, daemonUnitName, true); err != nil {
		return err
	}
	if !daemonRunning {
		if err := s.Units.Start(ctx, daemonUnitName); err != nil {
			return fmt.Errorf("主备守护进程启动失败（journalctl -u 404-probe-ha）：%w", err)
		}
	}
	s.Console.Printf("等待面板以主备模式上线")
	if err := s.waitFor(ctx, initReadyLimit, "仍在等待面板上线", func() bool { return s.Probe(ctx, config.PublicOrigin) }); err != nil {
		return errors.New("面板没有在限定时间内从公网地址上线")
	}
	// ha leave restores the services to how they were enabled before.
	if err := s.saveState(installedFile, installation{Server: state.Server, Tunnel: state.Tunnel, Restore: state.Restore}); err != nil {
		return err
	}
	state.Switched = true
	return s.saveState(initStateFile, *state)
}

// initUndo restores the single machine. The lease is retired first, so that
// nothing can ever use this cluster again.
func (s *Setup) initUndo(ctx context.Context, state *initState) error {
	state.UndoNeeded = true
	if err := s.saveState(initStateFile, state); err != nil {
		return err
	}
	if err := s.stopIfPresent(ctx, daemonUnitName); err != nil {
		return err
	}
	// Once the HA drop-ins are gone the two services run as before, so they are
	// only stopped while the drop-ins exist.
	_, dropInErr := os.Stat(s.Paths.at(systemdDir + "/" + serverUnitName + ".d/10-ha.conf"))
	if state.LeaseSent {
		for _, unit := range []string{tunnelUnitName, serverUnitName} {
			if err := s.stopIfPresent(ctx, unit); err != nil {
				return err
			}
		}
		config, err := s.loadConfig()
		if err != nil {
			return err
		}
		store, err := s.OpenStore(config)
		if err != nil {
			return err
		}
		retire, cancel := context.WithTimeout(ctx, initRetireLimit)
		defer cancel()
		outcome, err := store.Retire(retire, func(Lease) bool { return true })
		if err != nil || outcome == MemberTaken {
			return errors.Join(errors.New("连不上 R2，无法作废刚建立的租约"), err)
		}
		state.LeaseSent = false
		if err := s.saveState(initStateFile, state); err != nil {
			return err
		}
	} else if dropInErr == nil {
		for _, unit := range []string{tunnelUnitName, serverUnitName} {
			if err := s.stopIfPresent(ctx, unit); err != nil {
				return err
			}
		}
	}
	if err := s.restoreSingle(ctx, state.Server, state.Tunnel, state.Restore); err != nil {
		return err
	}
	if err := os.Remove(s.work(initStateFile)); err != nil {
		return err
	}
	*state = initState{}
	return syncDir(s.Paths.at(WorkDirectory))
}

// restoreSingle removes everything HA added and starts the plain services. It
// is also the second half of a primary's ha leave.
func (s *Setup) restoreSingle(ctx context.Context, server, tunnel, restore bool) error {
	if exists, err := s.Units.Exists(ctx, daemonUnitName); err != nil {
		return err
	} else if exists {
		if err := s.Units.SetEnabled(ctx, daemonUnitName, false); err != nil {
			return err
		}
	}
	if err := s.nearbyRemove(ctx, true); err != nil {
		return err
	}
	if err := s.removeUnits(ctx); err != nil {
		return err
	}
	database := s.Paths.at(serverDatabase)
	for _, path := range []string{termMarker(database), ownerFor(database, 0).path} {
		if err := removeDurably(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.RemoveAll(s.Paths.at(haConfigDir)); err != nil {
		return err
	}
	for _, name := range []string{"member", "promotion.json", "install.json", membershipFile} {
		_ = os.Remove(s.work(name))
	}
	if err := s.removeSyncState(); err != nil {
		return err
	}
	if err := os.RemoveAll(s.work("replica")); err != nil {
		return err
	}
	if err := s.Units.SetEnabled(ctx, serverUnitName, server); err != nil {
		return err
	}
	if err := s.Units.SetEnabled(ctx, tunnelUnitName, tunnel); err != nil {
		return err
	}
	if exists, err := s.Units.Exists(ctx, restoreUnitName); err != nil {
		return err
	} else if exists && restore {
		if err := s.Units.SetEnabled(ctx, restoreUnitName, true); err != nil {
			return err
		}
		if err := s.Units.Start(ctx, restoreUnitName); err != nil {
			return err
		}
	}
	if err := s.Units.Start(ctx, serverUnitName); err != nil {
		return fmt.Errorf("Server 没有启动（journalctl -u 404-probe-server）：%w", err)
	}
	if err := s.Units.Start(ctx, tunnelUnitName); err != nil {
		return fmt.Errorf("cloudflared 没有启动（journalctl -u cloudflared）：%w", err)
	}
	return nil
}

// removeSyncState deletes what replication kept next to the database: up to
// 1 GiB of unsent changes, and the handoffs already seen.
func (s *Setup) removeSyncState() error {
	dir := filepath.Dir(s.Paths.at(serverDatabase))
	for _, name := range []string{"ha-pending", "ha-handoff-seen.json"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Setup) initFinish(ctx context.Context) error {
	s.nearbyInstall(ctx)
	s.Console.Printf("面板已经以主备模式运行。正在上传第一份完整数据")
	runtime := s.Paths.at(RuntimeDirectory)
	// A large database is given as long as its first copy and upload may take.
	limit := initBaseLimit
	if info, err := os.Stat(s.Paths.at(serverDatabase)); err == nil {
		limit += time.Duration(info.Size()/1_000_000) * time.Second
	}
	err := s.waitFor(ctx, limit, "仍在上传", func() bool {
		// A generation exists once its base and head are in R2. Pending bytes
		// are not waited for: a panel that Agents report to always has some.
		var state PrimaryState
		return readLocalJSON(filepath.Join(runtime, "primary.json"), &state) == nil && state.Sync.Generation != ""
	})
	if err != nil {
		s.Console.Printf("第一份数据还没有传完，主机会继续在后台上传。传完后运行 404-probe-install ha join-code 取加入码")
		return nil
	}
	return s.JoinCode(ctx)
}

// JoinCode shows the code that a standby needs. Only the primary has it.
func (s *Setup) JoinCode(ctx context.Context) error {
	s.defaults()
	if !s.configured() {
		return errors.New("这台机器没有开启主备，先运行 404-probe-install ha init")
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
	if err != nil {
		return unreadable(err, "现在连不上 R2，稍后再试")
	}
	if l.Retired {
		return ErrRetired
	}
	if l.Holder != config.Node {
		return errors.New("请在当班机上运行 404-probe-install ha join-code")
	}
	identity, err := s.readIdentity()
	if err != nil {
		return err
	}
	definition, err := s.Units.Definition(ctx, serverUnitName)
	if err != nil {
		return err
	}
	id, token, err := s.tunnelIdentity(ctx)
	if err != nil {
		return err
	}
	code, err := joinCode{Release: s.Version, Endpoint: config.R2.Endpoint, Bucket: config.R2.Bucket, Prefix: config.R2.Prefix,
		AccessKey: config.R2.AccessKey, SecretKey: config.R2.SecretKey, Identity: identity, Origin: config.PublicOrigin,
		Listen: flagValue(execStart(definition), "--listen"), Primary: config.Node, TunnelID: id, TunnelToken: token}.encode()
	if err != nil {
		return err
	}
	s.Console.Printf("在备机上运行 ha join 并粘贴下面这一行。加入码相当于密码，不要发给别人，用完清屏。")
	return s.Console.ShowSecret(code)
}

// cleanRetired deletes what earlier, ended clusters left under the same prefix.
// Their lease objects stay forever.
func (s *Setup) cleanRetired(ctx context.Context, config Config, identity, userPrefix string) error {
	config.R2.Prefix, config.IdentityFile = userPrefix, identity
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	objects, err := store.objects.List(ctx, "")
	if err != nil {
		return err
	}
	retired := map[string]bool{}
	for _, object := range objects {
		if match := clusterDir.FindStringSubmatch(object.Name); match != nil {
			var l Lease
			if _, err := store.read(ctx, object.Name, &l); err == nil && l.Retired {
				retired[match[1]+"/"] = true
			}
		}
	}
	for _, object := range objects {
		cluster, rest, found := strings.Cut(object.Name, "/")
		if found && rest != "lease" && retired[cluster+"/"] {
			if err := store.objects.Delete(ctx, object.Name, ""); err != nil && !errors.Is(err, backup.ErrObjectMissing) {
				return err
			}
		}
	}
	return nil
}

// checkConditionalWrites proves that the bucket enforces the conditions that
// keep two nodes from both taking the lease.
func (s *LeaseStore) checkConditionalWrites(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 6*leaseTimeout)
	defer cancel()
	key := "check-" + strings.ToLower(rand.Text()[:8])
	if err := s.write(ctx, key, "", "one"); err != nil {
		if errors.Is(err, backup.ErrObjectDenied) {
			return ErrR2Denied
		}
		return errors.New("写不进去，请检查账户 ID、桶名和密钥的读写权限")
	}
	var value string
	etag, err := s.read(ctx, key, &value)
	if err != nil || value != "one" {
		return errors.New("写进去后读不出来")
	}
	defer func() { _ = s.objects.Delete(context.WithoutCancel(ctx), key, "") }()
	if err := s.write(ctx, key, "", "two"); !errors.Is(err, backup.ErrObjectPrecondition) {
		return errors.New("这个存储不执行 If-None-Match 条件写入，不能用于主备")
	}
	if err := s.write(ctx, key, `"0123456789abcdef0123456789abcdef"`, "three"); !errors.Is(err, backup.ErrObjectPrecondition) {
		return errors.New("这个存储不执行 If-Match 条件写入，不能用于主备")
	}
	if err := s.write(ctx, key, etag, "four"); err != nil {
		return errors.New("按版本改写失败")
	}
	if err := s.objects.Delete(ctx, key, ""); err != nil {
		return errors.New("密钥没有删除权限")
	}
	return nil
}
