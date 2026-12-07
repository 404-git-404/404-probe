package agent

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/updater"
)

// rebootRequiredPath is Debian's pending-reboot marker. The Updater checks
// it again before it schedules the reboot.
var rebootRequiredPath = "/run/reboot-required"

func rebootRequiredFilePresent() bool {
	info, err := os.Stat(rebootRequiredPath)
	return err == nil && info.Mode().IsRegular()
}

func (c agentRemovalHTTPClient) markReboot(ctx context.Context, operationID string, epoch uint64, sessionID, status, code string) error {
	result, body, err := c.post(ctx, "/api/v1/agent/reboots/"+operationID+"/status", protocol.RebootStatusRequest{
		ProtocolVersion: protocol.RebootProtocolVersion, AgentEpoch: epoch, SessionID: sessionID, Status: status, ErrorCode: code,
	})
	if err != nil {
		return err
	}
	if result != http.StatusOK && result != http.StatusNoContent {
		return decodeJobHTTPError(result, body)
	}
	return nil
}

// acceptReboot answers a panel reboot request once per operation. It reports
// "rebooting" before it asks the Updater to schedule the reboot, so the
// Server knows the machine is going down; the Updater delays the reboot by
// a few seconds for that reason.
func (r *Runner) acceptReboot(ctx context.Context, request protocol.RebootRequest) {
	if request.Validate() != nil || r.config.LocalServerAgent {
		return
	}
	r.rebootMu.Lock()
	if r.rebootOperation == request.OperationID {
		r.rebootMu.Unlock()
		return
	}
	r.rebootOperation = request.OperationID
	r.rebootMu.Unlock()
	release := func() {
		r.rebootMu.Lock()
		if r.rebootOperation == request.OperationID {
			r.rebootOperation = ""
		}
		r.rebootMu.Unlock()
	}
	go func() {
		detached := context.WithValue(context.WithoutCancel(ctx), agentAuthenticationKey{}, (*agentAuthentication)(nil))
		server := agentRemovalHTTPClient{baseURL: strings.TrimRight(r.config.ServerURL, "/"), token: r.config.Token, client: r.client}
		mark := func(status, code string) error {
			var err error
			for attempt := range 3 {
				if attempt > 0 {
					time.Sleep(time.Second)
				}
				call, cancel := context.WithTimeout(detached, r.config.Timeout)
				err = server.markReboot(call, request.OperationID, r.epoch, r.sessionID, status, code)
				cancel()
				if err == nil {
					return nil
				}
			}
			return err
		}
		if !rebootRequiredFilePresent() {
			if err := mark(protocol.RebootStatusRejected, protocol.RebootErrorNotRequired); err != nil {
				r.logger.Warn("could not reject reboot request", "error", err)
				release()
			}
			return
		}
		if err := mark(protocol.RebootStatusRebooting, ""); err != nil {
			// Without an acknowledgement the machine is not rebooted; a
			// later report response delivers the request again.
			r.logger.Warn("could not acknowledge reboot request", "error", err)
			release()
			return
		}
		var err error
		for attempt := range 3 {
			if attempt > 0 {
				time.Sleep(time.Second)
			}
			call, cancel := context.WithTimeout(detached, 10*time.Second)
			err = r.lifecycleCall(call, updater.ActionReboot)
			cancel()
			if err == nil {
				r.logger.Info("reboot scheduled by the panel", "operation_id", request.OperationID, "delay", protocol.RebootDelay)
				return
			}
		}
		r.logger.Error("could not schedule reboot", "error", err)
		if markErr := mark(protocol.RebootStatusFailed, protocol.RebootErrorUpdaterFailed); markErr != nil {
			r.logger.Warn("could not report reboot failure", "error", errors.Join(err, markErr))
		}
	}()
}
