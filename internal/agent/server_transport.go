package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The control worker shares this transport while using a longer client timeout.
type serverTransport struct {
	mu       sync.Mutex
	current  *serverConnections
	lastSwap time.Time
	host     string
	logger   *slog.Logger
	newPool  func() *serverConnections
}

type serverConnections struct {
	transport *http.Transport
	mu        sync.Mutex
	conns     map[*serverConn]struct{}
	closed    bool
	failures  map[string]int
	ctx       context.Context
	cancel    context.CancelFunc
}

type serverConn struct {
	net.Conn
	pool *serverConnections
}

func (c *serverConn) Close() error {
	c.pool.mu.Lock()
	delete(c.pool.conns, c)
	c.pool.mu.Unlock()
	return c.Conn.Close()
}

func newServerConnections() *serverConnections {
	return serverConnectionsWithDNS(nil)
}

func serverConnectionsWithDNS(dns *serverDNS) *serverConnections {
	pool := &serverConnections{
		transport: http.DefaultTransport.(*http.Transport).Clone(),
		conns:     make(map[*serverConn]struct{}),
		failures:  make(map[string]int),
	}
	pool.ctx, pool.cancel = context.WithCancel(context.Background())
	pool.transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second}
	dial := pool.transport.DialContext
	pool.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if dns == nil {
			conn, err = dial(ctx, network, address)
		} else {
			conn, err = dns.dial(ctx, dial, network, address)
		}
		if err != nil {
			return nil, err
		}
		pool.mu.Lock()
		defer pool.mu.Unlock()
		if pool.closed {
			_ = conn.Close()
			return nil, net.ErrClosed
		}
		tracked := &serverConn{Conn: conn, pool: pool}
		pool.conns[tracked] = struct{}{}
		return tracked, nil
	}
	return pool
}

func (p *serverConnections) close() {
	p.cancel()
	p.mu.Lock()
	p.closed = true
	for conn := range p.conns {
		_ = conn.Conn.Close()
	}
	clear(p.conns)
	p.mu.Unlock()
	p.transport.CloseIdleConnections()
}

func newServerTransport(baseURL string, logger *slog.Logger) *serverTransport {
	base, _ := url.Parse(baseURL) // The runner already validated its URL.
	dns := &serverDNS{hosts: make(map[string]*serverDNSHost), lookup: net.DefaultResolver.LookupNetIP}
	newPool := func() *serverConnections { return serverConnectionsWithDNS(dns) }
	return &serverTransport{host: base.Host, current: newPool(), logger: logger, newPool: newPool}
}

func (t *serverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.EqualFold(req.URL.Host, t.host) {
		return http.DefaultTransport.RoundTrip(req)
	}
	t.mu.Lock()
	pool := t.current
	t.mu.Unlock()
	var sent atomic.Bool
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		sent.Store(info.Err == nil)
	}}
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(pool.ctx, cancel)
	finish := func() {
		stop()
		cancel()
	}
	resp, err := pool.transport.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	observed := err
	if err != nil {
		// Client.Timeout can close the legacy Request.Cancel channel before
		// the context timer publishes DeadlineExceeded.
		if deadline, ok := req.Context().Deadline(); ok && !time.Now().Before(deadline) && !errors.Is(req.Context().Err(), context.Canceled) {
			observed = context.DeadlineExceeded
		}
	}
	t.observe(pool, req.Method+" "+req.URL.Path, sent.Load(), observed)
	if err != nil {
		finish()
	} else {
		resp.Body = &serverResponseBody{ReadCloser: resp.Body, finish: finish}
	}
	return resp, err
}

type serverResponseBody struct {
	io.ReadCloser
	finish func()
}

func (b *serverResponseBody) Close() error {
	defer b.finish()
	return b.ReadCloser.Close()
}

func (t *serverTransport) observe(pool *serverConnections, endpoint string, sent bool, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current != pool {
		return
	}
	var timeout net.Error
	if !sent || !errors.As(err, &timeout) || !timeout.Timeout() {
		delete(pool.failures, endpoint)
		return
	}
	pool.failures[endpoint]++
	now := time.Now()
	if pool.failures[endpoint] < 2 || now.Sub(t.lastSwap) < 30*time.Second {
		return
	}
	t.current, t.lastSwap = t.newPool(), now
	pool.close()
	t.logger.Warn("rebuilt Server HTTP transport after consecutive response header timeouts", "endpoint", endpoint)
}
