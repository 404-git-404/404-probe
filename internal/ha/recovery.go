package ha

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"time"

	"404-probe/internal/backup"
)

type replicaFault struct {
	Binding    string           `json:"binding"`
	Generation string           `json:"gen"`
	Term       uint64           `json:"term"`
	Failures   map[uint64]uint8 `json:"failures"` // sequence zero is the base
}

func (f replicaFault) needsBase() bool {
	for _, count := range f.Failures {
		if count == 2 {
			return true
		}
	}
	return false
}

type badReplicaObject struct {
	head Head
	seq  uint64
	err  error
}

func (e *badReplicaObject) Error() string { return e.err.Error() }
func (e *badReplicaObject) Unwrap() error { return e.err }

func classifyReplicaObject(head Head, seq uint64, err error) error {
	if errors.Is(err, errReplicaCorrupt) || errors.Is(err, errObjectEncoding) {
		return &badReplicaObject{head, seq, errors.Join(errReplicaCorrupt, err)}
	}
	return err
}

func replicaFaultPath(dir string) string { return filepath.Join(dir, "recovery.json") }

func readReplicaFault(dir, binding string) (replicaFault, error) {
	raw, err := readLimitedFile(replicaFaultPath(dir), configLimit)
	if errors.Is(err, os.ErrNotExist) {
		return replicaFault{}, nil
	}
	if err != nil {
		return replicaFault{}, err
	}
	var fault replicaFault
	if json.Unmarshal(raw, &fault) != nil || !generationName.MatchString(fault.Generation) ||
		fault.Term == 0 || len(fault.Failures) == 0 || fault.Binding != binding {
		return replicaFault{}, nil
	}
	for seq, count := range fault.Failures {
		if seq > maxSequence || count < 1 || count > 2 {
			return replicaFault{}, nil
		}
	}
	return fault, nil
}

func (s *standby) recoverObject(bad *badReplicaObject) (bool, error) {
	next := replicaFault{Binding: s.binding, Generation: bad.head.Generation, Term: bad.head.Term, Failures: make(map[uint64]uint8)}
	if s.fault.Generation == next.Generation && s.fault.Term == next.Term {
		maps.Copy(next.Failures, s.fault.Failures)
	}
	count := next.Failures[bad.seq]
	if count == 2 {
		return false, nil
	}
	if count == 0 {
		if err := s.markRebuilding(); err != nil {
			return false, err
		}
		if err := removeDurably(s.database()); err != nil {
			return false, err
		}
		s.headAt = time.Time{}
	}
	next.Failures[bad.seq] = count + 1
	if err := writeJSON(replicaFaultPath(s.dir), next); err != nil {
		return false, err
	}
	s.mu.Lock()
	s.fault = next
	s.mu.Unlock()
	return count == 0, nil
}

func (s *standby) clearRecovered(head Head, seq uint64) error {
	if s.fault.Generation == "" || s.fault.Generation > head.Generation {
		return nil
	}
	next := replicaFault{}
	if s.fault.Generation == head.Generation {
		next = s.fault
		next.Failures = maps.Clone(next.Failures)
		maps.DeleteFunc(next.Failures, func(failed uint64, _ uint8) bool { return failed <= seq })
		if len(next.Failures) == len(s.fault.Failures) {
			return nil
		}
	}
	var err error
	if len(next.Failures) == 0 {
		next = replicaFault{}
		err = removeDurably(replicaFaultPath(s.dir))
	} else {
		err = writeJSON(replicaFaultPath(s.dir), next)
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.fault = next
	s.mu.Unlock()
	return nil
}

func readReplicaProgress(dir string) (progress, error) {
	raw, err := readLimitedFile(filepath.Join(dir, "progress.json"), configLimit)
	if errors.Is(err, os.ErrNotExist) {
		return progress{}, nil
	}
	if err != nil {
		return progress{}, err
	}
	var local progress
	if json.Unmarshal(raw, &local) != nil || local.Format != formatVersion ||
		!local.Head.valid() || local.Size <= 0 || local.Size%int64(local.Head.PageSize) != 0 || local.At.IsZero() ||
		local.Sequence > maxSequence || (local.Sequence == 0 && local.Previous != "") ||
		(local.Sequence != 0 && !validDigest.MatchString(local.Previous)) ||
		(local.Applying != 0 && (local.Applying != local.Sequence+1 || local.Applying > maxSequence || !validDigest.MatchString(local.ApplyingSHA))) {
		return progress{}, nil
	}
	return local, nil
}

func replicaFileMatches(dir string, local progress) bool {
	info, err := os.Lstat(filepath.Join(dir, backup.DatabaseName))
	return err == nil && info.Mode().IsRegular() && (local.Applying != 0 || info.Size() == local.Size)
}

// ReplicaReady checks the durable apply/rebuild markers. A future promotion
// caller must stop the standby before calling this and check its term and lag.
func ReplicaReady(dir string) (bool, error) {
	local, err := readReplicaProgress(dir)
	if err != nil || local.Head.Generation == "" || local.Rebuild || local.Applying != 0 ||
		!replicaFileMatches(dir, local) {
		return false, err
	}
	fault, err := readReplicaFault(dir, local.Binding)
	return err == nil && !fault.needsBase(), err
}
