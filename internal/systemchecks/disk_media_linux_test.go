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
		{10*time.Millisecond - time.Microsecond, 9 * time.Millisecond, protocol.DiskMediaLatency},
		{10 * time.Millisecond, 9 * time.Millisecond, protocol.DiskMediaHDD},
		{time.Millisecond, 200 * time.Microsecond, protocol.DiskMediaSSD},
		{time.Millisecond + time.Microsecond, 200 * time.Microsecond, protocol.DiskMediaLatency},
	} {
		far := make([]time.Duration, diskMediaFarReads)
		for i := range far {
			far[i] = tc.random
		}
		var adjacent [diskMediaSeqSegments][]time.Duration
		for segment := range adjacent {
			adjacent[segment] = make([]time.Duration, diskMediaSeqReads)
			for i := range adjacent[segment] {
				adjacent[segment][i] = tc.adjacent + time.Duration(2-segment)*10*time.Millisecond
			}
		}
		got := diskMediaResult("vda", time.Now(), far, adjacent)
		if got.SeqMedianUS == nil || *got.SeqMedianUS != float64(tc.adjacent/time.Microsecond) {
			t.Fatalf("minimum segment median: %+v, want %v", got, tc.adjacent)
		}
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
		far, adjacent := diskMediaOffsets(blocks)
		if len(far) != diskMediaFarReads {
			t.Fatalf("got %d random offsets", len(far))
		}
		check := func(offset int64) {
			t.Helper()
			if offset < 0 || offset >= blocks*blockio.Alignment || offset%blockio.Alignment != 0 {
				t.Fatalf("offset %d out of range for %d blocks", offset, blocks)
			}
		}
		for _, offset := range far {
			check(offset)
		}
		starts := make(map[int64]bool)
		for i, segment := range adjacent {
			wantReads := 0
			if int64(i) < blocks-min(diskMediaSeqReads, blocks)+1 {
				wantReads = min(diskMediaSeqReads, int(blocks))
			}
			if len(segment) != wantReads {
				t.Fatalf("segment %d has %d reads, want %d", i, len(segment), wantReads)
			}
			if len(segment) == 0 {
				continue
			}
			if starts[segment[0]] {
				t.Fatalf("repeated adjacent start %d", segment[0])
			}
			starts[segment[0]] = true
			for j, offset := range segment {
				check(offset)
				if j > 0 && offset-segment[j-1] != blockio.Alignment {
					t.Fatalf("sequence is not adjacent: %v", segment)
				}
			}
		}
	}
}
