//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"404-probe/internal/auth"
)

const serveChildEnv = "PROBE_SERVE_PANEL_CHILD"

// A Server whose panel configuration is missing or unusable must start all the
// same: Agents report to it, and under HA it holds the lease.
func TestServeStartsWithoutAUsablePanelConfig(t *testing.T) {
	if spec := os.Getenv(serveChildEnv); spec != "" {
		var args []string
		if err := json.Unmarshal([]byte(spec), &args); err == nil {
			err = serve(args)
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hash, err := auth.HashPassword([]byte("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	password := write("password.hash", hash+"\n", 0600)
	valid := `{"node":"lax","agent_origin":"https://agent.example.com","panel_origin":"https://panel.example.com",` +
		`"peer_key":"` + strings.Repeat("A", 43) + `"}`
	withWeb := []string{"--web-password-hash-file", password, "--web-public-origin", "https://agent.example.com"}
	for name, test := range map[string]struct {
		config, warning string
		web             []string
		byEnvironment   bool
	}{
		"missing":             {filepath.Join(dir, "absent.json"), "read panel configuration", withWeb, false},
		"damaged":             {write("damaged.json", `{"node":`, 0600), "invalid panel configuration", withWeb, false},
		"damaged by variable": {write("variable.json", "not json", 0600), "invalid panel configuration", withWeb, true},
		"readable by all":     {write("open.json", valid, 0644), "readable by others", withWeb, false},
		"no Web login":        {write("login.json", valid, 0600), "Web authentication", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			_ = listener.Close()
			args := append([]string{"--listen", address, "--db", filepath.Join(t.TempDir(), "probe.db")}, test.web...)
			var env []string
			if test.byEnvironment {
				env = []string{"PROBE_404_PANEL_CONFIG=" + test.config}
			} else {
				args = append(args, "--panel-config", test.config)
			}
			spec, _ := json.Marshal(args)
			output, err := os.Create(filepath.Join(t.TempDir(), "output"))
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			child := exec.Command(os.Args[0], "-test.run=^TestServeStartsWithoutAUsablePanelConfig$")
			child.Env = append(append(os.Environ(), serveChildEnv+"="+string(spec)), env...)
			child.Stdout, child.Stderr = output, output
			child.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = child.Process.Kill()
				_ = child.Wait()
			}()
			deadline := time.Now().Add(20 * time.Second)
			for {
				response, err := http.Get("http://" + address + "/")
				if err == nil {
					_ = response.Body.Close()
					break
				}
				if time.Now().After(deadline) {
					said, _ := os.ReadFile(output.Name())
					t.Fatalf("the Server did not start: %s", said)
				}
				time.Sleep(50 * time.Millisecond)
			}
			said, _ := os.ReadFile(output.Name())
			if !strings.Contains(string(said), "nearby panel is off") || !strings.Contains(string(said), test.warning) {
				t.Errorf("warning: %s", said)
			}
		})
	}
}
