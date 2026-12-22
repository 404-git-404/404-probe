package ha

import (
	"net"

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
