package panel_test

// The batched card read through a panel program, held against the Server's own.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

const agentBase = "/api/v1/web/agents/" + agentA

type batchEntry struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func batchURL(paths ...string) string {
	return panelproto.BatchPath + "?" + url.Values{"p": paths}.Encode()
}

func (b *browser) batch(n *node, query string) (answer, []batchEntry) {
	b.t.Helper()
	got := b.get(n, query)
	var entries []batchEntry
	if got.status == http.StatusOK {
		if err := json.Unmarshal(got.body, &entries); err != nil {
			b.t.Fatalf("batch answer: %v %s", err, got.body)
		}
	}
	return got, entries
}

// direct is a browser logged in on the Server itself, past every panel program.
func (c *cluster) direct() (*browser, *node) {
	b := c.browser()
	b.origin = c.server.URL
	n := &node{server: c.server}
	b.mustLogin(n)
	return b, n
}

// batched records the paths of every batch a panel program sends the Server.
type batched struct {
	mu    sync.Mutex
	lists [][]string
	done  atomic.Int32 // batches the Server has answered
}

func (s *batched) hook(before func(*http.Request)) intercept {
	return func(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
		if r.URL.Path != panelproto.BatchPath || !panelproto.Signed(r) {
			return false
		}
		s.mu.Lock()
		s.lists = append(s.lists, r.URL.Query()["p"])
		s.mu.Unlock()
		if before != nil {
			before(r)
		}
		next.ServeHTTP(w, r)
		s.done.Add(1)
		return true
	}
}

func (s *batched) all() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lists)
}

// qualityTarget gives agentA one configured target and returns its ID. The
// device reports once first: the history of one that never has is unavailable.
func (c *cluster) qualityTarget() string {
	c.t.Helper()
	ctx, now := context.Background(), time.Now()
	report := protocol.Report{AgentID: agentA, Epoch: 1, SessionID: "session", Sequence: 1, CollectedAt: now.UnixMilli(), Hostname: "host", OS: "linux", Arch: "amd64", BootID: "boot", Uptime: 1, CPUPercent: 1, Load1: 1, Load5: 1, Load15: 1, RAMUsed: 1, RAMTotal: 2, RAMPercent: 50, DiskUsed: 1, DiskTotal: 2, DiskPercent: 50, RXBytes: 100, TXBytes: 200}
	if _, ok, reason, err := c.store.ProcessReport(ctx, agentA, report, now); err != nil || !ok {
		c.t.Fatal("report", ok, reason, err)
	}
	current, err := c.store.GetQualityConfigV4(ctx, agentA, now)
	if err != nil {
		c.t.Fatal(err)
	}
	library, err := c.store.CreateNetworkTarget(ctx, storage.NetworkTargetFields{Region: "R", ISP: "I", Host: "example.com", Port: 443})
	if err != nil {
		c.t.Fatal(err)
	}
	var slots []protocol.QualityV4Slot
	for i, slot := range protocol.QualitySlotOrder() {
		row := protocol.QualityV4Slot{Slot: slot, Kind: "custom", SlotEnabled: true, IPv4TCP: true}
		if i == 0 {
			row.Region, row.ISP, row.Host, row.Port, row.LibraryID = "R", "I", "example.com", 443, library.ID
		}
		slots = append(slots, row)
	}
	saved, err := c.store.SaveQualityConfigV4(ctx, agentA, protocol.QualityV4SaveRequest{ExpectedRevision: current.SettingsRevision, IntervalMS: 30000, Slots: slots}, now)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, lane := range saved.Lanes {
		if lane.TargetID != nil {
			return *lane.TargetID
		}
	}
	c.t.Fatal("no configured target")
	return ""
}

// The panel address and the Server accept the same paths, the same number of
// them and the same length of query, and answer every entry alike.
func TestBatchMatchesTheServer(t *testing.T) {
	c := newCluster(t)
	target := c.qualityTarget()
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	d, server := c.direct()

	history := func(id, target string) string {
		return "/api/v1/web/agents/" + id + "/network-quality/v3/history?target_id=" + target + "&view=1day"
	}
	unknown := strings.Repeat("9", 32)
	accepted := []string{
		card, "/api/v1/web/agents/" + agentB + "/resources/history?hours=24",
		history(agentA, target), history(agentA, unknown), history(agentB, target),
		agentBase + "/network-quality/v4/config",
		agentBase + "/network-quality/v5/card?family=ipv4", agentBase + "/network-quality/v5/card?family=ipv6",
		"/api/v1/web/agents/" + unknown + "/resources/history?hours=24",
		card, // the same read twice
	}
	// One clock for both reads, so that equal answers are equal bytes.
	at := time.Now()
	frozen := func() time.Time { return at }
	c.clock.Store(&frozen)
	_, direct := d.batch(server, batchURL(accepted...))
	_, near := b.batch(a, batchURL(accepted...))
	c.clock.Store(nil)
	if len(direct) != len(accepted) || len(near) != len(accepted) {
		t.Fatalf("entries: direct %d, panel %d", len(direct), len(near))
	}
	statuses := make([]int, len(accepted))
	for i, path := range accepted {
		statuses[i] = direct[i].Status
		var want, got any
		if json.Unmarshal(direct[i].Body, &want) != nil || json.Unmarshal(near[i].Body, &got) != nil {
			t.Fatalf("%s: %s / %s", path, direct[i].Body, near[i].Body)
		}
		if near[i].Status != direct[i].Status || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: panel %d %s, Server %d %s", path, near[i].Status, near[i].Body, direct[i].Status, direct[i].Body)
		}
	}
	// All four kinds of read answer with data, so the comparison is not one of errors alone.
	for _, i := range []int{0, 1, 2, 5, 6, 9} {
		if statuses[i] != http.StatusOK {
			t.Fatalf("expected real answers: %v", statuses)
		}
	}
	if statuses[8] != http.StatusNotFound {
		t.Fatalf("unknown device: %v", statuses)
	}

	forty := make([]string, 40)
	for i := range forty {
		forty[i] = history(agentA, fmt.Sprintf("%032x", i))
	}
	// Legal but wastefully encoded: forty paths beyond the length limit.
	long := panelproto.BatchPath + "?p=" + strings.Join(func() []string {
		encoded := make([]string, 40)
		for i, path := range forty {
			var out strings.Builder
			for _, r := range []byte(path) {
				fmt.Fprintf(&out, "%%%02X", r)
			}
			encoded[i] = out.String()
		}
		return encoded
	}(), "&p=")
	for name, tc := range map[string]struct {
		query  string
		status int
	}{
		"forty paths":     {batchURL(forty...), 200},
		"forty-one paths": {batchURL(append(slices.Clone(forty), card)...), 400},
		"query too long":  {long, 400},
		"no path":         {panelproto.BatchPath, 400},
		"another key":     {batchURL(card) + "&q=1", 400},
		"other hours":     {batchURL(agentBase + "/resources/history?hours=1"), 400},
		"other view":      {batchURL(agentBase + "/network-quality/v3/history?target_id=" + target + "&view=1week"), 400},
		"config query":    {batchURL(agentBase + "/network-quality/v4/config?x=1"), 400},
		"nested":          {batchURL(batchURL(card)), 400},
		"another read":    {batchURL(card, agentBase+"/system-update"), 400},
		"overview":        {batchURL("/api/v1/web/dashboard"), 400},
		"absolute":        {batchURL("https://example.test" + card), 400},
		"fragment":        {batchURL(card + "#x"), 400},
	} {
		if name == "query too long" && len(tc.query)-len(panelproto.BatchPath)-1 <= panelproto.BatchQueryLimit {
			t.Fatal("the long query is not long enough")
		}
		direct, near := d.get(server, tc.query), b.get(a, tc.query)
		if direct.status != tc.status || near.status != tc.status {
			t.Errorf("%s: Server %d, panel %d, want %d", name, direct.status, near.status, tc.status)
		}
	}
	// The panel is stricter about two values the pages never send and the
	// Server refuses as single entries anyway.
	for _, path := range []string{history(agentA, "1"), agentBase + "/network-quality/v5/card?family=ipv5"} {
		_, entries := d.batch(server, batchURL(path))
		if len(entries) != 1 || entries[0].Status != http.StatusBadRequest {
			t.Fatalf("%s on the Server: %+v", path, entries)
		}
		if got := b.get(a, batchURL(path)); got.status != http.StatusBadRequest {
			t.Fatalf("%s on the panel: %d", path, got.status)
		}
	}
}

// The Server refusing the whole batch reaches the browser as it is and leaves
// what is kept alone.
func TestBatchRefusedByTheServer(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	sent := &batched{}
	stale := func(r *http.Request) {
		created := time.UnixMilli(must(r.Header.Get(panelproto.HeaderCreated)))
		panelproto.Sign(r, c.config.PeerKey, panelproto.Identity{Role: r.Header.Get(panelproto.HeaderRole), Session: r.Header.Get(panelproto.HeaderSession),
			CSRF: r.Header.Get(panelproto.HeaderCSRF), Created: created, Credential: "ended"}, nil, time.Now())
	}
	c.hook(sent.hook(stale))
	config := agentBase + "/network-quality/v4/config"
	got := b.get(a, batchURL(card, config))
	if got.status != http.StatusUnauthorized || got.code() != "unauthorized" {
		t.Fatalf("refused batch: %d %s", got.status, got.body)
	}
	c.hook(sent.hook(nil))
	if _, entries := b.batch(a, batchURL(card, config)); len(entries) != 2 || entries[0].Status != 200 || entries[1].Status != 200 {
		t.Fatalf("after the refusal: %+v", entries)
	}
	if lists := sent.all(); len(lists) != 2 || len(lists[1]) != 2 {
		t.Fatalf("the refused entries were not asked for again: %v", lists)
	}
}

func must(millis string) int64 {
	var n int64
	_, _ = fmt.Sscan(millis, &n)
	return n
}

// slowHistory makes the Server's resource history outlast the batch's time
// limit, so that the Server itself answers that entry 503 retryable.
func (c *cluster) slowHistory() (stop func()) {
	slow := func() time.Time {
		callers := make([]uintptr, 32)
		frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
		for {
			frame, more := frames.Next()
			if strings.HasSuffix(frame.Function, ".handleResourceHistory") {
				time.Sleep(9 * time.Second)
				break
			}
			if !more {
				break
			}
		}
		return time.Now()
	}
	c.clock.Store(&slow)
	return func() { c.clock.Store(nil) }
}

// An entry the Server could not read in time is neither kept nor written over
// an answer the panel already has.
func TestBatchEntryOutOfTimeIsNotKept(t *testing.T) {
	c := newCluster(t)
	var offset atomic.Int64
	a := c.panel("la", noRefresh, func(o *panel.Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	})
	b := c.browser()
	b.mustLogin(a)
	sent := &batched{}
	c.hook(sent.hook(nil))
	config := agentBase + "/network-quality/v4/config"
	query := batchURL(card, config)

	stop := c.slowHistory()
	_, entries := b.batch(a, query)
	stop()
	if len(entries) != 2 || entries[0].Status != http.StatusServiceUnavailable || !strings.Contains(string(entries[0].Body), `"code":"retryable"`) || entries[1].Status != 200 {
		t.Fatalf("slow entry: %+v", entries)
	}
	b.get(a, "/") // from here on what is kept may be given at once
	_, entries = b.batch(a, query)
	if len(entries) != 2 || entries[0].Status != 200 || entries[1].Status != 200 {
		t.Fatalf("read again: %+v", entries)
	}
	if lists := sent.all(); len(lists) != 2 || !slices.Equal(lists[1], []string{card}) {
		t.Fatalf("only the unread entry should be asked for again: %v", lists)
	}
	kept := string(entries[0].Body)

	// Old enough to be refreshed behind the browser's back, and that refresh
	// runs out of time.
	offset.Store(int64(6 * time.Second))
	b.get(a, "/")
	stop = c.slowHistory()
	answered := sent.done.Load()
	_, entries = b.batch(a, query)
	if len(entries) != 2 || entries[0].Status != 200 || string(entries[0].Body) != kept {
		t.Fatalf("kept entry: %+v", entries)
	}
	deadline := time.Now().Add(20 * time.Second)
	for sent.done.Load() == answered {
		if time.Now().After(deadline) {
			t.Fatal("no refresh")
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond) // the panel takes the answer in
	stop()
	c.cut()
	eventually(t, "lost", func() bool { upstream, _, _ := b.panelState(a); return upstream == "lost" })
	_, entries = b.batch(a, query)
	if len(entries) != 2 || entries[0].Status != 200 || string(entries[0].Body) != kept {
		t.Fatalf("after the refresh that ran out of time: %+v", entries)
	}
}

// Forty histories of a full day are tens of megabytes. The limit on one answer
// must not turn a batch of them into forty failures.
func TestBatchCarriesAFullBatchOfLargeAnswers(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	// Each entry the size of the largest history the Server gives.
	large := json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)
	c.hook(func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
		if r.URL.Path != panelproto.BatchPath || !panelproto.Signed(r) {
			return false
		}
		entries := make([]batchEntry, len(r.URL.Query()["p"]))
		for i := range entries {
			entries[i] = batchEntry{http.StatusOK, large}
		}
		w.Header().Set(panelproto.HeaderServer, "1")
		_ = json.NewEncoder(w).Encode(entries)
		return true
	})
	paths := make([]string, panelproto.BatchLimit)
	for i := range paths {
		paths[i] = fmt.Sprintf("/api/v1/web/agents/%032x/resources/history?hours=24", i+1)
	}
	got, entries := b.batch(a, batchURL(paths...))
	if got.status != http.StatusOK || len(entries) != len(paths) {
		t.Fatalf("batch: %d, %d entries", got.status, len(entries))
	}
	for i, entry := range entries {
		if entry.Status != http.StatusOK || len(entry.Body) != len(large) {
			t.Fatalf("entry %d: %d, %d bytes", i, entry.Status, len(entry.Body))
		}
	}
}

// Thirty devices have well over 64 MiB of histories as the Server writes them.
// All of them must still be in hand when the Server on duty is gone.
func TestKeepsEveryLargeHistoryForWhenTheServerIsGone(t *testing.T) {
	c := newCluster(t)
	a := c.panel("la", noRefresh)
	b := c.browser()
	b.mustLogin(a)
	large := json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)
	c.hook(func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
		if r.URL.Path != panelproto.BatchPath || !panelproto.Signed(r) {
			return false
		}
		entries := make([]batchEntry, len(r.URL.Query()["p"]))
		for i := range entries {
			entries[i] = batchEntry{http.StatusOK, large}
		}
		w.Header().Set(panelproto.HeaderServer, "1")
		_ = json.NewEncoder(w).Encode(entries)
		return true
	})
	var queries []string
	for group := range 3 {
		paths := make([]string, panelproto.BatchLimit)
		for i := range paths {
			paths[i] = fmt.Sprintf("/api/v1/web/agents/%032x/resources/history?hours=24", group*panelproto.BatchLimit+i+1)
		}
		queries = append(queries, batchURL(paths...))
		b.batch(a, queries[group])
	}
	c.cut()
	eventually(t, "lost", func() bool { upstream, _, _ := b.panelState(a); return upstream == "lost" })
	for group, query := range queries {
		_, entries := b.batch(a, query)
		if len(entries) != panelproto.BatchLimit {
			t.Fatalf("batch %d: %d entries", group, len(entries))
		}
		for i, entry := range entries {
			if entry.Status != http.StatusOK || len(entry.Body) != len(large) {
				t.Fatalf("batch %d entry %d after the Server is gone: %d, %d bytes", group, i, entry.Status, len(entry.Body))
			}
		}
	}
}
