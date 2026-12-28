package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTrafficRangeGrid(t *testing.T) {
	s, id, now := openBackfillTestStore(t)
	now = now.Add(43 * time.Second)
	line := NetworkLine{Slot: "telecom", Family: "ipv4", Protocol: "tcp"}
	for _, tc := range []struct {
		age        time.Duration
		resolution time.Duration
	}{
		{24 * time.Hour, time.Minute},
		{7 * 24 * time.Hour, 5 * time.Minute},
		{30 * 24 * time.Hour, time.Hour},
	} {
		start := now.Add(-tc.age).UnixMilli()
		end := now.Add(-19 * time.Second).UnixMilli()
		history, err := s.NetworkHistory(t.Context(), id, line, start, end, now)
		if err != nil {
			t.Fatal(err)
		}
		traffic, err := s.TrafficRange(t.Context(), id, start, end, now)
		if err != nil {
			t.Fatal(err)
		}
		if traffic.ResolutionMS != tc.resolution.Milliseconds() || len(traffic.Points) != len(history.Points) ||
			traffic.Start != start || traffic.End != end || traffic.First == start {
			t.Fatalf("wrong grid for %s: %+v", tc.age, traffic)
		}
		for i, p := range history.Points {
			if traffic.First+int64(i)*traffic.ResolutionMS != p.Start || traffic.Points[i] != nil {
				t.Fatalf("misaligned or nonempty point %d", i)
			}
		}
	}
}

func TestTrafficRangeRatesAndTotals(t *testing.T) {
	s, id, base := openBackfillTestStore(t)
	at := func(i int) int64 { return base.Add(time.Duration(i) * time.Minute).UnixMilli() }
	for _, m := range []struct {
		minute, samples int
		valid           any
		rxSum, txSum    float64
		rx, tx          int
	}{
		{0, 1, 1, 2500, 500, 100, 200}, // aligned prefix is chart-only
		{1, 3, nil, 90, 60, 110, 220},  // fallback to samples
		{2, 3, 1, 100.4, 10, 120, 240},
		{3, 2, 0, 9999, 9999, 130, 260}, // counters still usable
		{10, 2, 2, 0, 0, 150, 300},      // measured zero
		{11, 1, 1, 100.49, 200, 160, 320},
		{12, 1, 1, 100.49, 200, 170, 340}, // equal peak, earliest wins
		{13, 1, 1, 9000, 9000, 180, 360},  // exclusive end
		{15, 1, 1, 50, 50, 169, 370},      // counter went backward
	} {
		_, err := s.db.ExecContext(t.Context(), `INSERT INTO minute_metrics
			(agent_id,bucket,samples,rate_samples,rx_rate_sum,tx_rate_sum,rx_total,tx_total,
			 cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum)
			VALUES (?,?,?,?,?,?,?,?,0,0,0,0,0,0,0)`, id, at(m.minute), m.samples, m.valid, m.rxSum, m.txSum, m.rx, m.tx)
		if err != nil {
			t.Fatal(err)
		}
	}
	get := func(start, end int64, now time.Time) TrafficRange {
		t.Helper()
		got, err := s.TrafficRange(t.Context(), id, start, end, now)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	traffic := get(at(0)+1, at(13), base.Add(48*time.Hour))
	if len(traffic.Points) != 3 || traffic.Points[0] == nil || *traffic.Points[0] != (TrafficPoint{538, 114, 2500, 500}) ||
		traffic.Points[1] != nil || traffic.Points[2] == nil || *traffic.Points[2] != (TrafficPoint{50, 100, 100, 200}) {
		t.Fatalf("bad weighted points: %+v", traffic)
	}
	if traffic.RXPeak == nil || *traffic.RXPeak != (TrafficPeak{100, at(11)}) ||
		traffic.TXPeak == nil || *traffic.TXPeak != (TrafficPeak{200, at(11)}) ||
		traffic.RXTotal == nil || *traffic.RXTotal != 60 || traffic.TXTotal == nil || *traffic.TXTotal != 120 {
		t.Fatalf("bad range summary: %+v", traffic)
	}
	fine := get(at(0), at(13), base.Add(time.Hour))
	if fine.Points[3] != nil || fine.Points[4] != nil || fine.Points[10] == nil || *fine.Points[10] != (TrafficPoint{}) {
		t.Fatal("missing, invalid and zero rates must be distinguishable")
	}
	for _, start := range []int64{at(12), at(15)} {
		noTotal := get(start, at(16), base.Add(time.Hour))
		if noTotal.RXTotal != nil || noTotal.TXTotal != nil {
			t.Fatalf("unusable totals: %+v", noTotal)
		}
	}
}

func TestTrafficRangeErrors(t *testing.T) {
	s, id, now := openBackfillTestStore(t)
	start, end := now.Add(-time.Hour).UnixMilli(), now.UnixMilli()
	if _, err := s.TrafficRange(t.Context(), "missing", start, end, now); !errors.Is(err, ErrAgentNotFound) {
		t.Fatalf("missing agent: %v", err)
	}
	for _, bounds := range [][2]int64{{end, end}, {start, end + 1}, {now.Add(-31 * 24 * time.Hour).UnixMilli(), end}} {
		if _, err := s.TrafficRange(t.Context(), id, bounds[0], bounds[1], now); !errors.Is(err, ErrQualityInvalid) {
			t.Fatalf("invalid bounds %v: %v", bounds, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.TrafficRange(ctx, id, start, end, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled range: %v", err)
	}
}
