package nearby

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/panelproto"
)

// Env is this machine and the ways out of it.
type Env struct {
	Paths   ha.Paths
	Units   ha.UnitControl
	Console ha.Console
	Version string
	// Helper runs a 404-probe-install command; the installer owns accounts.
	Helper func(context.Context, ...string) error
	// Command runs another program.
	Command func(context.Context, string, ...string) (string, error)
	// Group is the group of a local account.
	Group func(string) (int, error)
	// API is the Cloudflare API, HTTP reaches it and the public addresses.
	API       string
	HTTP      *http.Client
	Now       func() time.Time
	Pause     func(context.Context, time.Duration) bool
	OpenStore func(ha.Config) (*ha.LeaseStore, error)
	// Listen is where the panel program of this machine listens.
	Listen string
	// Links says the output is a terminal, which may open a whole link from any
	// of the lines it is wrapped onto.
	Links bool

	edge atomic.Pointer[edgeNames]
}

func (e *Env) defaults() {
	if e.Units == nil {
		e.Units = ha.Systemd{}
	}
	if e.Command == nil {
		e.Command = func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		}
	}
	if e.Group == nil {
		e.Group = func(account string) (int, error) {
			found, err := user.Lookup(account)
			if err != nil {
				return 0, err
			}
			return strconv.Atoi(found.Gid)
		}
	}
	if e.Listen == "" {
		e.Listen = "127.0.0.1:" + panelPort
	}
	if e.API == "" {
		e.API = defaultAPI
	}
	if e.HTTP == nil {
		e.HTTP = &http.Client{Transport: panelproto.EdgeTransport(e.through)}
	}
	if e.HTTP.CheckRedirect == nil {
		client := *e.HTTP
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		e.HTTP = &client
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Pause == nil {
		e.Pause = func(ctx context.Context, wait time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(wait):
				return true
			}
		}
	}
	if e.OpenStore == nil {
		e.OpenStore = ha.OpenLeaseStore
	}
}

func (e *Env) at(path string) string { return filepath.Join(e.Paths.Root, filepath.FromSlash(path)) }

// wait asks every two seconds until ready or the limit has passed.
func (e *Env) wait(ctx context.Context, limit time.Duration, ready func() bool) bool {
	const step = 2 * time.Second
	for waited := time.Duration(0); ; waited += step {
		if ready() {
			return true
		}
		if waited >= limit || !e.Pause(ctx, step) {
			return false
		}
	}
}

// restart restarts a unit in one step, so that nothing watching it sees it off
// for longer than the restart itself.
func (e *Env) restart(ctx context.Context, unit string) error {
	if restarter, ok := e.Units.(interface {
		Restart(context.Context, string) error
	}); ok {
		return restarter.Restart(ctx, unit)
	}
	out, err := e.Command(ctx, "systemctl", "restart", unit)
	if err != nil {
		return fmt.Errorf("重启 %s 失败：%s", unit, strings.TrimSpace(out))
	}
	return nil
}

// serverAddress is where the local Server listens, on loopback.
func (e *Env) serverAddress(ctx context.Context) (string, error) {
	definition, err := e.Units.Definition(ctx, serverUnit)
	if err != nil {
		return "", err
	}
	listen := ha.ExecStartFlag(definition, "--listen")
	if listen == "" {
		listen = ":8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "", errors.New("看不懂 Server 服务里的监听地址")
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", errors.New("Server 没有监听回环地址，就近访问用不了")
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// writeFile publishes a file with the wanted content, owner group and mode, and
// says whether anything changed.
func (e *Env) writeFile(path string, data []byte, mode os.FileMode, group string) (bool, error) {
	target := e.at(path)
	wantGID := 0
	if group != "" && os.Geteuid() == 0 {
		var err error
		if wantGID, err = e.Group(group); err != nil {
			return false, err
		}
	}
	if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == mode &&
		(os.Geteuid() != 0 || sameOwner(info, wantGID)) {
		if old, err := os.ReadFile(target); err == nil && string(old) == string(data) {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return false, err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".write-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	var groupErr error
	if os.Geteuid() == 0 {
		groupErr = file.Chown(0, wantGID)
	}
	if err := errors.Join(writeErr, groupErr, file.Chmod(mode), file.Sync(), file.Close()); err != nil {
		return false, err
	}
	return true, os.Rename(file.Name(), target)
}

func (e *Env) removeFile(path string) (bool, error) {
	err := os.Remove(e.at(path))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (e *Env) exists(path string) bool {
	_, err := os.Stat(e.at(path))
	return err == nil
}
