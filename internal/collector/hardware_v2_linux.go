package collector

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"404-probe/internal/blocklayout"
	"404-probe/internal/protocol"
)

func ReadHardwareV2() protocol.HardwareInfo {
	info := ReadHardware(uint32(runtime.NumCPU()))
	const cpus = "/sys/devices/system/cpu"
	d := &protocol.HardwareDetails{Arch: runtime.GOARCH, CPUThreads: runtime.NumCPU(),
		PhysicalDisks: []protocol.PhysicalDisk{}, PhysicalNICs: []protocol.PhysicalNIC{}}
	cpuTopology(d, cpus)
	for _, name := range []string{"cpuinfo_max_freq", "scaling_max_freq"} {
		if khz := hardwareUint(filepath.Join(cpus, "cpu0/cpufreq", name)); khz > 0 {
			d.FrequencyMHz = khz / 1000
			break
		}
	}
	if d.FrequencyMHz == 0 {
		cpuinfo := blocklayout.Text("/proc/cpuinfo")
		for line := range strings.SplitSeq(cpuinfo, "\n") {
			key, value, _ := strings.Cut(line, ":")
			if strings.TrimSpace(key) == "cpu MHz" {
				mhz, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if mhz > 0 {
					d.FrequencyMHz = uint64(mhz + 0.5)
				}
				break
			}
		}
	}
	readCPUCaches(d, filepath.Join(cpus, "cpu0/cache"))
	d.SwapTypes = swapTypes(blocklayout.Text("/proc/swaps"))
	const dmi = "/sys/class/dmi/id"
	d.BaseboardVendor = readHardwareText(filepath.Join(dmi, "board_vendor"))
	d.BaseboardModel = readHardwareText(filepath.Join(dmi, "board_name"))
	d.BIOSVendor = readHardwareText(filepath.Join(dmi, "bios_vendor"))
	d.BIOSVersion = readHardwareText(filepath.Join(dmi, "bios_version"))
	d.BIOSDate = readHardwareText(filepath.Join(dmi, "bios_date"))
	d.Virtualization = virtualization(info)
	d.PhysicalNICs = readPhysicalNICs("/sys/class/net")
	info.Details = d
	return info
}

func hardwareUint(path string) uint64 {
	value, _ := strconv.ParseUint(blocklayout.Text(path), 10, 64)
	return value
}

func cpuTopology(d *protocol.HardwareDetails, path string) {
	entries, _ := os.ReadDir(path)
	sockets := make(map[string]bool)
	cores := make(map[string]bool)
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), "cpu")
		if _, err := strconv.Atoi(id); !ok || err != nil {
			continue
		}
		base := filepath.Join(path, entry.Name())
		if blocklayout.Text(filepath.Join(base, "online")) == "0" {
			continue
		}
		socket := blocklayout.Text(filepath.Join(base, "topology/physical_package_id"))
		if socket != "" && socket != "-1" {
			sockets[socket] = true
		}
		core := blocklayout.Text(filepath.Join(base, "topology/core_cpus_list"))
		if core == "" {
			coreID := blocklayout.Text(filepath.Join(base, "topology/core_id"))
			if socket == "" || coreID == "" || coreID == "-1" {
				continue
			}
			core = socket + ":" + coreID
		}
		cores[core] = true
	}
	d.CPUSockets, d.PhysicalCores = len(sockets), len(cores)
}

func readCPUCaches(d *protocol.HardwareDetails, path string) {
	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		base := filepath.Join(path, entry.Name())
		size := cacheBytes(blocklayout.Text(filepath.Join(base, "size")))
		switch blocklayout.Text(filepath.Join(base, "level")) {
		case "1":
			if blocklayout.Text(filepath.Join(base, "type")) == "Data" {
				d.L1DBytes = size
			}
		case "2":
			d.L2Bytes = max(d.L2Bytes, size)
		case "3":
			d.L3Bytes = max(d.L3Bytes, size)
		}
	}
}

func cacheBytes(value string) uint64 {
	if value == "" {
		return 0
	}
	scale := uint64(1)
	switch value[len(value)-1] {
	case 'K':
		scale = 1 << 10
	case 'M':
		scale = 1 << 20
	case 'G':
		scale = 1 << 30
	}
	if scale != 1 {
		value = value[:len(value)-1]
	}
	n, _ := strconv.ParseUint(value, 10, 64)
	return n * scale
}

func swapTypes(raw string) []string {
	var kinds []string
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || (fields[1] != "file" && fields[1] != "partition") {
			continue
		}
		kind := fields[1]
		if strings.HasPrefix(filepath.Base(fields[0]), "zram") && kind == "partition" {
			kind = "zram"
		}
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

func virtualization(info protocol.HardwareInfo) string {
	if info.Container {
		return "container"
	}
	model := strings.ToLower(info.Vendor + " " + info.Product)
	for _, kind := range []string{"wsl", "kvm", "qemu", "xen", "vmware", "virtualbox", "hyper-v", "virtual machine", "bhyve", "parallels", "amazon ec2"} {
		if strings.Contains(model, kind) {
			return kind
		}
	}
	if strings.Contains(strings.ToLower(blocklayout.Text("/proc/sys/kernel/osrelease")), "microsoft") {
		return "wsl"
	}
	if blocklayout.Text("/sys/hypervisor/type") != "" {
		return readHardwareText("/sys/hypervisor/type")
	}
	if cpuInfoHypervisor(blocklayout.Text("/proc/cpuinfo")) {
		return "vm"
	}
	return ""
}

func cpuInfoHypervisor(info string) bool {
	for line := range strings.SplitSeq(info, "\n") {
		key, value, ok := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case "flags", "Features":
			if ok && slices.Contains(strings.Fields(value), "hypervisor") {
				return true
			}
		}
	}
	return false
}

func readPhysicalNICs(path string) []protocol.PhysicalNIC {
	nics := []protocol.PhysicalNIC{}
	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		base := filepath.Join(path, entry.Name())
		if _, err := os.Stat(filepath.Join(base, "device")); err != nil {
			continue
		}
		driver := ""
		if link, err := os.Readlink(filepath.Join(base, "device/driver")); err == nil {
			driver = filepath.Base(link)
		}
		speed, err := strconv.ParseInt(blocklayout.Text(filepath.Join(base, "speed")), 10, 64)
		if err != nil || speed < 0 {
			speed = -1
		}
		nics = append(nics, protocol.PhysicalNIC{Name: entry.Name(), Driver: driver, SpeedMbps: speed,
			MTU: hardwareUint(filepath.Join(base, "mtu")), State: readHardwareText(filepath.Join(base, "operstate"))})
	}
	return nics
}

func ReadPhysicalDisks() ([]protocol.PhysicalDisk, error) {
	return readPhysicalDisks("/sys", "/proc/self/mountinfo", "/run/udev/data")
}

func readPhysicalDisks(sys, mountinfo, udev string) ([]protocol.PhysicalDisk, error) {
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
		byNumber[m.Number] = append(byNumber[m.Number], m)
	}
	result := []protocol.PhysicalDisk{}
	for _, d := range disks {
		disk := protocol.PhysicalDisk{Device: d.Name, SizeBytes: d.Bytes, Interface: diskInterface(d.Name),
			Model: readHardwareText(filepath.Join(d.Path, "device/model")), Vendor: readHardwareText(filepath.Join(d.Path, "device/vendor")),
			Unused: true, Empty: true, Volumes: []protocol.DiskVolume{}}
		for _, dev := range append([]blocklayout.Device{d.Device}, d.Children...) {
			volume := protocol.DiskVolume{Device: dev.Name, Parent: dev.Parent, Kind: dev.Kind,
				FS: hardwareText(blocklayout.Filesystem(udev, dev.Number))}
			for _, m := range byNumber[dev.Number] {
				if len(m.Path) > 4096 {
					continue
				}
				volume.Mounts = append(volume.Mounts, m.Path)
				volume.FS = hardwareText(m.FS)
			}
			disk.Unused = disk.Unused && len(volume.Mounts) == 0
			disk.Empty = disk.Empty && volume.FS == ""
			disk.Volumes = append(disk.Volumes, volume)
		}
		result = append(result, disk)
	}
	return result, nil
}

func diskInterface(name string) string {
	for _, pair := range [][2]string{{"vd", "virtio"}, {"sd", "SCSI"}, {"nvme", "NVMe"}, {"xvd", "Xen"}, {"mmcblk", "MMC"}, {"hd", "IDE"}} {
		if strings.HasPrefix(name, pair[0]) {
			return pair[1]
		}
	}
	return ""
}
