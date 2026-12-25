package ha

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

var (
	handoffPoll       = 10 * time.Second
	handoffDeadline   = 3 * time.Minute
	stopTunnelTimeout = 30 * time.Second
	rollbackRetry     = 5 * time.Second
)

func (p *Primary) suspendPublisher() func() {
	p.publishState.Lock()
	p.publishPaused = true
	if p.publishCancel != nil {
		p.publishCancel()
	}
	p.publishState.Unlock()
	p.publishMu.Lock()
	return func() {
		p.publishState.Lock()
		p.publishPaused = false
		p.publishState.Unlock()
		p.publishMu.Unlock()
	}
}

func (p *Primary) flushHandoff(ctx context.Context, drain time.Time) (Position, error) {
	p.checkedHead, p.confirmationNonce = false, ""
	if err := p.fresh(); err != nil {
		return Position{}, err
	}
	head, _, err := p.readPublishHead(ctx)
	if err != nil {
		return Position{}, err
	}
	p.mu.Lock()
	state := p.journal.state
	if state.Broken || state.Head.Generation != head.Generation || state.Head.Term != head.Term {
		p.mu.Unlock()
		return Position{}, ErrRebuild
	}
	err = p.harvest()
	cut := p.journal.state.Next
	p.mu.Unlock()
	if err != nil {
		return Position{}, err
	}
	for ctx.Err() == nil {
		p.mu.Lock()
		state = p.journal.state
		p.mu.Unlock()
		if state.Broken {
			return Position{}, ErrRebuild
		}
		if state.Ack == cut {
			if err := p.uploadConfig(ctx); err != nil {
				return Position{}, err
			}
			return Position{head.Generation, state.Sequence, drain.UTC()}, nil
		}
		if err := p.uploadSegment(ctx, cut); err != nil {
			return Position{}, err
		}
	}
	return Position{}, ctx.Err()
}

// RunHandoffs runs independently of periodic lease renewal. The write
// connection stays reserved until the transfer is resolved or rollback wins.
func (a *Authority) RunHandoffs(ctx context.Context, p *Primary, stopTunnel func(context.Context) error) {
	timer := time.NewTicker(handoffPoll)
	defer timer.Stop()
	seenPath := filepath.Join(filepath.Dir(p.db), "ha-handoff-seen.json")
	var seen map[string]uint64
	_ = readLocalJSON(seenPath, &seen)
	if seen == nil {
		seen = make(map[string]uint64)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.done:
			return
		case <-timer.C:
		}
		var h handoff
		etag, err := a.store.read(ctx, "handoff", &h)
		l := a.Lease()
		if err != nil || h.Term != l.Term || h.To == l.Holder || !nodeName.MatchString(h.To) || h.Nonce == "" || seen[h.Nonce] == h.Term || !a.Serving() {
			continue
		}
		// Only the registered standby may ask. The transfer checks again.
		if fresh, _, err := a.store.Read(ctx); err != nil || fresh.Standby != h.To {
			continue
		}
		seen[h.Nonce] = h.Term
		for nonce, term := range seen {
			if term < h.Term {
				delete(seen, nonce)
			}
		}
		if err := writeLocalJSON(seenPath, seen); err != nil {
			delete(seen, h.Nonce)
			continue
		}
		if err := a.handoff(ctx, p, h, etag, stopTunnel); err != nil && !errors.Is(err, ErrFenced) {
			p.log.Warn("HA handoff", "error", err)
		}
	}
}

func (a *Authority) handoff(ctx context.Context, p *Primary, h handoff, etag string, stopTunnel func(context.Context) error) error {
	drain := time.Now()
	drainMoment, drainErr := a.now()
	ctxDeadline, cancel := context.WithTimeout(ctx, handoffDeadline)
	defer cancel()
	resume := p.suspendPublisher()
	defer resume()
	if err := a.PauseServing(); err != nil {
		a.Fence()
		return err
	}
	rolledBack := false
	err := p.store.WithWALWriter(ctxDeadline, func(_ *sql.Conn) error {
		pos, err := p.flushHandoff(ctxDeadline, drain)
		if err == nil {
			stopCtx, stop := context.WithTimeout(ctxDeadline, stopTunnelTimeout)
			err = stopTunnel(stopCtx)
			stop()
		}
		if err == nil {
			// Resolve accepted setting mutations before transferring their value.
			err = a.submit(mutation{ctx: ctxDeadline})
		}
		if err == nil {
			err = a.submit(mutation{ctx: ctxDeadline, request: h, pos: &pos})
		}
		if errors.Is(err, ErrFenced) || !a.Valid() {
			<-ctx.Done() // process shutdown cancels requests before releasing the writer
			return ErrFenced
		}
		rolledBack = a.rollbackHandoff(ctx, drain, drainMoment, drainErr) == nil
		if !rolledBack {
			<-ctx.Done()
			return ErrFenced
		}
		return err
	})
	if !rolledBack && a.Valid() && ctx.Err() == nil {
		rolledBack = a.rollbackHandoff(ctx, drain, drainMoment, drainErr) == nil
	}
	if rolledBack {
		delCtx, delCancel := context.WithTimeout(ctx, leaseTimeout)
		_ = a.store.objects.Delete(delCtx, "handoff", etag)
		delCancel()
		if markErr := a.MarkServing(); markErr != nil {
			a.Fence()
			return markErr
		}
	}
	return err
}

func (a *Authority) rollbackHandoff(ctx context.Context, drain time.Time, drainMoment moment, drainErr error) error {
	deadline, cancel := context.WithDeadline(ctx, drain.Add(leaseLimit))
	defer cancel()
	for deadline.Err() == nil && a.Valid() {
		if drainErr == nil {
			if now, err := a.now(); err != nil || drainMoment.elapsed(now) >= leaseLimit {
				break
			}
		}
		err := a.submit(mutation{ctx: deadline})
		if err == nil || errors.Is(err, ErrFenced) {
			return err
		}
		select {
		case <-deadline.Done():
		case <-a.done:
		case <-time.After(rollbackRetry):
		}
	}
	a.Fence()
	return ErrFenced
}
