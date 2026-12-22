package ha

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"404-probe/internal/storage"
)

// A standby upgrade stops the daemon. A claim that lands meanwhile is carried
// out by the upgraded daemon; an old standby never claims from a newer primary.
func TestStandbyUpgradeFinishesLateClaim(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	var offset atomic.Int64
	a, leases := fixtureAuthority(t, f, false, &offset)

	runtime := filepath.Join(f.dir, "b-run")
	must(t, os.Mkdir(runtime, 0700))
	f.replica.PublicOrigin = "http://127.0.0.1:1"
	bdb := filepath.Join(f.dir, "b.db")
	var b *Authority
	services := &promotionServices{units: make(map[string]bool)}
	services.start = func(unit string) error {
		if unit != "404-probe-server.service" {
			return nil
		}
		var err error
		if b, err = StartAuthority(f.ctx, f.replica, bdb, runtime, "v1.9.1", p.schema); err != nil {
			return err
		}
		t.Cleanup(b.Close)
		return b.MarkServing()
	}
	daemon := func(version string) *Daemon {
		d, err := NewDaemon(DaemonOptions{Config: f.replica, Version: version, Database: bdb, Runtime: runtime,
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
		return d
	}
	old := daemon(fixtureVersion)
	_, err := old.preparedReplica(f.ctx, Lease{Holder: f.primary.Node, Term: 1, Version: "v1.9.1", Schema: storage.SupportedSchemaVersion()})
	if err == nil || !strings.Contains(err.Error(), "版本低于") {
		t.Fatalf("older standby accepted a newer primary: %v", err)
	}
	l, etag, err := leases.Read(f.ctx)
	must(t, err)
	must(t, old.claim(f.ctx, l, etag, "manual"))
	a.Close()
	old.stopReplica() // the upgrade replaces the programs here

	upgraded := daemon("v1.9.1")
	for range 3 {
		if b != nil && b.Serving() {
			break
		}
		if err := upgraded.step(context.WithoutCancel(f.ctx)); err != nil {
			t.Log(err)
		}
	}
	l, _, err = leases.Read(f.ctx)
	must(t, err)
	if b == nil || !b.Serving() || l.Holder != f.replica.Node || l.Term != 2 {
		t.Fatalf("late claim was not completed: holder %s term %d", l.Holder, l.Term)
	}
}
