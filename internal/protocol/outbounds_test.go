package protocol

import (
	"fmt"
	"strings"
	"testing"
)

func TestOutboundGraphValidation(t *testing.T) {
	zero, maxDelay := 0, MaxOutboundDelayMillis
	valid := func() OutboundSnapshot {
		return OutboundSnapshot{Available: true, Graph: &OutboundGraph{Nodes: []OutboundNode{
			{Name: "choose", Type: "selector", Current: "auto", Choices: []string{"auto", "exit"}},
			{Name: "auto", Type: "urltest", Current: "exit", Choices: []string{"exit"}, DelayMS: &zero},
			{Name: "exit", Type: "exit-type2", DelayMS: &maxDelay},
		}}}
	}
	for _, tc := range []struct {
		name string
		edit func(*OutboundSnapshot)
		want string
	}{
		{name: "nested groups and delay endpoints"},
		{name: "empty graph", edit: func(s *OutboundSnapshot) { s.Graph.Nodes = []OutboundNode{} }},
		{name: "maximum type length", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Type = strings.Repeat("a", 32) }},
		{name: "too many omitted", edit: func(s *OutboundSnapshot) { s.Graph, s.GraphOmitted = nil, "too_many" }},
		{name: "legacy available", edit: func(s *OutboundSnapshot) { s.Graph = nil }},
		{name: "unavailable without graph", edit: func(s *OutboundSnapshot) { s.Available, s.Graph = false, nil }},
		{name: "duplicate node", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[1].Name = "choose" }, want: "name is duplicated"},
		{name: "blank name", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Name = "" }, want: "node 2 name"},
		{name: "empty type", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Type = "" }, want: "type is invalid"},
		{name: "invalid type characters", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Type = "Exit_日本" }, want: "type is invalid"},
		{name: "too long type", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Type = strings.Repeat("a", 33) }, want: "type is invalid"},
		{name: "empty group", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[0].Choices = nil }, want: "choices must contain"},
		{name: "duplicate choice", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[0].Choices = []string{"auto", "auto"} }, want: "choice 1 is duplicated"},
		{name: "current outside choices", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[1].Current = "choose" }, want: "current is not present"},
		{name: "exit with current", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Current = "auto" }, want: "exit 2 must not contain"},
		{name: "exit with choices", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[2].Choices = []string{"auto"} }, want: "exit 2 must not contain"},
		{name: "choice points to missing node", edit: func(s *OutboundSnapshot) { s.Graph.Nodes[0].Choices[1] = "missing" }, want: "no corresponding node"},
		{name: "negative delay", edit: func(s *OutboundSnapshot) { delay := -1; s.Graph.Nodes[2].DelayMS = &delay }, want: "delay is out of range"},
		{name: "delay over limit", edit: func(s *OutboundSnapshot) { delay := maxDelay + 1; s.Graph.Nodes[2].DelayMS = &delay }, want: "delay is out of range"},
		{name: "graph and omission", edit: func(s *OutboundSnapshot) { s.GraphOmitted = "too_many" }, want: "mutually exclusive"},
		{name: "unknown omission", edit: func(s *OutboundSnapshot) { s.Graph, s.GraphOmitted = nil, "unknown" }, want: "omission reason is invalid"},
		{name: "unavailable with graph", edit: func(s *OutboundSnapshot) { s.Available = false }, want: "must not contain graph"},
		{name: "unavailable with omission", edit: func(s *OutboundSnapshot) { s.Available, s.Graph, s.GraphOmitted = false, nil, "too_many" }, want: "must not contain graph"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := valid()
			if tc.edit != nil {
				tc.edit(&snapshot)
			}
			err := snapshot.Validate()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("validation error = %v, expected %q", err, tc.want)
			}
		})
	}
}

func TestOutboundGraphValidationCountLimits(t *testing.T) {
	nodes := []OutboundNode{{Name: "group", Type: "selector", Current: "exit-1"}}
	for i := 1; i < 513; i++ {
		name := fmt.Sprintf("exit-%d", i)
		nodes = append(nodes, OutboundNode{Name: name, Type: "direct"})
		if i <= 257 {
			nodes[0].Choices = append(nodes[0].Choices, name)
		}
	}
	graph := &OutboundGraph{Nodes: nodes[:512]}
	snapshot := OutboundSnapshot{Available: true, Graph: graph}
	if err := snapshot.Validate(); err == nil || !strings.Contains(err.Error(), "choices must contain") {
		t.Fatalf("257 choices: %v", err)
	}
	nodes[0].Choices = nodes[0].Choices[:256]
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("512 nodes and 256 choices: %v", err)
	}
	graph.Nodes = nodes
	if err := snapshot.Validate(); err == nil || !strings.Contains(err.Error(), "at most 512 nodes") {
		t.Fatalf("513 nodes: %v", err)
	}
}
