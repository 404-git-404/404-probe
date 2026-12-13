package storage

import (
	"path/filepath"
	"testing"
	"time"
)

func lossTimeline(seq string) *qualityTimeline {
	tl := tlOf(len(seq))
	for i, c := range seq {
		lost := int(c - '0')
		tl.data(i, 2, lost, lost, i30)
		tl.Mins[i].Bucket.TCP = qualityTCPBucket{Samples: 2, Attempts: 2, Loss: lost}
	}
	return tl
}

func TestLossAlertReplay(t *testing.T) {
	// Counts are transitions into red across all causes, including complete failure.
	for _, tc := range []struct {
		seq                string
		oldCount, newCount int
	}{
		{"1100000000", 1, 0},
		{"0000100010000000", 1, 0},
		{"00002000000000", 1, 0},
		{"0000111111111100000000", 1, 1},
		// Full failure at minute 7, clear at 8, loss confirmed at 9.
		{"0000222000000000", 1, 2},
	} {
		tl := lossTimeline(tc.seq)
		var oldCount, newCount int
		var oldRed, newRed bool
		for m := range tl.Mins {
			at := int64(m)
			w := tl.lossWindowAt(at, i30)
			old := w.valid && w.lost*5 >= w.attempts || tl.latencyFailureRedAt(at, i30)
			red := tl.redAt(at, i30)
			if old && !oldRed {
				oldCount++
			}
			if red && !newRed {
				newCount++
			}
			oldRed, newRed = old, red
		}
		t.Logf("%s old=%d new=%d", tc.seq, oldCount, newCount)
		if oldCount != tc.oldCount || newCount != tc.newCount {
			t.Errorf("unexpected counts for %s", tc.seq)
		}
	}
}

func TestLossConfirmationAndRecovery(t *testing.T) {
	tl := lossTimeline("101001010000")
	for m := range tl.Mins {
		want := m >= 8 && m < 11
		if peak := tl.lossPeakAt(int64(m), i30); (peak > 0) != want || want && peak != 20 {
			t.Fatalf("minute %d peak %v", m, peak)
		}
	}
	// The highest of the five confirming windows precedes the zero-loss tail.
	if peak := lossTimeline("111101100").lossPeakAt(8, i30); peak != 40 {
		t.Fatalf("confirmation peak %v", peak)
	}
	// A single low followed by a high must not reset an active alert.
	if peak := lossTimeline("101001010001").lossPeakAt(11, i30); peak != 20 {
		t.Fatalf("bounce peak %v", peak)
	}
	for _, gap := range []int{4, 8, 9} {
		tl := lossTimeline("11111111111111").unusable(gap)
		if tl.lossPeakAt(int64(gap+4), i30) != 0 {
			t.Fatalf("bridged interruption %d", gap)
		}
	}
}

func TestLossSparseSettlements(t *testing.T) {
	// Two attempts five minutes apart can satisfy one window. The four
	// intervening ticks must advance neither confirmation nor recovery.
	tl := tlOf(52)
	for i := 0; i <= 45; i += 5 {
		lost := 0
		if i <= 25 {
			lost = 1
		}
		tl.data(i, 1, lost, lost, 300000)
		tl.Mins[i].Bucket.TCP = qualityTCPBucket{Samples: 1, Attempts: 1, Loss: lost}
	}
	for m := 0; m <= 45; m++ {
		if got := tl.lossPeakAt(int64(m), 300000) > 0; got != (m >= 25 && m < 40) {
			t.Fatalf("minute %d loss=%v", m, got)
		}
	}
	tl.Mins[30] = qualityMinute{}
	if tl.lossPeakAt(30, 300000) > 0 {
		t.Fatal("expired evidence still red")
	}
}

func TestLossHistoryCardAndReopen(t *testing.T) {
	c := newCardKit(t)
	for i, ch := range "10100101020000000" {
		lost := int(ch - '0')
		b := c.tcp(2-lost, 0, lost, 0)
		b.TCP = qualityTCPBucket{Samples: 2, Attempts: 2, Loss: lost}
		c.put("telecom", "ipv4", "tcp", c.minute(int64(i)), b)
	}
	for end := 8; end <= 17; end++ {
		now := c.at(float64(end)).Add(90 * time.Second)
		if end == 16 {
			// Reopen after the first healthy window. No in-process state survives.
			path := filepath.Join(t.TempDir(), "restart.db")
			if _, err := c.s.db.Exec("VACUUM INTO ?", path); err != nil {
				t.Fatal(err)
			}
			if err := c.s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(c.ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			c.s = s
		}
		if err := c.s.SweepNetworkAlerts(c.ctx, now); err != nil {
			t.Fatal(err)
		}
		alerts, err := c.s.NetworkAlerts(c.ctx, c.id, now)
		if err != nil {
			t.Fatal(err)
		}
		lane := c.telecom(c.summary(now, "ipv4")).TCP
		active := end >= 9 && end < 16
		if lane.Red.Active != active || (len(alerts) == 1 && alerts[0].End == nil) != active {
			t.Fatalf("end %d card=%v alerts=%+v", end, lane.Red, alerts)
		}
		if end < 9 {
			if len(alerts) != 0 {
				t.Fatal("premature history")
			}
			continue
		}
		if len(alerts) != 1 {
			t.Fatalf("end %d alerts=%v", end, alerts)
		}
		a := alerts[0]
		want := 40.0
		if end == 9 {
			want = 20
		}
		if a.Reason != "loss" || a.Start != c.at(9).UnixMilli() || a.WorstLoss == nil || *a.WorstLoss != want || a.WorstP95 == nil || *a.WorstP95 != 50 || a.WorstFailure != nil {
			t.Fatalf("end %d alert=%+v", end, a)
		}
		if !active && *a.End != c.at(16).UnixMilli() {
			t.Fatalf("end=%v", *a.End)
		}
		if end > 9 && (len(lane.AlertRuns) != 1 || lane.AlertRuns[0].Start != a.Start || lane.AlertRuns[0].End != c.at(float64(min(end, 16))).UnixMilli()) {
			t.Fatalf("end %d runs=%v", end, lane.AlertRuns)
		}
	}
}

func TestLossAndLatencyShareHistory(t *testing.T) {
	c := newCardKit(t)
	for i, ch := range "101001010000200" {
		lost := int(ch - '0')
		b := c.tcp(0, 2-lost, lost, 800)
		b.TCP = qualityTCPBucket{Samples: 2, Attempts: 2, Loss: lost}
		c.put("telecom", "ipv4", "tcp", c.minute(int64(i)), b)
	}
	for _, end := range []int{5, 6, 9, 12, 15} {
		now := c.at(float64(end)).Add(90 * time.Second)
		if err := c.s.SweepNetworkAlerts(c.ctx, now); err != nil {
			t.Fatal(err)
		}
		alerts, err := c.s.NetworkAlerts(c.ctx, c.id, now)
		if err != nil || len(alerts) != 1 {
			t.Fatalf("alerts=%v err=%v", alerts, err)
		}
		a := alerts[0]
		if a.Start != c.at(5).UnixMilli() || a.End != nil || a.WorstP95 == nil || *a.WorstP95 != 800 {
			t.Fatalf("split event %+v", a)
		}
		if end <= 6 {
			if a.Reason != "latency_failure" || a.WorstLoss == nil || *a.WorstLoss != float64(end-5)*50 {
				t.Fatalf("latency-only alert %+v", a)
			}
		} else if a.Reason != "loss" || a.WorstLoss == nil || *a.WorstLoss != 20 {
			t.Fatalf("lost cause %+v", a)
		}
	}
}

func TestLossAlertTargetChange(t *testing.T) {
	c := newCardKit(t)
	seed := func(start int64) {
		for i := start; i < start+9; i++ {
			b := c.tcp(1, 0, 1, 0)
			b.TCP = qualityTCPBucket{Samples: 2, Attempts: 2, Loss: 1}
			c.put("telecom", "ipv4", "tcp", c.minute(i), b)
		}
	}
	sweep := func(end float64) []NetworkAlert {
		now := c.at(end).Add(90 * time.Second)
		if err := c.s.SweepNetworkAlerts(c.ctx, now); err != nil {
			t.Fatal(err)
		}
		alerts, err := c.s.NetworkAlerts(c.ctx, c.id, now)
		if err != nil {
			t.Fatal(err)
		}
		return alerts
	}
	seed(0)
	if a := sweep(9); len(a) != 1 || a[0].End != nil {
		t.Fatalf("initial alerts %+v", a)
	}
	c.now = c.at(11).Add(time.Second)
	c.cfg = c.save(30000, v4Slot("telecom", "new.example.net", 443, "v4tcp"))
	seed(12)
	if a := sweep(20); len(a) != 1 || a[0].End == nil {
		t.Fatalf("bridged targets %+v", a)
	}
	if a := sweep(21); len(a) != 2 || a[0].Start != c.at(21).UnixMilli() || a[0].TargetID == a[1].TargetID {
		t.Fatalf("new target alerts %+v", a)
	}
}
