package platformsupport

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/host"
)

func TestSystemNameMatchesV112(t *testing.T) {
	for _, tc := range []struct {
		name          string
		want          string
		files         map[string]string
		fallback      bool
		compareLegacy bool
	}{
		{"Debian 12", "debian 12.15", map[string]string{
			"os-release": "ID=debian\nVERSION_ID=12\n", "debian_version": "12.15\n",
			"lsb-release": "DISTRIB_ID=Debian\nDISTRIB_RELEASE=12\n",
		}, false, true},
		{"Debian 13", "debian 13.2", map[string]string{
			"os-release": "ID=debian\nVERSION_ID=13\n", "debian_version": "13.2\n",
			"lsb-release": "DISTRIB_ID=Debian\nDISTRIB_RELEASE=13\n",
		}, false, true},
		{"Debian sid", "debian forky/sid", map[string]string{
			"os-release": "ID=debian\n", "debian_version": "forky/sid\nignored\n", "lsb-release": "DISTRIB_ID=Debian\n",
		}, false, true},
		{"Short Debian version", "debian 13", map[string]string{
			"os-release": "ID=debian\n", "debian_version": "13\n",
		}, false, false},
		{"Raspbian", "raspbian 12.15", map[string]string{
			"os-release": "ID=debian\n", "debian_version": "12.15\n", "raspi-config": "#!/bin/sh\n",
		}, false, false},
		{"Missing Debian version", "debian", map[string]string{
			"os-release": "ID=debian\n", "lsb-release": "DISTRIB_ID=Debian\n",
		}, true, true},
		{"Empty Debian version", "debian", map[string]string{
			"os-release": "ID=debian\n", "debian_version": "\n", "lsb-release": "DISTRIB_ID=Debian\n",
		}, true, true},
		{"Ubuntu", "ubuntu 24.04", map[string]string{
			"os-release": "ID=ubuntu\nVERSION_ID=24.04\n", "debian_version": "trixie/sid\n",
			"lsb-release": "DISTRIB_ID=Ubuntu\nDISTRIB_RELEASE=24.04\n",
		}, true, true},
		{"Alpine", "alpine 3.24.3", map[string]string{
			"os-release": "ID=alpine\nVERSION_ID=3.24\n", "alpine-release": "3.24.3\n",
		}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for file, data := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.WithValue(context.Background(), common.EnvKey, common.EnvMap{common.HostEtcEnvKey: dir})
			info, err := host.InfoWithContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			legacy := strings.TrimSpace(strings.Join([]string{info.Platform, info.PlatformVersion}, " "))
			if legacy == "" {
				legacy = runtime.GOOS
			}
			calledFallback := false
			got := systemName(ctx, func(path string) ([]byte, error) {
				return readRelease(filepath.Join(dir, filepath.Base(path)))
			}, func(path string) (os.FileInfo, error) {
				return os.Stat(filepath.Join(dir, filepath.Base(path)))
			}, func(ctx context.Context) (string, string, string, error) {
				calledFallback = true
				return host.PlatformInformationWithContext(ctx)
			})
			if got != tc.want || (tc.compareLegacy && got != legacy) || calledFallback != tc.fallback {
				t.Fatalf("system name = %q, legacy = %q, want %q", got, legacy, tc.want)
			}
		})
	}
}
