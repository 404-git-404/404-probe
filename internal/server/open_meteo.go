package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/storage"
)

type openMeteo struct {
	client                 *http.Client
	forecastURL, searchURL string
}

type meteoError string

func (e meteoError) Error() string { return string(e) }

type openMeteoCurrent struct {
	Current *struct {
		Temperature *float64 `json:"temperature_2m"`
		Code        *int     `json:"weather_code"`
	} `json:"current"`
}

type clockSearchResult struct {
	id int64
	storage.ClockLocation
	Admin1 string `json:"admin1"`
}

func (m openMeteo) forecast(ctx context.Context, cities []storage.ClockLocation, now func() time.Time) (map[storage.ClockLocation]*storage.ClockWeather, error) {
	lat, lon := make([]string, len(cities)), make([]string, len(cities))
	for i, city := range cities {
		lat[i] = strconv.FormatFloat(city.Latitude, 'f', -1, 64)
		lon[i] = strconv.FormatFloat(city.Longitude, 'f', -1, 64)
	}
	query := url.Values{
		"latitude": {strings.Join(lat, ",")}, "longitude": {strings.Join(lon, ",")},
		"current": {"temperature_2m,weather_code"},
	}
	var raw json.RawMessage
	if err := m.get(ctx, m.forecastURL, query, &raw); err != nil {
		return nil, err
	}
	var records []openMeteoCurrent
	if len(raw) != 0 && raw[0] == '{' && len(cities) == 1 {
		records = make([]openMeteoCurrent, 1)
		if err := json.Unmarshal(raw, &records[0]); err != nil {
			return nil, meteoError("invalid response")
		}
	} else if err := json.Unmarshal(raw, &records); err != nil || len(records) != len(cities) {
		return nil, meteoError("invalid response")
	}
	updated := now().UnixMilli()
	weather := make(map[storage.ClockLocation]*storage.ClockWeather, len(cities))
	var err error
	for i, record := range records {
		if record.Current == nil || record.Current.Temperature == nil || record.Current.Code == nil {
			err = meteoError("missing current weather")
			continue
		}
		weather[cities[i]] = &storage.ClockWeather{
			TemperatureC: *record.Current.Temperature, WeatherCode: *record.Current.Code, UpdatedAt: updated,
		}
	}
	return weather, err
}

func (m openMeteo) searchName(ctx context.Context, query string) ([]clockSearchResult, error) {
	var wire struct {
		Error   bool `json:"error"`
		Results []struct {
			ID        int64    `json:"id"`
			Name      string   `json:"name"`
			Admin1    string   `json:"admin1"`
			Country   string   `json:"country"`
			Latitude  *float64 `json:"latitude"`
			Longitude *float64 `json:"longitude"`
			Timezone  string   `json:"timezone"`
		} `json:"results"`
	}
	if err := m.get(ctx, m.searchURL, url.Values{"name": {query}, "language": {"zh"}, "count": {"10"}}, &wire); err != nil {
		return nil, err
	}
	if wire.Error {
		return nil, meteoError("search rejected")
	}
	results := make([]clockSearchResult, 0, min(10, len(wire.Results)))
	for _, r := range wire.Results {
		if r.Latitude == nil || r.Longitude == nil {
			continue
		}
		city := storage.ClockLocation{Name: r.Name, Country: r.Country, Latitude: *r.Latitude, Longitude: *r.Longitude, Timezone: r.Timezone}
		if validClockLocation(city) {
			results = append(results, clockSearchResult{id: r.ID, ClockLocation: city, Admin1: r.Admin1})
			if len(results) == 10 {
				break
			}
		}
	}
	return results, nil
}

func (m openMeteo) get(ctx context.Context, endpoint string, query url.Values, value any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return meteoError("invalid request")
	}
	res, err := m.client.Do(req)
	if err != nil {
		return meteoError("connection or timeout")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return meteoError(fmt.Sprintf("HTTP %d", res.StatusCode))
	}
	const maxMeteoBody = 256 << 10
	body, err := io.ReadAll(io.LimitReader(res.Body, maxMeteoBody+1))
	if err != nil || len(body) > maxMeteoBody || json.Unmarshal(body, value) != nil {
		return meteoError("invalid response")
	}
	return nil
}
