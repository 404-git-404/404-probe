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

func TestLatestMinuteMetricBucket(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()

	cursor, err := store.MetricsBackfillCursor(ctx, id)
	if err != nil || cursor.HasData || cursor.LatestBucket != 0 || cursor.LastCollectedAt != 0 {
		t.Fatalf("empty cursor: %+v err=%v", cursor, err)
	}

	r1 := makeBackfillTestReport(id, 1, base.Add(10*time.Second), 1000, 2000, 10)
	if _, accepted, _, err := store.ProcessReport(ctx, id, r1, base.Add(10*time.Second)); err != nil || !accepted {
		t.Fatalf("r1: accepted=%v err=%v", accepted, err)
	}
	r2At := base.Add(2*time.Minute + 5*time.Second)
	r2 := makeBackfillTestReport(id, 2, r2At, 2000, 4000, 20)
	if _, accepted, _, err := store.ProcessReport(ctx, id, r2, r2At); err != nil || !accepted {
		t.Fatalf("r2: accepted=%v err=%v", accepted, err)
	}

	cursor, err = store.MetricsBackfillCursor(ctx, id)
	if err != nil || !cursor.HasData || cursor.LatestBucket != base.Add(2*time.Minute).UnixMilli() || cursor.LastCollectedAt != r2At.UnixMilli() {
		t.Fatalf("cursor=%+v err=%v want bucket=%d collected=%d", cursor, err, base.Add(2*time.Minute).UnixMilli(), r2At.UnixMilli())
	}

	bucket, hasData, err := store.LatestMinuteMetricBucket(ctx, id)
	if err != nil || !hasData || bucket != base.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("wrapper cursor=%d hasData=%v err=%v want=%d", bucket, hasData, err, base.Add(2*time.Minute).UnixMilli())
	}

	if _, err := store.DisableAgent(ctx, id, base.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MetricsBackfillCursor(ctx, id); !errors.Is(err, ErrAgentDisabled) {
		t.Fatalf("disabled cursor err=%v want ErrAgentDisabled", err)
	}
}

func TestBackfillMinuteMetricsWholeMinuteSkipWindowAndIdempotency(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()

	// Normal reports at 15:00:10 and 15:08:10 leave 15:01..15:07 missing.
	r1 := makeBackfillTestReport(id, 1, base.Add(10*time.Second), 5_000_000, 1_000_000, 10)
	if _, accepted, _, err := store.ProcessReport(ctx, id, r1, base.Add(10*time.Second)); err != nil || !accepted {
		t.Fatalf("r1 failed: %v", err)
	}
	r2 := makeBackfillTestReport(id, 2, base.Add(8*time.Minute+10*time.Second), 5_800_000, 1_800_000, 50)
	if _, accepted, _, err := store.ProcessReport(ctx, id, r2, base.Add(8*time.Minute+10*time.Second)); err != nil || !accepted {
		t.Fatalf("r2 failed: %v", err)
	}

	now := base.Add(8*time.Minute + 15*time.Second)
	steal2 := 2.0
	steal4 := 4.0
	rxRate := 1000.0
	txRate := 500.0
	req := protocol.MetricsBackfillRequest{
		Epoch:     1,
		SessionID: "session-1",
		BootID:    "boot-1",
		Samples: []protocol.MetricsBackfillSample{
			// Too old (> 65 min before now) -> rejected_window
			{CollectedAt: now.Add(-66 * time.Minute).UnixMilli(), CPUPercent: 99, RAMPercent: 10, SwapPercent: 1, DiskPercent: 10, RXBytes: 1, TXBytes: 1},
			// Existing bucket 15:00 -> skipped_existing
			{CollectedAt: base.Add(20 * time.Second).UnixMilli(), CPUPercent: 99, RAMPercent: 99, SwapPercent: 99, DiskPercent: 99, RXBytes: 5_010_000, TXBytes: 1_010_000},
			// Missing bucket 15:01 (2 samples, one with steal+rate, one without rate)
			{CollectedAt: base.Add(1*time.Minute + 10*time.Second).UnixMilli(), CPUPercent: 20, CPUStealPercent: &steal2, RAMPercent: 40, SwapPercent: 10, DiskPercent: 30, Load1: 1, Load5: 2, Load15: 3, RXRate: &rxRate, TXRate: &txRate, RXBytes: 5_100_000, TXBytes: 1_100_000},
			{CollectedAt: base.Add(1*time.Minute + 20*time.Second).UnixMilli(), CPUPercent: 40, CPUStealPercent: &steal4, RAMPercent: 60, SwapPercent: 20, DiskPercent: 40, Load1: 3, Load5: 4, Load15: 5, RXBytes: 5_150_000, TXBytes: 1_150_000},
			// Existing bucket 15:08 -> skipped_existing
			{CollectedAt: base.Add(8*time.Minute + 5*time.Second).UnixMilli(), CPUPercent: 99, RAMPercent: 99, SwapPercent: 99, DiskPercent: 99, RXBytes: 5_790_000, TXBytes: 1_790_000},
			// Too far in future (> 2 min after now) -> rejected_window
			{CollectedAt: now.Add(3 * time.Minute).UnixMilli(), CPUPercent: 99, RAMPercent: 10, SwapPercent: 1, DiskPercent: 10, RXBytes: 6_000_000, TXBytes: 2_000_000},
		},
	}

	res, err := store.BackfillMinuteMetrics(ctx, id, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted || res.InsertedBuckets != 1 || res.InsertedSamples != 2 || res.SkippedExisting != 2 || res.RejectedWindow != 2 {
		t.Fatalf("unexpected response: %+v", res)
	}

	// Verify existing 15:00 bucket was NOT touched.
	var samples int
	var cpuSum float64
	if err := store.db.QueryRowContext(ctx, `SELECT samples,cpu_sum FROM minute_metrics WHERE agent_id=? AND bucket=?`, id, base.UnixMilli()).Scan(&samples, &cpuSum); err != nil {
		t.Fatal(err)
	}
	if samples != 1 || cpuSum != 10 {
		t.Fatalf("existing bucket mutated: samples=%d cpuSum=%v", samples, cpuSum)
	}

	// Verify inserted 15:01 bucket averages, steal, rate_samples, rx_total, tx_total.
	var rateSamples, stealSamples int
	var stealSum, rxRateSum, txRateSum float64
	var rxTotal, txTotal int64
	if err := store.db.QueryRowContext(ctx, `SELECT samples,cpu_sum,rate_samples,rx_rate_sum,tx_rate_sum,steal_samples,steal_sum,rx_total,tx_total FROM minute_metrics WHERE agent_id=? AND bucket=?`,
		id, base.Add(time.Minute).UnixMilli()).Scan(&samples, &cpuSum, &rateSamples, &rxRateSum, &txRateSum, &stealSamples, &stealSum, &rxTotal, &txTotal); err != nil {
		t.Fatal(err)
	}
	if samples != 2 || cpuSum != 60 || rateSamples != 1 || rxRateSum != 1000 || txRateSum != 500 || stealSamples != 2 || stealSum != 6 {
		t.Fatalf("inserted bucket mismatch: samples=%d cpu=%v rateSamples=%d stealSamples=%d stealSum=%v", samples, cpuSum, rateSamples, stealSamples, stealSum)
	}
	// r1 started with rx_total=0 at raw=5_000_000; r2 has rx_total=800_000 at raw=5_800_000.
	// At raw=5_150_000, anchored rx_total must be 150_000 and tx_total 150_000!
	if rxTotal != 150_000 || txTotal != 150_000 {
		t.Fatalf("anchored totals=(%d,%d) want (150000,150000)", rxTotal, txTotal)
	}

	// Resending the same batch must be 100% idempotent.
	res2, err := store.BackfillMinuteMetrics(ctx, id, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Accepted || res2.InsertedBuckets != 0 || res2.InsertedSamples != 0 || res2.SkippedExisting != 4 || res2.RejectedWindow != 2 {
		t.Fatalf("second backfill not idempotent: %+v", res2)
	}

	// Stale session or epoch must be rejected.
	stale := req
	stale.SessionID = "old-session"
	if _, err := store.BackfillMinuteMetrics(ctx, id, stale, now); !errors.Is(err, ErrMetricsBackfillStaleSession) {
		t.Fatalf("stale session err=%v want ErrMetricsBackfillStaleSession", err)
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
	var gapSamples []protocol.MetricsBackfillSample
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
		} else {
			rxRate := 1_000_000.0 / 60.0
			txRate := 500_000.0 / 60.0
			gapSamples = append(gapSamples, protocol.MetricsBackfillSample{
				CollectedAt: at.UnixMilli(),
				CPUPercent:  rep.CPUPercent,
				RAMPercent:  rep.RAMPercent,
				SwapPercent: rep.SwapPercent,
				DiskPercent: rep.DiskPercent,
				Load1:       rep.Load1,
				Load5:       rep.Load5,
				Load15:      rep.Load15,
				RXRate:      &rxRate,
				TXRate:      &txRate,
				RXBytes:     rx,
				TXBytes:     tx,
			})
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
	res, err := failover.BackfillMinuteMetrics(ctx, id, protocol.MetricsBackfillRequest{
		Epoch:     1,
		SessionID: "session-1",
		BootID:    "boot-1",
		Samples:   gapSamples,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Accepted || res.InsertedBuckets != 8 || res.InsertedSamples != 8 || res.SkippedExisting != 0 || res.RejectedWindow != 0 {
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

func TestBackfillMinuteMetricsClampsAcrossInterfaceChurn(t *testing.T) {
	store, id, base := openBackfillTestStore(t)
	ctx := t.Context()

	r1 := makeBackfillTestReport(id, 1, base.Add(10*time.Second), 5_000_000, 1_000_000, 10)
	r1.NetworkCounters = &protocol.NetworkCounterSet{Version: 1, Interfaces: []protocol.NetworkInterfaceCounter{{Name: "eth0", RXBytes: 5_000_000, TXBytes: 1_000_000}}}
	if _, accepted, _, err := store.ProcessReport(ctx, id, r1, base.Add(10*time.Second)); err != nil || !accepted {
		t.Fatal(err)
	}
	// New interface docker0 appears with 50M raw bytes; server excludes docker0's pre-existing bytes from rx_total.
	r2 := makeBackfillTestReport(id, 2, base.Add(5*time.Minute+10*time.Second), 55_500_000, 11_500_000, 15)
	r2.NetworkCounters = &protocol.NetworkCounterSet{Version: 1, Interfaces: []protocol.NetworkInterfaceCounter{
		{Name: "docker0", RXBytes: 50_000_000, TXBytes: 10_000_000},
		{Name: "eth0", RXBytes: 5_500_000, TXBytes: 1_500_000},
	}}
	if _, accepted, _, err := store.ProcessReport(ctx, id, r2, base.Add(5*time.Minute+10*time.Second)); err != nil || !accepted {
		t.Fatal(err)
	}

	now := base.Add(5*time.Minute + 15*time.Second)
	res, err := store.BackfillMinuteMetrics(ctx, id, protocol.MetricsBackfillRequest{
		Epoch:     1,
		SessionID: "session-1",
		BootID:    "boot-1",
		Samples: []protocol.MetricsBackfillSample{
			{CollectedAt: base.Add(2*time.Minute + 10*time.Second).UnixMilli(), CPUPercent: 12, RAMPercent: 40, SwapPercent: 10, DiskPercent: 30, RXBytes: 5_200_000, TXBytes: 1_200_000},
		},
	}, now)
	if err != nil || res.InsertedBuckets != 1 {
		t.Fatalf("backfill=%+v err=%v", res, err)
	}
	points, err := store.History(ctx, id, base)
	if err != nil || len(points) != 3 {
		t.Fatalf("points=%d err=%v", len(points), err)
	}
	if points[1].RXTotal < points[0].RXTotal || points[1].RXTotal > points[2].RXTotal ||
		points[1].TXTotal < points[0].TXTotal || points[1].TXTotal > points[2].TXTotal {
		t.Fatalf("non-monotonic totals after interface churn: %+v", points)
	}
	if _, ok, err := store.GetUsage24h(ctx, id, now); err != nil || !ok {
		t.Fatalf("Usage24h broken after interface churn: ok=%v err=%v", ok, err)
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
