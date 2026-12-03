//go:build !linux

package systemchecks

import (
	"context"
	"errors"

	"404-probe/internal/protocol"
)

const SystemUpdateDiskFault = "system-update-disk-fault"

func SystemUpdateCapability(bool) string { return protocol.SystemUpdateUnsupported }
func ReadSystemUpdateResult(bool) (*protocol.SystemUpdateResult, error) {
	return nil, errors.New("system updates require Debian Linux")
}
func WriteSystemUpdateRequest(string, protocol.SystemUpdateRequest) error {
	return errors.New("system updates require Debian Linux")
}
func RunSystemUpdate(context.Context, bool) error {
	return errors.New("system updates require Debian Linux")
}
func InstallSystemUpdateUnits(context.Context, bool) error {
	return errors.New("system updates require Debian Linux")
}
func StartSystemUpdateSetup(context.Context, bool, string) error {
	return errors.New("system updates require Debian Linux")
}
