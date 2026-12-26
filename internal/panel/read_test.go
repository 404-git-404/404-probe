package panel

import "testing"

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
