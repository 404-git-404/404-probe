package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/protocol"
)

var agentServerVersion = buildinfo.Current().Version

var ErrAgentAuthInvalid = errors.New("agent Server authentication is invalid")
var ErrAgentDeleted = errors.New("Agent has been deleted")
var ErrAgentReattached = errors.New("Agent has been replaced by reattachment")

type agentAuthenticationKey struct{}

type agentAuthentication struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// One cancellation scope per authentication attempt. This leaves the shared
// HTTP client and Clash/probe-target requests alone.
func withAgentAuthentication(parent context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	state := &agentAuthentication{ctx: ctx, cancel: cancel}
	return context.WithValue(ctx, agentAuthenticationKey{}, state), cancel
}

// Only Agent-to-Server authenticated call sites use this boundary. Existing
// HTTP timeouts and response limits still apply; a 401 does not require a
// readable/recognized error message. Only revoked, deleted and replaced
// credentials are terminal.
func doAgentServerRequest(client *http.Client, request *http.Request) (*http.Response, error) {
	state, _ := request.Context().Value(agentAuthenticationKey{}).(*agentAuthentication)
	if state != nil && state.ctx.Err() != nil {
		return nil, context.Cause(state.ctx)
	}
	if request.Context().Err() != nil {
		return nil, context.Cause(request.Context())
	}
	request.Header.Set(protocol.AgentVersionHeader, agentServerVersion)
	response, err := client.Do(request)
	if err != nil || state == nil || response.StatusCode != http.StatusUnauthorized {
		return response, err
	}
	// The original request context/client timeout bounds a real response body.
	// Keep classification small, close it, and never log arbitrary response text.
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
	_ = response.Body.Close()
	if state.ctx.Err() != nil {
		return nil, context.Cause(state.ctx)
	}
	if request.Context().Err() != nil {
		return nil, context.Cause(request.Context())
	}
	cause := ErrAgentAuthInvalid
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if readErr == nil && len(body) <= 4096 && json.Unmarshal(body, &envelope) == nil {
		switch envelope.Error.Code {
		case "agent_revoked":
			cause = ErrAgentRevoked
		case protocol.AgentDeletedCode:
			cause = ErrAgentDeleted
		case protocol.AgentReattachedCode:
			cause = ErrAgentReattached
		}
	}
	state.cancel(cause)
	return nil, context.Cause(state.ctx)
}

func authenticationFailure(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, ErrAgentAuthInvalid) || errors.Is(cause, ErrAgentRevoked) ||
		errors.Is(cause, ErrAgentDeleted) || errors.Is(cause, ErrAgentReattached) {
		return cause
	}
	return nil
}

func authRetryDelay(failures int) time.Duration {
	steps := [...]int{60, 120, 300, 600} // seconds
	base := steps[min(failures, len(steps)-1)]
	spread := base / 10
	return time.Duration(base-spread+rand.IntN(2*spread+1)) * time.Second
}
