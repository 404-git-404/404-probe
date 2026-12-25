package ha

import (
	"errors"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func peerUID(conn net.Conn) (int, error) {
	sock, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return -1, err
	}
	var uid int
	var readErr error
	err = sock.Control(func(fd uintptr) {
		var cred *unix.Ucred
		cred, readErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if readErr == nil {
			uid = int(cred.Uid)
		}
	})
	if err != nil {
		return -1, err
	}
	return uid, readErr
}

func ensureRuntimeDir(path string, ownerUID int) error {
	if err := os.Mkdir(path, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("主备运行目录不是真实目录")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("无法检查主备运行目录属主")
	}
	euid := os.Geteuid()
	allowed := int(stat.Uid) == 0 || int(stat.Uid) == euid || (ownerUID > 0 && int(stat.Uid) == ownerUID)
	if !allowed {
		return errors.New("主备运行目录属主不安全")
	}
	if ownerUID > 0 && euid == 0 && int(stat.Uid) != ownerUID {
		if err := os.Chown(path, ownerUID, -1); err != nil {
			return err
		}
	}
	return os.Chmod(path, 0755)
}
