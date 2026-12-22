package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func requireGet(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodGet)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
}

func (a *App) handleAgentMetricsBackfillCursor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	agentID, ok := a.authenticateJobRequest(w, r, "metrics backfill cursor")
	if !ok {
		return
	}
	if r.URL.EscapedPath() != protocol.MetricsBackfillCursorPath || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid metrics backfill cursor path")
		return
	}
	cursor, err := a.store.MetricsBackfillCursor(r.Context(), agentID)
	if err != nil {
		a.writeMetricsBackfillError(w, agentID, "metrics backfill cursor", err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.MetricsBackfillCursorResponse{
		HasData:         cursor.HasData,
		LatestBucket:    cursor.LatestBucket,
		LastCollectedAt: cursor.LastCollectedAt,
		ServerNow:       a.now().UnixMilli(),
	})
}

func (a *App) handleAgentMetricsBackfill(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	agentID, ok := a.authenticateJobRequest(w, r, "metrics backfill")
	if !ok {
		return
	}
	if r.URL.EscapedPath() != protocol.MetricsBackfillPath || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid metrics backfill path")
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	if status, _ := decodeAgentBody(w, r, protocol.MaxMetricsBackfillBytes); status != 0 {
		writeError(w, status, http.StatusText(status))
		return
	}
	body, err := readBoundedBody(w, r, protocol.MaxMetricsBackfillBytes)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var req protocol.MetricsBackfillRequest
	if err := decoder.Decode(&req); err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid metrics backfill request")
		return
	}
	if err := ensureJSONEOF(decoder); err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid metrics backfill request")
		return
	}
	if err := req.Validate(); err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := a.store.BackfillMinuteMetrics(r.Context(), agentID, req, a.now())
	if err != nil {
		a.writeMetricsBackfillError(w, agentID, "metrics backfill", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) writeMetricsBackfillError(w http.ResponseWriter, agentID, operation string, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentRevoked):
		writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
	case errors.Is(err, storage.ErrAgentDisabled):
		writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
	case errors.Is(err, storage.ErrUnauthorized):
		writeJobError(w, http.StatusUnauthorized, "unauthorized", "invalid agent token")
	case errors.Is(err, storage.ErrAgentRemovalPending):
		writeJobError(w, http.StatusConflict, "agent_removing", "agent is being removed")
	case errors.Is(err, storage.ErrMetricsBackfillStaleSession):
		writeJobError(w, http.StatusConflict, "stale_session", "metrics backfill session is stale")
	default:
		a.logger.Error(operation, "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not process metrics backfill")
	}
}
