package benchmark

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

func TestBenchmarkLowMemAvailableAndBufferLimit(t *testing.T) {
	var result protocol.BenchmarkResult
	measureMemory(context.Background(), 128*mebibyte-1, &result, func(context.Context, int) *float64 {
		t.Fatal("memory copying must not run below 128 MiB MemAvailable")
		return nil
	})
	if result.MemGBPS != nil || !slices.Equal(result.Skipped, []string{"mem_low"}) {
		t.Fatalf("low mem result: %+v", result)
	}
	measureMemory(context.Background(), 128*mebibyte, &result, func(_ context.Context, size int) *float64 {
		if size*2 > 128*mebibyte/20 {
			t.Fatalf("the two %d-byte buffers exceed 5%% of MemAvailable", size)
		}
		value := 1.0
		return &value
	})
	if result.MemGBPS == nil {
		t.Fatal("exactly 128 MiB should permit a scaled copy")
	}
}

func TestBenchmarkDiskSkipReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errDiskSpace, "disk_space"}, {unix.ENOSPC, "disk_space"}, {unix.EINVAL, "direct_io_unsupported"},
		{unix.EOPNOTSUPP, "direct_io_unsupported"}, {unix.EIO, "disk_error"},
	} {
		if got := diskSkip(tc.err); got != tc.want {
			t.Fatalf("error %v: got %q, want %q", tc.err, got, tc.want)
		}
	}
	var result protocol.BenchmarkResult
	if value := diskLatency(&result, "disk_rand_read", nil, nil); value != nil || !slices.Contains(result.Skipped, "disk_rand_read_no_samples") {
		t.Fatalf("empty slice result %+v", result)
	}
	if value := diskRate(&result, "disk_seq_write", []time.Duration{time.Millisecond}, time.Second, unix.EIO); value != nil || !slices.Contains(result.Skipped, "disk_error") {
		t.Fatalf("I/O error result %+v", result)
	}
	_ = diskMissing(&result, "disk_seq_read", nil, errBenchmarkPriority)
	if !slices.Contains(result.Skipped, "priority_unavailable") {
		t.Fatalf("missing priority result %+v", result)
	}
}

func TestBenchmarkDiskTimeSliceUsesPartialSamples(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)
	count, elapsed, err := diskTimeSlice(context.Background(), 50*time.Millisecond, 4, func(index int) (int, error) {
		if index == 1 {
			<-blocked
		}
		return mebibyte, nil
	}, mebibyte)
	if errors.Is(err, errBenchmarkPriority) {
		t.Skip("benchmark requires permission to lower worker priorities")
	}
	if err != nil || len(count) != 1 {
		t.Fatalf("slice recorded %d completions, elapsed %v, error %v", len(count), elapsed, err)
	}
	var result protocol.BenchmarkResult
	value := diskRate(&result, "disk_seq_write", count, elapsed, nil)
	if value == nil || *value < 20 || *value > 22 || len(result.Skipped) != 0 {
		t.Fatalf("partial 1 MiB throughput %v skipped %v", value, result.Skipped)
	}
	median := diskLatency(&result, "disk_rand_read", []time.Duration{3 * time.Millisecond, 5 * time.Millisecond}, nil)
	if median == nil || *median != 4000 || len(result.Skipped) != 0 {
		t.Fatalf("partial latency %v skipped %v", median, result.Skipped)
	}
}
