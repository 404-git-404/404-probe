package server

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// These are the reviewed production references, not a request-populated cache.
var fingerprintAssetNames = []string{
	"status-row.js", "banner-view.js", "banner.css", "compact-view.js", "compact-view.css",
	"device-scores.js", "device-scores.css",
	"theme.js", "theme-toggle.js", "panel-assets.js", "style.css", "dashboard-snapshot-db.js", "dashboard-snapshot.js",
	"dashboard-data.js", "dashboard-model.js", "dashboard-view.js", "organization-name.js", "organization-api.js", "organization-dialogs.js", "expense-dialog.js", "dashboard.css", "dashboard-dialogs.css",
	"agent-state.js", "app.js", "card-metrics.js", "system-checks.js", "hardware-panel.js", "batch-operations.js", "device-details.js", "history.js",
	"jobs.js", "management.js", "network-quality-core.js", "fleet-data.js", "network-quality.js", "network-status-charts.js", "network-status.js", "outbound-canvas.js", "mobile-outbounds.js", "mobile-ui.js",
	"settings.js", "backup-settings.js", "ha-settings.js", "settings.css", "settings-redirect.js",
	"overview.js", "clock-widget.js", "plan-editor.js", "plan-renewal.js", "plan-units.js",
	"youtube-status.js", "range-slider.js", "card.js", "public-egress-check.js", "agent-enrollment.js", "resource-history.js", "schedules.js", "selector.js", "session.js", "traffic-chart.js", "latency-mini.js",
	"network-quality.css", "network-status.css", "outbound-canvas.css", "card-layout.css", "card-v7.css", "device-details.css", "hardware-panel.css", "batch-operations.css", "mobile.css",
	"plan-editor.css", "plan-renewal.css", "overview.css", "tablet.css", "tablet-ui.js",
	"vendor/uplot/uPlot.min.css", "vendor/uplot/uPlot.iife.min.js",
	"vendor/card-icons/cpu.svg", "vendor/card-icons/memory.svg",
	"vendor/card-icons/disk.svg", "vendor/card-icons/io.svg",
}

var staticPageNames = []string{"index.html", "history.html", "jobs.html", "schedules.html", "settings.html"}
var staticPageReferences = map[string][]string{
	"index.html":     {"theme.js", "dashboard-snapshot-db.js", "dashboard-snapshot.js", "panel-assets.js", "style.css", "skin.css", "vendor/uplot/uPlot.min.css", "network-quality.css", "network-status.css", "outbound-canvas.css", "card-layout.css", "card-v7.css", "device-details.css", "plan-editor.css", "plan-renewal.css", "overview.css", "dashboard.css", "settings.css", "dashboard-dialogs.css", "banner.css", "compact-view.css", "device-scores.css", "hardware-panel.css", "batch-operations.css", "mobile.css", "tablet.css", "agent-state.js", "dashboard-data.js", "dashboard-model.js", "management.js", "selector.js", "vendor/uplot/uPlot.iife.min.js", "range-slider.js", "network-quality-core.js", "fleet-data.js", "network-quality.js", "network-status-charts.js", "network-status.js", "outbound-canvas.js", "mobile-outbounds.js", "traffic-chart.js", "latency-mini.js", "card-metrics.js", "card.js", "resource-history.js", "system-checks.js", "hardware-panel.js", "batch-operations.js", "device-details.js", "device-scores.js", "plan-editor.js", "plan-renewal.js", "overview.js", "clock-widget.js", "dashboard-view.js", "organization-name.js", "organization-api.js", "organization-dialogs.js", "expense-dialog.js", "plan-units.js", "youtube-status.js", "public-egress-check.js", "agent-enrollment.js", "status-row.js", "banner-view.js", "compact-view.js", "mobile-ui.js", "tablet-ui.js", "app.js", "theme-toggle.js", "session.js", "backup-settings.js", "ha-settings.js", "settings.js"},
	"history.html":   {"theme.js", "style.css", "skin.css", "agent-state.js", "management.js", "selector.js", "youtube-status.js", "public-egress-check.js", "dashboard-snapshot-db.js", "history.js", "theme-toggle.js", "session.js"},
	"jobs.html":      {"theme.js", "style.css", "skin.css", "dashboard-snapshot-db.js", "jobs.js", "theme-toggle.js", "session.js"},
	"schedules.html": {"theme.js", "style.css", "skin.css", "dashboard-snapshot-db.js", "schedules.js", "theme-toggle.js", "session.js"},
	"settings.html":  {"theme.js", "settings-redirect.js"},
}

const shellVersionMarker = `<meta name="dashboard-shell" content="">`
const snapshotWorkerImport = `/dashboard-snapshot-db.js`

var staticReference = regexp.MustCompile(`(?:src|href)="(/[^"\s]+\.(?:js|css))"`)

type staticAsset struct {
	name string
	data []byte
	etag string
}

type staticAssets struct {
	legacy       map[string]staticAsset
	immutable    map[string]staticAsset
	pages        map[string]staticAsset
	fingerprints map[string]string
}

func makeStaticAsset(name string, data []byte) staticAsset {
	return staticAsset{name: name, data: data, etag: fmt.Sprintf(`"%x"`, sha256.Sum256(data))}
}

// The directory and all validators are built once per App from embedded bytes.
// Requests only look up immutable entries; no hashing, disk or network work.
func newStaticAssets(source fs.FS) (*staticAssets, error) {
	a := &staticAssets{legacy: make(map[string]staticAsset), immutable: make(map[string]staticAsset), pages: make(map[string]staticAsset), fingerprints: make(map[string]string)}
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(source, name)
		if err != nil {
			return err
		}
		a.legacy["/"+name] = makeStaticAsset(name, data)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, ok := a.legacy["/style.css"]; !ok {
		return nil, fmt.Errorf("missing style.css")
	}
	add := func(name string, data []byte) {
		asset := makeStaticAsset(name, data)
		url := "/assets/" + strings.Trim(asset.etag, `"`) + "/" + name
		a.fingerprints[name] = url
		a.immutable[url] = asset
	}
	for _, name := range fingerprintAssetNames {
		asset, ok := a.legacy["/"+name]
		if !ok {
			return nil, fmt.Errorf("missing fixed asset %s", name)
		}
		if name != "card-layout.css" {
			add(name, asset.data)
		}
	}
	worker, ok := a.legacy["/sw.js"]
	if !ok || strings.Count(string(worker.data), snapshotWorkerImport) != 1 {
		return nil, fmt.Errorf("missing dashboard worker or snapshot database import")
	}
	workerCode := strings.Replace(string(worker.data), snapshotWorkerImport, a.fingerprints[snapshotWorkerImport[1:]], 1)
	a.legacy["/sw.js"] = makeStaticAsset("sw.js", []byte(workerCode))
	css := string(a.legacy["/card-layout.css"].data)
	for _, icon := range []string{"cpu", "memory", "disk", "io"} {
		name := "vendor/card-icons/" + icon + ".svg"
		old := "url('/" + name + "')"
		// M04 renders resource names inside rings, so CSS no longer references
		// these icons. Retain immutable icon URLs for prior pages and rollback.
		if strings.Count(css, old) > 1 {
			return nil, fmt.Errorf("CSS reference mismatch %s", name)
		}
		css = strings.ReplaceAll(css, old, "url('"+a.fingerprints[name]+"')")
	}
	if strings.Contains(css, "url('/vendor/card-icons/") {
		return nil, fmt.Errorf("unlisted CSS icon reference")
	}
	add("card-layout.css", []byte(css))
	used := make(map[string]bool)
	for _, name := range staticPageNames {
		page, ok := a.legacy["/"+name]
		if !ok {
			return nil, fmt.Errorf("missing page %s", name)
		}
		refs := staticReference.FindAllSubmatch(page.data, -1)
		expected := staticPageReferences[name]
		if len(refs) != len(expected) {
			return nil, fmt.Errorf("page reference count mismatch %s", name)
		}
		for i, ref := range refs {
			if string(ref[1]) != "/"+expected[i] {
				return nil, fmt.Errorf("page reference order mismatch %s #%d", name, i)
			}
		}
		var refErr error
		rewritten := staticReference.ReplaceAllStringFunc(string(page.data), func(match string) string {
			path := staticReference.FindStringSubmatch(match)[1]
			if path == "/skin.css" || (path == "/style.css" && name != "index.html") {
				return match
			}
			target, ok := a.fingerprints[path[1:]]
			if !ok {
				refErr = fmt.Errorf("unlisted reference %s in %s", path, name)
				return match
			}
			used[path[1:]] = true
			return strings.Replace(match, path, target, 1)
		})
		if refErr != nil {
			return nil, refErr
		}
		if name == "index.html" {
			if strings.Count(rewritten, shellVersionMarker) != 1 {
				return nil, fmt.Errorf("missing or duplicate dashboard shell marker")
			}
			version := fmt.Sprintf("%x", sha256.Sum256([]byte(rewritten)))
			rewritten = strings.Replace(rewritten, shellVersionMarker, `<meta name="dashboard-shell" content="`+version+`">`, 1)
		}
		a.pages["/"+name] = makeStaticAsset(name, []byte(rewritten))
	}
	for _, name := range fingerprintAssetNames {
		if !strings.HasSuffix(name, ".svg") && !used[name] {
			return nil, fmt.Errorf("unreferenced fixed asset %s", name)
		}
	}
	a.pages["/"] = a.pages["/index.html"]
	return a, nil
}

func (a *staticAssets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		setWebNoStore(w)
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.Path
	asset, ok := a.pages[path]
	cache := "no-store"
	if !ok {
		// The path changes with the content, so a shared cache may keep it.
		asset, ok = a.immutable[path]
		cache = "public, max-age=31536000, immutable"
	}
	if !ok && !strings.HasPrefix(path, "/assets/") {
		asset, ok = a.legacy[path]
		cache = "private, no-cache"
	}
	// A fixed address keeps CSS revalidated at the origin.
	if strings.HasSuffix(asset.name, ".css") && !strings.HasPrefix(path, "/assets/") {
		cache = "private, no-cache"
	}
	if !ok {
		setWebNoStore(w)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", cache)
	if cache != "no-store" {
		w.Header().Del("Pragma")
	}
	w.Header().Set("ETag", asset.etag)
	if path == "/manifest.webmanifest" {
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	// ServeContent handles other MIME types, HEAD, conditional requests and byte ranges.
	http.ServeContent(staticErrorCacheWriter{w}, r, asset.name, time.Time{}, bytes.NewReader(asset.data))
}

// ServeContent clears validators/cache headers on errors. Restore only the
// failure policy at commit time; do not buffer or reimplement HTTP conditions.
type staticErrorCacheWriter struct{ http.ResponseWriter }

func (w staticErrorCacheWriter) WriteHeader(status int) {
	if status >= 300 && status != http.StatusNotModified {
		setWebNoStore(w.ResponseWriter)
		w.Header().Del("ETag")
		w.Header().Del("Last-Modified")
	}
	w.ResponseWriter.WriteHeader(status)
}
