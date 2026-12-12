//go:build !linux

package backup

func withRestoreStageLock(_ string, update func() error) error {
	return update()
}
