package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	webReadBatchLimit      = 40
	webReadBatchWorkers    = 4
	webReadBatchQueryLimit = 8192
	// The browser gives up after ten seconds. Answer while it is still there,
	// so that one slow read does not throw away all the others.
	webReadBatchTimeout = 8 * time.Second
)

type webBatchRead struct {
	url     *url.URL
	agentID string
	handler http.Handler
}

type webBatchResult struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func (a *App) parseWebBatchRead(path string) (webBatchRead, bool) {
	var item webBatchRead
	u, err := url.ParseRequestURI(path)
	if err != nil || u.IsAbs() || u.Host != "" || u.ForceQuery || strings.Contains(path, "#") || u.EscapedPath() != u.Path {
		return item, false
	}
	relative, ok := strings.CutPrefix(u.Path, webAgentPathPrefix)
	id, suffix, slash := strings.Cut(relative, "/")
	if !ok || !slash || !validWebAgentID(id) {
		return item, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return item, false
	}
	var quality http.HandlerFunc
	switch suffix {
	case "resources/history":
		return webBatchRead{u, id, http.HandlerFunc(a.handleResourceHistory)}, len(q) == 1 && len(q["hours"]) == 1 && q.Get("hours") == "24"
	case "network-quality/v3/history":
		if len(q) != 2 || len(q["target_id"]) != 1 || len(q["view"]) != 1 || q.Get("view") != "1day" {
			return item, false
		}
		quality = a.handleQualityHistoryRollup
	case "network-quality/v4/config":
		if u.RawQuery != "" {
			return item, false
		}
		quality = a.handleQualityV4Config
	case "network-quality/v5/card":
		if len(q) != 1 || len(q["family"]) != 1 {
			return item, false
		}
		quality = a.handleQualityCardV5
	default:
		return item, false
	}
	return webBatchRead{u, id, qualityBudgetHandler(quality)}, true
}

func (a *App) handleWebReadBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
		return
	}
	if len(r.URL.RawQuery) > webReadBatchQueryLimit || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid batch request")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	paths := q["p"]
	if err != nil || len(q) != 1 || len(paths) == 0 || len(paths) > webReadBatchLimit {
		writeJobError(w, http.StatusBadRequest, "invalid_query", "batch requires between 1 and 40 paths")
		return
	}
	items := make([]webBatchRead, len(paths))
	for i, path := range paths {
		item, ok := a.parseWebBatchRead(path)
		if !ok {
			writeJobError(w, http.StatusBadRequest, "invalid_query", "batch path is not allowed")
			return
		}
		items[i] = item
	}

	ctx, cancel := context.WithTimeout(r.Context(), webReadBatchTimeout)
	defer cancel()
	reads := r.WithContext(ctx)
	results := make([]webBatchResult, len(items))
	for i := range results {
		results[i] = webBatchUnavailable()
	}
	jobs := make(chan int, len(items))
	for i := range items {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(webReadBatchWorkers, len(items)) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				results[i] = a.serveWebBatchRead(reads, items[i])
			}
		})
	}
	workers.Wait()
	if r.Context().Err() == nil {
		writeWebGzipJSON(w, r, results)
	}
}

func webBatchUnavailable() webBatchResult {
	return webBatchResult{http.StatusServiceUnavailable, json.RawMessage(`{"error":{"code":"retryable","message":"batch item unavailable"}}`)}
}

// Internal reads share the authenticated context and never enter the outer
// router, so the traffic meter counts only requests received from the browser.
func (a *App) serveWebBatchRead(parent *http.Request, item webBatchRead) (result webBatchResult) {
	unavailable := webBatchUnavailable()
	// net/http normally recovers handler panics. Batch workers run outside
	// the HTTP handler goroutine and need the same isolation.
	defer func() {
		if err := recover(); err != nil {
			a.logger.Error("batch read handler panicked", "error", err)
			result = unavailable
		}
	}()
	r := &http.Request{Method: http.MethodGet, URL: item.url, Host: parent.Host, Body: http.NoBody}
	r = r.WithContext(parent.Context())
	r.SetPathValue("agent_id", item.agentID)
	w := &webBatchWriter{header: make(http.Header), status: http.StatusOK}
	item.handler.ServeHTTP(w, r)
	// A read cut off by the time limit may report it as a server error.
	if !json.Valid(w.body.Bytes()) || w.status != http.StatusOK && parent.Context().Err() != nil {
		return unavailable
	}
	return webBatchResult{w.status, w.body.Bytes()}
}

type webBatchWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *webBatchWriter) Header() http.Header  { return w.header }
func (w *webBatchWriter) WriteHeader(code int) { w.status = code }

func (w *webBatchWriter) Write(data []byte) (int, error) {
	return w.body.Write(data)
}
