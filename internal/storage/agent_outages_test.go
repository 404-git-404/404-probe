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

func acceptOutageReport(t *testing.T, s *Store, r protocol.Report, at time.Time) {
	t.Helper()
	r.CollectedAt = at.UnixMilli()
	if _, accepted, reason, err := s.ProcessReport(t.Context(), r.AgentID, r, at); err != nil || !accepted {
		t.Fatalf("report accepted=%v reason=%q error=%v", accepted, reason, err)
	}
}

func readOutages(t *testing.T, s *Store, id string, at time.Time) AgentOutages {
	t.Helper()
	out, err := s.AgentOutages(t.Context(), id, at)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOutageRecoveryReasons(t *testing.T) {
	for _, tc := range []struct {
		name, want, exit                                             string
		reboot, container, panelReboot, newSession, panelStop, swept bool
		panelStartOffset, lastAliveOffset, wait                      time.Duration
	}{
		{name: "panel reboot", want: outagePanelReboot, reboot: true, panelReboot: true, exit: protocol.AgentExitClean},
		{name: "clean shutdown", want: outageShutdown, reboot: true, exit: protocol.AgentExitClean, swept: true},
		{name: "unclean shutdown", want: outagePowerLoss, reboot: true, exit: protocol.AgentExitUnclean},
		{name: "old Agent", want: outageHostReboot, reboot: true},
		{name: "container reboot", want: outageShutdown, container: true, exit: protocol.AgentExitClean},
		{name: "Agent stopped", want: outageAgentStopped, newSession: true, exit: protocol.AgentExitClean},
		{name: "network", want: outageNetwork},
		{name: "panel stopped", want: outagePanelStopped, panelStop: true, newSession: true},
		{name: "reboot outranks panel", want: outagePowerLoss, panelStop: true, reboot: true, exit: protocol.AgentExitUnclean},
		{name: "late recovery after panel", want: outageNetwork, panelStop: true, panelStartOffset: 2 * time.Minute, wait: 6 * time.Minute},
		{name: "previous report exactly 90 seconds before panel stop", want: outageNetwork, panelStop: true, lastAliveOffset: 90 * time.Second},
		{name: "recovery exactly 3 minutes after panel restart", want: outagePanelStopped, panelStop: true, panelStartOffset: time.Minute, wait: 4 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, id, _ := testStore(t, ":memory:")
			defer s.Close()
			start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
			wait := tc.wait
			if wait == 0 {
				wait = 3 * time.Minute
			}
			recovery := start.Add(wait)
			r := validReport(id, 1, "first", "boot", 1, 100, 100)
			r.Uptime = 3600
			acceptOutageReport(t, s, r, start)
			if tc.panelStop {
				ctx := t.Context()
				run, err := s.StartServerRun(ctx, start.Add(-time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.TouchServerRun(ctx, run, start.Add(tc.lastAliveOffset)); err != nil {
					t.Fatal(err)
				}
				restart := recovery.Add(-time.Minute)
				if tc.panelStartOffset != 0 {
					restart = start.Add(tc.panelStartOffset)
				}
				if _, err := s.StartServerRun(ctx, restart); err != nil {
					t.Fatal(err)
				}
			}
			if tc.panelReboot {
				ack := start.Add(15 * time.Second).UnixMilli()
				if _, err := s.db.Exec(`INSERT INTO agent_reboots(agent_id,operation_id,state,requested_at,acked_at,boot_id)
					VALUES(?,?,'rebooting',?,?,'boot')`, id, "panel-reboot", ack-1000, ack); err != nil {
					t.Fatal(err)
				}
			}
			if tc.swept {
				if err := s.SweepPresence(t.Context(), start.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			r.Sequence++
			r.Uptime += uint64(wait / time.Second)
			r.PreviousExit = tc.exit
			if tc.newSession || tc.reboot || tc.container {
				r.Epoch, r.Sequence, r.SessionID = 2, 1, "second"
			}
			if tc.reboot {
				r.BootID = "new-boot"
			}
			if tc.reboot || tc.container {
				r.Uptime = 30
			}
			acceptOutageReport(t, s, r, recovery)
			r.Sequence++
			r.PreviousExit = protocol.AgentExitClean
			acceptOutageReport(t, s, r, recovery.Add(time.Second))
			var stored string
			if err := s.db.QueryRow(`SELECT reason FROM agent_presence_events WHERE agent_id=? AND at=? AND kind='online'`, id, recovery.UnixMilli()).Scan(&stored); err != nil || stored != tc.want {
				t.Fatalf("recovery reason=%q error=%v, want %q", stored, err, tc.want)
			}
			out := readOutages(t, s, id, recovery.Add(time.Second))
			if tc.want == outagePanelStopped {
				if out.Count != 0 || out.TotalMS != 0 || out.PanelCount != 1 || len(out.Details) != 0 {
					t.Fatalf("panel outage counted against Agent: %+v", out)
				}
			} else if out.Count != 1 || out.TotalMS != (wait-30*time.Second).Milliseconds() || out.Offline || len(out.Details) != 1 || out.Details[0].Reason != tc.want {
				t.Fatalf("unexpected outage: %+v", out)
			}
			history, err := s.AgentPresenceHistory(t.Context(), id, start.UnixMilli(), recovery.UnixMilli(), recovery)
			if err != nil || history.OfflineMS != (wait-30*time.Second).Milliseconds() {
				t.Fatalf("presence history changed: %+v %v", history, err)
			}
		})
	}
}

func TestOutagePauseResumeReattachAndDelete(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	base := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	ctx := t.Context()
	if out := readOutages(t, s, id, base); out.Offline || out.Count != 0 || len(out.Details) != 0 {
		t.Fatalf("new Agent counted: %+v", out)
	}
	r := validReport(id, 1, "original", "boot", 1, 1, 1)
	r.Uptime = 7200
	acceptOutageReport(t, s, r, base)
	if out := readOutages(t, s, id, base.Add(45*time.Second)); !out.Offline || out.Count != 0 || out.ShortCount != 0 || len(out.Details) != 1 || out.Details[0].EndedAt != nil {
		t.Fatalf("short ongoing outage: %+v", out)
	}
	paused := base.Add(3 * time.Minute)
	if changed, err := s.DisableAgent(ctx, id, paused); !changed || err != nil {
		t.Fatal(changed, err)
	}
	out := readOutages(t, s, id, paused.Add(time.Second))
	if out.Offline || out.Count != 1 || out.TotalMS != 150000 || len(out.Details) != 1 ||
		*out.Details[0].EndedAt != paused.UnixMilli() || out.Details[0].Reason != outagePaused {
		t.Fatalf("pause did not close outage: %+v", out)
	}
	resumed := base.Add(10 * time.Minute)
	if changed, err := s.EnableAgent(ctx, id, resumed); !changed || err != nil {
		t.Fatal(changed, err)
	}
	r.Sequence++
	acceptOutageReport(t, s, r, resumed.Add(2*time.Minute))
	if out := readOutages(t, s, id, resumed.Add(2*time.Minute)); out.Count != 1 || out.ShortCount != 0 {
		t.Fatalf("resume grace counted: %+v", out)
	}
	r.Sequence++
	acceptOutageReport(t, s, r, resumed.Add(3*time.Minute))
	if out := readOutages(t, s, id, resumed.Add(3*time.Minute)); out.ShortCount != 1 || out.Count != 1 {
		t.Fatalf("short outage: %+v", out)
	}

	if _, err := s.DisableAgent(ctx, id, resumed.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	resumed = resumed.Add(10 * time.Minute)
	if _, err := s.EnableAgent(ctx, id, resumed); err != nil {
		t.Fatal(err)
	}
	r.Sequence++
	acceptOutageReport(t, s, r, resumed.Add(2*time.Minute+time.Millisecond))
	if out := readOutages(t, s, id, resumed.Add(2*time.Minute+time.Millisecond)); out.Count != 3 || out.Details[0].StartedAt != resumed.UnixMilli() {
		t.Fatalf("long resume gap missing: %+v", out)
	}
	relink := resumed.Add(4 * time.Minute)
	token, _, err := s.CreateAgentReattachToken(ctx, id, relink)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.RedeemAgentReattachToken(ctx, token, relink); err != nil || got != id {
		t.Fatalf("reattach=%q %v", got, err)
	}
	r = validReport(id, 1, "reattached", "boot", 1, 1, 1)
	acceptOutageReport(t, s, r, relink.Add(time.Minute))
	out = readOutages(t, s, id, relink.Add(time.Minute))
	if out.Count != 4 || out.Details[0].Reason != outageReattached || len(out.Details) != 4 {
		t.Fatalf("reattachment lost continuity: %+v", out)
	}
	if err := s.DeleteOfflineAgent(ctx, id, "alpha", relink.Add(3*time.Minute), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentOutages(ctx, id, relink.Add(3*time.Minute)); !errors.Is(err, ErrAgentNotFound) {
		t.Fatalf("deleted Agent: %v", err)
	}
	var remaining int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_presence_events WHERE agent_id=?`, id).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining events=%d %v", remaining, err)
	}
}

func TestOutageWindowClipsTotalsKeepsStartAndCapsDetails(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	cutoff := now.Add(-QualityHistoryRetention)
	r := validReport(id, 1, "first", "boot", 1, 1, 1)
	acceptOutageReport(t, s, r, cutoff.Add(-2*time.Minute))
	r.Sequence++
	acceptOutageReport(t, s, r, cutoff)
	r.Sequence++
	acceptOutageReport(t, s, r, cutoff.Add(4*time.Minute))
	if err := s.SweepPresence(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	out := readOutages(t, s, id, now)
	if out.Count != 2 || !out.Offline || len(out.Details) != 2 || out.Details[1].StartedAt != cutoff.Add(30*time.Second).UnixMilli() {
		t.Fatalf("window edge result: %+v", out)
	}

	now = now.Add(time.Minute)
	cutoff = now.Add(-QualityHistoryRetention)
	if err := s.SweepPresence(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	out = readOutages(t, s, id, now)
	if out.Details[1].StartedAt != cutoff.Add(-30*time.Second).UnixMilli() || out.Details[1].DurationMS != 210000 ||
		out.TotalMS != now.Sub(cutoff.Add(3*time.Minute+30*time.Second)).Milliseconds()+180000 {
		t.Fatalf("crossing outage: %+v", out)
	}
	// Seed enough alternating events to exercise the cap without hiding totals.
	if _, err := s.db.Exec(`WITH RECURSIVE gaps(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM gaps WHERE n<205)
		INSERT INTO agent_presence_events(agent_id,at,kind)
		SELECT ?1,?2+n*120000,'online' FROM gaps UNION ALL SELECT ?1,?2+n*120000+60000,'offline' FROM gaps`, id, now.Add(-24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	out = readOutages(t, s, id, now)
	if out.Count <= 200 || len(out.Details) != 200 || !out.Offline || out.Details[0].EndedAt != nil ||
		out.Details[0].StartedAt <= out.Details[199].StartedAt {
		t.Fatalf("cap/order: count=%d len=%d offline=%v", out.Count, len(out.Details), out.Offline)
	}

	expired, err := s.StartServerRun(t.Context(), cutoff.Add(-time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	recent, err := s.StartServerRun(t.Context(), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PruneServerRuns(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	var idKept int64
	if err := s.db.QueryRow(`SELECT id FROM server_runs`).Scan(&idKept); err != nil || idKept != recent || idKept == expired {
		t.Fatalf("retained Server run=%d %v", idKept, err)
	}
}

func TestOutageRecoveryFromLegacyRetentionAnchor(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	last := now.Add(-QualityHistoryRetention - time.Hour)
	r := validReport(id, 1, "session", "boot", 1, 1, 1)
	acceptOutageReport(t, s, r, last)
	if err := s.SweepPresence(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM agent_presence_events WHERE agent_id=?`, id); err != nil {
		t.Fatal(err)
	}
	r.Sequence++
	r.Uptime += uint64(now.Sub(last) / time.Second)
	acceptOutageReport(t, s, r, now)
	out := readOutages(t, s, id, now)
	if out.Count != 1 || out.TotalMS != QualityHistoryRetention.Milliseconds() ||
		len(out.Details) != 1 || out.Details[0].Reason != outageNetwork {
		t.Fatalf("legacy ongoing outage did not recover: %+v", out)
	}
}

func TestMigration58InfersOnlyLargeSynchronizedOutages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "before58.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	rewindOutages58Fixture(t, s.db)
	if v, err := s.SchemaVersion(ctx); err != nil || v != 57 {
		t.Fatalf("before schema=%d %v", v, err)
	}

	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	ids := []string{}
	for _, letter := range []string{"a", "b", "c", "d", "e", "f"} {
		id := strings.Repeat(letter, 32)
		ids = append(ids, id)
		added := at.Add(-time.Hour)
		if letter == "f" {
			added = at.Add(time.Minute + 5*time.Second)
		}
		if err := s.AddAgent(ctx, id, letter, auth.Hash(letter), added); err != nil {
			t.Fatal(err)
		}
	}
	presence := func(id, kind string, stamp time.Time) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO agent_presence_events(agent_id,at,kind) VALUES(?,?,?)`, id, stamp.UnixMilli(), kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids[:5] {
		presence(id, "online", at)
	}
	for phase, losses := range []int{3, 4, 2, 1} {
		loss := at.Add(time.Duration(phase*4+1) * time.Minute)
		for index, id := range ids[:losses] {
			presence(id, "offline", loss.Add(time.Duration(index)*time.Second))
			presence(id, "online", loss.Add(2*time.Minute))
		}
	}
	for _, id := range ids[2:5] {
		presence(id, "paused", at.Add(18*time.Minute))
	}
	for _, id := range ids[:2] {
		presence(id, "offline", at.Add(19*time.Minute))
		presence(id, "online", at.Add(21*time.Minute))
	}
	// The sixth device registers but has never been online.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if version, err := s.SchemaVersion(ctx); err != nil || version != 58 {
		t.Fatalf("after schema=%d %v", version, err)
	}
	out := readOutages(t, s, ids[0], at.Add(time.Hour))
	if out.PanelCount != 1 || out.Count != 4 || len(out.Details) != 4 || out.Details[0].Reason != "" {
		t.Fatalf("historical reasons: %+v", out)
	}
	var inferred int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_presence_events WHERE reason=?`, outagePanelStopped).Scan(&inferred); err != nil || inferred != 4 {
		t.Fatalf("inferred=%d %v", inferred, err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := migrateOutages58Tx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=58`).Scan(&inferred); err != nil || inferred != 1 {
		t.Fatalf("migration rows=%d %v", inferred, err)
	}
}
