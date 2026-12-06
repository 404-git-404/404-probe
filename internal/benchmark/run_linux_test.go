package benchmark

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

func TestDiskBenchmarkRemovesOnlyStaleDiskFilesBeforeMeasurement(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{".benchmark-stale", ".benchmark-state-pending", "benchmark.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, ".benchmark-link")
	if err := os.Symlink("benchmark.json", link); err != nil {
		t.Fatal(err)
	}
	if f, syncFile, err := openDiskTest(dir); err == nil {
		f.Close()
		syncFile.Close()
	}
	if _, err := os.Stat(filepath.Join(dir, ".benchmark-stale")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old disk scratch file: %v", err)
	}
	for _, name := range []string{".benchmark-state-pending", ".benchmark-link", "benchmark.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("kept path %q: %v", name, err)
		}
	}
}

type cancelAfterFirstCopy struct {
	context.Context
	checked bool
}

func (c *cancelAfterFirstCopy) Err() error {
	if c.checked {
		return context.Canceled
	}
	c.checked = true
	return nil
}

func TestBenchmarkMemoryWarmsBothBuffersAndCountsPartialPass(t *testing.T) {
	src, dst := memoryBuffers(5 * mebibyte)
	for i := 0; i < len(src); i += os.Getpagesize() {
		if src[i] == 0 || dst[i] == 0 {
			t.Fatalf("untouched source or destination page at %d", i)
		}
	}
	src[0], src[memoryCopySize] = 2, 2
	ctx := &cancelAfterFirstCopy{Context: context.Background()}
	if bytes := memoryCopyWindow(ctx, src, dst, time.Now().Add(time.Second)); bytes != memoryCopySize || dst[0] != 2 || dst[memoryCopySize] != 1 {
		t.Fatalf("partial pass copied %d bytes, destination markers %d / %d", bytes, dst[0], dst[memoryCopySize])
	}
}

func BenchmarkCPUWorkChunks(b *testing.B) {
	for name, prepare := range map[string]func() func(){"flate": flateWork, "sort": func() func() { return sortWork(sortChunkSize) }, "matrix": matrixWork, "aes_gcm": aesGCMWork, "sha256": sha256Work} {
		b.Run(name, func(b *testing.B) {
			work := prepare()
			for b.Loop() {
				work()
			}
		})
	}
}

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
		if size*2 != 32*mebibyte {
			t.Fatalf("the two %d-byte buffers should use 25%% of MemAvailable", size)
		}
		value := 1.0
		return &value
	})
	if result.MemGBPS == nil || result.MemBufferBytes != 32*mebibyte {
		t.Fatal("exactly 128 MiB should permit a scaled copy")
	}
}

func TestSortElementsStaysWithinWorkerBudget(t *testing.T) {
	if got := sortElements(20, 8<<30); got != sortChunkSize {
		t.Fatalf("full array has %d elements", got)
	}
	const available = 64 << 20
	for _, workers := range []int{1, 20, 256} {
		got := sortElements(workers, available)
		size := got * workers * (strconv.IntSize / 8)
		if got > sortChunkSize || size > available/4 {
			t.Fatalf("%d workers allocate %d bytes", workers, size)
		}
	}
}

func TestDiskLatencyP90NearestRank(t *testing.T) {
	samples := []time.Duration{10, 1, 2, 9, 3, 8, 4, 7, 5, 6}
	for i := range samples {
		samples[i] *= time.Microsecond
	}
	if p90 := diskP90(samples); *p90 != 9 {
		t.Fatalf("P90 = %v, want 9 microseconds", *p90)
	}
	if p90 := diskP90([]time.Duration{0}); *p90 != .001 {
		t.Fatalf("zero sample P90 = %v", *p90)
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
	if value := diskLatency(&result, "disk_rand_read", nil, nil); value != nil || !slices.Contains(result.Skipped, "disk_rand_read_no_data") {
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

func TestBenchmarkRandomDiskTimeoutRequiresAnExpiredSlice(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)
	op := func(int) (int, error) {
		<-blocked
		return blockio.Alignment, nil
	}
	result := protocol.BenchmarkResult{}
	samples, _, err := diskTimeSlice(t.Context(), 40*time.Millisecond, 1, op, blockio.Alignment)
	if errors.Is(err, errBenchmarkPriority) {
		t.Skip("benchmark requires permission to lower worker priorities")
	}
	if !errors.Is(err, errDiskSliceTimeout) || diskLatency(&result, "disk_rand_write", samples, err) != nil ||
		!slices.Equal(result.Skipped, []string{"disk_rand_write_timeout"}) {
		t.Fatalf("local slice: err=%v samples=%v reasons=%v", err, samples, result.Skipped)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	samples, _, err = diskTimeSlice(ctx, time.Second, 1, op, blockio.Alignment)
	if err != nil || len(samples) != 0 {
		t.Fatalf("parent deadline: err=%v samples=%v", err, samples)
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
