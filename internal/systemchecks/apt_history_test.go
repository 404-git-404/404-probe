package systemchecks

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestReadLastAptHistoryUpdate(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	ts := func(s string) int64 {
		t.Helper()
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.UnixMilli()
	}

	t.Run("manual_and_ignores_install_and_incomplete", func(t *testing.T) {
		dir := t.TempDir()
		content := `Start-Date: 2026-12-20  10:00:00
Commandline: apt-get upgrade -y
Upgrade: curl:amd64 (8.11.0-1, 8.11.1-1)
End-Date: 2026-12-20  10:00:12

Start-Date: 2026-12-21  22:09:42
Commandline: apt upgrade
Requested-By: root (0)
Upgrade: libssl3t64:amd64 (3.0.15-1~deb13u1, 3.0.15-1~deb13u2), openssl:amd64 (3.0.15-1~deb13u1, 3.0.15-1~deb13u2), ca-certificates:amd64 (20240203, 20250419)
End-Date: 2026-12-21  22:10:05

Start-Date: 2026-12-21  22:15:00
Commandline: apt install htop
Install: htop:amd64 (3.3.0-1)
End-Date: 2026-12-21  22:15:03

Start-Date: 2026-12-21  22:20:00
Commandline: apt upgrade
Upgrade: bash:amd64 (5.2-1, 5.2-2)
`
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-21 22:10:05") || got.UpgradedCount != 3 || got.Source != protocol.HostUpdateManual || got.Failed {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("unattended_upgrade_auto", func(t *testing.T) {
		dir := t.TempDir()
		content := `Start-Date: 2026-12-21  06:15:01
Commandline: /usr/bin/unattended-upgrade
Upgrade: tzdata:amd64 (2025a-1, 2025b-1)
End-Date: 2026-12-21  06:15:10
`
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-21 06:15:10") || got.UpgradedCount != 1 || got.Source != protocol.HostUpdateAuto || got.Failed {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("upgrade_with_error", func(t *testing.T) {
		dir := t.TempDir()
		content := `Start-Date: 2026-12-21  23:00:00
Commandline: apt-get upgrade -y
Upgrade: libc6:amd64 (2.40-1, 2.40-2), libc-bin:amd64 (2.40-1, 2.40-2)
Error: Sub-process /usr/bin/dpkg returned an error code (1)
End-Date: 2026-12-21  23:00:45
`
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-21 23:00:45") || got.UpgradedCount != 2 || got.Source != protocol.HostUpdateManual || !got.Failed {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("rotated_fallback_to_gz", func(t *testing.T) {
		dir := t.TempDir()
		// Current log has only an Install stanza after rotation.
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte("Start-Date: 2026-12-22  01:00:00\nInstall: jq:amd64 (1.7-1)\nEnd-Date: 2026-12-22  01:00:02\n"), 0644); err != nil {
			t.Fatal(err)
		}
		var gzBuf bytes.Buffer
		zw := gzip.NewWriter(&gzBuf)
		_, _ = zw.Write([]byte("Start-Date: 2026-12-19  14:00:00\nCommandline: /usr/bin/unattended-upgrade\nUpgrade: openssl:amd64 (3.0-1, 3.0-2)\nEnd-Date: 2026-12-19  14:00:20\n"))
		_ = zw.Close()
		if err := os.WriteFile(filepath.Join(dir, "history.log.1.gz"), gzBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-19 14:00:20") || got.UpgradedCount != 1 || got.Source != protocol.HostUpdateAuto {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("missing_and_corrupt_files", func(t *testing.T) {
		dir := t.TempDir()
		if got := ReadLastAptHistoryUpdate(dir, loc); got != nil {
			t.Fatalf("missing files returned %+v", got)
		}
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte("not-a-valid-apt-log\nUpgrade: broken (unclosed\nEnd-Date: invalid\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "history.log.1.gz"), []byte("not-gzip-bytes"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := ReadLastAptHistoryUpdate(dir, loc); got != nil {
			t.Fatalf("corrupt files returned %+v", got)
		}
	})

	t.Run("oversized_plain_file_reads_tail_1mib", func(t *testing.T) {
		dir := t.TempDir()
		oldStanza := "Start-Date: 2026-01-01  00:00:00\nCommandline: apt upgrade\nUpgrade: oldpkg:amd64 (1, 2)\nEnd-Date: 2026-01-01  00:00:05\n\n"
		padding := strings.Repeat("Start-Date: 2026-06-01  00:00:00\nInstall: pad:amd64 (1.0)\nEnd-Date: 2026-06-01  00:00:01\n\n", 18000)
		finalStanza := "Start-Date: 2026-12-21  18:00:00\nCommandline: apt-get upgrade -y\nUpgrade: nginx:amd64 (1.26-1, 1.26-2)\nEnd-Date: 2026-12-21  18:00:30\n"
		full := oldStanza + padding + finalStanza
		if len(full) <= aptHistoryTailLimit {
			t.Fatalf("fixture too small: %d", len(full))
		}
		if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte(full), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-21 18:00:30") || got.UpgradedCount != 1 || got.Source != protocol.HostUpdateManual {
			t.Fatalf("oversized plain got = %+v", got)
		}
	})

	t.Run("oversized_gzip_file_reads_tail_1mib", func(t *testing.T) {
		dir := t.TempDir()
		padding := strings.Repeat("Start-Date: 2026-06-01  00:00:00\nInstall: pad:amd64 (1.0)\nEnd-Date: 2026-06-01  00:00:01\n\n", 18000)
		finalStanza := "Start-Date: 2026-12-20  08:00:00\nCommandline: /usr/bin/unattended-upgrade\nUpgrade: systemd:amd64 (256-1, 256-2)\nEnd-Date: 2026-12-20  08:00:15\n"
		var gzBuf bytes.Buffer
		zw := gzip.NewWriter(&gzBuf)
		_, _ = zw.Write([]byte(padding + finalStanza))
		_ = zw.Close()
		if err := os.WriteFile(filepath.Join(dir, "history.log.1.gz"), gzBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
		got := ReadLastAptHistoryUpdate(dir, loc)
		if got == nil || got.FinishedAt != ts("2026-12-20 08:00:15") || got.UpgradedCount != 1 || got.Source != protocol.HostUpdateAuto {
			t.Fatalf("oversized gzip got = %+v", got)
		}
	})
}

func TestDetectHypervisor(t *testing.T) {
	dir := t.TempDir()
	pve := filepath.Join(dir, "pveversion")
	container := filepath.Join(dir, "container")

	if got := detectHypervisor(pve, container); got != "" {
		t.Fatalf("without pveversion: got %q, want empty", got)
	}
	if err := os.WriteFile(pve, []byte("#!/usr/bin/perl\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := detectHypervisor(pve, container); got != "pve" {
		t.Fatalf("with pveversion: got %q, want pve", got)
	}
	if err := os.WriteFile(container, []byte("lxc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := detectHypervisor(pve, container); got != "" {
		t.Fatalf("inside container: got %q, want empty", got)
	}
}

func TestAptHistoryMergesUnattendedSteps(t *testing.T) {
	loc := time.UTC
	stanza := func(start, end, command string, lines ...string) string {
		return "Start-Date: 2026-12-21  " + start + "\nCommandline: " + command + "\n" +
			strings.Join(lines, "\n") + "\nEnd-Date: 2026-12-21  " + end + "\n\n"
	}
	const auto, manual = "/usr/bin/unattended-upgrade", "apt-get upgrade -y"
	upgrade := func(names ...string) string {
		var entries []string
		for _, name := range names {
			entries = append(entries, name+":amd64 (1.0-1, 1.0-2)")
		}
		return "Upgrade: " + strings.Join(entries, ", ")
	}
	cases := []struct {
		name   string
		log    string
		end    string
		count  int
		source string
		failed bool
	}{
		{"steps_of_one_run", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:00:11", "06:00:20", auto, upgrade("b", "c")) +
			stanza("06:00:21", "06:00:30", auto, upgrade("d")), "06:00:30", 4, protocol.HostUpdateAuto, false},
		{"same_package_counted_once", stanza("06:00:00", "06:00:10", auto, upgrade("a", "b")) +
			stanza("06:00:11", "06:00:20", auto, upgrade("b")), "06:00:20", 2, protocol.HostUpdateAuto, false},
		{"error_in_an_earlier_step", stanza("06:00:00", "06:00:10", auto, upgrade("a"), "Error: dpkg returned an error code (1)") +
			stanza("06:00:11", "06:00:20", auto, upgrade("b")), "06:00:20", 2, protocol.HostUpdateAuto, true},
		{"exactly_ten_minutes", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:10:10", "06:10:20", auto, upgrade("b")), "06:10:20", 2, protocol.HostUpdateAuto, false},
		{"over_ten_minutes", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:10:11", "06:10:20", auto, upgrade("b")), "06:10:20", 1, protocol.HostUpdateAuto, false},
		{"remove_and_install_do_not_break", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:08:00", "06:08:10", auto, "Remove: old:amd64 (1)") +
			stanza("06:16:00", "06:16:10", auto, "Install: new:amd64 (1)") +
			stanza("06:24:00", "06:24:10", auto, upgrade("b")) +
			stanza("06:24:11", "06:24:20", auto, "Remove: older:amd64 (1)"), "06:24:10", 2, protocol.HostUpdateAuto, false},
		{"manual_record_breaks_the_run", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:00:11", "06:00:12", "apt install jq", "Install: jq:amd64 (1)") +
			stanza("06:00:13", "06:00:20", auto, upgrade("b")), "06:00:20", 1, protocol.HostUpdateAuto, false},
		{"manual_is_never_merged", stanza("06:00:00", "06:00:10", manual, upgrade("a")) +
			stanza("06:00:11", "06:00:20", manual, upgrade("b")), "06:00:20", 1, protocol.HostUpdateManual, false},
		{"auto_before_manual_is_not_merged", stanza("06:00:00", "06:00:10", auto, upgrade("a")) +
			stanza("06:00:11", "06:00:20", manual, upgrade("b")), "06:00:20", 1, protocol.HostUpdateManual, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "history.log"), []byte(c.log), 0644); err != nil {
				t.Fatal(err)
			}
			end, err := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-21 "+c.end, loc)
			if err != nil {
				t.Fatal(err)
			}
			want := protocol.HostPackageUpdate{FinishedAt: end.UnixMilli(), UpgradedCount: c.count, Source: c.source, Failed: c.failed}
			if got := ReadLastAptHistoryUpdate(dir, loc); got == nil || *got != want {
				t.Fatalf("got = %+v, want %+v", got, want)
			}
		})
	}
}
