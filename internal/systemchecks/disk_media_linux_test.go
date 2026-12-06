package systemchecks

import (
	"testing"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
)

type blockedMediaReader struct {
	reads   int
	release <-chan struct{}
}

func (r *blockedMediaReader) ReadAt(buf []byte, _ int64) (int, error) {
	r.reads++
	if r.reads == 3 {
		<-r.release
	}
	return len(buf), nil
}

func (*blockedMediaReader) Close() error { return nil }

func TestDiskMediaDeadlineDoesNotClassifyIncompleteReads(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := time.Now()
	finished := make(chan protocol.DiskMediaProbe, 1)
	go func() {
		finished <- measureDiskMediaWithReader(t.Context(), "fake", 1024, started, func() (diskMediaReader, error) {
			return &blockedMediaReader{release: release}, nil
		})
	}()
	select {
	case got := <-finished:
		if elapsed := time.Since(started); elapsed < diskMediaTimeout || got.Samples != 0 || got.Status != protocol.DiskMediaUnavailable {
			t.Fatalf("elapsed=%v probe=%+v", elapsed, got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked read prevented the per-disk deadline from returning")
	}
}

func TestDiskMediaFileSizeAndClassification(t *testing.T) {
	for _, tc := range []struct {
		space uint64
		size  int64
	}{
		{4<<30 - 1, 0}, {4 << 30, 256 << 20}, {20<<30 - 1, 256 << 20}, {20 << 30, 1 << 30},
	} {
		if got := testMediaFileSize(tc.space); got != tc.size {
			t.Errorf("space=%d size=%d want=%d", tc.space, got, tc.size)
		}
	}
	for _, tc := range []struct {
		random, adjacent time.Duration
		status           string
	}{
		{3 * time.Millisecond, 375 * time.Microsecond, protocol.DiskMediaHDD},
		{4 * time.Millisecond, time.Millisecond, protocol.DiskMediaLatency},
		{time.Millisecond, 200 * time.Microsecond, protocol.DiskMediaSSD},
		{time.Millisecond + time.Microsecond, 200 * time.Microsecond, protocol.DiskMediaLatency},
	} {
		samples := make([]time.Duration, diskMediaFarReads+diskMediaSeqReads)
		for i := range samples {
			samples[i] = tc.random
			if i >= diskMediaFarReads {
				samples[i] = tc.adjacent
			}
		}
		got := diskMediaResult("vda", time.Now(), samples)
		if got.Status != tc.status || protocol.ValidateDiskMedia([]protocol.DiskMediaProbe{got}) != nil {
			t.Errorf("probe=%+v want status=%s", got, tc.status)
		}
	}
}

func TestDiskMediaReportsUnmountedWithoutStartingIO(t *testing.T) {
	now := time.Now()
	probe := refreshMediaDevice(t.Context(), mediaDevice{name: "sda"}, protocol.DiskMediaProbe{}, now)
	if probe.Status != protocol.DiskMediaUnmounted || probe.Samples != 0 {
		t.Fatalf("unmounted probe = %+v", probe)
	}
}

func TestDiskMediaOffsetsAlignedAndSequentialReadsStayInDevice(t *testing.T) {
	for _, blocks := range []int64{1, 16, 32, 1024} {
		offsets := diskMediaOffsets(blocks)
		if want := diskMediaFarReads + min(diskMediaSeqReads, int(blocks)); len(offsets) != want {
			t.Fatalf("got %d offsets, want %d", len(offsets), want)
		}
		for i, offset := range offsets {
			if offset < 0 || offset >= blocks*blockio.Alignment || offset%blockio.Alignment != 0 {
				t.Fatalf("offset %d out of range for %d blocks", offset, blocks)
			}
			if i > diskMediaFarReads && offset-offsets[i-1] != blockio.Alignment {
				t.Fatalf("sequential offsets are not adjacent: %v", offsets[diskMediaFarReads:])
			}
		}
	}
}
