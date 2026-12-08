package main

import (
	"bufio"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const defaultRestoreProbeAddress = "127.0.0.1:8080"

// restoreListenFromExecStart extracts the Server listen address from the
// `systemctl show -p ExecStart --value` output or an OpenRC wrapper line.
// ${NAME} and $NAME values are resolved from env.
func restoreListenFromExecStart(command string, env map[string]string) (string, bool) {
	if _, argv, found := strings.Cut(command, "argv[]="); found {
		command, _, _ = strings.Cut(argv, " ;")
	}
	fields := strings.Fields(command)
	for i, field := range fields {
		value := ""
		switch {
		case field == "--listen" || field == "-listen":
			if i+1 >= len(fields) {
				return "", false
			}
			value = fields[i+1]
		case strings.HasPrefix(field, "--listen="):
			value = strings.TrimPrefix(field, "--listen=")
		case strings.HasPrefix(field, "-listen="):
			value = strings.TrimPrefix(field, "-listen=")
		default:
			continue
		}
		value = strings.Trim(value, `"'`)
		if name, ok := restoreVariableName(value); ok {
			value, ok = env[name]
			if !ok {
				return "", false
			}
		}
		if value == "" || strings.Contains(value, "$") {
			return "", false
		}
		return value, true
	}
	return "", false
}

func restoreVariableName(value string) (string, bool) {
	if strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}") {
		return value[2 : len(value)-1], len(value) > 3
	}
	if strings.HasPrefix(value, "$") && len(value) > 1 && !strings.ContainsAny(value[1:], "${}") {
		return value[1:], true
	}
	return "", false
}

// restoreProbeAddress turns a listen address into a loopback address the
// restore helper can reach. Wildcard listeners are probed on loopback. The
// port must be a decimal 1-65535 and the result must form the host of an
// http:// URL unchanged; anything else falls back to the default address.
func restoreProbeAddress(listen string) (string, bool) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || !validRestorePort(port) {
		return "", false
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	address := net.JoinHostPort(host, port)
	parsed, err := url.Parse("http://" + address)
	if err != nil || parsed.Host != address || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Port() != port {
		return "", false
	}
	return address, true
}

func validRestorePort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// parseRestoreEnvironment reads systemd Environment= values (space separated,
// optionally quoted) or KEY=VALUE lines of an environment file.
func parseRestoreEnvironment(text string, env map[string]string, lines bool) {
	var entries []string
	if lines {
		scanner := bufio.NewScanner(strings.NewReader(text))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			entries = append(entries, strings.TrimPrefix(line, "export "))
		}
	} else {
		var current strings.Builder
		quote := rune(0)
		for _, r := range text {
			switch {
			case quote != 0 && r == quote:
				quote = 0
			case quote == 0 && (r == '"' || r == '\''):
				quote = r
			case quote == 0 && (r == ' ' || r == '\t' || r == '\n'):
				if current.Len() > 0 {
					entries = append(entries, current.String())
					current.Reset()
				}
			default:
				current.WriteRune(r)
			}
		}
		if current.Len() > 0 {
			entries = append(entries, current.String())
		}
	}
	for _, entry := range entries {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "" {
			continue
		}
		env[strings.TrimSpace(name)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
}

// restoreEnvironmentFiles parses `systemctl show -p EnvironmentFiles --value`:
// one "path (ignore_errors=...)" entry per line, a leading "-" marks optional.
func restoreEnvironmentFiles(text string) []string {
	var paths []string
	for _, line := range strings.Split(text, "\n") {
		path, _, _ := strings.Cut(strings.TrimSpace(line), " (")
		path = strings.TrimPrefix(path, "-")
		if strings.HasPrefix(path, "/") {
			paths = append(paths, path)
		}
	}
	return paths
}
