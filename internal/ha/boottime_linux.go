package ha

import (
	"time"

	"golang.org/x/sys/unix"
)

func bootTime() (time.Duration, error) {
	var stamp unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &stamp)
	return time.Duration(stamp.Nano()), err
}
