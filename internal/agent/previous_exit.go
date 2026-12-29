package agent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

const defaultExitMarkTimeout = 2 * time.Second

func (r *Runner) trackPreviousExit() func() {
	r.previousExit = ""
	r.previousExitSent.Store(false)
	if r.config.StatePath == "" {
		return func() {}
	}
	epochPath := filepath.Clean(r.config.StatePath)
	path := epochPath + ".exit"
	dir := filepath.Dir(path)
	epoch := strconv.FormatUint(r.epoch, 10)
	running := "running " + epoch + "\n"
	clean := "clean " + epoch + "\n"
	write := func(value string) error { return writeAgentState(path, dir, ".404-probe-exit-*", value) }
	withCurrentExitEpoch(epochPath, epoch, func() {
		prior, err := os.ReadFile(path)
		if write(running) == nil && err == nil {
			r.previousExit = previousExitValue(string(prior))
		}
	})
	return func() {
		withCurrentExitEpoch(epochPath, epoch, func() {
			_ = write(clean)
		})
	}
}

// Share the epoch lock with startup so a superseded process cannot mark the
// current process as stopped during an overlapping restart.
func withCurrentExitEpoch(path, epoch string, apply func()) {
	lock, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		return
	}
	defer lock.Close()
	if err := lockFile(lock); err != nil {
		return
	}
	defer unlockFile(lock)
	data, err := os.ReadFile(path)
	if err == nil && strings.TrimSpace(string(data)) == epoch {
		apply()
	}
}

func previousExitValue(value string) string {
	fields := strings.Fields(value)
	if len(fields) != 2 {
		return ""
	}
	epoch, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || epoch == 0 {
		return ""
	}
	switch fields[0] {
	case "clean":
		return protocol.AgentExitClean
	case "running":
		return protocol.AgentExitUnclean
	default:
		return ""
	}
}
