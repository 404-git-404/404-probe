package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"github.com/shirou/gopsutil/v4/disk"
)

const mountFixture = `24 1 8:1 / / rw - ext4 /dev/sda1 rw
25 1 8:1 /bind /very-long-bind rw - ext4 /dev/sda1 rw
26 1 8:2 / /xfs\040data rw - xfs /dev/sdb1 rw
27 1 0:50 /subvol-1 /btrfs-long rw - btrfs /dev/sdc1 rw
28 1 0:51 /subvol-2 /b rw - btrfs /dev/sdc1 rw
29 1 0:52 / /zfs-long rw - zfs pool/first rw
30 1 0:53 / /z rw - zfs pool/second rw
31 1 0:54 / /tmp rw - tmpfs tmpfs rw
32 1 0:55 / /overlay rw - overlay overlay rw
33 1 8:3 / /boot/efi rw - vfat /dev/sda3 rw
34 1 8:4 / /small rw - ext4 /dev/sda4 rw
35 1 254:0 / /lvm rw - ext4 /dev/mapper/vg-lv rw
`

func testDiskSampler(stat func(context.Context, string) (*disk.UsageStat, error)) diskSampler {
	return diskSampler{probes: map[diskMount]*diskProbe{}, stat: stat, timeout: 30 * time.Millisecond}
}

func TestDiskMountFiltering(t *testing.T) {
	sampler := testDiskSampler(func(_ context.Context, path string) (*disk.UsageStat, error) {
		if path == "/small" {
			return &disk.UsageStat{Total: 368 << 10}, nil
		}
		return &disk.UsageStat{Total: 4 * minDiskTotal, Used: minDiskTotal}, nil
	})
	sample := sampler.sample(context.Background(), readDiskMounts(strings.NewReader(mountFixture)))
	var names []string
	for _, entry := range sample.disks {
		names = append(names, entry.Mount)
	}
	if want := []string{"/", "/b", "/z", "/lvm", "/xfs data"}; !slices.Equal(names, want) || sample.total != 20*minDiskTotal || sample.used != 5*minDiskTotal || sample.percent != 25 {
		t.Fatalf("disks %v, sample %+v", names, sample)
	}
	root := sampler.sample(context.Background(), readDiskMounts(strings.NewReader("1 0 0:1 / / rw - overlay overlay rw\n")))
	if len(root.disks) != 1 || root.disks[0].Mount != "/" || root.disks[0].FS != "overlay" {
		t.Fatalf("fallback = %+v", root)
	}
	var mounts strings.Builder
	for i := range 20 {
		fmt.Fprintf(&mounts, "%d 1 8:%d / /d%02d rw - ext4 /dev/d%02d rw\n", i+1, i, i, i)
	}
	capped := sampler.sample(context.Background(), readDiskMounts(strings.NewReader(mounts.String())))
	if len(capped.disks) != protocol.MaxReportedDisks || capped.disks[15].Mount != "/d15" {
		t.Fatalf("cap = %+v", capped.disks)
	}
}

func TestLoopDiskSummary(t *testing.T) {
	host := testDiskSampler(func(_ context.Context, path string) (*disk.UsageStat, error) {
		if path == "/" {
			return &disk.UsageStat{Total: 156 << 30, Used: 15 << 30}, nil
		}
		return &disk.UsageStat{Total: 100 << 30, Used: 5 << 30}, nil
	})
	sample := host.sample(t.Context(), []diskMount{
		{mount: "/", source: "/dev/sda2", fs: "ext4"},
		{mount: "/pool", source: "/dev/loop0", fs: "btrfs"},
	})
	if sample.total != 156<<30 || sample.used != 15<<30 || len(sample.disks) != 1 || sample.disks[0].Source != "/dev/sda2" ||
		len(sample.volumes) != 2 || sample.volumes[1].Mount != "/pool" || sample.volumes[1].TotalBytes != 100<<30 {
		t.Fatalf("host summary %+v", sample)
	}
	container := testDiskSampler(func(context.Context, string) (*disk.UsageStat, error) {
		return &disk.UsageStat{Total: 100 << 30, Used: 5 << 30}, nil
	})
	root := container.sample(t.Context(), []diskMount{{mount: "/", source: "/dev/loop1", fs: "btrfs"}})
	if root.total != 100<<30 || root.used != 5<<30 || len(root.disks) != 1 || root.disks[0].Source != "/dev/loop1" || len(root.volumes) != 1 {
		t.Fatalf("container fallback %+v", root)
	}
}

func TestDiskTimeoutRetainsOnlyThatDisksLastSample(t *testing.T) {
	mounts := []diskMount{{mount: "/", source: "/dev/a", fs: "ext4"}, {mount: "/data", source: "/dev/b", fs: "xfs"}}
	blocked := make(chan struct{})
	defer close(blocked)
	sampler := testDiskSampler(func(_ context.Context, _ string) (*disk.UsageStat, error) {
		return &disk.UsageStat{Total: 4 * minDiskTotal, Used: minDiskTotal}, nil
	})
	if sample := sampler.sample(context.Background(), mounts); len(sample.disks) != 2 {
		t.Fatalf("initial disks = %+v", sample.disks)
	}
	sampler.stat = func(_ context.Context, path string) (*disk.UsageStat, error) {
		if path == "/" {
			<-blocked
		}
		return &disk.UsageStat{Total: 4 * minDiskTotal, Used: 2 * minDiskTotal}, nil
	}
	sample := sampler.sample(context.Background(), mounts)
	if sample.disks[0].Used != minDiskTotal || sample.disks[1].Used != 2*minDiskTotal {
		t.Fatalf("after timeout = %+v", sample.disks)
	}
}

func TestPhysicalDiskThroughDeviceMapper(t *testing.T) {
	sys := t.TempDir()
	partition := filepath.Join(sys, "block", "vda", "vda2")
	slaves := filepath.Join(sys, "class", "block", "dm-0", "slaves")
	for _, path := range []string{partition, slaves} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(partition, "partition"), []byte("2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(partition, filepath.Join(slaves, "vda2")); err != nil {
		t.Skipf("sysfs fixture requires symlinks: %v", err)
	}
	if got := physicalDisk(sys, diskMount{source: "/dev/dm-0"}); got != "vda" {
		t.Fatalf("physical disk = %q", got)
	}
}

func TestCPUHardwareFixtures(t *testing.T) {
	for _, tc := range []struct {
		arch, input, model string
		flags              []string
	}{
		{"amd64", "model name : QEMU Virtual CPU\nflags: aes avx2 avx512f sha2\n", "QEMU Virtual CPU", []string{"aes", "avx2", "avx512f"}},
		{"arm64", "CPU implementer: 0x41\nCPU part: 0xd49\nFeatures: aes sha2 crc32\n", "Arm Neoverse N2", []string{"aes", "sha2"}},
		{"arm64", "CPU implementer: 0xc0\nCPU part: 0xac3\nFeatures: sha2\n", "Ampere AmpereOne", []string{"sha2"}},
		{"arm64", "CPU implementer: 0xff\nCPU part: 0xabc\n", "0xff 0xabc", nil},
	} {
		model, flags := cpuHardware(tc.input, tc.arch)
		if model != tc.model || !reflect.DeepEqual(flags, tc.flags) {
			t.Fatalf("got %q %v, want %q %v", model, flags, tc.model, tc.flags)
		}
	}
	if got := readHardwareText(filepath.Join(t.TempDir(), "sys_vendor")); got != "" {
		t.Fatalf("missing DMI value = %q", got)
	}
	if got := hardwareText(strings.Repeat("型", 50)); len(got) != 126 {
		t.Fatalf("DMI length = %d", len(got))
	}
}
