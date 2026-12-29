//go:build linux

package ha_test

// A write that is still on its way when the duty moves must never be answered
// with success by the Server that is losing it: what that Server stores after
// the move is not carried over. Each test sends writes straight to the Server
// on duty, or through its panel program, so that they pass the request gate and
// finish only after the handover or takeover has happened.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/protocol"
)

const (
	headerLate = "X-Test-Late"
	latePrefix = "late-" // a rename through a panel, which forwards no test header

	untilNotServing = "not-serving" // the request gate has closed
	untilOffDuty    = "off-duty"    // this Server knows it lost the duty

	// entries in the execution log
	passedGate = "late-passed"
	carriedOut = "late-done" // Sent holds the status the handler meant to answer
)

func holdBack(authority *ha.Authority, until string) {
	waiting := authority.Serving
	if until == untilOffDuty {
		waiting = authority.Valid
	}
	for deadline := time.Now().Add(time.Minute); waiting() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
}

// lateBody holds back the rest of a request, as a slow connection does.
type lateBody struct {
	io.ReadCloser
	once sync.Once
	wait func()
}

func (b *lateBody) Read(data []byte) (int, error) {
	b.once.Do(b.wait)
	return b.ReadCloser.Read(data)
}

// onDuty talks straight to a Server, as the local Agent or a program on that
// machine does, under the public address's name.
type onDuty struct {
	t       *testing.T
	w       *world
	node    string
	cookies map[string]string
	csrf    string
	reports uint64
}

var slowClient = &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
	CheckRedirect: direct.CheckRedirect}

// send returns status 0 when the connection ended without an answer.
func (s *onDuty) send(method, path, contentType string, body []byte, header map[string]string) (int, []byte) {
	request, err := http.NewRequest(method, s.w.pair.Server(s.node)+path, bytes.NewReader(body))
	if err != nil {
		s.t.Error(err)
		return 0, nil
	}
	request.Host = strings.TrimPrefix(s.w.pair.Router, "http://")
	if method != http.MethodGet {
		request.Header.Set("Origin", s.w.pair.Router)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", contentType)
	}
	for name, value := range s.cookies {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	request.Header.Set("X-CSRF-Token", s.csrf)
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := slowClient.Do(request)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 {
			delete(s.cookies, cookie.Name)
		} else {
			s.cookies[cookie.Name] = cookie.Value
		}
	}
	return response.StatusCode, data
}

func (s *onDuty) get(path string) []byte {
	_, data := s.send(http.MethodGet, path, "", nil, nil)
	return data
}

// login signs in on node's Server and returns the answer's status.
func (s *onDuty) login(node, password string) int {
	s.node, s.cookies, s.csrf = node, map[string]string{}, ""
	found := loginToken.FindSubmatch(s.get("/login"))
	if found == nil {
		return 0
	}
	form := url.Values{"csrf_token": {string(found[1])}, "password": {password}}
	status, _ := s.send(http.MethodPost, "/login", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if status == http.StatusSeeOther {
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(s.get("/api/v1/web/session"), &session)
		s.csrf = session.CSRF
	}
	return status
}

func (s *onDuty) rename(agent, name string, header map[string]string) (int, []byte) {
	data, _ := json.Marshal(map[string]string{"name": name})
	return s.send(http.MethodPut, "/api/v1/web/agents/"+agent+"/name", "application/json", data, header)
}

// report sends the second agent's report with its own credential.
func (s *onDuty) report(host string, header map[string]string) (int, []byte) {
	s.reports++
	data, _ := json.Marshal(protocol.Report{AgentID: agents[1], Epoch: 1, SessionID: "session", Sequence: s.reports,
		CollectedAt: time.Now().UnixMilli(), Hostname: host, OS: "linux", Arch: "amd64", BootID: "boot", Uptime: 1,
		RAMUsed: 1, RAMTotal: 2, RAMPercent: 50, DiskUsed: 1, DiskTotal: 2, DiskPercent: 50})
	all := map[string]string{"Authorization": "Bearer token-" + agents[1]}
	for name, value := range header {
		all[name] = value
	}
	return s.send(http.MethodPost, "/api/v1/report", "application/json", data, all)
}

func (s *onDuty) password(current, next string, header map[string]string) (int, []byte) {
	data, _ := json.Marshal(map[string]string{"current_password": current, "new_password": next, "confirm_password": next})
	return s.send(http.MethodPost, "/api/v1/web/settings/password", "application/json", data, header)
}

// stored reports whether the Server s is signed in to holds a value.
func (s *onDuty) stored(agent, value string) bool {
	return bytes.Contains(s.get("/api/v1/web/agents/"+agent), []byte(`"`+value+`"`))
}

func (w *world) holder() string {
	w.t.Helper()
	node, _, err := w.pair.Lease()
	if err != nil {
		w.t.Fatal(err)
	}
	return node
}

func (w *world) count(kind string) (entries []execution) {
	for _, entry := range w.executions() {
		if entry.Agent == kind {
			entries = append(entries, entry)
		}
	}
	return entries
}

type answer struct {
	status int
	body   []byte
}

// held starts a late write and returns once it has passed the request gate.
func (w *world) held(send func() (int, []byte)) <-chan answer {
	w.t.Helper()
	before := len(w.count(passedGate))
	done := make(chan answer, 1)
	go func() {
		status, body := send()
		done <- answer{status, body}
	}()
	w.eventually("the write to pass the gate", func() bool { return len(w.count(passedGate)) > before })
	return done
}

// carried is the status the handler of the latest late write meant to answer.
func (w *world) carried() int64 {
	w.t.Helper()
	var list []execution
	w.eventually("the old Server to finish the write", func() bool {
		list = w.count(carriedOut)
		return len(list) == len(w.count(passedGate))
	})
	return list[len(list)-1].Sent
}

func late(until string) map[string]string { return map[string]string{headerLate: until} }

// unanswered fails the test unless the old Server dropped the connection. want
// is the status it must have meant to answer, which shows that it did carry the
// write out; 0 leaves that open.
func (w *world) unanswered(what string, got answer, want int64) {
	w.t.Helper()
	meant := w.carried()
	w.t.Logf("%s: answered %d; the old Server meant to answer %d", what, got.status, meant)
	if want != 0 && meant != want {
		w.t.Errorf("%s: the old Server meant to answer %d, not %d: it did not carry the write out", what, meant, want)
	}
	if got.status != 0 {
		w.t.Errorf("%s: answered %d %s by a Server that had lost the duty", what, got.status, got.body)
	}
}

func TestHandoverConfirmsNothingItLoses(t *testing.T) {
	w := newWorld(t)
	direct := &onDuty{t: t, w: w}
	user := w.client()
	if status := user.login(w.programs[w.holder()], firstSecret); status != http.StatusSeeOther {
		t.Fatalf("login: %d", status)
	}
	// switchOver sends one write and moves the duty while it is being handled.
	switchOver := func(send func() (int, []byte)) (got answer, next string) {
		t.Helper()
		done := w.held(send)
		if err := w.pair.Takeover(); err != nil {
			t.Fatal(err)
		}
		got = <-done
		w.calm()
		return got, w.holder()
	}
	signIn := func(node, password string) {
		t.Helper()
		if status := direct.login(node, password); status != http.StatusSeeOther {
			t.Fatalf("login on %s: %d", node, status)
		}
	}
	absent := func(what, agent, value string) {
		t.Helper()
		// Had it been carried over, nothing would have been lost and the test
		// would not be exercising the case.
		if direct.stored(agent, value) {
			t.Errorf("%s: %q reached the new Server, so it was not written after the move", what, value)
		}
	}

	// A rename through the panel of the machine on duty.
	signIn(w.holder(), firstSecret)
	if status, data := direct.rename(agents[0], "kept", nil); status != http.StatusOK {
		t.Fatalf("rename before the switch: %d %s", status, data)
	}
	panel := w.programs[w.holder()]
	got, next := switchOver(func() (int, []byte) {
		// Stamped a little ahead, so that it is still fresh when it runs.
		answered := user.rename(panel, agents[0], latePrefix+"panel", time.Now().Add(maxAge-100*time.Millisecond))
		return answered.status, answered.body
	})
	meant := w.carried()
	t.Logf("rename through the panel: the browser got %d %s", got.status, got.body)
	if got.status != http.StatusGatewayTimeout || !bytes.Contains(got.body, []byte("没有确认成功")) || meant != http.StatusOK {
		t.Errorf("rename through the panel: %d %s, the old Server meant %d", got.status, got.body, meant)
	}
	signIn(next, firstSecret)
	absent("rename through the panel", agents[0], latePrefix+"panel")
	if !direct.stored(agents[0], "kept") {
		t.Error("a rename finished before the switch is missing")
	}

	// A rename sent to the Server itself.
	signIn(w.holder(), firstSecret)
	got, next = switchOver(func() (int, []byte) { return direct.rename(agents[0], "direct", late(untilNotServing)) })
	w.unanswered("rename", got, http.StatusOK)
	signIn(next, firstSecret)
	absent("rename", agents[0], "direct")

	// An Agent report.
	signIn(w.holder(), firstSecret)
	if status, data := direct.report("early-host", nil); status/100 != 2 {
		t.Fatalf("report before the switch: %d %s", status, data)
	}
	got, next = switchOver(func() (int, []byte) { return direct.report("late-host", late(untilNotServing)) })
	w.unanswered("Agent report", got, http.StatusOK)
	signIn(next, firstSecret)
	absent("Agent report", agents[1], "late-host")

	// A setting: the Web password.
	signIn(w.holder(), firstSecret)
	got, next = switchOver(func() (int, []byte) { return direct.password(firstSecret, nextSecret, late(untilNotServing)) })
	w.unanswered("password change", got, 0)
	if status := direct.login(next, firstSecret); status != http.StatusSeeOther {
		t.Errorf("the old password no longer works after an unconfirmed change: %d", status)
	}
}

// While the handover is under way but the lease has not moved, nothing is
// refused: if it is withdrawn, the queued writes run and are confirmed.
func TestWithdrawnHandoverConfirmsQueuedWrites(t *testing.T) {
	w := newWorld(t)
	direct := &onDuty{t: t, w: w}
	user := w.client()
	holder := w.holder()
	if status := user.login(w.programs[holder], firstSecret); status != http.StatusSeeOther {
		t.Fatalf("login: %d", status)
	}
	if status := direct.login(holder, firstSecret); status != http.StatusSeeOther {
		t.Fatalf("login: %d", status)
	}
	_, term, err := w.pair.Lease()
	if err != nil {
		t.Fatal(err)
	}
	w.pair.RefuseHandover(holder)

	panel := w.held(func() (int, []byte) {
		answered := user.rename(w.programs[holder], agents[0], latePrefix+"panel", time.Now().Add(maxAge-100*time.Millisecond))
		return answered.status, answered.body
	})
	rename := w.held(func() (int, []byte) { return direct.rename(agents[1], "queued", late(untilNotServing)) })
	if err := w.pair.RequestTakeover(); err == nil {
		t.Fatal("the handover was not withdrawn")
	}
	for what, done := range map[string]<-chan answer{"rename through the panel": panel, "rename": rename} {
		if got := <-done; got.status != http.StatusOK {
			t.Errorf("%s during a withdrawn handover: %d %s", what, got.status, got.body)
		}
	}
	w.calm()
	if after, now, err := w.pair.Lease(); err != nil || after != holder || now != term {
		t.Fatalf("the duty moved: %s term %d (%v)", after, now, err)
	}
	if !direct.stored(agents[0], latePrefix+"panel") || !direct.stored(agents[1], "queued") {
		t.Error("a confirmed write is missing")
	}
}

// After an automatic or a forced takeover the old Server, once it knows, no
// longer confirms a change.
func TestOldHolderConfirmsNothingAfterTakeover(t *testing.T) {
	for _, kind := range []string{"automatic", "forced"} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t)
			direct := &onDuty{t: t, w: w}
			old := w.holder()
			next := "nodeB"
			if old == next {
				next = "nodeA"
			}
			if status := direct.login(old, firstSecret); status != http.StatusSeeOther {
				t.Fatalf("login: %d", status)
			}
			w.pair.SetAuto(kind == "automatic")
			w.pair.WaitSteady()

			other := &onDuty{t: t, w: w, node: old}
			report := w.held(func() (int, []byte) { return other.report("late-host", late(untilOffDuty)) })
			rename := w.held(func() (int, []byte) { return direct.rename(agents[0], "after", late(untilOffDuty)) })
			if kind == "automatic" {
				w.pair.Isolate(old)
			} else {
				w.pair.ForceTakeover()
				w.pair.Reconnect() // its next renewal tells it
			}
			for what, done := range map[string]<-chan answer{"Agent report": report, "rename": rename} {
				select {
				case got := <-done:
					t.Logf("%s: answered %d", what, got.status)
					if got.status != 0 {
						t.Errorf("%s: answered %d %s by a Server that had lost the duty", what, got.status, got.body)
					}
				case <-time.After(60 * time.Second):
					t.Fatalf("%s: not finished", what)
				}
			}
			w.pair.WaitHolder(next)
			for _, entry := range w.count(carriedOut) {
				if entry.Sent != http.StatusOK {
					t.Errorf("the old Server did not carry out %s: it meant to answer %d", entry.Name, entry.Sent)
				}
			}
			if status := direct.login(next, firstSecret); status != http.StatusSeeOther {
				t.Fatalf("login on %s: %d", next, status)
			}
			if direct.stored(agents[0], "after") || direct.stored(agents[1], "late-host") {
				t.Error("the new Server holds a write made after the takeover")
			}
		})
	}
}
