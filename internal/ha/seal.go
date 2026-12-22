package ha

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"404-probe/internal/backup"
)

const sealHeader = "X-Amz-Meta-404-Probe-Ha-Seal-Term"

var errSegmentSealed = errors.New("旧任期的分段已经封口")

func sealTerm(meta http.Header) uint64 {
	term, _ := strconv.ParseUint(meta.Get(sealHeader), 10, 64)
	return term
}

type sealedPosition struct {
	Term uint64 `json:"term"`
	Gen  string `json:"gen"`
	Seq  uint64 `json:"seq"`
}

func (s *standby) seal(ctx context.Context, leases *LeaseStore, l Lease) (sealedPosition, error) {
	var position sealedPosition
	current, _, err := leases.Read(ctx)
	if err != nil || current.Holder != leases.Node || current.Term != l.Term {
		return position, errors.Join(ErrNotHolder, err)
	}
	if err := s.catchUp(ctx); err != nil {
		return position, err
	}
	for ctx.Err() == nil {
		head, etag, err := readHead(ctx, s.settings)
		if err != nil {
			return position, err
		}
		if head.Term >= l.Term || head.SealedTerm > l.Term {
			return position, ErrNotHolder
		}
		if head.Generation != s.local.Head.Generation {
			if err := s.catchUp(ctx); err != nil {
				return position, err
			}
			continue
		}
		if l.Released != nil && head.Generation != l.Released.Gen {
			return position, errors.New("当前代与计划交接位置不一致")
		}
		if head.SealedTerm != l.Term {
			head.SealedTerm = l.Term
			if err := leases.write(ctx, "head", etag, head); err != nil {
				// An unknown conditional result is handled by reading the head again.
				return position, err
			}
		}
		return s.sealSegments(ctx, l)
	}
	return position, ctx.Err()
}

func (s *standby) catchUp(ctx context.Context) error {
	for ctx.Err() == nil {
		s.headAt = time.Time{}
		advanced, err := s.step(ctx)
		if err != nil || !advanced {
			return err
		}
	}
	return ctx.Err()
}

func (s *standby) sealSegments(ctx context.Context, l Lease) (sealedPosition, error) {
	var snapshot *stagedObject
	defer func() {
		if snapshot != nil {
			snapshot.remove()
		}
	}()
	for ctx.Err() == nil {
		local := s.local
		if local.Sequence >= maxSequence {
			return sealedPosition{}, errors.New("分段序号已用尽")
		}
		if l.Released != nil && (local.Head.Generation != l.Released.Gen || local.Sequence < l.Released.Seq) {
			return sealedPosition{}, errors.New("副本没有到达计划交接位置")
		}
		key := segmentKey(local.Head.Generation, local.Sequence+1)
		meta, err := s.objects.Head(ctx, key)
		if err == nil {
			if term := sealTerm(meta); term > 0 {
				return s.adoptSeal(ctx, l, local, key, term)
			}
			if err := s.replay(ctx, local); err != nil {
				return sealedPosition{}, err
			}
			continue
		}
		if !errors.Is(err, backup.ErrObjectMissing) {
			return sealedPosition{}, err
		}
		if snapshot == nil {
			if err := s.fetchTermConfig(ctx, configKey(local.Head.Term), local.Head.Term, 0); err != nil {
				return sealedPosition{}, err
			}
			raw, err := readLimitedFile(replicaConfigPath(s.dir, local.Head.Term), configLimit)
			if err != nil {
				return sealedPosition{}, err
			}
			object, err := stageObject(ctx, s.dir, s.settings, func(int64) error { return nil }, func(w io.Writer) error { _, err := w.Write(raw); return err })
			if err != nil {
				return sealedPosition{}, err
			}
			snapshot = &object
		}
		headers := condition("")
		headers.Set(sealHeader, strconv.FormatUint(l.Term, 10))
		err = snapshot.put(ctx, s.settings, key, headers)
		if err != nil {
			meta, readErr := s.objects.Head(ctx, key)
			if readErr != nil {
				return sealedPosition{}, errors.Join(err, readErr)
			}
			if term := sealTerm(meta); term != 0 {
				return s.adoptSeal(ctx, l, local, key, term)
			} else if err := s.replay(ctx, local); err != nil {
				return sealedPosition{}, err
			} else {
				continue
			}
		}
		return sealedPosition{l.Term, local.Head.Generation, local.Sequence}, nil
	}
	return sealedPosition{}, ctx.Err()
}

func (s *standby) adoptSeal(ctx context.Context, l Lease, local progress, key string, term uint64) (sealedPosition, error) {
	if term > l.Term || term <= local.Head.Term {
		return sealedPosition{}, ErrNotHolder
	}
	if err := s.fetchTermConfig(ctx, key, local.Head.Term, term); err != nil {
		return sealedPosition{}, err
	}
	return sealedPosition{l.Term, local.Head.Generation, local.Sequence}, nil
}

func hasReplica(ctx context.Context, s *standby) (bool, error) {
	ready, err := ReplicaReady(s.dir)
	if err != nil || !ready {
		return ready, err
	}
	if s.local.Head.Generation == "" {
		return false, backup.ErrObjectMissing
	}
	return ctx.Err() == nil, ctx.Err()
}
