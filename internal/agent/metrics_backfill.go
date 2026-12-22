package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"404-probe/internal/protocol"
)

const (
	qualityReplayBatchGap   = 2 * time.Second
	qualityReplayMaxDelay   = 10 * time.Second // random wait before a replay round starts
	backfillLostReplyMargin = 10 * time.Minute
	// 65 one-minute rows, the most one request carries: an hour of outage plus
	// the minutes at both ends of it.
	metricsBackfillMinutes          = protocol.MaxMetricsBackfillMinutes
	maxBackfillRetryAttempts        = 5
	wallClockRollbackToleranceMS    = 1000
	wallClockForwardJumpToleranceMS = 15_000
)

type wallClockTracker struct {
	mu              sync.Mutex
	initialized     bool
	lastAt          time.Time
	lastWallMS      int64
	hasMono         bool
	lastMonoMS      int64
	rollbackAt      time.Time
	rollbackHasMono bool
	rollbackMonoMS  int64
	hasRollback     bool
}

func hasMonotonicClock(t time.Time) bool {
	return t != t.Round(0)
}

func (w *wallClockTracker) observe(now time.Time) {
	w.observeWithMono(now, false, 0)
}

func (w *wallClockTracker) observeWithMono(now time.Time, hasMono bool, monoMS int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wallMS := now.UnixMilli()
	if w.initialized {
		wallDelta := wallMS - w.lastWallMS
		jumped := wallDelta < 0
		if !jumped {
			var monoDelta int64
			haveMonoDelta := false
			if hasMono && w.hasMono {
				monoDelta = monoMS - w.lastMonoMS
				haveMonoDelta = true
			} else if hasMonotonicClock(now) && hasMonotonicClock(w.lastAt) {
				monoDelta = now.Sub(w.lastAt).Milliseconds()
				haveMonoDelta = true
			}
			if haveMonoDelta && (monoDelta-wallDelta > wallClockRollbackToleranceMS || wallDelta-monoDelta > wallClockForwardJumpToleranceMS) {
				jumped = true
			}
		}
		if jumped {
			w.rollbackAt = now
			w.rollbackHasMono = hasMono
			w.rollbackMonoMS = monoMS
			w.hasRollback = true
		}
	}
	w.initialized = true
	w.lastAt = now
	w.lastWallMS = wallMS
	w.hasMono = hasMono
	w.lastMonoMS = monoMS
}

func (w *wallClockTracker) untrusted(now time.Time, window time.Duration) bool {
	return w.untrustedWithMono(now, false, 0, window)
}

func (w *wallClockTracker) untrustedWithMono(now time.Time, hasMono bool, monoMS int64, window time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.hasRollback {
		return false
	}
	if hasMono && w.rollbackHasMono {
		return time.Duration(monoMS-w.rollbackMonoMS)*time.Millisecond < window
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
	w.rollbackHasMono = false
	w.rollbackMonoMS = 0
	w.hasRollback = true
}

func (w *wallClockTracker) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initialized = false
	w.lastAt = time.Time{}
	w.lastWallMS = 0
	w.hasMono = false
	w.lastMonoMS = 0
	w.rollbackAt = time.Time{}
	w.rollbackHasMono = false
	w.rollbackMonoMS = 0
	w.hasRollback = false
}

// metricsBackfillBuffer keeps per-minute aggregates, never single samples, so
// its size does not depend on the report interval.
type metricsBackfillBuffer struct {
	mu         sync.Mutex
	minutes    []protocol.MetricsBackfillMinute // ascending by Bucket
	hasPrev    bool
	prevAt     time.Time
	prevWallMS int64
	hasPrevMon bool
	prevMono   time.Duration
	lastBucket int64
	prev       protocol.TrafficSample
}

func minuteStart(ms int64) int64 { return ms / 60000 * 60000 }

// trimLocked keeps the minutes up to current. A minute well past current was
// recorded before the clock was set back and can no longer be placed.
func (b *metricsBackfillBuffer) trimLocked(current int64) {
	oldest := current - int64(metricsBackfillMinutes-1)*60000
	b.minutes = slices.DeleteFunc(b.minutes, func(m protocol.MetricsBackfillMinute) bool {
		return m.Bucket < oldest || m.Bucket > current+60000
	})
	if extra := len(b.minutes) - metricsBackfillMinutes; extra > 0 {
		b.minutes = slices.Delete(b.minutes, 0, extra)
	}
}

func (b *metricsBackfillBuffer) record(report protocol.Report, now time.Time) {
	b.recordWithMono(report, now, false, 0)
}

func (b *metricsBackfillBuffer) recordWithMono(report protocol.Report, now time.Time, hasMono bool, mono time.Duration) {
	// A sample the Server would reject as a report must not get the whole
	// backfill request rejected. The next sample's increment still covers it.
	if !backfillableSample(report) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	current := protocol.NewTrafficSample(report)
	wallMS := now.UnixMilli()
	bucket := minuteStart(report.CollectedAt)
	var rxDelta, txDelta uint64
	var rxRate, txRate float64
	hasRate := false
	if b.hasPrev {
		var partial bool
		rxDelta, txDelta, partial = protocol.TrafficDelta(b.prev, current)
		// Like the Server, a partial increment has no rate. now carries the
		// monotonic clock in production.
		var dt float64
		if hasMono && b.hasPrevMon {
			dt = (mono - b.prevMono).Seconds()
		} else {
			dt = now.Sub(b.prevAt).Seconds()
		}
		if !partial && dt > 0 {
			rxRate, txRate, hasRate = float64(rxDelta)/dt, float64(txDelta)/dt, true
		}
		// If the wall clock stepped backward into an earlier minute or jumped
		// materially relative to monotonic time, previously buffered minutes
		// were bucketed under a different clock offset and must be dropped so
		// they are neither mixed with post-jump samples nor shifted to the
		// wrong minute on the Server.
		wallDelta := wallMS - b.prevWallMS
		jumped := bucket < b.lastBucket || -wallDelta > wallClockForwardJumpToleranceMS
		if !jumped {
			var monoDelta int64
			haveMonoDelta := false
			if hasMono && b.hasPrevMon {
				monoDelta = (mono - b.prevMono).Milliseconds()
				haveMonoDelta = true
			} else if hasMonotonicClock(now) && hasMonotonicClock(b.prevAt) {
				monoDelta = now.Sub(b.prevAt).Milliseconds()
				haveMonoDelta = true
			}
			if haveMonoDelta {
				step := wallDelta - monoDelta
				if step > wallClockForwardJumpToleranceMS || step < -wallClockForwardJumpToleranceMS {
					jumped = true
				}
			}
		}
		if jumped {
			b.minutes = nil
		}
	}
	b.hasPrev, b.prevAt, b.prevWallMS, b.hasPrevMon, b.prevMono, b.lastBucket, b.prev = true, now, wallMS, hasMono, mono, bucket, current

	i, found := slices.BinarySearchFunc(b.minutes, bucket, func(m protocol.MetricsBackfillMinute, target int64) int {
		return cmp.Compare(m.Bucket, target)
	})
	if !found {
		b.minutes = slices.Insert(b.minutes, i, protocol.MetricsBackfillMinute{Bucket: bucket})
	}
	m := &b.minutes[i]
	if m.Samples < protocol.MaxMetricsBackfillMinuteSamples {
		m.Samples++
		m.CPUSum += report.CPUPercent
		m.RAMSum += report.RAMPercent
		m.SwapSum += report.SwapPercent
		m.DiskSum += report.DiskPercent
		m.Load1Sum += report.Load1
		m.Load5Sum += report.Load5
		m.Load15Sum += report.Load15
		if hasRate {
			m.RXRateSum += rxRate
			m.TXRateSum += txRate
			m.RateSamples++
		}
		if report.CPUStealPercent != nil {
			m.StealSum += *report.CPUStealPercent
			m.StealSamples++
		}
	}
	m.RXDelta = addTraffic(m.RXDelta, rxDelta)
	m.TXDelta = addTraffic(m.TXDelta, txDelta)
	b.trimLocked(bucket)
}

func addTraffic(total, delta uint64) uint64 {
	if total > math.MaxInt64 || delta > math.MaxInt64-total {
		return math.MaxInt64
	}
	return total + delta
}

func backfillableSample(r protocol.Report) bool {
	for _, v := range []float64{r.CPUPercent, r.RAMPercent, r.SwapPercent, r.DiskPercent} {
		if !(v >= 0 && v <= 100.01) {
			return false
		}
	}
	for _, v := range []float64{r.Load1, r.Load5, r.Load15} {
		if !(v >= 0 && v <= math.MaxFloat32) {
			return false
		}
	}
	return r.CollectedAt > 0 && (r.CPUStealPercent == nil || (*r.CPUStealPercent >= 0 && *r.CPUStealPercent <= 100.01))
}

// snapshot copies the minutes from the one containing since up to, not
// including, the minute containing now.
func (b *metricsBackfillBuffer) snapshot(since int64, now time.Time) []protocol.MetricsBackfillMinute {
	current := minuteStart(now.UnixMilli())
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trimLocked(current)
	var out []protocol.MetricsBackfillMinute
	for _, m := range b.minutes {
		if m.Bucket >= minuteStart(since) && m.Bucket < current {
			out = append(out, m)
		}
	}
	return out
}

// reset drops the buffered minutes and keeps the traffic baseline.
func (b *metricsBackfillBuffer) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.minutes = nil
}

func (r *Runner) metricsBuffer() *metricsBackfillBuffer {
	r.metricsBufOnce.Do(func() {
		if r.metricsBuf == nil {
			r.metricsBuf = &metricsBackfillBuffer{}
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

func (r *Runner) currentMono() (time.Duration, bool) {
	if r.monoFunc != nil {
		return r.monoFunc(), true
	}
	return 0, false
}

func (r *Runner) backfillInterval() time.Duration {
	if r.backfillBatchInterval > 0 {
		return r.backfillBatchInterval
	}
	return qualityReplayBatchGap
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
	r.backfillReplyLost.Store(false)
	r.backfillMu.Lock()
	if r.backfillCancel != nil {
		r.backfillCancel()
		r.backfillCancel = nil
	}
	r.backfillRoundID++
	r.metricsPendingActive = false
	r.metricsPendingSince = 0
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

// reportMayBeStored says whether a failed report may still have been stored:
// its reply was lost (timeout, disconnect, 5xx or an unreadable answer).
func reportMayBeStored(err error) bool {
	var statusErr reportHTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.status >= 500
	}
	return !errors.Is(err, ErrAgentAuthInvalid) && !errors.Is(err, ErrAgentRevoked) && !errors.Is(err, ErrAgentDisabled)
}

// backfillSince is where this recovery starts, in the Agent's clock. 0 means
// the whole retained hour. replySince is the reply's backfill_since. When a
// report that asked for it got no reply, the Server may have stored it and so
// moved past the gap; the last confirmed report then bounds the start.
func (r *Runner) backfillSince(now time.Time, replySince int64, replyLost bool, lastConfirmed int64) int64 {
	mono, hasMono := r.currentMono()
	if replySince <= 0 || r.wallClock.untrustedWithMono(now, hasMono, mono.Milliseconds(), qualityRetainedAge) {
		return 0
	}
	since := replySince
	if replyLost {
		since = min(since, lastConfirmed-backfillLostReplyMargin.Milliseconds())
	}
	if since <= 0 || since > now.UnixMilli() {
		return 0
	}
	return since
}

func (r *Runner) postMetricsBackfill(ctx context.Context, payload protocol.MetricsBackfillRequest) (int, error) {
	plain, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	zipped, err := gzipAgentRequest(plain)
	if err != nil {
		return 0, err
	}
	endpoint := strings.TrimRight(r.config.ServerURL, "/") + protocol.MetricsBackfillPath
	req, err := http.NewRequestWithContext(withBackfillRequest(ctx), http.MethodPost, endpoint, bytes.NewReader(zipped))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	resp, err := doAgentServerRequest(r.client, req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxMetricsBackfillRespBytes+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("read backfill response: %w", err)
	}
	if len(limited) > protocol.MaxMetricsBackfillRespBytes {
		return resp.StatusCode, errors.New("backfill response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusLocked {
			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(limited, &envelope) == nil && envelope.Error.Code == "agent_disabled" {
				return resp.StatusCode, ErrAgentDisabled
			}
		}
		return resp.StatusCode, reportHTTPStatusError{
			status: resp.StatusCode,
			msg:    fmt.Sprintf("metrics backfill returned %s", resp.Status),
		}
	}
	var reply protocol.MetricsBackfillResponse
	if err := json.Unmarshal(limited, &reply); err != nil {
		return resp.StatusCode, fmt.Errorf("decode backfill response: %w", err)
	}
	return resp.StatusCode, nil
}

// startMetricsBackfill runs a round from since, or from an earlier unfinished
// start point.
func (r *Runner) startMetricsBackfill(ctx context.Context, since int64) {
	r.backfillMu.Lock()
	defer r.backfillMu.Unlock()
	if !r.metricsPendingActive || since < r.metricsPendingSince {
		r.metricsPendingActive = true
		r.metricsPendingSince = since
		r.metricsPendingFailures = 0
	}
	r.launchMetricsBackfillLocked(ctx)
}

// resumeMetricsBackfill retries an unfinished start point.
func (r *Runner) resumeMetricsBackfill(ctx context.Context) {
	r.backfillMu.Lock()
	defer r.backfillMu.Unlock()
	if r.metricsPendingActive {
		r.launchMetricsBackfillLocked(ctx)
	}
}

func (r *Runner) launchMetricsBackfillLocked(ctx context.Context) {
	if r.backfillCancel != nil {
		r.backfillCancel()
	}
	since := r.metricsPendingSince
	r.backfillRoundID++
	roundID := r.backfillRoundID
	roundCtx, cancel := context.WithCancel(ctx)
	r.backfillCancel = cancel
	r.backfillWG.Add(1)
	go func() {
		defer r.backfillWG.Done()
		defer cancel()
		r.runMetricsBackfillRound(roundCtx, roundID, since)
	}()
}

func (r *Runner) waitMetricsBackfill() {
	r.backfillWG.Wait()
}

func (r *Runner) finishMetricsBackfillRound(roundID uint64) {
	r.backfillMu.Lock()
	if r.backfillRoundID == roundID {
		r.metricsPendingActive = false
		r.metricsPendingSince = 0
		r.metricsPendingFailures = 0
	}
	r.backfillMu.Unlock()
}

// runMetricsBackfillRound sends every finished minute from since in one
// request. A 401 here only fails the round: the normal report decides whether
// the credential is still valid.
func (r *Runner) runMetricsBackfillRound(ctx context.Context, roundID uint64, since int64) {
	now := r.currentTime()
	minutes := r.metricsBuffer().snapshot(since, now)
	if len(minutes) == 0 {
		r.finishMetricsBackfillRound(roundID)
		return
	}
	if ctx.Err() != nil || !r.haBackfillSupported.Load() {
		return
	}
	status, err := r.postMetricsBackfill(ctx, protocol.MetricsBackfillRequest{
		Epoch:     r.epoch,
		SessionID: r.sessionID,
		AgentNow:  now.UnixMilli(),
		Minutes:   minutes,
	})
	if err == nil {
		r.finishMetricsBackfillRound(roundID)
		return
	}
	if ctx.Err() != nil {
		// Replaced by a newer round, or the runner is stopping: keep the start point.
		return
	}
	if errors.Is(err, ErrAgentDisabled) {
		r.clearBackfillPending()
		return
	}
	if status >= 400 && status < 500 && status != http.StatusUnauthorized {
		if status == http.StatusNotFound {
			r.haBackfillSupported.Store(false)
		}
		r.finishMetricsBackfillRound(roundID)
		if r.logger != nil {
			r.logger.Warn("metrics backfill abandoned on client error", "status", status, "error", err)
		}
		return
	}
	// 401, 5xx, connection failure, timeout: keep the start point, try up to 5 times.
	r.backfillMu.Lock()
	if r.backfillRoundID != roundID {
		r.backfillMu.Unlock()
		return
	}
	r.metricsPendingFailures++
	attempts := r.metricsPendingFailures
	abandoned := attempts >= maxBackfillRetryAttempts
	if abandoned {
		r.metricsPendingActive = false
		r.metricsPendingSince = 0
		r.metricsPendingFailures = 0
	}
	r.backfillMu.Unlock()
	if abandoned {
		if r.logger != nil {
			r.logger.Warn("abandoning metrics backfill after repeated failures",
				"attempts", attempts, "since", since, "status", status, "error", err)
		}
		return
	}
	if r.logger != nil {
		r.logger.Warn("metrics backfill failed; will retry after next report",
			"attempt", attempts, "since", since, "status", status, "error", err)
	}
	r.markMetricsBackfillRetry()
}
