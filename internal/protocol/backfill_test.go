package protocol

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestReportCapabilitiesHABackfillV190JSON(t *testing.T) {
	wire, err := json.Marshal(ReportCapabilities{TrafficV185: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "ha_backfill_v190") {
		t.Fatalf("ha_backfill_v190 should be omitted when false: %s", wire)
	}
	wire, err = json.Marshal(ReportCapabilities{TrafficV185: true, HABackfillV190: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"ha_backfill_v190":true`) {
		t.Fatalf("expected ha_backfill_v190 in JSON: %s", wire)
	}
	var decoded ReportCapabilities
	if err := json.Unmarshal(wire, &decoded); err != nil || !decoded.HABackfillV190 {
		t.Fatalf("decode failed: %+v, err=%v", decoded, err)
	}
}

func TestReportResponseBackfillSinceJSON(t *testing.T) {
	empty, err := json.Marshal(ReportResponse{Accepted: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "backfill_since") {
		t.Fatalf("backfill_since should be omitted: %s", empty)
	}
	full, err := json.Marshal(ReportResponse{Accepted: true, BackfillSince: 1700000055000})
	if err != nil || !strings.Contains(string(full), `"backfill_since":1700000055000`) {
		t.Fatalf("%s %v", full, err)
	}
}

func TestMetricsBackfillRequestShapeAndValidate(t *testing.T) {
	minute := MetricsBackfillMinute{Bucket: 1700000040000, Samples: 2, CPUSum: 200, RAMSum: 80, SwapSum: 2, DiskSum: 60,
		Load1Sum: 1, Load5Sum: 1, Load15Sum: 1, RXRateSum: 5, TXRateSum: 6, RateSamples: 2, StealSum: 1, StealSamples: 1, RXDelta: 7, TXDelta: 8}
	valid := MetricsBackfillRequest{Epoch: 1, SessionID: "s", AgentNow: 1700000100000, Minutes: []MetricsBackfillMinute{minute}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	wire, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"epoch":1,"session_id":"s","agent_now":1700000100000,"minutes":[{"bucket":1700000040000,"samples":2,` +
		`"cpu_sum":200,"ram_sum":80,"swap_sum":2,"disk_sum":60,"load1_sum":1,"load5_sum":1,"load15_sum":1,` +
		`"rx_rate_sum":5,"tx_rate_sum":6,"rate_samples":2,"steal_sum":1,"steal_samples":1,"rx_delta":7,"tx_delta":8}]}`
	if string(wire) != want {
		t.Fatalf("shape:\n%s\nwant:\n%s", wire, want)
	}
	reply, err := json.Marshal(MetricsBackfillResponse{Accepted: true})
	if err != nil || string(reply) != `{"accepted":true,"inserted_buckets":0,"inserted_samples":0,"skipped_buckets":0,"rejected_buckets":0}` {
		t.Fatalf("%s %v", reply, err)
	}

	full := valid
	full.Minutes = nil
	for i := range MaxMetricsBackfillMinutes {
		m := minute
		m.Bucket += int64(i) * 60000
		full.Minutes = append(full.Minutes, m)
	}
	if err := full.Validate(); err != nil {
		t.Fatalf("65 minutes rejected: %v", err)
	}
	full.Minutes = append(full.Minutes, MetricsBackfillMinute{Bucket: 1700000040000 + 65*60000, Samples: 1})
	if full.Validate() == nil {
		t.Fatal("66 minutes accepted")
	}

	for name, change := range map[string]func(*MetricsBackfillRequest){
		"zero epoch":        func(r *MetricsBackfillRequest) { r.Epoch = 0 },
		"missing session":   func(r *MetricsBackfillRequest) { r.SessionID = "" },
		"missing agent_now": func(r *MetricsBackfillRequest) { r.AgentNow = 0 },
		"huge agent_now":    func(r *MetricsBackfillRequest) { r.AgentNow = math.MaxInt64 },
		"no minutes":        func(r *MetricsBackfillRequest) { r.Minutes = nil },
		"unaligned bucket":  func(r *MetricsBackfillRequest) { r.Minutes[0].Bucket++ },
		"duplicate bucket":  func(r *MetricsBackfillRequest) { r.Minutes = append(r.Minutes, r.Minutes[0]) },
		"descending buckets": func(r *MetricsBackfillRequest) {
			m := r.Minutes[0]
			m.Bucket -= 60000
			r.Minutes = append(r.Minutes, m)
		},
		"no samples":           func(r *MetricsBackfillRequest) { r.Minutes[0].Samples = 0 },
		"too many samples":     func(r *MetricsBackfillRequest) { r.Minutes[0].Samples = MaxMetricsBackfillMinuteSamples + 1 },
		"rate over samples":    func(r *MetricsBackfillRequest) { r.Minutes[0].RateSamples = 3 },
		"steal over samples":   func(r *MetricsBackfillRequest) { r.Minutes[0].StealSamples = 3 },
		"cpu over 100":         func(r *MetricsBackfillRequest) { r.Minutes[0].CPUSum = 201 },
		"ram negative":         func(r *MetricsBackfillRequest) { r.Minutes[0].RAMSum = -1 },
		"steal over its count": func(r *MetricsBackfillRequest) { r.Minutes[0].StealSum = 101 },
		"nan load":             func(r *MetricsBackfillRequest) { r.Minutes[0].Load1Sum = math.NaN() },
		"infinite rate":        func(r *MetricsBackfillRequest) { r.Minutes[0].RXRateSum = math.Inf(1) },
		"delta over int64":     func(r *MetricsBackfillRequest) { r.Minutes[0].RXDelta = uint64(math.MaxInt64) + 1 },
	} {
		req := valid
		req.Minutes = append([]MetricsBackfillMinute(nil), valid.Minutes...)
		change(&req)
		if req.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestTrafficDeltaCountsInterfacesOneByOne(t *testing.T) {
	sample := func(boot string, interfaces ...NetworkInterfaceCounter) TrafficSample {
		r := Report{BootID: boot, NetworkCounters: &NetworkCounterSet{Version: 1, Interfaces: interfaces}}
		return NewTrafficSample(r)
	}
	eth := func(name string, rx, tx uint64) NetworkInterfaceCounter {
		return NetworkInterfaceCounter{Name: name, RXBytes: rx, TXBytes: tx}
	}
	base := sample("a", eth("eth0", 100, 200), eth("eth1", 1000, 1000))
	for name, tc := range map[string]struct {
		next    TrafficSample
		rx, tx  uint64
		partial bool
	}{
		"both grow":        {sample("a", eth("eth1", 1003, 1004), eth("eth0", 101, 202)), 4, 6, false},
		"new interface":    {sample("a", eth("eth0", 110, 210), eth("eth1", 1000, 1000), eth("wg0", 500, 500)), 10, 10, true},
		"removed":          {sample("a", eth("eth0", 110, 210)), 10, 10, true},
		"counter restarts": {sample("a", eth("eth0", 110, 210), eth("eth1", 5, 5)), 10, 10, true},
		"reboot":           {sample("b", eth("eth0", 110, 210), eth("eth1", 1001, 1001)), 0, 0, true},
		"format change":    {NewTrafficSample(Report{BootID: "a", RXBytes: 5000, TXBytes: 5000}), 0, 0, true},
	} {
		rx, tx, partial := TrafficDelta(base, tc.next)
		if rx != tc.rx || tx != tc.tx || partial != tc.partial {
			t.Errorf("%s: (%d,%d,%v) want (%d,%d,%v)", name, rx, tx, partial, tc.rx, tc.tx, tc.partial)
		}
	}
}
