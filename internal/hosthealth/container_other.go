//go:build !linux

package hosthealth

func InContainer() bool { return false }
