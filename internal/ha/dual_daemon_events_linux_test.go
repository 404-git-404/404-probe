package ha

// The setup commands that the dual-daemon chaos test runs against its machines.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chaosUnits lets a setup command act on a chaos machine. Only the methods that
// the commands used here call are provided.
type chaosUnits struct {
	m *chaosMachine
	// reload reads the configuration that the command wrote.
	reload func() error
	single func() // the restored Server started as a single one
}

func (u chaosUnits) Exists(context.Context, string) (bool, error)  { return true, nil }
func (u chaosUnits) Enabled(context.Context, string) (bool, error) { return false, nil }
func (u chaosUnits) SetEnabled(context.Context, string, bool) error {
	return nil
}
func (u chaosUnits) Reload(context.Context) error                       { return nil }
func (u chaosUnits) Definition(context.Context, string) (string, error) { return "", nil }

func (u chaosUnits) State(ctx context.Context, unit string) (ServiceState, error) {
	if unit == daemonUnitName {
		u.m.mu.Lock()
		defer u.m.mu.Unlock()
		return ServiceState{Active: u.m.daemon != nil, Stopped: u.m.daemon == nil}, nil
	}
	return u.m.systemd.State(ctx, unit)
}

func (u chaosUnits) Stop(ctx context.Context, unit string) error {
	if unit == daemonUnitName {
		u.m.stopDaemon()
		return nil
	}
	return u.m.systemd.Stop(ctx, unit)
}

func (u chaosUnits) Start(_ context.Context, unit string) error {
	switch unit {
	case daemonUnitName:
		if err := u.reload(); err != nil {
			return err
		}
		return u.m.startDaemon()
	case serverUnitName:
		u.single()
	}
	return nil
}

// chaosConsole answers the questions of one command.
type chaosConsole struct {
	secret, node string
	printed      []string
}

func (c *chaosConsole) Printf(format string, _ ...any) { c.printed = append(c.printed, format) }
func (c *chaosConsole) Ask(prompt string) (string, error) {
	if strings.Contains(prompt, "节点名") {
		return c.node, nil
	}
	if strings.Contains(prompt, "输入 local") {
		return "local", nil
	}
	return "", errors.New("unexpected question: " + prompt)
}
func (c *chaosConsole) Secret(string) (string, error) { return c.secret, nil }
func (c *chaosConsole) ShowSecret(string) error       { return nil }

// chaosSetup lays the machine out under a root of its own, as the commands
// expect to find an installation.
func chaosSetup(t *testing.T, m *chaosMachine, console *chaosConsole, single func()) *Setup {
	t.Helper()
	root := filepath.Join(m.dir, "root")
	paths := Paths{root}
	must(t, os.MkdirAll(filepath.Dir(paths.at(haConfigFile)), 0700))
	must(t, os.MkdirAll(filepath.Dir(paths.at(serverDatabase)), 0700))
	must(t, os.MkdirAll(paths.at(WorkDirectory), 0700))
	data, err := json.Marshal(m.cfg)
	must(t, err)
	must(t, os.WriteFile(paths.at(haConfigFile), data, 0600))
	// The command's view of this machine's records.
	for _, pair := range [][2]string{
		{ownerFor(m.dbPath, 0).path, ownerFor(paths.at(serverDatabase), 0).path},
		{termMarker(m.dbPath), termMarker(paths.at(serverDatabase))},
		{filepath.Join(m.work, membershipFile), paths.at(WorkDirectory + "/" + membershipFile)},
	} {
		raw, err := os.ReadFile(pair[0])
		if errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(pair[1])
			continue
		}
		must(t, err)
		must(t, os.WriteFile(pair[1], raw, 0600))
	}
	reload := func() error {
		config, err := LoadConfig(paths.at(haConfigFile))
		if err != nil {
			return err
		}
		m.cfg = config
		var spec chaosServerSpec
		if err := readLocalJSON(m.specPath, &spec); err != nil {
			return err
		}
		spec.Config = config
		return writeJSON(m.specPath, spec)
	}
	return &Setup{Paths: paths, Units: chaosUnits{m, reload, single}, Console: console, Version: fixtureVersion}
}
