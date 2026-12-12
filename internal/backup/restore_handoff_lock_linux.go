package backup

import (
	"os"

	"golang.org/x/sys/unix"
)

// LockRestoreHandoffDir serializes short request/result file updates with
// the privileged helper. The caller retains ownership of the directory.
func LockRestoreHandoffDir(stage *os.File) (func(), error) {
	fd := int(stage.Fd())
	for {
		err := unix.Flock(fd, unix.LOCK_EX)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		return func() { _ = unix.Flock(fd, unix.LOCK_UN) }, nil
	}
}

func withRestoreStageLock(stage string, update func() error) error {
	fd, err := unix.Open(stage, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), stage)
	defer dir.Close()
	unlock, err := LockRestoreHandoffDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return update()
}
