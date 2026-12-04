package systemchecks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const systemdUnitDirectory = "/etc/systemd/system"

func systemUpdateName(local bool) string {
	if local {
		return "404-probe-local-system-update"
	}
	return "404-probe-system-update"
}

func systemUpdateUnits(local bool) (path, service string) {
	state, _ := systemUpdateDirectories(local)
	binary, command := "/usr/local/bin/404-probe-agent", "system-update"
	if local {
		binary, command = "/usr/local/bin/404-probe-local-agent", "local-system-update"
	}
	path = fmt.Sprintf(`[Unit]
Description=Watch for 404-probe Debian system update requests

[Path]
PathExists=%s/system-update-request.json

[Install]
WantedBy=multi-user.target
`, state)
	service = fmt.Sprintf(`[Unit]
Description=Install 404-probe Debian system updates

[Service]
Type=oneshot
User=root
ExecStart=%s %s
TimeoutStartSec=30min
PrivateTmp=true
`, binary, command)
	return path, service
}

func InstallSystemUpdateUnits(ctx context.Context, local bool) error {
	if os.Geteuid() != 0 || debianMajor() == 0 {
		return errors.New("installing system update units requires root on Debian")
	}
	return installSystemUpdateUnits(ctx, systemdUnitDirectory, local, func(ctx context.Context, args ...string) error {
		command := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		command.WaitDelay = time.Second
		return command.Run()
	})
}

// StartSystemUpdateSetup loads a fixed unit file through a runtime link. This
// lets an already-installed Updater keep its existing filesystem sandbox.
func StartSystemUpdateSetup(ctx context.Context, local bool, runtimeDir string) error {
	if os.Geteuid() != 0 || debianMajor() == 0 {
		return nil
	}
	_, root := systemUpdateDirectories(local)
	timer := filepath.Join(systemdUnitDirectory, filepath.Base(root)+".timer")
	if !pathExists(timer) {
		return nil
	}
	name := systemUpdateName(local) + "-setup.service"
	binary, command := "/usr/local/bin/404-probe-agent", "install-system-update-units"
	if local {
		binary, command = "/usr/local/bin/404-probe-local-agent", "install-local-system-update-units"
	}
	if err := os.Mkdir(runtimeDir, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(runtimeDir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("unsafe system update setup unit directory")
	}
	unit := fmt.Sprintf(`[Unit]
Description=Install fixed 404-probe system update units
ConditionPathExists=%s

[Service]
Type=oneshot
User=root
ExecStart=%s %s
TimeoutStartSec=30s
NoNewPrivileges=true
PrivateTmp=true
PrivateNetwork=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/etc/systemd/system
`, timer, binary, command)
	if err := writeSystemUpdateUnit(runtimeDir, name, unit); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(runtimeDir, name))
	systemctl := func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.WaitDelay = time.Second
		return cmd.Run()
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err := systemctl(ctx, "link", "--runtime", filepath.Join(runtimeDir, name)); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := systemctl(cleanup, "disable", "--runtime", name); err != nil {
			slog.Warn("remove system update setup runtime link", "error", err)
		}
	}()
	return systemctl(ctx, "start", name)
}

func installSystemUpdateUnits(ctx context.Context, dir string, local bool, systemctl func(context.Context, ...string) error) error {
	return installSystemUpdateUnitsWithOwner(ctx, dir, local, 0, 0, (*os.File).Chown, systemctl)
}

func installSystemUpdateUnitsWithOwner(ctx context.Context, dir string, local bool, uid, gid uint32, chown func(*os.File, int, int) error, systemctl func(context.Context, ...string) error) error {
	_, root := systemUpdateDirectories(local)
	timer := filepath.Join(dir, filepath.Base(root)+".timer")
	info, err := os.Lstat(timer)
	if errors.Is(err, os.ErrNotExist) {
		slog.Info("system update setup skipped because root collection is absent")
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("unsafe root collector timer")
	}
	name := systemUpdateName(local)
	pathUnit, serviceUnit := systemUpdateUnits(local)
	names := []string{name + ".service", name + ".path"}
	contents := []string{serviceUnit, pathUnit}
	changed := make([]bool, len(names))
	for i, unit := range names {
		path := filepath.Join(dir, unit)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			changed[i] = true
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsafe system update unit %s", unit)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		changed[i] = !bytes.Equal(data, []byte(contents[i])) || info.Mode().Perm() != 0644 || stat.Uid != uid || stat.Gid != gid
	}
	for i, unit := range names {
		if changed[i] {
			if err := writeSystemUpdateUnitWithChown(dir, unit, contents[i], int(uid), int(gid), chown); err != nil {
				return err
			}
		}
	}
	err = systemctl(ctx, "daemon-reload")
	if err == nil {
		err = systemctl(ctx, "enable", "--now", name+".path")
	}
	if err != nil {
		// Do not advertise a newly written path if setup could not activate it.
		if changed[1] {
			err = errors.Join(err, os.Remove(filepath.Join(dir, names[1])))
		}
		return err
	}
	slog.Info("system update path enabled", "unit", name+".path")
	return nil
}

func writeSystemUpdateUnit(dir, name, content string) error {
	return writeSystemUpdateUnitWithChown(dir, name, content, 0, 0, (*os.File).Chown)
}

func writeSystemUpdateUnitWithChown(dir, name, content string, uid, gid int, chown func(*os.File, int, int) error) error {
	f, err := os.CreateTemp(dir, ".404-probe-system-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(content)
	if err := errors.Join(writeErr, chown(f, uid, gid), f.Chmod(0644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}
