package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/nearby"
	"404-probe/internal/storage"
)

// haSetupCommand runs the commands that change how this machine is installed.
func haSetupCommand(args []string, output io.Writer) error {
	name := args[0]
	flags := flag.NewFlagSet("ha "+name, flag.ContinueOnError)
	var nodeName, r2File string
	var r2Lost bool
	if name == "init" || name == "join" {
		flags.StringVar(&nodeName, "name", "", "这台机器的名字")
	}
	if name == "init" {
		flags.StringVar(&r2File, "r2-file", "", "保存 R2 信息的 0600 文件")
	}
	if name == "leave" {
		flags.BoolVar(&r2Lost, "r2-lost", false, "R2 永久读不到时退出主备：当班机恢复成单机，备机清理本机")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("多余的参数：" + flags.Arg(0))
	}
	if os.Geteuid() != 0 {
		return errors.New("请用 root 运行（sudo 404-probe-install ha " + name + "）")
	}
	// The installer captures what role and confirm-standby print.
	var console ha.Console = ha.Quiet(output)
	if name != "role" && name != "confirm-standby" {
		opened, closeConsole, err := ha.OpenConsole(output)
		if err != nil {
			return err
		}
		defer closeConsole()
		console = opened
	}

	// A dropped SSH session cancels like Ctrl-C, so that the command can still
	// put the machine back.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	// install.sh passes its own helper when joining a machine without one.
	helper := os.Getenv("PROBE_404_HA_HELPER")
	if helper == "" {
		helper = "/usr/local/sbin/404-probe-install"
	}
	setup := &ha.Setup{Units: ha.Systemd{}, Console: console, Version: buildinfo.Current().Version,
		Schema: storage.SupportedSchemaVersion(), Account: restoreServiceUser,
		Helper: func(ctx context.Context, args ...string) error {
			if args[0] == "internal-standby-server" {
				executable, err := os.Executable()
				if err != nil {
					return err
				}
				args = append(args, executable)
			}
			// The helper finishes its step even when this command is cancelled.
			cmd := exec.CommandContext(context.WithoutCancel(ctx), helper, args...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, output, os.Stderr
			return cmd.Run()
		},
		Command: func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		}}
	setup.Nearby = nearby.Hooks{Env: nearbyEnv(console, output)}
	switch name {
	case "init":
		return setup.Init(ctx, ha.InitOptions{Name: nodeName, R2File: r2File})
	case "join":
		return setup.Join(ctx, ha.JoinOptions{Name: nodeName})
	case "join-code":
		return setup.JoinCode(ctx)
	case "leave":
		setup.R2Lost = r2Lost
		return setup.Leave(ctx)
	case "r2-key":
		return setup.R2Key(ctx)
	case "role":
		role, err := setup.Role(ctx)
		if err == nil {
			_, err = fmt.Fprintln(output, role)
		}
		return err
	case "confirm-standby":
		return setup.ConfirmStandby(ctx)
	default:
		return setup.ForgetStandby(ctx)
	}
}
