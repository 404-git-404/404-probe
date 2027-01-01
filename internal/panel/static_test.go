package panel_test

import (
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"

	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	"404-probe/web"
)

var (
	// The pages as served name fingerprinted assets, not the files in web/static.
	pageReference = regexp.MustCompile(`(?:src|href)="(/[^"#?]*\.(?:js|css|svg|png|ico|webp|woff2?))"`)
	// Pictures that scripts and style sheets name, built names included.
	pictureReference = regexp.MustCompile("[\"'`(](/[^\"'`\\s]*?\\.(?:svg|png|ico|webp|woff2?))[\"'`#?)]")
)

// Everything a page asks for by its address is there at the panel address, for
// a logged-in browser only, as at the original address.
func TestPageReferencesAreServed(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b, stranger := c.browser(), c.browser()
	b.mustLogin(a)

	open := map[string]bool{}
	for _, m := range pageReference.FindAllSubmatch(stranger.get(a, "/login").body, -1) {
		open[string(m[1])] = true
	}
	wanted := map[string]bool{}
	for _, page := range []string{"/", "/history.html", "/jobs.html", "/schedules.html", "/settings.html"} {
		got := b.get(a, page)
		if got.status != http.StatusOK {
			t.Fatalf("%s: %d", page, got.status)
		}
		for _, m := range pageReference.FindAllSubmatch(got.body, -1) {
			wanted[string(m[1])] = true
		}
	}
	files, err := fs.Glob(web.Files, "static/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if ext := path.Ext(file); ext != ".js" && ext != ".css" {
			continue
		}
		source, err := fs.ReadFile(web.Files, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pictureReference.FindAllSubmatch(source, -1) {
			name := string(m[1])
			prefix, _, built := strings.Cut(name, "${")
			if !built {
				// app.js also tests for the end of a name, which is no address.
				if name == "/generic.svg" {
					continue
				}
				wanted[name] = true
				continue
			}
			// A built name can be any file under its fixed beginning.
			found := 0
			_ = fs.WalkDir(web.Files, "static"+path.Clean(prefix), func(p string, entry fs.DirEntry, err error) error {
				if err == nil && !entry.IsDir() && strings.HasSuffix(p, path.Ext(name)) {
					wanted[strings.TrimPrefix(p, "static")] = true
					found++
				}
				return nil
			})
			if found == 0 {
				t.Errorf("%s in %s matches no file", name, file)
			}
		}
	}
	const flagFont = "/vendor/flag-font/TwemojiCountryFlags.woff2"
	for _, name := range []string{"/vendor/flag-icons/4x3/us.svg", "/vendor/flag-icons/4x3/fr.svg", "/vendor/card-icons/debian.svg", "/vendor/card-icons/generic.svg", "/score-stamps.svg", flagFont} {
		if !wanted[name] {
			t.Fatalf("the search missed %s", name)
		}
	}
	for name := range wanted {
		if got := b.get(a, name); got.status != http.StatusOK || len(got.body) == 0 && name != "/skin.css" {
			t.Errorf("%s: %d", name, got.status)
		}
		got := stranger.get(a, name)
		if open[name] {
			if got.status != http.StatusOK {
				t.Errorf("%s before logging in: %d", name, got.status)
			}
		} else if got.status != http.StatusSeeOther || got.header.Get("Location") != "/login" {
			t.Errorf("%s before logging in: %d", name, got.status)
		}
	}
	const flag = "/vendor/flag-icons/4x3/us.svg"
	font := b.get(a, flagFont)
	if mime := font.header.Get("Content-Type"); mime != "font/woff2" {
		t.Errorf("%s content type = %q, want font/woff2", flagFont, mime)
	}
	if cache, flagCache := font.header.Get("Cache-Control"), b.get(a, flag).header.Get("Cache-Control"); cache != flagCache {
		t.Errorf("%s cache = %q, flag icon cache = %q", flagFont, cache, flagCache)
	}

	// Only embedded images and the one named font are exposed at fixed paths.
	for _, name := range []string{"/vendor/flag-icons/4x3/zz.svg", "/vendor/flag-icons/4x3/", "/vendor/flag-icons/4x3",
		"/vendor/flag-icons", "/vendor/flag-icons/LICENSE", "/vendor/flag-icons/4x3/us.svg/",
		"/vendor/flag-icons//4x3/us.svg", "/vendor/flag-icons/4x3/us%2esvg", "/VENDOR/flag-icons/4x3/us.svg",
		"/vendor/card-icons/none.svg", "/vendor/card-icons/SOURCES.md", "/vendor/card-icons/DEBIAN-CC-BY-SA-3.0.txt",
		"/vendor/card-icons/../uplot/uPlot.min.css", "/vendor/uplot/uPlot.min.css", "/app.js",
		"/score-stamps.svg/x", "/score-stamps.svg/", "/vendor/flag-font/", "/vendor/flag-font/LICENSE.md",
		"/vendor/flag-font/SOURCES.md", "/vendor/flag-font/other.woff2", flagFont + "/"} {
		if got := b.get(a, name); got.status != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, got.status)
		}
	}

	// A panel program of another build asks the machine on duty for them.
	other := c.panel("hk", noRefresh, func(o *panel.Options) { o.Commit = "another" })
	before := c.reached(http.MethodGet, flag)
	eventually(t, "the forwarded picture", func() bool {
		got := b.get(other, flag)
		return got.status == http.StatusOK && len(got.body) > 0 && c.reached(http.MethodGet, flag) > before
	})

	// Under version mismatch, a new icon path absent from this build is still
	// gated by login and forwarded to the Server on duty (clean 404 when absent
	// there too, never 403/503; 200 when a newer Server has it).
	const futureIcon = "/vendor/card-icons/future-os.svg"
	if got := stranger.get(other, futureIcon); got.status != http.StatusSeeOther || got.header.Get("Location") != "/login" {
		t.Fatalf("mismatch stranger %s: %d", futureIcon, got.status)
	}
	if got := b.get(other, futureIcon); got.status != http.StatusNotFound {
		t.Fatalf("mismatch absent %s: %d, want 404", futureIcon, got.status)
	}
	var hook intercept = func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
		if r.URL.Path == futureIcon {
			w.Header().Set(panelproto.HeaderServer, "1")
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte("<svg/>"))
			return true
		}
		return false
	}
	c.intercept.Store(&hook)
	defer c.intercept.Store(nil)
	if got := b.get(other, futureIcon); got.status != http.StatusOK || string(got.body) != "<svg/>" {
		t.Fatalf("mismatch newer server %s: %d %q", futureIcon, got.status, got.body)
	}
	// Unlisted file types and directories still 404 under version mismatch.
	for _, name := range []string{"/vendor/card-icons/LICENSE", "/vendor/flag-icons/4x3/", "/vendor/uplot/uPlot.min.css", "/vendor/card-icons/../uplot/uPlot.min.css", "/vendor/flag-font/LICENSE.md", "/vendor/flag-font/other.woff2"} {
		if got := b.get(other, name); got.status != http.StatusNotFound {
			t.Errorf("mismatch %s: %d, want 404", name, got.status)
		}
	}
}
