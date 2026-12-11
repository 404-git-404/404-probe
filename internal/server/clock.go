package server

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"404-probe/internal/storage"
)

const (
	clockMaxCities       = 6
	clockWeatherInterval = 30 * time.Minute
)

type clockService struct {
	meteo     openMeteo
	wake      chan struct{}
	mu        sync.Mutex // Serializes list replacement and weather writes.
	pending   map[storage.ClockLocation]bool
	logMu     sync.Mutex
	lastError map[string]time.Time
}

func newClockService() clockService {
	return clockService{
		meteo: openMeteo{
			client:      &http.Client{Timeout: 10 * time.Second},
			forecastURL: "https://api.open-meteo.com/v1/forecast",
			searchURL:   "https://geocoding-api.open-meteo.com/v1/search",
		},
		wake:      make(chan struct{}, 1),
		pending:   make(map[storage.ClockLocation]bool),
		lastError: make(map[string]time.Time),
	}
}

func validClockText(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 40
}

func validClockLocation(city storage.ClockLocation) bool {
	// Country is optional but is stored and returned verbatim, so bound it like the name.
	if !validClockText(city.Name) || !utf8.ValidString(city.Country) || utf8.RuneCountInString(city.Country) > 40 ||
		len(city.Timezone) > 64 || math.IsNaN(city.Latitude) || math.IsNaN(city.Longitude) ||
		city.Latitude < -90 || city.Latitude > 90 || city.Longitude < -180 || city.Longitude > 180 ||
		city.Timezone == "" || city.Timezone == "Local" {
		return false
	}
	_, err := time.LoadLocation(city.Timezone)
	return err == nil
}

func (a *App) replaceClockCities(ctx context.Context, cities []storage.ClockCity) error {
	c := &a.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	old, err := a.store.ClockCities(ctx)
	if err != nil {
		return err
	}
	known := make(map[storage.ClockLocation]*storage.ClockWeather, len(old))
	for _, city := range old {
		known[city.ClockLocation] = city.Weather
	}
	pending := make(map[storage.ClockLocation]bool)
	for i, city := range cities {
		weather, existed := known[city.ClockLocation]
		cities[i].Weather = weather
		if !existed || c.pending[city.ClockLocation] {
			pending[city.ClockLocation] = true
		}
	}
	if err := a.store.SaveClockCities(ctx, cities); err != nil {
		return err
	}
	c.pending = pending
	if len(pending) != 0 {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (a *App) runClockWeather() {
	ticker := time.NewTicker(clockWeatherInterval)
	defer ticker.Stop()
	a.refreshClockWeather(a.shutdown, true)
	for {
		select {
		case <-a.shutdown.Done():
			return
		case <-ticker.C:
			a.refreshClockWeather(a.shutdown, true)
		case <-a.clock.wake:
			a.refreshClockWeather(a.shutdown, false)
		}
	}
}

func (a *App) refreshClockWeather(ctx context.Context, all bool) {
	c := &a.clock
	c.mu.Lock()
	cities, err := a.store.ClockCities(ctx)
	locations := make([]storage.ClockLocation, 0, len(cities))
	for _, city := range cities {
		if all || c.pending[city.ClockLocation] {
			locations = append(locations, city.ClockLocation)
		}
	}
	if err == nil {
		clear(c.pending)
	}
	c.mu.Unlock()
	if err != nil {
		a.logClockError(ctx, "weather storage", err)
		return
	}
	if len(locations) == 0 {
		return
	}
	weather, err := c.meteo.forecast(ctx, locations, a.now)
	if err != nil {
		a.logClockError(ctx, "forecast", err)
	}
	if len(weather) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A PUT may have replaced or reordered the list during the HTTP request.
	cities, err = a.store.ClockCities(ctx)
	if err != nil {
		a.logClockError(ctx, "weather storage", err)
		return
	}
	changed := false
	for i, city := range cities {
		if update := weather[city.ClockLocation]; update != nil {
			cities[i].Weather = update
			changed = true
		}
	}
	if changed {
		if err := a.store.SaveClockCities(ctx, cities); err != nil {
			a.logClockError(ctx, "weather storage", err)
		}
	}
}

func (a *App) logClockError(ctx context.Context, operation string, err error) {
	if ctx.Err() != nil {
		return
	}
	reason := "storage"
	var upstream meteoError
	if errors.As(err, &upstream) {
		reason = string(upstream)
	}
	key := operation + "/" + reason
	now := a.now()
	a.clock.logMu.Lock()
	defer a.clock.logMu.Unlock()
	if last, exists := a.clock.lastError[key]; exists && now.Sub(last) < time.Hour {
		return
	}
	a.clock.lastError[key] = now
	a.logger.Warn("clock request failed", "operation", operation, "reason", reason)
}
