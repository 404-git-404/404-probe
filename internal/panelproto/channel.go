package panelproto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"
)

// The channel is GET StreamPath, an event stream from the Server. RevokePath
// takes logouts from a panel program.
const (
	StreamPath = "/api/v1/ha/panel/stream"
	RevokePath = "/api/v1/ha/panel/revoke"
)

// Channel events. Every other event name is a page event passed on unchanged.
const (
	EventHello      = "hello"
	EventCredential = "credential"
	EventRevoked    = "revoked"
	EventInvalidate = "invalidate" // a change was made through this Server
	EventHeartbeat  = "heartbeat"
)

// Hello is the first event on the channel.
type Hello struct {
	Version    string       `json:"version"`
	Commit     string       `json:"commit,omitempty"`
	Node       string       `json:"node"`
	Term       uint64       `json:"term"`
	Credential Credential   `json:"credential"`
	Revoked    []Revocation `json:"revoked"`
}

// Credential is the current password hash. Version changes whenever the hash or
// its revision does, and ends every session made under another one.
type Credential struct {
	Version string `json:"version"`
	Hash    string `json:"hash"`
}

// Revocation is a logged-out session, kept until it would have ended anyway.
type Revocation struct {
	Session string `json:"session"`
	Expires int64  `json:"expires"` // Unix milliseconds
}

// AllSessions is a revocation marker for every session created at or before
// the logout. It travels and expires through the same channel as a single ID.
const AllSessions = "all"

func RevokeAllSessions(now time.Time) Revocation {
	return Revocation{Session: AllSessions, Expires: now.Add(SessionLifetime + ReadMaxAge).UnixMilli()}
}

func SessionRevoked(revoked map[string]int64, id string, created, now time.Time) bool {
	if revoked[id] > now.UnixMilli() {
		return true
	}
	expires := revoked[AllSessions]
	return expires > now.UnixMilli() &&
		created.UnixMilli() <= expires-(SessionLifetime+ReadMaxAge).Milliseconds()
}

// Telemetry reports whether an "agent" event only carries a runtime sample. The
// page tells the two apart by the same keys (agent-state.js fullEvent).
func Telemetry(data []byte) (agentID string, telemetry bool) {
	var event map[string]json.RawMessage
	if json.Unmarshal(data, &event) != nil {
		return "", false
	}
	_ = json.Unmarshal(event["agent_id"], &agentID)
	for _, key := range []string{"created_at", "revoked", "management", "outbounds", "google_status", "security", "plan"} {
		if _, full := event[key]; full {
			return agentID, false
		}
	}
	return agentID, agentID != ""
}

// PageEvent names the event stream line for a payload the Server publishes.
func PageEvent(data []byte) string {
	var kind struct {
		Event string `json:"event"`
	}
	if json.Unmarshal(data, &kind) == nil && (kind.Event == "organization" || kind.Event == "dashboard") {
		return kind.Event
	}
	return "agent"
}

// CredentialVersion identifies one password hash at one revision. The hash is
// part of it so that a reset of the password file, which may keep revision 0,
// still ends the sessions made under the old password.
func CredentialVersion(revision int64, hash string) string {
	sum := sha256.Sum256([]byte(hash))
	return strconv.FormatInt(revision, 10) + "-" + hex.EncodeToString(sum[:8])
}

// SessionLifetime is the longest a panel session lasts, and so how long a
// logout has to be remembered.
const (
	SessionIdle     = 30 * time.Minute
	SessionLifetime = 12 * time.Hour
)

// CookieNames are the panel's session and login cookies; the __Host- form needs
// https, plain names serve loopback development.
func CookieNames(secure bool) (session, login string) {
	if secure {
		return "__Host-404-probe-panel", "__Host-404-probe-panel-login"
	}
	return "404-probe-dev-panel", "404-probe-dev-panel-login"
}

// Headers between the Worker, the browser and the panel program.
const (
	HeaderWorkerKey = "X-404-Probe-Worker-Key"
	HeaderNode      = "X-404-Probe-Node" // on every answer of a panel program
	HeaderWorkerAt  = "X-404-Sent-At"    // Unix milliseconds, added by the Worker to changes
)

// WorkerKeyText is the form of the Worker key in its header.
func WorkerKeyText(key Key) string { return base64.RawURLEncoding.EncodeToString(key) }
