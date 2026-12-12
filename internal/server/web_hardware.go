package server

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

type webDiskMedia struct {
	Kind        string   `json:"kind"`
	MedianUS    float64  `json:"median_us"`
	SeqMedianUS *float64 `json:"seq_median_us"`
	MeasuredAt  int64    `json:"measured_at"`
}

type webHardwareDisk struct {
	Mount  string        `json:"mount"`
	FS     *string       `json:"fs"`
	Total  uint64        `json:"total"`
	Used   uint64        `json:"used"`
	Model  *string       `json:"model"`
	Device *string       `json:"device"`
	Media  *webDiskMedia `json:"media"`
}

type webBenchmarkResult struct {
	protocol.BenchmarkResult
	Legacy bool `json:"legacy"`
}

type webBenchmark struct {
	Metrics      map[string]benchmarkMetric `json:"metrics"`
	Enabled      bool                       `json:"enabled"`
	State        string                     `json:"state"`
	Container    *bool                      `json:"container"`
	Latest       *webBenchmarkResult        `json:"latest"`
	History      []webBenchmarkResult       `json:"history"`
	Radar        []benchmarkRadarAxis       `json:"radar"`
	Performance  *int64                     `json:"performance"`
	Baseline     benchmarkBaseline          `json:"baseline"`
	Stability    *benchmarkStability        `json:"stability"`
	Partial      bool                       `json:"partial"`
	NextManualAt *int64                     `json:"next_manual_at"`
}

type webHardware struct {
	Details        *protocol.HardwareDetails `json:"details,omitempty"`
	DiskMedia      []protocol.DiskMediaProbe `json:"disk_media"`
	CPUModel       *string                   `json:"cpu_model"`
	CPUCores       *uint32                   `json:"cpu_cores"`
	CPUFlags       []string                  `json:"cpu_flags"`
	CPUHost        *bool                     `json:"cpu_host"`
	Vendor         *string                   `json:"vendor"`
	Product        *string                   `json:"product"`
	Virtualization *string                   `json:"virtualization"`
	CollectedAt    *int64                    `json:"collected_at"`
	Disks          []webHardwareDisk         `json:"disks"`
	Benchmark      *webBenchmark             `json:"benchmark"`
}

func mediaKind(medianUS float64, seqMedianUS *float64) string {
	switch status := protocol.ClassifyDiskMedia(medianUS, seqMedianUS); status {
	case protocol.DiskMediaSSD, protocol.DiskMediaHDD:
		return status
	default:
		return "unknown"
	}
}

func hardwareString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func newWebHardware(info *storage.AgentHardware, benchmarks storage.AgentBenchmarks, state *storage.State, now time.Time) *webHardware {
	var disks []protocol.DiskUsage
	var memoryBytes uint64
	if state != nil {
		disks, memoryBytes = state.Disks, state.RAMTotal
	}
	if info == nil && len(disks) == 0 && len(benchmarks.History) == 0 {
		return nil
	}
	view := &webHardware{}
	benchmark := &webBenchmark{Enabled: benchmarks.Enabled, State: "scoring", History: make([]webBenchmarkResult, 0, len(benchmarks.History))}
	media := make(map[string]protocol.DiskMediaProbe)
	if info != nil {
		view.Details, view.DiskMedia = info.Details, info.DiskMedia
		view.CPUModel, view.CPUFlags, view.CPUHost = hardwareString(info.CPUModel), info.CPUFlags, &info.Container
		if info.CPUCores != 0 {
			view.CPUCores = &info.CPUCores
		}
		view.Vendor, view.Product = hardwareString(info.Vendor), hardwareString(info.Product)
		view.Virtualization, view.CollectedAt = hardwareString(info.Virtualization), &info.UpdatedAt
		benchmark.Container, benchmarks.Container = &info.Container, &info.Container
		for _, probe := range info.DiskMedia {
			media[probe.Device] = probe
		}
	}
	for _, d := range disks {
		disk := webHardwareDisk{Mount: d.Mount, FS: hardwareString(d.FS), Total: d.Total, Used: d.Used, Model: hardwareString(d.Model), Device: hardwareString(d.Device)}
		if probe, ok := media[d.Device]; ok {
			disk.Media = &webDiskMedia{Kind: mediaKind(probe.MedianUS, probe.SeqMedianUS), MedianUS: probe.MedianUS,
				SeqMedianUS: probe.SeqMedianUS, MeasuredAt: probe.MeasuredAt}
		}
		view.Disks = append(view.Disks, disk)
	}
	for _, result := range benchmarks.History {
		benchmark.History = append(benchmark.History, webBenchmarkResult{BenchmarkResult: result, Legacy: result.Format != protocol.BenchmarkFormat})
	}
	for i := range benchmark.History {
		latest := &benchmark.History[i]
		if latest.Legacy {
			continue
		}
		benchmark.Latest = latest
		if benchmark.Container == nil {
			benchmark.Container = &latest.Container
		}
		break
	}
	benchmark.Baseline = benchmarkBaseline{benchmarkBaselineLabel, benchmarkBaselinePoints}
	benchmark.Metrics, benchmark.Radar, benchmark.Stability, benchmark.Performance, benchmark.Partial = scoreBenchmarks(benchmarks, memoryBytes, now)
	switch {
	case !benchmarks.Enabled:
		benchmark.State = "unsupported"
	case benchmark.Performance != nil:
		benchmark.State = "ok"
	case benchmark.Latest != nil && len(benchmark.Latest.Skipped) == 1 && benchmark.Latest.Skipped[0] == "unsupported":
		benchmark.State = "unsupported"
	case benchmark.Latest != nil && benchmark.Latest.MeasuredAt >= now.Add(-storage.BenchmarkScoreWindow).UnixMilli():
		benchmark.State = "failed"
	}
	if benchmarks.NextManualAt > 0 {
		benchmark.NextManualAt = &benchmarks.NextManualAt
	}
	view.Benchmark = benchmark
	return view
}

func (a *App) handleBenchmarkMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if !validWebPublicEgressPath(r, r.PathValue("agent_id"), "/benchmark") {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be POST")
}

const diskUsageAlertThreshold = 90

type diskUsageAlert struct {
	Mount   *string `json:"mount"`
	Percent float64 `json:"percent"`
	Text    string  `json:"text"`
}

func currentDiskUsageAlert(state storage.State) *diskUsageAlert {
	const text = "磁盘使用率过高"
	if len(state.Disks) == 0 && state.DiskPercent >= diskUsageAlertThreshold {
		return &diskUsageAlert{Percent: state.DiskPercent, Text: text}
	}
	var alert *diskUsageAlert
	for _, d := range state.Disks {
		if d.Total == 0 {
			continue
		}
		percent := 100 * float64(d.Used) / float64(d.Total)
		if percent >= diskUsageAlertThreshold && (alert == nil || percent > alert.Percent) {
			alert = &diskUsageAlert{Percent: percent, Text: text}
			if len(state.Disks) > 1 {
				alert.Mount, alert.Text = &d.Mount, fmt.Sprintf("%s（%s）", text, d.Mount)
			}
		}
	}
	return alert
}

func (a *App) handleRequestBenchmark(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if !validWebPublicEgressPath(r, id, "/benchmark") || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid benchmark request")
		return
	}
	body, err := readBoundedBody(w, r, 64)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	if body = bytes.TrimSpace(body); len(body) != 0 && (!hasJSONContentType(r) || body[0] != '{' || decodeStrictJSON(body, &struct{}{}) != nil) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "benchmark request takes no parameters")
		return
	}
	now := a.now()
	next, err := a.store.RequestBenchmark(r.Context(), id, now)
	switch {
	case errors.Is(err, storage.ErrBenchmarkRateLimited):
		w.Header().Set("Retry-After", strconv.FormatInt((next-now.UnixMilli()+999)/1000, 10))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]string{"code": "benchmark_rate_limited", "message": "benchmark can be requested once per hour"}, "next_manual_at": next})
	case errors.Is(err, storage.ErrAgentNotFound), errors.Is(err, storage.ErrAgentRevoked):
		writeJobError(w, http.StatusNotFound, "agent_not_found", "active Agent not found")
	case errors.Is(err, storage.ErrBenchmarkDisabled), errors.Is(err, storage.ErrAgentDisabled):
		writeJobError(w, http.StatusConflict, "benchmark_disabled", "benchmark is disabled")
	case errors.Is(err, storage.ErrBenchmarkUnsupported):
		writeJobError(w, http.StatusConflict, "benchmark_unsupported", "Agent does not support benchmarks")
	case err != nil:
		a.logger.Error("request benchmark", "agent_id", id, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not request benchmark")
	default:
		_ = a.publishAgentDetail(r.Context(), id)
		writeJSON(w, http.StatusAccepted, map[string]int64{"next_manual_at": next})
	}
}
