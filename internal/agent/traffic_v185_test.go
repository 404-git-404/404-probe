package agent

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"404-probe/internal/protocol"
)

func TestTrafficV185AgentReportCompatibility(t *testing.T) {
	caps := protocol.ReportCapabilities{TrafficV185: true, OutboundGraph: true, NetworkQuality: true, RootInventory: true}
	checks := protocol.SystemCheckSettings{}
	quality := protocol.QualityConfig{Version: 2}
	revs := protocol.ReportRevs{
		Caps: protocol.ReportBlockRev(caps), Checks: protocol.ReportBlockRev(checks), Quality: protocol.ReportBlockRev(quality),
	}
	replies := []struct {
		caps       *protocol.ReportCapabilities
		checks     *protocol.SystemCheckSettings
		quality    *protocol.QualityConfig
		revs       *protocol.ReportRevs
		compressed bool
		known      protocol.ReportRevs
	}{
		// An old Server ignores the offer.
		{caps: &protocol.ReportCapabilities{OutboundGraph: true}},
		{caps: &protocol.ReportCapabilities{OutboundGraph: true}},
		// Then a current Server provides the initial blocks.
		{caps: &caps, checks: &checks, quality: &quality, revs: &revs},
		{revs: &revs, compressed: true, known: revs},
		{caps: &caps, checks: &checks, quality: &quality, revs: &revs},
	}
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		tc := replies[calls]
		calls++
		if req.Header.Get(protocol.KnownRevsHeader) != tc.known.Header() {
			t.Errorf("request %d: known=%q", calls, req.Header.Get(protocol.KnownRevsHeader))
		}
		var body io.Reader = req.Body
		if tc.compressed {
			if req.Header.Get("Content-Encoding") != "gzip" ||
				req.Header.Get(protocol.FeaturesHeader) == "" || req.Header.Get(protocol.QualityTCPLossHeader) != "" {
				t.Errorf("request %d not compressed/packed", calls)
			}
			z, err := gzip.NewReader(req.Body)
			if err != nil {
				return nil, err
			}
			defer z.Close()
			body = z
		} else if req.Header.Get("Content-Encoding") != "" || req.Header.Get(protocol.FeaturesHeader) != "" ||
			req.Header.Get(protocol.QualityTCPLossHeader) != protocol.QualityTCPLossSemantics {
			t.Errorf("request %d not legacy-compatible", calls)
		}
		var report protocol.Report
		d := json.NewDecoder(body)
		d.DisallowUnknownFields()
		if err := d.Decode(&report); err != nil {
			t.Errorf("request report rejected by old decoder: %v", err)
		}
		response := httptest.NewRecorder()
		_ = json.NewEncoder(response).Encode(struct {
			Accepted bool                          `json:"accepted"`
			Caps     *protocol.ReportCapabilities  `json:"capabilities,omitempty"`
			Checks   *protocol.SystemCheckSettings `json:"system_check_settings,omitempty"`
			Quality  *protocol.QualityConfig       `json:"network_quality,omitempty"`
			Revs     *protocol.ReportRevs          `json:"revs,omitempty"`
		}{true, tc.caps, tc.checks, tc.quality, tc.revs})
		return response.Result(), nil
	})}
	r := &Runner{config: Config{ServerURL: "http://example.test"}, client: client}
	for i := range replies {
		if i == 4 {
			r.resetReportTraffic()
		}
		got, err := r.post(t.Context(), protocol.Report{}, false)
		if err != nil || !got.Accepted || !r.outboundGraphSupported.Load() {
			t.Fatalf("response %d: %+v, %v", i, got, err)
		}
		if i >= 2 && (!got.Capabilities.TrafficV185 || !got.Capabilities.RootInventory || got.NetworkQuality == nil || got.SystemCheckSettings == nil) {
			t.Fatalf("response %d lost replayed blocks: %+v", i, got)
		}
	}
}

func TestTrafficV185RevMismatchForcesRefresh(t *testing.T) {
	var cache reportReplyCache
	caps := protocol.ReportCapabilities{TrafficV185: true, OutboundGraph: true}
	known := protocol.ReportRevs{Caps: "1111111111111111", Quality: "3333333333333333", Checks: "4444444444444444"}
	full := protocol.ReportResponse{Accepted: true, Revs: &known, NetworkQuality: &protocol.QualityConfig{}, SystemCheckSettings: &protocol.SystemCheckSettings{}}
	cache.resolve(&full, &caps)

	mismatch := protocol.ReportResponse{Accepted: true, Revs: &protocol.ReportRevs{Caps: "2222222222222222", Quality: known.Quality}}
	cache.resolve(&mismatch, nil)
	if cache.revs.Caps != "" || cache.revs.Quality != known.Quality || cache.revs.Checks != "" ||
		!mismatch.Capabilities.OutboundGraph || mismatch.NetworkQuality == nil || mismatch.SystemCheckSettings != nil {
		t.Fatalf("rev recovery: cache=%+v response=%+v", cache, mismatch)
	}
}

func TestTrafficV185ClaimLoopPendingFallbackAndLegacy(t *testing.T) {
	for lane := range claimLaneCount {
		t.Run([]string{"jobs", "upgrade", "removal", "country"}[lane], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r := &Runner{config: Config{JobInterval: 10 * time.Second}}
				r.trafficV185.Store(true)
				var claims int
				go r.runClaimLoop(ctx, lane, realClaimTimer, func() claimOutcome {
					claims++
					if claims == 1 {
						return claimFinished
					}
					return claimIdle
				})
				synctest.Wait()
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if claims != 0 {
					t.Fatalf("idle claim before pending: %d", claims)
				}
				pending := protocol.ReportPending{Jobs: lane == jobsLane, Upgrade: lane == upgradeLane,
					Removal: lane == removalLane, CountryLookup: lane == countryLane}
				r.setTrafficMode(true, pending)
				synctest.Wait()
				if claims != 2 {
					t.Fatalf("pending did not wake and drain: %d", claims)
				}
				time.Sleep(5*time.Minute - time.Nanosecond)
				synctest.Wait()
				if claims != 2 {
					t.Fatalf("early fallback: %d", claims)
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				if claims != 3 {
					t.Fatalf("fallback missing: %d", claims)
				}
				r.setTrafficMode(false, protocol.ReportPending{})
				synctest.Wait()
				time.Sleep(10 * time.Second)
				synctest.Wait()
				time.Sleep(20 * time.Second)
				synctest.Wait()
				if claims != 6 {
					t.Fatalf("legacy cadence did not resume: %d", claims)
				}
			})
		})
	}
}

func TestTrafficV185QualityRequestUsesNegotiatedCompression(t *testing.T) {
	var received []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		received = append(received, r.Header.Get("Content-Encoding"), r.Header.Get(protocol.FeaturesHeader))
		if r.Header.Get("Content-Encoding") == "gzip" {
			reader, err := gzip.NewReader(r.Body)
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			data, err := io.ReadAll(reader)
			if err != nil || string(data) != "{}" {
				t.Errorf("gzip request body=%q, %v", data, err)
			}
		}
		w := httptest.NewRecorder()
		w.Write([]byte("{}"))
		return w.Result(), nil
	})}
	r := &Runner{config: Config{ServerURL: "http://example.test"}, client: client}
	var response struct{}
	for _, enabled := range []bool{false, true} {
		r.trafficV185.Store(enabled)
		for _, suffix := range []string{"", "/config"} {
			if err := r.qualityHTTP(t.Context(), "/api/v1/agent/network-quality"+suffix, []byte("{}"), 64, &response); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := strings.Join(received, "|"); got != "||||gzip|tcp||tcp" {
		t.Fatalf("quality encoding/features: %q", got)
	}
}

func TestTrafficV185QualityConfigFallbackAndWorkerRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pulls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/v1/agent/network-quality/config" {
				pulls.Add(1)
			}
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusServiceUnavailable)
			return w.Result(), nil
		})}
		r := &Runner{config: Config{ServerURL: "http://example.test"}, client: client,
			quality: &qualityControl{
				allowed: true,
				wake:    make(chan struct{}, 1),
				probe:   func(context.Context, protocol.QualityTarget) qualityProbeResult { return qualityProbeResult{} },
			}}
		r.trafficV185.Store(true)
		start := func() (context.CancelFunc, <-chan struct{}) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); r.runQualityWorker(ctx) }()
			synctest.Wait()
			return cancel, done
		}
		cancel, done := start()
		if pulls.Load() != 1 {
			t.Fatalf("startup config pulls=%d", pulls.Load())
		}
		time.Sleep(10*time.Minute - time.Nanosecond)
		synctest.Wait()
		if pulls.Load() != 1 {
			t.Fatalf("additional pull before fallback=%d", pulls.Load())
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if pulls.Load() != 2 {
			t.Fatalf("missing 10-minute pull: %d", pulls.Load())
		}
		cancel()
		<-done
		recovered, done := start()
		defer recovered()
		if pulls.Load() != 3 {
			t.Fatalf("missing pull on worker restart: %d", pulls.Load())
		}
		recovered()
		<-done
	})
}

func TestTrafficV185RollbackRetriesUncompressedWithoutOscillation(t *testing.T) {
	caps := protocol.ReportCapabilities{TrafficV185: true, OutboundGraph: true, NetworkQuality: true}
	revs := protocol.ReportRevs{Caps: protocol.ReportBlockRev(caps)}
	for _, rejectStatus := range []int{http.StatusBadRequest, http.StatusUnsupportedMediaType} {
		t.Run(http.StatusText(rejectStatus), func(t *testing.T) {
			var calls int
			var acceptedSeqs []uint64
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				w := httptest.NewRecorder()
				switch calls {
				case 1:
					// Initial report to v1.8.5 Server negotiates traffic_v185.
					if req.Header.Get("Content-Encoding") != "" || req.Header.Get(protocol.KnownRevsHeader) != "" || req.Header.Get(protocol.FeaturesHeader) != "" {
						t.Errorf("call 1 must be legacy-compatible: %v", req.Header)
					}
					var report protocol.Report
					if err := json.NewDecoder(req.Body).Decode(&report); err != nil {
						t.Errorf("call 1 decode: %v", err)
					}
					acceptedSeqs = append(acceptedSeqs, report.Sequence)
					_ = json.NewEncoder(w).Encode(protocol.ReportResponse{Accepted: true, Capabilities: caps, Revs: &revs})
				case 2:
					// Server rolled back to v1.8.4 rejects compressed report with 400 or 415.
					if req.Header.Get("Content-Encoding") != "gzip" || req.Header.Get(protocol.FeaturesHeader) == "" || req.Header.Get(protocol.KnownRevsHeader) == "" {
						t.Errorf("call 2 expected negotiated compressed report: %v", req.Header)
					}
					w.WriteHeader(rejectStatus)
				case 3, 4:
					// Immediate retry of call 2 (call 3) and subsequent report (call 4) must stay in legacy mode.
					if req.Header.Get("Content-Encoding") != "" || req.Header.Get(protocol.KnownRevsHeader) != "" ||
						req.Header.Get(protocol.FeaturesHeader) != "" || req.Header.Get(protocol.ClaimTypesHeader) != "" ||
						req.Header.Get(protocol.QualityTCPLossHeader) != protocol.QualityTCPLossSemantics {
						t.Errorf("call %d expected legacy format after rollback: %v", calls, req.Header)
					}
					var report protocol.Report
					d := json.NewDecoder(req.Body)
					d.DisallowUnknownFields()
					if err := d.Decode(&report); err != nil {
						t.Errorf("call %d rejected by strict v1.8.4 decoder: %v", calls, err)
					}
					acceptedSeqs = append(acceptedSeqs, report.Sequence)
					_ = json.NewEncoder(w).Encode(protocol.ReportResponse{
						Accepted:     true,
						Capabilities: protocol.ReportCapabilities{OutboundGraph: true, NetworkQuality: true},
					})
				default:
					t.Errorf("unexpected call %d", calls)
				}
				return w.Result(), nil
			})}
			runner, err := newRunner(Config{
				ServerURL: "http://example.test", AgentID: "agent-rollback", Token: "token",
				Interval: time.Second, Timeout: time.Second, AllowInsecureHTTP: true, StatePath: filepath.Join(t.TempDir(), "state"),
			}, nil, NewProbeExecutor())
			if err != nil {
				t.Fatal(err)
			}
			runner.client = client
			runner.collector = reportCollectorFunc(staticReportCollector)
			var seq uint64
			for i := 1; i <= 3; i++ {
				accepted, err := runner.sendReport(t.Context(), &seq)
				if err != nil || !accepted {
					t.Fatalf("report %d: accepted=%t err=%v", i, accepted, err)
				}
			}
			if calls != 4 {
				t.Fatalf("calls=%d want 4 (negotiate + rejected gzip + immediate retry + steady legacy)", calls)
			}
			if len(acceptedSeqs) != 3 || acceptedSeqs[0] != 1 || acceptedSeqs[1] != 2 || acceptedSeqs[2] != 3 {
				t.Fatalf("lost or duplicated report across rollback: seqs=%v", acceptedSeqs)
			}
			if runner.trafficV185.Load() || runner.reportReply.supported() {
				t.Fatalf("traffic_v185 should remain disabled after rollback")
			}
		})
	}
}
