package protocol

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestDiskMediaSequentialMedianIsOptionalAndPositive(t *testing.T) {
	var probe DiskMediaProbe
	err := json.Unmarshal([]byte(`{"device":"vda","median_us":8000,"samples":64,"measured_at":1700000000000}`), &probe)
	if err != nil || probe.SeqMedianUS != nil || ValidateDiskMedia([]DiskMediaProbe{probe}) != nil {
		t.Fatalf("legacy probe = %+v, err = %v", probe, err)
	}
	for _, invalid := range []float64{0, -1, math.Inf(1), math.NaN()} {
		probe.SeqMedianUS = &invalid
		if ValidateDiskMedia([]DiskMediaProbe{probe}) == nil {
			t.Fatalf("accepted invalid sequential median %v", invalid)
		}
	}
}

func TestDiskUsageRejectsInvalidReports(t *testing.T) {
	valid := DiskUsage{Mount: "/data", Source: "/dev/vda1", Device: "vda", FS: "ext4", Model: "fixture", Total: 100, Used: 50}
	if err := validateDisks([]DiskUsage{valid}); err != nil {
		t.Fatal(err)
	}
	many := make([]DiskUsage, MaxReportedDisks+1)
	for i := range many {
		many[i] = valid
	}
	if err := validateDisks(many); err == nil {
		t.Fatal("accepted more than 16 disks")
	}
	for name, mutate := range map[string]func(*DiskUsage){
		"relative mount": func(d *DiskUsage) { d.Mount = "data" },
		"empty mount":    func(d *DiskUsage) { d.Mount = "" },
		"long mount":     func(d *DiskUsage) { d.Mount = "/" + strings.Repeat("m", 4096) },
		"long source":    func(d *DiskUsage) { d.Source = strings.Repeat("s", 4097) },
		"long device":    func(d *DiskUsage) { d.Device = strings.Repeat("d", 129) },
		"long fs":        func(d *DiskUsage) { d.FS = strings.Repeat("f", 129) },
		"long model":     func(d *DiskUsage) { d.Model = strings.Repeat("m", 129) },
		"zero total":     func(d *DiskUsage) { d.Total, d.Used = 0, 0 },
		"excess used":    func(d *DiskUsage) { d.Used = d.Total + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			disk := valid
			mutate(&disk)
			if err := validateDisks([]DiskUsage{disk}); err == nil {
				t.Fatalf("accepted %+v", disk)
			}
		})
	}
}

func TestHardwareReportRejectsInvalidDigestAndPayload(t *testing.T) {
	valid := HardwareInfo{CPUModel: "fixture", CPUCores: 2, CPUFlags: []string{"aes"}}
	if err := (HardwareReport{Digest: valid.Digest(), Payload: &valid}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, digest := range []string{"invalid", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("f", 64)} {
		if err := (HardwareReport{Digest: digest, Payload: &valid}).Validate(); err == nil {
			t.Fatalf("accepted digest %q", digest)
		}
	}
	for name, mutate := range map[string]func(*HardwareInfo){
		"long model":     func(h *HardwareInfo) { h.CPUModel = strings.Repeat("m", 129) },
		"long vendor":    func(h *HardwareInfo) { h.Vendor = strings.Repeat("v", 129) },
		"long product":   func(h *HardwareInfo) { h.Product = strings.Repeat("p", 129) },
		"unknown flag":   func(h *HardwareInfo) { h.CPUFlags = []string{"ssse3"} },
		"duplicate flag": func(h *HardwareInfo) { h.CPUFlags = []string{"aes", "aes"} },
	} {
		t.Run(name, func(t *testing.T) {
			info := valid
			mutate(&info)
			if err := (HardwareReport{Digest: info.Digest(), Payload: &info}).Validate(); err == nil {
				t.Fatalf("accepted %+v", info)
			}
		})
	}
}

func TestBenchmarkResultRejectsInvalidMetricsAndMetadata(t *testing.T) {
	now := time.Now()
	metric := 1.0
	valid := BenchmarkResult{RunID: "run", Trigger: "manual", MeasuredAt: now.UnixMilli(), DurationMS: 20_000, CPUSingle: &metric}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -1} {
		result := valid
		for _, metric := range []**float64{&result.CPUSingle, &result.CPUMulti, &result.MemGBPS, &result.DiskRandReadUS, &result.DiskRandWriteUS, &result.DiskSeqReadMBPS, &result.DiskSeqWriteMBPS} {
			previous := *metric
			*metric = &invalid
			if err := result.Validate(); err == nil {
				t.Errorf("accepted metric %v in %+v", invalid, result)
			}
			*metric = previous
		}
	}
	for name, mutate := range map[string]func(*BenchmarkResult){
		"negative duration": func(r *BenchmarkResult) { r.DurationMS = -1 },
		"excess duration":   func(r *BenchmarkResult) { r.DurationMS = 20_001 },
		"unknown trigger":   func(r *BenchmarkResult) { r.Trigger = "other" },
		"excess skips": func(r *BenchmarkResult) {
			r.Skipped = make([]string, 17)
			for i := range r.Skipped {
				r.Skipped[i] = "skip"
			}
		},
		"zero timestamp":     func(r *BenchmarkResult) { r.MeasuredAt = 0 },
		"negative timestamp": func(r *BenchmarkResult) { r.MeasuredAt = -1 },
		"future timestamp":   func(r *BenchmarkResult) { r.MeasuredAt = now.Add(24*time.Hour + time.Minute).UnixMilli() },
	} {
		t.Run(name, func(t *testing.T) {
			result := valid
			mutate(&result)
			if err := result.Validate(); err == nil {
				t.Fatalf("accepted %+v", result)
			}
		})
	}
}

func TestMeasurementTimestampsAllowAtMostOneDayOfClockSkew(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		at   int64
		want bool
	}{{0, false}, {-1, false}, {now.Add(24 * time.Hour).UnixMilli(), true}, {now.Add(25 * time.Hour).UnixMilli(), false}} {
		disk := DiskMediaProbe{Device: "vda", MedianUS: 1000, Samples: 1, MeasuredAt: tc.at}
		bench := BenchmarkResult{RunID: "run", Trigger: "schedule", MeasuredAt: tc.at}
		if (ValidateDiskMedia([]DiskMediaProbe{disk}) == nil) != tc.want || (bench.Validate() == nil) != tc.want {
			t.Fatalf("timestamp %d, expected valid=%t", tc.at, tc.want)
		}
	}
}

func TestBenchmarkThreadsLimit(t *testing.T) {
	now := time.Now().UnixMilli()
	for _, threads := range []struct {
		cpu, mem int
		valid    bool
	}{{0, 0, true}, {1024, 1024, true}, {1025, 1, false}, {1, 1025, false}} {
		result := BenchmarkResult{Format: BenchmarkFormat, RunID: "threads", Trigger: "schedule",
			MeasuredAt: now, CPUThreads: threads.cpu, MemThreads: threads.mem}
		if (result.Validate() == nil) != threads.valid {
			t.Fatalf("unexpected validation for CPU=%d MEM=%d: %v", threads.cpu, threads.mem, result.Validate())
		}
	}
}

func TestBenchmarkFormat4AndLegacyValidation(t *testing.T) {
	result := BenchmarkResult{RunID: "legacy", Trigger: "schedule", MeasuredAt: time.Now().UnixMilli()}
	latency := 27.0
	for _, format := range []int{0, 2, 3} {
		result.Format, result.DiskRandReadUS, result.DurationMS = format, &latency, 20_000
		if format == 3 {
			result.DurationMS = BenchmarkMaxDurationMS
		}
		if err := result.Validate(); err != nil {
			t.Errorf("format %d: %v", format, err)
		}
	}
	result.Format = BenchmarkFormat
	if err := result.Validate(); err == nil {
		t.Fatal("format 4 accepted latency")
	}
	bandwidth, iops := 4.096, 1000.0
	result.DiskRandReadUS = nil
	result.DiskRandReadMBPS, result.DiskRandReadIOPS = &bandwidth, &iops
	result.CPUThreads, result.MemThreads, result.DiskTestBytes = 2, 2, 64<<20
	if err := result.Validate(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil || strings.Contains(string(data), "_us") || !strings.Contains(string(data), `"disk_rand_read_iops":1000`) {
		t.Fatalf("format 4 JSON: %s, %v", data, err)
	}
	result.DiskTestBytes++
	if err := result.Validate(); err == nil {
		t.Fatal("accepted an unaligned test size")
	}
}
