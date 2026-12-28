package ha

import (
	"errors"
	"net/http"
	"net/http/httptest"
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
		"status":  func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) },
		"body":    func(w http.ResponseWriter) { _, _ = w.Write([]byte("saved")) },
		"nothing": func(http.ResponseWriter) {},
		"flush":   func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() },
		"refusal": func(w http.ResponseWriter) { http.Error(w, "no", http.StatusConflict) },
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
