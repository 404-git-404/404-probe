package storage

import (
	"errors"
	"path/filepath"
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
		now = now.Add(time.Second)
		op, err := s.RequestSystemUpdate(ctx, id, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		report := post(protocol.SystemUpdateAvailable, nil)
		if report.SystemUpdateRequest == nil || report.SystemUpdateRequest.OperationID != op {
			t.Fatalf("missing operation in report response: %+v", report.SystemUpdateRequest)
		}
		if _, err := s.RequestSystemUpdate(ctx, id, now, time.Minute); !errors.Is(err, SystemUpdateConflict("busy")) {
			t.Fatal(err)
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
