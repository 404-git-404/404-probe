package ha

import (
	"testing"
	"time"
)

func TestDashboardStandbyStates(t *testing.T) {
	now := time.Unix(1900000000, 0)
	lease := Lease{Term: 2, Version: "v1.9.0"}
	status := Status{Generation: "G", Uploaded: 17}
	matched := nodeState{Role: "standby", Term: 2, Generation: "G", Sequence: 17, Version: "v1.9.0", Generated: now.Add(-time.Hour), Updated: now.Add(-time.Second)}
	for _, tc := range []struct {
		name string
		peer nodeState
		rot  bool
		want string
		lag  int64
	}{
		{"unknown", nodeState{}, false, "unknown", -1},
		{"caught-up", matched, false, "ok", 0},
		{"lagging", nodeState{Role: "standby", Updated: now, Generated: now.Add(-time.Minute)}, false, "lagging", 60},
		{"lost", nodeState{Role: "standby", Updated: now, Generated: now.Add(-5 * time.Minute)}, false, "lost", 300},
		{"rotating", nodeState{Role: "standby", Updated: now, Generated: now.Add(-5 * time.Minute)}, true, "ok", 300},
		{"stale", nodeState{Role: "standby", Updated: now.Add(-5 * time.Minute), Generated: now.Add(-5 * time.Minute)}, true, "lost", 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status.Rotating = tc.rot
			v := dashboardStandby("replica", tc.peer, lease, status, now)
			if v.Status != tc.want || v.LagSeconds != tc.lag {
				t.Fatalf("got %+v, want %s/%d", v, tc.want, tc.lag)
			}
			if tc.name == "caught-up" && (v.LastSyncAt == nil || !v.LastSyncAt.Equal(matched.Updated)) {
				t.Fatal("caught-up sync time should be the status update")
			}
		})
	}
}
