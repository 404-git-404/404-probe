package server

import (
	"404-probe/internal/protocol"
	"404-probe/internal/storage"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeviceScoresRefreshAfterNetworkRollups(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	cfg := qualityServerConfig(t, a, s, id, token)
	target := *userLane(t, cfg, "telecom", "ipv4", "tcp").TargetID
	now := a.now()
	sample := userTCPSample(t, cfg, "telecom", 1, now.Add(-time.Second), 12, "success")
	batch := protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: "session", Samples: []protocol.QualitySample{sample}}
	if resp := postAgentUpgrade(t, a, token, "/api/v1/agent/network-quality", batch); resp.Code != 200 {
		a.Shutdown()
		t.Fatal(resp.Code, resp.Body)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.CleanupLoop()
	}()
	defer func() {
		a.Shutdown()
		<-done
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for a.deviceScores.Load() == nil {
		select {
		case <-ctx.Done():
			t.Fatal("startup score refresh did not publish")
		case <-tick.C:
		}
	}
	history, err := s.QualityHistoryRollup(ctx, id, target, "1week", now)
	if err != nil || len(history.Groups) != 1 || history.Groups[0].Window.Count != 1 {
		t.Fatalf("score refresh ran before the startup rollup: groups=%d err=%v", len(history.Groups), err)
	}
}

func TestS1RollupHTTPAuthViewsAndQueryContract(t *testing.T) {
	a, s, id, token := testApp(t)
	defer s.Close()
	defer a.Shutdown()
	cfg := qualityServerConfig(t, a, s, id, token)
	targetID := *userLane(t, cfg, "telecom", "ipv4", "tcp").TargetID
	at := a.now().Add(-time.Second)
	sample := userTCPSample(t, cfg, "telecom", 1, at, 10.13, "success")
	if w := postAgentUpgrade(t, a, token, "/api/v1/agent/network-quality", protocol.QualityBatch{Version: 2, Epoch: "1", SessionID: "session", Samples: []protocol.QualitySample{sample}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := s.RefreshNetworkFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := webAgentPathPrefix + id + "/network-quality/v3/history?target_id=" + targetID
	for _, view := range []string{"1day", "1week", "1mo"} {
		w := qualityWebRequest(t, a, http.MethodGet, path+"&view="+view, "")
		if w.Code != 200 {
			t.Fatal(view, w.Code, w.Body.String())
		}
		var h storage.QualityHistoryRollup
		if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil {
			t.Fatal(err)
		}
		if h.View != view || h.GridMS != .25 || h.PercentileMaxErrorMS != .125 || len(h.Groups) != 1 || h.Groups[0].Window.Count != 1 {
			t.Fatal(view, w.Body.String())
		}
	}
	for _, suffix := range []string{"", "&view=bad", "&view=1day&view=1week", "&view=1day&extra=x"} {
		w := qualityWebRequest(t, a, http.MethodGet, path+suffix, "")
		if w.Code != 400 {
			t.Fatal("query accepted", suffix, w.Code)
		}
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path+"&view=1day", nil))
	if w.Code == 200 {
		t.Fatal("unauthenticated history")
	}
}

func TestMaintainNetworkFleetRollupsCatchupErrorAndScoreCadence(t *testing.T) {
	t.Run("unfinished_retries_quickly_before_scores", func(t *testing.T) {
		a, s, _, _ := testApp(t)
		defer s.Close()
		var calls atomic.Int32
		a.fleetRollupRetry = 10 * time.Millisecond
		a.fleetRollupInterval = 5 * time.Second
		a.fleetRollupHook = func(_ context.Context, _ time.Duration) (int, bool, error) {
			n := calls.Add(1)
			if n < 3 {
				if a.deviceScores.Load() != nil {
					t.Error("device scores ran before catch-up finished")
				}
				return 1, true, nil
			}
			return 1, false, nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.CleanupLoop()
		}()
		defer func() {
			a.Shutdown()
			<-done
		}()
		deadline := time.Now().Add(2 * time.Second)
		for a.deviceScores.Load() == nil || calls.Load() < 3 {
			if time.Now().After(deadline) {
				t.Fatalf("catch-up did not finish promptly: calls=%d scores=%v", calls.Load(), a.deviceScores.Load() != nil)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := calls.Load(); got != 3 {
			t.Fatalf("unexpected extra passes after catch-up: calls=%d", got)
		}
	})

	t.Run("error_does_not_tight_retry", func(t *testing.T) {
		a, s, _, _ := testApp(t)
		defer s.Close()
		var calls atomic.Int32
		a.fleetRollupRetry = 10 * time.Millisecond
		a.fleetRollupInterval = 5 * time.Second
		a.fleetRollupHook = func(_ context.Context, _ time.Duration) (int, bool, error) {
			calls.Add(1)
			return 0, true, errors.New("simulated storage error")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.CleanupLoop()
		}()
		defer func() {
			a.Shutdown()
			<-done
		}()
		time.Sleep(120 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("errored rollup retried tightly: calls=%d, want 1", got)
		}
	})

	t.Run("scores_refresh_about_every_10m", func(t *testing.T) {
		base := time.Date(2026, 11, 22, 12, 0, 20, 0, time.UTC)
		if !shouldRefreshDeviceScores(time.Time{}, base) {
			t.Fatal("startup must refresh scores")
		}
		if shouldRefreshDeviceScores(base, base.Add(5*time.Minute)) {
			t.Fatal("5m tick must not refresh scores")
		}
		if !shouldRefreshDeviceScores(base, base.Add(9*time.Minute+50*time.Second)) {
			t.Fatal("10m tick with slight jitter must refresh scores")
		}
		a, s, _, _ := testApp(t)
		defer s.Close()
		var clock atomic.Int64
		clock.Store(base.UnixNano())
		a.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
		a.fleetRollupInterval = 10 * time.Millisecond
		var passes atomic.Int32
		a.fleetRollupHook = func(_ context.Context, _ time.Duration) (int, bool, error) {
			passes.Add(1)
			return 0, false, nil
		}
		refreshCh := make(chan struct{}, 8)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.maintainNetworkFleetRollups(refreshCh)
		}()
		defer func() {
			a.Shutdown()
			<-done
		}()
		select {
		case <-refreshCh:
		case <-time.After(time.Second):
			t.Fatal("missing startup score trigger")
		}
		clock.Store(base.Add(5 * time.Minute).UnixNano())
		p0 := passes.Load()
		for passes.Load() < p0+2 {
			time.Sleep(5 * time.Millisecond)
		}
		select {
		case <-refreshCh:
			t.Fatal("score refreshed at 5 minutes")
		default:
		}
		clock.Store(base.Add(10 * time.Minute).UnixNano())
		select {
		case <-refreshCh:
		case <-time.After(time.Second):
			t.Fatal("missing 10-minute score trigger")
		}
	})
}
