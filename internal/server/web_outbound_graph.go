package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

type webOutboundGraphView struct {
	Configured   bool                    `json:"configured"`
	Available    bool                    `json:"available"`
	Status       protocol.OutboundStatus `json:"status"`
	Stale        bool                    `json:"stale"`
	OrderSource  string                  `json:"order_source,omitempty"`
	CheckedAt    *int64                  `json:"checked_at"`
	UpdatedAt    *int64                  `json:"updated_at"`
	AgentVersion string                  `json:"agent_version"`
	GraphState   string                  `json:"graph_state"`
	Graph        *protocol.OutboundGraph `json:"graph,omitempty"`
}

func (a *App) handleOutboundGraph(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent_id")
	if !validWebAgentID(agentID) || r.URL.EscapedPath() != webAgentPathPrefix+agentID+"/outbound-graph" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid outbound graph request")
		return
	}
	view, err := a.outboundGraphView(r.Context(), agentID)
	if errors.Is(err, storage.ErrAgentNotFound) {
		writeJobError(w, http.StatusNotFound, "agent_not_found", "agent not found")
		return
	}
	if err != nil {
		a.logger.Error("read outbound graph", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read outbound graph")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) outboundGraphView(ctx context.Context, agentID string) (webOutboundGraphView, error) {
	now := a.now()
	agent, err := a.store.GetAgentSnapshot(ctx, agentID, now, a.offlineTimeout)
	if err != nil {
		return webOutboundGraphView{}, err
	}
	snapshot, configured, err := a.store.GetOutboundGraphSnapshot(ctx, agentID)
	if err != nil {
		return webOutboundGraphView{}, err
	}
	view := webOutboundGraphView{Configured: configured, Status: protocol.OutboundStatusUnavailable, GraphState: "unavailable"}
	if agent.State != nil {
		view.AgentVersion = agent.State.AgentVersion
	}
	if !configured {
		return view, nil
	}
	view.Available, view.Status, view.OrderSource = snapshot.Available, snapshot.Status, snapshot.OrderSource
	view.CheckedAt, view.UpdatedAt = &snapshot.CheckedAt, snapshot.UpdatedAt
	view.Stale = now.Sub(time.UnixMilli(snapshot.CheckedAt)) > outboundSnapshotStaleAfter
	if !snapshot.Available {
		return view, nil
	}
	switch {
	case snapshot.Graph != nil:
		structure, err := a.store.SingboxStructure(ctx, agentID)
		if err != nil {
			return webOutboundGraphView{}, err
		}
		view.GraphState, view.Graph = "ok", snapshot.Graph
		view.OrderSource = orderOutboundGraph(view.Graph, structure.Structure)
	case snapshot.GraphOmitted == protocol.OutboundGraphTooMany:
		view.GraphState = protocol.OutboundGraphTooMany
	default:
		view.GraphState = "agent_outdated"
	}
	return view, nil
}

func orderOutboundGraph(graph *protocol.OutboundGraph, structure *protocol.SingboxStructure) string {
	if graph.Nodes == nil {
		graph.Nodes = []protocol.OutboundNode{}
	}
	rank := make(map[string]int)
	if structure != nil {
		groups := make(map[string]bool)
		referenced := make(map[string]bool)
		for _, node := range graph.Nodes {
			if node.IsGroup() {
				groups[node.Name] = true
				for _, choice := range node.Choices {
					referenced[choice] = true
				}
			}
		}
		for i, outbound := range structure.Outbounds {
			if groups[outbound.Tag] && !referenced[outbound.Tag] {
				rank[outbound.Tag] = i + 1
			}
		}
	}
	sort.Slice(graph.Nodes, func(i, j int) bool {
		a, b := graph.Nodes[i].Name, graph.Nodes[j].Name
		x, y := rank[a], rank[b]
		if x == y {
			return a < b
		}
		return x != 0 && (y == 0 || x < y)
	})
	if len(rank) != 0 {
		return "config"
	}
	return "name"
}
