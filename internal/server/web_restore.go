package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"404-probe/internal/backup"
	"filippo.io/age"
)

func (a *App) handleBackupObjects(w http.ResponseWriter, r *http.Request) {
	if a.offsiteBackup == nil {
		writeRestoreError(w, backup.ErrR2NotConfigured)
		return
	}
	objects, err := a.offsiteBackup.Objects(r.Context())
	if err != nil {
		writeRestoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]backup.Object{"objects": objects})
}

func (a *App) handleRestore(w http.ResponseWriter, r *http.Request) {
	if a.haAuthority != nil {
		writeJobError(w, http.StatusConflict, "ha_restore_disabled", "主备模式下不能在面板恢复备份")
		return
	}
	// Keep even unexpected panics local. net/http's panic logger can print
	// their values. No request-body or decoder diagnostics leave this handler.
	defer func() {
		if recover() != nil {
			writeRestoreError(w, backup.ErrRestoreStaging)
		}
	}()
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	body, err := readBoundedBody(w, r, 8<<10)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	defer clear(body)
	var request *struct {
		Object     string `json:"object"`
		PrivateKey string `json:"private_key"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || request == nil || ensureJSONEOF(decoder) != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid restore request")
		return
	}
	key := strings.TrimSpace(request.PrivateKey)
	identity, err := age.ParseX25519Identity(key)
	if err != nil {
		writeRestoreError(w, backup.ErrInvalidPrivateKey)
		return
	}
	if strings.Contains(request.Object, key) {
		writeRestoreError(w, backup.ErrRestoreObject)
		return
	}
	if a.offsiteBackup == nil {
		writeRestoreError(w, backup.ErrRestoreUnsupported)
		return
	}
	id, err := a.offsiteBackup.Restore(r.Context(), a.shutdown, request.Object, identity)
	if err != nil {
		writeRestoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"restore_id": id})
}

func (a *App) handleRestoreStatus(w http.ResponseWriter, _ *http.Request) {
	if a.offsiteBackup == nil {
		writeJSON(w, http.StatusOK, backup.RestoreStatus{State: "idle"})
		return
	}
	status, restarting := a.offsiteBackup.RestoreStatus(true)
	if restarting {
		writeJobError(w, http.StatusServiceUnavailable, "restore_running", "Server is restarting")
		return
	}
	writeJSON(w, http.StatusOK, status)
}

const restoreOutcomeIPLimit = 4096

type restoreOutcomeLimiter struct {
	mu      sync.Mutex
	recent  map[netip.Addr][2]time.Time
	pruneAt time.Time
}

func (l *restoreOutcomeLimiter) allow(peer string, now time.Time) bool {
	addr, err := netip.ParseAddrPort(peer)
	if err != nil {
		return false
	}
	// Use the transport peer. No trusted forwarding-header policy is configured.
	ip := addr.Addr().Unmap().WithZone("")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recent == nil {
		l.recent = make(map[netip.Addr][2]time.Time)
	}
	cutoff := now.Add(-time.Second)
	if !now.Before(l.pruneAt) {
		for key, times := range l.recent {
			if !times[1].After(cutoff) {
				delete(l.recent, key)
			}
		}
		l.pruneAt = now.Add(time.Second)
	}
	times, known := l.recent[ip]
	if times[0].After(cutoff) || !known && len(l.recent) >= restoreOutcomeIPLimit {
		return false
	}
	l.recent[ip] = [2]time.Time{times[1], now}
	return true
}

func (a *App) handleRestoreOutcome(w http.ResponseWriter, r *http.Request) {
	setWebNoStore(w)
	if !a.restoreOutcomeLimit.allow(r.RemoteAddr, a.now()) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	state := "none"
	if a.offsiteBackup != nil {
		state = a.offsiteBackup.RestoreOutcome()
	}
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{state})
}

func writeRestoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, backup.ErrInvalidPrivateKey):
		writeJobError(w, 400, "invalid_private_key", backup.ErrInvalidPrivateKey.Error())
	case errors.Is(err, backup.ErrRestoreObject):
		writeJobError(w, 404, "object_not_found", backup.ErrRestoreObject.Error())
	case errors.Is(err, backup.ErrRestoreRunning):
		writeJobError(w, 409, "restore_running", backup.ErrRestoreRunning.Error())
	case errors.Is(err, backup.ErrRestoreUnsupported):
		writeJobError(w, 503, "restore_unsupported", backup.ErrRestoreUnsupported.Error())
	case errors.Is(err, backup.ErrUpgradePending):
		writeJobError(w, 409, "upgrade_pending", backup.ErrUpgradePending.Error())
	case errors.Is(err, backup.ErrRestoreLowSpace):
		writeJobError(w, 507, "low_space", backup.ErrRestoreLowSpace.Error())
	case errors.Is(err, backup.ErrR2NotConfigured):
		writeJobError(w, 400, "r2_not_configured", backup.ErrR2NotConfigured.Error())
	case errors.Is(err, backup.ErrRestoreStaging):
		writeJobError(w, 500, "r2_error", backup.ErrRestoreStaging.Error())
	default:
		// The R2 library emits short sanitized errors and never returns a
		// remote response body. The age key is never passed into R2 calls.
		writeJobError(w, 502, "r2_error", err.Error())
	}
}
