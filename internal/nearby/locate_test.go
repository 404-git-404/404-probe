package nearby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/panel"
)

type locateConsole struct {
	ha.Console
	answer  string
	prompts []string
	output  strings.Builder
}

func (c *locateConsole) Printf(format string, args ...any) {
	fmt.Fprintf(&c.output, format+"\n", args...)
}
func (c *locateConsole) Ask(prompt string) (string, error) {
	c.prompts = append(c.prompts, prompt)
	return c.answer, nil
}

func TestLocateAutomaticallyUsesPositionOrPromptsForManual(t *testing.T) {
	auto := &panel.Location{City: "Los Angeles", Latitude: 34.05, Longitude: -118.24}
	manual := &Location{Location: panel.Location{Latitude: 22.3, Longitude: 114.2}, Manual: true}
	for _, tc := range []struct {
		name    string
		offered *panel.Location
		saved   *Location
		answer  string
		output  string
		prompt  string
		want    Location
	}{
		{name: "automatic", offered: auto, output: "  洛杉矶：Los Angeles（自动识别）\n", want: Location{Location: *auto}},
		{name: "missing", answer: "22.3,114.2", prompt: "没有自动查到位置", want: *manual},
		{name: "manual retained", offered: auto, saved: manual, prompt: "用的是你填过的位置", want: *manual},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if r.URL.Path != panel.InfoPath {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(panel.Info{Node: "a", Location: tc.offered})
			}))
			defer server.Close()
			console := &locateConsole{answer: tc.answer}
			c := change{e: &Env{Console: console, HTTP: server.Client(), Pause: func(context.Context, time.Duration) bool { return false }}, p: &pair{}}
			node := Node{Host: strings.TrimPrefix(server.URL, "https://"), Label: "洛杉矶", Location: tc.saved}
			if err := c.locateNode(t.Context(), &node); err != nil {
				t.Fatal(err)
			}
			if node.Location == nil || *node.Location != tc.want || console.output.String() != tc.output {
				t.Fatalf("location=%+v output=%q", node.Location, console.output.String())
			}
			if tc.prompt == "" {
				if len(console.prompts) != 0 {
					t.Fatalf("unexpected prompts %q", console.prompts)
				}
			} else if len(console.prompts) != 1 || !strings.Contains(console.prompts[0], tc.prompt) {
				t.Fatalf("prompts=%q", console.prompts)
			}
			var wantLookups int32 = 1
			if tc.saved != nil {
				wantLookups = 0
			}
			if got := lookups.Load(); got != wantLookups {
				t.Fatalf("lookups=%d want %d", got, wantLookups)
			}
		})
	}
}
