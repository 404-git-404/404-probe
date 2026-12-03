package systemchecks

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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

func TestDiskMediaDeadlineKeepsCompletedReads(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := time.Now()
	finished := make(chan protocol.DiskMediaProbe, 1)
	go func() {
		finished <- measureDiskMediaWithReader(t.Context(), mediaDevice{"fake", 1024}, started, func(string) (diskMediaReader, error) {
			return &blockedMediaReader{release: release}, nil
		})
	}()
	select {
	case got := <-finished:
		if elapsed := time.Since(started); diskMediaTimeout != 1500*time.Millisecond || elapsed < diskMediaTimeout || got.Samples != 2 || got.MedianUS <= 0 || got.SeqMedianUS != nil {
			t.Fatalf("elapsed=%v probe=%+v", elapsed, got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked read prevented the per-disk deadline from returning")
	}
}

func TestMediaDevicesFiltersPseudoAndVirtualDisks(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"loop0", "ram0", "sr0", "zram0", "dm-0", "vda", "nvme0n1"} {
		path := filepath.Join(dir, name)
		if name != "dm-0" {
			path = filepath.Join(path, "device")
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "size"), []byte("8192\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := mediaDevices(dir)
	if want := []mediaDevice{{"nvme0n1", 1024}, {"vda", 1024}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("devices=%v err=%v, want %v", got, err, want)
	}
}

func TestDiskMediaCacheRefreshAndNewDevice(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	first := []mediaDevice{{"sda", 1024}}
	var calls []string
	measure := func(_ context.Context, d mediaDevice, now time.Time) protocol.DiskMediaProbe {
		calls = append(calls, d.name)
		return diskMediaResult(d.name, now, []time.Duration{800 * time.Microsecond, 1200 * time.Microsecond}, []time.Duration{100 * time.Microsecond, 300 * time.Microsecond})
	}
	ctx := context.Background()
	cache := refreshDiskMedia(ctx, first, nil, now, measure)
	if len(calls) != 1 || cache["sda"].Probe.MedianUS != 1000 || cache["sda"].Probe.Samples != 2 {
		t.Fatalf("first measurement = %+v, calls %v", cache, calls)
	}
	if latency := cache["sda"].Probe.SeqMedianUS; latency == nil || *latency != 200 {
		t.Fatalf("sequential median = %v", latency)
	}
	devices := append(first, mediaDevice{"nvme0n1", 2048})
	cache = refreshDiskMedia(ctx, devices, cache, now.Add(diskMediaInterval-time.Millisecond), measure)
	if len(calls) != 2 || calls[1] != "nvme0n1" || cache["sda"].AttemptedAt != now.UnixMilli() {
		t.Fatalf("cache before refresh = %+v, calls %v", cache, calls)
	}
	cache = refreshDiskMedia(ctx, devices, cache, now.Add(diskMediaInterval), measure)
	if len(calls) != 3 || calls[2] != "sda" || cache["sda"].AttemptedAt != now.Add(diskMediaInterval).UnixMilli() {
		t.Fatalf("cache after refresh = %+v, calls %v", cache, calls)
	}
}

func TestDiskMediaRefreshesLegacyCacheOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(2_000_000_000, 0)
	devices := []mediaDevice{{"sda", 1024}}
	cache := map[string]diskMediaCacheEntry{"sda": {AttemptedAt: now.Add(-time.Minute).UnixMilli()}}
	attempts := 0
	measure := func(_ context.Context, d mediaDevice, now time.Time) protocol.DiskMediaProbe {
		attempts++
		return diskMediaResult(d.name, now, []time.Duration{time.Millisecond}, nil)
	}
	cache = refreshDiskMedia(ctx, devices, cache, now, measure)
	cache = refreshDiskMedia(ctx, devices, cache, now.Add(time.Minute), measure)
	if entry := cache["sda"]; attempts != 1 || entry.Version != diskMediaCacheVersion || entry.Probe.SeqMedianUS != nil {
		t.Fatalf("attempts=%d cache=%+v", attempts, entry)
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
