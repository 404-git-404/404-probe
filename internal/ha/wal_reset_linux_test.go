package ha

import (
	"database/sql"
	"errors"
	"testing"
)

func TestBackfilledWALReset(t *testing.T) {
	for _, scenario := range []string{"reader ends", "reader spans commit", "restart", "no proof"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t)
			store, p := f.start()
			defer store.Close()
			must(t, p.publish(f.ctx))
			gen := p.Status().Generation
			must(t, writeTest(f.ctx, store, 100))
			reader, err := sql.Open("sqlite", "file:"+f.db+"?mode=ro")
			must(t, err)
			defer reader.Close()
			tx, err := reader.BeginTx(f.ctx, &sql.TxOptions{ReadOnly: true})
			must(t, err)
			defer tx.Rollback()
			var n int
			must(t, tx.QueryRowContext(f.ctx, "SELECT count(*) FROM ha_test").Scan(&n))
			health, err := store.CheckpointWAL(f.ctx)
			must(t, err)
			old := p.journal.state.Cursor
			if health.CheckpointBusy != 1 || health.LogFrames != health.CheckpointedFrames || !old.Backfilled {
				t.Fatalf("expected backfilled busy checkpoint, got %+v and %+v", health, old)
			}
			if scenario == "reader spans commit" {
				must(t, writeTest(f.ctx, store, 101))
				must(t, p.harvest())
				if cursor := p.journal.state.Cursor; cursor.Backfilled || cursor.Salt != old.Salt || cursor.Frames <= old.Frames {
					t.Fatalf("reader must keep WAL active and new frames clear proof: %+v", cursor)
				}
			}
			if scenario == "no proof" {
				state := p.journal.state
				state.Cursor.Backfilled = false
				must(t, p.journal.save(state))
			}
			must(t, tx.Rollback())
			must(t, writeTest(f.ctx, store, 102))
			view, err := openWAL(f.db)
			must(t, err)
			defer view.close()
			if scenario != "reader spans commit" &&
				(view.salt == old.Salt || uint32(view.salt>>32) != uint32(old.Salt>>32)+1) {
				t.Fatalf("fixture did not restart WAL: %x -> %x", old.Salt, view.salt)
			}
			if scenario == "restart" {
				// Recreate replication from the durable cursor after SQLite
				// has already changed salts.
				p, err = newPrimary(f.ctx, f.primary, store, "test", nil, p.log)
				must(t, err)
				if !p.journal.state.Cursor.Backfilled {
					t.Fatal("backfill proof did not survive restart")
				}
			}
			if scenario == "no proof" && !errors.Is(p.harvest(), errWALContinuity) {
				t.Fatal("unproven reset was accepted")
			}
			_, err = store.CheckpointWAL(f.ctx)
			must(t, err)
			must(t, p.publish(f.ctx))
			if (p.Status().Generation != gen) != (scenario == "no proof") {
				t.Fatalf("unexpected generation transition: %s -> %s", gen, p.Status().Generation)
			}
			s := f.standby("replica")
			f.drain(s)
			f.compare(s.database())
		})
	}
}
