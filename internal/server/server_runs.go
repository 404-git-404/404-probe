package server

import (
	"context"
	"time"
)

// StartPresenceTracking records the process before it serves Agent reports.
func (a *App) StartPresenceTracking(ctx context.Context) error {
	id, err := a.store.StartServerRun(ctx, a.now())
	if err != nil {
		return err
	}
	a.serverRunID = id
	a.pruneServerRuns(ctx)
	return nil
}

// FinishPresenceTracking records the time the Server stopped serving.
func (a *App) FinishPresenceTracking() {
	if a.serverRunID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a.touchServerRun(ctx, a.now())
}

func (a *App) touchServerRun(ctx context.Context, now time.Time) bool {
	if err := a.store.TouchServerRun(ctx, a.serverRunID, now); err != nil {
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
