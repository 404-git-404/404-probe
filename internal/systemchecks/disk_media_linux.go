package systemchecks

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	random "math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/blocklayout"
	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	diskMediaFile         = "disk-media.json"
	diskMediaName         = ".404-probe-disktype"
	diskMediaTag          = "user.404-probe-disktype"
	diskMediaInterval     = 7 * 24 * time.Hour
	diskMediaCacheVersion = 3
	diskMediaWriteTimeout = 120 * time.Second
	diskMediaTimeout      = 15 * time.Second
	diskMediaSettle       = 60 * time.Second
	diskMediaFarReads     = 64
	diskMediaSeqReads     = 32
	diskMediaSeqSegments  = 3
	diskMediaMinFarReads  = 32
	diskMediaMinSeqReads  = 16
)

type diskMediaCacheEntry struct {
	Version int                     `json:"version"`
	Probe   protocol.DiskMediaProbe `json:"probe"`
}

type mediaMount struct {
	blocklayout.Mount
	available uint64
}

type mediaDevice struct {
	name   string
	mounts []blocklayout.Mount
}

func mediaDevices(sys, mountinfo string) ([]mediaDevice, error) {
	disks, err := blocklayout.ReadDisks(sys)
	if err != nil {
		return nil, err
	}
	mounts, err := blocklayout.ReadMounts(mountinfo)
	if err != nil {
		return nil, err
	}
	blocklayout.ResolveMountDevices(sys, mounts)
	byNumber := make(map[string][]blocklayout.Mount)
	for _, m := range mounts {
		if m.Root {
			byNumber[m.Number] = append(byNumber[m.Number], m)
		}
	}
	var devices []mediaDevice
	for _, disk := range disks {
		d := mediaDevice{name: disk.Name}
		for _, dev := range append([]blocklayout.Device{disk.Device}, disk.Children...) {
			d.mounts = append(d.mounts, byNumber[dev.Number]...)
		}
		devices = append(devices, d)
	}
	return devices, nil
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

func openMediaMount(mount blocklayout.Mount) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, mount.Path, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return -1, err
	}
	var stat unix.Statx_t
	if err = unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stat); err != nil ||
		stat.Mask&unix.STATX_MNT_ID == 0 || stat.Mnt_id != mount.ID {
		unix.Close(fd)
		return -1, errors.New("disk media mount changed")
	}
	return fd, nil
}

func validMediaFile(fd int) (unix.Stat_t, bool) {
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode != unix.S_IFREG|0600 || stat.Uid != 0 || stat.Gid != 0 ||
		stat.Nlink != 1 || stat.Size != 256<<20 && stat.Size != 1<<30 {
		return stat, false
	}
	var value [1]byte
	n, err := unix.Fgetxattr(fd, diskMediaTag, value[:])
	return stat, err == nil && n == 1 && value[0] == '1'
}

func openMediaFile(dir int) (fd int, stat unix.Stat_t, err error) {
	fd, err = unix.Openat(dir, diskMediaName, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_DIRECT, 0)
	if err != nil {
		return -1, stat, err
	}
	stat, ok := validMediaFile(fd)
	if !ok {
		unix.Close(fd)
		return -1, stat, errors.New("foreign disk media test file")
	}
	return fd, stat, nil
}

func mediaMountWithSpace(m blocklayout.Mount) (mediaMount, bool) {
	fd, err := openMediaMount(m)
	if err != nil {
		return mediaMount{}, false
	}
	defer unix.Close(fd)
	var stat unix.Statfs_t
	if unix.Fstatfs(fd, &stat) != nil {
		return mediaMount{}, false
	}
	return mediaMount{m, uint64(stat.Bavail) * uint64(stat.Bsize)}, true
}

func chooseMediaMount(d mediaDevice, previousMount string) (mediaMount, string) {
	var best mediaMount
	writable := false
	for _, m := range d.mounts {
		if !m.Writable {
			continue
		}
		writable = true
		withSpace, ok := mediaMountWithSpace(m)
		if !ok {
			continue
		}
		// Keep a previously selected mounted file to avoid consuming space
		// on a different partition when free space fluctuates.
		if previousMount != "" && m.Path == previousMount {
			return withSpace, ""
		}
		if best.Path == "" || withSpace.available > best.available {
			best = withSpace
		}
	}
	if best.Path != "" {
		return best, ""
	}
	if len(d.mounts) == 0 {
		return best, protocol.DiskMediaUnmounted
	}
	if !writable {
		return best, protocol.DiskMediaReadOnly
	}
	return best, protocol.DiskMediaUnavailable
}

func testMediaFileSize(available uint64) int64 {
	if available >= 20<<30 {
		return 1 << 30
	}
	if available >= 4<<30 {
		return 256 << 20
	}
	return 0
}

func createMediaFile(ctx context.Context, dir int, size int64) error {
	// The inode has no name until the complete random file has been synced.
	// A timeout or killed process cannot leave a partial named test file.
	fd, err := unix.Openat(dir, ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_DIRECT|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err = unix.Fchown(fd, 0, 0); err != nil {
		return err
	}
	if err = unix.Fsetxattr(fd, diskMediaTag, []byte{'1'}, 0); err != nil {
		return err
	}
	buf := blockio.Aligned(1 << 20)
	for offset := int64(0); offset < size; offset += int64(len(buf)) {
		if err = ctx.Err(); err != nil {
			return err
		}
		rand.Read(buf)
		n, err := unix.Pwrite(fd, buf, offset)
		if err != nil {
			return err
		}
		if n != len(buf) {
			return io.ErrShortWrite
		}
	}
	if err = unix.Fsync(fd); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = unix.Linkat(fd, "", dir, diskMediaName, unix.AT_EMPTY_PATH); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		_ = unix.Unlinkat(dir, diskMediaName, 0)
	}
	return err
}

func measureDiskMediaWithReader(ctx context.Context, name string, blocks int64, now time.Time, open func() (diskMediaReader, error)) protocol.DiskMediaProbe {
	ctx, cancel := context.WithTimeout(ctx, diskMediaTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	unavailable := protocol.DiskMediaProbe{Device: name, MeasuredAt: now.UnixMilli(), Status: protocol.DiskMediaUnavailable}
	type reading struct {
		elapsed time.Duration
		segment int
		failed  bool
	}
	output := make(chan reading, diskMediaFarReads+diskMediaSeqSegments*diskMediaSeqReads)
	go func() {
		defer close(output)
		reader, err := open()
		if err != nil {
			return
		}
		defer reader.Close()
		buf := blockio.Aligned(blockio.Alignment)
		far, adjacent := diskMediaOffsets(blocks)
		if len(far) != diskMediaFarReads {
			return
		}
		// Sample enough random reads and an adjacent segment early, so a
		// slow device can still produce a classification before the deadline.
		batches := [diskMediaSeqSegments + 2][]int64{
			0:                        far[:diskMediaMinFarReads],
			diskMediaSeqSegments + 1: far[diskMediaMinFarReads:],
		}
		copy(batches[1:], adjacent[:])
		for segment, offsets := range batches {
			if segment == len(batches)-1 {
				segment = 0
			}
			for _, offset := range offsets {
				if ctx.Err() != nil {
					return
				}
				start := time.Now()
				n, err := reader.ReadAt(buf, offset)
				finished := time.Now()
				if !finished.Before(deadline) {
					return
				}
				if err != nil || n != len(buf) {
					output <- reading{failed: true}
					return
				}
				output <- reading{elapsed: finished.Sub(start), segment: segment}
			}
		}
	}()
	far := make([]time.Duration, 0, diskMediaFarReads)
	var adjacent [diskMediaSeqSegments][]time.Duration
	record := func(sample reading) bool {
		if sample.failed {
			return false
		}
		if sample.segment == 0 {
			far = append(far, sample.elapsed)
		} else {
			index := sample.segment - 1
			adjacent[index] = append(adjacent[index], sample.elapsed)
		}
		return true
	}
	for {
		select {
		case sample, ok := <-output:
			if !ok {
				return diskMediaResult(name, now, far, adjacent)
			}
			if !record(sample) {
				return unavailable
			}
		case <-ctx.Done():
			for len(output) > 0 {
				if !record(<-output) {
					return unavailable
				}
			}
			return diskMediaResult(name, now, far, adjacent)
		}
	}
}

func diskMediaOffsets(blocks int64) (far []int64, adjacent [diskMediaSeqSegments][]int64) {
	if blocks <= 0 {
		return
	}
	far = make([]int64, diskMediaFarReads)
	for i := range far {
		far[i] = random.Int64N(blocks) * blockio.Alignment
	}
	seqCount := min(diskMediaSeqReads, blocks)
	positions := blocks - seqCount + 1
	var usedStarts []int64
	for i := range min(diskMediaSeqSegments, positions) {
		start := random.Int64N(positions - int64(len(usedStarts)))
		for _, used := range usedStarts {
			if start >= used {
				start++
			}
		}
		usedStarts = append(usedStarts, start)
		slices.Sort(usedStarts)
		adjacent[i] = make([]int64, seqCount)
		for offset := range adjacent[i] {
			adjacent[i][offset] = (start + int64(offset)) * blockio.Alignment
		}
	}
	return
}

func diskMediaResult(device string, now time.Time, far []time.Duration, adjacent [diskMediaSeqSegments][]time.Duration) protocol.DiskMediaProbe {
	result := protocol.DiskMediaProbe{Device: device, MeasuredAt: now.UnixMilli(), Status: protocol.DiskMediaUnavailable}
	if len(far) < diskMediaMinFarReads {
		return result
	}
	var median, partial float64
	for _, segment := range adjacent {
		switch {
		case len(segment) == diskMediaSeqReads:
			sample := blockio.MedianMicroseconds(segment)
			if median == 0 || sample < median {
				median = sample
			}
		case len(segment) >= diskMediaMinSeqReads:
			partial = blockio.MedianMicroseconds(segment)
		}
	}
	if median == 0 {
		median = partial
	}
	if median == 0 {
		return result
	}
	result.Samples = len(far)
	result.MedianUS = blockio.MedianMicroseconds(far)
	result.SeqMedianUS = &median
	result.Status = protocol.ClassifyDiskMedia(result.MedianUS, result.SeqMedianUS)
	return result
}

func refreshMediaDevice(ctx context.Context, d mediaDevice, prior protocol.DiskMediaProbe, now time.Time) protocol.DiskMediaProbe {
	previous := ""
	if prior.Samples != 0 {
		previous = prior.Mount
	}
	m, reason := chooseMediaMount(d, previous)
	result := protocol.DiskMediaProbe{Device: d.name, MeasuredAt: now.UnixMilli(), Status: reason, Mount: m.Path}
	if reason != "" {
		return result
	}
	finished := make(chan protocol.DiskMediaProbe, 1)
	written := make(chan struct{})
	writeCtx, cancel := context.WithTimeout(ctx, diskMediaWriteTimeout)
	defer cancel()
	go func() {
		finished <- measureMediaMount(ctx, writeCtx, m, prior, result, written)
	}()
	select {
	case result := <-finished:
		return result
	case <-written:
		select {
		case result := <-finished:
			return result
		case <-ctx.Done():
			result.Status = protocol.DiskMediaUnavailable
			return result
		}
	case <-writeCtx.Done():
		result.Status = protocol.DiskMediaUnavailable
		if ctx.Err() == nil {
			result.Status = protocol.DiskMediaWriteSlow
		}
		return result
	}
}

func measureMediaMount(ctx, writeCtx context.Context, m mediaMount, prior, result protocol.DiskMediaProbe, written chan<- struct{}) protocol.DiskMediaProbe {
	result.Status = protocol.DiskMediaUnavailable
	dir, err := openMediaMount(m.Mount)
	if err != nil {
		return result
	}
	defer unix.Close(dir)
	fd, stat, err := openMediaFile(dir)
	if errors.Is(err, unix.ENOENT) {
		size := testMediaFileSize(m.available)
		if size == 0 {
			result.Status = protocol.DiskMediaNoSpace
			return result
		}
		if prior.Status == protocol.DiskMediaWriteSlow && prior.Mount == m.Path &&
			time.Duration(result.MeasuredAt-prior.MeasuredAt)*time.Millisecond < diskMediaInterval {
			return prior
		}
		if err := createMediaFile(writeCtx, dir, size); err != nil {
			if ctx.Err() == nil && writeCtx.Err() != nil {
				result.Status = protocol.DiskMediaWriteSlow
			}
			return result
		}
		fd, stat, err = openMediaFile(dir)
	} else if err == nil && prior.Mount == m.Path && prior.Samples >= diskMediaMinFarReads &&
		time.Duration(result.MeasuredAt-prior.MeasuredAt)*time.Millisecond < diskMediaInterval {
		unix.Close(fd)
		return prior
	}
	if err != nil {
		return result
	}
	close(written)
	// Linking a newly synced inode changes ctime. Using that timestamp
	// also allows an interrupted or concurrent probe to wait only the remainder.
	if wait := min(diskMediaSettle, time.Until(time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec).Add(diskMediaSettle))); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			unix.Close(fd)
			return result
		}
	}
	measured := measureDiskMediaWithReader(ctx, result.Device, stat.Size/blockio.Alignment, time.UnixMilli(result.MeasuredAt),
		func() (diskMediaReader, error) { return diskMediaFD(fd), nil })
	measured.Mount = m.Path
	return measured
}

func updateDiskMedia(ctx context.Context, state string, now time.Time) error {
	devices, err := mediaDevices("/sys", "/proc/self/mountinfo")
	if err != nil {
		return err
	}
	path := filepath.Join(state, diskMediaFile)
	var existing map[string]diskMediaCacheEntry
	_ = readJSON(path, maxRootExport, &existing)
	updated := make(map[string]diskMediaCacheEntry)
	for _, device := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := existing[device.name]
		var prior protocol.DiskMediaProbe
		if entry.Version == diskMediaCacheVersion {
			prior = entry.Probe
		}
		updated[device.name] = diskMediaCacheEntry{diskMediaCacheVersion, refreshMediaDevice(ctx, device, prior, now)}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeJSON(path, updated, 0640)
}

func readDiskMedia(dir string) []protocol.DiskMediaProbe {
	var cache map[string]diskMediaCacheEntry
	if readJSON(filepath.Join(dir, diskMediaFile), maxRootExport, &cache) != nil {
		return nil
	}
	var probes []protocol.DiskMediaProbe
	for _, entry := range cache {
		if entry.Version == diskMediaCacheVersion {
			probes = append(probes, entry.Probe)
		}
	}
	slices.SortFunc(probes, func(a, b protocol.DiskMediaProbe) int { return strings.Compare(a.Device, b.Device) })
	if protocol.ValidateDiskMedia(probes) != nil {
		return nil
	}
	return probes
}

func startDiskMediaRefresh(ctx context.Context, local bool) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	unit, command := diskMediaService(local)
	return exec.CommandContext(ctx, "/usr/bin/systemd-run", "--quiet", "--no-block", "--collect", "--unit="+unit,
		"--property=Type=exec", "--property=RuntimeMaxSec=1h", "--property=UMask=0077", "--property=PrivateTmp=true",
		"--property=Group="+strconv.Itoa(os.Getegid()),
		"--property=NoNewPrivileges=true", "--property=ProtectKernelTunables=true", "--property=ProtectKernelModules=true",
		"--property=ProtectControlGroups=true", "--property=RestrictAddressFamilies=AF_UNIX",
		"--", binary, command).Run()
}

func diskMediaService(local bool) (unit, command string) {
	if local {
		return "404-probe-local-disk-media", "local-disk-media-refresh"
	}
	return "404-probe-disk-media", "disk-media-refresh"
}

func RefreshDiskMedia(ctx context.Context, local bool) error {
	if os.Geteuid() != 0 || debianMajor() == 0 {
		return errors.New("disk media probe requires root on Debian")
	}
	state := DefaultRootState
	if local {
		state = LocalRootState
	}
	return updateDiskMedia(ctx, state, time.Now())
}

func ProbeDiskMedia(ctx context.Context) ([]protocol.DiskMediaProbe, error) {
	if os.Geteuid() != 0 || debianMajor() == 0 {
		return nil, errors.New("disk media probe requires root on Debian")
	}
	devices, err := mediaDevices("/sys", "/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	results := make([]protocol.DiskMediaProbe, 0, len(devices))
	for _, device := range devices {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		results = append(results, refreshMediaDevice(ctx, device, protocol.DiskMediaProbe{}, time.Now()))
	}
	return results, nil
}

func RemoveDiskMediaFiles(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("disk media cleanup requires root")
	}
	devices, err := mediaDevices("/sys", "/proc/self/mountinfo")
	if err != nil {
		return err
	}
	visited := make(map[uint64]bool)
	var issues error
	for _, d := range devices {
		for _, m := range d.mounts {
			if err := ctx.Err(); err != nil {
				return errors.Join(issues, err)
			}
			if visited[m.ID] {
				continue
			}
			visited[m.ID] = true
			issues = errors.Join(issues, removeMediaFromMount(m))
		}
	}
	return issues
}

func removeMediaFromMount(m blocklayout.Mount) error {
	dir, err := openMediaMount(m)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	fd, _, err := openMediaFile(dir)
	if err != nil {
		// Only manage files carrying our ownership marker.
		return nil
	}
	defer unix.Close(fd)
	var current unix.Stat_t
	opened, _ := validMediaFile(fd)
	if unix.Fstatat(dir, diskMediaName, &current, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		current.Dev == opened.Dev && current.Ino == opened.Ino {
		err := unix.Unlinkat(dir, diskMediaName, 0)
		if !errors.Is(err, unix.ENOENT) {
			return err
		}
	}
	return nil
}
