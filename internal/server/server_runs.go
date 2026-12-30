package server

import (
	"context"
	"time"
)

// StartPresenceTracking records the process before it serves Agent reports.
// If the initial write fails, serverStartedAt is retained so CleanupLoop
// retries recording the original start time.
func (a *App) StartPresenceTracking(ctx context.Context) error {
	now := a.now()
	a.serverRunMu.Lock()
	if a.serverRunID != 0 {
		a.serverRunMu.Unlock()
		return nil
	}
	if a.serverStartedAt.IsZero() {
		a.serverStartedAt = now
	}
	startedAt := a.serverStartedAt
	a.serverRunMu.Unlock()

	id, err := a.store.StartServerRunAt(ctx, startedAt, now)
	if err != nil {
		return err
	}
	a.serverRunMu.Lock()
	if a.serverRunID == 0 {
		a.serverRunID = id
	}
	a.serverRunMu.Unlock()
	a.pruneServerRuns(ctx)
	return nil
}

// FinishPresenceTracking records the time the Server stopped serving.
func (a *App) FinishPresenceTracking() {
	id := a.currentServerRunID()
	if id == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a.touchServerRun(ctx, id, a.now())
}

func (a *App) currentServerRunID() int64 {
	a.serverRunMu.Lock()
	defer a.serverRunMu.Unlock()
	return a.serverRunID
}

func (a *App) maintainServerRun(ctx context.Context, now time.Time, lastHeartbeat *time.Time) {
	a.serverRunMu.Lock()
	id := a.serverRunID
	started := !a.serverStartedAt.IsZero()
	a.serverRunMu.Unlock()
	if id == 0 {
		if !started {
			return
		}
		if err := a.StartPresenceTracking(ctx); err != nil {
			if ctx.Err() == nil {
				a.logger.Warn("record Server start", "error", err)
			}
			return
		}
		*lastHeartbeat = now
		return
	}
	if now.Sub(*lastHeartbeat) >= time.Minute && a.touchServerRun(ctx, id, now) {
		*lastHeartbeat = now
	}
}

func (a *App) touchServerRun(ctx context.Context, id int64, now time.Time) bool {
	if err := a.store.TouchServerRun(ctx, id, now); err != nil {
		if ctx.Err() == nil {
			a.logger.Warn("record Server heartbeat", "error", err)
		}
		return false
	}
	return true
}

func (a *App) pruneServerRuns(ctx context.Context) {
	if err := a.store.PruneServerRuns(ctx, a.now()); err != nil && ctx.Err() == nil {
		a.logger.Warn("prune Server runs", "error", err)
	}
}
