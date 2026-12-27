package panel

// The Server on duty: which one it is, the channel to it, and the signed
// requests sent its way.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"404-probe/internal/panelproto"
)

const (
	readTimeout    = 15 * time.Second
	changeTimeout  = 30 * time.Second
	eventLineLimit = 8 << 20
	answerLimit    = 16 << 20
	// A batch carries up to forty answers: forty histories of a full day are
	// tens of megabytes, which the Server gives a browser of its own whole.
	batchAnswerLimit = 64 << 20
)

type link struct {
	base      string // the Server the channel goes to
	local     bool
	connected bool
	version   string
	commit    string
	term      uint64
	cancel    context.CancelFunc // ends the channel to pick again
}

type mode int

const (
	modeLost     mode = iota // no channel: give what is kept, change nothing
	modeMismatch             // another version: pass everything on
	modeLocal                // the local Server is on duty: always read it
	modeRemote
)

func (p *Program) mode() mode {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !p.link.connected:
		return modeLost
	case p.link.version != p.o.Version || p.link.commit != p.o.Commit:
		return modeMismatch
	case p.link.local:
		return modeLocal
	}
	return modeRemote
}

func (p *Program) base() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.link.base, p.link.connected
}

// onDuty asks the local Server. Only a 200 counts; 503, 404 and silence do not.
func (p *Program) onDuty(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.o.Config.Server+"/api/v1/ha/ping", nil)
	if err != nil {
		return false
	}
	response, err := p.client.Do(request)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (p *Program) pingLoop() {
	ticker := time.NewTicker(p.o.PingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-p.background.Done():
			return
		case <-ticker.C:
		}
		local := p.onDuty(p.background)
		p.mu.Lock()
		if p.link.cancel != nil && p.link.local != local {
			p.link.cancel()
		}
		p.mu.Unlock()
	}
}

// channelLoop keeps one channel open, to the local Server while it is on duty
// and to the Agent address otherwise.
func (p *Program) channelLoop() {
	retry := p.o.PingEvery / 25
	wait := retry
	for p.background.Err() == nil {
		local := p.onDuty(p.background)
		base := p.o.Config.AgentOrigin
		if local {
			base = p.o.Config.Server
		}
		ctx, cancel := context.WithCancel(p.background)
		p.mu.Lock()
		p.link = link{base: base, local: local, cancel: cancel}
		p.mu.Unlock()
		greeted, err := p.channel(ctx, base)
		cancel()
		p.disconnected()
		p.client.CloseIdleConnections()
		if greeted {
			wait = retry
		} else if err != nil && !errors.Is(err, context.Canceled) {
			p.log.Debug("panel channel unavailable", "local", local, "error", err)
		}
		select {
		case <-p.background.Done():
		case <-time.After(wait):
		}
		wait = min(2*wait, max(p.o.PingEvery/2, retry))
	}
}

func (p *Program) disconnected() {
	p.mu.Lock()
	was := p.link.connected
	p.link.connected, p.link.cancel = false, nil
	if was {
		p.losses++
	}
	p.mu.Unlock()
	if was {
		p.log.Warn("the Server on duty is not reachable")
	}
	p.publishStatus()
}

// channel reads the stream until it ends; 15 s without anything ends it too.
func (p *Program) channel(ctx context.Context, base string) (greeted bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := time.AfterFunc(p.o.ChannelTimeout, func() { cancel(errors.New("the channel went silent")) })
	defer silent.Stop()
	request, err := p.signed(ctx, base, http.MethodGet, panelproto.StreamPath, panelproto.Identity{Role: panelproto.RoleChannel}, nil, nil)
	if err != nil {
		return false, err
	}
	response, err := p.client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get(panelproto.HeaderServer) == "" {
		return false, errors.New("channel refused: " + response.Status)
	}
	reader := bufio.NewReaderSize(response.Body, 64<<10)
	event := ""
	var data []byte
	for {
		line, err := readLine(reader, eventLineLimit)
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				err = cause
			}
			return greeted, err
		}
		silent.Reset(p.o.ChannelTimeout)
		switch {
		case bytes.HasPrefix(line, []byte("event: ")):
			event = string(line[7:])
		case bytes.HasPrefix(line, []byte("data: ")):
			data = append(data, line[6:]...)
		case len(line) == 0 && event != "":
			if !greeted {
				if event != panelproto.EventHello {
					return false, errors.New("the channel did not start with a greeting")
				}
				var hello panelproto.Hello
				if err := json.Unmarshal(data, &hello); err != nil {
					return false, err
				}
				p.greeted(hello)
				greeted = true
			} else if err := p.receive(event, data); err != nil {
				// Something was missed: start over rather than go on with a gap.
				return greeted, err
			}
			event, data = "", nil
		}
	}
}

func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > limit {
			return nil, errors.New("channel event is too large")
		}
		line = append(line, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return bytes.TrimRight(line, "\r\n"), nil
	}
}

// greeted starts a new connection. Events may have been missed since the last
// one, so everything kept is out of date and browsers reconnect.
func (p *Program) greeted(hello panelproto.Hello) {
	p.cache.clearTelemetry()
	if hello.Version != p.o.Version || hello.Commit != p.o.Commit {
		p.cache.clear()
		p.log.Warn("the Server on duty runs another version; passing everything on", "server", hello.Version, "panel", p.o.Version)
	} else {
		p.cache.invalidateAll()
	}
	p.revoke(hello.Revoked)
	// At once: whoever can log in with the new hash also finds the channel up.
	p.mu.Lock()
	changed := p.setCredentialLocked(hello.Credential)
	p.link.version, p.link.commit, p.link.term, p.link.connected = hello.Version, hello.Commit, hello.Term, true
	p.auth.retired = retiredAfter(p.auth.retired, hello.Credential.Version)
	// Events may have been missed: the streams open until now end, and their
	// pages reconnect and reload. One opened from here on misses nothing.
	for stream := range p.streams {
		p.dropLocked(stream)
	}
	p.mu.Unlock()
	if changed {
		p.credentialChanged(hello.Credential)
	}
	p.log.Info("connected to the Server on duty", "node", hello.Node, "term", hello.Term)
	p.publishStatus()
	p.sendRevocations()
}

// A hello is a fresh read of the credential: a change that failed is over.
func retiredAfter(retired, current string) string {
	if retired == current {
		return ""
	}
	return retired
}

func (p *Program) receive(event string, data []byte) error {
	switch event {
	case panelproto.EventHeartbeat:
		return nil
	case panelproto.EventCredential:
		var credential panelproto.Credential
		if err := json.Unmarshal(data, &credential); err != nil {
			return err
		}
		p.setCredential(credential)
		return nil
	case panelproto.EventRevoked:
		var list []panelproto.Revocation
		if err := json.Unmarshal(data, &list); err != nil {
			return err
		}
		p.revoke(list)
		return nil
	case panelproto.EventInvalidate:
		p.cache.invalidateAll()
		return nil
	case "organization":
		p.cache.invalidateAll()
	case "dashboard":
		var change struct {
			AgentID string `json:"agent_id"`
			Kind    string `json:"kind"`
			Revoked bool   `json:"revoked"`
		}
		_ = json.Unmarshal(data, &change)
		if change.Revoked || change.Kind == "delete" {
			p.cache.forgetTelemetry(change.AgentID)
		}
		p.cache.invalidate(change.AgentID)
	case "agent":
		if id, telemetry := panelproto.Telemetry(data); telemetry {
			if p.mode() != modeMismatch {
				p.cache.rememberTelemetry(id, data)
			}
		} else {
			p.cache.invalidate(id)
		}
	default:
		return nil // a newer Server's event; nothing to pass on
	}
	// Only now, after the results it outdates are marked, may a browser see it.
	p.publish(event, data)
	return nil
}

// signed builds a request to a Server with the panel's identity and no cookie.
func (p *Program) signed(ctx context.Context, base, method, requestURI string, identity panelproto.Identity, header http.Header, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, base+requestURI, reader)
	if err != nil {
		return nil, err
	}
	for _, name := range forwardedHeaders {
		if values := header.Values(name); len(values) > 0 {
			request.Header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}
	// A body that cannot be read again is never sent twice.
	request.GetBody = nil
	panelproto.Sign(request, p.o.Config.PeerKey, identity, body, p.o.Now())
	return request, nil
}

// Nothing else of a browser's request crosses: no cookie in particular.
var forwardedHeaders = []string{"Accept", "Accept-Encoding", "Accept-Language", "Content-Type", "If-Match", "If-None-Match", "If-Modified-Since",
	"Range", "Origin", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "User-Agent", "X-CSRF-Token"}

// copyAnswer passes a Server's answer on; its cookies are dropped.
func copyAnswerHeader(w http.ResponseWriter, header http.Header) {
	for name, values := range header {
		switch name {
		case "Set-Cookie", "Connection", "Keep-Alive", "Proxy-Authenticate", "Trailer", "Transfer-Encoding", "Upgrade",
			"Date", "Server", "Alt-Svc", panelproto.HeaderServer, panelproto.HeaderNode:
			continue
		}
		if strings.HasPrefix(name, "Cf-") {
			continue
		}
		w.Header()[name] = values
	}
}

// fetch reads one path in full. status 0 means no Server answered.
func (p *Program) fetch(requestURI string, identity panelproto.Identity) (int, []byte) {
	limit := answerLimit
	if strings.HasPrefix(requestURI, panelproto.BatchPath+"?") {
		limit = batchAnswerLimit
	}
	base, connected := p.base()
	if !connected {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(p.background, readTimeout)
	defer cancel()
	request, err := p.signed(ctx, base, http.MethodGet, requestURI, identity, nil, nil)
	if err != nil {
		return 0, nil
	}
	response, err := p.client.Do(request)
	if err != nil {
		return 0, nil
	}
	defer response.Body.Close()
	if !p.fromServer(response) {
		return 0, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
	if err != nil || len(body) > limit {
		return 0, nil
	}
	return response.StatusCode, body
}

// fromServer is false for an answer Cloudflare or anything else gave, and for a
// Server that refused the panel itself (keys or clocks disagree).
func (p *Program) fromServer(response *http.Response) bool {
	if response.Header.Get(panelproto.HeaderServer) == "" {
		return false
	}
	if response.StatusCode == http.StatusForbidden {
		peek, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		response.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(peek), response.Body), response.Body}
		if bytes.Contains(peek, []byte(`"panel_rejected"`)) {
			p.log.Error("the Server refused the panel program; check both machines' clocks and panel configuration")
			return false
		}
	}
	return true
}

// forwardRead streams a read to the browser as it arrives.
func (p *Program) forwardRead(w http.ResponseWriter, r *http.Request, identity panelproto.Identity) {
	p.forwardReadPath(w, r, r.URL.RequestURI(), identity)
}

func (p *Program) forwardReadPath(w http.ResponseWriter, r *http.Request, requestURI string, identity panelproto.Identity) {
	base, connected := p.base()
	if !connected {
		writeLost(w, false)
		return
	}
	request, err := p.signed(r.Context(), base, r.Method, requestURI, identity, r.Header, nil)
	if err != nil {
		writeLost(w, false)
		return
	}
	response, err := p.client.Do(request)
	if err != nil {
		writeLost(w, false)
		return
	}
	defer response.Body.Close()
	if !p.fromServer(response) {
		writeLost(w, false)
		return
	}
	copyAnswerHeader(w, response.Header)
	w.WriteHeader(response.StatusCode)
	controller := http.NewResponseController(w)
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	buffer := make([]byte, 32<<10)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			_ = controller.SetWriteDeadline(time.Now().Add(changeTimeout))
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return
			}
			_ = controller.Flush()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				panic(http.ErrAbortHandler) // never pass a cut answer off as whole
			}
			return
		}
	}
}

// sendRevocations tells the Server on duty every logout still remembered, which
// passes them to the other machine. Failures are made up at the next connect.
func (p *Program) sendRevocations() {
	p.mu.Lock()
	list := p.revocationsLocked()
	base, connected := p.link.base, p.link.connected
	p.mu.Unlock()
	if !connected || len(list) == 0 {
		return
	}
	body, err := json.Marshal(list)
	if err != nil {
		return
	}
	p.spawn(func() {
		ctx, cancel := context.WithTimeout(p.background, changeTimeout)
		defer cancel()
		request, err := p.signed(ctx, base, http.MethodPost, panelproto.RevokePath, panelproto.Identity{Role: panelproto.RoleChannel}, nil, body)
		if err != nil {
			return
		}
		response, err := p.client.Do(request)
		if err != nil {
			p.log.Warn("could not pass a logout on yet", "error", err)
			return
		}
		response.Body.Close()
	})
}
