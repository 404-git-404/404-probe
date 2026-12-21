package ha

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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

const standbyPoll = 5 * time.Second

var errReplicaCorrupt = errors.New("HA replica object failed validation")

type progress struct {
	Format   int       `json:"format"`
	Binding  string    `json:"binding"`
	Head     Head      `json:"head"`
	Sequence uint64    `json:"seq"`
	Previous string    `json:"sha256"`
	Size     int64     `json:"db_size"`
	At       time.Time `json:"generated_at"`
}

type standby struct {
	settings
	dir     string
	version string
	mu      sync.Mutex
	local   progress
	lastErr error
	metaErr error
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
		stepCtx, stop := context.WithTimeout(ctx, baseTimeout)
		advanced, err := s.step(stepCtx)
		stop()
		s.mu.Lock()
		if err != nil && errorText(s.lastErr) != errorText(err) && ctx.Err() == nil {
			logger.Warn("HA standby", "error", err)
		}
		s.lastErr = err
		s.mu.Unlock()
		if errors.Is(err, errReplicaCorrupt) {
			report, stop := context.WithTimeout(ctx, operationTimeout)
			_ = s.report(report)
			stop()
			return err
		}
		if advanced {
			continue
		}
		timer := time.NewTimer(standbyPoll)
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
	return &standby{settings: s, dir: dir, version: version}, nil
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
	raw, err := readLimitedFile(s.progressPath(), configLimit)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var local progress
	if json.Unmarshal(raw, &local) != nil || local.Format != formatVersion || local.Binding != s.binding ||
		!local.Head.valid() || local.Size <= 0 || local.Size%int64(local.Head.PageSize) != 0 || local.At.IsZero() ||
		local.Sequence > maxSequence || (local.Sequence == 0 && local.Previous != "") ||
		(local.Sequence != 0 && !validDigest.MatchString(local.Previous)) {
		return nil
	}
	info, err := os.Lstat(s.database())
	if err == nil && info.Mode().IsRegular() && info.Size() == local.Size {
		s.local = local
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

func (s *standby) invalidate() error {
	if err := removeDurably(s.progressPath()); err != nil {
		return err
	}
	s.mu.Lock()
	s.local = progress{}
	s.mu.Unlock()
	return nil
}

// Check head on first use and on the first absent segment. In a backlog the
// standby immediately requests successive sequence numbers without LIST.
func (s *standby) step(ctx context.Context) (bool, error) {
	s.mu.Lock()
	local := s.local
	s.mu.Unlock()
	if local.Head.Generation != "" {
		err := s.replay(ctx, local)
		if !errors.Is(err, backup.ErrObjectMissing) {
			return err == nil, err
		}
	}
	headCtx, stop := context.WithTimeout(ctx, operationTimeout)
	head, _, err := readHead(headCtx, s.settings)
	stop()
	if errors.Is(err, backup.ErrObjectMissing) && local.Head.Generation == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if head.Term < max(s.Term, local.Head.Term) || head.Generation < local.Head.Generation {
		return false, errors.Join(errReplicaCorrupt, errors.New("HA head moved backwards"))
	}
	if head.Generation == local.Head.Generation {
		if head.Term != local.Head.Term || head.BaseSHA != local.Head.BaseSHA {
			return false, errors.Join(errReplicaCorrupt, errors.New("HA head changed in place"))
		}
		return false, nil
	}
	next := progress{formatVersion, s.binding, head, 0, "", head.BaseSize, head.Created}
	if !head.Base && head.FromGen == local.Head.Generation && head.FromSeq == local.Sequence &&
		head.Term == local.Head.Term && head.PageSize == local.Head.PageSize && head.BaseSize == local.Size {
		return true, s.save(next)
	}
	return true, s.downloadBase(ctx, next)
}

func (s *standby) downloadBase(ctx context.Context, next progress) error {
	if err := storage.CheckHAWorkingSpace(s.dir, diskReserve, next.Size); err != nil {
		return err
	}
	temp, err := os.CreateTemp(s.dir, ".download-*")
	if err != nil {
		if errors.Is(err, errObjectEncoding) {
			return errors.Join(errReplicaCorrupt, err)
		}
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	hash := sha256.New()
	err = decryptObject(ctx, s.settings, baseKey(next.Head.Generation), func(in io.Reader) error {
		n, err := io.Copy(&spaceWriter{
			out:   io.MultiWriter(temp, hash),
			check: func(n int64) error { return storage.CheckHAWorkingSpace(s.dir, diskReserve, n) },
		}, io.LimitReader(in, next.Size+1))
		if err != nil {
			return err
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
	if err := s.invalidate(); err != nil {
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
		stream := io.TeeReader(limit, &spaceWriter{
			out:   io.MultiWriter(temp, hash),
			check: func(n int64) error { return storage.CheckHAWorkingSpace(s.dir, diskReserve, n) },
		})
		var err error
		header, err = validateSegment(stream, local)
		if err != nil {
			return err
		}
		err = walkSegment(ctx, stream, header, nil)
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
	if err := s.apply(ctx, temp, header, local.Size); err != nil {
		return fmt.Errorf("apply HA segment %d: %w", header.Sequence, err)
	}
	local.Sequence = header.Sequence
	local.Previous = hex.EncodeToString(hash.Sum(nil))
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
	// If killed halfway through WriteAt, the on-disk progress is absent.
	// On restart the partially applied file is rebuilt from base.
	if err := s.invalidate(); err != nil {
		return err
	}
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
	local, err := s.local, errors.Join(s.lastErr, s.metaErr)
	s.mu.Unlock()
	now := time.Now().UTC()
	return putJSON(ctx, s.settings, "nodes/"+s.Node, nil, nodeState{
		Role: "standby", Version: s.version, Schema: local.Head.Schema, Term: local.Head.Term,
		Generation: local.Head.Generation, Sequence: local.Sequence, LagSeconds: lagSeconds(now, local.At),
		LastError: errorText(err), Updated: now,
	})
}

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
		case <-ticker.C:
		}
	}
}

func (s *standby) fetchConfig(ctx context.Context) error {
	var raw []byte
	err := decryptObject(ctx, s.settings, "config", func(in io.Reader) error {
		var err error
		raw, err = readLimited(in, configLimit)
		return err
	})
	if errors.Is(err, backup.ErrObjectMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := validateConfigPackage(raw); err != nil {
		return err
	}
	path := filepath.Join(s.dir, "config.json")
	if prior, err := readLimitedFile(path, configLimit); err == nil && digest(prior) == digest(raw) {
		return nil
	}
	return replaceFile(path, raw)
}
