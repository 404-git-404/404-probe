package panel

// Kept reads: the overview, device details and card graphs.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"sync"
	"time"

	"404-probe/internal/panelproto"
)

const (
	backgroundReads = 4
	watchedFor      = 10 * time.Minute
	softAge         = 5 * time.Second
)

// load runs the upstream read of a flight this caller owns.
func (p *Program) load(f *flight, identity panelproto.Identity) {
	previous, had := p.cache.get(f.read)
	status, body := p.fetch(f.read.Key, identity)
	p.cache.finish(f, status, body)
	if status == http.StatusOK && had && f.read.Kind == panelproto.Detail && detailChanged(previous.body, body) {
		// Unless a change event has already told them, the pages learn here.
		if current, ok := p.cache.get(f.read); ok && current.valid {
			p.agentChanged(current.body)
		}
	}
	if status == http.StatusOK && f.read.Kind == panelproto.Dashboard {
		p.publishStatus()
	}
}

// refresh fetches a read again behind the browser's back.
func (p *Program) refresh(read panelproto.Read, identity panelproto.Identity) {
	f, owner := p.cache.join(read, identity.Session)
	if owner {
		p.spawn(func() { p.load(f, identity) })
	}
}

// obtain reads from the Server on duty, sharing an identical read on its way.
// status 0 means no Server answered.
func (p *Program) obtain(ctx context.Context, read panelproto.Read, identity panelproto.Identity) (int, []byte) {
	for range 3 {
		f, owner := p.cache.join(read, identity.Session)
		if owner {
			p.load(f, identity)
		} else {
			select {
			case <-f.done:
			case <-ctx.Done():
				return 0, nil
			}
			// Another session's refusal says nothing about this one.
			if (f.status == http.StatusUnauthorized || f.status == http.StatusForbidden) && f.session != identity.Session {
				continue
			}
		}
		return f.status, f.body
	}
	return 0, nil
}

// fromHand reports whether a kept result may be given without asking first.
func (p *Program) fromHand(read panelproto.Read, sessionID string) (kept, bool) {
	entry, ok := p.cache.get(read)
	mode := p.mode()
	switch {
	case !ok:
		return kept{}, false
	case mode == modeLost:
		return entry, true
	case mode != modeRemote || !entry.valid:
		return kept{}, false
	}
	if read.Kind == panelproto.Detail && p.o.Now().Sub(entry.fetched) <= p.o.DetailFresh {
		return entry, true
	}
	p.mu.Lock()
	page := p.pageAt[sessionID]
	p.mu.Unlock()
	return entry, p.o.Now().Sub(page) <= p.o.PageWindow
}

func (p *Program) serveKept(w http.ResponseWriter, r *http.Request, s *session, read panelproto.Read) {
	p.cache.asked(read)
	identity := p.identity(s)
	freshDashboard := read.Kind == panelproto.Dashboard && r.Header.Get("X-404-Probe-Dashboard-Fresh") == "1"
	if freshDashboard && p.mode() == modeLost {
		writeLost(w, false)
		return
	}
	if entry, ok := p.fromHand(read, s.ID); ok && !freshDashboard {
		if p.o.Now().Sub(entry.fetched) >= softAge && p.mode() != modeLost {
			p.refresh(read, identity)
		}
		p.writeKept(w, r, read, entry)
		return
	}
	status, body := p.obtain(r.Context(), read, identity)
	if status == 0 {
		// Not answered. What is kept may be given only once the channel is down.
		if entry, ok := p.cache.get(read); ok && p.mode() == modeLost && !freshDashboard {
			p.writeKept(w, r, read, entry)
			return
		}
		writeLost(w, false)
		return
	}
	if status == http.StatusOK {
		p.writeKept(w, r, read, kept{body: body, fetched: p.o.Now()})
		return
	}
	writeBody(w, r, status, body)
}

func (p *Program) writeKept(w http.ResponseWriter, r *http.Request, read panelproto.Read, entry kept) {
	body := entry.body
	switch read.Kind {
	case panelproto.Dashboard:
		body = advanceClock(body, p.o.Now().Sub(entry.fetched))
		body = p.cache.overlayDashboard(body)
	case panelproto.Detail:
		body = p.cache.overlayDetail(read.Agent, body)
	}
	writeBody(w, r, http.StatusOK, body)
}

// advanceClock moves server_now forward by the time the overview was kept, so
// the page's clock does not run slow.
func advanceClock(body []byte, age time.Duration) []byte {
	if age < time.Millisecond {
		return body
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return body
	}
	now, err := strconv.ParseInt(string(fields["server_now"]), 10, 64)
	if err != nil {
		return body
	}
	fields["server_now"] = strconv.AppendInt(nil, now+age.Milliseconds(), 10)
	out, err := json.Marshal(fields)
	if err != nil {
		return body
	}
	return out
}

// Parts of a device detail that move on their own; live events carry them.
var volatileFields = []string{"state", "last_seen", "summary_version", "traffic", "usage_24h", "online"}

// Times of answering and collecting, and the usage counted against a plan: at
// any depth they move with every report without the device having changed.
var movingFields = []string{"server_now", "updated_at", "checked_at", "collected_at", "cycle_rx_bytes", "cycle_tx_bytes", "usage_bytes"}

func dropMoving(value any) {
	switch value := value.(type) {
	case map[string]any:
		for _, name := range movingFields {
			delete(value, name)
		}
		for _, inner := range value {
			dropMoving(inner)
		}
	case []any:
		for _, inner := range value {
			dropMoving(inner)
		}
	}
}

func detailChanged(before, after []byte) bool {
	if bytes.Equal(before, after) {
		return false
	}
	var a, b map[string]any
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil {
		return true
	}
	for _, name := range volatileFields {
		delete(a, name)
		delete(b, name)
	}
	dropMoving(a)
	dropMoving(b)
	return !reflect.DeepEqual(a, b)
}

// batchResult is one entry of the Server's batch answer.
type batchResult struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// serveBatch answers each entry from hand or from the Server, asking for all
// the missing ones at once.
func (p *Program) serveBatch(w http.ResponseWriter, r *http.Request, s *session) {
	reads, ok := panelproto.BatchReads(r.URL.RawQuery)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_query", "invalid batch query")
		return
	}
	identity := p.identity(s)
	results := make([]batchResult, len(reads))
	owned := map[string]*flight{}
	shared := map[int]*flight{}
	var missing []panelproto.Read
	for i, read := range reads {
		p.cache.asked(read)
		if entry, ok := p.fromHand(read, s.ID); ok {
			results[i] = batchResult{http.StatusOK, entry.body}
			if p.o.Now().Sub(entry.fetched) >= softAge && p.mode() != modeLost {
				if f, owner := p.cache.join(read, s.ID); owner {
					missing, owned[read.Key] = append(missing, read), f
				}
			}
			continue
		}
		if f := owned[read.Key]; f != nil {
			shared[i] = f
			continue
		}
		f, owner := p.cache.join(read, s.ID)
		shared[i] = f
		if owner {
			missing, owned[read.Key] = append(missing, read), f
		}
	}
	whole := 0
	var wholeBody []byte
	// Entries only being refreshed do not keep the browser waiting.
	waiting := false
	for _, f := range shared {
		if owned[f.read.Key] == f {
			waiting = true
		}
	}
	if len(missing) > 0 {
		run := func() { whole, wholeBody = p.loadBatch(missing, owned, identity) }
		if waiting {
			run()
		} else {
			p.spawn(func() { p.loadBatch(missing, owned, identity) })
		}
	}
	for i, f := range shared {
		select {
		case <-f.done:
		case <-r.Context().Done():
			return
		}
		status, body := f.status, f.body
		if (status == http.StatusUnauthorized || status == http.StatusForbidden) && f.session != s.ID {
			status, body = p.obtain(r.Context(), f.read, identity)
		}
		if status == 0 {
			if entry, ok := p.cache.get(f.read); ok && p.mode() == modeLost {
				status, body = http.StatusOK, entry.body
			} else {
				status, body = http.StatusServiceUnavailable, errorBody(codeLost, lostRead)
			}
		}
		results[i] = batchResult{status, body}
	}
	// A refusal of the whole batch (session ended) is passed on as it came.
	if whole != 0 && whole != http.StatusOK {
		writeBody(w, r, whole, wholeBody)
		return
	}
	for i := range results {
		if !json.Valid(results[i].Body) {
			quoted, _ := json.Marshal(string(results[i].Body))
			results[i].Body = quoted
		}
	}
	out, err := json.Marshal(results)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not build the batch")
		return
	}
	writeBody(w, r, http.StatusOK, out)
}

// loadBatch reads several entries in one request and completes their flights.
// It returns the answer of the batch as a whole.
func (p *Program) loadBatch(reads []panelproto.Read, flights map[string]*flight, identity panelproto.Identity) (int, []byte) {
	query := make([]byte, 0, 1024)
	sent := reads[:0:0]
	var later []panelproto.Read
	for _, read := range reads {
		part := "p=" + queryEscape(read.Key)
		if len(sent) == panelproto.BatchLimit || len(query)+len(part)+1 > panelproto.BatchQueryLimit {
			later = append(later, read)
			continue
		}
		if len(query) > 0 {
			query = append(query, '&')
		}
		query, sent = append(query, part...), append(sent, read)
	}
	status, body := p.fetch(panelproto.BatchPath+"?"+string(query), identity)
	var results []batchResult
	if status == http.StatusOK && (json.Unmarshal(body, &results) != nil || len(results) != len(sent)) {
		status, body = 0, nil
	}
	for i, read := range sent {
		switch {
		case status == http.StatusOK:
			p.cache.finish(flights[read.Key], results[i].Status, results[i].Body)
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			p.cache.finish(flights[read.Key], status, body)
		default: // the batch as a whole failed: that says nothing about an entry
			p.cache.finish(flights[read.Key], 0, nil)
		}
	}
	if len(later) > 0 {
		p.loadBatch(later, flights, identity)
	}
	return status, body
}

// refreshLoop keeps the overview, every detail and every remembered card up to
// date: often while someone watches, rarely otherwise, at most four at once.
func (p *Program) refreshLoop() {
	ticker := time.NewTicker(p.o.Tick)
	defer ticker.Stop()
	slots := make(chan struct{}, backgroundReads)
	var failed sync.Map // read key -> when a background read of it last failed
	for {
		select {
		case <-p.background.Done():
			return
		case <-ticker.C:
		}
		if cards, changed := p.cache.changedCards(); changed {
			if err := p.state.save(cardsFile, cards); err != nil {
				p.log.Error("save the card list", "error", err)
			}
		}
		if mode := p.mode(); mode == modeLost || mode == modeMismatch {
			continue
		}
		overview, other := p.cadence()
		reads, ages, invalid := p.cache.wanted()
		for i, read := range reads {
			every := other
			if read.Kind == panelproto.Dashboard || read.Kind == skinKind {
				every = overview
			}
			// A change makes the overview and details due at once.
			if ages[i] >= 0 && ages[i] < every && !(invalid[i] && read.Kind != panelproto.Card) {
				continue
			}
			if at, ok := failed.Load(read.Key); ok && p.o.Now().Sub(at.(time.Time)) < 5*p.o.Tick {
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-p.background.Done():
				return
			}
			// Joined only now: a browser never waits for a read still queued.
			f, owner := p.cache.join(read, "")
			if !owner {
				<-slots
				continue
			}
			p.work.Go(func() {
				defer func() { <-slots }()
				p.load(f, panelproto.Identity{Role: panelproto.RoleBackground})
				if f.status == http.StatusOK {
					failed.Delete(f.read.Key)
				} else {
					failed.Store(f.read.Key, p.o.Now())
				}
			})
		}
	}
}

// cadence says how often to refresh, and forgets what has aged out.
func (p *Program) cadence() (overview, other time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.o.Now()
	for id, at := range p.pageAt {
		if now.Sub(at) > p.o.PageWindow {
			delete(p.pageAt, id)
		}
	}
	for id, at := range p.active {
		if now.Sub(at) > panelproto.SessionIdle {
			delete(p.active, id)
		}
	}
	if now.Sub(p.watched) < watchedFor {
		return 15 * time.Second, time.Minute
	}
	return time.Minute, 10 * time.Minute
}

func (p *Program) serveSkin(w http.ResponseWriter, r *http.Request) {
	identity := panelproto.Identity{Role: panelproto.RoleBackground}
	mode := p.mode()
	if mode == modeMismatch {
		p.forwardReadPath(w, r, skinRead.Key, identity)
		return
	}
	if mode == modeLost {
		if entry, ok := p.cache.get(skinRead); ok {
			writeSkin(w, r, entry.body, true)
			return
		}
		writeSkin(w, r, nil, true)
		return
	}
	if mode == modeRemote {
		if entry, ok := p.cache.get(skinRead); ok && entry.valid {
			if p.o.Now().Sub(entry.fetched) >= softAge {
				p.refresh(skinRead, identity)
			}
			writeSkin(w, r, entry.body, false)
			return
		}
	}
	status, body := p.obtain(r.Context(), skinRead, identity)
	if status == http.StatusOK {
		writeSkin(w, r, body, false)
		return
	}
	if status == 0 {
		if entry, ok := p.cache.get(skinRead); ok && p.mode() == modeLost {
			writeSkin(w, r, entry.body, true)
			return
		}
		writeSkin(w, r, nil, true)
		return
	}
	writeBody(w, r, status, body)
}

func writeSkin(w http.ResponseWriter, r *http.Request, body []byte, lost bool) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if lost {
		setNoStore(w)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Del("Pragma")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(body)))
	http.ServeContent(w, r, "skin.css", time.Time{}, bytes.NewReader(body))
}

func queryEscape(value string) string { return url.QueryEscape(value) }
