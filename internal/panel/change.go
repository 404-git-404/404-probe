package panel

// Changes are passed to the Server on duty exactly once, and only while fresh.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"time"

	"404-probe/internal/panelproto"
)

const (
	changeBodyLimit = 8 << 20
	passwordPath    = "/api/v1/web/settings/password"
	expiredMessage  = "这次修改已经过期，请刷新后重试"
	unknownMessage  = "没有确认成功，请刷新看一下"
)

// sentAt is when the Worker received the change; a delayed one is not run.
func (p *Program) sentAt(r *http.Request) (time.Time, bool) {
	values := r.Header.Values(panelproto.HeaderWorkerAt)
	if len(values) != 1 {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	sent := time.UnixMilli(n)
	return sent, p.fresh(sent)
}

func (p *Program) fresh(sent time.Time) bool {
	age := p.o.Now().Sub(sent)
	return age <= p.o.MaxMutationAge && age >= -p.o.MaxMutationAge
}

func (p *Program) serveChange(w http.ResponseWriter, r *http.Request, path string) {
	setNoStore(w)
	s := p.authenticate(w, r)
	if s == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	sent, ok := p.sentAt(r)
	if !ok {
		writeError(w, http.StatusConflict, codeExpired, expiredMessage)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, changeBodyLimit))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "could not read the request")
		return
	}
	base, connected := p.base()
	if !connected {
		writeLost(w, true)
		return
	}
	if !p.fresh(sent) { // the body may have been slow
		writeError(w, http.StatusConflict, codeExpired, expiredMessage)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	identity := p.identity(s)
	identity.SentAt = sent
	// Once sent it runs to its end, even if the browser goes away: the kept
	// results have to be marked after the Server is done with it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTimeout)
	defer cancel()
	stop := context.AfterFunc(p.background, cancel)
	defer stop()
	reached := false
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { reached = true }})
	request, err := p.signed(ctx, base, r.Method, r.URL.RequestURI(), identity, r.Header, body)
	if err != nil {
		writeLost(w, true)
		return
	}
	response, err := p.client.Do(request)
	if err != nil {
		if !reached {
			writeLost(w, true)
			return
		}
		p.outcomeUnknown(w)
		return
	}
	defer response.Body.Close()
	if !p.fromServer(response) {
		// Not reached: Cloudflare says so itself (530), a standby refuses
		// everything with an empty 503, and a refused panel is never run.
		if response.StatusCode == 530 || response.StatusCode == http.StatusForbidden ||
			response.StatusCode == http.StatusServiceUnavailable && response.ContentLength == 0 {
			writeLost(w, true)
			return
		}
		p.outcomeUnknown(w)
		return
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, answerLimit))
	if err != nil {
		p.outcomeUnknown(w)
		return
	}
	// Mark first, answer second: a reload right after must see the new value.
	p.cache.invalidateAll()
	if path == passwordPath {
		switch {
		case response.StatusCode/100 == 2:
			p.retireCredential(s.Credential)
			w.Header().Del("Set-Cookie")
			p.clearSession(w)
		case response.StatusCode == http.StatusUnauthorized && isCode(answer, "locked_out"):
			p.endSession(s)
			p.sendRevocations()
			w.Header().Del("Set-Cookie")
			p.clearSession(w)
		}
	}
	copyAnswerHeader(w, response.Header)
	w.Header().Del("Content-Length")
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

func isCode(body []byte, code string) bool {
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.Error.Code == code
}

func (p *Program) outcomeUnknown(w http.ResponseWriter) {
	p.cache.invalidateAll()
	writeError(w, http.StatusGatewayTimeout, codeUnknown, unknownMessage)
}
