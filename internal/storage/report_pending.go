package storage

import (
	"context"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

const activeUpgradeStatuses = "('requested','claimed','downloading','verifying','staging','installing','restarting','health_check')"

// ReportPending is a read-only snapshot for the session that just reported.
// A claim still validates the current session, authorization and operation.
func (s *Store) ReportPending(ctx context.Context, id string, report protocol.Report, types []protocol.ProbeType, upgradeProtocol int, now time.Time) (protocol.ReportPending, error) {
	google, egress := false, false
	for _, probeType := range types {
		google = google || probeType == protocol.ProbeTypeGoogleStatus
		egress = egress || probeType == protocol.ProbeTypePublicEgress
	}
	args := []any{id, int64(report.Epoch), report.SessionID, now.UnixMilli(), upgradeProtocol,
		PublicEgressReconnectSpacing.Milliseconds(), MaxOutstandingJobsPerAgent, google, egress}
	typesSQL := "NULL"
	if len(types) != 0 {
		markers := make([]string, len(types))
		for i, probeType := range types {
			markers[i] = "?" + strconv.Itoa(len(args)+1)
			args = append(args, string(probeType))
		}
		typesSQL = strings.Join(markers, ",")
	}
	var out protocol.ReportPending
	err := s.db.QueryRowContext(ctx, `
	WITH current_agent AS (
		SELECT a.id,a.youtube_check_enabled,c.remote_removal,c.country_code_lookup
		FROM agents a JOIN agent_state st ON st.agent_id=a.id
		LEFT JOIN agent_management_capabilities c ON c.agent_id=st.agent_id AND c.epoch=st.epoch AND c.session_id=st.session_id
		WHERE a.id=?1 AND st.epoch=?2 AND st.session_id=?3 AND a.revoked=0 AND a.disabled_at IS NULL
	), removal AS (
		SELECT delivery_count FROM agent_removal_operations WHERE agent_id=?1
	), outstanding AS (
		SELECT id, status, lease_until, probe_type, lease_epoch, lease_session_id, leased_at, not_before, expires_at, attempt
		FROM probe_jobs WHERE agent_id=?1 AND status IN ('queued','leased')
		    AND (expires_at>?4 OR (status='leased' AND lease_until>?4))
	)
	SELECT
		EXISTS(SELECT 1 FROM current_agent) AND NOT EXISTS(SELECT 1 FROM removal) AND (
			COALESCE((SELECT lease_epoch=?2 AND lease_session_id=?3 FROM outstanding
				WHERE status='leased' AND lease_until>?4 AND probe_type IN (`+typesSQL+`)
				ORDER BY leased_at,id LIMIT 1),
				EXISTS(SELECT 1 FROM outstanding WHERE (status='queued' OR lease_until<=?4)
					AND not_before<=?4 AND expires_at>?4 AND attempt<9223372036854775807 AND probe_type IN (`+typesSQL+`)))
			OR (
				(SELECT COUNT(*) FROM outstanding)<?7 AND (
					(?8 AND (SELECT youtube_check_enabled FROM current_agent)=1
						AND NOT EXISTS(SELECT 1 FROM outstanding WHERE probe_type='google_status')
						AND NOT EXISTS(SELECT 1 FROM agent_google_status WHERE agent_id=?1 AND next_due_at>?4))
					OR (?9 AND NOT EXISTS(SELECT 1 FROM outstanding WHERE probe_type='public_egress')
						AND EXISTS(SELECT 1 FROM agent_public_egress_control e WHERE e.agent_id=?1 AND e.enabled=1 AND (
							e.next_check_at<=?4 OR ((e.session_epoch<>?2 OR e.session_id<>?3) AND
								?4-COALESCE((SELECT MAX(created_at) FROM probe_jobs WHERE agent_id=?1 AND probe_type='public_egress'),0)>=?6))))
				)
			)
		),
		EXISTS(SELECT 1 FROM current_agent) AND NOT EXISTS(SELECT 1 FROM removal) AND
			COALESCE((SELECT required_protocol<=?5 FROM agent_upgrade_operations
				WHERE agent_id=?1 AND status IN `+activeUpgradeStatuses+` ORDER BY created_at LIMIT 1),0),
		EXISTS(SELECT 1 FROM current_agent WHERE remote_removal=1) AND
			EXISTS(SELECT 1 FROM removal WHERE delivery_count<9223372036854775807),
		EXISTS(SELECT 1 FROM current_agent WHERE country_code_lookup=1) AND
			EXISTS(SELECT 1 FROM agent_country_code_lookups WHERE agent_id=?1 AND status='requested' AND cancelled=0)
	`, args...).Scan(&out.Jobs, &out.Upgrade, &out.Removal, &out.CountryLookup)
	return out, err
}
