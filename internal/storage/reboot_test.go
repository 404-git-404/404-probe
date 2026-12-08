package storage

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestRebootConditionsLifecycleAndOneRebootPerUpdate(t *testing.T) {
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
		_, history, err := s.ReadSystemUpdateHistory(ctx, id, now)
		if err != nil || len(history) == 0 {
			t.Fatalf("history %+v %v", history, err)
		}
		return history[0].Reboot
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
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	request(RebootBlockedNoUpdate)
	update(false)
	request(RebootBlockedNoUpdate)
	update(true)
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
	if err := s.SetSystemUpdateAllowed(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	request(RebootBlockedNotAllowed)
	if err := s.SetSystemUpdateAllowed(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestReboot(ctx, id, now.Add(2*time.Minute), time.Minute, eligible); !errors.Is(err, RebootBlockedOffline) {
		t.Fatalf("offline request: %v", err)
	}

	// A request nobody acknowledges fails and leaves the update's reboot available.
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
	if got := latestReboot(); got.State != RebootFailed || got.ErrorCode == nil || *got.ErrorCode != RebootErrorNoResponse {
		t.Fatalf("unacknowledged reboot = %+v", got)
	}
	mark(op, protocol.RebootStatusRebooting, "", ErrRebootTransition)
	post(nil)

	// An Agent that no longer needs a reboot rejects it; that also does not consume the update.
	op = request(nil)
	mark(op, protocol.RebootStatusRejected, protocol.RebootErrorNotRequired, nil)
	mark(op, protocol.RebootStatusRejected, protocol.RebootErrorNotRequired, nil)
	if got := latestReboot(); got.State != RebootRejected {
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
	if got := latestReboot(); got.State != RebootRebooting || got.AckedAt == nil || *got.AckedAt != acked {
		t.Fatalf("acknowledged reboot = %+v", got)
	}
	now = now.Add(90 * time.Second)
	epoch, session, boot, sequence = 2, "session-2", "boot-2", 0
	if got := post(nil); !got.RebootChanged {
		t.Fatal("a report from the new boot did not complete the reboot")
	}
	if got := latestReboot(); got.State != RebootSucceeded || got.FinishedAt == nil || *got.FinishedAt != now.UnixMilli() {
		t.Fatalf("completed reboot = %+v", got)
	}
	request(RebootBlockedAlreadyRebooted)

	// A machine that does not come back within 10 minutes times out; a late
	// report from a new boot still completes the record.
	update(true)
	op = request(nil)
	mark(op, protocol.RebootStatusRebooting, "", nil)
	now = now.Add(protocol.RebootRecoveryTimeout - time.Millisecond)
	if got := latestReboot(); got.State != RebootRebooting {
		t.Fatalf("before the deadline: %+v", got)
	}
	now = now.Add(time.Millisecond)
	if got := latestReboot(); got.State != RebootTimeout {
		t.Fatalf("at the deadline (read): %+v", got)
	}
	if changed, err := s.ExpireReboots(ctx, now); err != nil || len(changed) != 1 {
		t.Fatalf("ExpireReboots = %v %v", changed, err)
	}
	request(RebootBlockedAlreadyRebooted)
	now = now.Add(time.Minute)
	epoch, session, boot, sequence = 3, "session-3", "boot-3", 0
	post(nil)
	if got := latestReboot(); got.State != RebootSucceeded {
		t.Fatalf("late recovery = %+v", got)
	}

	// The Updater failing after the acknowledgement is recorded as failed.
	update(true)
	op = request(nil)
	mark(op, protocol.RebootStatusRebooting, "", nil)
	mark(op, protocol.RebootStatusFailed, protocol.RebootErrorUpdaterFailed, nil)
	if got := latestReboot(); got.State != RebootFailed || *got.ErrorCode != protocol.RebootErrorUpdaterFailed {
		t.Fatalf("updater failure = %+v", got)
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
