package protocol

import (
	"errors"
	"math"
	"time"
)

// A panel reboot is only offered after a successful panel system update that
// reported a pending reboot. The Server hands the request to the Agent in a
// report response; the Agent acknowledges it on its own endpoint, then asks
// the Updater to schedule the reboot.
const (
	RebootProtocolVersion = 1
	// RebootRecoveryTimeout is how long the Server waits for the Agent of a
	// rebooting machine to report from a new boot.
	RebootRecoveryTimeout = 10 * time.Minute
	// RebootAckTimeout ends a request the Agent never acknowledged.
	RebootAckTimeout = 2 * time.Minute
	// RebootDelay leaves time for the acknowledgement before the machine
	// goes down.
	RebootDelay = 5 * time.Second

	RebootStatusRebooting = "rebooting"
	RebootStatusRejected  = "rejected"
	RebootStatusFailed    = "failed"

	// Agent error codes for rejected or failed reboot requests.
	RebootErrorNotRequired   = "not_required"
	RebootErrorUnsupported   = "unsupported"
	RebootErrorUpdaterFailed = "updater_failed"
)

type RebootRequest struct {
	OperationID string `json:"operation_id"`
}

func (r RebootRequest) Validate() error {
	if !validLowerHexIdentifier(r.OperationID, 32) {
		return errors.New("invalid reboot operation ID")
	}
	return nil
}

type RebootStatusRequest struct {
	ProtocolVersion int    `json:"protocol_version"`
	AgentEpoch      uint64 `json:"agent_epoch"`
	SessionID       string `json:"session_id"`
	Status          string `json:"status"`
	ErrorCode       string `json:"error_code,omitempty"`
}

func (r RebootStatusRequest) Validate() error {
	if r.ProtocolVersion != RebootProtocolVersion || r.AgentEpoch == 0 || r.AgentEpoch > math.MaxInt64 || !validIdentifier(r.SessionID, 128) {
		return errors.New("invalid reboot status request")
	}
	switch r.Status {
	case RebootStatusRebooting:
		if r.ErrorCode == "" {
			return nil
		}
	case RebootStatusRejected:
		if r.ErrorCode == RebootErrorNotRequired || r.ErrorCode == RebootErrorUnsupported {
			return nil
		}
	case RebootStatusFailed:
		if r.ErrorCode == RebootErrorUpdaterFailed {
			return nil
		}
	}
	return errors.New("invalid reboot status")
}
