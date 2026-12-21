package ha

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	pendingLimit     = 1 << 30
	diskReserve      = 2 << 30
	chunkHeaderBytes = 8
	chunkTailBytes   = 32
)

type uploadAttempt struct {
	Cut     uint64    `json:"through_chunk"`
	Created time.Time `json:"generated_at"`
}

type journalState struct {
	Format        int           `json:"format"`
	Binding       string        `json:"binding"`
	Head          Head          `json:"head"`
	Sequence      uint64        `json:"seq"`
	Previous      string        `json:"previous_sha256"`
	LastSegment   time.Time     `json:"last_segment_at"`
	Ack           uint64        `json:"ack_chunk"`
	Next          uint64        `json:"last_chunk"`
	Bytes         int64         `json:"pending_bytes"`
	Cursor        walCursor     `json:"wal"`
	Database      fileStamp     `json:"database"`
	Broken        bool          `json:"needs_base"`
	Checkpointing bool          `json:"checkpointing"`
	Attempt       uploadAttempt `json:"attempt"`
}

type journal struct {
	dir      string
	state    journalState
	epoch    uint64 // invalidates work detached from the current journal
	tracking bool   // a new base is being prepared while state.Broken is true
}

func openJournal(dir, binding string, term uint64) (journal, error) {
	j := journal{dir: dir, state: journalState{Format: formatVersion, Binding: binding, Broken: true}}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return j, err
	}
	data, err := readLimitedFile(j.statePath(), configLimit)
	var saved journalState
	valid := err == nil && json.Unmarshal(data, &saved) == nil &&
		saved.Format == formatVersion && saved.Binding == binding &&
		!saved.Broken && !saved.Checkpointing && saved.Head.valid() && saved.Head.Term == term &&
		saved.validProgress()
	if valid {
		j.state = saved
	} else if !errors.Is(err, os.ErrNotExist) {
		if err := j.breakStream(); err != nil {
			return j, err
		}
	}
	if err := j.sweep(); err != nil {
		return j, err
	}
	return j, nil
}

func (s journalState) validProgress() bool {
	return s.Ack <= s.Next && s.Next-s.Ack <= pendingLimit/(chunkHeaderBytes+chunkTailBytes) &&
		s.Bytes >= 0 && s.Bytes <= pendingLimit && s.Sequence <= maxSequence &&
		((s.Sequence == 0 && s.Previous == "") || (s.Sequence != 0 && validDigest.MatchString(s.Previous))) &&
		(s.Attempt.Cut == 0 || (s.Attempt.Cut > s.Ack && s.Attempt.Cut <= s.Next && !s.Attempt.Created.IsZero()))
}

func (j *journal) statePath() string { return filepath.Join(j.dir, "state.json") }

func (j *journal) chunkPath(id uint64) string {
	return filepath.Join(j.dir, fmt.Sprintf("chunk-%020d", id))
}

func (j *journal) save(state journalState) error {
	if err := writeJSON(j.statePath(), state); err != nil {
		return err
	}
	j.state = state
	return nil
}

func (j *journal) sweep() error {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return err
	}
	var total int64
	var count uint64
	for _, entry := range entries {
		name := entry.Name()
		if idText, ok := strings.CutPrefix(name, "chunk-"); ok {
			id, err := strconv.ParseUint(idText, 10, 64)
			if err == nil && len(idText) == 20 && id > j.state.Ack && id <= j.state.Next {
				info, err := entry.Info()
				if err != nil || !info.Mode().IsRegular() {
					return errors.New("invalid HA shadow journal file")
				}
				total += info.Size()
				count++
				continue
			}
		} else if !strings.HasPrefix(name, ".write-") && !strings.HasPrefix(name, ".snapshot-") && !strings.HasPrefix(name, ".upload-") {
			continue
		}
		if err := os.Remove(filepath.Join(j.dir, name)); err != nil {
			return err
		}
	}
	if total != j.state.Bytes || count != j.state.Next-j.state.Ack {
		return j.breakStream()
	}
	return nil
}

// Commit the gap before freeing any file or allowing SQLite to discard WAL.
// On ENOSPC the existing state can normally be unlinked without allocating.
func (j *journal) breakStream() error {
	j.tracking = false
	j.epoch++
	next := journalState{Format: formatVersion, Binding: j.state.Binding, Broken: true}
	err := j.save(next)
	if err != nil {
		err = removeDurably(j.statePath())
		if err != nil {
			return err
		}
		j.state = next
	}
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "chunk-") {
			if err := os.Remove(filepath.Join(j.dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (j *journal) append(view walView, cursor walCursor, pages map[uint32]int64, check func(int64) error) error {
	next := j.state
	next.Cursor = cursor
	next.Next++
	size := int64(chunkHeaderBytes+chunkTailBytes) + int64(len(pages))*int64(view.pageSize+4)
	if size > pendingLimit-next.Bytes {
		return errors.New("HA shadow journal exceeds 1 GiB")
	}
	if err := check(size); err != nil {
		return err
	}
	path := j.chunkPath(next.Next)
	// A failed state commit may have left this name unreferenced.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	buf := bufio.NewWriterSize(io.MultiWriter(f, hash), 128<<10)
	keys := make([]uint32, 0, len(pages))
	for page := range pages {
		keys = append(keys, page)
	}
	slices.Sort(keys)
	writeErr := func() error {
		var header [chunkHeaderBytes]byte
		binary.BigEndian.PutUint32(header[:4], uint32(view.pageSize))
		binary.BigEndian.PutUint32(header[4:], view.pages)
		if _, err := buf.Write(header[:]); err != nil {
			return err
		}
		record := make([]byte, 4+view.pageSize)
		for _, page := range keys {
			binary.BigEndian.PutUint32(record[:4], page)
			if _, err := view.file.ReadAt(record[4:], pages[page]); err != nil {
				return err
			}
			if _, err := buf.Write(record); err != nil {
				return err
			}
		}
		if err := buf.Flush(); err != nil {
			return err
		}
		_, err := f.Write(hash.Sum(nil))
		return err
	}()
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if !view.unchanged() {
		return errWALContinuity
	}
	next.Bytes += size
	// The state rename and directory fsync also make the new chunk name durable.
	return j.save(next)
}

type pageSource struct {
	file   *os.File
	offset int64
}

// The caller retains open chunk descriptors across indexing and staging.
// A concurrent gap can unlink their names without changing their contents.
func indexChunk(f *os.File, expectedSize int, latest map[uint32]pageSource) (uint32, int64, error) {
	stat, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	content := stat.Size() - chunkTailBytes
	if content < chunkHeaderBytes || content > pendingLimit {
		return 0, 0, errors.New("invalid HA shadow journal size")
	}
	hash := sha256.New()
	in := bufio.NewReaderSize(io.TeeReader(io.LimitReader(f, content), hash), 128<<10)
	var header [chunkHeaderBytes]byte
	if _, err := io.ReadFull(in, header[:]); err != nil {
		return 0, 0, err
	}
	size := int(binary.BigEndian.Uint32(header[:4]))
	pages := binary.BigEndian.Uint32(header[4:])
	recordSize := int64(4 + size)
	if size != expectedSize || pages == 0 || (content-chunkHeaderBytes)%recordSize != 0 {
		return 0, 0, errors.New("invalid HA shadow journal header")
	}
	var prior uint32
	var pageBytes [4]byte
	for offset := int64(chunkHeaderBytes); offset < content; offset += recordSize {
		if _, err := io.ReadFull(in, pageBytes[:]); err != nil {
			return 0, 0, err
		}
		page := binary.BigEndian.Uint32(pageBytes[:])
		if page <= prior || page > pages {
			return 0, 0, errors.New("invalid HA shadow journal page")
		}
		if _, err := in.Discard(size); err != nil {
			return 0, 0, err
		}
		latest[page] = pageSource{f, offset + 4}
		prior = page
	}
	var trailer [chunkTailBytes]byte
	if _, err := io.ReadFull(f, trailer[:]); err != nil || !bytes.Equal(trailer[:], hash.Sum(nil)) {
		return 0, 0, errors.New("HA shadow journal checksum mismatch")
	}
	return pages, stat.Size(), nil
}
