package panel

// Results kept in memory. Every change bumps a stamp; a result is valid only
// while the stamp is the one it was asked for under, so a read that left before
// a change can never come back as current.

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"404-probe/internal/panelproto"
)

const (
	cacheLimit    = 64 << 20
	cardForget    = 7 * 24 * time.Hour
	cardPathLimit = 2000
)

type stamp struct{ all, one uint64 }

type entry struct {
	read    panelproto.Read
	body    []byte
	stamp   stamp
	order   uint64    // of the request that fetched it
	fetched time.Time // when the answer arrived
	used    uint64
}

type flightKey struct {
	key   string
	stamp stamp
}

// flight is one upstream read that identical requests share.
type flight struct {
	read    panelproto.Read
	stamp   stamp
	order   uint64
	session string // whose identity it was sent with

	done   chan struct{}
	status int // 0: no answer from a Server
	body   []byte
}

type cache struct {
	now func() time.Time

	mu         sync.Mutex
	all        uint64
	dashboard  uint64
	devices    map[string]uint64
	entries    map[string]*entry
	flights    map[flightKey]*flight
	cards      map[string]int64 // card read -> last asked by a browser
	cardsDirty bool
	listed     []string // devices of the newest overview
	listOrder  uint64
	bytes      int
	limit      int
	order      uint64
	uses       uint64
}

func newCache(now func() time.Time) *cache {
	return &cache{now: now, devices: make(map[string]uint64), entries: make(map[string]*entry),
		flights: make(map[flightKey]*flight), cards: make(map[string]int64), limit: cacheLimit}
}

func (c *cache) stampLocked(read panelproto.Read) stamp {
	if read.Kind == panelproto.Dashboard {
		return stamp{c.all, c.dashboard}
	}
	return stamp{c.all, c.devices[read.Agent]}
}

// invalidateAll marks everything out of date; it is then only given while the
// Server on duty is gone.
func (c *cache) invalidateAll() {
	c.mu.Lock()
	c.all++
	c.mu.Unlock()
}

// invalidate marks one device's results, and the overview that lists it.
func (c *cache) invalidate(agent string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if agent == "" || len(c.devices) > 4096 {
		c.all++
		return
	}
	c.devices[agent]++
	c.dashboard++
}

// clear drops everything, for results made by another version.
func (c *cache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all++
	c.entries, c.bytes, c.listed = make(map[string]*entry), 0, nil
}

type kept struct {
	body    []byte
	fetched time.Time
	valid   bool
}

func (c *cache) get(read panelproto.Read) (kept, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[read.Key]
	if e == nil {
		return kept{}, false
	}
	c.uses++
	e.used = c.uses
	return kept{e.body, e.fetched, e.stamp == c.stampLocked(read)}, true
}

// join returns the flight for a read, starting one (owner true) unless the same
// read is already on its way since the last change.
func (c *cache) join(read panelproto.Read, session string) (*flight, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := flightKey{read.Key, c.stampLocked(read)}
	if f := c.flights[key]; f != nil {
		return f, false
	}
	c.order++
	f := &flight{read: read, stamp: key.stamp, order: c.order, session: session, done: make(chan struct{})}
	c.flights[key] = f
	return f, true
}

// finish records what a flight brought back and releases those waiting.
func (c *cache) finish(f *flight, status int, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f.status, f.body = status, body
	delete(c.flights, flightKey{f.read.Key, f.stamp})
	switch status {
	case 200:
		c.storeLocked(f, body)
	case 404:
		if e := c.entries[f.read.Key]; e != nil && e.order < f.order {
			c.removeLocked(f.read.Key)
		}
		delete(c.cards, f.read.Key)
	}
	close(f.done)
}

func (c *cache) storeLocked(f *flight, body []byte) {
	old := c.entries[f.read.Key]
	if old != nil && old.order > f.order || len(body) > c.limit/4 {
		return
	}
	c.removeLocked(f.read.Key)
	c.uses++
	c.entries[f.read.Key] = &entry{read: f.read, body: body, stamp: f.stamp, order: f.order, fetched: c.now(), used: c.uses}
	c.bytes += len(body) + len(f.read.Key)
	for c.bytes > c.limit {
		var oldest string
		var used uint64
		for key, e := range c.entries {
			if oldest == "" || e.used < used {
				oldest, used = key, e.used
			}
		}
		c.removeLocked(oldest)
	}
	if f.read.Kind == panelproto.Dashboard && f.order > c.listOrder {
		c.listOrder = f.order
		c.listLocked(body)
	}
}

func (c *cache) removeLocked(key string) {
	if e := c.entries[key]; e != nil {
		c.bytes -= len(e.body) + len(key)
		delete(c.entries, key)
	}
}

// listLocked follows the device list of a new overview: details are kept for
// those devices, and nothing for any other.
func (c *cache) listLocked(body []byte) {
	var dashboard struct {
		Items []struct {
			AgentID string `json:"agent_id"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &dashboard) != nil {
		return
	}
	present := make(map[string]bool, len(dashboard.Items))
	c.listed = c.listed[:0]
	for _, item := range dashboard.Items {
		if _, ok := panelproto.Kept("/api/v1/web/agents/"+item.AgentID, ""); ok {
			present[item.AgentID] = true
			c.listed = append(c.listed, item.AgentID)
		}
	}
	for key, e := range c.entries {
		if e.read.Agent != "" && !present[e.read.Agent] {
			c.removeLocked(key)
		}
	}
}

// asked notes that a browser read a card, so it is kept up to date.
func (c *cache) asked(read panelproto.Read) {
	if read.Kind != panelproto.Card {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	last, known := c.cards[read.Key]
	if !known && len(c.cards) >= cardPathLimit {
		return
	}
	// The list is on disk; a minute's precision is plenty for seven days.
	if !known || now.Sub(time.UnixMilli(last)) > time.Hour {
		c.cardsDirty = true
	}
	c.cards[read.Key] = now.UnixMilli()
}

func (c *cache) restoreCards(cards map[string]int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, last := range cards {
		if _, ok := cardRead(key); ok && len(c.cards) < cardPathLimit {
			c.cards[key] = last
		}
	}
}

// changedCards returns the card list when it has to be written again.
func (c *cache) changedCards() (map[string]int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cutoff := c.now().Add(-cardForget).UnixMilli()
	for key, last := range c.cards {
		if last < cutoff {
			delete(c.cards, key)
			c.removeLocked(key)
			c.cardsDirty = true
		}
	}
	if !c.cardsDirty {
		return nil, false
	}
	c.cardsDirty = false
	return maps.Clone(c.cards), true
}

// wanted lists what is kept up to date, oldest first: the overview, a detail for
// every device on it and every remembered card. age is -1 for a missing one.
func (c *cache) wanted() (reads []panelproto.Read, ages []time.Duration, invalid []bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	add := func(read panelproto.Read) {
		age, out := time.Duration(-1), true
		if e := c.entries[read.Key]; e != nil {
			age, out = now.Sub(e.fetched), e.stamp != c.stampLocked(read)
		}
		reads, ages, invalid = append(reads, read), append(ages, age), append(invalid, out)
	}
	dashboard, _ := panelproto.Kept("/api/v1/web/dashboard", "")
	add(dashboard)
	listed := make(map[string]bool, len(c.listed))
	for _, id := range c.listed {
		listed[id] = true
		detail, _ := panelproto.Kept("/api/v1/web/agents/"+id, "")
		add(detail)
	}
	for _, key := range slices.Sorted(maps.Keys(c.cards)) {
		if read, ok := cardRead(key); ok && listed[read.Agent] {
			add(read)
		}
	}
	return reads, ages, invalid
}

func (c *cache) dashboardFetched() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries["/api/v1/web/dashboard"]
	if e == nil {
		return time.Time{}, false
	}
	return e.fetched, true
}

func cardRead(key string) (panelproto.Read, bool) {
	path, query := key, ""
	for i := range len(key) {
		if key[i] == '?' {
			path, query = key[:i], key[i+1:]
			break
		}
	}
	read, ok := panelproto.Kept(path, query)
	return read, ok && read.Kind == panelproto.Card && read.Key == key
}
