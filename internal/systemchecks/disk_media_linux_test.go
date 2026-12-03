package systemchecks

import (
	"context"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestDiskMediaCacheRefreshAndNewDevice(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	first := []mediaDevice{{"sda", 1024}}
	var calls []string
	measure := func(_ context.Context, d mediaDevice, now time.Time) protocol.DiskMediaProbe {
		calls = append(calls, d.name)
		return diskMediaResult(d.name, now, []time.Duration{800 * time.Microsecond, 1200 * time.Microsecond})
	}
	ctx := context.Background()
	cache := refreshDiskMedia(ctx, first, nil, now, measure)
	if len(calls) != 1 || cache["sda"].Probe.MedianUS != 1000 || cache["sda"].Probe.Samples != 2 {
		t.Fatalf("first measurement = %+v, calls %v", cache, calls)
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
