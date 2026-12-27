package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
)

func haCommand(args []string, output io.Writer) error {
	const usage = "用法 404-probe-server ha init | join | join-code | status | takeover [--force] | auto on|off | leave [--r2-lost] | r2-key | forget-standby | nearby on|status|off | run | keygen | standby | panel-config"
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("ha "+args[0], flag.ContinueOnError)
	switch args[0] {
	case "run":
		path := flags.String("ha-config", "", "主备配置路径")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || flags.NArg() != 0 {
			return errors.New(usage)
		}
		if os.Geteuid() != 0 {
			return errors.New("主备守护进程需要 root")
		}
		config, err := ha.LoadConfig(*path)
		if err != nil {
			return err
		}
		uid, install, retire, err := haInstaller(installedDatabase, installedConfig, ha.WorkDirectory)
		if err != nil {
			return err
		}
		d, err := ha.NewDaemon(ha.DaemonOptions{Config: config, Version: buildinfo.Current().Version, Database: installedDatabase,
			OwnerUID: uid, Install: install, Retire: retire})
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return d.Run(ctx)
	case "panel-config":
		return haPanelConfig(args[1:], output)
	case "status":
		if err := haControlCommand(args, os.Stdin, output); err != nil {
			return err
		}
		haNearbySummary(output)
		return nil
	case "takeover", "auto":
		return haControlCommand(args, os.Stdin, output)
	case "nearby":
		return haNearbyCommand(args[1:], output)
	case "init", "join", "join-code", "leave", "r2-key", "forget-standby", "role", "confirm-standby":
		return haSetupCommand(args, output)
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

func haControlCommand(args []string, input io.Reader, output io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Hour) // a forced takeover may download a whole base
	defer cancel()
	request := ha.ControlRequest{Action: args[0]}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return errors.New("用法 404-probe-server ha status")
		}
	case "auto":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return errors.New("用法 404-probe-server ha auto on|off")
		}
		request.Auto = args[1] == "on"
	case "takeover":
		if len(args) > 2 || len(args) == 2 && args[1] != "--force" {
			return errors.New("用法 404-probe-server ha takeover [--force]")
		}
		if len(args) == 2 {
			_, _ = fmt.Fprintln(output, "正在观察租约是否保持不变（两分钟）")
			prepared, err := ha.Control(ctx, ha.RuntimeDirectory, ha.ControlRequest{Action: "force-prepare"})
			if err != nil {
				return err
			}
			reader := bufio.NewReader(io.LimitReader(input, 4096))
			node := ha.ShortName(prepared.Peer)
			if prepared.Reclaim {
				_, _ = fmt.Fprintf(output, "本机会换一个新任期并从 R2 重新装数据，现有数据库移到一旁保留。请确认另一份相同的安装已经关机。请输入本机节点名 %s。\n", node)
			} else {
				_, _ = fmt.Fprintf(output, "请确认 %s 已关机，或已停止 cloudflared，否则会两台同时运行。请输入对方节点名。\n", node)
			}
			name, err := reader.ReadString('\n')
			if name = strings.TrimSpace(name); err != nil || name != node && name != prepared.Peer {
				return errors.New("节点名不符，已取消强制接管")
			}
			if warning := lossWarning(prepared.Lag, prepared.CopyAge, prepared.Reclaim); warning != "" {
				_, _ = fmt.Fprintln(output, warning+"输入 yes 确认继续。")
				confirmation, err := reader.ReadString('\n')
				if err != nil || strings.TrimSpace(confirmation) != "yes" {
					return errors.New("已取消强制接管")
				}
			}
			request.Action, request.Token = "force", prepared.Token
		}
	}
	var cutover *ha.Cutover
	if args[0] == "takeover" {
		config, err := ha.LoadConfig(ha.ConfigPath)
		if err != nil {
			return err
		}
		watch, stopWatch := context.WithCancel(ctx)
		defer stopWatch()
		if cutover, err = ha.WatchCutover(watch, config); err != nil {
			return err
		}
	}
	reply, err := ha.Control(ctx, ha.RuntimeDirectory, request)
	if err != nil {
		if cutover != nil {
			if status, statusErr := ha.Control(ctx, ha.RuntimeDirectory, ha.ControlRequest{Action: "status"}); statusErr == nil {
				_, _ = fmt.Fprintln(output, status.Text)
			}
			return fmt.Errorf("没有切换：%w。当班机没有变时面板照常运行；解决原因后重新运行 ha takeover", err)
		}
		return err
	}
	if _, err = fmt.Fprintln(output, reply.Text); err != nil || cutover == nil {
		return err
	}
	wait, done := context.WithTimeout(ctx, 10*time.Minute)
	defer done()
	away, _, err := cutover.Wait(wait)
	if err != nil {
		return errors.New("接管请求已经发出，但面板还没有以新任期上线。用 404-probe-install ha status 查看现在谁在当班")
	}
	_, err = fmt.Fprintf(output, "切换完成，中断 %d 秒\n", int(away.Round(time.Second)/time.Second))
	return err
}

func spanText(seconds int64) string {
	if seconds < 120 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	return fmt.Sprintf("%d 分钟", (seconds+59)/60)
}

// lossWarning says what a forced takeover gives up. The lag is measured to the
// old primary's last renewal, which stops with R2 while it may still be serving,
// so the age of the copy is told as well. Restoring this node's own database
// has no other primary to speak of.
func lossWarning(lag, age int64, reclaim bool) string {
	var warning string
	switch {
	case lag < 0:
		warning = "副本落后时间未知。"
	case lag > 0:
		warning = fmt.Sprintf("接管后会丢掉旧主机最后约 %s的改动和记录。", spanText(lag))
	case reclaim:
		return ""
	default:
		warning = "按旧主机最后一次续约，副本没有落后。"
	}
	if age > 0 && !reclaim {
		warning += fmt.Sprintf("副本数据截至约 %s前；旧主机在那之后如果还在运行（例如只是连不上 R2），它写下的内容也会丢。", spanText(age))
	}
	return warning
}

func haExitStatus(err error) int {
	switch {
	case errors.Is(err, ha.ErrDuplicate):
		return ha.ExitDuplicate
	case errors.Is(err, ha.ErrDatabaseOld):
		return ha.ExitOldData
	case errors.Is(err, ha.ErrRetired):
		return ha.ExitRetired
	case errors.Is(err, ha.ErrColdStart):
		return ha.ExitColdStart
	case errors.Is(err, ha.ErrNotHolder):
		return ha.ExitNotHolder
	case errors.Is(err, ha.ErrLeaseOffline):
		return ha.ExitOffline
	case errors.Is(err, ha.ErrFenced):
		return ha.ExitFenced
	case errors.Is(err, ha.ErrDatabaseTerm):
		return ha.ExitWrongTerm
	default:
		return 1
	}
}
