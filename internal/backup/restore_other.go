//go:build !linux

package backup

import "context"

func installedRestoreSupported(context.Context) bool { return false }
func restoreSpace(string, int64) error               { return ErrRestoreUnsupported }
