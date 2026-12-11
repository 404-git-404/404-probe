package benchmark

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	diskTestBlocks         = 64
	randomDiskWorkers      = 16
	randomDiskDuration     = 2 * time.Second
	randomDiskPrepareLimit = 12 * time.Second
	randomDiskUnsupported  = "disk_rand_odirect_unsupported"
)

var errDiskSliceTimeout = errors.New("disk time slice expired before the first sample")

func diskSkip(err error) string {
	switch {
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return "disk_space"
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOSYS):
		return "direct_io_unsupported"
	default:
		return "disk_error"
	}
}

func addSkip(result *protocol.BenchmarkResult, reason string) {
	for _, existing := range result.Skipped {
		if existing == reason {
			return
		}
	}
	result.Skipped = append(result.Skipped, reason)
}

func measureDisk(ctx context.Context, dir string, result *protocol.BenchmarkResult) {
	if err := CleanupTemporaryFiles(dir, false); err != nil {
		addSkip(result, diskSkip(err))
		return
	}
	if ctx.Err() != nil {
		return
	}
	free, memoryFS, err := diskAvailable(dir)
	switch {
	case err != nil:
		addSkip(result, diskSkip(err))
		return
	case free < 1<<30:
		addSkip(result, "disk_space")
		if memoryFS {
			addSkip(result, randomDiskUnsupported)
		}
		return
	case memoryFS:
		addSkip(result, "direct_io_unsupported")
		addSkip(result, randomDiskUnsupported)
		return
	}
	rng := randomData()
	pattern := blockio.Aligned(mebibyte)
	for i := range pattern {
		pattern[i] = byte(rng.Uint32())
	}
	measureSequentialDisk(ctx, dir, pattern, result)
	if ctx.Err() != nil {
		addSkip(result, "timeout")
		return
	}
	if size := randomDiskTestSize(free); size > 0 {
		measureRandomDisk(ctx, dir, pattern, size, result)
	} else {
		addSkip(result, "disk_space")
	}
}

func diskAvailable(dir string) (uint64, bool, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, false, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), stat.Type == unix.TMPFS_MAGIC || stat.Type == unix.RAMFS_MAGIC, nil
}

func randomDiskTestSize(available uint64) uint64 {
	size := min(256*mebibyte, available/20) / blockio.Alignment * blockio.Alignment
	if size < 64*mebibyte {
		return 0
	}
	return size
}

func measureSequentialDisk(ctx context.Context, dir string, pattern []byte, result *protocol.BenchmarkResult) {
	file, err := openDiskTest(dir)
	if err != nil {
		addSkip(result, diskSkip(err))
		return
	}
	defer closeDiskTest(file)
	writes, elapsed, err := diskTimeSlice(ctx, time.Second, diskTestBlocks, func(index int) error {
		return diskBlock(file.WriteAt, pattern, int64(index*mebibyte))
	})
	result.DiskSeqWriteMBPS = diskRate(result, "disk_seq_write", writes, elapsed, err)

	readBuffer := blockio.Aligned(mebibyte)
	reads, elapsed, err := diskTimeSlice(ctx, 500*time.Millisecond, writes, func(index int) error {
		return diskBlock(file.ReadAt, readBuffer, int64(index*mebibyte))
	})
	result.DiskSeqReadMBPS = diskRate(result, "disk_seq_read", reads, elapsed, err)
}

func measureRandomDisk(ctx context.Context, dir string, pattern []byte, size uint64, result *protocol.BenchmarkResult) {
	file, err := openDiskTest(dir)
	if err != nil {
		addRandomDiskSkip(result, err)
		return
	}
	defer closeDiskTest(file)

	writesNeeded := int((size + mebibyte - 1) / mebibyte)
	writes, _, err := diskTimeSlice(ctx, randomDiskPrepareLimit, writesNeeded, func(index int) error {
		offset := index * mebibyte
		chunk := pattern[:min(mebibyte, int(size)-offset)]
		return diskBlock(file.WriteAt, chunk, int64(offset))
	})
	if err != nil && !errors.Is(err, errDiskSliceTimeout) {
		addRandomDiskSkip(result, err)
		return
	}
	if writes != writesNeeded {
		addSkip(result, "disk_rand_read_timeout")
		addSkip(result, "disk_rand_write_timeout")
		return
	}

	result.DiskTestBytes = size
	blocks := int(size / blockio.Alignment)
	read, drained, readErr := randomDiskTimeSlice(ctx, randomDiskDuration, blocks, nil, file.ReadAt)
	if diskSkip(readErr) == "direct_io_unsupported" {
		addSkip(result, randomDiskUnsupported)
		return
	}
	var written uint64
	var writeErr error
	if drained && ctx.Err() == nil {
		written, _, writeErr = randomDiskTimeSlice(ctx, randomDiskDuration, blocks, pattern[:blockio.Alignment], file.WriteAt)
	} else {
		writeErr = errDiskSliceTimeout
	}
	if diskSkip(writeErr) == "direct_io_unsupported" {
		addSkip(result, randomDiskUnsupported)
		return
	}
	result.DiskRandReadMBPS, result.DiskRandReadIOPS = randomDiskRates(result, "disk_rand_read", read, readErr)
	result.DiskRandWriteMBPS, result.DiskRandWriteIOPS = randomDiskRates(result, "disk_rand_write", written, writeErr)
}

func addRandomDiskSkip(result *protocol.BenchmarkResult, err error) {
	switch {
	case errors.Is(err, errBenchmarkPriority):
		addSkip(result, "priority_unavailable")
	case diskSkip(err) == "direct_io_unsupported":
		addSkip(result, randomDiskUnsupported)
	default:
		addSkip(result, diskSkip(err))
	}
}

func randomDiskRates(result *protocol.BenchmarkResult, subject string, count uint64, err error) (mbps, iops *float64) {
	if err != nil && !errors.Is(err, errDiskSliceTimeout) {
		addRandomDiskSkip(result, err)
		return nil, nil
	}
	if count == 0 {
		reason := subject + "_no_data"
		if errors.Is(err, errDiskSliceTimeout) {
			reason = subject + "_timeout"
		}
		addSkip(result, reason)
		return nil, nil
	}
	rate := float64(count) / randomDiskDuration.Seconds()
	bandwidth := rate * blockio.Alignment / 1e6
	return &bandwidth, &rate
}

func randomDiskTimeSlice(parent context.Context, duration time.Duration, blocks int, pattern []byte, operation func([]byte, int64) (int, error)) (uint64, bool, error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var ready, done sync.WaitGroup
	ready.Add(randomDiskWorkers)
	done.Add(randomDiskWorkers)
	start := make(chan struct{})
	var deadline time.Time
	var counts [randomDiskWorkers]atomic.Uint64
	for worker := range randomDiskWorkers {
		go func() {
			defer done.Done()
			if !lowerThreadPriority() {
				cancel(errBenchmarkPriority)
				ready.Done()
				return
			}
			buffer := blockio.Aligned(blockio.Alignment)
			copy(buffer, pattern)
			rng := rand.New(rand.NewPCG(404, uint64(worker)))
			ready.Done()
			<-start
			for ctx.Err() == nil && time.Now().Before(deadline) {
				err := diskBlock(operation, buffer, int64(rng.IntN(blocks))*blockio.Alignment)
				if !time.Now().Before(deadline) || ctx.Err() != nil {
					return
				}
				if err != nil {
					cancel(err)
					return
				}
				counts[worker].Add(1)
			}
		}()
	}
	ready.Wait()
	deadline = time.Now().Add(duration)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	close(start)
	finished := make(chan struct{})
	go func() {
		done.Wait()
		close(finished)
	}()
	drained := false
	select {
	case <-finished:
		drained = true
	case <-timer.C:
	case <-ctx.Done():
	}
	if !drained {
		// Wait briefly for in-flight calls before reusing the file for writes.
		grace := time.NewTimer(250 * time.Millisecond)
		defer grace.Stop()
		select {
		case <-finished:
			drained = true
		case <-grace.C:
		case <-parent.Done():
		}
	}
	var count uint64
	for i := range counts {
		count += counts[i].Load()
	}
	err := context.Cause(ctx)
	if err == nil && count == 0 {
		err = errDiskSliceTimeout
	}
	return count, drained, err
}

func openDiskTest(dir string) (*os.File, error) {
	tmp, err := os.CreateTemp(dir, diskTemporaryPrefix+"*")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	const flags = unix.O_RDWR | unix.O_DIRECT | unix.O_CLOEXEC | unix.O_NOFOLLOW
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return nil, err
	}
	// Release the directory entry before storage I/O so cancellation leaves no file.
	if err := os.Remove(path); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func closeDiskTest(files ...*os.File) {
	// File methods retain the underlying descriptor while a syscall is in flight.
	// Closing asynchronously keeps a stalled kernel I/O from delaying the result.
	go func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
}

func diskBlock(operation func([]byte, int64) (int, error), buffer []byte, offset int64) error {
	n, err := operation(buffer, offset)
	if err == nil && n != len(buffer) {
		return io.ErrUnexpectedEOF
	}
	return err
}

type diskCompletion struct {
	finished time.Time
	err      error
}

func diskTimeSlice(ctx context.Context, duration time.Duration, count int, operation func(int) error) (int, time.Duration, error) {
	if count == 0 {
		return 0, 0, nil
	}
	started := time.Now()
	parent := ctx
	sliceEnd := started.Add(duration)
	ctx, cancel := context.WithDeadline(ctx, sliceEnd)
	defer cancel()
	deadline, _ := ctx.Deadline()
	completed := make(chan diskCompletion, count)
	go func() {
		defer close(completed)
		if !lowerThreadPriority() {
			completed <- diskCompletion{finished: time.Now(), err: errBenchmarkPriority}
			return
		}
		for i := 0; i < count && ctx.Err() == nil; i++ {
			err := operation(i)
			completed <- diskCompletion{time.Now(), err}
			if err != nil {
				return
			}
		}
	}()
	var samples int
	var elapsed time.Duration
	expired := func() (int, time.Duration, error) {
		if samples == 0 && deadline.Equal(sliceEnd) && parent.Err() == nil && !time.Now().Before(sliceEnd) {
			return samples, duration, errDiskSliceTimeout
		}
		return samples, deadline.Sub(started), nil
	}
	for samples < count {
		var sample diskCompletion
		var ok bool
		select {
		case sample, ok = <-completed:
		case <-ctx.Done():
			select {
			case sample, ok = <-completed:
			default:
				return expired()
			}
		}
		if !ok || !sample.finished.Before(deadline) {
			return expired()
		}
		if sample.err != nil {
			return samples, sample.finished.Sub(started), sample.err
		}
		elapsed = sample.finished.Sub(started)
		samples++
	}
	return samples, elapsed, nil
}

func diskMissing(result *protocol.BenchmarkResult, subject string, samples int, err error) bool {
	if errors.Is(err, errBenchmarkPriority) {
		addSkip(result, "priority_unavailable")
	} else if err != nil {
		addSkip(result, diskSkip(err))
	} else if samples == 0 {
		addSkip(result, subject+"_no_samples")
	} else {
		return false
	}
	return true
}

func diskRate(result *protocol.BenchmarkResult, subject string, samples int, elapsed time.Duration, err error) *float64 {
	if errors.Is(err, errDiskSliceTimeout) {
		err = nil
	}
	if diskMissing(result, subject, samples, err) {
		return nil
	}
	rate := float64(samples*mebibyte) / elapsed.Seconds() / 1e6
	return &rate
}
