package systemchecks

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	maxCertificateFiles        = 1024
	maxScanEntries             = 16000
	maxCertificateBytes        = 256 << 10
	maxTotalCertificateBytes   = 32 << 20
	maxScanDepth               = 5
	maxCertificateCheckEntries = 4000
	certificateScanInterval    = time.Hour
	maxCertificateCacheBytes   = 4 << 20
)

func under(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

func excludedCertPath(path string) bool {
	for _, root := range []string{"/etc/ssl/certs", "/etc/ca-certificates", "/etc/pki/ca-trust", "/proc", "/sys", "/dev"} {
		if under(path, root) {
			return true
		}
	}
	return false
}

// O_NOFOLLOW and O_NONBLOCK keep races with a replaced path from following a
// final-component symlink or blocking on a FIFO. Verify the opened inode too.
func openRegular(path string, maxSize int64) (*os.File, int64, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		f.Close()
		if err == nil {
			err = errors.New("not a bounded regular file")
		}
		return nil, 0, err
	}
	return f, info.Size(), nil
}

type certificateWalker struct {
	ctx              context.Context
	result           protocol.CertificateScan
	roots            []string
	denied           map[string]bool
	fingerprints     map[string]bool
	certificatePaths []string
	stopped          bool
	entries, files   int
	fileBytes        int64
}

func resolveCertificateRoots(roots []string, noAccess func(string)) []string {
	var resolvedRoots []string
	for _, root := range roots {
		if excludedCertPath(root) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(root)
		if errors.Is(err, os.ErrPermission) {
			noAccess(root)
		}
		if err == nil && !excludedCertPath(resolved) {
			resolvedRoots = append(resolvedRoots, resolved)
		}
	}
	return resolvedRoots
}

func certificateSubtreeDepth(target string, roots []string) int {
	depth := maxScanDepth + 1
	for _, root := range roots {
		if !under(target, root) {
			continue
		}
		relative := strings.TrimPrefix(strings.TrimPrefix(target, root), "/")
		if relative == "" {
			return 0
		}
		depth = min(depth, strings.Count(relative, "/")+1)
	}
	return depth
}

func scanCertificateSubtrees(ctx context.Context, roots, subtrees []string) (protocol.CertificateScan, []string) {
	w := certificateWalker{ctx: ctx, denied: map[string]bool{}, fingerprints: map[string]bool{}}
	w.roots = resolveCertificateRoots(roots, w.noAccess)
	// Denied subdirectories are recorded beneath the resolved root. Also keep
	// the configured paths so a denied symlink root itself can be retried.
	depthRoots := append(append([]string(nil), roots...), w.roots...)
	for _, target := range subtrees {
		if depth := certificateSubtreeDepth(target, depthRoots); depth <= maxScanDepth && !excludedCertPath(target) {
			resolved, err := filepath.EvalSymlinks(target)
			if errors.Is(err, os.ErrPermission) {
				w.noAccess(target)
			}
			if err == nil {
				w.walk(resolved, depth)
			}
		}
	}
	sort.Slice(w.result.Certificates, func(i, j int) bool { return w.result.Certificates[i].ExpiresAt < w.result.Certificates[j].ExpiresAt })
	sort.Strings(w.result.Unreadable)
	slices.Sort(w.certificatePaths)
	return w.result, slices.Compact(w.certificatePaths)
}

type certificateScanner func(context.Context, []string, []string) (protocol.CertificateScan, []string)

func collectRootCertificates(ctx context.Context, path string, now time.Time, key string, roots, subtrees []string, scan certificateScanner) (protocol.CertificateScan, error) {
	var cache certificateCache
	if err := readJSON(path, maxCertificateCacheBytes, &cache); err != nil {
		cache = certificateCache{}
	}
	if cache.refresh(ctx, now, key, roots, subtrees, false, scan) {
		if err := writeJSON(path, cache, 0600); err != nil {
			return protocol.CertificateScan{}, err
		}
	}
	return cache.Scan, nil
}

func (c *certificateCache) refresh(ctx context.Context, now time.Time, key string, roots, subtrees []string, agent bool, scan certificateScanner) bool {
	fingerprint := func() string {
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var unreadable []string
		if agent {
			unreadable = c.Scan.Unreadable
		}
		return certificateChangeFingerprint(checkCtx, roots, subtrees, c.Files, unreadable)
	}
	age := now.Sub(time.UnixMilli(c.At))
	if c.Tracked && c.Key == key && age >= 0 && age < certificateScanInterval {
		if c.Fingerprint == "" {
			return false
		}
		switch current := fingerprint(); current {
		case c.Fingerprint:
			return false
		case "":
			// The light check exceeded its budget. Use only the interval until
			// the next scheduled scan can establish a new fingerprint.
			c.Fingerprint, c.Files = "", nil
			return true
		}
	}
	scanCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	c.Scan, c.Files = scan(scanCtx, roots, subtrees)
	c.Key, c.At, c.Tracked = key, now.UnixMilli(), true
	c.Fingerprint = fingerprint()
	if c.Fingerprint == "" {
		c.Files = nil
	}
	cancel()
	return true
}

// Directory enumeration supplies names and types. Only metadata of watched
// directories and previously discovered certificates enters the fingerprint.
func certificateChangeFingerprint(ctx context.Context, roots, subtrees, files, unreadable []string) string {
	var records []string
	resolvedRoots := resolveCertificateRoots(roots, func(string) {})
	depthRoots := append(append([]string(nil), roots...), resolvedRoots...)
	visited := map[string]int{}
	remaining := maxCertificateCheckEntries
	var walk func(string, int) bool
	walk = func(path string, depth int) bool {
		if excludedCertPath(path) || visited[path] > depth {
			return true
		}
		visited[path] = depth + 1
		if info, err := os.Lstat(path); err == nil && info.IsDir() {
			records = append(records, fmt.Sprintf("dir %q %d %d", path, info.ModTime().UnixNano(), info.Mode()))
		}
		if depth == 0 {
			return true
		}
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			records = append(records, fmt.Sprintf("unreadable %q", path))
			return true
		}
		dir := os.NewFile(uintptr(fd), path)
		defer dir.Close()
		for ctx.Err() == nil {
			entries, err := dir.ReadDir(min(remaining+1, 128))
			remaining -= len(entries)
			if remaining < 0 {
				return false
			}
			for _, entry := range entries {
				if entry.IsDir() && !walk(filepath.Join(path, entry.Name()), depth-1) {
					return false
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					records = append(records, fmt.Sprintf("unreadable %q", path))
				}
				return true
			}
		}
		return false
	}
	for _, root := range subtrees {
		depth := certificateSubtreeDepth(root, depthRoots)
		if depth > maxScanDepth || excludedCertPath(root) {
			continue
		}
		path, err := filepath.EvalSymlinks(root)
		if err != nil || excludedCertPath(path) {
			records = append(records, fmt.Sprintf("missing %q", root))
			continue
		}
		records = append(records, fmt.Sprintf("root %q %q", root, path))
		if !walk(path, min(2, maxScanDepth-depth)) {
			return ""
		}
	}
	for _, file := range files {
		if ctx.Err() != nil {
			return ""
		}
		path, err := filepath.EvalSymlinks(file)
		if err == nil && !excludedCertPath(file) && !excludedCertPath(path) {
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
				records = append(records, fmt.Sprintf("file %q %q %d %d", file, path, info.ModTime().UnixNano(), info.Size()))
			}
		}
	}
	for _, path := range unreadable {
		if !excludedCertPath(path) {
			err := unix.Faccessat(unix.AT_FDCWD, path, unix.R_OK|unix.X_OK, unix.AT_EACCESS)
			records = append(records, fmt.Sprintf("agent denied %q %t", path, err != nil))
		}
	}
	if ctx.Err() != nil {
		return ""
	}
	slices.Sort(records)
	return protocol.SHA256Hex([]byte(strings.Join(records, "\n")))
}

func (w *certificateWalker) noAccess(dir string) {
	if w.denied[dir] {
		return
	}
	w.denied[dir] = true
	w.result.UnreadableCount++
	if len(w.result.Unreadable) < protocol.MaxUnreadableDirectories && len(dir) <= 512 {
		w.result.Unreadable = append(w.result.Unreadable, dir)
	}
}

func (w *certificateWalker) walk(dir string, depth int) {
	if excludedCertPath(dir) || depth > maxScanDepth || w.stopped {
		return
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrPermission) {
		w.noAccess(dir)
	}
	if err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	for {
		entries, err := f.ReadDir(128)
		for _, entry := range entries {
			if w.ctx.Err() != nil || w.entries >= maxScanEntries || w.files >= maxCertificateFiles || w.fileBytes >= maxTotalCertificateBytes {
				w.result.Limited = true
				w.stopped = true
				return
			}
			w.entries++
			path := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				w.walk(path, depth+1)
				if w.stopped {
					return
				}
				continue
			}
			if len(path) > 512 || excludedCertPath(path) {
				continue
			}
			if entry.Type() != 0 && entry.Type() != os.ModeSymlink {
				continue
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".pem", ".crt", ".cer":
			default:
				continue
			}
			name := strings.ToLower(entry.Name())
			if strings.Contains(name, "privkey") || strings.HasSuffix(name, "key.pem") {
				continue
			}
			w.read(path, dir, entry.Type() == os.ModeSymlink)
		}
		if err != nil {
			return
		}
	}
}

func (w *certificateWalker) read(path, parent string, symlink bool) {
	resolved := path
	if symlink {
		var err error
		resolved, err = filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrPermission) {
			w.noAccess(parent)
		}
		if err != nil || excludedCertPath(resolved) {
			return
		}
		allowed := false
		for _, root := range w.roots {
			allowed = allowed || under(resolved, root)
		}
		// Debian's Let's Encrypt live links may resolve outside the denied subtree.
		if under(path, "/etc/letsencrypt/live") && under(resolved, "/etc/letsencrypt/archive") {
			allowed = true
		}
		if !allowed {
			return
		}
	}
	w.files++
	f, size, err := openRegular(resolved, maxCertificateBytes)
	if errors.Is(err, os.ErrPermission) {
		w.noAccess(parent)
	}
	if err != nil {
		return
	}
	defer f.Close()
	w.fileBytes += size
	found := false
	readCertificates(io.LimitReader(f, maxCertificateBytes), func(cert *x509.Certificate) {
		if cert.IsCA || len(cert.DNSNames) == 0 {
			return
		}
		found = true
		hash := fmt.Sprintf("%x", sha256.Sum256(cert.Raw))
		if w.fingerprints[hash] {
			return
		}
		w.fingerprints[hash] = true
		domains := make([]string, 0, len(cert.DNSNames))
		length := 0
		for _, name := range cert.DNSNames {
			if name == "" || len(name) > 253 || strings.ContainsAny(name, "\r\n\x00") {
				continue
			}
			length += len(name) + 2
			if length > 510 {
				break
			}
			domains = append(domains, name)
		}
		if len(domains) == 0 {
			return
		}
		entry := protocol.Certificate{Domains: strings.Join(domains, ", "), ExpiresAt: cert.NotAfter.UnixMilli(), Path: path, Fingerprint: hash}
		if entry.ExpiresAt <= 0 {
			return
		}
		if len(w.result.Certificates) < protocol.MaxCertificates {
			w.result.Certificates = append(w.result.Certificates, entry)
			return
		}
		// Keep the certificates that expire first when the display limit is reached.
		w.result.Limited = true
		latest := 0
		for i := range w.result.Certificates {
			if w.result.Certificates[i].ExpiresAt > w.result.Certificates[latest].ExpiresAt {
				latest = i
			}
		}
		if entry.ExpiresAt < w.result.Certificates[latest].ExpiresAt {
			w.result.Certificates[latest] = entry
		}
	})
	if found {
		w.certificatePaths = append(w.certificatePaths, path)
	}
}

func readCertificates(r io.Reader, emit func(*x509.Certificate)) {
	reader := bufio.NewReader(r)
	prefix, _ := reader.Peek(1)
	if len(prefix) == 1 && prefix[0] == 0x30 {
		if data, err := io.ReadAll(reader); err == nil {
			if cert, err := x509.ParseCertificate(data); err == nil {
				emit(cert)
			}
		}
		return
	}
	lines := bufio.NewScanner(reader)
	lines.Buffer(make([]byte, 4096), maxCertificateBytes+1)
	var block bytes.Buffer
	inCertificate := false
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if bytes.HasPrefix(line, []byte("-----BEGIN ")) {
			block.Reset()
			inCertificate = bytes.Equal(line, []byte("-----BEGIN CERTIFICATE-----"))
		}
		if !inCertificate {
			continue
		}
		block.Write(line)
		block.WriteByte('\n')
		if bytes.Equal(line, []byte("-----END CERTIFICATE-----")) {
			inCertificate = false
			encoded, _ := pem.Decode(block.Bytes())
			if encoded != nil {
				if cert, err := x509.ParseCertificate(encoded.Bytes); err == nil {
					emit(cert)
				}
			}
		}
	}
}
