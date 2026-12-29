package protocol

import (
	"errors"
	"math"
	"strings"
	"time"
)

const MaxReportBytes = 64 << 10
const MaxReportResponseBytes = 32 << 10
const MaxSystemReportBytes = 256 << 10
const MaxInventoryReportBytes = MaxSystemReportBytes + MaxSecuritySnapshotBytes + MaxSingboxStructureBytes + 4096
const SystemCheckHeader = "X-404-Probe-System-Checks"
const RootInventoryHeader = "X-404-Probe-Root-Inventory"
const AgentPreviousExitHeader = "X-404-Probe-Previous-Exit"
const AgentExitClean = "clean"
const AgentExitUnclean = "unclean"
const AgentPausedReportInterval = time.Minute

type Report struct {
	MachineIDHash      string               `json:"machine_id_sha256,omitempty"`
	RAMAvailable       *uint64              `json:"ram_available_bytes,omitempty"`
	VolumeUsage        []VolumeUsage        `json:"volume_usage,omitempty"`
	DiskStalls         []DiskStall          `json:"disk_stalls,omitempty"`
	SystemUpdate       string               `json:"system_update,omitempty"`
	SystemUpdateResult *SystemUpdateResult  `json:"system_update_result,omitempty"`
	Disks              []DiskUsage          `json:"disks,omitempty"`
	Hardware           *HardwareReport      `json:"hardware,omitempty"`
	Benchmark          *BenchmarkResult     `json:"benchmark,omitempty"`
	PublicEgress       *PublicEgress        `json:"public_egress,omitempty"`
	NetworkQualityV2   *QualityCapabilities `json:"network_quality_v2,omitempty"`
	NetworkQuality     bool                 `json:"network_quality,omitempty"`
	// QualityTargetsHeader is set by the Server from the X-404-Probe-Quality-Targets request header.
	// It is never part of the wire format.
	QualityTargetsHeader bool                         `json:"-"`
	PreviousExit         string                       `json:"-"` // Set from AgentPreviousExitHeader.
	AgentID              string                       `json:"agent_id"`
	Epoch                uint64                       `json:"epoch"`
	SessionID            string                       `json:"session_id"`
	Sequence             uint64                       `json:"sequence"`
	CollectedAt          int64                        `json:"collected_at"`
	Hostname             string                       `json:"hostname"`
	OS                   string                       `json:"os"`
	Arch                 string                       `json:"arch"`
	AgentVersion         string                       `json:"agent_version,omitempty"`
	AgentUpgradeCapable  bool                         `json:"agent_upgrade_capable,omitempty"`
	AgentUpgradeV2       bool                         `json:"agent_upgrade_v2,omitempty"`
	AgentUpdaterHealth   *UpdaterHealth               `json:"agent_updater_health,omitempty"`
	Management           *AgentManagementCapabilities `json:"management_capabilities,omitempty"`
	BootID               string                       `json:"boot_id"`
	Uptime               uint64                       `json:"uptime"`
	CPUPercent           float64                      `json:"cpu_percent"`
	CPUStealPercent      *float64                     `json:"cpu_steal_percent,omitempty"`
	CPUCores             uint32                       `json:"cpu_cores,omitempty"`
	Load1                float64                      `json:"load1"`
	Load5                float64                      `json:"load5"`
	Load15               float64                      `json:"load15"`
	RAMUsed              uint64                       `json:"ram_used"`
	RAMTotal             uint64                       `json:"ram_total"`
	RAMPercent           float64                      `json:"ram_percent"`
	SwapUsed             uint64                       `json:"swap_used"`
	SwapTotal            uint64                       `json:"swap_total"`
	SwapPercent          float64                      `json:"swap_percent"`
	DiskUsed             uint64                       `json:"disk_used"`
	DiskTotal            uint64                       `json:"disk_total"`
	DiskPercent          float64                      `json:"disk_percent"`
	DiskReadRate         *float64                     `json:"disk_read_rate,omitempty"`
	DiskWriteRate        *float64                     `json:"disk_write_rate,omitempty"`
	DiskBusyPercent      *float64                     `json:"disk_busy_percent,omitempty"`
	CountryCode          string                       `json:"country_code,omitempty"`
	RXBytes              uint64                       `json:"rx_bytes"`
	TXBytes              uint64                       `json:"tx_bytes"`
	NetworkCounters      *NetworkCounterSet           `json:"network_counters,omitempty"`
	SystemChecks         *SystemChecks                `json:"system_checks,omitempty"`
	HostHealth           *HostHealth                  `json:"host_health,omitempty"`
}

// NetworkCounterSet carries per-interface cumulative counters. Version zero
// is represented by a nil pointer on Report for legacy Agents.
type NetworkCounterSet struct {
	Version    uint32                    `json:"version"`
	Interfaces []NetworkInterfaceCounter `json:"interfaces"`
}

type NetworkInterfaceCounter struct {
	Name    string `json:"name"`
	RXBytes uint64 `json:"rx_bytes"`
	TXBytes uint64 `json:"tx_bytes"`
}

// AgentManagementCapabilities are opt-in fields sent only after the Server
// advertises support for management capability reports.
type AgentManagementCapabilities struct {
	RemoteRemoval     bool `json:"remote_removal"`
	RemoteUninstall   bool `json:"remote_uninstall,omitempty"`
	CountryCodeLookup bool `json:"country_code_lookup"`
	// Reboot is sent only to a Server that advertises the reboot capability.
	Reboot bool `json:"reboot,omitempty"`
}

func (r Report) Validate() error {
	if r.MachineIDHash != "" && !validLowerHexIdentifier(r.MachineIDHash, 64) {
		return errors.New("invalid machine ID hash")
	}
	if r.RAMAvailable != nil && *r.RAMAvailable > r.RAMTotal || len(r.VolumeUsage) > 128 || len(r.DiskStalls) > 128 {
		return errors.New("invalid hardware telemetry")
	}
	for _, volume := range r.VolumeUsage {
		if !strings.HasPrefix(volume.Mount, "/") || !hardwareText(volume.Mount, 4096) || volume.TotalBytes == 0 || volume.UsedBytes > volume.TotalBytes {
			return errors.New("invalid volume usage")
		}
	}
	for _, stall := range r.DiskStalls {
		if !hardwareText(stall.Device, 128) || !validReportTimestamp(stall.StartedAt) || stall.EndedAt != 0 &&
			(!validReportTimestamp(stall.EndedAt) || stall.EndedAt < stall.StartedAt) || stall.DurationSeconds < 0 {
			return errors.New("invalid disk stall")
		}
	}
	switch r.SystemUpdate {
	case "", SystemUpdateAvailable, SystemUpdateNeedsSetup, SystemUpdateUnsupported:
	default:
		return errors.New("invalid system update capability")
	}
	if r.SystemUpdateResult != nil {
		if err := r.SystemUpdateResult.Validate(); err != nil {
			return err
		}
	}
	if err := validateDisks(r.Disks); err != nil {
		return err
	}
	if r.Hardware != nil {
		if err := r.Hardware.Validate(); err != nil {
			return err
		}
	}
	if r.Benchmark != nil {
		if err := r.Benchmark.Validate(); err != nil {
			return err
		}
	}
	if !r.AgentUpdaterHealth.Valid() {
		return errors.New("invalid updater health")
	}
	if r.NetworkQualityV2 != nil {
		if err := r.NetworkQualityV2.Validate(); err != nil {
			return err
		}
	}
	if !validID(r.AgentID, 128) || !validID(r.SessionID, 128) || !validID(r.BootID, 256) {
		return errors.New("agent_id, session_id and boot_id are required and must be reasonably sized")
	}
	if r.Epoch == 0 || r.Sequence == 0 {
		return errors.New("epoch and sequence must be greater than zero")
	}
	if r.CPUCores > 4096 {
		return errors.New("cpu_cores is outside the supported range")
	}
	if !validReportTimestamp(r.CollectedAt) {
		return errors.New("collected_at is invalid")
	}
	if r.SystemChecks != nil {
		if err := r.SystemChecks.Validate(); err != nil {
			return err
		}
	}
	if r.HostHealth != nil {
		if err := r.HostHealth.Validate(); err != nil {
			return err
		}
	}
	missingOS := r.OS == "" && r.HostHealth != nil && r.HostHealth.OSReadFailed
	if !validText(r.Hostname, 255) || (!missingOS && !validText(r.OS, 128)) || !validText(r.Arch, 64) {
		return errors.New("hostname, os and arch are required and must be reasonably sized")
	}
	if r.AgentVersion != "" && (!validText(r.AgentVersion, 64) || strings.TrimSpace(r.AgentVersion) != r.AgentVersion) {
		return errors.New("agent_version is invalid")
	}
	if r.CountryCode != "" && !ValidCountryCode(r.CountryCode) {
		return errors.New("country_code must be a supported uppercase ISO alpha-2 code")
	}
	for _, v := range []float64{r.CPUPercent, r.RAMPercent, r.SwapPercent, r.DiskPercent} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100.01 {
			return errors.New("percent values must be finite and between 0 and 100")
		}
	}
	for _, value := range []*float64{r.CPUStealPercent, r.DiskBusyPercent} {
		if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 || *value > 100.01) {
			return errors.New("optional percent values must be finite and between 0 and 100")
		}
	}
	for _, value := range []*float64{r.DiskReadRate, r.DiskWriteRate} {
		if value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0) {
			return errors.New("disk rates must be finite and non-negative")
		}
	}
	for _, v := range []float64{r.Load1, r.Load5, r.Load15} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return errors.New("load values must be finite and non-negative")
		}
	}
	if r.RAMUsed > r.RAMTotal || r.SwapUsed > r.SwapTotal || r.DiskUsed > r.DiskTotal {
		return errors.New("used bytes cannot exceed total bytes")
	}
	if err := r.validateNetworkCounters(); err != nil {
		return err
	}
	return nil
}

func (r Report) validateNetworkCounters() error {
	if r.NetworkCounters == nil {
		return nil
	}
	return r.NetworkCounters.Validate(r.RXBytes, r.TXBytes)
}

// Validate checks a v1 interface snapshot and verifies its totals match the
// aggregate values carried by the surrounding report.
func (set NetworkCounterSet) Validate(rxBytes, txBytes uint64) error {
	if set.Version != 1 {
		return errors.New("network counter version is unsupported")
	}
	if set.Interfaces == nil {
		return errors.New("network interface list is required")
	}
	if len(set.Interfaces) > 256 {
		return errors.New("too many network interfaces")
	}
	const max = uint64(math.MaxInt64)
	seen := make(map[string]struct{}, len(set.Interfaces))
	var rxTotal, txTotal uint64
	for _, counter := range set.Interfaces {
		if counter.Name == "" || len(counter.Name) > 128 || strings.TrimSpace(counter.Name) != counter.Name || strings.ContainsAny(counter.Name, "\x00\r\n") {
			return errors.New("network interface name is invalid")
		}
		if _, ok := seen[counter.Name]; ok {
			return errors.New("network interface names must be unique")
		}
		seen[counter.Name] = struct{}{}
		if counter.RXBytes > max || counter.TXBytes > max {
			return errors.New("network interface counter exceeds SQLite integer range")
		}
		if counter.RXBytes > max-rxTotal || counter.TXBytes > max-txTotal {
			return errors.New("network interface counter sum exceeds SQLite integer range")
		}
		rxTotal += counter.RXBytes
		txTotal += counter.TXBytes
	}
	if rxTotal != rxBytes || txTotal != txBytes {
		return errors.New("network interface counters do not match aggregate counters")
	}
	return nil
}

func validID(s string, max int) bool {
	s = strings.TrimSpace(s)
	return s != "" && len(s) <= max && !strings.ContainsAny(s, "\x00\r\n")
}

func validText(s string, max int) bool { return validID(s, max) }

type ReportResponse struct {
	UninstallRequest     *AgentUninstallRequest `json:"uninstall_request,omitempty"`
	RebootRequest        *RebootRequest         `json:"reboot_request,omitempty"`
	SystemUpdateRequest  *SystemUpdateRequest   `json:"system_update_request,omitempty"`
	SystemUpdateAck      string                 `json:"system_update_ack,omitempty"`
	HardwareRequested    bool                   `json:"hardware_requested,omitempty"`
	BenchmarkEnabled     *bool                  `json:"benchmark_enabled,omitempty"`
	BenchmarkRequest     *BenchmarkRequest      `json:"benchmark_request,omitempty"`
	BenchmarkAck         string                 `json:"benchmark_ack,omitempty"`
	RootInventoryRequest *RootInventoryRequest  `json:"root_inventory_request,omitempty"`
	SystemServerTime     int64                  `json:"system_server_time,omitempty"`
	SystemCheckSettings  *SystemCheckSettings   `json:"system_check_settings,omitempty"`
	NetworkQuality       *QualityConfig         `json:"network_quality,omitempty"`
	Accepted             bool                   `json:"accepted"`
	Reason               string                 `json:"reason,omitempty"`
	Capabilities         ReportCapabilities     `json:"capabilities,omitzero"`
	Pending              ReportPending          `json:"pending,omitzero"`
	Revs                 *ReportRevs            `json:"revs,omitempty"`
	// BackfillSince answers BackfillHeader: the collected_at the Server held
	// before storing this report. Omitted when it held none.
	BackfillSince int64 `json:"backfill_since,omitempty"`
}

type ReportCapabilities struct {
	TrafficV185           bool `json:"traffic_v185,omitempty"`
	HABackfillV190        bool `json:"ha_backfill_v190,omitempty"`
	AgentV180             bool `json:"agent_v180,omitempty"`
	Reboot                bool `json:"reboot,omitempty"`
	SystemUpdate          bool `json:"system_update,omitempty"`
	SystemUpdateV190      bool `json:"system_update_v190,omitempty"`
	HardwareReport        bool `json:"hardware_report,omitempty"`
	RootInventory         bool `json:"root_inventory,omitempty"`
	UpdaterHealthReport   bool `json:"updater_health_report,omitempty"`
	PublicEgressReport    bool `json:"public_egress_report,omitempty"`
	NetworkQualityStaged  bool `json:"network_quality_staged,omitempty"`
	NetworkQualityV2      bool `json:"network_quality_v2,omitempty"`
	AgentUpgradeV2        bool `json:"agent_upgrade_v2,omitempty"`
	NetworkQuality        bool `json:"network_quality,omitempty"`
	AgentVersionReport    bool `json:"agent_version_report,omitempty"`
	LinuxMetricsReport    bool `json:"linux_metrics_report,omitempty"`
	CountryCodeReport     bool `json:"country_code_report,omitempty"`
	AgentUpgrade          bool `json:"agent_upgrade,omitempty"`
	InteractiveControl    bool `json:"interactive_control,omitempty"`
	OutboundGraph         bool `json:"outbound_graph,omitempty"`
	CanvasControl         bool `json:"canvas_control,omitempty"`
	GoogleStatus          bool `json:"google_status,omitempty"`
	PublicEgressJob       bool `json:"public_egress_job,omitempty"`
	PublicEgressSites     bool `json:"public_egress_sites,omitempty"`
	Security              bool `json:"security,omitempty"`
	ManagementReport      bool `json:"management_capabilities_report,omitempty"`
	NetworkCountersReport bool `json:"network_counters_report,omitempty"`
	HostHealthReport      bool `json:"host_health_report,omitempty"`

	// GoogleStatusChinaSignal: the Server accepts a YouTube cn result that keeps the page region and
	// the premium_unavailable_notice field. Without it an Agent reports the older Region=CN shape.
	GoogleStatusChinaSignal bool `json:"google_status_china_signal,omitempty"`

	// NetworkQualityUserTargets answers the X-404-Probe-Quality-Targets header: the Server accepts
	// the second negotiation step (the "targets" capability).
	NetworkQualityUserTargets bool `json:"network_quality_user_targets,omitempty"`
}
