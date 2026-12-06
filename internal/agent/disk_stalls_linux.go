package agent

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/blocklayout"
	"404-probe/internal/protocol"
)

const physicalStallInterval = time.Minute

type physicalStallState struct {
	read, written uint64
	since, active time.Time
	completed     protocol.DiskStall
}

func (s *physicalStallState) observe(device string, now time.Time, inflight, read, written uint64) {
	advanced := read > s.read || written > s.written
	reset := read < s.read || written < s.written
	s.read, s.written = read, written
	if advanced || reset {
		if !s.active.IsZero() {
			s.completed = protocol.DiskStall{Device: device, StartedAt: s.active.UnixMilli(), EndedAt: now.UnixMilli()}
			s.active = time.Time{}
		}
		s.since = time.Time{}
	}
	if !s.active.IsZero() {
		return
	}
	if inflight == 0 {
		s.since = time.Time{}
	} else if s.since.IsZero() {
		s.since = now
	} else if now.Sub(s.since) >= physicalStallInterval {
		s.active = s.since
	}
}

func (r *Runner) runPhysicalStallIO(ctx context.Context, io *reportIO) {
	start := time.Now()
	now := start
	ticker := time.NewTicker(physicalStallInterval)
	defer ticker.Stop()
	states := make(map[string]*physicalStallState)
	for ctx.Err() == nil {
		if sample, ok := samplePhysicalStalls("/sys", "/proc/self/mountinfo", filepath.Dir(r.config.StatePath), states, now); ok {
			io.diskStalls.Store(&sample)
		}
		select {
		case <-ctx.Done():
			return
		case tick := <-ticker.C:
			now = physicalSampleTime(start, tick)
		}
	}
}

// Ticker delivery can reconstruct a timestamp with sub-interval skew. Snap
// to the original monotonic cadence, including when Go coalesces missed ticks.
func physicalSampleTime(start, tick time.Time) time.Time {
	return start.Add(tick.Sub(start).Round(physicalStallInterval))
}

func samplePhysicalStalls(sys, mountinfo, dataDir string, states map[string]*physicalStallState, now time.Time) (diskStallSample, bool) {
	disks, err := blocklayout.ReadDisks(sys)
	if err != nil {
		return diskStallSample{}, false
	}
	mounts, _ := blocklayout.ReadMounts(mountinfo)
	blocklayout.ResolveMountDevices(sys, mounts)
	root := deepestMount(mounts, dataDir)
	var sample diskStallSample
	current := make(map[string]bool, len(disks))
	for _, d := range disks {
		if root != "" && backsDevice(d, root) {
			sample.probeDevices = append(sample.probeDevices, d.Name)
		}
		current[d.Name] = true
		inflight, ok := readCounterFields(filepath.Join(d.Path, "inflight"), 0, 1)
		totals, valid := readCounterFields(filepath.Join(d.Path, "stat"), 0, 4)
		state := states[d.Name]
		if state == nil {
			state = &physicalStallState{}
			states[d.Name] = state
		}
		if ok && valid {
			state.observe(d.Name, now, inflight[0]+inflight[1], totals[0], totals[1])
		} else if state.active.IsZero() {
			state.since = time.Time{}
		}
		if state.completed.StartedAt != 0 {
			sample.physical = append(sample.physical, state.completed)
		}
		if !state.active.IsZero() {
			sample.physical = append(sample.physical, protocol.DiskStall{Device: d.Name, StartedAt: state.active.UnixMilli()})
		}
	}
	for device := range states {
		if !current[device] {
			delete(states, device)
		}
	}
	return sample, true
}

func deepestMount(mounts []blocklayout.Mount, dir string) string {
	if !filepath.IsAbs(dir) {
		dir, _ = filepath.Abs(dir)
	}
	var best blocklayout.Mount
	for _, mount := range mounts {
		if len(mount.Path) > len(best.Path) && (mount.Path == "/" || dir == mount.Path || strings.HasPrefix(dir, mount.Path+"/")) {
			best = mount
		}
	}
	return best.Number
}

func backsDevice(disk blocklayout.Disk, number string) bool {
	if disk.Number == number {
		return true
	}
	for _, child := range disk.Children {
		if child.Number == number {
			return true
		}
	}
	return false
}

func readCounterFields(path string, first, second int) ([2]uint64, bool) {
	fields := strings.Fields(blocklayout.Text(path))
	if len(fields) <= second {
		return [2]uint64{}, false
	}
	a, aErr := strconv.ParseUint(fields[first], 10, 64)
	b, bErr := strconv.ParseUint(fields[second], 10, 64)
	return [2]uint64{a, b}, aErr == nil && bErr == nil
}
