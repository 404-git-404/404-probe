package agent

import (
	"404-probe/internal/protocol"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

type qualityLane struct {
	target    protocol.QualityTarget
	next      time.Time
	cancel    context.CancelFunc
	busy      bool
	semantics string
	interval  time.Duration // the nominal period this lane was scheduled with
}
type qualitySampleDone struct {
	lane    *qualityLane
	sample  protocol.QualitySample
	auth    uint64
	clockOK bool
	anchor  uint64
}

func qualityClockValid(anchorWall, startWall, finishWall int64, sinceAnchor, duration time.Duration) bool {
	if startWall <= 0 || finishWall < startWall || duration < 0 || duration > 6*time.Second {
		return false
	}
	wallDuration := time.Duration(finishWall-startWall) * time.Millisecond
	anchorDelta := time.Duration(startWall-anchorWall) * time.Millisecond
	return math.Abs(float64(wallDuration-duration)) <= float64(time.Second) && math.Abs(float64(anchorDelta-sinceAnchor)) <= float64(time.Second)
}

type qualityClockFence struct {
	point      time.Time
	generation uint64
}

func (f *qualityClockFence) accept(generation uint64, valid bool, now time.Time) bool {
	if generation != f.generation {
		return false
	}
	if !valid {
		f.point = now
		f.generation++
		return false
	}
	return true
}

type qualityHTTPDone struct {
	upload           *qualityUpload
	config           *protocol.QualityConfig
	ack              protocol.QualityBatchResponse
	err              error
	generation, auth uint64
	replay           bool
	replayCount      int
	replayFlight     uint64
}
type qualitySchedule struct{ lanes map[string]*qualityLane }

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func qualityDelay(base time.Duration, random func() float64) time.Duration {
	x := random()
	if x < 0 {
		x = 0
	}
	if x > 1 {
		x = 1
	}
	return time.Duration(float64(base) * (0.8 + 0.4*x))
}
func qualityLaneKey(t protocol.QualityTarget) string {
	return t.Slot + "/" + t.Family + "/" + t.Protocol
}
func qualitySameLane(a, b protocol.QualityTarget) bool {
	return a.ID == b.ID && a.SlotRevision == b.SlotRevision && a.Protocol == b.Protocol && a.Host == b.Host && a.Port == b.Port && a.Family == b.Family
}
func (s *qualitySchedule) reconcile(c *protocol.QualityConfig, now time.Time, random func() float64) {
	if s.lanes == nil {
		s.lanes = map[string]*qualityLane{}
	}
	wanted := map[string]protocol.QualityTarget{}
	if c != nil && c.Supported && c.Enabled {
		for _, t := range c.Targets {
			if t.Status == "active" && (t.Family == "ipv4" || c.IPv6) {
				wanted[qualityLaneKey(t)] = t
			}
		}
	}
	for key, l := range s.lanes {
		t, ok := wanted[key]
		if !ok || !qualitySameLane(l.target, t) || c != nil && l.semantics != c.Semantics {
			if l.cancel != nil {
				l.cancel()
			}
			delete(s.lanes, key)
		}
	}
	interval := time.Duration(0)
	if c != nil {
		interval = time.Duration(c.IntervalMS) * time.Millisecond
	}
	if c == nil {
		return
	}
	for i, t := range c.Targets {
		key := qualityLaneKey(t)
		if _, ok := wanted[key]; !ok {
			continue
		}
		if l, ok := s.lanes[key]; !ok {
			delay := qualityDelay(interval, random)
			if len(wanted) > 12 {
				// Spread a newly authorized group through its first period. The established
				// per-lane jitter takes over after that first probe.
				delay = interval * time.Duration(i+1) / time.Duration(len(c.Targets))
			}
			s.lanes[key] = &qualityLane{target: t, semantics: c.Semantics, interval: interval, next: now.Add(delay)}
		} else {
			l.target.ConnectTimeoutMS = t.ConnectTimeoutMS
			if interval == l.interval {
				continue
			}
			// A new frequency applies to a running lane without waiting out the old period: a shorter one
			// pulls the next probe forward, a longer one takes effect after the one already scheduled.
			if interval < l.interval {
				l.next = minTime(l.next, now.Add(qualityDelay(interval, random)))
			}
			l.interval = interval
		}
	}
}
func qualityBackoff(failures int, base time.Duration, random func() float64) time.Duration {
	if failures > 6 {
		failures = 6
	}
	delay := base * time.Duration(1<<max(0, failures-1))
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	delay = qualityDelay(delay, random)
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return delay
}

func (r *Runner) runQualityWorker(ctx context.Context) {
	if r.quality == nil || (r.platform == nil && r.qualityExclusion() != "") {
		return
	}
	control := r.quality
	clock := control.now
	if clock == nil {
		clock = time.Now
	}
	random := control.random
	if random == nil {
		random = rand.Float64
	}
	probe := control.probe
	stagedProbe := probe
	if probe == nil {
		tcp := NewTCPExecutor()
		var icmp *ICMPExecutor
		if e, ok := r.executor.(*ProbeExecutor); ok {
			tcp, _ = e.tcp.(*TCPExecutor)
			icmp, _ = e.icmp.(*ICMPExecutor)
		}
		if tcp == nil {
			tcp = NewTCPExecutor()
		}
		if icmp == nil {
			icmp = NewICMPExecutor()
		}
		probe = func(ctx context.Context, t protocol.QualityTarget) qualityProbeResult {
			if t.Protocol == "icmp" {
				return icmp.qualityProbe(ctx, t)
			}
			return tcp.qualityProbe(ctx, t)
		}
		stagedProbe = func(ctx context.Context, t protocol.QualityTarget) qualityProbeResult {
			if t.Protocol == "icmp" {
				return icmp.qualityStagedProbe(ctx, t)
			}
			return tcp.qualityStagedProbe(ctx, t)
		}
	}
	queue := qualityQueue{}
	control.mu.Lock()
	queue.sequence = control.sequence
	initialStop := control.stopSerial
	if len(control.retained) > 0 {
		queue.retained = append([]qualityRow(nil), control.retained...)
		queue.retainedBytes = control.retainedBytes
	}
	queue.wallClock.restoreRollback(control.wallRollbackAt, control.hasWallRollback)
	control.mu.Unlock()
	var schedule qualitySchedule
	var workers sync.WaitGroup
	finished := make(chan qualitySampleDone, 6)
	httpDone := make(chan qualityHTTPDone, 8)
	flights := map[*qualityLane]bool{}
	var uploadCancel, fetchCancel, replayCancel context.CancelFunc
	var replay []qualityRow
	var nextReplay time.Time
	var replayFlight, replayReset uint64
	var auth uint64
	auth = initialStop
	defer func() {
		for l := range flights {
			l.cancel()
		}
		if uploadCancel != nil {
			uploadCancel()
		}
		if fetchCancel != nil {
			fetchCancel()
		}
		if replayCancel != nil {
			replayCancel()
		}
		workers.Wait()
		control.mu.Lock()
		control.sequence = queue.sequence
		if control.stopSerial == auth {
			queue.expire(clock())
			control.retained = append([]qualityRow(nil), queue.retained...)
			control.retainedBytes = queue.retainedBytes
			control.wallRollbackAt, control.hasWallRollback = queue.wallClock.snapshotRollback()
		} else {
			control.retained = nil
			control.retainedBytes = 0
		}
		control.mu.Unlock()
		queue.clear()
	}()
	var config *protocol.QualityConfig
	var allowed bool
	var generation uint64
	var nextUpload, nextFetch time.Time
	var uploadFailures, fetchFailures int
	var modernFetch bool
	startup := clock()
	anchor := qualityClockFence{point: startup}
	queue.addGap(startup.UnixMilli(), startup.UnixMilli(), "restart", nil) // Known startup only, no invented prior downtime.
	for {
		if ctx.Err() != nil {
			return
		}
		control.mu.Lock()
		currentAllowed, wantFetch, gen := control.allowed, control.fetch, control.generation
		cfg := control.config
		stopSerial := control.stopSerial
		resetSerial := control.replayResetSerial
		control.mu.Unlock()
		if replayReset != resetSerial {
			replayReset = resetSerial
			if replayCancel != nil {
				replayCancel()
			}
			replayFlight++
			replay = nil
		}
		if reason := r.qualityExclusion(); reason != "" && (currentAllowed || wantFetch) {
			r.stopQuality(reason)
			continue
		}
		now := clock()
		modern := r.trafficV185.Load()
		if modern != modernFetch {
			modernFetch = modern
			nextFetch = time.Time{}
			fetchFailures = 0
		}
		wantFetch = wantFetch || (modern && currentAllowed)
		if stopSerial != auth || (!currentAllowed && allowed) {
			auth = stopSerial
			queue.clear()
			for l := range flights {
				l.cancel()
			}
			if uploadCancel != nil {
				uploadCancel()
			}
			if fetchCancel != nil {
				fetchCancel()
			}
			if replayCancel != nil {
				replayCancel()
			}
			replayFlight++
			replay = nil
			config = nil
			schedule.reconcile(nil, now, random)
			r.logger.Info("quality queue discarded", "reason", "authorization_stopped")
		}
		allowed = currentAllowed
		generation = gen
		if allowed && cfg != nil {
			config = cfg
			if !config.Supported {
				r.stopQuality("session_unsupported")
				continue
			}
		}
		if allowed {
			if r.startNAT64Discovery(ctx, config) {
				schedule.reconcile(config, now, random)
			} else {
				schedule.reconcile(nil, now, random) // user targets wait for the first discovery
			}
		} else {
			schedule.reconcile(nil, now, random)
		}
		if control.scheduleObserved != nil {
			control.scheduleObserved(auth, len(schedule.lanes))
		}
		if !wantFetch && fetchCancel != nil {
			fetchCancel()
		}
		queue.expire(now)
		if allowed && config != nil {
			var triggerReplay, external bool
			var triggerSerial uint64
			var replaySince int64
			control.mu.Lock()
			if control.backfillSerial != control.backfillConsumed {
				triggerReplay = true
				triggerSerial = control.backfillSerial
				resetSerial = control.replayResetSerial
				external = control.backfillExternal
				if external && control.backfillHasSince {
					replaySince = control.backfillSince
				}
			}
			control.mu.Unlock()
			if triggerReplay {
				var cursorRows []qualityRow
				if external {
					cursorRows = queue.snapshotRetainedSince(now, replaySince)
				}
				control.mu.Lock()
				if control.replayResetSerial != resetSerial || control.backfillSerial != triggerSerial {
					control.mu.Unlock()
					continue
				}
				control.backfillConsumed = triggerSerial
				control.backfillExternal = false
				control.backfillHasSince = false
				control.backfillSince = 0
				if !r.haBackfillSupported.Load() {
					control.mu.Unlock()
					continue
				}
				if external && len(cursorRows) > 0 {
					cursorMinSeq := qualitySeqInt(cursorRows[0].seq)
					for _, row := range cursorRows[1:] {
						cursorMinSeq = min(cursorMinSeq, qualitySeqInt(row.seq))
					}
					if !control.replayPendingActive {
						control.replayPendingActive = true
						control.replayPendingMinSeq = cursorMinSeq
						control.replayPendingFailures = 0
					} else if cursorMinSeq < control.replayPendingMinSeq {
						control.replayPendingMinSeq = cursorMinSeq
						control.replayPendingFailures = 0
					}
				}
				pendingActive := control.replayPendingActive
				pendingMinSeq := control.replayPendingMinSeq
				replayReset = control.replayResetSerial
				control.mu.Unlock()
				if replayCancel != nil {
					replayCancel()
				}
				replayFlight++
				if pendingActive {
					replay = queue.snapshotRetainedFromSeq(now, pendingMinSeq)
					if len(replay) == 0 {
						control.mu.Lock()
						if control.replayResetSerial == replayReset {
							control.replayPendingActive = false
							control.replayPendingMinSeq = 0
							control.replayPendingFailures = 0
						}
						control.mu.Unlock()
					} else {
						// Every Agent recovers at once, when the Server is busiest: spread
						// the replays. Each round, retries included, draws its own wait.
						nextReplay = now.Add(time.Duration(random() * float64(qualityReplayMaxDelay)))
					}
				} else {
					replay = nil
				}
				if external {
					uploadFailures = 0
					if nextUpload.After(now) {
						nextUpload = now
					}
				}
			}
		}
		// Oldest due lane first, stable tie break; pending lanes retain their
		// deadline when six workers are busy instead of being skipped for 30s.
		ordered := make([]*qualityLane, 0, len(schedule.lanes))
		for _, l := range schedule.lanes {
			ordered = append(ordered, l)
		}
		sort.Slice(ordered, func(i, j int) bool {
			if ordered[i].next.Equal(ordered[j].next) {
				return qualityLaneKey(ordered[i].target) < qualityLaneKey(ordered[j].target)
			}
			return ordered[i].next.Before(ordered[j].next)
		})
		for _, lane := range ordered {
			if now.Before(lane.next) {
				continue
			}
			scheduled := lane.next
			if !lane.busy && len(flights) >= 6 {
				continue
			}
			lane.next = now.Add(qualityDelay(time.Duration(config.IntervalMS)*time.Millisecond, random)) // Never catch up missed ticks.
			if lane.busy {
				queue.addGap(scheduled.UnixMilli(), now.UnixMilli(), "unknown_gap", nil)
				continue
			}
			if now.Sub(scheduled) > 5*time.Second {
				queue.addGap(scheduled.UnixMilli(), now.UnixMilli(), "unknown_gap", nil)
			}
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			lane.cancel = cancel
			lane.busy = true
			flights[lane] = true
			target, revision, frozenAuth := lane.target, config.Revision, auth
			runProbe := probe
			intervalMS := config.IntervalMS
			if config.Semantics == protocol.QualityStagedSemantics {
				runProbe = stagedProbe
			}
			frozenAnchor, frozenAnchorGeneration := anchor.point, anchor.generation
			workers.Add(1)
			go func(l *qualityLane) {
				defer workers.Done()
				defer cancel()
				started := clock()
				result := runProbe(probeCtx, target)
				finishedAt := clock()
				elapsed := finishedAt.Sub(started)
				ok := qualityClockValid(frozenAnchor.UnixMilli(), started.UnixMilli(), finishedAt.UnixMilli(), started.Sub(frozenAnchor), elapsed) && started.UnixMilli() >= scheduled.UnixMilli()
				sample := protocol.QualitySample{TargetID: target.ID, ConfigRevision: revision, SlotRevision: target.SlotRevision, ScheduledAt: scheduled.UnixMilli(), StartedAt: started.UnixMilli(), FinishedAt: finishedAt.UnixMilli(), DurationMS: float64(elapsed) / float64(time.Millisecond), Outcome: result.outcome, ResolvedIP: result.ip, LatencyMS: result.latency, Sent: result.sent, Received: result.received}
				sample.Details = result.details
				if d, err := protocol.DecodeQualityDetails(sample.Details); err == nil && d != nil {
					d.IntervalMS = intervalMS
					sample.Details = d.Encode()
				}
				finished <- qualitySampleDone{lane: l, sample: sample, auth: frozenAuth, clockOK: ok, anchor: frozenAnchorGeneration}
			}(lane)
		}
		if allowed && wantFetch && fetchCancel == nil && !now.Before(nextFetch) {
			fetchCtx, cancel := context.WithCancel(ctx)
			fetchCancel = cancel
			token := generation
			workers.Add(1)
			go func() {
				defer workers.Done()
				c, err := r.fetchQualityConfig(fetchCtx)
				httpDone <- qualityHTTPDone{config: &c, err: err, generation: token}
			}()
			nextFetch = now.Add(qualityConfigFetchInterval(modern))
		}
		if allowed && uploadCancel == nil && (len(queue.rows) > 0 || len(queue.gaps) > 0) && !now.Before(nextUpload) {
			version := 1
			if config != nil {
				version = config.Version
			}
			u, err := queue.pack(strconv.FormatUint(r.epoch, 10), r.sessionID, version)
			if err != nil {
				r.logger.Warn("quality batch encode", "error", err)
				nextUpload = now.Add(30 * time.Second)
			} else {
				uploadCtx, cancel := context.WithCancel(ctx)
				uploadCancel = cancel
				frozenAuth := auth
				workers.Add(1)
				go func() {
					defer workers.Done()
					var ack protocol.QualityBatchResponse
					err := r.qualityHTTP(uploadCtx, "/api/v1/agent/network-quality", u.body, protocol.QualityResponseLimit, &ack)
					httpDone <- qualityHTTPDone{upload: &u, ack: ack, err: err, auth: frozenAuth}
				}()
				nextUpload = now.Add(30 * time.Second)
			}
		}
		if allowed && config != nil && r.haBackfillSupported.Load() && replayCancel == nil && len(replay) > 0 && !now.Before(nextReplay) {
			u, consumed, err := packQualityRows(replay, strconv.FormatUint(r.epoch, 10), r.sessionID, config.Version)
			if err != nil || consumed == 0 {
				if err != nil {
					r.logger.Warn("quality backfill encode", "error", err)
				}
				replay = nil
				control.mu.Lock()
				if control.replayResetSerial == replayReset {
					control.replayPendingActive = false
					control.replayPendingMinSeq = 0
					control.replayPendingFailures = 0
				}
				control.mu.Unlock()
			} else {
				replayCtx, cancel := context.WithCancel(withBackfillRequest(ctx))
				replayCancel = cancel
				frozenAuth := auth
				flight := replayFlight
				workers.Add(1)
				go func() {
					defer workers.Done()
					var ack protocol.QualityBatchResponse
					err := r.qualityHTTP(replayCtx, "/api/v1/agent/network-quality", u.body, protocol.QualityResponseLimit, &ack)
					// Report superseded flights too so the worker can release the slot.
					select {
					case httpDone <- qualityHTTPDone{upload: &u, ack: ack, err: err, auth: frozenAuth, replay: true, replayCount: consumed, replayFlight: flight}:
					case <-ctx.Done():
					}
				}()
			}
		}
		wakeAt := now.Add(time.Hour)
		for _, l := range schedule.lanes {
			if !l.busy && len(flights) >= 6 {
				continue
			} // Completion wakes the bounded dispatcher.
			if l.next.Before(wakeAt) {
				wakeAt = l.next
			}
		}
		if allowed && wantFetch && fetchCancel == nil && nextFetch.Before(wakeAt) {
			wakeAt = nextFetch
		}
		if allowed && uploadCancel == nil && (len(queue.rows) > 0 || len(queue.gaps) > 0) && nextUpload.Before(wakeAt) {
			wakeAt = nextUpload
		}
		if allowed && config != nil && r.haBackfillSupported.Load() && replayCancel == nil && len(replay) > 0 && nextReplay.Before(wakeAt) {
			wakeAt = nextReplay
		}
		delay := wakeAt.Sub(now)
		if delay < 0 {
			delay = 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-control.wake:
		case <-timer.C:
		case done := <-finished:
			delete(flights, done.lane)
			done.lane.busy = false
			if allowed && done.auth == auth {
				if anchor.accept(done.anchor, done.clockOK, clock()) {
					if err := queue.append(done.sample, clock()); err != nil {
						r.stopQuality("sample_sequence_or_encoding")
						r.logger.Warn("quality sample rejected locally", "error", err)
					} else if control.sampleQueued != nil {
						control.sampleQueued(strconv.FormatInt(queue.sequence, 10), done.sample.Outcome)
					}
				} else {
					// A jump retires every flight sharing the old anchor. New
					// stable measurements use a real current-wall anchor;
					// neither timestamps nor the system clock are rewritten.
					queue.addGap(done.sample.StartedAt, done.sample.StartedAt, "unknown_gap", nil)
					r.logger.Warn("quality wall clock drift; sample isolated")
				}
			}
		case done := <-httpDone:
			if done.replay {
				if replayCancel != nil {
					replayCancel()
					replayCancel = nil
				}
				if done.replayFlight != replayFlight {
					break
				}
				if !allowed || done.auth != auth || !r.haBackfillSupported.Load() {
					replay = nil
					break
				}
				recordRetryableFailure := func(failureErr error) {
					replay = nil
					var abandoned bool
					var attempts int
					var failedSeq int64
					control.mu.Lock()
					if control.replayResetSerial == replayReset && control.replayPendingActive {
						control.replayPendingFailures++
						attempts = control.replayPendingFailures
						failedSeq = control.replayPendingMinSeq
						if attempts >= maxBackfillRetryAttempts {
							control.replayPendingActive = false
							control.replayPendingMinSeq = 0
							control.replayPendingFailures = 0
							abandoned = true
						}
					}
					control.mu.Unlock()
					if abandoned {
						r.logger.Warn("abandoning quality backfill after repeated failures", "attempts", attempts, "min_seq", failedSeq, "error", failureErr)
					} else if attempts > 0 {
						r.logger.Warn("quality backfill batch failed; will retry after next report", "attempt", attempts, "min_seq", failedSeq, "error", failureErr)
						r.markQualityBackfillRetry()
					}
				}
				if done.err != nil {
					replay = nil
					if cause := authenticationFailure(ctx); cause != nil {
						// A normal request found the credential invalid. After re-authentication
						// the start point is still there, unless the credential is gone for good.
						if errors.Is(cause, ErrAgentRevoked) || terminalCredential(cause) {
							r.clearBackfillPending()
						}
						break
					}
					var statusErr qualityHTTPStatusError
					if errors.As(done.err, &statusErr) {
						if statusErr.code == "agent_disabled" {
							r.clearBackfillPending()
							break
						}
						// A 401 on the replay itself only fails the round.
						if statusErr.status >= 400 && statusErr.status < 500 && statusErr.status != http.StatusUnauthorized {
							control.mu.Lock()
							if control.replayResetSerial == replayReset {
								control.replayPendingActive = false
								control.replayPendingMinSeq = 0
								control.replayPendingFailures = 0
							}
							control.mu.Unlock()
							r.logger.Warn("quality backfill abandoned on client error", "status", statusErr.status, "error", done.err)
							break
						}
					}
					if ctx.Err() != nil {
						break
					}
					recordRetryableFailure(done.err)
					break
				}
				seqs := make([]string, len(done.upload.batch.Samples))
				for i, s := range done.upload.batch.Samples {
					seqs[i] = s.Sequence
				}
				acks, err := qualityAckActions(done.ack.Results, seqs)
				retryableAck := err != nil || len(acks) != len(seqs)
				if !retryableAck {
					for _, status := range acks {
						if !qualityAckTerminal(status) {
							retryableAck = true
							break
						}
					}
				}
				if retryableAck {
					if err == nil {
						err = errors.New("quality backfill non-terminal acknowledgement")
					}
					recordRetryableFailure(err)
					break
				}
				if done.replayCount >= len(replay) {
					replay = nil
					control.mu.Lock()
					if control.replayResetSerial == replayReset {
						control.replayPendingActive = false
						control.replayPendingMinSeq = 0
						control.replayPendingFailures = 0
					}
					control.mu.Unlock()
				} else {
					replay = replay[done.replayCount:]
					nextSeq := qualitySeqInt(replay[0].seq)
					control.mu.Lock()
					if control.replayResetSerial == replayReset {
						control.replayPendingActive = true
						control.replayPendingMinSeq = nextSeq
						control.replayPendingFailures = 0
					}
					control.mu.Unlock()
					nextReplay = clock().Add(r.backfillInterval())
				}
			} else if done.upload != nil {
				uploadCancel()
				uploadCancel = nil
				if !allowed || done.auth != auth {
					break
				}
				if errors.Is(done.err, errQualityAuthorization) {
					r.stopQuality("upload_authorization")
					break
				}
				complete := false
				if done.err == nil {
					var err error
					complete, err = queue.acknowledgeAt(*done.upload, done.ack, clock(), func(reason string) { r.logger.Warn("quality sample permanently rejected", "reason", reason) })
					done.err = err
				}
				if done.err != nil || !complete {
					uploadFailures++
					nextUpload = clock().Add(qualityBackoff(uploadFailures, 10*time.Second, random))
				} else {
					uploadFailures = 0
					delay := 30 * time.Second
					if len(queue.rows) > 0 {
						delay = 10 * time.Second
					}
					nextUpload = clock().Add(delay)
				}
				if control.uploadScheduled != nil {
					control.uploadScheduled(nextUpload)
				}
			} else {
				fetchCancel()
				fetchCancel = nil
				control.mu.Lock()
				fresh := control.generation == done.generation && control.allowed
				if fresh && errors.Is(done.err, errQualityAuthorization) {
					control.allowed = false
					control.fetch = false
					control.config = nil
					control.generation++
					control.stopSerial++
				}
				control.mu.Unlock()
				if !fresh || !allowed {
					break
				}
				if errors.Is(done.err, errQualityAuthorization) {
					r.logger.Info("quality stopped", "reason", "config_authorization")
					break
				}
				if done.err == nil {
					control.mu.Lock()
					if control.generation == done.generation && control.allowed && control.install(*done.config) {
						control.fetch = false
					}
					control.mu.Unlock()
					fetchFailures = 0
				} else {
					fetchFailures++
					if !modern {
						nextFetch = clock().Add(max(30*time.Second, qualityBackoff(fetchFailures, 30*time.Second, random)))
					}
				}
			}
		}
		timer.Stop()
	}
}
