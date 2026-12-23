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
	// A report carries the lag the standby worked out, and was written age ago.
	report := func(lag int64, age time.Duration) nodeState {
		return nodeState{Role: "standby", Term: 2, Generation: "G", Sequence: 16, Updated: now.Add(-age), Generated: now.Add(-age - time.Duration(lag)*time.Second), LagSeconds: lag}
	}
	for _, tc := range []struct {
		name string
		peer nodeState
		rot  bool
		want string
		lag  int64
	}{
		{"unknown", nodeState{}, false, "unknown", -1},
		{"caught-up", matched, false, "ok", 0},
		{"lagging", report(60, 0), false, "lagging", 60},
		{"lost", report(300, 0), false, "lost", 300},
		{"rotating", report(300, 0), true, "ok", 300},
		// The report's age alone is not lag until it is overdue.
		{"read just after a report", report(3, time.Second), false, "ok", 3},
		{"read just before the next report", report(3, 59*time.Second), false, "ok", 3},
		{"one report missed", report(3, 119*time.Second), false, "ok", 3},
		{"caught up, read a report later", report(0, 2*time.Minute), false, "ok", 0},
		{"reports stopping", report(3, 2*time.Minute+time.Minute), false, "lagging", 63},
		{"silent", report(0, 5*time.Minute), true, "lost", 180},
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

// Data that the primary cannot send is lag, whatever the standby has applied.
func TestDashboardStandbyShowsStalledPrimary(t *testing.T) {
	now := time.Unix(1900000000, 0)
	peer := nodeState{Role: "standby", Term: 2, Generation: "G", Sequence: 17, Updated: now, Generated: now.Add(-time.Hour)}
	for _, tc := range []struct {
		waiting time.Duration
		want    string
		lag     int64
	}{{time.Minute, "ok", 0}, {3 * time.Minute, "lagging", 180}, {10 * time.Minute, "lost", 600}} {
		status := Status{Generation: "G", Uploaded: 17, PendingBytes: 1, Stalled: when(now.Add(-tc.waiting))}
		if v := dashboardStandby("replica", peer, Lease{Term: 2}, status, now); v.Status != tc.want || v.LagSeconds != tc.lag {
			t.Fatalf("waiting %s: got %+v, want %s/%d", tc.waiting, v, tc.want, tc.lag)
		}
	}
}
