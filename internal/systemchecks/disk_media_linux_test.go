package systemchecks

import (
	"context"
	"testing"
	"time"

	"404-probe/internal/blockio"
	"404-probe/internal/protocol"
)

type blockedMediaReader struct {
	reads   int
	blockAt int
	release <-chan struct{}
}

func (r *blockedMediaReader) ReadAt(buf []byte, _ int64) (int, error) {
	r.reads++
	if r.reads == r.blockAt {
		<-r.release
	}
	return len(buf), nil
}

func (*blockedMediaReader) Close() error { return nil }

func TestDiskMediaDeadlineUsesEnoughPartialReads(t *testing.T) {
	if diskMediaTimeout != 15*time.Second {
		t.Fatal(diskMediaTimeout)
	}
	for _, tc := range []struct {
		blockAt, wantSamples int
		wantStatus           string
	}{
		{3, 0, protocol.DiskMediaUnavailable},
		{diskMediaMinFarReads + diskMediaMinSeqReads, 0, protocol.DiskMediaUnavailable},
		{diskMediaMinFarReads + diskMediaMinSeqReads + 1, diskMediaMinFarReads, protocol.DiskMediaSSD},
	} {
		func() {
			release := make(chan struct{})
			defer close(release)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			got := measureDiskMediaWithReader(ctx, "fake", 1024, time.Now(), func() (diskMediaReader, error) {
				return &blockedMediaReader{blockAt: tc.blockAt, release: release}, nil
			})
			if got.Samples != tc.wantSamples || got.Status != tc.wantStatus || protocol.ValidateDiskMedia([]protocol.DiskMediaProbe{got}) != nil {
				t.Fatalf("blocked at %d: %+v", tc.blockAt, got)
			}
		}()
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
		got := diskMediaResult("vda", time.Now(), samples[:diskMediaFarReads], samples[diskMediaFarReads:])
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
