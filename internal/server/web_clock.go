package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"404-probe/internal/storage"
)

type clockView struct {
	Cities []storage.ClockCity `json:"cities"`
}

func (a *App) handleGetClock(w http.ResponseWriter, r *http.Request) {
	cities, err := a.store.ClockCities(r.Context())
	if err != nil {
		a.logClockError(r.Context(), "read settings", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read clock settings")
		return
	}
	writeJSON(w, http.StatusOK, clockView{Cities: cities})
}

func (a *App) handlePutClock(w http.ResponseWriter, r *http.Request) {
	body, err := readBoundedBody(w, r, 32<<10)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	cities, valid := parseClockCities(body)
	if !valid {
		writeJobError(w, http.StatusBadRequest, "invalid_cities", "invalid clock city list")
		return
	}
	if err := a.replaceClockCities(r.Context(), cities); err != nil {
		a.logClockError(r.Context(), "save settings", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not update clock settings")
		return
	}
	writeJSON(w, http.StatusOK, clockView{Cities: cities})
}

func parseClockCities(body []byte) ([]storage.ClockCity, bool) {
	var request struct {
		Cities []struct {
			Name      string   `json:"name"`
			Country   string   `json:"country"`
			Latitude  *float64 `json:"latitude"`
			Longitude *float64 `json:"longitude"`
			Timezone  string   `json:"timezone"`
		} `json:"cities"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || ensureJSONEOF(decoder) != nil || request.Cities == nil || len(request.Cities) > clockMaxCities {
		return nil, false
	}
	cities := make([]storage.ClockCity, 0, len(request.Cities))
	for _, v := range request.Cities {
		if v.Latitude == nil || v.Longitude == nil {
			return nil, false
		}
		location := storage.ClockLocation{Name: v.Name, Country: v.Country, Latitude: *v.Latitude, Longitude: *v.Longitude, Timezone: v.Timezone}
		if !validClockLocation(location) {
			return nil, false
		}
		cities = append(cities, storage.ClockCity{ClockLocation: location})
	}
	return cities, true
}

func (a *App) handleClockSearch(w http.ResponseWriter, r *http.Request) {
	session := webSessionFromContext(r.Context())
	if !session.allowClockSearch(a.now()) {
		w.Header().Set("Retry-After", "1")
		writeJobError(w, http.StatusTooManyRequests, "rate_limited", "too many city searches")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if !validClockText(query) {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "provide a city name of 1 to 40 characters")
		return
	}
	results, err := a.clock.meteo.search(r.Context(), query)
	if err != nil {
		a.logClockError(r.Context(), "geocoding", err)
		writeJobError(w, http.StatusBadGateway, "search_failed", "city search is unavailable")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Results []clockSearchResult `json:"results"`
	}{Results: results})
}

func (s *webSession) allowClockSearch(now time.Time) bool {
	s.clockSearchMu.Lock()
	defer s.clockSearchMu.Unlock()
	if !s.clockSearch[0].IsZero() && now.Sub(s.clockSearch[0]) < time.Second {
		return false
	}
	s.clockSearch[0], s.clockSearch[1] = s.clockSearch[1], now
	return true
}
