package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"404-probe/internal/protocol"
)

const (
	metricsBackfillMaxAge        = time.Hour
	metricsBackfillMaxBytes      = 6 << 20
	metricsBackfillBatchGap      = 2 * time.Second
	maxBackfillCursorAttempts    = 3
	maxBackfillRetryAttempts     = 5
	wallClockRollbackToleranceMS = 1000
)

type wallClockTracker struct {
	mu          sync.Mutex
	initialized bool
	lastAt      time.Time
	lastWallMS  int64
	rollbackAt  time.Time
	hasRollback bool
}

func hasMonotonicClock(t time.Time) bool {
	return t != t.Round(0)
}

func (w *wallClockTracker) observe(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wallMS := now.UnixMilli()
	if w.initialized {
		wallDelta := wallMS - w.lastWallMS
		rolledBack := wallDelta < 0
		if !rolledBack && hasMonotonicClock(now) && hasMonotonicClock(w.lastAt) {
			monoDelta := now.Sub(w.lastAt).Milliseconds()
			if monoDelta-wallDelta > wallClockRollbackToleranceMS {
				rolledBack = true
			}
		}
		if rolledBack {
			w.rollbackAt = now
			w.hasRollback = true
		}
	}
	w.initialized = true
	w.lastAt = now
	w.lastWallMS = wallMS
}

func (w *wallClockTracker) untrusted(now time.Time, window time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.hasRollback {
		return false
	}
	return now.Sub(w.rollbackAt) < window
}

func (w *wallClockTracker) snapshotRollback() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rollbackAt, w.hasRollback
}

func (w *wallClockTracker) restoreRollback(at time.Time, ok bool) {
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rollbackAt = at
	w.hasRollback = true
}

func (w *wallClockTracker) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initialized = false
	w.lastAt = time.Time{}
	w.lastWallMS = 0
	w.rollbackAt = time.Time{}
	w.hasRollback = false
}

type bufferedMetricSample struct {
	addedAt         time.Time
	collectedAt     int64
	cpuPercent      float64
	cpuStealPercent float64
	ramPercent      float64
	swapPercent     float64
	diskPercent     float64
	load1           float64
	load5           float64
	load15          float64
	rxRate          float64
	txRate          float64
	rxBytes         uint64
	txBytes         uint64
	hasSteal        bool
	hasRate         bool
}

const bufferedMetricSampleBytes = int(unsafe.Sizeof(bufferedMetricSample{}))

type metricsBackfillBuffer struct {
	mu         sync.Mutex
	maxBytes   int
	maxEntries int
	maxAge     time.Duration
	bootID     string
	buf        []bufferedMetricSample
	head       int
	count      int

	hasPrev        bool
	prevCollected  int64
	prevBootID     string
	prevRXBytes    uint64
	prevTXBytes    uint64
	prevCounterVer uint32
	prevCounters   []protocol.NetworkInterfaceCounter
}

func newMetricsBackfillBuffer(maxBytes int, maxAge time.Duration) *metricsBackfillBuffer {
	if maxBytes < bufferedMetricSampleBytes {
		maxBytes = bufferedMetricSampleBytes
	}
	if maxAge <= 0 {
		maxAge = metricsBackfillMaxAge
	}
	return &metricsBackfillBuffer{
		maxBytes:   maxBytes,
		maxEntries: maxBytes / bufferedMetricSampleBytes,
		maxAge:     maxAge,
	}
}

func (b *metricsBackfillBuffer) expireLocked(now time.Time) {
	for b.count > 0 && now.Sub(b.buf[b.head].addedAt) >= b.maxAge {
		b.buf[b.head] = bufferedMetricSample{}
		b.head = (b.head + 1) % len(b.buf)
		b.count--
	}
	if b.count == 0 {
		b.head = 0
	}
}

func (b *metricsBackfillBuffer) record(report protocol.Report, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked(now)

	var rxRate, txRate float64
	hasRate := false
	rxDelta, txDelta, partial, counterVer, counters := b.calculateDeltaLocked(report)
	if b.hasPrev && !partial {
		dt := float64(report.CollectedAt-b.prevCollected) / 1000.0
		if dt > 0 {
			rxRate = float64(rxDelta) / dt
			txRate = float64(txDelta) / dt
			hasRate = true
		}
	}
	b.hasPrev = true
	b.prevCollected = report.CollectedAt
	b.prevBootID = report.BootID
	b.prevRXBytes = report.RXBytes
	b.prevTXBytes = report.TXBytes
	b.prevCounterVer = counterVer
	b.prevCounters = counters
	if report.BootID != "" {
		b.bootID = report.BootID
	}

	entry := bufferedMetricSample{
		addedAt:     now,
		collectedAt: report.CollectedAt,
		cpuPercent:  report.CPUPercent,
		ramPercent:  report.RAMPercent,
		swapPercent: report.SwapPercent,
		diskPercent: report.DiskPercent,
		load1:       report.Load1,
		load5:       report.Load5,
		load15:      report.Load15,
		rxRate:      rxRate,
		txRate:      txRate,
		rxBytes:     report.RXBytes,
		txBytes:     report.TXBytes,
		hasRate:     hasRate,
	}
	if report.CPUStealPercent != nil {
		entry.cpuStealPercent = *report.CPUStealPercent
		entry.hasSteal = true
	}

	if b.count == len(b.buf) {
		if len(b.buf) < b.maxEntries {
			newCap := len(b.buf) * 2
			if newCap == 0 {
				newCap = 64
			}
			if newCap > b.maxEntries {
				newCap = b.maxEntries
			}
			grown := make([]bufferedMetricSample, newCap)
			for i := 0; i < b.count; i++ {
				grown[i] = b.buf[(b.head+i)%len(b.buf)]
			}
			b.buf = grown
			b.head = 0
		} else {
			b.buf[b.head] = bufferedMetricSample{}
			b.head = (b.head + 1) % len(b.buf)
			b.count--
		}
	}
	idx := (b.head + b.count) % len(b.buf)
	b.buf[idx] = entry
	b.count++
}

func (b *metricsBackfillBuffer) calculateDeltaLocked(report protocol.Report) (uint64, uint64, bool, uint32, []protocol.NetworkInterfaceCounter) {
	var version uint32
	var current []protocol.NetworkInterfaceCounter
	if report.NetworkCounters != nil {
		version = report.NetworkCounters.Version
		if version == 1 {
			current = append(make([]protocol.NetworkInterfaceCounter, 0, len(report.NetworkCounters.Interfaces)), report.NetworkCounters.Interfaces...)
			sort.Slice(current, func(i, j int) bool { return current[i].Name < current[j].Name })
		}
	}
	if !b.hasPrev {
		return 0, 0, true, version, current
	}
	if b.prevBootID != report.BootID || b.prevCounterVer != version {
		return 0, 0, true, version, current
	}
	if version == 0 {
		if report.RXBytes < b.prevRXBytes || report.TXBytes < b.prevTXBytes {
			return 0, 0, true, version, current
		}
		return report.RXBytes - b.prevRXBytes, report.TXBytes - b.prevTXBytes, false, version, current
	}
	previous := make(map[string]protocol.NetworkInterfaceCounter, len(b.prevCounters))
	for _, c := range b.prevCounters {
		previous[c.Name] = c
	}
	seen := make(map[string]struct{}, len(current))
	var rxDelta, txDelta uint64
	partial := false
	for _, c := range current {
		seen[c.Name] = struct{}{}
		before, ok := previous[c.Name]
		if !ok || c.RXBytes < before.RXBytes || c.TXBytes < before.TXBytes {
			partial = true
			continue
		}
		rxDelta += c.RXBytes - before.RXBytes
		txDelta += c.TXBytes - before.TXBytes
	}
	for name := range previous {
		if _, ok := seen[name]; !ok {
			partial = true
		}
	}
	return rxDelta, txDelta, partial, version, current
}

func (b *metricsBackfillBuffer) snapshot(cursorHasData bool, cursorBucket, beforeCollectedAt int64, now time.Time) (string, []protocol.MetricsBackfillSample) {
	var minBucket int64
	if cursorHasData {
		minBucket = cursorBucket + 60000
	}
	return b.snapshotFromBucket(minBucket, beforeCollectedAt, now)
}

func (b *metricsBackfillBuffer) snapshotFromBucket(minBucket, beforeCollectedAt int64, now time.Time) (string, []protocol.MetricsBackfillSample) {
	b.mu.Lock()
	b.expireLocked(now)
	bootID := b.bootID
	if b.count == 0 {
		b.mu.Unlock()
		return bootID, nil
	}
	out := make([]protocol.MetricsBackfillSample, 0, b.count)
	for i := 0; i < b.count; i++ {
		e := b.buf[(b.head+i)%len(b.buf)]
		if minBucket > 0 && e.collectedAt < minBucket {
			continue
		}
		if beforeCollectedAt > 0 && e.collectedAt >= beforeCollectedAt {
			continue
		}
		sample := protocol.MetricsBackfillSample{
			CollectedAt: e.collectedAt,
			CPUPercent:  e.cpuPercent,
			RAMPercent:  e.ramPercent,
			SwapPercent: e.swapPercent,
			DiskPercent: e.diskPercent,
			Load1:       e.load1,
			Load5:       e.load5,
			Load15:      e.load15,
			RXBytes:     e.rxBytes,
			TXBytes:     e.txBytes,
		}
		if e.hasSteal {
			v := e.cpuStealPercent
			sample.CPUStealPercent = &v
		}
		if e.hasRate {
			rx, tx := e.rxRate, e.txRate
			sample.RXRate = &rx
			sample.TXRate = &tx
		}
		out = append(out, sample)
	}
	b.mu.Unlock()
	// A wall-clock rollback can place a newer sample in an earlier minute.
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CollectedAt < out[j].CollectedAt
	})
	return bootID, out
}

func (b *metricsBackfillBuffer) stats() (count, usedBytes, allocatedBytes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.count, b.count * bufferedMetricSampleBytes, cap(b.buf) * bufferedMetricSampleBytes
}

// sliceMetricsBackfillBatch slices at most MaxMetricsBackfillBatch samples,
// preferring to keep all samples of a minute bucket together in one batch so
// Server whole-minute deduplication never drops the second half of a split minute.
func sliceMetricsBackfillBatch(samples []protocol.MetricsBackfillSample) (batch, rest []protocol.MetricsBackfillSample) {
	if len(samples) <= protocol.MaxMetricsBackfillBatch {
		return samples, nil
	}
	cut := protocol.MaxMetricsBackfillBatch
	boundaryBucket := (samples[cut-1].CollectedAt / 60000) * 60000
	if (samples[cut].CollectedAt/60000)*60000 == boundaryBucket {
		trimmed := cut
		for trimmed > 0 && (samples[trimmed-1].CollectedAt/60000)*60000 == boundaryBucket {
			trimmed--
		}
		if trimmed > 0 {
			cut = trimmed
		}
	}
	return samples[:cut], samples[cut:]
}

func (r *Runner) metricsBuffer() *metricsBackfillBuffer {
	r.metricsBufOnce.Do(func() {
		if r.metricsBuf == nil {
			r.metricsBuf = newMetricsBackfillBuffer(metricsBackfillMaxBytes, metricsBackfillMaxAge)
		}
	})
	return r.metricsBuf
}

func (r *Runner) currentTime() time.Time {
	if r.nowFunc != nil {
		return r.nowFunc()
	}
	return time.Now()
}

func (r *Runner) backfillInterval() time.Duration {
	if r.backfillBatchInterval > 0 {
		return r.backfillBatchInterval
	}
	return metricsBackfillBatchGap
}

func (r *Runner) markBackfillNeeded() {
	if r.hadAcceptedReport.Load() {
		r.backfillNeeded.Store(true)
	}
}

func (r *Runner) markMetricsBackfillRetry() {
	if r.hadAcceptedReport.Load() {
		r.metricsBackfillRetry.Store(true)
	}
}

func (r *Runner) markQualityBackfillRetry() {
	if r.hadAcceptedReport.Load() {
		r.qualityBackfillRetry.Store(true)
	}
}

func (r *Runner) clearBackfillPending() {
	r.backfillNeeded.Store(false)
	r.metricsBackfillRetry.Store(false)
	r.qualityBackfillRetry.Store(false)
	r.backfillCursorFailures.Store(0)
	r.backfillMu.Lock()
	if r.backfillCancel != nil {
		r.backfillCancel()
		r.backfillCancel = nil
	}
	r.backfillRoundID++
	r.metricsPendingActive = false
	r.metricsPendingBucket = 0
	r.metricsPendingFailures = 0
	r.backfillMu.Unlock()
	r.clearQualityBackfillPending()
}

type reportHTTPStatusError struct {
	status int
	msg    string
}

func (e reportHTTPStatusError) Error() string { return e.msg }

func isBackfillTriggerError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrAgentAuthInvalid) || errors.Is(err, ErrAgentRevoked) ||
		errors.Is(err, ErrAgentDisabled) || errors.Is(err, ErrAgentDeleted) ||
		errors.Is(err, ErrAgentReattached) || errors.Is(err, context.Canceled) {
		return false
	}
	var statusErr reportHTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.status >= 500 && statusErr.status <= 599
	}
	return true
}

func (r *Runner) fetchMetricsBackfillCursor(ctx context.Context) (protocol.MetricsBackfillCursorResponse, int, error) {
	reqCtx := withSkipBackfillTrigger(ctx)
	endpoint := strings.TrimRight(r.config.ServerURL, "/") + protocol.MetricsBackfillCursorPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return protocol.MetricsBackfillCursorResponse{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	resp, err := doAgentServerRequest(r.client, req)
	if err != nil {
		return protocol.MetricsBackfillCursorResponse{}, 0, err
	}
	defer resp.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxMetricsBackfillRespBytes+1))
	if err != nil {
		return protocol.MetricsBackfillCursorResponse{}, resp.StatusCode, fmt.Errorf("read backfill cursor response: %w", err)
	}
	if len(limited) > protocol.MaxMetricsBackfillRespBytes {
		return protocol.MetricsBackfillCursorResponse{}, resp.StatusCode, errors.New("backfill cursor response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusLocked {
			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(limited, &envelope) == nil && envelope.Error.Code == "agent_disabled" {
				return protocol.MetricsBackfillCursorResponse{}, resp.StatusCode, ErrAgentDisabled
			}
		}
		return protocol.MetricsBackfillCursorResponse{}, resp.StatusCode, reportHTTPStatusError{
			status: resp.StatusCode,
			msg:    fmt.Sprintf("backfill cursor returned %s", resp.Status),
		}
	}
	var cursor protocol.MetricsBackfillCursorResponse
	if err := json.Unmarshal(limited, &cursor); err != nil {
		return protocol.MetricsBackfillCursorResponse{}, resp.StatusCode, fmt.Errorf("decode backfill cursor: %w", err)
	}
	return cursor, resp.StatusCode, nil
}

func (r *Runner) postMetricsBackfillBatch(ctx context.Context, payload protocol.MetricsBackfillRequest) (protocol.MetricsBackfillResponse, int, error) {
	reqCtx := withSkipBackfillTrigger(ctx)
	plain, err := json.Marshal(payload)
	if err != nil {
		return protocol.MetricsBackfillResponse{}, 0, err
	}
	zipped, err := gzipAgentRequest(plain)
	if err != nil {
		return protocol.MetricsBackfillResponse{}, 0, err
	}
	endpoint := strings.TrimRight(r.config.ServerURL, "/") + protocol.MetricsBackfillPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(zipped))
	if err != nil {
		return protocol.MetricsBackfillResponse{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	resp, err := doAgentServerRequest(r.client, req)
	if err != nil {
		return protocol.MetricsBackfillResponse{}, 0, err
	}
	defer resp.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxMetricsBackfillRespBytes+1))
	if err != nil {
		return protocol.MetricsBackfillResponse{}, resp.StatusCode, fmt.Errorf("read backfill response: %w", err)
	}
	if len(limited) > protocol.MaxMetricsBackfillRespBytes {
		return protocol.MetricsBackfillResponse{}, resp.StatusCode, errors.New("backfill response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusLocked {
			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(limited, &envelope) == nil && envelope.Error.Code == "agent_disabled" {
				return protocol.MetricsBackfillResponse{}, resp.StatusCode, ErrAgentDisabled
			}
		}
		return protocol.MetricsBackfillResponse{}, resp.StatusCode, reportHTTPStatusError{
			status: resp.StatusCode,
			msg:    fmt.Sprintf("metrics backfill returned %s", resp.Status),
		}
	}
	var reply protocol.MetricsBackfillResponse
	if err := json.Unmarshal(limited, &reply); err != nil {
		return protocol.MetricsBackfillResponse{}, resp.StatusCode, fmt.Errorf("decode backfill response: %w", err)
	}
	return reply, resp.StatusCode, nil
}

func (r *Runner) startMetricsBackfill(ctx context.Context, cursor protocol.MetricsBackfillCursorResponse, recoveryCollectedAt int64) {
	var cursorStartBucket int64
	if cursor.HasData {
		cursorStartBucket = cursor.LatestBucket + 60000
	}
	r.backfillMu.Lock()
	if r.backfillCancel != nil {
		r.backfillCancel()
	}
	if !r.metricsPendingActive {
		r.metricsPendingActive = true
		r.metricsPendingBucket = cursorStartBucket
		r.metricsPendingFailures = 0
	} else if cursorStartBucket < r.metricsPendingBucket {
		r.metricsPendingBucket = cursorStartBucket
		r.metricsPendingFailures = 0
	}
	startBucket := r.metricsPendingBucket
	r.backfillRoundID++
	roundID := r.backfillRoundID
	roundCtx, cancel := context.WithCancel(ctx)
	r.backfillCancel = cancel
	r.backfillWG.Add(1)
	r.backfillMu.Unlock()

	go func() {
		defer r.backfillWG.Done()
		defer cancel()
		r.runMetricsBackfillRound(roundCtx, roundID, startBucket, recoveryCollectedAt)
	}()
}

func (r *Runner) resumeMetricsBackfill(ctx context.Context, recoveryCollectedAt int64) {
	r.backfillMu.Lock()
	if !r.metricsPendingActive {
		r.backfillMu.Unlock()
		return
	}
	if r.backfillCancel != nil {
		r.backfillCancel()
	}
	startBucket := r.metricsPendingBucket
	r.backfillRoundID++
	roundID := r.backfillRoundID
	roundCtx, cancel := context.WithCancel(ctx)
	r.backfillCancel = cancel
	r.backfillWG.Add(1)
	r.backfillMu.Unlock()

	go func() {
		defer r.backfillWG.Done()
		defer cancel()
		r.runMetricsBackfillRound(roundCtx, roundID, startBucket, recoveryCollectedAt)
	}()
}

func (r *Runner) waitMetricsBackfill() {
	r.backfillWG.Wait()
}

func (r *Runner) finishMetricsBackfillRound(roundID uint64) {
	r.backfillMu.Lock()
	if r.backfillRoundID == roundID {
		r.metricsPendingActive = false
		r.metricsPendingBucket = 0
		r.metricsPendingFailures = 0
	}
	r.backfillMu.Unlock()
}

func (r *Runner) runMetricsBackfillRound(ctx context.Context, roundID uint64, startBucket, recoveryCollectedAt int64) {
	bootID, samples := r.metricsBuffer().snapshotFromBucket(startBucket, recoveryCollectedAt, r.currentTime())
	if len(samples) == 0 || bootID == "" {
		r.finishMetricsBackfillRound(roundID)
		return
	}
	gap := r.backfillInterval()
	for len(samples) > 0 {
		if ctx.Err() != nil || !r.haBackfillSupported.Load() {
			return
		}
		batch, rest := sliceMetricsBackfillBatch(samples)
		req := protocol.MetricsBackfillRequest{
			Epoch:     r.epoch,
			SessionID: r.sessionID,
			BootID:    bootID,
			Samples:   batch,
		}
		_, status, err := r.postMetricsBackfillBatch(ctx, req)
		if err != nil {
			if errors.Is(err, ErrAgentRevoked) || errors.Is(err, ErrAgentDeleted) ||
				errors.Is(err, ErrAgentReattached) || errors.Is(err, ErrAgentDisabled) {
				r.clearBackfillPending()
				return
			}
			if cause := authenticationFailure(ctx); cause != nil {
				if errors.Is(cause, ErrAgentRevoked) || terminalCredential(cause) {
					r.clearBackfillPending()
				}
				// ErrAgentAuthInvalid (401): preserve pending start point for post-auth resume.
				return
			}
			if errors.Is(err, ErrAgentAuthInvalid) || status == http.StatusUnauthorized {
				return
			}
			if ctx.Err() != nil {
				// Cancelled by a newer round or runner shutdown: preserve pending start point.
				return
			}
			if status >= 400 && status < 500 {
				if status == http.StatusNotFound {
					r.haBackfillSupported.Store(false)
				}
				r.finishMetricsBackfillRound(roundID)
				if r.logger != nil {
					r.logger.Warn("metrics backfill abandoned on client error", "status", status, "error", err)
				}
				return
			}
			// Retryable failure (5xx / connection failure / timeout): preserve start point and retry up to 5 times.
			r.backfillMu.Lock()
			if r.backfillRoundID != roundID {
				r.backfillMu.Unlock()
				return
			}
			r.metricsPendingFailures++
			attempts := r.metricsPendingFailures
			failedBucket := r.metricsPendingBucket
			abandoned := attempts >= maxBackfillRetryAttempts
			if abandoned {
				r.metricsPendingActive = false
				r.metricsPendingBucket = 0
				r.metricsPendingFailures = 0
			}
			r.backfillMu.Unlock()
			if abandoned {
				if r.logger != nil {
					r.logger.Warn("abandoning metrics backfill after repeated failures",
						"attempts", attempts, "min_bucket", failedBucket, "status", status, "error", err)
				}
				return
			}
			if r.logger != nil {
				r.logger.Warn("metrics backfill batch failed; will retry after next report",
					"attempt", attempts, "min_bucket", failedBucket, "status", status, "error", err)
			}
			r.markMetricsBackfillRetry()
			return
		}
		if len(rest) == 0 {
			r.finishMetricsBackfillRound(roundID)
			return
		}
		// Advance pending start point to the first whole minute of the remaining batches
		// so a boundary minute is never split across batches on resume.
		lastBucket := (batch[len(batch)-1].CollectedAt / 60000) * 60000
		nextBucket := (rest[0].CollectedAt / 60000) * 60000
		if nextBucket <= lastBucket {
			nextBucket = lastBucket + 60000
		}
		r.backfillMu.Lock()
		if r.backfillRoundID == roundID {
			r.metricsPendingActive = true
			r.metricsPendingBucket = nextBucket
			r.metricsPendingFailures = 0
		}
		r.backfillMu.Unlock()
		samples = rest
		timer := time.NewTimer(gap)
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return
		case <-timer.C:
		}
	}
}
