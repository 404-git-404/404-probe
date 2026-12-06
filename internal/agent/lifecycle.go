package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/updater"
)

const manualUninstallCommand = "sudo 404-probe-install uninstall agent --confirm-delete-data"

type uninstallAttempt struct {
	done     chan struct{}
	launched bool
}

func (r *Runner) lifecycleCall(ctx context.Context, action updater.Action) error {
	if r.config.LocalServerAgent || r.config.UpdaterSocket == "" {
		return errors.New("managed remote Agent updater unavailable")
	}
	response, err := (updater.Client{Socket: r.config.UpdaterSocket, Timeout: 10 * time.Second}).Call(ctx, updater.Request{
		ProtocolVersion: updater.ProtocolVersion, Action: action,
	})
	if err != nil {
		return err
	}
	if !response.Accepted {
		return errors.New("updater did not accept lifecycle action")
	}
	return nil
}

func (r *Runner) acceptUninstall(ctx context.Context, request protocol.AgentUninstallRequest) {
	if request.Validate() != nil || r.config.LocalServerAgent {
		return
	}
	attempt := &uninstallAttempt{done: make(chan struct{})}
	if !r.uninstalling.CompareAndSwap(nil, attempt) {
		return
	}
	go func() {
		defer close(attempt.done)
		// Jobs racing with revocation must not cancel the acknowledgement
		// response or the local handoff after Server commits it.
		detached := context.WithValue(context.WithoutCancel(ctx), agentAuthenticationKey{}, (*agentAuthentication)(nil))
		ack, cancel := context.WithTimeout(detached, r.config.Timeout)
		server := agentRemovalHTTPClient{baseURL: strings.TrimRight(r.config.ServerURL, "/"), token: r.config.Token, client: r.client}
		var err error
		for range 3 {
			err = server.markUninstalling(ack, request.OperationID, r.epoch, r.sessionID)
			if err == nil || ack.Err() != nil {
				break
			}
		}
		cancel()
		if err != nil {
			r.logger.Warn("could not acknowledge Agent uninstall", "error", err)
			r.uninstalling.CompareAndSwap(attempt, nil)
			return
		}
		for attemptNumber := range 3 {
			if attemptNumber > 0 {
				time.Sleep(time.Second)
			}
			handoff, cancel := context.WithTimeout(detached, 10*time.Second)
			err = r.lifecycleCall(handoff, updater.ActionUninstall)
			cancel()
			if err == nil {
				attempt.launched = true
				return
			}
		}
		r.logger.Error("could not launch Agent uninstall", "error", err, "command", manualUninstallCommand)
		r.uninstalling.CompareAndSwap(attempt, nil)
	}()
}

func terminalCredential(err error) bool {
	return errors.Is(err, ErrAgentDeleted) || errors.Is(err, ErrAgentReattached)
}

func (r *Runner) stopRetiredAgent(ctx context.Context, reason error) error {
	r.preserveDiskProbe = true
	if attempt := r.uninstalling.Load(); attempt != nil {
		select {
		case <-ctx.Done():
			return nil
		case <-attempt.done:
			if attempt.launched {
				// The transient uninstaller will stop this service.
				fallback := time.NewTimer(2 * time.Minute)
				defer fallback.Stop()
				select {
				case <-ctx.Done():
					return nil
				case <-fallback.C:
				}
			}
		}
	}
	r.logger.Warn("retiring Agent", "reason", reason, "manual_uninstall", manualUninstallCommand)
	if r.config.LocalServerAgent {
		<-ctx.Done()
		return nil
	}
	for ctx.Err() == nil {
		// Allow the transient unit to stop this service. Retry if systemd
		// accepted the start but the command did not actually stop us.
		_ = r.lifecycleCall(ctx, updater.ActionDisable)
		timer := time.NewTimer(15 * time.Second)
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return nil
		case <-timer.C:
		}
	}
	return nil
}
