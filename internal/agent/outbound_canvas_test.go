package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestCanvasConnectionRates(t *testing.T) {
	responses := []string{
		`{"connections":[{"id":"one","upload":10,"download":40,"chains":["Exit","Auto","Proxy"]},{"id":"two","upload":20,"download":40,"chains":["Exit","Auto"]},{"id":"reset","upload":18446744073709551615,"download":20,"chains":["Fallback","Proxy"]}]}`,
		`{"connections":[{"id":"one","upload":30,"download":140,"chains":["Exit","Auto","Proxy"]},{"id":"two","upload":60,"download":120,"chains":["Exit","Auto"]},{"id":"reset","upload":1,"download":30,"chains":["Fallback","Proxy"]},{"id":"new","upload":900,"download":900,"chains":["Exit","Proxy"]}]}`,
		`{"connections":[]}`,
		`{"connections":[{"id":"one","upload":3000,"download":4000,"chains":["Exit","Auto","Proxy"]}]}`,
	}
	var request atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/connections" {
			t.Errorf("unexpected Clash request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, responses[request.Add(1)-1])
	}))
	defer server.Close()
	client := clashClient{endpoint: server.URL, client: server.Client()}
	at := time.Now()
	sampler := outboundTrafficSampler{}
	want := [][]protocol.OutboundEdge{
		{},
		{{From: "Auto", To: "Exit", UpBPS: 30, DownBPS: 90}, {From: "Proxy", To: "Auto", UpBPS: 10, DownBPS: 50}, {From: "Proxy", To: "Fallback", DownBPS: 5}},
		{},
		{},
	}
	for i := range responses {
		connections, err := client.connections(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := sampler.sample(at.Add(time.Duration(i)*2*time.Second), connections); !slices.Equal(got, want[i]) {
			t.Fatalf("sample %d = %+v, expected %+v", i, got, want[i])
		}
	}
}

func TestCanvasTrafficKeeps512BusiestEdges(t *testing.T) {
	connections := make([]clashConnection, 530)
	for i := range connections {
		tag := fmt.Sprintf("node-%03d", i)
		connections[i] = clashConnection{ID: tag, Chains: []string{tag, "Proxy"}}
	}
	at := time.Now()
	sampler := outboundTrafficSampler{}
	sampler.sample(at, connections)
	for i := range connections {
		connections[i].Upload = uint64(i + 1)
	}
	// This edge's combined rate overflows uint64. It still ranks first.
	connections[0].Upload, connections[0].Download = math.MaxUint64, math.MaxUint64
	got := sampler.sample(at.Add(time.Second), connections)
	if len(got) != 512 || got[0].To != "node-000" || got[1].To != "node-529" || got[511].To != "node-019" {
		t.Fatalf("cap ordered incorrectly: length %d, first/last %+v %+v", len(got), got[0], got[len(got)-1])
	}
}

func TestCanvasDelayLimitsConcurrencyAndReportsPerNode(t *testing.T) {
	var concurrent, peak atomic.Int32
	firstWave := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("url") != "https://cp.cloudflare.com/generate_204" || q.Get("timeout") != "5000" || len(q) != 2 {
			t.Errorf("unexpected test parameters: %s", r.URL.RawQuery)
		}
		count := concurrent.Add(1)
		defer concurrent.Add(-1)
		for old := peak.Load(); count > old && !peak.CompareAndSwap(old, count); old = peak.Load() {
		}
		if count == 8 {
			select {
			case <-firstWave:
			default:
				close(firstWave)
			}
		}
		<-release
		switch r.URL.EscapedPath() {
		case "/proxies/timeout/delay":
			w.WriteHeader(http.StatusGatewayTimeout)
		case "/proxies/failed/delay":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/proxies/unauthorized/delay":
			w.WriteHeader(http.StatusUnauthorized)
		case "/proxies/wait/delay":
			time.Sleep(20 * time.Millisecond)
			_, _ = io.WriteString(w, `{"delay":20}`)
		case "/proxies/group%2Fnew%3F/delay":
			_, _ = io.WriteString(w, `{"delay":18}`)
		default:
			_, _ = io.WriteString(w, `{"delay":44}`)
		}
	}))
	defer server.Close()
	names := []string{"group/new?", "timeout", "failed"}
	for i := len(names); i < 24; i++ {
		names = append(names, fmt.Sprintf("node%d", i))
	}
	client := clashClient{endpoint: server.URL, client: server.Client()}
	done := make(chan protocol.OutboundDelayReport, 1)
	go func() {
		done <- client.measureOutboundDelay(t.Context(), protocol.OutboundDelayTask{ID: "batch", Names: names})
	}()
	select {
	case <-firstWave:
	case <-time.After(3 * time.Second):
		t.Error("did not start eight concurrent requests")
	}
	close(release)
	report := <-done
	if peak.Load() != 8 || report.Unavailable || len(report.Results) != len(names) {
		t.Fatalf("peak %d, unexpected result %+v", peak.Load(), report)
	}
	body, _ := json.Marshal(report.Results[:3])
	const want = `[{"name":"group/new?","delay_ms":18,"error":null},{"name":"timeout","delay_ms":null,"error":"timeout"},{"name":"failed","delay_ms":null,"error":"failed"}]`
	if string(body) != want {
		t.Fatalf("delay result %s, expected %s", body, want)
	}
	failed := client.measureOutboundDelay(t.Context(), protocol.OutboundDelayTask{ID: "all-failed", Names: []string{"failed"}})
	if failed.Unavailable || len(failed.Results) != 1 || failed.Results[0].Error == nil || *failed.Results[0].Error != "failed" {
		t.Fatalf("Clash 503 should be a failed node: %+v", failed)
	}
	unauthorized := client.measureOutboundDelay(t.Context(), protocol.OutboundDelayTask{ID: "no-clash", Names: []string{"unauthorized"}})
	if !unauthorized.Unavailable || len(unauthorized.Results) != 0 {
		t.Fatalf("Clash 401 should fail the batch: %+v", unauthorized)
	}
	reportClient := *client.client
	reportClient.Timeout = time.Millisecond
	client.client = &reportClient
	wait, unavailable := client.outboundDelay(t.Context(), "wait")
	if unavailable || wait.DelayMS == nil || *wait.DelayMS != 20 {
		t.Fatalf("delay used the configurable report timeout: %+v", wait)
	}
}

func TestCanvasObservationRenewalAndExpiry(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_, _ = io.WriteString(w, `{"connections":[]}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client := clashClient{endpoint: server.URL, client: server.Client()}
	renew := make(chan time.Time, 1)
	samples := make(chan protocol.OutboundTrafficSample, 1)
	done := make(chan struct{})
	first := time.Now().Add(time.Second)
	go func() {
		defer close(done)
		client.observeTraffic(ctx, "watch", first, renew, samples, new(atomic.Uint64))
	}()
	select {
	case <-samples:
	case <-ctx.Done():
		t.Fatal("first connections request missing")
	}
	renew <- first.Add(2 * time.Second)
	select {
	case second := <-samples:
		if second.Sequence != 2 || reads.Load() != 2 {
			t.Fatalf("renewed sample %+v, requests %d", second, reads.Load())
		}
	case <-ctx.Done():
		t.Fatal("renewal did not extend observation")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("observation did not end")
	}
	if reads.Load() != 2 || time.Now().Before(first.Add(2*time.Second)) {
		t.Fatalf("observation ended at the wrong deadline with %d reads", reads.Load())
	}
}
