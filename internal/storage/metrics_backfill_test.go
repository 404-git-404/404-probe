package storage

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func openBackfillTestStore(t *testing.T) (*Store, string, time.Time) {
	t.Helper()
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	agentID := "agent-backfill-1"
	if err := store.AddAgent(t.Context(), agentID, "Backfill Node", auth.Hash("token-1"), base); err != nil {
		t.Fatal(err)
	}
	return store, agentID, base
}

func makeBackfillTestReport(agentID string, seq uint64, at time.Time, rx, tx uint64, cpu float64) protocol.Report {
	steal := 1.2
	return protocol.Report{
		AgentID:         agentID,
		Epoch:           1,
		SessionID:       "session-1",
		Sequence:        seq,
		CollectedAt:     at.UnixMilli(),
		Hostname:        "node-1",
		OS:              "debian 13",
		Arch:            "amd64",
		BootID:          "boot-1",
		Uptime:          1000 + seq*10,
		CPUPercent:      cpu,
		CPUStealPercent: &steal,
		RAMUsed:         400,
		RAMTotal:        1000,
		RAMPercent:      40,
		SwapUsed:        10,
		SwapTotal:       100,
		SwapPercent:     10,
		DiskUsed:        300,
		DiskTotal:       1000,
		DiskPercent:     30,
		Load1:           0.5,
		Load5:           0.4,
		Load15:          0.3,
		RXBytes:         rx,
		TXBytes:         tx,
	}
}

// agentBackfill aggregates reports into minutes the way the Agent does, counting
// traffic from previous on.
func agentBackfill(previous protocol.Report, reports ...protocol.Report) []protocol.MetricsBackfillMinute {
	var out []protocol.MetricsBackfillMinute
	last := protocol.NewTrafficSample(previous)
	for _, r := range reports {
		bucket := r.CollectedAt / 60000 * 60000
		if len(out) == 0 || out[len(out)-1].Bucket != bucket {
			out = append(out, protocol.MetricsBackfillMinute{Bucket: bucket})
		}
		m := &out[len(out)-1]
		current := protocol.NewTrafficSample(r)
		rx, tx, _ := protocol.TrafficDelta(last, current)
		last = current
		m.Samples++
		m.CPUSum += r.CPUPercent
		m.RAMSum += r.RAMPercent
		m.SwapSum += r.SwapPercent
		m.DiskSum += r.DiskPercent
		m.Load1Sum += r.Load1
		m.Load5Sum += r.Load5
		m.Load15Sum += r.Load15
		if r.CPUStealPercent != nil {
			m.StealSum += *r.CPUStealPercent
			m.StealSamples++
		}
		m.RXDelta += rx
		m.TXDelta += tx
	}
	return out
}

func backfillRequest(now time.Time, minutes ...protocol.MetricsBackfillMinute) protocol.MetricsBackfillRequest {
	return protocol.MetricsBackfillRequest{Epoch: 1, SessionID: "session-1", AgentNow: now.UnixMilli(), Minutes: minutes}
}

func saveBackfillReport(t *testing.T, s *Store, r protocol.Report, at time.Time) State {
	t.Helper()
	state, accepted, reason, err := s.ProcessReport(t.Context(), r.AgentID, r, at)
	if err != nil || !accepted {
		t.Fatalf("report %d: accepted=%v reason=%s err=%v", r.Sequence, accepted, reason, err)
	}
	return state
}

type minuteRow struct {
	samples, rateSamples, stealSamples int
	cpu, rxRate, steal                 float64
	rx, tx                             int64
}

func readMinuteRow(t *testing.T, s *Store, id string, at time.Time) minuteRow {
	t.Helper()
	var m minuteRow
	if err := s.db.QueryRowContext(t.Context(), `SELECT samples,cpu_sum,rate_samples,rx_rate_sum,steal_samples,steal_sum,rx_total,tx_total FROM minute_metrics WHERE agent_id=? AND bucket=?`,
		id, at.UnixMilli()).Scan(&m.samples, &m.cpu, &m.rateSamples, &m.rxRate, &m.stealSamples, &m.steal, &m.rx, &m.tx); err != nil {
		t.Fatalf("minute %s: %v", at.Format("15:04"), err)
	}
	return m
}

func TestProcessReportReturnsReplacedCollectedAt(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	first := saveBackfillReport(t, store, makeBackfillTestReport(id, 1, base, 1000, 1000, 10), base)
	if first.PreviousCollectedAt != 0 {
		t.Fatalf("first report replaced %d", first.PreviousCollectedAt)
	}
	// The Agent's clock, not the receive time.
	second := saveBackfillReport(t, store, makeBackfillTestReport(id, 2, base.Add(10*time.Second), 2000, 2000, 10), base.Add(5*time.Minute))
	if second.PreviousCollectedAt != base.UnixMilli() {
		t.Fatalf("previous collected_at=%d want %d", second.PreviousCollectedAt, base.UnixMilli())
	}
}

func TestBackfillMinuteMetricsWholeMinuteSkipWindowAndIdempotency(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()

	// Normal reports at 15:00:10 and 15:08:10 leave 15:01..15:07 missing.
	saveBackfillReport(t, store, makeBackfillTestReport(id, 1, base.Add(10*time.Second), 5_000_000, 1_000_000, 10), base.Add(10*time.Second))
	saveBackfillReport(t, store, makeBackfillTestReport(id, 2, base.Add(8*time.Minute+10*time.Second), 5_800_000, 1_800_000, 50), base.Add(8*time.Minute+10*time.Second))

	now := base.Add(8*time.Minute + 15*time.Second)
	minute := func(at time.Time) protocol.MetricsBackfillMinute {
		return protocol.MetricsBackfillMinute{Bucket: at.UnixMilli(), Samples: 1, CPUSum: 99}
	}
	req := backfillRequest(now,
		minute(base.Add(-58*time.Minute)), // 66 minutes old
		minute(base),                      // exists
		protocol.MetricsBackfillMinute{Bucket: base.Add(time.Minute).UnixMilli(), Samples: 2, CPUSum: 60,
			RXRateSum: 1000, TXRateSum: 500, RateSamples: 1, StealSum: 6, StealSamples: 2, RXDelta: 150_000, TXDelta: 140_000},
		minute(base.Add(8*time.Minute)),  // exists
		minute(base.Add(11*time.Minute)), // more than 2 minutes ahead
	)
	res, err := store.BackfillMinuteMetrics(ctx, id, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if res != (protocol.MetricsBackfillResponse{Accepted: true, InsertedBuckets: 1, InsertedSamples: 2, SkippedBuckets: 2, RejectedBuckets: 2}) {
		t.Fatalf("response=%+v", res)
	}
	if got := readMinuteRow(t, store, id, base); got.samples != 1 || got.cpu != 10 {
		t.Fatalf("existing bucket mutated: %+v", got)
	}
	want := minuteRow{samples: 2, rateSamples: 1, stealSamples: 2, cpu: 60, rxRate: 1000, steal: 6, rx: 150_000, tx: 140_000}
	if got := readMinuteRow(t, store, id, base.Add(time.Minute)); got != want {
		t.Fatalf("inserted bucket=%+v want %+v", got, want)
	}
	traffic, err := store.TrafficRange(ctx, id, base.UnixMilli(), now.UnixMilli(), now)
	if err != nil || traffic.Points[1] == nil || *traffic.Points[1] != (TrafficPoint{1000, 500, 1000, 500}) {
		t.Fatalf("backfilled minute missing from traffic range: %+v, %v", traffic, err)
	}

	res, err = store.BackfillMinuteMetrics(ctx, id, req, now)
	if err != nil || res != (protocol.MetricsBackfillResponse{Accepted: true, SkippedBuckets: 3, RejectedBuckets: 2}) {
		t.Fatalf("resend=%+v err=%v", res, err)
	}

	stale := req
	stale.SessionID = "old-session"
	if _, err := store.BackfillMinuteMetrics(ctx, id, stale, now); !errors.Is(err, ErrMetricsBackfillStaleSession) {
		t.Fatalf("stale session err=%v", err)
	}
	if _, err := store.DisableAgent(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BackfillMinuteMetrics(ctx, id, req, now); !errors.Is(err, ErrAgentDisabled) {
		t.Fatalf("disabled err=%v", err)
	}
}

// rx_total is the bucket before plus the increment, never past the bucket after;
// without a bucket before it takes the one after, and without either the state's.
func TestBackfillMinuteMetricsTotalsFollowNeighbours(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()
	saveBackfillReport(t, store, makeBackfillTestReport(id, 1, base.Add(10*time.Minute), 1000, 2000, 10), base.Add(10*time.Minute))
	saveBackfillReport(t, store, makeBackfillTestReport(id, 2, base.Add(20*time.Minute), 6000, 7000, 10), base.Add(20*time.Minute))
	now := base.Add(20*time.Minute + 5*time.Second)
	at := func(m int, delta uint64) protocol.MetricsBackfillMinute {
		return protocol.MetricsBackfillMinute{Bucket: base.Add(time.Duration(m) * time.Minute).UnixMilli(), Samples: 1, RXDelta: delta, TXDelta: delta * 2}
	}
	check := func(m int, rx, tx int64) {
		t.Helper()
		if got := readMinuteRow(t, store, id, base.Add(time.Duration(m)*time.Minute)); got.rx != rx || got.tx != tx {
			t.Fatalf("minute %d totals=(%d,%d) want (%d,%d)", m, got.rx, got.tx, rx, tx)
		}
	}
	// Bucket 10 holds (0,0) and bucket 20 holds (5000,5000).
	if _, err := store.BackfillMinuteMetrics(ctx, id, backfillRequest(now, at(8, 70), at(11, 100), at(12, 300), at(13, 90_000), at(14, 1)), now); err != nil {
		t.Fatal(err)
	}
	check(8, 0, 0)
	check(11, 100, 200)
	check(12, 400, 800)
	check(13, 5000, 5000)
	check(14, 5000, 5000)

	if _, err := store.db.ExecContext(ctx, `DELETE FROM minute_metrics WHERE agent_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BackfillMinuteMetrics(ctx, id, backfillRequest(now, at(15, 70), at(16, 30)), now); err != nil {
		t.Fatal(err)
	}
	check(15, 5000, 5000) // agent_state
	check(16, 5000, 5000) // capped at agent_state so totals never inflate or go backwards

	// A future bucket within metricsBackfillMaxFuture (no next bucket) must also
	// never push minute_metrics above agent_state.
	if _, err := store.BackfillMinuteMetrics(ctx, id, backfillRequest(now, at(21, 900_000)), now); err != nil {
		t.Fatal(err)
	}
	check(21, 5000, 5000)
}

func TestBackfillMinuteMetricsNoStateAndConcurrentSubmissions(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()
	now := base.Add(10 * time.Minute)

	// Before any normal report exists (no agent_state row), backfilled deltas
	// must not fabricate traffic above 0.
	res, err := store.BackfillMinuteMetrics(ctx, id, backfillRequest(now,
		protocol.MetricsBackfillMinute{Bucket: base.Add(time.Minute).UnixMilli(), Samples: 1, RXDelta: 500, TXDelta: 600},
		protocol.MetricsBackfillMinute{Bucket: base.Add(2 * time.Minute).UnixMilli(), Samples: 1, RXDelta: 900_000, TXDelta: 800_000},
	), now)
	if err != nil || res.InsertedBuckets != 2 {
		t.Fatalf("no-state backfill=%+v err=%v", res, err)
	}
	for _, m := range []int{1, 2} {
		if got := readMinuteRow(t, store, id, base.Add(time.Duration(m)*time.Minute)); got.rx != 0 || got.tx != 0 {
			t.Fatalf("no-state minute %d totals=(%d,%d) want (0,0)", m, got.rx, got.tx)
		}
	}

	// Concurrent duplicate submissions must serialize cleanly with zero errors
	// and insert each missing minute exactly once.
	req := backfillRequest(now,
		protocol.MetricsBackfillMinute{Bucket: base.Add(3 * time.Minute).UnixMilli(), Samples: 2, CPUSum: 40},
		protocol.MetricsBackfillMinute{Bucket: base.Add(4 * time.Minute).UnixMilli(), Samples: 2, CPUSum: 60},
	)
	const workers = 8
	errs := make(chan error, workers)
	inserted := make(chan int, workers)
	for range workers {
		go func() {
			r, err := store.BackfillMinuteMetrics(ctx, id, req, now)
			errs <- err
			inserted <- r.InsertedBuckets
		}()
	}
	totalInserted := 0
	for range workers {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent backfill error: %v", err)
		}
		totalInserted += <-inserted
	}
	if totalInserted != 2 {
		t.Fatalf("concurrent totalInserted=%d want 2", totalInserted)
	}
}

// Buckets arrive in the Agent's clock; the Server moves them by whole minutes.
func TestBackfillMinuteMetricsCorrectsAgentClock(t *testing.T) {
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{
		{"fast 5m", 5 * time.Minute},
		{"slow 5m", -5 * time.Minute},
		{"fast 5m and 20s", 5*time.Minute + 20*time.Second},
		{"slow 25s", -25 * time.Second},
		{"two hours fast", 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, id, base := openBackfillTestStore(t)
			saveBackfillReport(t, store, makeBackfillTestReport(id, 1, base.Add(tc.skew), 1000, 1000, 10), base)
			saveBackfillReport(t, store, makeBackfillTestReport(id, 2, base.Add(3*time.Minute+tc.skew), 2000, 2000, 10), base.Add(3*time.Minute))
			now := base.Add(3*time.Minute + time.Second)
			shift := tc.skew.Round(time.Minute)
			req := backfillRequest(now.Add(tc.skew),
				protocol.MetricsBackfillMinute{Bucket: base.Add(time.Minute + shift).UnixMilli(), Samples: 6, CPUSum: 60},
				protocol.MetricsBackfillMinute{Bucket: base.Add(2*time.Minute + shift).UnixMilli(), Samples: 6, CPUSum: 120})
			res, err := store.BackfillMinuteMetrics(t.Context(), id, req, now)
			if err != nil || res.InsertedBuckets != 2 {
				t.Fatalf("response=%+v err=%v", res, err)
			}
			if a, b := readMinuteRow(t, store, id, base.Add(time.Minute)), readMinuteRow(t, store, id, base.Add(2*time.Minute)); a.cpu != 60 || b.cpu != 120 {
				t.Fatalf("shifted buckets=%+v %+v", a, b)
			}
		})
	}
}

func TestBackfillMinuteMetricsTrafficUsageAndNoLiveStateMutation(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)

	// Setup two identical stores: continuous (no failover) vs failover (rolled back 3m + 5m outage + backfill).
	continuous, err := Open(ctx, filepath.Join(t.TempDir(), "continuous.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer continuous.Close()
	failover, err := Open(ctx, filepath.Join(t.TempDir(), "failover.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer failover.Close()

	id := "agent-traffic-1"
	plan := AgentPlan{
		AgentID:     id,
		TrafficMode: "sum",
		CycleKind:   "monthly",
		CycleCount:  1,
		CycleAnchor: "2026-12-01",
		Timezone:    "UTC",
	}
	for _, s := range []*Store{continuous, failover} {
		if err := s.AddAgent(ctx, id, "Node", auth.Hash("tok"), base); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutAgentPlan(ctx, plan, nil, base); err != nil {
			t.Fatal(err)
		}
	}

	var seq uint64
	var gapReports []protocol.Report
	var beforeGap protocol.Report
	// Run 25 minutes:
	// - Minutes 0..14: both stores receive reports.
	// - Minute 10: manual traffic reset on both stores.
	// - Minutes 15..22 (8 minutes): only continuous store receives reports; failover store misses them,
	//   Agent buffers them.
	// - Minutes 23..24: both stores receive reports; then failover store receives backfill for 15..22.
	for m := 0; m < 25; m++ {
		at := base.Add(time.Duration(m)*time.Minute + 15*time.Second)
		seq++
		rx := uint64(10_000_000 + m*1_000_000)
		tx := uint64(5_000_000 + m*500_000)
		rep := makeBackfillTestReport(id, seq, at, rx, tx, 25+float64(m%5))

		if _, accepted, _, err := continuous.ProcessReport(ctx, id, rep, at); err != nil || !accepted {
			t.Fatalf("continuous m=%d: %v", m, err)
		}
		if m < 15 || m >= 23 {
			if _, accepted, _, err := failover.ProcessReport(ctx, id, rep, at); err != nil || !accepted {
				t.Fatalf("failover m=%d: %v", m, err)
			}
			if m == 14 {
				beforeGap = rep
			}
		} else {
			gapReports = append(gapReports, rep)
		}
		if m == 10 {
			reqID := "0123456789abcdef0123456789abcdef"
			if _, err := continuous.ResetTrafficTotals(ctx, id, reqID, at.Add(time.Second), time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := failover.ResetTrafficTotals(ctx, id, reqID, at.Add(time.Second), time.Minute); err != nil {
				t.Fatal(err)
			}
		}
	}

	now := base.Add(24*time.Minute + 20*time.Second)

	// Capture live state, presence, plan, and traffic totals BEFORE backfill on failover store.
	stateBefore, err := failover.ListStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	presenceBefore, err := failover.AgentPresenceHistory(ctx, id, base.UnixMilli(), now.UnixMilli(), now)
	if err != nil {
		t.Fatal(err)
	}
	planBefore, _, err := failover.GetAgentPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	totalsBefore, err := failover.TrafficTotals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	// Execute backfill on failover store.
	res, err := failover.BackfillMinuteMetrics(ctx, id, backfillRequest(now, agentBackfill(beforeGap, gapReports...)...), now)
	if err != nil {
		t.Fatal(err)
	}
	if res != (protocol.MetricsBackfillResponse{Accepted: true, InsertedBuckets: 8, InsertedSamples: 8}) {
		t.Fatalf("backfill result: %+v", res)
	}

	// Verify live state, presence events, plan, and traffic baseline totals were NOT altered by backfill.
	stateAfter, err := failover.ListStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stateAfter[0].Sequence != stateBefore[0].Sequence || stateAfter[0].LastSeen != stateBefore[0].LastSeen ||
		stateAfter[0].RXTotal != stateBefore[0].RXTotal || stateAfter[0].TXTotal != stateBefore[0].TXTotal {
		t.Fatalf("agent_state changed by backfill: before=%+v after=%+v", stateBefore[0], stateAfter[0])
	}
	presenceAfter, err := failover.AgentPresenceHistory(ctx, id, base.UnixMilli(), now.UnixMilli(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(presenceAfter.Events) != len(presenceBefore.Events) || presenceAfter.OnlineMS != presenceBefore.OnlineMS || presenceAfter.OfflineMS != presenceBefore.OfflineMS {
		t.Fatalf("presence changed by backfill: before=%+v after=%+v", presenceBefore, presenceAfter)
	}
	planAfter, _, err := failover.GetAgentPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	planCont, _, err := continuous.GetAgentPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if planAfter.UsageBytes != planBefore.UsageBytes || planAfter.UsageBytes != planCont.UsageBytes ||
		planAfter.CycleRXBytes != planCont.CycleRXBytes || planAfter.CycleTXBytes != planCont.CycleTXBytes {
		t.Fatalf("plan usage mismatch: before=%d after=%d continuous=%d", planBefore.UsageBytes, planAfter.UsageBytes, planCont.UsageBytes)
	}
	totalsAfter, err := failover.TrafficTotals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	totalsCont, err := continuous.TrafficTotals(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if totalsAfter.RXTotal != totalsBefore.RXTotal || totalsAfter.TXTotal != totalsBefore.TXTotal ||
		totalsAfter.RXTotal != totalsCont.RXTotal || totalsAfter.TXTotal != totalsCont.TXTotal ||
		!sameInt64(totalsAfter.StartedAt, totalsBefore.StartedAt) || !sameInt64(totalsAfter.StartedAt, totalsCont.StartedAt) {
		t.Fatalf("traffic baseline totals mismatch: before=%+v after=%+v cont=%+v", totalsBefore, totalsAfter, totalsCont)
	}

	// Verify Usage24h and monotonic minute_metrics rx_total/tx_total match continuous run!
	usageFailover, ok1, err := failover.GetUsage24h(ctx, id, now)
	if err != nil || !ok1 {
		t.Fatalf("failover Usage24h: ok=%v err=%v", ok1, err)
	}
	usageCont, ok2, err := continuous.GetUsage24h(ctx, id, now)
	if err != nil || !ok2 {
		t.Fatalf("continuous Usage24h: ok=%v err=%v", ok2, err)
	}
	if usageFailover != usageCont {
		t.Fatalf("Usage24h mismatch: failover=%+v continuous=%+v", usageFailover, usageCont)
	}

	histFailover, err := failover.History(ctx, id, base)
	if err != nil {
		t.Fatal(err)
	}
	histCont, err := continuous.History(ctx, id, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(histFailover) != len(histCont) {
		t.Fatalf("history length: failover=%d cont=%d", len(histFailover), len(histCont))
	}
	for i := range histFailover {
		if histFailover[i].Timestamp != histCont[i].Timestamp ||
			histFailover[i].RXTotal != histCont[i].RXTotal ||
			histFailover[i].TXTotal != histCont[i].TXTotal ||
			math.Abs(histFailover[i].CPU-histCont[i].CPU) > 1e-6 {
			t.Fatalf("history point %d mismatch: failover=%+v cont=%+v", i, histFailover[i], histCont[i])
		}
	}
}

// An interface that appears and disappears inside the gap must leave the same
// 24h usage as reports that never stopped.
func TestBackfill24hUsageAcrossInterfaceChurn(t *testing.T) {
	failover, failID, base := openBackfillTestStore(t)
	continuous, continuousID, _ := openBackfillTestStore(t)
	report := func(id string, seq uint64, at time.Time, eth0, eth1 uint64) protocol.Report {
		r := makeBackfillTestReport(id, seq, at, eth0+eth1, eth0+eth1, 10)
		r.NetworkCounters = &protocol.NetworkCounterSet{Version: 1,
			Interfaces: []protocol.NetworkInterfaceCounter{{Name: "eth0", RXBytes: eth0, TXBytes: eth0}}}
		if eth1 > 0 {
			r.NetworkCounters.Interfaces = append(r.NetworkCounters.Interfaces,
				protocol.NetworkInterfaceCounter{Name: "eth1", RXBytes: eth1, TXBytes: eth1})
		}
		return r
	}
	before := base.Add(10 * time.Second)
	added := base.Add(2*time.Minute + 10*time.Second)
	removed := base.Add(3*time.Minute + 10*time.Second)
	after := base.Add(5*time.Minute + 10*time.Second)
	saveBackfillReport(t, continuous, report(continuousID, 1, before, 1000, 0), before)
	saveBackfillReport(t, continuous, report(continuousID, 2, added, 1200, 1_000_000), added)
	saveBackfillReport(t, continuous, report(continuousID, 3, removed, 1500, 0), removed)
	saveBackfillReport(t, continuous, report(continuousID, 4, after, 1600, 0), after)
	saveBackfillReport(t, failover, report(failID, 1, before, 1000, 0), before)
	saveBackfillReport(t, failover, report(failID, 4, after, 1600, 0), after)

	minutes := agentBackfill(report(failID, 1, before, 1000, 0), report(failID, 2, added, 1200, 1_000_000), report(failID, 3, removed, 1500, 0))
	res, err := failover.BackfillMinuteMetrics(t.Context(), failID, backfillRequest(after, minutes...), after)
	if err != nil || res.InsertedBuckets != 2 {
		t.Fatalf("backfill=%+v err=%v", res, err)
	}
	// The window starts inside the filled gap.
	for _, offset := range []time.Duration{2 * time.Minute, 3 * time.Minute} {
		window := base.Add(24*time.Hour + offset)
		want, ok, err := continuous.GetUsage24h(t.Context(), continuousID, window)
		if err != nil || !ok || want.RX == 0 {
			t.Fatalf("continuous usage: %+v %v %v", want, ok, err)
		}
		got, ok, err := failover.GetUsage24h(t.Context(), failID, window)
		if err != nil || !ok || got != want {
			t.Fatalf("24h usage from %s: %+v %v %v; continuous: %+v", offset, got, ok, err, want)
		}
	}
}

func TestQualityReceiptsRetentionAndBackfillDedup(t *testing.T) {
	if QualityReceiptRetention < time.Hour {
		t.Fatalf("QualityReceiptRetention=%v < 1h", QualityReceiptRetention)
	}
	if QualityRawRetention < time.Hour {
		t.Fatalf("QualityRawRetention=%v < 1h", QualityRawRetention)
	}
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()

	r := makeBackfillTestReport(id, 1, base, 1000, 1000, 10)
	r.NetworkQuality = true
	if _, accepted, _, err := store.ProcessReport(ctx, id, r, base); err != nil || !accepted {
		t.Fatal(err)
	}
	cfg, err := store.UpdateQualityConfig(ctx, id, protocol.QualityConfigUpdate{
		ExpectedRevision: "0",
		Enabled:          true,
		Choices:          []protocol.QualityChoice{{Slot: "telecom", Source: "catalog", Protocol: "tcp", Host: "127.0.0.1", Port: 80}},
	}, qualityTestResolver, base)
	if err != nil || len(cfg.Targets) == 0 {
		t.Fatalf("config=%+v err=%v", cfg, err)
	}
	var target protocol.QualityTarget
	for _, tgt := range cfg.Targets {
		if tgt.Status == "active" {
			target = tgt
			break
		}
	}
	if target.ID == "" {
		t.Fatal("no active target")
	}

	lat := 12.5
	sample1 := protocol.QualitySample{
		Sequence:       "1",
		TargetID:       target.ID,
		ConfigRevision: cfg.Revision,
		SlotRevision:   target.SlotRevision,
		ScheduledAt:    base.Add(30 * time.Second).UnixMilli(),
		StartedAt:      base.Add(30 * time.Second).UnixMilli(),
		FinishedAt:     base.Add(30*time.Second + 15*time.Millisecond).UnixMilli(),
		DurationMS:     15,
		Outcome:        "success",
		ResolvedIP:     "1.1.1.1",
		LatencyMS:      &lat,
	}
	sample2 := sample1
	sample2.Sequence = "2"
	sample2.ScheduledAt = base.Add(90 * time.Second).UnixMilli()
	sample2.StartedAt = sample2.ScheduledAt
	sample2.FinishedAt = sample2.ScheduledAt + 15

	batch1 := protocol.QualityBatch{Version: 1, Epoch: "1", SessionID: "session-1", Samples: []protocol.QualitySample{sample1}}
	ack1, err := store.SaveQualityBatch(ctx, id, batch1, base.Add(40*time.Second))
	if err != nil || len(ack1.Results) != 1 || ack1.Results[0][2] != "committed" {
		t.Fatalf("initial commit: %+v err=%v", ack1, err)
	}

	// Replay sample1 (already in quality_raw) + sample2 (missing on standby) 10 minutes later.
	replayTime := base.Add(10 * time.Minute)
	batchReplay := protocol.QualityBatch{Version: 1, Epoch: "1", SessionID: "session-1", Samples: []protocol.QualitySample{sample1, sample2}}
	ackReplay, err := store.SaveQualityBatch(ctx, id, batchReplay, replayTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(ackReplay.Results) != 2 || ackReplay.Results[0][2] != "duplicate" || ackReplay.Results[1][2] != "committed" {
		t.Fatalf("replay ack=%+v want [duplicate, committed]", ackReplay.Results)
	}

	// Delete sample1 from quality_raw while keeping quality_receipts (simulating receipt-only dedup).
	if _, err := store.db.ExecContext(ctx, `DELETE FROM quality_raw WHERE agent_id=? AND seq=1`, id); err != nil {
		t.Fatal(err)
	}
	ackReceiptOnly, err := store.SaveQualityBatch(ctx, id, batch1, replayTime.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(ackReceiptOnly.Results) != 1 || ackReceiptOnly.Results[0][2] != "duplicate" {
		t.Fatalf("receipt-only dedup ack=%+v want duplicate", ackReceiptOnly.Results)
	}

	// Verify total committed facts/minute rows == 2 (no double counting).
	var factsCount, minuteCount int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quality_facts WHERE target_id=?`, target.ID).Scan(&factsCount); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT SUM(count) FROM quality_minute WHERE target_id=?`, target.ID).Scan(&minuteCount); err != nil {
		t.Fatal(err)
	}
	if factsCount != 2 || minuteCount != 2 {
		t.Fatalf("duplicate rows detected: facts=%d minuteCount=%d want 2", factsCount, minuteCount)
	}
}
