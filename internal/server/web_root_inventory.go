package server

import (
	"errors"
	"net/http"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const securityBaselineFreshness = 15 * time.Minute

type securityBaselineView struct {
	Status           string                   `json:"status"`
	Reason           string                   `json:"reason,omitempty"`
	BaselineAt       *int64                   `json:"baseline_at"`
	SnapshotAt       *int64                   `json:"snapshot_at"`
	SnapshotDigest   string                   `json:"snapshot_digest"`
	ChangeCount      int                      `json:"change_count"`
	Changes          []storage.SecurityChange `json:"changes"`
	CollectionStatus string                   `json:"collection_status,omitempty"`
	SkippedCount     int                      `json:"skipped_count,omitempty"`
	Truncated        bool                     `json:"truncated,omitempty"`
	TruncatedCount   *int                     `json:"truncated_count,omitempty"`
}

func summarizeSecurityBaseline(b storage.SecurityBaselineSummary, now time.Time) securityBaselineView {
	out := securityBaselineView{Status: b.Status, Reason: b.Reason, SnapshotDigest: b.SnapshotDigest, Changes: []storage.SecurityChange{}}
	if b.BaselineAt != 0 {
		out.BaselineAt = &b.BaselineAt
	}
	if b.SnapshotAt != 0 {
		out.SnapshotAt = &b.SnapshotAt
	}
	if b.Status == protocol.CheckError {
		out.CollectionStatus = protocol.CheckError
		switch {
		case b.ChangeCount > 0:
			out.Status = "changed"
		case out.SnapshotAt != nil:
			out.Status = protocol.CheckOK
		default:
			out.Status = protocol.InventoryUnavailable
		}
	}
	switch {
	case out.Status == "":
		out.Status, out.Reason = protocol.InventoryUnavailable, "not_collected"
	case out.Status == protocol.InventoryUnavailable || out.Status == "pending":
	default:
		if b.Changes != nil {
			out.Changes = b.Changes
		}
		out.ChangeCount = b.ChangeCount
		out.SkippedCount, out.Truncated = b.SkippedCount, b.Truncated
		if b.Truncated {
			out.TruncatedCount = &b.TruncatedCount
		}
		if (out.CollectionStatus != protocol.CheckError || out.Status != "changed") && now.Sub(time.UnixMilli(b.SnapshotReceivedAt)) > securityBaselineFreshness {
			out.Status = "stale"
		}
	}
	return out
}

func rootInventoryAgentID(w http.ResponseWriter, r *http.Request, route string) (string, bool) {
	id := r.PathValue("agent_id")
	if !validWebAgentID(id) || r.URL.EscapedPath() != webAgentPathPrefix+id+"/"+route || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeJobError(w, 400, "invalid_request", "invalid root inventory request")
		return "", false
	}
	return id, true
}

func (a *App) handleSecurityBaseline(w http.ResponseWriter, r *http.Request) {
	id, ok := rootInventoryAgentID(w, r, "security-baseline")
	if !ok {
		return
	}
	b, err := a.store.SecurityBaseline(r.Context(), id)
	if err != nil {
		a.rootInventoryHTTPError(w, id, err)
		return
	}
	view := summarizeSecurityBaseline(b.SecurityBaselineSummary, a.now())
	if view.ChangeCount > 0 && b.Baseline != nil && b.Current != nil {
		view.Changes = storage.SecurityChanges(b.Baseline, b.Current)
	}
	writeJSON(w, 200, struct {
		securityBaselineView
		Baseline *protocol.SecuritySnapshot `json:"baseline"`
		Current  *protocol.SecuritySnapshot `json:"current"`
	}{view, b.Baseline, b.Current})
}

func (a *App) handleSecurityBaselineAcknowledgement(w http.ResponseWriter, r *http.Request) {
	id, ok := rootInventoryAgentID(w, r, "security-baseline-acknowledgement")
	if !ok {
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, 415, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	raw, err := readBoundedBody(w, r, 4<<10)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	var input struct {
		SnapshotDigest string `json:"snapshot_digest"`
	}
	if err := decodeStrictJSON(raw, &input); err != nil || !protocol.ValidInventoryDigest(input.SnapshotDigest) {
		writeJobError(w, 400, "invalid_request", "invalid snapshot digest")
		return
	}
	if err := a.store.AcknowledgeSecurityBaseline(r.Context(), id, input.SnapshotDigest, a.now()); err != nil {
		a.rootInventoryHTTPError(w, id, err)
		return
	}
	a.publishDashboardChange(id, "security-baseline", false)
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleSingboxStructure(w http.ResponseWriter, r *http.Request) {
	id, ok := rootInventoryAgentID(w, r, "singbox-structure")
	if !ok {
		return
	}
	view, err := a.store.SingboxStructure(r.Context(), id)
	if err != nil {
		a.rootInventoryHTTPError(w, id, err)
		return
	}
	writeJSON(w, 200, struct {
		protocol.SingboxStructureReport
		Structure *protocol.SingboxStructure `json:"structure"`
	}{view, view.Structure})
}

func (a *App) rootInventoryHTTPError(w http.ResponseWriter, id string, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentNotFound):
		writeJobError(w, 404, "agent_not_found", "agent not found")
	case errors.Is(err, storage.ErrSecuritySnapshotChanged):
		writeJobError(w, 409, "snapshot_changed", "security baseline snapshot changed")
	default:
		a.logger.Error("read or update root inventory", "agent_id", id, "error", err)
		writeJobError(w, 500, "internal_error", "could not read or update root inventory")
	}
}
