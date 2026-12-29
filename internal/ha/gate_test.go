package ha

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGateConfirmsOnlyWhileOnDuty(t *testing.T) {
	newAuthority := func() *Authority {
		return &Authority{serving: true, runtime: t.TempDir(), done: make(chan struct{}), wake: make(chan struct{}, 1),
			now: func() (moment, error) { return moment{}, nil }}
	}
	// serve reports the answer, or that the connection was to be dropped.
	serve := func(a *Authority, method string, handler http.HandlerFunc) (recorder *httptest.ResponseRecorder, dropped bool) {
		recorder = httptest.NewRecorder()
		defer func() {
			if value := recover(); value != nil {
				if err, ok := value.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
					panic(value)
				}
				dropped = true
			}
		}()
		a.Gate(handler).ServeHTTP(recorder, httptest.NewRequest(method, "/", nil))
		return recorder, false
	}
	answers := map[string]func(http.ResponseWriter){
		"status":    func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) },
		"switching": func(w http.ResponseWriter) { w.WriteHeader(http.StatusSwitchingProtocols) },
		"body":      func(w http.ResponseWriter) { _, _ = w.Write([]byte("saved")) },
		"copy":      func(w http.ResponseWriter) { _, _ = io.Copy(w, strings.NewReader("saved")) },
		"nothing":   func(w http.ResponseWriter) {},
		"flush":     func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() },
		"hijack":    func(w http.ResponseWriter) { _, _, _ = http.NewResponseController(w).Hijack() },
		"refusal":   func(w http.ResponseWriter) { http.Error(w, "no", http.StatusConflict) },
	}
	for name, answer := range answers {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			// The lease moves while the request is being handled.
			a := newAuthority()
			recorder, dropped := serve(a, method, func(w http.ResponseWriter, _ *http.Request) {
				a.Fence()
				answer(w)
			})
			if !dropped || recorder.Body.Len() != 0 || recorder.Flushed {
				t.Errorf("%s %s after losing the duty: dropped=%v %d %q", method, name, dropped, recorder.Code, recorder.Body)
			}
			// A handover that has only closed the gate changes nothing yet.
			a = newAuthority()
			if _, dropped := serve(a, method, func(w http.ResponseWriter, _ *http.Request) {
				if err := a.PauseServing(); err != nil {
					t.Fatal(err)
				}
				answer(w)
			}); dropped {
				t.Errorf("%s %s during a handover: dropped", method, name)
			}
		}
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
			a := newAuthority()
			if _, dropped := serve(a, method, func(w http.ResponseWriter, _ *http.Request) {
				a.Fence()
				answer(w)
			}); dropped {
				t.Errorf("%s %s: a read was dropped", method, name)
			}
		}
	}
	a := newAuthority()
	a.Fence()
	recorder, dropped := serve(a, http.MethodPost, func(http.ResponseWriter, *http.Request) { t.Error("a fenced Server ran a request") })
	if dropped || recorder.Code != http.StatusServiceUnavailable || recorder.Body.Len() != 0 {
		t.Errorf("a request to a fenced Server: %d %q", recorder.Code, recorder.Body)
	}
}

type hijackSpyWriter struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (w *hijackSpyWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked = true
	return nil, nil, nil
}

func TestGateBlocksHijackAndMidResponseFence(t *testing.T) {
	newAuthority := func() *Authority {
		return &Authority{serving: true, runtime: t.TempDir(), done: make(chan struct{}), wake: make(chan struct{}, 1),
			now: func() (moment, error) { return moment{}, nil }}
	}

	t.Run("hijack via ResponseController after fence", func(t *testing.T) {
		a := newAuthority()
		spy := &hijackSpyWriter{ResponseRecorder: httptest.NewRecorder()}
		dropped := false
		func() {
			defer func() {
				if value := recover(); value != nil {
					if err, ok := value.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
						panic(value)
					}
					dropped = true
				}
			}()
			a.Gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				a.Fence()
				_, _, _ = http.NewResponseController(w).Hijack()
			})).ServeHTTP(spy, httptest.NewRequest(http.MethodPost, "/", nil))
		}()
		if !dropped || spy.hijacked {
			t.Fatalf("hijack after fence: dropped=%v hijacked=%v", dropped, spy.hijacked)
		}
	})

	t.Run("fenced after WriteHeader before flush drops buffered response", func(t *testing.T) {
		a := newAuthority()
		srv := httptest.NewServer(a.Gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			a.Fence()
		})))
		defer srv.Close()
		resp, err := srv.Client().Post(srv.URL, "application/json", bytes.NewReader(nil))
		if err == nil {
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			t.Fatalf("expected dropped connection, got %d %q (readErr=%v)", resp.StatusCode, body, readErr)
		}
	})

	t.Run("fenced after partial flushed body aborts before completion", func(t *testing.T) {
		a := newAuthority()
		var secondWriteReached atomic.Bool
		srv := httptest.NewServer(a.Gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("part1"))
			_ = http.NewResponseController(w).Flush()
			a.Fence()
			_, _ = w.Write([]byte("part2"))
			secondWriteReached.Store(true)
		})))
		defer srv.Close()
		resp, err := srv.Client().Post(srv.URL, "application/json", bytes.NewReader(nil))
		if err == nil {
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			if readErr == nil {
				t.Fatalf("expected truncated/aborted stream, got complete %d %q", resp.StatusCode, body)
			}
		}
		if secondWriteReached.Load() {
			t.Fatal("second write after fence was not aborted")
		}
	})
}
