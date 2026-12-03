package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
)

const MaxReportedDisks = 16

type DiskUsage struct {
	Mount  string `json:"mount"`
	Source string `json:"source"`
	Device string `json:"device"`
	FS     string `json:"fs"`
	Total  uint64 `json:"total"`
	Used   uint64 `json:"used"`
	Model  string `json:"model"`
}

type DiskMediaProbe struct {
	Device      string   `json:"device"`
	MedianUS    float64  `json:"median_us"`
	SeqMedianUS *float64 `json:"seq_median_us"`
	Samples     int      `json:"samples"`
	MeasuredAt  int64    `json:"measured_at"`
}

type HardwareInfo struct {
	CPUModel  string   `json:"cpu_model"`
	CPUCores  uint32   `json:"cpu_cores"`
	CPUFlags  []string `json:"cpu_flags"`
	Vendor    string   `json:"vendor"`
	Product   string   `json:"product"`
	Container bool     `json:"container"`
}

type HardwareReport struct {
	Digest  string        `json:"digest"`
	Payload *HardwareInfo `json:"payload,omitempty"`
}

func (h HardwareInfo) Digest() string {
	data, _ := json.Marshal(h)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (h HardwareReport) Validate() error {
	digest, err := hex.DecodeString(h.Digest)
	if err != nil || len(digest) != sha256.Size || h.Digest != strings.ToLower(h.Digest) {
		return errors.New("invalid hardware digest")
	}
	if h.Payload == nil {
		return nil
	}
	p := h.Payload
	if p.CPUCores > 4096 || len(p.CPUFlags) > 8 || !hardwareText(p.CPUModel, 128) || !hardwareText(p.Vendor, 128) || !hardwareText(p.Product, 128) || p.Digest() != h.Digest {
		return errors.New("invalid hardware payload")
	}
	for i, flag := range p.CPUFlags {
		if !slices.Contains([]string{"aes", "avx2", "avx512f", "sha2"}, flag) || slices.Contains(p.CPUFlags[:i], flag) {
			return errors.New("invalid hardware CPU flags")
		}
	}
	return nil
}

func hardwareText(s string, limit int) bool {
	return len(s) <= limit && !strings.ContainsRune(s, 0)
}

func validateDisks(disks []DiskUsage) error {
	if len(disks) > MaxReportedDisks {
		return errors.New("too many disks")
	}
	for _, d := range disks {
		if !strings.HasPrefix(d.Mount, "/") || !hardwareText(d.Mount, 4096) || !hardwareText(d.Source, 4096) || !hardwareText(d.Device, 128) || !hardwareText(d.FS, 128) || !hardwareText(d.Model, 128) || d.Total == 0 || d.Used > d.Total {
			return errors.New("invalid disk usage")
		}
	}
	return nil
}

func ValidateDiskMedia(probes []DiskMediaProbe) error {
	if len(probes) > 256 {
		return errors.New("too many disk media probes")
	}
	for _, probe := range probes {
		if !validID(probe.Device, 128) || strings.Contains(probe.Device, "/") || !positiveMetric(probe.MedianUS) || probe.Samples < 1 || probe.Samples > 64 || !validReportTimestamp(probe.MeasuredAt) {
			return errors.New("invalid disk media probe")
		}
		if probe.SeqMedianUS != nil && !positiveMetric(*probe.SeqMedianUS) {
			return errors.New("invalid sequential disk media latency")
		}
	}
	return nil
}

type BenchmarkResult struct {
	RunID            string   `json:"run_id"`
	MeasuredAt       int64    `json:"measured_at"`
	DurationMS       int64    `json:"duration_ms"`
	CPUSingle        *float64 `json:"cpu_single"`
	CPUMulti         *float64 `json:"cpu_multi"`
	MemGBPS          *float64 `json:"mem_gbps"`
	DiskRandReadUS   *float64 `json:"disk_rand_read_us"`
	DiskRandWriteUS  *float64 `json:"disk_rand_write_us"`
	DiskSeqReadMBPS  *float64 `json:"disk_seq_read_mbps"`
	DiskSeqWriteMBPS *float64 `json:"disk_seq_write_mbps"`
	Skipped          []string `json:"skipped"`
	HighLoad         bool     `json:"high_load"`
	Container        bool     `json:"container"`
	Trigger          string   `json:"trigger"`
}

func (b BenchmarkResult) Validate() error {
	if !validID(b.RunID, 128) || !validReportTimestamp(b.MeasuredAt) || b.DurationMS < 0 || b.DurationMS > 20_000 || (b.Trigger != "schedule" && b.Trigger != "manual") || len(b.Skipped) > 16 {
		return errors.New("invalid benchmark result")
	}
	for _, value := range []*float64{b.CPUSingle, b.CPUMulti, b.MemGBPS, b.DiskRandReadUS, b.DiskRandWriteUS, b.DiskSeqReadMBPS, b.DiskSeqWriteMBPS} {
		if value != nil && !positiveMetric(*value) {
			return errors.New("invalid benchmark metric")
		}
	}
	for _, skip := range b.Skipped {
		if !validID(skip, 64) {
			return errors.New("invalid benchmark skip reason")
		}
	}
	return nil
}

func positiveMetric(value float64) bool { return value > 0 && !math.IsInf(value, 0) }

func validReportTimestamp(ms int64) bool {
	return ms > 0 && ms <= time.Now().Add(24*time.Hour).UnixMilli()
}

type BenchmarkRequest struct {
	Nonce string `json:"nonce"`
}
