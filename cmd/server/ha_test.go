package main

import (
	"strings"
	"testing"
)

// A forced takeover always says what it gives up, also when the old primary's
// last renewal makes the copy look current.
func TestForcedTakeoverAlwaysStatesTheLoss(t *testing.T) {
	for _, test := range []struct {
		lag, age int64
		reclaim  bool
		want     []string
	}{
		{0, 3600, false, []string{"副本没有落后", "副本数据截至约 60 分钟前", "也会丢"}},
		{45, 600, false, []string{"最后约 45 秒", "副本数据截至约 10 分钟前"}},
		{-1, 0, false, []string{"副本落后时间未知"}},
		{30, 90, true, []string{"最后约 30 秒"}},
	} {
		got := lossWarning(test.lag, test.age, test.reclaim)
		for _, want := range test.want {
			if !strings.Contains(got, want) {
				t.Fatalf("lossWarning(%d, %d, %v) = %q, missing %q", test.lag, test.age, test.reclaim, got, want)
			}
		}
		if test.reclaim && strings.Contains(got, "副本数据截至") {
			t.Fatalf("restoring this node's own data mentions another primary: %q", got)
		}
	}
	if got := lossWarning(0, 90, true); got != "" {
		t.Fatalf("restoring this node's own data with nothing missing asked anyway: %q", got)
	}
}
