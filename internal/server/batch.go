package server

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	batchUpgradeAll   = "upgrade_all"
	batchSystemUpdate = "system_update"
	batchParallel     = 2
	batchFailureLimit = 3
)

type batchItem struct {
	AgentID       string  `json:"agent_id"`
	Name          string  `json:"name"`
	Status        string  `json:"status"`
	Reason        *string `json:"reason"`
	NextAllowedAt *int64  `json:"next_allowed_at,omitempty"`
	StartedAt     int64   `json:"started_at"`
	FinishedAt    int64   `json:"finished_at"`
	serverLocal   bool
}

type batchStatus struct {
	BatchID       string      `json:"batch_id"`
	Kind          string      `json:"kind"`
	State         string      `json:"state"`
	StartedAt     int64       `json:"started_at"`
	FinishedAt    int64       `json:"finished_at"`
	TargetVersion string      `json:"target_version"`
	FailedCount   int         `json:"failed_count"`
	Items         []batchItem `json:"items"`
}

type batchRunner func(context.Context, string) batchResult

type batchResult struct {
	status        string
	reason        *string
	nextAllowedAt *int64
}

type batchWork struct {
	batchStatus
	inFlight int
	run      batchRunner
}

type batchQueue struct {
	mu      sync.Mutex
	current map[string]*batchWork
	active  int
}

func (q *batchQueue) start(ctx context.Context, now func() time.Time, batch batchStatus, run batchRunner) (batchStatus, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if existing := q.current[batch.Kind]; existing != nil && existing.FinishedAt == 0 {
		return existing.snapshot(), false
	}
	if q.current == nil {
		q.current = make(map[string]*batchWork)
	}
	batch.State, batch.StartedAt = "running", now().UnixMilli()
	work := &batchWork{batchStatus: batch, run: run}
	q.current[batch.Kind] = work
	q.dispatch(ctx, now)
	return work.snapshot(), true
}

func (q *batchQueue) status(kind string) batchStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	if work := q.current[kind]; work != nil {
		return work.snapshot()
	}
	return batchStatus{State: "idle"}
}

func (q *batchQueue) cancel(kind string, now func() time.Time) batchStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	work := q.current[kind]
	if work == nil {
		return batchStatus{State: "idle"}
	}
	if work.State == "running" {
		work.stop("canceled", "batch_canceled", now().UnixMilli())
		work.finishIfDrained(now().UnixMilli())
	}
	return work.snapshot()
}

func (q *batchQueue) dispatch(ctx context.Context, now func() time.Time) {
	for _, kind := range []string{batchUpgradeAll, batchSystemUpdate} {
		work := q.current[kind]
		if work == nil || work.State != "running" {
			continue
		}
		for i := range work.Items {
			if q.active >= batchParallel || ctx.Err() != nil {
				break
			}
			item := &work.Items[i]
			if item.Status != "queued" {
				continue
			}
			if item.serverLocal && work.inFlight != 0 {
				break
			}
			item.Status, item.StartedAt = "running", now().UnixMilli()
			work.inFlight++
			q.active++
			go q.execute(ctx, now, work, i, item.AgentID)
		}
		work.finishIfDrained(now().UnixMilli())
	}
}

func (q *batchQueue) execute(ctx context.Context, now func() time.Time, work *batchWork, index int, agentID string) {
	result := work.run(ctx, agentID)
	q.mu.Lock()
	defer q.mu.Unlock()
	work.inFlight--
	q.active--
	finished := now().UnixMilli()
	item := &work.Items[index]
	item.Status, item.Reason, item.NextAllowedAt, item.FinishedAt = result.status, result.reason, result.nextAllowedAt, finished
	if result.status == "failed" {
		work.FailedCount++
		if work.FailedCount >= batchFailureLimit && work.State == "running" {
			work.stop("stopped", "failure_limit", finished)
		}
	}
	work.finishIfDrained(finished)
	q.dispatch(ctx, now)
}

func (w *batchWork) stop(state, reason string, now int64) {
	w.State = state
	for i := range w.Items {
		item := &w.Items[i]
		if item.Status == "queued" {
			item.Status, item.Reason, item.FinishedAt = "canceled", &reason, now
		}
	}
}

func (w *batchWork) finishIfDrained(now int64) {
	if w.inFlight != 0 || w.FinishedAt != 0 {
		return
	}
	for _, item := range w.Items {
		if item.Status == "queued" {
			return
		}
	}
	if w.State == "running" {
		w.State = "finished"
	}
	w.FinishedAt = now
}

func (w *batchWork) snapshot() batchStatus {
	view := w.batchStatus
	view.Items = slices.Clone(w.Items)
	return view
}
