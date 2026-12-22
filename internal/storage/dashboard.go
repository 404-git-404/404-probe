package storage

import (
	"404-probe/internal/protocol"
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type DashboardRecord struct {
	LastSystemUpdateRequest int64
	RemoteUninstall         bool
	PhysicalDiskCount       *int
	UnusedDiskCount         int
	SystemUpdateAllowed     bool
	SystemUpdateRunning     bool
	// RebootCapable is the current Agent session's reboot capability.
	RebootCapable bool
	// LastSystemUpdate is the latest panel system update, if any.
	LastSystemUpdate *SystemUpdateStatus
	// RecentSystemUpdates holds up to 5 recent panel updates (newest first).
	RecentSystemUpdates []SystemUpdateStatus
	// LastReboot is the latest panel reboot record from agent_reboots, if any.
	LastReboot *RebootStatus
	AgentControls
	SystemCheckIgnores             SystemCheckIgnores
	SecurityBaseline               SecurityBaselineSummary
	StartupDiskFailure             bool
	NetworkSlots                   [3]DashboardNetworkSlot
	Snapshot                       AgentSnapshot
	Plan                           *AgentPlan
	CountryCode, CountrySource     string
	Google                         *GoogleStatusSnapshot
	YouTubeManualRegion            string
	GoogleSupported, GooglePending bool
	Outbound                       *OutboundSnapshot
	TrafficTotals                  *TrafficTotals
}
type DashboardData struct {
	Catalog              OrganizationCatalog
	Records              []DashboardRecord
	YouTubeAdFreeRegions []string
}
type dashboardScanner interface{ Scan(...any) error }

// ReadDashboardData uses a fixed number of queries in one read transaction.
// It never projects an expired billing cycle into a misleading fresh zero.
func (s *Store) ReadDashboardData(ctx context.Context, now time.Time, offlineTimeout time.Duration, includeRevoked bool) (DashboardData, error) {
	out := DashboardData{Records: []DashboardRecord{}}
	nowMS, offlineMS, err := validateAgentSnapshotTime(now, offlineTimeout)
	if err != nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	out.Catalog, err = organizationCatalogTx(ctx, tx)
	if err != nil {
		return out, err
	}
	out.YouTubeAdFreeRegions, err = readYouTubeAdFreeRegions(ctx, tx)
	if err != nil {
		return out, err
	}
	agents := []Agent{}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,revoked,disabled_at,created_at,reattached_at FROM visible_agents ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var a Agent
		var disabled sql.NullInt64
		if err = rows.Scan(&a.ID, &a.Name, &a.Revoked, &disabled, &a.CreatedAt, &a.ReattachedAt); err != nil {
			rows.Close()
			return out, err
		}
		if disabled.Valid {
			v := disabled.Int64
			a.DisabledAt = &v
		}
		agents = append(agents, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	states := map[string]State{}
	rows, err = tx.QueryContext(ctx, `SELECT agent_id,`+stateColumns+` FROM agent_state`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		state, scanErr := scanDashboardState(rows)
		if scanErr != nil {
			rows.Close()
			return out, scanErr
		}
		states[state.AgentID] = state
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	plans := map[string]AgentPlan{}
	rows, err = tx.QueryContext(ctx, `SELECT `+agentPlanColumns+` FROM agent_plans`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		plan, scanErr := scanAgentPlan(rows)
		if scanErr != nil {
			rows.Close()
			return out, scanErr
		}
		plans[plan.AgentID] = plan
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT e.agent_id,e.payload FROM agent_public_egress e JOIN agent_public_egress_control c ON c.agent_id=e.agent_id WHERE c.enabled=1`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return out, err
		}
		var saved EgressState
		if len(raw) <= 4096 && json.Unmarshal([]byte(raw), &saved) == nil && saved.Version == 1 {
			saved.IPv4 = protocol.NormalizeStoredEgress(saved.IPv4, "ipv4", nowMS, nowMS)
			saved.IPv6 = protocol.NormalizeStoredEgress(saved.IPv6, "ipv6", nowMS, nowMS)
			state, ok := states[id]
			if ok {
				state.PublicEgress = saved
				states[id] = state
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	countries := map[string]string{}
	rows, err = tx.QueryContext(ctx, `SELECT agent_id,COALESCE(last_country_code,'') FROM agent_country_code_lookups`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id, code string
		if err = rows.Scan(&id, &code); err != nil {
			rows.Close()
			return out, err
		}
		countries[id] = code
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	cards, err := readDashboardCards(ctx, tx, now)
	if err != nil {
		return out, err
	}
	networkSlots, err := readDashboardNetworkSlots(ctx, tx, now, &s.dashboardSlots)
	if err != nil {
		return out, err
	}
	ignores, err := readSystemCheckIgnores(ctx, tx, nil)
	if err != nil {
		return out, err
	}
	baselines, err := readSecurityBaselines(ctx, tx, nil)
	if err != nil {
		return out, err
	}
	allUpdates, err := recentSystemUpdates(ctx, tx, now)
	if err != nil {
		return out, err
	}
	lastReboots, err := latestRebootsTx(ctx, tx, now, s.rebootFloorMS(nowMS))
	if err != nil {
		return out, err
	}
	for _, agent := range agents {
		if agent.Revoked && !includeRevoked {
			continue
		}
		record := cards[agent.ID]
		record.SystemCheckIgnores = ignores[agent.ID]
		record.SecurityBaseline = baselines[agent.ID]
		record.NetworkSlots = networkSlots[agent.ID]
		record.RecentSystemUpdates = allUpdates[agent.ID]
		if len(record.RecentSystemUpdates) > 0 {
			copy := record.RecentSystemUpdates[0]
			record.LastSystemUpdate = &copy
		}
		record.LastReboot = lastReboots[agent.ID]
		record.Snapshot = AgentSnapshot{Agent: agent, StateStale: true, RemoteUninstall: record.RemoteUninstall}
		record.CountrySource = "unknown"

		if state, ok := states[agent.ID]; ok {
			state.Name = agent.Name
			record.Snapshot.State = &state
			record.Snapshot.Online = !agent.Revoked && agent.DisabledAt == nil && state.LastSeen > 0 && state.LastSeen >= nowMS-offlineMS
			record.Snapshot.StateStale = !record.Snapshot.Online
			if state.CountryCode != "" {
				record.CountryCode, record.CountrySource = state.CountryCode, "automatic"
			}
		}
		if code := countries[agent.ID]; code != "" {
			record.CountryCode, record.CountrySource = code, "lookup"
		}
		if plan, ok := plans[agent.ID]; ok {
			copy := plan
			record.Plan = &copy
			if plan.CountryCodeOverride != "" {
				record.CountryCode, record.CountrySource = plan.CountryCodeOverride, "manual"
			}
		}
		out.Records = append(out.Records, record)
	}
	return out, tx.Commit()
}

func scanDashboardState(row dashboardScanner) (State, error) {
	s := State{PublicEgress: blankEgressState()}
	var epoch, sequence, uptime, cpuCores, ramUsed, ramTotal, swapUsed, swapTotal, diskUsed, diskTotal, rawRX, rawTX, rxTotal, txTotal, networkCountersVersion int64
	var networkCountersJSON string
	var rawHealth, rawDisks, usage sql.NullString
	var upgradeCapable, upgradeV2 int
	var cpuSteal, diskReadRate, diskWriteRate, diskBusy, rxRate, txRate sql.NullFloat64
	var clockOffset sql.NullInt64
	err := row.Scan(&s.AgentID,
		&epoch, &s.SessionID, &sequence, &s.BootID, &s.Hostname, &s.OS, &s.Arch, &s.AgentVersion, &upgradeCapable, &upgradeV2, &uptime, &s.CPUPercent, &cpuCores, &s.Load1, &s.Load5, &s.Load15, &ramUsed, &ramTotal, &s.RAMPercent, &swapUsed, &swapTotal, &s.SwapPercent, &diskUsed, &diskTotal, &s.DiskPercent, &rawRX, &rawTX, &rxRate, &txRate, &rxTotal, &txTotal, &s.CollectedAt, &s.LastSeen, &cpuSteal, &diskReadRate, &diskWriteRate, &diskBusy, &s.CountryCode, &networkCountersVersion, &networkCountersJSON, &rawHealth, &clockOffset, &rawDisks, &usage)
	if err != nil {
		return State{}, err
	}
	assignUnsigned(&s, epoch, sequence, uptime, ramUsed, ramTotal, swapUsed, swapTotal, diskUsed, diskTotal, rawRX, rawTX, rxTotal, txTotal)
	s.NetworkCountersVersion, s.NetworkCounters, err = validateStoredNetworkCounters(networkCountersVersion, networkCountersJSON, s.RXBytes, s.TXBytes)
	if err != nil {
		return State{}, err
	}
	if err = decodeStoredHostState(rawHealth, &s); err != nil {
		return State{}, err
	}
	if usage.Valid {
		if err := json.Unmarshal([]byte(usage.String), &s.HardwareUsage); err != nil {
			return State{}, err
		}
	}
	if rawDisks.Valid {
		if err := json.Unmarshal([]byte(rawDisks.String), &s.Disks); err != nil {
			return State{}, err
		}
	}
	s.AgentUpgradeCapable = upgradeCapable == 1
	s.AgentUpgradeV2 = upgradeV2 == 1
	s.CPUCores = uint32(cpuCores)
	s.CPUStealPercent = nullableFloat(cpuSteal)
	s.DiskReadRate = nullableFloat(diskReadRate)
	s.DiskWriteRate = nullableFloat(diskWriteRate)
	s.DiskBusyPercent = nullableFloat(diskBusy)
	s.RXRate, s.TXRate = rxRate.Float64, txRate.Float64
	s.RateUnavailable = !rxRate.Valid || !txRate.Valid
	if clockOffset.Valid {
		s.QualityClockOffsetMS = &clockOffset.Int64
	}
	return s, nil
}
