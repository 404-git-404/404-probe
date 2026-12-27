// Package nearbytest is a Cloudflare API that lives in memory, for tests of the
// nearby commands. It knows only what those commands use.
package nearbytest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Names of the account the fake holds.
const (
	Token     = "test-token-0123456789abcdefghij"
	ZoneName  = "example.com"
	ZoneID    = "zone0000000000000000000000000001"
	AccountID = "acct0000000000000000000000000001"
	ExistingID = "11111111-2222-3333-4444-555555555555"
	AgentHost = "agent.example.com"
	APIPrefix = "/client/v4"
)

// TunnelToken is what a connector runs with: it names its tunnel.
func TunnelToken(id string) string {
	data, _ := json.Marshal(map[string]string{"a": AccountID, "t": id, "s": "c2VjcmV0"})
	return base64.StdEncoding.EncodeToString(data)
}

type Tunnel struct {
	ID     string
	Name   string
	Source string
	Config map[string]any
}

type Record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
	TTL     int    `json:"ttl"`
}

type Binding struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}

type Worker struct {
	Script   string
	Bindings []Binding
	Hidden   bool
}

// Var is the value of a binding.
func (w Worker) Var(name string) string {
	for _, b := range w.Bindings {
		if b.Name == name {
			return b.Text
		}
	}
	return ""
}

type Route struct {
	ID       string `json:"id"`
	Pattern  string `json:"pattern"`
	Script   string `json:"script"`
	FailOpen *bool  `json:"request_limit_fail_open,omitempty"`
}

// Fault is what goes wrong with one request.
type Fault struct {
	Status  int // answered instead; 0 means no fault
	Code    int
	Message string
	Applied bool // the change is made all the same, as after a lost reply
}

// Cloudflare is one account with one zone.
type Cloudflare struct {
	mu      sync.Mutex
	Tunnels map[string]*Tunnel
	Records map[string]*Record
	Workers map[string]*Worker
	Routes  map[string]*Route

	// Denied permissions: "tunnel", "workers", "dns", "routes", "zone".
	Denied map[string]bool
	// FailOpen: "keep" stores the setting, "ignore" drops it, "reject" refuses it.
	FailOpen string
	// Fault is asked about every request; changes counts them from 1.
	Fault func(method, path string, change int) Fault
	// After runs after a request has been served, outside the lock.
	After func(method, path string)

	next    int
	changes int
	Log     []string
}

// New holds the tunnel that already carries the panel and the Agents, its DNS
// record and somebody else's Worker.
func New() *Cloudflare {
	c := &Cloudflare{Tunnels: map[string]*Tunnel{}, Records: map[string]*Record{}, Workers: map[string]*Worker{},
		Routes: map[string]*Route{}, Denied: map[string]bool{}, FailOpen: "keep"}
	c.Tunnels[ExistingID] = &Tunnel{ID: ExistingID, Name: "panel-production", Source: "cloudflare", Config: decode(`{
		"ingress": [
			{"hostname": "other.example.com", "service": "http://127.0.0.1:9000"},
			{"hostname": "agent.example.com", "service": "http://127.0.0.1:8080", "originRequest": {"connectTimeout": 30, "noTLSVerify": false, "future": {"x": 1}}},
			{"service": "http_status:404"}
		],
		"warp-routing": {"enabled": false},
		"somethingNew": ["kept", 12345678901234567890]
	}`)}
	c.Records["r-agent"] = &Record{ID: "r-agent", Type: "CNAME", Name: AgentHost, Content: ExistingID + ".cfargotunnel.com", Proxied: true, TTL: 1}
	c.Workers["someone-elses"] = &Worker{Script: "export default {}", Bindings: []Binding{{Type: "plain_text", Name: "A", Text: "b"}}}
	c.Routes["route-other"] = &Route{ID: "route-other", Pattern: "shop.example.com/*", Script: "someone-elses"}
	return c
}

func decode(text string) map[string]any {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		panic(err)
	}
	return value
}

// Lock guards the maps while a test reads or changes them.
func (c *Cloudflare) Lock()   { c.mu.Lock() }
func (c *Cloudflare) Unlock() { c.mu.Unlock() }

// Changes is how many changing requests were made.
func (c *Cloudflare) Changes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changes
}

// Snapshot is everything in the account, without ids of new things, to compare
// what a run left behind.
func (c *Cloudflare) Snapshot() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var lines []string
	add := func(kind string, value any) {
		data, _ := json.Marshal(value)
		lines = append(lines, kind+" "+string(data))
	}
	for _, t := range c.Tunnels {
		add("tunnel", t)
	}
	for _, r := range c.Records {
		add("record", r)
	}
	for name, w := range c.Workers {
		add("worker "+name, w)
	}
	for _, r := range c.Routes {
		add("route", r)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func (c *Cloudflare) id(kind string) string {
	c.next++
	return fmt.Sprintf("%s-%04d", kind, c.next)
}

func reply(w http.ResponseWriter, status int, result any, info map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"success": status < 300, "errors": []any{}, "result": result}
	if info != nil {
		body["result_info"] = info
	}
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "result": nil,
		"errors": []any{map[string]any{"code": code, "message": message}}})
}

type discard struct{ header http.Header }

func (d discard) Header() http.Header         { return d.header }
func (d discard) Write(p []byte) (int, error) { return len(p), nil }
func (d discard) WriteHeader(int)             {}

func (c *Cloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, APIPrefix)
	if after := c.After; after != nil {
		defer after(r.Method, path)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+Token {
		refuse(w, http.StatusUnauthorized, 1000, "Invalid API Token")
		return
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet {
		c.changes++
	}
	c.Log = append(c.Log, r.Method+" "+path)
	if c.Fault != nil {
		change := 0
		if r.Method != http.MethodGet {
			change = c.changes
		}
		if fault := c.Fault(r.Method, path, change); fault.Status != 0 {
			if fault.Applied {
				c.serve(discard{http.Header{}}, r, path, body)
			}
			refuse(w, fault.Status, fault.Code, fault.Message)
			return
		}
	}
	c.serve(w, r, path, body)
}

func (c *Cloudflare) serve(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	query := r.URL.Query()
	allowed := func(permission string) bool {
		if c.Denied[permission] {
			refuse(w, http.StatusForbidden, 10000, "Authentication error")
			return false
		}
		return true
	}
	missing := func() { refuse(w, http.StatusNotFound, 7003, "not found") }
	one := map[string]any{"page": 1, "total_pages": 1}
	switch {
	case parts[0] == "zones" && len(parts) == 1:
		if !allowed("zone") {
			return
		}
		zones := []any{}
		if query.Get("name") == ZoneName {
			zones = append(zones, map[string]any{"id": ZoneID, "name": ZoneName, "account": map[string]any{"id": AccountID, "name": "test"}})
		}
		reply(w, 200, zones, one)
	case parts[0] == "zones" && len(parts) >= 3 && parts[1] == ZoneID && parts[2] == "dns_records":
		if !allowed("dns") {
			return
		}
		c.dns(w, r.Method, parts[3:], query, body, missing)
	case parts[0] == "zones" && len(parts) >= 4 && parts[1] == ZoneID && parts[2] == "workers" && parts[3] == "routes":
		if !allowed("routes") {
			return
		}
		c.routes(w, r.Method, parts[4:], body, missing)
	case parts[0] == "accounts" && len(parts) >= 3 && parts[1] == AccountID && parts[2] == "cfd_tunnel":
		if !allowed("tunnel") {
			return
		}
		c.tunnels(w, r.Method, parts[3:], query, body, missing)
	case parts[0] == "accounts" && len(parts) >= 5 && parts[1] == AccountID && parts[2] == "workers" && parts[3] == "scripts":
		if !allowed("workers") {
			return
		}
		c.workers(w, r, parts[4:], body, missing)
	default:
		missing()
	}
}

func (c *Cloudflare) dns(w http.ResponseWriter, method string, rest []string, query url.Values, body []byte, missing func()) {
	switch {
	case method == http.MethodGet && len(rest) == 0:
		found := []*Record{}
		for _, record := range c.Records {
			if name := query.Get("name.exact"); name == "" || strings.EqualFold(record.Name, name) {
				found = append(found, record)
			}
		}
		sort.Slice(found, func(i, j int) bool { return found[i].ID < found[j].ID })
		reply(w, 200, found, map[string]any{"page": 1, "total_pages": 1})
	case method == http.MethodPost && len(rest) == 0:
		var record Record
		_ = json.Unmarshal(body, &record)
		for _, old := range c.Records {
			if strings.EqualFold(old.Name, record.Name) {
				refuse(w, 400, 81053, "An A, AAAA, or CNAME record with that host already exists.")
				return
			}
		}
		record.ID = c.id("record")
		c.Records[record.ID] = &record
		reply(w, 200, record, nil)
	case len(rest) == 1 && c.Records[rest[0]] != nil && method == http.MethodPut:
		record := Record{}
		_ = json.Unmarshal(body, &record)
		record.ID = rest[0]
		c.Records[rest[0]] = &record
		reply(w, 200, record, nil)
	case len(rest) == 1 && c.Records[rest[0]] != nil && method == http.MethodDelete:
		delete(c.Records, rest[0])
		reply(w, 200, map[string]any{"id": rest[0]}, nil)
	default:
		missing()
	}
}

func (c *Cloudflare) routes(w http.ResponseWriter, method string, rest []string, body []byte, missing func()) {
	var route Route
	_ = json.Unmarshal(body, &route)
	if route.FailOpen != nil && c.FailOpen == "reject" {
		refuse(w, 400, 10026, "unknown field request_limit_fail_open")
		return
	}
	if c.FailOpen == "ignore" {
		closed := false
		route.FailOpen = &closed
	}
	switch {
	case method == http.MethodGet && len(rest) == 0:
		found := []*Route{}
		for _, r := range c.Routes {
			found = append(found, r)
		}
		sort.Slice(found, func(i, j int) bool { return found[i].ID < found[j].ID })
		reply(w, 200, found, nil)
	case method == http.MethodPost && len(rest) == 0:
		for _, old := range c.Routes {
			if old.Pattern == route.Pattern {
				refuse(w, 409, 10020, "A route with the same pattern already exists.")
				return
			}
		}
		if c.Workers[route.Script] == nil {
			refuse(w, 400, 10007, "script not found")
			return
		}
		route.ID = c.id("route")
		c.Routes[route.ID] = &route
		reply(w, 200, route, nil)
	case len(rest) == 1 && c.Routes[rest[0]] != nil && method == http.MethodPut:
		route.ID = rest[0]
		c.Routes[rest[0]] = &route
		reply(w, 200, route, nil)
	case len(rest) == 1 && c.Routes[rest[0]] != nil && method == http.MethodDelete:
		delete(c.Routes, rest[0])
		reply(w, 200, map[string]any{"id": rest[0]}, nil)
	default:
		missing()
	}
}

func (c *Cloudflare) tunnels(w http.ResponseWriter, method string, rest []string, query url.Values, body []byte, missing func()) {
	switch {
	case method == http.MethodGet && len(rest) == 0:
		found := []any{}
		for _, t := range c.Tunnels {
			if name := query.Get("name"); name == "" || t.Name == name {
				found = append(found, map[string]any{"id": t.ID, "name": t.Name})
			}
		}
		reply(w, 200, found, map[string]any{"page": 1, "total_pages": 1})
	case method == http.MethodPost && len(rest) == 0:
		var request struct {
			Name      string `json:"name"`
			ConfigSrc string `json:"config_src"`
		}
		_ = json.Unmarshal(body, &request)
		for _, t := range c.Tunnels {
			if t.Name == request.Name {
				refuse(w, 409, 1013, "You already have a tunnel with this name.")
				return
			}
		}
		id := c.id("tunnel")
		c.Tunnels[id] = &Tunnel{ID: id, Name: request.Name, Source: request.ConfigSrc}
		reply(w, 200, map[string]any{"id": id, "name": request.Name}, nil)
	case len(rest) >= 1 && c.Tunnels[rest[0]] == nil:
		missing()
	case len(rest) == 1 && method == http.MethodDelete:
		delete(c.Tunnels, rest[0])
		reply(w, 200, map[string]any{"id": rest[0]}, nil)
	case len(rest) == 2 && rest[1] == "connections" && method == http.MethodDelete:
		reply(w, 200, nil, nil)
	case len(rest) == 2 && rest[1] == "token" && method == http.MethodGet:
		reply(w, 200, TunnelToken(rest[0]), nil)
	case len(rest) == 2 && rest[1] == "configurations" && method == http.MethodGet:
		t := c.Tunnels[rest[0]]
		reply(w, 200, map[string]any{"tunnel_id": t.ID, "source": t.Source, "config": t.Config, "version": 1}, nil)
	case len(rest) == 2 && rest[1] == "configurations" && method == http.MethodPut:
		var request struct {
			Config json.RawMessage `json:"config"`
		}
		_ = json.Unmarshal(body, &request)
		c.Tunnels[rest[0]].Config = decode(string(request.Config))
		reply(w, 200, nil, nil)
	default:
		missing()
	}
}

func (c *Cloudflare) workers(w http.ResponseWriter, r *http.Request, rest []string, body []byte, missing func()) {
	name := rest[0]
	switch {
	case len(rest) == 1 && r.Method == http.MethodPut:
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			refuse(w, 400, 10021, "bad content type")
			return
		}
		reader := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
		var metadata struct {
			MainModule string    `json:"main_module"`
			Bindings   []Binding `json:"bindings"`
		}
		modules := map[string]string{}
		for {
			part, err := reader.NextPart()
			if err != nil {
				break
			}
			data, _ := io.ReadAll(part)
			if part.FormName() == "metadata" {
				_ = json.Unmarshal(data, &metadata)
			} else if part.Header.Get("Content-Type") == "application/javascript+module" {
				modules[part.FormName()] = string(data)
			}
		}
		if modules[metadata.MainModule] == "" {
			refuse(w, 400, 10021, "main module missing")
			return
		}
		hidden := c.Workers[name] != nil && c.Workers[name].Hidden
		c.Workers[name] = &Worker{Script: modules[metadata.MainModule], Bindings: metadata.Bindings, Hidden: hidden}
		reply(w, 200, map[string]any{"id": name}, nil)
	case c.Workers[name] == nil:
		refuse(w, 404, 10007, "This Worker does not exist on your account.")
	case len(rest) == 2 && rest[1] == "settings" && r.Method == http.MethodGet:
		bindings := []Binding{}
		for _, b := range c.Workers[name].Bindings {
			if b.Type == "secret_text" {
				b.Text = ""
			}
			bindings = append(bindings, b)
		}
		reply(w, 200, map[string]any{"bindings": bindings}, nil)
	case len(rest) == 2 && rest[1] == "subdomain" && r.Method == http.MethodPost:
		var request struct {
			Enabled  bool `json:"enabled"`
			Previews bool `json:"previews_enabled"`
		}
		_ = json.Unmarshal(body, &request)
		c.Workers[name].Hidden = !request.Enabled && !request.Previews
		reply(w, 200, request, nil)
	case len(rest) == 1 && r.Method == http.MethodDelete:
		delete(c.Workers, name)
		reply(w, 200, nil, nil)
	default:
		missing()
	}
}
