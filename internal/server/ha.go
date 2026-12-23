package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"404-probe/internal/ha"
)

func WithHAAuthority(authority *ha.Authority) Option {
	return func(app *App) error { app.haAuthority = authority; return nil }
}

func (a *App) haRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/ha/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if a.haAuthority == nil {
			http.NotFound(w, r)
			return
		}
		if !a.haAuthority.Serving() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]uint64{"term": a.haAuthority.Lease().Term})
	})
	mux.Handle("GET /api/v1/web/ha", a.requireWebSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if a.haAuthority == nil {
			writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
			return
		}
		writeJSON(w, http.StatusOK, a.haAuthority.Dashboard())
	}), true))
	mux.Handle("PUT /api/v1/web/ha/settings", a.requireWebMutation(http.HandlerFunc(a.handleHASettings)))
}

func (a *App) handleHASettings(w http.ResponseWriter, r *http.Request) {
	if a.haAuthority == nil {
		writeJobError(w, http.StatusNotFound, "ha_disabled", "未开启主备")
		return
	}
	var change struct {
		Auto *bool `json:"auto_failover"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&change) != nil || change.Auto == nil || ensureJSONEOF(decoder) != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "无效的自动切换设置")
		return
	}
	status := http.StatusOK
	switch err := a.haAuthority.SetAuto(r.Context(), *change.Auto); {
	case err == nil:
	case errors.Is(err, ha.ErrPending):
		status = http.StatusAccepted
	case errors.Is(err, ha.ErrNoStandby):
		writeJobError(w, http.StatusConflict, "ha_no_standby", ha.ErrNoStandby.Error())
		return
	case errors.Is(err, ha.ErrR2Denied):
		writeJobError(w, http.StatusServiceUnavailable, "ha_r2_offline", ha.ErrR2Denied.Error())
		return
	default:
		writeJobError(w, http.StatusServiceUnavailable, "ha_r2_offline", ha.ErrLeaseOffline.Error())
		return
	}
	view := a.haAuthority.Dashboard()
	if status == http.StatusAccepted {
		view.AutoFailover, view.Pending = *change.Auto, true
	}
	writeJSON(w, status, view)
}

func WithHAStatus(status func() ha.Status) Option {
	return func(app *App) error {
		app.haStatus = status
		return nil
	}
}

func (a *App) HAStatus() ha.Status {
	if a.haStatus == nil {
		return ha.Status{}
	}
	return a.haStatus()
}
