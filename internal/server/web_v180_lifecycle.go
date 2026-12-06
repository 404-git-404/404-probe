package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const manualAgentUninstall = "sudo 404-probe-install uninstall agent --confirm-delete-data"

func (a *App) registerV180WebRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/web/deletions", a.requireWebSession(http.HandlerFunc(a.handlePanelDeletions), true))
	mux.Handle("POST /api/v1/web/deletions/{operation_id}/skip-wait", a.requireWebMutation(http.HandlerFunc(a.handleSkipAgentUninstall)))
	mux.Handle("POST /api/v1/web/deletions/{operation_id}/acknowledgement", a.requireWebMutation(http.HandlerFunc(a.handleAcknowledgeUninstallNotice)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/reattach", a.requireWebSession(http.HandlerFunc(a.handleWebAgentReattachCommand), true))
	mux.Handle("POST /api/v1/web/agents/{agent_id}/reattach", a.requireWebMutation(http.HandlerFunc(a.handleWebAgentReattachCommand)))
	mux.Handle("DELETE /api/v1/web/agents/{agent_id}/reattach", a.requireWebMutation(http.HandlerFunc(a.handleWebAgentReattachCommand)))
	mux.Handle("GET /api/v1/web/agents/{agent_id}/disk-events", a.requireWebSession(http.HandlerFunc(a.handleWebDiskEvents), true))
}

func (a *App) wakeDeletionWorker() {
	select {
	case a.deletionWake <- struct{}{}:
	default:
	}
}

func (a *App) runPanelDeletions() {
	delay := time.NewTimer(0)
	defer delay.Stop()
	for {
		select {
		case <-a.shutdown.Done():
			return
		case <-a.deletionWake:
		case <-delay.C:
		}
		began := time.Now()
		more, err := a.store.AdvancePanelDeletion(a.shutdown, a.now())
		if a.shutdown.Err() != nil {
			return
		}
		switch {
		case err != nil:
			a.logger.Error("advance panel Agent deletion", "error", err)
			delay.Reset(time.Second)
		case more:
			delay.Reset(min(time.Second, max(50*time.Millisecond, 16*time.Since(began))))
		default:
			delay.Reset(time.Second)
		}
	}
}

func (a *App) handlePanelDeletions(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "unexpected deletion progress query")
		return
	}
	deletions, notices, err := a.store.PanelAgentDeletions(r.Context(), a.now())
	if err != nil {
		a.logger.Error("read deletion progress", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read deletion progress")
		return
	}
	type notice struct {
		storage.UninstallNotice
		Command string `json:"command"`
	}
	manual := make([]notice, 0, len(notices))
	for _, n := range notices {
		manual = append(manual, notice{n, manualAgentUninstall})
	}
	setAgentRemovalNoStore(w)
	writeJSON(w, http.StatusOK, map[string]any{"deletions": deletions, "manual_uninstall": manual})
}

func validPanelDeletionAction(w http.ResponseWriter, r *http.Request, suffix string) (string, bool) {
	id := r.PathValue("operation_id")
	if !validLowerHexID(id, 32) || r.URL.EscapedPath() != "/api/v1/web/deletions/"+id+suffix || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid deletion operation")
		return "", false
	}
	return id, true
}

func (a *App) handleSkipAgentUninstall(w http.ResponseWriter, r *http.Request) {
	id, ok := validPanelDeletionAction(w, r, "/skip-wait")
	if !ok {
		return
	}
	a.reportLifecycleMu.Lock()
	err := a.store.SkipAgentUninstall(r.Context(), id, a.now())
	a.reportLifecycleMu.Unlock()
	switch {
	case errors.Is(err, storage.ErrDeletionNotWaiting):
		writeJobError(w, http.StatusConflict, "deletion_not_waiting", "the operation is no longer waiting for the Agent")
	case err != nil:
		a.logger.Error("skip Agent uninstall wait", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not skip the wait")
	default:
		a.wakeDeletionWorker()
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *App) handleAcknowledgeUninstallNotice(w http.ResponseWriter, r *http.Request) {
	id, ok := validPanelDeletionAction(w, r, "/acknowledgement")
	if !ok {
		return
	}
	if err := a.store.AcknowledgeUninstallNotice(r.Context(), id); err != nil {
		a.logger.Error("acknowledge uninstall notice", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not acknowledge uninstall notice")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleWebAgentReattachCommand(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if !validWebAgentID(id) || r.URL.EscapedPath() != webAgentPathPrefix+id+"/reattach" || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid reattach command request")
		return
	}
	setAgentRemovalNoStore(w)
	now := a.now()
	expires, err := a.store.AgentReattachExpiry(r.Context(), id, now)
	if err != nil {
		a.writeAgentControlError(w, id, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"active": expires != nil, "expires_at": expires})
	case http.MethodDelete:
		if err := a.store.RevokeAgentReattachToken(r.Context(), id, now); err != nil {
			a.writeAgentControlError(w, id, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		var req struct {
			RootCollector bool `json:"root_collector"`
		}
		if !readWebAgentControl(w, r, id, "/reattach", &req) {
			return
		}
		target := webTargetFromContext(r)
		if target == nil {
			writeJobError(w, http.StatusForbidden, "forbidden", "Web request host is not allowed")
			return
		}
		// The installer version has to include --reattach.
		version := a.buildInfo.Version
		if !webOneClickAvailable(a.buildInfo) || !storage.IsAgentV180(version) {
			writeJobError(w, http.StatusConflict, "install_unavailable", oneClickUnavailableMessage)
			return
		}
		token, expiry, err := a.store.CreateAgentReattachToken(r.Context(), id, now)
		if err != nil {
			a.writeAgentControlError(w, id, err)
			return
		}
		root := ""
		if req.RootCollector {
			root = " PROBE_404_SETUP_ROOT_COLLECTOR=1"
		}
		command := fmt.Sprintf("curl -fsSL %s/%s/install.sh | PROBE_404_ROLE=agent PROBE_404_SERVER=%s%s bash -s -- --reattach %s",
			webOneClickReleaseBaseURL, version, shellWord(target.origin.String()), root, shellWord(token))
		writeJSON(w, http.StatusCreated, map[string]any{"active": true, "expires_at": expiry, "command": command})
	}
}

func (a *App) handleAgentReattach(w http.ResponseWriter, r *http.Request) {
	setAgentRemovalNoStore(w)
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "invalid reattach query")
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	body, err := readBoundedBody(w, r, maxAgentEnrollRequestBytes)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if decodeStrictJSON(body, &req) != nil || !enrollmentTokenPattern.MatchString(req.Token) {
		writeJobError(w, http.StatusUnauthorized, "reattach_invalid", "invalid reattach token")
		return
	}
	a.reportLifecycleMu.Lock()
	defer a.reportLifecycleMu.Unlock()
	now := a.now()
	id, credential, err := a.store.RedeemAgentReattachToken(r.Context(), req.Token, now)
	switch {
	case errors.Is(err, storage.ErrReattachInvalid):
		writeJobError(w, http.StatusUnauthorized, "reattach_invalid", "invalid reattach token")
	case errors.Is(err, storage.ErrReattachUsed):
		writeJobError(w, http.StatusConflict, "reattach_used", "reattach token was already used")
	case errors.Is(err, storage.ErrReattachExpired):
		writeJobError(w, http.StatusGone, "reattach_expired", "reattach token expired")
	case errors.Is(err, storage.ErrReattachRevoked):
		writeJobError(w, http.StatusGone, "reattach_revoked", "reattach token was revoked")
	case err != nil:
		a.logger.Error("redeem reattach token", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not reattach Agent")
	default:
		a.mu.Lock()
		delete(a.states, id)
		a.mu.Unlock()
		a.traffic.retire(id, now, false)
		a.removeDeviceScore(id)
		a.notifyControl(id)
		a.publishDashboardChange(id, "reattach", false)
		a.updateServerLocalMatch(r.Context())
		writeJSON(w, http.StatusOK, map[string]string{"agent_id": id, "agent_token": credential})
	}
}

func (a *App) handleWebDiskEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if !validWebAgentID(id) || r.URL.EscapedPath() != webAgentPathPrefix+id+"/disk-events" || r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid disk event request")
		return
	}
	now := a.now()
	if _, err := a.store.GetAgentSnapshot(r.Context(), id, now, a.offlineTimeout); err != nil {
		a.writeAgentControlError(w, id, err)
		return
	}
	events, err := a.store.ReadDiskEvents(r.Context(), id, now)
	if err != nil {
		a.writeAgentControlError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

func writeAgentCredentialError(w http.ResponseWriter, r *http.Request, err error) bool {
	var retired *storage.RetiredAgentCredential
	if errors.As(err, &retired) {
		version := r.Header.Get(protocol.AgentVersionHeader)
		if !buildinfo.IsReleaseVersion(version) {
			version = retired.Version
		}
		if !storage.IsAgentV180(version) {
			writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
			return true
		}
		code := protocol.AgentDeletedCode
		if errors.Is(err, storage.ErrAgentReattached) {
			code = protocol.AgentReattachedCode
		}
		writeJobError(w, http.StatusUnauthorized, code, "agent credential has been retired")
		return true
	}
	if errors.Is(err, storage.ErrAgentRevoked) {
		writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
		return true
	}
	return false
}
