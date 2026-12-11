package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/agent"
	"404-probe/internal/protocol"
)

type canvasReportCollector struct{}

func (canvasReportCollector) Collect(context.Context) (protocol.Report, error) {
	return reportFor("", 1), nil
}

func TestCanvasAgentEndToEnd(t *testing.T) {
	app, store, id, token := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	serverHTTP := httptest.NewServer(app.Handler())
	defer serverHTTP.Close()

	var count, lastRead atomic.Int64
	var selected atomic.Value
	selected.Store("Node")
	blocked, release, switched := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	clash := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			fmt.Fprintf(w, `{"proxies":{"Proxy":{"type":"Selector","name":"Proxy","now":%q,"all":["Node","Other"]},"Node":{"type":"Direct","name":"Node"},"Other":{"type":"Direct","name":"Other"}}}`, selected.Load())
		case r.Method == http.MethodPut && r.URL.Path == "/proxies/Proxy":
			selected.Store("Other")
			w.WriteHeader(http.StatusNoContent)
			switched <- struct{}{}
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			lastRead.Store(time.Now().UnixNano())
			n := count.Add(1)
			if n == 1 {
				close(blocked)
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
			}
			fmt.Fprintf(w, `{"connections":[{"id":"fixture","upload":%d,"download":%d,"chains":["Node","Proxy"]}]}`, n*24000, n*28000)
		case r.Method == http.MethodGet && r.URL.Path == "/proxies/Node/delay":
			fmt.Fprint(w, `{"delay":37}`)
		case r.Method == http.MethodGet && r.URL.Path == "/proxies/Other/delay":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected Clash API request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer clash.Close()

	cfg := agent.Config{
		ServerURL: serverHTTP.URL, AgentID: id, Token: token, Interval: time.Second,
		JobInterval: time.Hour, Timeout: 5 * time.Second, AllowInsecureHTTP: true,
		StatePath: filepath.Join(t.TempDir(), "agent-state"), CountryCode: "US",
		ClashAPIURL: clash.URL, OutboundInterval: time.Second,
	}
	runner, err := agent.NewWithReportCollector(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), canvasReportCollector{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Agent shutdown: %v", err)
		}
	}()
	base := webAgentPathPrefix + id
	httpGet := func(path string) *httptest.ResponseRecorder {
		return organizationHTTP(t, app, http.MethodGet, base+path, "", true, false)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if graph := decodeCanvasResponse[webOutboundGraphView](t, httpGet("/outbound-graph"), 200); graph.GraphState == "ok" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Agent did not publish the Clash graph")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if count.Load() != 0 {
		t.Fatal("Agent read /connections before a canvas browser opened")
	}
	first := decodeCanvasResponse[outboundTrafficView](t, httpGet("/outbound-traffic"), 200)
	if first.State != "starting" {
		t.Fatalf("expected starting observation, got %+v", first)
	}
	select {
	case <-blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("Agent did not start /connections")
	}
	w := organizationHTTP(t, app, http.MethodPost, base+"/outbounds/switch", `{"request_id":"`+strings.Repeat("b", 32)+`","selector":"Proxy","choice":"Other"}`, true, true)
	if w.Code != 201 {
		t.Fatalf("selector switch HTTP %d: %s", w.Code, w.Body.String())
	}
	select {
	case <-switched:
	case <-time.After(1400 * time.Millisecond):
		t.Fatal("selector switch waited on a blocked traffic read")
	}
	close(release)
	t.Log("selector switched while the first Clash connections request was blocked")
	deadline = time.Now().Add(9 * time.Second)
	var lastPoll time.Time
	for {
		lastPoll = time.Now()
		view := decodeCanvasResponse[outboundTrafficView](t, httpGet("/outbound-traffic"), 200)
		if view.State == "ok" && len(view.Edges) == 1 && view.Edges[0].From == "Proxy" && view.Edges[0].To == "Node" && view.Edges[0].UpBPS > 0 && view.Edges[0].DownBPS > 0 {
			t.Logf("canvas received %+v", view.Edges[0])
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no traffic rate reached the canvas, last result %+v", view)
		}
		time.Sleep(250 * time.Millisecond)
	}
	w = organizationHTTP(t, app, http.MethodPost, base+"/outbound-delay", `{"names":["Node","Other"]}`, true, true)
	id = decodeCanvasResponse[map[string]string](t, w, 202)["request_id"]
	deadline = time.Now().Add(9 * time.Second)
	for {
		view := decodeCanvasResponse[delayView](t, httpGet("/outbound-delay/"+id), 200)
		if view.State == "done" {
			results := *view.Results
			if len(results) != 2 || results[0].DelayMS == nil || *results[0].DelayMS != 37 || results[1].Error == nil || *results[1].Error != "failed" {
				t.Fatalf("unexpected delay batch: %+v", results)
			}
			t.Log("latency returned 37 ms for Node and failed for Other")
			break
		}
		if view.State == "failed" || time.Now().After(deadline) {
			t.Fatalf("delay did not complete: %+v", view)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if os.Getenv("CX3_CANVAS_REAL_TIME") == "1" {
		time.Sleep(time.Until(lastPoll.Add(61 * time.Second)))
		calls := count.Load()
		time.Sleep(3 * time.Second)
		last := time.Unix(0, lastRead.Load()).Sub(lastPoll)
		if count.Load() != calls || last < 45*time.Second || last > 60*time.Second {
			t.Fatalf("connections reads continued after shutdown or ended prematurely: calls %d→%d, last read %s after the last GET", calls, count.Load(), last)
		}
		t.Logf("last connections read was %s after the last browser GET, and reads stayed at %d", last.Round(time.Millisecond), calls)
	}
}
