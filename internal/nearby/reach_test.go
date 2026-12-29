package nearby

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The setup command asks for names it has only just made. They are under
// .invalid here, so an answer shows that they were not looked up.
func TestMadeNamesAreNotLookedUp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Host) }))
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := ":" + address.Port()
	e := &Env{}
	e.defaults()
	e.reach(&State{AgentOrigin: server.URL, PanelOrigin: "http://panel.invalid" + port, Nodes: []Node{{Host: "panel-a.invalid"}}})
	for _, host := range []string{"panel.invalid", "panel-a.invalid"} {
		status, _, body, err := e.get(context.Background(), "http://"+host+port+"/", "")
		if err != nil || status != http.StatusOK || string(body) != host+port {
			t.Fatalf("%s: %d %q %v", host, status, body, err)
		}
	}
	server.Close()
	e.HTTP.CloseIdleConnections()
	_, _, _, err = e.get(context.Background(), "http://panel.invalid"+port+"/", "")
	if err == nil {
		t.Fatal("answered by a closed server")
	}
	// The reason is printed, and what is printed is often passed on.
	if why := unreachable(err); !strings.HasPrefix(why, "连不上") || strings.Contains(why, "127.0.0.1") {
		t.Fatalf("reason %q", why)
	}
}

func TestTokenLink(t *testing.T) {
	link, err := url.Parse(tokenLink())
	if err != nil {
		t.Fatal(err)
	}
	keys := link.Query().Get("permissionGroupKeys")
	for _, key := range []string{"argotunnel", "workers_scripts", "workers_routes", "dns", "zone"} {
		if !strings.Contains(keys, `"`+key+`"`) {
			t.Errorf("%s is not asked for", key)
		}
	}
	if got := (&Env{}).link("https://example.com/a"); got != "https://example.com/a" {
		t.Errorf("not a terminal: %q", got)
	}
	if got := (&Env{Links: true}).link("u"); got != "\x1b]8;;u\x1b\\u\x1b]8;;\x1b\\" {
		t.Errorf("terminal: %q", got)
	}
}
