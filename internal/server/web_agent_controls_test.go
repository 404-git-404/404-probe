package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

func TestWebAgentCheckSwitchesStopDispatchAndPreserveManualRegion(t *testing.T) {
	app, store, id, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	now := app.now()
	report := reportFor(id, 1)
	report.Management = &protocol.AgentManagementCapabilities{CountryCodeLookup: true}
	if w := postReport(t, app, token, report); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	base := "/api/v1/web/agents/" + id
	if w := organizationHTTP(t, app, http.MethodPut, base+"/youtube-region", `{"region":"AL"}`, true, true); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := store.CreateAgentCountryCodeLookup(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}
	claim := protocol.ClaimRequest{ProtocolVersion: protocol.JobProtocolVersion, AgentEpoch: report.Epoch, SessionID: report.SessionID, SupportedProbeTypes: []protocol.ProbeType{protocol.ProbeTypeGoogleStatus}}
	first, w := claimHTTPJob(t, app, token, claim)
	if w.Code != http.StatusOK || first.ProbeType != protocol.ProbeTypeGoogleStatus {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, check := range []string{"country", "youtube"} {
		path := base + "/checks/" + check
		if w := organizationHTTP(t, app, http.MethodPut, path, `{"enabled":false}`, true, false); w.Code != http.StatusForbidden {
			t.Fatal(w.Code, w.Body.String())
		}
		if w := organizationHTTP(t, app, http.MethodPut, path, `{"enabled":false}`, true, true); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for suffix, want := range map[string]string{"/country-code/refresh": "lookup_disabled", "/google-status": "google_status_disabled"} {
		w := organizationHTTP(t, app, http.MethodPost, base+suffix, `{}`, true, true)
		if w.Code != http.StatusConflict || jobErrorCode(t, w) != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if _, w := claimHTTPJob(t, app, token, claim); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
	if lookup, err := store.ClaimAgentCountryCodeLookup(t.Context(), id, report.Epoch, report.SessionID, now); err != nil || lookup != nil {
		t.Fatalf("disabled country lookup claim = %+v, %v", lookup, err)
	}
	var detail webAgentDetailView
	if w := organizationHTTP(t, app, http.MethodGet, base, "", true, false); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if detail.CountryLookupEnabled || detail.YouTubeCheckEnabled || detail.GoogleStatus.Pending || detail.CountryLookup != nil {
		t.Fatalf("disabled detection projection: %+v", detail)
	}
	if snapshot, exists, err := store.GetGoogleStatusAt(t.Context(), id, now.Add(time.Hour)); err != nil || exists {
		t.Fatalf("cancelled lease must not become a failed detection: %+v %v %v", snapshot, exists, err)
	}
	for _, check := range []string{"country", "youtube"} {
		if w := organizationHTTP(t, app, http.MethodPut, base+"/checks/"+check, `{"enabled":true}`, true, true); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if _, err := store.CreateAgentCountryCodeLookup(t.Context(), id, now); err != nil {
		t.Fatal(err)
	}
	next, w := claimHTTPJob(t, app, token, claim)
	if w.Code != http.StatusOK || next.JobID == first.JobID {
		t.Fatal(w.Code, w.Body.String())
	}
	var dashboard dashboardResponse
	w = organizationHTTP(t, app, http.MethodGet, "/api/v1/web/dashboard?ids="+id, "", true, false)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &dashboard) != nil || len(dashboard.Items) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	row := dashboard.Items[0]
	if !row.CountryLookupEnabled || !row.YouTubeCheckEnabled || row.GoogleStatus.ManualRegion != "AL" {
		t.Fatal(row.AgentControls, row.GoogleStatus)
	}
}

func TestWebDiskFaultAcknowledgementRetainsThirtyDayHistory(t *testing.T) {
	app, store, id, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	now := time.Now().Truncate(time.Millisecond)
	app.now = func() time.Time { return now }
	base := "/api/v1/web/agents/" + id
	var seq uint64
	reportDisk := func(status protocol.DiskHealthStatus, reasons ...protocol.DiskHealthReason) int64 {
		t.Helper()
		now = now.Add(time.Second)
		seq++
		report := reportFor(id, seq)
		report.CollectedAt = now.UnixMilli()
		report.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{Status: status, CheckedAt: report.CollectedAt, Reasons: reasons}}
		if status == protocol.DiskError {
			report.HostHealth.Disk.StartedAt = report.CollectedAt
		}
		if w := postReport(t, app, token, report); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		return report.CollectedAt
	}
	ack := func(at int64, code int) {
		t.Helper()
		w := organizationHTTP(t, app, http.MethodPut, base+"/disk-fault-acknowledgement", fmt.Sprintf(`{"fault_at":%d}`, at), true, true)
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	first := reportDisk(protocol.DiskError, protocol.DiskWriteEIO)
	reportDisk(protocol.DiskOK)
	second := reportDisk(protocol.DiskError, protocol.DiskReadEIO)
	reportDisk(protocol.DiskOK)
	readAlerts := func() storage.DiskAlert {
		t.Helper()
		var detail webAgentDetailView
		w := organizationHTTP(t, app, http.MethodGet, base, "", true, false)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return detail.DiskAlert
	}
	if alert := readAlerts(); alert.Last == nil || alert.Last.StartedAt != second || alert.Count30d != 2 || !alert.NeedsAttention {
		t.Fatalf("before acknowledgement: %+v", alert)
	}
	// The old timestamp is accepted for callers that still send it.
	ack(first, http.StatusOK)
	if alert := readAlerts(); alert.Last != nil || len(alert.Active) != 0 || alert.Count30d != 2 || alert.NeedsAttention {
		t.Fatalf("after acknowledgement: %+v", alert)
	}
	activeAt := reportDisk(protocol.DiskError, protocol.DiskReadOnly)
	if alert := readAlerts(); len(alert.Active) != 1 || !alert.NeedsAttention {
		t.Fatalf("new event: %+v", alert)
	}

	// The confirmation occurs during this interval, before it recovers.
	now = now.Add(time.Second)
	ack(first, http.StatusOK)
	if alert := readAlerts(); alert.Last != nil || len(alert.Active) != 1 || !alert.NeedsAttention {
		t.Fatalf("acknowledgement during active event: %+v", alert)
	}
	recoveredAt := reportDisk(protocol.DiskOK)
	alert := readAlerts()
	if len(alert.Active) != 0 || alert.Last == nil || alert.Last.StartedAt != activeAt ||
		alert.Last.EndedAt == nil || *alert.Last.EndedAt != recoveredAt || !alert.NeedsAttention {
		t.Fatalf("recovery after acknowledgement: %+v", alert)
	}
	ack(recoveredAt, http.StatusOK)
	if alert := readAlerts(); alert.Last != nil || alert.NeedsAttention || alert.Count30d != 3 {
		t.Fatalf("acknowledgement at the event end: %+v", alert)
	}
}

func TestWebDiskEventsIdentifyRootDisk(t *testing.T) {
	for _, tc := range []struct {
		name, device string
		root, data   string
		wantRoot     bool
	}{
		{name: "single disk", device: "sda", root: "sda", wantRoot: true},
		{name: "multi disk root", device: "sda", root: "sda", data: "sdb", wantRoot: true},
		{name: "multi disk data", device: "sdb", root: "sda", data: "sdb"},
		{name: "unmapped root probe", wantRoot: true},
		{name: "named disk without topology", device: "sda"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, store, id, token := testApp(t)
			t.Cleanup(func() { app.Shutdown(); store.Close() })
			now := time.Now()
			app.now = func() time.Time { return now }
			agents := "/api/v1/web/agents"
			var seq uint64
			post := func(fill func(*protocol.Report)) {
				t.Helper()
				now = now.Add(time.Second)
				seq++
				report := reportFor(id, seq)
				report.CollectedAt = now.UnixMilli()
				fill(&report)
				w := postReport(t, app, token, report)
				if w.Code != http.StatusOK || !decodeReportResponse(t, w).Accepted {
					t.Fatalf("report %d: %d %s", seq, w.Code, w.Body)
				}
			}
			postTopology := func(root, data string) {
				t.Helper()
				post(func(report *protocol.Report) {
					physical := []protocol.PhysicalDisk{
						{Device: root, Volumes: []protocol.DiskVolume{{Device: "dm-0", Mounts: []string{"/"}}}},
					}
					if data != "" {
						physical = append(physical, protocol.PhysicalDisk{Device: data, Volumes: []protocol.DiskVolume{
							{Device: data + "1", Mounts: []string{"/data"}},
						}})
					}
					hw := protocol.HardwareInfo{Details: &protocol.HardwareDetails{PhysicalDisks: physical}}
					report.Hardware = &protocol.HardwareReport{Digest: hw.Digest(), Payload: &hw}
				})
			}
			if tc.root != "" {
				postTopology(tc.root, tc.data)
			}

			startStall := func(report *protocol.Report) {
				if tc.device == "" {
					report.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{
						Status: protocol.DiskError, Reasons: []protocol.DiskHealthReason{protocol.DiskStalled},
						StartedAt: report.CollectedAt, StalledSince: report.CollectedAt,
					}}
				} else {
					report.DiskStalls = []protocol.DiskStall{{Device: tc.device, StartedAt: report.CollectedAt}}
				}
			}
			post(startStall)
			firstStarted := now.UnixMilli()
			post(func(report *protocol.Report) {
				if tc.device == "" {
					report.HostHealth = &protocol.HostHealth{Disk: protocol.DiskHealth{
						Status: protocol.DiskOK, CheckedAt: report.CollectedAt,
					}}
				} else {
					report.DiskStalls = []protocol.DiskStall{{
						Device: tc.device, StartedAt: firstStarted, EndedAt: report.CollectedAt,
					}}
				}
			})
			post(startStall)

			type diskEvent struct {
				Root   *bool  `json:"root"`
				Device string `json:"device"`
			}
			type agentView struct {
				DiskAlert struct {
					Active []diskEvent `json:"active"`
					Last   *diskEvent  `json:"last"`
				} `json:"disk_alert"`
			}
			read := func(path string, result any) {
				t.Helper()
				w := organizationHTTP(t, app, http.MethodGet, path, "", true, false)
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), result) != nil {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body)
				}
			}
			check := func(want bool) {
				t.Helper()
				checkEvent := func(where string, event *diskEvent) {
					t.Helper()
					if event == nil || event.Device != tc.device || event.Root == nil || *event.Root != want {
						t.Fatalf("%s: %+v, want device=%q root=%t", where, event, tc.device, want)
					}
				}
				checkAlert := func(where string, view agentView) {
					t.Helper()
					if len(view.DiskAlert.Active) != 1 {
						t.Fatalf("%s: active=%+v", where, view.DiskAlert.Active)
					}
					checkEvent(where+" active", &view.DiskAlert.Active[0])
					checkEvent(where+" last", view.DiskAlert.Last)
				}
				for _, path := range []string{"/api/v1/web/dashboard?ids=" + id, agents} {
					var collection struct{ Items []agentView }
					read(path, &collection)
					if len(collection.Items) != 1 {
						t.Fatalf("%s: items=%+v", path, collection.Items)
					}
					checkAlert(path, collection.Items[0])
				}
				var detail agentView
				read(agents+"/"+id, &detail)
				checkAlert("detail", detail)
				var history struct{ Items []diskEvent }
				read(agents+"/"+id+"/disk-events", &history)
				if len(history.Items) != 2 {
					t.Fatalf("history: %+v", history.Items)
				}
				for i := range history.Items {
					checkEvent("history", &history.Items[i])
				}
			}
			check(tc.wantRoot)
			if tc.data != "" {
				// Existing active and historical events use the latest topology.
				postTopology(tc.data, tc.root)
				check(!tc.wantRoot)
			}
		})
	}
}

func TestDashboardReportsUnlimitedCycleUsage(t *testing.T) {
	app, store, id, token := testApp(t)
	t.Cleanup(func() { app.Shutdown(); store.Close() })
	now := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	app.now = func() time.Time { return now }
	plan := storage.AgentPlan{AgentID: id, TrafficMode: "sum", CycleKind: "monthly", CycleCount: 1, CycleAnchor: "2026-11-01", Timezone: "UTC"}
	if _, err := store.PutAgentPlan(t.Context(), plan, nil, now); err != nil {
		t.Fatal(err)
	}
	report := reportFor(id, 1)
	report.RXBytes, report.TXBytes = 0, 0
	for _, gb := range []uint64{0, 300, 1500, 2500} {
		report.RXBytes = gb * 1e9
		report.CollectedAt = now.UnixMilli()
		if w := postReport(t, app, token, report); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		var out dashboardResponse
		w := organizationHTTP(t, app, http.MethodGet, "/api/v1/web/dashboard?ids="+id, "", true, false)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != 1 {
			t.Fatal(w.Code, w.Body.String())
		}
		row := out.Items[0]
		if row.Plan == nil || row.Plan.QuotaBytes != nil || row.Plan.UsageBytes != gb*1e9 || row.Traffic.QuotaState != "unlimited" {
			t.Fatal(row.Plan, row.Traffic)
		}
		now = now.Add(time.Second)
		report.Sequence++
	}
}
