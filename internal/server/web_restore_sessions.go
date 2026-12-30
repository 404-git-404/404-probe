package server

import (
	"crypto/sha256"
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
	Key, Origin      string
	CSRF             string    `json:",omitempty"`
	Created          time.Time `json:",omitzero"`
	Seen             time.Time `json:",omitzero"`
	Policy           int64     `json:",omitempty"`
	Credential       int64     `json:",omitempty"`
	PasswordFailures int       `json:",omitempty"`
	ID               string    `json:",omitempty"`
	DeviceType       string    `json:",omitempty"`
	DeviceName       string    `json:",omitempty"`
	Remembered       bool      `json:",omitempty"`
	Expires          time.Time `json:",omitzero"`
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
	if err := a.webAuth.writeRestoreSessions(path, a.now()); err != nil {
		a.logger.Warn("could not checkpoint Web sessions for backup restore")
	}
}

func (auth *webAuthenticator) writeRestoreSessions(path string, now time.Time) error {
	auth.mu.Lock()
	auth.pruneSessionsLocked(now)
	saved := make([]restoreWebSession, 0, len(auth.sessions))
	for key, s := range auth.sessions {
		if strings.HasPrefix(key, panelSessionPrefix) {
			continue // the panel holds these, and signs them again
		}
		key := hex.EncodeToString([]byte(s.key))
		if s.remembered {
			// These entries only identify an existing polling browser. Keep
			// them compact so both sets fit in the 16 KiB checkpoint.
			if s.passwordFailures < webPasswordAttemptLimit {
				saved = append(saved, restoreWebSession{Key: key, Origin: restoreOriginDigest(s.origin),
					Remembered: true, Expires: s.expiresAt})
			}
			continue
		}
		saved = append(saved, restoreWebSession{
			Key: key, Origin: s.origin, CSRF: s.csrfToken,
			Created: s.createdAt, Seen: s.lastSeen, Policy: s.policyRev, Credential: s.credRev,
			PasswordFailures: s.passwordFailures, ID: s.id, DeviceType: s.deviceType, DeviceName: s.deviceName,
		})
	}
	auth.mu.Unlock()
	return backup.WriteRestoreJSON(filepath.Dir(path), filepath.Base(path), saved, -1, -1)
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
	a.webAuth.resumeRestoreSessions(path, a.now())
	return false
}

func (auth *webAuthenticator) resumeRestoreSessions(path string, now time.Time) {
	var saved []restoreWebSession
	if backup.ReadRestoreSessions(path, &saved) != nil || len(saved) > 2*webSessionLimit {
		return
	}
	auth.mu.Lock()
	defer auth.mu.Unlock()
	auth.pruneSessionsLocked(now)
	count, _ := auth.oldestOwnSessionLocked(false)
	for _, entry := range saved {
		if entry.Remembered {
			continue // the original database already supplied these sessions
		}
		if count >= webSessionLimit {
			break
		}
		key, err := hex.DecodeString(entry.Key)
		if err != nil || len(key) != 32 {
			continue
		}
		if !validWebToken(entry.ID) {
			entry.ID, err = randomWebToken()
			if err != nil {
				continue
			}
			entry.DeviceType, entry.DeviceName = webDeviceName("", false)
		}
		s := &webSession{key: string(key), csrfToken: entry.CSRF, origin: entry.Origin,
			id: entry.ID, deviceType: entry.DeviceType, deviceName: entry.DeviceName,
			createdAt: entry.Created, lastSeen: entry.Seen, policyRev: entry.Policy, credRev: entry.Credential,
			passwordFailures: entry.PasswordFailures, done: make(chan struct{})}
		if validWebToken(s.csrfToken) && !s.lastSeen.Before(s.createdAt) &&
			!s.lastSeen.After(now) && now.Before(sessionDeadline(s)) &&
			auth.sessions[s.key] == nil {
			auth.sessions[s.key] = s
			count++
		}
	}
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
	return a.webAuth.validCheckpointSession(r.Host, cookie.Value, path, a.now())
}

func (auth *webAuthenticator) validCheckpointSession(host, cookie, path string, now time.Time) bool {
	var saved []restoreWebSession
	if path == "" || backup.ReadRestoreSessions(path, &saved) != nil || len(saved) > 2*webSessionLimit {
		return false
	}
	key := hex.EncodeToString([]byte(webTokenKey(cookie)))
	for _, entry := range saved {
		if entry.Key != key {
			continue
		}
		if entry.Remembered {
			target, err := webdomain.TargetOrigin(auth.publicOrigin.Scheme, host)
			return err == nil && restoreOriginDigest(target.String()) == entry.Origin &&
				now.Before(entry.Expires)
		}
		origin, err := webdomain.ParseRequestOrigin(entry.Origin)
		if err != nil {
			return false
		}
		target, err := webdomain.TargetOrigin(origin.Scheme, host)
		return err == nil && target.String() == entry.Origin &&
			entry.PasswordFailures < webPasswordAttemptLimit &&
			now.Before(sessionDeadline(&webSession{createdAt: entry.Created, lastSeen: entry.Seen}))
	}
	return false
}

func restoreOriginDigest(origin string) string {
	sum := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(sum[:])
}
