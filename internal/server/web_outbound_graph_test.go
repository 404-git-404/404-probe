package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestReportAdvertisesOutboundGraph(t *testing.T) {
	app, store, id, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	w := postReport(t, app, token, reportFor(id, 1))
	if w.Code != http.StatusOK {
		t.Fatalf("report HTTP %d: %s", w.Code, w.Body.String())
	}
	response := decodeReportResponse(t, w)
	if !response.Accepted || !response.Capabilities.OutboundGraph || !strings.Contains(w.Body.String(), `"outbound_graph":true`) {
		t.Fatalf("report response does not advertise outbound graph: %s", w.Body.String())
	}
}

func TestWebOutboundGraphStates(t *testing.T) {
	app, store, id, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	var millis atomic.Int64
	millis.Store(1764633600000)
	app.now = func() time.Time { return time.UnixMilli(millis.Load()) }
	app.debianStable.next = app.now().Add(time.Hour)
	base := webAgentPathPrefix + id
	path := base + "/outbound-graph"
	if w := organizationHTTP(t, app, http.MethodGet, path, "", false, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated graph status=%d body=%s", w.Code, w.Body.String())
	}
	if w := organizationHTTP(t, app, http.MethodGet, webAgentPathPrefix+strings.Repeat("0", 32)+"/outbound-graph", "", true, false); w.Code != http.StatusNotFound {
		t.Fatalf("missing agent status=%d body=%s", w.Code, w.Body.String())
	}
	get := func(state string) (*httptest.ResponseRecorder, webOutboundGraphView) {
		t.Helper()
		w := organizationHTTP(t, app, http.MethodGet, path, "", true, false)
		var view webOutboundGraphView
		if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != http.StatusOK || err != nil || view.GraphState != state {
			t.Fatalf("expected %s, HTTP %d: %s (decode error: %v)", state, w.Code, w.Body.String(), err)
		}
		return w, view
	}
	post := func(raw []byte) {
		t.Helper()
		if w := postOutbounds(t, app, token, raw); w.Code != http.StatusOK {
			t.Fatalf("Agent snapshot HTTP %d: %s", w.Code, w.Body.String())
		}
	}
	if _, view := get("unavailable"); view.Configured || view.Available || view.Graph != nil || view.CheckedAt != nil || view.UpdatedAt != nil {
		t.Fatalf("unconfigured view = %+v", view)
	}
	post([]byte(`{"available":true,"status":"connected","order_source":"name","selectors":[{"name":"test-select","current":"test-direct","choices":["test-direct"]}]}`))
	if _, view := get("agent_outdated"); !view.Configured || !view.Available || view.Graph != nil || view.Status != protocol.OutboundStatusConnected {
		t.Fatalf("legacy view = %+v", view)
	}
	post([]byte(`{"available":true,"selectors":[],"graph_omitted":"too_many"}`))
	if _, view := get("too_many"); !view.Configured || !view.Available || view.Graph != nil {
		t.Fatalf("omitted graph view = %+v", view)
	}
	const graphPayload = `{"available":true,"status":"connected","order_source":"name","selectors":[{"name":"test-select","current":"test-auto","choices":["test-direct","test-auto"]}],"graph":{"nodes":[{"name":"test-auto","type":"urltest","current":"test-exit","choices":["test-exit","test-direct"]},{"name":"test-direct","type":"direct"},{"name":"test-exit","type":"vless","delay_ms":38},{"name":"test-select","type":"selector","current":"test-auto","choices":["test-direct","test-auto"]},{"name":"test-z-backup","type":"urltest","current":"test-direct","choices":["test-direct"],"delay_ms":0}]}}`
	post([]byte(graphPayload))
	if _, view := get("ok"); view.OrderSource != "name" || view.Graph == nil || view.Graph.Nodes[0].Name != "test-auto" {
		t.Fatalf("graph without root inventory = %+v", view)
	}
	structure := &protocol.SingboxStructure{Outbounds: []protocol.SingboxOutbound{
		{Tag: "test-auto", Type: "urltest"}, {Tag: "test-z-backup", Type: "urltest"}, {Tag: "test-select", Type: "selector"},
	}}
	digest, _, err := protocol.InventoryDigest(structure)
	if err != nil {
		t.Fatal(err)
	}
	report := reportFor(id, 1)
	report.AgentVersion, report.CollectedAt = "v1.6.0", millis.Load()
	report.SystemChecks = &protocol.SystemChecks{Supported: true, RootStatus: protocol.CheckOK, SingboxStructure: &protocol.SingboxStructureReport{
		Status: protocol.CheckOK, CollectedAt: millis.Load(), Digest: digest, Structure: structure,
	}}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(protocol.SystemCheckHeader, "1")
	req.Header.Set(protocol.RootInventoryHeader, "1")
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
		t.Fatalf("root inventory HTTP %d: %s", w.Code, w.Body.String())
	}
	w, view := get("ok")
	if !view.Configured || !view.Available || view.Status != protocol.OutboundStatusConnected || view.Stale || view.OrderSource != "config" || view.AgentVersion != "v1.6.0" || view.Graph == nil || view.CheckedAt == nil || *view.CheckedAt != millis.Load() || view.UpdatedAt == nil || *view.UpdatedAt != millis.Load() {
		t.Fatalf("graph HTTP %d: %s", w.Code, w.Body.String())
	}
	var names []string
	for _, node := range view.Graph.Nodes {
		names = append(names, node.Name)
	}
	if want := []string{"test-z-backup", "test-select", "test-auto", "test-direct", "test-exit"}; !reflect.DeepEqual(names, want) || !reflect.DeepEqual(view.Graph.Nodes[1].Choices, []string{"test-direct", "test-auto"}) {
		t.Fatalf("graph order HTTP %d: %s", w.Code, w.Body.String())
	}
	t.Logf("outbound graph response: %s", strings.TrimSpace(w.Body.String()))
	for _, path := range []string{"/api/v1/web/dashboard", base} {
		w := organizationHTTP(t, app, http.MethodGet, path, "", true, false)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"test-select"`) || strings.Contains(w.Body.String(), `"graph"`) || strings.Contains(w.Body.String(), `"graph_omitted"`) {
			t.Fatalf("legacy view %s HTTP %d: %s", path, w.Code, w.Body.String())
		}
	}
	millis.Add(outboundSnapshotStaleAfter.Milliseconds())
	if _, view := get("ok"); view.Stale || view.Graph == nil {
		t.Fatalf("graph at freshness deadline = %+v", view)
	}
	millis.Add(1)
	if _, view := get("ok"); !view.Stale || view.Graph == nil {
		t.Fatalf("stale graph = %+v", view)
	}
	post([]byte(`{"available":false,"status":"auth_required","selectors":[]}`))
	if _, view := get("unavailable"); !view.Configured || view.Available || view.Graph != nil || view.Status != protocol.OutboundStatusAuthRequired || view.UpdatedAt == nil || *view.UpdatedAt != 1764633600000 {
		t.Fatalf("unavailable graph view = %+v", view)
	}
}

func TestAgentOutboundSnapshot256KiBLimit(t *testing.T) {
	app, store, _, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	const limit = 256 << 10
	raw := []byte(`{"available":true,"selectors":[],"graph":{"nodes":[]}}`)
	raw = append(raw, bytes.Repeat([]byte(" "), limit-len(raw))...)
	if w := postOutbounds(t, app, token, raw); w.Code != http.StatusOK {
		t.Fatalf("256 KiB body HTTP %d: %s", w.Code, w.Body.String())
	}
	if w := postOutbounds(t, app, token, append(raw, ' ')); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body over 256 KiB HTTP %d: %s", w.Code, w.Body.String())
	}
}
