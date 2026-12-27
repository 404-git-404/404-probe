package systemchecks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"404-probe/internal/protocol"
)

func TestSystemUpdateRequestIsConsumedAndStrict(t *testing.T) {
	id := strings.Repeat("a", 32)
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"valid", fmt.Sprintf(`{"operation_id":%q,"requested_at":%d}`, id, now), true},
		{"unknown", fmt.Sprintf(`{"operation_id":%q,"requested_at":%d,"args":[]}`, id, now), false},
		{"wrong ID", fmt.Sprintf(`{"operation_id":"../x","requested_at":%d}`, now), false},
		{"duplicate", fmt.Sprintf(`{"operation_id":%q,"operation_id":%q,"requested_at":%d}`, id, id, now), false},
		{"case sensitive", fmt.Sprintf(`{"OPERATION_ID":%q,"requested_at":%d}`, id, now), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), SystemUpdateRequestFile)
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := consumeSystemUpdateRequest(path)
			if (err == nil) != tc.valid || tc.valid && got.OperationID != id {
				t.Fatalf("request %+v, error %v", got, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("request was not removed: %v", err)
			}
		})
	}
	t.Run("symlink rejected and unlinked", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(dir, "secret.json")
		valid := fmt.Sprintf(`{"operation_id":%q,"requested_at":%d}`, id, now)
		if err := os.WriteFile(secret, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, SystemUpdateRequestFile)
		if err := os.Symlink(secret, link); err != nil {
			t.Fatal(err)
		}
		if _, err := consumeSystemUpdateRequest(link); err == nil {
			t.Fatal("accepted symlink request")
		}
		if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("symlink was not unlinked: %v", err)
		}
		if data, err := os.ReadFile(secret); err != nil || string(data) != valid {
			t.Fatalf("symlink target was modified: %q %v", data, err)
		}
	})
	t.Run("oversized rejected and deleted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), SystemUpdateRequestFile)
		oversized := fmt.Sprintf(`{"operation_id":%q,"requested_at":%d}%s`, id, now, strings.Repeat(" ", 1025))
		if err := os.WriteFile(path, []byte(oversized), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := consumeSystemUpdateRequest(path); err == nil {
			t.Fatal("accepted oversized request")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("oversized request was not removed: %v", err)
		}
	})
}

func TestSystemUpdateAptErrorsAndFixedCommands(t *testing.T) {
	upgradeArgs := []string{"-y", "-o", "DPkg::Lock::Timeout=300", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "upgrade", "--with-new-pkgs"}
	for _, code := range []string{"rate_limited", "disk_fault", "low_space", "agent_upgrading", "apt_update_failed", "major_version_change", "dpkg_locked", "upgrade_failed", "timeout", ""} {
		t.Run(code, func(t *testing.T) {
			now := time.Now()
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if code == "rate_limited" {
				if err := writeJSON(filepath.Join(dir, SystemUpdateAttemptFile), now.Add(-time.Minute).UnixMilli(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if code == "disk_fault" {
				if err := os.WriteFile(filepath.Join(dir, SystemUpdateDiskFault), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var argsSeen [][]string
			env := updateEnvironment{
				now: now, major: 13, state: dir, root: dir,
				hasFreeSpace: func(string) bool { return code != "low_space" },
				upgrading:    func() bool { return code == "agent_upgrading" },
				run: func(_ context.Context, out io.Writer, args ...string) error {
					argsSeen = append(argsSeen, args)
					switch args[0] {
					case "update":
						if code == "apt_update_failed" {
							return errors.New("apt update exited")
						}
					case "-s":
						version := "13.8+deb13u1"
						if code == "major_version_change" {
							version = "14"
						}
						fmt.Fprintf(out, "Inst base-files [13.8] (%s Debian:stable [amd64])\n", version)
					case "-y":
						switch code {
						case "dpkg_locked":
							fmt.Fprintln(out, "E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend)")
							return errors.New("apt exited")
						case "upgrade_failed":
							return errors.New("apt exited")
						case "timeout":
							cancel()
							return context.Canceled
						}
					}
					return nil
				},
			}
			var result protocol.SystemUpdateResult
			if got := executeSystemUpdate(ctx, &result, env); got != code {
				t.Fatalf("error code %q, want %q", got, code)
			}
			if code == "" {
				if !reflect.DeepEqual(argsSeen, [][]string{{"update"}, {"-s", "upgrade", "--with-new-pkgs"}, upgradeArgs}) || result.UpgradedCount != 1 {
					t.Fatalf("commands=%v result=%+v", argsSeen, result)
				}
			}
		})
	}
}

func TestSystemUpdateSimulationAndOutputLimits(t *testing.T) {
	simulation := &updateSimulation{major: 13}
	for i := range 505 {
		fmt.Fprintf(simulation, "Inst package-%d [1] (2 Debian:test [amd64])\n", i)
	}
	fmt.Fprint(simulation, "Inst base-files:amd64 [13.1] (1:14.0 Debian:test [amd64])")
	simulation.consumeLine()
	if simulation.count != 506 || len(simulation.names) != 500 || simulation.names[499] != "package-499" || !simulation.majorChange {
		t.Fatalf("parsed count %d, names %d, major change %v", simulation.count, len(simulation.names), simulation.majorChange)
	}
	for version, expected := range map[string]int{"13.9+deb13u1": 13, "1:13.9": 13, "14": 14, "99~rc3": 99, "invalid": 0} {
		if got := baseFilesMajor(version); got != expected {
			t.Fatalf("%s: major=%d want=%d", version, got, expected)
		}
	}
	tail := &updateLog{}
	fmt.Fprint(tail, strings.Repeat("a", 100000), "tail")
	fmt.Fprint(tail, " end")
	got := truncateUpdateLog(tail.data)
	if len(got) != 64<<10 || !strings.HasSuffix(got, "tail end") {
		t.Fatalf("unexpected log tail size %d or suffix %q", len(got), got[len(got)-8:])
	}
	for _, tc := range []struct {
		name   string
		pad    int
		sample string
	}{
		{"cjk-3byte-split-1", 1, "中文测试"},
		{"cjk-3byte-split-2", 2, "中文测试"},
		{"emoji-4byte-split", 1, "🚀更新完成"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logBuf := &updateLog{}
			// Build > 64 KiB so the 64 KiB boundary lands inside a multi-byte rune.
			chunk := strings.Repeat(tc.sample, 8000)
			fmt.Fprint(logBuf, strings.Repeat("x", tc.pad), chunk)
			out := truncateUpdateLog(logBuf.data)
			if len(out) > protocol.MaxUpdateLogBytes || len(out) < protocol.MaxUpdateLogBytes-utf8.UTFMax {
				t.Fatalf("truncated length %d out of expected range", len(out))
			}
			if !utf8.ValidString(out) {
				t.Fatal("truncated log is not valid UTF-8")
			}
			if strings.HasPrefix(out, "?") {
				t.Fatalf("truncated log produced leading replacement rune: %q", out[:min(len(out), 16)])
			}
			if !strings.HasSuffix(out, tc.sample) {
				t.Fatalf("truncated log lost trailing suffix: %q", out[max(0, len(out)-32):])
			}
		})
	}
}

func TestSystemUpdateRetriesOnlyDownloadFailure(t *testing.T) {
	const failure = "E: Failed to fetch https://packages.sagernet.org/apt/pool/main/s/sing-box/sing-box_1.14.11_amd64.deb  404  Not Found"
	for _, tc := range []struct {
		name, otherError string
		retry            bool
		want             string
	}{
		{"download only", "", true, "upgrade_failed"},
		{"download and lock", "E: Could not get lock /var/lib/dpkg/lock-frontend", false, "dpkg_locked"},
		{"download and lock without error prefix", "Could not get lock /var/lib/dpkg/lock-frontend", false, "dpkg_locked"},
		{"download and dpkg error", "dpkg: error processing package sudo (--configure):", false, "upgrade_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			upgrades, sims := 0, 0
			var deadline time.Time
			var result protocol.SystemUpdateResult
			env := updateEnvironment{
				now: time.Now(), major: 13, state: dir, root: dir,
				hasFreeSpace: func(string) bool { return true },
				upgrading:    func() bool { return false },
				run: func(ctx context.Context, out io.Writer, args ...string) error {
					switch args[0] {
					case "-s":
						sims++
						fmt.Fprintln(out, "Inst sing-box [1.14.10] (1.14.11 SagerNet:stable [amd64])")
						if sims == 1 {
							fmt.Fprintln(out, "Inst sudo [1.9.16] (1.9.17 Debian:stable-security [amd64])")
						}
					case "-y":
						upgrades++
						at, ok := ctx.Deadline()
						if !ok {
							t.Fatal("upgrade has no time limit")
						}
						if upgrades == 1 {
							deadline = at
							fmt.Fprintln(out, failure)
							fmt.Fprintln(out, tc.otherError)
							return errors.New("exit status 100")
						}
						if !deadline.Equal(at) || !slices.Contains(args, "--fix-missing") {
							t.Fatalf("retry arguments or shared deadline: %v %v %v", args, deadline, at)
						}
						fmt.Fprintln(out, strings.Repeat("installation output\n", 7000))
					}
					return nil
				},
			}
			if code := executeSystemUpdate(t.Context(), &result, env); code != tc.want {
				t.Fatalf("code=%q want %q", code, tc.want)
			}
			if tc.retry {
				if upgrades != 2 || sims != 2 || result.UpgradedCount != 1 || !slices.Equal(result.Packages, []string{"sudo"}) {
					t.Fatalf("commands: %d upgrades, %d simulations, result=%+v", upgrades, sims, result)
				}
				if !strings.HasSuffix(result.LogTail, failure+"\n") {
					t.Fatal("download error was not replayed at the end of the log tail")
				}
			} else if upgrades != 1 || sims != 1 || result.UpgradedCount != 0 {
				t.Fatalf("unexpected retry: %d upgrades, %d simulations, count=%d", upgrades, sims, result.UpgradedCount)
			}
		})
	}
}

func TestSystemUpdateUnitInstallPreflight(t *testing.T) {
	for _, local := range []bool{false, true} {
		dir := t.TempDir()
		systemctl := func(context.Context, ...string) error {
			t.Error("systemctl invoked with no collector or unsafe unit")
			return nil
		}
		if err := installSystemUpdateUnits(t.Context(), dir, local, systemctl); err != nil {
			t.Fatal(err)
		}
		_, root := systemUpdateDirectories(local)
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(root)+".timer"), nil, 0644); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, systemUpdateName(local)+".path")
		if err := os.Symlink("missing", path); err != nil {
			t.Fatal(err)
		}
		if err := installSystemUpdateUnits(t.Context(), dir, local, systemctl); err == nil {
			t.Fatal("allowed a symlink target")
		}
		if _, err := os.Stat(filepath.Join(dir, systemUpdateName(local)+".service")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preflight failed after writing the service: %v", err)
		}
	}
}

func TestSystemUpdateUnitInstallSuccessIdempotentAndRollback(t *testing.T) {
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	for _, local := range []bool{false, true} {
		dir := t.TempDir()
		_, root := systemUpdateDirectories(local)
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(root)+".timer"), nil, 0644); err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		var chownCalls int
		fakeChown := func(_ *os.File, gotUID, gotGID int) error {
			chownCalls++
			if gotUID != int(uid) || gotGID != int(gid) {
				return fmt.Errorf("unexpected chown %d:%d", gotUID, gotGID)
			}
			return nil
		}
		systemctl := func(_ context.Context, args ...string) error {
			calls = append(calls, args)
			return nil
		}
		if err := installSystemUpdateUnitsWithOwner(t.Context(), dir, local, uid, gid, fakeChown, systemctl); err != nil {
			t.Fatal(err)
		}
		name := systemUpdateName(local)
		wantPath, wantService := systemUpdateUnits(local)
		gotService, err := os.ReadFile(filepath.Join(dir, name+".service"))
		if err != nil || string(gotService) != wantService {
			t.Fatalf("service mismatch: %v", err)
		}
		gotPath, err := os.ReadFile(filepath.Join(dir, name+".path"))
		if err != nil || string(gotPath) != wantPath {
			t.Fatalf("path mismatch: %v", err)
		}
		wantCalls := [][]string{{"daemon-reload"}, {"enable", "--now", name + ".path"}}
		if !reflect.DeepEqual(calls, wantCalls) || chownCalls != 2 {
			t.Fatalf("calls=%v chown=%d", calls, chownCalls)
		}
		serviceInfo1, err := os.Lstat(filepath.Join(dir, name+".service"))
		if err != nil || serviceInfo1.Mode().Perm() != 0644 {
			t.Fatalf("service info: %v", err)
		}
		pathInfo1, err := os.Lstat(filepath.Join(dir, name+".path"))
		if err != nil || pathInfo1.Mode().Perm() != 0644 {
			t.Fatalf("path info: %v", err)
		}
		// Second run must be idempotent: neither unit is rewritten.
		calls = nil
		chownCalls = 0
		if err := installSystemUpdateUnitsWithOwner(t.Context(), dir, local, uid, gid, fakeChown, systemctl); err != nil {
			t.Fatal(err)
		}
		if chownCalls != 0 {
			t.Fatalf("idempotent reinstall rewrote %d unit(s)", chownCalls)
		}
		serviceInfo2, _ := os.Lstat(filepath.Join(dir, name+".service"))
		pathInfo2, _ := os.Lstat(filepath.Join(dir, name+".path"))
		if serviceInfo1.Sys().(*syscall.Stat_t).Ino != serviceInfo2.Sys().(*syscall.Stat_t).Ino ||
			pathInfo1.Sys().(*syscall.Stat_t).Ino != pathInfo2.Sys().(*syscall.Stat_t).Ino {
			t.Fatal("idempotent reinstall replaced existing unit inode")
		}
		// If enable --now fails after creating a new path unit, the newly written path is removed.
		failDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(failDir, filepath.Base(root)+".timer"), nil, 0644); err != nil {
			t.Fatal(err)
		}
		failSystemctl := func(_ context.Context, args ...string) error {
			if len(args) > 0 && args[0] == "enable" {
				return errors.New("enable failed")
			}
			return nil
		}
		if err := installSystemUpdateUnitsWithOwner(t.Context(), failDir, local, uid, gid, fakeChown, failSystemctl); err == nil {
			t.Fatal("expected systemctl failure")
		}
		if _, err := os.Lstat(filepath.Join(failDir, name+".path")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed setup left path unit behind: %v", err)
		}
	}
}
