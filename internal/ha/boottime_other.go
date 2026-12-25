//go:build !linux

package ha

import (
	"errors"
	"time"
)

func bootTime() (time.Duration, error) {
	return 0, errors.New("主备模式需要 Linux CLOCK_BOOTTIME")
}

func readBootInstance() (string, error) {
	return "", errors.New("主备模式需要 Linux")
}
