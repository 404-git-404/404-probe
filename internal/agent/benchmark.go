package agent

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"404-probe/internal/benchmark"
	"404-probe/internal/hosthealth"
	"404-probe/internal/protocol"
)

const benchmarkDelayMin = 5 * time.Minute
const benchmarkDelayRange = 55 * time.Minute
const benchmarkCadence = 7 * 24 * time.Hour
const benchmarkMaxDelay = 48 * time.Hour
const benchmarkRetry = 30 * time.Minute
const benchmarkIdleWindow = 5 * time.Minute

type benchmarkState struct {
	Format          int                       `json:"format,omitempty"`
	ScheduledFormat int                       `json:"scheduled_format,omitempty"`
	LastRun         time.Time                 `json:"last_run"`
	LastManual      time.Time                 `json:"last_manual"`
	ManualNonce     string                    `json:"manual_nonce,omitempty"`
	ScheduledFor    time.Time                 `json:"scheduled_for"`
	RetryAt         time.Time                 `json:"retry_at"`
	Pending         *protocol.BenchmarkResult `json:"pending,omitempty"`
}

type cpuObservation struct {
	at      time.Time
	percent float64
}

type benchmarkReports struct {
	state   benchmarkState
	path    string
	samples []cpuObservation
	result  chan protocol.BenchmarkResult
	cores   int
}

func (b *benchmarkReports) open(path string) error {
	b.path, b.cores = path, benchmark.VisibleCores()
	cleanupErr := benchmark.CleanupTemporaryFiles(filepath.Dir(path), true)
	if raw, err := os.ReadFile(path); err == nil && len(raw) <= 8192 {
		var state benchmarkState
		if json.Unmarshal(raw, &state) == nil && (state.Pending == nil || state.Pending.Validate() == nil) {
			b.state = state
			if state.Format != protocol.BenchmarkFormat && state.ScheduledFormat != protocol.BenchmarkFormat {
				b.state.ScheduledFormat = protocol.BenchmarkFormat
				b.state.ScheduledFor = time.Now().Add(benchmarkJitter())
				b.state.RetryAt = time.Time{}
				return errors.Join(cleanupErr, b.save())
			}
		}
	}
	return cleanupErr
}

func (r *Runner) openBenchmarkState() {
	if r.config.StatePath != "" && r.benchmark.path == "" {
		if err := r.benchmark.open(filepath.Join(filepath.Dir(r.config.StatePath), "benchmark.json")); err != nil {
			r.logger.Warn("clean benchmark temporary files", "error", err)
		}
	}
}

func (b *benchmarkReports) save() error {
	data, err := json.Marshal(b.state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(b.path), benchmark.StateTemporaryPrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), b.path)
}

func benchmarkJitter() time.Duration {
	return benchmarkDelayMin + time.Duration(rand.Int64N(int64(benchmarkDelayRange)+1))
}

func (b *benchmarkReports) observeCPU(now time.Time, percent float64) {
	cutoff := now.Add(-benchmarkIdleWindow)
	index := 0
	for index+1 < len(b.samples) && !b.samples[index+1].at.After(cutoff) {
		index++
	}
	if index > 0 {
		b.samples = append(b.samples[:0], b.samples[index:]...)
	}
	b.samples = append(b.samples, cpuObservation{now, percent})
}

func (b *benchmarkReports) idle(now time.Time, load float64) bool {
	cutoff := now.Add(-benchmarkIdleWindow)
	if b.highLoad(load) || len(b.samples) < 2 || b.samples[0].at.After(cutoff) {
		return false
	}
	var total float64
	for i := 1; i < len(b.samples); i++ {
		start := b.samples[i-1].at
		if start.Before(cutoff) {
			start = cutoff
		}
		total += b.samples[i].percent * b.samples[i].at.Sub(start).Seconds()
	}
	return total/benchmarkIdleWindow.Seconds() < 50
}

func (b benchmarkReports) highLoad(load float64) bool { return load >= 0.7*float64(b.cores) }

func (s *benchmarkState) scheduled(now time.Time, idle bool, jitter func() time.Duration) (run, highLoad, changed bool) {
	if s.ScheduledFor.IsZero() {
		s.ScheduledFormat = protocol.BenchmarkFormat
		s.ScheduledFor = now.Add(jitter())
		if !s.LastRun.IsZero() {
			s.ScheduledFor = s.LastRun.Add(benchmarkCadence + jitter())
		}
		changed = true
	}
	if now.Before(s.ScheduledFor) ||
		s.Format != protocol.BenchmarkFormat && now.Before(s.LastManual.Add(benchmark.ManualCooldown)) ||
		now.Before(s.RetryAt) && now.Before(s.ScheduledFor.Add(benchmarkMaxDelay)) {
		return false, false, changed
	}
	if idle || !now.Before(s.ScheduledFor.Add(benchmarkMaxDelay)) {
		return true, !idle, changed
	}
	s.RetryAt = now.Add(benchmarkRetry)
	return false, false, true
}

func (s benchmarkState) acceptManual(now time.Time, request *protocol.BenchmarkRequest) bool {
	if request == nil || request.Nonce == s.ManualNonce || now.Before(s.LastManual.Add(benchmark.ManualCooldown)) {
		return false
	}
	data, err := hex.DecodeString(request.Nonce)
	return err == nil && len(data) == 16
}

func (b *benchmarkReports) pending() *protocol.BenchmarkResult { return b.state.Pending }

func (r *Runner) collectFinishedBenchmark() {
	b := &r.benchmark
	if b.result == nil {
		return
	}
	select {
	case result := <-b.result:
		b.result = nil
		b.state.Pending = &result
		if b.state.Format != protocol.BenchmarkFormat && result.Format == protocol.BenchmarkFormat {
			b.state.ScheduledFor = time.UnixMilli(result.MeasuredAt).Add(benchmarkCadence + benchmarkJitter())
			b.state.RetryAt = time.Time{}
		}
		b.state.Format = result.Format
		if err := b.save(); err != nil {
			r.logger.Warn("persist benchmark result", "error", err)
		}
	default:
	}
}

func (r *Runner) observeBenchmark(ctx context.Context, report protocol.Report, response protocol.ReportResponse, now time.Time) {
	if r.reportIO != nil {
		if !response.Capabilities.AgentV180 {
			return
		}
		select {
		case r.reportIO.benchInput <- benchmarkInput{report.CPUPercent, report.Load1, response, now}:
		default:
		}
		return
	}
	r.updateBenchmark(ctx, report.CPUPercent, report.Load1, response, now)
}

func (r *Runner) updateBenchmark(ctx context.Context, cpuPercent, load float64, response protocol.ReportResponse, now time.Time) {
	if !response.Capabilities.HardwareReport || r.config.StatePath == "" {
		return
	}
	b := &r.benchmark
	r.openBenchmarkState()
	b.observeCPU(now, cpuPercent)
	if pending := b.pending(); pending != nil && pending.RunID == response.BenchmarkAck {
		b.state.Pending = nil
		if err := b.save(); err != nil {
			r.logger.Warn("persist benchmark state", "error", err)
		}
	}
	if response.BenchmarkEnabled == nil || !*response.BenchmarkEnabled || b.pending() != nil || b.result != nil {
		return
	}
	manual := b.state.acceptManual(now, response.BenchmarkRequest)
	idle := b.idle(now, load)
	next := b.state
	due, highLoad, changed := next.scheduled(now, idle, benchmarkJitter)
	if !manual && !due && !changed {
		return
	}
	trigger, runID := "schedule", ""
	if manual {
		trigger, runID = "manual", response.BenchmarkRequest.Nonce
		next.LastManual, next.ManualNonce = now, runID
		highLoad = b.highLoad(load)
	}
	if manual || due {
		next.LastRun = now
		if next.Format == protocol.BenchmarkFormat {
			next.ScheduledFor, next.RetryAt = now.Add(benchmarkCadence+benchmarkJitter()), time.Time{}
		}
	}
	previous := b.state
	b.state = next
	if err := b.save(); err != nil {
		b.state = previous
		r.logger.Warn("persist benchmark schedule", "error", err)
		return
	}
	if manual || due {
		b.result = make(chan protocol.BenchmarkResult, 1)
		go func(output chan<- protocol.BenchmarkResult) {
			output <- executeBenchmark(ctx, filepath.Dir(b.path), trigger, runID, highLoad)
		}(b.result)
	}
}

func executeBenchmark(ctx context.Context, dir, trigger, runID string, highLoad bool) protocol.BenchmarkResult {
	started := time.Now()
	var result protocol.BenchmarkResult
	if !benchmark.Supported() {
		result = benchmark.Run(ctx, dir, trigger, highLoad)
	} else {
		ctx, cancel := context.WithTimeout(ctx, benchmark.HardLimit)
		defer cancel()
		var err error
		result, err = runBenchmarkProcess(ctx, dir)
		if err != nil || result.Validate() != nil {
			reason := "execution_failed"
			if ctx.Err() != nil {
				reason = "timeout"
			}
			result = protocol.BenchmarkResult{Format: protocol.BenchmarkFormat, MeasuredAt: started.UnixMilli(), DurationMS: min(time.Since(started), benchmark.HardLimit).Milliseconds(),
				Skipped: []string{reason}, Container: hosthealth.InContainer()}
		}
	}
	if runID == "" && result.RunID == "" {
		var bytes [16]byte
		cryptorand.Read(bytes[:])
		runID = hex.EncodeToString(bytes[:])
	}
	if runID != "" {
		result.RunID = runID
	}
	result.Trigger, result.HighLoad = trigger, highLoad
	return result
}

func runBenchmarkProcess(ctx context.Context, dir string) (protocol.BenchmarkResult, error) {
	var result protocol.BenchmarkResult
	binary, err := os.Executable()
	if err != nil {
		return result, err
	}
	cmd := exec.CommandContext(ctx, binary, "bench", "--json")
	cmd.Env = append(os.Environ(), "PROBE_404_BENCHMARK_STATE_DIR="+dir)
	completed := startBenchmarkCommand(cmd)
	// The process is canceled via CommandContext. A blocked kernel I/O may
	// delay reaping it, so waiting for that must not delay the Agent's result.
	select {
	case measured := <-completed:
		if measured.err != nil {
			return result, measured.err
		}
		err := json.Unmarshal(measured.output, &result)
		return result, err
	case <-ctx.Done():
		return result, ctx.Err()
	}
}

type benchmarkCommandOutcome struct {
	output []byte
	err    error
}

func startBenchmarkCommand(cmd *exec.Cmd) <-chan benchmarkCommandOutcome {
	cmd.SysProcAttr = benchmarkSysProcAttr()
	completed := make(chan benchmarkCommandOutcome, 1)
	go func() {
		// On Linux the child is tied to the thread which starts it. Keep
		// that thread alive until the command has been reaped.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		output, err := cmd.Output()
		completed <- benchmarkCommandOutcome{output, err}
	}()
	return completed
}
