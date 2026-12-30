package server

import (
	"crypto/subtle"
	"net/http"
	"time"

	"404-probe/internal/auth"
)

const webConfirmPasswordTTL = 2 * time.Minute

func (a *App) handleConfirmWebPassword(w http.ResponseWriter, r *http.Request) {
	const message = "could not confirm password"
	session := webSessionFromContext(r.Context())
	if !session.remembered {
		writeJobError(w, http.StatusBadRequest, "invalid_request", message)
		return
	}
	var request struct {
		Password *webPasswordJSON `json:"password"`
	}
	if !decodeWebSessionJSON(w, r, 7<<10, &request) || request.Password == nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", message)
		return
	}
	wa := a.webAuth
	if !wa.beginPasswordCheck() {
		w.Header().Set("Retry-After", "1")
		writeJobError(w, http.StatusTooManyRequests, "busy", message)
		return
	}
	defer wa.endPasswordCheck()
	credential, err := wa.currentCredential(r.Context())
	if err != nil || credential.Revision != session.credRev || auth.ParsePasswordHash(credential.PasswordHash) != nil {
		writeJobError(w, http.StatusUnauthorized, "unauthorized", message)
		return
	}
	if !auth.VerifyPassword(credential.PasswordHash, []byte(*request.Password)) {
		a.writeWebPasswordFailure(w, r, session, message)
		return
	}
	plain, err := randomWebToken()
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", message)
		return
	}
	if !wa.setPasswordConfirmation(session, plain, a.now()) {
		writeJobError(w, http.StatusUnauthorized, "unauthorized", message)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Token string `json:"token"`
	}{plain})
}

func (w *webAuthenticator) setPasswordConfirmation(session *webSession, plain string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sessions[session.key] != session || session.passwordFailures >= webPasswordAttemptLimit || !now.Before(sessionDeadline(session)) {
		return false
	}
	session.passwordFailures = 0
	session.confirmKey = webTokenKey(plain)
	session.confirmExpires = now.Add(webConfirmPasswordTTL)
	return true
}

func (w *webAuthenticator) consumePasswordConfirmation(session *webSession, plain string, now time.Time) bool {
	if !validWebToken(plain) {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sessions[session.key] != session || session.passwordFailures >= webPasswordAttemptLimit ||
		!now.Before(sessionDeadline(session)) || !now.Before(session.confirmExpires) ||
		subtle.ConstantTimeCompare([]byte(session.confirmKey), []byte(webTokenKey(plain))) != 1 {
		return false
	}
	session.confirmKey = ""
	session.confirmExpires = time.Time{}
	return true
}

func (a *App) requireWebPasswordConfirmation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := webSessionFromContext(r.Context())
		if session.remembered {
			tokens := r.Header.Values("X-Confirm-Token")
			if len(tokens) != 1 || !a.webAuth.consumePasswordConfirmation(session, tokens[0], a.now()) {
				writeJobError(w, http.StatusForbidden, "password_required", "password confirmation required")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
