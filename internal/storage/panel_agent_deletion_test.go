package storage

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func TestPanelDeletionResumesBatchedHistoryAfterReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "panel-deletion.db")
	store, id, token := testStore(t, path)
	defer func() { store.Close() }()
	now := time.Now()
	other := strings.Repeat("a", 32)
	const otherToken = "unrelated-fixture-token"
	if err := store.AddAgent(ctx, other, "other", auth.Hash(otherToken), now); err != nil {
		t.Fatal(err)
	}
	const rows = 801
	if _, err := store.db.ExecContext(ctx, `WITH RECURSIVE buckets(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM buckets WHERE n<?
	) INSERT INTO minute_metrics(agent_id,bucket,samples,cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,rx_total,tx_total)
	SELECT ?,n*60000,1,0,0,0,0,0,0,0,0,0,0,0 FROM buckets`, rows, id); err != nil {
		t.Fatal(err)
	}
	seedResourceMinute(t, store, other, 60000, 1)
	op, err := store.StartPanelAgentDeletion(ctx, id, strings.Repeat("b", 32), "alpha", DeletePanelOnly, now, time.Minute)
	if err != nil || op.Stage != "deleting" {
		t.Fatalf("start deletion: %+v %v", op, err)
	}
	assertHiddenAndRetired := func() {
		t.Helper()
		if _, err := store.GetAgentSnapshot(ctx, id, now, time.Minute); !errors.Is(err, ErrAgentNotFound) {
			t.Fatalf("deleting device is still visible: %v", err)
		}
		if _, err := store.Authenticate(ctx, token); !errors.Is(err, ErrAgentDeleted) {
			t.Fatalf("deleting device credential is still valid: %v", err)
		}
	}
	assertHiddenAndRetired()
	minutes := func(agent string) int {
		t.Helper()
		var remaining int
		if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM minute_metrics WHERE agent_id=?", agent).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		return remaining
	}
	readDeletion := func() PanelAgentDeletion {
		t.Helper()
		records, notices, err := store.PanelAgentDeletions(ctx, now)
		if err != nil || len(records) != 1 || len(notices) != 0 || records[0].OperationID != op.OperationID {
			t.Fatalf("status: %+v notices=%+v err=%v", records, notices, err)
		}
		return records[0]
	}
	advance := func() bool {
		t.Helper()
		more, err := store.AdvancePanelDeletion(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return more
	}
	for i := 0; i < 200 && minutes(id) == rows; i++ {
		if !advance() {
			t.Fatal("deletion stopped before reaching minute history")
		}
	}
	if remaining := minutes(id); remaining != rows-400 {
		t.Fatalf("first history batch left %d rows, want %d", remaining, rows-400)
	}
	progress := readDeletion()
	if progress.Stage != "deleting" || progress.Progress <= 0 || progress.Progress >= 100 {
		t.Fatalf("expected partial deletion: %+v", progress)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	store = reopened
	assertHiddenAndRetired()
	if got := readDeletion(); got != progress || minutes(id) != rows-400 {
		t.Fatalf("reopen changed the persisted progress: %+v, want %+v", got, progress)
	}
	for i := 0; i < 200 && advance(); i++ {
	}
	if got := readDeletion(); got.Stage != "done" || got.Progress != 100 || minutes(id) != 0 || minutes(other) != 1 {
		t.Fatalf("unexpected completion or unrelated history lost: %+v", got)
	}
	assertHiddenAndRetired()
	if got, err := store.Authenticate(ctx, otherToken); err != nil || got != other {
		t.Fatalf("unrelated credential changed: %q %v", got, err)
	}
	if remaining := countRows(t, store, "SELECT COUNT(*) FROM agents"); remaining != 1 {
		t.Fatalf("device rows after completion: %d", remaining)
	}
}

func TestPanelDeletionWaitCanBeSkippedOrExpire(t *testing.T) {
	for _, mode := range []string{"skip", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			s, id, token := testStore(t, ":memory:")
			defer s.Close()
			ctx, now := t.Context(), time.Now().Truncate(time.Millisecond)
			report := validReport(id, 1, "session", "boot", 1, 100, 200)
			report.AgentVersion = "v1.8.0"
			report.Management = &protocol.AgentManagementCapabilities{RemoteUninstall: true}
			if _, ok, reason, err := s.ProcessReport(ctx, id, report, now); err != nil || !ok {
				t.Fatalf("Agent report: accepted=%t reason=%q err=%v", ok, reason, err)
			}
			op, err := s.StartPanelAgentDeletion(ctx, id, strings.Repeat("b", 32), "alpha", DeleteRemoteUninstall, now, time.Minute)
			if err != nil || op.Stage != "waiting_agent" {
				t.Fatalf("start wait: %+v %v", op, err)
			}
			if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrAgentDeletionWaiting) {
				t.Fatalf("waiting credential: %v", err)
			}
			if mode == "skip" {
				now = now.Add(time.Second)
				if err := s.SkipAgentUninstall(ctx, op.OperationID, now); err != nil {
					t.Fatal(err)
				}
			} else {
				now = now.Add(5 * time.Minute)
				if more, err := s.AdvancePanelDeletion(ctx, now.Add(-time.Millisecond)); err != nil || more {
					t.Fatalf("expired too early: more=%t err=%v", more, err)
				}
				if more, err := s.AdvancePanelDeletion(ctx, now); err != nil || !more {
					t.Fatalf("did not expire at deadline: more=%t err=%v", more, err)
				}
			}
			if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrAgentDeleted) {
				t.Fatalf("credential after wait: %v", err)
			}
			ops, notices, err := s.PanelAgentDeletions(ctx, now)
			if err != nil || len(ops) != 1 || ops[0].Stage != "deleting" || len(notices) != 1 ||
				notices[0].OperationID != op.OperationID || notices[0].CreatedAt != now.UnixMilli() {
				t.Fatalf("fallback notice: ops=%+v notices=%+v err=%v", ops, notices, err)
			}
		})
	}
}
