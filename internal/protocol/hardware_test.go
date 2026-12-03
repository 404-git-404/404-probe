package protocol

import (
	"encoding/json"
	"math"
	"testing"
)

func TestDiskMediaSequentialMedianIsOptionalAndPositive(t *testing.T) {
	var probe DiskMediaProbe
	err := json.Unmarshal([]byte(`{"device":"vda","median_us":8000,"samples":64,"measured_at":1700000000000}`), &probe)
	if err != nil || probe.SeqMedianUS != nil || ValidateDiskMedia([]DiskMediaProbe{probe}) != nil {
		t.Fatalf("legacy probe = %+v, err = %v", probe, err)
	}
	for _, invalid := range []float64{0, -1, math.Inf(1), math.NaN()} {
		probe.SeqMedianUS = &invalid
		if ValidateDiskMedia([]DiskMediaProbe{probe}) == nil {
			t.Fatalf("accepted invalid sequential median %v", invalid)
		}
	}
}
