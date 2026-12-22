package ha

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

const (
	walHeaderBytes   = 32
	frameHeaderBytes = 24
	indexHeaderBytes = 48
)

var errWALContinuity = errors.New("cannot establish SQLite WAL continuity")

// SQLite's checksums and frame boundaries follow the parser in wal-measure.
// Unlike a measurement reader, replication also bounds the scan by the
// committed mxFrame published by SQLite in both WAL-index headers.
type checksum struct{ first, second uint32 }

func (sum checksum) add(order binary.ByteOrder, data []byte) checksum {
	for len(data) >= 8 {
		sum.first += order.Uint32(data[:4]) + sum.second
		sum.second += order.Uint32(data[4:8]) + sum.first
		data = data[8:]
	}
	return sum
}

func checksumAt(order binary.ByteOrder, data []byte) checksum {
	return checksum{order.Uint32(data[:4]), order.Uint32(data[4:8])}
}

type walCursor struct {
	Salt       uint64                 `json:"salt"`
	Frames     uint32                 `json:"frames"`
	Tail       [frameHeaderBytes]byte `json:"tail"`
	Backfilled bool                   `json:"backfilled,omitempty"`
}

type walView struct {
	file          *os.File
	raw           [walHeaderBytes]byte
	order         binary.ByteOrder
	salt          uint64
	pageSize      int
	frames, pages uint32
	sum           checksum
	endSum        checksum
}

func validPageSize(size int) bool {
	return size >= 512 && size <= 65536 && size&(size-1) == 0
}

func openWAL(path string) (view walView, resultErr error) {
	f, err := os.Open(path + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	defer func() {
		if view.file == nil || resultErr != nil {
			_ = f.Close()
		}
	}()
	n, err := f.ReadAt(view.raw[:], 0)
	if n == 0 && errors.Is(err, io.EOF) {
		return view, nil
	}
	if err != nil {
		return view, errors.Join(errWALContinuity, err)
	}
	switch binary.BigEndian.Uint32(view.raw[:4]) {
	case 0x377f0682:
		view.order = binary.LittleEndian
	case 0x377f0683:
		view.order = binary.BigEndian
	default:
		return view, errWALContinuity
	}
	view.pageSize = int(binary.BigEndian.Uint32(view.raw[8:12]))
	view.salt = binary.BigEndian.Uint64(view.raw[16:24])
	view.sum = checksumAt(binary.BigEndian, view.raw[24:])
	if !validPageSize(view.pageSize) || binary.BigEndian.Uint32(view.raw[4:8]) != 3007000 ||
		(checksum{}).add(view.order, view.raw[:24]) != view.sum {
		return view, errWALContinuity
	}

	index, err := os.Open(path + "-shm")
	if err != nil {
		return view, errors.Join(errWALContinuity, err)
	}
	defer index.Close()
	var raw [2 * indexHeaderBytes]byte
	if _, err := index.ReadAt(raw[:], 0); err != nil {
		return view, errors.Join(errWALContinuity, err)
	}
	first := [indexHeaderBytes]byte(raw[:indexHeaderBytes])
	order := binary.NativeEndian
	if first != [indexHeaderBytes]byte(raw[indexHeaderBytes:]) || first[12] != 1 ||
		order.Uint32(first[:4]) != 3007000 ||
		(checksum{}).add(order, first[:40]) != checksumAt(order, first[40:]) {
		return view, errWALContinuity
	}
	view.frames = order.Uint32(first[16:20])
	if view.frames != 0 {
		indexSize := int(order.Uint16(first[14:16]))
		if indexSize == 1 {
			indexSize = 65536
		}
		if indexSize != view.pageSize || binary.BigEndian.Uint64(first[32:40]) != view.salt {
			return view, errWALContinuity
		}
	}
	view.pages = order.Uint32(first[20:24])
	view.endSum = checksumAt(order, first[24:32])
	view.file = f
	return view, nil
}

func (v walView) close() {
	if v.file != nil {
		_ = v.file.Close()
	}
}

func (v walView) frameOffset(frame uint32) int64 {
	return walHeaderBytes + int64(frame-1)*int64(frameHeaderBytes+v.pageSize)
}

func (v walView) unchanged() bool {
	if v.file == nil {
		return true
	}
	var current [walHeaderBytes]byte
	_, err := v.file.ReadAt(current[:], 0)
	return err == nil && current == v.raw
}

// scan returns the latest frame offset for each page in the committed range.
// It retains offsets instead of allocating enough memory for all WAL pages.
func (v walView) scan(start walCursor) (walCursor, map[uint32]int64, error) {
	sum := v.sum
	if start.Frames != 0 && start.Salt != v.salt {
		// A busy TRUNCATE can still backfill every committed frame. When
		// the reader releases its lock, SQLite may start a new WAL cycle.
		if !start.Backfilled || v.file == nil || uint32(v.salt>>32) != uint32(start.Salt>>32)+1 {
			return walCursor{}, nil, errWALContinuity
		}
		if v.frames == 0 {
			return start, nil, nil
		}
		start = walCursor{}
	}
	if start.Frames != 0 {
		var tail [frameHeaderBytes]byte
		if start.Salt != v.salt || start.Frames > v.frames || v.file == nil {
			return walCursor{}, nil, errWALContinuity
		}
		if _, err := v.file.ReadAt(tail[:], v.frameOffset(start.Frames)); err != nil || tail != start.Tail {
			return walCursor{}, nil, errWALContinuity
		}
		sum = checksumAt(binary.BigEndian, tail[16:])
	}
	if start.Frames == v.frames {
		if start.Frames != 0 && sum != v.endSum {
			return walCursor{}, nil, errWALContinuity
		}
		return start, nil, nil
	}
	pages := make(map[uint32]int64)
	frameSize := frameHeaderBytes + v.pageSize
	buf := make([]byte, (256<<10)/frameSize*frameSize)
	tail := start.Tail
	for frame := uint64(start.Frames) + 1; frame <= uint64(v.frames); {
		count := min(uint64(len(buf)/frameSize), uint64(v.frames)-frame+1)
		offset := v.frameOffset(uint32(frame))
		if _, err := v.file.ReadAt(buf[:int(count)*frameSize], offset); err != nil {
			return walCursor{}, nil, errors.Join(errWALContinuity, err)
		}
		for i := 0; i < int(count); i++ {
			data := buf[i*frameSize : (i+1)*frameSize]
			page := binary.BigEndian.Uint32(data[:4])
			sum = sum.add(v.order, data[:8]).add(v.order, data[frameHeaderBytes:])
			if page == 0 || binary.BigEndian.Uint64(data[8:16]) != v.salt || sum != checksumAt(binary.BigEndian, data[16:24]) {
				return walCursor{}, nil, errWALContinuity
			}
			pages[page] = offset + int64(i*frameSize) + frameHeaderBytes
			tail = [frameHeaderBytes]byte(data[:frameHeaderBytes])
		}
		frame += count
	}
	if v.pages == 0 || binary.BigEndian.Uint32(tail[4:8]) != v.pages || sum != v.endSum || !v.unchanged() {
		return walCursor{}, nil, errWALContinuity
	}
	for page := range pages {
		if page > v.pages {
			delete(pages, page)
		}
	}
	return walCursor{Salt: v.salt, Frames: v.frames, Tail: tail}, pages, nil
}
