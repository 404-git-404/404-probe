//go:build !linux

package ha

import (
	"errors"
	"net"
	"os"
)

func peerUID(net.Conn) (int, error) { return -1, errors.New("主备控制需要 Linux Unix socket") }

func ensureRuntimeDir(path string, _ int) error {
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
	return os.Chmod(path, 0755)
}
