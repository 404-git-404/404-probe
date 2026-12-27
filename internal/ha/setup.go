package ha

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"404-probe/internal/backup"
	hasystemd "404-probe/packaging/systemd/ha"
)

// Setup runs ha init, join, join-code, leave and forget-standby on one machine.
// Every step that changes the machine is recorded first and can be repeated, so
// rerunning the same command after an interruption finishes or undoes it.
type Setup struct {
	Paths   Paths
	Units   UnitControl
	Console Console
	Version string
	Schema  int
	// Account is the Server's user and group, which own the database and read
	// the HA configuration. A standby has none before join installs it.
	Account func() (uid, gid int, err error)
	// Helper runs a 404-probe-install command; shell owns users and Agent files.
	Helper func(context.Context, ...string) error
	// Command runs another program, such as cloudflared.
	Command func(context.Context, string, ...string) (string, error)
	// R2Lost makes Leave give up on R2: ha leave --r2-lost.
	R2Lost bool
	// Nearby is the nearby panel's part in these commands.
	Nearby NearbyHooks
	// The following have working defaults.
	Probe     func(context.Context, string) bool // a pair serves the address
	Alone     func(context.Context, string) bool // a single Server serves it
	Status    func(context.Context, string) (int, error)
	FreeSpace func(path string, needed int64) error
	OpenStore func(Config) (*LeaseStore, error)
	Ask       func(context.Context, string, ControlRequest) (ControlResponse, error)
}

const diskFloor = 3 << 30

var errDeclined = errors.New("已取消，没有改动")

func (s *Setup) defaults() {
	if s.Probe == nil {
		s.Probe = publicServing
	}
	if s.Alone == nil {
		s.Alone = publicAlone
	}
	if s.Status == nil {
		s.Status = publicStatus
	}
	if s.FreeSpace == nil {
		s.FreeSpace = defaultFreeSpace
	}
	if s.OpenStore == nil {
		s.OpenStore = OpenLeaseStore
	}
	if s.Ask == nil {
		s.Ask = Control
	}
}

func (s *Setup) account() (int, int, error) {
	if s.Account == nil {
		return 0, 0, nil
	}
	return s.Account()
}

func (s *Setup) work(name string) string { return s.Paths.at(WorkDirectory + "/" + name) }

// saveState records a command's progress for a rerun.
func (s *Setup) saveState(name string, value any) error {
	if err := os.MkdirAll(s.Paths.at(WorkDirectory), 0700); err != nil {
		return err
	}
	return writeLocalJSON(s.work(name), value)
}

func (s *Setup) loadState(name string, value any) (bool, error) {
	err := readLocalJSON(s.work(name), value)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *Setup) removeFile(path string) error {
	err := removeDurably(s.Paths.at(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// writeFile publishes a root owned file, readable by the Server group when the
// mode allows it.
func (s *Setup) writeFile(path string, data []byte, mode os.FileMode) error {
	target := s.Paths.at(path)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	var groupErr error
	if mode&0040 != 0 && os.Geteuid() == 0 {
		var gid int
		if _, gid, groupErr = s.account(); groupErr == nil {
			groupErr = f.Chown(0, gid)
		}
	}
	if err := errors.Join(writeErr, groupErr, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), target); err != nil {
		return err
	}
	return syncDir(filepath.Dir(target))
}

// writeConfig stores ha.json and the cluster key where only root and the
// Server group can read them.
func (s *Setup) writeConfig(config Config, identity string) error {
	dir := s.Paths.at(haConfigDir)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		_, gid, err := s.account()
		if err != nil {
			return err
		}
		if err := os.Chown(dir, 0, gid); err != nil {
			return err
		}
	}
	if err := os.Chmod(dir, 0750); err != nil {
		return err
	}
	if err := s.writeFile(haIdentityFile, []byte(identity+"\n"), 0640); err != nil {
		return err
	}
	config.IdentityFile = filepath.Base(haIdentityFile)
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return s.writeFile(haConfigFile, data, 0640)
}

func (s *Setup) loadConfig() (Config, error) { return LoadConfig(s.Paths.at(haConfigFile)) }

func (s *Setup) configured() bool {
	_, err := os.Stat(s.Paths.at(haConfigFile))
	return err == nil
}

func (s *Setup) readIdentity() (string, error) {
	raw, err := readLimitedFile(s.Paths.at(haIdentityFile), configLimit)
	if err != nil {
		return "", errors.New("读不到主备密钥文件")
	}
	return strings.TrimSpace(string(raw)), nil
}

// execStart returns the arguments of the ExecStart that a unit ends up with.
func execStart(definition string) []string {
	var last []string
	for _, line := range strings.Split(strings.ReplaceAll(definition, "\\\n", " "), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
			last = strings.Fields(value)
		}
	}
	return last
}

func flagValue(args []string, name string) string {
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value
		}
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// tunnelIdentity reads which tunnel the local cloudflared service runs. The
// token is empty for a tunnel configured with a credentials file.
func (s *Setup) tunnelIdentity(ctx context.Context) (id, token string, err error) {
	definition, err := s.Units.Definition(ctx, tunnelUnitName)
	if err != nil {
		return "", "", err
	}
	args := execStart(definition)
	token = flagValue(args, "--token")
	if file := flagValue(args, "--token-file"); token == "" && file != "" {
		raw, err := readLimitedFile(s.Paths.at(file), configLimit)
		if err != nil {
			return "", "", errors.New("读不到 cloudflared 的 token 文件")
		}
		token = strings.TrimSpace(string(raw))
	}
	for _, line := range strings.Split(definition, "\n") {
		line = strings.Trim(strings.TrimSpace(line), "\"")
		if value, ok := strings.CutPrefix(line, "Environment="); ok && token == "" {
			if v, found := strings.CutPrefix(strings.Trim(value, "\""), "TUNNEL_TOKEN="); found {
				token = v
			}
		}
		if file, ok := strings.CutPrefix(line, "EnvironmentFile="); ok && token == "" {
			raw, _ := readLimitedFile(s.Paths.at(strings.TrimPrefix(file, "-")), configLimit)
			for _, entry := range strings.Split(string(raw), "\n") {
				if v, found := strings.CutPrefix(strings.TrimSpace(entry), "TUNNEL_TOKEN="); found {
					token = strings.Trim(v, "\"'")
				}
			}
		}
	}
	if token != "" {
		id, err = tokenTunnelID(token)
		return id, token, err
	}
	config := flagValue(args, "--config")
	if config == "" {
		config = "/etc/cloudflared/config.yml"
	}
	raw, err := readLimitedFile(s.Paths.at(config), configLimit)
	if err != nil {
		return "", "", errors.New("认不出本机 cloudflared 使用哪个 Tunnel")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "tunnel:"); ok {
			return strings.Trim(strings.TrimSpace(value), "\"'"), "", nil
		}
	}
	return "", "", errors.New("认不出本机 cloudflared 使用哪个 Tunnel")
}

func tokenTunnelID(token string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(token, "="))
	}
	var parsed struct {
		Tunnel string `json:"t"`
	}
	if err != nil || json.Unmarshal(raw, &parsed) != nil || parsed.Tunnel == "" {
		return "", errors.New("cloudflared 的 Tunnel token 无法识别")
	}
	return parsed.Tunnel, nil
}

func tunnelDropInTemplate() string { return hasystemd.TunnelDropIn }

// writeUnits installs the HA drop-ins and the daemon unit. server is the
// Server's own ExecStart, to which the HA configuration is added.
func (s *Setup) writeUnits(ctx context.Context, server []string) error {
	args := make([]string, 0, len(server)+2)
	for i := 0; i < len(server); i++ {
		if server[i] == "--ha-config" {
			i++
			continue
		}
		args = append(args, server[i])
	}
	args = append(args, "--ha-config", haConfigFile)
	serverDropIn := strings.TrimRight(hasystemd.ServerDropIn, "\n") +
		"\nExecStart=\nExecStart=" + strings.Join(args, " ") + "\nReadWritePaths=" + RuntimeDirectory + "\n"
	daemon := strings.ReplaceAll(strings.ReplaceAll(hasystemd.DaemonUnit, "@SERVER_BINARY@", serverBinaryPath), "@HA_CONFIG@", haConfigFile)
	for path, data := range map[string]string{
		systemdDir + "/" + serverUnitName + ".d/10-ha.conf": serverDropIn,
		systemdDir + "/" + tunnelUnitName + ".d/10-ha.conf": tunnelDropIn(),
		systemdDir + "/" + daemonUnitName:                   daemon,
	} {
		if err := s.writeFile(path, []byte(data), 0644); err != nil {
			return err
		}
	}
	return s.Units.Reload(ctx)
}

func (s *Setup) removeUnits(ctx context.Context) error {
	for _, path := range []string{
		systemdDir + "/" + serverUnitName + ".d/10-ha.conf",
		systemdDir + "/" + tunnelUnitName + ".d/10-ha.conf",
		systemdDir + "/" + daemonUnitName,
	} {
		if err := s.removeFile(path); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(s.Paths.at(path))) // only if it is now empty
	}
	return s.Units.Reload(ctx)
}

// stopIfPresent stops a unit that may not be installed.
func (s *Setup) stopIfPresent(ctx context.Context, unit string) error {
	exists, err := s.Units.Exists(ctx, unit)
	if err != nil || !exists {
		return err
	}
	return s.Units.Stop(ctx, unit)
}

func (s *Setup) active(ctx context.Context, unit string) bool {
	if exists, err := s.Units.Exists(ctx, unit); err != nil || !exists {
		return false
	}
	state, err := s.Units.State(ctx, unit)
	return err == nil && state.Active
}

// publicOrigin reads the web address that the installed Server was given.
func (s *Setup) publicOrigin() (string, error) {
	raw, err := readLimitedFile(s.Paths.at(serverEnvFile), configLimit)
	if err != nil {
		return "", errors.New("读不到 Server 的环境配置")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "PROBE_404_WEB_PUBLIC_ORIGIN="); ok {
			return strings.TrimRight(strings.Trim(value, "\"'"), "/"), nil
		}
	}
	return "", errors.New("Server 没有配置公网地址")
}

// askR2 reads the bucket settings, from a 0600 file if one is given.
func (s *Setup) askR2(file string) (backup.R2Config, error) {
	var c backup.R2Config
	values := map[string]string{}
	if file != "" {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return c, errors.New("--r2-file 需要是仅本人可读的普通文件（0600）")
		}
		raw, err := readLimitedFile(file, configLimit)
		if err != nil {
			return c, errors.New("读不到 --r2-file")
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(key, "#") {
				values[strings.TrimSpace(key)] = strings.TrimSpace(value)
			}
		}
	} else {
		for _, question := range []struct {
			key, prompt string
			secret      bool
		}{
			{"account_id", "R2 账户 ID：", false}, {"bucket", "R2 存储桶名：", false},
			{"access_key", "R2 Access Key ID：", true}, {"secret_key", "R2 Secret Access Key：", true},
			{"prefix", "存放前缀（直接回车用 404-probe-ha）：", false},
		} {
			ask := s.Console.Ask
			if question.secret {
				ask = s.Console.Secret
			}
			value, err := ask(question.prompt)
			if err != nil {
				return c, err
			}
			values[question.key] = value
		}
	}
	c.Endpoint, c.Bucket = values["account_id"], values["bucket"]
	if c.Endpoint == "" {
		c.Endpoint = values["endpoint"]
	}
	c.AccessKey, c.SecretKey = values["access_key"], values["secret_key"]
	c.Prefix = strings.Trim(values["prefix"], "/")
	if c.Prefix == "" {
		c.Prefix = "404-probe-ha"
	}
	if c.Endpoint == "" || c.Bucket == "" || c.AccessKey == "" || c.SecretKey == "" {
		return c, errors.New("R2 信息不全，需要账户 ID、存储桶、Access Key 和 Secret Key")
	}
	if _, err := backup.OpenObjectStore(c); err != nil {
		return c, errors.New("R2 配置无效：" + err.Error())
	}
	return c, nil
}

func r2Endpoint(value string) string {
	value = strings.ToLower(strings.TrimRight(strings.TrimSpace(value), "/"))
	value = strings.TrimPrefix(value, "https://")
	return strings.TrimSuffix(value, ".r2.cloudflarestorage.com")
}

// overlaps reports whether two destinations can ever see each other's objects.
func overlaps(a, b backup.Destination) bool {
	if r2Endpoint(a.Endpoint) != r2Endpoint(b.Endpoint) || a.Bucket != b.Bucket {
		return false
	}
	x, y := strings.Trim(a.Prefix, "/"), strings.Trim(b.Prefix, "/")
	return x == "" || y == "" || x == y || strings.HasPrefix(x+"/", y+"/") || strings.HasPrefix(y+"/", x+"/")
}

// waitFor polls until done or the limit passes, reporting progress.
func (s *Setup) waitFor(ctx context.Context, limit time.Duration, progress string, done func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for started, shown := time.Now(), time.Now(); ; {
		if done() {
			return nil
		}
		if time.Since(shown) >= 10*time.Second && progress != "" {
			shown = time.Now()
			s.Console.Printf("%s（已等待 %d 秒）", progress, int(time.Since(started).Seconds()))
		}
		if !pause(ctx, time.Second) {
			return ctx.Err()
		}
	}
}

// Role says whether this node holds the lease, for the installer's upgrade.
func (s *Setup) Role(ctx context.Context) (string, error) {
	s.defaults()
	config, l, err := s.readCluster(ctx)
	switch {
	case err != nil:
		return "", err
	case l.Retired:
		return "", ErrRetired
	case l.Holder == config.Node:
		return "primary", nil
	}
	return "standby", nil
}

func (s *Setup) readCluster(ctx context.Context) (Config, Lease, error) {
	var l Lease
	config, err := s.loadConfig()
	if err != nil {
		return config, l, err
	}
	store, err := s.OpenStore(config)
	if err != nil {
		return config, l, err
	}
	if l, _, err = store.Read(ctx); err != nil {
		return config, l, unreadable(err, "现在读不到 R2")
	}
	return config, l, nil
}

var confirmLimit = 5 * time.Minute

// ConfirmStandby waits for the restarted standby to report that it follows the
// primary again. A node that meanwhile took over is running the new program.
func (s *Setup) ConfirmStandby(ctx context.Context) error {
	s.defaults()
	since := time.Now()
	config, _, err := s.readCluster(ctx)
	if err != nil {
		return err
	}
	store, err := s.OpenStore(config)
	if err != nil {
		return err
	}
	var last nodeState
	err = s.waitFor(ctx, confirmLimit, "等待备机继续同步", func() bool {
		if l, _, err := store.Read(ctx); err == nil && l.Holder == config.Node {
			return true
		}
		var node nodeState
		if _, err := getJSON(ctx, store.settings, "nodes/"+config.Node, &node); err != nil {
			return false
		}
		last = node
		return node.Version == s.Version && node.Updated.After(since) && node.LastError == "" && !node.NeedsBase
	})
	if err != nil && last.LastError != "" {
		return errors.New("备机没有继续同步：" + last.LastError)
	}
	if err != nil {
		return errors.New("备机没有在限定时间内继续同步")
	}
	return nil
}
