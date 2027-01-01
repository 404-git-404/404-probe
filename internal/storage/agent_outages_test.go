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
	if out := readOutages(t, s, id, base.Add(45*time.Second)); !out.Offline || out.Count != 1 || out.TotalMS != 15000 || out.ShortCount != 0 || len(out.Details) != 1 || out.Details[0].EndedAt != nil {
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
	// Schema 57 is below the direct upgrade floor, so open without it.
	s, err = openDatabase(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if version, err := s.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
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

func TestMigration58SeedsPriorServerRunFromAgentState(t *testing.T) {
	ctx := t.Context()
	t.Run("with existing agents", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "upgrade-seeded.db")
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		idA, idB := strings.Repeat("a", 32), strings.Repeat("b", 32)
		if err := s.AddAgent(ctx, idA, "alpha", auth.Hash("a"), at.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := s.AddAgent(ctx, idB, "beta", auth.Hash("b"), at.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		rA := validReport(idA, 1, "sa", "boot-a", 1, 10, 10)
		rA.Uptime = 3600
		rB := validReport(idB, 1, "sb", "boot-b", 1, 10, 10)
		rB.Uptime = 3600
		acceptOutageReport(t, s, rA, at)
		acceptOutageReport(t, s, rB, at.Add(10*time.Second))
		rewindOutages58Fixture(t, s.db)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		s, err = openDatabase(ctx, path, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var count int
		var lastAlive int64
		if err := s.db.QueryRow(`SELECT COUNT(*),COALESCE(MAX(last_alive_at),0) FROM server_runs`).Scan(&count, &lastAlive); err != nil {
			t.Fatal(err)
		}
		if count != 1 || lastAlive != at.Add(10*time.Second).UnixMilli() {
			t.Fatalf("seeded server_runs count=%d last_alive_at=%d want 1 / %d", count, lastAlive, at.Add(10*time.Second).UnixMilli())
		}
		// Upgrade took 2 minutes (>30s offline timeout); reconnecting Agents must
		// be classified as panel_stopped, not network.
		restart := at.Add(2 * time.Minute)
		if _, err := s.StartServerRun(ctx, restart); err != nil {
			t.Fatal(err)
		}
		recovery := restart.Add(15 * time.Second)
		rA.Sequence++
		rA.Uptime += uint64(recovery.Sub(at) / time.Second)
		acceptOutageReport(t, s, rA, recovery)
		out := readOutages(t, s, idA, recovery.Add(time.Second))
		if out.PanelCount != 1 || out.Count != 0 || len(out.Details) != 0 {
			t.Fatalf("first upgrade outage misclassified: %+v", out)
		}
	})

	t.Run("empty database does not seed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "upgrade-empty.db")
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		rewindOutages58Fixture(t, s.db)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = openDatabase(ctx, path, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM server_runs`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("empty db server_runs count=%d err=%v, want 0", count, err)
		}
	})
}

func TestMigration58SlidingWindowCrossesMinuteAndDeduplicatesAgent(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "sliding58.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	rewindOutages58Fixture(t, s.db)
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	ids := make([]string, 0, 5)
	for _, letter := range []string{"a", "b", "c", "d", "e"} {
		id := strings.Repeat(letter, 32)
		ids = append(ids, id)
		if err := s.AddAgent(ctx, id, letter, auth.Hash(letter), at.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	presence := func(id, kind string, stamp time.Time) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO agent_presence_events(agent_id,at,kind) VALUES(?,?,?)`, id, stamp.UnixMilli(), kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		presence(id, "online", at)
	}
	// Cross-minute outage: 2 Agents drop at 08:00:55..58 and 2 at 08:01:02..05 (4/5 = 80%, 10s span).
	crossStart := at.Add(55 * time.Second)
	for i, off := range []time.Duration{0, 3 * time.Second, 7 * time.Second, 10 * time.Second} {
		presence(ids[i], "offline", crossStart.Add(off))
		presence(ids[i], "online", crossStart.Add(2*time.Minute))
	}
	// Duplicate single-Agent flaps within 60s must count that Agent once:
	// 2 distinct Agents (3 offline events) < 3 Agents threshold -> not panel_stopped.
	flap := at.Add(10 * time.Minute)
	presence(ids[0], "offline", flap)
	presence(ids[0], "online", flap.Add(20*time.Second))
	presence(ids[0], "offline", flap.Add(40*time.Second))
	presence(ids[1], "offline", flap.Add(50*time.Second))
	presence(ids[0], "online", flap.Add(2*time.Minute))
	presence(ids[1], "online", flap.Add(2*time.Minute))

	// Spread over >60s (62s apart): 2 + 2 = 4 Agents, but not within 60s -> not panel_stopped.
	spread := at.Add(20 * time.Minute)
	presence(ids[0], "offline", spread)
	presence(ids[1], "offline", spread.Add(time.Second))
	presence(ids[2], "offline", spread.Add(62*time.Second))
	presence(ids[3], "offline", spread.Add(63*time.Second))
	for i := range 4 {
		presence(ids[i], "online", spread.Add(3*time.Minute))
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openDatabase(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var inferred int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_presence_events WHERE reason=?`, outagePanelStopped).Scan(&inferred); err != nil || inferred != 4 {
		t.Fatalf("inferred panel_stopped rows=%d err=%v, want 4", inferred, err)
	}
}

func TestOutageSameSessionNeverMisclassifiedAsReboot(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	r := validReport(id, 1, "same-session", "boot", 1, 10, 10)
	r.Uptime = 10
	acceptOutageReport(t, s, r, start)
	// Same Agent session reconnects after network drop (or forward clock jump / suspend)
	// even if a stale PreviousExit header is sent and bootAt > previous.LastSeen.
	recovery := start.Add(5 * time.Minute)
	r.Sequence = 2
	r.Uptime = 10
	r.PreviousExit = protocol.AgentExitUnclean
	acceptOutageReport(t, s, r, recovery)
	out := readOutages(t, s, id, recovery.Add(time.Second))
	if out.Count != 1 || len(out.Details) != 1 || out.Details[0].Reason != outageNetwork {
		t.Fatalf("same-session outage misclassified: %+v", out)
	}
}

func TestOutageContainerRebootWithBackwardClockJump(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	r := validReport(id, 1, "s1", "host-boot", 1, 10, 10)
	r.Uptime = 3600
	acceptOutageReport(t, s, r, start)
	// Server clock stepped backward by 2m during a 2m35s real outage; container
	// restarted 40s ago with same host boot_id, so bootAt < previous.LastSeen
	// even though uptime clearly reset from 3600s to 40s.
	recovery := start.Add(35 * time.Second)
	r.Epoch, r.SessionID, r.Sequence = 2, "s2", 1
	r.Uptime = 40
	r.PreviousExit = protocol.AgentExitClean
	acceptOutageReport(t, s, r, recovery)
	var reason string
	if err := s.db.QueryRow(`SELECT COALESCE(reason,'') FROM agent_presence_events WHERE agent_id=? AND at=? AND kind='online'`, id, recovery.UnixMilli()).Scan(&reason); err != nil || reason != outageShutdown {
		t.Fatalf("container reboot with backward clock jump reason=%q err=%v, want %q", reason, err, outageShutdown)
	}
}

func TestOutageMultipleBriefServerRestarts(t *testing.T) {
	t.Run("brief intermediate restart still counts as panel stopped", func(t *testing.T) {
		s, id, _ := testStore(t, ":memory:")
		defer s.Close()
		ctx := t.Context()
		start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		r := validReport(id, 1, "s1", "boot", 1, 10, 10)
		r.Uptime = 3600
		acceptOutageReport(t, s, r, start)

		run1, err := s.StartServerRun(ctx, start.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchServerRun(ctx, run1, start.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
		// Intermediate brief restart (10s) before the Server finally comes back up.
		run2, err := s.StartServerRun(ctx, start.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchServerRun(ctx, run2, start.Add(3*time.Minute+10*time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.StartServerRun(ctx, start.Add(7*time.Minute)); err != nil {
			t.Fatal(err)
		}
		recovery := start.Add(7*time.Minute + 15*time.Second)
		r.Sequence++
		r.Uptime += uint64(recovery.Sub(start) / time.Second)
		acceptOutageReport(t, s, r, recovery)
		out := readOutages(t, s, id, recovery.Add(time.Second))
		if out.PanelCount != 1 || out.Count != 0 || len(out.Details) != 0 {
			t.Fatalf("multi-restart panel outage misclassified: %+v", out)
		}
	})

	t.Run("long healthy intermediate Server run counts as network", func(t *testing.T) {
		s, id, _ := testStore(t, ":memory:")
		defer s.Close()
		ctx := t.Context()
		start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		r := validReport(id, 1, "s1", "boot", 1, 10, 10)
		r.Uptime = 3600
		acceptOutageReport(t, s, r, start)

		run1, err := s.StartServerRun(ctx, start.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchServerRun(ctx, run1, start.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		run2, err := s.StartServerRun(ctx, start.Add(2*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchServerRun(ctx, run2, start.Add(7*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.StartServerRun(ctx, start.Add(9*time.Minute)); err != nil {
			t.Fatal(err)
		}
		recovery := start.Add(9*time.Minute + 15*time.Second)
		r.Sequence++
		r.Uptime += uint64(recovery.Sub(start) / time.Second)
		acceptOutageReport(t, s, r, recovery)
		out := readOutages(t, s, id, recovery.Add(time.Second))
		if out.Count != 1 || len(out.Details) != 1 || out.Details[0].Reason != outageNetwork {
			t.Fatalf("outage spanning long healthy Server run misclassified: %+v", out)
		}
	})
}

func TestOutageOngoingConsistencyAndResumeGrace(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	defer s.Close()
	ctx := t.Context()
	base := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	r := validReport(id, 1, "s1", "boot", 1, 10, 10)
	r.Uptime = 3600
	acceptOutageReport(t, s, r, base)

	// Ongoing outage under 1 minute: count, total_ms, and details must agree.
	out := readOutages(t, s, id, base.Add(45*time.Second))
	if !out.Offline || out.Count != 1 || out.TotalMS != 15000 || len(out.Details) != 1 || out.Details[0].EndedAt != nil {
		t.Fatalf("short ongoing outage inconsistent: %+v", out)
	}

	// Historical panel_stopped offline event that STILL has not recovered must also be consistent.
	if err := s.SweepPresence(ctx, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent_presence_events SET reason=? WHERE agent_id=? AND kind='offline'`, outagePanelStopped, id); err != nil {
		t.Fatal(err)
	}
	out = readOutages(t, s, id, base.Add(5*time.Minute))
	if !out.Offline || out.Count != 1 || out.PanelCount != 0 || out.TotalMS != (4*time.Minute+30*time.Second).Milliseconds() || len(out.Details) != 1 {
		t.Fatalf("unrecovered panel_stopped outage inconsistent: %+v", out)
	}

	// Recover, pause, resume, and read within 2-minute resume grace: must not show phantom ongoing outage.
	r.Sequence++
	r.Uptime += 360
	acceptOutageReport(t, s, r, base.Add(6*time.Minute))
	if _, err := s.DisableAgent(ctx, id, base.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	resumed := base.Add(10 * time.Minute)
	if _, err := s.EnableAgent(ctx, id, resumed); err != nil {
		t.Fatal(err)
	}
	out = readOutages(t, s, id, resumed.Add(90*time.Second))
	if out.Offline || out.Count != 0 || len(out.Details) != 0 {
		t.Fatalf("resume grace showed phantom ongoing outage: %+v", out)
	}
}

func TestOutagePanelRebootAbortedAndServerLocalHostReboot(t *testing.T) {
	ctx := t.Context()
	t.Run("panel reboot acked without actual reboot", func(t *testing.T) {
		s, id, _ := testStore(t, ":memory:")
		defer s.Close()
		start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		r := validReport(id, 1, "s1", "boot-1", 1, 10, 10)
		r.Uptime = 3600
		acceptOutageReport(t, s, r, start)
		ack := start.Add(5 * time.Second).UnixMilli()
		if _, err := s.db.Exec(`INSERT INTO agent_reboots(agent_id,operation_id,state,requested_at,acked_at,boot_id)
			VALUES(?,?,'rebooting',?,?,'boot-1')`, id, "aborted-reboot", ack-1000, ack); err != nil {
			t.Fatal(err)
		}
		recovery := start.Add(3 * time.Minute)
		r.Epoch, r.SessionID, r.Sequence = 2, "s2", 1
		r.Uptime = 3600 + 180
		r.PreviousExit = protocol.AgentExitClean
		acceptOutageReport(t, s, r, recovery)
		out := readOutages(t, s, id, recovery.Add(time.Second))
		if out.Count != 1 || len(out.Details) != 1 || out.Details[0].Reason != outageAgentStopped {
			t.Fatalf("aborted panel reboot misclassified: %+v", out)
		}
	})

	t.Run("server host reboot distinguishes local vs remote agent", func(t *testing.T) {
		s, localID, _ := testStore(t, ":memory:")
		defer s.Close()
		remoteID := strings.Repeat("b", 32)
		start := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		if err := s.AddAgent(ctx, remoteID, "remote", auth.Hash("remote"), start.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		rLocal := validReport(localID, 1, "l1", "host-boot-1", 1, 10, 10)
		rLocal.Uptime = 3600
		rRemote := validReport(remoteID, 1, "r1", "remote-boot-1", 1, 10, 10)
		rRemote.Uptime = 7200
		acceptOutageReport(t, s, rLocal, start)
		acceptOutageReport(t, s, rRemote, start)

		run1, err := s.StartServerRun(ctx, start.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.TouchServerRun(ctx, run1, start.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.StartServerRun(ctx, start.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		recovery := start.Add(2*time.Minute + 15*time.Second)
		rLocal.Epoch, rLocal.SessionID, rLocal.Sequence, rLocal.BootID, rLocal.Uptime, rLocal.PreviousExit = 2, "l2", 1, "host-boot-2", 20, protocol.AgentExitClean
		rRemote.Sequence++
		rRemote.Uptime += 135
		acceptOutageReport(t, s, rLocal, recovery)
		acceptOutageReport(t, s, rRemote, recovery)

		localOut := readOutages(t, s, localID, recovery.Add(time.Second))
		if localOut.Count != 1 || len(localOut.Details) != 1 || localOut.Details[0].Reason != outageShutdown {
			t.Fatalf("local agent on rebooted server host: %+v", localOut)
		}
		remoteOut := readOutages(t, s, remoteID, recovery.Add(time.Second))
		if remoteOut.PanelCount != 1 || remoteOut.Count != 0 || len(remoteOut.Details) != 0 {
			t.Fatalf("remote agent during server host reboot: %+v", remoteOut)
		}
	})
}

func TestMigration58RollbackAndLargeEventVolume(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "large58.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	rewindOutages58Fixture(t, s.db)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const agentsCount = 20
	const cyclesPerAgent = 500 // 20 * 500 * 2 = 20,000 events
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmtAgent, err := tx.PrepareContext(ctx, `INSERT INTO agents(id,name,token_hash,created_at,updated_at) VALUES(?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	stmtEvent, err := tx.PrepareContext(ctx, `INSERT INTO agent_presence_events(agent_id,at,kind) VALUES(?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for a := range agentsCount {
		id := strings.Repeat(string(rune('a'+a)), 32)
		if _, err := stmtAgent.ExecContext(ctx, id, id[:4], auth.Hash(id), base.Add(-time.Hour).UnixMilli(), base.Add(-time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		for c := range cyclesPerAgent {
			onAt := base.Add(time.Duration(c) * 10 * time.Minute)
			offAt := onAt.Add(5*time.Minute + time.Duration(a)*time.Second)
			if _, err := stmtEvent.ExecContext(ctx, id, onAt.UnixMilli(), "online"); err != nil {
				t.Fatal(err)
			}
			if _, err := stmtEvent.ExecContext(ctx, id, offAt.UnixMilli(), "offline"); err != nil {
				t.Fatal(err)
			}
		}
	}
	stmtAgent.Close()
	stmtEvent.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Simulate an interrupted migration 58 transaction (rolled back before commit).
	abortedTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateOutages58Tx(ctx, abortedTx); err != nil {
		t.Fatal(err)
	}
	if err := abortedTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	s, err = openDatabase(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("migration 58 on 20,000 events took %v, want <= 10s", elapsed)
	}
	var inferred int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_presence_events WHERE reason=?`, outagePanelStopped).Scan(&inferred); err != nil || inferred != agentsCount*cyclesPerAgent {
		t.Fatalf("inferred=%d err=%v, want %d", inferred, err, agentsCount*cyclesPerAgent)
	}
}
