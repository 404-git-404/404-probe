package backup

import (
	"context"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func installedRestoreSupported(ctx context.Context) bool {
	for _, path := range []string{
		"/etc/systemd/system/404-probe-server-restore.path",
		"/etc/systemd/system/404-probe-server-restore.service",
	} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0644 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return false
		}
	}
	return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "404-probe-server-restore.path").Run() == nil
}

func restoreSpace(dir string, needed int64) error {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return err
	}
	if stat.Bsize <= 0 || stat.Bavail < uint64((needed+stat.Bsize-1)/stat.Bsize) {
		return ErrRestoreLowSpace
	}
	return nil
}
