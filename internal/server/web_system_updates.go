package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

type webSystemUpdateSummary struct {
	Capability     string   `json:"capability"`
	Allowed        bool     `json:"allowed"`
	Upgradable     *int     `json:"upgradable"`
	Running        bool     `json:"running"`
	HeldBack       *int     `json:"held_back"`
	HeldBackNames  []string `json:"held_back_names"`
	ListsUpdatedAt *int64   `json:"lists_updated_at"`
	NextAllowedAt  *int64   `json:"next_allowed_at"`
	// RebootRequired is the Agent's current /run/reboot-required report.
	RebootRequired bool `json:"reboot_required"`
	// RebootAvailable shows the "立即重启" button; RebootBlocked names the
	// first unmet condition otherwise.
	RebootAvailable bool                        `json:"reboot_available"`
	RebootBlocked   string                      `json:"reboot_blocked,omitempty"`
	Reboot          *storage.RebootStatus       `json:"reboot"`
	Hypervisor      string                      `json:"hypervisor,omitempty"`
	LastHostUpdate  *protocol.HostPackageUpdate `json:"last_host_update,omitempty"`
}

type webSystemUpdateDetail struct {
	webSystemUpdateSummary
	Security          *int                    `json:"security"`
	Packages          []string                `json:"packages"`
	PackagesTruncated bool                    `json:"packages_truncated"`
	History           []webSystemUpdateResult `json:"history"`
}

type webSystemUpdateResult struct {
	storage.SystemUpdateStatus
	FailureReason *webSystemUpdateFailure `json:"failure_reason,omitempty"`
}

func newWebSystemUpdateResult(status storage.SystemUpdateStatus) webSystemUpdateResult {
	result := webSystemUpdateResult{SystemUpdateStatus: status}
	if status.State == "failed" {
		result.FailureReason = parseSystemUpdateFailure(status.LogTail)
	}
	return result
}

func filterHostUpdate(candidate *protocol.HostPackageUpdate, history []storage.SystemUpdateStatus) *protocol.HostPackageUpdate {
	if candidate == nil {
		return nil
	}
	if candidate.Source != protocol.HostUpdateAuto {
		for _, u := range history {
			if u.StartedAt == nil || u.FinishedAt == nil {
				continue
			}
			// apt history End-Date has 1-second resolution.
			startFloor := (*u.StartedAt / 1000) * 1000
			endCeil := *u.FinishedAt + 999
			if candidate.FinishedAt >= startFloor && candidate.FinishedAt <= endCeil {
				return nil
			}
		}
	}
	copy := *candidate
	return &copy
}

func newWebSystemUpdate(state *storage.State, allowed, running bool, nextAllowedAt *int64, history []storage.SystemUpdateStatus) webSystemUpdateDetail {
	view := webSystemUpdateDetail{
		webSystemUpdateSummary: webSystemUpdateSummary{Capability: protocol.SystemUpdateUnsupported, Allowed: allowed, Running: running,
			HeldBackNames: []string{}, NextAllowedAt: nextAllowedAt},
		Packages: []string{}, History: []webSystemUpdateResult{},
	}
	if state == nil || state.SystemUpdate.Capability == "" {
		return view
	}
	view.Capability = state.SystemUpdate.Capability
	if p := state.SystemUpdate.Packages; p != nil {
		view.LastHostUpdate = filterHostUpdate(p.LastUpdate, history)
		if p.ListsUpdatedAt != 0 {
			view.ListsUpdatedAt = &p.ListsUpdatedAt
		}
		if p.Status == protocol.CheckOK {
			view.Upgradable, view.Security = &p.Upgradable, &p.Security
			view.Packages = append(view.Packages, p.Names...)
			view.PackagesTruncated = len(p.Names) != p.Upgradable
			if p.CheckedAt != 0 {
				view.HeldBack = &p.HeldBack
				view.HeldBackNames = append(view.HeldBackNames, p.HeldBackNames...)
			}
		}
	}
	return view
}

func (a *App) readWebSystemUpdate(ctx context.Context, record storage.AgentSnapshot, serverLocal bool, now time.Time) (webSystemUpdateDetail, error) {
	allowed, history, err := a.store.ReadSystemUpdateHistory(ctx, record.Agent.ID, now)
	if err != nil {
		return webSystemUpdateDetail{}, err
	}
	latestReboot, err := a.store.LatestReboot(ctx, record.Agent.ID, now)
	if err != nil {
		return webSystemUpdateDetail{}, err
	}
	running := len(history) > 0 && history[0].Active()
	var next *int64
	if len(history) > 0 {
		next = storage.NextSystemUpdateAllowedAt(history[0].RequestedAt, now)
	}
	view := newWebSystemUpdate(record.State, allowed, running, next, history)
	for i, status := range history {
		result := webSystemUpdateResult{SystemUpdateStatus: status}
		if i == 0 {
			result = newWebSystemUpdateResult(status)
		}
		view.History = append(view.History, result)
	}
	capabilities, err := a.store.GetAgentManagementCapabilities(ctx, record.Agent.ID)
	if err != nil {
		return webSystemUpdateDetail{}, err
	}
	a.applyRebootView(&view.webSystemUpdateSummary, record, serverLocal, capabilities.Reboot, running, latestReboot, now)
	return view, nil
}

func (a *App) handleSetSystemUpdateAllowed(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if !readWebAgentControl(w, r, id, "/checks/system-update", &request) {
		return
	}
	if request.Enabled == nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "enabled must be a boolean")
		return
	}
	if err := a.store.SetSystemUpdateAllowed(r.Context(), id, *request.Enabled); err != nil {
		a.writeAgentControlError(w, id, err)
		return
	}
	a.publishDashboardChange(id, "system-update-check", false)
	writeJSON(w, http.StatusOK, request)
}

func readBatchBody(w http.ResponseWriter, r *http.Request, limit int64, target any) bool {
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "unexpected query parameters")
		return false
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return false
	}
	body, err := readBoundedBody(w, r, limit)
	if err != nil {
		writeBodyError(w, err)
		return false
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' || protocol.DecodeUpgradeJSON(body, target) != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return false
	}
	return true
}

func (a *App) handleRequestSystemUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if !validWebPublicEgressPath(r, id, "/system-update") {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	if !readBatchBody(w, r, 128, &struct{}{}) {
		return
	}
	operation, err := a.requestSystemUpdate(r.Context(), id)
	if err != nil {
		status, code := systemUpdateError(err)
		body := map[string]any{"error_code": code, "error": map[string]string{"code": code, "message": "could not request system update"}}
		var cooldown storage.SystemUpdateCooldownError
		if errors.As(err, &cooldown) {
			body["next_allowed_at"] = cooldown.NextAllowedAt
		}
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"operation_id": operation})
}

func (a *App) requestSystemUpdate(ctx context.Context, id string) (string, error) {
	operation, err := a.store.RequestSystemUpdate(ctx, id, a.now(), a.offlineTimeout)
	if err == nil {
		a.publishDashboardChange(id, "system-update", false)
	}
	return operation, err
}

func systemUpdateError(err error) (status int, code string) {
	var conflict storage.SystemUpdateConflict
	var cooldown storage.SystemUpdateCooldownError
	switch {
	case errors.Is(err, storage.ErrAgentNotFound):
		return http.StatusNotFound, "agent_not_found"
	case errors.As(err, &cooldown):
		return http.StatusConflict, "system_update_cooldown"
	case errors.As(err, &conflict):
		return http.StatusConflict, string(conflict)
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

type webSystemUpdateListItem struct {
	AgentID     string  `json:"agent_id"`
	Name        string  `json:"name"`
	ServerLocal bool    `json:"server_local"`
	Online      bool    `json:"online"`
	Paused      bool    `json:"paused"`
	Uptime      *uint64 `json:"uptime,omitempty"`
	LastSeen    *int64  `json:"last_seen,omitempty"`
	webSystemUpdateSummary
	Security          *int                   `json:"security"`
	Packages          []string               `json:"packages"`
	PackagesTruncated bool                   `json:"packages_truncated"`
	Last              *webSystemUpdateResult `json:"last"`
}

func (a *App) handleWebSystemUpdates(w http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), a.now()
	data, err := a.store.ReadDashboardData(ctx, now, a.offlineTimeout, false)
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read Agents")
		return
	}
	local, err := a.store.ServerLocalAgent(ctx)
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read Server-local Agent")
		return
	}
	items := []webSystemUpdateListItem{}
	for _, row := range data.Records {
		record := row.Snapshot
		view := newWebSystemUpdate(record.State, row.SystemUpdateAllowed, row.SystemUpdateRunning, storage.NextSystemUpdateAllowedAt(row.LastSystemUpdateRequest, now), row.RecentSystemUpdates)
		if view.Capability == protocol.SystemUpdateUnsupported {
			continue
		}
		id := record.Agent.ID
		a.applyRebootView(&view.webSystemUpdateSummary, record, id == local, row.RebootCapable, row.SystemUpdateRunning, row.LastReboot, now)
		item := webSystemUpdateListItem{AgentID: id, Name: record.Agent.Name, ServerLocal: id == local,
			Online: record.Online, Paused: record.Agent.DisabledAt != nil, webSystemUpdateSummary: view.webSystemUpdateSummary, Security: view.Security,
			Packages: view.Packages, PackagesTruncated: view.PackagesTruncated}
		if row.LastSystemUpdate != nil {
			last := newWebSystemUpdateResult(*row.LastSystemUpdate)
			item.Last = &last
		}
		if record.State != nil {
			uptime, lastSeen := record.State.Uptime, record.State.LastSeen
			item.Uptime, item.LastSeen = &uptime, &lastSeen
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, items)
}
