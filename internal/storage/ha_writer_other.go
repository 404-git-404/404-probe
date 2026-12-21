//go:build !linux

package storage

import "errors"

func lockDatabaseWriter(_ string, exclusive bool) (func() error, error) {
	if exclusive {
		return nil, errors.New("HA primary requires Linux")
	}
	return func() error { return nil }, nil
}
