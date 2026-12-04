//go:build !linux

package benchmark

import (
	"context"
	"io/fs"

	"404-probe/internal/protocol"
)

func Supported() bool { return false }

func measure(_ context.Context, _ string, result protocol.BenchmarkResult) protocol.BenchmarkResult {
	result.Skipped = []string{"unsupported"}
	return result
}

func VisibleCores() int { return 1 }

func ownsBenchmarkTemporaryFile(fs.FileInfo) bool { return true }
