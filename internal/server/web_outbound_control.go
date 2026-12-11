package server

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

type outboundTrafficView struct {
	State      string                  `json:"state"`
	UpdatedAt  *int64                  `json:"updated_at"`
	IntervalMS int                     `json:"interval_ms"`
	Edges      []protocol.OutboundEdge `json:"edges"`
}

func (a *App) handleOutboundTraffic(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent_id")
	now := a.now()
	record, snapshot, ok := a.readCanvasAgent(w, r, id, now)
	if !ok {
		return
	}
	view := outboundTrafficView{IntervalMS: protocol.OutboundIntervalMS, Edges: []protocol.OutboundEdge{}}
	wake := false
	a.canvas.mu.Lock()
	agent := a.canvas.agents[id]
	switch {
	case !record.Online:
		view.State = "offline"
	case !agent.matches(record.State) || !agent.traffic:
		view.State = "unsupported"
	default:
		watch := &agent.watch
		if snapshot.Available {
			wake = watch.follow(now)
		}
		switch {
		case !snapshot.Available:
			view.State = "clash_unavailable"
		case watch.updated.IsZero():
			view.State = "starting"
		default:
			updated := watch.updated.UnixMilli()
			view.UpdatedAt, view.Edges = &updated, watch.edges
			if view.Edges == nil {
				view.Edges = []protocol.OutboundEdge{}
			}
			switch {
			case now.Sub(watch.updated) > outboundStaleAfter:
				view.State = "stale"
			case watch.unavailable:
				view.State = "clash_unavailable"
			default:
				view.State = "ok"
			}
		}
	}
	a.canvas.mu.Unlock()
	if wake {
		a.notifyControl(id)
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) handleStartOutboundDelay(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Names []string `json:"names"`
	}
	body, err := readBoundedBody(w, r, protocol.MaxOutboundSnapshotBytes)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || ensureJSONEOF(decoder) != nil || !protocol.ValidOutboundDelayNames(request.Names) {
		writeJobError(w, http.StatusBadRequest, "invalid_names", "provide 1 to 64 outbound names")
		return
	}
	id := r.PathValue("agent_id")
	now := a.now()
	record, snapshot, ok := a.readCanvasAgent(w, r, id, now)
	if !ok {
		return
	}

	a.canvas.mu.Lock()
	requestID, code := a.enqueueCanvasDelay(id, record, snapshot, request.Names, now)
	a.canvas.mu.Unlock()
	switch code {
	case "":
		a.notifyControl(id)
		writeJSON(w, http.StatusAccepted, map[string]string{"request_id": requestID})
	case "invalid_names":
		writeJobError(w, http.StatusBadRequest, code, "names must be present in the current outbound graph")
	default:
		writeJobError(w, http.StatusConflict, code, outboundDelayMessages[code])
	}
}

var outboundDelayMessages = map[string]string{
	"unsupported":       "Agent does not support outbound delay tests",
	"offline":           "Agent is offline",
	"clash_unavailable": "local Clash API is unavailable",
	"delay_running":     "an outbound delay test is already running",
}

func (a *App) enqueueCanvasDelay(id string, record storage.AgentSnapshot, snapshot storage.OutboundSnapshot, names []string, now time.Time) (string, string) {
	agent := a.canvas.agents[id]
	switch {
	case !record.Online:
		return "", "offline"
	case !agent.matches(record.State) || !agent.delay:
		return "", "unsupported"
	case !snapshot.Available:
		return "", "clash_unavailable"
	}
	if snapshot.Graph == nil {
		return "", "invalid_names"
	}
	known := make(map[string]bool, len(snapshot.Graph.Nodes))
	for _, node := range snapshot.Graph.Nodes {
		known[node.Name] = true
	}
	for _, name := range names {
		if !known[name] {
			return "", "invalid_names"
		}
	}
	if previous := agent.delays[agent.activeDelay]; previous != nil && previous.view.State == "pending" {
		if now.UnixMilli() < previous.task.Deadline {
			return "", "delay_running"
		}
		previous.fail("timeout")
	}
	task := protocol.OutboundDelayTask{ID: rand.Text(), Deadline: now.Add(outboundDelayTTL).UnixMilli(), Names: names}
	agent.activeDelay = task.ID
	agent.delays[task.ID] = &delayBatch{task: task, view: delayView{State: "pending"}}
	return task.ID, ""
}

func (a *App) handleGetOutboundDelay(w http.ResponseWriter, r *http.Request) {
	id, requestID := r.PathValue("agent_id"), r.PathValue("request_id")
	now := a.now()
	record, ok := a.readCanvasRecord(w, r, id, now)
	if !ok {
		return
	}
	var view delayView
	a.canvas.mu.Lock()
	if agent := a.canvas.agents[id]; agent != nil {
		if batch := agent.delays[requestID]; batch != nil && now.UnixMilli() < batch.task.Deadline+outboundDelayRetention.Milliseconds() {
			switch {
			case now.UnixMilli() >= batch.task.Deadline:
				batch.fail("timeout")
			case !record.Online || !agent.matches(record.State):
				batch.fail("offline")
			}
			view = batch.view
		}
	}
	a.canvas.mu.Unlock()
	if view.State == "" {
		writeJobError(w, http.StatusNotFound, "request_not_found", "outbound delay request was not found")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) readCanvasRecord(w http.ResponseWriter, r *http.Request, id string, now time.Time) (storage.AgentSnapshot, bool) {
	record, err := a.store.GetAgentSnapshot(r.Context(), id, now, a.offlineTimeout)
	if err == nil {
		return record, true
	}
	if errors.Is(err, storage.ErrAgentNotFound) {
		writeJobError(w, http.StatusNotFound, "agent_not_found", "agent was not found")
	} else {
		a.logger.Error("read outbound control Agent", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read Agent state")
	}
	return storage.AgentSnapshot{}, false
}

func (a *App) readCanvasAgent(w http.ResponseWriter, r *http.Request, id string, now time.Time) (storage.AgentSnapshot, storage.OutboundSnapshot, bool) {
	record, ok := a.readCanvasRecord(w, r, id, now)
	if !ok {
		return record, storage.OutboundSnapshot{}, false
	}
	snapshot, _, err := a.store.GetOutboundGraphSnapshot(r.Context(), id)
	if err != nil {
		a.logger.Error("read outbound control snapshot", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read outbound state")
	}
	return record, snapshot, err == nil
}
