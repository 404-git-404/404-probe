package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const agentRebootPathPrefix = "/api/v1/agent/reboots/"

// rebootRequiredNow reads the Agent's current /run/reboot-required report
// from the fresh in-memory system checks.
func (a *App) rebootRequiredNow(record storage.AgentSnapshot, now time.Time) bool {
	checks := a.currentSystemChecks(record, now)
	return checks != nil && checks.RebootStatus == protocol.CheckOK && checks.RebootRequired
}

// isPVEHost identifies a Proxmox VE host from the v1.9.0 hypervisor field, or
// from reboot-required kernel package names for v1.8.5 Agents that lack it.
func isPVEHost(checks *protocol.SystemChecks) bool {
	if checks == nil {
		return false
	}
	if checks.Hypervisor == "pve" {
		return true
	}
	for _, pkg := range checks.RebootPackages {
		if strings.HasPrefix(pkg, "proxmox-kernel") || strings.HasPrefix(pkg, "pve-kernel") {
			return true
		}
	}
	return false
}

// applyRebootView fills the reboot part of a system update summary from the
// Agent's current system checks and latest agent_reboots row. The button is
// shown whenever every reboot condition holds; reboot_blocked names the first
// unmet condition.
func (a *App) applyRebootView(view *webSystemUpdateSummary, record storage.AgentSnapshot, serverLocal, capable, updateRunning bool, latestReboot *storage.RebootStatus, now time.Time) {
	checks := a.currentSystemChecks(record, now)
	required := checks != nil && checks.RebootStatus == protocol.CheckOK && checks.RebootRequired
	view.RebootRequired = required
	if isPVEHost(checks) {
		view.Hypervisor = "pve"
	}
	if latestReboot != nil {
		copy := *latestReboot
		view.Reboot = &copy
	}
	blocked := storage.RebootBlocker(record.Online, record.Agent.DisabledAt != nil, serverLocal, view.Allowed,
		view.Capability, capable, updateRunning, latestReboot, required)
	view.RebootAvailable = blocked == ""
	view.RebootBlocked = string(blocked)
}

func (a *App) handleRequestReboot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	if !validWebPublicEgressPath(r, id, "/reboot") {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	if !readBatchBody(w, r, 128, &struct{}{}) {
		return
	}
	operation, err := a.requestReboot(r.Context(), id)
	if err != nil {
		status, code := rebootError(err)
		writeJSON(w, status, map[string]any{"error_code": code, "error": map[string]string{"code": code, "message": "could not request reboot"}})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"operation_id": operation})
}

func (a *App) requestReboot(ctx context.Context, id string) (string, error) {
	now := a.now()
	record, err := a.store.GetAgentSnapshot(ctx, id, now, a.offlineTimeout)
	if err != nil {
		return "", err
	}
	if record.Agent.Revoked {
		return "", storage.ErrAgentNotFound
	}
	local, err := a.store.ServerLocalAgent(ctx)
	if err != nil {
		return "", err
	}
	operation, err := a.store.RequestReboot(ctx, id, now, a.offlineTimeout, storage.RebootEligibility{
		ServerLocal: local == id, RebootRequired: a.rebootRequiredNow(record, now),
	})
	if err == nil {
		a.publishDashboardChange(id, "system-update", false)
	}
	return operation, err
}

func rebootError(err error) (status int, code string) {
	var conflict storage.RebootConflict
	switch {
	case errors.Is(err, storage.ErrAgentNotFound):
		return http.StatusNotFound, "agent_not_found"
	case errors.As(err, &conflict):
		return http.StatusConflict, "reboot_" + string(conflict)
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

// handleAgentRebootStatus records the Agent's answer to a reboot request.
func (a *App) handleAgentRebootStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	operationID := r.PathValue("operation_id")
	if !validLowerHexID(operationID, 32) || r.URL.EscapedPath() != agentRebootPathPrefix+operationID+"/status" {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid reboot operation ID")
		return
	}
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "invalid reboot status query")
		return
	}
	agentID, ok := a.authenticateJobRequest(w, r, "authenticate reboot status")
	if !ok {
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	body, err := readBoundedBody(w, r, 1024)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	var request protocol.RebootStatusRequest
	if err := decodeAgentRemovalJSON(body, &request); err != nil || request.Validate() != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid reboot status request")
		return
	}
	switch err := a.store.MarkRebootStatus(r.Context(), agentID, operationID, request, a.now()); {
	case err == nil:
		a.publishDashboardChange(agentID, "system-update", false)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, storage.ErrRebootNotFound):
		writeJobError(w, http.StatusNotFound, "reboot_not_found", "reboot operation not found")
	case errors.Is(err, storage.ErrRebootTransition):
		writeJobError(w, http.StatusConflict, "invalid_transition", "reboot state transition is not allowed")
	case errors.Is(err, storage.ErrUnauthorized):
		writeJobError(w, http.StatusConflict, "stale_session", "reboot status belongs to a different session")
	default:
		a.logger.Error("update reboot status", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not update reboot status")
	}
}

func (a *App) expireReboots() {
	changed, err := a.store.ExpireReboots(a.shutdown, a.now())
	if err != nil {
		if a.shutdown.Err() == nil {
			a.logger.Warn("expire reboots", "error", err)
		}
		return
	}
	for _, id := range changed {
		a.publishDashboardChange(id, "system-update", false)
	}
}
