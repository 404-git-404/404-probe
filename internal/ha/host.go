package ha

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

// UnitControl is the part of systemd that ha init, join and leave change.
type UnitControl interface {
	Services
	Exists(context.Context, string) (bool, error)
	Enabled(context.Context, string) (bool, error)
	SetEnabled(context.Context, string, bool) error
	Reload(context.Context) error
	// Definition is the unit file with its drop-ins.
	Definition(context.Context, string) (string, error)
}

func (Systemd) Exists(ctx context.Context, unit string) (bool, error) {
	raw, err := exec.CommandContext(ctx, "systemctl", "show", "--property=LoadState", "--value", unit).Output()
	if err != nil {
		return false, fmt.Errorf("读取 systemd 状态 %s: %w", unit, err)
	}
	return strings.TrimSpace(string(raw)) != "not-found", nil
}

func (Systemd) Enabled(ctx context.Context, unit string) (bool, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "is-enabled", unit).Output()
	switch state := strings.TrimSpace(string(out)); {
	case state == "enabled" || state == "enabled-runtime":
		return true, nil
	case state != "":
		return false, nil
	default:
		return false, fmt.Errorf("读取 systemd 自启动状态 %s: %w", unit, err)
	}
}

func (Systemd) SetEnabled(ctx context.Context, unit string, on bool) error {
	action := "disable"
	if on {
		action = "enable"
	}
	if err := exec.CommandContext(ctx, "systemctl", action, unit).Run(); err != nil {
		return fmt.Errorf("systemctl %s %s 失败: %w", action, unit, err)
	}
	return nil
}

func (Systemd) Reload(ctx context.Context) error {
	if err := exec.CommandContext(ctx, "systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败: %w", err)
	}
	return nil
}

func (Systemd) Definition(ctx context.Context, unit string) (string, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "cat", unit).Output()
	if err != nil {
		return "", fmt.Errorf("读取 systemd 单元 %s: %w", unit, err)
	}
	return string(out), nil
}

// Console is the person running the command.
type Console interface {
	Printf(format string, args ...any)
	Ask(prompt string) (string, error)
	Secret(prompt string) (string, error)
	// ShowSecret writes only to the terminal, never to standard output.
	ShowSecret(text string) error
}

type terminal struct {
	tty *os.File
	in  *bufio.Reader
	out io.Writer
}

type quiet struct{ terminal }

// Quiet prints but never asks, for commands the installer runs.
func Quiet(out io.Writer) Console { return &quiet{terminal{out: out}} }

func (*quiet) Ask(string) (string, error) { return "", errors.New("这一步需要在终端里运行") }
func (*quiet) Secret(string) (string, error) {
	return "", errors.New("这一步需要在终端里运行")
}
func (*quiet) ShowSecret(string) error { return errors.New("这一步需要在终端里运行") }

// OpenConsole reads answers from the controlling terminal.
func OpenConsole(out io.Writer) (Console, func(), error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, errors.New("这个命令需要在终端里运行")
	}
	return &terminal{tty, bufio.NewReader(tty), out}, func() { _ = tty.Close() }, nil
}

func (t *terminal) Printf(format string, args ...any) {
	_, _ = fmt.Fprintf(t.out, format+"\n", args...)
}

func (t *terminal) Ask(prompt string) (string, error) {
	if _, err := io.WriteString(t.tty, prompt); err != nil {
		return "", err
	}
	line, err := t.in.ReadString('\n')
	if err != nil {
		return "", errors.New("已取消")
	}
	return strings.TrimSpace(line), nil
}

func (t *terminal) Secret(prompt string) (string, error) {
	if _, err := io.WriteString(t.tty, prompt); err != nil {
		return "", err
	}
	// A pasted join code is longer than the terminal line buffer, so the whole
	// read happens with line editing off.
	state, err := term.MakeRaw(int(t.tty.Fd()))
	if err != nil {
		return "", err
	}
	defer func() { _ = term.Restore(int(t.tty.Fd()), state); _, _ = io.WriteString(t.tty, "\n") }()
	var line []byte
	buffer := make([]byte, 512)
	for {
		n, err := t.tty.Read(buffer)
		if err != nil {
			return "", errors.New("已取消")
		}
		for _, b := range buffer[:n] {
			switch {
			case b == '\r' || b == '\n':
				return strings.TrimSpace(string(line)), nil
			case b == 3 || b == 4:
				return "", errors.New("已取消")
			case b == 127 || b == 8:
				line = line[:max(0, len(line)-1)]
			case b >= 32:
				line = append(line, b)
			}
		}
		if len(line) > 8192 {
			return "", errors.New("输入过长")
		}
	}
}

func (t *terminal) ShowSecret(text string) error {
	_, err := io.WriteString(t.tty, text+"\n")
	return err
}

// Paths places every file the setup commands touch; Root is empty on a real host.
type Paths struct{ Root string }

func (p Paths) at(path string) string { return filepath.Join(p.Root, filepath.FromSlash(path)) }

const (
	haConfigDir      = "/etc/404-probe/ha"
	haConfigFile     = haConfigDir + "/ha.json"
	haIdentityFile   = haConfigDir + "/identity.txt"
	systemdDir       = "/etc/systemd/system"
	serverDatabase   = "/var/lib/404-probe/404-probe.db"
	serverEnvFile    = "/etc/404-probe/server.env"
	upgradePending   = "/var/lib/404-probe-upgrade/pending"
	localAgentEnv    = "/etc/404-probe-local-agent/agent.env"
	localAgentUnit   = systemdDir + "/404-probe-local-agent.service"
	serverBinaryPath = "/usr/local/bin/404-probe-server"
	installHelper    = "/usr/local/sbin/404-probe-install"

	serverUnitName  = "404-probe-server.service"
	tunnelUnitName  = "cloudflared.service"
	daemonUnitName  = "404-probe-ha.service"
	restoreUnitName = "404-probe-server-restore.path"
)

// ConfigPath is where every HA installation keeps its configuration.
const ConfigPath = haConfigFile
