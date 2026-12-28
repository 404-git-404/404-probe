package ha

import "net/http"

// Gate lets requests through while this node serves. Once it is no longer on
// duty it confirms no change: a write that was queued behind the handover runs
// on a database that is about to be retired. The connection is then dropped
// without an answer, because the change may or may not have been stored there.
//
// A handover that is under way but has not moved the lease does not count: if it
// is withdrawn, the queued writes run here and are answered as usual.
func (a *Authority) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Serving() {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		answer := &confirmingWriter{ResponseWriter: w, onDuty: a.Valid}
		next.ServeHTTP(answer, r)
		answer.confirm() // a handler that wrote nothing is about to answer 200
	})
}

// confirmingWriter checks the duty at the moment an answer is about to leave.
type confirmingWriter struct {
	http.ResponseWriter
	onDuty func() bool
	sent   bool
}

func (w *confirmingWriter) confirm() {
	if w.sent {
		return
	}
	if !w.onDuty() {
		panic(http.ErrAbortHandler)
	}
	w.sent = true
}

func (w *confirmingWriter) WriteHeader(status int) {
	if status >= http.StatusOK { // an informational status is not the answer
		w.confirm()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *confirmingWriter) Write(data []byte) (int, error) {
	w.confirm()
	return w.ResponseWriter.Write(data)
}

// FlushError sends the header, so it needs the same check.
func (w *confirmingWriter) FlushError() error {
	w.confirm()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *confirmingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
