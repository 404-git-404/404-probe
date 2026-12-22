package protocol

import "sort"

// TrafficSample is what one measurement contributes to a traffic increment. The
// Server and the Agent's backfill buffer count traffic with the same rules.
type TrafficSample struct {
	BootID     string
	Version    uint32
	RXBytes    uint64
	TXBytes    uint64
	Interfaces []NetworkInterfaceCounter // sorted by name when Version is 1
}

// NewTrafficSample copies the counters out of a report.
func NewTrafficSample(r Report) TrafficSample {
	out := TrafficSample{BootID: r.BootID, RXBytes: r.RXBytes, TXBytes: r.TXBytes}
	if r.NetworkCounters != nil {
		out.Version = 1
		out.Interfaces = append(make([]NetworkInterfaceCounter, 0, len(r.NetworkCounters.Interfaces)), r.NetworkCounters.Interfaces...)
		sort.Slice(out.Interfaces, func(i, j int) bool { return out.Interfaces[i].Name < out.Interfaces[j].Name })
	}
	return out
}

// TrafficDelta returns the traffic between two samples. A reboot or a change of
// counter format counts nothing. Interfaces are counted one by one: a new or
// removed interface and a counter that went backwards add nothing. partial
// reports that the increment does not cover everything.
func TrafficDelta(previous, current TrafficSample) (rx, tx uint64, partial bool) {
	if previous.BootID != current.BootID || previous.Version != current.Version {
		return 0, 0, true
	}
	if current.Version == 0 {
		if current.RXBytes < previous.RXBytes || current.TXBytes < previous.TXBytes {
			return 0, 0, true
		}
		return current.RXBytes - previous.RXBytes, current.TXBytes - previous.TXBytes, false
	}
	before := make(map[string]NetworkInterfaceCounter, len(previous.Interfaces))
	for _, counter := range previous.Interfaces {
		before[counter.Name] = counter
	}
	names := make(map[string]struct{}, len(current.Interfaces))
	for _, counter := range current.Interfaces {
		names[counter.Name] = struct{}{}
		old, ok := before[counter.Name]
		if !ok || counter.RXBytes < old.RXBytes || counter.TXBytes < old.TXBytes {
			partial = true
			continue
		}
		rx += counter.RXBytes - old.RXBytes
		tx += counter.TXBytes - old.TXBytes
	}
	for name := range before {
		if _, ok := names[name]; !ok {
			partial = true
		}
	}
	return rx, tx, partial
}
