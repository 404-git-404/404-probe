//go:build !linux

package benchmark

import (
	"context"

	"404-probe/internal/protocol"
)

func Supported() bool { return false }

func measure(_ context.Context, _ string, result protocol.BenchmarkResult) protocol.BenchmarkResult {
	result.Skipped = []string{"unsupported"}
	return result
}

func VisibleCores() int { return 1 }
