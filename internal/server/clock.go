package server

import (
	"context"
	"errors"
	"fmt"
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

var clockCityNames = [...]struct{ chinese, english string }{
	{"东京", "Tokyo"},
	{"大阪", "Osaka"},
	{"首尔", "Seoul"},
	{"新加坡", "Singapore"},
	{"香港", "Hong Kong"},
	{"台北", "Taipei"},
	{"洛杉矶", "Los Angeles"},
	{"圣何塞", "San Jose"},
	{"西雅图", "Seattle"},
	{"纽约", "New York"},
	{"芝加哥", "Chicago"},
	{"达拉斯", "Dallas"},
	{"迈阿密", "Miami"},
	{"伦敦", "London"},
	{"法兰克福", "Frankfurt am Main"},
	{"阿姆斯特丹", "Amsterdam"},
	{"巴黎", "Paris"},
	{"莫斯科", "Moscow"},
	{"悉尼", "Sydney"},
	{"北京", "Beijing"},
	{"上海", "Shanghai"},
	{"广州", "Guangzhou"},
	{"深圳", "Shenzhen"},
	{"柏林", "Berlin"},
	{"马德里", "Madrid"},
	{"罗马", "Rome"},
	{"华沙", "Warsaw"},
	{"斯德哥尔摩", "Stockholm"},
	{"苏黎世", "Zurich"},
	{"多伦多", "Toronto"},
	{"温哥华", "Vancouver"},
	{"圣保罗", "Sao Paulo"},
	{"迪拜", "Dubai"},
	{"孟买", "Mumbai"},
	{"曼谷", "Bangkok"},
	{"吉隆坡", "Kuala Lumpur"},
	{"雅加达", "Jakarta"},
	{"胡志明市", "Ho Chi Minh City"},
	{"马尼拉", "Manila"},
	{"墨尔本", "Melbourne"},
	{"奥克兰", "Auckland"},
	{"约翰内斯堡", "Johannesburg"},
	{"伊斯坦布尔", "Istanbul"},
	{"维也纳", "Vienna"},
	{"布鲁塞尔", "Brussels"},
	{"都柏林", "Dublin"},
	{"赫尔辛基", "Helsinki"},
	{"奥斯陆", "Oslo"},
	{"哥本哈根", "Copenhagen"},
	{"布拉格", "Prague"},
	{"基辅", "Kyiv"},
	{"华盛顿", "Washington"},
	{"亚特兰大", "Atlanta"},
	{"凤凰城", "Phoenix"},
	{"丹佛", "Denver"},
	{"波特兰", "Portland"},
	{"旧金山", "San Francisco"},
	{"阿什本", "Ashburn"},
	{"蒙特利尔", "Montreal"},
	{"墨西哥城", "Mexico City"},
	{"釜山", "Busan"},
	{"名古屋", "Nagoya"},
	{"福冈", "Fukuoka"},
	{"澳门", "Macau"},
	{"新德里", "New Delhi"},
	{"渥太华", "Ottawa"},
	{"堪培拉", "Canberra"},
	{"开罗", "Cairo"},
}

func clockEnglishName(query string) string {
	if utf8.RuneCountInString(query) >= 2 {
		for _, city := range clockCityNames {
			if strings.HasPrefix(city.chinese, query) {
				return city.english
			}
		}
	}
	return ""
}

func (m openMeteo) search(ctx context.Context, query string) ([]clockSearchResult, error) {
	english := clockEnglishName(query)
	if english == "" {
		return m.searchName(ctx, query)
	}
	var preferred []clockSearchResult
	var preferredErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		preferred, preferredErr = m.searchName(ctx, english)
	}()
	original, err := m.searchName(ctx, query)
	<-done
	if err != nil && preferredErr != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	results := make([]clockSearchResult, 0, 10)
	for _, city := range append(preferred, original...) {
		key := fmt.Sprint(city.id)
		if city.id == 0 {
			key = fmt.Sprintf("%.2f,%.2f,%s", city.Latitude, city.Longitude, city.Country)
		}
		if !seen[key] {
			seen[key] = true
			results = append(results, city)
			if len(results) == 10 {
				break
			}
		}
	}
	return results, nil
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
