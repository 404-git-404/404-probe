package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

const outboundHeartbeatInterval = 5 * time.Minute

func (r *Runner) runOutboundDiscovery(ctx context.Context) {
	local := clashClient{endpoint: r.config.ClashAPIURL, client: r.client, orderPath: r.config.SelectorOrderPath, structure: r.systemCollector.SingboxStructure}
	var lastStatus protocol.OutboundStatus
	var lastPublished *protocol.OutboundSnapshot
	var lastPublishedAt time.Time
	consecutiveFailures := 0
	capabilityReady := (<-chan struct{})(r.interactiveControlReady)
	for {
		if ctx.Err() != nil {
			return
		}
		r.outboundMu.Lock()
		snapshot, discoverErr := local.discoverOrdered(ctx, r.outboundGraphSupported.Load())
		if ctx.Err() != nil {
			r.outboundMu.Unlock()
			return
		}
		status := outboundStatus(discoverErr)
		available := status == protocol.OutboundStatusConnected
		r.clashControlReady.Store(available)
		if lastStatus != status {
			if discoverErr != nil {
				r.logger.Warn("sing-box Clash API discovery state changed", "status", status)
			} else if lastStatus != "" {
				r.logger.Info("sing-box Clash API available again")
			}
			lastStatus = status
		}
		if r.interactiveControlSupported.Load() {
			snapshot.Status = status
		} else {
			snapshot.Status = ""
		}
		var publishErr error
		now := time.Now()
		if lastPublished == nil || !reflect.DeepEqual(*lastPublished, snapshot) || now.Sub(lastPublishedAt) >= r.outboundHeartbeatInterval {
			publishErr = r.postOutboundSnapshot(ctx, snapshot)
			if publishErr == nil {
				copy := snapshot
				lastPublished = &copy
				lastPublishedAt = now
			}
		}
		r.outboundMu.Unlock()
		if publishErr != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(publishErr, ErrAgentDisabled) || errors.Is(publishErr, ErrAgentRevoked) {
				return
			}
			r.logger.Warn("publish outbound snapshot failed; will retry", "error", publishErr)
		}
		delay := r.config.OutboundInterval
		if !available || publishErr != nil {
			index := consecutiveFailures
			if index >= len(r.outboundRetrySteps) {
				index = len(r.outboundRetrySteps) - 1
			}
			delay = r.outboundJitter(r.outboundRetrySteps[index])
			consecutiveFailures++
		} else {
			consecutiveFailures = 0
			delay = capOutboundDelayAtHeartbeat(now, lastPublishedAt, delay, r.outboundHeartbeatInterval)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return
		case <-capabilityReady:
			stopTimer(timer)
			capabilityReady = nil
		case <-timer.C:
		}
	}
}

func capOutboundDelayAtHeartbeat(now, lastPublishedAt time.Time, delay, heartbeatInterval time.Duration) time.Duration {
	if lastPublishedAt.IsZero() {
		return delay
	}
	remaining := lastPublishedAt.Add(heartbeatInterval).Sub(now)
	if remaining <= 0 {
		return 0
	}
	if delay > remaining {
		return remaining
	}
	return delay
}

func jitterOutboundDelay(delay time.Duration) time.Duration {
	// Stable process-local jitter avoids synchronizing many Agents after a
	// Server/network outage without requiring another source of authority.
	nanos := time.Now().UnixNano()%2001 - 1000
	return delay + time.Duration(int64(delay)*nanos/10000)
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func outboundStatus(err error) protocol.OutboundStatus {
	if err == nil {
		return protocol.OutboundStatusConnected
	}
	var typed *selectorSwitchError
	if errors.As(err, &typed) {
		switch typed.category {
		case "clash_api_not_detected":
			return protocol.OutboundStatusNotDetected
		case "clash_api_auth_required":
			return protocol.OutboundStatusAuthRequired
		}
	}
	return protocol.OutboundStatusUnavailable
}

func (r *Runner) postOutboundSnapshot(ctx context.Context, snapshot protocol.OutboundSnapshot) error {
	limit := protocol.MaxOutboundSnapshotBytes
	if !r.outboundGraphSupported.Load() {
		// The report capability may have changed since discovery read Clash.
		snapshot.Graph, snapshot.GraphOmitted = nil, ""
		limit = protocol.LegacyOutboundSnapshotBytes
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if len(body) > limit {
		return fmt.Errorf("outbound snapshot exceeds %d bytes", limit)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.config.ServerURL, "/")+"/api/v1/agent/outbounds", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	response, err := doAgentServerRequest(r.client, req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		return fmt.Errorf("read outbound API response: %w", err)
	}
	if len(responseBody) > 4096 {
		return errors.New("outbound API response is too large")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		apiErr := decodeJobHTTPError(response.StatusCode, responseBody)
		var typed *jobHTTPError
		if errors.As(apiErr, &typed) {
			if typed.StatusCode == http.StatusUnauthorized && typed.Code == "agent_revoked" {
				return ErrAgentRevoked
			}
			if typed.StatusCode == http.StatusLocked && typed.Code == "agent_disabled" {
				return ErrAgentDisabled
			}
		}
		return apiErr
	}
	var ack struct {
		Accepted bool `json:"accepted"`
	}
	if err := decodeStrictJobResponse(responseBody, &ack); err != nil || !ack.Accepted {
		return errors.New("outbound API returned an invalid acknowledgement")
	}
	return nil
}
