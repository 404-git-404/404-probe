//go:build unix

package nearby

import (
	"errors"
	"os"
	"syscall"
)

var errBusy = errors.New("另一个 ha nearby 命令正在运行，等它结束再试")

// lock takes a lock file of the nearby commands; wait queues for it.
func (e *Env) lock(name string, wait bool) (func(), error) {
	if err := os.MkdirAll(e.at(cacheDir), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(e.at(cacheDir+"/"+name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(file.Fd()), how); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errBusy
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func sameOwner(info os.FileInfo, gid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && int(stat.Gid) == gid
}
