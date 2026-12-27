package ha

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/backup"
)

type JoinOptions struct{ Name string }

const (
	joinStateFile     = "join.json"
	installedFile     = "installed.json"
	tunnelTokenFile   = "/etc/cloudflared/404-probe-ha.token"
	tunnelUnitFile    = systemdDir + "/" + tunnelUnitName
	serverUnitFile    = systemdDir + "/" + serverUnitName
	cloudflaredAdvice = `这台机器还没有 cloudflared。请按 Cloudflare 官方的 Debian 安装方法安装（只装程序，不要运行 cloudflared service install）：
  sudo mkdir -p --mode=0755 /usr/share/keyrings
  curl -fsSL https://pkg.cloudflare.com/cloudflare-main.gpg | sudo tee /usr/share/keyrings/cloudflare-main.gpg >/dev/null
  echo "deb [signed-by=/usr/share/keyrings/cloudflare-main.gpg] https://pkg.cloudflare.com/cloudflared any main" | sudo tee /etc/apt/sources.list.d/cloudflared.list
  sudo apt-get update && sudo apt-get install cloudflared
装好后重新运行这条 ha join 命令。`
)

var (
	joinSyncLimit  = 3 * time.Hour
	clockSkewLimit = time.Minute
)

// installation records what ha init or ha join changed, for ha leave.
type installation struct {
	// Set on the primary: how the plain services were enabled.
	Server  bool `json:"server_enabled,omitempty"`
	Tunnel  bool `json:"tunnel_enabled,omitempty"`
	Restore bool `json:"restore_enabled,omitempty"`
	// Set on a standby: what join created.
	Done          bool `json:"done,omitempty"`
	CreatedTunnel bool `json:"created_tunnel,omitempty"`
	// Set on a standby whose own cloudflared service join took over.
	Standby bool `json:"standby,omitempty"`
}

// Join turns a machine without a Server into the standby.
func (s *Setup) Join(ctx context.Context, opts JoinOptions) error {
	s.defaults()
	var interrupted installation
	if found, err := s.loadState(joinStateFile, &interrupted); err != nil {
		return err
	} else if found && interrupted.Done {
		return s.joinFinish(ctx)
	} else if found {
		s.Console.Printf("清理上次没做完的加入")
		if err := s.joinUndo(context.WithoutCancel(ctx), &interrupted); err != nil {
			return fmt.Errorf("清理没有完成：%w。请稍后重新运行 ha join", err)
		}
	}
	if s.configured() {
		return errors.New("这台机器已经开启主备，运行 404-probe-install ha status 查看")
	}
	if err := s.checkDebian(); err != nil {
		return err
	}
	for _, path := range []string{serverDatabase, serverEnvFile, serverUnitFile} {
		if _, err := os.Lstat(s.Paths.at(path)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("这台机器上已经有单机 Server（或它的数据），备机需要装在没有 Server 的机器上")
		}
	}
	line, err := s.Console.Secret("粘贴主机给出的加入码后回车（输入不显示）：")
	if err != nil {
		return err
	}
	code, err := decodeJoinCode(line)
	if err != nil {
		return err
	}
	if code.Release != s.Version {
		return fmt.Errorf("两台机器版本要完全一致：主机是 %s，这里是 %s", code.Release, s.Version)
	}
	name := opts.Name
	if name == "" {
		host, _ := os.Hostname()
		host, _, _ = strings.Cut(host, ".")
		if name, err = s.Console.Ask(fmt.Sprintf("给这台备机起个名字（直接回车用 %s）：", host)); err != nil {
			return err
		}
		if name == "" {
			name = host
		}
	}
	node, err := NewNodeID(name)
	if err != nil {
		return err
	}
	config := Config{Node: node, PublicOrigin: code.Origin, R2: backup.R2Config{
		Destination: backup.Destination{Endpoint: code.Endpoint, Bucket: code.Bucket, Prefix: code.Prefix},
		Credentials: backup.Credentials{AccessKey: code.AccessKey, SecretKey: code.SecretKey}}}
	if config.Recipients, err = recipientsOf(code.Identity); err != nil {
		return errJoinCodeDamaged
	}
	if err := s.joinCheck(ctx, config, code, name); err != nil {
		return err
	}
	cloudflared, err := s.Command(ctx, "sh", "-c", "command -v cloudflared")
	if err != nil || strings.TrimSpace(cloudflared) == "" {
		return errors.New(cloudflaredAdvice)
	}

	state := installation{Standby: true}
	if err := s.saveState(joinStateFile, state); err != nil {
		return err
	}
	if err := s.joinInstall(ctx, config, code, strings.TrimSpace(cloudflared), &state); err != nil {
		s.Console.Printf("加入没有完成：%v", err)
		s.Console.Printf("正在撤销这次安装")
		if undoErr := s.joinUndo(context.WithoutCancel(ctx), &state); undoErr != nil {
			return fmt.Errorf("撤销没有完成：%w。请稍后重新运行 ha join", undoErr)
		}
		return errors.New("已撤销。主机和租约没有改动，解决上面的问题后重新运行 ha join")
	}
	state.Done = true
	if err := s.saveState(joinStateFile, state); err != nil {
		return err
	}
	return s.joinFinish(ctx)
}

// joinFinish runs once the standby is registered; a rerun only repeats this.
func (s *Setup) joinFinish(ctx context.Context) error {
	if status, err := s.Ask(ctx, s.Paths.at(RuntimeDirectory), ControlRequest{Action: "status"}); err == nil {
		s.Console.Printf("%s", status.Text)
	}
	if err := s.Helper(ctx, "internal-ha-local-agent"); err != nil {
		s.Console.Printf("本机 Agent 没有接好，不影响主备。稍后运行 404-probe-install setup-local-agent")
	}
	s.nearbyInstall(ctx)
	if err := removeDurably(s.work(joinStateFile)); err != nil {
		return err
	}
	if s.Nearby != nil {
		s.Nearby.Joined(ctx)
	}
	s.Console.Printf("这台机器现在是备机。用 404-probe-install ha status 查看同步情况；自动切换在面板或主机上用 ha auto on 打开")
	return nil
}

// joinCheck looks at the cluster before anything is installed.
func (s *Setup) joinCheck(ctx context.Context, config Config, code joinCode, name string) error {
	identity := s.work("new-identity.txt")
	if err := os.MkdirAll(filepath.Dir(identity), 0700); err != nil {
		return err
	}
	if err := replaceFile(identity, []byte(code.Identity+"\n")); err != nil {
		return err
	}
	defer os.Remove(identity)
	config.IdentityFile = identity
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	l, _, err := store.Read(ctx)
	switch {
	case errors.Is(err, backup.ErrObjectMissing):
		return errors.New("R2 上没有这套主备，加入码可能过期了")
	case err != nil:
		return unreadable(err, "现在读不到 R2，请检查网络后重试")
	case l.Retired:
		return errors.New("这套主备已经解除，加入码作废了")
	case l.Standby != "":
		return fmt.Errorf("已经有一台备机（%s）。要换备机：在那台运行 ha leave，或在当班机运行 ha forget-standby", ShortName(l.Standby))
	case name == ShortName(l.Holder):
		return errors.New("备机的名字不能和当班机相同")
	}
	meta, err := store.objects.Head(ctx, "lease")
	if err != nil {
		return unreadable(err, "现在读不到 R2，请稍后重试")
	}
	if remote, err := http.ParseTime(meta.Get("Date")); err == nil {
		if skew := time.Since(remote); skew > clockSkewLimit || skew < -clockSkewLimit {
			return fmt.Errorf("这台机器的时钟和 R2 相差 %d 秒，请先校时", int(skew.Seconds()))
		}
	}
	head, _, err := readHead(ctx, store.settings)
	if err != nil {
		return errors.New("主机还没有上传完第一份数据，稍后再试")
	}
	base, err := store.objects.Head(ctx, baseKey(head.Generation))
	if err != nil {
		return errors.New("现在读不到主机上传的数据，请稍后重试")
	}
	size, _ := strconv.ParseInt(base.Get("Content-Length"), 10, 64)
	if err := s.FreeSpace(filepath.Dir(s.work("x")), 3*size); err != nil {
		return fmt.Errorf("磁盘空间不够，需要至少 %d MiB 再加 3 GiB", 3*size>>20)
	}
	return nil
}

func (s *Setup) joinInstall(ctx context.Context, config Config, code joinCode, cloudflared string, state *installation) error {
	// The drop-in goes in first, so that the connector can never start on its own.
	dropIn := systemdDir + "/" + tunnelUnitName + ".d/10-ha.conf"
	exists, err := s.Units.Exists(ctx, tunnelUnitName)
	if err != nil {
		return err
	}
	if exists {
		id, _, err := s.tunnelIdentity(ctx)
		if err != nil {
			return err
		}
		if code.TunnelID == "" || id != code.TunnelID {
			return errors.New("这台机器已有的 cloudflared 服务连的不是同一个 Tunnel。请先卸载它（cloudflared service uninstall），再运行 ha join")
		}
		if state.Tunnel, err = s.Units.Enabled(ctx, tunnelUnitName); err != nil {
			return err
		}
	} else {
		if code.TunnelToken == "" {
			return errors.New("主机的 Tunnel 不是用 token 配置的。请先在这台机器按同一个 Tunnel 建好 cloudflared 服务并停掉它，再运行 ha join")
		}
		help, err := s.Command(ctx, cloudflared, "tunnel", "run", "--help")
		if err != nil || !strings.Contains(help, "--token-file") {
			return errors.New("这个 cloudflared 版本太旧，不支持 --token-file，请升级 cloudflared")
		}
		state.CreatedTunnel = true
	}
	if err := s.saveState(joinStateFile, state); err != nil {
		return err
	}
	if err := s.writeFile(dropIn, []byte(tunnelDropIn()), 0644); err != nil {
		return err
	}
	if err := s.Units.Reload(ctx); err != nil {
		return err
	}
	if state.CreatedTunnel {
		if err := s.writeFile(tunnelTokenFile, []byte(code.TunnelToken+"\n"), 0600); err != nil {
			return err
		}
		unit := "[Unit]\nDescription=cloudflared for 404-probe HA\nAfter=network-online.target\nWants=network-online.target\n\n" +
			"[Service]\nType=simple\nExecStart=" + cloudflared + " --no-autoupdate tunnel run --token-file " + tunnelTokenFile +
			"\nRestart=on-failure\nRestartSec=5s\n"
		if err := s.writeFile(tunnelUnitFile, []byte(unit), 0644); err != nil {
			return err
		}
		if err := s.Units.Reload(ctx); err != nil {
			return err
		}
	} else if err := s.Units.SetEnabled(ctx, tunnelUnitName, false); err != nil {
		return err
	}
	if err := s.Units.Stop(ctx, tunnelUnitName); err != nil {
		return err
	}

	// The Server is installed but only the daemon ever starts it.
	if err := s.Helper(ctx, "internal-standby-server", code.Listen, code.Origin); err != nil {
		return errors.New("Server 安装步骤失败")
	}
	definition, err := s.Units.Definition(ctx, serverUnitName)
	if err != nil {
		return err
	}
	if err := s.writeConfig(config, code.Identity); err != nil {
		return err
	}
	if err := s.writeUnits(ctx, execStart(definition)); err != nil {
		return err
	}
	if err := s.Units.SetEnabled(ctx, serverUnitName, false); err != nil {
		return err
	}
	if err := s.Units.SetEnabled(ctx, daemonUnitName, true); err != nil {
		return err
	}
	if err := s.Units.Start(ctx, daemonUnitName); err != nil {
		return fmt.Errorf("主备守护进程启动失败（journalctl -u 404-probe-ha）：%w", err)
	}

	// The config on disk names the identity file, which reading R2 needs.
	saved, err := s.loadConfig()
	if err != nil {
		return err
	}
	store, err := s.OpenStore(saved)
	if err != nil {
		return err
	}
	s.Console.Printf("正在从 R2 下载数据")
	progressPath := s.work("replica/progress.json")
	err = s.waitFor(ctx, joinSyncLimit, "仍在下载和追赶", func() bool {
		var local progress
		if readLocalJSON(progressPath, &local) != nil || local.Head.Generation == "" || local.Rebuild || local.Applying != 0 {
			return false
		}
		if time.Since(local.At) < 2*time.Minute {
			return true
		}
		// A panel with nothing to write publishes no segments, so the copy's
		// time stops moving. The primary's report says where it has got to.
		var primary nodeState
		_, err := getJSON(ctx, store.settings, "nodes/"+code.Primary, &primary)
		return err == nil && primary.Generation == local.Head.Generation && primary.Sequence == local.Sequence &&
			time.Since(primary.Updated) < 2*time.Minute
	})
	if err != nil {
		return errors.New("副本没有在限定时间内追上主机（404-probe-install ha status 和 journalctl -u 404-probe-ha 查看原因）")
	}
	runtime := s.Paths.at(RuntimeDirectory)
	var registerErr error
	err = s.waitFor(ctx, 10*time.Minute, "正在登记为备机", func() bool {
		_, registerErr = s.Ask(ctx, runtime, ControlRequest{Action: "register"})
		return registerErr == nil
	})
	if err != nil {
		return errors.Join(errors.New("没有登记成备机"), registerErr)
	}
	record := installation{Standby: true, CreatedTunnel: state.CreatedTunnel, Tunnel: state.Tunnel}
	return s.saveState(installedFile, record)
}

func tunnelDropIn() string {
	return strings.ReplaceAll(tunnelDropInTemplate(), "@SERVER_UNIT@", serverUnitName)
}

// joinUndo removes what an unfinished join created.
func (s *Setup) joinUndo(ctx context.Context, state *installation) error {
	if err := s.stopIfPresent(ctx, daemonUnitName); err != nil {
		return err
	}
	// A registration may have been sent; make sure it cannot stay or arrive.
	if s.configured() {
		config, err := s.loadConfig()
		if err != nil {
			return err
		}
		store, err := s.OpenStore(config)
		if err != nil {
			return err
		}
		revoke, cancel := context.WithTimeout(ctx, initRetireLimit)
		defer cancel()
		outcome, err := store.Revoke(revoke)
		if err != nil {
			return unreadable(err, "连不上 R2，无法确认没有登记成备机")
		}
		if outcome == MemberHolder {
			return errors.New("这台机器已经成为当班机，不能撤销。请用 404-probe-install ha status 查看")
		}
	}
	return s.removeStandbyFiles(ctx, *state)
}

// removeStandbyFiles deletes a standby installation and keeps the local Agent.
// It can be repeated after any interruption.
func (s *Setup) removeStandbyFiles(ctx context.Context, record installation) error {
	// First, while the program that knows how is still here.
	if err := s.nearbyRemove(ctx, s.R2Lost); err != nil {
		return err
	}
	for _, unit := range []string{daemonUnitName, serverUnitName} {
		exists, err := s.Units.Exists(ctx, unit)
		if err != nil {
			return err
		}
		if exists {
			if err := s.Units.SetEnabled(ctx, unit, false); err != nil {
				return err
			}
			if err := s.Units.Stop(ctx, unit); err != nil {
				return err
			}
		}
	}
	if exists, err := s.Units.Exists(ctx, tunnelUnitName); err != nil {
		return err
	} else if exists {
		if err := s.Units.SetEnabled(ctx, tunnelUnitName, false); err != nil {
			return err
		}
		if err := s.Units.Stop(ctx, tunnelUnitName); err != nil {
			return err
		}
	}
	if record.CreatedTunnel {
		for _, path := range []string{tunnelUnitFile, tunnelTokenFile} {
			if err := s.removeFile(path); err != nil {
				return err
			}
		}
	}
	if err := s.removeUnits(ctx); err != nil {
		return err
	}
	if err := s.removeSyncState(); err != nil {
		return err
	}
	if !record.CreatedTunnel && record.Tunnel {
		if err := s.Units.SetEnabled(ctx, tunnelUnitName, true); err != nil {
			return err
		}
	}
	if _, err := os.Stat(s.Paths.at(serverDatabase)); errors.Is(err, os.ErrNotExist) {
		if err := s.Helper(ctx, "internal-remove-standby-server"); err != nil {
			return errors.New("删除 Server 程序失败")
		}
	}
	// A unit that had failed stays listed as failed after its file is gone.
	for _, unit := range []string{serverUnitName, tunnelUnitName} {
		_, _ = s.Command(ctx, "systemctl", "reset-failed", unit)
	}
	if err := os.RemoveAll(s.Paths.at(haConfigDir)); err != nil {
		return err
	}
	for _, name := range []string{"replica", "member", "promotion.json", "install.json", membershipFile, installedFile, joinStateFile} {
		if err := os.RemoveAll(s.work(name)); err != nil {
			return err
		}
	}
	for _, path := range []string{termMarker(s.Paths.at(serverDatabase)), ownerFor(s.Paths.at(serverDatabase), 0).path} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return s.Units.Reload(ctx)
}
