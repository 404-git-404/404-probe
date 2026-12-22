package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/systemchecks"
)

func TestSystemUpdateDiskFaultMarkerTracksStatus(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, systemchecks.SystemUpdateDiskFault)
		r := &Runner{config: Config{StatePath: filepath.Join(dir, "epoch")}}

		exists := func() bool {
			_, err := os.Lstat(marker)
			return !errors.Is(err, os.ErrNotExist)
		}
		step := func(status protocol.DiskHealthStatus) {
			rep := protocol.Report{HostHealth: &protocol.HostHealth{Disk: protocol.DiskHealth{Status: status}}}
			r.prepareSystemUpdate(&rep)
		}

		// DiskError creates marker.
		step(protocol.DiskError)
		if !exists() {
			t.Fatal("expected disk fault marker after DiskError")
		}
		// DiskUnknown leaves marker intact.
		step(protocol.DiskUnknown)
		if !exists() {
			t.Fatal("expected DiskUnknown to preserve existing marker")
		}
		// DiskOK removes marker.
		step(protocol.DiskOK)
		if exists() {
			t.Fatal("expected DiskOK to remove disk fault marker")
		}
		// DiskUnknown does not recreate marker.
		step(protocol.DiskUnknown)
		if exists() {
			t.Fatal("expected DiskUnknown not to recreate marker")
		}
		// Subsequent DiskError recreates marker, DiskOK removes again.
		step(protocol.DiskError)
		if !exists() {
			t.Fatal("expected second DiskError to recreate marker")
		}
		step(protocol.DiskOK)
		if exists() {
			t.Fatal("expected second DiskOK to remove marker")
		}
	})

	t.Run("legacy_marker_cleared_on_ok", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, systemchecks.SystemUpdateDiskFault)
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Fatal(err)
		}
		r := &Runner{config: Config{StatePath: filepath.Join(dir, "epoch")}}
		// DiskUnknown keeps legacy marker.
		r.prepareSystemUpdate(&protocol.Report{HostHealth: &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskUnknown}}})
		if _, err := os.Lstat(marker); err != nil {
			t.Fatalf("DiskUnknown removed legacy marker: %v", err)
		}
		// DiskOK removes legacy marker.
		r.prepareSystemUpdate(&protocol.Report{HostHealth: &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskOK}}})
		if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("DiskOK failed to remove legacy marker: err=%v", err)
		}
	})

	t.Run("async_report_io", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, systemchecks.SystemUpdateDiskFault)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := &Runner{config: Config{StatePath: filepath.Join(dir, "epoch")}}
		ioState := &reportIO{updateInput: make(chan systemUpdateInput, 1)}
		r.reportIO = ioState
		go r.runSystemUpdateIO(ctx, ioState)

		drive := func(status protocol.DiskHealthStatus) {
			rep := protocol.Report{HostHealth: &protocol.HostHealth{Disk: protocol.DiskHealth{Status: status}}}
			r.prepareSystemUpdate(&rep)
			r.observeSystemUpdate(rep, protocol.ReportResponse{Capabilities: protocol.ReportCapabilities{SystemUpdate: true}})
		}
		waitExists := func(want bool, desc string) {
			t.Helper()
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				_, err := os.Lstat(marker)
				got := !errors.Is(err, os.ErrNotExist)
				if got == want {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatalf("marker existence did not become %v (%s)", want, desc)
		}

		drive(protocol.DiskError)
		waitExists(true, "after DiskError")
		drive(protocol.DiskUnknown)
		time.Sleep(50 * time.Millisecond)
		waitExists(true, "after DiskUnknown")
		drive(protocol.DiskOK)
		waitExists(false, "after DiskOK")
	})
}

func TestSystemUpdateV190CapabilityGating(t *testing.T) {
	// Verify new Agent strips hypervisor and PackageCheck.LastUpdate when Server
	// does not advertise system_update_v190 (e.g., v1.8.5 Server), and includes
	// them once system_update_v190 is advertised.
	now := time.Now().UnixMilli()
	started, finished := now-1000, now
	makeReport := func() protocol.Report {
		return protocol.Report{
			SystemChecks: &protocol.SystemChecks{
				Supported:  true,
				Hypervisor: "pve",
				Packages: protocol.PackageCheck{
					Status:     protocol.CheckOK,
					Upgradable: 0,
					CheckedAt:  now,
					LastUpdate: &protocol.HostPackageUpdate{
						FinishedAt:    now - 5000,
						UpgradedCount: 1,
						Source:        protocol.HostUpdateManual,
					},
				},
			},
			SystemUpdateResult: &protocol.SystemUpdateResult{
				OperationID: "0123456789abcdef0123456789abcdef",
				State:       "succeeded",
				StartedAt:   &started,
				FinishedAt:  &finished,
				PackageCheck: &protocol.PackageCheck{
					Status:     protocol.CheckOK,
					Upgradable: 0,
					CheckedAt:  now,
					LastUpdate: &protocol.HostPackageUpdate{
						FinishedAt:    now - 5000,
						UpgradedCount: 1,
						Source:        protocol.HostUpdateAuto,
					},
				},
			},
		}
	}

	r := &Runner{reportV180: true, reportSystemUpdateV190: false}
	m := makeReport()
	r.stripSystemUpdateV190(&m)
	if m.SystemChecks.Hypervisor != "" || m.SystemChecks.Packages.LastUpdate != nil || m.SystemUpdateResult.PackageCheck.LastUpdate != nil {
		t.Fatalf("v1.8.5 Server should not receive v1.9.0 fields: checks=%+v result=%+v", m.SystemChecks, m.SystemUpdateResult.PackageCheck)
	}

	r.reportSystemUpdateV190 = true
	m2 := makeReport()
	r.stripSystemUpdateV190(&m2)
	if m2.SystemChecks.Hypervisor != "pve" || m2.SystemChecks.Packages.LastUpdate == nil || m2.SystemUpdateResult.PackageCheck.LastUpdate == nil {
		t.Fatalf("v1.9.0 Server should receive v1.9.0 fields: checks=%+v result=%+v", m2.SystemChecks, m2.SystemUpdateResult.PackageCheck)
	}
}

