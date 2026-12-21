package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
)

func haCommand(args []string, output io.Writer) error {
	const usage = "usage: 404-probe-server ha keygen --out <path> | ha standby --ha-config <path> --replica-dir <dir>"
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("ha "+args[0], flag.ContinueOnError)
	switch args[0] {
	case "keygen":
		path := flags.String("out", "", "new age identity file")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || flags.NArg() != 0 {
			return errors.New(usage)
		}
		public, err := ha.Keygen(*path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, public)
		return err
	case "standby":
		path := flags.String("ha-config", "", "path to standby HA configuration")
		dir := flags.String("replica-dir", "", "standby replica directory")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || *dir == "" || flags.NArg() != 0 {
			return errors.New(usage)
		}
		config, err := ha.LoadConfig(*path)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return ha.RunStandby(ctx, config, *dir, buildinfo.Current().Version, slog.Default())
	default:
		return errors.New(usage)
	}
}
