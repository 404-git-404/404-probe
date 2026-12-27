package server

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"404-probe/internal/protocol"
)

type webSystemUpdateFailure struct {
	Category string   `json:"category"`
	Packages []string `json:"packages"`
	Detail   string   `json:"detail"`
}

var (
	aptLogPackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*(?::[a-z0-9][a-z0-9-]*)?$`)
	aptLogHTTPStatus  = regexp.MustCompile(`^(?:HTTP(?:/[0-9.]+)? +)?([45][0-9]{2})\b`)
)

func (failure *webSystemUpdateFailure) addPackage(name string) bool {
	if !protocol.ValidPackageName(name) || !aptLogPackageName.MatchString(name) {
		return false
	}
	// dpkg may name one package with and without its architecture.
	bare := func(name string) string { name, _, _ = strings.Cut(name, ":"); return name }
	known := slices.ContainsFunc(failure.Packages, func(other string) bool { return bare(other) == bare(name) })
	if len(failure.Packages) < protocol.MaxUpdatePackages && !known {
		failure.Packages = append(failure.Packages, name)
	}
	return true
}

// aptArchivePackage reads the package name from the .deb path that dpkg prints
// when it can not unpack a file, for example on a file conflict.
func aptArchivePackage(file string) string {
	if !strings.HasPrefix(file, "/") || !strings.HasSuffix(file, ".deb") {
		return ""
	}
	name, _, ok := strings.Cut(path.Base(file), "_")
	if !ok {
		return ""
	}
	// For several packages apt hands dpkg a directory of numbered links.
	if strings.HasPrefix(path.Base(path.Dir(file)), "apt-dpkg-install-") {
		index, rest, _ := strings.Cut(name, "-")
		if index != "" && strings.Trim(index, "0123456789") == "" {
			name = rest
		}
	}
	return name
}

func parseSystemUpdateFailure(log string) *webSystemUpdateFailure {
	download := &webSystemUpdateFailure{Category: "download", Packages: []string{}}
	install := &webSystemUpdateFailure{Category: "install", Packages: []string{}}
	inPackageList := false
	for raw := range strings.SplitSeq(log, "\n") {
		line := strings.TrimSpace(raw)
		if len(line) > 4096 {
			inPackageList = false
			continue
		}
		if inPackageList && (strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")) {
			if archive := aptArchivePackage(line); archive != "" {
				line = archive
			}
			install.addPackage(line)
			continue
		}
		inPackageList = false
		switch {
		// After waiting for a held lock apt ends with "Unable to acquire" only.
		case strings.HasPrefix(line, "E: Could not get lock"), strings.HasPrefix(line, "Could not get lock"),
			strings.HasPrefix(line, "E: Unable to acquire the dpkg frontend lock"):
			return &webSystemUpdateFailure{Category: "lock", Packages: []string{}}
		case strings.HasPrefix(line, "E: Failed to fetch "):
			fields := strings.Fields(strings.TrimPrefix(line, "E: Failed to fetch "))
			if len(fields) < 2 {
				continue
			}
			u, err := url.Parse(fields[0])
			if err != nil || u.Scheme == "" {
				continue
			}
			name, _, ok := strings.Cut(path.Base(u.Path), "_")
			first := len(download.Packages) == 0
			if ok && download.addPackage(name) && first {
				download.Detail = aptDownloadDetail(strings.Join(fields[1:], " "))
			}
		case strings.HasPrefix(line, "dpkg: error processing package "):
			fields := strings.Fields(strings.TrimPrefix(line, "dpkg: error processing package "))
			if len(fields) != 0 {
				install.addPackage(strings.TrimSuffix(fields[0], ":"))
			}
		case strings.HasPrefix(line, "dpkg: error processing archive "):
			fields := strings.Fields(strings.TrimPrefix(line, "dpkg: error processing archive "))
			if len(fields) != 0 {
				install.addPackage(aptArchivePackage(fields[0]))
			}
		case line == "Errors were encountered while processing:":
			inPackageList = true
		}
	}
	if len(install.Packages) != 0 {
		return install
	}
	if len(download.Packages) != 0 {
		return download
	}
	return nil
}

func aptDownloadDetail(reason string) string {
	if match := aptLogHTTPStatus.FindStringSubmatch(reason); match != nil {
		return match[1]
	}
	reason, _, _ = strings.Cut(reason, " [IP:")
	reason = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || r == '<' || r == '>' {
			return -1
		}
		return r
	}, reason)
	if len(reason) > 120 {
		end := 120
		for !utf8.RuneStart(reason[end]) {
			end--
		}
		reason = reason[:end]
	}
	return strings.TrimSpace(reason)
}
