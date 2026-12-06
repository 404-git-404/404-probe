package agent

import (
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestPhysicalDiskStallRequiresPendingIOWithoutCompletions(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	var state physicalStallState
	state.observe("vdb", now, 0, 5, 9)
	state.observe("vdb", now.Add(time.Minute), 3, 5, 9)
	if !state.active.IsZero() {
		t.Fatal("first positive in-flight sample does not establish 60 seconds")
	}
	state.observe("vdb", now.Add(2*time.Minute), 5, 5, 9)
	if !state.active.Equal(now.Add(time.Minute)) {
		t.Fatalf("stall start = %v", state.active)
	}
	state.observe("vdb", now.Add(3*time.Minute), 4, 6, 9)
	if !state.active.IsZero() || state.completed.Device != "vdb" ||
		state.completed.StartedAt != now.Add(time.Minute).UnixMilli() || state.completed.EndedAt != now.Add(3*time.Minute).UnixMilli() {
		t.Fatalf("recovery = %+v", state)
	}
}

func TestPhysicalDiskStallRoundsTickerToOriginalCadence(t *testing.T) {
	start := time.Now()
	var state physicalStallState
	state.observe("vdb", start, 0, 5, 9)
	first := physicalSampleTime(start, start.Add(time.Minute+10*time.Microsecond))
	second := physicalSampleTime(start, start.Add(2*time.Minute-10*time.Microsecond))
	state.observe("vdb", first, 1, 5, 9)
	state.observe("vdb", second, 1, 5, 9)
	if !state.active.Equal(start.Add(time.Minute)) {
		t.Fatalf("ticker skew deferred a full minute of stalled I/O: %+v", state)
	}
}

func TestRootFileAndPhysicalStallsMergeThroughRecovery(t *testing.T) {
	var reports diskStallReports
	root := protocol.DiskStall{Device: "vda", StartedAt: 5_000}
	phys := protocol.DiskStall{Device: "vda", StartedAt: 10_000}
	other := protocol.DiskStall{Device: "vdb", StartedAt: 20_000}
	if current := reports.update(70_000, []protocol.DiskStall{root, phys, other}); len(current) != 2 {
		t.Fatalf("overlap produced extra event: %+v", current)
	}
	root.EndedAt = 80_000
	if current := reports.update(90_000, []protocol.DiskStall{root, phys, other}); len(current) != 2 || current[1].EndedAt != 0 {
		t.Fatalf("root recovered before physical disk: %+v", current)
	}
	phys.EndedAt = 100_000
	current := reports.update(105_000, []protocol.DiskStall{root, phys, other})
	if len(current) != 2 || current[1].Device != "vda" || current[1].StartedAt != 5_000 ||
		current[1].EndedAt != 100_000 || current[1].DurationSeconds != 95 {
		t.Fatalf("merged recovery event: %+v", current)
	}
}
