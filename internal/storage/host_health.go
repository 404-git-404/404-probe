package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"404-probe/internal/protocol"
)

type HostHealthState struct {
	Current      *protocol.HostHealth `json:"current,omitempty"`
	FirstFaultAt int64                `json:"first_fault_at,omitempty"`
	LastFaultAt  int64                `json:"last_fault_at,omitempty"`
	// RestartCloseAt is the last report time before an Agent or host restart
	// while the restarted Agent has not yet sent a complete healthy disk probe.
	// Stall intervals still open from before the restart end at this time.
	RestartCloseAt int64 `json:"restart_close_at,omitempty"`
	// closeStallsAt is set only on the report that consumes RestartCloseAt.
	closeStallsAt int64
}

// restartedAfter is the previous report time when this report comes from a
// new Agent process or a new boot, otherwise zero.
func observeHostHealth(previous *HostHealthState, report *protocol.HostHealth, received, restartedAfter int64) *HostHealthState {
	state := HostHealthState{Current: report}
	if previous != nil {
		state.FirstFaultAt, state.LastFaultAt = previous.FirstFaultAt, previous.LastFaultAt
		state.RestartCloseAt = previous.RestartCloseAt
	}
	if state.RestartCloseAt == 0 {
		state.RestartCloseAt = restartedAfter
	}
	if report != nil && state.RestartCloseAt != 0 && report.Disk.Status != protocol.DiskUnknown &&
		report.Disk.StalledSince == 0 && report.Disk.CheckedAt != 0 {
		state.closeStallsAt, state.RestartCloseAt = state.RestartCloseAt, 0
	}
	if report != nil {
		switch report.Disk.Status {
		case protocol.DiskError:
			if state.FirstFaultAt == 0 {
				state.FirstFaultAt = received
			}
			state.LastFaultAt = max(state.LastFaultAt, received)
		case protocol.DiskOK:
			state.FirstFaultAt = 0
		}
	}
	if state.Current == nil && state.LastFaultAt == 0 && state.RestartCloseAt == 0 {
		return nil
	}
	return &state
}

func decodeHostHealth(raw sql.NullString) (*HostHealthState, error) {
	if !raw.Valid {
		return nil, nil
	}
	var state *HostHealthState
	if err := json.Unmarshal([]byte(raw.String), &state); err != nil {
		return nil, fmt.Errorf("decode stored host health: %w", err)
	}
	return state, nil
}
