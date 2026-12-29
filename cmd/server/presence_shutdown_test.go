package main

import "testing"

type stubShutdownAuthority struct {
	serving     bool
	valid       bool
	validAfter  *bool
	pauseCalled int
}

func (s *stubShutdownAuthority) Serving() bool { return s.serving }
func (s *stubShutdownAuthority) Valid() bool   { return s.valid }
func (s *stubShutdownAuthority) PauseServing() error {
	s.pauseCalled++
	s.serving = false
	if s.validAfter != nil {
		s.valid = *s.validAfter
	}
	return nil
}

func TestFinishPresenceOnContextDone(t *testing.T) {
	f := false
	for _, tc := range []struct {
		name       string
		authority  *stubShutdownAuthority
		wantFinish bool
		wantPause  int
	}{
		{name: "standalone server", authority: nil, wantFinish: true, wantPause: 0},
		{name: "active HA primary", authority: &stubShutdownAuthority{serving: true, valid: true}, wantFinish: true, wantPause: 1},
		{name: "HA primary paused for handoff", authority: &stubShutdownAuthority{serving: false, valid: true}, wantFinish: false, wantPause: 1},
		{name: "HA primary already fenced", authority: &stubShutdownAuthority{serving: false, valid: false}, wantFinish: false, wantPause: 1},
		{name: "HA primary fenced during pause", authority: &stubShutdownAuthority{serving: true, valid: true, validAfter: &f}, wantFinish: false, wantPause: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finished := false
			var auth shutdownAuthority
			if tc.authority != nil {
				auth = tc.authority
			}
			finishPresenceOnContextDone(auth, func() { finished = true })
			if finished != tc.wantFinish {
				t.Fatalf("finished=%v want %v", finished, tc.wantFinish)
			}
			if tc.authority != nil && tc.authority.pauseCalled != tc.wantPause {
				t.Fatalf("pauseCalled=%d want %d", tc.authority.pauseCalled, tc.wantPause)
			}
		})
	}
}
