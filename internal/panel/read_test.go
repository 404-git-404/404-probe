package panel

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"404-probe/internal/panelproto"
)

// A detail that only moved on by itself must not make the pages read it again.
func TestDetailChanged(t *testing.T) {
	const before = `{"name":"a","last_seen":1,"state":{"cpu_percent":1},"public_egress_check":{"server_now":10,"pending":false}}`
	for after, want := range map[string]bool{
		before: false,
		`{"name":"a","last_seen":2,"state":{"cpu_percent":9},"public_egress_check":{"server_now":20,"pending":false}}`:                                         false,
		`{"name":"a","last_seen":2,"state":{"cpu_percent":9},"public_egress_check":{"server_now":20,"pending":true}}`:                                          true,
		`{"name":"a","last_seen":1,"state":{"cpu_percent":1},"public_egress_check":{"server_now":10,"pending":false},"plan":{"updated_at":5,"usage_bytes":9}}`: true,
		`{"name":"b","last_seen":1,"state":{"cpu_percent":1},"public_egress_check":{"server_now":10,"pending":false}}`:                                         true,
	} {
		if got := detailChanged([]byte(before), []byte(after)); got != want {
			t.Errorf("%s: changed %v", after, got)
		}
	}
}

func TestDetailCountersAreNotChanges(t *testing.T) {
	before := `{"plan":{"quota_value":"100","usage_bytes":1,"cycle_rx_bytes":1,"cycle_tx_bytes":1,"updated_at":1},"outbounds":{"selectors":[],"checked_at":1}}`
	after := `{"plan":{"quota_value":"100","usage_bytes":2,"cycle_rx_bytes":2,"cycle_tx_bytes":2,"updated_at":2},"outbounds":{"selectors":[],"checked_at":2}}`
	if detailChanged([]byte(before), []byte(after)) {
		t.Fatal("moving counters counted as a change")
	}
}

func TestTelemetryOverlayRules(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	c := newCache(time.Now)

	// Remember t=2000 first, then try to overwrite with older t=1500: newer must win.
	c.rememberTelemetry(id, []byte(`{"agent_id":"`+id+`","name":"stale-event-name","online":true,"last_seen":2000,"summary_version":"v2","version":"v2.0.0","state":{"cpu_percent":77,"collected_at":2000,"rx_rate":999,"public_egress":{"supported":true,"ipv4":{"family":"ipv4","status":"available","ip":"1.1.1.1","checked_at":2000}}}}`))
	c.rememberTelemetry(id, []byte(`{"agent_id":"`+id+`","name":"older-name","online":true,"last_seen":1500,"summary_version":"v1","state":{"cpu_percent":11,"collected_at":1500}}`))

	// Detail at t=1000: must overlay live fields, keep name/plan, update public_egress.
	detail := `{"agent_id":"` + id + `","name":"renamed","online":false,"last_seen":1000,"summary_version":"v0","plan":{"quota_value":"100"},"state":{"cpu_percent":10,"collected_at":1000,"rx_rate":10,"public_egress":{"supported":true,"ipv4":{"family":"ipv4","status":"available","ip":"8.8.8.8","checked_at":1000}}}}`
	out := c.overlayDetail(id, []byte(detail))
	var got struct {
		Name           string `json:"name"`
		Online         bool   `json:"online"`
		LastSeen       int64  `json:"last_seen"`
		SummaryVersion string `json:"summary_version"`
		Plan           struct {
			QuotaValue string `json:"quota_value"`
		} `json:"plan"`
		State struct {
			CPU          float64 `json:"cpu_percent"`
			CollectedAt  int64   `json:"collected_at"`
			RXRate       float64 `json:"rx_rate"`
			PublicEgress struct {
				IPv4 struct {
					IP string `json:"ip"`
				} `json:"ipv4"`
			} `json:"public_egress"`
		} `json:"state"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "renamed" || got.Plan.QuotaValue != "100" {
		t.Fatalf("non-telemetry fields changed: %+v", got)
	}
	if !got.Online || got.LastSeen != 2000 || got.SummaryVersion != "v2" || got.State.CPU != 77 || got.State.CollectedAt != 2000 || got.State.RXRate != 999 || got.State.PublicEgress.IPv4.IP != "1.1.1.1" {
		t.Fatalf("telemetry not overlaid: %+v", got)
	}

	// Newer detail at t=3000 must NOT be overwritten by older remembered event (t=2000).
	newerDetail := `{"agent_id":"` + id + `","name":"renamed","online":true,"last_seen":3000,"state":{"cpu_percent":99,"collected_at":3000}}`
	if string(c.overlayDetail(id, []byte(newerDetail))) != newerDetail {
		t.Fatal("older event overwrote newer detail")
	}

	// Revoked or disabled agent must NOT be overlaid.
	for _, frozen := range []string{
		`{"agent_id":"` + id + `","name":"x","revoked":true,"online":false,"last_seen":1000,"state":{"cpu_percent":5,"collected_at":1000}}`,
		`{"agent_id":"` + id + `","name":"x","disabled_at":1500,"online":false,"last_seen":1000,"state":{"cpu_percent":5,"collected_at":1000}}`,
	} {
		if string(c.overlayDetail(id, []byte(frozen))) != frozen {
			t.Fatalf("frozen agent was overlaid: %s", frozen)
		}
	}

	// Dashboard overlay must NOT leak unmasked egress IP.
	dash := `{"server_now":2000,"items":[{"agent_id":"` + id + `","name":"renamed","online":true,"last_seen":1000,"state":{"cpu_percent":10,"collected_at":1000,"public_egress":{"supported":false,"ipv4":{"family":"ipv4","status":"unknown"}}}}]}`
	dashOut := c.overlayDashboard([]byte(dash))
	if strings.Contains(string(dashOut), "1.1.1.1") {
		t.Fatalf("unmasked IP leaked into dashboard: %s", dashOut)
	}
	if !strings.Contains(string(dashOut), `"cpu_percent":77`) || !strings.Contains(string(dashOut), `"name":"renamed"`) {
		t.Fatalf("dashboard overlay failed: %s", dashOut)
	}

	// clearTelemetry removes remembered events (called on channel reconnect).
	c.clearTelemetry()
	if string(c.overlayDetail(id, []byte(detail))) != detail {
		t.Fatal("clearTelemetry did not clear remembered events")
	}
}

func TestStaleInFlightReadDoesNotPolluteCache(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := newCache(func() time.Time { return now })
	dashRead, _ := panelproto.Kept("/api/v1/web/dashboard", "")
	cardKey := "/api/v1/web/agents/0123456789abcdef0123456789abcdef/resources/history?hours=24"
	card, _ := cardRead(cardKey)
	c.asked(card)

	// Start dashboard flight before invalidation; advance clock and invalidate.
	f1, owner := c.join(dashRead, "")
	if !owner {
		t.Fatal("expected owner")
	}
	fCard, owner := c.join(card, "")
	if !owner {
		t.Fatal("expected card owner")
	}
	c.invalidateAll()

	// Finish the stale flights after invalidation: neither may store or delete card path.
	now = now.Add(10 * time.Second)
	c.finish(f1, 200, []byte(`{"items":[]}`))
	c.finish(fCard, 404, nil)

	if _, ok := c.dashboardFetched(); ok {
		t.Fatal("stale in-flight dashboard stored into cache after invalidation")
	}
	if _, ok := c.cards[cardKey]; !ok {
		t.Fatal("stale in-flight 404 deleted remembered card path after invalidation")
	}
}
