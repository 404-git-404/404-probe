package ha

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type ServiceState struct {
	Active     bool
	Stopped    bool
	Failed     bool
	ExitStatus string
}

type Services interface {
	State(context.Context, string) (ServiceState, error)
	Start(context.Context, string) error
	Stop(context.Context, string) error
}

type Systemd struct{}

var unitName = regexp.MustCompile(`^[a-zA-Z0-9_.@-]+\.(service|path|timer)$`)

func (Systemd) State(ctx context.Context, unit string) (ServiceState, error) {
	if !unitName.MatchString(unit) {
		return ServiceState{}, errors.New("无效的 systemd 单元名")
	}
	raw, err := exec.CommandContext(ctx, "systemctl", "show", "--property=LoadState,ActiveState,ControlGroup,ExecMainStatus", unit).Output()
	if err != nil {
		return ServiceState{}, fmt.Errorf("读取 systemd 状态 %s: %w", unit, err)
	}
	properties := make(map[string]string)
	for _, row := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(row, "=")
		if ok {
			properties[key] = value
		}
	}
	if properties["LoadState"] == "not-found" {
		return ServiceState{}, fmt.Errorf("systemd 单元不存在 %s", unit)
	}
	active := properties["ActiveState"]
	state := ServiceState{Active: active == "active", Failed: active == "failed", ExitStatus: properties["ExecMainStatus"]}
	if active != "inactive" && active != "failed" {
		return state, nil
	}
	state.Stopped = true
	if group := properties["ControlGroup"]; group != "" {
		base := filepath.Join("/sys/fs/cgroup", group)
		if !strings.HasPrefix(base, "/sys/fs/cgroup/") {
			return ServiceState{}, errors.New("无效的 systemd cgroup 路径")
		}
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Name() == "cgroup.procs" {
				data, err := os.ReadFile(path)
				if len(data) != 0 {
					state.Stopped = false
				}
				return err
			}
			return nil
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return ServiceState{}, err
		}
	}
	return state, nil
}

func (s Systemd) Start(ctx context.Context, unit string) error {
	if !unitName.MatchString(unit) {
		return errors.New("无效的 systemd 单元名")
	}
	if err := exec.CommandContext(ctx, "systemctl", "start", unit).Run(); err != nil {
		return err
	}
	state, err := s.State(ctx, unit)
	if err != nil {
		return err
	}
	if !state.Active {
		return fmt.Errorf("单元未进入 active 状态 %s", unit)
	}
	return nil
}

func (s Systemd) Stop(ctx context.Context, unit string) error {
	if !unitName.MatchString(unit) {
		return errors.New("无效的 systemd 单元名")
	}
	stop, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := exec.CommandContext(stop, "systemctl", "stop", unit).Run()
	cancel()
	if err != nil && ctx.Err() == nil {
		_ = exec.CommandContext(ctx, "systemctl", "kill", "--signal=SIGKILL", "--kill-whom=all", unit).Run()
		for range 10 {
			state, checkErr := s.State(ctx, unit)
			if checkErr == nil && state.Stopped {
				return nil
			}
			if !pause(ctx, 100*time.Millisecond) {
				break
			}
		}
	}
	state, checkErr := s.State(ctx, unit)
	if checkErr == nil && state.Stopped {
		return nil
	}
	return errors.Join(err, checkErr, fmt.Errorf("单元未完全停止 %s", unit))
}

func (Systemd) ResetFailed(ctx context.Context, units ...string) error {
	if len(units) == 0 {
		return nil
	}
	args := make([]string, 0, len(units)+2)
	args = append(args, "reset-failed", "--")
	for _, unit := range units {
		if !unitName.MatchString(unit) {
			return errors.New("无效的 systemd 单元名")
		}
		args = append(args, unit)
	}
	return exec.CommandContext(ctx, "systemctl", args...).Run()
}
