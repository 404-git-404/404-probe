package systemchecks

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

const (
	aptHistoryTailLimit         = 1 << 20  // 1 MiB after decompression
	aptHistoryGzipMaxCompressed = 32 << 20 // 32 MiB compressed file cap
	aptHistoryGzipMaxExpanded   = 64 << 20 // 64 MiB streaming decompression cap
	aptRunMaxGap                = 10 * time.Minute
)

// ReadLastAptHistoryUpdate reads the latest completed upgrade run from
// <logDir>/history.log, falling back to <logDir>/history.log.1.gz when no
// suitable Upgrade record is found in the current log. Any read, decompression,
// or parse failure returns nil without affecting other checks.
func ReadLastAptHistoryUpdate(logDir string, loc *time.Location) *protocol.HostPackageUpdate {
	if logDir == "" {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}
	if data, truncated, err := readTailPlain(filepath.Join(logDir, "history.log"), aptHistoryTailLimit); err == nil {
		if got := parseAptHistory(data, truncated, loc); got != nil {
			return got
		}
	}
	if data, truncated, err := readTailGzip(filepath.Join(logDir, "history.log.1.gz"), aptHistoryTailLimit, aptHistoryGzipMaxExpanded); err == nil {
		if got := parseAptHistory(data, truncated, loc); got != nil {
			return got
		}
	}
	return nil
}

func readTailPlain(path string, limit int64) ([]byte, bool, error) {
	f, size, err := openAptHistoryFile(path, math.MaxInt64)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	truncated := false
	if size > limit {
		if _, err := f.Seek(size-limit, io.SeekStart); err != nil {
			return nil, false, err
		}
		truncated = true
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, false, err
	}
	return data, truncated, nil
}

func readTailGzip(path string, tailLimit, maxExpanded int64) ([]byte, bool, error) {
	f, _, err := openAptHistoryFile(path, aptHistoryGzipMaxCompressed)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, false, err
	}
	defer gz.Close()
	ring := make([]byte, tailLimit)
	chunk := make([]byte, 32<<10)
	var total int64
	pos := 0
	for {
		n, readErr := gz.Read(chunk)
		if n > 0 {
			total += int64(n)
			if total > maxExpanded {
				return nil, false, errors.New("apt history gzip exceeds expansion limit")
			}
			src := chunk[:n]
			if int64(len(src)) >= tailLimit {
				copy(ring, src[int64(len(src))-tailLimit:])
				pos = 0
			} else {
				first := min(len(src), len(ring)-pos)
				copy(ring[pos:], src[:first])
				if first < len(src) {
					copy(ring, src[first:])
				}
				pos = (pos + len(src)) % len(ring)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, false, readErr
		}
	}
	if total <= tailLimit {
		return ring[:total], false, nil
	}
	out := make([]byte, tailLimit)
	tail := len(ring) - pos
	copy(out, ring[pos:])
	copy(out[tail:], ring[:pos])
	return out, true, nil
}

func parseAptHistory(data []byte, truncated bool, loc *time.Location) *protocol.HostPackageUpdate {
	if len(data) == 0 {
		return nil
	}
	text := string(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))
	if truncated {
		// Drop the potentially partial leading stanza after seeking to the tail.
		idx := strings.Index(text, "\n\n")
		if idx < 0 {
			return nil
		}
		text = text[idx+2:]
	}
	var records []aptRecord
	var current aptRecord
	flush := func() {
		if current.start > 0 && current.end > 0 {
			records = append(records, current)
		}
		current = aptRecord{}
	}
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			flush()
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Start-Date":
			current.start, _ = parseAptHistoryTime(value, loc)
		case "End-Date":
			current.end, _ = parseAptHistoryTime(value, loc)
		case "Commandline":
			current.auto = strings.Contains(strings.ToLower(value), "unattended-upgrade")
		case "Upgrade":
			current.upgraded, _ = aptUpgradePackages(value)
		case "Error":
			current.failed = true
		}
	}
	flush()
	for i := len(records) - 1; i >= 0; i-- {
		if len(records[i].upgraded) == 0 {
			continue
		}
		if update := aptRun(records[:i+1]); update.Validate() == nil {
			return &update
		}
	}
	return nil
}

// aptRecord is one completed history.log stanza.
type aptRecord struct {
	start, end   int64
	auto, failed bool
	upgraded     []string
}

// aptRun describes the run that ends with the last record. unattended-upgrades
// installs in small steps and logs each one, so earlier automatic records that
// ended shortly before the next one started belong to the same run. Manual runs
// are never merged.
func aptRun(records []aptRecord) protocol.HostPackageUpdate {
	last := records[len(records)-1]
	update := protocol.HostPackageUpdate{FinishedAt: last.end, Source: protocol.HostUpdateManual, Failed: last.failed}
	names := make(map[string]struct{}, len(last.upgraded))
	for _, name := range last.upgraded {
		names[name] = struct{}{}
	}
	if last.auto {
		update.Source = protocol.HostUpdateAuto
		next := last
		for i := len(records) - 2; i >= 0; i-- {
			previous := records[i]
			gap := time.Duration(next.start-previous.end) * time.Millisecond
			// Local log times step back by an hour when daylight saving ends.
			if !previous.auto || gap > aptRunMaxGap || gap < -time.Hour {
				break
			}
			for _, name := range previous.upgraded {
				names[name] = struct{}{}
			}
			update.Failed = update.Failed || previous.failed
			next = previous
		}
	}
	update.UpgradedCount = len(names)
	return update
}

func parseAptHistoryTime(value string, loc *time.Location) (int64, bool) {
	fields := strings.Fields(value)
	if len(fields) != 2 {
		return 0, false
	}
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05", fields[0]+" "+fields[1], loc)
	if err != nil {
		return 0, false
	}
	ms := parsed.UnixMilli()
	if ms <= 0 {
		return 0, false
	}
	return ms, true
}

// aptUpgradePackages returns the package of each "name:arch (old, new)" entry.
func aptUpgradePackages(value string) ([]string, bool) {
	var names []string
	depth, from := 0, 0
	add := func(entry string) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return
		}
		if name, _, _ := strings.Cut(entry, " "); name != "" {
			entry = name
		}
		names = append(names, entry)
	}
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return nil, false
			}
			depth--
		case ',':
			if depth == 0 {
				add(value[from:i])
				from = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, false
	}
	add(value[from:])
	return names, true
}

// detectHypervisor reports "pve" when the Proxmox VE host binary exists and
// none of the container markers are present.
func detectHypervisor(pveversionPath string, containerMarkers ...string) string {
	for _, marker := range containerMarkers {
		if _, err := os.Stat(marker); err == nil {
			return ""
		}
	}
	if _, err := os.Stat(pveversionPath); err == nil {
		return "pve"
	}
	return ""
}
