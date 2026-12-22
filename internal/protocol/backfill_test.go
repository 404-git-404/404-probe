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

func TestMetricsBackfillCursorResponseJSON(t *testing.T) {
	empty, err := json.Marshal(MetricsBackfillCursorResponse{HasData: false, ServerNow: 1700000000000})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "last_collected_at") || strings.Contains(string(empty), "latest_bucket") {
		t.Fatalf("empty cursor should omit latest_bucket and last_collected_at: %s", empty)
	}
	full, err := json.Marshal(MetricsBackfillCursorResponse{
		HasData:         true,
		LatestBucket:    1700000040000,
		LastCollectedAt: 1700000055000,
		ServerNow:       1700000060000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), `"last_collected_at":1700000055000`) {
		t.Fatalf("missing last_collected_at: %s", full)
	}
	var decoded MetricsBackfillCursorResponse
	if err := json.Unmarshal(full, &decoded); err != nil || decoded.LastCollectedAt != 1700000055000 || decoded.LatestBucket != 1700000040000 || !decoded.HasData {
		t.Fatalf("decoded=%+v err=%v", decoded, err)
	}
}

func TestMetricsBackfillRequestValidate(t *testing.T) {
	steal := 1.5
	rxRate := 100.0
	txRate := 200.0
	validSample := MetricsBackfillSample{
		CollectedAt:     1700000000000,
		CPUPercent:      12.5,
		CPUStealPercent: &steal,
		RAMPercent:      40.0,
		SwapPercent:     5.0,
		DiskPercent:     30.0,
		Load1:           0.5,
		Load5:           0.4,
		Load15:          0.3,
		RXRate:          &rxRate,
		TXRate:          &txRate,
		RXBytes:         1000,
		TXBytes:         2000,
	}
	validReq := MetricsBackfillRequest{
		Epoch:     1,
		SessionID: "sess-1",
		BootID:    "boot-1",
		Samples:   []MetricsBackfillSample{validSample},
	}
	if err := validReq.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}

	tooMany := make([]MetricsBackfillSample, MaxMetricsBackfillBatch+1)
	for i := range tooMany {
		s := validSample
		s.CollectedAt += int64(i) * 1000
		tooMany[i] = s
	}
	nan := math.NaN()
	neg := -1.0
	high := 101.0

	cases := []struct {
		name string
		req  MetricsBackfillRequest
	}{
		{"zero epoch", MetricsBackfillRequest{Epoch: 0, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{validSample}}},
		{"missing session", MetricsBackfillRequest{Epoch: 1, SessionID: "", BootID: "b", Samples: []MetricsBackfillSample{validSample}}},
		{"missing boot", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "", Samples: []MetricsBackfillSample{validSample}}},
		{"empty samples", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b"}},
		{"too many samples", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: tooMany}},
		{"out of order", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			validSample,
			func() MetricsBackfillSample { s := validSample; s.CollectedAt -= 1000; return s }(),
		}}},
		{"cpu over 100", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.CPUPercent = 100.5; return s }(),
		}}},
		{"steal out of range", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.CPUStealPercent = &high; return s }(),
		}}},
		{"negative load", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.Load1 = -0.1; return s }(),
		}}},
		{"nan rate", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.RXRate = &nan; return s }(),
		}}},
		{"negative rate", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.TXRate = &neg; return s }(),
		}}},
		{"bytes exceed int64", MetricsBackfillRequest{Epoch: 1, SessionID: "s", BootID: "b", Samples: []MetricsBackfillSample{
			func() MetricsBackfillSample { s := validSample; s.RXBytes = uint64(math.MaxInt64) + 1; return s }(),
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
