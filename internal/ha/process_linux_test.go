package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/storage"
)

const processFixtureEnv = "PROBE_S1B_PROCESS_FIXTURE"

type recoveryFixture struct {
	Config   Config
	Dir      string
	StopAt   string
	Database string
	Target   string
}

func TestInstallResumesAfterSIGKILL(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	must(t, writeTest(f.ctx, store, 1))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	_, err = store.CheckpointWAL(f.ctx)
	must(t, err)
	leases, err := OpenLeaseStore(f.primary)
	must(t, err)
	must(t, leases.Create(f.ctx, fixtureVersion, storage.SupportedSchemaVersion(), false, time.Now()))
	registerStandby(t, f.replica)
	l, tag, err := leases.Read(f.ctx)
	must(t, err)
	status := p.Status()
	must(t, leases.transfer(f.ctx, l, tag, f.replica.Node, &Position{status.Generation, status.Uploaded, time.Now().UTC()}, "", time.Now()))
	f.replica.PublicOrigin = "http://127.0.0.1:1"
	path := filepath.Join(f.dir, "recovery-fixture.json")
	dir := filepath.Join(f.dir, "child")
	must(t, os.Mkdir(dir, 0700))
	for _, point := range []string{"claim", "seal", "database", "config", "installed", "restart"} {
		must(t, writeJSON(path, recoveryFixture{Config: f.replica, Dir: dir, StopAt: point}))
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHARecoveryChild$")
		cmd.Env = append(os.Environ(), processFixtureEnv+"="+path)
		out, err := cmd.CombinedOutput()
		if point == "restart" {
			if err != nil {
				t.Fatalf("restart: %v\n%s", err, out)
			}
			break
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("%s: expected SIGKILL, got %v\n%s", point, err, out)
		}
		if term := readTerm(filepath.Join(dir, "db")); point != "installed" && term != 0 {
			t.Fatalf("%s: DB authorized before durable install", point)
		}
		t.Logf("SIGKILL at %s", point)
	}
	f.compare(filepath.Join(dir, "db"))
}

func TestHandoffSurvivesServerAndDaemonSIGKILL(t *testing.T) {
	for _, point := range []string{"before-drain", "drained", "flushed", "connector-stopped", "lease-committed", "daemon-stopped"} {
		t.Run(point, func(t *testing.T) {
			f := newFixture(t)
			store, p := f.start()
			must(t, p.publish(f.ctx))
			must(t, writeTest(f.ctx, store, 1))
			_, err := store.CheckpointWAL(f.ctx)
			must(t, err)
			must(t, p.publish(f.ctx))
			must(t, store.Close())
			must(t, WriteDatabaseTerm(f.db, 1))
			leases, err := OpenLeaseStore(f.primary)
			must(t, err)
			must(t, leases.Create(f.ctx, fixtureVersion, storage.SupportedSchemaVersion(), false, time.Now()))
			registerStandby(t, f.replica)
			path := filepath.Join(f.dir, "handoff-process.json")
			must(t, writeJSON(path, recoveryFixture{Config: f.primary, Dir: f.dir, StopAt: point, Database: f.db, Target: f.replica.Node}))
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHAHandoffChild$")
			cmd.Env = append(os.Environ(), processFixtureEnv+"="+path)
			out, err := cmd.CombinedOutput()
			if point == "daemon-stopped" {
				if err != nil {
					t.Fatalf("rollback after daemon death: %v\n%s", err, out)
				}
			} else {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatalf("expected SIGKILL at %s, got %v\n%s", point, err, out)
				}
			}
			l, _, err := leases.Read(f.ctx)
			must(t, err)
			if point == "lease-committed" {
				if l.Holder != f.replica.Node || l.Released == nil {
					t.Fatalf("late release lost: %+v", l)
				}
				if _, err := StartAuthority(f.ctx, f.primary, f.db, f.dir, fixtureVersion, storage.SupportedSchemaVersion()); !errors.Is(err, ErrNotHolder) {
					t.Fatalf("old primary restarted: %v", err)
				}
			} else {
				if l.Holder != f.primary.Node {
					t.Fatalf("early transfer: %+v", l)
				}
				restarted, err := StartAuthority(f.ctx, f.primary, f.db, f.dir, fixtureVersion, storage.SupportedSchemaVersion())
				must(t, err)
				restarted.Close()
			}
		})
	}
}

type cutHandoffStore struct {
	objectStore
	cut    func(string)
	target string
}

func (s cutHandoffStore) Put(ctx context.Context, key string, headers http.Header, reader io.Reader, size int64, sum string) error {
	if key == "head" {
		s.cut("drained")
	}
	if key != "lease" {
		return s.objectStore.Put(ctx, key, headers, reader, size, sum)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	var lease Lease
	if json.Unmarshal(data, &lease) != nil || lease.Holder != s.target {
		return s.objectStore.Put(ctx, key, headers, bytes.NewReader(data), size, sum)
	}
	s.cut("connector-stopped")
	err = s.objectStore.Put(ctx, key, headers, bytes.NewReader(data), size, sum)
	if err == nil {
		s.cut("lease-committed")
	}
	return err
}

func TestHAHandoffChild(t *testing.T) {
	path := os.Getenv(processFixtureEnv)
	if path == "" {
		t.Skip("parent process fixture only")
	}
	var f recoveryFixture
	must(t, readLocalJSON(path, &f))
	cut := func(point string) {
		if point == f.StopAt {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			t.Fatal("expected SIGKILL")
		}
	}
	ctx := t.Context()
	leases, err := OpenLeaseStore(f.Config)
	must(t, err)
	l, etag, err := leases.Read(ctx)
	must(t, err)
	if l.Holder != f.Config.Node || readTerm(f.Database) != l.Term {
		t.Fatal("invalid handoff fixture authority")
	}
	leases.objects = cutHandoffStore{leases.objects, cut, f.Target}
	a, err := startAuthority(ctx, leases, l, etag, f.Database, f.Dir, fixtureVersion, storage.SupportedSchemaVersion(), clockNow)
	must(t, err)
	defer a.Close()
	store, err := storage.OpenHA(ctx, f.Database)
	must(t, err)
	defer store.Close()
	f.Config.Term = a.Lease().Term
	p, err := newPrimary(ctx, f.Config, store, fixtureVersion, nil, slog.Default())
	must(t, err)
	must(t, p.publish(ctx))
	must(t, a.MarkServing())
	cut("before-drain")
	p.objects = cutHandoffStore{p.objects, cut, f.Target}
	err = a.handoff(ctx, p, handoff{To: f.Target}, "absent", func(ctx context.Context) error {
		cut("flushed")
		if f.StopAt == "daemon-stopped" {
			fake := exec.CommandContext(ctx, "sleep", "60")
			if err := fake.Start(); err != nil {
				return err
			}
			_ = fake.Process.Kill()
			return fake.Wait()
		}
		return nil
	})
	if f.StopAt != "daemon-stopped" || err == nil || !a.Serving() {
		t.Fatalf("handoff result %v serving=%v", err, a.Serving())
	}
}

func TestHARecoveryChild(t *testing.T) {
	path := os.Getenv(processFixtureEnv)
	if path == "" {
		t.Skip("parent process fixture only")
	}
	var fixture recoveryFixture
	must(t, readLocalJSON(path, &fixture))
	kill := func(point string) {
		if fixture.StopAt == point {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			t.Fatal("expected SIGKILL")
		}
	}
	database := filepath.Join(fixture.Dir, "db")
	if fixture.StopAt != "restart" {
		_, err := StartAuthority(t.Context(), fixture.Config, database, fixture.Dir, fixtureVersion, storage.SupportedSchemaVersion())
		if !errors.Is(err, ErrDatabaseTerm) {
			t.Fatalf("startup before installation: %v", err)
		}
	}
	kill("claim")
	d, err := NewDaemon(DaemonOptions{Config: fixture.Config, Version: fixtureVersion, Database: database, Runtime: fixture.Dir,
		Work: filepath.Join(fixture.Dir, "work"), Retire: func(context.Context, uint64) error { return nil },
		Install: func(_ context.Context, source, config string, _ uint64) error {
			kill("seal")
			image, err := os.ReadFile(source)
			if err != nil {
				return err
			}
			if err := replaceFile(database, image); err != nil {
				return err
			}
			kill("database")
			raw, err := os.ReadFile(config)
			if err != nil {
				return err
			}
			if err := replaceFile(filepath.Join(fixture.Dir, "config-copy.json"), raw); err != nil {
				return err
			}
			kill("config")
			return nil
		}})
	must(t, err)
	l, _, err := d.leases.Read(t.Context())
	must(t, err)
	if fixture.StopAt != "restart" {
		must(t, d.install(t.Context(), l))
		kill("installed")
	}
	a, err := StartAuthority(t.Context(), fixture.Config, database, fixture.Dir, fixtureVersion, storage.SupportedSchemaVersion())
	must(t, err)
	defer a.Close()
	must(t, a.MarkServing())
	if !a.Serving() {
		t.Fatal("recovered database did not start")
	}
}
