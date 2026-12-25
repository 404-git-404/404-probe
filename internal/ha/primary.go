package ha

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

const checkpointPages = 1000

var (
	syncInterval     = 10 * time.Second
	statusInterval   = time.Minute
	baseInterval     = 12 * time.Hour
	pollInterval     = time.Second
	operationTimeout = 30 * time.Second
	baseTimeout      = 30 * time.Minute
	// A copy and a first upload get longer for a large database.
	copyTimeout   = 3 * time.Minute
	copyCeiling   = time.Hour
	uploadCeiling = 3 * time.Hour
	// A failed rotation of a generation that is still followed waits this long;
	// without one there is nothing to upload, so it is retried sooner.
	rotateRetry  = 30 * time.Minute
	rebuildRetry = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}
)

type Status struct {
	Enabled       bool      `json:"enabled"`
	Generation    string    `json:"gen"`
	Uploaded      uint64    `json:"uploaded_seq"`
	PendingBytes  int64     `json:"pending_bytes"`
	LastError     string    `json:"last_error"`
	LastBase      time.Time `json:"last_base_at"`
	Rotating      bool      `json:"rotating"`
	UploadedToday int64     `json:"uploaded_today_bytes"`
	// BaseError says why the last rotation failed, in words for the operator.
	BaseError string `json:"base_error,omitempty"`
	// Stalled is since when data has been waiting to reach R2.
	Stalled *time.Time `json:"stalled_since,omitempty"`
}

type Primary struct {
	settings
	store   *storage.Store
	journal journal
	schema  int
	version string
	paths   map[string]string
	log     *slog.Logger
	now     func() time.Time
	space   func(int64) error
	db      string

	mu      sync.Mutex // protects the journal, checkpoint exclusion and status
	copying context.CancelFunc
	// The rotation that failed, and when each kind may be tried again.
	baseErr         error
	rotateAt        time.Time
	rebuildAt       time.Time
	rebuildFailures int
	brokenSince     time.Time
	localErr        error
	publishErr      error
	metaErr         error
	repairGen       string

	// Only the publisher goroutine changes these head fields.
	checkedHead       bool
	confirmationNonce string
	cancel            context.CancelFunc
	workers           sync.WaitGroup

	configMu        sync.Mutex // serializes configuration writes by both workers
	confirmedConfig string

	publishMu     sync.Mutex
	publishState  sync.Mutex
	publishCancel context.CancelFunc
	publishPaused bool
	rotating      bool
	uploadUsage   dailyUpload
	fence         func()
	renewal       renewalGate // nil without a lease authority
}

// renewalGate keeps a primary that has lost touch with the lease from writing
// anything else to R2.
type renewalGate interface {
	Fresh() bool
	Confirm(context.Context) error
}

var errStaleLease = errors.New("超过一分钟没有续上租约，暂停上传")

func (p *Primary) fresh() error {
	if p.renewal != nil && !p.renewal.Fresh() {
		return errStaleLease
	}
	return nil
}

// confirmLease renews after something unexpected was seen in R2, so that a
// replaced primary stops instead of publishing over its successor.
func (p *Primary) confirmLease(ctx context.Context) error {
	if p.renewal == nil {
		return nil
	}
	return p.renewal.Confirm(ctx)
}

// StartPrimary attaches replication before the Server starts accepting work.
// Close waits for the workers and captures the last WAL before the Store closes.
func StartPrimary(ctx context.Context, config Config, store *storage.Store, version string, paths map[string]string, logger *slog.Logger, authority ...*Authority) (*Primary, error) {
	p, err := newPrimary(ctx, config, store, version, paths, logger)
	if err != nil {
		return nil, err
	}
	if len(authority) > 0 {
		p.fence = authority[0].Fence
		p.renewal = authority[0]
	}
	run, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.workers.Add(3)
	go func() {
		defer p.workers.Done()
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for run.Err() == nil {
			p.poll(run)
			select {
			case <-run.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		defer p.workers.Done()
		ticker := time.NewTicker(syncInterval)
		defer ticker.Stop()
		for run.Err() == nil {
			err := p.runPublish(run)
			if errors.Is(err, ErrFenced) && p.fence != nil {
				p.fence()
				return
			}
			p.notePublish(err)
			select {
			case <-run.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		defer p.workers.Done()
		p.metadataLoop(run)
	}()
	return p, nil
}

func (p *Primary) runPublish(ctx context.Context) error {
	p.publishMu.Lock()
	defer p.publishMu.Unlock()
	p.publishState.Lock()
	if p.publishPaused {
		p.publishState.Unlock()
		return nil
	}
	work, cancel := context.WithCancel(ctx)
	p.publishCancel = cancel
	p.publishState.Unlock()
	defer func() {
		cancel()
		p.publishState.Lock()
		p.publishCancel = nil
		p.publishState.Unlock()
	}()
	return p.publish(work)
}

func newPrimary(ctx context.Context, config Config, store *storage.Store, version string, paths map[string]string, logger *slog.Logger) (*Primary, error) {
	s, err := configure(config)
	if err != nil {
		return nil, err
	}
	schema, err := store.SchemaVersion(ctx)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(store.StateDirectory(), "ha-pending")
	j, err := openJournal(dir, s.binding, s.Term)
	if err != nil && !j.state.Broken {
		err = errors.Join(err, j.breakStream())
	}
	p := &Primary{
		settings: s, store: store, journal: j, schema: schema, version: version, paths: paths,
		db: store.HAPath(), now: time.Now, log: logger, localErr: err,
		space: func(needed int64) error {
			return storage.CheckHAWorkingSpace(store.StateDirectory(), diskReserve, needed)
		},
	}
	_ = readLocalJSON(filepath.Join(dir, "upload-usage.json"), &p.uploadUsage)
	store.SetHACheckpoint(p.checkpoint)
	return p, nil
}

func (p *Primary) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.journal.state
	uploaded := p.uploadUsage.Bytes
	if p.uploadUsage.Day != p.now().Format(time.DateOnly) {
		uploaded = 0
	}
	return Status{Enabled: true, Generation: state.Head.Generation, Uploaded: state.Sequence, PendingBytes: state.Bytes,
		LastError: errorText(errors.Join(p.localErr, p.publishErr, p.metaErr)), LastBase: state.Head.Published,
		Rotating: p.rotating, UploadedToday: uploaded, BaseError: baseFailure(p.baseErr), Stalled: p.stalled()}
}

// stalled reports since when the oldest unsent data has been waiting. Called
// under p.mu.
func (p *Primary) stalled() *time.Time {
	state := p.journal.state
	if state.Broken {
		if p.brokenSince.IsZero() {
			p.brokenSince = p.now()
		}
		return when(p.brokenSince.UTC())
	}
	p.brokenSince = time.Time{}
	if state.Ack >= state.Next {
		return nil
	}
	info, err := os.Stat(p.journal.chunkPath(state.Ack + 1))
	if err != nil {
		return nil
	}
	return when(info.ModTime().UTC())
}

// noteRotation keeps the outcome of a rotation and schedules the next attempt.
func (p *Primary) noteRotation(rebuild bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case err == nil:
		p.baseErr, p.rotateAt, p.rebuildAt, p.rebuildFailures = nil, time.Time{}, time.Time{}, 0
		return
	case errors.Is(err, ErrFenced):
		return
	case rebuild:
		p.rebuildAt = p.now().Add(rebuildRetry[min(p.rebuildFailures, len(rebuildRetry)-1)])
		p.rebuildFailures++
	default:
		p.rotateAt = p.now().Add(rotateRetry)
	}
	p.baseErr = err
	p.log.Warn("HA base rotation", "error", err)
}

// baseFailure names the cause of a failed rotation for ha status and the panel.
func baseFailure(err error) string {
	var reason string
	switch {
	case err == nil:
		return ""
	case errors.Is(err, backup.ErrObjectDenied):
		return ErrR2Denied.Error()
	case errors.Is(err, storage.ErrHADiskSpace), errors.Is(err, syscall.ENOSPC):
		reason = "磁盘空间不足"
	case errors.Is(err, errCopyTimeout):
		reason = "复制数据库超时"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "上传超时"
	case errors.Is(err, context.Canceled):
		reason = "复制期间写入太多或磁盘空间不足"
	default:
		reason = "原因见 journalctl -u 404-probe-server"
	}
	return "更换底库失败：" + reason
}

type dailyUpload struct {
	Day   string `json:"day"`
	Bytes int64  `json:"bytes"`
}

func (p *Primary) addUploaded(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	day := p.now().Format(time.DateOnly)
	if p.uploadUsage.Day != day {
		p.uploadUsage = dailyUpload{Day: day}
	}
	p.uploadUsage.Bytes += n
	_ = writeJSON(filepath.Join(p.journal.dir, "upload-usage.json"), p.uploadUsage)
}

func (p *Primary) notePublish(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil && errorText(err) != errorText(p.publishErr) && !errors.Is(err, context.Canceled) {
		p.log.Warn("HA replication upload", "error", err)
	}
	p.publishErr = err
}

func (p *Primary) Close() error {
	if p.cancel != nil {
		p.cancel()
		p.workers.Wait()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := p.doCheckpoint(ctx)
	return err
}

func (p *Primary) poll(ctx context.Context) {
	p.mu.Lock()
	needSpace := p.space(0)
	view, err := openWAL(p.db)
	frames := view.frames
	view.close()
	if needSpace == nil && err == nil {
		err = p.harvest()
	}
	if needSpace != nil || err != nil || !p.journal.state.Broken {
		p.localErr = errors.Join(needSpace, err)
	}
	p.mu.Unlock()
	if frames >= checkpointPages || needSpace != nil || err != nil {
		if _, err := p.doCheckpoint(ctx); err != nil && ctx.Err() == nil {
			p.mu.Lock()
			p.localErr = err
			p.mu.Unlock()
		}
	}
}

// Called under p.mu. The observed index and validated frames are read from
// regular files while SQLite continues writing on its own connection.
func (p *Primary) harvest() error {
	j := &p.journal
	if j.state.Broken && !j.tracking {
		return nil
	}
	stamp, err := databaseStamp(p.db)
	if err != nil {
		return err
	}
	if j.state.Checkpointing || stamp != j.state.Database {
		return errWALContinuity
	}
	view, err := openWAL(p.db)
	if err != nil {
		return err
	}
	defer view.close()
	cursor, pages, err := view.scan(j.state.Cursor)
	if err != nil || cursor == j.state.Cursor {
		return err
	}
	return j.append(view, cursor, pages, p.space)
}

func (p *Primary) checkpoint(ctx context.Context) (storage.WALHealth, error) {
	return p.doCheckpoint(ctx)
}

func (p *Primary) doCheckpoint(ctx context.Context) (health storage.WALHealth, err error) {
	err = p.store.WithWALWriter(ctx, func(writer *sql.Conn) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		j := &p.journal
		if p.copying != nil {
			// Abort the snapshot if something is consuming the disk faster than
			// we can copy it. The next poll may checkpoint after the copy exits.
			observed, err := p.store.ObserveWAL(storage.WALHealth{CheckpointBusy: 1})
			if observed.WALBytes >= pendingLimit || p.space(0) != nil {
				p.copying()
			}
			health = observed
			return err
		}
		captureErr := p.space(0)
		if captureErr == nil {
			captureErr = p.harvest()
		}
		if captureErr != nil && (!j.state.Broken || j.tracking) {
			if err := j.breakStream(); err != nil {
				return errors.Join(captureErr, err)
			}
			p.localErr = captureErr
		}
		tracking := !j.state.Broken || j.tracking
		if tracking {
			staged := j.state
			staged.Checkpointing = true
			if err := j.save(staged); err != nil {
				if dropErr := j.breakStream(); dropErr != nil {
					return errors.Join(err, dropErr)
				}
				p.localErr = err
				tracking = false
			}
		}
		var checkpointErr error
		health, checkpointErr = p.store.TruncateWAL(ctx, writer)
		if !tracking {
			return checkpointErr
		}
		next := j.state
		stamp, stampErr := databaseStamp(p.db)
		if checkpointErr != nil || stampErr != nil {
			return errors.Join(checkpointErr, stampErr, j.breakStream())
		}
		next.Database = stamp
		next.Checkpointing = false
		if health.CheckpointBusy == 0 && health.WALBytes == 0 {
			next.Cursor = walCursor{}
		} else if next.Cursor.Frames != 0 && health.LogFrames == int(next.Cursor.Frames) &&
			health.LogFrames == health.CheckpointedFrames {
			next.Cursor.Backfilled = true
		}
		if err := j.save(next); err != nil {
			return errors.Join(err, j.breakStream())
		}
		return nil
	})
	return health, err
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, backup.ErrObjectDenied) {
		return ErrR2Denied.Error()
	}
	return fmt.Sprintf("%.512s", err.Error())
}
