package panel_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/panel"
)

// A damaged credential.json or cards.json is thrown away: both are made again,
// from the Server on duty and from what browsers read.
func TestDamagedStateIsRebuilt(t *testing.T) {
	c := newCluster(t)
	for name, files := range map[string]map[string]string{
		"truncated":   {"credential.json": `{"version":"1-ab","ha`, "cards.json": `{"/api/v1/web/`},
		"empty":       {"credential.json": "", "cards.json": ""},
		"wrong types": {"credential.json": `{"version":"1-ab","hash":7}`, "cards.json": `{"` + card + `":1,"other":"x"}`},
		"bad hash":    {"credential.json": `{"version":"0-bad","hash":"not-a-valid-hash"}`, "cards.json": `[1]`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, content := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			a := c.start(panel.Options{Config: c.restartConfig("la", dir), Version: c.version.Version, Commit: c.version.Commit,
				Logger: quiet(), PingEvery: 200 * time.Millisecond, ChannelTimeout: time.Second, Tick: 50 * time.Millisecond})
			b := c.browser()
			b.mustLogin(a)
			if got := b.get(a, card); got.status != http.StatusOK {
				t.Fatalf("card: %d %s", got.status, got.body)
			}
			rebuilt := func(file string, value any) bool {
				data, err := os.ReadFile(filepath.Join(dir, file))
				return err == nil && json.Unmarshal(data, value) == nil
			}
			eventually(t, "the new files", func() bool {
				var credential struct{ Version, Hash string }
				cards := map[string]int64{}
				return rebuilt("credential.json", &credential) && credential.Hash != "" && credential.Hash != "not-a-valid-hash" &&
					rebuilt("cards.json", &cards) && len(cards) == 1 && cards[card] > 0
			})
		})
	}
}

// Logouts exist nowhere else, so their damaged list still stops the program.
func TestDamagedLogoutsStopTheStart(t *testing.T) {
	c := newCluster(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "revoked.json"), []byte(`[{"session":`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := panel.New(panel.Options{Config: c.restartConfig("la", dir), Logger: quiet()}); err == nil {
		t.Fatal("damaged revoked.json was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "revoked.json")); err != nil {
		t.Fatal("the damaged list was removed", err)
	}
}
