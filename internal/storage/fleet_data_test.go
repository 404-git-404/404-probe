package storage

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"404-probe/internal/auth"
)

// The fleet answer must tell, for every device, what the single-device read tells.
func TestTrafficFleetMatchesRange(t *testing.T) {
	s, first, base := openBackfillTestStore(t)
	ids := []string{first, "agent-fleet-2", "agent-fleet-3"}
	for i, id := range ids[1:] {
		if err := s.AddAgent(t.Context(), id, fmt.Sprintf("Fleet %d", i+2), auth.Hash(id), base); err != nil {
			t.Fatal(err)
		}
	}
	now := base.Add(35 * 24 * time.Hour).Add(43 * time.Second)
	random := rand.New(rand.NewPCG(2, 30))
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// The third device reports nothing; the others have gaps, missed rates and a counter that restarts.
	for n, id := range ids[:2] {
		var rx, txTotal int64
		for at := now.Add(-31 * 24 * time.Hour).Truncate(time.Minute); at.Before(now); at = at.Add(time.Duration(1+random.IntN(3+n*4)) * time.Minute) {
			if random.IntN(400) == 0 {
				at = at.Add(time.Duration(random.IntN(30)) * time.Hour)
			}
			if random.IntN(900) == 0 {
				rx, txTotal = 0, 0
			}
			rx, txTotal = rx+int64(random.IntN(100000)), txTotal+int64(random.IntN(50000))
			samples := random.IntN(3)
			if _, err := tx.Exec(`INSERT OR IGNORE INTO minute_metrics(agent_id,bucket,samples,rate_samples,rx_rate_sum,tx_rate_sum,rx_total,tx_total,
				cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum) VALUES(?,?,?,?,?,?,?,?,0,0,0,0,0,0,0)`,
				id, at.UnixMilli(), max(1, samples), samples, random.Float64()*5000*float64(samples), random.Float64()*900*float64(samples), rx, txTotal); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, window := range []time.Duration{time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour} {
		start, end := now.Add(-window).UnixMilli(), now.UnixMilli()
		fleet, err := s.TrafficFleet(t.Context(), start, end, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(fleet.Machines) != len(ids) {
			t.Fatalf("%s: %d machines", window, len(fleet.Machines))
		}
		for _, machine := range fleet.Machines {
			one, err := s.TrafficRange(t.Context(), machine.AgentID, start, end, now)
			if err != nil {
				t.Fatal(err)
			}
			if machine.VolumeResolutionMS != one.VolumeResolutionMS || !reflect.DeepEqual(machine.VolumeBuckets, one.VolumeBuckets) {
				t.Fatalf("%s %s: volume buckets differ", window, machine.AgentID)
			}
			if len(machine.Points) > 96 || machine.ResolutionMS%one.ResolutionMS != 0 || machine.First%machine.ResolutionMS != 0 {
				t.Fatalf("%s: %d points at %d ms", window, len(machine.Points), machine.ResolutionMS)
			}
			if window == time.Hour && !reflect.DeepEqual(machine.Points, one.Points) {
				t.Fatalf("1h points differ: %v %v", machine.Points, one.Points)
			}
			peaks := make([]*TrafficPoint, len(machine.Points))
			for i, point := range one.Points {
				if point == nil {
					continue
				}
				j := (one.First + int64(i)*one.ResolutionMS - machine.First) / machine.ResolutionMS
				if peaks[j] == nil {
					peaks[j] = &TrafficPoint{}
				}
				peaks[j][2], peaks[j][3] = max(peaks[j][2], point[2]), max(peaks[j][3], point[3])
			}
			for i, want := range peaks {
				got := machine.Points[i]
				if (got == nil) != (want == nil) || got != nil && (got[2] != want[2] || got[3] != want[3] || got[0] > got[2] || got[1] > got[3]) {
					t.Fatalf("%s point %d: got %v want peaks %v", window, i, got, want)
				}
			}
		}
	}
}

// The curves view draws the numbers of the single-device chart, on at most 96 points.
func TestNetworkFleetCurves(t *testing.T) {
	c := newCardKit(t)
	now := c.at(50)
	for m := range int64(45) {
		tcp := c.tcp(5, int(m%3), int(m%2), 700)
		tcp.Stats.JitterPairs, tcp.JitterSum = 4, float64(4*(m%7))
		tcp.TCP.Samples, tcp.TCP.Attempts, tcp.TCP.Loss = tcp.Stats.Count, tcp.Stats.Count, int(m%2)
		c.put("telecom", "ipv4", "tcp", c.minute(m), tcp)
	}
	line := NetworkLine{Slot: "telecom", Family: "ipv4", Protocol: "tcp"}
	start := now.Add(-time.Hour).UnixMilli()
	fleet, err := c.s.NetworkFleetCurves(c.ctx, c.id, "ipv4", "tcp", start, now.UnixMilli(), now, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	history, err := c.s.NetworkHistory(c.ctx, c.id, line, start, now.UnixMilli(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]NetworkPoint{}
	for _, point := range history.Points {
		want[point.Start] = point
	}
	compared := 0
	for _, got := range fleet.Machines[0].Lines {
		if got.Slot != "telecom" {
			continue
		}
		if len(got.Spark) > 96 || len(got.Spark) < 55 {
			t.Fatalf("%d points for one hour", len(got.Spark))
		}
		for _, point := range got.Spark {
			chart := want[point.Start]
			if point.NetworkSparkDetail == nil || !reflect.DeepEqual(point.P50, chart.P50) ||
				!reflect.DeepEqual(point.Jitter, chart.Jitter) || !reflect.DeepEqual(point.PacketLossPercent, chart.PacketLossPercent) {
				t.Fatalf("point %d: %+v, chart %+v", point.Start, point, chart.NetworkStats)
			}
			if point.Jitter != nil {
				compared++
			}
		}
	}
	if compared < 40 {
		t.Fatalf("only %d points had jitter", compared)
	}
	for _, window := range []time.Duration{24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour} {
		wide, err := c.s.NetworkFleetCurves(c.ctx, "", "ipv4", "tcp", now.Add(-window).UnixMilli(), now.UnixMilli(), now, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		samples := 0
		for _, got := range wide.Machines[0].Lines {
			if len(got.Spark) > 96 || len(got.Spark) < 64 {
				t.Fatalf("%s: %d points", window, len(got.Spark))
			}
			for _, point := range got.Spark {
				if point.Jitter != nil {
					samples++
				}
			}
		}
		// The fixture holds one-minute buckets, which the ranges over a day do not read.
		if samples == 0 && window == 24*time.Hour {
			t.Fatalf("%s: no jitter at all", window)
		}
	}
}
