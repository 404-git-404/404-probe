package storage

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"404-probe/internal/protocol"
)

const diskEventRetention = 30 * 24 * time.Hour

type DiskEvent struct {
	Kind            string `json:"kind"`
	Reason          string `json:"reason"`
	Device          string `json:"device"`
	Root            bool   `json:"root"`
	StartedAt       int64  `json:"started_at"`
	EndedAt         *int64 `json:"ended_at"`
	DurationSeconds int64  `json:"duration_seconds"`
	ProbeMS         int64  `json:"probe_ms,omitempty"`
	Ext4Errors      int64  `json:"ext4_errors,omitempty"`
	StartupFailure  bool   `json:"startup_failure,omitempty"`
}

type DiskAlert struct {
	Active         []DiskEvent `json:"active"`
	Last           *DiskEvent  `json:"last"`
	Count30d       int         `json:"count_30d"`
	NeedsAttention bool        `json:"needs_attention"`
}

func syncDiskEventsTx(ctx context.Context, tx *sql.Tx, report protocol.Report, previous, current *HostHealthState, received time.Time) error {
	id, now := report.AgentID, received.UnixMilli()
	cutoff := received.Add(-diskEventRetention).UnixMilli()
	if current != nil && current.closeStallsAt != 0 {
		if err := closeStallsBeforeRestartTx(ctx, tx, id, report.DiskStalls, current.closeStallsAt); err != nil {
			return err
		}
	}
	var disk *protocol.DiskHealth
	if report.HostHealth != nil {
		disk = &report.HostHealth.Disk
	}
	root := ""
	if disk != nil && (disk.Status == protocol.DiskError || disk.ProbeMS > 15000 || disk.ReadOnlySuper != nil && *disk.ReadOnlySuper) {
		var err error
		root, err = rootDiskDeviceTx(ctx, tx, id)
		if err != nil {
			return err
		}
	}
	stalls := slices.Clone(report.DiskStalls)
	if disk != nil && disk.StalledSince != 0 {
		covered := slices.ContainsFunc(stalls, func(s protocol.DiskStall) bool {
			return s.EndedAt == 0 && s.StartedAt <= disk.StalledSince &&
				(root == "" || root == s.Device || s.Device == "")
		})
		if !covered {
			stalls = append(stalls, protocol.DiskStall{Device: root, StartedAt: disk.StalledSince, DurationSeconds: disk.StalledSeconds})
		}
	}
	// The wire list puts live events first. Apply completed intervals before
	// live intervals so replayed history cannot close newer live evidence.
	slices.SortStableFunc(stalls, func(a, b protocol.DiskStall) int {
		if (a.EndedAt == 0) == (b.EndedAt == 0) {
			return 0
		}
		if a.EndedAt == 0 {
			return 1
		}
		return -1
	})
	for _, stall := range stalls {
		start := min(stall.StartedAt, now)
		end := min(stall.EndedAt, now)
		if end != 0 && end < cutoff {
			continue
		}
		if end == 0 && start < cutoff && stall.DurationSeconds == 0 {
			continue
		}
		event := DiskEvent{Kind: "stall", Reason: "stall", Device: stall.Device, StartedAt: start}
		if end != 0 {
			event.EndedAt = &end
			if disk != nil && disk.ProbeMS > 30000 && disk.CheckedAt > 0 &&
				start <= disk.CheckedAt && disk.CheckedAt <= end+1000 {
				event.ProbeMS = disk.ProbeMS
			}
		}
		if err := mergeDiskStallTx(ctx, tx, id, event, now); err != nil {
			return err
		}
	}
	if disk == nil {
		return nil
	}
	checked := min(disk.CheckedAt, now)
	hasPrevious := previous != nil && previous.Current != nil
	nextProbe := checked >= cutoff && checked != 0 && (!hasPrevious || disk.CheckedAt != previous.Current.Disk.CheckedAt)
	if nextProbe && disk.ProbeMS > 15000 {
		start := max(1, checked-disk.ProbeMS)
		event := DiskEvent{Kind: "stall", Reason: "slow", Device: root, StartedAt: start, EndedAt: &checked, ProbeMS: disk.ProbeMS}
		if disk.ProbeMS > 30000 {
			event.Reason = "stall"
			// CX-S1 sends the recovered root interval with its physical
			// name when that name is known. Attach the timing to each
			// corresponding per-device interval without inventing a row.
			matched := false
			for _, stall := range stalls {
				if stall.EndedAt != 0 && stall.StartedAt <= disk.CheckedAt && stall.EndedAt >= disk.CheckedAt-1000 {
					event.Device = stall.Device
					if err := mergeDiskStallTx(ctx, tx, id, event, now); err != nil {
						return err
					}
					matched = true
				}
			}
			if !matched {
				if err := mergeDiskStallTx(ctx, tx, id, event, now); err != nil {
					return err
				}
			}
		} else if err := insertDiskEventTx(ctx, tx, id, event); err != nil {
			return err
		}
	}
	// A complete probe without a stalled signal can close a legacy root
	// interval, including when the Agent restarted and lost its in-memory list.
	if disk.Status != protocol.DiskUnknown && disk.StalledSince == 0 && checked != 0 && nextProbe {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ended_at=MAX(started_at,?)
			WHERE agent_id=? AND kind='stall' AND reason='stall' AND device='' AND ended_at IS NULL`, checked, id); err != nil {
			return err
		}
	}
	for _, reason := range []struct {
		wire protocol.DiskHealthReason
		code string
	}{
		{protocol.DiskWriteEIO, "write_error"}, {protocol.DiskReadEIO, "read_error"},
		{protocol.DiskReadMismatch, "read_back_mismatch"}, {protocol.DiskReadOnly, "read_only"},
	} {
		active := slices.Contains(disk.Reasons, reason.wire)
		if reason.wire == protocol.DiskReadOnly && disk.ReadOnlySuper != nil {
			active = active || *disk.ReadOnlySuper
		}
		if active {
			start := min(disk.StartedAt, now)
			if hasPrevious && !slices.Contains(previous.Current.Disk.Reasons, reason.wire) {
				start = max(start, checked)
			}
			if start <= 0 {
				start = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_disk_events(agent_id,kind,reason,device,started_at,probe_ms)
				SELECT ?,'fault',?,?,?,? WHERE NOT EXISTS (
				SELECT 1 FROM agent_disk_events WHERE agent_id=? AND reason=? AND startup_failure=0 AND ended_at IS NULL)`,
				id, reason.code, root, start, disk.ProbeMS, id, reason.code); err != nil {
				return err
			}
		} else if disk.Status != protocol.DiskUnknown {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ended_at=MAX(started_at,?)
				WHERE agent_id=? AND reason=? AND startup_failure=0 AND ended_at IS NULL`, max(checked, min(disk.StartedAt, now)), id, reason.code); err != nil {
				return err
			}
		}
	}
	if err := observeExt4EventsTx(ctx, tx, id, disk, previous, now); err != nil {
		return err
	}
	return nil
}

// A restarted Agent no longer knows the stall intervals it was tracking. On
// its first complete healthy probe, every stall interval that was still open
// before the restart ends at the last report received before the restart,
// unless the new process reports that device as stalled again.
func closeStallsBeforeRestartTx(ctx context.Context, tx *sql.Tx, id string, stalls []protocol.DiskStall, closeAt int64) error {
	live := []any{}
	placeholders := ""
	for _, stall := range stalls {
		if stall.EndedAt != 0 {
			continue
		}
		if stall.Device == "" {
			// An unnamed live interval may belong to any device.
			return nil
		}
		live = append(live, stall.Device)
		placeholders += ",?"
	}
	query := `UPDATE agent_disk_events SET ended_at=MAX(started_at,?)
		WHERE agent_id=? AND kind='stall' AND ended_at IS NULL AND started_at<=?`
	args := []any{closeAt, id, closeAt}
	if len(live) > 0 {
		query += ` AND device NOT IN (` + placeholders[1:] + `)`
		args = append(args, live...)
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

const rootDiskMountsSQL = `FROM agent_hardware h, json_each(h.payload_json,'$.details.physical_disks') p,
	json_each(p.value,'$.volumes') v, json_each(v.value,'$.mounts') m
	WHERE m.value='/'`

// Hardware describes root mounts from physical disks through any logical
// volume. A multi-disk root does not have a unique device name.
func rootDiskDeviceTx(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var device string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(CASE WHEN COUNT(DISTINCT p.value ->> '$.device')=1
		THEN MAX(p.value ->> '$.device') END,'')
		`+rootDiskMountsSQL+` AND h.agent_id=?`, id).Scan(&device)
	return device, err
}

func observeExt4EventsTx(ctx context.Context, tx *sql.Tx, id string, disk *protocol.DiskHealth, previous *HostHealthState, now int64) error {
	var increase uint64
	if previous != nil && previous.Current != nil {
		for _, fs := range disk.Filesystems {
			if fs.Ext4Errors == nil {
				continue
			}
			for _, old := range previous.Current.Disk.Filesystems {
				if old.Scope == fs.Scope && old.Ext4Errors != nil && *fs.Ext4Errors > *old.Ext4Errors {
					increase += *fs.Ext4Errors - *old.Ext4Errors
				}
			}
		}
	}
	if slices.Contains(disk.Reasons, protocol.DiskExt4Errors) {
		if increase == 0 {
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ext4_errors=ext4_errors+?
			WHERE agent_id=? AND reason='ext4_errors' AND ended_at IS NULL`, increase, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n > 0 {
			return err
		}
		return insertDiskEventTx(ctx, tx, id, DiskEvent{Kind: "fault", Reason: "ext4_errors", StartedAt: now, Ext4Errors: int64(increase)})
	}
	if disk.Status != protocol.DiskUnknown {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ended_at=MAX(started_at,?)
			WHERE agent_id=? AND reason='ext4_errors' AND ended_at IS NULL`, now, id); err != nil {
			return err
		}
	}
	if increase > 0 {
		return insertDiskEventTx(ctx, tx, id, DiskEvent{Kind: "fault", Reason: "ext4_errors", StartedAt: now, EndedAt: &now, Ext4Errors: int64(increase)})
	}
	return nil
}

func insertDiskEventTx(ctx context.Context, tx *sql.Tx, id string, event DiskEvent) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_disk_events
		(agent_id,kind,reason,device,started_at,ended_at,probe_ms,ext4_errors,startup_failure) VALUES(?,?,?,?,?,?,?,?,?)`,
		id, event.Kind, event.Reason, event.Device, event.StartedAt, event.EndedAt, event.ProbeMS, event.Ext4Errors, event.StartupFailure)
	return err
}

func mergeDiskStallTx(ctx context.Context, tx *sql.Tx, id string, event DiskEvent, now int64) error {
	ends := now
	if event.EndedAt != nil {
		ends = *event.EndedAt
	}
	// A previously unmapped root interval can be corrected to a physical
	// device. An unmapped fallback only joins a single unambiguous device.
	rows, err := tx.QueryContext(ctx, `SELECT id,device,started_at,ended_at,probe_ms FROM agent_disk_events
		WHERE agent_id=? AND reason='stall' AND (device=? OR device='' OR ?='')
		AND started_at<=? AND (ended_at IS NULL OR ended_at>=?)
		ORDER BY (device=?) DESC,id`, id, event.Device, event.Device, ends, event.StartedAt, event.Device)
	if err != nil {
		return err
	}
	type match struct {
		id, start, probe int64
		device           string
		end              sql.NullInt64
	}
	var matches []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.id, &m.device, &m.start, &m.end, &m.probe); err != nil {
			rows.Close()
			return err
		}
		matches = append(matches, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if event.Device == "" {
		var unique string
		for _, m := range matches {
			if m.device != "" && unique != "" && m.device != unique {
				unique = ""
				break
			}
			if m.device != "" {
				unique = m.device
			}
		}
		event.Device = unique
		matches = slices.DeleteFunc(matches, func(m match) bool { return m.device != "" && m.device != unique })
	}
	if len(matches) == 0 {
		return insertDiskEventTx(ctx, tx, id, event)
	}
	for _, m := range matches {
		event.StartedAt = min(event.StartedAt, m.start)
		event.ProbeMS = max(event.ProbeMS, m.probe)
		if event.EndedAt != nil && m.end.Valid {
			ends = max(ends, m.end.Int64)
		}
	}
	if event.EndedAt != nil {
		event.EndedAt = &ends
	}
	if len(matches) == 1 {
		m := matches[0]
		sameEnd := event.EndedAt == nil && !m.end.Valid || event.EndedAt != nil && m.end.Valid && *event.EndedAt == m.end.Int64
		if sameEnd && event.StartedAt == m.start && event.ProbeMS == m.probe && event.Device == m.device {
			return nil
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET device=?,started_at=?,ended_at=?,probe_ms=? WHERE id=?`,
		event.Device, event.StartedAt, event.EndedAt, event.ProbeMS, matches[0].id); err != nil {
		return err
	}
	for _, m := range matches[1:] {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_disk_events WHERE id=?`, m.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) AcknowledgeDiskEvents(ctx context.Context, id string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE agents SET disk_fault_acknowledged_at=MAX(disk_fault_acknowledged_at,?) WHERE id=? AND deleting=0`, now.UnixMilli(), id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		err = ErrAgentNotFound
	}
	return err
}

func scanDiskEvent(row dashboardScanner, now int64, prefix ...any) (DiskEvent, error) {
	var e DiskEvent
	err := row.Scan(append(prefix, &e.Kind, &e.Reason, &e.Device, &e.StartedAt, &e.EndedAt,
		&e.ProbeMS, &e.Ext4Errors, &e.StartupFailure, &e.Root)...)
	end := now
	if e.EndedAt != nil {
		end = *e.EndedAt
	}
	e.DurationSeconds = max(0, end-e.StartedAt) / 1000
	return e, err
}

// Empty device names are reserved by the Agent for unmapped root-probe events.
// The Server's separately recorded startup failure also has no device name.
const diskEventColumns = `kind,reason,device,started_at,ended_at,probe_ms,ext4_errors,startup_failure,
	CASE WHEN e.device='' THEN e.startup_failure=0 ELSE EXISTS (
		SELECT 1 ` + rootDiskMountsSQL + ` AND h.agent_id=e.agent_id AND p.value ->> '$.device'=e.device
	) END`

func (s *Store) ReadDiskEvents(ctx context.Context, id string, now time.Time) ([]DiskEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+diskEventColumns+` FROM agent_disk_events e
		WHERE agent_id=? AND (ended_at IS NULL OR ended_at>=?) ORDER BY COALESCE(ended_at,started_at) DESC,id DESC`,
		id, now.Add(-diskEventRetention).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []DiskEvent{}
	for rows.Next() {
		event, err := scanDiskEvent(rows, now.UnixMilli())
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) ReadDiskAlerts(ctx context.Context, id string, now time.Time) (map[string]DiskAlert, error) {
	query := `WITH events AS (
		SELECT e.*,a.disk_fault_acknowledged_at AS ack,
		COUNT(*) OVER(PARTITION BY e.agent_id) AS event_count,
		ROW_NUMBER() OVER(PARTITION BY e.agent_id ORDER BY
			(ended_at IS NOT NULL AND ended_at>a.disk_fault_acknowledged_at) DESC,ended_at DESC,e.id DESC) AS recent
		FROM agent_disk_events e JOIN visible_agents a ON a.id=e.agent_id
		WHERE (ended_at IS NULL OR ended_at>=?)`
	args := []any{now.Add(-diskEventRetention).UnixMilli()}
	if id != "" {
		query += " AND e.agent_id=?"
		args = append(args, id)
	}
	query += ") SELECT agent_id,event_count,ack," + diskEventColumns + " FROM events e WHERE ended_at IS NULL OR recent=1 ORDER BY started_at,id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]DiskAlert)
	for rows.Next() {
		var id string
		var count int
		var ack int64
		event, err := scanDiskEvent(rows, now.UnixMilli(), &id, &count, &ack)
		if err != nil {
			return nil, err
		}
		alert := out[id]
		alert.Count30d = count
		if event.EndedAt == nil {
			alert.Active = append(alert.Active, event)
		} else if *event.EndedAt > ack {
			alert.Last = &event
		}
		out[id] = alert
	}
	return out, rows.Err()
}

func (s *Store) CleanupDiskEvents(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_disk_events WHERE ended_at<?`, now.Add(-diskEventRetention).UnixMilli())
	return err
}
