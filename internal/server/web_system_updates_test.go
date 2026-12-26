package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

const singBoxFetchFailure = "E: Failed to fetch https://packages.sagernet.org/apt/pool/main/s/sing-box/sing-box_1.14.11_amd64.deb  404  Not Found"

func TestParseSystemUpdateFailure(t *testing.T) {
	for _, tc := range []struct {
		name, log string
		want      *webSystemUpdateFailure
	}{
		{"sing-box 404", "Get:1 https://deb.debian.org/debian-security trixie-security/main amd64 sudo\n" +
			singBoxFetchFailure + "\nE: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?", &webSystemUpdateFailure{"download", []string{"sing-box"}, "404"}},
		{"replayed download lines", singBoxFetchFailure + "\n" + singBoxFetchFailure +
			"\nE: Failed to fetch https://example.test/pool/curl_8.0_amd64.deb  Connection failed [IP: 192.0.2.1 443]", &webSystemUpdateFailure{"download", []string{"sing-box", "curl"}, "404"}},
		{"short network reason", "E: Failed to fetch https://example.test/pool/curl_8.0_amd64.deb  Temporary failure resolving 'example.test'", &webSystemUpdateFailure{"download", []string{"curl"}, "Temporary failure resolving 'example.test'"}},
		{"dpkg", "dpkg: error processing package sudo (--configure):\n installed sudo package post-installation script subprocess returned error exit status 1\nErrors were encountered while processing:\n sudo\n ca-certificates\nE: Sub-process /usr/bin/dpkg returned an error code (1)", &webSystemUpdateFailure{"install", []string{"sudo", "ca-certificates"}, ""}},
		{"dpkg list only", "Errors were encountered while processing:\n libc6:amd64\nE: Sub-process /usr/bin/dpkg returned an error code (1)", &webSystemUpdateFailure{"install", []string{"libc6:amd64"}, ""}},
		{"unpack error names the archive", "dpkg: error processing archive /var/cache/apt/archives/xxx_1.0_amd64.deb (--unpack):\n trying to overwrite '/usr/bin/a', which is also in package b 1.0\nErrors were encountered while processing:\n /var/cache/apt/archives/xxx_1.0_amd64.deb\nE: Sub-process /usr/bin/dpkg returned an error code (1)", &webSystemUpdateFailure{"install", []string{"xxx"}, ""}},
		{"apt numbers the archives of a longer run", "dpkg: error processing archive /tmp/apt-dpkg-install-Ab3dEf/01-389-ds-base_2%3a3.1.2_amd64.deb (--unpack):\nErrors were encountered while processing:\n /tmp/apt-dpkg-install-Ab3dEf/01-389-ds-base_2%3a3.1.2_amd64.deb\n /var/cache/apt/archives/7zip_25.01_amd64.deb\n /var/cache/apt/archives/389-ds_3.1.2_all.deb", &webSystemUpdateFailure{"install", []string{"389-ds-base", "7zip", "389-ds"}, ""}},
		{"one package in both spellings", "dpkg: error processing package libfoo:amd64 (--configure):\nErrors were encountered while processing:\n libfoo:amd64\n /var/cache/apt/archives/libfoo_1.0_amd64.deb", &webSystemUpdateFailure{"install", []string{"libfoo:amd64"}, ""}},
		{"archive that is not a package", "dpkg: error processing archive /var/cache/apt/archives/_1.0_amd64.deb (--unpack):\ndpkg: error processing archive /var/cache/apt/archives/<x>_1_all.deb (--unpack):\ndpkg: error processing archive relative_1_all.deb (--unpack):\nErrors were encountered while processing:\n /var/cache/apt/archives/noversion.deb", nil},
		{"apt lock", "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 1234 (apt-get)\nE: Unable to acquire the dpkg frontend lock", &webSystemUpdateFailure{"lock", []string{}, ""}},
		// What apt 3.0 prints when DPkg::Lock::Timeout runs out on a held lock.
		{"apt gave up waiting for the lock", "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 582287... \r\nE: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?\nexit status 100", &webSystemUpdateFailure{"lock", []string{}, ""}},
		{"truncated front", "nfiguring package\n" + singBoxFetchFailure, &webSystemUpdateFailure{"download", []string{"sing-box"}, "404"}},
		{"truncated error", "E: Failed to fetch https://example.test/pool/sing-box_1.14.", nil},
		{"untrusted names", "dpkg: error processing package <script> (--configure):\nErrors were encountered while processing:\n " + strings.Repeat("x", 65) +
			"\n --option\nE: Failed to fetch https://example.test/%3Cscript%3E_1.0_amd64.deb  404 Not Found", nil},
		{"bounded sanitized detail", "E: Failed to fetch https://example.test/sudo_1_amd64.deb  <x>\u202e" + strings.Repeat("界", 50),
			&webSystemUpdateFailure{"download", []string{"sudo"}, "x" + strings.Repeat("界", 39)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseSystemUpdateFailure(tc.log); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("failure=%+v want %+v", got, tc.want)
			}
		})
	}
}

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
	failedCode := "upgrade_failed"
	send(protocol.PackageCheck{
		Status: protocol.CheckOK, Upgradable: 0, CheckedAt: finishMS,
		LastUpdate: &protocol.HostPackageUpdate{FinishedAt: aptEndMS, UpgradedCount: 1, Source: protocol.HostUpdateManual},
	}, &protocol.SystemUpdateResult{
		OperationID: op, State: "failed", ErrorCode: &failedCode, StartedAt: &startMS, FinishedAt: &finishMS,
		UpgradedCount: 1, Packages: []string{"sudo"}, LogTail: singBoxFetchFailure,
	})
	detail, err = a.webAgentDetail(t.Context(), id)
	if err != nil || detail.SystemUpdate.LastHostUpdate != nil {
		t.Fatalf("panel update should suppress matching apt history entry, got %+v err=%v", detail.SystemUpdate.LastHostUpdate, err)
	}
	last := detail.SystemUpdate.History[0]
	if last.State != "failed" || last.UpgradedCount != 1 || last.FailureReason == nil || last.FailureReason.Detail != "404" {
		t.Fatalf("unexpected detail result: %+v", last)
	}
	if item := readListItem(); item.LastHostUpdate != nil || item.Last == nil || !reflect.DeepEqual(item.Last.FailureReason, last.FailureReason) {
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
