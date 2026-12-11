package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

const canvasGraphFixture = `{"available":true,"selectors":[{"name":"Proxy","current":"Node","choices":["Node","Other"]}],"graph":{"nodes":[{"name":"Proxy","type":"selector","current":"Node","choices":["Node","Other"]},{"name":"Node","type":"direct"},{"name":"Other","type":"direct"}]}}`

func canvasAgentRequest(t *testing.T, app *App, token, path string, body any, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	for _, header := range headers {
		request.Header.Set(header, "1")
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, request)
	return w
}

func decodeCanvasResponse[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(w.Body.Bytes(), &value); w.Code != status || err != nil {
		t.Fatalf("HTTP %d, want %d: %s, decode: %v", w.Code, status, w.Body.String(), err)
	}
	return value
}

func checkCanvasError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	got := decodeCanvasResponse[struct{ Error struct{ Code string } }](t, w, status)
	if got.Error.Code != code {
		t.Fatalf("expected %s: %s", code, w.Body.String())
	}
}

func TestCanvasControlRoutesAndPriority(t *testing.T) {
	app, store, id, token := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	app.controlPollDuration = time.Millisecond
	start := time.Now()
	now := start
	app.now = func() time.Time { return now }
	app.debianStable.next = now.Add(time.Hour)
	base := webAgentPathPrefix + id
	traffic := func() outboundTrafficView {
		return decodeCanvasResponse[outboundTrafficView](t, organizationHTTP(t, app, http.MethodGet, base+"/outbound-traffic", "", true, false), http.StatusOK)
	}
	delay := func(raw string) *httptest.ResponseRecorder {
		return organizationHTTP(t, app, http.MethodPost, base+"/outbound-delay", raw, true, true)
	}
	report := func(seq uint64, headers ...string) {
		request := reportFor(id, seq)
		request.CollectedAt = now.UnixMilli()
		w := canvasAgentRequest(t, app, token, "/api/v1/report", request, headers...)
		response := decodeCanvasResponse[protocol.ReportResponse](t, w, http.StatusOK)
		if !response.Accepted || !response.Capabilities.CanvasControl {
			t.Fatalf("report rejected: %s", w.Body.String())
		}
	}
	claim := protocol.ControlClaimRequest{ProtocolVersion: protocol.ControlProtocolVersion, AgentEpoch: 1, SessionID: "session", Canvas: &protocol.ControlCanvasProgress{}}
	claimHTTP := func() *httptest.ResponseRecorder {
		return canvasAgentRequest(t, app, token, "/api/v1/agent/control/claim", claim, protocol.CanvasControlHeader)
	}
	claimJob := func() protocol.ControlClaimResponse {
		return decodeCanvasResponse[protocol.ControlClaimResponse](t, claimHTTP(), http.StatusOK)
	}

	if w := organizationHTTP(t, app, http.MethodGet, base+"/outbound-traffic", "", false, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("traffic auth returned %d", w.Code)
	}
	if w := organizationHTTP(t, app, http.MethodPost, base+"/outbound-delay", `{"names":["Node"]}`, true, false); w.Code != http.StatusForbidden {
		t.Fatalf("delay CSRF returned %d", w.Code)
	}
	if state := traffic().State; state != "offline" {
		t.Fatalf("unreported Agent returned %q", state)
	}
	report(1)
	if w := postOutbounds(t, app, token, []byte(canvasGraphFixture)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if state := traffic().State; state != "unsupported" {
		t.Fatalf("old Agent traffic returned %q", state)
	}
	checkCanvasError(t, delay(`{"names":["Node"]}`), 409, "unsupported")
	if w := claimHTTP(); w.Code != http.StatusNoContent {
		t.Fatalf("non-capable Agent received a control command: %s", w.Body.String())
	}
	report(2, protocol.OutboundTrafficHeader)
	checkCanvasError(t, delay(`{"names":["Node"]}`), 409, "unsupported")
	report(3, protocol.OutboundTrafficHeader, protocol.OutboundDelayHeader)
	if view := traffic(); view.State != "starting" || view.Edges == nil || view.UpdatedAt != nil || view.IntervalMS != 2000 {
		t.Fatalf("initial traffic = %+v", view)
	}
	for _, raw := range []string{`{"names":["missing"]}`, `{"names":[]}`, `{"names":[""]}`, `{"names":["Node"],"url":"https://example.invalid"}`} {
		checkCanvasError(t, delay(raw), 400, "invalid_names")
	}
	batchID := decodeCanvasResponse[map[string]string](t, delay(`{"names":["Proxy","Other"]}`), 202)["request_id"]
	checkCanvasError(t, delay(`{"names":["Node"]}`), 409, "delay_running")
	poll := func(id string) delayView {
		return decodeCanvasResponse[delayView](t, organizationHTTP(t, app, http.MethodGet, base+"/outbound-delay/"+id, "", true, false), http.StatusOK)
	}
	if got := poll(batchID); got.State != "pending" {
		t.Fatalf("batch %+v", got)
	}

	switchID := strings.Repeat("f", 32)
	w := organizationHTTP(t, app, http.MethodPost, base+"/outbounds/switch", `{"request_id":"`+switchID+`","selector":"Proxy","choice":"Other"}`, true, true)
	if w.Code != http.StatusCreated {
		t.Fatalf("create switch HTTP %d: %s", w.Code, w.Body.String())
	}
	job := claimJob()
	if job.Job == nil || job.Job.JobID != switchID || job.Canvas != nil {
		t.Fatalf("queued switch lost priority: %+v", job)
	}
	result := protocol.JobResult{
		ProtocolVersion: protocol.JobProtocolVersion, LeaseToken: job.Job.LeaseToken, Attempt: job.Job.Attempt,
		AgentEpoch: 1, SessionID: "session", StartedAt: now.UnixMilli(), FinishedAt: now.UnixMilli(),
		Success: true, Result: protocol.ProbeResult{SelectorSwitch: &protocol.SelectorSwitchResult{Current: "Other", Changed: true}},
	}
	w = canvasAgentRequest(t, app, token, "/api/v1/agent/jobs/"+switchID+"/result", result)
	if w.Code != http.StatusOK {
		t.Fatalf("complete switch HTTP %d: %s", w.Code, w.Body.String())
	}
	command := claimJob().Canvas
	if command == nil || command.Observation == nil || command.Delay == nil || command.Observation.Deadline != start.Add(time.Minute).UnixMilli() || command.Delay.ID != batchID {
		t.Fatalf("expected both Canvas commands, got %+v", command)
	}

	now = start.Add(2 * time.Second)
	observation := command.Observation
	claim.Canvas.ObservationID, claim.Canvas.Deadline = observation.ID, observation.Deadline
	claim.Canvas.DelayID = batchID
	millis, timeout := 42, "timeout"
	claim.Canvas.Traffic = &protocol.OutboundTrafficSample{ObservationID: observation.ID, Sequence: 1,
		Edges: []protocol.OutboundEdge{{From: "Proxy", To: "Node", UpBPS: 100}}}
	claim.Canvas.Delay = &protocol.OutboundDelayReport{RequestID: batchID, Results: []protocol.OutboundDelayResult{
		{Name: "Proxy", DelayMS: &millis}, {Name: "Other", Error: &timeout},
	}}
	if w := claimHTTP(); w.Code != http.StatusNoContent {
		t.Fatalf("unexpected claim HTTP %d: %s", w.Code, w.Body.String())
	}
	claim.Canvas.Traffic, claim.Canvas.Delay = nil, nil
	if view := traffic(); view.State != "ok" || len(view.Edges) != 1 || view.Edges[0].UpBPS != 100 || *view.UpdatedAt != now.UnixMilli() {
		t.Fatalf("traffic view %+v", view)
	}
	if got := poll(batchID); got.State != "done" || len(*got.Results) != 2 || *(*got.Results)[0].DelayMS != 42 || *(*got.Results)[1].Error != "timeout" {
		t.Fatalf("delay view %+v", got)
	}
	timedOut := decodeCanvasResponse[map[string]string](t, delay(`{"names":["Node"]}`), 202)["request_id"]
	now = start.Add(13 * time.Second)
	if view := traffic(); view.State != "stale" || len(view.Edges) != 1 {
		t.Fatalf("stale view %+v", view)
	}
	now = start.Add(52 * time.Second)
	report(4, protocol.OutboundTrafficHeader, protocol.OutboundDelayHeader)
	if got := poll(timedOut); got.State != "failed" || got.ErrorCode != "timeout" {
		t.Fatalf("expired batch %+v", got)
	}
	traffic()
	renewed := claimJob().Canvas.Observation
	if renewed == nil || renewed.ID != observation.ID || renewed.Deadline != now.Add(time.Minute).UnixMilli() {
		t.Fatalf("renewed observation %+v", renewed)
	}
	claim.Canvas.Deadline = renewed.Deadline
	now = start.Add(112 * time.Second)
	report(5, protocol.OutboundTrafficHeader, protocol.OutboundDelayHeader)
	if w := claimHTTP(); w.Code != http.StatusNoContent {
		t.Fatalf("expired observation yielded HTTP %d: %s", w.Code, w.Body.String())
	}
	if view := traffic(); view.State != "starting" || len(view.Edges) != 0 {
		t.Fatalf("new observation reused old traffic: %+v", view)
	}
	if w := postOutbounds(t, app, token, []byte(`{"available":false,"status":"auth_required","selectors":[]}`)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if state := traffic().State; state != "clash_unavailable" {
		t.Fatalf("unavailable Clash returned %q", state)
	}
	checkCanvasError(t, delay(`{"names":["Node"]}`), 409, "clash_unavailable")
	now = now.Add(time.Minute)
	checkCanvasError(t, delay(`{"names":["Node"]}`), 409, "offline")
}
