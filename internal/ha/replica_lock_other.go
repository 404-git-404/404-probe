//go:build !linux

package ha

import (
	"errors"
	"os"
)

func fileIdentity(os.FileInfo) [3]uint64 { return [3]uint64{} }

func lockReplica(string) (func() error, error) {
	return nil, errors.New("HA standby requires Linux")
}
