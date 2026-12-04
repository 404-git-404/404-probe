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
	Capability string `json:"capability"`
	Allowed    bool   `json:"allowed"`
	Upgradable *int   `json:"upgradable"`
	Running    bool   `json:"running"`
}

type webSystemUpdateDetail struct {
	webSystemUpdateSummary
	Security          *int                         `json:"security"`
	Packages          []string                     `json:"packages"`
	PackagesTruncated bool                         `json:"packages_truncated"`
	History           []storage.SystemUpdateStatus `json:"history"`
}

func newWebSystemUpdate(state *storage.State, allowed, running bool) webSystemUpdateDetail {
	view := webSystemUpdateDetail{
		webSystemUpdateSummary: webSystemUpdateSummary{Capability: protocol.SystemUpdateUnsupported, Allowed: allowed, Running: running},
		Packages:               []string{}, History: []storage.SystemUpdateStatus{},
	}
	if state == nil || state.SystemUpdate.Capability == "" {
		return view
	}
	view.Capability = state.SystemUpdate.Capability
	if p := state.SystemUpdate.Packages; p != nil && p.Status == protocol.CheckOK {
		view.Upgradable, view.Security = &p.Upgradable, &p.Security
		view.Packages = append(view.Packages, p.Names...)
		view.PackagesTruncated = len(p.Names) != p.Upgradable
	}
	return view
}

func (a *App) readWebSystemUpdate(ctx context.Context, record storage.AgentSnapshot, now time.Time) (webSystemUpdateDetail, error) {
	allowed, history, err := a.store.ReadSystemUpdateHistory(ctx, record.Agent.ID, now)
	running := len(history) > 0 && history[0].Active()
	view := newWebSystemUpdate(record.State, allowed, running)
	view.History = history
	return view, err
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
		writeJSON(w, status, map[string]any{"error_code": code, "error": map[string]string{"code": code, "message": "could not request system update"}})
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
	switch {
	case errors.Is(err, storage.ErrAgentNotFound):
		return http.StatusNotFound, "agent_not_found"
	case errors.As(err, &conflict):
		return http.StatusConflict, string(conflict)
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

type webSystemUpdateListItem struct {
	AgentID           string                      `json:"agent_id"`
	Name              string                      `json:"name"`
	ServerLocal       bool                        `json:"server_local"`
	Online            bool                        `json:"online"`
	Paused            bool                        `json:"paused"`
	Capability        string                      `json:"capability"`
	Allowed           bool                        `json:"allowed"`
	Upgradable        *int                        `json:"upgradable"`
	Security          *int                        `json:"security"`
	Packages          []string                    `json:"packages"`
	PackagesTruncated bool                        `json:"packages_truncated"`
	Last              *storage.SystemUpdateStatus `json:"last"`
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
	last, err := a.store.LatestSystemUpdates(ctx, now)
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read system update history")
		return
	}
	items := []webSystemUpdateListItem{}
	for _, row := range data.Records {
		record := row.Snapshot
		view := newWebSystemUpdate(record.State, row.SystemUpdateAllowed, row.SystemUpdateRunning)
		if view.Capability == protocol.SystemUpdateUnsupported {
			continue
		}
		id := record.Agent.ID
		items = append(items, webSystemUpdateListItem{AgentID: id, Name: record.Agent.Name, ServerLocal: id == local,
			Online: record.Online, Paused: record.Agent.DisabledAt != nil, Capability: view.Capability,
			Allowed: view.Allowed, Upgradable: view.Upgradable, Security: view.Security,
			Packages: view.Packages, PackagesTruncated: view.PackagesTruncated, Last: last[id]})
	}
	writeJSON(w, http.StatusOK, items)
}
