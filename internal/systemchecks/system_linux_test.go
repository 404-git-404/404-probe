package systemchecks

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestReadRebootPackages(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "run", "reboot-required.pkgs")
	fallback := filepath.Join(dir, "var", "run", "reboot-required.pkgs")
	for _, path := range []string{primary, fallback} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want []string, more bool) {
		t.Helper()
		got, truncated := readRebootPackages(primary, fallback)
		if !reflect.DeepEqual(got, want) || truncated != more {
			t.Fatalf("got %q (%t truncated), want %q (%t truncated)", got, truncated, want, more)
		}
	}
	check(nil, false)
	write(fallback, "fallback-package\n")
	check([]string{"fallback-package"}, false)
	long := strings.Repeat("a", 900)
	write(primary, " linux-image-6.12.x-amd64\r\n\nlibc6\nlibc6\n \n"+long+"\nlibssl3\n")
	check([]string{"linux-image-6.12.x-amd64", "libc6", long[:protocol.MaxRebootPackageBytes], "libssl3"}, false)
	write(primary, strings.Repeat(" ", rebootPackageLineLimit)+"discarded\nkept\n")
	check([]string{"kept"}, false)
	write(primary, "libc6\n"+strings.Repeat(" ", rebootPackageFileLimit-8)+"cut-across-limit\nnot-read\n")
	check([]string{"libc6"}, true)
	write(primary, "libc6\n"+strings.Repeat("b", 70_000)+"\nnot-read\n")
	check([]string{"libc6", strings.Repeat("b", protocol.MaxRebootPackageBytes)}, true)
	var packages []string
	for i := range protocol.MaxRebootPackages {
		packages = append(packages, fmt.Sprintf("package-%d", i))
	}
	full := strings.Join(packages, "\n")
	write(primary, full+"\npackage-0\n")
	check(packages, false)
	write(primary, full+"\npackage-overflow\n")
	check(packages, true)
	write(primary, "\n")
	check(nil, false)
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(primary, 0700); err != nil {
		t.Fatal(err)
	}
	check(nil, false)
}

func TestCertificateScannerLimitsAndPrivacy(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	makeCert := func(serial int64, domain string, expires time.Time, ca bool) []byte {
		t.Helper()
		template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: domain},
			NotBefore: now.AddDate(-1, 0, 0), NotAfter: expires, DNSNames: []string{domain}, IsCA: ca, BasicConstraintsValid: true}
		raw, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	write := func(name string, data []byte) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	chain := func(raw []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}) }
	warn := makeCert(1, "warning.example.test", now.Add(5*24*time.Hour), false)
	expired := makeCert(2, "expired.example.test", now.Add(-time.Hour), false)
	normal := makeCert(3, "normal.example.test", now.Add(30*24*time.Hour), false)
	ca := makeCert(4, "ca.example.test", now.Add(80*24*time.Hour), true)
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	write("fullchain.pem", bytes.Join([][]byte{privatePEM, chain(warn), chain(ca)}, nil))
	write("private-only.pem", privatePEM)
	write("duplicate.crt", chain(warn))
	write("a/b/c/d/e/expired.cer", expired)
	write("a/b/c/d/e/f/too-deep.crt", chain(makeCert(5, "deep.example.test", now, false)))
	write("a/b/normal.crt", chain(normal))
	write("blocked/deeper/supplement.pem", chain(makeCert(6, "blocked.example.test", now.Add(10*24*time.Hour), false)))
	blocked := filepath.Join(root, "blocked")
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	result, _ := scanCertificateSubtrees(t.Context(), []string{root}, []string{root})
	want := []string{"expired.example.test", "warning.example.test", "normal.example.test"}
	unreadable := 1
	if os.Geteuid() == 0 {
		want = []string{"expired.example.test", "warning.example.test", "blocked.example.test", "normal.example.test"}
		unreadable = 0
	}
	var domains []string
	for _, cert := range result.Certificates {
		domains = append(domains, cert.Domains)
	}
	if !reflect.DeepEqual(domains, want) || result.UnreadableCount != unreadable {
		t.Fatalf("certificates = %+v", result)
	}
	if unreadable > 0 && !reflect.DeepEqual(result.Unreadable, []string{blocked}) {
		t.Fatal(result.Unreadable)
	}
	if err := os.Chmod(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	supplement, _ := scanCertificateSubtrees(t.Context(), []string{root}, []string{blocked})
	link := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	resolved, _ := scanCertificateSubtrees(t.Context(), []string{link}, []string{blocked})
	if len(resolved.Certificates) != 1 || resolved.Certificates[0].Domains != "blocked.example.test" {
		t.Fatal(resolved)
	}
	combined := mergeCertificates(result, supplement)
	if len(combined.Certificates) != 4 || combined.UnreadableCount != 0 || combined.Certificates[2].Domains != "blocked.example.test" {
		t.Fatal(combined)
	}
}

func TestCertificateCacheRescansOnChangeAndFallsBackToInterval(t *testing.T) {
	for _, agent := range []bool{true, false} {
		name := "root"
		if agent {
			name = "agent"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now().Truncate(time.Second)
			root := t.TempDir()
			roots := []string{root}
			cacheFile := filepath.Join(t.TempDir(), "certificate-cache.json")
			var memory certificateCache
			calls := 0
			scanner := func(ctx context.Context, roots, subtrees []string) (protocol.CertificateScan, []string) {
				calls++
				return scanCertificateSubtrees(ctx, roots, subtrees)
			}
			check := func(elapsed time.Duration, expectedCalls int, expiry time.Time) {
				t.Helper()
				var result protocol.CertificateScan
				if agent {
					memory.refresh(t.Context(), now.Add(elapsed), "test", roots, roots, true, scanner)
					result = memory.Scan
				} else {
					var err error
					result, err = collectRootCertificates(t.Context(), cacheFile, now.Add(elapsed), "test", roots, roots, scanner)
					if err != nil {
						t.Fatal(err)
					}
				}
				if calls != expectedCalls {
					t.Fatalf("at %v got %d scans, want %d", elapsed, calls, expectedCalls)
				}
				if expiry.IsZero() && len(result.Certificates) != 0 || !expiry.IsZero() &&
					(len(result.Certificates) != 1 || result.Certificates[0].ExpiresAt != expiry.UnixMilli()) {
					t.Fatalf("at %v got %+v, want expiry %v", elapsed, result.Certificates, expiry)
				}
			}
			check(0, 1, time.Time{})
			check(time.Minute, 1, time.Time{})
			domainDir := filepath.Join(root, "ssl", "fixture.example.test")
			if err := os.MkdirAll(domainDir, 0700); err != nil {
				t.Fatal(err)
			}
			public, private, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			writeCertificate := func(serial int64, expiry, mtime time.Time) {
				t.Helper()
				cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now, NotAfter: expiry, DNSNames: []string{"fixture.example.test"}}
				der, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(domainDir, "fullchain.pem")
				if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, mtime, mtime); err != nil {
					t.Fatal(err)
				}
			}
			expiry := now.Add(24 * time.Hour)
			writeCertificate(1, expiry, now)
			check(2*time.Minute, 2, expiry)
			newExpiry := expiry.Add(24 * time.Hour)
			writeCertificate(2, newExpiry, now.Add(2*time.Minute))
			check(3*time.Minute, 3, newExpiry)
			check(4*time.Minute, 3, newExpiry)
			for i := range maxCertificateCheckEntries + 1 {
				if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("entry-%04d.txt", i)), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			check(5*time.Minute, 3, newExpiry)
			writeCertificate(3, expiry, now.Add(5*time.Minute))
			check(6*time.Minute, 3, newExpiry)
			check(time.Hour+3*time.Minute, 4, expiry)
		})
	}
}

func TestFail2banLimitsAndOutcomes(t *testing.T) {
	names := make([]string, 66)
	for i := range names {
		names[i] = fmt.Sprintf("fixture%d", i)
	}
	var ips []string
	for i := 1; i <= 201; i++ {
		ips = append(ips, fmt.Sprintf("192.0.2.%d", i))
	}
	run := func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) == 1 {
			return "Number of jail: 66\nJail list: " + strings.Join(names, ", "), nil
		}
		return "Currently banned: 275\nBanned IP list: " + strings.Join(ips, " "), nil
	}
	out := fail2banStatus(t.Context(), run, "fail2ban-client", func() bool { return true })
	actualIPs := 0
	for _, jail := range out.Jails {
		actualIPs += len(jail.IPs)
		if len(jail.IPs) > 200 || jail.Total != 275 {
			t.Fatal(jail)
		}
	}
	if out.Status != "ok" || out.JailCount != 66 || len(out.Jails) != 64 || actualIPs != 2000 || len(out.Jails[10].IPs) != 0 {
		t.Fatal(out.Status, out.JailCount, len(out.Jails), actualIPs)
	}
	if err := (protocol.SystemChecks{Fail2ban: out}).Validate(); err != nil {
		t.Fatal(err)
	}
	if out := fail2banStatus(t.Context(), run, "fail2ban-client", func() bool { return false }); out.Status != protocol.CheckNotInstalled {
		t.Fatal(out)
	}
	for _, mode := range []struct{ state, want string }{{"inactive", protocol.CheckNotRunning}, {"active", protocol.CheckError}} {
		failing := func(_ context.Context, binary string, _ ...string) (string, error) {
			if binary == "/usr/bin/systemctl" {
				return mode.state, nil
			}
			return "", errors.New("fixture unavailable")
		}
		out := fail2banStatus(t.Context(), failing, "fail2ban-client", func() bool { return true })
		if out.Status != mode.want {
			t.Fatal(out)
		}
	}
}

func TestWatchedServicesAndFailedUnits(t *testing.T) {
	run := func(ctx context.Context, binary string, args ...string) (string, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 3*time.Second || time.Until(deadline) > 8*time.Second {
			t.Fatalf("unexpected service collection deadline %v", deadline)
		}
		if binary != "/usr/bin/systemctl" {
			t.Fatalf("unexpected command %s", binary)
		}
		if args[0] != "show" {
			t.Fatal(args)
		}
		return "Id=fixture.timer\nActiveState=failed\n\nId=secondary.mount\nActiveState=failed\n\nId=caddy.service\nActiveState=active\n\nId=nginx.service\nActiveState=inactive", nil
	}
	var tracker serviceRestartTracker
	status, services, failed, _ := tracker.collect(t.Context(), time.Now(), []string{"caddy", "nginx"}, true, run)
	if status != protocol.CheckOK || len(services) != 2 || services[1].State != "inactive" || !reflect.DeepEqual(failed, []string{"fixture.timer", "secondary.mount"}) {
		t.Fatal(status, services, failed)
	}
	if status, _, _, _ := tracker.collect(t.Context(), time.Now(), nil, false, nil); status != protocol.CheckUnsupported {
		t.Fatal(status)
	}
}
