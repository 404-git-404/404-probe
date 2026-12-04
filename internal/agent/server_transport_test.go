package agent

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerTransportRecoversWhenHTTP2RequestsStall(t *testing.T) {
	type connectionKey struct{}
	var connections atomic.Int64
	pollStarted, pollDone := make(chan struct{}), make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Error("expected HTTP/2")
		}
		if r.URL.Path == "/poll" {
			close(pollStarted)
			<-r.Context().Done()
			close(pollDone)
			return
		}
		if r.Context().Value(connectionKey{}) == int64(1) && r.URL.Path == "/report" {
			// The HTTP/2 server handles PINGs on this connection independently.
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, connections.Add(1))
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	transport := testServerTransport(server)
	client := &http.Client{Transport: transport, Timeout: 250 * time.Millisecond}
	request := func(client *http.Client, path string) error {
		resp, err := client.Get(server.URL + path)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	for range 3 {
		if err := request(client, "/healthy"); err != nil {
			t.Fatal(err)
		}
	}
	if connections.Load() != 1 {
		t.Fatalf("healthy connection count = %d", connections.Load())
	}
	longPoll := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	go func() { _ = request(longPoll, "/poll") }()
	select {
	case <-pollStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("poll did not start")
	}
	started := time.Now()
	for range 2 {
		if err := request(client, "/report"); err == nil {
			t.Fatal("stalled request unexpectedly succeeded")
		}
	}
	select {
	case <-pollDone:
	case <-time.After(2 * time.Second):
		t.Fatal("connection rebuild did not cancel the long poll")
	}
	if err := request(client, "/report"); err != nil || connections.Load() != 2 || time.Since(started) > 30*time.Second {
		t.Fatalf("report recovery: connections=%d elapsed=%v error=%v", connections.Load(), time.Since(started), err)
	}
	transport.mu.Lock()
	pool := transport.current
	transport.mu.Unlock()
	transport.observe(pool, "GET /report", true, context.DeadlineExceeded)
	transport.observe(pool, "GET /report", true, context.DeadlineExceeded)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.current != pool {
		t.Fatal("transport rebuilt during its cooldown")
	}
}

func testServerTransport(server *httptest.Server) *serverTransport {
	transport := newServerTransport(server.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	transport.newPool = func() *serverConnections {
		pool := newServerConnections()
		pool.transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		pool.transport.HTTP2.SendPingTimeout = 50 * time.Millisecond
		pool.transport.HTTP2.PingTimeout = 50 * time.Millisecond
		return pool
	}
	transport.current = transport.newPool()
	return transport
}

type silentConnection struct {
	net.Conn
	drop *atomic.Bool
}

func (c silentConnection) Write(b []byte) (int, error) {
	if c.drop.Load() {
		return len(b), nil
	}
	return c.Conn.Write(b)
}

type silentFirstListener struct {
	net.Listener
	seen atomic.Bool
	drop atomic.Bool
}

func (l *silentFirstListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil && !l.seen.Swap(true) {
		return silentConnection{Conn: conn, drop: &l.drop}, nil
	}
	return conn, err
}

func TestServerTransportHTTP2PingRecoversFromSilentDrop(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	listener := &silentFirstListener{Listener: server.Listener}
	server.Listener, server.EnableHTTP2 = listener, true
	server.StartTLS()
	defer server.Close()
	client := &http.Client{Transport: testServerTransport(server), Timeout: 2 * time.Second}
	request := func() error {
		resp, err := client.Get(server.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := request(); err != nil {
		t.Fatal(err)
	}
	listener.drop.Store(true)
	started := time.Now()
	_ = request()
	if err := request(); err != nil || time.Since(started) > time.Second {
		t.Fatalf("ping did not recover: elapsed=%v, error=%v", time.Since(started), err)
	}
}
