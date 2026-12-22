//go:build linux

package systemchecks

import "os"

func openAptHistoryFile(path string, maxSize int64) (*os.File, int64, error) {
	return openRegular(path, maxSize)
}
