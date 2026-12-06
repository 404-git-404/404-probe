package agent

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"404-probe/internal/platformsupport"
	"404-probe/internal/protocol"
	"404-probe/internal/updater"
)

type identitySample struct {
	identity platformsupport.Identity
	lastOKAt time.Time
	failures int
}

type platformMonitor struct {
	read      func(context.Context) platformsupport.Identity
	timeout   time.Duration
	startedAt time.Time
	logger    *slog.Logger
	lastWarn  map[string]time.Time
	latest    atomic.Pointer[identitySample]
}

type diskUsageCollector interface {
	RunDiskUsage(context.Context, time.Duration, chan<- struct{})
}

func legacyDiskHealth(disk *protocol.DiskHealth) {
	disk.StalledSeconds = 0
	if i := slices.Index(disk.Reasons, protocol.DiskReadMismatch); i != -1 {
		disk.Reasons = slices.Clone(disk.Reasons)
		disk.Reasons[i] = protocol.DiskReadEIO
	}
}

func (r *Runner) startReportSampling(ctx context.Context) {
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var diskReady, platformReady chan struct{}
	if c, ok := r.collector.(diskUsageCollector); ok {
		diskReady = make(chan struct{})
		go c.RunDiskUsage(ctx, r.config.Interval, diskReady)
	}
	if r.platform != nil {
		r.platform.startedAt = time.Now()
		platformReady = make(chan struct{})
		go r.platform.run(ctx, r.quality.signal, platformReady)
		if r.config.UpdaterSocket != "" {
			go r.runUpdaterReportSampling(ctx)
		}
	}
	for _, ready := range []chan struct{}{diskReady, platformReady} {
		if ready != nil {
			select {
			case <-ready:
			case <-deadline.Done():
				return
			}
		}
	}
}

func (m *platformMonitor) run(ctx context.Context, wakeQuality func(), firstSample chan<- struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		m.refresh(ctx, wakeQuality)
		if firstSample != nil {
			close(firstSample)
			firstSample = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *platformMonitor) refresh(ctx context.Context, wakeQuality func()) {
	started := time.Now()
	deadline, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	identity := m.read(deadline)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	elapsed := now.Sub(started)
	latest := m.snapshot()
	reason := ""
	switch {
	case deadline.Err() != nil || elapsed >= m.timeout:
		reason = "timeout"
		latest.failures++
	case identity.OS == "":
		reason = "empty_system_name"
		latest.failures++
	default:
		latest = identitySample{identity: identity, lastOKAt: now}
		if elapsed > time.Second {
			reason = "slow"
		}
	}
	m.publish(latest)
	wakeQuality()
	if m.logger != nil && reason != "" && now.Sub(m.lastWarn[reason]) >= 10*time.Minute {
		if m.lastWarn == nil {
			m.lastWarn = make(map[string]time.Time)
		}
		m.lastWarn[reason] = now
		m.logger.Warn("system identity read", "duration", elapsed, "reason", reason)
	}
}

func (m *platformMonitor) publish(s identitySample) { m.latest.Store(&s) }

func (m *platformMonitor) snapshot() identitySample {
	latest := m.latest.Load()
	if latest == nil {
		return identitySample{identity: platformsupport.UnknownIdentity()}
	}
	return *latest
}

func (m *platformMonitor) osReadFailed(sample identitySample, now time.Time) bool {
	return sample.failures >= 3 || (sample.lastOKAt.IsZero() && !m.startedAt.IsZero() && now.Sub(m.startedAt) > 3*time.Minute)
}

func (r *Runner) platformUnsupported() bool {
	return r.deferredPlatformPolicy().DeferredUnsupported
}

func (r *Runner) deferredPlatformPolicy() platformsupport.Policy {
	if r.platform != nil {
		return r.platform.snapshot().identity.Deferred
	}
	return platformsupport.Policy{DeferredUnsupported: r.deferredUnsupported}
}

func (r *Runner) qualityExclusion() string {
	if r.platform != nil {
		return r.platform.snapshot().identity.Quality.Reason
	}
	if r.quality != nil {
		return r.quality.excludedReason
	}
	return ""
}

type updaterReportSample struct {
	health    protocol.UpdaterHealth
	removal   bool
	uninstall bool
}

func (r *Runner) runUpdaterReportSampling(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		health := r.updaterHealth(ctx)
		r.updaterReport.Store(&updaterReportSample{health: health, removal: r.remoteRemovalCapability(ctx),
			uninstall: !r.config.LocalServerAgent && health.Status == "healthy" && r.lifecycleCall(ctx, updater.ActionLifecycleCaps) == nil})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runner) reportUpdaterSample(ctx context.Context) updaterReportSample {
	if r.platformUnsupported() || r.config.UpdaterSocket == "" {
		return updaterReportSample{health: protocol.UpdaterHealth{Status: "unsupported", Reason: "system_unsupported"}}
	}
	if r.platform == nil {
		// In-process fixtures with an explicit platform use their injected peer.
		return updaterReportSample{health: r.updaterHealth(ctx), removal: r.remoteRemovalCapability(ctx)}
	}
	if sample := r.updaterReport.Load(); sample != nil {
		return *sample
	}
	return updaterReportSample{health: protocol.UpdaterHealth{Status: "unsupported", Reason: "system_unsupported"}}
}
