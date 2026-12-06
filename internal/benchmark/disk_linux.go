package benchmark

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const diskTestBlocks = 64

var (
	errDiskSpace        = errors.New("less than one GiB free")
	errDiskSliceTimeout = errors.New("disk time slice expired before the first sample")
)

func diskSkip(err error) string {
	switch {
	case errors.Is(err, errDiskSpace), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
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
	file, syncFile, err := openDiskTest(dir)
	if err != nil {
		addSkip(result, diskSkip(err))
		return
	}
	defer closeDiskTest(file, syncFile)
	rng := randomData()
	pattern := blockio.Aligned(mebibyte)
	for i := range pattern {
		pattern[i] = byte(rng.Uint32())
	}
	writes, elapsed, err := diskTimeSlice(ctx, time.Second, diskTestBlocks, func(index int) (int, error) {
		return file.WriteAt(pattern, int64(index*mebibyte))
	}, len(pattern))
	result.DiskSeqWriteMBPS = diskRate(result, "disk_seq_write", writes, elapsed, err)

	readBuffer := blockio.Aligned(mebibyte)
	reads, elapsed, err := diskTimeSlice(ctx, 500*time.Millisecond, len(writes), func(index int) (int, error) {
		return file.ReadAt(readBuffer, int64(index*mebibyte))
	}, len(readBuffer))
	result.DiskSeqReadMBPS = diskRate(result, "disk_seq_read", reads, elapsed, err)

	blocks := len(writes) * (mebibyte / blockio.Alignment)
	// A temporary file with no written blocks has no disk-backed data to sample.
	readCount := 256
	if blocks == 0 {
		readCount = 0
	}
	read4K := blockio.Aligned(blockio.Alignment)
	readRNG := randomData()
	randomReads, _, err := diskTimeSlice(ctx, 750*time.Millisecond, readCount, func(_ int) (int, error) {
		return file.ReadAt(read4K, int64(readRNG.IntN(blocks)*len(read4K)))
	}, len(read4K))
	result.DiskRandReadUS = diskLatency(result, "disk_rand_read", randomReads, err)
	if result.DiskRandReadUS != nil {
		result.DiskRandReadP90US = diskP90(randomReads)
	}

	writeRNG := randomData()
	write4K := pattern[:blockio.Alignment]
	randomWrites, _, err := diskTimeSlice(ctx, 750*time.Millisecond, 128, func(_ int) (int, error) {
		return syncFile.WriteAt(write4K, int64(writeRNG.IntN(diskTestBlocks*mebibyte/len(write4K))*len(write4K)))
	}, len(write4K))
	result.DiskRandWriteUS = diskLatency(result, "disk_rand_write", randomWrites, err)
	if result.DiskRandWriteUS != nil {
		result.DiskRandWriteP90US = diskP90(randomWrites)
	}
}

func diskP90(samples []time.Duration) *float64 {
	slices.Sort(samples)
	nearestRank := (9*len(samples) + 9) / 10
	value := max(float64(samples[nearestRank-1])/float64(time.Microsecond), 0.001)
	return &value
}

func openDiskTest(dir string) (*os.File, *os.File, error) {
	if err := CleanupTemporaryFiles(dir, false); err != nil {
		return nil, nil, err
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return nil, nil, err
	}
	if uint64(stat.Bavail)*uint64(stat.Bsize) < 1<<30 {
		return nil, nil, errDiskSpace
	}
	if stat.Type == unix.TMPFS_MAGIC || stat.Type == unix.RAMFS_MAGIC {
		return nil, nil, unix.EOPNOTSUPP
	}
	tmp, err := os.CreateTemp(dir, diskTemporaryPrefix+"*")
	if err != nil {
		return nil, nil, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if err := tmp.Close(); err != nil {
		return nil, nil, err
	}
	const flags = unix.O_RDWR | unix.O_DIRECT | unix.O_CLOEXEC | unix.O_NOFOLLOW
	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return nil, nil, err
	}
	syncFD, err := unix.Open(path, flags|unix.O_DSYNC, 0)
	if err == nil {
		// Release the directory entry before storage I/O so cancellation leaves no file.
		err = os.Remove(path)
		if err != nil {
			_ = unix.Close(syncFD)
		}
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	return os.NewFile(uintptr(fd), path), os.NewFile(uintptr(syncFD), path), nil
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

type diskCompletion struct {
	finished time.Time
	latency  time.Duration
	err      error
}

func diskTimeSlice(ctx context.Context, duration time.Duration, count int, operation func(int) (int, error), size int) ([]time.Duration, time.Duration, error) {
	if count == 0 {
		return nil, 0, nil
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
			before := time.Now()
			n, err := operation(i)
			end := time.Now()
			if err == nil && n != size {
				err = io.ErrUnexpectedEOF
			}
			completed <- diskCompletion{end, end.Sub(before), err}
			if err != nil {
				return
			}
		}
	}()
	samples := make([]time.Duration, 0, count)
	var elapsed time.Duration
	expired := func() ([]time.Duration, time.Duration, error) {
		if len(samples) == 0 && deadline.Equal(sliceEnd) && parent.Err() == nil && !time.Now().Before(sliceEnd) {
			return samples, duration, errDiskSliceTimeout
		}
		return samples, deadline.Sub(started), nil
	}
	for len(samples) < count {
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
		samples = append(samples, sample.latency)
	}
	return samples, elapsed, nil
}

func diskMissing(result *protocol.BenchmarkResult, subject string, samples []time.Duration, err error) bool {
	if errors.Is(err, errBenchmarkPriority) {
		addSkip(result, "priority_unavailable")
	} else if err != nil {
		addSkip(result, diskSkip(err))
	} else if len(samples) == 0 {
		addSkip(result, subject+"_no_samples")
	} else {
		return false
	}
	return true
}

func diskRate(result *protocol.BenchmarkResult, subject string, samples []time.Duration, elapsed time.Duration, err error) *float64 {
	if errors.Is(err, errDiskSliceTimeout) {
		err = nil
	}
	if diskMissing(result, subject, samples, err) {
		return nil
	}
	rate := float64(len(samples)*mebibyte) / elapsed.Seconds() / 1e6
	return &rate
}

func diskLatency(result *protocol.BenchmarkResult, subject string, samples []time.Duration, err error) *float64 {
	switch {
	case errors.Is(err, errDiskSliceTimeout):
		addSkip(result, subject+"_timeout")
		return nil
	case err == nil && len(samples) == 0:
		addSkip(result, subject+"_no_data")
		return nil
	}
	if diskMissing(result, subject, samples, err) {
		return nil
	}
	value := blockio.MedianMicroseconds(samples)
	return &value
}
