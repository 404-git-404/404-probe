package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const trafficDebugPath = "/api/v1/web/debug/traffic"

func TestTrafficMeterRouteTemplatesAndAccessV185(t *testing.T) {
	a, store, id, token := testApp(t)
	defer store.Close()
	defer a.Shutdown()
	a.localAgentID.Store(&id)
	a.httpTraffic.reset(a.now())
	for _, jobID := range []string{"one", "two"} {
		createHTTPTestJob(t, store, jobID, id, a.now(), time.Minute)
		path := "/api/v1/agent/jobs/" + jobID + "/result"
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("result status=%d body=%s", w.Code, w.Body.String())
		}
	}
	if got := webRequest(a, http.MethodGet, trafficDebugPath, nil, nil).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated traffic: %d", got)
	}
	if got := webRequest(a, http.MethodPost, trafficDebugPath+"/reset", nil, nil).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated reset: %d", got)
	}
	page := qualityWebRequest(t, a, http.MethodGet, trafficDebugPath, "")
	var snapshot struct {
		Since time.Time
		Rows  []trafficRow
	}
	if err := json.Unmarshal(page.Body.Bytes(), &snapshot); page.Code != 200 || err != nil {
		t.Fatalf("traffic snapshot: %d %s (%v)", page.Code, page.Body.String(), err)
	}
	var found int
	for i, row := range snapshot.Rows {
		if i > 0 && row.TotalBytes > snapshot.Rows[i-1].TotalBytes {
			t.Fatal("rows out of order")
		}
		if row.Route != "POST /api/v1/agent/jobs/{job_id}/result" {
			continue
		}
		found++
		headers := uint64(2 * (len("AuthorizationBearer ") + len(token) + len("Content-Typeapplication/json") + len("Hostexample.com")))
		if row.Client != "local_agent" || row.Requests != 2 || row.Status4xx != 2 ||
			row.RequestWireBytes != 4 || row.RequestBodyBytes != 4 || row.RequestHeaderBytes != headers ||
			row.ResponseBodyBytes == 0 || row.TotalBytes != headers+4+row.ResponseBodyBytes {
			t.Fatalf("unexpected counters: %+v", row)
		}
	}
	if found != 1 || snapshot.Since.IsZero() {
		t.Fatal("missing folded route or start time")
	}
	rejected := renewalWebRequest(t, a, http.MethodPost, trafficDebugPath+"/reset", "", func(r *http.Request) {
		r.Header.Del("X-CSRF-Token")
	})
	if rejected.Code != http.StatusForbidden {
		t.Fatalf("reset without CSRF=%d", rejected.Code)
	}
	if got := qualityWebRequest(t, a, http.MethodPost, trafficDebugPath+"/reset", "").Code; got != http.StatusNoContent {
		t.Fatalf("authorized reset=%d", got)
	}
	if got := qualityWebRequest(t, a, http.MethodGet, trafficDebugPath, "").Body.String(); !strings.Contains(got, `"rows":[]`) {
		t.Fatalf("rows after reset: %s", got)
	}
}

func trafficGzip(t *testing.T, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func trafficPost(t *testing.T, a *App, path, token, encoding string, body []byte, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	if encoding != "" {
		r.Header.Set("Content-Encoding", encoding)
	}
	for key, values := range headers {
		r.Header[key] = values
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}

func TestTrafficGzipV185(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	cfg := qualityServerConfig(t, a, s, id, token)
	now := a.now()
	report := userReport(id, 2)
	batch := protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: report.SessionID,
		Samples: []protocol.QualitySample{userTCPSample(t, cfg, "telecom", 1, now, 5, "success")}}
	features := http.Header{}
	for k, v := range userHeaders {
		features.Set(k, v)
	}
	features.Set(protocol.TrafficOfferHeader, "1")
	protocol.PackFeatures(features)
	for _, tc := range []struct {
		path    string
		payload any
		limit   int
	}{
		{"/api/v1/report", report, protocol.MaxReportBytes},
		{"/api/v1/agent/network-quality", batch, protocol.QualityBodyLimit},
	} {
		t.Run(tc.path, func(t *testing.T) {
			payload, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			zipped := trafficGzip(t, payload)
			a.httpTraffic.reset(a.now())
			w := trafficPost(t, a, tc.path, token, "gzip", zipped, features)
			if w.Code != http.StatusOK {
				t.Fatalf("gzip response %d: %s", w.Code, w.Body.String())
			}
			row := a.httpTraffic.rows[trafficKey{"POST " + tc.path, "remote_agent"}]
			if row.Requests != 1 || row.Status2xx != 1 || row.RequestWireBytes != uint64(len(zipped)) ||
				row.RequestBodyBytes != uint64(len(payload)) || row.ResponseBodyBytes != uint64(w.Body.Len()) {
				t.Fatalf("gzip accounting: %+v", row)
			}
			if tc.path == "/api/v1/report" {
				resp := decodeReportResponse(t, w)
				if !resp.Capabilities.TrafficV185 || !resp.Capabilities.NetworkQualityUserTargets || resp.NetworkQuality == nil {
					t.Fatalf("compressed negotiation: %+v", resp)
				}
			} else if !strings.Contains(w.Body.String(), `"committed"`) {
				t.Fatalf("compressed batch not committed: %s", w.Body.String())
			}

			badCRC := append([]byte(nil), zipped...)
			badCRC[len(badCRC)-8] ^= 1
			for _, invalid := range []struct {
				coding string
				wire   []byte
				want   int
			}{
				{"gzip", trafficGzip(t, bytes.Repeat([]byte(" "), tc.limit+1)), 413},
				{"gzip", []byte("broken gzip"), 400},
				{"gzip", badCRC, 400},
				{"br", payload, 415},
				{"gzip, identity", zipped, 415},
			} {
				if w := trafficPost(t, a, tc.path, token, invalid.coding, invalid.wire, features); w.Code != invalid.want {
					t.Fatalf("encoding %s: got %d want %d: %s", invalid.coding, w.Code, invalid.want, w.Body.String())
				}
			}
			// Authentication must run before Content-Encoding / gzip validation.
			for _, unauth := range []struct {
				coding string
				wire   []byte
			}{
				{"br", payload},
				{"gzip", trafficGzip(t, bytes.Repeat([]byte(" "), tc.limit+1))},
			} {
				if w := trafficPost(t, a, tc.path, "invalid-token", unauth.coding, unauth.wire, features); w.Code != http.StatusUnauthorized {
					t.Fatalf("unauthenticated %s: got %d want 401: %s", unauth.coding, w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestTrafficV185RevisionsIndependent(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	qualityServerConfig(t, a, s, id, token)
	r := userReport(id, 2)
	h := http.Header{}
	for k, v := range userHeaders {
		h.Set(k, v)
	}
	h.Set(protocol.SystemCheckHeader, "1")
	h.Set(protocol.TrafficOfferHeader, "1")
	post := func() protocol.ReportResponse {
		t.Helper()
		wire, _ := json.Marshal(r)
		w := trafficPost(t, a, "/api/v1/report", token, "", wire, h)
		r.Sequence++
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return decodeReportResponse(t, w)
	}
	initial := post()
	if revs := initial.Revs; revs == nil || len(revs.Caps) != 16 || len(revs.Quality) != 16 || len(revs.Checks) != 16 {
		t.Fatalf("revs=%+v", revs)
	}
	h.Set(protocol.KnownRevsHeader, initial.Revs.Header())
	unchanged := post()
	if unchanged.Capabilities != (protocol.ReportCapabilities{}) || unchanged.NetworkQuality != nil || unchanged.SystemCheckSettings != nil ||
		!reflect.DeepEqual(initial.Revs, unchanged.Revs) || unchanged.SystemServerTime == 0 {
		t.Fatalf("deduplicated report=%+v", unchanged)
	}
	known := *initial.Revs
	known.Quality = "1111111111111111"
	h.Set(protocol.KnownRevsHeader, known.Header())
	one := post()
	if one.NetworkQuality == nil || one.SystemCheckSettings != nil || one.Capabilities != (protocol.ReportCapabilities{}) {
		t.Fatalf("unchanged blocks must be independently elided: %+v", one)
	}
	// A modern report can carry a changed config even when the complete
	// response would exceed the old inline budget.
	var settings protocol.SystemCheckSettings
	for i := range protocol.MaxCertificateDirectories {
		settings.CertificateDirectories = append(settings.CertificateDirectories, "/"+strings.Repeat("a", 380)+string(rune('a'+i)))
	}
	if err := s.SaveSystemCheckSettings(t.Context(), id, settings); err != nil {
		t.Fatal(err)
	}
	configureUserTargets(t, s, id, a.now(), defaultUserHosts, 8443)
	h.Set(protocol.KnownRevsHeader, initial.Revs.Header())
	changed := post()
	if changed.NetworkQuality == nil || changed.SystemCheckSettings == nil ||
		changed.Revs.Quality == initial.Revs.Quality || changed.Revs.Checks == initial.Revs.Checks ||
		changed.Capabilities != (protocol.ReportCapabilities{}) {
		t.Fatalf("changed blocks not delivered independently: %+v", changed)
	}

}

func TestLegacyV184ReportResponseBytes(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	a.now = func() time.Time { return time.Unix(1800000000, 0) }
	w := postWithHeaders(t, a, token, "/api/v1/report", reportFor(id, 1), map[string]string{protocol.SystemCheckHeader: "1"})
	// Captured from the v1.8.4 source at cb8e054f with this request and clock.
	const legacy = `{"benchmark_enabled":true,"system_server_time":1800000000000,"system_check_settings":{"certificate_directories":[],"watched_services":[]},"accepted":true,"capabilities":{"agent_v180":true,"reboot":true,"system_update":true,"hardware_report":true,"root_inventory":true,"updater_health_report":true,"agent_upgrade_v2":true,"network_quality":true,"agent_version_report":true,"linux_metrics_report":true,"country_code_report":true,"agent_upgrade":true,"interactive_control":true,"outbound_graph":true,"canvas_control":true,"google_status":true,"public_egress_job":true,"public_egress_sites":true,"security":true,"management_capabilities_report":true,"network_counters_report":true,"host_health_report":true,"google_status_china_signal":true}}` + "\n"
	if w.Code != http.StatusOK || w.Body.String() != legacy {
		t.Fatalf("legacy report changed: %d\n got: %s\nwant: %s", w.Code, w.Body.String(), legacy)
	}
}

func TestTrafficV185PendingMatchesLegacyClaimEndpoints(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	ctx := t.Context()
	now := a.now()
	report := reportFor(id, 1)
	report.Management = &protocol.AgentManagementCapabilities{RemoteRemoval: true, CountryCodeLookup: true}
	headers := http.Header{}
	headers.Set(protocol.TrafficOfferHeader, "1")
	headers.Set(protocol.ClaimTypesHeader, string(protocol.ProbeTypeTCPConnect))
	headers.Set(protocol.UpgradeClaimHeader, "1")

	observe := func(want protocol.ReportPending) {
		t.Helper()
		b, _ := json.Marshal(report)
		report.Sequence++
		w := trafficPost(t, a, "/api/v1/report", token, "", b, headers)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		r := decodeReportResponse(t, w)
		if !r.Accepted || r.Pending != want {
			t.Fatalf("pending=%+v want=%+v body=%s", r.Pending, want, w.Body.String())
		}
	}
	legacyClaim := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		w := jobHTTPResponse(t, a, "POST", "/api/v1/agent/"+path+"/claim", token, "application/json", body)
		if w.Code != http.StatusOK {
			t.Fatalf("legacy %s claim: %d %s", path, w.Code, w.Body.String())
		}
		return w
	}

	observe(protocol.ReportPending{})
	createHTTPTestJob(t, s, "traffic-job", id, now, time.Minute)
	createHTTPTestJob(t, s, "future-job", id, now.Add(time.Minute), time.Minute)
	if _, err := s.CreateAgentCountryCodeLookup(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	upgradeID := strings.Repeat("a", 32)
	if _, err := s.CreateUpgrade(ctx, storage.UpgradeOperation{OperationID: upgradeID, AgentID: id,
		FromVersion: "v1.8.4", TargetVersion: "v1.8.5", CreatedAt: now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	headers.Set(protocol.ClaimTypesHeader, string(protocol.ProbeTypeICMPPing))
	observe(protocol.ReportPending{Upgrade: true, CountryLookup: true})
	headers.Set(protocol.ClaimTypesHeader, string(protocol.ProbeTypeTCPConnect))
	observe(protocol.ReportPending{Jobs: true, Upgrade: true, CountryLookup: true})
	observe(protocol.ReportPending{Jobs: true, Upgrade: true, CountryLookup: true}) // Read-only.
	legacyClaim("jobs", validClaimRequest(report.Epoch, report.SessionID))
	legacyClaim("country-code-lookups", protocol.AgentCountryCodeLookupClaimRequest{ProtocolVersion: protocol.CountryCodeLookupProtocolVersion,
		AgentEpoch: report.Epoch, SessionID: report.SessionID})
	legacyClaim("upgrades", protocol.UpgradeClaimRequest{ProtocolVersion: 1})
	observe(protocol.ReportPending{Jobs: true, Upgrade: true}) // A claim can replay an active lease/operation.
	if _, err := s.UpdateUpgradeStatus(ctx, id, upgradeID, storage.UpgradeFailed, "test", "", now); err != nil {
		t.Fatal(err)
	}
	removalID := strings.Repeat("b", 32)
	if _, _, err := s.CreateAgentRemovalOperation(ctx, id, removalID, now); err != nil {
		t.Fatal(err)
	}
	observe(protocol.ReportPending{Removal: true})
	legacyClaim("removals", protocol.AgentRemovalClaimRequest{ProtocolVersion: protocol.AgentRemovalProtocolVersion,
		AgentEpoch: report.Epoch, SessionID: report.SessionID})
}
