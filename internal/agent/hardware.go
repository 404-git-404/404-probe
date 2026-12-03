package agent

import (
	"time"

	"404-probe/internal/collector"
	"404-probe/internal/protocol"
)

const hardwareInterval = 6 * time.Hour

type hardwareReports struct {
	supported bool
	current   *protocol.HardwareInfo
	sent      string
	next      time.Time
}

func (h *hardwareReports) prepare(now time.Time, read func() protocol.HardwareInfo) *protocol.HardwareReport {
	if !h.supported || now.Before(h.next) {
		return nil
	}
	if h.current == nil {
		current := read()
		h.current = &current
	}
	digest := h.current.Digest()
	report := &protocol.HardwareReport{Digest: digest}
	if digest != h.sent {
		report.Payload = h.current
	}
	return report
}

func (h *hardwareReports) accepted(sent *protocol.HardwareReport, response protocol.ReportResponse, now time.Time) {
	if !response.Capabilities.HardwareReport {
		*h = hardwareReports{}
		return
	}
	h.supported = true
	if sent != nil {
		h.sent, h.next = sent.Digest, now.Add(hardwareInterval)
	}
	if response.HardwareRequested {
		h.sent, h.next = "", time.Time{}
	} else if sent != nil {
		h.current = nil
	}
}

func (r *Runner) prepareHardware(report *protocol.Report, cores uint32) {
	if !r.hardware.supported {
		report.Disks = nil
		return
	}
	report.Hardware = r.hardware.prepare(time.Now(), func() protocol.HardwareInfo { return collector.ReadHardware(cores) })
	r.collectFinishedBenchmark()
	report.Benchmark = r.benchmark.pending()
}
