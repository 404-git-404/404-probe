package benchmark

import (
	"io/fs"
	"os"
	"syscall"
)

func ownsBenchmarkTemporaryFile(info fs.FileInfo) bool {
	// The debug command may run in a shared temporary directory.
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
