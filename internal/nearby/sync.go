package nearby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"404-probe/internal/ha"
)

// Sync makes this machine match the settings. The timer runs it every minute.
// When R2 cannot be read, everything stays as it is.
func (e *Env) Sync(ctx context.Context) error {
	e.defaults()
	unlock, err := e.lock("sync.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	if !ha.Configured(e.Paths.Root) {
		// Nothing to follow: the pair is gone from this machine.
		return e.remove(ctx, true)
	}
	p, err := e.pair()
	if err != nil {
		return err
	}
	return e.syncPair(ctx, p)
}

// syncNow is Sync from within another command.
func (e *Env) syncNow(ctx context.Context, p *pair) error {
	unlock, err := e.lock("sync.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	return e.syncPair(ctx, p)
}

func (e *Env) syncPair(ctx context.Context, p *pair) error {
	state, _, err := p.state(ctx)
	if err != nil {
		return err
	}
	lease, _, err := p.store.Read(ctx)
	if err != nil {
		return errors.New("读不到 R2 租约，保持现状")
	}
	e.cacheState(state)
	me := p.config.Node
	member := !lease.Retired && (lease.Holder == me || lease.Standby == me)
	var node *Node
	if state != nil {
		node = state.node(me)
	}
	if state == nil || !state.Active || !member || node == nil {
		had := e.present()
		if err := e.remove(ctx, false); err != nil {
			return err
		}
		if state == nil || !member {
			return nil
		}
		if state.Active {
			return p.putReport(ctx, Report{Node: me, At: e.Now().UTC(), Version: e.Version,
				Problem: "这台还没加进就近访问，在当班机运行一次 sudo 404-probe-install ha nearby on"})
		}
		if had {
			// nearby off waits for this.
			return p.putReport(ctx, Report{Node: me, At: e.Now().UTC(), Version: e.Version})
		}
		return nil
	}

	previous := e.cachedReport()
	report := Report{Node: me, Version: e.Version, Running: true, OKAt: previous.OKAt}
	err = e.apply(ctx, state, node, p)
	if err == nil && lease.Holder == me {
		err = e.enableServer(ctx, p)
	}
	if err == nil {
		err = e.checkPanel(ctx, p, node, &report)
	}
	report.At = e.Now().UTC()
	if err != nil {
		report.Problem = err.Error()
	} else {
		report.OK, report.OKAt = true, report.At
	}
	e.cacheReport(report)
	return errors.Join(err, p.putReport(ctx, report))
}

// enableServer restarts the Server on duty once if it does not take the panel
// program yet. Stopped Servers read the file when they start.
func (e *Env) enableServer(ctx context.Context, p *pair) error {
	status, err := e.Units.State(ctx, serverUnit)
	if err != nil || !status.Active {
		return err
	}
	server, err := e.serverAddress(ctx)
	if err != nil {
		return err
	}
	has, err := e.serverHasPanel(ctx, server, p)
	if err != nil {
		return errors.New("本机 Server 暂时没有应答")
	}
	if has {
		return nil
	}
	const marker = cacheDir + "/server-restarted"
	if info, err := os.Stat(e.at(marker)); err == nil && e.Now().Sub(info.ModTime()) < 10*time.Minute {
		return errors.New("Server 还没有接受面板程序（看 journalctl -u 404-probe-server 里和 panel 有关的警告）")
	}
	if err := os.MkdirAll(e.at(cacheDir), 0700); err != nil {
		return err
	}
	now := e.Now()
	if _, err := e.writeFile(marker, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0600, ""); err != nil {
		return err
	}
	if err := os.Chtimes(e.at(marker), now, now); err != nil {
		return err
	}
	e.say("重启 Server 让它接受面板程序（面板会停几秒）")
	if err := e.restart(ctx, serverUnit); err != nil {
		return err
	}
	if !e.wait(ctx, time.Minute, func() bool {
		has, err := e.serverHasPanel(ctx, server, p)
		return err == nil && has
	}) {
		return errors.New("Server 重启后还没有接受面板程序（看 journalctl -u 404-probe-server）")
	}
	return nil
}

// checkPanel looks at the panel program and the backend address leading to it.
func (e *Env) checkPanel(ctx context.Context, p *pair, node *Node, report *Report) error {
	info, ok := e.localInfo(ctx, p)
	if ok && info.Version != e.Version {
		// Upgraded underneath it.
		if err := e.restart(ctx, panelUnit); err != nil {
			return err
		}
	}
	if !ok || info.Version != e.Version {
		if !e.wait(ctx, 20*time.Second, func() bool {
			info, ok = e.localInfo(ctx, p)
			return ok && info.Version == e.Version
		}) {
			return errors.New("面板程序没有起来（journalctl -u 404-probe-panel）")
		}
	}
	report.Location = info.Location
	status, _, _, err := e.get(ctx, "https://"+node.Host+"/healthz", p.workerKey())
	if err != nil || status != http.StatusNoContent {
		return errors.New("后台网址还打不开（journalctl -u 404-probe-panel-tunnel）")
	}
	if !info.Connected {
		return errors.New("面板程序还没连上当班机")
	}
	return nil
}

func (e *Env) say(format string, args ...any) {
	if e.Console != nil {
		e.Console.Printf(format, args...)
	}
}

func (e *Env) cacheReport(report Report) {
	data, err := json.Marshal(report)
	if err == nil {
		_ = os.MkdirAll(e.at(cacheDir), 0700)
		_, _ = e.writeFile(cacheDir+"/report.json", data, 0600, "")
	}
}

func (e *Env) cachedReport() Report {
	var report Report
	if data, err := os.ReadFile(e.at(cacheDir + "/report.json")); err == nil {
		_ = json.Unmarshal(data, &report)
	}
	return report
}
