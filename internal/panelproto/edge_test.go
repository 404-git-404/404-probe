package panelproto

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestEdgeAddress(t *testing.T) {
	names := []string{"panel.example.com", "panel-b.example.com"}
	for address, want := range map[string]string{
		"panel.example.com:443":   "agent.example.com:443",
		"PANEL-B.example.com:443": "agent.example.com:443",
		"api.cloudflare.com:443":  "api.cloudflare.com:443",
		"127.0.0.1:18974":         "127.0.0.1:18974",
		"no-port":                 "no-port",
	} {
		if got := edgeAddress(address, "https://agent.example.com", names); got != want {
			t.Errorf("%s: %s, want %s", address, got, want)
		}
	}
}

// A name under .invalid never resolves, so this answers only if it is not looked up.
func TestEdgeTransportNeverLooksTheNameUp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Host) }))
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: EdgeTransport(func() (string, []string) { return server.URL, []string{"panel.invalid"} })}
	response, err := client.Get("http://panel.invalid:" + address.Port() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if string(body) != "panel.invalid:"+address.Port() {
		t.Fatalf("asked for %q", body)
	}
}
