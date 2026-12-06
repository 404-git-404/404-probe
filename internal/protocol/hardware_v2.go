package protocol

import "encoding/json"

type HardwareDetails struct {
	Arch            string         `json:"arch"`
	CPUSockets      int            `json:"cpu_sockets,omitempty"`
	PhysicalCores   int            `json:"physical_cores,omitempty"`
	CPUThreads      int            `json:"cpu_threads,omitempty"`
	FrequencyMHz    uint64         `json:"frequency_mhz,omitempty"`
	L1DBytes        uint64         `json:"l1d_bytes,omitempty"`
	L2Bytes         uint64         `json:"l2_bytes,omitempty"`
	L3Bytes         uint64         `json:"l3_bytes,omitempty"`
	SwapTypes       []string       `json:"swap_types,omitempty"`
	PhysicalDisks   []PhysicalDisk `json:"physical_disks"`
	PhysicalNICs    []PhysicalNIC  `json:"physical_nics"`
	BaseboardVendor string         `json:"baseboard_vendor,omitempty"`
	BaseboardModel  string         `json:"baseboard_model,omitempty"`
	BIOSVendor      string         `json:"bios_vendor,omitempty"`
	BIOSVersion     string         `json:"bios_version,omitempty"`
	BIOSDate        string         `json:"bios_date,omitempty"`
	Virtualization  string         `json:"virtualization,omitempty"`
}

type PhysicalDisk struct {
	Device    string       `json:"device"`
	SizeBytes uint64       `json:"size_bytes"`
	Model     string       `json:"model,omitempty"`
	Vendor    string       `json:"vendor,omitempty"`
	Interface string       `json:"interface,omitempty"`
	Unused    bool         `json:"unused"`
	Empty     bool         `json:"empty"`
	Volumes   []DiskVolume `json:"volumes"`
}

type DiskVolume struct {
	Device string   `json:"device"`
	Parent string   `json:"parent,omitempty"`
	Kind   string   `json:"kind"`
	FS     string   `json:"fs,omitempty"`
	Mounts []string `json:"mounts,omitempty"`
}

type PhysicalNIC struct {
	Name      string `json:"name"`
	Driver    string `json:"driver,omitempty"`
	SpeedMbps int64  `json:"speed_mbps"`
	MTU       uint64 `json:"mtu"`
	State     string `json:"state,omitempty"`
}

type VolumeUsage struct {
	Mount      string `json:"mount"`
	UsedBytes  uint64 `json:"used_bytes"`
	TotalBytes uint64 `json:"total_bytes"`
}

func (details HardwareDetails) validSize() bool {
	// Keep headroom for legacy mounted usage and other options in a report.
	data, err := json.Marshal(details)
	return err == nil && len(data) <= 96<<10
}
