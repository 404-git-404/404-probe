package panel

import "testing"

// A detail that only moved on by itself must not make the pages read it again.
func TestDetailChanged(t *testing.T) {
	const before = `{"name":"a","last_seen":1,"state":{"cpu_percent":1},"public_egress_check":{"server_now":10,"pending":false}}`
	for after, want := range map[string]bool{
		before: false,
		`{"name":"a","last_seen":2,"state":{"cpu_percent":9},"public_egress_check":{"server_now":20,"pending":false}}`: false,
		`{"name":"a","last_seen":2,"state":{"cpu_percent":9},"public_egress_check":{"server_now":20,"pending":true}}`:  true,
		`{"name":"b","last_seen":1,"state":{"cpu_percent":1},"public_egress_check":{"server_now":10,"pending":false}}`: true,
	} {
		if got := detailChanged([]byte(before), []byte(after)); got != want {
			t.Errorf("%s: changed %v", after, got)
		}
	}
}
