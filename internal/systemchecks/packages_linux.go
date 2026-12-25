package systemchecks

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

func readPackageCheck(ctx context.Context, lists, aptLogDir string, now func() time.Time, simulate func(context.Context, io.Writer, ...string) error, list commandRunner) protocol.PackageCheck {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result := protocol.PackageCheck{
		Status:         protocol.CheckError,
		ListsUpdatedAt: aptListsUpdatedAt(lists),
		CheckedAt:      now().UnixMilli(),
		LastUpdate:     ReadLastAptHistoryUpdate(aptLogDir, time.Local),
	}
	upgrades := make(map[string]struct{})
	simulation := &updateSimulation{upgrades: upgrades}
	if err := simulate(ctx, simulation, "-s", "upgrade", "--with-new-pkgs"); err != nil {
		return result
	}
	simulation.consumeLine()
	output, err := list(ctx, "/usr/bin/apt", "list", "--upgradable")
	if err != nil {
		return result
	}
	result.Status = protocol.CheckOK
	result.Upgradable, result.Security = simulation.count, simulation.security
	result.Names = simulation.names[:min(len(simulation.names), protocol.MaxUpgradableNames)]
	for line := range strings.SplitSeq(output, "\n") {
		name, suites, ok := strings.Cut(line, "/")
		if !ok || !strings.Contains(suites, "[upgradable from:") || !protocol.ValidPackageName(name) {
			continue
		}
		fields := strings.Fields(suites)
		if len(fields) < 3 {
			continue
		}
		if _, found := upgrades[aptPackageKey(name, fields[2])]; found {
			continue
		}
		if _, unqualified := upgrades[name]; unqualified {
			continue
		}
		result.HeldBack++
		if len(result.HeldBackNames) < protocol.MaxHeldBackNames {
			result.HeldBackNames = append(result.HeldBackNames, name)
		}
	}
	return result
}

func aptPackageKey(name, arch string) string {
	if arch == "" || strings.Contains(name, ":") {
		return name
	}
	return name + ":" + arch
}

func aptListsUpdatedAt(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var inRelease, release int64
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		in := strings.HasSuffix(name, "_InRelease")
		if !in && !strings.HasSuffix(name, "_Release") {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if in {
			inRelease = max(inRelease, info.ModTime().UnixMilli())
		} else {
			release = max(release, info.ModTime().UnixMilli())
		}
	}
	if inRelease != 0 {
		return inRelease
	}
	return release
}
