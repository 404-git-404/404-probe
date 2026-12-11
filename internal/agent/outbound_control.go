package agent

import (
	"context"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/protocol"
)

const trafficInterval = protocol.OutboundIntervalMS * time.Millisecond

type canvasControl struct {
	ctx     context.Context
	clash   clashClient
	workers sync.WaitGroup

	observation    protocol.OutboundObservation
	observeUntil   time.Time
	renewal        chan time.Time
	stopTraffic    context.CancelFunc
	samples        chan protocol.OutboundTrafficSample
	sampleSequence *atomic.Uint64
	latest         *protocol.OutboundTrafficSample

	delayID     string
	delayDone   chan protocol.OutboundDelayReport
	delayResult *protocol.OutboundDelayReport
}

func (c *canvasControl) apply(command *protocol.ControlCanvasCommand, sent, now time.Time) {
	if observation := command.Observation; observation != nil {
		until := canvasDeadline(command, observation.Deadline, sent, time.Minute)
		if now.Before(until) {
			if c.observation.ID != observation.ID {
				c.sampleSequence = new(atomic.Uint64)
			}
			if c.observation.ID != observation.ID || !now.Before(c.observeUntil) {
				if c.stopTraffic != nil {
					c.stopTraffic()
				}
				ctx, stop := context.WithCancel(c.ctx)
				c.stopTraffic = stop
				c.renewal = make(chan time.Time, 1)
				c.samples = make(chan protocol.OutboundTrafficSample, 1)
				c.latest = nil
				renewal, samples, sequence := c.renewal, c.samples, c.sampleSequence
				c.workers.Go(func() {
					c.clash.observeTraffic(ctx, observation.ID, until, renewal, samples, sequence)
				})
			} else {
				replaceCanvasValue(c.renewal, until)
			}
			c.observation, c.observeUntil = *observation, until
		}
	}
	if task := command.Delay; task != nil && task.ID != c.delayID && c.delayDone == nil {
		until := canvasDeadline(command, task.Deadline, sent, 30*time.Second)
		if now.Before(until) && protocol.ValidOutboundDelayNames(task.Names) {
			c.delayID, c.delayResult = task.ID, nil
			done := make(chan protocol.OutboundDelayReport, 1)
			c.delayDone = done
			c.workers.Go(func() {
				ctx, stop := context.WithDeadline(c.ctx, until)
				defer stop()
				done <- c.clash.measureOutboundDelay(ctx, *task)
			})
		}
	}
}

// The request had already left the Agent at ReceivedAt. Using that bound
// translates the Server deadline conservatively onto the Agent's monotonic
// clock, including when the response traverses a slow link.
func canvasDeadline(command *protocol.ControlCanvasCommand, deadline int64, sent time.Time, maxLease time.Duration) time.Time {
	if command.ReceivedAt <= 0 || command.ReceivedAt > command.ServerTime || deadline <= command.ServerTime ||
		deadline-command.ServerTime > maxLease.Milliseconds() {
		return time.Time{}
	}
	remaining := deadline - command.ReceivedAt
	if remaining > (maxLease + 35*time.Second).Milliseconds() {
		return time.Time{}
	}
	return sent.Add(time.Duration(remaining) * time.Millisecond)
}

func (c *canvasControl) progress(now time.Time) *protocol.ControlCanvasProgress {
	observation := c.observation
	if !now.Before(c.observeUntil) {
		observation, c.latest = protocol.OutboundObservation{}, nil
	}
	if observation.ID != "" {
		select {
		case sample := <-c.samples:
			c.latest = &sample
		default:
		}
	}
	select {
	case result := <-c.delayDone:
		c.delayDone = nil
		c.delayResult = &result
	default:
	}
	return &protocol.ControlCanvasProgress{
		ObservationID: observation.ID, Deadline: observation.Deadline,
		Traffic: c.latest, DelayID: c.delayID, Delay: c.delayResult,
	}
}

func replaceCanvasValue[T any](ch chan T, value T) {
	select {
	case <-ch:
	default:
	}
	ch <- value
}

func (c clashClient) observeTraffic(ctx context.Context, id string, until time.Time, renew <-chan time.Time, samples chan protocol.OutboundTrafficSample, sequence *atomic.Uint64) {
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()
	expiry := time.NewTimer(time.Until(until))
	defer expiry.Stop()
	sampler := outboundTrafficSampler{}
	for {
		if ctx.Err() != nil {
			return
		}
		// Renewals arriving during a read take effect before the next read.
		select {
		case until = <-renew:
			expiry.Reset(time.Until(until))
		default:
		}
		now := time.Now()
		if !now.Before(until) {
			return
		}
		readCtx, stop := context.WithDeadline(ctx, until)
		readCtx, stopRead := context.WithTimeout(readCtx, trafficInterval)
		connections, err := c.connections(readCtx)
		stopRead()
		stop()
		sample := protocol.OutboundTrafficSample{ObservationID: id, Sequence: sequence.Add(1), Unavailable: err != nil}
		if err == nil {
			sample.Edges = sampler.sample(now, connections)
		}
		replaceCanvasValue(samples, sample)
		waitForTick := true
		for waitForTick {
			select {
			case <-ctx.Done():
				return
			case until = <-renew:
				expiry.Reset(time.Until(until))
			case <-expiry.C:
				return
			case <-ticker.C:
				waitForTick = false
			}
		}
	}
}

func (c clashClient) measureOutboundDelay(ctx context.Context, task protocol.OutboundDelayTask) protocol.OutboundDelayReport {
	report := protocol.OutboundDelayReport{RequestID: task.ID, Results: make([]protocol.OutboundDelayResult, len(task.Names))}
	unavailable := make([]bool, len(task.Names))
	queue := make(chan int, len(task.Names))
	for i := range task.Names {
		queue <- i
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(8, len(task.Names)) {
		workers.Go(func() {
			for index := range queue {
				name := task.Names[index]
				if ctx.Err() != nil {
					code := "timeout"
					report.Results[index] = protocol.OutboundDelayResult{Name: name, Error: &code}
					continue
				}
				report.Results[index], unavailable[index] = c.outboundDelay(ctx, name)
			}
		})
	}
	workers.Wait()
	report.Unavailable = len(task.Names) != 0
	for _, failed := range unavailable {
		report.Unavailable = report.Unavailable && failed
	}
	if report.Unavailable {
		report.Results = nil
	}
	return report
}

func clashDelayPath(name string) string {
	const target = "https://cp.cloudflare.com/generate_204"
	query := url.Values{"url": {target}, "timeout": {strconv.FormatInt(clashDelayTimeout.Milliseconds(), 10)}}
	return "/proxies/" + url.PathEscape(name) + "/delay?" + query.Encode()
}
