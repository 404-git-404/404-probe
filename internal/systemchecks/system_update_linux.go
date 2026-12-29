package systemchecks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"404-probe/internal/protocol"
	"golang.org/x/sys/unix"
)

const (
	SystemUpdateRequestFile = "system-update-request.json"
	SystemUpdateResultFile  = "system-update-result.json"
	SystemUpdateAttemptFile = "system-update-attempt.json"
	SystemUpdateDiskFault   = "system-update-disk-fault"
)

func systemUpdateDirectories(local bool) (state, root string) {
	if local {
		return LocalAgentState, LocalRootState
	}
	return DefaultAgentState, DefaultRootState
}

func SystemUpdateCapability(local bool) string {
	if debianMajor() == 0 || !pathExists("/run/systemd/system") || pathExists("/run/systemd/container") ||
		pathExists("/.dockerenv") || pathExists("/run/.containerenv") {
		return protocol.SystemUpdateUnsupported
	}
	if info, err := os.Lstat(filepath.Join(systemdUnitDirectory, systemUpdateName(local)+".path")); err == nil && info.Mode().IsRegular() {
		return protocol.SystemUpdateAvailable
	}
	return protocol.SystemUpdateNeedsSetup
}

func ReadSystemUpdateResult(local bool) (*protocol.SystemUpdateResult, error) {
	_, root := systemUpdateDirectories(local)
	var result protocol.SystemUpdateResult
	err := readJSON(filepath.Join(root, SystemUpdateResultFile), protocol.MaxUpdateReportExtra, &result)
	if err != nil {
		return nil, err
	}
	return &result, result.Validate()
}

func WriteSystemUpdateRequest(state string, request protocol.SystemUpdateRequest) error {
	if err := request.Validate(); err != nil {
		return err
	}
	return writeJSON(filepath.Join(state, SystemUpdateRequestFile), request, 0600)
}

func RunSystemUpdate(ctx context.Context, local bool) error {
	major := debianMajor()
	if os.Geteuid() != 0 || major == 0 {
		return errors.New("system update requires root on Debian")
	}
	state, root := systemUpdateDirectories(local)
	request, err := consumeSystemUpdateRequest(filepath.Join(state, SystemUpdateRequestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var previous protocol.SystemUpdateResult
	resultPath := filepath.Join(root, SystemUpdateResultFile)
	if readJSON(resultPath, protocol.MaxUpdateReportExtra, &previous) == nil && previous.OperationID == request.OperationID {
		return nil
	}
	now := time.Now()
	started := now.UnixMilli()
	result := protocol.SystemUpdateResult{OperationID: request.OperationID, State: "running", StartedAt: &started, Packages: []string{}}
	if err := writeSystemUpdateResult(root, result); err != nil {
		return err
	}
	attempted := false
	errCode := executeSystemUpdate(ctx, &result, updateEnvironment{
		now: now, major: major, state: state, root: root, run: func(ctx context.Context, output io.Writer, args ...string) error {
			attempted = true
			return runAPT(ctx, output, args...)
		},
		hasFreeSpace: updateHasFreeSpace, upgrading: func() bool { return agentUpgradeInProgress(local) },
	})
	result.State = "succeeded"
	if errCode != "" {
		result.State, result.ErrorCode = "failed", &errCode
		if errCode == "rate_limited" {
			result.State = "skipped"
		}
	}
	finished := max(started, time.Now().UnixMilli())
	result.FinishedAt = &finished
	result.RebootRequired = pathExists("/var/run/reboot-required")
	if attempted {
		check := readPackageCheck(ctx, "/var/lib/apt/lists", "/var/log/apt", time.Now, runAPT, runCommand)
		result.PackageCheck = &check
	}
	return writeSystemUpdateResult(root, result)
}

func consumeSystemUpdateRequest(path string) (protocol.SystemUpdateRequest, error) {
	var request protocol.SystemUpdateRequest
	file, _, openErr := openRegular(path, 1024)
	var data []byte
	if openErr == nil {
		data, openErr = io.ReadAll(io.LimitReader(file, 1025))
		_ = file.Close()
	}
	removeErr := os.Remove(path)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return request, removeErr
	}
	if openErr != nil {
		return request, openErr
	}
	if len(data) > 1024 {
		return request, errors.New("system update request exceeds size limit")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || len(fields) != 2 || fields["operation_id"] == nil || fields["requested_at"] == nil {
		return request, errors.New("invalid system update request fields")
	}
	if err := protocol.DecodeUpgradeJSON(data, &request); err != nil {
		return request, err
	}
	return request, request.Validate()
}

func writeSystemUpdateResult(root string, result protocol.SystemUpdateResult) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != 0 || info.Mode().Perm() != 0750 {
		return errors.New("unsafe system update result directory")
	}
	// A setgid directory is unnecessary: publish the final owner and mode
	// on the temporary file before it becomes visible to the Agent.
	f, err := os.CreateTemp(root, ".system-checks-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := writeUpdateExport(f, result, int(stat.Gid))
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(root, SystemUpdateResultFile))
}

type updateEnvironment struct {
	now          time.Time
	major        int
	state, root  string
	run          func(context.Context, io.Writer, ...string) error
	hasFreeSpace func(string) bool
	upgrading    func() bool
}

func executeSystemUpdate(ctx context.Context, result *protocol.SystemUpdateResult, env updateEnvironment) string {
	var lastAttempt int64
	stamp := filepath.Join(env.root, SystemUpdateAttemptFile)
	if readJSON(stamp, 1024, &lastAttempt) == nil && env.now.UnixMilli()-lastAttempt < protocol.SystemUpdateCooldown.Milliseconds() {
		return "rate_limited"
	}
	if _, err := os.Lstat(filepath.Join(env.state, SystemUpdateDiskFault)); !errors.Is(err, os.ErrNotExist) {
		return "disk_fault"
	}
	if !env.hasFreeSpace("/") || !env.hasFreeSpace("/var") {
		return "low_space"
	}
	if env.upgrading() {
		return "agent_upgrading"
	}
	if err := writeJSON(stamp, env.now.UnixMilli(), 0600); err != nil {
		result.LogTail = truncateUpdateLog([]byte(err.Error()))
		return "upgrade_failed"
	}
	tail := &updateLog{}
	defer func() { result.LogTail = truncateUpdateLog(tail.data) }()
	runCommand := func(runCtx context.Context, output io.Writer, args ...string) (error, bool) {
		err := env.run(runCtx, output, args...)
		expired := runCtx.Err() != nil
		if err != nil {
			_, _ = fmt.Fprintln(tail, err)
		}
		return err, expired
	}
	run := func(limit time.Duration, output io.Writer, args ...string) (error, bool) {
		runCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return runCommand(runCtx, output, args...)
	}
	if err, _ := run(3*time.Minute, tail, "update"); err != nil {
		return "apt_update_failed"
	}
	simulation := &updateSimulation{major: env.major, names: []string{}, trackAll: true}
	if err, expired := run(time.Minute, io.MultiWriter(tail, simulation), "-s", "upgrade", "--with-new-pkgs"); err != nil {
		if expired {
			return "timeout"
		}
		return "upgrade_failed"
	}
	simulation.consumeLine()
	result.Packages = simulation.names[:min(len(simulation.names), protocol.MaxUpdatePackages)]
	if simulation.majorChange {
		return "major_version_change"
	}
	if env.upgrading() {
		return "agent_upgrading"
	}
	upgradeCtx, cancel := context.WithTimeout(ctx, 25*time.Minute)
	defer cancel()
	upgradeArgs := []string{"-y", "-o", "DPkg::Lock::Timeout=300",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "upgrade", "--with-new-pkgs"}
	fetchFailures := &updateLog{}
	first := &aptUpgradeLog{fetchFailures: fetchFailures}
	err, expired := runCommand(upgradeCtx, io.MultiWriter(tail, first), upgradeArgs...)
	first.consumeLine()
	switch {
	case expired:
		return "timeout"
	case err == nil:
		result.UpgradedCount = simulation.count
		return ""
	case first.locked:
		return "dpkg_locked"
	case first.dpkgFailed || len(fetchFailures.data) == 0:
		return "upgrade_failed"
	}

	// Later output can push the original download errors out of the log tail.
	defer func() {
		_, _ = fmt.Fprintln(tail)
		_, _ = tail.Write(fetchFailures.data)
	}()
	retry := &aptUpgradeLog{fetchFailures: fetchFailures}
	err, expired = runCommand(upgradeCtx, io.MultiWriter(tail, retry), append(upgradeArgs, "--fix-missing")...)
	retry.consumeLine()
	cancel()

	result.Packages = []string{}
	remaining := &updateSimulation{trackAll: true, unconfigured: make(map[string]struct{})}
	// Leave time for the existing package check and result export before the
	// 30-minute systemd service timeout.
	simulationErr, _ := run(25*time.Second, io.MultiWriter(tail, remaining), "-s", "upgrade", "--with-new-pkgs")
	if simulationErr == nil {
		remaining.consumeLine()
		for _, name := range remaining.names {
			remaining.unconfigured[name] = struct{}{}
		}
		for _, name := range simulation.names {
			if _, pending := remaining.unconfigured[name]; !pending {
				result.UpgradedCount++
				if len(result.Packages) < protocol.MaxUpdatePackages {
					result.Packages = append(result.Packages, name)
				}
			}
		}
	}
	if simulationErr == nil && (remaining.count != 0 || result.UpgradedCount < simulation.count) {
		return "upgrade_failed"
	}
	if expired {
		return "timeout"
	}
	if retry.locked {
		return "dpkg_locked"
	}
	if err != nil || simulationErr != nil {
		return "upgrade_failed"
	}
	return ""
}

type aptUpgradeLog struct {
	fetchFailures *updateLog
	line          []byte
	locked        bool
	dpkgFailed    bool
}

func (l *aptUpgradeLog) Write(data []byte) (int, error) {
	n := len(data)
	for len(data) != 0 {
		line, rest, end := bytes.Cut(data, []byte{'\n'})
		l.line = append(l.line, line[:min(len(line), 4096-len(l.line))]...)
		if end {
			l.consumeLine()
		}
		data = rest
	}
	return n, nil
}

func (l *aptUpgradeLog) consumeLine() {
	line := strings.TrimSpace(string(l.line))
	l.line = l.line[:0]
	message := strings.TrimPrefix(line, "E: ")
	switch {
	case strings.HasPrefix(line, "E: Failed to fetch "):
		_, _ = fmt.Fprintln(l.fetchFailures, line)
	case strings.HasPrefix(message, "Could not get lock"), strings.HasPrefix(message, "Unable to acquire the dpkg frontend lock"),
		strings.HasPrefix(message, "Unable to lock the administration directory"):
		l.locked = true
	case strings.HasPrefix(message, "dpkg: error"), strings.HasPrefix(message, "Errors were encountered while processing:"),
		strings.HasPrefix(message, "Sub-process /usr/bin/dpkg returned an error code"):
		l.dpkgFailed = true
	}
}

func writeUpdateExport(file *os.File, result protocol.SystemUpdateResult, gid int) error {
	if err := json.NewEncoder(file).Encode(result); err != nil {
		return err
	}
	if err := file.Chown(0, gid); err != nil {
		return err
	}
	return file.Chmod(0640)
}

func runAPT(ctx context.Context, output io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/apt-get", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return unix.Kill(-cmd.Process.Pid, unix.SIGKILL) }
	cmd.WaitDelay = time.Second
	cmd.Stdout, cmd.Stderr = output, output
	return cmd.Run()
}

func updateHasFreeSpace(path string) bool {
	var stat unix.Statfs_t
	return unix.Statfs(path, &stat) == nil && stat.Bsize > 0 && stat.Bavail >= ((1<<30)+uint64(stat.Bsize)-1)/uint64(stat.Bsize)
}

func agentUpgradeInProgress(local bool) bool {
	if local {
		return pathExists("/var/lib/404-probe-upgrade/pending")
	}
	var state struct {
		Status string `json:"status"`
	}
	err := readJSON("/var/lib/404-probe-updater/operation.json", 32<<10, &state)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	switch state.Status {
	case "claimed", "downloading", "verifying", "staging", "installing", "restarting", "health_check":
		return true
	}
	return false
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

const maxUpdateLogBuffer = protocol.MaxUpdateLogBytes + utf8.UTFMax

type updateLog struct{ data []byte }

func (l *updateLog) Write(p []byte) (int, error) {
	n := len(p)
	if n >= maxUpdateLogBuffer {
		l.data = append(l.data[:0], p[n-maxUpdateLogBuffer:]...)
		return n, nil
	}
	if excess := len(l.data) + n - maxUpdateLogBuffer; excess > 0 {
		l.data = l.data[:copy(l.data, l.data[excess:])]
	}
	l.data = append(l.data, p...)
	return n, nil
}

func truncateUpdateLog(data []byte) string {
	if len(data) > protocol.MaxUpdateLogBytes {
		data = data[len(data)-protocol.MaxUpdateLogBytes:]
	}
	for len(data) > 0 && !utf8.RuneStart(data[0]) {
		data = data[1:]
	}
	return string(bytes.ToValidUTF8(data, []byte("?")))
}

type updateSimulation struct {
	line         []byte
	names        []string
	major        int
	count        int
	security     int
	upgrades     map[string]struct{}
	majorChange  bool
	trackAll     bool
	unconfigured map[string]struct{}
}

func (s *updateSimulation) Write(data []byte) (int, error) {
	n := len(data)
	for len(data) != 0 {
		line, rest, end := bytes.Cut(data, []byte{'\n'})
		s.line = append(s.line, line[:min(len(line), 4096-len(s.line))]...)
		if end {
			s.consumeLine()
		}
		data = rest
	}
	return n, nil
}

func (s *updateSimulation) consumeLine() {
	line := string(s.line)
	s.line = s.line[:0]
	fields := strings.Fields(line)
	if len(fields) >= 2 && fields[0] == "Conf" && s.unconfigured != nil {
		s.unconfigured[fields[1]] = struct{}{}
	}
	if len(fields) < 3 || fields[0] != "Inst" {
		return
	}
	name := fields[1]
	if !protocol.ValidPackageName(name) {
		return
	}
	_, candidate, ok := strings.Cut(line, "(")
	if pkg, _, _ := strings.Cut(name, ":"); pkg == "base-files" && s.major != 0 {
		s.majorChange = s.majorChange || !ok || baseFilesMajor(candidate) != s.major
	}
	if !strings.HasPrefix(fields[2], "[") || !strings.HasSuffix(fields[2], "]") {
		return // A new dependency has no installed version.
	}
	s.count++
	if s.trackAll || len(s.names) < protocol.MaxUpdatePackages {
		s.names = append(s.names, name)
	}
	if s.upgrades == nil {
		return
	}
	detail, _, _ := strings.Cut(candidate, ")")
	source := strings.Fields(detail)
	var arch string
	if len(source) > 1 {
		last := source[len(source)-1]
		if strings.HasPrefix(last, "[") && strings.HasSuffix(last, "]") {
			arch = last[1 : len(last)-1]
		}
		if strings.Contains(strings.Join(source[1:], " "), "-security") {
			s.security++
		}
	}
	s.upgrades[aptPackageKey(name, arch)] = struct{}{}
}

func baseFilesMajor(version string) int {
	version, _, _ = strings.Cut(version, " ")
	if _, withoutEpoch, ok := strings.Cut(version, ":"); ok {
		version = withoutEpoch
	}
	end := strings.IndexFunc(version, func(c rune) bool { return c < '0' || c > '9' })
	if end >= 0 {
		version = version[:end]
	}
	n, _ := strconv.Atoi(version)
	return n
}
