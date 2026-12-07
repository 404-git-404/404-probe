package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/buildinfo"
	"404-probe/internal/protocol"
	"404-probe/internal/releasemetadata"
	"404-probe/internal/storage"
)

type upgradePreviewItem struct {
	AgentID        string  `json:"agent_id"`
	Name           string  `json:"name"`
	CurrentVersion string  `json:"current_version"`
	Action         string  `json:"action"`
	SkipReason     *string `json:"skip_reason"`
}

type upgradePreview struct {
	TargetVersion string               `json:"target_version"`
	Items         []upgradePreviewItem `json:"items"`
}

const (
	defaultBatchUpgradeTimeout      = 15 * time.Minute
	defaultBatchSystemUpdateTimeout = storage.SystemUpdateTimeout
	defaultBatchPollInterval        = time.Second
)

func (a *App) upgradeBatchTimeout() time.Duration {
	if a.batchUpgradeTimeout > 0 {
		return a.batchUpgradeTimeout
	}
	return defaultBatchUpgradeTimeout
}

func (a *App) systemUpdateBatchTimeout() time.Duration {
	if a.batchSystemUpdateTimeout > 0 {
		return a.batchSystemUpdateTimeout
	}
	return defaultBatchSystemUpdateTimeout
}

func (a *App) pollIntervalForBatch() time.Duration {
	if a.batchPollInterval > 0 {
		return a.batchPollInterval
	}
	return defaultBatchPollInterval
}

func (a *App) upgradeAllPreview(ctx context.Context) (upgradePreview, error) {
	target := a.serverUpgradeTarget()
	preview := upgradePreview{TargetVersion: target.Version, Items: []upgradePreviewItem{}}
	data, err := a.store.ReadDashboardData(ctx, a.now(), a.offlineTimeout, false)
	if err != nil {
		return preview, err
	}
	local, err := a.store.ServerLocalAgent(ctx)
	if err != nil {
		return preview, err
	}
	upgrading, err := a.store.ActiveUpgradeAgents(ctx)
	if err != nil {
		return preview, err
	}
	for _, row := range data.Records {
		record := row.Snapshot
		item := upgradePreviewItem{AgentID: record.Agent.ID, Name: record.Agent.Name, Action: "upgrade"}
		if record.State != nil {
			item.CurrentVersion = record.State.AgentVersion
		}
		if reason := a.upgradeAllSkipReason(record, target, local, upgrading[record.Agent.ID]); reason != "" {
			item.Action, item.SkipReason = "skip", &reason
		}
		preview.Items = append(preview.Items, item)
	}
	return preview, nil
}

func (a *App) upgradeAllSkipReason(record storage.AgentSnapshot, target upgradeTarget, local string, upgrading bool) string {
	switch {
	case record.Agent.DisabledAt != nil:
		return "paused"
	case !record.Online:
		return "offline"
	case local == record.Agent.ID:
		return "server_local"
	}
	if record.State != nil {
		if cmp, ok := buildinfo.CompareReleaseVersions(record.State.AgentVersion, target.Version); ok && cmp == 0 {
			return "up_to_date"
		}
	}
	if !a.buildInfo.UpgradeEligible() || !releasemetadata.IsCommit(a.buildInfo.Commit) || !a.compatibleAgentTarget(target, record).Supported {
		return "unsupported"
	}
	if upgrading {
		return "upgrading"
	}
	return ""
}

func (a *App) handleUpgradeAllPreview(w http.ResponseWriter, r *http.Request) {
	preview, err := a.upgradeAllPreview(r.Context())
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not preview Agent upgrades")
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (a *App) handleStartUpgradeAll(w http.ResponseWriter, r *http.Request) {
	if !readBatchBody(w, r, 128, &struct{}{}) {
		return
	}
	preview, err := a.upgradeAllPreview(r.Context())
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not preview Agent upgrades")
		return
	}
	items := make([]batchItem, 0, len(preview.Items))
	for _, item := range preview.Items {
		batch := batchItem{AgentID: item.AgentID, Name: item.Name, Status: "queued"}
		if item.Action == "skip" {
			batch.Status, batch.Reason = "skipped", item.SkipReason
		}
		items = append(items, batch)
	}
	a.startWebBatch(w, batchUpgradeAll, preview.TargetVersion, items, a.runBatchUpgrade)
}

func (a *App) handleStartSystemUpdateBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AgentIDs []string `json:"agent_ids"`
	}
	if !readBatchBody(w, r, protocol.MaxUpgradeBodyBytes, &body) {
		return
	}
	if len(body.AgentIDs) == 0 || len(body.AgentIDs) > 64 {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "select between 1 and 64 Agents")
		return
	}
	seen := make(map[string]bool, len(body.AgentIDs))
	for _, id := range body.AgentIDs {
		if !validWebAgentID(id) || seen[id] {
			writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid or duplicate Agent ID")
			return
		}
		seen[id] = true
	}
	ctx := r.Context()
	local, err := a.store.ServerLocalAgent(ctx)
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read Server-local Agent")
		return
	}
	now := a.now()
	items := make([]batchItem, 0, len(body.AgentIDs))
	for _, id := range body.AgentIDs {
		record, err := a.store.GetAgentSnapshot(ctx, id, now, a.offlineTimeout)
		if err != nil && !errors.Is(err, storage.ErrAgentNotFound) {
			writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read Agent")
			return
		}
		item := batchItem{AgentID: id, Name: record.Agent.Name, Status: "queued", serverLocal: id == local}
		if next := storage.NextSystemUpdateAllowedAt(record.LastSystemUpdateRequest, now); next != nil {
			reason := "system_update_cooldown"
			item.Status, item.Reason, item.NextAllowedAt, item.FinishedAt = "skipped", &reason, next, now.UnixMilli()
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return !items[i].serverLocal && items[j].serverLocal })
	a.startWebBatch(w, batchSystemUpdate, "", items, a.runBatchSystemUpdate)
}

func (a *App) startWebBatch(w http.ResponseWriter, kind, target string, items []batchItem, run batchRunner) {
	id, err := auth.NewID()
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not create batch")
		return
	}
	batch, started := a.batches.start(a.shutdown, a.now, batchStatus{BatchID: id, Kind: kind, TargetVersion: target, Items: items}, run)
	status := http.StatusAccepted
	if !started {
		status = http.StatusConflict
	}
	writeBatchStatus(w, status, batch)
}

func writeBatchStatus(w http.ResponseWriter, status int, value batchStatus) {
	if value.State == "idle" {
		writeJSON(w, status, map[string]string{"state": "idle"})
		return
	}
	writeJSON(w, status, value)
}

func (a *App) runBatchUpgrade(ctx context.Context, id string) batchResult {
	operation, failure := a.createWebUpgrade(ctx, id, webUpgradeInput{})
	if failure != nil {
		switch failure.code {
		case "agent_offline":
			reason := "offline"
			return batchResult{status: "skipped", reason: &reason}
		case "agent_paused":
			reason := "paused"
			return batchResult{status: "skipped", reason: &reason}
		case "upgrade_not_available":
			reason := "up_to_date"
			return batchResult{status: "skipped", reason: &reason}
		case "operation_conflict":
			reason := "upgrading"
			return batchResult{status: "skipped", reason: &reason}
		default:
			return batchResult{status: "failed", reason: &failure.code}
		}
	}
	status, reason := pollBatchOperation(ctx, a.now, a.upgradeBatchTimeout(), a.pollIntervalForBatch(), func() (string, *string) {
		updated, err := a.store.GetUpgrade(ctx, operation.OperationID)
		if errors.Is(err, storage.ErrUpgradeNotFound) {
			reason := "agent_not_found"
			return "failed", &reason
		}
		if err != nil {
			return "", nil
		}
		switch updated.Status {
		case storage.UpgradeSucceeded:
			return "succeeded", nil
		case storage.UpgradeFailed, storage.UpgradeRolledBack:
			reason := updated.FailureCode
			if reason == "" {
				reason = string(updated.Status)
			}
			return "failed", &reason
		default:
			return "", nil
		}
	})
	return batchResult{status: status, reason: reason}
}

func (a *App) runBatchSystemUpdate(ctx context.Context, id string) batchResult {
	operation, err := a.requestSystemUpdate(ctx, id)
	if err != nil {
		status, reason := systemUpdateError(err)
		var cooldown storage.SystemUpdateCooldownError
		if errors.As(err, &cooldown) {
			return batchResult{status: "skipped", reason: &reason, nextAllowedAt: &cooldown.NextAllowedAt}
		}
		if status == http.StatusNotFound || status == http.StatusConflict {
			return batchResult{status: "skipped", reason: &reason}
		}
		return batchResult{status: "failed", reason: &reason}
	}
	status, reason := pollBatchOperation(ctx, a.now, a.systemUpdateBatchTimeout(), a.pollIntervalForBatch(), func() (string, *string) {
		updated, err := a.store.SystemUpdate(ctx, operation, a.now())
		if errors.Is(err, sql.ErrNoRows) {
			reason := "agent_not_found"
			return "failed", &reason
		}
		if err != nil || updated.Active() {
			return "", nil
		}
		switch updated.State {
		case "succeeded":
			return "succeeded", nil
		case "skipped":
			return "skipped", updated.ErrorCode
		default:
			return "failed", updated.ErrorCode
		}
	})
	return batchResult{status: status, reason: reason}
}

func pollBatchOperation(ctx context.Context, now func() time.Time, timeout, interval time.Duration, check func() (string, *string)) (string, *string) {
	deadline := now().Add(timeout)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if status, reason := check(); status != "" {
			return status, reason
		}
		if !now().Before(deadline) {
			reason := "timeout"
			return "failed", &reason
		}
		select {
		case <-ctx.Done():
			return "canceled", nil
		case <-timer.C:
			if status, reason := check(); status != "" {
				return status, reason
			}
			reason := "timeout"
			return "failed", &reason
		case <-tick.C:
		}
	}
}

func (a *App) registerBatchRoutes(mux *http.ServeMux) {
	for _, route := range []struct {
		path       string
		get, write http.HandlerFunc
		method     string
	}{
		{"/api/v1/web/agents/{agent_id}/system-update", nil, a.handleRequestSystemUpdate, http.MethodPost},
		{"/api/v1/web/agents/{agent_id}/reboot", nil, a.handleRequestReboot, http.MethodPost},
		{"/api/v1/web/system-updates", a.handleWebSystemUpdates, nil, ""},
		{"/api/v1/web/upgrade-all/preview", a.handleUpgradeAllPreview, nil, ""},
	} {
		a.registerWebBatchRoute(mux, route.path, route.get, route.write, route.method)
	}
	for _, batch := range []struct {
		path, kind string
		start      http.HandlerFunc
	}{
		{"/api/v1/web/upgrade-all", batchUpgradeAll, a.handleStartUpgradeAll},
		{"/api/v1/web/system-updates/batch", batchSystemUpdate, a.handleStartSystemUpdateBatch},
	} {
		status := func(w http.ResponseWriter, r *http.Request) {
			writeBatchStatus(w, http.StatusOK, a.batches.status(batch.kind))
		}
		cancel := func(w http.ResponseWriter, r *http.Request) {
			writeBatchStatus(w, http.StatusOK, a.batches.cancel(batch.kind, a.now))
		}
		a.registerWebBatchRoute(mux, batch.path, status, batch.start, http.MethodPost)
		a.registerWebBatchRoute(mux, batch.path+"/cancel", nil, cancel, http.MethodPost)
	}
}

func (a *App) registerWebBatchRoute(mux *http.ServeMux, path string, get, write http.HandlerFunc, method string) {
	allow := method
	if get != nil {
		mux.Handle("GET "+path, a.requireWebSession(get, true))
		allow = "GET, HEAD"
		if write != nil {
			allow += ", " + method
		}
	}
	if write != nil {
		mux.Handle(method+" "+path, a.requireWebMutation(write))
	}
	mux.Handle(path, a.requireWebSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allow)
		writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}), true))
}
