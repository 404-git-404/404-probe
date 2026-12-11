package storage

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestMigration55AddsClockSettingsFromSchema53And54(t *testing.T) {
	if currentSchemaVersion != 55 || minimumUpgradeSchemaVersion != 53 {
		t.Fatalf("schema bounds = %d..%d", minimumUpgradeSchemaVersion, currentSchemaVersion)
	}
	for _, from := range []int{53, 54} {
		t.Run(fmt.Sprintf("from_%d", from), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "clock.db")
			s, id, _ := testStore(t, path)
			if from == 53 {
				rewindV182Fixture(t, s.db)
			} else if _, err := s.db.Exec(`DROP TABLE clock_settings; DELETE FROM schema_migrations WHERE version=55`); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var applied, agents int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=55`).Scan(&applied); err != nil || applied != 1 {
				t.Fatalf("migration 55 rows = %d, %v", applied, err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agents WHERE id=?`, id).Scan(&agents); err != nil || agents != 1 {
				t.Fatalf("existing agent after upgrade: %d, %v", agents, err)
			}
			if cities, err := s.ClockCities(t.Context()); err != nil || len(cities) != 0 {
				t.Fatalf("fresh clock settings = %v, %v", cities, err)
			}
			want := []ClockCity{{ClockLocation: ClockLocation{Name: "东京", Country: "日本", Latitude: 35.69, Longitude: 139.69, Timezone: "Asia/Tokyo"},
				Weather: &ClockWeather{TemperatureC: 8.4, WeatherCode: 3, UpdatedAt: 1}}}
			if err := s.SaveClockCities(t.Context(), want); err != nil {
				t.Fatal(err)
			}
			got, err := s.ClockCities(t.Context())
			if err != nil || len(got) != 1 || got[0].Weather == nil || *got[0].Weather != *want[0].Weather || got[0].ClockLocation != want[0].ClockLocation {
				t.Fatalf("round trip = %+v, %v", got, err)
			}
			var check string
			if err := s.db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
				t.Fatalf("integrity = %q, %v", check, err)
			}
		})
	}
}
