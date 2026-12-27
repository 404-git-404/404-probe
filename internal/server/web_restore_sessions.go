package server

import (
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/webdomain"
)

type restoreWebSession struct {
	Key, CSRF, Origin  string
	Created, Seen      time.Time
	Policy, Credential int64
	PasswordFailures   int
}

func (a *App) checkpointRestoreSessions() {
	if a.offsiteBackup == nil {
		return
	}
	id := a.offsiteBackup.RestoreHandoffForShutdown()
	path := a.offsiteBackup.SessionCheckpointPath(id)
	if path == "" {
		return
	}
	auth := a.webAuth
	auth.mu.Lock()
	auth.pruneSessionsLocked(a.now())
	saved := make([]restoreWebSession, 0, len(auth.sessions))
	for key, s := range auth.sessions {
		if strings.HasPrefix(key, panelSessionPrefix) {
			continue // the panel holds these, and signs them again
		}
		saved = append(saved, restoreWebSession{
			Key: hex.EncodeToString([]byte(s.key)), CSRF: s.csrfToken, Origin: s.origin,
			Created: s.createdAt, Seen: s.lastSeen, Policy: s.policyRev, Credential: s.credRev,
			PasswordFailures: s.passwordFailures,
		})
	}
	auth.mu.Unlock()
	if err := backup.WriteRestoreJSON(filepath.Dir(path), filepath.Base(path), saved, -1, -1); err != nil {
		a.logger.Warn("could not checkpoint Web sessions for backup restore")
	}
}

func (a *App) prepareRestoreSession() bool {
	if a.offsiteBackup == nil || a.webAuth == nil {
		return false
	}
	a.restoreSessionMu.Lock()
	defer a.restoreSessionMu.Unlock()
	status, restarting := a.offsiteBackup.RestoreStatus(false)
	if restarting || status.State != "succeeded" && status.State != "failed" {
		return restarting
	}
	path := a.offsiteBackup.SessionCheckpointPath(status.ID)
	if path == "" {
		return false
	}
	defer os.Remove(path)
	if !a.offsiteBackup.RestoreAllowsSessionResume(status.ID) {
		return false
	}
	var saved []restoreWebSession
	if backup.ReadRestoreSessions(path, &saved) != nil || len(saved) > webSessionLimit {
		return false
	}
	auth := a.webAuth
	auth.mu.Lock()
	defer auth.mu.Unlock()
	now := a.now()
	auth.pruneSessionsLocked(now)
	for _, entry := range saved {
		key, err := hex.DecodeString(entry.Key)
		s := &webSession{key: string(key), csrfToken: entry.CSRF, origin: entry.Origin,
			createdAt: entry.Created, lastSeen: entry.Seen, policyRev: entry.Policy, credRev: entry.Credential,
			passwordFailures: entry.PasswordFailures, done: make(chan struct{})}
		if err == nil && len(key) == 32 && validWebToken(s.csrfToken) && !s.lastSeen.Before(s.createdAt) &&
			!s.lastSeen.After(now) && now.Before(sessionDeadline(s)) &&
			auth.sessions[s.key] == nil && len(auth.sessions) < webSessionLimit {
			auth.sessions[s.key] = s
		}
	}
	return false
}

// Only the existing polling browser can see the temporary 503 before the
// replacement Server can authenticate it. A normal login is still required
// to read the result.
func (a *App) validRestorePollingSession(r *http.Request) bool {
	cookie, err := r.Cookie(a.webAuth.sessionCookieName())
	if err != nil || !validWebToken(cookie.Value) {
		return false
	}
	status, _ := a.offsiteBackup.RestoreStatus(false)
	path := a.offsiteBackup.SessionCheckpointPath(status.ID)
	var saved []restoreWebSession
	if path == "" || backup.ReadRestoreSessions(path, &saved) != nil {
		return false
	}
	key := hex.EncodeToString([]byte(webTokenKey(cookie.Value)))
	for _, entry := range saved {
		if entry.Key != key {
			continue
		}
		origin, err := webdomain.ParseRequestOrigin(entry.Origin)
		if err != nil {
			return false
		}
		target, err := webdomain.TargetOrigin(origin.Scheme, r.Host)
		return err == nil && target.String() == entry.Origin &&
			a.now().Before(sessionDeadline(&webSession{createdAt: entry.Created, lastSeen: entry.Seen}))
	}
	return false
}
