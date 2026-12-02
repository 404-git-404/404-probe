package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

var ErrSecuritySnapshotChanged = errors.New("security baseline snapshot changed")

type SecurityBaseline struct {
	SecurityBaselineSummary
	Baseline, Current *protocol.SecuritySnapshot
}

type SecurityBaselineSummary struct {
	Status, Reason, SnapshotDigest             string
	BaselineAt, SnapshotAt, SnapshotReceivedAt int64
	ChangeCount                                int
	Changes                                    []SecurityChange
	SkippedCount, TruncatedCount               int
	Truncated                                  bool
}

const securityBaselineSummaryLimit = 20

func saveRootInventoriesTx(ctx context.Context, tx *sql.Tx, r protocol.Report, received time.Time) (protocol.RootInventoryRequest, error) {
	var request protocol.RootInventoryRequest
	checks := r.SystemChecks
	if checks == nil {
		return request, nil
	}
	baseline := checks.SecurityBaseline
	switch {
	case !checks.Supported:
		baseline = &protocol.SecurityBaselineReport{Status: protocol.InventoryUnavailable, Reason: "unsupported"}
	case baseline == nil && checks.RootStatus == protocol.CheckDisabled:
		baseline = &protocol.SecurityBaselineReport{Status: protocol.InventoryUnavailable, Reason: "root_collection_disabled"}
	case baseline == nil && (checks.RootStatus == protocol.CheckOK || checks.RootStatus == protocol.CheckError || checks.RootCollectedAt != 0):
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_security_baselines(agent_id,status) VALUES(?,'pending')
			ON CONFLICT(agent_id) DO UPDATE SET status='pending',reason=''
			WHERE snapshot_json IS NULL AND status NOT IN ('pending','error')`, r.AgentID); err != nil {
			return request, err
		}
	}
	if baseline != nil {
		missing, err := saveSecurityBaselineTx(ctx, tx, r.AgentID, *baseline, received)
		if err != nil {
			return request, err
		}
		request.SecurityBaseline = missing
	}
	structure := checks.SingboxStructure
	if !checks.Supported {
		structure = &protocol.SingboxStructureReport{Status: protocol.InventoryUnavailable, Reason: "unsupported"}
	}
	if structure != nil {
		missing, err := saveSingboxStructureTx(ctx, tx, r.AgentID, *structure)
		request.SingboxStructure = missing
		return request, err
	}
	return request, nil
}

func saveSecurityBaselineTx(ctx context.Context, tx *sql.Tx, id string, r protocol.SecurityBaselineReport, received time.Time) (bool, error) {
	if r.Status != protocol.CheckOK {
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_security_baselines(agent_id,status,reason) VALUES(?,?,?)
			ON CONFLICT(agent_id) DO UPDATE SET status=excluded.status,reason=excluded.reason
			WHERE status<>excluded.status OR reason<>excluded.reason`, id, r.Status, r.Reason)
		return false, err
	}
	if r.Snapshot == nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_security_baselines(agent_id,status) VALUES(?,'pending')
			ON CONFLICT(agent_id) DO UPDATE SET status='pending',reason=''
			WHERE snapshot_json IS NULL AND status NOT IN ('pending','error')`, id); err != nil {
			return false, err
		}
		// A heartbeat can describe a newer collection of identical contents. A
		// repeated observation must not extend freshness when the collector stops.
		return inventoryDocumentMissing(tx.ExecContext(ctx, `UPDATE agent_security_baselines
			SET status=CASE WHEN change_count>0 THEN 'changed' ELSE 'ok' END,reason='',
				snapshot_received_at=CASE WHEN snapshot_at<>? THEN ? ELSE snapshot_received_at END,snapshot_at=?
			WHERE agent_id=? AND snapshot_digest=? AND snapshot_json IS NOT NULL`,
			r.CollectedAt, received.UnixMilli(), r.CollectedAt, id, r.Digest))
	}
	body, err := json.Marshal(r.Snapshot)
	if err != nil {
		return false, err
	}
	var baselineRaw sql.NullString
	var baselineDigest string
	err = tx.QueryRowContext(ctx, `SELECT baseline_json,baseline_digest FROM agent_security_baselines WHERE agent_id=?`, id).
		Scan(&baselineRaw, &baselineDigest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	status, count, summary := protocol.CheckOK, 0, "[]"
	if baselineRaw.Valid && baselineDigest != r.Digest {
		var baseline protocol.SecuritySnapshot
		if err := json.Unmarshal([]byte(baselineRaw.String), &baseline); err != nil {
			return false, err
		}
		changes := SecurityChanges(&baseline, r.Snapshot)
		if count = len(changes); count > 0 {
			status = "changed"
			encoded, err := json.Marshal(changes[:min(count, securityBaselineSummaryLimit)])
			if err != nil {
				return false, err
			}
			summary = string(encoded)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_security_baselines
		(agent_id,status,baseline_json,baseline_digest,baseline_at,snapshot_json,snapshot_digest,snapshot_at,snapshot_received_at,change_count,changes_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET status=excluded.status,reason='',
			baseline_json=COALESCE(baseline_json,excluded.baseline_json),
			baseline_digest=CASE WHEN baseline_json IS NULL THEN excluded.baseline_digest ELSE baseline_digest END,
			baseline_at=CASE WHEN baseline_json IS NULL THEN excluded.baseline_at ELSE baseline_at END,
			snapshot_received_at=CASE WHEN snapshot_json IS NULL OR snapshot_digest<>excluded.snapshot_digest OR snapshot_at<>excluded.snapshot_at
				THEN excluded.snapshot_received_at ELSE snapshot_received_at END,
			snapshot_json=excluded.snapshot_json,snapshot_digest=excluded.snapshot_digest,snapshot_at=excluded.snapshot_at,
			change_count=excluded.change_count,changes_json=excluded.changes_json`,
		id, status, string(body), r.Digest, received.UnixMilli(), string(body), r.Digest, r.CollectedAt, received.UnixMilli(), count, summary)
	return false, err
}

func saveSingboxStructureTx(ctx context.Context, tx *sql.Tx, id string, r protocol.SingboxStructureReport) (bool, error) {
	if r.Status != protocol.CheckOK {
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_singbox_structures(agent_id,status,reason,collected_at) VALUES(?,?,?,?)
			ON CONFLICT(agent_id) DO UPDATE SET status=excluded.status,reason=excluded.reason,collected_at=excluded.collected_at
			WHERE status<>excluded.status OR reason<>excluded.reason OR collected_at<>excluded.collected_at`, id, r.Status, r.Reason, r.CollectedAt)
		return false, err
	}
	if r.Structure == nil {
		return inventoryDocumentMissing(tx.ExecContext(ctx, `UPDATE agent_singbox_structures SET status='ok',reason='',collected_at=?,truncated=?
			WHERE agent_id=? AND digest=? AND structure_json IS NOT NULL`, r.CollectedAt, r.Truncated, id, r.Digest))
	}
	body, err := json.Marshal(r.Structure)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_singbox_structures(agent_id,status,collected_at,digest,truncated,structure_json)
		VALUES(?,'ok',?,?,?,?) ON CONFLICT(agent_id) DO UPDATE SET status='ok',reason='',collected_at=excluded.collected_at,
			digest=excluded.digest,truncated=excluded.truncated,structure_json=excluded.structure_json`,
		id, r.CollectedAt, r.Digest, r.Truncated, string(body))
	return false, err
}

func inventoryDocumentMissing(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 0, err
}

const securityBaselineMetadata = `status,reason,baseline_at,snapshot_at,snapshot_received_at,snapshot_digest,change_count`
const securityBaselineNotes = `COALESCE(json_extract(snapshot_json,'$.skipped_count'),json_array_length(snapshot_json,'$.skipped'),0),
	COALESCE(json_extract(snapshot_json,'$.truncated_count'),0),COALESCE(json_extract(snapshot_json,'$.truncated'),0)`
const securityBaselineSummaryColumns = securityBaselineMetadata + `,` + securityBaselineNotes + `,changes_json`

func readSecurityBaselines(ctx context.Context, txn interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, ids []string) (map[string]SecurityBaselineSummary, error) {
	query := `SELECT agent_id,` + securityBaselineSummaryColumns + ` FROM agent_security_baselines`
	var args []any
	if ids != nil {
		if len(ids) == 0 {
			return map[string]SecurityBaselineSummary{}, nil
		}
		query += ` WHERE agent_id IN (` + strings.Repeat("?,", len(ids)-1) + `?)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := txn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]SecurityBaselineSummary)
	for rows.Next() {
		var id string
		baseline, err := scanSecurityBaselineSummary(rows, &id)
		if err != nil {
			return nil, err
		}
		out[id] = baseline
	}
	return out, rows.Err()
}

func (s *Store) SecurityBaselinesForAgents(ctx context.Context, ids []string) (map[string]SecurityBaselineSummary, error) {
	if len(ids) == 0 {
		return map[string]SecurityBaselineSummary{}, nil
	}
	return readSecurityBaselines(ctx, s.db, ids)
}

func (b *SecurityBaselineSummary) fields() []any {
	return []any{&b.Status, &b.Reason, &b.BaselineAt, &b.SnapshotAt, &b.SnapshotReceivedAt, &b.SnapshotDigest, &b.ChangeCount,
		&b.SkippedCount, &b.TruncatedCount, &b.Truncated}
}

func scanSecurityBaselineSummary(row dashboardScanner, prefix ...any) (SecurityBaselineSummary, error) {
	var b SecurityBaselineSummary
	var summary string
	fields := append(prefix, b.fields()...)
	if err := row.Scan(append(fields, &summary)...); err != nil {
		return b, err
	}
	return b, json.Unmarshal([]byte(summary), &b.Changes)
}

func (s *Store) SecurityBaselineSummary(ctx context.Context, id string) (SecurityBaselineSummary, error) {
	b, err := scanSecurityBaselineSummary(s.db.QueryRowContext(ctx, `SELECT `+securityBaselineSummaryColumns+` FROM agent_security_baselines WHERE agent_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SecurityBaselineSummary{}, s.checkRootInventoryAgent(ctx, id)
	}
	return b, err
}

func (s *Store) SecurityBaseline(ctx context.Context, id string) (SecurityBaseline, error) {
	var b SecurityBaseline
	var baseline, snapshot sql.NullString
	row := s.db.QueryRowContext(ctx, `SELECT `+securityBaselineMetadata+`,`+securityBaselineNotes+`,baseline_json,snapshot_json FROM agent_security_baselines WHERE agent_id=?`, id)
	err := row.Scan(append(b.fields(), &baseline, &snapshot)...)
	if errors.Is(err, sql.ErrNoRows) {
		return SecurityBaseline{}, s.checkRootInventoryAgent(ctx, id)
	}
	if err != nil {
		return b, err
	}
	if baseline.Valid {
		if err := json.Unmarshal([]byte(baseline.String), &b.Baseline); err != nil {
			return b, err
		}
	}
	if snapshot.Valid {
		if err := json.Unmarshal([]byte(snapshot.String), &b.Current); err != nil {
			return b, err
		}
	}
	return b, nil
}

func (s *Store) AcknowledgeSecurityBaseline(ctx context.Context, id, digest string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE agent_security_baselines
		SET baseline_json=snapshot_json,baseline_digest=snapshot_digest,baseline_at=?,
			status=CASE WHEN status='changed' THEN 'ok' ELSE status END,change_count=0,changes_json='[]'
		WHERE agent_id=? AND snapshot_digest=? AND snapshot_json IS NOT NULL`, now.UnixMilli(), id, digest)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 0 {
		return err
	}
	if err := s.checkRootInventoryAgent(ctx, id); err != nil {
		return err
	}
	return ErrSecuritySnapshotChanged
}

func (s *Store) SingboxStructure(ctx context.Context, id string) (protocol.SingboxStructureReport, error) {
	var r protocol.SingboxStructureReport
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT status,reason,collected_at,digest,truncated,structure_json
		FROM agent_singbox_structures WHERE agent_id=?`, id).Scan(&r.Status, &r.Reason, &r.CollectedAt, &r.Digest, &r.Truncated, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.SingboxStructureReport{Status: protocol.InventoryUnavailable, Reason: "not_collected"}, s.checkRootInventoryAgent(ctx, id)
	}
	if err != nil {
		return r, err
	}
	if r.Status == protocol.CheckOK && raw.Valid {
		err = json.Unmarshal([]byte(raw.String), &r.Structure)
	} else {
		r.Digest, r.Truncated = "", false
	}
	return r, err
}

func (s *Store) checkRootInventoryAgent(ctx context.Context, id string) error {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agents WHERE id=?)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrAgentNotFound
	}
	return nil
}
