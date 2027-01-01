package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"404-probe/internal/backup"
	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/panelproto"
	"404-probe/internal/protocol"
	"404-probe/internal/server/updatecheck"
	"404-probe/internal/storage"
	"404-probe/web"
)

type App struct {
	panel                         *panelServer
	haStatus                      func() ha.Status
	haAuthority                   *ha.Authority
	batches                       batchQueue
	batchUpgradeTimeout           time.Duration
	batchSystemUpdateTimeout      time.Duration
	batchPollInterval             time.Duration
	store                         *storage.Store
	debianStable                  debianStable
	offlineTimeout                time.Duration
	logger                        *slog.Logger
	now                           func() time.Time
	controlTokenHash              []byte
	shutdown                      context.Context
	cancel                        context.CancelFunc
	mu                            sync.RWMutex
	reportLifecycleMu             sync.RWMutex
	deletionWake                  chan struct{}
	machineIDWarning              sync.Once
	localAgentID                  atomic.Pointer[string]
	states                        map[string]storage.State
	readEventSystemCheckIgnores   func(context.Context, string) (storage.SystemCheckIgnores, error)
	hub                           *hub
	traffic                       *trafficCache
	httpTraffic                   requestTraffic
	deviceScores                  atomic.Pointer[deviceScoreSnapshot]
	controlMu                     sync.Mutex
	controlWaiters                map[string]map[chan struct{}]struct{}
	controlPollDuration           time.Duration
	canvas                        outboundCanvas
	clock                         clockService
	removalReceiptCleanupInterval time.Duration
	walHealthInterval             time.Duration
	serverRunMu                   sync.Mutex
	serverRunID                   int64
	serverStartedAt               time.Time
	fleetRollupBudget             time.Duration
	fleetRollupRetry              time.Duration
	fleetRollupInterval           time.Duration
	fleetRollupHook               func(context.Context, time.Duration) (int, bool, error)
	walHealthAlertMu              sync.Mutex
	walHealthAlert                sqliteWALAlertState
	webAuth                       *webAuthenticator
	buildInfo                     buildinfo.Info
	updateCheck                   *updatecheck.Checker
	offsiteBackup                 *backup.Manager
	restoreOutcomeLimit           restoreOutcomeLimiter
	restoreSessionMu              sync.Mutex
	restoreSessionShutdown        sync.Once
	handler                       http.Handler
	staticAssets                  *staticAssets
	skinPalette                   skinPalette
	qualityLookup                 qualityLookupFunc
	qualityDNSSlots               chan struct{}
	dashboardMu                   sync.Mutex
	dashboardNetwork              map[string]dashboardNetworkEntry
	dashboardGeneration           uint64
	dashboardResets               uint64
	dashboardWarmupOnce           sync.Once
	dashboardWarmupDone           chan struct{}
	dashboardWarmupProbe          func(string)
	dashboardBeforeCommit         func(string)
}

const (
	maxSSESubscribers        = 64
	sseFrameWriteTimeout     = 5 * time.Second
	maxClaimBodyBytes        = 8 << 10
	maxResultBodyBytes       = 16 << 10
	jobResultSubmissionGrace = 30 * time.Second
	jobLeaseDuration         = time.Duration(protocol.MaxProbeTimeoutMS)*time.Millisecond + jobResultSubmissionGrace
)

var errRequestTooLarge = errors.New("request body is too large")

func NewApp(store *storage.Store, offlineTimeout time.Duration, logger *slog.Logger, options ...Option) (*App, error) {
	if offlineTimeout <= 0 {
		return nil, errors.New("offline timeout must be positive")
	}
	if logger == nil {
		logger = slog.Default()
	}
	states, err := store.ListStates(context.Background())
	if err != nil {
		return nil, err
	}
	shutdown, cancel := context.WithCancel(context.Background())
	traffic, err := newTrafficCache()
	if err != nil {
		cancel()
		return nil, err
	}
	a := &App{store: store, offlineTimeout: offlineTimeout, logger: logger, now: time.Now, shutdown: shutdown, cancel: cancel, states: make(map[string]storage.State), hub: newHub(maxSSESubscribers), controlWaiters: make(map[string]map[chan struct{}]struct{}), controlPollDuration: controlLongPollDuration, removalReceiptCleanupInterval: 5 * time.Minute, walHealthInterval: sqliteWALHealthInterval, buildInfo: buildinfo.Current(), qualityLookup: systemQualityLookup, qualityDNSSlots: make(chan struct{}, qualityDNSCheckSlots)}
	a.traffic = traffic
	a.canvas.agents = make(map[string]*canvasAgent)
	a.clock = newClockService()
	a.readEventSystemCheckIgnores = store.SystemCheckIgnores
	a.dashboardWarmupDone = make(chan struct{})
	for _, option := range options {
		if option == nil {
			cancel()
			return nil, errors.New("server option must not be nil")
		}
		if err := option(a); err != nil {
			cancel()
			return nil, err
		}
	}
	if a.panel != nil {
		if a.webAuth == nil {
			cancel()
			return nil, errors.New("the panel requires Web authentication")
		}
		a.webAuth.panelOrigin = a.panel.panelOrigin
	}
	if a.webAuth != nil {
		if err := a.webAuth.loadRememberedSessions(context.Background(), a.now()); err != nil {
			cancel()
			return nil, fmt.Errorf("initialize remembered Web sessions: %w", err)
		}
	}
	for _, state := range states {
		a.states[state.AgentID] = state
	}
	static, err := fs.Sub(web.Files, "static")
	if err == nil {
		a.staticAssets, err = newStaticAssets(static)
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("initialize static assets: %w", err)
	}
	a.skinPalette, err = parseSkinPalette(a.staticAssets.legacy["/style.css"].data)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("initialize skin palette: %w", err)
	}
	a.deletionWake = make(chan struct{}, 1)
	a.store.SetRebootRecoveryFloor(a.now())
	a.store.SetServerMachineIDHash(storage.MachineIDHash("/etc/machine-id"))
	a.updateServerLocalMatch(context.Background())
	a.initializeUpdateCheck()
	a.httpTraffic.reset(a.now())
	a.handler = a.routes()
	return a, nil
}

func (a *App) Handler() http.Handler { return a.handler }

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	a.haRoutes(mux)
	a.panelRoutes(mux)
	a.qualityRoutes(mux)
	mux.HandleFunc("POST /api/v1/report", a.handleReport)
	mux.HandleFunc("POST "+protocol.MetricsBackfillPath, a.handleAgentMetricsBackfill)
	mux.HandleFunc(protocol.MetricsBackfillPath, requirePost)
	mux.HandleFunc("POST /api/v1/agent/enroll", a.handleAgentEnroll)
	mux.HandleFunc("POST /api/v1/agent/reattach", a.handleAgentReattach)
	mux.HandleFunc("/api/v1/agent/reattach", requirePost)
	mux.HandleFunc("/api/v1/agent/enroll", requirePost)
	mux.HandleFunc("POST /api/v1/agent/outbounds", a.handleAgentOutbounds)
	mux.HandleFunc("/api/v1/agent/outbounds", requirePost)
	mux.HandleFunc("POST /api/v1/agent/security", a.handleAgentSecurity)
	mux.HandleFunc("/api/v1/agent/security", requirePost)
	mux.HandleFunc("POST "+protocol.StartupDiskFailurePath, a.handleStartupDiskFailure)
	mux.HandleFunc(protocol.StartupDiskFailurePath, requirePost)
	mux.HandleFunc("POST /api/v1/agent/jobs/claim", a.handleClaimJob)
	mux.HandleFunc("/api/v1/agent/jobs/claim", requirePost)
	mux.HandleFunc("POST /api/v1/agent/control/claim", a.handleClaimControl)
	mux.HandleFunc("/api/v1/agent/control/claim", requirePost)
	mux.HandleFunc("POST /api/v1/agent/removals/claim", a.handleClaimAgentRemoval)
	mux.HandleFunc("POST /api/v1/agent/removals/{operation_id}/status", a.handleAgentRemovalStatus)
	mux.HandleFunc("POST /api/v1/agent/removals/{operation_id}/receipt", a.handleAgentRemovalReceipt)
	mux.HandleFunc("POST /api/v1/agent/reboots/{operation_id}/status", a.handleAgentRebootStatus)
	mux.HandleFunc("POST /api/v1/agent/country-code-lookups/claim", a.handleClaimAgentCountryCodeLookup)
	mux.HandleFunc("POST /api/v1/agent/country-code-lookups/{operation_id}/result", a.handleAgentCountryCodeLookupResult)
	mux.HandleFunc("POST /api/v1/agent/jobs/{job_id}/result", a.handleJobResult)
	mux.HandleFunc("/api/v1/agent/jobs/{job_id}/result", requirePost)
	mux.HandleFunc("POST /api/v1/agent/upgrades/claim", a.handleClaimUpgrade)
	mux.HandleFunc("POST /api/v1/agent/upgrades/{operation_id}/status", a.handleUpgradeStatus)
	mux.HandleFunc("PUT /api/v1/control/jobs/{job_id}", a.handlePutControlJob)
	mux.HandleFunc("GET /api/v1/control/jobs/{job_id}", a.handleGetControlJob)
	mux.HandleFunc("/api/v1/control/jobs/{job_id}", a.handleControlJobMethodNotAllowed)
	mux.HandleFunc("GET /api/v1/control/jobs", a.handleGetControlJobs)
	mux.HandleFunc("/api/v1/control/jobs", a.handleControlJobCollectionMethodNotAllowed)
	mux.HandleFunc("/api/v1/control/jobs/", a.handleControlInvalidPath)
	mux.HandleFunc("PUT /api/v1/control/schedules/{schedule_id}", a.handlePutControlSchedule)
	mux.HandleFunc("GET /api/v1/control/schedules/{schedule_id}", a.handleGetControlSchedule)
	mux.HandleFunc("DELETE /api/v1/control/schedules/{schedule_id}", a.handleDeleteControlSchedule)
	mux.HandleFunc("/api/v1/control/schedules/{schedule_id}", a.handleControlScheduleMethodNotAllowed)
	mux.HandleFunc("GET /api/v1/control/schedules", a.handleGetControlSchedules)
	mux.HandleFunc("/api/v1/control/schedules", a.handleControlScheduleCollectionMethodNotAllowed)
	mux.HandleFunc("/api/v1/control/schedules/", a.handleControlInvalidPath)
	mux.HandleFunc("GET /api/v1/control/agents/{agent_id}", a.handleGetControlAgent)
	mux.HandleFunc("/api/v1/control/agents/{agent_id}", a.handleControlAgentMethodNotAllowed)
	mux.HandleFunc("GET /api/v1/control/agents", a.handleGetControlAgents)
	mux.HandleFunc("/api/v1/control/agents", a.handleControlAgentCollectionMethodNotAllowed)
	mux.HandleFunc("/api/v1/control/agents/", a.handleControlInvalidPath)
	a.webRoutes(mux, a.staticAssets)
	return a.meterRequests(securityHeaders(a.rejectAmbiguousJobPaths(a.panelIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/api/v1/report" || strings.HasPrefix(r.URL.Path, "/api/v1/agent/")) &&
			r.URL.Path != "/api/v1/agent/reattach" && r.URL.Path != "/api/v1/agent/control/claim" {
			a.reportLifecycleMu.RLock()
			defer a.reportLifecycleMu.RUnlock()
		}
		mux.ServeHTTP(w, r)
	})))))
}

func requirePost(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	writeJobError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method must be POST")
}

func (a *App) rejectAmbiguousJobPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.ToLower(r.URL.EscapedPath())
		controlPrefix := ""
		if strings.HasPrefix(path, controlJobPathPrefix) {
			controlPrefix = controlJobPathPrefix
		} else if strings.HasPrefix(path, controlSchedulePathPrefix) {
			controlPrefix = controlSchedulePathPrefix
		} else if strings.HasPrefix(path, controlAgentPathPrefix) {
			controlPrefix = controlAgentPathPrefix
		}
		if controlPrefix != "" && ambiguousControlItemPath(path, controlPrefix) {
			setControlNoStore(w)
			if !a.authenticateControlRequest(w, r) {
				return
			}
			writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid control path")
			return
		}
		if strings.HasPrefix(path, "/api/v1/agent/jobs/") &&
			(strings.Contains(path, "//") || strings.Contains(path, "%2f") || strings.Contains(path, "%5c")) {
			writeJobError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ambiguousControlItemPath(path, prefix string) bool {
	suffix := strings.TrimPrefix(path, prefix)
	return strings.HasPrefix(suffix, "/") || strings.Contains(suffix, "//") || strings.Contains(suffix, "%2f") ||
		strings.Contains(suffix, "%5c") || strings.Contains(suffix, ".") || strings.Contains(suffix, "%2e")
}

// SecurityHeaders are the headers every Web response carries; the panel program
// sends the same ones.
func SecurityHeaders(next http.Handler) http.Handler { return securityHeaders(next) }

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		next.ServeHTTP(w, r)
	})
}

func (a *App) handleReport(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	token, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing bearer token")
		return
	}
	authenticatedID, err := a.store.Authenticate(r.Context(), token)
	waiting := errors.Is(err, storage.ErrAgentDeletionWaiting)
	if err != nil && !waiting {
		if writeAgentCredentialError(w, r, err) {
			return
		}
		if errors.Is(err, storage.ErrAgentDisabled) {
			a.recordPausedAgentContact(r.Context(), token)
			writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
			return
		}
		if !errors.Is(err, storage.ErrUnauthorized) {
			a.logger.Error("authenticate report", "error", err)
		}
		writeError(w, http.StatusUnauthorized, "invalid agent token")
		return
	}
	markTrafficAgent(r, authenticatedID)
	reportLimit := int64(protocol.MaxReportBytes)
	systemSupported := r.Header.Get(protocol.SystemCheckHeader) == "1"
	if systemSupported {
		reportLimit = protocol.MaxSystemReportBytes
		if r.Header.Get(protocol.RootInventoryHeader) == "1" {
			reportLimit = protocol.MaxInventoryReportBytes
		}
	}
	if r.Header.Get(protocol.SystemUpdateHeader) == "1" {
		reportLimit += protocol.MaxUpdateReportExtra
	}
	if status, _ := decodeAgentBody(w, r, reportLimit); status != 0 {
		writeError(w, status, http.StatusText(status))
		return
	}
	r.Body = http.MaxBytesReader(transportWriter(w), r.Body, reportLimit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var report protocol.Report
	if err := decoder.Decode(&report); err != nil {
		writeError(w, http.StatusBadRequest, "invalid report: "+err.Error())
		return
	}
	if err := ensureJSONEOF(decoder); err != nil {
		writeError(w, http.StatusBadRequest, "invalid report: "+err.Error())
		return
	}
	report.AgentUpdaterHealth.Normalize()
	if err := report.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !systemSupported {
		report.SystemChecks = nil
	}
	// The header only tells a current Agent from an old one (design 4.2); it is not part of the body.
	report.QualityTargetsHeader = r.Header.Get(protocol.QualityTargetsHeader) == protocol.QualityTargetsUserV1
	if values := r.Header.Values(protocol.AgentPreviousExitHeader); len(values) == 1 {
		switch values[0] {
		case protocol.AgentExitClean, protocol.AgentExitUnclean:
			report.PreviousExit = values[0]
		}
	}
	if report.NetworkQualityV2 != nil {
		report.NetworkQualityV2.Objects = r.Header.Get(protocol.QualityObjectsHeader) == "1"
	}
	received := a.now()
	if waiting {
		request, err := a.store.DeliverPanelUninstall(r.Context(), authenticatedID, report, received)
		switch {
		case errors.Is(err, storage.ErrUnauthorized):
			writeJobError(w, http.StatusUnauthorized, "invalid_agent", "agent ID does not match token")
		case err != nil:
			a.logger.Error("deliver Agent uninstall", "error", err)
			writeJobError(w, http.StatusInternalServerError, "internal_error", "could not deliver uninstall")
		default:
			writeJSON(w, http.StatusOK, protocol.ReportResponse{
				Accepted: request != nil, UninstallRequest: request,
				Capabilities: protocol.ReportCapabilities{AgentV180: true, ManagementReport: true, HostHealthReport: true, HardwareReport: true},
			})
		}
		return
	}
	owner := a.traffic.capture(authenticatedID, received)
	// Retired slots can be evicted; pending removal is authoritative even then.
	// Optional cache lookup errors only skip chart retention, never report ACKs.
	if _, removing, lookupErr := a.store.GetAgentRemovalOperation(r.Context(), authenticatedID); removing || lookupErr != nil {
		owner = trafficOwner{}
	}
	state, accepted, reason, err := a.store.ProcessReportWithOfflineTimeout(r.Context(), authenticatedID, report, received, a.offlineTimeout)
	if err != nil {
		if errors.Is(err, storage.ErrAgentRevoked) {
			writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
			return
		}
		if errors.Is(err, storage.ErrAgentDisabled) {
			a.recordPausedAgentContact(r.Context(), token)
			writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
			return
		}
		if errors.Is(err, storage.ErrUnauthorized) {
			writeError(w, http.StatusUnauthorized, "agent ID does not match token")
			return
		}
		a.logger.Error("process report", "agent_id", authenticatedID, "error", err)
		writeError(w, http.StatusInternalServerError, "could not process report")
		return
	}
	if accepted {
		if report.MachineIDHash != "" {
			a.updateServerLocalMatch(r.Context())
		}
		if checks := state.SystemChecks; checks != nil {
			checks.SecurityBaseline, checks.SingboxStructure = nil, nil
			state.SystemChecksAt = received.UnixMilli()
			if !state.SystemChecks.ClockMeasured {
				state.SystemChecks.TimeOffsetMS = received.Sub(time.UnixMilli(report.CollectedAt)).Milliseconds()
			}
			if state.SystemChecks.DebianMajor > 0 {
				a.debianStable.observe(a.shutdown, received)
			}
		}
		a.publishReportedState(state, owner, received)
		a.recordCanvasCapabilities(state, received, r.Header.Get(protocol.OutboundTrafficHeader) == "1", r.Header.Get(protocol.OutboundDelayHeader) == "1")
		if state.SystemUpdateChanged {
			a.publishDashboardChange(authenticatedID, "system-update", false)
		}
		if state.RebootChanged {
			a.publishDashboardChange(authenticatedID, "system-update", false)
		}
		if state.DiskEventsChanged {
			a.publishDashboardChange(authenticatedID, "disk-alert", false)
		}
		if state.ClearedStartupDiskFailure {
			a.publishDashboardChange(authenticatedID, "startup-disk-failure", false)
		}
		// A separate transaction after the report committed: a failure here never undoes the ACK, and
		// the next report that carries the evidence retries it.
		if err := a.store.ReconcileQualityAuthorization(r.Context(), authenticatedID, storage.QualityNegotiationFromReport(report), received); err != nil {
			a.logger.Error("recalculate quality authorization", "agent_id", authenticatedID, "error", err)
		}
	}
	response := protocol.ReportResponse{Accepted: accepted, Reason: reason, Capabilities: protocol.ReportCapabilities{AgentVersionReport: true, LinuxMetricsReport: true, CountryCodeReport: true, AgentUpgrade: true, InteractiveControl: true, OutboundGraph: true, GoogleStatus: true, GoogleStatusChinaSignal: true, PublicEgressJob: true, PublicEgressSites: true, Security: true, ManagementReport: true, NetworkCountersReport: true, HostHealthReport: true}}
	response.Capabilities.HardwareReport = true
	response.Capabilities.AgentV180 = true
	response.Capabilities.SystemUpdate = true
	response.Capabilities.Reboot = true
	response.Capabilities.CanvasControl = true
	if accepted {
		response.SystemUpdateRequest, response.SystemUpdateAck = state.SystemUpdateRequest, state.SystemUpdateAck
		response.RebootRequest = state.RebootRequest
		response.HardwareRequested = state.HardwareRequested
		response.BenchmarkEnabled, response.BenchmarkRequest = &state.BenchmarkEnabled, state.BenchmarkRequest
		if report.Benchmark != nil {
			response.BenchmarkAck = report.Benchmark.RunID
		}
	}
	if accepted && r.Header.Get(protocol.BackfillHeader) == "1" {
		response.BackfillSince = state.PreviousCollectedAt
	}
	if request := state.RootInventoryRequest; accepted && (request.SecurityBaseline || request.SingboxStructure) {
		response.RootInventoryRequest = &request
	}
	// Agents of v1.0.3 run their own public IP monitor whenever this capability is true, whatever the
	// Server does with the data. It is only advertised while detection is switched on for this Agent, so
	// an Agent that never opted in makes no third-party request; v1.0.4 Agents ignore it (they use jobs).
	if control, controlErr := a.store.GetPublicEgressControl(r.Context(), authenticatedID, received); controlErr != nil {
		a.logger.Warn("read public egress switch for the report response", "agent_id", authenticatedID, "error", controlErr)
	} else {
		response.Capabilities.PublicEgressReport = control.Enabled
	}
	response.Capabilities.NetworkQuality = true
	response.Capabilities.NetworkQualityV2 = r.Header.Get(protocol.QualityVersionHeader) == "2" || report.NetworkQualityV2 != nil
	response.Capabilities.NetworkQualityStaged = r.Header.Get(protocol.QualitySemanticsHeader) == protocol.QualityStagedSemantics || report.NetworkQualityV2 != nil && report.NetworkQualityV2.Semantics == protocol.QualityStagedSemantics
	response.Capabilities.NetworkQualityUserTargets = report.QualityTargetsHeader
	response.Capabilities.AgentUpgradeV2 = true
	response.Capabilities.UpdaterHealthReport = true
	if systemSupported {
		response.Capabilities.RootInventory = true
		if settings, err := a.store.SystemCheckSettings(r.Context(), authenticatedID); err == nil {
			response.SystemCheckSettings = &settings
			response.SystemServerTime = received.UnixMilli()
		} else {
			a.logger.Warn("read system check settings", "error", err)
		}
	}
	response = a.qualityReportResponse(r, response, authenticatedID, report)
	writeJSON(w, http.StatusOK, a.trafficReportResponse(r, response, authenticatedID, report))
}

func (a *App) handleClaimJob(w http.ResponseWriter, r *http.Request) {
	agentID, ok := a.authenticateJobRequest(w, r, "claim job")
	if !ok {
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	body, err := readBoundedBody(w, r, maxClaimBodyBytes)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	request, err := protocol.DecodeClaimRequest(body)
	if err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid claim request")
		return
	}
	googleCapable := false
	currentAgent, snapshotErr := a.store.GetAgentSnapshot(r.Context(), agentID, a.now(), a.offlineTimeout)
	if snapshotErr != nil {
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not read agent")
		return
	}
	if currentAgent.State != nil && (currentAgent.State.Epoch != request.AgentEpoch || currentAgent.State.SessionID != request.SessionID) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	for _, probeType := range request.SupportedProbeTypes {
		if probeType == protocol.ProbeTypeGoogleStatus {
			googleCapable = true
			break
		}
	}
	egressCapable := false
	for _, probeType := range request.SupportedProbeTypes {
		if probeType == protocol.ProbeTypePublicEgress {
			egressCapable = true
			break
		}
	}
	negotiatedEgress, err := a.store.NegotiatePublicEgressCapability(r.Context(), agentID, egressCapable, request.AgentEpoch, request.SessionID, a.now())
	if err != nil {
		a.logger.Error("record public egress capability", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not claim job")
		return
	}
	if negotiatedEgress && egressCapable && currentAgent.Online {
		created, err := a.store.EnsurePublicEgressJob(r.Context(), agentID, request.AgentEpoch, request.SessionID, a.now())
		if err != nil {
			a.logger.Error("schedule public egress check", "agent_id", agentID, "error", err)
			writeJobError(w, http.StatusInternalServerError, "internal_error", "could not claim job")
			return
		}
		if created {
			_ = a.publishAgentDetail(r.Context(), agentID)
		}
	}
	negotiated, err := a.store.NegotiateGoogleStatusCapability(r.Context(), agentID, googleCapable, request.AgentEpoch, request.SessionID, a.now())
	if err != nil {
		a.logger.Error("record Google Status capability", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not claim job")
		return
	}
	if negotiated && googleCapable && currentAgent.Online {
		created, err := a.store.EnsureGoogleStatusJob(r.Context(), agentID, a.now())
		if err != nil && !errors.Is(err, storage.ErrGoogleStatusPending) && !errors.Is(err, storage.ErrOutstandingJobsFull) && !errors.Is(err, storage.ErrGoogleStatusUnsupported) {
			a.logger.Error("schedule Google Status", "agent_id", agentID, "error", err)
			writeJobError(w, http.StatusInternalServerError, "internal_error", "could not claim job")
			return
		}
		if created {
			_ = a.publishAgentDetail(r.Context(), agentID)
		}
	}
	job, err := a.store.ClaimJob(r.Context(), agentID, request, a.now(), jobLeaseDuration)
	if err != nil {
		a.writeClaimError(w, agentID, err)
		return
	}
	if job == nil {
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (a *App) handleJobResult(w http.ResponseWriter, r *http.Request) {
	agentID, ok := a.authenticateJobRequest(w, r, "submit job result")
	if !ok {
		return
	}
	if !hasJSONContentType(r) {
		writeJobError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	jobID := r.PathValue("job_id")
	if !validPathJobID(jobID) {
		writeJobError(w, http.StatusNotFound, "job_not_found", "job not found")
		return
	}
	job, err := a.store.GetProbeJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, storage.ErrJobNotFound) {
			writeJobError(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		a.logger.Error("read job for result", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not process job result")
		return
	}
	if job.AgentID != agentID {
		writeJobError(w, http.StatusNotFound, "job_not_found", "job not found")
		return
	}
	body, err := readBoundedBody(w, r, maxResultBodyBytes)
	if err != nil {
		writeBodyError(w, err)
		return
	}
	result, err := protocol.DecodeJobResult(body, job.ProbeType)
	if err != nil {
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid job result")
		return
	}
	ack, err := a.store.SubmitJobResult(r.Context(), agentID, jobID, result, a.now())
	if err != nil {
		a.writeResultError(w, agentID, err)
		return
	}
	if (job.ProbeType == protocol.ProbeTypeGoogleStatus || job.ProbeType == protocol.ProbeTypePublicEgress) && !ack.Duplicate {
		if err := a.publishAgentDetail(r.Context(), agentID); err != nil {
			a.logger.Warn("publish Google Status Web event", "agent_id", agentID, "error", err)
		}
	}
	writeJSON(w, http.StatusOK, struct {
		Accepted  bool   `json:"accepted"`
		Duplicate bool   `json:"duplicate"`
		JobStatus string `json:"job_status"`
	}{Accepted: true, Duplicate: ack.Duplicate, JobStatus: string(storage.JobStatusFinished)})
}

func (a *App) authenticateJobRequest(w http.ResponseWriter, r *http.Request, operation string) (string, bool) {
	token, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		writeJobError(w, http.StatusUnauthorized, "unauthorized", "invalid agent token")
		return "", false
	}
	agentID, err := a.store.Authenticate(r.Context(), token)
	if err != nil {
		if writeAgentCredentialError(w, r, err) {
			return "", false
		}
		if errors.Is(err, storage.ErrAgentDeletionWaiting) {
			writeJobError(w, http.StatusConflict, "agent_removing", "Agent is waiting for remote uninstall")
			return "", false
		}
		if errors.Is(err, storage.ErrAgentDisabled) {
			writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
			return "", false
		}
		if errors.Is(err, storage.ErrUnauthorized) {
			writeJobError(w, http.StatusUnauthorized, "unauthorized", "invalid agent token")
			return "", false
		}
		a.logger.Error(operation, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not authenticate agent")
		return "", false
	}
	markTrafficAgent(r, agentID)
	return agentID, true
}

func (a *App) writeClaimError(w http.ResponseWriter, agentID string, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentRevoked):
		writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
	case errors.Is(err, storage.ErrAgentDisabled):
		writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
	case errors.Is(err, storage.ErrUnauthorized):
		writeJobError(w, http.StatusUnauthorized, "unauthorized", "invalid agent token")
	case errors.Is(err, storage.ErrAttemptExhausted):
		writeJobError(w, http.StatusConflict, "attempt_exhausted", "job attempt limit exhausted")
	default:
		a.logger.Error("claim job", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not claim job")
	}
}

func (a *App) writeResultError(w http.ResponseWriter, agentID string, err error) {
	switch {
	case errors.Is(err, storage.ErrAgentRevoked):
		writeJobError(w, http.StatusUnauthorized, "agent_revoked", "agent credential has been revoked")
	case errors.Is(err, storage.ErrAgentDisabled):
		writeJobError(w, http.StatusLocked, "agent_disabled", "agent has been disabled")
	case errors.Is(err, storage.ErrUnauthorized):
		writeJobError(w, http.StatusUnauthorized, "unauthorized", "invalid agent token")
	case errors.Is(err, storage.ErrJobNotFound):
		writeJobError(w, http.StatusNotFound, "job_not_found", "job not found")
	case errors.Is(err, storage.ErrLeaseLost):
		writeJobError(w, http.StatusConflict, "lease_lost", "job lease is no longer valid")
	case errors.Is(err, storage.ErrResultConflict):
		writeJobError(w, http.StatusConflict, "result_conflict", "job result conflicts with the stored result")
	case errors.Is(err, storage.ErrJobExpired):
		writeJobError(w, http.StatusGone, "job_expired", "job has expired")
	case errors.Is(err, storage.ErrInvalidJobResult):
		writeJobError(w, http.StatusBadRequest, "invalid_request", "invalid job result")
	default:
		a.logger.Error("submit job result", "agent_id", agentID, "error", err)
		writeJobError(w, http.StatusInternalServerError, "internal_error", "could not process job result")
	}
}

func hasJSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(transportWriter(w), r.Body, limit)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errRequestTooLarge
		}
		return nil, err
	}
	return body, nil
}

func writeBodyError(w http.ResponseWriter, err error) {
	if errors.Is(err, errRequestTooLarge) {
		writeJobError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body is too large")
		return
	}
	writeJobError(w, http.StatusBadRequest, "invalid_request", "could not read request body")
}

func validPathJobID(value string) bool {
	if value == "" || len(value) > 128 || !utf8.ValidString(value) || strings.TrimSpace(value) != value || strings.ContainsAny(value, "/\\%?#") {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (a *App) publishState(state storage.State) bool {
	return a.publishReportedState(state, trafficOwner{}, time.Time{})
}

func (a *App) publishReportedState(state storage.State, owner trafficOwner, received time.Time) bool {
	newSystemChecks := state.SystemChecks != nil
	a.mu.Lock()
	current, exists := a.states[state.AgentID]
	if exists && !stateAfter(state, current) {
		a.mu.Unlock()
		return false
	}
	if state.SystemChecks == nil && exists && current.Epoch == state.Epoch {
		state.SystemChecks, state.SystemChecksAt = current.SystemChecks, current.SystemChecksAt
	}
	a.states[state.AgentID] = state
	if a.traffic != nil {
		a.traffic.append(owner, state, received, a.now())
	}
	event := newWebAgentEventView(state, a.offlineTimeout)
	freshChecks := state.SystemChecks != nil && state.SystemChecks.Supported && state.LastSeen-state.SystemChecksAt <= systemCheckFreshness.Milliseconds()
	if freshChecks || newSystemChecks {
		// Keep the checks available to later reports while this event reads SQLite.
		a.mu.Unlock()
		ctx, cancel := context.WithTimeout(a.shutdown, time.Second)
		if freshChecks {
			ignores, err := a.readEventSystemCheckIgnores(ctx, state.AgentID)
			if err != nil {
				a.logger.Warn("read system check ignores for agent event", "agent_id", state.AgentID, "error", err)
			} else {
				event.SystemAttention = checkAttention(state.SystemChecks, time.UnixMilli(state.LastSeen), ignores)
			}
		}
		if newSystemChecks {
			baseline, err := a.store.SecurityBaselineSummary(ctx, state.AgentID)
			if err != nil {
				a.logger.Warn("read security baseline for agent event", "agent_id", state.AgentID, "error", err)
			} else {
				view := summarizeSecurityBaseline(baseline, time.UnixMilli(state.LastSeen))
				event.SecurityBaseline = &view
			}
		}
		cancel()

		a.mu.Lock()
		if latest, exists := a.states[state.AgentID]; !exists || stateAfter(latest, state) {
			a.mu.Unlock()
			return true // This report advanced the state, but its event is stale.
		}
	}
	payload, _ := json.Marshal(event)
	a.hub.publish(payload)
	a.mu.Unlock()
	return true
}

func stateAfter(candidate, current storage.State) bool {
	if candidate.Epoch != current.Epoch {
		return candidate.Epoch > current.Epoch
	}
	return candidate.SessionID == current.SessionID && candidate.Sequence > current.Sequence
}

func (a *App) handleEvents(w http.ResponseWriter, r *http.Request) {
	if _, err := parseControlQuery(r); err != nil {
		writeControlCollectionError(w, err)
		return
	}
	session := webSessionFromContext(r.Context())
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	setWebNoStore(w)
	w.Header().Set("Connection", "keep-alive")
	ch, ok := a.hub.subscribe()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "too many event subscribers")
		return
	}
	defer a.hub.unsubscribe(ch)
	if err := writeSSEFrame(w, controller, []byte("retry: 3000\n\n"), a.now(), sseFrameWriteTimeout); err != nil {
		return
	}
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	var sessionTimer *time.Timer
	var sessionExpiry <-chan time.Time
	var sessionPolicyCheck <-chan time.Time
	if session != nil && a.webAuth != nil {
		deadline := a.webAuth.sessionDeadline(session)
		delay := deadline.Sub(a.now())
		if delay < 0 {
			delay = 0
		}
		sessionTimer = time.NewTimer(delay)
		sessionExpiry = sessionTimer.C
		defer sessionTimer.Stop()
		policyTicker := time.NewTicker(3 * time.Second)
		sessionPolicyCheck = policyTicker.C
		defer policyTicker.Stop()
	}

	// Domain and credential revisions are rechecked even on an idle stream.
	// Session revocation and expiry still use their immediate channels below.
	var originChecked time.Time
	originAllowed := func() bool {
		if session == nil {
			return true
		}
		now := a.now()
		if !originChecked.IsZero() && now.Before(originChecked.Add(3*time.Second)) {
			return true
		}
		if !a.webAuth.sessionOriginAllowed(r.Context(), session) {
			_ = a.webAuth.revokeSession(r.Context(), session)
			return false
		}
		originChecked = now
		return true
	}
	for {
		select {
		case <-a.shutdown.Done():
			return
		case <-r.Context().Done():
			return
		case <-sessionExpiry:
			deadline, active := a.webAuth.sessionStillActive(r.Context(), session, a.now())
			if !active {
				return
			}
			delay := deadline.Sub(a.now())
			if delay < 0 {
				delay = 0
			}
			sessionTimer.Reset(delay)
		case <-sessionPolicyCheck:
			if !a.webAuth.sessionOriginAllowed(r.Context(), session) {
				_ = a.webAuth.revokeSession(r.Context(), session)
				return
			}
			originChecked = a.now()
		case <-sessionDone(session):
			return
		case message, open := <-ch:
			if !open {
				return
			} // slow clients reconnect and resynchronize; no silent gaps
			a.hub.consumed(ch, len(message))
			if !originAllowed() {
				return
			}
			frame := panelFrame(panelproto.PageEvent(message), message)
			if err := writeSSEFrame(w, controller, frame, a.now(), sseFrameWriteTimeout); err != nil {
				return
			}
		case <-keepalive.C:
			if !originAllowed() {
				return
			}
			if err := writeSSEFrame(w, controller, []byte(": keepalive\n\n"), a.now(), sseFrameWriteTimeout); err != nil {
				return
			}
		}
	}
}

func writeSSEFrame(w http.ResponseWriter, controller *http.ResponseController, frame []byte, now time.Time, timeout time.Duration) error {
	if err := controller.SetWriteDeadline(now.Add(timeout)); err != nil {
		return fmt.Errorf("set SSE write deadline: %w", err)
	}
	written, err := w.Write(frame)
	if err != nil {
		return fmt.Errorf("write SSE frame: %w", err)
	}
	if written != len(frame) {
		return io.ErrShortWrite
	}
	if err := controller.Flush(); err != nil {
		return fmt.Errorf("flush SSE frame: %w", err)
	}
	if err := controller.SetWriteDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear SSE write deadline: %w", err)
	}
	return nil
}

func sessionDone(session *webSession) <-chan struct{} {
	if session == nil {
		return nil
	}
	return session.done
}

func (a *App) Shutdown() {
	if a.webAuth != nil {
		a.restoreSessionShutdown.Do(a.checkpointRestoreSessions)
		a.webAuth.shutdown()
	}
	a.cancel()
	if a.updateCheck != nil {
		a.updateCheck.Close()
	}
	if a.dashboardWarmupDone != nil {
		a.dashboardWarmupOnce.Do(func() { close(a.dashboardWarmupDone) })
		<-a.dashboardWarmupDone
	}
}

func (a *App) updateServerLocalMatch(ctx context.Context) {
	id, matches, err := a.store.ServerLocalMatch(ctx)
	if err != nil {
		return
	}
	previous := a.localAgentID.Swap(&id)
	if previous != nil && *previous != id {
		if *previous != "" {
			a.publishDashboardChange(*previous, "server-local", false)
		}
		if id != "" {
			a.publishDashboardChange(id, "server-local", false)
		}
	}
	if matches > 1 {
		a.machineIDWarning.Do(func() {
			a.logger.Warn("multiple Agents reported the Server machine ID", "matches", matches)
		})
	}
}

func (a *App) CleanupLoop() {
	deletionsDone := make(chan struct{})
	go func() {
		defer close(deletionsDone)
		a.runPanelDeletions()
	}()
	defer func() { <-deletionsDone }()
	if a.webAuth != nil && a.updateCheck != nil {
		a.updateCheck.Start(a.shutdown)
	}
	a.startDashboardNetworkWarmup()
	var refreshScores chan struct{}
	if a.webAuth != nil {
		refreshScores = make(chan struct{}, 1)
	}
	fleetRollupsDone := make(chan struct{})
	go func() {
		defer close(fleetRollupsDone)
		a.maintainNetworkFleetRollups(refreshScores)
	}()
	defer func() { <-fleetRollupsDone }()
	if a.webAuth != nil {
		scoresDone := make(chan struct{})
		go func() {
			defer close(scoresDone)
			a.maintainDeviceScores(refreshScores)
		}()
		defer func() { <-scoresDone }()
		weatherDone := make(chan struct{})
		go func() {
			defer close(weatherDone)
			a.runClockWeather()
		}()
		defer func() { <-weatherDone }()
	}
	if a.removalReceiptCleanupInterval <= 0 {
		a.removalReceiptCleanupInterval = 5 * time.Minute
	}
	if a.walHealthInterval <= 0 {
		a.walHealthInterval = sqliteWALHealthInterval
	}
	cleanupTicker := time.NewTicker(a.removalReceiptCleanupInterval)
	historyTicker := time.NewTicker(time.Hour)
	walHealthTicker := time.NewTicker(a.walHealthInterval)
	qualityTicker := time.NewTicker(30 * time.Second)
	networkStatusTicker := time.NewTicker(15 * time.Second)
	defer networkStatusTicker.Stop()
	defer qualityTicker.Stop()
	defer cleanupTicker.Stop()
	defer historyTicker.Stop()
	defer walHealthTicker.Stop()
	a.cleanupExpiredRemovalReceipts()
	a.cleanupPlanRenewalRequests()
	lastServerHeartbeat := a.now()
	for {
		select {
		case <-a.shutdown.Done():
			return
		case <-cleanupTicker.C:
			a.cleanupExpiredRemovalReceipts()
			a.cleanupPlanRenewalRequests()
		case <-historyTicker.C:
			a.cleanupScheduledProbeJobs()
			if a.currentServerRunID() != 0 {
				a.pruneServerRuns(a.shutdown)
			}
			if err := a.store.CleanupDiskEvents(a.shutdown, a.now()); err != nil && a.shutdown.Err() == nil {
				a.logger.Warn("clean disk events", "error", err)
			}
			if err := a.store.CleanupHistory(a.shutdown, a.now().Add(-30*24*time.Hour)); err != nil && a.shutdown.Err() == nil {
				a.logger.Error("clean history", "error", err)
			}
			if err := a.store.CleanupSecurityHistory(a.shutdown, a.now().Add(-storage.SecurityRetention)); err != nil && a.shutdown.Err() == nil {
				a.logger.Error("clean security history", "error", err)
			}
		case <-walHealthTicker.C:
			a.checkWALHealth()
		case <-qualityTicker.C:
			a.canvas.expire(a.now(), a.offlineTimeout)
			if err := a.store.ExpireSystemUpdates(a.shutdown, a.now()); err != nil && a.shutdown.Err() == nil {
				a.logger.Warn("expire system updates", "error", err)
			}
			a.expireReboots()
			a.cleanupQuality()
		case <-networkStatusTicker.C:
			a.maintainServerRun(a.shutdown, a.now(), &lastServerHeartbeat)
			a.sweepNetworkStatus()
		}
	}
}

func (a *App) cleanupExpiredRemovalReceipts() {
	if _, err := a.store.PruneExpiredAgentRemovalReceipts(a.shutdown, a.now()); err != nil && a.shutdown.Err() == nil {
		a.logger.Error("clean expired Agent removal receipts", "error", err)
	}
}

func bearerToken(header string) (string, bool) {
	parts := strings.Fields(header)
	returnValue := ""
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		returnValue = parts[1]
	}
	return returnValue, returnValue != ""
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("multiple JSON values")
	}
	return err
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJobError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
