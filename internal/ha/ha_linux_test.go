package ha

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

type fakeObject struct {
	data    []byte
	etag    string
	headers http.Header
}

type delayedPut struct {
	key       string
	condition http.Header
	object    fakeObject
}

// storedHeader keeps when the fake stored an object; R2 answers Last-Modified.
const storedHeader = "X-Fake-Stored"

type fakeR2 struct {
	mu          sync.Mutex
	objects     map[string]fakeObject
	gets, puts  map[string]int
	offline     bool
	loseReply   bool
	dropGetKey  string
	failBasePut bool
	delayPutKey string
	delayed     *delayedPut
	denied      bool   // the key is rejected
	loseKey     string // this write is stored but answered with an error
}

func (r *fakeR2) delayNextPut(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delayPutKey = key
}

func (r *fakeR2) finishDelayedPut(t *testing.T) int {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.delayed == nil {
		t.Fatal("no delayed PUT was captured")
	}
	put := r.delayed
	r.delayed = nil
	current, exists := r.objects[put.key]
	if failsPrecondition(put.condition, current, exists) {
		return http.StatusPreconditionFailed
	}
	r.puts[put.key]++
	r.objects[put.key] = put.object
	return http.StatusOK
}

func failsPrecondition(headers http.Header, current fakeObject, exists bool) bool {
	return headers.Get("If-None-Match") == "*" && exists ||
		headers.Get("If-Match") != "" && (!exists || headers.Get("If-Match") != current.etag)
}

func (r *fakeR2) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offline {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.denied {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	key := strings.TrimPrefix(req.URL.Path, "/test-bucket/")
	if prefix := req.URL.Query().Get("prefix"); prefix != "" {
		type object struct {
			Key          string
			ETag         string
			LastModified time.Time
		}
		page := struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []object
		}{}
		for name, data := range r.objects {
			if strings.HasPrefix(name, prefix) {
				page.Contents = append(page.Contents, object{name, data.etag, time.Now().UTC()})
			}
		}
		_ = xml.NewEncoder(w).Encode(page)
		return
	}
	current, exists := r.objects[key]
	if failsPrecondition(req.Header, current, exists) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		r.gets[key]++
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", current.etag)
		if stored := current.headers.Get(storedHeader); stored != "" {
			w.Header().Set("Last-Modified", stored)
		}
		w.Header().Set(contentSHAHeader, current.headers.Get(contentSHAHeader))
		if term := current.headers.Get(sealHeader); term != "" {
			w.Header().Set(sealHeader, term)
		}
		if req.Method == http.MethodGet {
			if r.dropGetKey == key && len(current.data) > 4 {
				r.dropGetKey = ""
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(current.data)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(current.data[:len(current.data)/2])
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				if hijacker, ok := w.(http.Hijacker); ok {
					if conn, _, err := hijacker.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			_, _ = w.Write(current.data)
		}
	case http.MethodPut:
		if r.failBasePut && strings.HasSuffix(key, "/base") {
			r.failBasePut = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		data, err := io.ReadAll(req.Body)
		if err != nil || req.Header.Get("X-Amz-Content-Sha256") != digest(data) || req.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		object := fakeObject{data, `"` + digest(data) + `"`, req.Header.Clone()}
		object.headers.Set(storedHeader, time.Now().UTC().Format(http.TimeFormat))
		if key == r.delayPutKey {
			r.delayPutKey = ""
			r.delayed = &delayedPut{key, req.Header.Clone(), object}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.puts[key]++
		r.objects[key] = object
		if key == r.loseKey {
			r.loseKey = ""
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.loseReply && strings.Contains(key, "/seg/") {
			r.loseReply = false
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	case http.MethodDelete:
		delete(r.objects, key)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

type fixture struct {
	t                *testing.T
	ctx              context.Context
	primary, replica Config
	dir, db          string
	r2               *fakeR2
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "identity")
	public, err := Keygen(key)
	must(t, err)
	r2 := &fakeR2{objects: make(map[string]fakeObject), gets: make(map[string]int), puts: make(map[string]int)}
	server := httptest.NewServer(r2)
	t.Cleanup(server.Close)
	config := Config{Node: "primary", Recipients: []string{public}, IdentityFile: key, R2: backup.R2Config{
		Destination: backup.Destination{Endpoint: server.URL, Bucket: "test-bucket", Prefix: "test"},
		Credentials: backup.Credentials{AccessKey: "fake", SecretKey: "fake"},
	}}
	replica := config
	replica.Node = "replica"
	db := filepath.Join(dir, "db", "404-probe.db")
	must(t, os.MkdirAll(filepath.Dir(db), 0700))
	return fixture{t, t.Context(), config, replica, dir, db, r2}
}

func (f fixture) start() (*storage.Store, *Primary) {
	f.t.Helper()
	store, err := storage.OpenHA(f.ctx, f.db)
	must(f.t, err)
	err = store.WithWALWriter(f.ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(f.ctx, "CREATE TABLE IF NOT EXISTS ha_test (id INTEGER PRIMARY KEY, value BLOB)")
		return err
	})
	must(f.t, err)
	p, err := newPrimary(f.ctx, f.primary, store, "test", nil, slog.Default())
	must(f.t, err)
	return store, p
}

func (f fixture) standby(name string) *standby {
	f.t.Helper()
	s, err := newStandby(f.replica, filepath.Join(f.dir, name), "test")
	must(f.t, err)
	must(f.t, s.load())
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeTest(ctx context.Context, store *storage.Store, iteration int) error {
	return store.WithWALWriter(ctx, func(conn *sql.Conn) error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for i := range 8 {
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO ha_test VALUES(?, randomblob(?))",
				(iteration*8+i)%900, 1800+(iteration%8)*821); err != nil {
				return err
			}
		}
		if iteration%13 == 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM ha_test WHERE id%7=0"); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}

func (f fixture) drain(s *standby) {
	f.t.Helper()
	for range 500 {
		more, err := s.step(f.ctx)
		must(f.t, err)
		if !more {
			return
		}
	}
	f.t.Fatal("replica did not reach the end of the stream")
}

func (f fixture) compare(path string) {
	f.t.Helper()
	left, err := os.ReadFile(f.db)
	must(f.t, err)
	right, err := os.ReadFile(path)
	must(f.t, err)
	if !bytes.Equal(left, right) {
		at := 0
		for at < min(len(left), len(right)) && left[at] == right[at] {
			at++
		}
		f.t.Fatalf("SQLite images differ at byte %d, sizes %d and %d", at, len(left), len(right))
	}
	result, err := storage.VerifyReadOnly(f.ctx, path)
	must(f.t, err)
	if result.Integrity != "ok" {
		f.t.Fatalf("integrity check: %+v", result)
	}
	// Verification opens SQLite. It is performed on a finished test image,
	// and any empty WAL/SHM it creates is removed by the next verification.
}

func TestReplicationConcurrentWritesRotationOutageAndRestart(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	first := p.Status().Generation
	clock := time.Now().UTC()
	p.now = func() time.Time { return clock }
	loopCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	done := make(chan error, 1)
	checkpoints := make(chan struct{})
	go func() {
		defer close(checkpoints)
		rng := rand.New(rand.NewPCG(404, 190))
		for loopCtx.Err() == nil {
			p.poll(loopCtx)
			if rng.IntN(3) == 0 {
				_, _ = store.CheckpointWAL(loopCtx)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		for i := range 420 {
			if err := writeTest(f.ctx, store, i); err != nil {
				done <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
		done <- nil
	}()
	deadline := time.After(30 * time.Second)
	for round := range 18 {
		if round == 2 || round == 5 {
			f.r2.mu.Lock()
			f.r2.offline = round == 2
			f.r2.loseReply = round == 5
			f.r2.mu.Unlock()
		}
		if round == 7 {
			clock = clock.Add(baseInterval + time.Second)
		}
		err := p.publish(f.ctx)
		if (round < 2 || round > 5) && !errors.Is(err, errJournalChanged) {
			must(t, err)
		}
		if round == 12 {
			p.mu.Lock()
			must(t, p.journal.breakStream())
			p.mu.Unlock()
		}
		select {
		case <-deadline:
			t.Fatal("stress loop timed out")
		case <-time.After(12 * time.Millisecond):
		}
	}
	must(t, <-done)
	cancel()
	<-checkpoints
	must(t, p.Close())
	must(t, store.Close())
	store, p = f.start()
	defer store.Close()
	must(t, writeTest(f.ctx, store, 999))
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	for range 30 {
		must(t, p.publish(f.ctx))
		if p.Status().PendingBytes == 0 {
			break
		}
	}
	if status := p.Status(); status.Generation == first || status.PendingBytes != 0 {
		t.Fatalf("status after recovery: %+v", status)
	}
	f.drain(s)
	f.compare(s.database())
}

func TestExactBaseCutAndStandbyContinuation(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	for i := range 50 {
		must(t, writeTest(f.ctx, store, i))
	}
	p.poll(f.ctx)
	must(t, p.publish(f.ctx))
	f.drain(s)
	old := s.local
	clock := p.now().Add(baseInterval + time.Second)
	p.now = func() time.Time { return clock }
	must(t, p.publish(f.ctx))
	head := p.journal.state.Head
	if head.Base || head.FromGen != old.Head.Generation || head.FromSeq != old.Sequence {
		t.Fatalf("unexpected head: %+v", head)
	}
	f.drain(s)
	if f.r2.gets["test/"+baseKey(head.Generation)] != 0 {
		t.Fatal("standby downloaded the base despite an exact continuation point")
	}
	full := f.standby("fresh")
	f.drain(full)
	left, err := os.ReadFile(s.database())
	must(t, err)
	right, err := os.ReadFile(full.database())
	must(t, err)
	if !bytes.Equal(left, right) {
		t.Fatal("reference replay differs from exact base")
	}
	_, err = store.CheckpointWAL(f.ctx)
	must(t, err)
	f.compare(full.database())
}

func TestStandbySIGKILLResumesSegmentWithoutBase(t *testing.T) {
	for _, shrink := range []bool{false, true} {
		t.Run(fmt.Sprintf("shrink=%v", shrink), func(t *testing.T) {
			testStandbyRedo(t, shrink)
		})
	}
}

func testStandbyRedo(t *testing.T, shrink bool) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	if shrink {
		for i := range 130 {
			must(t, writeTest(f.ctx, store, i))
		}
	}
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	s := f.standby("replica")
	f.drain(s)
	sizeBefore := s.local.Size
	if shrink {
		must(t, store.WithWALWriter(f.ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(f.ctx, "DELETE FROM ha_test; VACUUM")
			return err
		}))
	}
	p.poll(f.ctx)
	// Preserve the shrink as a durable capture, then coalesce later growth
	// into the same upload window.
	for i := range 4 {
		must(t, writeTest(f.ctx, store, i))
	}
	_, err = store.CheckpointWAL(f.ctx)
	must(t, err)
	must(t, p.publish(f.ctx))
	input := filepath.Join(f.dir, "redo.json")
	ready := filepath.Join(f.dir, "redo-ready")
	must(t, writeJSON(input, redoFixture{f.replica, s.dir, ready, shrink}))
	killFixture(t, "^TestStandbyCrashChild$", "PROBE_HA_TEST_REDO", input, ready)
	readyForPromotion, err := ReplicaReady(s.dir)
	must(t, err)
	if readyForPromotion {
		t.Fatal("partially applied replica is eligible for promotion")
	}
	s = f.standby("replica")
	f.drain(s)
	if shrink && s.local.Size >= sizeBefore {
		t.Fatal("fixture did not reduce the replica page count")
	}
	if f.r2.gets["test/"+baseKey(p.Status().Generation)] != 1 {
		t.Fatal("standby downloaded a base to recover an interrupted segment")
	}
	readyForPromotion, err = ReplicaReady(s.dir)
	must(t, err)
	if !readyForPromotion {
		t.Fatal("replayed replica is ineligible")
	}
	f.compare(s.database())
}

type redoFixture struct {
	Config     Config
	Dir, Ready string
	Shrink     bool
}

func TestStandbyCrashChild(t *testing.T) {
	input := os.Getenv("PROBE_HA_TEST_REDO")
	if input == "" {
		return
	}
	data, err := os.ReadFile(input)
	must(t, err)
	var f redoFixture
	must(t, json.Unmarshal(data, &f))
	s, err := newStandby(f.Config, f.Dir, "test")
	must(t, err)
	must(t, s.load())
	local := s.local
	var raw []byte
	must(t, decryptObject(t.Context(), s.settings, segmentKey(local.Head.Generation, local.Sequence+1), func(in io.Reader) error {
		var err error
		raw, err = io.ReadAll(in)
		return err
	}))
	in := bytes.NewReader(raw)
	header, err := validateSegment(in, local)
	must(t, err)
	local.Applying, local.ApplyingSHA = header.Sequence, digest(raw)
	must(t, s.save(local))
	file, err := os.OpenFile(s.database(), os.O_RDWR, 0)
	must(t, err)
	record := make([]byte, 4+header.PageSize)
	_, err = io.ReadFull(in, record)
	must(t, err)
	page := binary.BigEndian.Uint32(record[:4])
	_, err = file.WriteAt(record[4:], int64(page-1)*int64(header.PageSize))
	must(t, err)
	if f.Shrink {
		must(t, file.Truncate(int64(header.Pages)*int64(header.PageSize)))
	}
	must(t, file.Sync())
	must(t, os.WriteFile(f.Ready, []byte("ready"), 0600))
	for {
		time.Sleep(time.Second)
	}
}

func killFixture(t *testing.T, test, variable, input, ready string) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run="+test)
	child.Env = append(os.Environ(), variable+"="+input)
	var log bytes.Buffer
	child.Stdout, child.Stderr = &log, &log
	must(t, child.Start())
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = child.Process.Kill()
			_ = child.Wait()
			t.Fatalf("subprocess did not reach crash point: %s", &log)
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, child.Process.Kill())
	if err := child.Wait(); err == nil {
		t.Fatal("child was not killed")
	}
}

func TestOfflineWritesBreakContinuityEvenWithAnEmptyWAL(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	must(t, p.publish(f.ctx))
	gen := p.Status().Generation
	must(t, p.Close())
	must(t, store.Close())

	store, err := storage.Open(f.ctx, f.db)
	must(t, err)
	must(t, writeTest(f.ctx, store, 123))
	must(t, store.Close())

	store, p = f.start()
	defer store.Close()
	p.poll(f.ctx)
	must(t, p.publish(f.ctx))
	if p.Status().Generation == gen || !p.journal.state.Head.Base {
		t.Fatal("opening a database that changed offline should publish a new base")
	}
	_, err = store.CheckpointWAL(f.ctx)
	must(t, err)
	s := f.standby("replica")
	f.drain(s)
	f.compare(s.database())
}

type primaryCrashFixture struct {
	Config    Config
	DB, Ready string
	Reset     bool
}

func TestPrimaryCrashChild(t *testing.T) {
	file := os.Getenv("PROBE_HA_TEST_CHILD")
	if file == "" {
		return
	}
	var child primaryCrashFixture
	data, err := os.ReadFile(file)
	must(t, err)
	must(t, json.Unmarshal(data, &child))
	store, err := storage.OpenHA(t.Context(), child.DB)
	must(t, err)
	p, err := newPrimary(t.Context(), child.Config, store, "test", nil, slog.Default())
	must(t, err)
	must(t, writeTest(t.Context(), store, 100))
	p.poll(t.Context())
	must(t, p.publish(t.Context()))
	must(t, writeTest(t.Context(), store, 101))
	p.poll(t.Context())
	if child.Reset {
		reader, err := sql.Open("sqlite", "file:"+child.DB+"?mode=ro")
		must(t, err)
		defer reader.Close()
		tx, err := reader.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		must(t, err)
		var n int
		must(t, tx.QueryRowContext(t.Context(), "SELECT count(*) FROM ha_test").Scan(&n))
		_, err = store.CheckpointWAL(t.Context())
		must(t, err)
		must(t, tx.Rollback())
		if !p.journal.state.Cursor.Backfilled {
			t.Fatal("missing durable backfill proof before kill")
		}
	}
	must(t, writeTest(t.Context(), store, 102))
	if child.Reset {
		view, err := openWAL(child.DB)
		must(t, err)
		defer view.close()
		if view.salt == p.journal.state.Cursor.Salt {
			t.Fatal("SQLite did not reset before kill")
		}
	}
	must(t, os.WriteFile(child.Ready, []byte("ready"), 0600))
	for {
		time.Sleep(time.Second)
	}
}

func TestPrimarySIGKILLResumesWALAndShadow(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("reset=%v", reset), func(t *testing.T) {
			testPrimaryCrash(t, reset)
		})
	}
}

func testPrimaryCrash(t *testing.T, reset bool) {
	f := newFixture(t)
	store, p := f.start()
	must(t, p.publish(f.ctx))
	first := p.Status().Generation
	must(t, p.Close())
	must(t, store.Close())
	ready := filepath.Join(f.dir, "ready")
	input := filepath.Join(f.dir, "child.json")
	must(t, writeJSON(input, primaryCrashFixture{f.primary, f.db, ready, reset}))
	killFixture(t, "^TestPrimaryCrashChild$", "PROBE_HA_TEST_CHILD", input, ready)
	store, p = f.start()
	defer store.Close()
	p.poll(f.ctx)
	must(t, p.publish(f.ctx))
	if p.Status().Generation != first {
		t.Fatal("matching SQLite WAL cursor should resume in the same generation")
	}
	_, err := store.CheckpointWAL(f.ctx)
	must(t, err)
	s := f.standby("replica")
	f.drain(s)
	f.compare(s.database())
}

func TestDiskReserveAndJournalLimitDiscard(t *testing.T) {
	for _, method := range []string{"reserve", "journal limit"} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t)
			store, p := f.start()
			defer store.Close()
			must(t, p.publish(f.ctx))
			old := p.Status().Generation
			must(t, writeTest(f.ctx, store, 10))
			p.poll(f.ctx)
			must(t, writeTest(f.ctx, store, 11))
			space := p.space
			if method == "journal limit" {
				p.journal.state.Bytes = pendingLimit
			} else {
				p.space = func(int64) error { return errors.New("below 2 GiB") }
			}
			health, err := store.CheckpointWAL(f.ctx)
			must(t, err)
			if health.WALBytes != 0 || !p.journal.state.Broken || p.Status().PendingBytes != 0 {
				t.Fatalf("checkpoint and gap state: %+v %+v", health, p.Status())
			}
			p.space = space
			must(t, p.publish(f.ctx))
			if p.Status().Generation == old || !p.journal.state.Head.Base {
				t.Fatal("expected a replacement base after discarding the journal")
			}
			s := f.standby("replica")
			f.drain(s)
			f.compare(s.database())
		})
	}
}

func TestOldGenerationCleaningAndConfigBundle(t *testing.T) {
	f := newFixture(t)
	store, p := f.start()
	defer store.Close()
	must(t, p.publish(f.ctx))
	old := p.journal.state.Head
	p.now = func() time.Time { return old.Published.Add(baseInterval + time.Second) }
	must(t, p.publish(f.ctx))
	next := p.journal.state.Head
	done, err := p.cleanOld(f.ctx, next)
	must(t, err)
	if done {
		t.Fatal("old generation deleted early")
	}
	s := f.standby("replica")
	f.drain(s)
	must(t, s.report(f.ctx))
	done, err = p.cleanOld(f.ctx, next)
	must(t, err)
	if !done || f.r2.objects["test/"+baseKey(old.Generation)].data != nil {
		t.Fatal("old generation was retained after standby entered next generation")
	}
	p.now = func() time.Time { return next.Published.Add(baseInterval + time.Second) }
	must(t, p.publish(f.ctx))
	last := p.journal.state.Head
	p.now = func() time.Time { return last.Published.Add(time.Hour) }
	done, err = p.cleanOld(f.ctx, last)
	must(t, err)
	if !done || f.r2.objects["test/"+baseKey(next.Generation)].data != nil {
		t.Fatal("old generation retained after the grace period")
	}
	env := filepath.Join(f.dir, "server.env")
	must(t, os.WriteFile(env, []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://unit.invalid\nUNRELATED=hidden\n"), 0600))
	p.paths = map[string]string{backup.EnvironmentName: env, "ha.agekey": f.primary.IdentityFile}
	key := "test/" + configKey(p.Term)
	prior := f.r2.puts[key]
	must(t, p.uploadConfig(f.ctx))
	must(t, p.uploadConfig(f.ctx))
	if f.r2.puts[key] != prior+1 {
		t.Fatal("unchanged config was rewritten")
	}
	must(t, s.fetchConfig(f.ctx))
	raw, err := os.ReadFile(filepath.Join(s.dir, fmt.Sprintf("config-%d.json", p.Term)))
	must(t, err)
	var bundle configPackage
	must(t, json.Unmarshal(raw, &bundle))
	if len(bundle.Files) != 1 || string(bundle.Files[backup.EnvironmentName]) != "PROBE_404_WEB_PUBLIC_ORIGIN=https://unit.invalid\n" {
		t.Fatal("unexpected configuration package contents")
	}
	must(t, os.WriteFile(env, []byte("PROBE_404_WEB_PUBLIC_ORIGIN=https://changed.invalid\n"), 0600))
	must(t, p.uploadConfig(f.ctx))
	if f.r2.puts[key] != prior+2 {
		t.Fatal("changed config was not uploaded")
	}
}

func TestStandbyRejectsBadSegment(t *testing.T) {
	for _, mode := range []string{"tamper", "missing", "old term", "digest", "sequence"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			store, p := f.start()
			defer store.Close()
			must(t, p.publish(f.ctx))
			s := f.standby("replica")
			f.drain(s)
			key := segmentKey(p.Status().Generation, 1)
			switch mode {
			case "tamper", "missing":
				must(t, writeTest(f.ctx, store, 10))
				p.poll(f.ctx)
				must(t, p.publish(f.ctx))
				f.r2.mu.Lock()
				k := "test/" + key
				if mode == "missing" {
					f.r2.objects["test/"+segmentKey(p.Status().Generation, 2)] = f.r2.objects[k]
					delete(f.r2.objects, k)
				} else {
					data := f.r2.objects[k].data
					data[len(data)-1] ^= 1
				}
				f.r2.mu.Unlock()
			default:
				h := segmentHeader{formatVersion, 1, p.Status().Generation, 1, s.local.Head.PageSize, 2, "", time.Now().UTC()}
				if mode == "sequence" {
					h.Sequence = 2
				}
				if mode == "digest" {
					h.Previous = fmt.Sprintf("%064x", 1)
				}
				if mode == "old term" {
					h.Term = 0
				}
				obj, err := stageObject(f.ctx, p.journal.dir, p.settings, p.space, func(out io.Writer) error {
					return writeSegmentHeader(out, h)
				})
				must(t, err)
				defer obj.remove()
				must(t, obj.create(f.ctx, p.settings, key))
			}
			before, err := os.ReadFile(s.database())
			must(t, err)
			advanced, err := s.step(f.ctx)
			if advanced || (mode == "missing" && err != nil) || (mode != "missing" && !errors.Is(err, errReplicaCorrupt)) {
				t.Fatalf("bad segment advanced=%v err=%v", advanced, err)
			}
			after, err := os.ReadFile(s.database())
			must(t, err)
			if !bytes.Equal(before, after) || s.local.Sequence != 0 {
				t.Fatal("validation failure altered replica")
			}
		})
	}
}
