package ha

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"404-probe/internal/backup"
)

var errJournalChanged = errors.New("HA shadow journal changed during upload")
var errHeadChanged = errors.New("R2 HA head changed before confirmation")

func (p *Primary) publish(ctx context.Context) error {
	if err := p.fresh(); err != nil {
		return err
	}
	p.mu.Lock()
	local := p.journal.state
	repair := p.repairGen != "" && p.repairGen == local.Head.Generation &&
		(local.Head.RepairAt == nil || p.now().Sub(*local.Head.RepairAt) >= time.Hour)
	p.mu.Unlock()
	// A generation that can still be followed keeps receiving segments while a
	// failed rotation waits. Without one there is nothing to upload.
	mayRotate := func(broken bool) bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		if broken {
			return !p.now().Before(p.rebuildAt)
		}
		return (repair || p.now().Sub(local.Head.Published) >= baseInterval) && !p.now().Before(p.rotateAt)
	}
	failed := func() error {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.baseErr
	}
	if local.Broken && !mayRotate(true) {
		return failed()
	}
	// A head write whose outcome is unknown leaves checkedHead unset, so it is
	// settled here before another segment goes to the old generation.
	if !p.checkedHead || mayRotate(local.Broken) {
		headCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		remote, etag, err := p.readPublishHead(headCtx)
		cancel()
		if err != nil && !errors.Is(err, backup.ErrObjectMissing) {
			return err
		}
		same := remote.Generation == local.Head.Generation && remote.Term == local.Head.Term &&
			remote.BaseSHA == local.Head.BaseSHA && remote.PageSize == local.Head.PageSize && remote.Schema == p.schema
		if !local.Broken && !same {
			if err := p.confirmLease(ctx); err != nil {
				return err
			}
			p.mu.Lock()
			err = p.journal.breakStream()
			p.mu.Unlock()
			if err != nil {
				return err
			}
			local.Broken = true
		}
		repair = repair && same && (remote.RepairAt == nil || p.now().Sub(*remote.RepairAt) >= time.Hour)
		if mayRotate(local.Broken) {
			p.checkedHead = false
			err := p.rotate(ctx, remote, etag, repair)
			// Cancelled from outside means paused for a handoff or shutdown;
			// a rotation that still completed must clear prior failure state.
			if err == nil || ctx.Err() == nil {
				p.noteRotation(local.Broken, err)
			}
			return err
		}
		if local.Broken {
			return failed()
		}
		p.checkedHead = true
	}
	return p.uploadSegment(ctx, local.Next)
}

func (p *Primary) readPublishHead(ctx context.Context) (Head, string, error) {
	remote, etag, err := readHead(ctx, p.settings)
	if err != nil {
		return Head{}, "", err
	}
	if remote.Term > p.Term || remote.SealedTerm > p.Term {
		return Head{}, "", ErrFenced
	}
	if p.checkedHead || p.confirmationNonce != "" && remote.Nonce == p.confirmationNonce {
		return remote, etag, nil
	}
	// A GET cannot invalidate a rotation PUT that timed out or was sent by
	// an earlier process. Use a fresh object version before uploading segments.
	remote.Nonce = rand.Text()
	p.confirmationNonce = remote.Nonce
	if err := putJSON(ctx, p.settings, "head", http.Header{"If-Match": {etag}}, remote); err != nil {
		return Head{}, "", err
	}
	confirmed, etag, err := readHead(ctx, p.settings)
	if err != nil {
		return Head{}, "", err
	}
	if confirmed.Term > p.Term || confirmed.SealedTerm > p.Term {
		return Head{}, "", ErrFenced
	}
	if confirmed.Nonce != p.confirmationNonce {
		return Head{}, "", errHeadChanged
	}
	return confirmed, etag, nil
}

const (
	segmentChunkBytes = 64 << 20
	segmentChunks     = 120
)

type segmentWork struct {
	state  journalState
	epoch  uint64
	chunks []*os.File
}

func (job segmentWork) close() {
	for _, file := range job.chunks {
		_ = file.Close()
	}
}

func (p *Primary) prepareSegment(cut uint64) (job segmentWork, resultErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := &p.journal
	state := j.state
	if state.Broken || state.Ack >= cut {
		return job, nil
	}
	if cut > state.Next || state.Sequence >= maxSequence {
		return job, errJournalChanged
	}
	epoch := j.epoch
	if state.Attempt.Cut != 0 && state.Attempt.Cut > cut {
		return job, errJournalChanged
	}
	last := min(cut, state.Ack+segmentChunks)
	if state.Attempt.Cut != 0 {
		last = state.Attempt.Cut
	}
	defer func() {
		if resultErr != nil {
			job.close()
			resultErr = errors.Join(resultErr, j.breakStream())
		}
	}()
	var bytes int64
	for id := state.Ack + 1; id <= last; id++ {
		f, err := os.Open(j.chunkPath(id))
		if err != nil {
			return job, err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return job, err
		}
		if state.Attempt.Cut == 0 && len(job.chunks) != 0 && bytes+info.Size() > segmentChunkBytes {
			f.Close()
			break
		}
		bytes += info.Size()
		job.chunks = append(job.chunks, f)
	}
	if state.Attempt.Cut == 0 {
		created := p.now().UTC()
		// A segment that leaves a backlog behind is only as new as its last
		// change, not as new as this upload.
		if through := state.Ack + uint64(len(job.chunks)); through < j.state.Next {
			if info, err := os.Stat(j.chunkPath(through)); err == nil && info.ModTime().Before(created) {
				created = info.ModTime().UTC()
			}
		}
		state.Attempt = uploadAttempt{state.Ack + uint64(len(job.chunks)), created}
		if err := j.save(state); err != nil {
			return job, err
		}
	}
	job.state, job.epoch = state, epoch
	return job, nil
}

func (p *Primary) uploadSegment(ctx context.Context, cut uint64) error {
	job, err := p.prepareSegment(cut)
	if err != nil || len(job.chunks) == 0 {
		return err
	}
	defer job.close()
	state := job.state
	header := segmentHeader{
		Format: formatVersion, Generation: state.Head.Generation, Term: state.Head.Term, Sequence: state.Sequence + 1,
		PageSize: state.Head.PageSize, Previous: state.Previous, Created: state.Attempt.Created,
	}
	latest := make(map[uint32]pageSource)
	var bytes int64
	for _, file := range job.chunks {
		pages, length, err := indexChunk(file, header.PageSize, latest)
		if err != nil {
			return errors.Join(err, p.breakIfCurrent(job.epoch))
		}
		if pages < header.Pages {
			for page := range latest {
				if page > pages {
					delete(latest, page)
				}
			}
		}
		header.Pages = pages
		bytes += length
	}
	object, err := stageObject(ctx, p.journal.dir, p.settings, p.space, func(out io.Writer) error {
		if err := writeSegmentHeader(out, header); err != nil {
			return err
		}
		pages := make([]uint32, 0, len(latest))
		for page := range latest {
			pages = append(pages, page)
		}
		slices.Sort(pages)
		record := make([]byte, 4+header.PageSize)
		for _, page := range pages {
			if err := ctx.Err(); err != nil {
				return err
			}
			source := latest[page]
			binary.BigEndian.PutUint32(record[:4], page)
			if _, err := source.file.ReadAt(record[4:], source.offset); err != nil {
				return err
			}
			if _, err := out.Write(record); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer object.remove()
	uploadCtx, cancel := context.WithTimeout(ctx, baseTimeout)
	defer cancel()
	if err := p.fresh(); err != nil {
		return err
	}
	if err := object.create(uploadCtx, p.settings, segmentKey(header.Generation, header.Sequence)); err != nil {
		if errors.Is(err, backup.ErrObjectPrecondition) {
			meta, checkErr := p.objects.Head(uploadCtx, segmentKey(header.Generation, header.Sequence))
			if checkErr == nil && sealTerm(meta) > p.Term {
				return ErrFenced
			}
			if head, _, checkErr := readHead(uploadCtx, p.settings); checkErr == nil && max(head.Term, head.SealedTerm) > p.Term {
				return ErrFenced
			}
			if confirmErr := p.confirmLease(uploadCtx); confirmErr != nil {
				return errors.Join(err, confirmErr)
			}
			return errors.Join(err, p.breakIfCurrent(job.epoch))
		}
		return err
	}
	p.addUploaded(object.size)
	p.mu.Lock()
	defer p.mu.Unlock()
	j := &p.journal
	if j.epoch != job.epoch {
		return errJournalChanged
	}
	next := j.state
	next.Sequence, next.Previous = header.Sequence, object.plainSHA
	next.LastSegment = header.Created
	next.Ack, next.Attempt = state.Attempt.Cut, uploadAttempt{}
	next.Bytes -= bytes
	if err := j.save(next); err != nil {
		return err
	}
	for id := state.Ack + 1; id <= next.Ack; id++ {
		if err := os.Remove(j.chunkPath(id)); err != nil {
			return fmt.Errorf("remove acknowledged HA shadow chunk: %w", err)
		}
	}
	return nil
}

func (p *Primary) breakIfCurrent(epoch uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.journal.epoch == epoch {
		return p.journal.breakStream()
	}
	return nil
}
