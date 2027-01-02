package panelproto

import (
	"io/fs"
	"net/url"
	"path"
	"strings"

	"404-probe/web"
)

const agentPrefix = "/api/v1/web/agents/"

// CleanPath accepts a request path only in the form it was written: nothing
// that a later decoding or cleaning step could read as a different path.
func CleanPath(u *url.URL) (string, bool) {
	escaped, decoded := strings.ToLower(u.EscapedPath()), u.Path
	if !strings.HasPrefix(decoded, "/") || strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") ||
		strings.Contains(escaped, "%2e") || strings.Contains(escaped, "%25") || strings.ContainsAny(decoded, "\\\x00%") {
		return "", false
	}
	for _, r := range decoded {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	clean := path.Clean(decoded)
	if decoded != clean && decoded != clean+"/" {
		return "", false
	}
	return decoded, true
}

var pages = map[string]bool{"/": true, "/index.html": true, "/history.html": true, "/jobs.html": true, "/schedules.html": true, "/settings.html": true}

// Page is one of the program's own HTML pages.
func Page(p string) bool { return pages[p] }

// Open is a static file served without a session.
func Open(p string) bool {
	return p == "/style.css" || p == "/skin.css" || p == "/theme.js" || p == "/sw.js" || p == "/favicon.ico" || HomeScreenAsset(p)
}

// HomeScreenAsset is the exact set of public install metadata and icons.
func HomeScreenAsset(p string) bool {
	switch p {
	case "/manifest.webmanifest", "/icons/icon-180.png", "/icons/icon-192.png", "/icons/icon-512.png":
		return true
	default:
		return false
	}
}

// StaticPath identifies fixed asset paths outside /assets/: flags, system
// icons, score stamps, the country flag font and the tablet skies.
func StaticPath(p string) bool {
	if p == "/score-stamps.svg" || p == "/vendor/flag-font/TwemojiCountryFlags.woff2" ||
		p == "/sky/day.webp" || p == "/sky/night.webp" {
		return true
	}
	if !strings.HasSuffix(p, ".svg") {
		return false
	}
	if rest, ok := strings.CutPrefix(p, "/vendor/flag-icons/"); ok {
		return rest != "" && !strings.HasSuffix(rest, "/")
	}
	if rest, ok := strings.CutPrefix(p, "/vendor/card-icons/"); ok {
		return rest != "" && !strings.HasSuffix(rest, "/")
	}
	return false
}

// Static reports whether this build holds the asset at the given fixed path.
func Static(p string) bool {
	if !StaticPath(p) {
		return false
	}
	info, err := fs.Stat(web.Files, "static"+p)
	return err == nil && !info.IsDir()
}

// Web is the whole of what the panel address serves. Anything else is 404 there.
func Web(p string) bool {
	return Page(p) || Open(p) || Static(p) || p == "/login" || p == "/logout" ||
		strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/api/v1/web/")
}

func hex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Kind of a read the panel keeps.
type Kind int

const (
	NotKept Kind = iota
	Dashboard
	Detail
	Card
)

// Read names a kept read: Key is its canonical path with query.
type Read struct {
	Kind  Kind
	Key   string
	Agent string // empty for the dashboard
}

// Kept classifies a GET path and query.
func Kept(p, rawQuery string) (Read, bool) {
	if p == "/api/v1/web/dashboard" && rawQuery == "" {
		return Read{Kind: Dashboard, Key: p}, true
	}
	rest, ok := strings.CutPrefix(p, agentPrefix)
	if !ok {
		return Read{}, false
	}
	id, suffix, nested := strings.Cut(rest, "/")
	if !hex32(id) {
		return Read{}, false
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return Read{}, false
	}
	one := func(name string) string {
		if len(q[name]) != 1 {
			return ""
		}
		return q[name][0]
	}
	if !nested {
		return Read{Kind: Detail, Key: p, Agent: id}, rawQuery == ""
	}
	valid := false
	switch suffix {
	case "resources/history":
		valid = len(q) == 1 && one("hours") == "24"
	case "network-quality/v3/history":
		valid = len(q) == 2 && hex32(one("target_id")) && one("view") == "1day"
	case "network-quality/v4/config":
		valid = rawQuery == ""
	case "network-quality/v5/card":
		valid = len(q) == 1 && (one("family") == "ipv4" || one("family") == "ipv6")
	}
	if !valid {
		return Read{}, false
	}
	key := p
	if len(q) > 0 {
		key += "?" + q.Encode()
	}
	return Read{Kind: Card, Key: key, Agent: id}, true
}

// Batch limits, the same as the Server's GET /api/v1/web/batch.
const (
	BatchPath       = "/api/v1/web/batch"
	BatchLimit      = 40
	BatchQueryLimit = 8192
)

// BatchReads parses the query of a batch read; every entry must be a card read.
func BatchReads(rawQuery string) ([]Read, bool) {
	if len(rawQuery) > BatchQueryLimit {
		return nil, false
	}
	q, err := url.ParseQuery(rawQuery)
	entries := q["p"]
	if err != nil || len(q) != 1 || len(entries) == 0 || len(entries) > BatchLimit {
		return nil, false
	}
	reads := make([]Read, len(entries))
	for i, entry := range entries {
		u, err := url.ParseRequestURI(entry)
		if err != nil || u.IsAbs() || u.Host != "" || u.ForceQuery || strings.Contains(entry, "#") || u.EscapedPath() != u.Path {
			return nil, false
		}
		read, ok := Kept(u.Path, u.RawQuery)
		if !ok || read.Kind != Card {
			return nil, false
		}
		reads[i] = read
	}
	return reads, true
}
