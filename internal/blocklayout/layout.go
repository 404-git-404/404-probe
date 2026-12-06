// Package blocklayout maps Linux physical disks to partitions, holders and mounts.
package blocklayout

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Device struct {
	Name, Number, Path, Kind string
	Parent                   string
}

type Disk struct {
	Device
	Bytes    uint64
	Children []Device
}

type Mount struct {
	Path, Number, FS string
	Source           string
	ID               uint64
	Writable         bool
	Root             bool
}

func ReadDisks(sys string) ([]Disk, error) {
	entries, err := os.ReadDir(filepath.Join(sys, "block"))
	if err != nil {
		return nil, err
	}
	var disks []Disk
	for _, entry := range entries {
		name := entry.Name()
		if excludedDisk(name) {
			continue
		}
		path := filepath.Join(sys, "block", name)
		sectors, _ := strconv.ParseUint(Text(filepath.Join(path, "size")), 10, 64)
		if sectors < 1<<21 || sectors > ^uint64(0)/512 {
			continue
		}
		if _, err := os.Stat(filepath.Join(path, "device")); err != nil {
			continue
		}
		d := Disk{Device: readDevice(path, "disk", ""), Bytes: sectors * 512}
		seen := map[string]bool{d.Name: true}
		d.Children = appendDevices(d.Children, d.Device, seen)
		disks = append(disks, d)
	}
	return disks, nil
}

func excludedDisk(name string) bool {
	for _, prefix := range []string{"loop", "ram", "zram", "sr", "dm-", "md"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func readDevice(path, kind, parent string) Device {
	return Device{filepath.Base(path), Text(filepath.Join(path, "dev")), path, kind, parent}
}

func appendDevices(dst []Device, parent Device, seen map[string]bool) []Device {
	for _, list := range []struct{ path, kind string }{
		{parent.Path, "partition"},
		{filepath.Join(parent.Path, "holders"), "holder"},
	} {
		children, _ := os.ReadDir(list.path)
		for _, child := range children {
			if seen[child.Name()] {
				continue
			}
			path := filepath.Join(list.path, child.Name())
			if list.kind == "partition" && Text(filepath.Join(path, "partition")) == "" {
				continue
			}
			d := readDevice(path, list.kind, parent.Name)
			if d.Number == "" {
				continue
			}
			seen[d.Name] = true
			dst = appendDevices(append(dst, d), d, seen)
		}
	}
	return dst
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func ReadMounts(path string) ([]Mount, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	visible := make(map[string]Mount)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		left, right, ok := strings.Cut(scanner.Text(), " - ")
		fields, super := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(super) < 3 {
			continue
		}
		path := mountEscapes.Replace(fields[4])
		id, _ := strconv.ParseUint(fields[0], 10, 64)
		visible[path] = Mount{Path: path, Number: fields[2], FS: super[0],
			Source: mountEscapes.Replace(super[1]), ID: id, Writable: hasRW(fields[5]) && hasRW(super[2]),
			Root: fields[3] == "/" || super[0] == "btrfs"}
	}
	mounts := make([]Mount, 0, len(visible))
	for _, m := range visible {
		mounts = append(mounts, m)
	}
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].Path < mounts[j].Path })
	return mounts, scanner.Err()
}

// Filesystems such as btrfs can expose an anonymous device number in mountinfo.
// Use the block source in that case so the mount maps back to the physical disk.
func ResolveMountDevices(sys string, mounts []Mount) {
	for i := range mounts {
		m := &mounts[i]
		if !strings.HasPrefix(m.Number, "0:") || !strings.HasPrefix(m.Source, "/dev/") {
			continue
		}
		source, err := filepath.EvalSymlinks(m.Source)
		if err != nil {
			continue
		}
		if number := Text(filepath.Join(sys, "class/block", filepath.Base(source), "dev")); number != "" {
			m.Number = number
		}
	}
}

func hasRW(options string) bool {
	return strings.Contains(","+options+",", ",rw,")
}

func Text(path string) string {
	raw, _ := os.ReadFile(path)
	return strings.TrimSpace(string(raw))
}

func Filesystem(udev, number string) string {
	if number == "" {
		return ""
	}
	for line := range strings.SplitSeq(Text(filepath.Join(udev, "b"+number)), "\n") {
		if value, ok := strings.CutPrefix(line, "E:ID_FS_TYPE="); ok {
			return value
		}
	}
	return ""
}
