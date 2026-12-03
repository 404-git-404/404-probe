package systemchecks

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	diskMediaFile         = "disk-media.json"
	diskMediaInterval     = 7 * 24 * time.Hour
	diskMediaCacheVersion = 1
	diskMediaTimeout      = 1500 * time.Millisecond
	diskMediaFarReads     = 64
	diskMediaSeqReads     = 32
)

type mediaDevice struct {
	name   string
	blocks int64
}

type diskMediaCacheEntry struct {
	Version     int                     `json:"version"`
	AttemptedAt int64                   `json:"attempted_at"`
	Probe       protocol.DiskMediaProbe `json:"probe"`
}

func mediaDevices(sysPath string) ([]mediaDevice, error) {
	entries, err := os.ReadDir(sysPath)
	if err != nil {
		return nil, err
	}
	var devices []mediaDevice
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "zram") {
			continue
		}
		path := filepath.Join(sysPath, name)
		if info, err := os.Stat(filepath.Join(path, "device")); err != nil || !info.IsDir() {
			continue
		}
		rawSectors, _ := os.ReadFile(filepath.Join(path, "size"))
		sectors, err := strconv.ParseInt(strings.TrimSpace(string(rawSectors)), 10, 64)
		if err == nil && sectors >= blockio.Alignment/512 {
			devices = append(devices, mediaDevice{name, sectors / (blockio.Alignment / 512)})
		}
	}
	return devices, nil
}

func measureDiskMedia(ctx context.Context, device mediaDevice, now time.Time) protocol.DiskMediaProbe {
	return measureDiskMediaWithReader(ctx, device, now, openDiskMediaDevice)
}

type diskMediaReader interface {
	io.ReaderAt
	io.Closer
}

type diskMediaFD int

func (fd diskMediaFD) ReadAt(buf []byte, offset int64) (int, error) {
	return unix.Pread(int(fd), buf, offset)
}

func (fd diskMediaFD) Close() error { return unix.Close(int(fd)) }

func openDiskMediaDevice(name string) (diskMediaReader, error) {
	path := filepath.Join("/dev", name)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFBLK {
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		return nil, errors.New("disk media probe requires a block device")
	}
	return diskMediaFD(fd), nil
}

func measureDiskMediaWithReader(ctx context.Context, device mediaDevice, now time.Time, open func(string) (diskMediaReader, error)) protocol.DiskMediaProbe {
	ctx, cancel := context.WithTimeout(ctx, diskMediaTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	type sample struct {
		duration   time.Duration
		sequential bool
	}
	output := make(chan sample, diskMediaFarReads+diskMediaSeqReads)
	go func() {
		defer close(output)
		reader, err := open(device.name)
		if err != nil {
			return
		}
		defer reader.Close()
		buf := blockio.Aligned(blockio.Alignment)
		for i, offset := range diskMediaOffsets(device.blocks) {
			if ctx.Err() != nil {
				return
			}
			start := time.Now()
			n, err := reader.ReadAt(buf, offset)
			finished := time.Now()
			if err != nil || n != len(buf) || finished.After(deadline) || ctx.Err() != nil {
				return
			}
			output <- sample{finished.Sub(start), i >= diskMediaFarReads}
		}
	}()
	var far, sequential []time.Duration
	add := func(s sample) {
		if s.sequential {
			sequential = append(sequential, s.duration)
		} else {
			far = append(far, s.duration)
		}
	}
	for {
		select {
		case s, ok := <-output:
			if !ok {
				return diskMediaResult(device.name, now, far, sequential)
			}
			add(s)
		case <-ctx.Done():
			for len(output) != 0 {
				add(<-output)
			}
			return diskMediaResult(device.name, now, far, sequential)
		}
	}
}

func diskMediaOffsets(blocks int64) []int64 {
	if blocks <= 0 {
		return nil
	}
	seqCount := min(diskMediaSeqReads, blocks)
	offsets := make([]int64, 0, diskMediaFarReads+int(seqCount))
	for range diskMediaFarReads {
		offsets = append(offsets, rand.Int64N(blocks)*blockio.Alignment)
	}
	start := rand.Int64N(blocks - seqCount + 1)
	for i := range seqCount {
		offsets = append(offsets, (start+i)*blockio.Alignment)
	}
	return offsets
}

func diskMediaResult(device string, now time.Time, far, sequential []time.Duration) protocol.DiskMediaProbe {
	result := protocol.DiskMediaProbe{Device: device, MedianUS: blockio.MedianMicroseconds(far), Samples: len(far), MeasuredAt: now.UnixMilli()}
	if len(sequential) != 0 {
		median := blockio.MedianMicroseconds(sequential)
		result.SeqMedianUS = &median
	}
	return result
}

func refreshDiskMedia(ctx context.Context, devices []mediaDevice, cached map[string]diskMediaCacheEntry, now time.Time, measure func(context.Context, mediaDevice, time.Time) protocol.DiskMediaProbe) map[string]diskMediaCacheEntry {
	updated := make(map[string]diskMediaCacheEntry, len(devices))
	for _, device := range devices {
		entry := cached[device.name]
		if ctx.Err() == nil && (entry.Version != diskMediaCacheVersion || entry.AttemptedAt <= 0 || now.Sub(time.UnixMilli(entry.AttemptedAt)) >= diskMediaInterval) {
			entry = diskMediaCacheEntry{Version: diskMediaCacheVersion, AttemptedAt: now.UnixMilli(), Probe: measure(ctx, device, now)}
		}
		if entry.AttemptedAt > 0 {
			updated[device.name] = entry
		}
	}
	return updated
}

func updateDiskMedia(ctx context.Context, state string, now time.Time) error {
	devices, err := mediaDevices("/sys/block")
	if err != nil {
		return err
	}
	path := filepath.Join(state, diskMediaFile)
	var existing map[string]diskMediaCacheEntry
	_ = readJSON(path, maxRootExport, &existing)
	updated := refreshDiskMedia(ctx, devices, existing, now, measureDiskMedia)
	return writeJSON(path, updated, 0640)
}

func readDiskMedia(dir string) []protocol.DiskMediaProbe {
	var cache map[string]diskMediaCacheEntry
	if readJSON(filepath.Join(dir, diskMediaFile), maxRootExport, &cache) != nil {
		return nil
	}
	var probes []protocol.DiskMediaProbe
	for _, entry := range cache {
		if entry.Probe.Samples > 0 {
			probes = append(probes, entry.Probe)
		}
	}
	if protocol.ValidateDiskMedia(probes) != nil {
		return nil
	}
	return probes
}

func ProbeDiskMedia(ctx context.Context) ([]protocol.DiskMediaProbe, error) {
	if os.Geteuid() != 0 || debianMajor() == 0 {
		return nil, errors.New("disk media probe requires root on Debian")
	}
	devices, err := mediaDevices("/sys/block")
	if err != nil {
		return nil, err
	}
	results := make([]protocol.DiskMediaProbe, 0, len(devices))
	for _, device := range devices {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result := measureDiskMedia(ctx, device, time.Now())
		if result.Samples != 0 {
			results = append(results, result)
		}
	}
	return results, nil
}
