package panel

// The browsers' event streams, and the state of the panel they are told.

import (
	"encoding/json"
	"net/http"
	"time"

	"404-probe/internal/panelproto"
)

const (
	streamQueue   = 256
	streamLimit   = 64
	keepalive     = 15 * time.Second
	writeDeadline = 10 * time.Second
)

type browserStream struct {
	session session
	frames  chan []byte
	closed  chan struct{}
}

type status struct {
	Enabled  bool   `json:"enabled"`
	Node     string `json:"node"`
	Label    string `json:"label"`
	Upstream string `json:"upstream"`
	DataAt   int64  `json:"data_at"`
	Writable bool   `json:"writable"`
}

func (p *Program) status() status {
	s := status{Enabled: true, Node: p.o.Config.Node, Label: p.o.Config.Label, Upstream: "ok", Writable: true}
	if p.mode() == modeLost {
		s.Upstream, s.Writable = "lost", false
	}
	if fetched, ok := p.cache.dashboardFetched(); ok {
		s.DataAt = fetched.UnixMilli()
	}
	return s
}

func frame(event string, data []byte) []byte {
	out := make([]byte, 0, len(event)+len(data)+16)
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	return append(out, "\n\n"...)
}

// publish hands an event to every browser. One that cannot keep up is cut off,
// and reloads when it reconnects: no silent gap.
func (p *Program) publish(event string, data []byte) {
	message := frame(event, data)
	p.mu.Lock()
	defer p.mu.Unlock()
	for s := range p.streams {
		select {
		case s.frames <- message:
		default:
			p.dropLocked(s)
		}
	}
}

// publishStatus sends the panel state when it has changed.
func (p *Program) publishStatus() {
	current := p.status()
	p.mu.Lock()
	// The age of the overview alone is not a change of state.
	changed := current.Upstream != p.reported.Upstream || current.Writable != p.reported.Writable
	p.reported = current
	p.mu.Unlock()
	if !changed {
		return
	}
	data, err := json.Marshal(current)
	if err == nil {
		p.publish("panel", data)
	}
}

func (p *Program) dropLocked(s *browserStream) {
	if _, open := p.streams[s]; open {
		delete(p.streams, s)
		close(s.closed)
	}
}

// kick closes the streams that match; match must not be called under p.mu by
// anyone who needs it, so the list is taken first.
func (p *Program) kick(match func(*browserStream) bool) {
	p.mu.Lock()
	all := make([]*browserStream, 0, len(p.streams))
	for s := range p.streams {
		all = append(all, s)
	}
	p.mu.Unlock()
	for _, s := range all {
		if match(s) {
			p.mu.Lock()
			p.dropLocked(s)
			p.mu.Unlock()
		}
	}
}

func (p *Program) serveEvents(w http.ResponseWriter, r *http.Request, s *session) {
	if r.URL.RawQuery != "" {
		writeError(w, http.StatusBadRequest, "invalid_query", "invalid event query")
		return
	}
	stream := &browserStream{session: *s, frames: make(chan []byte, streamQueue), closed: make(chan struct{})}
	p.mu.Lock()
	if len(p.streams) >= streamLimit || !p.usableLocked(s.ID, s.Created, s.Seen, s.Credential) {
		p.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "internal_error", "too many event subscribers")
		return
	}
	p.streams[stream] = struct{}{}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.dropLocked(stream)
		p.mu.Unlock()
	}()
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(data []byte) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(writeDeadline)); err != nil {
			return false
		}
		if _, err := w.Write(data); err != nil {
			return false
		}
		return controller.Flush() == nil && controller.SetWriteDeadline(time.Time{}) == nil
	}
	state, err := json.Marshal(p.status())
	if err != nil || !send([]byte("retry: 3000\n\n")) || !send(frame("panel", state)) {
		return
	}
	tick := time.NewTicker(min(keepalive, p.o.PingEvery))
	defer tick.Stop()
	written := time.Now()
	for {
		select {
		case <-p.background.Done():
			return
		case <-r.Context().Done():
			return
		case <-stream.closed:
			return
		case data := <-stream.frames:
			if !send(data) {
				return
			}
			written = time.Now()
		case <-tick.C:
			p.mu.Lock()
			// An open page keeps the session alive, and counts as watching.
			usable := p.usableLocked(s.ID, s.Created, max(s.Seen, p.active[s.ID].UnixMilli()), s.Credential)
			p.mu.Unlock()
			if !usable {
				return
			}
			if time.Since(written) >= keepalive-time.Second {
				if !send([]byte(": keepalive\n\n")) {
					return
				}
				written = time.Now()
			}
		}
	}
}

// agentChanged tells browsers that a device detail they may hold has changed.
func (p *Program) agentChanged(detail []byte) {
	var event map[string]json.RawMessage
	if json.Unmarshal(detail, &event) != nil {
		return
	}
	if id, telemetry := panelproto.Telemetry(detail); id == "" || telemetry {
		return
	}
	data, err := json.Marshal(event)
	if err == nil {
		p.publish("agent", data)
	}
}
