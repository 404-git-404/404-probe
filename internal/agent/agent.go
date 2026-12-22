package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/collector"
	"404-probe/internal/geoip"
	"404-probe/internal/hosthealth"
	"404-probe/internal/platformsupport"
	"404-probe/internal/protocol"
	"404-probe/internal/systemchecks"
	"404-probe/internal/updater"
)

type Config struct {
	ServerURL                   string
	AgentID                     string
	Token                       string
	Interval                    time.Duration
	JobInterval                 time.Duration
	DisabledInterval            time.Duration
	Timeout                     time.Duration
	AllowInsecureHTTP           bool
	StatePath                   string
	NetworkIncludes             []string
	NetworkExcludes             []string
	ClashAPIURL                 string
	SelectorOrderPath           string
	LegacyClashSecretConfigured bool
	OutboundInterval            time.Duration
	AgentVersion                string
	UpdaterSocket               string
	SecurityExportDir           string
	SecurityAckPath             string
	SecurityInterval            time.Duration
	CountryCode                 string
	EnableRemoteRemoval         bool
	LocalServerAgent            bool
	LocalAgentEpochFloor        uint64
}

var (
	ErrAgentRevoked  = errors.New("agent credential has been revoked")
	ErrAgentDisabled = errors.New("agent has been disabled")
)

const (
	DefaultDisabledInterval = protocol.AgentPausedReportInterval
	DefaultClashAPIURL      = "http://127.0.0.1:9090"
)

func (c Config) Validate() error {
	if c.AgentID == "" || c.Token == "" {
		return errors.New("agent ID and token are required")
	}
	u, err := url.Parse(c.ServerURL)
	if err != nil || u.Host == "" {
		return errors.New("server URL is invalid")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && c.AllowInsecureHTTP) {
		return errors.New("server URL must use HTTPS; pass --allow-insecure-http only for local development")
	}
	if c.Interval <= 0 || c.JobInterval < 0 || c.DisabledInterval < 0 || c.Timeout <= 0 || c.SecurityInterval < 0 {
		return errors.New("report interval and timeout must be positive; job and disabled intervals must not be negative")
	}
	if strings.TrimSpace(c.StatePath) == "" {
		return errors.New("state path is required")
	}
	if c.CountryCode != "" && !protocol.ValidCountryCode(c.CountryCode) {
		return errors.New("country code must be a supported uppercase ISO alpha-2 code")
	}
	if c.ClashAPIURL == "" {
		return nil
	}
	if c.SelectorOrderPath != "" && (!filepath.IsAbs(c.SelectorOrderPath) || strings.ContainsRune(c.SelectorOrderPath, 0)) {
		return errors.New("selector order metadata path must be absolute")
	}
	if c.OutboundInterval <= 0 {
		return errors.New("outbound discovery interval must be positive")
	}
	u, err = url.Parse(c.ClashAPIURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("sing-box Clash API URL is invalid")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return errors.New("sing-box Clash API URL must use a loopback host")
	}
	return nil
}

type Runner struct {
	reportReply            reportReplyCache
	trafficV185            atomic.Bool
	haBackfillSupported    atomic.Bool
	hadAcceptedReport      atomic.Bool
	backfillNeeded         atomic.Bool
	metricsBackfillRetry   atomic.Bool
	qualityBackfillRetry   atomic.Bool
	backfillCursorFailures atomic.Int32
	wallClock              wallClockTracker
	metricsBufOnce         sync.Once
	metricsBuf             *metricsBackfillBuffer
	backfillMu             sync.Mutex
	backfillCancel         context.CancelFunc
	backfillWG             sync.WaitGroup
	backfillRoundID        uint64
	metricsPendingActive   bool
	metricsPendingBucket   int64
	metricsPendingFailures int
	backfillBatchInterval  time.Duration
	nowFunc                func() time.Time
	claimOnce              sync.Once
	claimLanes             [claimLaneCount]claimLane
	claimBaseTypes         atomic.Pointer[[]protocol.ProbeType]
	systemUpdates          systemUpdateReports
	updaterHealthMu        sync.Mutex
	updaterHealthCached    protocol.UpdaterHealth
	updaterHealthExpires   time.Time
	updaterHealthProbe     func(context.Context) protocol.UpdaterHealth
	deferredUnsupported    bool
	platform               *platformMonitor
	diskHealth             interface {
		Run(context.Context)
		Cleanup()
		Snapshot() protocol.DiskHealth
	}
	updaterReport                atomic.Pointer[updaterReportSample]
	config                       Config
	client                       *http.Client
	collector                    reportCollector
	logger                       *slog.Logger
	epoch                        uint64
	sessionID                    string
	executor                     Executor
	reportAgentVersion           bool
	reportUpdaterHealth          bool
	reportLinuxMetrics           bool
	reportCountryCode            bool
	reportManagementCapabilities bool
	reportNetworkCounters        bool
	reportHostHealth             bool
	reportV180                   bool
	lifecycleSupported           atomic.Bool
	uninstalling                 atomic.Pointer[uninstallAttempt]
	reportReboot                 bool
	rebootMu                     sync.Mutex
	rebootOperation              string
	preserveDiskProbe            bool
	diskStallReports             diskStallReports
	hardware                     hardwareReports
	benchmark                    benchmarkReports
	reportIO                     *reportIO
	systemCollector              systemchecks.Collector
	systemSettings               *protocol.SystemCheckSettings
	lastSystemSample             *protocol.SystemChecks
	inventoryReports             inventoryReports
	systemClockOffset            *int64
	versionReportAccepted        atomic.Bool
	upgradeAPISupported          atomic.Bool
	upgradeV2ServerSupported     atomic.Bool
	upgradeV2UpdaterSupported    atomic.Bool
	upgradeV2ClaimSupported      atomic.Bool
	interactiveControlSupported  atomic.Bool
	outboundGraphSupported       atomic.Bool
	canvasControlSupported       atomic.Bool
	googleStatusSupported        atomic.Bool
	googleChinaSignalSupported   atomic.Bool
	publicEgressSupported        atomic.Bool
	publicEgressSitesSupported   atomic.Bool
	securitySupported            atomic.Bool
	managementAPISupported       atomic.Bool
	qualitySupported             atomic.Bool
	qualityV2Supported           atomic.Bool
	qualityStagedSupported       atomic.Bool
	qualityUserTargets           atomic.Bool // the Server answered the targets header of this session
	quality                      *qualityControl
	googleStatusAvailable        bool
	publicEgressAvailable        bool
	clashControlReady            atomic.Bool
	outboundMu                   sync.Mutex
	selectorJobMu                sync.Mutex
	selectorJobKey               string
	selectorJobResult            protocol.JobResult
	selectorJobResultReady       bool
	selectorJobSubmitted         bool
	interactiveControlReady      chan struct{}
	interactiveControlOnce       sync.Once
	securityReady                chan struct{}
	securityOnce                 sync.Once
	outboundHeartbeatInterval    time.Duration
	outboundRetrySteps           []time.Duration
	outboundJitter               func(time.Duration) time.Duration
	countryCodeLookup            func(context.Context) (string, error)
}

var errReportExtensionsRejected = errors.New("optional report fields rejected")

type reportCollector interface {
	Collect(context.Context) (protocol.Report, error)
}

func New(config Config, logger *slog.Logger) (*Runner, error) {
	return NewWithExecutor(config, logger, NewProbeExecutor())
}

// NewWithReportCollector constructs a runner with an instance-local metrics
// dependency. Control integration fixtures can supply legal measurements while
// retaining the real report/session/capability and job protocols. New and
// NewWithExecutor always keep the production Linux collector by default.
func NewWithReportCollector(config Config, logger *slog.Logger, measurements interface {
	Collect(context.Context) (protocol.Report, error)
}) (*Runner, error) {
	if measurements == nil {
		return nil, errors.New("report collector is required")
	}
	runner, err := New(config, logger)
	if err != nil {
		return nil, err
	}
	runner.collector = measurements
	return runner, nil
}

// NewWithExecutor constructs a runner with an explicitly supplied job
// executor. New uses the production HTTP, TCP, and conditionally available
// ICMP executor.
func NewWithExecutor(config Config, logger *slog.Logger, executor Executor) (*Runner, error) {
	r, err := newRunner(config, logger, executor)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "linux" {
		r.platform = &platformMonitor{read: platformsupport.ReadIdentity, timeout: 3 * time.Second, logger: r.logger}
		if strings.HasPrefix(strings.ToLower(config.ServerURL), "https://") {
			// Load the trust store before the heartbeat loop. Subsequent TLS
			// reconnects use Go's cached system roots.
			_, _ = x509.SystemCertPool()
		}
	}
	r.diskHealth = hosthealth.New(filepath.Dir(config.StatePath))
	return r, nil
}

func newWithPlatform(config Config, logger *slog.Logger, executor Executor, platform platformsupport.Policy) (*Runner, error) {
	r, err := newRunner(config, logger, executor)
	if err == nil {
		r.deferredUnsupported = platform.DeferredUnsupported
		r.quality.excludedReason = platformsupport.QualityHost().Reason
	}
	return r, err
}

func newRunner(config Config, logger *slog.Logger, executor Executor) (*Runner, error) {
	if config.JobInterval == 0 {
		config.JobInterval = DefaultJobInterval
	}
	if config.DisabledInterval == 0 {
		config.DisabledInterval = DefaultDisabledInterval
	}
	if config.ClashAPIURL != "" && config.OutboundInterval == 0 {
		config.OutboundInterval = time.Minute
	}
	if config.SecurityExportDir == "" {
		config.SecurityExportDir = DefaultSecurityExportDir
	}
	if config.SecurityAckPath == "" {
		config.SecurityAckPath = DefaultSecurityAckPath
	}
	if config.SecurityInterval == 0 {
		config.SecurityInterval = 5 * time.Minute
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if executor == nil {
		return nil, errors.New("executor is required")
	}
	epoch, err := nextEpoch(config.StatePath, config.LocalAgentEpochFloor)
	if err != nil {
		return nil, fmt.Errorf("advance persistent epoch: %w", err)
	}
	session, err := randomID(16)
	if err != nil {
		return nil, fmt.Errorf("create session ID: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		config: config, client: &http.Client{Timeout: config.Timeout, Transport: newServerTransport(config.ServerURL, logger)}, logger: logger, epoch: epoch, sessionID: session,
		collector: &collector.Collector{Includes: config.NetworkIncludes, Excludes: config.NetworkExcludes},
		executor:  executor, interactiveControlReady: make(chan struct{}), securityReady: make(chan struct{}),
		outboundHeartbeatInterval: outboundHeartbeatInterval,
		outboundRetrySteps:        []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute},
		outboundJitter:            jitterOutboundDelay,
		countryCodeLookup: func(ctx context.Context) (string, error) {
			return geoip.LookupCountryCode(ctx, geoip.Client(geoip.DefaultTimeout), geoip.Endpoint)
		},
		quality:    newQualityControl(),
		metricsBuf: newMetricsBackfillBuffer(metricsBackfillMaxBytes, metricsBackfillMaxAge),
		googleStatusAvailable: func() bool {
			capable, ok := executor.(googleStatusCapability)
			return ok && capable.SupportsGoogleStatus()
		}(),
		publicEgressAvailable: func() bool {
			capable, ok := executor.(publicEgressCapability)
			return ok && capable.SupportsPublicEgress()
		}(),
	}, nil
}

func (r *Runner) Run(parent context.Context) error {
	// Local sampling and report sequence belong to the entire session. Only
	// the authenticated workers get a new cancellation scope after a 401.
	ctx, cancel := context.WithCancel(parent)
	err := r.run(ctx)
	cancel()
	if terminalCredential(err) {
		return r.stopRetiredAgent(parent, err)
	}
	if err == nil && r.diskHealth != nil && !r.preserveDiskProbe {
		r.diskHealth.Cleanup()
	}
	return err
}

func (r *Runner) run(ctx context.Context) error {
	r.startReportIO(ctx)
	if r.diskHealth != nil {
		go r.diskHealth.Run(ctx)
	}
	r.startReportSampling(ctx)
	defer r.waitMetricsBackfill()
	var sequence uint64
	for failures := 0; ctx.Err() == nil; {
		auth, cancel := withAgentAuthenticationCallback(ctx, r.markBackfillNeeded)
		err := r.runAuthenticated(auth, &sequence, &failures)
		if cause := authenticationFailure(auth); cause != nil {
			err = cause
		}
		cancel(nil)
		r.waitMetricsBackfill()
		switch {
		case errors.Is(err, ErrAgentAuthInvalid):
			r.backfillCursorFailures.Store(0)
			r.markBackfillNeeded()
			r.resetReportTraffic()
			delay := authRetryDelay(failures)
			failures++
			r.logger.Warn("Server authentication failed; retrying in " + delay.String())
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
			}
		case errors.Is(err, ErrAgentRevoked):
			r.clearBackfillPending()
			r.logger.Info("agent credential has been revoked; stopping")
			return nil
		default:
			if terminalCredential(err) {
				r.clearBackfillPending()
			}
			return err
		}
	}
	return nil
}

func (r *Runner) runAuthenticated(ctx context.Context, sequence *uint64, failures *int) error {
	immediate := true
	for {
		var err error
		if *failures > 0 {
			// Confirm authorization with a report before restarting jobs or probes.
			err = r.waitForReport(ctx, sequence, false)
			if err == nil && ctx.Err() != nil {
				return nil
			}
			if err == nil || errors.Is(err, ErrAgentDisabled) {
				*failures = 0
				r.logger.Info("Server authentication recovered")
			}
		} else {
			err = r.runWorkers(ctx, sequence, immediate)
		}
		if errors.Is(err, ErrAgentDisabled) {
			r.clearBackfillPending()
			r.resetReportTraffic()
			r.logger.Info("agent has been disabled; pausing reports, jobs, and outbound discovery")
			err = r.waitForReport(ctx, sequence, true)
			if err == nil && ctx.Err() == nil {
				r.logger.Info("agent has been enabled; resuming reports, jobs, and outbound discovery")
			}
		}
		if err != nil || ctx.Err() != nil {
			return err
		}
		immediate = false
	}
}

func (r *Runner) runWorkers(ctx context.Context, sequence *uint64, immediate bool) error {
	workerContext, stopWorker := context.WithCancel(ctx)
	var workers sync.WaitGroup
	if r.quality == nil || r.platform != nil || r.qualityExclusion() == "" {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.runQualityWorker(workerContext)
		}()
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		r.runJobWorker(workerContext)
	}()
	workers.Add(1)
	go func() {
		defer workers.Done()
		r.runSecurityWorker(workerContext)
	}()
	workers.Add(1)
	go func() {
		defer workers.Done()
		r.runCountryCodeLookupWorker(workerContext)
	}()
	if (r.platform != nil || !r.platformUnsupported()) && r.config.UpdaterSocket != "" {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.runUpgradeWorker(workerContext)
		}()
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.runRemovalWorker(workerContext)
		}()
	}
	if r.clashIntegrationEnabled() {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.runOutboundDiscovery(workerContext)
		}()
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.runControlWorker(workerContext)
		}()
	} else if r.config.LegacyClashSecretConfigured {
		r.logger.Warn("legacy Clash API secret configuration is unsupported; remove it")
	}

	err := r.runReportLoop(workerContext, sequence, immediate)
	stopWorker()
	if cause := authenticationFailure(ctx); terminalCredential(cause) {
		return cause
	}
	workers.Wait()
	return err
}

func (r *Runner) runReports(ctx context.Context) error {
	var sequence uint64
	return r.runReportLoop(ctx, &sequence, true)
}

func (r *Runner) runReportLoop(ctx context.Context, sequence *uint64, immediate bool) error {
	if immediate {
		if _, err := r.sendReport(ctx, sequence); err != nil {
			return err
		}
	}
	ticker := time.NewTicker(r.config.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := r.sendReport(ctx, sequence); err != nil {
				return err
			}
		}
	}
}

// Probe authentication immediately after backoff. While disabled,
// keep polling at the paused cadence until the server accepts a report.
func (r *Runner) waitForReport(ctx context.Context, sequence *uint64, disabled bool) error {
	var delay time.Duration
	if disabled {
		delay = r.config.DisabledInterval
	}
	for {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
			}
		}
		accepted, err := r.sendReport(ctx, sequence)
		if disabled && errors.Is(err, ErrAgentDisabled) {
			continue
		}
		if err != nil || accepted || ctx.Err() != nil {
			return err
		}
		if !disabled {
			delay = r.config.Interval
		}
	}
}

func (r *Runner) sendReport(ctx context.Context, sequence *uint64) (bool, error) {
	if ctx.Err() != nil {
		return false, authenticationFailure(ctx)
	}
	measurement, err := r.collector.Collect(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false, authenticationFailure(ctx)
		}
		r.logger.Error("collect metrics", "error", err)
		return false, nil
	}
	(*sequence)++
	measurement.AgentID = r.config.AgentID
	osReadFailed := false
	if _, production := r.collector.(diskUsageCollector); production {
		if r.platform != nil {
			identity := r.platform.snapshot()
			measurement.OS = identity.identity.OS
			osReadFailed = r.platform.osReadFailed(identity, time.Now())
		} else {
			measurement.OS = runtime.GOOS
		}
	}
	// A startup sample without an OS still has to pass report validation
	// without overwriting a system name the Server already knows.
	if measurement.OS == "" && (!r.reportHostHealth || !osReadFailed) {
		measurement.OS = protocol.UnavailableSystemName
	}
	measurement.HostHealth = nil
	if r.reportHostHealth {
		disk := protocol.DiskHealth{Status: protocol.DiskUnknown}
		if r.diskHealth != nil {
			disk = r.diskHealth.Snapshot()
		}
		if !r.reportV180 {
			legacyDiskHealth(&disk)
		}
		measurement.HostHealth = &protocol.HostHealth{Disk: disk, OSReadFailed: osReadFailed}
	}
	if !r.reportV180 {
		measurement.RAMAvailable, measurement.VolumeUsage = nil, nil
	}
	if r.config.CountryCode != "" {
		measurement.CountryCode = r.config.CountryCode
	}
	var updaterSample updaterReportSample
	if r.reportManagementCapabilities || r.reportAgentVersion {
		updaterSample = r.reportUpdaterSample(ctx)
	}
	if r.reportManagementCapabilities {
		measurement.Management = &protocol.AgentManagementCapabilities{
			RemoteRemoval:     updaterSample.removal,
			RemoteUninstall:   r.reportV180 && updaterSample.uninstall,
			CountryCodeLookup: true,
			Reboot:            r.reportReboot && !r.config.LocalServerAgent && updaterSample.health.Status == "healthy",
		}
	}
	hardwareCores := measurement.CPUCores
	rawSteal := measurement.CPUStealPercent
	rawNetworkCounters := measurement.NetworkCounters
	if !r.reportNetworkCounters {
		measurement.NetworkCounters = nil
	}
	if !r.reportLinuxMetrics {
		measurement.CPUCores = 0
		measurement.CPUStealPercent = nil
		measurement.DiskReadRate = nil
		measurement.DiskWriteRate = nil
		measurement.DiskBusyPercent = nil
	}
	if !r.reportCountryCode || (measurement.CountryCode != "" && !protocol.ValidCountryCode(measurement.CountryCode)) {
		measurement.CountryCode = ""
	}
	if r.reportAgentVersion {
		measurement.AgentVersion = r.config.AgentVersion
		health := updaterSample.health
		measurement.AgentUpgradeCapable = health.Status == "healthy"
		if r.reportUpdaterHealth {
			measurement.AgentUpdaterHealth = &health
		}
		measurement.AgentUpgradeV2 = !r.platformUnsupported() && r.upgradeV2ServerSupported.Load() && r.upgradeV2UpdaterSupported.Load()
	}
	measurement.Epoch = r.epoch
	measurement.NetworkQuality = r.qualitySupported.Load()
	if r.qualityV2Supported.Load() {
		measurement.NetworkQualityV2 = r.qualityCapabilities()
	}
	if r.qualityExclusion() != "" {
		measurement.NetworkQuality = false
	}
	measurement.SessionID = r.sessionID
	measurement.Sequence = *sequence
	now := r.currentTime()
	r.wallClock.observe(now)
	measurement.CollectedAt = now.UnixMilli()
	bufferedSample := measurement
	bufferedSample.CPUStealPercent = rawSteal
	bufferedSample.NetworkCounters = rawNetworkCounters
	r.metricsBuffer().record(bufferedSample, now)
	// The public IP check is a Server-dispatched job now: nothing about it is measured or attached here.
	measurement.PublicEgress = nil
	r.prepareHardware(&measurement, hardwareCores)
	r.prepareDiskStalls(&measurement)
	r.prepareSystemUpdate(&measurement)
	measurement.SystemChecks = nil
	var systemSample *protocol.SystemChecks
	if r.systemSettings != nil {
		rootDir := systemchecks.DefaultRootState
		if r.config.LocalServerAgent {
			rootDir = systemchecks.LocalRootState
		}
		serverURL, _ := url.Parse(r.config.ServerURL) // Validated when the Runner is constructed.
		systemSample = r.systemCollector.Snapshot(ctx, *r.systemSettings, filepath.Dir(r.config.StatePath), rootDir, serverURL.Hostname())
		if systemSample != r.lastSystemSample {
			if systemSample != nil {
				copy := *systemSample
				if !r.hardware.supported {
					copy.DiskMedia = nil
				} else if !r.reportV180 {
					copy.DiskMedia = nil
					for _, media := range systemSample.DiskMedia {
						if media.Samples > 0 {
							media.Status, media.Mount = "", ""
							copy.DiskMedia = append(copy.DiskMedia, media)
						}
					}
				}
				if !r.systemUpdates.supported {
					copy.Packages.Names = nil
				}
				r.inventoryReports.prepare(&copy, time.Now())
				if r.systemClockOffset != nil {
					copy.ClockMeasured = true
					copy.TimeOffsetMS = *r.systemClockOffset
				}
				measurement.SystemChecks = &copy
			}
		}
	}
	if !r.reportV180 {
		if checks := measurement.SystemChecks; checks != nil {
			checks.Packages.HeldBack, checks.Packages.HeldBackNames = 0, nil
			checks.Packages.ListsUpdatedAt, checks.Packages.CheckedAt = 0, 0
		}
		if result := measurement.SystemUpdateResult; result != nil {
			legacy := *result
			legacy.PackageCheck = nil
			if legacy.State == "skipped" {
				legacy.State = "failed"
			}
			measurement.SystemUpdateResult = &legacy
		}
	}
	var preReportCursor *protocol.MetricsBackfillCursorResponse
	var abandonedCursorErr error
	needBackfill := r.backfillNeeded.Load()
	if needBackfill && r.haBackfillSupported.Load() {
		cursor, status, cursorErr := r.fetchMetricsBackfillCursor(ctx)
		if cursorErr != nil {
			if errors.Is(cursorErr, ErrAgentAuthInvalid) || authenticationFailure(ctx) != nil {
				cause := authenticationFailure(ctx)
				if cause == nil {
					cause = cursorErr
				}
				if errors.Is(cause, ErrAgentRevoked) || terminalCredential(cause) {
					r.clearBackfillPending()
				}
				return false, cause
			}
			if ctx.Err() != nil {
				return false, nil
			}
			if errors.Is(cursorErr, ErrAgentRevoked) || errors.Is(cursorErr, ErrAgentDisabled) {
				r.clearBackfillPending()
				r.stopQuality("resource_authorization")
				return false, cursorErr
			}
			if status >= 400 && status < 500 {
				// Server no longer supports backfill (e.g. rolled back to v1.8.5).
				r.haBackfillSupported.Store(false)
				r.clearBackfillPending()
			} else {
				attempts := r.backfillCursorFailures.Add(1)
				if attempts < maxBackfillCursorAttempts {
					r.logger.Warn("backfill cursor failed; will retry on next report", "attempt", attempts, "error", cursorErr)
					return false, nil
				}
				abandonedCursorErr = cursorErr
			}
		} else {
			r.backfillCursorFailures.Store(0)
			preReportCursor = &cursor
		}
	}
	response, err := r.post(ctx, measurement)
	if errors.Is(err, errReportCompressionRejected) {
		r.haBackfillSupported.Store(false)
		r.resetReportTraffic()
		response, err = r.post(ctx, measurement)
	}
	if errors.Is(err, errReportExtensionsRejected) {
		if measurement.NetworkQualityV2 != nil {
			r.qualityStagedSupported.Store(false)
			r.qualityV2Supported.Store(false)
			r.setQualityUserTargets(false)
			r.stopQuality("v2_negotiation_rejected")
			measurement.NetworkQualityV2 = nil
		}
		if measurement.HostHealth != nil {
			r.logger.Warn("server rejected report with host health; retrying without host health")
			r.reportHostHealth = false
			measurement.HostHealth = nil
			if measurement.OS == "" {
				measurement.OS = protocol.UnavailableSystemName
			}
		}
		measurement.SystemChecks = nil
		measurement.Disks, measurement.Hardware, measurement.Benchmark = nil, nil, nil
		measurement.MachineIDHash = ""
		measurement.RAMAvailable, measurement.VolumeUsage, measurement.DiskStalls = nil, nil, nil
		if measurement.Management != nil {
			measurement.Management.RemoteUninstall = false
			measurement.Management.Reboot = false
		}
		measurement.SystemUpdate, measurement.SystemUpdateResult = "", nil
		response, err = r.post(ctx, measurement) // Once only; the rejected report was not committed.
	}
	if err != nil {
		if errors.Is(err, ErrAgentAuthInvalid) || authenticationFailure(ctx) != nil {
			cause := authenticationFailure(ctx)
			if cause == nil {
				cause = err
			}
			if errors.Is(cause, ErrAgentRevoked) || terminalCredential(cause) {
				r.clearBackfillPending()
			}
			return false, cause
		}
		if ctx.Err() != nil {
			return false, nil
		}
		if errors.Is(err, ErrAgentRevoked) || errors.Is(err, ErrAgentDisabled) {
			r.clearBackfillPending()
			r.stopQuality("resource_authorization")
			return false, err
		}
		if abandonedCursorErr != nil {
			r.backfillCursorFailures.Store(0)
		}
		if isBackfillTriggerError(err) {
			r.markBackfillNeeded()
		}
		r.logger.Warn("report failed; will retry with a fresh sample", "error", err)
		return false, nil
	}
	if !response.Accepted {
		r.backfillCursorFailures.Store(0)
		if strings.Contains(response.Reason, "session") || strings.Contains(response.Reason, "epoch") {
			r.haBackfillSupported.Store(false)
			r.clearBackfillPending()
			r.resetReportTraffic()
			r.qualityStagedSupported.Store(false)
			r.qualityV2Supported.Store(false)
			r.setQualityUserTargets(false)
			r.stopQuality("report_session_rejected")
		}
		r.logger.Warn("report rejected", "reason", response.Reason, "epoch", r.epoch, "sequence", *sequence)
		return false, nil
	}
	r.hadAcceptedReport.Store(true)
	r.haBackfillSupported.Store(response.Capabilities.HABackfillV190)
	if measurement.AgentVersion != "" {
		r.versionReportAccepted.Store(true)
	}
	if response.Capabilities.AgentVersionReport {
		r.reportAgentVersion = true
	}
	r.upgradeV2ServerSupported.Store(response.Capabilities.AgentUpgradeV2)
	r.reportUpdaterHealth = response.Capabilities.UpdaterHealthReport
	if response.Capabilities.LinuxMetricsReport {
		r.reportLinuxMetrics = true
	}
	if response.Capabilities.CountryCodeReport {
		r.reportCountryCode = true
	}
	r.publicEgressSitesSupported.Store(response.Capabilities.PublicEgressSites)
	r.publicEgressSupported.Store(response.Capabilities.PublicEgressJob)
	r.reportManagementCapabilities = response.Capabilities.ManagementReport
	r.qualitySupported.Store(response.Capabilities.NetworkQuality)
	if r.qualityV2Supported.Load() && !response.Capabilities.NetworkQualityV2 {
		r.stopQuality("v2_capability_withdrawn")
	}
	r.qualityV2Supported.Store(response.Capabilities.NetworkQualityV2)
	if r.qualityStagedSupported.Load() && !response.Capabilities.NetworkQualityStaged {
		r.stopQuality("staged_capability_withdrawn")
	}
	r.qualityStagedSupported.Store(response.Capabilities.NetworkQualityV2 && response.Capabilities.NetworkQualityStaged)
	// The Server withdrawing the targets capability stops what was installed from it at once; the
	// stop configuration that follows (or nothing) is all the Agent keeps (design 4.2).
	if r.qualityUserTargets.Load() && !(response.Capabilities.NetworkQualityUserTargets && response.Capabilities.NetworkQualityV2) {
		r.setQualityUserTargets(false)
		r.stopQuality("user_targets_capability_withdrawn")
	}
	r.setQualityUserTargets(response.Capabilities.NetworkQualityUserTargets && response.Capabilities.NetworkQualityV2)
	r.reportNetworkCounters = response.Capabilities.NetworkCountersReport
	r.reportHostHealth = response.Capabilities.HostHealthReport
	r.reportV180 = response.Capabilities.AgentV180
	r.lifecycleSupported.Store(response.Capabilities.AgentV180)
	if r.reportV180 && measurement.Management != nil && measurement.Management.RemoteUninstall && response.UninstallRequest != nil {
		r.acceptUninstall(ctx, *response.UninstallRequest)
	}
	r.reportReboot = response.Capabilities.Reboot
	if measurement.Management != nil && measurement.Management.Reboot && response.RebootRequest != nil {
		r.acceptReboot(ctx, *response.RebootRequest)
	}
	wasHardwareSupported := r.hardware.supported
	wasSystemUpdateSupported := r.systemUpdates.supported
	r.hardware.accepted(measurement.Hardware, response, time.Now())
	r.observeBenchmark(ctx, measurement, response, time.Now())
	r.observeSystemUpdate(measurement, response)
	r.systemSettings = response.SystemCheckSettings
	if r.systemSettings == nil || r.inventoryReports.supported != response.Capabilities.RootInventory {
		r.lastSystemSample = nil
		r.inventoryReports = inventoryReports{supported: response.Capabilities.RootInventory}
	} else if measurement.SystemChecks != nil {
		r.lastSystemSample = systemSample
		r.inventoryReports.accepted(measurement.SystemChecks, time.Now())
	}
	if r.inventoryReports.requestDocuments(response.RootInventoryRequest) || wasHardwareSupported != r.hardware.supported || wasSystemUpdateSupported != r.systemUpdates.supported {
		r.lastSystemSample = nil // Resend even if the collector's next sample is not ready yet.
	}
	r.managementAPISupported.Store(response.Capabilities.ManagementReport)
	if !r.platformUnsupported() && response.Capabilities.AgentUpgrade {
		r.upgradeAPISupported.Store(true)
	}
	r.interactiveControlSupported.Store(response.Capabilities.InteractiveControl)
	r.canvasControlSupported.Store(response.Capabilities.CanvasControl)
	r.googleStatusSupported.Store(response.Capabilities.GoogleStatus)
	r.googleChinaSignalSupported.Store(response.Capabilities.GoogleStatusChinaSignal)
	r.securitySupported.Store(response.Capabilities.Security)
	if response.Capabilities.InteractiveControl {
		r.interactiveControlOnce.Do(func() { close(r.interactiveControlReady) })
	}
	if response.Capabilities.Security {
		r.securityOnce.Do(func() { close(r.securityReady) })
	}
	r.setTrafficMode(response.Capabilities.TrafficV185, response.Pending)
	r.observeQualityReport(measurement.NetworkQuality, response)
	if needBackfill {
		r.backfillNeeded.Store(false)
		r.backfillCursorFailures.Store(0)
		r.metricsBackfillRetry.Store(false)
		r.qualityBackfillRetry.Store(false)
		if response.Capabilities.HABackfillV190 {
			var qualitySince int64
			if preReportCursor != nil {
				r.startMetricsBackfill(ctx, *preReportCursor, measurement.CollectedAt)
				if preReportCursor.LastCollectedAt > 0 && !r.wallClock.untrusted(now, qualityRetainedAge) {
					qualitySince = preReportCursor.LastCollectedAt
				}
			} else if abandonedCursorErr != nil {
				r.logger.Warn("abandoning metrics backfill after repeated cursor failures; resuming normal reports",
					"attempts", maxBackfillCursorAttempts, "error", abandonedCursorErr)
				r.resumeMetricsBackfill(ctx, measurement.CollectedAt)
			}
			r.triggerQualityBackfill(qualitySince)
		} else {
			r.clearBackfillPending()
		}
	} else if response.Capabilities.HABackfillV190 {
		if r.metricsBackfillRetry.Swap(false) {
			r.resumeMetricsBackfill(ctx, measurement.CollectedAt)
		}
		if r.qualityBackfillRetry.Swap(false) {
			r.triggerQualityBackfillRetry()
		}
	} else {
		r.clearBackfillPending()
	}
	r.logger.Debug("report accepted", "sequence", *sequence)
	return true, nil
}

func (r *Runner) clashIntegrationEnabled() bool {
	return r.config.ClashAPIURL != "" && !r.config.LegacyClashSecretConfigured
}

func (r *Runner) updaterAvailable() bool {
	return r.updaterHealth(context.Background()).Status == "healthy"
}

func (r *Runner) updaterHealth(ctx context.Context) protocol.UpdaterHealth {
	if r.platformUnsupported() || r.config.UpdaterSocket == "" {
		return protocol.UpdaterHealth{Status: "unsupported", Reason: "system_unsupported"}
	}
	r.updaterHealthMu.Lock()
	defer r.updaterHealthMu.Unlock()
	if time.Now().Before(r.updaterHealthExpires) {
		return r.updaterHealthCached
	}
	probe := r.updaterHealthProbe
	if probe == nil {
		probe = func(ctx context.Context) protocol.UpdaterHealth {
			return updater.InspectHealth(ctx, r.config.UpdaterSocket, uint32(os.Getgid()))
		}
	}
	health := probe(ctx)
	if ctx.Err() != nil && health.Reason == "connect_failed" {
		return health
	}
	r.updaterHealthCached = health
	// Ten seconds bounds stale UI observations and amortizes a hung peer's one
	// second timeout across reports and capability queries. Updater still gates
	// every actual operation; this cache never grants authorization.
	r.updaterHealthExpires = time.Now().Add(10 * time.Second)
	return r.updaterHealthCached
}

func (r *Runner) post(ctx context.Context, report protocol.Report) (response protocol.ReportResponse, err error) {
	defer func() {
		r.outboundGraphSupported.Store(err == nil && response.Accepted && response.Capabilities.OutboundGraph)
	}()
	body, err := json.Marshal(report)
	if err != nil {
		return protocol.ReportResponse{}, err
	}
	compressed := r.reportReply.supported()
	if compressed {
		body, err = gzipAgentRequest(body)
		if err != nil {
			return protocol.ReportResponse{}, err
		}
	}
	endpoint := strings.TrimRight(r.config.ServerURL, "/") + "/api/v1/report"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return protocol.ReportResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	req.Header.Set(protocol.QualityTCPLossHeader, protocol.QualityTCPLossSemantics)
	req.Header.Set(protocol.SystemCheckHeader, "1")
	if report.SystemUpdateResult != nil {
		req.Header.Set(protocol.SystemUpdateHeader, "1")
	}
	if report.SystemChecks != nil && (report.SystemChecks.SecurityBaseline != nil || report.SystemChecks.SingboxStructure != nil) {
		req.Header.Set(protocol.RootInventoryHeader, "1")
	}
	req.Header.Set(protocol.QualityVersionHeader, "2")
	req.Header.Set(protocol.QualitySemanticsHeader, protocol.QualityStagedSemantics)
	req.Header.Set(protocol.QualityTargetsHeader, protocol.QualityTargetsUserV1)
	req.Header.Set(protocol.QualityObjectsHeader, "1")
	req.Header.Set(protocol.OutboundTrafficHeader, "1")
	req.Header.Set(protocol.OutboundDelayHeader, "1")
	r.applyReportTrafficHeaders(req.Header)
	started := time.Now()
	resp, err := doAgentServerRequest(r.client, req)
	roundTrip := time.Since(started)
	if err != nil {
		return protocol.ReportResponse{}, err
	}
	defer resp.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxReportResponseBytes+1))
	if err != nil {
		return protocol.ReportResponse{}, fmt.Errorf("read server response: %w", err)
	}
	if len(limited) > protocol.MaxReportResponseBytes {
		return protocol.ReportResponse{}, errors.New("server response is too large")
	}
	if compressed && (resp.StatusCode == http.StatusUnsupportedMediaType || resp.StatusCode == http.StatusBadRequest) {
		return protocol.ReportResponse{}, errReportCompressionRejected
	}
	if resp.StatusCode == http.StatusBadRequest && (report.NetworkQualityV2 != nil || report.HostHealth != nil || report.SystemChecks != nil || report.Disks != nil || report.Hardware != nil || report.Benchmark != nil || report.SystemUpdate != "" || report.SystemUpdateResult != nil || report.MachineIDHash != "" || report.RAMAvailable != nil || len(report.VolumeUsage) > 0 || len(report.DiskStalls) > 0) {
		return protocol.ReportResponse{}, errReportExtensionsRejected
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusLocked {
			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(limited, &envelope) == nil && resp.StatusCode == http.StatusUnauthorized && envelope.Error.Code == "agent_revoked" {
				return protocol.ReportResponse{}, ErrAgentRevoked
			}
			if resp.StatusCode == http.StatusLocked && envelope.Error.Code == "agent_disabled" {
				return protocol.ReportResponse{}, ErrAgentDisabled
			}
		}
		return protocol.ReportResponse{}, reportHTTPStatusError{
			status: resp.StatusCode,
			msg:    fmt.Sprintf("server returned %s: %s", resp.Status, strings.TrimSpace(string(limited))),
		}
	}
	var wire struct {
		UninstallRequest     *protocol.AgentUninstallRequest `json:"uninstall_request"`
		RebootRequest        *protocol.RebootRequest         `json:"reboot_request"`
		SystemUpdateRequest  *protocol.SystemUpdateRequest   `json:"system_update_request"`
		SystemUpdateAck      string                          `json:"system_update_ack"`
		HardwareRequested    bool                            `json:"hardware_requested"`
		BenchmarkEnabled     *bool                           `json:"benchmark_enabled"`
		BenchmarkRequest     *protocol.BenchmarkRequest      `json:"benchmark_request"`
		BenchmarkAck         string                          `json:"benchmark_ack"`
		RootInventoryRequest *protocol.RootInventoryRequest  `json:"root_inventory_request"`
		SystemCheckSettings  *protocol.SystemCheckSettings   `json:"system_check_settings"`
		SystemServerTime     int64                           `json:"system_server_time"`
		Accepted             *bool                           `json:"accepted"`
		Reason               string                          `json:"reason"`
		Capabilities         *protocol.ReportCapabilities    `json:"capabilities"`
		Pending              protocol.ReportPending          `json:"pending"`
		Revs                 *protocol.ReportRevs            `json:"revs"`
		NetworkQuality       json.RawMessage                 `json:"network_quality"`
	}
	if err := json.Unmarshal(limited, &wire); err != nil {
		return protocol.ReportResponse{}, fmt.Errorf("decode server response: %w", err)
	}
	if wire.Accepted == nil {
		return protocol.ReportResponse{}, errors.New("decode server response: accepted field is required")
	}
	response = protocol.ReportResponse{Accepted: *wire.Accepted, Reason: wire.Reason, Pending: wire.Pending, Revs: wire.Revs, RootInventoryRequest: wire.RootInventoryRequest}
	response.SystemUpdateRequest, response.SystemUpdateAck = wire.SystemUpdateRequest, wire.SystemUpdateAck
	response.UninstallRequest, response.RebootRequest = wire.UninstallRequest, wire.RebootRequest
	response.HardwareRequested = wire.HardwareRequested
	response.BenchmarkEnabled, response.BenchmarkRequest, response.BenchmarkAck = wire.BenchmarkEnabled, wire.BenchmarkRequest, wire.BenchmarkAck
	if wire.SystemCheckSettings != nil && wire.SystemCheckSettings.Normalize() == nil {
		response.SystemCheckSettings = wire.SystemCheckSettings
	}
	if len(wire.NetworkQuality) > 0 && string(wire.NetworkQuality) != "null" {
		var quality protocol.QualityConfig
		if json.Unmarshal(wire.NetworkQuality, &quality) == nil {
			response.NetworkQuality = &quality
		}
	}
	r.reportReply.resolve(&response, wire.Capabilities)
	if response.SystemCheckSettings != nil && wire.SystemServerTime > 0 && roundTrip < 5*time.Second {
		offset := time.UnixMilli(wire.SystemServerTime).Sub(started.Add(roundTrip / 2)).Milliseconds()
		r.systemClockOffset = &offset
	}
	return response, nil
}

var errReportCompressionRejected = errors.New("server rejected the compressed report")

func randomID(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
