package updater

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

const systemdRun = "/usr/bin/systemd-run"

func (e *Engine) runAgentLifecycle(action Action) error {
	if _, err := os.Stat(systemdRun); err != nil {
		return err
	}
	if action == ActionLifecycleCaps || action == ActionUninstall {
		if _, err := protectedInstalledBinary(installHelperPath); err != nil {
			return errors.New("managed Agent uninstall helper is unavailable")
		}
	}
	switch action {
	case ActionLifecycleCaps:
		return nil
	case ActionUninstall:
		e.mu.Lock()
		if e.running || e.removing || isActiveLocalStatus(e.state.Status) {
			e.mu.Unlock()
			return errors.New("operation already active")
		}
		e.removing = true
		e.mu.Unlock()
		err := startLifecycleUnit("404-probe-agent-v180-uninstall", installHelperPath, "uninstall", "agent", "--confirm-delete-data")
		if err != nil {
			e.mu.Lock()
			e.removing = false
			e.mu.Unlock()
		}
		return err
	case ActionDisable:
		return startLifecycleUnit("404-probe-agent-v180-disable", "/usr/bin/systemctl", "disable", "--now", agentServiceName)
	default:
		return errors.New("invalid Agent lifecycle action")
	}
}

func startLifecycleUnit(unit string, arguments ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	command := append([]string{"--quiet", "--no-block", "--collect", "--unit=" + unit, "--property=Type=exec",
		"--property=UMask=0077", "--property=RuntimeMaxSec=10min", "--"}, arguments...)
	return exec.CommandContext(ctx, systemdRun, command...).Run()
}
