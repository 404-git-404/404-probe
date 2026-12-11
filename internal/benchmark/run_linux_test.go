package benchmark

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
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
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	measureDisk(ctx, dir, &protocol.BenchmarkResult{})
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
	measureMemory(context.Background(), 128*mebibyte-1, 4, &result, func(context.Context, int, int, *atomic.Bool) *float64 {
		t.Fatal("memory copying must not run below 128 MiB MemAvailable")
		return nil
	})
	if result.MemGBPS != nil || !slices.Equal(result.Skipped, []string{"mem_low"}) {
		t.Fatalf("low mem result: %+v", result)
	}
	measureMemory(context.Background(), 128*mebibyte, 4, &result, func(_ context.Context, size, workers int, _ *atomic.Bool) *float64 {
		if size*2 != 32*mebibyte || workers != 4 {
			t.Fatalf("the two %d-byte buffers should use 25%% of MemAvailable and be split between four workers, got %d", size, workers)
		}
		value := 1.0
		return &value
	})
	if result.MemGBPS == nil || result.MemBufferBytes != 32*mebibyte || result.MemThreads != 4 {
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

func TestRandomDiskTestSize(t *testing.T) {
	for _, tc := range []struct{ available, want uint64 }{
		{0, 0},
		{20*64*mebibyte - 1, 0},
		{20*64*mebibyte + 19, 64 * mebibyte},
		{20 * (100*mebibyte + blockio.Alignment + 7), 100*mebibyte + blockio.Alignment},
		{20 * 256 * mebibyte, 256 * mebibyte},
		{1 << 40, 256 * mebibyte},
	} {
		if got := randomDiskTestSize(tc.available); got != tc.want {
			t.Errorf("available %d: size %d, want %d", tc.available, got, tc.want)
		}
	}
}

func TestBenchmarkDiskSkipReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{unix.EDQUOT, "disk_space"}, {unix.ENOSPC, "disk_space"}, {unix.EINVAL, "direct_io_unsupported"},
		{unix.EOPNOTSUPP, "direct_io_unsupported"}, {unix.EIO, "disk_error"},
	} {
		if got := diskSkip(tc.err); got != tc.want {
			t.Fatalf("error %v: got %q, want %q", tc.err, got, tc.want)
		}
	}
	var result protocol.BenchmarkResult
	if value, iops := randomDiskRates(&result, "disk_rand_read", 0, nil); value != nil || iops != nil || !slices.Contains(result.Skipped, "disk_rand_read_no_data") {
		t.Fatalf("empty slice result %+v", result)
	}
	if value := diskRate(&result, "disk_seq_write", 1, time.Second, unix.EIO); value != nil || !slices.Contains(result.Skipped, "disk_error") {
		t.Fatalf("I/O error result %+v", result)
	}
	_ = diskMissing(&result, "disk_seq_read", 0, errBenchmarkPriority)
	if !slices.Contains(result.Skipped, "priority_unavailable") {
		t.Fatalf("missing priority result %+v", result)
	}
}

func TestBenchmarkRandomDiskStartsSixteenRequestsAndBoundsTimeout(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)
	var pending atomic.Int32
	op := func(buffer []byte, offset int64) (int, error) {
		if len(buffer) != blockio.Alignment || offset%blockio.Alignment != 0 || offset < 0 || offset >= 100*blockio.Alignment {
			return 0, unix.EINVAL
		}
		pending.Add(1)
		<-blocked
		return len(buffer), nil
	}
	result := protocol.BenchmarkResult{}
	count, drained, err := randomDiskTimeSlice(t.Context(), 100*time.Millisecond, 100, nil, op)
	if errors.Is(err, errBenchmarkPriority) {
		t.Skip("benchmark requires permission to lower worker priorities")
	}
	mbps, iops := randomDiskRates(&result, "disk_rand_write", count, err)
	if pending.Load() != 16 || drained || count != 0 || !errors.Is(err, errDiskSliceTimeout) ||
		mbps != nil || iops != nil || !slices.Equal(result.Skipped, []string{"disk_rand_write_timeout"}) {
		t.Fatalf("requests=%d drained=%t count=%d err=%v reasons=%v", pending.Load(), drained, count, err, result.Skipped)
	}
}

func TestBenchmarkDiskTimeSliceUsesPartialSamples(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)
	count, elapsed, err := diskTimeSlice(context.Background(), 50*time.Millisecond, 4, func(index int) error {
		if index == 1 {
			<-blocked
		}
		return nil
	})
	if errors.Is(err, errBenchmarkPriority) {
		t.Skip("benchmark requires permission to lower worker priorities")
	}
	if err != nil || count != 1 {
		t.Fatalf("slice recorded %d completions, elapsed %v, error %v", count, elapsed, err)
	}
	var result protocol.BenchmarkResult
	value := diskRate(&result, "disk_seq_write", count, elapsed, nil)
	if value == nil || *value < 20 || *value > 22 || len(result.Skipped) != 0 {
		t.Fatalf("partial 1 MiB throughput %v skipped %v", value, result.Skipped)
	}
	mbps, iops := randomDiskRates(&result, "disk_rand_read", 2000, nil)
	if mbps == nil || *mbps != 4.096 || iops == nil || *iops != 1000 || len(result.Skipped) != 0 {
		t.Fatalf("random read MB/s=%v IOPS=%v skipped %v", mbps, iops, result.Skipped)
	}
}
