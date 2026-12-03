package benchmark

import (
	"context"
	"slices"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestBenchmarkHardDeadline(t *testing.T) {
	if HardLimit != 20*time.Second {
		t.Fatalf("hard limit is %v", HardLimit)
	}
	blocked := make(chan struct{})
	defer close(blocked)
	result := runBounded(context.Background(), 20*time.Millisecond, t.TempDir(), "manual", false,
		func(_ context.Context, _ string, result protocol.BenchmarkResult) protocol.BenchmarkResult {
			<-blocked
			return result
		})
	if !slices.Equal(result.Skipped, []string{"timeout"}) || result.DurationMS > 20 || result.Validate() != nil {
		t.Fatalf("hard deadline result: %+v", result)
	}
}
