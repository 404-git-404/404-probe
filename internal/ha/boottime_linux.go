package ha

import (
	"errors"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func bootTime() (time.Duration, error) {
	var stamp unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &stamp)
	return time.Duration(stamp.Nano()), err
}

// readBootInstance changes on every reboot and every container start.
func readBootInstance() (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	stat, err := os.ReadFile("/proc/1/stat")
	if err != nil {
		return "", err
	}
	// The process name may contain spaces; fields follow the last parenthesis.
	_, rest, ok := strings.Cut(string(stat), ") ")
	for ok && strings.Contains(rest, ") ") {
		_, rest, ok = strings.Cut(rest, ") ")
	}
	fields := strings.Fields(rest)
	if !ok || len(fields) < 20 {
		return "", errors.New("无法读取启动实例")
	}
	return strings.TrimSpace(string(boot)) + "/" + fields[19], nil
}
