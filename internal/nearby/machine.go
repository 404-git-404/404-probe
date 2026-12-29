package nearby

// This machine's part: the low-privilege account, the panel program, the
// backend connector, the setting the Server takes and the timer that keeps all
// of it as the settings on R2 say.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	nearbysystemd "404-probe/packaging/systemd/nearby"
)

const (
	panelDir     = "/etc/404-probe-panel"
	panelConfig  = panelDir + "/panel.json"
	tokenFile    = panelDir + "/tunnel.token"
	serverConfig = "/etc/404-probe/panel-server.json"
	panelState   = "/var/lib/404-probe-panel"
	panelAccount = "404-probe-panel"
	panelPort    = "18974"

	systemdDir  = "/etc/systemd/system"
	dropIn      = systemdDir + "/404-probe-server.service.d/20-panel.conf"
	panelUnit   = "404-probe-panel.service"
	tunnelUnit  = "404-probe-panel-tunnel.service"
	syncUnit    = "404-probe-nearby.service"
	syncTimer   = "404-probe-nearby.timer"
	serverUnit = "404-probe-server.service"
)

var sprintf = fmt.Sprintf

func hostOf(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil {
		return origin
	}
	return parsed.Host
}

// present reports whether this machine has any of the nearby panel but the timer.
func (e *Env) present() bool {
	return e.exists(systemdDir+"/"+panelUnit) || e.exists(systemdDir+"/"+tunnelUnit) ||
		e.exists(dropIn) || e.exists(panelDir) || e.exists(serverConfig)
}

// installTimer adds what makes this machine follow the settings on R2.
func (e *Env) installTimer(ctx context.Context) error {
	changed := false
	for name, content := range map[string]string{syncUnit: nearbysystemd.SyncUnit, syncTimer: nearbysystemd.SyncTimer} {
		wrote, err := e.writeFile(systemdDir+"/"+name, []byte(content), 0644, "")
		if err != nil {
			return err
		}
		changed = changed || wrote
	}
	if changed {
		if err := e.Units.Reload(ctx); err != nil {
			return err
		}
	}
	if err := e.Units.SetEnabled(ctx, syncTimer, true); err != nil {
		return err
	}
	return e.Units.Start(ctx, syncTimer)
}

// cloudflared finds the program the local tunnel service runs, and checks that
// it can read its token from a file.
func (e *Env) cloudflared(ctx context.Context) (string, error) {
	path := ""
	if definition, err := e.Units.Definition(ctx, "cloudflared.service"); err == nil {
		for _, line := range strings.Split(definition, "\n") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
				if fields := strings.Fields(value); len(fields) > 0 && strings.HasSuffix(fields[0], "cloudflared") {
					path = fields[0]
				}
			}
		}
	}
	if path == "" {
		for _, candidate := range []string{"/usr/local/bin/cloudflared", "/usr/bin/cloudflared"} {
			if e.exists(candidate) {
				path = candidate
				break
			}
		}
	}
	if path == "" {
		return "", errors.New("找不到 cloudflared")
	}
	help, err := e.Command(ctx, path, "tunnel", "run", "--help")
	if err != nil || !strings.Contains(help, "--token-file") {
		return "", errors.New("cloudflared 版本太旧（不支持 --token-file），请先把它升级到新版")
	}
	return path, nil
}

// files of the panel program and connector for this machine.
func (e *Env) panelFiles(state *State, node *Node, p *pair, server string) (program, serverSide []byte, err error) {
	config := panelproto.Config{Node: node.ID, Label: node.Label, Listen: e.Listen, Server: server,
		AgentOrigin: state.AgentOrigin, PanelOrigin: state.PanelOrigin,
		WorkerKey: p.keys.Worker, PeerKey: p.keys.Peer, SessionKey: p.keys.Session, StateDir: panelState}
	checked := config
	checked.StateDir = e.at(panelState)
	if err := checked.ValidatePanel(); err != nil {
		return nil, nil, err
	}
	if program, err = json.MarshalIndent(config, "", "  "); err != nil {
		return nil, nil, err
	}
	// The Server gets only what it uses.
	serverSide, err = json.MarshalIndent(panelproto.Config{Node: node.ID, AgentOrigin: state.AgentOrigin,
		PanelOrigin: state.PanelOrigin, PeerKey: p.keys.Peer}, "", "  ")
	return append(program, '\n'), append(serverSide, '\n'), err
}

// apply brings this machine in line with the settings. Nothing is restarted
// unless what it runs on changed.
func (e *Env) apply(ctx context.Context, state *State, node *Node, p *pair) error {
	cloudflared, err := e.cloudflared(ctx)
	if err != nil {
		return err
	}
	server, err := e.serverAddress(ctx)
	if err != nil {
		return err
	}
	program, serverSide, err := e.panelFiles(state, node, p, server)
	if err != nil {
		return err
	}
	if _, err := e.Group(panelAccount); err != nil {
		if err := e.Helper(ctx, "internal-nearby-account", "add"); err != nil {
			return fmt.Errorf("建不了账户 %s：%w", panelAccount, err)
		}
	}
	if err := os.MkdirAll(e.at(panelDir), 0750); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		gid, err := e.Group(panelAccount)
		if err != nil {
			return err
		}
		if err := errors.Join(os.Chown(e.at(panelDir), 0, gid), os.Chmod(e.at(panelDir), 0750)); err != nil {
			return err
		}
	}
	configChanged, err := e.writeFile(panelConfig, program, 0640, panelAccount)
	if err != nil {
		return err
	}
	// The Server's own user reads this one.
	if _, err := e.writeFile(serverConfig, serverSide, 0640, "404-probe"); err != nil {
		return err
	}
	tokenChanged, err := e.writeFile(tokenFile, []byte(node.TunnelToken+"\n"), 0600, "")
	if err != nil {
		return err
	}
	units := map[string]string{
		systemdDir + "/" + panelUnit:  nearbysystemd.PanelUnit,
		systemdDir + "/" + tunnelUnit: strings.ReplaceAll(nearbysystemd.TunnelUnit, "@CLOUDFLARED@", cloudflared),
		dropIn:                        nearbysystemd.ServerDropIn,
	}
	changed := map[string]bool{}
	for path, content := range units {
		wrote, err := e.writeFile(path, []byte(content), 0644, "")
		if err != nil {
			return err
		}
		changed[path] = wrote
	}
	if changed[dropIn] || changed[systemdDir+"/"+panelUnit] || changed[systemdDir+"/"+tunnelUnit] {
		if err := e.Units.Reload(ctx); err != nil {
			return err
		}
	}
	for unit, stale := range map[string]bool{
		panelUnit:  configChanged || changed[systemdDir+"/"+panelUnit],
		tunnelUnit: tokenChanged || changed[systemdDir+"/"+tunnelUnit],
	} {
		if err := e.run(ctx, unit, stale); err != nil {
			return err
		}
	}
	return e.installTimer(ctx)
}

// run enables a unit and starts it, or restarts a running one that is stale.
func (e *Env) run(ctx context.Context, unit string, stale bool) error {
	if err := e.Units.SetEnabled(ctx, unit, true); err != nil {
		return err
	}
	status, err := e.Units.State(ctx, unit)
	if err != nil {
		return err
	}
	switch {
	case !status.Active:
		if err := e.Units.Start(ctx, unit); err != nil {
			return fmt.Errorf("启动 %s 失败（journalctl -u %s）", unit, unit)
		}
	case stale:
		return e.restart(ctx, unit)
	}
	return nil
}

// remove takes away the panel program and connector; with all, the timer and
// what was remembered too. The Server keeps running: without the file the
// setting points at, its next start simply offers no nearby access. Every step
// is attempted even if an earlier one fails so nothing is left behind.
func (e *Env) remove(ctx context.Context, all bool) error {
	units := []string{panelUnit, tunnelUnit}
	if all {
		units = append(units, syncTimer, syncUnit)
	}
	var errs []error
	reload := false
	for _, unit := range units {
		if !e.exists(systemdDir + "/" + unit) {
			continue
		}
		// The sync unit is the one running this.
		if unit != syncUnit {
			if err := e.Units.Stop(ctx, unit); err != nil {
				errs = append(errs, fmt.Errorf("停不掉 %s：%w", unit, err))
			}
			if err := e.Units.SetEnabled(ctx, unit, false); err != nil {
				errs = append(errs, err)
			}
		}
		if _, err := e.removeFile(systemdDir + "/" + unit); err != nil {
			errs = append(errs, err)
		} else {
			reload = true
		}
	}
	removed, err := e.removeFile(dropIn)
	if err != nil {
		errs = append(errs, err)
	}
	if reload || removed {
		if err := e.Units.Reload(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	for _, path := range []string{serverConfig, panelConfig, tokenFile, cacheDir + "/server-restarted"} {
		if _, err := e.removeFile(path); err != nil {
			errs = append(errs, err)
		}
	}
	_ = os.Remove(e.at(systemdDir + "/404-probe-server.service.d"))
	if err := errors.Join(os.RemoveAll(e.at(panelDir)), os.RemoveAll(e.at(panelState))); err != nil {
		errs = append(errs, err)
	}
	if _, err := e.Group(panelAccount); err == nil {
		if err := e.Helper(ctx, "internal-nearby-account", "remove"); err != nil {
			errs = append(errs, fmt.Errorf("删不掉账户 %s：%w", panelAccount, err))
		}
	}
	if all {
		if err := os.RemoveAll(e.at(cacheDir)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// serverHasPanel asks the local Server whether it accepts the panel program,
// with a notice of no logouts.
func (e *Env) serverHasPanel(ctx context.Context, server string, p *pair) (bool, error) {
	body := []byte("[]")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server+panelproto.RevokePath, strings.NewReader(string(body)))
	if err != nil {
		return false, err
	}
	panelproto.Sign(request, p.keys.Peer, panelproto.Identity{Role: panelproto.RoleChannel}, body, e.Now())
	response, err := e.HTTP.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
	// A Server handing duty over, or not serving yet, answers everything 503.
	// Only 404 (no panel route) or a Server-signed 403 (panel key mismatch)
	// says the running Server needs a restart to load panel-server.json.
	switch response.StatusCode {
	case http.StatusNoContent:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	case http.StatusForbidden:
		if response.Header.Get(panelproto.HeaderServer) != "" {
			return false, nil
		}
	}
	return false, fmt.Errorf("Server answered HTTP %d", response.StatusCode)
}

// localInfo asks this machine's own panel program.
func (e *Env) localInfo(ctx context.Context, p *pair) (panel.Info, bool) {
	return e.info(ctx, "http://"+e.Listen, p)
}

func (e *Env) info(ctx context.Context, origin string, p *pair) (panel.Info, bool) {
	var info panel.Info
	status, _, body, err := e.get(ctx, origin+panel.InfoPath, p.workerKey())
	return info, err == nil && status == http.StatusOK && json.Unmarshal(body, &info) == nil && info.Node != ""
}

// get reads a public or loopback address, with the Worker key when one is given.
func (e *Env) get(ctx context.Context, address, key string) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	if key != "" {
		request.Header.Set(panelproto.HeaderWorkerKey, key)
	}
	response, err := e.HTTP.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	return response.StatusCode, response.Header, body, err
}
