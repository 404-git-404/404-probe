package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type ClockLocation struct {
	Name      string  `json:"name"`
	Country   string  `json:"country"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Timezone  string  `json:"timezone"`
}

type ClockWeather struct {
	TemperatureC float64 `json:"temperature_c"`
	WeatherCode  int     `json:"weather_code"`
	UpdatedAt    int64   `json:"updated_at"`
}

type ClockCity struct {
	ClockLocation
	Weather *ClockWeather `json:"weather"`
}

func migrateClock55Tx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		CREATE TABLE clock_settings (id INTEGER PRIMARY KEY CHECK(id=1), cities TEXT NOT NULL);
		INSERT INTO schema_migrations(version,applied_at) VALUES(55,unixepoch()*1000);
	`)
	return err
}

func (s *Store) ClockCities(ctx context.Context) ([]ClockCity, error) {
	cities := []ClockCity{}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT cities FROM clock_settings WHERE id=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cities, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &cities); err != nil {
		return nil, err
	}
	return cities, nil
}

func (s *Store) SaveClockCities(ctx context.Context, cities []ClockCity) error {
	raw, err := json.Marshal(cities)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO clock_settings(id,cities) VALUES(1,?)
		ON CONFLICT(id) DO UPDATE SET cities=excluded.cities`, string(raw))
	return err
}
