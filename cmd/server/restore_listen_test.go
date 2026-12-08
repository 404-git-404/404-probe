package main

import "testing"

func TestRestoreProbeAddressFollowsServiceListen(t *testing.T) {
	envText := `PROBE_404_WEB_PUBLIC_ORIGIN=https://panel.example "QUOTED=a b"`
	fileText := "# comment\nexport PROBE_404_LISTEN='127.0.0.1:33444'\nEMPTY=\n"
	env := map[string]string{}
	parseRestoreEnvironment(envText, env, false)
	parseRestoreEnvironment(fileText, env, true)
	parseRestoreEnvironment(`"BAD_HOST=bad host:80"`, env, false)
	if env["QUOTED"] != "a b" || env["PROBE_404_LISTEN"] != "127.0.0.1:33444" || env["PROBE_404_WEB_PUBLIC_ORIGIN"] != "https://panel.example" {
		t.Fatalf("environment = %#v", env)
	}
	files := restoreEnvironmentFiles("/etc/404-probe/server.env (ignore_errors=no)\n-/etc/default/extra (ignore_errors=yes)\n")
	if len(files) != 2 || files[0] != "/etc/404-probe/server.env" || files[1] != "/etc/default/extra" {
		t.Fatalf("environment files = %#v", files)
	}
	for _, tc := range []struct{ command, want string }{
		{"{ path=/usr/local/bin/404-probe-server ; argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:33333 --db /var/lib/404-probe/404-probe.db --web-public-origin ${PROBE_404_WEB_PUBLIC_ORIGIN} ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }", "127.0.0.1:33333"},
		{"{ path=/usr/local/bin/404-probe-server ; argv[]=/usr/local/bin/404-probe-server serve --listen=[::1]:9000 ; ignore_errors=no }", "[::1]:9000"},
		{"{ path=/usr/local/bin/404-probe-server ; argv[]=/usr/local/bin/404-probe-server serve --listen ${PROBE_404_LISTEN} ; ignore_errors=no }", "127.0.0.1:33444"},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen $PROBE_404_LISTEN ;", "127.0.0.1:33444"},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen :9090 ;", "127.0.0.1:9090"},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 0.0.0.0:9091 ;", "127.0.0.1:9091"},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen [::]:9092 ;", "[::1]:9092"},
		{`  args=(serve --listen 127.0.0.1:8181 --db "${STATE_DIRECTORY}/404-probe.db")`, "127.0.0.1:8181"},
		// Unreadable or unresolvable configurations keep the installer default.
		{"argv[]=/usr/local/bin/404-probe-server serve --listen ${MISSING} ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --db x ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1 ;", defaultRestoreProbeAddress},
		{"", defaultRestoreProbeAddress},
		// Ports must be decimal 1-65535 and the host must form a valid URL.
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:abc ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:0 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:65536 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:+80 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:065535 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen 127.0.0.1:65535 ;", "127.0.0.1:65535"},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen $BAD_HOST ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen user@127.0.0.1:80 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen a/b:80 ;", defaultRestoreProbeAddress},
		{"argv[]=/usr/local/bin/404-probe-server serve --listen a?b:80 ;", defaultRestoreProbeAddress},
	} {
		got := defaultRestoreProbeAddress
		if listen, ok := restoreListenFromExecStart(tc.command, env); ok {
			if address, valid := restoreProbeAddress(listen); valid {
				got = address
			}
		}
		if got != tc.want {
			t.Errorf("%q: probe address = %q, want %q", tc.command, got, tc.want)
		}
	}
}
