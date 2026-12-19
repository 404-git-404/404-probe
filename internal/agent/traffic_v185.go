package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/protocol"
)

var reportGzipPool sync.Pool

func gzipAgentRequest(body []byte) ([]byte, error) {
	output := bytes.NewBuffer(make([]byte, 0, len(body)/2))
	writer, _ := reportGzipPool.Get().(*gzip.Writer)
	if writer == nil {
		writer, _ = gzip.NewWriterLevel(output, gzip.BestSpeed)
	} else {
		writer.Reset(output)
	}
	_, err := writer.Write(body)
	if err == nil {
		err = writer.Close()
	}
	writer.Reset(nil)
	reportGzipPool.Put(writer)
	return output.Bytes(), err
}

type reportReplyCache struct {
	revs    protocol.ReportRevs
	caps    *protocol.ReportCapabilities
	quality *protocol.QualityConfig
	checks  *protocol.SystemCheckSettings
}

func (c *reportReplyCache) supported() bool {
	return c.caps != nil && c.caps.TrafficV185
}

func resolveReportBlock[T any](incoming *T, rev string, cached **T, known *string) *T {
	switch {
	case incoming != nil:
		*cached, *known = incoming, rev
	case rev == "":
		*cached, *known = nil, ""
	case rev != *known:
		// Retain the last received value, but ask for a fresh copy.
		*known = ""
	}
	return *cached
}

func (c *reportReplyCache) resolve(response *protocol.ReportResponse, caps *protocol.ReportCapabilities) {
	if !response.Accepted || response.Revs == nil && (caps == nil || !caps.TrafficV185) {
		*c = reportReplyCache{}
		if caps != nil {
			response.Capabilities = *caps
		}
		return
	}
	var revs protocol.ReportRevs
	if response.Revs != nil {
		revs = *response.Revs
	}
	if resolved := resolveReportBlock(caps, revs.Caps, &c.caps, &c.revs.Caps); resolved != nil {
		response.Capabilities = *resolved
	}
	response.NetworkQuality = resolveReportBlock(response.NetworkQuality, revs.Quality, &c.quality, &c.revs.Quality)
	response.SystemCheckSettings = resolveReportBlock(response.SystemCheckSettings, revs.Checks, &c.checks, &c.revs.Checks)
	if !c.supported() {
		*c = reportReplyCache{}
	}
}

type claimOutcome uint8

const (
	claimIdle   claimOutcome = iota
	claimActive              // The same operation stays claimable while its local worker runs.
	claimFinished
)

const claimFallbackInterval = 5 * time.Minute

type claimLane struct {
	wake    chan struct{}
	pending atomic.Bool
}

const (
	jobsLane = iota
	upgradeLane
	removalLane
	countryLane
	claimLaneCount
)

func (r *Runner) claimSignal(index int) *claimLane {
	r.claimOnce.Do(func() {
		for i := range r.claimLanes {
			r.claimLanes[i].wake = make(chan struct{}, 1)
		}
	})
	return &r.claimLanes[index]
}

func (l *claimLane) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) setTrafficMode(enabled bool, pending protocol.ReportPending) {
	changed := r.trafficV185.Swap(enabled) != enabled
	hints := [...]bool{pending.Jobs, pending.Upgrade, pending.Removal, pending.CountryLookup}
	for i, pending := range hints {
		if !changed && !pending {
			continue
		}
		lane := r.claimSignal(i)
		if !enabled {
			lane.pending.Store(false)
		} else if pending || changed && (i == jobsLane || i == upgradeLane) {
			// Establish the capabilities maintained by these claim handlers once.
			lane.pending.Store(true)
		}
		lane.signal()
	}
}

func (r *Runner) resetReportTraffic() {
	r.reportReply = reportReplyCache{}
	r.setTrafficMode(false, protocol.ReportPending{})
	for i := range r.claimLanes {
		r.claimSignal(i).pending.Store(false)
	}
}

type claimTimer func(time.Duration) (<-chan time.Time, func())

func realClaimTimer(d time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(d)
	return timer.C, func() { stopTimer(timer) }
}

func (r *Runner) runClaimLoop(ctx context.Context, index int, timer claimTimer, claim func() claimOutcome) {
	lane := r.claimSignal(index)
	modern := r.trafficV185.Load()
	ready := !modern || lane.pending.Swap(false)
	emptyCycles := 0
	var last claimOutcome
	for ctx.Err() == nil {
		if ready {
			lane.pending.Swap(false)
			last = claim()
		}
		delay := r.config.JobInterval
		if modern {
			if last == claimFinished {
				continue // Drain independent work after a successful result.
			}
			if last == claimIdle {
				delay = claimFallbackInterval
			}
		} else if last == claimIdle {
			delay = idlePollDelay(r.config.JobInterval, emptyCycles)
			if emptyCycles < 2 {
				emptyCycles++
			}
		} else {
			emptyCycles = 0
		}

		tick, stop := timer(delay)
		ready = false
		for !ready {
			select {
			case <-ctx.Done():
				stop()
				return
			case <-tick:
				ready = r.trafficV185.Load() == modern
			case <-lane.wake:
				ready = modern && last == claimIdle && lane.pending.Load()
				if !ready && modern == r.trafficV185.Load() {
					continue
				}
			}
			break
		}
		stop()
		if current := r.trafficV185.Load(); current != modern {
			modern, emptyCycles = current, 0
			ready = !modern || lane.pending.Swap(false)
			if !ready {
				last = claimIdle
			}
		}
	}
}

func (r *Runner) applyReportTrafficHeaders(h http.Header) {
	h.Set(protocol.TrafficOfferHeader, "1")
	if !r.reportReply.supported() {
		return
	}
	h.Set("Content-Encoding", "gzip")
	protocol.PackFeatures(h)
	if known := r.reportReply.revs.Header(); known != "" {
		h.Set(protocol.KnownRevsHeader, known)
	}
	var supported bytes.Buffer
	for _, probeType := range r.jobProbeTypes() {
		if supported.Len() != 0 {
			supported.WriteByte(',')
		}
		supported.WriteString(string(probeType))
	}
	if supported.Len() != 0 {
		h.Set(protocol.ClaimTypesHeader, supported.String())
	}
	if r.config.UpdaterSocket != "" && !r.platformUnsupported() {
		version := "1"
		if r.upgradeV2ClaimSupported.Load() {
			version = "2"
		}
		h.Set(protocol.UpgradeClaimHeader, version)
	}
}

func qualityConfigFetchInterval(modern bool) time.Duration {
	if modern {
		return 10 * time.Minute
	}
	return 30 * time.Second
}
