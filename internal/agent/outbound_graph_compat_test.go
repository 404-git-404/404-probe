package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestOutboundGraphNegotiationAppliesToNextUpload(t *testing.T) {
	steps := []struct {
		name, report string
		status       int
		wantGraph    bool
	}{
		{name: "before first report"},
		{name: "advertised", status: 200, report: `{"accepted":true,"capabilities":{"outbound_graph":true}}`, wantGraph: true},
		{name: "withdrawn", status: 200, report: `{"accepted":true,"capabilities":{"interactive_control":true}}`},
		{name: "advertised again", status: 200, report: `{"accepted":true,"capabilities":{"outbound_graph":true}}`, wantGraph: true},
		{name: "failed HTTP response", status: 503, report: `{"accepted":true,"capabilities":{"outbound_graph":true}}`},
		{name: "restored after failure", status: 200, report: `{"accepted":true,"capabilities":{"outbound_graph":true}}`, wantGraph: true},
		{name: "malformed response", status: 200, report: `{"capabilities":{"outbound_graph":true}}`},
		{name: "restored after malformed response", status: 200, report: `{"accepted":true,"capabilities":{"outbound_graph":true}}`, wantGraph: true},
		{name: "rejected record", status: 200, report: `{"accepted":false,"capabilities":{"outbound_graph":true}}`},
	}
	var step atomic.Int32
	uploads := make(chan map[string]json.RawMessage, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/report":
			tc := steps[step.Load()]
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.report)
		case "/api/v1/agent/outbounds":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			uploads <- body
			_, _ = io.WriteString(w, `{"accepted":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	runner := newJobTestRunner(t, server.URL, time.Second, time.Hour, UnsupportedExecutor{})

	for i, tc := range steps {
		t.Run(tc.name, func(t *testing.T) {
			step.Store(int32(i))
			if tc.status != 0 {
				_, _ = runner.post(t.Context(), protocol.Report{}, false)
			}
			for _, snapshot := range []protocol.OutboundSnapshot{
				{Available: true, Graph: &protocol.OutboundGraph{Nodes: []protocol.OutboundNode{}}},
				{Available: true, GraphOmitted: protocol.OutboundGraphTooMany},
			} {
				if err := runner.postOutboundSnapshot(t.Context(), snapshot); err != nil {
					t.Fatal(err)
				}
				wire := <-uploads
				_, graph := wire["graph"]
				_, omitted := wire["graph_omitted"]
				if graph != (tc.wantGraph && snapshot.Graph != nil) || omitted != (tc.wantGraph && snapshot.GraphOmitted != "") {
					t.Fatalf("wire fields = %v", wire)
				}
			}
		})
	}
}

func TestLegacyOutboundSnapshot64KiBLimit(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || len(raw) != 64<<10 {
			t.Errorf("received %d bytes, error=%v", len(raw), err)
		}
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	defer server.Close()
	runner := newJobTestRunner(t, server.URL, time.Second, time.Hour, UnsupportedExecutor{})
	selector := protocol.OutboundSelector{Name: "group", Current: "001", Choices: []string{"001"}}
	snapshot := protocol.OutboundSnapshot{Available: true, Selectors: []protocol.OutboundSelector{selector}}
	for i := 1; i <= 253; i++ {
		selector.Choices = append(selector.Choices, fmt.Sprintf("%03d%s", i, strings.Repeat("a", 253)))
	}
	snapshot.Selectors[0] = selector
	// Calibrate from the JSON envelope, then add one byte above the legacy limit.
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	last := len(selector.Choices) - 1
	keep := len(selector.Choices[last]) - (len(raw) - (64 << 10))
	if keep <= 3 || keep >= len(selector.Choices[last]) {
		t.Fatalf("fixture body size %d cannot be adjusted to exactly 64 KiB", len(raw))
	}
	selector.Choices[last] = selector.Choices[last][:keep]
	if err := runner.postOutboundSnapshot(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	selector.Choices[last] += "z"
	if err := runner.postOutboundSnapshot(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "65536 bytes") {
		t.Fatalf("oversized legacy snapshot error=%v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("sent %d requests", requests.Load())
	}
}

func TestOutboundGraphBadHistoryAndReferencesPreserveDiscoveryAndSwitch(t *testing.T) {
	for _, tc := range []struct {
		name, destination string
		wantGraph, delay  bool
	}{
		{name: "string delay", destination: `,"d":{"type":"Direct","history":[{"delay":"bad"}]}`, wantGraph: true},
		{name: "history object", destination: `,"d":{"type":"Direct","history":{"delay":5}}`, wantGraph: true},
		{name: "null history", destination: `,"d":{"type":"Direct","history":null}`, wantGraph: true},
		{name: "missing exit"},
		{name: "latest measurement is zero", destination: `,"d":{"type":"Direct","history":[{"delay":22},{"delay":0}]}`, wantGraph: true, delay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var switched atomic.Bool
			uploads := make(chan protocol.OutboundSnapshot, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/proxies":
					current := "a"
					if switched.Load() {
						current = "d"
					}
					_, _ = io.WriteString(w, `{"proxies":{"s":{"type":"Selector","now":"`+current+`","all":["a","d"]},"a":{"type":"Direct","history":[{"delay":9}]}`+tc.destination+`}}`)
				case r.Method == http.MethodPut && r.URL.Path == "/proxies/s":
					switched.Store(true)
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/outbounds":
					var body protocol.OutboundSnapshot
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					uploads <- body
					_, _ = io.WriteString(w, `{"accepted":true}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			runner := newJobTestRunner(t, server.URL, time.Second, time.Hour, UnsupportedExecutor{})
			runner.config.ClashAPIURL, runner.config.OutboundInterval = server.URL, time.Hour
			runner.outboundGraphSupported.Store(true)
			checkUpload := func(ctx context.Context, wantCurrent string) {
				t.Helper()
				select {
				case got := <-uploads:
					if !got.Available || len(got.Selectors) != 1 || got.Selectors[0].Current != wantCurrent || (got.Graph != nil) != tc.wantGraph || got.GraphOmitted != "" {
						t.Fatalf("want current %q, got snapshot %+v", wantCurrent, got)
					}
					if got.Graph != nil {
						nodes := got.Graph.Nodes
						if len(nodes) != 3 || nodes[0].Name != "a" || nodes[0].DelayMS == nil || *nodes[0].DelayMS != 9 || nodes[1].Name != "d" || (nodes[1].DelayMS != nil) != tc.delay || (tc.delay && *nodes[1].DelayMS != 0) {
							t.Fatalf("unexpected node delays: %+v", nodes)
						}
					}
				case <-ctx.Done():
					t.Fatal("outbound upload did not arrive")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			done := make(chan struct{})
			go func() { defer close(done); runner.runOutboundDiscovery(ctx) }()
			defer func() { cancel(); <-done }()
			checkUpload(ctx, "a")
			result, err := runner.executeSelectorSwitch(ctx, protocol.Job{Config: protocol.ProbeConfig{
				SelectorSwitch: &protocol.SelectorSwitchConfig{Selector: "s", Choice: "d"},
			}})
			if err != nil || !result.Success || result.Result.SelectorSwitch == nil || result.Result.SelectorSwitch.Current != "d" {
				t.Fatalf("switch=%+v err=%v", result, err)
			}
			checkUpload(ctx, "d")
		})
	}
}
