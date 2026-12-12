package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/storage"
)

const clockTokyo = `{"name":"东京","country":"日本","latitude":35.69,"longitude":139.69,"timezone":"Asia/Tokyo"}`
const clockTaipei = `{"name":"台北","country":"中国","latitude":25.03,"longitude":121.57,"timezone":"Asia/Taipei"}`
const clockNY = `{"name":"纽约","country":"美国","latitude":40.71,"longitude":-74,"timezone":"America/New_York"}`

func TestClockValidationAndAuthentication(t *testing.T) {
	app, store, _, _ := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	if w := organizationHTTP(t, app, http.MethodGet, "/api/v1/web/clock", "", false, false); w.Code != 401 {
		t.Fatalf("unauthenticated clock = %d", w.Code)
	}
	if w := organizationHTTP(t, app, http.MethodPut, "/api/v1/web/clock", `{"cities":[]}`, true, false); w.Code != 403 {
		t.Fatalf("clock without CSRF = %d", w.Code)
	}
	for _, raw := range []string{
		`{}`, `{"cities":null}`, `{"cities":[null]}`, `{"cities":[` + strings.Repeat(clockTokyo+",", 6) + clockTokyo + `]}`,
		strings.Replace(clockTokyo, "东京", strings.Repeat("东", 41), 1),
		strings.Replace(clockTokyo, "东京", "", 1),
		strings.Replace(clockTokyo, `"latitude":35.69,`, "", 1),
		strings.Replace(clockTokyo, "35.69", "90.001", 1),
		strings.Replace(clockTokyo, "139.69", "-180.001", 1),
		strings.Replace(clockTokyo, "Asia/Tokyo", "Local", 1),
		strings.Replace(clockTokyo, "Asia/Tokyo", "Unknown/City", 1),
		strings.Replace(clockTokyo, "日本", strings.Repeat("日", 41), 1),
		strings.Replace(clockTokyo, "Asia/Tokyo", "Etc/"+strings.Repeat("A", 70), 1),
	} {
		if strings.Contains(raw, `"name":`) && !strings.HasPrefix(raw, `{"cities":`) {
			raw = `{"cities":[` + raw + `]}`
		}
		checkCanvasError(t, organizationHTTP(t, app, http.MethodPut, "/api/v1/web/clock", raw, true, true), 400, "invalid_cities")
	}
	w := organizationHTTP(t, app, http.MethodPut, "/api/v1/web/clock", `{"cities":[]}`, true, true)
	if value := decodeCanvasResponse[clockView](t, w, 200); value.Cities == nil || len(value.Cities) != 0 {
		t.Fatalf("empty clock response %s", w.Body.String())
	}
}

func TestClockPersistsOrderAndWeatherOnUpstreamFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock.sqlite")
	open := func() (*App, *storage.Store) {
		t.Helper()
		store, err := storage.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		app, err := NewApp(store, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)), WithWebAuthentication(WebAuthenticationConfig{
			PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://probe.test",
		}))
		if err != nil {
			store.Close()
			t.Fatal(err)
		}
		return app, store
	}
	var forecastCalls atomic.Int32
	forecast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/forecast" || q.Get("current") != "temperature_2m,weather_code" {
			t.Errorf("bad forecast request %s", r.URL)
		}
		switch forecastCalls.Add(1) {
		case 1:
			if q.Get("latitude") != "35.69,25.03" || q.Get("longitude") != "139.69,121.57" {
				t.Errorf("bad coordinate order: %s", r.URL)
			}
			fmt.Fprint(w, `[{"current":{"temperature_2m":8.4,"weather_code":3}},{"current":{"temperature_2m":29.1,"weather_code":0}}]`)
		case 2:
			if q.Get("latitude") != "40.71" {
				t.Errorf("expected only new city, got %s", r.URL)
			}
			fmt.Fprint(w, `{"current":{"temperature_2m":0,"weather_code":0}}`)
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 4:
			fmt.Fprint(w, `[{"current":null},{"current":{"temperature_2m":-2,"weather_code":71}}]`)
		default:
			t.Error("unexpected forecast")
		}
	}))
	defer forecast.Close()
	app, store := open()
	app.clock.meteo.forecastURL = forecast.URL + "/forecast"
	put := func(cities string) clockView {
		return decodeCanvasResponse[clockView](t, organizationHTTP(t, app, http.MethodPut, "/api/v1/web/clock", cities, true, true), 200)
	}
	get := func() clockView {
		return decodeCanvasResponse[clockView](t, organizationHTTP(t, app, http.MethodGet, "/api/v1/web/clock", "", true, false), 200)
	}
	initial := put(`{"cities":[` + clockTokyo + "," + clockTaipei + `]}`)
	if initial.Cities[0].Weather != nil || initial.Cities[1].Weather != nil {
		t.Fatalf("new cities already have weather: %+v", initial)
	}
	wake := func() {
		t.Helper()
		select {
		case <-app.clock.wake:
			app.refreshClockWeather(t.Context(), false)
		default:
			t.Fatal("missing immediate weather signal")
		}
	}
	wake()
	previous := get()
	if previous.Cities[0].Weather == nil || previous.Cities[0].Weather.WeatherCode != 3 || previous.Cities[1].Weather == nil || previous.Cities[1].Weather.TemperatureC != 29.1 {
		t.Fatalf("batched forecast assigned incorrectly: %+v", previous)
	}
	changed := put(`{"cities":[` + clockTaipei + "," + clockNY + `]}`)
	if changed.Cities[0].Name != "台北" || changed.Cities[1].Name != "纽约" || changed.Cities[1].Weather != nil || !reflect.DeepEqual(changed.Cities[0].Weather, previous.Cities[1].Weather) {
		t.Fatalf("replacement lost order/cached weather: %+v", changed)
	}
	wake()
	saved := get()
	if saved.Cities[1].Weather == nil || saved.Cities[1].Weather.TemperatureC != 0 || saved.Cities[1].Weather.UpdatedAt == 0 {
		t.Fatalf("zero weather treated as absent: %+v", saved)
	}
	put(`{"cities":[` + clockNY + "," + clockTaipei + `]}`)
	select {
	case <-app.clock.wake:
		t.Fatal("reordering scheduled an extra forecast")
	default:
	}
	beforeFailure := get()
	app.refreshClockWeather(t.Context(), true)
	if got := get(); !reflect.DeepEqual(got, beforeFailure) {
		t.Fatalf("upstream failure changed cache: %+v", got)
	}
	app.refreshClockWeather(t.Context(), true)
	final := get()
	if !reflect.DeepEqual(final.Cities[0].Weather, beforeFailure.Cities[0].Weather) || final.Cities[1].Weather.WeatherCode != 71 {
		t.Fatalf("partial success changed the wrong city: %+v", final)
	}
	app.Shutdown()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	app, store = open()
	defer store.Close()
	defer app.Shutdown()
	if got := get(); !reflect.DeepEqual(got, final) {
		t.Fatalf("restart lost city order or weather: %+v", got)
	}
	put(`{"cities":[]}`)
	app.refreshClockWeather(t.Context(), true)
	if forecastCalls.Load() != 4 {
		t.Fatalf("expected no request with an empty list, got %d calls", forecastCalls.Load())
	}
}

func TestClockSearchRateLimitAndLogThrottle(t *testing.T) {
	app, store, _, _ := testApp(t)
	defer store.Close()
	defer app.Shutdown()
	var logs strings.Builder
	app.logger = slog.New(slog.NewTextHandler(&logs, nil))
	now := time.Now()
	app.now = func() time.Time { return now }
	var upstreamCalls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/search" || (q.Get("name") != "东京" && q.Get("name") != "Tokyo") || q.Get("language") != "zh" || q.Get("count") != "10" {
			t.Errorf("invalid search request: %s", r.URL)
		}
		if upstreamCalls.Add(1) > 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"results":[{"name":"东京","admin1":"东京都","country":"日本","latitude":35.69,"longitude":139.69,"timezone":"Asia/Tokyo"}]}`)
	}))
	defer stub.Close()
	app.clock.meteo.searchURL = stub.URL + "/search"
	path := "/api/v1/web/clock/search?q=%E4%B8%9C%E4%BA%AC"
	makeSearch := func() func(string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		addTestWebSession(t, app, req)
		cookies := req.Cookies()
		return func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = "probe.test"
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			app.Handler().ServeHTTP(w, req)
			return w
		}
	}
	first, second := makeSearch(), makeSearch()
	for i := 0; i < 2; i++ {
		w := first(path)
		var view struct{ Results []clockSearchResult }
		if err := json.Unmarshal(w.Body.Bytes(), &view); w.Code != 200 || err != nil || len(view.Results) != 1 || view.Results[0].Admin1 != "东京都" {
			t.Fatalf("invalid search result: HTTP %d: %s", w.Code, w.Body.String())
		}
	}
	checkCanvasError(t, first(path), 429, "rate_limited")
	checkCanvasError(t, second(path), 502, "search_failed")
	now = now.Add(time.Second)
	checkCanvasError(t, first(path), 502, "search_failed")
	checkCanvasError(t, first(path+"&unused=1"), 502, "search_failed")
	if logsCount := strings.Count(logs.String(), "clock request failed"); logsCount != 1 {
		t.Fatalf("logged same upstream error %d times", logsCount)
	}
	now = now.Add(time.Hour)
	checkCanvasError(t, makeSearch()(path), 502, "search_failed")
	if logsCount := strings.Count(logs.String(), "clock request failed"); logsCount != 2 || upstreamCalls.Load() != 12 {
		t.Fatalf("logs %d upstream calls %d", logsCount, upstreamCalls.Load())
	}
}

func TestClockCityAliases(t *testing.T) {
	for query, want := range map[string]string{"东京": "Tokyo", "洛杉": "Los Angeles", "洛": "", "京都": "", "Tokyo": ""} {
		if got := clockEnglishName(query); got != want {
			t.Errorf("%q: got %q, want %q", query, got, want)
		}
	}
	for _, tc := range []struct{ fail, want string }{
		{"", "first,second,third"}, {"Los Angeles", "duplicate,second,third"}, {"洛杉", "first,second"},
	} {
		t.Run("fail="+tc.fail, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query().Get("name")
				if q == tc.fail {
					w.WriteHeader(503)
					return
				}
				switch q {
				case "Los Angeles":
					fmt.Fprint(w, `{"results":[{"id":1,"name":"first","latitude":1,"longitude":1,"timezone":"UTC"},{"name":"second","latitude":2.001,"longitude":2,"timezone":"UTC"}]}`)
				case "洛杉":
					fmt.Fprint(w, `{"results":[{"id":1,"name":"duplicate","latitude":3,"longitude":3,"timezone":"UTC"},{"name":"second","latitude":2.002,"longitude":2,"timezone":"UTC"},{"name":"third","country":"US","latitude":2,"longitude":2,"timezone":"UTC"}]}`)
				default:
					t.Errorf("unexpected search %q", q)
				}
			}))
			defer stub.Close()
			m := openMeteo{client: stub.Client(), searchURL: stub.URL}
			results, err := m.search(t.Context(), "洛杉")
			var names []string
			for _, result := range results {
				names = append(names, result.Name)
			}
			if err != nil || strings.Join(names, ",") != tc.want {
				t.Fatal(names, err)
			}
		})
	}
}
