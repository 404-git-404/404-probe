package web

import (
	"io/fs"
	"strings"
	"testing"
)

func TestHASettingsUIAndPanelAlertAreEmbedded(t *testing.T) {
	static, err := fs.Sub(Files, "static")
	if err != nil {
		t.Fatal(err)
	}
	indexBytes, err := fs.ReadFile(static, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	haJSBytes, err := fs.ReadFile(static, "ha-settings.js")
	if err != nil {
		t.Fatal(err)
	}
	settingsJSBytes, err := fs.ReadFile(static, "settings.js")
	if err != nil {
		t.Fatal(err)
	}
	viewJSBytes, err := fs.ReadFile(static, "dashboard-view.js")
	if err != nil {
		t.Fatal(err)
	}
	cssBytes, err := fs.ReadFile(static, "settings.css")
	if err != nil {
		t.Fatal(err)
	}
	dashboardCSS, err := fs.ReadFile(static, "dashboard.css")
	if err != nil {
		t.Fatal(err)
	}

	html := string(indexBytes)
	haJS := string(haJSBytes)
	settingsJS := string(settingsJSBytes)
	viewJS := string(viewJSBytes)
	css := string(cssBytes)

	// Menu item "主备" sits directly below "备份".
	backupMenu := strings.Index(html, `data-settings="backup"`)
	haMenu := strings.Index(html, `<button class="panel-item" data-settings="ha" type="button">主备</button>`)
	clockMenu := strings.Index(html, `data-settings="clock"`)
	if backupMenu < 0 || haMenu < 0 || clockMenu < 0 || !(backupMenu < haMenu && haMenu < clockMenu) {
		t.Fatalf("ha menu item must be embedded between backup and clock (backup=%d ha=%d clock=%d)", backupMenu, haMenu, clockMenu)
	}

	// Section #ha and its core controls exist once.
	for _, required := range []string{
		`<section id="ha" hidden aria-labelledby="ha-title">`,
		`<h2 id="ha-title">主备</h2>`,
		`id="ha-disabled"`,
		`id="ha-enabled"`,
		`id="ha-banner"`,
		`id="ha-active"`,
		`id="ha-standby"`,
		`id="ha-standby-join"`,
		`id="ha-data"`,
		`id="ha-auto-failover"`,
		`id="ha-auto-saved"`,
		`id="ha-auto-error"`,
		`id="ha-takeover-note"`,
		`id="ha-events-block"`,
		`id="ha-events"`,
		`404-probe-install ha init`,
		`bash -s -- ha join`,
		`id="ha-cmd-join"`,
		`id="ha-cmd-standby-join"`,
		`docs/ha.md`,
		`404-probe-install ha takeover`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("index.html missing HA settings markup %q", required)
		}
	}

	// Both scripts belong to the settings group, in dependency order.
	haScript := strings.Index(html, panelAssetScript("settings", "ha-settings.js"))
	settingsScript := strings.Index(html, panelAssetScript("settings", "settings.js"))
	if haScript < 0 || settingsScript < 0 || haScript > settingsScript {
		t.Fatalf("index.html must load /ha-settings.js before /settings.js (ha=%d settings=%d)", haScript, settingsScript)
	}

	// Panel bottom-left alert sits inside .panel-status after #panel-backup-failure.
	backupAlert := strings.Index(html, `id="panel-backup-failure"`)
	haAlert := strings.Index(html, `<a id="panel-ha-alert" href="#ha" hidden>`)
	if backupAlert < 0 || haAlert < 0 || haAlert < backupAlert {
		t.Fatalf("index.html must include #panel-ha-alert after #panel-backup-failure (backup=%d ha=%d)", backupAlert, haAlert)
	}

	// Wiring across dashboard-view.js, settings.js, ha-settings.js, and settings.css.
	for _, required := range []string{`'ha'`, `get('panel-ha-alert')`, `navigate('ha'`} {
		if !strings.Contains(viewJS, required) {
			t.Fatalf("dashboard-view.js missing HA wiring %q", required)
		}
	}
	if !strings.Contains(settingsJS, `ProbeHASettings?.attach(`) {
		t.Fatal("settings.js must attach ProbeHASettings")
	}
	for _, required := range []string{
		`/api/v1/web/ha`,
		`/api/v1/web/ha/settings`,
		`standby_lost`,
		`on_standby`,
		`auto_failover`,
		`version_mismatch`,
	} {
		if !strings.Contains(haJS, required) {
			t.Fatalf("ha-settings.js missing contract marker %q", required)
		}
	}
	for _, required := range []string{
		`.ha-grid{`,
		`.ha-block{`,
		`.ha-events{`,
		`#ha .alert-banner{margin:.2rem 0 1rem}`,
	} {
		if !strings.Contains(css, required) {
			t.Fatalf("settings.css missing HA style %q", required)
		}
	}
	if !strings.Contains(html, `<link rel="stylesheet" href="/dashboard.css">`) {
		t.Fatal("index.html must load dashboard.css before opening settings")
	}
	for _, required := range []string{
		`#panel-ha-alert{color:var(--color-danger-text)}`,
		`#panel-ha-alert[data-tone=warning]{color:var(--color-warning-text)}`,
	} {
		if !strings.Contains(string(dashboardCSS), required) {
			t.Fatalf("dashboard.css missing HA alert style %q", required)
		}
	}
}
