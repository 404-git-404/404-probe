package storage

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestRebootConditionsLifecycleAndStandaloneReboot(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "reboot.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	var sequence uint64
	epoch, session, boot := uint64(1), "session-1", "boot-1"
	rebootCapable := true
	post := func(result *protocol.SystemUpdateResult) State {
		t.Helper()
		sequence++
		report := validReport(id, epoch, session, boot, sequence, 100, 200)
		report.SystemUpdate, report.SystemUpdateResult = protocol.SystemUpdateAvailable, result
		report.Management = &protocol.AgentManagementCapabilities{Reboot: rebootCapable}
		state, accepted, reason, err := s.ProcessReport(ctx, id, report, now)
		if err != nil || !accepted {
			t.Fatalf("report: %v %q %v", accepted, reason, err)
		}
		return state
	}
	eligible := RebootEligibility{RebootRequired: true}
	request := func(want error) string {
		t.Helper()
		op, err := s.RequestReboot(ctx, id, now, time.Hour, eligible)
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("RequestReboot error = %v, want %v", err, want)
		}
		return op
	}
	latestReboot := func() *RebootStatus {
		t.Helper()
		got, err := s.LatestReboot(ctx, id, now)
		if err != nil {
			t.Fatalf("LatestReboot error = %v", err)
		}
		return got
	}
	mark := func(op, status, code string, want error) {
		t.Helper()
		err := s.MarkRebootStatus(ctx, id, op, protocol.RebootStatusRequest{
			ProtocolVersion: protocol.RebootProtocolVersion, AgentEpoch: epoch, SessionID: session, Status: status, ErrorCode: code,
		}, now)
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("MarkRebootStatus(%s) error = %v, want %v", status, err, want)
		}
	}
	update := func(rebootRequired bool) {
		t.Helper()
		now = now.Add(protocol.SystemUpdateCooldown)
		post(nil)
		op, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		started, finished := now.UnixMilli(), now.UnixMilli()
		post(&protocol.SystemUpdateResult{OperationID: op, State: "succeeded", StartedAt: &started, FinishedAt: &finished, RebootRequired: rebootRequired})
	}

	post(nil)
	request(RebootBlockedNotAllowed)
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}

	// A machine that has NEVER used panel system updates can reboot when /run/reboot-required is present.
	eligible.ServerLocal = true
	request(RebootBlockedServerLocal)
	eligible.ServerLocal, eligible.RebootRequired = false, false
	request(RebootBlockedNotRequired)
	eligible.RebootRequired = true
	rebootCapable = false
	post(nil)
	request(RebootBlockedUnsupported)
	rebootCapable = true
	post(nil)
	if _, err := s.RequestReboot(ctx, id, now.Add(2*time.Minute), time.Minute, eligible); !errors.Is(err, RebootBlockedOffline) {
		t.Fatalf("offline request: %v", err)
	}

	// Standalone reboot without any panel update history succeeds.
	standaloneOp := request(nil)
	mark(standaloneOp, protocol.RebootStatusRebooting, "", nil)
	now = now.Add(time.Minute)
	epoch, session, boot, sequence = 2, "session-2", "boot-2", 0
	if got := post(nil); !got.RebootChanged {
		t.Fatal("standalone reboot did not complete on new boot")
	}
	if got := latestReboot(); got == nil || got.State != RebootSucceeded || got.OperationID != standaloneOp {
		t.Fatalf("standalone reboot = %+v", got)
	}

	// Active system update blocks reboot with RebootBlockedBusy.
	now = now.Add(protocol.SystemUpdateCooldown)
	post(nil)
	runningUpdateOp, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request(RebootBlockedBusy)
	started, finished := now.UnixMilli(), now.UnixMilli()
	post(&protocol.SystemUpdateResult{OperationID: runningUpdateOp, State: "succeeded", StartedAt: &started, FinishedAt: &finished, RebootRequired: true})

	// A request nobody acknowledges fails.
	op := request(nil)
	request(RebootBlockedBusy)
	if _, err := s.RequestSystemUpdate(ctx, id, now, time.Minute); !errors.Is(err, SystemUpdateConflict("rebooting")) {
		t.Fatalf("system update during reboot: %v", err)
	}
	if got := post(nil).RebootRequest; got == nil || got.OperationID != op {
		t.Fatalf("report response reboot request = %+v", got)
	}
	rebootCapable = false
	if got := post(nil).RebootRequest; got != nil {
		t.Fatalf("an Agent without the capability received %+v", got)
	}
	rebootCapable = true
	now = now.Add(protocol.RebootAckTimeout)
	if changed, err := s.ExpireReboots(ctx, now); err != nil || len(changed) != 1 || changed[0] != id {
		t.Fatalf("ExpireReboots = %v %v", changed, err)
	}
	if got := latestReboot(); got == nil || got.State != RebootFailed || got.ErrorCode == nil || *got.ErrorCode != RebootErrorNoResponse {
		t.Fatalf("unacknowledged reboot = %+v", got)
	}
	mark(op, protocol.RebootStatusRebooting, "", ErrRebootTransition)
	post(nil)

	// An Agent that no longer needs a reboot rejects it.
	op = request(nil)
	mark(op, protocol.RebootStatusRejected, protocol.RebootErrorNotRequired, nil)
	mark(op, protocol.RebootStatusRejected, protocol.RebootErrorNotRequired, nil)
	if got := latestReboot(); got == nil || got.State != RebootRejected {
		t.Fatalf("rejected reboot = %+v", got)
	}

	// The accepted reboot: same boot keeps it rebooting, a new boot completes it.
	op = request(nil)
	other := protocol.RebootStatusRequest{ProtocolVersion: protocol.RebootProtocolVersion, AgentEpoch: epoch, SessionID: "other", Status: protocol.RebootStatusRebooting}
	if err := s.MarkRebootStatus(ctx, id, op, other, now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("stale session: %v", err)
	}
	if err := s.MarkRebootStatus(ctx, id, "0123456789abcdef0123456789abcdef", protocol.RebootStatusRequest{
		ProtocolVersion: 1, AgentEpoch: epoch, SessionID: session, Status: protocol.RebootStatusRebooting}, now); !errors.Is(err, ErrRebootNotFound) {
		t.Fatalf("unknown operation: %v", err)
	}
	mark(op, protocol.RebootStatusRebooting, "", nil)
	mark(op, protocol.RebootStatusRebooting, "", nil)
	acked := now.UnixMilli()
	if got := post(nil); got.RebootRequest != nil || got.RebootChanged {
		t.Fatalf("an acknowledged reboot was delivered again: %+v", got.RebootRequest)
	}
	if got := latestReboot(); got == nil || got.State != RebootRebooting || got.AckedAt == nil || *got.AckedAt != acked {
		t.Fatalf("acknowledged reboot = %+v", got)
	}
	now = now.Add(90 * time.Second)
	epoch, session, boot, sequence = 3, "session-3", "boot-3", 0
	if got := post(nil); !got.RebootChanged {
		t.Fatal("a report from the new boot did not complete the reboot")
	}
	if got := latestReboot(); got == nil || got.State != RebootSucceeded || got.FinishedAt == nil || *got.FinishedAt != now.UnixMilli() {
		t.Fatalf("completed reboot = %+v", got)
	}

	// Even after rebooting once following an update, another reboot is allowed if /run/reboot-required is present again.
	now = now.Add(time.Minute)
	post(nil)
	opAgain := request(nil)
	mark(opAgain, protocol.RebootStatusRebooting, "", nil)
	now = now.Add(protocol.RebootRecoveryTimeout - time.Millisecond)
	if got := latestReboot(); got == nil || got.State != RebootRebooting {
		t.Fatalf("before the deadline: %+v", got)
	}
	now = now.Add(time.Millisecond)
	if got := latestReboot(); got == nil || got.State != RebootTimeout {
		t.Fatalf("at the deadline (read): %+v", got)
	}
	if changed, err := s.ExpireReboots(ctx, now); err != nil || len(changed) != 1 {
		t.Fatalf("ExpireReboots = %v %v", changed, err)
	}
	now = now.Add(time.Minute)
	epoch, session, boot, sequence = 4, "session-4", "boot-4", 0
	post(nil)
	if got := latestReboot(); got == nil || got.State != RebootSucceeded {
		t.Fatalf("late recovery = %+v", got)
	}

	// The Updater failing after the acknowledgement is recorded as failed.
	update(true)
	op = request(nil)
	mark(op, protocol.RebootStatusRebooting, "", nil)
	mark(op, protocol.RebootStatusFailed, protocol.RebootErrorUpdaterFailed, nil)
	if got := latestReboot(); got == nil || got.State != RebootFailed || *got.ErrorCode != protocol.RebootErrorUpdaterFailed {
		t.Fatalf("updater failure = %+v", got)
	}

	// Retention: agent_reboots retains at most 5 rows per agent.
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_reboots WHERE agent_id=?`, id).Scan(&count); err != nil || count != 5 {
		t.Fatalf("agent_reboots count = %d, err = %v (want 5)", count, err)
	}
}

func TestRebootConcurrentMutualExclusion(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "reboot-concurrent.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	report := validReport(id, 1, "session", "boot", 1, 100, 200)
	report.SystemUpdate = protocol.SystemUpdateAvailable
	report.Management = &protocol.AgentManagementCapabilities{Reboot: true}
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
	succeeded, busy := 0, 0
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.RequestReboot(ctx, id, now, time.Minute, RebootEligibility{RebootRequired: true})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, RebootBlockedBusy):
				busy++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if succeeded != 1 || busy != workers-1 {
		t.Fatalf("concurrent reboots: succeeded=%d busy=%d", succeeded, busy)
	}
}

func TestRebootTimeoutRecoveryOnlyCompletesLatestUpdate(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "reboot-history.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	var sequence uint64
	epoch, session, boot := uint64(1), "session-1", "boot-1"
	post := func(result *protocol.SystemUpdateResult) {
		t.Helper()
		sequence++
		report := validReport(id, epoch, session, boot, sequence, 100, 200)
		report.SystemUpdate, report.SystemUpdateResult = protocol.SystemUpdateAvailable, result
		report.Management = &protocol.AgentManagementCapabilities{Reboot: true}
		if _, accepted, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !accepted {
			t.Fatalf("report: %v %q %v", accepted, reason, err)
		}
	}
	update := func() {
		t.Helper()
		now = now.Add(protocol.SystemUpdateCooldown)
		post(nil)
		op, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		started, finished := now.UnixMilli(), now.UnixMilli()
		post(&protocol.SystemUpdateResult{OperationID: op, State: "succeeded", StartedAt: &started, FinishedAt: &finished, RebootRequired: true})
	}
	history := func() []SystemUpdateStatus {
		t.Helper()
		_, list, err := s.ReadSystemUpdateHistory(ctx, id, now)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}

	post(nil)
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	update()
	op, err := s.RequestReboot(ctx, id, now, time.Hour, RebootEligibility{RebootRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRebootStatus(ctx, id, op, protocol.RebootStatusRequest{
		ProtocolVersion: protocol.RebootProtocolVersion, AgentEpoch: epoch, SessionID: session, Status: protocol.RebootStatusRebooting,
	}, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(protocol.RebootRecoveryTimeout)
	if _, err := s.ExpireReboots(ctx, now); err != nil {
		t.Fatal(err)
	}
	// The machine comes back on the same boot: it never rebooted.
	post(nil)
	if got := history(); len(got) != 1 || got[0].Reboot == nil || got[0].Reboot.State != RebootTimeout {
		t.Fatalf("timed-out reboot = %+v", got)
	}

	// A newer system update follows; a later reboot from a new boot must not
	// rewrite the older update's timeout.
	update()
	now = now.Add(time.Minute)
	epoch, session, boot, sequence = 2, "session-2", "boot-2", 0
	post(nil)
	got := history()
	if len(got) != 2 || got[0].Reboot != nil {
		t.Fatalf("latest update = %+v", got)
	}
	if got[1].Reboot == nil || got[1].Reboot.State != RebootTimeout || got[1].Reboot.FinishedAt != nil && *got[1].Reboot.FinishedAt == now.UnixMilli() {
		t.Fatalf("older update's timeout was rewritten: %+v", got[1].Reboot)
	}
}

func TestMigration56To57CopiesExistingRebootsAndHistoryMatching(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migrate57.db")
	s, id, _ := testStore(t, path)
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)

	// Rewind to schema 56 and insert legacy reboot data directly into agent_system_updates.
	rewindReboots57Fixture(t, s.db)
	t1 := now.Add(-2 * time.Hour).UnixMilli()
	t2 := now.Add(-time.Hour).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_system_updates(
		agent_id,operation_id,state,requested_at,started_at,finished_at,upgraded_count,packages_json,reboot_required,
		reboot_operation_id,reboot_state,reboot_requested_at,reboot_acked_at,reboot_finished_at,reboot_error_code,reboot_boot_id)
		VALUES(?,?, 'succeeded', ?,?,?, 2, '["a","b"]', 1, ?, 'succeeded', ?,?,?, NULL, 'boot-old')`,
		id, "11111111111111111111111111111111", t1, t1, t1+5000,
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", t1+10000, t1+11000, t1+70000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_system_updates(
		agent_id,operation_id,state,requested_at,started_at,finished_at,upgraded_count,packages_json,reboot_required,
		reboot_operation_id,reboot_state,reboot_requested_at,reboot_acked_at,reboot_finished_at,reboot_error_code,reboot_boot_id)
		VALUES(?,?, 'succeeded', ?,?,?, 1, '["c"]', 1, ?, 'failed', ?, NULL, ?, 'no_response', 'boot-2')`,
		id, "22222222222222222222222222222222", t2, t2, t2+5000,
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", t2+10000, t2+130000); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen through the current schema and check the migrated reboot records.
	// Schema 56 is below the direct upgrade floor, so open without it.
	s, err := openDatabase(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(ctx); err != nil || v != currentSchemaVersion {
		t.Fatalf("schema version = %d, err = %v", v, err)
	}

	// LatestReboot reflects the latest migrated reboot.
	latest, err := s.LatestReboot(ctx, id, now)
	if err != nil || latest == nil || latest.OperationID != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || latest.State != RebootFailed {
		t.Fatalf("migrated LatestReboot = %+v, err = %v", latest, err)
	}

	// History shows both migrated reboots on their respective updates.
	_, history, err := s.ReadSystemUpdateHistory(ctx, id, now)
	if err != nil || len(history) != 2 {
		t.Fatalf("migrated history = %+v, err = %v", history, err)
	}
	if history[0].Reboot == nil || history[0].Reboot.OperationID != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || history[0].Reboot.State != RebootFailed {
		t.Fatalf("history[0].Reboot = %+v", history[0].Reboot)
	}
	if history[1].Reboot == nil || history[1].Reboot.OperationID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || history[1].Reboot.State != RebootSucceeded {
		t.Fatalf("history[1].Reboot = %+v", history[1].Reboot)
	}

	// Subsequent succeeded reboot after update 2 makes history[0] show succeeded ("已重启").
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	rep := validReport(id, 1, "s", "boot-2", 1, 100, 200)
	rep.SystemUpdate = protocol.SystemUpdateAvailable
	rep.Management = &protocol.AgentManagementCapabilities{Reboot: true}
	if _, ok, _, err := s.ProcessReport(ctx, id, rep, now); err != nil || !ok {
		t.Fatalf("report: %v %v", ok, err)
	}
	op, err := s.RequestReboot(ctx, id, now, time.Minute, RebootEligibility{RebootRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRebootStatus(ctx, id, op, protocol.RebootStatusRequest{
		ProtocolVersion: 1, AgentEpoch: 1, SessionID: "s", Status: protocol.RebootStatusRebooting,
	}, now); err != nil {
		t.Fatal(err)
	}
	rep2 := validReport(id, 2, "s2", "boot-3", 1, 100, 200)
	rep2.SystemUpdate = protocol.SystemUpdateAvailable
	if _, ok, _, err := s.ProcessReport(ctx, id, rep2, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("report2: %v %v", ok, err)
	}
	_, history, err = s.ReadSystemUpdateHistory(ctx, id, now.Add(time.Minute))
	if err != nil || len(history) != 2 || history[0].Reboot == nil || history[0].Reboot.State != RebootSucceeded || history[0].Reboot.OperationID != op {
		t.Fatalf("history[0] did not pick succeeded reboot in window: %+v", history)
	}
}

func TestRebootRecoveryGraceAcrossServerDowntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downtime.db")
	s, id, _ := testStore(t, path)
	ctx := t.Context()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s.SetRebootRecoveryFloor(t0)

	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	rep := validReport(id, 1, "s1", "boot-1", 1, 100, 200)
	rep.SystemUpdate = protocol.SystemUpdateAvailable
	rep.Management = &protocol.AgentManagementCapabilities{Reboot: true}
	if _, ok, _, err := s.ProcessReport(ctx, id, rep, t0); err != nil || !ok {
		t.Fatalf("report: %v %v", ok, err)
	}
	op, err := s.RequestReboot(ctx, id, t0, time.Minute, RebootEligibility{RebootRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRebootStatus(ctx, id, op, protocol.RebootStatusRequest{
		ProtocolVersion: 1, AgentEpoch: 1, SessionID: "s1", Status: protocol.RebootStatusRebooting,
	}, t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate Server downtime for 15 minutes (e.g. Server runs on rebooting PVE host).
	restartAt := t0.Add(15 * time.Minute)
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetRebootRecoveryFloor(restartAt)

	// Right after Server restart (T+15m) and at T+24m59s: NOT timed out yet!
	if changed, err := s.ExpireReboots(ctx, restartAt); err != nil || len(changed) != 0 {
		t.Fatalf("ExpireReboots at restart = %v %v, want none", changed, err)
	}
	if got, err := s.LatestReboot(ctx, id, restartAt.Add(9*time.Minute+59*time.Second)); err != nil || got == nil || got.State != RebootRebooting {
		t.Fatalf("before 10m post-restart grace: %+v %v", got, err)
	}

	// Case A: Agent reports from new boot at T+16m -> succeeds cleanly.
	rep2 := validReport(id, 2, "s2", "boot-2", 1, 100, 200)
	rep2.SystemUpdate = protocol.SystemUpdateAvailable
	if state, ok, _, err := s.ProcessReport(ctx, id, rep2, restartAt.Add(time.Minute)); err != nil || !ok || !state.RebootChanged {
		t.Fatalf("recovery report: changed=%v ok=%v err=%v", state.RebootChanged, ok, err)
	}
	if got, err := s.LatestReboot(ctx, id, restartAt.Add(time.Minute)); err != nil || got == nil || got.State != RebootSucceeded {
		t.Fatalf("after PVE host recovery: %+v %v", got, err)
	}

	// Case B: Another reboot during 15m Server downtime where Agent NEVER comes back -> times out at restartAt2 + 10m.
	t1 := restartAt.Add(2 * time.Minute)
	rep3 := validReport(id, 2, "s2", "boot-2", 2, 100, 200)
	rep3.SystemUpdate = protocol.SystemUpdateAvailable
	rep3.Management = &protocol.AgentManagementCapabilities{Reboot: true}
	if _, ok, _, err := s.ProcessReport(ctx, id, rep3, t1); err != nil || !ok {
		t.Fatalf("report3: %v %v", ok, err)
	}
	op2, err := s.RequestReboot(ctx, id, t1, time.Minute, RebootEligibility{RebootRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRebootStatus(ctx, id, op2, protocol.RebootStatusRequest{
		ProtocolVersion: 1, AgentEpoch: 2, SessionID: "s2", Status: protocol.RebootStatusRebooting,
	}, t1.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	restartAt2 := t1.Add(15 * time.Minute)
	s.SetRebootRecoveryFloor(restartAt2)
	if changed, err := s.ExpireReboots(ctx, restartAt2.Add(protocol.RebootRecoveryTimeout-time.Millisecond)); err != nil || len(changed) != 0 {
		t.Fatalf("expired too early: %v %v", changed, err)
	}
	if changed, err := s.ExpireReboots(ctx, restartAt2.Add(protocol.RebootRecoveryTimeout)); err != nil || len(changed) != 1 {
		t.Fatalf("did not expire after 10m post-restart: %v %v", changed, err)
	}
	if got, err := s.LatestReboot(ctx, id, restartAt2.Add(protocol.RebootRecoveryTimeout)); err != nil || got == nil || got.State != RebootTimeout {
		t.Fatalf("after 10m post-restart: %+v %v", got, err)
	}
}

// A record without a boot ID cannot prove that the machine restarted.
func TestRebootWithoutStoredBootIDNeverSucceeds(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "empty-boot.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_reboots(agent_id,operation_id,state,requested_at,acked_at,boot_id)
		VALUES(?,?,'rebooting',?,?,'')`, id, "cccccccccccccccccccccccccccccccc", now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	report := validReport(id, 1, "s1", "boot-1", 1, 100, 200)
	state, accepted, reason, err := s.ProcessReport(ctx, id, report, now)
	if err != nil || !accepted {
		t.Fatal(accepted, reason, err)
	}
	if got, err := s.LatestReboot(ctx, id, now); err != nil || got == nil || got.State != RebootRebooting || state.RebootChanged {
		t.Fatalf("record without a boot ID = %+v, changed=%v, err=%v", got, state.RebootChanged, err)
	}
}

// The update's finish time comes from the machine clock, the reboot request time from the Server clock.
func TestRebootShownInHistoryWhenMachineClockIsAhead(t *testing.T) {
	s, id, _ := testStore(t, filepath.Join(t.TempDir(), "ahead-history.db"))
	defer s.Close()
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_system_updates(agent_id,operation_id,state,requested_at,started_at,finished_at,reboot_required)
		VALUES(?,?,'succeeded',?,?,?,1)`, id, "11111111111111111111111111111111",
		now.Add(-time.Minute).UnixMilli(), now.Add(3*time.Minute).UnixMilli(), now.Add(4*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_reboots(agent_id,operation_id,state,requested_at,finished_at,boot_id)
		VALUES(?,?,'succeeded',?,?,'boot-0')`, id, "dddddddddddddddddddddddddddddddd", now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_, history, err := s.ReadSystemUpdateHistory(ctx, id, now)
	if err != nil || len(history) != 1 || history[0].Reboot == nil || history[0].Reboot.State != RebootSucceeded {
		t.Fatalf("history = %+v, err = %v", history, err)
	}
}
