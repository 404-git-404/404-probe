package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
		{0, 1, 1, 2500, 500, 100, 200}, // before at(1), overlaps at(0)+1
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
	// Partial first 5m segment starting at minute 1 excludes minute 0 from both chart and peaks.
	trimmed := get(at(1), at(13), base.Add(48*time.Hour))
	if len(trimmed.Points) != 3 || trimmed.Points[0] == nil || *trimmed.Points[0] != (TrafficPoint{48, 18, 100, 20}) ||
		trimmed.Points[1] != nil || trimmed.Points[2] == nil || *trimmed.Points[2] != (TrafficPoint{50, 100, 100, 200}) {
		t.Fatalf("bad trimmed partial first segment: %+v", trimmed)
	}
	if trimmed.RXPeak == nil || *trimmed.RXPeak != (TrafficPeak{100, at(11)}) ||
		trimmed.TXPeak == nil || *trimmed.TXPeak != (TrafficPeak{200, at(11)}) ||
		trimmed.RXTotal == nil || *trimmed.RXTotal != 60 || trimmed.TXTotal == nil || *trimmed.TXTotal != 120 {
		t.Fatalf("bad trimmed range summary: %+v", trimmed)
	}
	// When start overlaps minute 0, both chart point and range peak include minute 0.
	traffic := get(at(0)+1, at(13), base.Add(48*time.Hour))
	if len(traffic.Points) != 3 || traffic.Points[0] == nil || *traffic.Points[0] != (TrafficPoint{538, 114, 2500, 500}) ||
		traffic.Points[1] != nil || traffic.Points[2] == nil || *traffic.Points[2] != (TrafficPoint{50, 100, 100, 200}) {
		t.Fatalf("bad weighted points: %+v", traffic)
	}
	if traffic.RXPeak == nil || *traffic.RXPeak != (TrafficPeak{2500, at(0)}) ||
		traffic.TXPeak == nil || *traffic.TXPeak != (TrafficPeak{500, at(0)}) ||
		traffic.RXTotal == nil || *traffic.RXTotal != 60 || traffic.TXTotal == nil || *traffic.TXTotal != 120 {
		t.Fatalf("bad range summary: %+v", traffic)
	}
	// Range containing only a partial first minute still populates both chart and peaks.
	single := get(at(0)+1, at(1), base.Add(time.Hour))
	if len(single.Points) != 1 || single.Points[0] == nil || *single.Points[0] != (TrafficPoint{2500, 500, 2500, 500}) ||
		single.RXPeak == nil || *single.RXPeak != (TrafficPeak{2500, at(0)}) ||
		single.TXPeak == nil || *single.TXPeak != (TrafficPeak{500, at(0)}) ||
		single.RXTotal != nil || single.TXTotal != nil {
		t.Fatalf("bad single partial minute: %+v", single)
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

func TestTrafficVolumeGrid(t *testing.T) {
	midnight := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC).UnixMilli()
	start := midnight - 91_000 // 23:58:29 in Beijing
	for _, tc := range []struct {
		name string
		span int64
		res  int64
	}{
		{"2h", 7_200_000, 300_000},
		{"2h+1ms", 7_200_001, 3_600_000},
		{"48h", 172_800_000, 3_600_000},
		{"48h+1ms", 172_800_001, 86_400_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, res, count := trafficVolumeGrid(start, start+tc.span)
			if res != tc.res || first != midnight-tc.res || first+int64(count-1)*res >= start+tc.span || first+int64(count)*res < start+tc.span {
				t.Fatalf("bad volume grid: first=%d resolution=%d count=%d", first, res, count)
			}
		})
	}
}

func TestTrafficVolumeCounters(t *testing.T) {
	s, id, _ := openBackfillTestStore(t)
	midnight := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	at := func(minute int) int64 { return midnight.Add(time.Duration(minute) * time.Minute).UnixMilli() }
	for _, m := range []struct{ minute, rx, tx int }{
		{-2, 90, 190}, // overlaps the range by 30s in the speed series
		{-1, 100, 200},
		{0, 115, 205},
		{2, 110, 217},  // RX reset: 0 download, 12 upload
		{15, 250, 208}, // crosses two empty buckets and resets TX
		{20, 260, 250}, // exactly five minutes after the previous record
		{21, 270, 260},
	} {
		_, err := s.db.ExecContext(t.Context(), `INSERT INTO minute_metrics
			(agent_id,bucket,samples,rate_samples,rx_rate_sum,tx_rate_sum,rx_total,tx_total,
			 cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum)
			VALUES (?,?,1,0,0,0,?,?,0,0,0,0,0,0,0)`, id, at(m.minute), m.rx, m.tx)
		if err != nil {
			t.Fatal(err)
		}
	}
	get := func(start, end int64) TrafficRange {
		t.Helper()
		result, err := s.TrafficRange(t.Context(), id, start, end, midnight.Add(25*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	start, end := at(-2)+30_000, at(21)+25_000
	volume := get(start, end)
	if len(volume.VolumeBuckets) != 6 || volume.VolumeBuckets[0].Start != start || volume.VolumeBuckets[5].End != end {
		t.Fatalf("expected clipped first and last buckets: %+v", volume.VolumeBuckets)
	}
	var sumRX, sumTX int64
	for i, want := range []struct {
		from, until int64
		rx, tx      int64
		missing     bool
		gap         bool
	}{
		{start, at(0), 0, 0, false, false},
		{at(0), at(5), 15, 17, false, false},
		{at(5), at(10), 0, 0, true, false},
		{at(10), at(15), 0, 0, true, false},
		{at(15), at(20), 140, 0, false, true},
		{at(20), end, 20, 52, false, false},
	} {
		bucket := volume.VolumeBuckets[i]
		if bucket.Start != want.from || bucket.End != want.until || bucket.IncludesGap != want.gap {
			t.Fatalf("bucket %d bounds or gap: %+v", i, bucket)
		}
		if want.missing {
			if bucket.RXBytes != nil || bucket.TXBytes != nil {
				t.Fatalf("bucket %d must be null", i)
			}
			continue
		}
		if bucket.RXBytes == nil || bucket.TXBytes == nil || *bucket.RXBytes != want.rx || *bucket.TXBytes != want.tx {
			t.Fatalf("wrong counters in bucket %d: %+v", i, bucket)
		}
		sumRX += *bucket.RXBytes
		sumTX += *bucket.TXBytes
	}
	if volume.RXTotal == nil || volume.TXTotal == nil || *volume.RXTotal != sumRX || *volume.TXTotal != sumTX {
		t.Fatalf("totals differ from buckets: %+v", volume)
	}
	fresh := get(at(20), end)
	if fresh.RXTotal == nil || fresh.TXTotal == nil || *fresh.RXTotal != 10 || *fresh.TXTotal != 10 {
		t.Fatalf("new machine: %+v", fresh)
	}
	oneRecord := get(at(21), end)
	if oneRecord.RXTotal != nil || oneRecord.TXTotal != nil || oneRecord.VolumeBuckets[0].RXBytes == nil ||
		*oneRecord.VolumeBuckets[0].RXBytes != 0 {
		t.Fatalf("one observed record: %+v", oneRecord)
	}
	daily := get(at(-4320)+11_000, end)
	if n := len(daily.VolumeBuckets); n != 4 || daily.VolumeBuckets[n-1].Start != midnight.UnixMilli() ||
		daily.VolumeBuckets[0].Start != at(-4320)+11_000 || daily.VolumeBuckets[n-1].End != end {
		t.Fatalf("Beijing midnight and partial days: %+v", daily.VolumeBuckets)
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

func TestTrafficRangeReadConnectionAllowsWALCheckpointAndCleanClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traffic-wal.db")
	s, id, _ := testStore(t, path)
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = s.Close()
		}
	})
	now := time.Unix(1800000000, 0).Truncate(time.Minute)
	if _, accepted, reason, err := s.ProcessReport(t.Context(), id, validReport(id, 1, "s1", "b1", 1, 100, 200), now); err != nil || !accepted {
		t.Fatalf("report 1: accepted=%v reason=%s err=%v", accepted, reason, err)
	}
	if _, accepted, reason, err := s.ProcessReport(t.Context(), id, validReport(id, 1, "s1", "b1", 2, 400, 800), now.Add(time.Minute)); err != nil || !accepted {
		t.Fatalf("report 2: accepted=%v reason=%s err=%v", accepted, reason, err)
	}
	start, end := now.UnixMilli(), now.Add(2*time.Minute).UnixMilli()
	got, err := s.TrafficRange(t.Context(), id, start, end, now.Add(2*time.Minute))
	if err != nil || got.RXTotal == nil || *got.RXTotal != 300 {
		t.Fatalf("traffic range on WAL store: %+v err=%v", got, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.TrafficRange(canceled, id, start, end, now.Add(2*time.Minute)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled WAL traffic range: %v", err)
	}
	if _, accepted, reason, err := s.ProcessReport(t.Context(), id, validReport(id, 1, "s1", "b1", 3, 900, 1200), now.Add(2*time.Minute)); err != nil || !accepted {
		t.Fatalf("report 3: accepted=%v reason=%s err=%v", accepted, reason, err)
	}
	health, err := s.CheckpointWAL(t.Context())
	if err != nil || health.CheckpointBusy != 0 || health.RemainingFrames != 0 {
		t.Fatalf("WAL checkpoint blocked after traffic reads: %+v err=%v", health, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	closed = true
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WAL remained after close: %v", err)
	}
}
