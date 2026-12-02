package agent

import (
	"encoding/json"
	"sort"
	"strings"

	"404-probe/internal/protocol"
)

func clashOutboundGraph(proxies map[string]clashProxy, structure *protocol.SingboxStructure) (*protocol.OutboundGraph, string) {
	keepGlobal := false
	if structure != nil {
		for _, outbound := range structure.Outbounds {
			if outbound.Tag == "GLOBAL" {
				keepGlobal = true
				break
			}
		}
	}
	nodes := make(map[string]protocol.OutboundNode, len(proxies))
	for key, proxy := range proxies {
		name := proxy.nameOrKey(key)
		if name == "GLOBAL" && !keepGlobal {
			continue
		}
		if _, exists := nodes[name]; exists {
			return nil, ""
		}
		node := protocol.OutboundNode{Name: name, Type: strings.ToLower(proxy.Type), DelayMS: clashHistoryDelay(proxy.History)}
		if node.IsGroup() {
			node.Current, node.Choices = proxy.Now, proxy.All
		}
		nodes[name] = node
	}

	var removed map[string]bool
	if !keepGlobal {
		removed = excludedClashGraphNodes(nodes)
	}
	graph := &protocol.OutboundGraph{Nodes: []protocol.OutboundNode{}}
	included := make(map[string]bool)
	for name, node := range nodes {
		if !node.IsGroup() || removed[name] {
			continue
		}
		choices := make([]string, 0, len(node.Choices))
		for _, choice := range node.Choices {
			if !removed[choice] {
				choices = append(choices, choice)
				included[choice] = true
			}
		}
		if len(choices) > protocol.MaxOutboundChoices {
			return nil, protocol.OutboundGraphTooMany
		}
		node.Choices = choices
		graph.Nodes = append(graph.Nodes, node)
	}
	for name, node := range nodes {
		if !node.IsGroup() && included[name] {
			graph.Nodes = append(graph.Nodes, node)
		}
	}
	if len(graph.Nodes) > protocol.MaxOutboundNodes {
		return nil, protocol.OutboundGraphTooMany
	}
	if err := graph.Validate(); err != nil {
		// Keep the selector snapshot usable if Clash supplies incomplete graph data.
		return nil, ""
	}
	sort.Slice(graph.Nodes, func(i, j int) bool { return graph.Nodes[i].Name < graph.Nodes[j].Name })
	return graph, ""
}

func clashHistoryDelay(raw json.RawMessage) *int {
	if len(raw) == 0 {
		return nil
	}
	var history []struct {
		Delay *int `json:"delay"`
	}
	if err := json.Unmarshal(raw, &history); err != nil || len(history) == 0 {
		return nil
	}
	for _, record := range history {
		if record.Delay == nil || *record.Delay < 0 || *record.Delay > protocol.MaxOutboundDelayMillis {
			return nil
		}
	}
	return history[len(history)-1].Delay
}

func excludedClashGraphNodes(nodes map[string]protocol.OutboundNode) map[string]bool {
	groupsByChoice := make(map[string][]string)
	remainingChoices := make(map[string]int)
	for name, node := range nodes {
		if node.IsGroup() {
			remainingChoices[name] = len(node.Choices)
			for _, choice := range node.Choices {
				groupsByChoice[choice] = append(groupsByChoice[choice], name)
			}
		}
	}
	removed := map[string]bool{"GLOBAL": true}
	pending := []string{"GLOBAL"}
	for len(pending) > 0 {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, group := range groupsByChoice[name] {
			remainingChoices[group]--
			// A group needs at least one choice and its reported current member.
			if !removed[group] && (remainingChoices[group] == 0 || nodes[group].Current == name) {
				removed[group] = true
				pending = append(pending, group)
			}
		}
	}
	return removed
}
