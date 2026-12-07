package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"404-probe/internal/protocol"
	"404-probe/internal/server/updatecheck"
	"404-probe/internal/storage"
)

const (
	webAgentPathPrefix         = "/api/v1/web/agents/"
	webAgentCursorResource     = "web_agents"
	outboundSnapshotStaleAfter = 7 * time.Minute
)

type webAgentSummaryView struct {
	DiskAlert        storage.DiskAlert       `json:"disk_alert"`
	DeleteMode       string                  `json:"delete_mode"`
	ReattachedAt     *int64                  `json:"reattached_at"`
	ServerLocal      bool                    `json:"server_local"`
	SystemAttention  systemAttention         `json:"system_attention"`
	SecurityBaseline securityBaselineView    `json:"security_baseline"`
	SummaryVersion   string                  `json:"summary_version"`
	UpdaterHealth    *protocol.UpdaterHealth `json:"updater_health"`
	AgentID          string                  `json:"agent_id"`
	Name             string                  `json:"name"`
	Revoked          bool                    `json:"revoked"`
	DisabledAt       *int64                  `json:"disabled_at"`
	CreatedAt        int64                   `json:"created_at"`
	Online           bool                    `json:"online"`
	LastSeen         *int64                  `json:"last_seen"`
	Version          string                  `json:"version"`
	UpgradeCapable   bool                    `json:"upgrade_capable"`
	UpgradeV2        bool                    `json:"upgrade_v2"`
}

type webAgentDetailView struct {
	SystemUpdate        webSystemUpdateDetail        `json:"system_update"`
	Hardware            *webHardware                 `json:"hardware"`
	DeleteBlockedOnline bool                         `json:"delete_blocked_online"`
	SystemChecks        *protocol.SystemChecks       `json:"system_checks"`
	SystemCheckSettings protocol.SystemCheckSettings `json:"system_check_settings"`
	DebianStableMajor   int                          `json:"debian_stable_major,omitempty"`
	webAgentSummaryView
	storage.AgentControls
	CountryCode          string                         `json:"country_code,omitempty"`
	CountrySource        string                         `json:"country_source,omitempty"`
	Management           webManagementView              `json:"management"`
	CountryLookup        *webAgentCountryCodeLookupView `json:"country_code_lookup_operation,omitempty"`
	Removal              *webAgentRemovalOperationView  `json:"removal,omitempty"`
	State                *webAgentStateView             `json:"state"`
	Traffic              *storage.TrafficTotals         `json:"traffic,omitempty"`
	Usage24h             *storage.Usage24h              `json:"usage_24h,omitempty"`
	Outbounds            webOutboundsView               `json:"outbounds"`
	GoogleStatus         webGoogleStatusView            `json:"google_status"`
	YouTubeAdFreeRegions []string                       `json:"youtube_ad_free_regions"`
	PublicEgressCheck    webPublicEgressCheckView       `json:"public_egress_check"`
	Security             webSecurityView                `json:"security"`
	Plan                 *storage.AgentPlan             `json:"plan,omitempty"`
}

type webManagementView struct {
	RemoteUninstall   bool  `json:"remote_uninstall"`
	BenchmarkEnabled  *bool `json:"benchmark_enabled"`
	RemoteRemoval     bool  `json:"remote_removal"`
	CountryCodeLookup bool  `json:"country_code_lookup"`
}

// A local audit that found no sing-box log entries at all means sing-box is probably not installed or not
// running here: a neutral observation, not a failure. Agents before v1.0.4 report it as failed/no_journal_entries;
// the Web view presents both forms the same way (stored data and the Agent protocol are unchanged).
func neutralSecurityOutcome(status protocol.SecurityStatus, reason string) (protocol.SecurityStatus, string) {
	if status == protocol.SecurityStatusFailed && reason == "no_journal_entries" {
		return protocol.SecurityStatusNoData, "no_sing_box_logs"
	}
	return status, reason
}

type webSecurityView struct {
	Supported           bool                    `json:"supported"`
	Status              protocol.SecurityStatus `json:"status"`
	Reason              string                  `json:"reason,omitempty"`
	Stale               bool                    `json:"stale"`
	UpdatedAt           *int64                  `json:"updated_at,omitempty"`
	Current             *protocol.SecurityBatch `json:"current,omitempty"`
	DeliveryGap         bool                    `json:"delivery_gap,omitempty"`
	PreviousCollectedAt int64                   `json:"previous_collected_at,omitempty"`
}

type webGoogleStatusView struct {
	ManualRegion  string                       `json:"manual_region,omitempty"`
	NextDueAt     *int64                       `json:"next_due_at,omitempty"`
	UnknownStreak int                          `json:"unknown_streak,omitempty"`
	Supported     bool                         `json:"supported"`
	Pending       bool                         `json:"pending"`
	Stale         bool                         `json:"stale"`
	Result        *protocol.GoogleStatusResult `json:"result,omitempty"`
	CheckedAt     *int64                       `json:"checked_at,omitempty"`
}

type webOutboundsView struct {
	Configured  bool                        `json:"configured"`
	Available   bool                        `json:"available"`
	Status      protocol.OutboundStatus     `json:"status"`
	Stale       bool                        `json:"stale"`
	OrderSource string                      `json:"order_source,omitempty"`
	Selectors   []protocol.OutboundSelector `json:"selectors"`
	CheckedAt   *int64                      `json:"checked_at"`
	UpdatedAt   *int64                      `json:"updated_at"`
}

type webAgentStateView struct {
	storage.HardwareUsage
	DiskUsageAlert       *diskUsageAlert `json:"disk_usage_alert"`
	PublicEgress         webPublicEgress `json:"public_egress"`
	Stale                bool            `json:"stale"`
	Hostname             string          `json:"hostname"`
	OS                   string          `json:"os"`
	HostHealth           *webHostHealth  `json:"host_health,omitempty"`
	Arch                 string          `json:"arch"`
	Uptime               uint64          `json:"uptime"`
	CPUPercent           float64         `json:"cpu_percent"`
	CPUStealPercent      *float64        `json:"cpu_steal_percent,omitempty"`
	CPUCores             uint32          `json:"cpu_cores,omitempty"`
	Load1                float64         `json:"load1"`
	Load5                float64         `json:"load5"`
	Load15               float64         `json:"load15"`
	RAMUsed              uint64          `json:"ram_used"`
	RAMTotal             uint64          `json:"ram_total"`
	RAMPercent           float64         `json:"ram_percent"`
	SwapUsed             uint64          `json:"swap_used"`
	SwapTotal            uint64          `json:"swap_total"`
	SwapPercent          float64         `json:"swap_percent"`
	DiskUsed             uint64          `json:"disk_used"`
	DiskTotal            uint64          `json:"disk_total"`
	DiskPercent          float64         `json:"disk_percent"`
	DiskReadRate         *float64        `json:"disk_read_rate,omitempty"`
	DiskWriteRate        *float64        `json:"disk_write_rate,omitempty"`
	DiskBusyPercent      *float64        `json:"disk_busy_percent,omitempty"`
	RXRate               *float64        `json:"rx_rate"`
	TXRate               *float64        `json:"tx_rate"`
	QualityClockOffsetMS *int64          `json:"quality_clock_offset_ms"`
	QualityClockSkewed   bool            `json:"quality_clock_skewed"`
	RXTotal              uint64          `json:"rx_total"`
	TXTotal              uint64          `json:"tx_total"`
	CollectedAt          int64           `json:"collected_at"`
}

type webAgentCollectionView struct {
	Items      []webAgentSummaryView `json:"items"`
	NextCursor *string               `json:"next_cursor"`
}

type webAgentHistoryView struct {
	AgentID  string                     `json:"agent_id"`
	Hours    int                        `json:"hours"`
	Points   []webAgentHistoryPointView `json:"points"`
	Security []webSecurityRecordView    `json:"security"`
}

type webSecurityRecordView struct {
	protocol.SecurityBatch
	DeliveryGap         bool  `json:"delivery_gap,omitempty"`
	PreviousCollectedAt int64 `json:"previous_collected_at,omitempty"`
}

type webAgentHistoryPointView struct {
	Timestamp   int64    `json:"timestamp"`
	CPU         float64  `json:"cpu"`
	RAMPercent  float64  `json:"ram_percent"`
	SwapPercent float64  `json:"swap_percent"`
	DiskPercent float64  `json:"disk_percent"`
	Load1       float64  `json:"load1"`
	Load5       float64  `json:"load5"`
	Load15      float64  `json:"load15"`
	RXRate      *float64 `json:"rx_rate"`
	TXRate      *float64 `json:"tx_rate"`
	RXTotal     uint64   `json:"rx_total"`
	TXTotal     uint64   `json:"tx_total"`
}

type webAgentEventView struct {
	SystemCheckedAt  int64                   `json:"system_checked_at"`
	SystemAttention  systemAttention         `json:"system_attention"`
	SecurityBaseline *securityBaselineView   `json:"security_baseline,omitempty"`
	SummaryVersion   string                  `json:"summary_version"`
	UpdaterHealth    *protocol.UpdaterHealth `json:"updater_health"`
	UpgradeCapable   bool                    `json:"upgrade_capable"`
	UpgradeV2        bool                    `json:"upgrade_v2"`
	Version          string                  `json:"version"`
	AgentID          string                  `json:"agent_id"`
	Name             string                  `json:"name"`
	Online           bool                    `json:"online"`
	LastSeen         int64                   `json:"last_seen"`
	State            *webAgentStateView      `json:"state"`
}

func (a *App) handleGetWebAgents(w http.ResponseWriter, r *http.Request) {
	values, err := parseControlQuery(r, "status", "limit", "cursor")
	if err != nil {
		writeControlCollectionError(w, err)
		return
	}
	status := storage.AgentQueryStatus(values.Get("status"))
	switch status {
	case "", storage.AgentQueryStatusOnline, storage.AgentQueryStatusOffline, storage.AgentQueryStatusDisabled, storage.AgentQueryStatusRevoked:
	default:
		writeControlCollectionError(w, errInvalidControlQuery)
		return
	}
	filters := controlFilterFingerprint(values, "status")
	queryStatus := status
	if queryStatus == "" {
		queryStatus = storage.AgentQueryStatusActive
	}
	limit, after, err := parseControlCollectionPage(values, webAgentCursorResource, filters, validWebAgentID)
	if err != nil {
		writeControlCollectionError(w, err)
		return
	}
	now := a.now()
	records, next, err := a.store.QueryAgents(r.Context(), storage.AgentQuery{
		Status: queryStatus, After: after, Limit: limit, Now: now, OfflineTimeout: a.offlineTimeout,
	})
	if err != nil {
		a.logger.Error("query Web agents", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not query agents")
		return
	}
	items := make([]webAgentSummaryView, 0, len(records))
	checks := make(map[string]*protocol.SystemChecks)
	var checkedIDs, ids []string
	for _, record := range records {
		record = a.withUpdaterHealth(record)
		items = append(items, newWebAgentSummaryView(record))
		ids = append(ids, record.Agent.ID)
		if check := a.currentSystemChecks(record, now); check != nil {
			id := record.Agent.ID
			checks[id] = check
			checkedIDs = append(checkedIDs, id)
		}
	}
	ignores, err := a.store.SystemCheckIgnoresForAgents(r.Context(), checkedIDs)
	if err != nil {
		a.logger.Error("query Web agent system check ignores", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not query agents")
		return
	}
	baselines, err := a.store.SecurityBaselinesForAgents(r.Context(), ids)
	if err != nil {
		a.rootInventoryHTTPError(w, "", err)
		return
	}
	alerts, err := a.store.ReadDiskAlerts(r.Context(), "", now)
	if err != nil {
		a.writeAgentControlError(w, "", err)
		return
	}
	localID, err := a.store.ServerLocalAgent(r.Context())
	if err != nil {
		a.writeAgentControlError(w, "", err)
		return
	}
	for i, item := range items {
		items[i].ServerLocal = localID == item.AgentID
		items[i].DiskAlert = webDiskAlert(alerts[item.AgentID], records[i].Online)
		items[i].SystemAttention = checkAttention(checks[item.AgentID], now, ignores[item.AgentID])
		items[i].SecurityBaseline = summarizeSecurityBaseline(baselines[item.AgentID], now)
	}
	nextCursor, err := encodeControlCursor(webAgentCursorResource, filters, next)
	if err != nil {
		a.logger.Error("encode Web agents cursor", "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not query agents")
		return
	}
	writeJSON(w, http.StatusOK, webAgentCollectionView{Items: items, NextCursor: nextCursor})
}

func (a *App) handleGetWebAgent(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent_id")
	if !validWebAgentRequestPath(r, agentID) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	if _, err := parseControlQuery(r); err != nil {
		writeControlCollectionError(w, err)
		return
	}
	view, err := a.webAgentDetail(r.Context(), agentID)
	if err != nil {
		if errors.Is(err, storage.ErrAgentNotFound) {
			writeJobError(w, http.StatusNotFound, "agent_not_found", "agent not found")
			return
		}
		a.logger.Error("read Web agent", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read agent")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) webAgentDetail(ctx context.Context, agentID string) (webAgentDetailView, error) {
	now := a.now()
	record, err := a.store.GetAgentSnapshot(ctx, agentID, now, a.offlineTimeout)
	if err != nil {
		return webAgentDetailView{}, err
	}
	record = a.withUpdaterHealth(record)
	view := webAgentDetailView{DeleteBlockedOnline: false, webAgentSummaryView: newWebAgentSummaryView(record), Outbounds: webOutboundsView{Selectors: []protocol.OutboundSelector{}}}
	localID, err := a.store.ServerLocalAgent(ctx)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.ServerLocal = localID == agentID
	alerts, err := a.store.ReadDiskAlerts(ctx, agentID, now)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.DiskAlert = webDiskAlert(alerts[agentID], record.Online)
	view.SystemUpdate, err = a.readWebSystemUpdate(ctx, record, view.ServerLocal, now)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.SystemCheckSettings, err = a.store.SystemCheckSettings(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.SystemChecks = a.currentSystemChecks(record, now)
	baseline, err := a.store.SecurityBaselineSummary(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.SecurityBaseline = summarizeSecurityBaseline(baseline, now)
	if view.SystemChecks != nil {
		ignores, err := a.store.SystemCheckIgnores(ctx, agentID)
		if err != nil {
			return webAgentDetailView{}, err
		}
		view.SystemAttention = checkAttention(view.SystemChecks, now, ignores)
	}
	view.DebianStableMajor = a.debianStable.current()
	view.AgentControls, err = a.store.ReadAgentControls(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	management, err := a.store.GetAgentManagementCapabilities(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.Management = webManagementView{RemoteUninstall: management.RemoteUninstall, RemoteRemoval: management.RemoteRemoval, CountryCodeLookup: management.CountryCodeLookup}
	hardware, benchmarks, err := a.store.ReadAgentHardware(ctx, agentID, now)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.Hardware = newWebHardware(hardware, benchmarks, record.State, now)
	if view.Hardware != nil {
		view.Management.BenchmarkEnabled = &benchmarks.Enabled
	}
	countryLookup, countryLookupExists, err := a.store.GetAgentCountryCodeLookup(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	if countryLookupExists && !countryLookup.Cancelled {
		lookupView := newWebAgentCountryCodeLookupView(countryLookup, a.now())
		view.CountryLookup = &lookupView
	}
	removal, removalPending, err := a.store.GetAgentRemovalOperation(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	if removalPending {
		removalView := newWebAgentRemovalOperationView(removal)
		view.Removal = &removalView
	}
	if record.State != nil {
		now := a.now()
		view.State = newWebAgentStateView(*record.State, record.StateStale, now)
		view.State.HostHealth = newWebHostHealth(record.State.HostHealth, !record.Online || reportStateStale(*record.State, now, a.offlineTimeout), now.UnixMilli())
		traffic, err := a.store.TrafficTotals(ctx, agentID)
		if err != nil {
			return webAgentDetailView{}, err
		}
		view.Traffic = &traffic
		usage, ok, err := a.store.GetUsage24h(ctx, agentID, a.now())
		if err != nil {
			return webAgentDetailView{}, err
		}
		if ok {
			view.Usage24h = &usage
		}
	}
	plan, planExists, err := a.store.GetAgentPlan(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	if planExists {
		plan, err = storage.AgentPlanAt(plan, a.now())
		if err != nil {
			return webAgentDetailView{}, err
		}
		view.Plan = &plan
	}
	if plan.CountryCodeOverride != "" {
		view.CountryCode, view.CountrySource = plan.CountryCodeOverride, "manual"
	} else if countryLookupExists && countryLookup.LastCode != "" {
		view.CountryCode, view.CountrySource = countryLookup.LastCode, "lookup"
	} else if record.State != nil && record.State.CountryCode != "" {
		view.CountryCode, view.CountrySource = record.State.CountryCode, "automatic"
	}
	snapshot, configured, err := a.store.GetOutboundSnapshot(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	if configured {
		checkedAt := snapshot.CheckedAt
		stale := a.now().Sub(time.UnixMilli(snapshot.CheckedAt)) > outboundSnapshotStaleAfter
		view.Outbounds = webOutboundsView{Configured: true, Available: snapshot.Available, Status: snapshot.Status, Stale: stale, OrderSource: snapshot.OrderSource, Selectors: snapshot.Selectors, CheckedAt: &checkedAt, UpdatedAt: snapshot.UpdatedAt}
	}
	supported, err := a.store.GoogleStatusCapability(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	pending, err := a.store.GoogleStatusPending(ctx, agentID, a.now())
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.GoogleStatus = webGoogleStatusView{Supported: supported, Pending: pending, Stale: record.Agent.Revoked || record.Agent.DisabledAt != nil || !record.Online}
	view.YouTubeAdFreeRegions, err = a.store.YouTubeAdFreeRegions(ctx)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.GoogleStatus.ManualRegion, err = a.store.YouTubeManualRegion(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	google, exists, err := a.store.GetGoogleStatusAt(ctx, agentID, a.now())
	if err != nil {
		return webAgentDetailView{}, err
	}
	if exists {
		checkedAt := google.CheckedAt
		view.GoogleStatus.Result = &google.Result
		view.GoogleStatus.CheckedAt = &checkedAt
		nextDue := google.NextDueAt
		view.GoogleStatus.NextDueAt = &nextDue
		view.GoogleStatus.UnknownStreak = google.UnknownStreak
		view.GoogleStatus.Stale = view.GoogleStatus.Stale || a.now().UnixMilli() >= google.NextDueAt
		if yt := google.Result.YouTube; yt.Status != protocol.YouTubeUnknown && !protocol.ValidCountryCode(yt.Region) {
			view.GoogleStatus.Result.YouTube = protocol.YouTubeResult{Status: protocol.YouTubeUnknown, Error: protocol.GoogleServiceError{Category: "invalid_region"}}
		}
	}
	egressControl, err := a.store.GetPublicEgressControl(ctx, agentID, a.now())
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.PublicEgressCheck = newWebPublicEgressCheckView(egressControl, a.now().UnixMilli())
	capability, supported, err := a.store.SecurityCapability(ctx, agentID)
	if err != nil {
		return webAgentDetailView{}, err
	}
	view.Security = webSecurityView{Supported: supported && capability.Supported, Status: protocol.SecurityStatusUnavailable,
		Stale: record.Agent.Revoked || record.Agent.DisabledAt != nil || !record.Online}
	if view.Security.Supported && record.State != nil && capability.Epoch == record.State.Epoch && capability.SessionID == record.State.SessionID {
		updated := capability.UpdatedAt
		view.Security.Status, view.Security.Reason = neutralSecurityOutcome(capability.Status, capability.Reason)
		view.Security.UpdatedAt = &updated
		current, err := a.store.CurrentSecurity(ctx, agentID, capability, a.now())
		if err != nil {
			return webAgentDetailView{}, err
		}
		if current != nil {
			batch := current.Batch
			batch.Status, batch.Reason = neutralSecurityOutcome(batch.Status, batch.Reason)
			view.Security.Current = &batch
			view.Security.DeliveryGap = current.DeliveryGap
			view.Security.PreviousCollectedAt = current.PreviousCollectedAt
			view.Security.Stale = view.Security.Stale || protocol.SecurityStale(batch.CollectedAt, a.now())
		}
	}
	return view, nil
}

func (a *App) publishAgentDetail(ctx context.Context, agentID string) error {
	a.invalidateDashboardNetwork(agentID)
	view, err := a.webAgentDetail(ctx, agentID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(view)
	if err != nil {
		return err
	}
	a.hub.publish(payload)
	return nil
}

func (a *App) handleGetWebAgentHistory(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent_id")
	if !validWebAgentHistoryRequestPath(r, agentID) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	values, err := parseControlQuery(r, "hours")
	if err != nil {
		writeControlCollectionError(w, err)
		return
	}
	hours := 24
	if value := values.Get("hours"); value != "" {
		hours, err = strconv.Atoi(value)
		if err != nil || hours < 1 || hours > 24*30 {
			writeJobError(w, http.StatusBadRequest, "invalid_query", "hours must be between 1 and 720")
			return
		}
	}
	if _, err := a.store.GetAgentSnapshot(r.Context(), agentID, a.now(), a.offlineTimeout); err != nil {
		if errors.Is(err, storage.ErrAgentNotFound) {
			writeJobError(w, http.StatusNotFound, "agent_not_found", "agent not found")
			return
		}
		a.logger.Error("read Web agent for history", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read agent history")
		return
	}
	points, err := a.store.History(r.Context(), agentID, a.now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		a.logger.Error("read Web agent history", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read agent history")
		return
	}
	views := make([]webAgentHistoryPointView, 0, len(points))
	for _, point := range points {
		views = append(views, newWebAgentHistoryPointView(point))
	}
	securityRecords, err := a.store.SecurityHistory(r.Context(), agentID, a.now().Add(-storage.SecurityRetention), 31, a.now())
	if err != nil {
		a.logger.Error("read Web agent security history", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read agent history")
		return
	}
	security := make([]webSecurityRecordView, 0, len(securityRecords))
	for _, record := range securityRecords {
		batch := record.Batch
		batch.Status, batch.Reason = neutralSecurityOutcome(batch.Status, batch.Reason)
		security = append(security, webSecurityRecordView{SecurityBatch: batch, DeliveryGap: record.DeliveryGap, PreviousCollectedAt: record.PreviousCollectedAt})
	}
	writeJSON(w, http.StatusOK, webAgentHistoryView{AgentID: agentID, Hours: hours, Points: views, Security: security})
}

func (a *App) handleWebAgentCollectionMethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodGet)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
}

func (a *App) handleWebAgentMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if !validWebAgentRequestPath(r, r.PathValue("agent_id")) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	w.Header().Set("Allow", http.MethodGet)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
}

func (a *App) handleWebAgentHistoryMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if !validWebAgentHistoryRequestPath(r, r.PathValue("agent_id")) {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid agent ID")
		return
	}
	w.Header().Set("Allow", http.MethodGet)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
}

func (a *App) handleWebEventsMethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodGet)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be GET")
}

func validWebAgentRequestPath(r *http.Request, agentID string) bool {
	return validWebAgentID(agentID) && r.URL.EscapedPath() == webAgentPathPrefix+agentID
}

func validWebAgentHistoryRequestPath(r *http.Request, agentID string) bool {
	return validWebAgentID(agentID) && r.URL.EscapedPath() == webAgentPathPrefix+agentID+"/history"
}

func validWebAgentID(value string) bool { return validLowerHexID(value, 32) }

func newWebAgentSummaryView(record storage.AgentSnapshot) webAgentSummaryView {
	view := webAgentSummaryView{
		SummaryVersion: dashboardVersion(record.Agent, record.State),
		AgentID:        record.Agent.ID, Name: record.Agent.Name, Revoked: record.Agent.Revoked,
		DisabledAt: record.Agent.DisabledAt, CreatedAt: record.Agent.CreatedAt, Online: record.Online, Version: "unknown", ReattachedAt: record.Agent.ReattachedAt,
	}
	if record.State != nil {
		lastSeen := record.State.LastSeen
		view.LastSeen = &lastSeen
		view.Version = record.State.AgentVersion
		view.UpgradeCapable = record.State.AgentUpgradeCapable
		view.UpgradeV2 = record.State.AgentUpgradeV2
		view.UpdaterHealth = record.State.AgentUpdaterHealth
		if view.UpdaterHealth.ReasonCode() != "" {
			view.UpgradeCapable = false
		}
	}
	view.DeleteMode = storage.AgentDeleteMode(record.Online, record.RemoteUninstall, view.Version)
	return view
}

type webVersionView struct {
	BackupAvailable bool              `json:"backup_available,omitempty"`
	Update          updatecheck.State `json:"update"`
	Version         string            `json:"version"`
	Commit          string            `json:"commit,omitempty"`
	SchemaVersion   int               `json:"schema_version"`
	Dirty           bool              `json:"dirty"`
	UpgradeEligible bool              `json:"upgrade_eligible"`
	// OneClickInstall: the Server is a clean release build (stable, beta or rc) whose release installer can be fetched by exact version.
	OneClickInstall bool `json:"one_click_install"`
}

func (a *App) handleGetWebVersion(w http.ResponseWriter, r *http.Request) {
	schemaVersion, err := a.store.SchemaVersion(r.Context())
	if err != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read database version")
		return
	}
	info := a.buildInfo
	writeJSON(w, http.StatusOK, webVersionView{Version: info.Version, Commit: info.Commit, SchemaVersion: schemaVersion, Dirty: info.Dirty, UpgradeEligible: info.UpgradeEligible(), OneClickInstall: webOneClickAvailable(info), Update: a.updateCheck.Snapshot(), BackupAvailable: a.offsiteBackup != nil})
}

func newWebAgentStateView(state storage.State, stale bool, asOf ...time.Time) *webAgentStateView {
	now := state.LastSeen
	if len(asOf) > 0 {
		now = asOf[0].UnixMilli()
	}
	view := &webAgentStateView{
		HardwareUsage: state.HardwareUsage,
		PublicEgress:  newWebPublicEgress(state.PublicEgress, stale, now),
		HostHealth:    newWebHostHealth(state.HostHealth, stale, now),
		Stale:         stale,
		Hostname:      state.Hostname, OS: state.OS, Arch: state.Arch, Uptime: state.Uptime,
		CPUPercent: state.CPUPercent, CPUStealPercent: state.CPUStealPercent, CPUCores: state.CPUCores, Load1: state.Load1, Load5: state.Load5, Load15: state.Load15,
		RAMUsed: state.RAMUsed, RAMTotal: state.RAMTotal, RAMPercent: state.RAMPercent,
		SwapUsed: state.SwapUsed, SwapTotal: state.SwapTotal, SwapPercent: state.SwapPercent,
		DiskUsed: state.DiskUsed, DiskTotal: state.DiskTotal, DiskPercent: state.DiskPercent,
		DiskReadRate: state.DiskReadRate, DiskWriteRate: state.DiskWriteRate, DiskBusyPercent: state.DiskBusyPercent,
		RXRate: storage.ObservedRate(state.RXRate, state.RateUnavailable), TXRate: storage.ObservedRate(state.TXRate, state.RateUnavailable),
		QualityClockOffsetMS: state.QualityClockOffsetMS, QualityClockSkewed: storage.QualityClockSkewed(state.QualityClockOffsetMS), RXTotal: state.RXTotal, TXTotal: state.TXTotal,
		CollectedAt: state.CollectedAt,
	}
	if stale {
		view.RXRate = storage.ObservedRate(0, state.RateUnavailable)
		view.TXRate = storage.ObservedRate(0, state.RateUnavailable)
		view.CPUStealPercent = nil
		view.DiskReadRate = nil
		view.DiskWriteRate = nil
		view.DiskBusyPercent = nil
	} else {
		view.DiskUsageAlert = currentDiskUsageAlert(state)
	}
	return view
}

func newWebAgentEventView(state storage.State, timeout time.Duration) webAgentEventView {
	view := newWebAgentStateView(state, false)
	if reportStateStale(state, time.UnixMilli(state.LastSeen), timeout) {
		view.HostHealth = newWebHostHealth(state.HostHealth, true, state.LastSeen)
	}
	return webAgentEventView{
		SystemCheckedAt: state.SystemChecksAt,
		SummaryVersion:  dashboardVersion(storage.Agent{ID: state.AgentID, Name: state.Name}, &state),
		UpdaterHealth:   state.AgentUpdaterHealth, UpgradeCapable: state.AgentUpgradeCapable && state.AgentUpdaterHealth.ReasonCode() == "", UpgradeV2: state.AgentUpgradeV2, Version: state.AgentVersion,
		AgentID: state.AgentID, Name: state.Name, Online: true, LastSeen: state.LastSeen,
		State: view,
	}
}

func newWebAgentHistoryPointView(point storage.HistoryPoint) webAgentHistoryPointView {
	return webAgentHistoryPointView{
		Timestamp: point.Timestamp, CPU: point.CPU, RAMPercent: point.RAMPercent,
		SwapPercent: point.SwapPercent, DiskPercent: point.DiskPercent,
		Load1: point.Load1, Load5: point.Load5, Load15: point.Load15,
		RXRate: storage.ObservedRate(point.RXRate, point.RateUnavailable), TXRate: storage.ObservedRate(point.TXRate, point.RateUnavailable), RXTotal: point.RXTotal, TXTotal: point.TXTotal,
	}
}
