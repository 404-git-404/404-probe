package storage

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"404-probe/internal/protocol"
)

const (
	outagePanelReboot  = "panel_reboot"
	outageShutdown     = "shutdown"
	outagePowerLoss    = "power_loss"
	outageHostReboot   = "host_reboot"
	outagePanelStopped = "panel_stopped"
	outageAgentStopped = "agent_stopped"
	outageNetwork      = "network"
	outageReattached   = "reattached"
	outagePaused       = "paused_before_recovery"
	outageResumeGrace  = 2 * time.Minute
	outageMin          = time.Minute
	maxOutageDetails   = 200
)

type AgentOutage struct {
	StartedAt  int64  `json:"started_at"`
	EndedAt    *int64 `json:"ended_at"`
	DurationMS int64  `json:"duration_ms"`
	Reason     string `json:"reason"`
}

type AgentOutages struct {
	Count      int           `json:"count"`
	TotalMS    int64         `json:"total_ms"`
	ShortCount int           `json:"short_count"`
	PanelCount int           `json:"panel_count"`
	Offline    bool          `json:"offline"`
	Details    []AgentOutage `json:"details"`
}

type outageEvent struct {
	at     int64
	kind   string
	reason string
}

func outageRecoveryReason(ctx context.Context, tx *sql.Tx, previous, current State, previousExit string) (string, error) {
	var offline outageEvent
	err := tx.QueryRowContext(ctx, `SELECT at,kind,COALESCE(reason,'') FROM agent_presence_events
		WHERE agent_id=? AND at<=? ORDER BY at DESC,id DESC LIMIT 1`, current.AgentID, current.LastSeen).
		Scan(&offline.at, &offline.kind, &offline.reason)
	if errors.Is(err, sql.ErrNoRows) {
		// Earlier versions could discard the start of a long ongoing outage.
		err = tx.QueryRowContext(ctx, `SELECT kind FROM agent_presence_anchor WHERE agent_id=?`, current.AgentID).Scan(&offline.kind)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
	}
	if err != nil {
		return "", err
	}
	if offline.kind != "offline" && offline.kind != "resumed" {
		return "", nil
	}
	if previous.LastSeen == 0 {
		// Reattachment deliberately discards the old state, but its
		// sessions and presence timeline still identify an existing Agent.
		var previouslySeen bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_sessions
			WHERE agent_id=? AND first_seen<?)`, current.AgentID, current.LastSeen).Scan(&previouslySeen)
		if offline.reason == outagePanelStopped {
			return outagePanelStopped, err
		}
		if previouslySeen {
			return outageReattached, err
		}
		return "", err
	}
	if offline.kind == "resumed" && current.LastSeen-offline.at <= outageResumeGrace.Milliseconds() {
		return "", nil
	}

	bootAt := int64(0)
	if current.LastSeen > 0 && current.Uptime <= uint64(current.LastSeen/1000) {
		bootAt = current.LastSeen - int64(current.Uptime)*1000
	}
	if (previous.BootID != "" && current.BootID != "" && previous.BootID != current.BootID) || bootAt > previous.LastSeen {
		var panelReboot bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_reboots
			WHERE agent_id=? AND boot_id=? AND acked_at BETWEEN ? AND ?
			AND (state='succeeded' AND finished_at=? OR
				state IN ('rebooting','timeout') AND ? BETWEEN acked_at-1000 AND acked_at+?))`,
			current.AgentID, previous.BootID, previous.LastSeen-protocol.RebootAckTimeout.Milliseconds(),
			current.LastSeen, current.LastSeen, bootAt, protocol.RebootRecoveryTimeout.Milliseconds()).Scan(&panelReboot)
		if err != nil {
			return "", err
		}
		if panelReboot {
			return outagePanelReboot, nil
		}
		switch previousExit {
		case protocol.AgentExitClean:
			return outageShutdown, nil
		case protocol.AgentExitUnclean:
			return outagePowerLoss, nil
		default:
			return outageHostReboot, nil
		}
	}

	var panelStopped bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM server_runs next JOIN server_runs prior
			ON prior.id=(SELECT id FROM server_runs WHERE id<next.id ORDER BY id DESC LIMIT 1)
		WHERE next.started_at BETWEEN ? AND ?
			AND next.started_at>=? AND next.started_at>prior.last_alive_at
			AND ABS(prior.last_alive_at-?)<90000
	)`, current.LastSeen-(3*time.Minute).Milliseconds(), current.LastSeen, previous.LastSeen, previous.LastSeen).Scan(&panelStopped)
	if err != nil {
		return "", err
	}
	switch {
	case panelStopped || offline.reason == outagePanelStopped:
		return outagePanelStopped, nil
	case current.SessionID != previous.SessionID:
		return outageAgentStopped, nil
	default:
		return outageNetwork, nil
	}
}

func (s *Store) AgentOutages(ctx context.Context, id string, now time.Time) (AgentOutages, error) {
	result := AgentOutages{Details: []AgentOutage{}}
	tx, err := s.beginNetworkStatusRead(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err := networkAgentExists(ctx, tx, id); err != nil {
		return result, err
	}

	end := now.UnixMilli()
	start := now.Add(-QualityHistoryRetention).UnixMilli()
	var deadline, firstSeen int64
	var anchor string
	err = tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT offline_at FROM agent_presence WHERE agent_id=?),0),
		COALESCE((SELECT MIN(first_seen) FROM agent_sessions WHERE agent_id=?),
			(SELECT MIN(at) FROM agent_presence_events WHERE agent_id=? AND kind='online'),0),
		COALESCE((SELECT kind FROM agent_presence_anchor WHERE agent_id=?),'')`, id, id, id, id).Scan(&deadline, &firstSeen, &anchor)
	if err != nil || firstSeen == 0 || firstSeen > end {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT at,kind,COALESCE(reason,'') FROM (
		SELECT id,at,kind,reason FROM agent_presence_events
		WHERE id=(SELECT id FROM agent_presence_events WHERE agent_id=? AND at<? ORDER BY at DESC,id DESC LIMIT 1)
		UNION ALL
		SELECT id,at,kind,reason FROM agent_presence_events WHERE agent_id=? AND at>=? AND at<=?
	) ORDER BY at,id`, id, start, id, start, end)
	if err != nil {
		return result, err
	}
	defer rows.Close()

	var pending outageEvent
	details := make([]AgentOutage, 0, maxOutageDetails)
	detailsCount := 0
	complete := func(at int64, reason string, recovered, ongoing bool) {
		if pending.kind == "" || at <= start || (recovered && pending.kind == "resumed" && at-pending.at <= outageResumeGrace.Milliseconds()) {
			return
		}
		if reason == "" {
			reason = pending.reason
		}
		duration := at - pending.at
		switch {
		case reason == outagePanelStopped && !ongoing:
			result.PanelCount++
			return
		case duration < outageMin.Milliseconds() && !ongoing:
			result.ShortCount++
			return
		case duration >= outageMin.Milliseconds() && reason != outagePanelStopped:
			result.Count++
			result.TotalMS += at - max(start, pending.at)
		}
		item := AgentOutage{StartedAt: pending.at, DurationMS: duration, Reason: reason}
		if !ongoing {
			item.EndedAt = &at
		} else {
			result.Offline = true
			item.Reason = ""
		}
		if detailsCount < maxOutageDetails {
			details = append(details, item)
		} else {
			details[detailsCount%maxOutageDetails] = item
		}
		detailsCount++
	}
	apply := func(event outageEvent) {
		switch event.kind {
		case "resumed", "offline":
			if pending.kind == "" && event.at > firstSeen {
				pending = event
			}
		case "paused", "online":
			reason := event.reason
			if event.kind == "paused" && pending.reason == "" {
				reason = outagePaused
			}
			complete(event.at, reason, event.kind == "online", false)
			pending = outageEvent{}
		}
	}
	// Older installations may have pruned the original event. The anchor
	// still represents an outage that overlaps the entire window so far.
	if firstSeen < start && (anchor == "offline" || anchor == "resumed") {
		pending = outageEvent{at: start, kind: "offline"}
	}
	for rows.Next() {
		var event outageEvent
		if err := rows.Scan(&event.at, &event.kind, &event.reason); err != nil {
			return result, err
		}
		if event.at < start {
			pending = outageEvent{}
		}
		apply(event)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if deadline > 0 && deadline < end {
		apply(outageEvent{at: deadline, kind: "offline"})
	}
	complete(end, "", false, true)
	if detailsCount > maxOutageDetails {
		offset := detailsCount % maxOutageDetails
		result.Details = append(result.Details, details[offset:]...)
		result.Details = append(result.Details, details[:offset]...)
	} else {
		result.Details = append(result.Details, details...)
	}
	slices.Reverse(result.Details)
	return result, tx.Commit()
}
