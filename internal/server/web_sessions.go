package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/panelproto"
	"404-probe/internal/storage"
)

const nearbySessionsID = "nearby"

func webPasswordCheck(credential storage.WebCredential) string {
	sum := sha256.Sum256([]byte(credential.PasswordHash))
	return strconv.FormatInt(credential.Revision, 10) + "-" + hex.EncodeToString(sum[:])
}

func (s *webSession) storageRow(credential storage.WebCredential) storage.WebSession {
	return storage.WebSession{
		ID: s.id, TokenHash: []byte(s.key), DeviceType: s.deviceType, DeviceName: s.deviceName,
		Created: s.createdAt.UnixMilli(), Seen: s.lastSeen.UnixMilli(), Expires: s.expiresAt.UnixMilli(),
		Origin: s.origin, PolicyRevision: s.policyRev, PasswordCheck: webPasswordCheck(credential),
	}
}

func (w *webAuthenticator) loadRememberedSessions(ctx context.Context, now time.Time) error {
	rows, err := w.store.WebSessions(ctx)
	if err != nil || len(rows) == 0 {
		return err
	}
	credential, err := w.currentCredential(ctx)
	if err != nil {
		return err
	}
	check := webPasswordCheck(credential)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Seen != rows[j].Seen {
			return rows[i].Seen > rows[j].Seen
		}
		return rows[i].Created > rows[j].Created
	})
	for _, row := range rows {
		session := &webSession{
			id: row.ID, key: string(row.TokenHash), deviceType: row.DeviceType, deviceName: row.DeviceName,
			createdAt: time.UnixMilli(row.Created), lastSeen: time.UnixMilli(row.Seen),
			expiresAt: time.UnixMilli(row.Expires), lastTouchAttempt: time.UnixMilli(row.Seen),
			remembered: true, origin: row.Origin, policyRev: row.PolicyRevision, credRev: credential.Revision,
			done: make(chan struct{}),
		}
		if row.PasswordCheck != check || !now.Before(session.expiresAt) ||
			len(w.sessions) >= webSessionLimit || !w.sessionOriginAllowed(ctx, session) {
			if err := w.store.DeleteWebSession(ctx, row.ID); err != nil {
				return err
			}
			continue
		}
		// The first authenticated request supplies the key material for CSRF.
		w.sessions[session.key] = session
	}
	return nil
}

func webDeviceName(userAgent string, multiTouch bool) (deviceType, name string) {
	ua := strings.ToLower(userAgent)
	device := "其他设备"
	deviceType = "computer"
	switch {
	case strings.Contains(ua, "ipad"), multiTouch && strings.Contains(ua, "macintosh") && !strings.Contains(ua, "iphone"):
		device, deviceType = "iPad", "tablet"
	case strings.Contains(ua, "iphone"):
		device, deviceType = "iPhone", "phone"
	case strings.Contains(ua, "android"):
		device, deviceType = "Android", "tablet"
		if strings.Contains(ua, "mobile") {
			deviceType = "phone"
		}
	case strings.Contains(ua, "windows"):
		device = "Windows"
	case strings.Contains(ua, "macintosh"), strings.Contains(ua, "mac os"):
		device = "Mac"
	case strings.Contains(ua, "linux"):
		device = "Linux"
	}

	browser := "其他浏览器"
	switch {
	case strings.Contains(ua, "edg/"), strings.Contains(ua, "edge/"), strings.Contains(ua, "edga/"), strings.Contains(ua, "edgios/"):
		browser = "Edge"
	case strings.Contains(ua, "firefox/"), strings.Contains(ua, "fxios/"):
		browser = "Firefox"
	case strings.Contains(ua, "chrome/"), strings.Contains(ua, "crios/"):
		browser = "Chrome"
	case strings.Contains(ua, "safari/"):
		browser = "Safari"
	}
	return deviceType, device + " · " + browser
}

func (a *App) webSessionRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/web/sessions", a.requireWebSession(http.HandlerFunc(a.handleWebSessions), true))
	mux.Handle("POST /api/v1/web/sessions/revoke", a.requireWebMutation(http.HandlerFunc(a.handleRevokeWebSessions)))
	mux.Handle("POST /api/v1/web/confirm-password", a.requireWebMutation(http.HandlerFunc(a.handleConfirmWebPassword)))
}

type webSessionView struct {
	ID         string `json:"id"`
	DeviceType string `json:"device_type"`
	DeviceName string `json:"device_name"`
	LastSeen   int64  `json:"last_seen"`
	ExpiresAt  int64  `json:"expires_at"`
	Current    bool   `json:"current"`
	Remembered bool   `json:"remembered"`
	Nearby     int    `json:"nearby_count,omitempty"`
}

func (a *App) handleWebSessions(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "invalid sessions query")
		return
	}
	auth := a.webAuth
	current := webSessionFromContext(r.Context())
	views := make([]webSessionView, 0)
	nearby := webSessionView{ID: nearbySessionsID, DeviceType: "computer", DeviceName: "就近访问"}
	auth.mu.Lock()
	auth.pruneSessionsLocked(a.now())
	for key, session := range auth.sessions {
		if session.credRev != current.credRev || session.policyRev != current.policyRev ||
			session.passwordFailures >= webPasswordAttemptLimit {
			continue
		}
		if strings.HasPrefix(key, panelSessionPrefix) {
			nearby.Nearby++
			nearby.Current = nearby.Current || session == current
			nearby.LastSeen = max(nearby.LastSeen, session.lastSeen.UnixMilli())
			continue
		}
		views = append(views, webSessionView{ID: session.id, DeviceType: session.deviceType, DeviceName: session.deviceName,
			LastSeen: session.lastSeen.UnixMilli(), ExpiresAt: sessionDeadline(session).UnixMilli(),
			Current: session == current, Remembered: session.remembered})
	}
	auth.mu.Unlock()
	if nearby.Nearby > 0 {
		views = append(views, nearby)
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Current != views[j].Current {
			return views[i].Current
		}
		if views[i].LastSeen != views[j].LastSeen {
			return views[i].LastSeen > views[j].LastSeen
		}
		return views[i].ID < views[j].ID
	})
	writeJSON(w, http.StatusOK, struct {
		Sessions []webSessionView `json:"sessions"`
	}{views})
}

func decodeWebSessionJSON(w http.ResponseWriter, r *http.Request, limit int64, dest any) bool {
	if !hasJSONContentType(r) || r.URL.RawQuery != "" || r.URL.EscapedPath() != r.URL.Path {
		return false
	}
	body, err := readBoundedBody(w, r, limit)
	if err != nil {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dest) == nil && ensureJSONEOF(decoder) == nil
}

func (a *App) handleRevokeWebSessions(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID  *string `json:"id"`
		All *bool   `json:"all"`
	}
	if !decodeWebSessionJSON(w, r, 1024, &request) ||
		(request.All == nil && (request.ID == nil || *request.ID != nearbySessionsID && !validWebToken(*request.ID))) ||
		(request.All != nil && (!*request.All || request.ID != nil)) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid session revocation")
		return
	}
	current := webSessionFromContext(r.Context())
	now := a.now()
	var id string
	if request.ID != nil {
		id = *request.ID
	}
	currentEnded, err := a.webAuth.revokeBrowserSessions(r.Context(), current, id, request.All != nil)
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not end sessions")
		return
	}
	if a.panel != nil && (request.All != nil || id == nearbySessionsID) {
		a.revokePanelSessions([]panelproto.Revocation{panelproto.RevokeAllSessions(now)})
	}
	if currentEnded {
		a.webAuth.clearSessionCookie(w)
		a.clearPanelCookie(w, webTargetFromContext(r))
	}
	writeJSON(w, http.StatusOK, struct {
		CurrentEnded bool `json:"current_ended"`
	}{currentEnded})
}

func (w *webAuthenticator) revokeBrowserSessions(ctx context.Context, current *webSession, id string, all bool) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if id == nearbySessionsID {
		return strings.HasPrefix(current.key, panelSessionPrefix), nil
	}
	if all {
		if err := w.store.ClearWebSessions(ctx); err != nil {
			return false, err
		}
		for key, session := range w.sessions {
			if !strings.HasPrefix(key, panelSessionPrefix) {
				w.removeSessionLocked(session)
			}
		}
		return true, nil
	}
	for _, session := range w.sessions {
		if session.id == id {
			return session == current, w.revokeSessionLocked(ctx, session)
		}
	}
	return false, nil
}
