package server

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func testBatchWork(t *testing.T, count int) ([]batchItem, batchRunner, <-chan string, map[string]chan bool) {
	t.Helper()
	started := make(chan string, count)
	results := make(map[string]chan bool)
	items := make([]batchItem, 0, count)
	for i := range count {
		id := fmt.Sprint(i)
		items = append(items, batchItem{AgentID: id, Name: id, Status: "queued"})
		results[id] = make(chan bool, 1)
	}
	run := func(ctx context.Context, id string) batchResult {
		started <- id
		select {
		case failed := <-results[id]:
			if failed {
				reason := "sample_failure"
				return batchResult{status: "failed", reason: &reason}
			}
			return batchResult{status: "succeeded"}
		case <-ctx.Done():
			return batchResult{status: "canceled"}
		}
	}
	return items, run, started, results
}

func awaitBatchStart(t *testing.T, started <-chan string) string {
	t.Helper()
	select {
	case id := <-started:
		return id
	case <-time.After(3 * time.Second):
		t.Fatal("item did not start")
		return ""
	}
}

func awaitBatchState(t *testing.T, queue *batchQueue, kind string, match func(batchStatus) bool) batchStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := queue.status(kind)
		if match(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("batch did not reach expected state: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBatchQueueGlobalConcurrencyFailureLimitAndConflict(t *testing.T) {
	var queue batchQueue
	items, run, started, results := testBatchWork(t, 7)
	first, ok := queue.start(t.Context(), time.Now, batchStatus{Kind: batchUpgradeAll, BatchID: "first", Items: items}, run)
	if !ok {
		t.Fatal("batch failed to start")
	}
	other, ok := queue.start(t.Context(), time.Now, batchStatus{Kind: batchUpgradeAll, BatchID: "other"}, run)
	if ok || other.BatchID != first.BatchID {
		t.Fatalf("overlapping batch: %+v, %t", other, ok)
	}
	firstID, secondID := awaitBatchStart(t, started), awaitBatchStart(t, started)
	secondItems, secondRun, secondStarted, secondResults := testBatchWork(t, 1)
	second, ok := queue.start(t.Context(), time.Now, batchStatus{Kind: batchSystemUpdate, Items: secondItems}, secondRun)
	if !ok || second.Items[0].Status != "queued" || first.Items[2].Status != "queued" {
		t.Fatalf("global concurrency limit crossed: %+v, %+v", first, second)
	}
	results[firstID] <- true
	results[awaitBatchStart(t, started)] <- true
	results[awaitBatchStart(t, started)] <- true
	stopped := awaitBatchState(t, &queue, batchUpgradeAll, func(b batchStatus) bool { return b.State == "stopped" })
	if stopped.FailedCount != 3 || stopped.FinishedAt != 0 || stopped.Items[4].Status != "canceled" {
		t.Fatalf("failure limit: %+v", stopped)
	}
	secondResults[awaitBatchStart(t, secondStarted)] <- false
	results[secondID] <- false
	awaitBatchState(t, &queue, batchUpgradeAll, func(b batchStatus) bool { return b.FinishedAt != 0 })
}

func TestBatchQueueCancelAndServerLocalLast(t *testing.T) {
	var queue batchQueue
	items, run, started, results := testBatchWork(t, 3)
	items[2].serverLocal = true
	queue.start(t.Context(), time.Now, batchStatus{Kind: batchSystemUpdate, Items: items}, run)
	first, second := awaitBatchStart(t, started), awaitBatchStart(t, started)
	results[first] <- false
	state := awaitBatchState(t, &queue, batchSystemUpdate, func(b batchStatus) bool { return b.Items[0].Status == "succeeded" || b.Items[1].Status == "succeeded" })
	if state.Items[2].Status != "queued" {
		t.Fatal("Server-local operation started before the remote operation finished")
	}
	canceled := queue.cancel(batchSystemUpdate, time.Now)
	if canceled.State != "canceled" || canceled.Items[2].Status != "canceled" || canceled.FinishedAt != 0 {
		t.Fatalf("cancel: %+v", canceled)
	}
	results[second] <- false
	finished := awaitBatchState(t, &queue, batchSystemUpdate, func(b batchStatus) bool { return b.FinishedAt != 0 })
	if finished.Items[0].Status != "succeeded" || finished.Items[1].Status != "succeeded" {
		t.Fatalf("started operations were canceled: %+v", finished)
	}
}
