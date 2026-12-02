package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"404-probe/internal/protocol"
)

func discoverTestGraph(t *testing.T, raw []byte, structure *protocol.SingboxStructure) protocol.OutboundSnapshot {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/proxies" {
			t.Errorf("unexpected Clash request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write(raw)
	}))
	defer server.Close()
	client := clashClient{endpoint: server.URL, client: server.Client(), structure: func() *protocol.SingboxStructure { return structure }}
	snapshot, err := client.discoverOrdered(t.Context(), true)
	if err != nil || calls.Load() != 1 {
		t.Fatalf("Clash requests=%d, discovery error=%v", calls.Load(), err)
	}
	return snapshot
}

func TestClashOutboundGraphNestedGroupsAndHistory(t *testing.T) {
	snapshot := discoverTestGraph(t, []byte(`{"proxies":{
		"test-select":{"type":"Selector","now":"test-auto","all":["test-auto","test-direct","test-exit"]},
		"test-auto":{"type":"URLTest","now":"test-exit","all":["test-exit"],"history":[{"delay":0},{"delay":38}]},
		"test-direct":{"type":"Direct"},
		"test-exit":{"type":"VLESS","history":[{"delay":100},{"delay":0}]},
		"unused":{"type":"Block"}
	}}`), &protocol.SingboxStructure{Outbounds: []protocol.SingboxOutbound{
		{Tag: "test-select", Type: "selector", Outbounds: []string{"test-direct", "test-exit", "test-auto"}},
	}})
	delay, timeout := 38, 0
	want := &protocol.OutboundGraph{Nodes: []protocol.OutboundNode{
		{Name: "test-auto", Type: "urltest", Current: "test-exit", Choices: []string{"test-exit"}, DelayMS: &delay},
		{Name: "test-direct", Type: "direct"},
		{Name: "test-exit", Type: "vless", DelayMS: &timeout},
		{Name: "test-select", Type: "selector", Current: "test-auto", Choices: []string{"test-auto", "test-direct", "test-exit"}},
	}}
	if !reflect.DeepEqual(snapshot.Graph, want) || snapshot.GraphOmitted != "" {
		t.Fatalf("graph=%+v omission=%q", snapshot.Graph, snapshot.GraphOmitted)
	}
	if snapshot.OrderSource != "config" || len(snapshot.Selectors) != 1 || !reflect.DeepEqual(snapshot.Selectors[0].Choices, []string{"test-direct", "test-exit", "test-auto"}) {
		t.Fatalf("selector order changed: %+v", snapshot.Selectors)
	}
}

func TestClashOutboundGraphFiltersSyntheticGlobal(t *testing.T) {
	raw := []byte(`{"proxies":{
		"GLOBAL":{"type":"Selector","now":"test-direct","all":["test-direct"]},
		"test-only-global":{"type":"URLTest","now":"GLOBAL","all":["GLOBAL"]},
		"test-select":{"type":"Selector","now":"test-direct","all":["GLOBAL","test-direct","test-only-global"]},
		"test-current-global":{"type":"Selector","now":"GLOBAL","all":["GLOBAL","test-direct"]},
		"test-direct":{"type":"Direct"}
	}}`)
	for _, tc := range []struct {
		name        string
		structure   *protocol.SingboxStructure
		wantNodes   int
		wantChoices []string
	}{
		{name: "no structure", wantNodes: 2, wantChoices: []string{"test-direct"}},
		{name: "structure without global", structure: &protocol.SingboxStructure{}, wantNodes: 2, wantChoices: []string{"test-direct"}},
		{name: "configured global", structure: &protocol.SingboxStructure{Outbounds: []protocol.SingboxOutbound{{Tag: "GLOBAL", Type: "selector"}}},
			wantNodes: 5, wantChoices: []string{"GLOBAL", "test-direct", "test-only-global"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := discoverTestGraph(t, raw, tc.structure)
			if snapshot.Graph == nil || len(snapshot.Graph.Nodes) != tc.wantNodes {
				t.Fatalf("graph = %+v", snapshot.Graph)
			}
			for _, node := range snapshot.Graph.Nodes {
				if node.Name == "test-select" && !reflect.DeepEqual(node.Choices, tc.wantChoices) {
					t.Fatalf("test-select choices = %v, want %v", node.Choices, tc.wantChoices)
				}
			}
			if len(snapshot.Selectors) != 3 || snapshot.Selectors[0].Name != "GLOBAL" {
				t.Fatalf("legacy selectors = %+v", snapshot.Selectors)
			}
		})
	}
}

func TestClashOutboundGraphOmissionPreservesSelectors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exits   int
		groups  int
		choices int
		prefix  string
	}{
		{name: "513 nodes", exits: 510, groups: 2, choices: 255},
		{name: "257 choices", exits: 257, groups: 1, choices: 257},
		{name: "wire body over 256 KiB", exits: 100, groups: 2, choices: 100, prefix: strings.Repeat("&", 250)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxies := make(map[string]clashProxy)
			choices := make([]string, tc.exits)
			for i := range choices {
				choices[i] = fmt.Sprintf("%s%03d", tc.prefix, i)
				proxies[choices[i]] = clashProxy{Type: "Direct"}
			}
			for i := 0; i < tc.groups; i++ {
				start := i * tc.choices
				if start == tc.exits {
					start = 0
				}
				proxies[fmt.Sprintf("test-auto-%d", i)] = clashProxy{Type: "URLTest", Now: choices[start], All: choices[start : start+tc.choices]}
			}
			proxies["test-select"] = clashProxy{Type: "Selector", Now: "test-auto-0", All: []string{"test-auto-0"}}
			raw, err := json.Marshal(map[string]any{"proxies": proxies})
			if err != nil {
				t.Fatal(err)
			}
			snapshot := discoverTestGraph(t, raw, nil)
			if snapshot.Graph != nil || snapshot.GraphOmitted != protocol.OutboundGraphTooMany || len(snapshot.Selectors) != 1 || snapshot.Selectors[0].Name != "test-select" {
				t.Fatalf("snapshot=%+v", snapshot)
			}
		})
	}
}
