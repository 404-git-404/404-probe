package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"404-probe/internal/ha"
	"404-probe/internal/panelproto"
)

// Both machines derive the same three keys from their HA configuration, and the
// file the panel program reads says nothing about R2 or the identity.
func TestPanelConfigFromHAConfig(t *testing.T) {
	dir := t.TempDir()
	identity := filepath.Join(dir, "ha.key")
	public, err := ha.Keygen(identity)
	if err != nil {
		t.Fatal(err)
	}
	generate := func(node string) (panelproto.Config, []byte) {
		source := filepath.Join(dir, node+".json")
		data, _ := json.Marshal(map[string]any{"node": node, "identity_file": identity, "recipients": []string{public}, "public_origin": "https://agents.example",
			"r2": map[string]string{"endpoint": "https://r2.example", "bucket": "b", "access_key_id": "AK-marker", "secret_access_key": "SK-marker"}})
		if err := os.WriteFile(source, data, 0600); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, node+"-panel.json")
		err := writePanelConfig([]string{"--ha-config", source, "--out", out, "--label", "节点", "--panel-origin", "https://panel.example",
			"--listen", "127.0.0.1:8790", "--server", "http://127.0.0.1:8080", "--state-dir", dir}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		config, err := panelproto.Load(out)
		if err != nil || config.ValidatePanel() != nil {
			t.Fatalf("load: %v", err)
		}
		written, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return config, written
	}
	a, file := generate("nodeA")
	b, _ := generate("nodeB")
	if !bytes.Equal(a.WorkerKey, b.WorkerKey) || !bytes.Equal(a.PeerKey, b.PeerKey) || !bytes.Equal(a.SessionKey, b.SessionKey) {
		t.Fatal("the machines derived different keys")
	}
	if bytes.Equal(a.WorkerKey, a.PeerKey) || bytes.Equal(a.PeerKey, a.SessionKey) || bytes.Equal(a.WorkerKey, a.SessionKey) {
		t.Fatal("two purposes share a key")
	}
	if a.Node != "nodeA" || b.Node != "nodeB" || a.AgentOrigin != "https://agents.example" {
		t.Fatalf("config = %+v", a)
	}
	secret, err := os.ReadFile(identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"AK-marker", "SK-marker", "AGE-SECRET-KEY", identity, strings.TrimSpace(string(secret))} {
		if strings.Contains(string(file), forbidden) {
			t.Fatalf("the panel configuration carries %q", forbidden)
		}
	}
}

func TestPanelConfigNeedsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if err := haCommand([]string{"panel-config"}, io.Discard); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("panel-config without root: %v", err)
	}
}
