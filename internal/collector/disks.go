package collector

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"404-probe/internal/protocol"
	"github.com/shirou/gopsutil/v4/disk"
)

const minDiskTotal = 1 << 30

type diskMount struct {
	mount, source, fs, deviceNumber string
}

func (m diskMount) dedupKey() string {
	if m.fs == "zfs" {
		pool, _, _ := strings.Cut(m.source, "/")
		return "zfs:" + pool
	}
	return m.source
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func readDiskMounts(r io.Reader) []diskMount {
	// Mounts covering older mounts appear later in mountinfo. Keep the visible entry.
	mounts := make(map[string]diskMount)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		left, right, ok := strings.Cut(scanner.Text(), " - ")
		fields, super := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(super) < 3 {
			continue
		}
		mount := mountEscapes.Replace(fields[4])
		mounts[mount] = diskMount{mount, mountEscapes.Replace(super[1]), super[0], fields[2]}
	}
	result := make([]diskMount, 0, len(mounts))
	for path, mount := range mounts {
		if path == "/" || supportedDiskFS(mount.fs) || strings.HasPrefix(mount.source, "/dev/") {
			result = append(result, mount)
		}
	}
	return result
}

func supportedDiskFS(fs string) bool {
	switch fs {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "jfs", "bcachefs":
		return true
	}
	return false
}

func diskMounts() []diskMount {
	if runtime.GOOS == "linux" {
		if f, err := os.Open("/proc/self/mountinfo"); err == nil {
			defer f.Close()
			mounts := readDiskMounts(f)
			for _, mount := range mounts {
				if mount.mount == "/" {
					return mounts
				}
			}
			return append(mounts, diskMount{mount: "/"})
		}
	}
	return []diskMount{{mount: "/"}}
}

func physicalDisk(sys string, mount diskMount) string {
	if !strings.HasPrefix(mount.source, "/dev/") {
		return ""
	}
	path, err := filepath.EvalSymlinks(filepath.Join(sys, "dev/block", mount.deviceNumber))
	if err != nil || mount.deviceNumber == "" {
		source := mount.source
		if resolved, err := filepath.EvalSymlinks(source); err == nil {
			source = resolved
		}
		path = filepath.Join(sys, "class/block", filepath.Base(source))
	}
	for range 32 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return ""
		}
		if _, err := os.Stat(filepath.Join(resolved, "partition")); err == nil {
			path = filepath.Dir(resolved)
			continue
		}
		if slaves, err := os.ReadDir(filepath.Join(resolved, "slaves")); err == nil && len(slaves) > 0 {
			path = filepath.Join(resolved, "slaves", slaves[0].Name())
			continue
		}
		name := filepath.Base(resolved)
		if isPseudoBlockDevice(name) || strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "md") {
			return ""
		}
		if _, err := os.Stat(filepath.Join(sys, "block", name)); err == nil {
			return name
		}
		return ""
	}
	return ""
}

type diskSample struct {
	disks       []protocol.DiskUsage
	volumes     []protocol.VolumeUsage
	used, total uint64
	percent     float64
}

type diskProbe struct {
	usage    *disk.UsageStat
	pending  chan *disk.UsageStat
	deadline time.Time
}

type diskSampler struct {
	probes  map[diskMount]*diskProbe
	stat    func(context.Context, string) (*disk.UsageStat, error)
	timeout time.Duration
}

func (s diskSampler) sample(ctx context.Context, mounts []diskMount) diskSample {
	current := make(map[diskMount]bool, len(mounts))
	for _, mount := range mounts {
		current[mount] = true
		p := s.probes[mount]
		if p == nil {
			p = &diskProbe{}
			s.probes[mount] = p
		}
		if p.pending == nil {
			p.pending = make(chan *disk.UsageStat, 1)
			p.deadline = time.Now().Add(s.timeout)
			go func(ch chan<- *disk.UsageStat, deadline time.Time) {
				probe, cancel := context.WithDeadline(ctx, deadline)
				defer cancel()
				usage, err := s.stat(probe, mount.mount)
				if err != nil || probe.Err() != nil {
					usage = nil
				}
				ch <- usage
			}(p.pending, p.deadline)
		}
	}
	selected := make(map[string]protocol.DiskUsage)
	var volumes []protocol.VolumeUsage
	var root protocol.DiskUsage
	for _, mount := range mounts {
		p := s.probes[mount]
		p.poll(ctx)
		if p.usage == nil || p.usage.Total == 0 {
			continue
		}
		d := protocol.DiskUsage{Mount: mount.mount, Source: mount.source, FS: mount.fs, Total: p.usage.Total, Used: p.usage.Used}
		if d.FS == "" {
			d.FS = p.usage.Fstype
		}
		volumes = append(volumes, protocol.VolumeUsage{Mount: d.Mount, TotalBytes: d.Total, UsedBytes: d.Used})
		if mount.mount == "/" {
			root = d
		}
		if !strings.HasPrefix(mount.source, "/dev/loop") && supportedDiskFS(mount.fs) && d.Total >= minDiskTotal {
			key := mount.dedupKey()
			if old, ok := selected[key]; !ok || shorterMount(d.Mount, old.Mount) {
				selected[key] = d
			}
		}
	}
	for mount, p := range s.probes {
		if !current[mount] {
			p.poll(ctx)
			if p.pending == nil {
				delete(s.probes, mount)
			}
		}
	}
	var sample diskSample
	sort.Slice(volumes, func(i, j int) bool { return shorterMount(volumes[i].Mount, volumes[j].Mount) })
	var mountBytes int
	for _, volume := range volumes {
		if mountBytes+len(volume.Mount) > 8192 || len(sample.volumes) == 128 {
			break
		}
		mountBytes += len(volume.Mount)
		sample.volumes = append(sample.volumes, volume)
	}
	for _, d := range selected {
		sample.disks = append(sample.disks, d)
	}
	if len(sample.disks) == 0 && root.Total > 0 {
		sample.disks = append(sample.disks, root)
	}
	sort.Slice(sample.disks, func(i, j int) bool { return shorterMount(sample.disks[i].Mount, sample.disks[j].Mount) })
	sample.disks = sample.disks[:min(len(sample.disks), protocol.MaxReportedDisks)]
	for i := range sample.disks {
		d := &sample.disks[i]
		if runtime.GOOS == "linux" {
			for _, mount := range mounts {
				if mount.mount == d.Mount {
					d.Device = physicalDisk("/sys", mount)
					break
				}
			}
			if d.Device != "" {
				d.Model = readHardwareText(filepath.Join("/sys/block", d.Device, "device/model"))
			}
		}
		sample.total += d.Total
		sample.used += d.Used
	}
	if sample.total > 0 {
		sample.percent = 100 * float64(sample.used) / float64(sample.total)
	}
	return sample
}

func shorterMount(left, right string) bool {
	return len(left) < len(right) || len(left) == len(right) && left < right
}

func (p *diskProbe) poll(ctx context.Context) {
	if p.pending == nil {
		return
	}
	select {
	case usage := <-p.pending:
		p.pending = nil
		if usage != nil {
			p.usage = usage
		}
		return
	default:
	}
	wait := time.NewTimer(time.Until(p.deadline))
	defer wait.Stop()
	select {
	case usage := <-p.pending:
		p.pending = nil
		if usage != nil {
			p.usage = usage
		}
	case <-wait.C:
	case <-ctx.Done():
	}
}

func (c *Collector) RunDiskUsage(ctx context.Context, interval time.Duration, firstSample chan<- struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	sampler := diskSampler{make(map[diskMount]*diskProbe), disk.UsageWithContext, 3 * time.Second}
	for ctx.Err() == nil {
		sample := sampler.sample(ctx, diskMounts())
		c.diskUsage.Store(&sample)
		if firstSample != nil {
			close(firstSample)
			firstSample = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
