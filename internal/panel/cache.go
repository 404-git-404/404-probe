package panel

// Results kept in memory. Every change bumps a stamp; a result is valid only
// while the stamp is the one it was asked for under, so a read that left before
// a change can never come back as current.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"404-probe/internal/panelproto"
)

const (
	cacheLimit     = 64 << 20
	cardForget     = 7 * 24 * time.Hour
	cardPathLimit  = 2000
	telemetryLimit = 4096
	packFrom       = 16 << 10 // results this large are kept compressed

	// Internal cache kind for /skin.css; never exposed through panelproto.Kept.
	skinKind panelproto.Kind = -1
)

var skinRead = panelproto.Read{Kind: skinKind, Key: "/skin.css"}

// Exact fields of a live "agent" telemetry event that the page merges in
// agent-state.js event(). Never includes name or config/plan fields.
var telemetryOverlayFields = []string{
	"state",
	"last_seen",
	"online",
	"summary_version",
	"version",
	"upgrade_capable",
	"upgrade_v2",
	"updater_health",
	"system_checked_at",
	"system_attention",
	"security_baseline",
}

type telemetrySample struct {
	lastSeen    int64
	collectedAt int64
	fields      map[string]json.RawMessage
}

type stamp struct{ all, one uint64 }

type entry struct {
	read    panelproto.Read
	body    []byte // gzipped when packed
	packed  bool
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
	telemetry  map[string]telemetrySample // agent ID -> latest live telemetry event
	listed     []string                   // devices of the newest overview
	listOrder  uint64
	bytes      int
	limit      int
	order      uint64
	uses       uint64
}

func newCache(now func() time.Time) *cache {
	return &cache{now: now, devices: make(map[string]uint64), entries: make(map[string]*entry),
		flights: make(map[flightKey]*flight), cards: make(map[string]int64), telemetry: make(map[string]telemetrySample), limit: cacheLimit}
}

func (c *cache) stampLocked(read panelproto.Read) stamp {
	switch read.Kind {
	case panelproto.Dashboard:
		return stamp{c.all, c.dashboard}
	case skinKind:
		return stamp{c.all, 0}
	default:
		return stamp{c.all, c.devices[read.Agent]}
	}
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
		if len(c.devices) > 4096 {
			clear(c.devices)
		}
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
	clear(c.telemetry)
}

type kept struct {
	body    []byte
	fetched time.Time
	valid   bool
}

func (c *cache) get(read panelproto.Read) (kept, bool) {
	c.mu.Lock()
	e := c.entries[read.Key]
	if e == nil {
		c.mu.Unlock()
		return kept{}, false
	}
	c.uses++
	e.used = c.uses
	out, packed := kept{e.body, e.fetched, e.stamp == c.stampLocked(read)}, e.packed
	c.mu.Unlock()
	if packed {
		body, err := unpack(out.body)
		if err != nil {
			return kept{}, false
		}
		out.body = body
	}
	return out, true
}

// Histories are large and mostly repeat themselves. Kept as the Server writes
// them, a fleet's worth does not fit in cacheLimit; gzipped it does.
func pack(body []byte) ([]byte, bool) {
	if len(body) < packFrom {
		return body, false
	}
	var out bytes.Buffer
	w, err := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	if err != nil {
		return body, false
	}
	if _, err := w.Write(body); err != nil || w.Close() != nil || out.Len() >= len(body) {
		return body, false
	}
	return bytes.Clone(out.Bytes()), true
}

func unpack(body []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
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
	var small []byte
	var packed bool
	if status == 200 {
		small, packed = pack(body) // outside the lock
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	f.status, f.body = status, body
	delete(c.flights, flightKey{f.read.Key, f.stamp})
	switch status {
	case 200:
		c.storeLocked(f, body, small, packed)
	case 404:
		if f.stamp == c.stampLocked(f.read) {
			if e := c.entries[f.read.Key]; e != nil && e.order < f.order {
				c.removeLocked(f.read.Key)
			}
			delete(c.cards, f.read.Key)
		}
	}
	close(f.done)
}

func (c *cache) storeLocked(f *flight, body, small []byte, packed bool) {
	// Never keep an answer that was already invalidated before it returned.
	if f.stamp != c.stampLocked(f.read) {
		return
	}
	old := c.entries[f.read.Key]
	if old != nil && old.order > f.order || len(small) > c.limit/4 {
		return
	}
	c.removeLocked(f.read.Key)
	c.uses++
	c.entries[f.read.Key] = &entry{read: f.read, body: small, packed: packed, stamp: f.stamp, order: f.order, fetched: c.now(), used: c.uses}
	c.bytes += len(small) + len(f.read.Key)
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
	for id := range c.telemetry {
		if !present[id] {
			delete(c.telemetry, id)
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
	add(skinRead)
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

func (c *cache) rememberTelemetry(agentID string, data []byte) {
	if agentID == "" {
		return
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	lastSeen, collectedAt := sampleTimes(raw)
	if lastSeen <= 0 && collectedAt <= 0 {
		return
	}
	fields := make(map[string]json.RawMessage, len(telemetryOverlayFields))
	for _, key := range telemetryOverlayFields {
		val, ok := raw[key]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(val)
		if key == "security_baseline" && (len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))) {
			continue
		}
		fields[key] = bytes.Clone(trimmed)
	}
	if len(fields) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.telemetry[agentID]; ok {
		if lastSeen < prev.lastSeen || (lastSeen == prev.lastSeen && collectedAt < prev.collectedAt) {
			return
		}
	} else if len(c.telemetry) >= telemetryLimit {
		return
	}
	c.telemetry[agentID] = telemetrySample{lastSeen: lastSeen, collectedAt: collectedAt, fields: fields}
}

func (c *cache) clearTelemetry() {
	c.mu.Lock()
	clear(c.telemetry)
	c.mu.Unlock()
}

func (c *cache) forgetTelemetry(agentID string) {
	if agentID == "" {
		return
	}
	c.mu.Lock()
	delete(c.telemetry, agentID)
	c.mu.Unlock()
}

func (c *cache) overlayDetail(agentID string, body []byte) []byte {
	c.mu.Lock()
	sample, ok := c.telemetry[agentID]
	c.mu.Unlock()
	if !ok {
		return body
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return body
	}
	if !applyTelemetryObject(obj, sample, false) {
		return body
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

func (c *cache) overlayDashboard(body []byte) []byte {
	c.mu.Lock()
	if len(c.telemetry) == 0 {
		c.mu.Unlock()
		return body
	}
	snapshot := maps.Clone(c.telemetry)
	c.mu.Unlock()
	var dash map[string]json.RawMessage
	if json.Unmarshal(body, &dash) != nil {
		return body
	}
	var items []json.RawMessage
	if json.Unmarshal(dash["items"], &items) != nil || len(items) == 0 {
		return body
	}
	changed := false
	for i, raw := range items {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			continue
		}
		var id string
		if json.Unmarshal(obj["agent_id"], &id) != nil {
			continue
		}
		sample, ok := snapshot[id]
		if !ok {
			continue
		}
		if applyTelemetryObject(obj, sample, true) {
			if encoded, err := json.Marshal(obj); err == nil {
				items[i] = encoded
				changed = true
			}
		}
	}
	if !changed {
		return body
	}
	encodedItems, err := json.Marshal(items)
	if err != nil {
		return body
	}
	dash["items"] = encodedItems
	out, err := json.Marshal(dash)
	if err != nil {
		return body
	}
	return out
}

func sampleTimes(obj map[string]json.RawMessage) (lastSeen, collectedAt int64) {
	if raw := bytes.TrimSpace(obj["last_seen"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		_ = json.Unmarshal(raw, &lastSeen)
	}
	if raw := bytes.TrimSpace(obj["state"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var s struct {
			CollectedAt int64 `json:"collected_at"`
		}
		if json.Unmarshal(raw, &s) == nil {
			collectedAt = s.CollectedAt
		}
	}
	return lastSeen, collectedAt
}

func applyTelemetryObject(target map[string]json.RawMessage, sample telemetrySample, preserveEgress bool) bool {
	if raw := bytes.TrimSpace(target["revoked"]); len(raw) > 0 {
		var revoked bool
		if json.Unmarshal(raw, &revoked) == nil && revoked {
			return false
		}
	}
	if raw := bytes.TrimSpace(target["disabled_at"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		return false
	}
	curSeen, curCol := sampleTimes(target)
	if !(sample.lastSeen > curSeen || (sample.lastSeen == curSeen && sample.collectedAt > curCol)) {
		return false
	}
	for key, val := range sample.fields {
		if key == "state" {
			target["state"] = mergeTelemetryState(target["state"], val, preserveEgress)
			continue
		}
		target[key] = val
	}
	return true
}

func mergeTelemetryState(oldRaw, incomingRaw json.RawMessage, preserveEgress bool) json.RawMessage {
	var incoming map[string]json.RawMessage
	if json.Unmarshal(incomingRaw, &incoming) != nil || incoming == nil {
		return oldRaw
	}
	var old map[string]json.RawMessage
	if len(oldRaw) > 0 && !bytes.Equal(bytes.TrimSpace(oldRaw), []byte("null")) {
		_ = json.Unmarshal(oldRaw, &old)
	}
	merged := make(map[string]json.RawMessage, len(old)+len(incoming))
	for k, v := range old {
		merged[k] = v
	}
	for k, v := range incoming {
		merged[k] = v
	}
	if preserveEgress {
		if old != nil && len(bytes.TrimSpace(old["public_egress"])) > 0 {
			merged["public_egress"] = old["public_egress"]
		} else {
			merged["public_egress"] = json.RawMessage(`{"supported":false,"ipv4":{"family":"ipv4","status":"unknown","stale":true},"ipv6":{"family":"ipv6","status":"unknown","stale":true}}`)
		}
	} else if old != nil {
		merged["public_egress"] = mergePublicEgress(old["public_egress"], incoming["public_egress"])
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return oldRaw
	}
	return out
}

func mergePublicEgress(oldRaw, incomingRaw json.RawMessage) json.RawMessage {
	var oldMap, inMap map[string]json.RawMessage
	_ = json.Unmarshal(oldRaw, &oldMap)
	_ = json.Unmarshal(incomingRaw, &inMap)
	if oldMap == nil {
		return incomingRaw
	}
	if inMap == nil {
		return oldRaw
	}
	merged := make(map[string]json.RawMessage, len(oldMap)+len(inMap))
	for k, v := range oldMap {
		merged[k] = v
	}
	for k, v := range inMap {
		if k != "ipv4" && k != "ipv6" {
			merged[k] = v
		}
	}
	type obs struct {
		Status    string `json:"status"`
		IP        string `json:"ip"`
		CheckedAt int64  `json:"checked_at"`
	}
	for _, family := range []string{"ipv4", "ipv6"} {
		var oldObs, inObs obs
		_ = json.Unmarshal(oldMap[family], &oldObs)
		_ = json.Unmarshal(inMap[family], &inObs)
		if inObs.CheckedAt > 0 && inObs.CheckedAt >= oldObs.CheckedAt &&
			(inObs.Status == "unavailable" || (inObs.Status == "available" && inObs.IP != "") || (inObs.Status == "unknown" && oldObs.IP == "")) {
			merged[family] = inMap[family]
		}
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return oldRaw
	}
	return out
}
