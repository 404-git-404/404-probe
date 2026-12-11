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
	Status      string   `json:"status,omitempty"`
	Mount       string   `json:"mount,omitempty"`
	Device      string   `json:"device"`
	MedianUS    float64  `json:"median_us"`
	SeqMedianUS *float64 `json:"seq_median_us"`
	Samples     int      `json:"samples"`
	MeasuredAt  int64    `json:"measured_at"`
}

const (
	DiskMediaUnmounted   = "unmounted"
	DiskMediaReadOnly    = "read_only"
	DiskMediaNoSpace     = "insufficient_space"
	DiskMediaWriteSlow   = "write_too_slow"
	DiskMediaUnavailable = "unavailable"
	DiskMediaLatency     = "latency_only"
	DiskMediaHDD         = "hdd"
	DiskMediaSSD         = "ssd"
)

// ClassifyDiskMedia classifies a measured disk from random and adjacent read medians in microseconds.
func ClassifyDiskMedia(randomUS float64, adjacentUS *float64) string {
	switch {
	case randomUS <= 0:
		return DiskMediaUnavailable
	case randomUS <= 1000:
		return DiskMediaSSD
	case randomUS >= 10000 || (randomUS >= 3000 && adjacentUS != nil && *adjacentUS > 0 && randomUS / *adjacentUS >= 8):
		return DiskMediaHDD
	default:
		return DiskMediaLatency
	}
}

type HardwareInfo struct {
	Details   *HardwareDetails `json:"details,omitempty"`
	CPUModel  string           `json:"cpu_model"`
	CPUCores  uint32           `json:"cpu_cores"`
	CPUFlags  []string         `json:"cpu_flags"`
	Vendor    string           `json:"vendor"`
	Product   string           `json:"product"`
	Container bool             `json:"container"`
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
	if p.CPUCores > 4096 || len(p.CPUFlags) > 8 || !hardwareText(p.CPUModel, 128) || !hardwareText(p.Vendor, 128) || !hardwareText(p.Product, 128) || p.Details != nil && !p.Details.validSize() || p.Digest() != h.Digest {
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
		if probe.Status != "" {
			if !validID(probe.Device, 128) || strings.Contains(probe.Device, "/") ||
				!validReportTimestamp(probe.MeasuredAt) || probe.Mount != "" &&
				(!strings.HasPrefix(probe.Mount, "/") || !hardwareText(probe.Mount, 4096)) {
				return errors.New("invalid disk media probe")
			}
			switch probe.Status {
			case DiskMediaUnmounted, DiskMediaReadOnly, DiskMediaNoSpace, DiskMediaWriteSlow, DiskMediaUnavailable:
				if probe.Samples != 0 || probe.MedianUS != 0 || probe.SeqMedianUS != nil {
					return errors.New("unexpected disk media latency")
				}
				continue
			case DiskMediaLatency, DiskMediaHDD, DiskMediaSSD:
				if probe.Samples < 32 || probe.Samples > 64 || probe.SeqMedianUS == nil {
					return errors.New("incomplete disk media sample")
				}
			default:
				return errors.New("invalid disk media status")
			}
		}
		if !validID(probe.Device, 128) || strings.Contains(probe.Device, "/") || !positiveMetric(probe.MedianUS) || probe.Samples < 1 || probe.Samples > 64 || !validReportTimestamp(probe.MeasuredAt) {
			return errors.New("invalid disk media probe")
		}
		if probe.SeqMedianUS != nil && !positiveMetric(*probe.SeqMedianUS) {
			return errors.New("invalid sequential disk media latency")
		}
	}
	return nil
}

const BenchmarkFormat = 4
const BenchmarkMaxDurationMS = 60_000

type BenchmarkResult struct {
	Format             int      `json:"format,omitempty"`
	RunID              string   `json:"run_id"`
	MeasuredAt         int64    `json:"measured_at"`
	DurationMS         int64    `json:"duration_ms"`
	CPUSingle          *float64 `json:"cpu_single"`
	CPUMulti           *float64 `json:"cpu_multi"`
	CPUThreads         int      `json:"cpu_threads,omitempty"`
	MemGBPS            *float64 `json:"mem_gbps"`
	MemThreads         int      `json:"mem_threads,omitempty"`
	MemBufferBytes     uint64   `json:"mem_buffer_bytes,omitempty"`
	DiskRandReadUS     *float64 `json:"disk_rand_read_us,omitempty"`
	DiskRandWriteUS    *float64 `json:"disk_rand_write_us,omitempty"`
	DiskRandReadP90US  *float64 `json:"disk_rand_read_p90_us,omitempty"`
	DiskRandWriteP90US *float64 `json:"disk_rand_write_p90_us,omitempty"`
	DiskRandReadMBPS   *float64 `json:"disk_rand_read_mbps,omitempty"`
	DiskRandWriteMBPS  *float64 `json:"disk_rand_write_mbps,omitempty"`
	DiskRandReadIOPS   *float64 `json:"disk_rand_read_iops,omitempty"`
	DiskRandWriteIOPS  *float64 `json:"disk_rand_write_iops,omitempty"`
	DiskTestBytes      uint64   `json:"disk_test_bytes,omitempty"`
	DiskSeqReadMBPS    *float64 `json:"disk_seq_read_mbps"`
	DiskSeqWriteMBPS   *float64 `json:"disk_seq_write_mbps"`
	Skipped            []string `json:"skipped"`
	HighLoad           bool     `json:"high_load"`
	Container          bool     `json:"container"`
	Trigger            string   `json:"trigger"`
}

func (b BenchmarkResult) Validate() error {
	maxDuration := int64(BenchmarkMaxDurationMS)
	if b.Format == 0 || b.Format == 2 {
		maxDuration = 20_000
	}
	if !validID(b.RunID, 128) || !validReportTimestamp(b.MeasuredAt) || b.DurationMS < 0 || b.DurationMS > maxDuration || (b.Trigger != "schedule" && b.Trigger != "manual") || len(b.Skipped) > 16 {
		return errors.New("invalid benchmark result")
	}
	if b.Format != 0 && b.Format != 2 && b.Format != 3 && b.Format != BenchmarkFormat ||
		b.MemBufferBytes != 0 && (b.MemBufferBytes < 32<<20 || b.MemBufferBytes > 256<<20) {
		return errors.New("invalid benchmark format or memory buffer")
	}
	if b.CPUThreads < 0 || b.CPUThreads > 1024 || b.MemThreads < 0 || b.MemThreads > 1024 ||
		b.DiskTestBytes != 0 && (b.DiskTestBytes < 64<<20 || b.DiskTestBytes > 256<<20 || b.DiskTestBytes%4096 != 0) {
		return errors.New("invalid benchmark threads or disk size")
	}
	if b.Format == BenchmarkFormat && (b.DiskRandReadUS != nil || b.DiskRandWriteUS != nil || b.DiskRandReadP90US != nil || b.DiskRandWriteP90US != nil) {
		return errors.New("invalid benchmark latency fields")
	}
	for _, value := range []*float64{b.CPUSingle, b.CPUMulti, b.MemGBPS, b.DiskRandReadUS, b.DiskRandWriteUS, b.DiskRandReadP90US, b.DiskRandWriteP90US, b.DiskRandReadMBPS, b.DiskRandWriteMBPS, b.DiskRandReadIOPS, b.DiskRandWriteIOPS, b.DiskSeqReadMBPS, b.DiskSeqWriteMBPS} {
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
