package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const controlLongPollDuration = 27 * time.Second

func (a *App) handleClaimControl(w http.ResponseWriter, r *http.Request) {
	received := a.now()
	agentID, ok := a.authenticateJobRequest(w, r, "claim interactive control")
	if !ok {
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	limit := int64(maxClaimBodyBytes)
	canvas := r.Header.Get(protocol.CanvasControlHeader) == "1"
	if canvas {
		limit = protocol.MaxCanvasClaimBytes
	}
	body, err := readBoundedBody(w, r, limit)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var request protocol.ControlClaimRequest
	if err := decoder.Decode(&request); err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid control claim request")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) || request.Validate() != nil || (request.Canvas != nil && !canvas) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid control claim request")
		return
	}
	token, _ := bearerToken(r.Header.Get("Authorization"))
	claim := func() (*protocol.ControlClaimResponse, bool, error) {
		a.reportLifecycleMu.RLock()
		defer a.reportLifecycleMu.RUnlock()
		current, err := a.store.Authenticate(r.Context(), token)
		if err != nil {
			return nil, false, err
		}
		if current != agentID {
			return nil, false, storage.ErrUnauthorized
		}
		now := a.now()
		if request.Canvas != nil {
			a.canvas.accept(agentID, request, now)
		}
		job, err := a.store.ClaimJob(r.Context(), agentID, protocol.ClaimRequest{
			ProtocolVersion: protocol.JobProtocolVersion, AgentEpoch: request.AgentEpoch,
			SessionID: request.SessionID, SupportedProbeTypes: []protocol.ProbeType{protocol.ProbeTypeSelectorSwitch},
		}, now, jobLeaseDuration)
		if job != nil || err != nil {
			return &protocol.ControlClaimResponse{Job: job}, false, err
		}
		if request.Canvas != nil {
			if command, short := a.canvas.claim(agentID, request, now, a.offlineTimeout); command != nil {
				command.ReceivedAt = received.UnixMilli()
				return &protocol.ControlClaimResponse{Canvas: command}, short, nil
			} else {
				return nil, short, nil
			}
		}
		return nil, false, nil
	}
	if job, _, err := claim(); err != nil {
		a.writeControlClaimError(w, r, agentID, err)
		return
	} else if job != nil {
		writeJSON(w, http.StatusOK, job)
		return
	}
	wake := a.registerControlWaiter(agentID)
	defer a.unregisterControlWaiter(agentID, wake)
	// Recheck after registration so creation between the first claim and waiter
	// registration cannot be missed.
	job, short, err := claim()
	if err != nil {
		a.writeControlClaimError(w, r, agentID, err)
		return
	} else if job != nil {
		writeJSON(w, http.StatusOK, job)
		return
	}
	wait := a.controlPollDuration
	if short {
		wait = min(wait, canvasProgressPoll)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		return
	case <-a.shutdown.Done():
		return
	case <-timer.C:
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusNoContent)
		return
	case <-wake:
	}
	job, _, err = claim()
	if err != nil {
		a.writeControlClaimError(w, r, agentID, err)
		return
	}
	if job == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (a *App) writeControlClaimError(w http.ResponseWriter, r *http.Request, id string, err error) {
	if writeAgentCredentialError(w, r, err) {
		return
	}
	if errors.Is(err, storage.ErrAgentDeletionWaiting) {
		writeJobError(w, http.StatusConflict, "agent_removing", "Agent is waiting for remote uninstall")
		return
	}
	a.writeClaimError(w, id, err)
}

func (a *App) registerControlWaiter(agentID string) chan struct{} {
	ch := make(chan struct{}, 1)
	a.controlMu.Lock()
	if a.controlWaiters[agentID] == nil {
		a.controlWaiters[agentID] = make(map[chan struct{}]struct{})
	}
	a.controlWaiters[agentID][ch] = struct{}{}
	a.controlMu.Unlock()
	return ch
}

func (a *App) unregisterControlWaiter(agentID string, ch chan struct{}) {
	a.controlMu.Lock()
	delete(a.controlWaiters[agentID], ch)
	if len(a.controlWaiters[agentID]) == 0 {
		delete(a.controlWaiters, agentID)
	}
	a.controlMu.Unlock()
}

func (a *App) notifyControl(agentID string) {
	a.controlMu.Lock()
	for ch := range a.controlWaiters[agentID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	a.controlMu.Unlock()
}
