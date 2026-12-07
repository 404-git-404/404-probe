package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1.8.0 left disk media test files behind because its uninstaller only
// recognized cache version 2. Every uninstall now asks an Agent of v1.8.0 or
// later to remove marked files, and a fresh install without root collection
// removes files an earlier uninstall left.
func TestInstallerDiskMediaCleanupDecisions(t *testing.T) {
	source := strings.TrimSuffix(strings.TrimSpace(m12InstallerSource(t)), `main "$@"`)
	var functions strings.Builder
	for _, line := range strings.Split(source, "\n") {
		if strings.HasPrefix(line, "readonly LOCAL_") || strings.HasPrefix(line, "readonly ROOT_COLLECTOR_") {
			functions.WriteString(line + "\n")
		}
	}
	for _, name := range []string{"validate_local_agent_directory", "validate_installed_binary", "uninstall_root_collector",
		"disk_media_cleanup_supported", "remove_disk_media_leftovers"} {
		signature := "\n" + name + "() {\n"
		_, rest, found := strings.Cut(source, signature)
		body, _, closed := strings.Cut(rest, "\n}\n")
		if !found || !closed {
			t.Fatalf("could not extract installer function %s", name)
		}
		functions.WriteString(signature + body + "\n}\n")
	}
	for _, tc := range []struct {
		name, entry, version, cache string
		safeBinary, failCleanup     bool
		want                        string
	}{
		{name: "uninstall/v1.8.0-without-cache", entry: "uninstall", version: "v1.8.0", safeBinary: true, want: "cleanup"},
		{name: "uninstall/v1.8.1-without-cache", entry: "uninstall", version: "v1.8.1", safeBinary: true, want: "cleanup"},
		{name: "uninstall/v1.7.0-without-cache", entry: "uninstall", version: "v1.7.0", safeBinary: true, want: ""},
		{name: "uninstall/development-build", entry: "uninstall", version: "dev", safeBinary: true, want: ""},
		{name: "uninstall/unsafe-binary", entry: "uninstall", version: "v1.8.1", want: ""},
		{name: "uninstall/v1.8.0-cache", entry: "uninstall", version: "v1.8.0", cache: `{"vda":{"version": 3,"probe":{}}}`, safeBinary: true, want: "cleanup"},
		{name: "uninstall/cleanup-failure-warns", entry: "uninstall", version: "v1.8.1", safeBinary: true, failCleanup: true, want: "cleanup note"},
		{name: "install/v1.8.1", entry: "install", version: "v1.8.1", safeBinary: true, want: "cleanup"},
		{name: "install/openrc", entry: "install-openrc", version: "v1.8.1", safeBinary: true, want: ""},
		{name: "install/failure-continues", entry: "install", version: "v1.8.1", safeBinary: true, failCleanup: true, want: "cleanup note"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootNative := t.TempDir()
			root := shellTestPath(rootNative)
			if err := os.WriteFile(filepath.Join(rootNative, "installer-fixture-go-source.sh"), []byte(installerFixtureSource(functions.String(), root)), 0600); err != nil {
				t.Fatal(err)
			}
			cleanupStatus := "0"
			if tc.failCleanup {
				cleanupStatus = "1"
			}
			safe := "0"
			if tc.safeBinary {
				safe = "1"
			}
			harness := `set -Eeuo pipefail
task_root='` + root + `'
source "$task_root/installer-fixture-go-source.sh"
SERVICE_USER=404-probe
STATE_DIRECTORY="$task_root/state"
AGENT_BINARY="$task_root/agent"
log="$task_root/calls"
: >"$log"
cat >"$AGENT_BINARY" <<'BINARY'
#!/bin/bash
case "$1" in
  version) printf '%s\n' '` + tc.version + `' ;;
  disk-media-cleanup) printf 'cleanup\n' >>"$(dirname "$0")/calls"; exit ` + cleanupStatus + ` ;;
  *) exit 2 ;;
esac
BINARY
chmod 0755 "$AGENT_BINARY"
stat() {
  local path="${*: -1}"
  if [[ "$1" == -c && "$2" == %U:%G:%a && "$path" == "$AGENT_BINARY" ]]; then
    if [[ '` + safe + `' == 1 ]]; then printf 'root:root:755\n'; else printf 'test:test:755\n'; fi
  elif [[ "$1" == -c && "$2" == %U:%G:%a && "$path" == "$ROOT_COLLECTOR_STATE" ]]; then
    printf 'root:404-probe:750\n'
  else
    command stat "$@"
  fi
}
systemctl() { case "$1" in is-active) return 1;; *) return 0;; esac; }
mountpoint() { return 1; }
die() { printf 'die: %s\n' "$*" >&2; exit 1; }
note() { printf 'note\n' >>"$log"; }
cache='` + tc.cache + `'
mkdir -p "$ROOT_COLLECTOR_STATE"
if [[ -n "$cache" ]]; then
  printf '%s\n' "$cache" >"$ROOT_COLLECTOR_STATE/disk-media.json"
fi
case '` + tc.entry + `' in
  uninstall)
    for file in checks.json security-baseline.json singbox-structure.json singbox-structure-cache.json; do
      printf '{}\n' >"$ROOT_COLLECTOR_STATE/$file"
    done
    uninstall_root_collector "$ROOT_COLLECTOR_STATE" "$SERVICE_USER"
    # Everything the root collector writes is removed, so its directory goes too.
    [[ ! -e "$ROOT_COLLECTOR_STATE" ]] ;;
  install) remove_disk_media_leftovers "$AGENT_BINARY" ;;
  install-openrc) INSTALL_INIT=openrc remove_disk_media_leftovers "$AGENT_BINARY" ;;
esac
[[ ! -e "$ROOT_COLLECTOR_STATE/disk-media.json" ]]
got="$(tr '\n' ' ' <"$log")"
[[ "${got% }" == '` + tc.want + `' ]] || { printf 'calls: %q\n' "$got" >&2; exit 1; }
`
			harnessPath := filepath.Join(rootNative, "installer-fixture-go-disk-media.sh")
			if err := os.WriteFile(harnessPath, []byte(harness), 0700); err != nil {
				t.Fatal(err)
			}
			if output, err := installerFixtureCommand(t, "bash", shellTestPath(harnessPath)).CombinedOutput(); err != nil {
				t.Fatalf("disk media cleanup decision: %v\n%s", err, output)
			}
		})
	}
}
