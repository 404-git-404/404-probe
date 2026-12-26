package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
)

// panelCommand runs the nearby panel program. It opens no database and reads
// neither R2 credentials nor the HA identity.
func panelCommand(args []string) error {
	flags := flag.NewFlagSet("panel", flag.ContinueOnError)
	path := flags.String("config", "", "panel program configuration file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("usage: 404-probe-server panel --config <file>")
	}
	options, err := panel.LoadOptions(*path)
	if err != nil {
		return err
	}
	build := buildinfo.Current()
	options.Version, options.Commit, options.Logger = build.Version, build.Commit, slog.Default()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return panel.Serve(ctx, options)
}

const panelConfigUsage = "用法 404-probe-server ha panel-config --ha-config <主备配置> --out <文件> --label <显示名> --panel-origin <面板网址> --listen <回环地址:端口> --server <本机 Server 地址> --state-dir <目录> [--group <组>]"

// haPanelConfig writes the panel program's configuration from the HA one: the
// three keys are derived from the identity, which the program itself never sees.
func haPanelConfig(args []string, output io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("生成面板配置需要 root")
	}
	return writePanelConfig(args, output)
}

func writePanelConfig(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("ha panel-config", flag.ContinueOnError)
	haPath := flags.String("ha-config", "", "主备配置路径")
	out := flags.String("out", "", "要写入的面板配置文件")
	label := flags.String("label", "", "显示名")
	panelOrigin := flags.String("panel-origin", "", "面板网址")
	listen := flags.String("listen", "", "面板程序监听的回环地址")
	server := flags.String("server", "", "本机 Server 的回环地址，例如 http://127.0.0.1:8080")
	stateDir := flags.String("state-dir", "", "面板程序的状态目录")
	group := flags.String("group", "", "允许读取配置的组")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *haPath == "" || *out == "" || flags.NArg() != 0 {
		return errors.New(panelConfigUsage)
	}
	source, err := ha.LoadConfig(*haPath)
	if err != nil {
		return err
	}
	keys, err := ha.DerivePanelKeys(source)
	if err != nil {
		return err
	}
	config := panelproto.Config{Node: source.Node, Label: *label, Listen: *listen, Server: *server, AgentOrigin: source.PublicOrigin,
		PanelOrigin: *panelOrigin, WorkerKey: keys.Worker, PeerKey: keys.Peer, SessionKey: keys.Session, StateDir: *stateDir}
	if err := config.ValidatePanel(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(*out), ".panel-config-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(data, '\n'))
	if *group != "" {
		found, err := user.LookupGroup(*group)
		if err != nil {
			file.Close()
			return err
		}
		gid, err := strconv.Atoi(found.Gid)
		if err != nil {
			file.Close()
			return err
		}
		writeErr = errors.Join(writeErr, file.Chown(-1, gid), file.Chmod(0640))
	}
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), *out); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "已写入面板配置（节点 %s）\n", config.Node)
	return err
}
