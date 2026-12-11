package server

import (
	"crypto/rand"
	"slices"
	"sync"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const (
	outboundWatchTTL       = time.Minute
	outboundRenewBefore    = 10 * time.Second
	outboundStaleAfter     = 10 * time.Second
	outboundDelayTTL       = 30 * time.Second
	outboundDelayRetention = 5 * time.Minute
	canvasProgressPoll     = time.Second
)

type outboundCanvas struct {
	mu     sync.Mutex
	agents map[string]*canvasAgent
}

type canvasAgent struct {
	epoch          uint64
	session        string
	lastReport     time.Time
	traffic, delay bool
	watch          trafficWatch
	activeDelay    string
	delays         map[string]*delayBatch
}

type trafficWatch struct {
	id                        string
	viewerUntil, grantedUntil time.Time
	updated                   time.Time
	sequence                  uint64
	unavailable               bool
	edges                     []protocol.OutboundEdge
}

type delayBatch struct {
	task protocol.OutboundDelayTask
	view delayView
}

type delayView struct {
	State     string                          `json:"state"`
	Results   *[]protocol.OutboundDelayResult `json:"results,omitempty"`
	ErrorCode string                          `json:"error_code,omitempty"`
}

func (b *delayBatch) fail(code string) {
	if b.view.State == "pending" {
		b.view = delayView{State: "failed", ErrorCode: code}
	}
}

func (c *outboundCanvas) report(state storage.State, at time.Time, traffic, delay bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	agent := c.agents[state.AgentID]
	if agent == nil {
		if !traffic && !delay {
			return
		}
		agent = &canvasAgent{delays: make(map[string]*delayBatch)}
		c.agents[state.AgentID] = agent
	}
	if agent.epoch != state.Epoch || agent.session != state.SessionID || !traffic {
		agent.watch = trafficWatch{}
	}
	if agent.epoch != state.Epoch || agent.session != state.SessionID || !delay {
		if batch := agent.delays[agent.activeDelay]; batch != nil {
			batch.fail("offline")
		}
		agent.activeDelay = ""
	}
	agent.epoch, agent.session, agent.lastReport = state.Epoch, state.SessionID, at
	agent.traffic, agent.delay = traffic, delay
}

func (a *App) recordCanvasCapabilities(state storage.State, at time.Time, traffic, delay bool) {
	// Reports can finish publishing out of order. The current state owns
	// capability negotiation, observation leases, and batch results.
	a.mu.RLock()
	defer a.mu.RUnlock()
	current, ok := a.states[state.AgentID]
	if ok && current.Epoch == state.Epoch && current.SessionID == state.SessionID && current.Sequence == state.Sequence {
		a.canvas.report(state, at, traffic, delay)
	}
}

func (c *outboundCanvas) accept(id string, request protocol.ControlClaimRequest, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	agent := c.agents[id]
	if agent == nil || agent.epoch != request.AgentEpoch || agent.session != request.SessionID {
		return
	}
	p := request.Canvas
	watch := &agent.watch
	if sample := p.Traffic; agent.traffic && sample != nil && watch.id == sample.ObservationID &&
		now.Before(watch.viewerUntil) && sample.Sequence > watch.sequence && !watch.grantedUntil.IsZero() {
		watch.sequence = sample.Sequence
		watch.updated, watch.unavailable = now, sample.Unavailable
		if !sample.Unavailable {
			watch.edges = append([]protocol.OutboundEdge{}, sample.Edges...)
		}
	}
	if result := p.Delay; agent.delay && result != nil && result.RequestID == agent.activeDelay {
		batch := agent.delays[result.RequestID]
		if batch == nil || batch.view.State != "pending" {
			return
		}
		switch {
		case now.UnixMilli() >= batch.task.Deadline:
			batch.fail("timeout")
		case result.Unavailable:
			batch.fail("clash_unavailable")
		case slices.EqualFunc(batch.task.Names, result.Results, func(name string, result protocol.OutboundDelayResult) bool { return name == result.Name }):
			batch.view = delayView{State: "done", Results: &result.Results}
		}
	}
}

func (c *outboundCanvas) claim(id string, request protocol.ControlClaimRequest, now time.Time, offlineAfter time.Duration) (*protocol.ControlCanvasCommand, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	agent := c.agents[id]
	if agent == nil || agent.epoch != request.AgentEpoch || agent.session != request.SessionID || now.Sub(agent.lastReport) > offlineAfter {
		return nil, false
	}
	command := protocol.ControlCanvasCommand{ServerTime: now.UnixMilli()}
	watch := &agent.watch
	observing := agent.traffic && now.Before(watch.viewerUntil)
	if observing {
		if watch.grantedUntil.Sub(now) <= outboundRenewBefore && watch.viewerUntil.After(watch.grantedUntil) {
			watch.grantedUntil = watch.viewerUntil
		}
		if request.Canvas.ObservationID != watch.id || request.Canvas.Deadline != watch.grantedUntil.UnixMilli() {
			command.Observation = &protocol.OutboundObservation{ID: watch.id, Deadline: watch.grantedUntil.UnixMilli()}
		}
	}
	batch := agent.delays[agent.activeDelay]
	measuring := agent.delay && batch != nil && batch.view.State == "pending" && now.UnixMilli() < batch.task.Deadline
	if measuring && request.Canvas.DelayID != batch.task.ID {
		task := batch.task
		command.Delay = &task
	}
	short := observing || measuring
	if command.Observation == nil && command.Delay == nil {
		return nil, short
	}
	return &command, short
}

func (c *outboundCanvas) expire(now time.Time, offlineAfter time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, agent := range c.agents {
		if !now.Before(agent.watch.viewerUntil) {
			agent.watch = trafficWatch{}
		}
		for requestID, batch := range agent.delays {
			switch {
			case now.UnixMilli() >= batch.task.Deadline:
				batch.fail("timeout")
			case now.Sub(agent.lastReport) > offlineAfter:
				batch.fail("offline")
			}
			if now.UnixMilli() >= batch.task.Deadline+outboundDelayRetention.Milliseconds() {
				delete(agent.delays, requestID)
			}
		}
		if len(agent.delays) == 0 && now.Sub(agent.lastReport) > offlineAfter {
			delete(c.agents, id)
		}
	}
}

func (a *canvasAgent) matches(state *storage.State) bool {
	return a != nil && state != nil && a.epoch == state.Epoch && a.session == state.SessionID
}

func (w *trafficWatch) follow(now time.Time) bool {
	if !now.Before(w.viewerUntil) {
		*w = trafficWatch{id: rand.Text()}
	}
	w.viewerUntil = now.Add(outboundWatchTTL)
	return w.grantedUntil.Sub(now) <= outboundRenewBefore && w.viewerUntil.After(w.grantedUntil)
}
