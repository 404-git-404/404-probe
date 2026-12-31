package ha

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/storage"
)

// The upgrade of a running pair from v2.1.0, which changes the database. The
// standby is upgraded first, takes over from a primary that still holds schema
// 58, and migrates the copy. The other machine then follows it with the new
// program.
func TestUpgradedStandbyMigratesSchema58OnTakeover(t *testing.T) {
	const oldVersion, newVersion, oldSchema = "v2.1.0", "v2.2.0", 58
	newSchema := storage.SupportedSchemaVersion()
	if newSchema <= oldSchema {
		t.Fatalf("schema %d does not exceed %d", newSchema, oldSchema)
	}
	f, ctx := takeoverFixture(t)

	// The old primary: one reporting device, written as the old program left it.
	store, _ := takeoverPrimaryStore(t, ctx, f)
	second := strings.Repeat("b", 32)
	execute := func(s *storage.Store, statements ...string) {
		t.Helper()
		executeSQL(t, ctx, s, statements...)
	}
	// Match the schema 58 primary, before remembered sessions. Its Server has
	// recorded a run and the reason of an outage.
	execute(store, "DROP TRIGGER web_sessions_credential_insert", "DROP TRIGGER web_sessions_credential_update",
		"DROP TRIGGER web_sessions_policy_update", "DROP TABLE web_sessions",
		"DELETE FROM schema_migrations WHERE version>58",
		"INSERT INTO server_runs(started_at,last_alive_at) VALUES(1000,2000)",
		"UPDATE agent_presence_events SET reason='network'",
		"CREATE TABLE ha_test (id INTEGER PRIMARY KEY, value BLOB)")

	p, err := newPrimary(ctx, f.primary, store, oldVersion, nil, slog.Default())
	must(t, err)
	if p.schema != oldSchema {
		t.Fatalf("old primary publishes schema %d", p.schema)
	}
	publish := func(s *storage.Store, p *Primary) {
		t.Helper()
		publishTest(t, ctx, s, p)
	}
	publish(store, p)
	must(t, writeTest(ctx, store, 1)) // and one increment after the base copy
	publish(store, p)

	var before string
	bstore, bp, leases := plannedTakeover(t, ctx, f, store, p, oldVersion, newVersion, oldSchema, newSchema, func() {
		before = upgradeRows(t, ctx, store)
	})

	// The migration ran and lost nothing.
	schema, err := bstore.SchemaVersion(ctx)
	must(t, err)
	if schema != newSchema {
		t.Fatalf("schema after takeover = %d, want %d", schema, newSchema)
	}
	sessions, err := bstore.WebSessions(ctx)
	must(t, err)
	if len(sessions) != 0 {
		t.Fatalf("new session table contains %d rows", len(sessions))
	}
	if after := upgradeRows(t, ctx, bstore); after != before {
		t.Fatalf("data changed by the takeover:\nbefore %s\nafter  %s", before, after)
	}
	// The new primary keeps publishing, first a new base and then increments.
	publish(bstore, bp)
	must(t, bstore.AddAgent(ctx, second, "after-upgrade", []byte("token-b"), time.Now()))
	must(t, writeTest(ctx, bstore, 2))
	publish(bstore, bp)
	l, _, err := leases.Read(ctx)
	must(t, err)
	if l.Holder != f.replica.Node || l.Term != 2 || l.Version != newVersion {
		t.Fatalf("lease after takeover: holder %s term %d version %s", l.Holder, l.Term, l.Version)
	}

	// The other machine, now upgraded too, follows and could take the duty back.
	image := otherMachineReplica(t, ctx, f, l, newVersion, newSchema)
	want := upgradeRows(t, ctx, bstore)
	if got := scanUpgradeRows(t, ctx, image.QueryRowContext); got != want {
		t.Fatalf("replica differs:\nprimary %s\nreplica %s", want, got)
	}
}

// A planned handover between two machines on the same version: a remembered
// browser session stays, and one that was signed out before the handover does
// not come back, on the new primary or in the copy the old one follows.
// internal/server's TestWebRememberedRestartDatabaseCopyAndRestoreSanitization
// covers a Server accepting the kept cookie from such a copy.
func TestPlannedTakeoverKeepsRememberedSessionsAndSignOuts(t *testing.T) {
	const version = "v2.2.0"
	schema := storage.SupportedSchemaVersion()
	f, ctx := takeoverFixture(t)
	store, _ := takeoverPrimaryStore(t, ctx, f)
	executeSQL(t, ctx, store, "CREATE TABLE ha_test (id INTEGER PRIMARY KEY, value BLOB)")

	policy, err := store.GetWebDomainPolicy(ctx)
	must(t, err)
	now := time.Now().Truncate(time.Millisecond)
	session := func(id string, hash byte) storage.WebSession {
		return storage.WebSession{ID: id, TokenHash: bytes.Repeat([]byte{hash}, 32), DeviceType: "phone",
			DeviceName: "iPhone · Safari", Origin: "https://panel.example.test", PasswordCheck: "0-check",
			Created: now.UnixMilli(), Seen: now.UnixMilli(), Expires: now.Add(30 * 24 * time.Hour).UnixMilli(),
			PolicyRevision: policy.Revision}
	}
	kept, signedOut := session("kept", 1), session("signed-out", 2)
	must(t, store.SaveWebSession(ctx, kept, 0, nil))
	must(t, store.SaveWebSession(ctx, signedOut, 0, nil))

	p, err := newPrimary(ctx, f.primary, store, version, nil, slog.Default())
	must(t, err)
	publishTest(t, ctx, store, p)
	// The sign-out reaches the standby as an increment after the base copy.
	must(t, store.DeleteWebSession(ctx, signedOut.ID))
	publishTest(t, ctx, store, p)

	bstore, bp, leases := plannedTakeover(t, ctx, f, store, p, version, version, schema, schema, nil)
	sessions, err := bstore.WebSessions(ctx)
	must(t, err)
	if len(sessions) != 1 || !reflect.DeepEqual(sessions[0], kept) {
		t.Fatalf("sessions after takeover: %+v", sessions)
	}

	must(t, writeTest(ctx, bstore, 2))
	publishTest(t, ctx, bstore, bp)
	l, _, err := leases.Read(ctx)
	must(t, err)
	image := otherMachineReplica(t, ctx, f, l, version, schema)
	var ids sql.NullString
	must(t, image.QueryRowContext(ctx, "SELECT group_concat(id) FROM web_sessions").Scan(&ids))
	if ids.String != kept.ID {
		t.Fatalf("sessions in the other machine's copy: %q", ids.String)
	}
}

func takeoverFixture(t *testing.T) (fixture, context.Context) {
	t.Helper()
	f := newFixture(t)
	f.primary.PublicOrigin, f.replica.PublicOrigin = "http://127.0.0.1:1", "http://127.0.0.1:1"
	ctx, cancel := context.WithCancel(f.ctx)
	t.Cleanup(cancel)
	return f, ctx
}

// takeoverPrimaryStore opens the old primary's database with one reporting
// device that has an online event.
func takeoverPrimaryStore(t *testing.T, ctx context.Context, f fixture) (*storage.Store, string) {
	t.Helper()
	store, err := storage.OpenHA(ctx, f.db)
	must(t, err)
	t.Cleanup(func() { _ = store.Close() })
	id := strings.Repeat("a", 32)
	seen := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	must(t, store.AddAgent(ctx, id, "before-upgrade", []byte("token-a"), seen.Add(-time.Hour)))
	report := protocol.Report{AgentID: id, Epoch: 1, SessionID: "session", Sequence: 1, CollectedAt: seen.UnixMilli(),
		Hostname: "host", OS: "linux", Arch: "amd64", BootID: "boot", Uptime: 3600,
		RAMUsed: 1, RAMTotal: 2, RAMPercent: 50, DiskUsed: 1, DiskTotal: 2, DiskPercent: 50}
	if _, accepted, reason, err := store.ProcessReport(ctx, id, report, seen); err != nil || !accepted {
		t.Fatalf("report accepted=%v reason=%q error=%v", accepted, reason, err)
	}
	return store, id
}

func executeSQL(t *testing.T, ctx context.Context, store *storage.Store, statements ...string) {
	t.Helper()
	must(t, store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		for _, statement := range statements {
			if _, err := conn.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}))
}

func publishTest(t *testing.T, ctx context.Context, store *storage.Store, p *Primary) {
	t.Helper()
	_, err := store.CheckpointWAL(ctx)
	must(t, err)
	must(t, p.publish(ctx))
}

// plannedTakeover hands the duty from the serving primary to the standby, which
// opens the copy with newVersion. beforeHandover, when set, runs after the
// standby has followed and before the primary stops. It returns the new
// primary's database and publisher.
func plannedTakeover(t *testing.T, ctx context.Context, f fixture, store *storage.Store, p *Primary,
	oldVersion, newVersion string, oldSchema, newSchema int, beforeHandover func()) (*storage.Store, *Primary, *LeaseStore) {
	t.Helper()
	var offset atomic.Int64
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	must(t, leases.Create(ctx, oldVersion, oldSchema, false, time.Now()))
	registerStandby(t, f.replica)
	l, etag, err := leases.Read(ctx)
	must(t, err)
	a, err := startAuthority(ctx, leases, l, etag, f.db, f.dir, oldVersion, oldSchema, clockAt(&offset))
	must(t, err)
	t.Cleanup(a.Close)
	must(t, a.MarkServing())

	// The standby already runs the new program. Its Server opens the database
	// it installs, which migrates it, and publishes as the new primary.
	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	bdb := filepath.Join(f.dir, "b.db")
	var b *Authority
	var bstore *storage.Store
	var bp *Primary
	services := &promotionServices{units: make(map[string]bool)}
	services.start = func(unit string) error {
		if unit != "404-probe-server.service" {
			if b == nil || !b.Serving() || a.Serving() {
				return errors.New("connector start without exclusive authority")
			}
			return nil
		}
		var err error
		if b, err = StartAuthority(ctx, f.replica, bdb, runtime, newVersion, newSchema); err != nil {
			return err
		}
		t.Cleanup(b.Close)
		if bstore, err = storage.OpenHA(ctx, bdb); err != nil {
			return err
		}
		t.Cleanup(func() { _ = bstore.Close() })
		if err := b.WatchDatabase(ctx, bstore.LatestAgentReport); err != nil {
			return err
		}
		config := f.replica
		config.Term = b.Lease().Term
		if bp, err = newPrimary(ctx, config, bstore, newVersion, nil, slog.Default()); err != nil {
			return err
		}
		t.Cleanup(func() { _ = bp.Close() })
		return b.MarkServing()
	}
	d, err := NewDaemon(DaemonOptions{Config: f.replica, Version: newVersion, Database: bdb, Runtime: runtime,
		Work: filepath.Join(f.dir, "b-work"), Services: services, Logger: slog.Default(),
		Install: func(_ context.Context, db, _ string, _ uint64) error {
			data, err := os.ReadFile(db)
			if err != nil {
				return err
			}
			return os.WriteFile(bdb, data, 0600)
		}, Retire: func(context.Context, uint64) error { return nil }})
	must(t, err)
	d.now = clockAt(&offset)
	t.Cleanup(d.stopReplica)
	must(t, d.step(ctx)) // follow the old primary

	// Planned takeover: the old primary drains, stops and hands over.
	if beforeHandover != nil {
		beforeHandover()
	}
	position := p.Status()
	must(t, a.PauseServing())
	err = a.submit(mutation{ctx: ctx, request: handoff{To: f.replica.Node},
		pos: &Position{position.Generation, position.Uploaded, time.Now()}})
	if !errors.Is(err, ErrFenced) {
		t.Fatal(err)
	}
	a.Close()
	must(t, p.Close())
	must(t, store.Close())
	must(t, d.step(ctx))
	if bp == nil || b == nil || !b.Serving() || !services.units["cloudflared.service"] || readTerm(bdb) != 2 {
		t.Fatal("the upgraded standby did not take over")
	}

	return bstore, bp, leases
}

// otherMachineReplica lets the old primary, now a standby on version, follow
// the new primary and returns its copy of the database.
func otherMachineReplica(t *testing.T, ctx context.Context, f fixture, l Lease, version string, schema int) *sql.DB {
	t.Helper()
	other, err := NewDaemon(DaemonOptions{Config: f.primary, Version: version, Database: f.db, Runtime: f.dir,
		Work: filepath.Join(f.dir, "a-work"), Services: &promotionServices{units: make(map[string]bool)},
		Logger:  slog.Default(),
		Install: func(context.Context, string, string, uint64) error { return errors.New("unexpected install") },
		Retire:  func(context.Context, uint64) error { return nil }})
	must(t, err)
	replica, err := other.preparedReplica(ctx, l)
	must(t, err)
	if replica.local.Head.Schema != schema || replica.local.Head.Term != 2 {
		t.Fatalf("replica head schema %d term %d", replica.local.Head.Schema, replica.local.Head.Term)
	}
	image, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: replica.database(), RawQuery: "mode=ro&immutable=1"}).String())
	must(t, err)
	t.Cleanup(func() { _ = image.Close() })
	return image
}

// upgradeRows summarizes the data that must survive the migration.
func upgradeRows(t *testing.T, ctx context.Context, store *storage.Store) (rows string) {
	t.Helper()
	must(t, store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		rows = scanUpgradeRows(t, ctx, conn.QueryRowContext)
		return nil
	}))
	return rows
}

func scanUpgradeRows(t *testing.T, ctx context.Context, query func(context.Context, string, ...any) *sql.Row) string {
	t.Helper()
	var result []string
	for _, statement := range []string{
		"SELECT group_concat(id||'/'||name||'/'||hex(token_hash)) FROM (SELECT * FROM agents ORDER BY id)",
		"SELECT group_concat(agent_id||'/'||sequence||'/'||boot_id||'/'||last_seen) FROM (SELECT * FROM agent_state ORDER BY agent_id)",
		"SELECT group_concat(id||'/'||agent_id||'/'||at||'/'||kind||'/'||coalesce(reason,'')) FROM (SELECT * FROM agent_presence_events ORDER BY id)",
		"SELECT group_concat(id||'/'||started_at||'/'||last_alive_at) FROM (SELECT * FROM server_runs ORDER BY id)",
		"SELECT count(*)||'/'||total(length(value))||'/'||hex(group_concat(substr(value,1,4),'')) FROM (SELECT * FROM ha_test ORDER BY id)",
	} {
		var value sql.NullString
		if err := query(ctx, statement).Scan(&value); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		if value.String == "" {
			t.Fatalf("nothing to compare: %s", statement)
		}
		result = append(result, value.String)
	}
	return strings.Join(result, " | ")
}
