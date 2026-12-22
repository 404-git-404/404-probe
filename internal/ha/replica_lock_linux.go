package ha

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func fileIdentity(info os.FileInfo) [3]uint64 {
	stat := info.Sys().(*syscall.Stat_t)
	return [3]uint64{uint64(stat.Dev), stat.Ino, uint64(stat.Ctim.Nano())}
}

func lockReplica(path string) (func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, errors.Join(errors.New("cannot lock HA replica directory"), err)
	}
	return f.Close, nil
}
