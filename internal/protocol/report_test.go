package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func validProtocolReport() Report {
	return Report{
		AgentID: "agent", Epoch: 1, SessionID: "session", Sequence: 1, CollectedAt: time.Now().UnixMilli(),
		Hostname: "host", OS: "linux", Arch: "amd64", BootID: "boot",
		RAMTotal: 1, DiskTotal: 1,
	}
}

func TestOptionalHostHealthReport(t *testing.T) {
	legacy := validProtocolReport()
	data, err := json.Marshal(legacy)
	if err != nil || bytes.Contains(data, []byte(`"host_health"`)) || legacy.Validate() != nil {
		t.Fatalf("legacy report: %s, %v", data, err)
	}
	r := legacy
	r.OS = ""
	if r.Validate() == nil {
		t.Fatal("legacy reports still require a system name")
	}
	r.HostHealth = &HostHealth{OSReadFailed: true, Disk: DiskHealth{
		Status: DiskError, Reasons: []DiskHealthReason{DiskStalled}, StartedAt: r.CollectedAt, StalledSince: r.CollectedAt,
	}}
	data, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&decoded); err != nil || decoded.Validate() != nil {
		t.Fatalf("host health report: %s, %v, %v", data, err, decoded.Validate())
	}
	for name, change := range map[string]func(*DiskHealth){
		"enum":             func(d *DiskHealth) { d.Status = "green" },
		"reason":           func(d *DiskHealth) { d.Reasons = []DiskHealthReason{DiskStalled, "other"} },
		"duplicates":       func(d *DiskHealth) { d.Reasons = []DiskHealthReason{DiskStalled, DiskStalled} },
		"timestamp":        func(d *DiskHealth) { d.StartedAt = -1 },
		"duration":         func(d *DiskHealth) { d.ProbeMS = -1 },
		"stall":            func(d *DiskHealth) { d.StalledSince = 0 },
		"filesystem limit": func(d *DiskHealth) { d.Filesystems = make([]DiskFilesystem, 3) },
		"counter limit": func(d *DiskHealth) {
			count := ^uint64(0)
			d.Filesystems = []DiskFilesystem{{Scope: "root", Ext4Errors: &count}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := r
			disk := r.HostHealth.Disk
			change(&disk)
			r.HostHealth = &HostHealth{OSReadFailed: true, Disk: disk}
			if r.Validate() == nil {
				t.Fatal("accepted invalid host health")
			}
		})
	}
}

func TestOptionalLinuxTelemetryIsBackwardCompatibleAndValidated(t *testing.T) {
	report := validProtocolReport()
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"cpu_steal_percent", "disk_read_rate", "disk_write_rate", "disk_busy_percent"} {
		if strings.Contains(string(encoded), field) {
			t.Fatalf("old Agent payload unexpectedly contains %s", field)
		}
	}
	invalid := math.Inf(1)
	report.DiskReadRate = &invalid
	if report.Validate() == nil {
		t.Fatal("non-finite disk rate accepted")
	}
	over := 101.0
	report = validProtocolReport()
	report.CPUStealPercent = &over
	if report.Validate() == nil {
		t.Fatal("out-of-range CPU steal accepted")
	}
}

func TestOptionalCountryCodeIsBackwardCompatibleAndValidated(t *testing.T) {
	report := validProtocolReport()
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "country_code") {
		t.Fatalf("old Agent payload unexpectedly contains country_code: %s", encoded)
	}
	for _, invalid := range []string{"us", "USA", "ÅX", "U1", "AA", "ZZ"} {
		report.CountryCode = invalid
		if report.Validate() == nil {
			t.Fatalf("invalid country code %q accepted", invalid)
		}
	}
	report.CountryCode = "US"
	if err := report.Validate(); err != nil {
		t.Fatalf("valid country code rejected: %v", err)
	}
}

func TestManagementCapabilitiesAreOptionalAndExplicitlyNegotiated(t *testing.T) {
	report := validProtocolReport()
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "management_capabilities") {
		t.Fatalf("unnegotiated report unexpectedly contains management capabilities: %s", encoded)
	}
	report.Management = &AgentManagementCapabilities{RemoteRemoval: true, CountryCodeLookup: true}
	encoded, err = json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Management == nil || !decoded.Management.RemoteRemoval || !decoded.Management.CountryCodeLookup {
		t.Fatalf("management capabilities did not round-trip: %+v", decoded.Management)
	}
}

func TestNetworkCountersAreOptionalAndRoundTrip(t *testing.T) {
	report := validProtocolReport()
	legacy, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacy), "network_counters") {
		t.Fatalf("legacy payload unexpectedly contains network counters: %s", legacy)
	}
	report.RXBytes, report.TXBytes = 19, 31
	report.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{
		{Name: "eth0", RXBytes: 19, TXBytes: 31},
	}}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("valid v1 report rejected after round trip: %v", err)
	}
	if decoded.NetworkCounters == nil || decoded.NetworkCounters.Version != 1 || len(decoded.NetworkCounters.Interfaces) != 1 || decoded.NetworkCounters.Interfaces[0].Name != "eth0" {
		t.Fatalf("network counters did not round-trip: %+v", decoded.NetworkCounters)
	}
	report.RXBytes, report.TXBytes = 0, 0
	report.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{}}
	if err := report.Validate(); err != nil {
		t.Fatalf("valid empty v1 set rejected: %v", err)
	}
}

func TestNetworkCounterV1RequiresExplicitInterfaceListInJSON(t *testing.T) {
	base, err := json.Marshal(validProtocolReport())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		value string
		valid bool
	}{
		{name: "missing", value: `{"version":1}`},
		{name: "null", value: `{"version":1,"interfaces":null}`},
		{name: "empty array", value: `{"version":1,"interfaces":[]}`, valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(base, &payload); err != nil {
				t.Fatal(err)
			}
			payload["network_counters"] = json.RawMessage(test.value)
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var report Report
			if err := json.Unmarshal(encoded, &report); err != nil {
				t.Fatal(err)
			}
			err = report.Validate()
			if test.valid && err != nil {
				t.Fatalf("explicit empty list rejected: %v", err)
			}
			if !test.valid && err == nil {
				t.Fatal("incomplete v1 interface list accepted")
			}
		})
	}
}

func TestNetworkCountersRejectInvalidVersionNamesAndSums(t *testing.T) {
	max := uint64(math.MaxInt64)
	invalidSets := []struct {
		name   string
		report Report
	}{
		{"version", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 2}
			return r
		}()},
		{"null interface list", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1}
			return r
		}()},
		{"duplicate", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: "eth0"}, {Name: "eth0"}}}
			return r
		}()},
		{"empty name", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: " "}}}
			return r
		}()},
		{"trimmed name", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: " eth0"}}}
			return r
		}()},
		{"control name", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: "eth\n0"}}}
			return r
		}()},
		{"long name", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: strings.Repeat("x", 129)}}}
			return r
		}()},
		{"interface int64", func() Report {
			r := validProtocolReport()
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: "eth0", RXBytes: max + 1}}}
			return r
		}()},
		{"too many", func() Report {
			r := validProtocolReport()
			counters := make([]NetworkInterfaceCounter, 257)
			for i := range counters {
				counters[i].Name = fmt.Sprintf("eth%d", i)
			}
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: counters}
			return r
		}()},
		{"aggregate mismatch", func() Report {
			r := validProtocolReport()
			r.RXBytes = 2
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: "eth0", RXBytes: 1}}}
			return r
		}()},
		{"sum exceeds int64", func() Report {
			r := validProtocolReport()
			r.RXBytes = max
			r.NetworkCounters = &NetworkCounterSet{Version: 1, Interfaces: []NetworkInterfaceCounter{{Name: "eth0", RXBytes: max}, {Name: "eth1", RXBytes: 1}}}
			return r
		}()},
	}
	for _, test := range invalidSets {
		t.Run(test.name, func(t *testing.T) {
			if err := test.report.Validate(); err == nil {
				t.Fatal("invalid network counter set accepted")
			}
		})
	}
}

func TestReportRequiresEpochAndSequence(t *testing.T) {
	report := validProtocolReport()
	report.Epoch = 0
	if report.Validate() == nil {
		t.Fatal("zero epoch accepted")
	}
	report = validProtocolReport()
	report.Sequence = 0
	if report.Validate() == nil {
		t.Fatal("zero sequence accepted")
	}
	if err := validProtocolReport().Validate(); err != nil {
		t.Fatalf("valid report rejected: %v", err)
	}
}

func TestSystemChecksHypervisorAndHostPackageUpdateValidation(t *testing.T) {
	now := time.Now().UnixMilli()
	valid := SystemChecks{
		Supported:  true,
		Hypervisor: "pve",
		Packages: PackageCheck{
			Status:     CheckOK,
			Upgradable: 0,
			LastUpdate: &HostPackageUpdate{FinishedAt: now, UpgradedCount: 2, Source: HostUpdateManual},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid v1.9.0 checks rejected: %v", err)
	}
	validAuto := valid
	validAuto.Packages.LastUpdate = &HostPackageUpdate{FinishedAt: now, UpgradedCount: 1, Source: HostUpdateAuto, Failed: true}
	if err := validAuto.Validate(); err != nil {
		t.Fatalf("valid auto failed update rejected: %v", err)
	}

	invalidHypervisor := valid
	invalidHypervisor.Hypervisor = "vmware"
	if invalidHypervisor.Validate() == nil {
		t.Fatal("invalid hypervisor accepted")
	}

	invalidSource := valid
	invalidSource.Packages.LastUpdate = &HostPackageUpdate{FinishedAt: now, UpgradedCount: 1, Source: "panel"}
	if invalidSource.Validate() == nil {
		t.Fatal("invalid host update source accepted")
	}

	invalidCount := valid
	invalidCount.Packages.LastUpdate = &HostPackageUpdate{FinishedAt: now, UpgradedCount: -1, Source: HostUpdateManual}
	if invalidCount.Validate() == nil {
		t.Fatal("negative upgraded count accepted")
	}

	invalidTime := valid
	invalidTime.Packages.LastUpdate = &HostPackageUpdate{FinishedAt: 0, UpgradedCount: 1, Source: HostUpdateManual}
	if invalidTime.Validate() == nil {
		t.Fatal("zero finished_at accepted")
	}
}
