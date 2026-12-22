package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestWebSystemUpdateHostHistoryMatchingAndV185Compat(t *testing.T) {
	a, store, id, token := testApp(t)
	t.Cleanup(func() { a.Shutdown(); store.Close() })
	if err := store.SetSystemUpdateAllowed(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	var seq uint64
	send := func(pkg protocol.PackageCheck, result *protocol.SystemUpdateResult) {
		t.Helper()
		seq++
		rep := reportFor(id, seq)
		rep.SystemUpdate = protocol.SystemUpdateAvailable
		rep.SystemUpdateResult = result
		rep.SystemChecks = &protocol.SystemChecks{
			Supported: true, RootStatus: protocol.CheckOK, Packages: pkg,
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(protocol.SystemCheckHeader, "1")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("report: %d %s", w.Code, w.Body)
		}
	}
	readListItem := func() webSystemUpdateListItem {
		t.Helper()
		w := organizationHTTP(t, a, "GET", "/api/v1/web/system-updates", "", true, false)
		if w.Code != http.StatusOK {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		var items []webSystemUpdateListItem
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil || len(items) != 1 {
			t.Fatalf("list items: %+v err=%v", items, err)
		}
		return items[0]
	}

	now := a.now().Truncate(time.Second)

	// 1. v1.8.5 Agent (no LastUpdate): works cleanly with nil LastHostUpdate.
	send(protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 1, CheckedAt: now.UnixMilli()}, nil)
	detail, err := a.webAgentDetail(t.Context(), id)
	if err != nil || detail.SystemUpdate.LastHostUpdate != nil {
		t.Fatalf("v1.8.5 detail: %+v err=%v", detail.SystemUpdate, err)
	}
	if item := readListItem(); item.LastHostUpdate != nil || item.Uptime == nil {
		t.Fatalf("v1.8.5 list item: %+v", item)
	}

	// 2. Panel update runs at [start, finish] with sub-second timestamps; apt history End-Date falls in same second -> suppressed!
	op, err := a.requestSystemUpdate(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	startMS := now.UnixMilli() + 250
	finishMS := now.UnixMilli() + 850
	aptEndMS := now.UnixMilli() // apt truncated to second boundary
	send(protocol.PackageCheck{
		Status: protocol.CheckOK, Upgradable: 0, CheckedAt: finishMS,
		LastUpdate: &protocol.HostPackageUpdate{FinishedAt: aptEndMS, UpgradedCount: 1, Source: protocol.HostUpdateManual},
	}, &protocol.SystemUpdateResult{
		OperationID: op, State: "succeeded", StartedAt: &startMS, FinishedAt: &finishMS, UpgradedCount: 1, Packages: []string{"curl"},
	})
	detail, err = a.webAgentDetail(t.Context(), id)
	if err != nil || detail.SystemUpdate.LastHostUpdate != nil {
		t.Fatalf("panel update should suppress matching apt history entry, got %+v err=%v", detail.SystemUpdate.LastHostUpdate, err)
	}
	if item := readListItem(); item.LastHostUpdate != nil {
		t.Fatalf("list should suppress matching apt history entry, got %+v", item.LastHostUpdate)
	}

	// 3. Subsequent manual SSH update outside panel window -> exposed in both detail and list.
	manualAt := now.Add(2 * time.Minute).UnixMilli()
	send(protocol.PackageCheck{
		Status: protocol.CheckOK, Upgradable: 0, CheckedAt: manualAt + 1000,
		LastUpdate: &protocol.HostPackageUpdate{FinishedAt: manualAt, UpgradedCount: 2, Source: protocol.HostUpdateManual},
	}, nil)
	detail, err = a.webAgentDetail(t.Context(), id)
	if err != nil || detail.SystemUpdate.LastHostUpdate == nil || detail.SystemUpdate.LastHostUpdate.Source != protocol.HostUpdateManual || detail.SystemUpdate.LastHostUpdate.UpgradedCount != 2 {
		t.Fatalf("manual host update detail = %+v err=%v", detail.SystemUpdate.LastHostUpdate, err)
	}
	if item := readListItem(); item.LastHostUpdate == nil || item.LastHostUpdate.FinishedAt != manualAt || item.LastHostUpdate.Source != protocol.HostUpdateManual {
		t.Fatalf("manual host update list = %+v", item.LastHostUpdate)
	}

	// 4. Subsequent unattended-upgrade (auto) with Error -> exposed with Failed=true, Source=auto.
	autoAt := now.Add(5 * time.Minute).UnixMilli()
	send(protocol.PackageCheck{
		Status: protocol.CheckOK, Upgradable: 1, CheckedAt: autoAt + 1000,
		LastUpdate: &protocol.HostPackageUpdate{FinishedAt: autoAt, UpgradedCount: 1, Source: protocol.HostUpdateAuto, Failed: true},
	}, nil)
	detail, err = a.webAgentDetail(t.Context(), id)
	if err != nil || detail.SystemUpdate.LastHostUpdate == nil || detail.SystemUpdate.LastHostUpdate.Source != protocol.HostUpdateAuto || !detail.SystemUpdate.LastHostUpdate.Failed {
		t.Fatalf("auto failed host update detail = %+v err=%v", detail.SystemUpdate.LastHostUpdate, err)
	}
	if item := readListItem(); item.LastHostUpdate == nil || item.LastHostUpdate.Source != protocol.HostUpdateAuto || !item.LastHostUpdate.Failed {
		t.Fatalf("auto failed host update list = %+v", item.LastHostUpdate)
	}
}
