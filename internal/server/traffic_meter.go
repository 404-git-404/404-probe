package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/protocol"
)

type trafficKey struct {
	Route  string `json:"route"`
	Client string `json:"client"`
}

type trafficRow struct {
	trafficKey
	Requests           uint64 `json:"requests"`
	Status2xx          uint64 `json:"status_2xx"`
	Status3xx          uint64 `json:"status_3xx"`
	Status4xx          uint64 `json:"status_4xx"`
	Status5xx          uint64 `json:"status_5xx"`
	RequestHeaderBytes uint64 `json:"request_header_bytes"`
	RequestWireBytes   uint64 `json:"request_body_wire_bytes"`
	RequestBodyBytes   uint64 `json:"request_body_decoded_bytes"`
	ResponseBodyBytes  uint64 `json:"response_body_bytes"`
	TotalBytes         uint64 `json:"total_bytes"`
}

type requestTraffic struct {
	mu         sync.Mutex
	generation atomic.Uint64
	since      time.Time
	rows       map[trafficKey]trafficRow
}

func (m *requestTraffic) reset(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generation.Add(1)
	m.since = now
	m.rows = make(map[trafficKey]trafficRow)
}

func (a *App) handleTrafficDebug(w http.ResponseWriter, _ *http.Request) {
	m := &a.httpTraffic
	m.mu.Lock()
	since := m.since
	rows := make([]trafficRow, 0, len(m.rows))
	for _, row := range m.rows {
		rows = append(rows, row)
	}
	m.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalBytes != rows[j].TotalBytes {
			return rows[i].TotalBytes > rows[j].TotalBytes
		}
		if rows[i].Route != rows[j].Route {
			return rows[i].Route < rows[j].Route
		}
		return rows[i].Client < rows[j].Client
	})
	writeJSON(w, http.StatusOK, struct {
		Since time.Time    `json:"since"`
		Rows  []trafficRow `json:"rows"`
	}{since, rows})
}

func (a *App) handleResetTrafficDebug(w http.ResponseWriter, _ *http.Request) {
	a.httpTraffic.reset(a.now())
	w.WriteHeader(http.StatusNoContent)
}

type trafficBody struct {
	io.ReadCloser
	bytes uint64
}

func (b *trafficBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.bytes += uint64(n)
	return n, err
}

type trafficWriter struct {
	http.ResponseWriter
	status int
	bytes  uint64
	head   bool
}

func (w *trafficWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *trafficWriter) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *trafficWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	if !w.head {
		w.bytes += uint64(n)
	}
	return n, err
}

func (w *trafficWriter) FlushError() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

type trafficContextKey struct{}

type trafficRequest struct {
	agentID string
	decoded *trafficBody
}

func markTrafficAgent(r *http.Request, id string) {
	if sample, ok := r.Context().Value(trafficContextKey{}).(*trafficRequest); ok {
		sample.agentID = id
	}
}

func (a *App) meterRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		generation := a.httpTraffic.generation.Load()
		var headerBytes uint64
		for name, values := range r.Header {
			for _, value := range values {
				headerBytes += uint64(len(name) + len(value))
			}
		}
		if r.Host != "" {
			headerBytes += uint64(len("Host") + len(r.Host))
		}
		sample := new(trafficRequest)
		r = r.WithContext(context.WithValue(r.Context(), trafficContextKey{}, sample))
		var wire trafficBody
		if r.Body != nil && r.Body != http.NoBody {
			wire.ReadCloser = r.Body
			r.Body = &wire
		}
		client := "browser"
		agentRequest := r.URL.Path == "/api/v1/report" || strings.HasPrefix(r.URL.Path, "/api/v1/agent/")
		if agentRequest {
			client = "remote_agent"
			protocol.ExpandFeatures(r.Header)
		}
		writer := &trafficWriter{ResponseWriter: w, head: r.Method == http.MethodHead}
		next.ServeHTTP(writer, r)
		if agentRequest && sample.agentID != "" {
			if local := a.localAgentID.Load(); local != nil && sample.agentID == *local {
				client = "local_agent"
			}
		}
		route := r.Pattern
		if route == "" {
			route = "(unmatched)"
		}
		decoded := wire.bytes
		if sample.decoded != nil {
			decoded = sample.decoded.bytes
		}
		a.httpTraffic.add(generation, trafficKey{route, client}, writer, headerBytes, wire.bytes, decoded)
	})
}

func (m *requestTraffic) add(generation uint64, key trafficKey, w *trafficWriter, headers, wire, decoded uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if generation != m.generation.Load() {
		return
	}
	row := m.rows[key]
	row.trafficKey = key
	row.Requests++
	switch w.status / 100 {
	case 0, 2:
		row.Status2xx++
	case 3:
		row.Status3xx++
	case 4:
		row.Status4xx++
	case 5:
		row.Status5xx++
	}
	row.RequestHeaderBytes += headers
	row.RequestWireBytes += wire
	row.RequestBodyBytes += decoded
	row.ResponseBodyBytes += w.bytes
	row.TotalBytes += headers + wire + w.bytes
	m.rows[key] = row
}

// decodeAgentBody reads gzip through the existing decoded limit before JSON
// parsing, including the gzip checksum. Bound the compressed stream as well.
func decodeAgentBody(w http.ResponseWriter, r *http.Request, limit int64) (int, error) {
	encoding := strings.ToLower(strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ",")))
	switch encoding {
	case "", "identity":
		return 0, nil
	case "gzip":
	default:
		return http.StatusUnsupportedMediaType, nil
	}

	// Allow overhead from a gzip stream of incompressible input.
	compressed := http.MaxBytesReader(transportWriter(w), r.Body, limit+limit/8+1024)
	reader, err := gzip.NewReader(compressed)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return http.StatusRequestEntityTooLarge, err
		}
		return http.StatusBadRequest, err
	}
	defer reader.Close()
	decoded := &trafficBody{ReadCloser: reader}
	if sample, ok := r.Context().Value(trafficContextKey{}).(*trafficRequest); ok {
		sample.decoded = decoded
	}
	body, err := io.ReadAll(http.MaxBytesReader(transportWriter(w), decoded, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return http.StatusRequestEntityTooLarge, err
		}
		return http.StatusBadRequest, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Del("Content-Encoding")
	return 0, nil
}

func transportWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = unwrapper.Unwrap()
	}
}
