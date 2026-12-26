package server

// Opt-in measurement: a browser near a panel program against the same browser
// going to a far Server directly. PANEL_SPEED=1 runs it; it needs the browser
// of the front-end tests (M02_PLAYWRIGHT, M02_CHROMIUM). Both ways use HTTP/2
// over TLS, as through Cloudflare, with 75 ms added each way to what crosses.

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/buildinfo"
	"404-probe/internal/panelproto"
	"404-probe/internal/storage"
)

const panelSpeedDelay = 75 * time.Millisecond

// delayLink forwards TCP and delivers every byte delay after it arrived.
func delayLink(t *testing.T, listener net.Listener, target string) {
	pipe := func(from, to net.Conn) {
		type chunk struct {
			data []byte
			due  time.Time
		}
		queue := make(chan chunk, 4096)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for c := range queue {
				time.Sleep(time.Until(c.due))
				if _, err := to.Write(c.data); err != nil {
					break
				}
			}
			for range queue {
			}
		}()
		buffer := make([]byte, 64<<10)
		for {
			n, err := from.Read(buffer)
			if n > 0 {
				queue <- chunk{bytes.Clone(buffer[:n]), time.Now().Add(panelSpeedDelay)}
			}
			if err != nil {
				break
			}
		}
		close(queue)
		<-done
		_ = from.Close()
		_ = to.Close()
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			go pipe(client, server)
			go pipe(server, client)
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
}

func listen(t *testing.T) net.Listener {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func TestPanelSpeed(t *testing.T) {
	if os.Getenv("PANEL_SPEED") != "1" {
		t.Skip("opt-in measurement")
	}
	const devices = 30
	dir := t.TempDir()
	binary := filepath.Join(dir, "404-probe-server")
	if out, err := exec.Command("go", "build", "-o", binary, "404-probe/cmd/server").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	raw, err := exec.Command(binary, "version", "--json").Output()
	if err != nil {
		t.Fatal(err)
	}
	var build buildinfo.Info
	if err := json.Unmarshal(raw, &build); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "speed.db")
	s, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := func() panelproto.Key {
		k := make(panelproto.Key, 32)
		_, _ = rand.Read(k)
		return k
	}
	direct, across, program := listen(t), listen(t), listen(t)
	programAddress := program.Addr().String()
	_ = program.Close()
	front := httptest.NewUnstartedServer(&httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", programAddress, pr.In.Host
	}})
	front.EnableHTTP2 = true
	front.StartTLS()
	defer front.Close()

	config := panelproto.Config{Node: "near", Label: "Near", Listen: programAddress, Server: "http://127.0.0.1:1",
		AgentOrigin: "http://" + across.Addr().String(), PanelOrigin: front.URL,
		WorkerKey: key(), PeerKey: key(), SessionKey: key(), StateDir: filepath.Join(dir, "state")}
	a, err := NewApp(s, 30*time.Second, nil,
		WithWebAuthentication(WebAuthenticationConfig{PasswordHash: webTestPasswordHash(t), PublicOrigin: "https://" + direct.Addr().String()}),
		WithPanel(config))
	if err != nil {
		t.Fatal(err)
	}
	a.buildInfo.Version, a.buildInfo.Commit = build.Version, build.Commit
	defer a.Shutdown()

	now := time.Now()
	a.now = func() time.Time { return now }
	ids, tokens := []string{}, map[string]string{}
	for i := 0; i < devices; i++ {
		id := fmt.Sprintf("%032x", i+1)
		token, hash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		ids, tokens[id] = append(ids, id), token
		if err := s.AddAgent(t.Context(), id, fmt.Sprintf("synthetic-%03d", i), hash, now); err != nil {
			t.Fatal(err)
		}
		report := userReport(id, 1)
		report.CollectedAt = now.UnixMilli()
		if w := postWithHeaders(t, a, token, "/api/v1/report", report, userHeaders); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		configureUserTargets(t, s, id, now.Add(-2*time.Hour), [3]string{"8.8.8.8", "1.1.1.1", "9.9.9.9"}, 443)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		for m := 0; m < 1440; m++ {
			if _, err := tx.Exec(`INSERT INTO minute_metrics(agent_id,bucket,samples,cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,rx_total,tx_total) VALUES(?,?,1,50,50,0,50,1,1,1,100,100,?,?)`,
				id, now.Truncate(time.Minute).Add(time.Duration(m-1440)*time.Minute).UnixMilli(), m*1000, m*2000); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	seedDashboardSoak(t, a, s, ids, tokens, now)
	a.now = time.Now
	a.startDashboardNetworkWarmup()

	handler := a.Handler()
	remote := httptest.NewServer(handler) // what the panel program reaches
	defer remote.Close()
	secure := httptest.NewUnstartedServer(handler) // what the far browser reaches
	secure.EnableHTTP2 = true
	secure.StartTLS()
	defer secure.Close()
	delayLink(t, across, remote.Listener.Addr().String())
	delayLink(t, direct, secure.Listener.Addr().String())

	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	// The installer makes the state directory; the program expects it.
	if err := os.Mkdir(config.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "panel.json")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	panel := exec.Command(binary, "panel", "--config", configPath)
	panel.Stdout, panel.Stderr = logs, logs
	if err := panel.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = panel.Process.Kill()
		_ = panel.Wait()
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		conn, err := net.Dial("tcp", programAddress)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			_ = panel.Process.Kill()
			_ = panel.Wait()
			t.Fatalf("the panel program did not start:\n%s", logs.String())
		}
	}

	// The devices keep reporting, as real ones do.
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for seq := uint64(1000); ; seq++ {
			for _, id := range ids {
				select {
				case <-stop:
					return
				case <-time.After(100 * time.Millisecond):
				}
				report := userReport(id, seq)
				body, _ := json.Marshal(report)
				request := httptest.NewRequest(http.MethodPost, "/api/v1/report", bytes.NewReader(body))
				request.Header.Set("Authorization", "Bearer "+tokens[id])
				request.Header.Set("Content-Type", "application/json")
				for name, value := range userHeaders {
					request.Header.Set(name, value)
				}
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}
		}
	}()
	defer func() { close(stop); <-stopped }()

	directURL, err := url.Parse("https://" + direct.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	script := exec.Command("node", "testdata/panel-speed.cjs")
	script.Env = append(os.Environ(), "DIRECT_URL="+directURL.String(), "PANEL_URL="+front.URL,
		"WORKER_KEY="+panelproto.WorkerKeyText(config.WorkerKey), "SPEED_PASSWORD=test-password")
	out, err := script.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	script.Stderr = script.Stdout
	if err := script.Start(); err != nil {
		t.Fatal(err)
	}
	result, _ := io.ReadAll(out)
	if err := script.Wait(); err != nil {
		t.Fatalf("browser: %v\n%s", err, result)
	}
	t.Logf("devices=%d round_trip_ms=%d\n%s", devices, 2*panelSpeedDelay.Milliseconds(), result)
}
