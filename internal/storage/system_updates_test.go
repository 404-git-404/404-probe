package storage

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestSystemUpdateReportLifecycleTimeoutAndRetention(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "updates.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	var sequence uint64
	post := func(capability string, result *protocol.SystemUpdateResult) State {
		t.Helper()
		sequence++
		report := validReport(id, 1, "session", "boot", sequence, 100, 200)
		report.SystemUpdate, report.SystemUpdateResult = capability, result
		state, accepted, reason, err := s.ProcessReport(ctx, id, report, now)
		if err != nil || !accepted {
			t.Fatalf("report: %v %q %v", accepted, reason, err)
		}
		return state
	}
	post("", nil)
	if _, err := s.RequestSystemUpdate(ctx, id, now, time.Minute); !errors.Is(err, SystemUpdateConflict("not_allowed")) {
		t.Fatal(err)
	}
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestSystemUpdate(ctx, id, now, time.Minute); !errors.Is(err, SystemUpdateConflict("not_available")) {
		t.Fatal(err)
	}
	post(protocol.SystemUpdateAvailable, nil)
	var first string
	for i := range 7 {
		now = now.Add(protocol.SystemUpdateCooldown)
		post(protocol.SystemUpdateAvailable, nil)
		op, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		report := post(protocol.SystemUpdateAvailable, nil)
		if report.SystemUpdateRequest == nil || report.SystemUpdateRequest.OperationID != op {
			t.Fatalf("missing operation in report response: %+v", report.SystemUpdateRequest)
		}
		var cooldown SystemUpdateCooldownError
		if _, err := s.RequestSystemUpdate(ctx, id, now, time.Minute); !errors.As(err, &cooldown) || cooldown.NextAllowedAt != now.Add(protocol.SystemUpdateCooldown).UnixMilli() {
			t.Fatalf("cooldown = %+v, err = %v", cooldown, err)
		}
		started := now.UnixMilli()
		running := &protocol.SystemUpdateResult{OperationID: op, State: "running", StartedAt: &started}
		report = post(protocol.SystemUpdateAvailable, running)
		if report.SystemUpdateRequest != nil || report.SystemUpdateAck != "" {
			t.Fatalf("running report incorrectly returned request or ack: %+v", report)
		}
		if i == 0 {
			first = op
			if got, err := s.SystemUpdate(ctx, first, now.Add(35*time.Minute-time.Millisecond)); err != nil || got.State != "running" {
				t.Fatalf("before deadline: %+v %v", got, err)
			}
			now = now.Add(35 * time.Minute)
			if err := s.ExpireSystemUpdates(ctx, now); err != nil {
				t.Fatal(err)
			}
			if got, err := s.SystemUpdate(ctx, first, now); err != nil || got.State != "unknown" || got.ErrorCode == nil || *got.ErrorCode != "timeout" {
				t.Fatalf("at deadline: %+v %v", got, err)
			}
		}
		finish := now.UnixMilli()
		running.State, running.FinishedAt = "succeeded", &finish
		report = post(protocol.SystemUpdateAvailable, running)
		if report.SystemUpdateAck != op {
			t.Fatal("missing committed result ack")
		}
		if i == 0 {
			if got, err := s.SystemUpdate(ctx, first, now); err != nil || got.State != "unknown" {
				t.Fatalf("late result changed the terminal state: %+v %v", got, err)
			}
		}
	}
	allowed, history, err := s.ReadSystemUpdateHistory(ctx, id, now)
	if err != nil || !allowed || len(history) != 5 || history[0].State != "succeeded" {
		t.Fatalf("history %+v allowed %v error %v", history, allowed, err)
	}
	for _, entry := range history {
		if entry.OperationID == first {
			t.Fatal("oldest result was retained")
		}
	}
}

func TestSystemUpdateRestartPreservationAndDowngradeReset(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "restart.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	var seq uint64
	send := func(version, capability string, checks *protocol.SystemChecks) {
		t.Helper()
		seq++
		now = now.Add(time.Second)
		report := validReport(id, 1, "session", "boot", seq, 100, 200)
		report.AgentVersion = version
		report.SystemUpdate = capability
		report.SystemChecks = checks
		if _, accepted, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !accepted {
			t.Fatalf("report %d: accepted=%v reason=%q err=%v", seq, accepted, reason, err)
		}
	}
	checks := &protocol.SystemChecks{
		Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
		Packages:      protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 2, Security: 1, Names: []string{"openssl", "libssl3"}},
		Fail2ban:      protocol.Fail2banCheck{Status: protocol.CheckNotInstalled},
		ServiceStatus: protocol.CheckOK, NTPStatus: protocol.CheckOK, RebootStatus: protocol.CheckOK,
	}
	send("v1.7.0", protocol.SystemUpdateAvailable, checks)
	// Same-version report with empty capability (before capability negotiation finishes) keeps capability & packages.
	send("v1.7.0", "", nil)
	snap, err := s.GetAgentSnapshot(ctx, id, now, time.Minute)
	if err != nil || snap.State == nil || snap.State.SystemUpdate.Capability != protocol.SystemUpdateAvailable ||
		snap.State.SystemUpdate.Packages == nil || len(snap.State.SystemUpdate.Packages.Names) != 2 {
		t.Fatalf("same-version empty capability lost state: %+v err=%v", snap.State, err)
	}
	// First packet after Agent restart omits AgentVersion and SystemUpdate: still preserves state.
	send("", "", nil)
	snap, err = s.GetAgentSnapshot(ctx, id, now, time.Minute)
	if err != nil || snap.State == nil || snap.State.SystemUpdate.Capability != protocol.SystemUpdateAvailable ||
		snap.State.SystemUpdate.Packages == nil || len(snap.State.SystemUpdate.Packages.Names) != 2 {
		t.Fatalf("restart first packet lost state: %+v err=%v", snap.State, err)
	}
	// Restore version and capability, then downgrade to v1.6.1 (no SystemUpdate): capability resets to empty (unsupported),
	// while package check history is kept rather than discarded on version changes.
	send("v1.7.0", protocol.SystemUpdateAvailable, nil)
	send("v1.6.1", "", nil)
	snap, err = s.GetAgentSnapshot(ctx, id, now, time.Minute)
	if err != nil || snap.State == nil || snap.State.SystemUpdate.Capability != "" {
		t.Fatalf("downgraded Agent retained system update capability: %+v err=%v", snap.State, err)
	}
	if snap.State.SystemUpdate.Packages == nil || len(snap.State.SystemUpdate.Packages.Names) != 2 {
		t.Fatalf("version change discarded package check: %+v", snap.State.SystemUpdate)
	}
}

func TestRequestSystemUpdateConcurrentMutualExclusion(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "concurrent.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	report := validReport(id, 1, "session", "boot", 1, 100, 200)
	report.SystemUpdate = protocol.SystemUpdateAvailable
	if _, accepted, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !accepted {
		t.Fatalf("report: accepted=%v reason=%q err=%v", accepted, reason, err)
	}
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	succeeded, rejected := 0, 0
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
			mu.Lock()
			defer mu.Unlock()
			var cooldown SystemUpdateCooldownError
			switch {
			case err == nil:
				succeeded++
			case errors.As(err, &cooldown) && cooldown.NextAllowedAt == now.Add(protocol.SystemUpdateCooldown).UnixMilli():
				rejected++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if succeeded != 1 || rejected != workers-1 {
		t.Fatalf("concurrent requests: succeeded=%d rejected=%d", succeeded, rejected)
	}
}

func TestSystemUpdateFailedReportRefreshAndRateLimitedResult(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "result.db"))
	defer s.Close()
	now := time.Now().Truncate(time.Millisecond)
	ctx := t.Context()
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	var seq uint64
	stale := &protocol.SystemChecks{
		Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
		Packages: protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 5, CheckedAt: now.Add(-time.Minute).UnixMilli()},
	}
	post := func(result *protocol.SystemUpdateResult, checks *protocol.SystemChecks) State {
		t.Helper()
		seq++
		report := validReport(id, 1, "session", "boot", seq, 100, 200)
		report.SystemUpdate, report.SystemUpdateResult, report.SystemChecks = protocol.SystemUpdateAvailable, result, checks
		state, accepted, reason, err := s.ProcessReport(ctx, id, report, now)
		if err != nil || !accepted {
			t.Fatalf("report %d: accepted=%v reason=%q err=%v", seq, accepted, reason, err)
		}
		return state
	}
	post(nil, stale)
	operation, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	start, end := now.UnixMilli(), now.Add(time.Second).UnixMilli()
	failed := "upgrade_failed"
	now = time.UnixMilli(end)
	result := &protocol.SystemUpdateResult{OperationID: operation, State: "failed", ErrorCode: &failed, StartedAt: &start, FinishedAt: &end,
		PackageCheck: &protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 3, CheckedAt: end}}
	if got := post(result, stale); !got.SystemUpdateChanged || got.SystemUpdateAck != operation || got.SystemUpdate.Packages.Upgradable != 3 {
		t.Fatalf("failed result did not refresh packages: %+v", got.SystemUpdate)
	}
	now = now.Add(time.Second)
	if got := post(nil, stale); got.SystemUpdate.Packages.Upgradable != 3 {
		t.Fatalf("stale root check replaced completed update: %+v", got.SystemUpdate)
	}
	now = now.Add(protocol.SystemUpdateCooldown)
	post(nil, nil)
	operation, err = s.RequestSystemUpdate(ctx, id, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	at, limit := now.UnixMilli(), "rate_limited"
	if got := post(&protocol.SystemUpdateResult{OperationID: operation, State: "skipped", ErrorCode: &limit, StartedAt: &at, FinishedAt: &at}, nil); got.SystemUpdateAck != operation {
		t.Fatalf("missing skipped acknowledgement: %+v", got)
	}
	if got, err := s.SystemUpdate(ctx, operation, now); err != nil || got.State != "skipped" {
		t.Fatalf("rate limited operation: %+v %v", got, err)
	}
}

func TestSystemUpdateRebootKeepsNewestPackagesAndFutureClockFallback(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "reboot-packages.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	staleCheckedAt := now.Add(-10 * time.Minute).UnixMilli()
	staleChecks := &protocol.SystemChecks{
		Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
		Packages: protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 3, Security: 1, Names: []string{"a", "b", "c"}, CheckedAt: staleCheckedAt},
	}
	var epoch uint64 = 1
	var seq uint64
	session, boot := "s1", "boot-1"
	post := func(version, cap string, result *protocol.SystemUpdateResult, checks *protocol.SystemChecks) State {
		t.Helper()
		seq++
		report := validReport(id, epoch, session, boot, seq, 100, 200)
		report.AgentVersion = version
		report.SystemUpdate = cap
		report.SystemUpdateResult = result
		report.SystemChecks = checks
		state, accepted, reason, err := s.ProcessReport(ctx, id, report, now)
		if err != nil || !accepted {
			t.Fatalf("report epoch=%d seq=%d: accepted=%v reason=%q err=%v", epoch, seq, accepted, reason, err)
		}
		return state
	}
	// 1. Pre-update state: 3 pending packages.
	post("v1.8.5", protocol.SystemUpdateAvailable, nil, staleChecks)
	op, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// 2. Update succeeds with 0 pending packages at t1 > staleCheckedAt.
	now = now.Add(time.Minute)
	start, finish := now.Add(-30*time.Second).UnixMilli(), now.UnixMilli()
	post("v1.8.5", protocol.SystemUpdateAvailable, &protocol.SystemUpdateResult{
		OperationID: op, State: "succeeded", StartedAt: &start, FinishedAt: &finish,
		UpgradedCount: 3, Packages: []string{"a", "b", "c"},
		PackageCheck: &protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 0, CheckedAt: finish},
	}, nil)

	// 3. Machine reboots: new epoch & bootID.
	epoch, seq, session, boot = 2, 0, "s2", "boot-2"
	now = now.Add(2 * time.Minute)
	// First report after reboot omits AgentVersion and SystemUpdate (stored as "unknown").
	first := post("", "", nil, nil)
	if first.AgentVersion != "unknown" {
		t.Fatalf("expected unknown version on first report, got %q", first.AgentVersion)
	}
	if first.SystemUpdate.Capability != protocol.SystemUpdateAvailable || first.SystemUpdate.Packages == nil || first.SystemUpdate.Packages.Upgradable != 0 {
		t.Fatalf("first report after reboot lost state: %+v", first.SystemUpdate)
	}

	// Second report carries AgentVersion="v1.8.5", SystemUpdate="", before reportIO refreshes capability.
	t.Run("empty_capability_after_unknown", func(t *testing.T) {
		now = now.Add(5 * time.Second)
		second := post("v1.8.5", "", nil, nil)
		if second.SystemUpdate.Capability != protocol.SystemUpdateAvailable {
			t.Errorf("second report (version restored from unknown, empty capability) dropped capability: %+v", second.SystemUpdate)
		}
		if second.SystemUpdate.Packages == nil || second.SystemUpdate.Packages.Upgradable != 0 {
			t.Errorf("second report (version restored from unknown, empty capability) dropped packages: %+v", second.SystemUpdate)
		}
	})

	// Simulate another reboot where second report immediately carries SystemUpdateAvailable + stale checks.json.
	t.Run("stale_checks_after_unknown", func(t *testing.T) {
		// Restore post-update 0-package state first so this subtest is independent.
		now = now.Add(protocol.SystemUpdateCooldown + time.Second)
		post("v1.8.5", protocol.SystemUpdateAvailable, nil, nil)
		op2, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		s2, f2 := now.Add(-10*time.Second).UnixMilli(), now.UnixMilli()
		finish = f2
		post("v1.8.5", protocol.SystemUpdateAvailable, &protocol.SystemUpdateResult{
			OperationID: op2, State: "succeeded", StartedAt: &s2, FinishedAt: &f2,
			PackageCheck: &protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 0, CheckedAt: f2},
		}, nil)
		epoch, seq, session, boot = 3, 0, "s3", "boot-3"
		now = now.Add(2 * time.Minute)
		post("", "", nil, nil)
		now = now.Add(5 * time.Second)
		third := post("v1.8.5", protocol.SystemUpdateAvailable, nil, staleChecks)
		if third.SystemUpdate.Packages == nil || third.SystemUpdate.Packages.Upgradable != 0 || third.SystemUpdate.Packages.CheckedAt != finish {
			t.Errorf("stale checks.json overwrote post-update 0 packages after reboot: %+v", third.SystemUpdate.Packages)
		}
	})

	// 4. Newer check arrives -> updates normally.
	t.Run("newer_check_updates", func(t *testing.T) {
		now = now.Add(time.Minute)
		newerAt := now.UnixMilli()
		newerChecks := &protocol.SystemChecks{
			Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
			Packages: protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 1, Names: []string{"curl"}, CheckedAt: newerAt},
		}
		fourth := post("v1.8.5", protocol.SystemUpdateAvailable, nil, newerChecks)
		if fourth.SystemUpdate.Packages == nil || fourth.SystemUpdate.Packages.Upgradable != 1 || fourth.SystemUpdate.Packages.CheckedAt != newerAt {
			t.Errorf("newer package check did not replace stored check: %+v", fourth.SystemUpdate.Packages)
		}
	})

	// 5. Stored CheckedAt more than 5 minutes in the future (clock jump) -> accept new check.
	t.Run("future_clock_fallback", func(t *testing.T) {
		now = now.Add(time.Minute)
		futureAt := now.Add(10 * time.Minute).UnixMilli()
		futureChecks := &protocol.SystemChecks{
			Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
			Packages: protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 7, CheckedAt: futureAt},
		}
		post("v1.8.5", protocol.SystemUpdateAvailable, nil, futureChecks)
		now = now.Add(time.Minute) // still 9 minutes before futureAt (> 5m)
		realAt := now.UnixMilli()
		realChecks := &protocol.SystemChecks{
			Supported: true, DebianMajor: 13, RootStatus: protocol.CheckOK,
			Packages: protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: 2, CheckedAt: realAt},
		}
		fifth := post("v1.8.5", protocol.SystemUpdateAvailable, nil, realChecks)
		if fifth.SystemUpdate.Packages == nil || fifth.SystemUpdate.Packages.Upgradable != 2 || fifth.SystemUpdate.Packages.CheckedAt != realAt {
			t.Errorf("future clock CheckedAt was not overridden by current check: %+v", fifth.SystemUpdate.Packages)
		}
	})
}

func TestNewestPackageCheckWithAheadMachineClock(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration, upgradable int) *protocol.PackageCheck {
		return &protocol.PackageCheck{Status: protocol.CheckOK, Upgradable: upgradable, CheckedAt: now.Add(d).UnixMilli()}
	}
	unstamped := &protocol.PackageCheck{Status: protocol.CheckError}
	cases := []struct {
		name               string
		current, candidate *protocol.PackageCheck
		want               int
	}{
		// A machine that stays ahead: the stale checks.json must not replace the newer update result.
		{"still_ahead_stale_root_check", at(30*time.Minute, 0), at(25*time.Minute, 3), 0},
		{"still_ahead_newer_check", at(30*time.Minute, 0), at(31*time.Minute, 4), 4},
		{"clock_corrected", at(30*time.Minute, 7), at(0, 2), 2},
		{"clock_partly_corrected", at(48*time.Hour, 7), at(10*time.Minute, 2), 2},
		{"error_sample_without_time", at(30*time.Minute, 5), unstamped, 5},
	}
	for _, c := range cases {
		if got := newestPackageCheck(c.current, c.candidate, now); got.Upgradable != c.want {
			t.Errorf("%s: upgradable = %d, want %d", c.name, got.Upgradable, c.want)
		}
	}
}
