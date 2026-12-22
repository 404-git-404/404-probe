//go:build !linux

package ha

import (
	"errors"
	"net"
)

func peerUID(net.Conn) (int, error) { return -1, errors.New("主备控制需要 Linux Unix socket") }
