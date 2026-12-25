package systemchecks

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestPackageCheckSimulationAndHeldPackages(t *testing.T) {
	const simulation = "Inst new-dependency (2 Debian:stable-security [amd64])\n" +
		"Inst ready [1] (2 Debian:stable-security [amd64])\n" +
		"Inst multi:i386 [1] (2 Debian:stable [i386])\n"
	aptList := "Listing...\nready/stable-security 2 amd64 [upgradable from: 1]\n" +
		"multi/stable 2 i386 [upgradable from: 1]\n" +
		"multi/stable 2 amd64 [upgradable from: 1]\n"
	for i := range protocol.MaxHeldBackNames + 1 {
		aptList += fmt.Sprintf("held-%d/stable 2 amd64 [upgradable from: 1]\n", i)
	}
	check := checkPackageFixture(t, t.TempDir(), simulation, aptList)
	if check.Status != protocol.CheckOK || check.Upgradable != 2 || check.Security != 1 ||
		!reflect.DeepEqual(check.Names, []string{"ready", "multi:i386"}) || check.HeldBack != protocol.MaxHeldBackNames+2 ||
		len(check.HeldBackNames) != protocol.MaxHeldBackNames || check.HeldBackNames[0] != "multi" {
		t.Fatalf("unexpected package check: %+v", check)
	}
}

func TestPackageCheckAPTListsTimestamp(t *testing.T) {
	lists := t.TempDir()
	mtime := time.Unix(1700000000, 123000000)
	add := func(name string, when time.Time) {
		t.Helper()
		path := filepath.Join(lists, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	add("first_Release", mtime)
	add("latest_Release", mtime.Add(time.Hour))
	add("ignored_Packages", mtime.Add(2*time.Hour))
	if got := aptListsUpdatedAt(lists); got != mtime.Add(time.Hour).UnixMilli() {
		t.Fatalf("Release fallback = %d", got)
	}
	add("first_InRelease", mtime.Add(-time.Hour))
	add("latest_InRelease", mtime)
	if got := aptListsUpdatedAt(lists); got != mtime.UnixMilli() {
		t.Fatalf("InRelease timestamp = %d", got)
	}
}

func checkPackageFixture(t *testing.T, lists, simulation, output string) protocol.PackageCheck {
	t.Helper()
	now := time.Now()
	check := readPackageCheck(t.Context(), lists, t.TempDir(), func() time.Time { return now },
		func(_ context.Context, w io.Writer, args ...string) error {
			if strings.Join(args, " ") != "-s upgrade --with-new-pkgs" {
				t.Fatalf("simulation args: %v", args)
			}
			_, err := io.WriteString(w, simulation)
			return err
		},
		func(_ context.Context, command string, args ...string) (string, error) {
			if command != "/usr/bin/apt" || strings.Join(args, " ") != "list --upgradable" {
				t.Fatalf("list command: %q %v", command, args)
			}
			return output, nil
		},
	)
	if err := check.Validate(); err != nil || check.CheckedAt != now.UnixMilli() {
		t.Fatalf("invalid package check: %+v %v", check, err)
	}
	return check
}
