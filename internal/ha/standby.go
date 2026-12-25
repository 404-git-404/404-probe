package ha

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

var standbyPoll = 5 * time.Second

var errReplicaCorrupt = errors.New("HA replica object failed validation")

type progress struct {
	Format      int       `json:"format"`
	Binding     string    `json:"binding"`
	Head        Head      `json:"head"`
	Sequence    uint64    `json:"seq"`
	Previous    string    `json:"sha256"`
	Size        int64     `json:"db_size"`
	At          time.Time `json:"generated_at"`
	Applying    uint64    `json:"applying_seq,omitempty"`
	ApplyingSHA string    `json:"applying_sha256,omitempty"`
	Rebuild     bool      `json:"rebuild,omitempty"`
}

type standby struct {
	settings
	dir        string
	version    string
	mu         sync.Mutex
	local      progress
	lastErr    error
	metaErr    error
	fault      replicaFault
	head       Head // only the replay loop accesses the cached head
	headAt     time.Time
	statusWake chan struct{}
	started    time.Time
	log        *slog.Logger
	// The position at which the next segment did not exist yet, and when.
	caughtAt  time.Time
	caughtGen string
	caughtSeq uint64
}

func RunStandby(ctx context.Context, config Config, dir, version string, logger *slog.Logger) error {
	s, err := newStandby(config, dir, version)
	if err != nil {
		return err
	}
	unlock, err := lockReplica(dir)
	if err != nil {
		return err
	}
	defer unlock()
	s.log = logger
	if err := s.load(); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.metadataLoop(workerCtx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	for ctx.Err() == nil {
		wasRepeated := s.fault.needsBase()
		// Each transfer inside a step has its own limit.
		advanced, err := s.step(ctx)
		if err != nil && ctx.Err() == nil {
			var fault *badReplicaObject
			if errors.As(err, &fault) {
				retry, recoverErr := s.recoverObject(fault)
				advanced = retry && recoverErr == nil
				err = errors.Join(err, recoverErr)
			}
		}
		s.mu.Lock()
		if err != nil && errorText(s.lastErr) != errorText(err) && ctx.Err() == nil {
			logger.Warn("HA standby", "error", err)
		}
		s.lastErr = err
		wait := standbyPoll
		if s.fault.needsBase() {
			wait = statusInterval
		}
		s.mu.Unlock()
		if wasRepeated != s.fault.needsBase() {
			select {
			case s.statusWake <- struct{}{}:
			default:
			}
		}
		if advanced {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	return nil
}

func newStandby(config Config, dir, version string) (*standby, error) {
	s, err := configure(config)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &standby{settings: s, dir: dir, version: version, statusWake: make(chan struct{}, 1), started: time.Now(), log: slog.Default()}, nil
}

func (s *standby) progressPath() string { return filepath.Join(s.dir, "progress.json") }

func (s *standby) database() string { return filepath.Join(s.dir, backup.DatabaseName) }

func (s *standby) load() error {
	marker := filepath.Join(s.dir, "replica.json")
	data, err := readLimitedFile(marker, configLimit)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(s.database()); !errors.Is(err, os.ErrNotExist) {
			return errors.New("replica directory contains an unowned database")
		}
		if err := replaceFile(marker, []byte("{\"format\":1}\n")); err != nil {
			return err
		}
	} else if err != nil || string(data) != "{\"format\":1}\n" {
		return errors.New("invalid HA replica directory marker")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".download-") || strings.HasPrefix(name, ".write-") {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				return err
			}
		}
	}
	fault, err := readReplicaFault(s.dir, s.binding)
	if err != nil {
		return err
	}
	s.fault = fault
	local, err := readReplicaProgress(s.dir)
	if err != nil {
		return err
	}
	if local.Binding == s.binding {
		s.local = local
		if !local.Rebuild && !replicaFileMatches(s.dir, local) {
			return s.markRebuilding()
		}
	}
	return nil
}

func (s *standby) save(next progress) error {
	if err := writeJSON(s.progressPath(), next); err != nil {
		return err
	}
	s.mu.Lock()
	s.local = next
	s.mu.Unlock()
	return nil
}

func (s *standby) markRebuilding() error {
	s.mu.Lock()
	local := s.local
	s.mu.Unlock()
	if local.Head.Generation == "" || local.Rebuild {
		return nil
	}
	local.Applying, local.ApplyingSHA, local.Rebuild = 0, "", true
	return s.save(local)
}

func (s *standby) step(ctx context.Context) (bool, error) {
	s.mu.Lock()
	local := s.local
	s.mu.Unlock()
	if time.Since(s.headAt) >= standbyPoll || local.Rebuild {
		if err := s.refreshHead(ctx, local); err != nil {
			return false, err
		}
	}
	head := s.head
	if head.Generation == "" {
		return false, nil
	}
	// Finish a durable redo even if the latest head already moved to another
	// generation in this term. A newer term fences the old stream.
	canReplay := !local.Rebuild && head.Term == local.Head.Term &&
		(!s.fault.needsBase() || s.fault.Generation >= head.Generation) &&
		(local.Applying != 0 || head.Generation == local.Head.Generation ||
			(head.FromGen == local.Head.Generation && local.Sequence < head.FromSeq))
	if canReplay {
		replayCtx, stop := context.WithTimeout(ctx, baseTimeout)
		err := s.replay(replayCtx, local)
		stop()
		if err == nil {
			return true, s.clearRecovered(local.Head, local.Sequence+1)
		}
		if !errors.Is(err, backup.ErrObjectMissing) && !errors.Is(err, errSegmentSealed) {
			return false, classifyReplicaObject(local.Head, local.Sequence+1, err)
		}
		if err := s.refreshHead(ctx, local); err != nil {
			return false, err
		}
		head = s.head
		if head.Generation == local.Head.Generation && local.Applying == 0 {
			s.mu.Lock()
			s.caughtAt, s.caughtGen, s.caughtSeq = time.Now(), local.Head.Generation, local.Sequence
			s.mu.Unlock()
			return false, nil
		}
	}
	next := progress{Format: formatVersion, Binding: s.binding, Head: head, Size: head.BaseSize, At: head.Created}
	if !local.Rebuild && local.Applying == 0 && !head.Base &&
		head.FromGen == local.Head.Generation && head.FromSeq == local.Sequence &&
		head.Term == local.Head.Term && head.PageSize == local.Head.PageSize && head.BaseSize == local.Size {
		// The new base is exactly what this copy should hold by now, so damage
		// on disk shows here and is replaced.
		sum, err := fileSHA(ctx, s.database())
		if err != nil {
			return false, err
		}
		if sum == head.BaseSHA {
			if err := s.save(next); err != nil {
				return false, err
			}
			return true, s.clearRecovered(head, 0)
		}
		s.log.Warn("HA standby: the copy differs from the new base and is downloaded again", "generation", head.Generation)
	}
	download, stop := context.WithTimeout(ctx, transferLimit(next.Size))
	defer stop()
	if err := s.downloadBase(download, next); err != nil {
		if errors.Is(err, backup.ErrObjectMissing) {
			// Head only references a fully published base. Unlike the next
			// segment, an absent base is a broken object reference.
			err = errors.Join(errReplicaCorrupt, err)
		}
		return false, classifyReplicaObject(head, 0, err)
	}
	return true, s.clearRecovered(head, 0)
}

func fileSHA(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, contextReader{ctx, file}); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *standby) refreshHead(ctx context.Context, local progress) error {
	s.headAt = time.Time{}
	headCtx, stop := context.WithTimeout(ctx, operationTimeout)
	defer stop()
	head, _, err := readHead(headCtx, s.settings)
	if errors.Is(err, backup.ErrObjectMissing) && local.Head.Generation == "" && s.head.Generation == "" {
		return nil
	}
	if err != nil {
		return err
	}
	if head.Term < max(s.Term, local.Head.Term, s.head.Term, s.fault.Term) ||
		head.Generation < max(local.Head.Generation, s.head.Generation, s.fault.Generation) {
		return errors.New("HA head moved backwards")
	}
	if head.Generation == local.Head.Generation && (head.Term != local.Head.Term || head.BaseSHA != local.Head.BaseSHA) {
		return errors.New("HA head changed in place")
	}
	if head.FromGen == local.Head.Generation && head.FromGen != "" && head.FromSeq < local.Sequence {
		return errors.New("HA head starts before the applied replica position")
	}
	s.head, s.headAt = head, time.Now()
	return nil
}

func (s *standby) downloadBase(ctx context.Context, next progress) error {
	if err := storage.CheckHAWorkingSpace(s.dir, diskReserve, next.Size); err != nil {
		return err
	}
	temp, err := os.CreateTemp(s.dir, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	hash := sha256.New()
	err = decryptObject(ctx, s.settings, baseKey(next.Head.Generation), func(in io.Reader) error {
		out := &spaceWriter{
			out:   io.MultiWriter(temp, hash),
			check: func(n int64) error { return storage.CheckHAWorkingSpace(s.dir, diskReserve, n) },
		}
		n, err := io.Copy(out, io.LimitReader(in, next.Size+1))
		if err != nil {
			if out.err != nil || ctx.Err() != nil {
				return err
			}
			return errors.Join(errObjectEncoding, err)
		}
		if n != next.Size || hex.EncodeToString(hash.Sum(nil)) != next.Head.BaseSHA {
			return errors.Join(errReplicaCorrupt, errors.New("HA base size or digest mismatch"))
		}
		return nil
	})
	if err != nil {
		return err
	}
	var header [18]byte
	if _, err := temp.ReadAt(header[:], 0); err != nil {
		return err
	}
	pageSize := int(binary.BigEndian.Uint16(header[16:]))
	if pageSize == 1 {
		pageSize = 65536
	}
	if string(header[:16]) != "SQLite format 3\x00" || pageSize != next.Head.PageSize {
		return errors.Join(errReplicaCorrupt, errors.New("HA base SQLite header mismatch"))
	}
	if err := errors.Join(temp.Sync(), temp.Close()); err != nil {
		return err
	}
	if err := s.markRebuilding(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), s.database()); err != nil {
		return err
	}
	if err := syncDir(s.dir); err != nil {
		return err
	}
	return s.save(next)
}

func validateSegment(in io.Reader, local progress) (segmentHeader, error) {
	header, err := readSegmentHeader(in)
	if err != nil {
		return header, err
	}
	if header.Format != formatVersion || header.Generation != local.Head.Generation ||
		header.Term != local.Head.Term || header.Sequence != local.Sequence+1 ||
		header.PageSize != local.Head.PageSize || header.Pages == 0 || header.Previous != local.Previous ||
		int64(header.Pages)*int64(header.PageSize) > baseLimit || header.Created.IsZero() {
		return header, errSegment
	}
	return header, nil
}

func walkSegment(ctx context.Context, in io.Reader, header segmentHeader, apply func(uint32, []byte) error) error {
	record := make([]byte, 4+header.PageSize)
	var prior uint32
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := io.ReadFull(in, record)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.Join(errSegment, err)
		}
		page := binary.BigEndian.Uint32(record[:4])
		if page <= prior || page > header.Pages {
			return errSegment
		}
		if apply != nil {
			if err := apply(page, record[4:]); err != nil {
				return err
			}
		}
		prior = page
	}
}

func (s *standby) replay(ctx context.Context, local progress) error {
	if local.Sequence == maxSequence {
		return backup.ErrObjectMissing
	}
	temp, err := os.CreateTemp(s.dir, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	var header segmentHeader
	hash := sha256.New()
	key := segmentKey(local.Head.Generation, local.Sequence+1)
	err = decryptObject(ctx, s.settings, key, func(in io.Reader) error {
		limit := &io.LimitedReader{R: in, N: segmentLimit + 1}
		out := &spaceWriter{
			out:   io.MultiWriter(temp, hash),
			check: func(n int64) error { return storage.CheckHAWorkingSpace(s.dir, diskReserve, n) },
		}
		stream := io.TeeReader(limit, out)
		var err error
		header, err = validateSegment(stream, local)
		if err != nil {
			if out.err != nil {
				return out.err
			}
			return err
		}
		err = walkSegment(ctx, stream, header, nil)
		if out.err != nil {
			return out.err
		}
		if limit.N == 0 {
			return errSegment
		}
		return err
	})
	if err != nil {
		if errors.Is(err, errSegment) || errors.Is(err, errObjectEncoding) {
			return errors.Join(errReplicaCorrupt, err)
		}
		return err
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := validateSegment(temp, local); err != nil {
		return err
	}
	segmentSHA := hex.EncodeToString(hash.Sum(nil))
	if local.Applying != 0 && local.ApplyingSHA != segmentSHA {
		return errors.Join(errReplicaCorrupt, errors.New("HA redo segment changed after apply began"))
	}
	if local.Applying == 0 {
		local.Applying, local.ApplyingSHA = header.Sequence, segmentSHA
		if err := s.save(local); err != nil {
			return err
		}
	}
	if err := s.apply(ctx, temp, header, local.Size); err != nil {
		return fmt.Errorf("apply HA segment %d: %w", header.Sequence, err)
	}
	local.Sequence = header.Sequence
	local.Applying, local.ApplyingSHA = 0, ""
	local.Previous = segmentSHA
	local.Size = int64(header.Pages) * int64(header.PageSize)
	local.At = header.Created
	return s.save(local)
}

func (s *standby) apply(ctx context.Context, pages io.Reader, header segmentHeader, previousSize int64) error {
	size := int64(header.Pages) * int64(header.PageSize)
	if err := storage.CheckHAWorkingSpace(s.dir, diskReserve, max(0, size-previousSize)); err != nil {
		return err
	}
	file, err := os.OpenFile(s.database(), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := walkSegment(ctx, pages, header, func(page uint32, data []byte) error {
		_, err := file.WriteAt(data, int64(page-1)*int64(header.PageSize))
		return err
	}); err != nil {
		return err
	}
	if err := file.Truncate(size); err != nil {
		return err
	}
	return file.Sync()
}

func (s *standby) report(ctx context.Context) error {
	s.mu.Lock()
	local, fault, err := s.local, s.fault, errors.Join(s.lastErr, s.metaErr)
	// Nothing newer exists to apply: however old the copy's time is, it is not behind.
	caughtUp := s.lastErr == nil && time.Since(s.caughtAt) < statusInterval &&
		s.caughtGen == local.Head.Generation && s.caughtSeq == local.Sequence
	s.mu.Unlock()
	now := time.Now().UTC()
	lag := lagSeconds(now, local.At)
	if caughtUp && lag > 0 {
		lag = 0
	}
	state := nodeState{
		Role: "standby", Version: s.version, Schema: local.Head.Schema, Term: local.Head.Term,
		Generation: local.Head.Generation, Sequence: local.Sequence, LagSeconds: lag,
		LastError: errorText(err), Updated: now, Generated: local.At,
	}
	if fault.needsBase() {
		state.NeedsBase, state.Generation, state.Term = true, fault.Generation, fault.Term
		if state.Generation != local.Head.Generation {
			state.Sequence, state.Schema, state.LagSeconds, state.Generated = 0, 0, -1, time.Time{}
		}
	}
	instance, err := bootInstance()
	if err == nil {
		state.Instance = instance
		var last nodeState
		if _, err := getJSON(ctx, s.settings, "nodes/"+s.Node, &last); err == nil &&
			last.Instance != "" && last.Instance != instance && last.Updated.After(s.started) {
			// Someone else reports as this node; ha leave must not touch the lease.
			if err := writeLocalJSON(filepath.Join(s.dir, foreignReport), now); err != nil {
				return err
			}
		}
	}
	return putJSON(ctx, s.settings, "nodes/"+s.Node, nil, state)
}

const foreignReport = "foreign-report.json"

func (s *standby) metadataLoop(ctx context.Context) {
	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		statusCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		statusErr := s.report(statusCtx)
		cancel()
		configCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		configErr := s.fetchConfig(configCtx)
		cancel()
		s.mu.Lock()
		s.metaErr = errors.Join(statusErr, configErr)
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-s.statusWake:
		case <-ticker.C:
		}
	}
}

func (s *standby) fetchConfig(ctx context.Context) error {
	head, _, err := readHead(ctx, s.settings)
	if errors.Is(err, backup.ErrObjectMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.fetchTermConfig(ctx, configKey(head.Term), head.Term, 0)
}

func replicaConfigPath(dir string, term uint64) string {
	return filepath.Join(dir, fmt.Sprintf("config-%d.json", term))
}

func (s *standby) fetchTermConfig(ctx context.Context, key string, term, seal uint64) error {
	var raw []byte
	err := readEncryptedObject(ctx, s.settings, key, seal, func(in io.Reader) error {
		var err error
		raw, err = readLimited(in, configLimit)
		return err
	})
	if err != nil {
		return err
	}
	if err := validateConfigPackage(raw); err != nil {
		return err
	}
	path := replicaConfigPath(s.dir, term)
	if prior, err := readLimitedFile(path, configLimit); err == nil && digest(prior) == digest(raw) {
		return nil
	}
	return replaceFile(path, raw)
}
