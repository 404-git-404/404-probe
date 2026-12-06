package agent

import (
	"cmp"
	"slices"
	"time"

	"404-probe/internal/protocol"
)

type diskStallSample struct {
	physical     []protocol.DiskStall
	probeDevices []string
}

type diskStallReports struct {
	lastAt int64
	events []protocol.DiskStall
}

func (r *Runner) prepareDiskStalls(report *protocol.Report) {
	if !r.reportV180 || r.reportIO == nil {
		return
	}
	var events []protocol.DiskStall
	sample := r.reportIO.diskStalls.Load()
	if sample != nil {
		events = append(events, sample.physical...)
	}
	if report.HostHealth != nil {
		disk := report.HostHealth.Disk
		devices := []string{""}
		if sample != nil && len(sample.probeDevices) != 0 {
			devices = sample.probeDevices
		}
		for _, device := range devices {
			if disk.ProbeStallStartedAt != 0 {
				events = append(events, protocol.DiskStall{Device: device, StartedAt: disk.ProbeStallStartedAt, EndedAt: disk.ProbeStallEndedAt})
			}
			if disk.StalledSince != 0 {
				events = append(events, protocol.DiskStall{Device: device, StartedAt: disk.StalledSince})
			}
		}
	}
	report.DiskStalls = r.diskStallReports.update(time.Now().UnixMilli(), events)
}

func (r *diskStallReports) update(now int64, current []protocol.DiskStall) []protocol.DiskStall {
	events := make([]protocol.DiskStall, 0, len(r.events)+len(current))
	for _, old := range r.events {
		if old.EndedAt == 0 {
			// Rebuild live intervals from this sample. A source disappearing
			// from sysfs leaves a closed interval at the last known sample.
			old.EndedAt = max(r.lastAt, old.StartedAt)
		}
		events = append(events, old)
	}
	events = append(events, current...)
	slices.SortFunc(events, func(a, b protocol.DiskStall) int {
		return cmp.Or(cmp.Compare(a.Device, b.Device), cmp.Compare(a.StartedAt, b.StartedAt))
	})
	var merged []protocol.DiskStall
	for _, event := range events {
		if len(merged) > 0 {
			previous := &merged[len(merged)-1]
			if previous.Device == event.Device && (previous.EndedAt == 0 || event.StartedAt <= previous.EndedAt) {
				if previous.EndedAt == 0 || event.EndedAt == 0 {
					previous.EndedAt = 0
				} else {
					previous.EndedAt = max(previous.EndedAt, event.EndedAt)
				}
				continue
			}
		}
		merged = append(merged, event)
	}
	// Retain the newest intervals after an outage. Live intervals take precedence.
	slices.SortFunc(merged, func(a, b protocol.DiskStall) int {
		if (a.EndedAt == 0) != (b.EndedAt == 0) {
			return cmp.Compare(a.EndedAt, b.EndedAt)
		}
		return cmp.Or(cmp.Compare(b.StartedAt, a.StartedAt), cmp.Compare(a.Device, b.Device))
	})
	merged = merged[:min(len(merged), 128)]
	for i := range merged {
		event := &merged[i]
		end := event.EndedAt
		if end == 0 {
			end = now
		}
		event.DurationSeconds = max(0, end-event.StartedAt) / 1000
	}
	r.lastAt, r.events = now, merged
	return merged
}
