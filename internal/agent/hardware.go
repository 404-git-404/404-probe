package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"time"

	"404-probe/internal/collector"
	"404-probe/internal/protocol"
)

const hardwareInterval = 6 * time.Hour
const diskInventoryInterval = 5 * time.Minute

type hardwareSample struct {
	info       protocol.HardwareInfo
	diskDigest [sha256.Size]byte
	machineID  string
}

type hardwareReports struct {
	supported              bool
	current                *protocol.HardwareInfo
	sent                   string
	next                   time.Time
	diskSent, diskPrepared [sha256.Size]byte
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
		h.diskSent = h.diskPrepared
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
	if r.reportIO != nil {
		now := time.Now()
		if sample := r.reportIO.hardware.Load(); sample != nil {
			r.hardware.diskPrepared = [sha256.Size]byte{}
			info := sample.info
			if r.reportV180 {
				report.MachineIDHash = sample.machineID
				r.hardware.diskPrepared = sample.diskDigest
			} else {
				info.Details = nil
			}
			if r.hardware.diskSent != r.hardware.diskPrepared {
				r.hardware.next = time.Time{}
				r.hardware.current = nil
			}
			report.Hardware = r.hardware.prepare(now, func() protocol.HardwareInfo { return info })
		}
		report.Benchmark = r.reportIO.benchmark.Load()
		if !r.reportV180 {
			report.Benchmark = nil
		}
	} else {
		report.Hardware = r.hardware.prepare(time.Now(), func() protocol.HardwareInfo { return collector.ReadHardware(cores) })
		r.collectFinishedBenchmark()
		report.Benchmark = r.benchmark.pending()
	}
}

func (r *Runner) runHardwareIO(ctx context.Context, io *reportIO) {
	ticker := time.NewTicker(diskInventoryInterval)
	defer ticker.Stop()
	var sample hardwareSample
	var disks []protocol.PhysicalDisk
	var next time.Time
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(next) {
			sample.info = collector.ReadHardwareV2()
			next = now.Add(hardwareInterval)
		}
		if sample.machineID == "" {
			sample.machineID = readMachineIDHash("/etc/machine-id")
		}
		if sample.info.Details != nil {
			if current, err := collector.ReadPhysicalDisks(); err == nil {
				disks = current
			}
			details := *sample.info.Details
			details.PhysicalDisks = disks
			sample.info.Details = &details
			raw, _ := json.Marshal(disks)
			sample.diskDigest = sha256.Sum256(raw)
		}
		published := sample
		io.hardware.Store(&published)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func readMachineIDHash(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(data))
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != 16 || id == "00000000000000000000000000000000" {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.ToLower(id)))
	return hex.EncodeToString(sum[:])
}
