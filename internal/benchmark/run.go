package benchmark

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"404-probe/internal/hosthealth"
	"404-probe/internal/protocol"
)

const HardLimit = protocol.BenchmarkMaxDurationMS * time.Millisecond
const ManualCooldown = time.Hour

func Run(ctx context.Context, stateDir, trigger string, highLoad bool) protocol.BenchmarkResult {
	return runBounded(ctx, HardLimit, stateDir, trigger, highLoad, measure)
}

func runBounded(ctx context.Context, limit time.Duration, stateDir, trigger string, highLoad bool, measure func(context.Context, string, protocol.BenchmarkResult) protocol.BenchmarkResult) protocol.BenchmarkResult {
	start := time.Now()
	base := protocol.BenchmarkResult{
		Format: protocol.BenchmarkFormat,
		RunID:  hex.EncodeToString(randBytes()), MeasuredAt: start.UnixMilli(), Trigger: trigger,
		Container: hosthealth.InContainer(), HighLoad: highLoad, Skipped: []string{},
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	ready := make(chan protocol.BenchmarkResult, 1)
	go func() { ready <- measure(ctx, stateDir, base) }()
	result := base
	select {
	case result = <-ready:
	case <-ctx.Done():
		result.Skipped = []string{"timeout"}
	}
	result.DurationMS = min(time.Since(start), limit).Milliseconds()
	return result
}

func randBytes() []byte {
	var data [16]byte
	rand.Read(data[:])
	return data[:]
}
