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
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/nearby"

	"golang.org/x/term"
)

const nearbyUsage = "用法 404-probe-server ha nearby on [--token-file <文件>] | status | off [--local] [--token-file <文件>]"

func nearbyEnv(console ha.Console, output io.Writer) *nearby.Env {
	helper := os.Getenv("PROBE_404_HA_HELPER")
	if helper == "" {
		helper = "/usr/local/sbin/404-probe-install"
	}
	return &nearby.Env{Console: console, Version: buildinfo.Current().Version,
		Helper: func(ctx context.Context, args ...string) error {
			// The helper finishes its step even when this command is cancelled.
			cmd := exec.CommandContext(context.WithoutCancel(ctx), helper, args...)
			cmd.Stdout, cmd.Stderr = output, os.Stderr
			return cmd.Run()
		}}
}

// haNearbyCommand sets up, shows and removes the nearby panel.
func haNearbyCommand(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New(nearbyUsage)
	}
	name := args[0]
	flags := flag.NewFlagSet("ha nearby "+name, flag.ContinueOnError)
	var options nearby.Options
	if name == "on" || name == "off" {
		flags.StringVar(&options.TokenFile, "token-file", "", "从 0600 文件读 Cloudflare 令牌")
	}
	if name == "off" {
		flags.BoolVar(&options.Local, "local", false, "没有令牌时：只停两台的程序")
	}
	switch name {
	case "on", "off", "status", "sync", "install":
	default:
		return errors.New(nearbyUsage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(nearbyUsage)
	}
	if os.Geteuid() != 0 {
		return errors.New("请用 root 运行（sudo 404-probe-install ha nearby " + name + "）")
	}
	console := ha.Quiet(output)
	if name == "on" || name == "off" {
		opened, closeConsole, err := ha.OpenConsole(output)
		if err != nil {
			return err
		}
		defer closeConsole()
		console = opened
	}
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	env := nearbyEnv(console, output)
	env.Links = term.IsTerminal(int(os.Stdout.Fd()))
	switch name {
	case "on":
		return env.On(ctx, options)
	case "off":
		return env.Off(ctx, options)
	case "status":
		return env.Status(ctx)
	case "install":
		if !ha.Configured("") {
			return nil
		}
		return nearby.Hooks{Env: env}.Install(ctx)
	default:
		ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
		defer cancel()
		return env.Sync(ctx)
	}
}

// haNearbySummary adds one line to "ha status".
func haNearbySummary(output io.Writer) {
	if os.Geteuid() != 0 || !ha.Configured("") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	line, err := nearbyEnv(ha.Quiet(output), output).Summary(ctx)
	if err != nil {
		line = "就近访问：状态暂时读不到"
	}
	_, _ = fmt.Fprintln(output, line)
}
