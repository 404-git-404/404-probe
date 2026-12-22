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
)

// ReadLastAptHistoryUpdate reads the latest completed Upgrade stanza from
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
	var latest *protocol.HostPackageUpdate
	var hasStart, hasEnd, hasUpgrade, hasError bool
	var endMS int64
	var upgradeCount int
	var commandline string

	flush := func() {
		defer func() {
			hasStart, hasEnd, hasUpgrade, hasError = false, false, false, false
			endMS, upgradeCount, commandline = 0, 0, ""
		}()
		if !hasStart || !hasEnd || !hasUpgrade || upgradeCount <= 0 {
			return
		}
		source := protocol.HostUpdateManual
		if strings.Contains(strings.ToLower(commandline), "unattended-upgrade") {
			source = protocol.HostUpdateAuto
		}
		candidate := protocol.HostPackageUpdate{
			FinishedAt:    endMS,
			UpgradedCount: upgradeCount,
			Source:        source,
			Failed:        hasError,
		}
		if candidate.Validate() == nil {
			latest = &candidate
		}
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
			if _, valid := parseAptHistoryTime(value, loc); valid {
				hasStart = true
			}
		case "End-Date":
			if ms, valid := parseAptHistoryTime(value, loc); valid {
				hasEnd = true
				endMS = ms
			}
		case "Commandline":
			commandline = value
		case "Upgrade":
			if n, valid := countAptUpgradePackages(value); valid && n > 0 {
				hasUpgrade = true
				upgradeCount = n
			}
		case "Error":
			hasError = true
		}
	}
	flush()
	return latest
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

func countAptUpgradePackages(value string) (int, bool) {
	depth, count := 0, 0
	hasToken := false
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '(':
			depth++
			hasToken = true
		case ')':
			if depth == 0 {
				return 0, false
			}
			depth--
			hasToken = true
		case ',':
			if depth == 0 {
				if hasToken {
					count++
					hasToken = false
				}
			}
		case ' ', '\t', '\r', '\n':
		default:
			hasToken = true
		}
	}
	if depth != 0 {
		return 0, false
	}
	if hasToken {
		count++
	}
	return count, true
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
