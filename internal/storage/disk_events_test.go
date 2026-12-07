package storage

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func TestDiskEventsMergeUnmappedProbeWithPhysicalStall(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	now := time.Now().Truncate(time.Millisecond)
	start := now.Add(-time.Minute).UnixMilli()
	physical := protocol.DiskStall{Device: "sda", StartedAt: start + 2000}
	post := func(sequence uint64, at time.Time, fill func(*protocol.Report)) {
		t.Helper()
		report := validReport(id, 1, "session", "boot", sequence, 100, 200)
		report.CollectedAt = at.UnixMilli()
		fill(&report)
		if _, ok, reason, err := s.ProcessReport(t.Context(), id, report, at); err != nil || !ok {
			t.Fatalf("report %d: accepted=%t reason=%q err=%v", sequence, ok, reason, err)
		}
	}
	check := func(at time.Time, device string, end, probeMS int64) {
		t.Helper()
		events, err := s.ReadDiskEvents(t.Context(), id, at)
		if err != nil || len(events) != 1 {
			t.Fatalf("events = %+v, err=%v", events, err)
		}
		got := events[0]
		if got.Kind != "stall" || got.Reason != "stall" || got.Device != device ||
			!got.Root || got.StartedAt != start || got.ProbeMS != probeMS {
			t.Fatalf("unexpected merged interval: %+v", got)
		}
		if end == 0 && got.EndedAt != nil || end != 0 && (got.EndedAt == nil || *got.EndedAt != end) {
			t.Fatalf("interval end = %v, want %d", got.EndedAt, end)
		}
	}
	post(1, now, func(r *protocol.Report) {
		r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{
			Status: protocol.DiskError, Reasons: []protocol.DiskHealthReason{protocol.DiskStalled},
			StartedAt: start, StalledSince: start,
		}}
	})
	check(now, "", 0, 0)
	post(2, now.Add(time.Second), func(r *protocol.Report) {
		hw := &protocol.HardwareInfo{Details: &protocol.HardwareDetails{PhysicalDisks: []protocol.PhysicalDisk{
			{Device: "sda", Volumes: []protocol.DiskVolume{{Mounts: []string{"/"}}}},
		}}}
		r.Hardware = &protocol.HardwareReport{Digest: hw.Digest(), Payload: hw}
		r.DiskStalls = []protocol.DiskStall{physical}
	})
	check(now.Add(time.Second), "sda", 0, 0)
	end := now.Add(15 * time.Second)
	probeMS := end.UnixMilli() - start
	physical.EndedAt = end.UnixMilli()
	recovered := func(r *protocol.Report) {
		r.DiskStalls = []protocol.DiskStall{physical}
		r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{
			Status: protocol.DiskOK, CheckedAt: physical.EndedAt, ProbeMS: probeMS,
		}}
	}
	post(3, end, recovered)
	check(end, "sda", physical.EndedAt, probeMS)
	post(4, end.Add(time.Second), recovered)
	check(end.Add(time.Second), "sda", physical.EndedAt, probeMS)
}

func TestMigration52ImportsLegacyDiskStallTimestamp(t *testing.T) {
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	started, stalled := now.Add(-time.Minute).UnixMilli(), now.Add(-2*time.Minute).UnixMilli()
	type fixture struct {
		id   string
		want int64
	}
	var devices []fixture
	for i, value := range []any{nil, 0, "", stalled} {
		ctx := t.Context()
		id := fmt.Sprintf("%032x", i+1)
		if err := s.AddAgent(ctx, id, "fixture", auth.Hash(id), now); err != nil {
			t.Fatal(err)
		}
		report := validReport(id, 1, "session", "boot", 1, 100, 200)
		if _, ok, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !ok {
			t.Fatalf("fixture report: accepted=%t reason=%q err=%v", ok, reason, err)
		}
		disk := map[string]any{"status": "error", "started_at": started, "reasons": []string{"stalled"}}
		want := started
		if value != nil {
			disk["stalled_since"] = value
			if ms, ok := value.(int64); ok {
				want = ms
			}
		}
		encoded, err := json.Marshal(map[string]any{"current": map[string]any{"disk": disk}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, "UPDATE agent_state SET host_health_json=? WHERE agent_id=?", string(encoded), id); err != nil {
			t.Fatal(err)
		}
		devices = append(devices, fixture{id, want})
	}
	rewindV180Fixture(t, s.db)
	if err := s.migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, device := range devices {
		events, err := s.ReadDiskEvents(t.Context(), device.id, now)
		if err != nil || len(events) != 1 || events[0].Reason != "stall" || !events[0].Root || events[0].StartedAt != device.want {
			t.Fatalf("legacy stall: events=%+v err=%v, want started_at=%d", events, err, device.want)
		}
	}
}

func TestDiskEventsCloseOpenStallsAfterAgentRestart(t *testing.T) {
	for _, restart := range []string{"epoch", "boot"} {
		t.Run(restart, func(t *testing.T) {
			s, id, _ := testStore(t, ":memory:")
			defer s.Close()
			now := time.Now().Truncate(time.Millisecond)
			start := now.Add(-time.Minute).UnixMilli()
			post := func(epoch, sequence uint64, boot string, at time.Time, fill func(*protocol.Report)) {
				t.Helper()
				report := validReport(id, epoch, fmt.Sprintf("session-%d", epoch), boot, sequence, 100, 200)
				report.CollectedAt = at.UnixMilli()
				fill(&report)
				if _, ok, reason, err := s.ProcessReport(t.Context(), id, report, at); err != nil || !ok {
					t.Fatalf("report %d/%d: accepted=%t reason=%q err=%v", epoch, sequence, ok, reason, err)
				}
			}
			ends := func(at time.Time) map[string]*int64 {
				t.Helper()
				events, err := s.ReadDiskEvents(t.Context(), id, at)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]*int64{}
				for _, event := range events {
					if event.Kind == "stall" {
						got[event.Device] = event.EndedAt
					}
				}
				return got
			}
			stalled := func(r *protocol.Report) {
				r.DiskStalls = []protocol.DiskStall{{Device: "vda", StartedAt: start}, {Device: "vdb", StartedAt: start}}
				r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{
					Status: protocol.DiskError, Reasons: []protocol.DiskHealthReason{protocol.DiskStalled},
					StartedAt: start, StalledSince: start,
				}}
			}
			post(1, 1, "boot-1", now, stalled)
			lastBefore := now.Add(time.Second)
			post(1, 2, "boot-1", lastBefore, stalled)
			epoch, boot := uint64(2), "boot-1"
			if restart == "boot" {
				epoch, boot = 1, "boot-2"
			}
			sequence := uint64(1)
			if restart == "boot" {
				sequence = 3
			}
			// The first report after the restart has no complete probe yet.
			post(epoch, sequence, boot, now.Add(3*time.Minute), func(r *protocol.Report) {
				r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskUnknown}}
			})
			if got := ends(now.Add(3 * time.Minute)); got["vda"] != nil || got["vdb"] != nil {
				t.Fatalf("an unknown probe closed stalls: %+v", got)
			}
			healthyAt := now.Add(4 * time.Minute)
			post(epoch, sequence+1, boot, healthyAt, func(r *protocol.Report) {
				// The data disk is stalled again in the new process.
				r.DiskStalls = []protocol.DiskStall{{Device: "vdb", StartedAt: healthyAt.Add(-20 * time.Second).UnixMilli()}}
				r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskOK, CheckedAt: healthyAt.UnixMilli(), ProbeMS: 5}}
			})
			got := ends(healthyAt)
			if got["vda"] == nil || *got["vda"] != lastBefore.UnixMilli() {
				t.Fatalf("vda interval end = %v, want %d", got["vda"], lastBefore.UnixMilli())
			}
			if got["vdb"] != nil {
				t.Fatalf("a device the new process reports as stalled was closed: %v", *got["vdb"])
			}
			// The marker is consumed once: a later restart without open
			// intervals from before it must not close the live vdb interval.
			post(epoch, sequence+2, boot, healthyAt.Add(time.Minute), func(r *protocol.Report) {
				r.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: protocol.DiskOK, CheckedAt: healthyAt.Add(time.Minute).UnixMilli(), ProbeMS: 5}}
			})
			if got := ends(healthyAt.Add(time.Minute)); got["vdb"] != nil {
				t.Fatalf("vdb closed without a restart: %v", *got["vdb"])
			}
		})
	}
}
