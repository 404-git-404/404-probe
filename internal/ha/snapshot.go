package ha

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const generationTime = "20060102T150405Z"

var errCopyTimeout = errors.New("HA database copy timed out")

// copyLimit allows 5 MB/s for the local copy.
func copyLimit(size int64) time.Duration {
	return min(max(copyTimeout, time.Duration(size/5_000_000)*time.Second), copyCeiling)
}

// transferLimit allows 1 MB/s for a base that nothing can stand in for.
func transferLimit(size int64) time.Duration {
	return min(max(baseTimeout, time.Duration(size/1_000_000)*time.Second), uploadCeiling)
}

func nextGeneration(now time.Time, previous string) (string, error) {
	now = now.UTC().Truncate(time.Second)
	if generationName.MatchString(previous) {
		prior, err := time.Parse(generationTime, previous[:len(generationTime)])
		if err != nil {
			return "", err
		}
		if !now.After(prior) {
			now = prior.Add(time.Second)
		}
	}
	var random [2]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return now.Format(generationTime) + "-" + hex.EncodeToString(random[:]), nil
}

type snapshot struct {
	path     string
	cut      uint64
	epoch    uint64
	created  time.Time
	size     int64
	pageSize int
	broken   bool
}

// Copy the main file and overlay all committed WAL pages at the captured
// mxFrame. The checkpoint gate freezes the underlying main file during the
// copy. New commits can append to the WAL once the writer is released.
// This preserves even page 1's exact bytes (SQLite's backup API can rewrite it).
func (p *Primary) snapshot(ctx context.Context) (result snapshot, resultErr error) {
	info, err := os.Stat(p.db)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, copyLimit(info.Size()))
	defer cancel()
	defer func() {
		if resultErr != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			resultErr = errors.Join(errCopyTimeout, resultErr)
		}
	}()
	var view walView
	defer func() { view.close() }()
	var offsets map[uint32]int64
	var pages int64
	var pinned bool
	defer func() {
		if pinned {
			p.mu.Lock()
			p.copying = nil
			p.mu.Unlock()
		}
	}()
	err = p.store.WithWALWriter(ctx, func(writer *sql.Conn) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		j := &p.journal
		if err := p.harvest(); err != nil {
			if dropErr := j.breakStream(); dropErr != nil {
				return errors.Join(err, dropErr)
			}
		}
		if err := os.MkdirAll(j.dir, 0700); err != nil {
			return err
		}
		if err := writer.QueryRowContext(ctx, "SELECT (SELECT page_size FROM pragma_page_size), (SELECT page_count FROM pragma_page_count)").Scan(&result.pageSize, &pages); err != nil {
			return err
		}
		result.size = int64(result.pageSize) * pages
		if !validPageSize(result.pageSize) || result.size <= 0 || result.size > baseLimit {
			return errors.New("invalid HA snapshot size")
		}
		if err := p.space(result.size); err != nil {
			return err
		}
		var err error
		view, err = openWAL(p.db)
		if err != nil {
			return err
		}
		if view.frames > 0 && (int64(view.pages) != pages || view.pageSize != result.pageSize) {
			return errWALContinuity
		}
		if j.state.Broken {
			if j.tracking {
				if err := j.breakStream(); err != nil {
					return err
				}
			}
			cursor, index, err := view.scan(walCursor{})
			if err != nil {
				return err
			}
			offsets = index
			state := j.state
			state.Cursor = cursor
			state.Database, err = databaseStamp(p.db)
			if err != nil {
				return err
			}
			if err := j.save(state); err != nil {
				return err
			}
			j.tracking = true
		}
		result.broken, result.epoch, result.cut = j.state.Broken, j.epoch, j.state.Next
		result.created = p.now().UTC()
		p.copying, pinned = cancel, true
		return nil
	})
	if err != nil {
		return result, err
	}
	if offsets == nil {
		_, offsets, err = view.scan(walCursor{})
		if err != nil {
			return result, err
		}
	}
	main, err := os.Open(p.db)
	if err != nil {
		return result, err
	}
	defer main.Close()
	info, err = main.Stat()
	if err != nil {
		return result, err
	}
	dst, err := os.CreateTemp(p.journal.dir, ".snapshot-*")
	if err != nil {
		return result, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, dst.Close())
		if resultErr != nil {
			os.Remove(dst.Name())
		}
	}()
	checked := &spaceWriter{out: dst, check: p.space}
	if _, err := io.CopyN(checked, contextReader{ctx, main}, min(info.Size(), result.size)); err != nil {
		return result, err
	}
	if err := dst.Truncate(result.size); err != nil {
		return result, err
	}
	data := make([]byte, result.pageSize)
	var written int
	for page, offset := range offsets {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if written%(1024*1024) == 0 {
			if err := p.space(int64(result.pageSize)); err != nil {
				return result, err
			}
		}
		if _, err := view.file.ReadAt(data, offset); err != nil {
			return result, err
		}
		if _, err := dst.WriteAt(data, int64(page-1)*int64(result.pageSize)); err != nil {
			return result, err
		}
		written += len(data)
	}
	current, err := os.Stat(p.db)
	if err != nil {
		return result, err
	}
	if !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) || !view.unchanged() {
		return result, errWALContinuity
	}
	result.path = dst.Name()
	return result, ctx.Err()
}

func (p *Primary) rotate(ctx context.Context, previous Head, etag string, repair bool) (resultErr error) {
	p.mu.Lock()
	p.rotating = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.rotating = false; p.mu.Unlock() }()
	copy, err := p.snapshot(ctx)
	if err != nil {
		return err
	}
	defer os.Remove(copy.path)
	defer func() {
		if resultErr != nil && copy.broken {
			_ = p.breakIfCurrent(copy.epoch)
		}
	}()
	// The old generation, while it lasts, bounds how long segments may wait.
	limit := baseTimeout
	if copy.broken || etag == "" {
		limit = transferLimit(copy.size)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	gen, err := nextGeneration(p.now(), previous.Generation)
	if err != nil {
		return err
	}
	head := Head{
		Format: formatVersion, Generation: gen, Term: p.Term, Base: copy.broken || repair,
		BaseSize: copy.size, PageSize: copy.pageSize, Schema: p.schema, Created: copy.created, RepairAt: previous.RepairAt,
	}
	if !copy.broken {
		for {
			p.mu.Lock()
			state, epoch := p.journal.state, p.journal.epoch
			p.mu.Unlock()
			if epoch != copy.epoch || state.Broken {
				return errJournalChanged
			}
			if state.Ack == copy.cut {
				if !head.Base {
					head.FromGen, head.FromSeq = state.Head.Generation, state.Sequence
				}
				break
			}
			if err := p.uploadSegment(ctx, copy.cut); err != nil {
				return err
			}
		}
	}
	object, err := stageObject(ctx, filepath.Dir(copy.path), p.settings, p.space, func(out io.Writer) error {
		in, err := os.Open(copy.path)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(out, contextReader{ctx, in})
		return err
	})
	if err != nil {
		return err
	}
	defer object.remove()
	if err := object.create(ctx, p.settings, baseKey(gen)); err != nil {
		return err
	}
	p.addUploaded(object.size)
	configCtx, stop := context.WithTimeout(ctx, operationTimeout)
	err = p.uploadConfig(configCtx)
	stop()
	if err != nil {
		return err
	}
	head.BaseSHA = object.plainSHA
	head.Published = p.now().UTC()
	if repair {
		head.RepairAt = &head.Published
	}
	p.mu.Lock()
	changed := p.journal.epoch != copy.epoch
	p.mu.Unlock()
	if changed {
		// Head has not been attempted, so this object has no reader.
		header, err := p.objects.Head(ctx, baseKey(gen))
		if err == nil && header.Get(contentSHAHeader) == object.plainSHA && header.Get("ETag") != "" {
			_ = p.objects.Delete(ctx, baseKey(gen), header.Get("ETag"))
		}
		return errJournalChanged
	}
	headers := make(http.Header)
	if etag == "" {
		headers.Set("If-None-Match", "*")
	} else {
		headers.Set("If-Match", etag)
	}
	// Do not reuse a nonce from before this attempt to publish another head.
	p.confirmationNonce = ""
	p.checkedHead = false
	// Nothing replaces the head without a renewal sent after the base was built.
	if err := p.confirmLease(ctx); err != nil {
		return err
	}
	if err := putJSON(ctx, p.settings, "head", headers, head); err != nil {
		if remote, _, readErr := readHead(ctx, p.settings); readErr == nil && max(remote.Term, remote.SealedTerm) > p.Term {
			return ErrFenced
		}
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	j := &p.journal
	if j.epoch != copy.epoch {
		return errJournalChanged
	}
	next := j.state
	next.Head, next.Broken = head, false
	next.Sequence, next.Previous, next.Attempt = 0, "", uploadAttempt{}
	next.LastSegment = head.Created
	if err := j.save(next); err != nil {
		return err
	}
	j.tracking = false
	p.checkedHead = true
	p.localErr = nil
	return nil
}
