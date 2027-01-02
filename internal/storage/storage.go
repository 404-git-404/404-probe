package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
	_ "modernc.org/sqlite"
)

const currentSchemaVersion = 59

func SupportedSchemaVersion() int { return currentSchemaVersion }

// 每个版本发布前按升级支持策略更新。v1.2.1 uses schema 37; v1.3.0 and v1.3.1 use schema 38.
const minimumUpgradeSchemaVersion = 58

var (
	ErrUnauthorized             = errors.New("unauthorized")
	ErrAgentRevoked             = fmt.Errorf("agent revoked: %w", ErrUnauthorized)
	ErrAgentDisabled            = fmt.Errorf("agent disabled: %w", ErrUnauthorized)
	ErrUnsupportedSchemaVersion = errors.New("unsupported newer schema version")
	ErrDatabaseWriterBusy       = errors.New("database directory already has an incompatible Server writer")
	ErrSchemaTooOld             = errors.New("database_schema_too_old: database version is too old for a direct upgrade to this release; first upgrade with install.sh from release v2.1.0 (PROBE_404_VERSION=v2.1.0); if that installer also reports that your version is too old, follow its instructions to upgrade step by step; no database migrations were run")
	ErrUpgradeNotFound          = errors.New("upgrade operation not found")
	ErrUpgradeConflict          = errors.New("agent already has an active upgrade")
	ErrUpgradeTransition        = errors.New("invalid upgrade status transition")
	ErrSecurityConflict         = errors.New("security batch ID content conflict")
	ErrSecurityFence            = errors.New("security submission session is stale")
	ErrLastWebDomainSuffix      = errors.New("cannot remove the last Web domain suffix while suffix mode is enabled")
)

type Store struct {
	deletePlan          atomic.Pointer[[]deletionTable]
	serverMachineID     atomic.Pointer[string]
	rebootRecoveryFloor atomic.Int64
	dashboardSlots      dashboardSlotCache
	db                  *sql.DB
	networkStatusDB     *sql.DB
	trafficRangeDB      *sql.DB
	networkCurveDB      *sql.DB
	databasePath        string
	releaseWriter       func() error
	checkpointHook      atomic.Pointer[func(context.Context) (WALHealth, error)]
	qualityBudgetMu     sync.Mutex
	qualityBudgetCache  qualityBudget
	qualityBudgetAt     time.Time
	qualityDiskObserve  func() (qualityDisk, error)
	qualityRollupMu     sync.Mutex
	qualityRollupHours  qualityDirtyHours
}

type DatabaseVerification struct {
	SchemaVersion int    `json:"schema_version"`
	Integrity     string `json:"integrity"`
	Mode          string `json:"mode"`
}

type Agent struct {
	ReattachedAt *int64 `json:"reattached_at,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Revoked      bool   `json:"revoked"`
	DisabledAt   *int64 `json:"disabled_at"`
	CreatedAt    int64  `json:"created_at"`
}

type HardwareUsage struct {
	RAMAvailable *uint64                `json:"ram_available_bytes"`
	VolumeUsage  []protocol.VolumeUsage `json:"volume_usage"`
}

type State struct {
	// PreviousCollectedAt is the collected_at this report replaced. Set only by
	// ProcessReport; a recovering Agent backfills from it.
	PreviousCollectedAt    int64                              `json:"-"`
	DiskEventsChanged      bool                               `json:"-"`
	HardwareUsage          HardwareUsage                      `json:"-"`
	RootInventoryRequest   protocol.RootInventoryRequest      `json:"-"`
	PublicEgress           EgressState                        `json:"public_egress"`
	AgentID                string                             `json:"agent_id"`
	Name                   string                             `json:"name"`
	Epoch                  uint64                             `json:"-"`
	SessionID              string                             `json:"-"`
	Sequence               uint64                             `json:"sequence"`
	BootID                 string                             `json:"boot_id"`
	Hostname               string                             `json:"hostname"`
	OS                     string                             `json:"os"`
	SystemChecks           *protocol.SystemChecks             `json:"-"`
	SystemChecksAt         int64                              `json:"-"`
	HostHealth             *HostHealthState                   `json:"-"`
	Arch                   string                             `json:"arch"`
	AgentVersion           string                             `json:"agent_version"`
	AgentUpgradeV2         bool                               `json:"agent_upgrade_v2,omitempty"`
	AgentUpgradeCapable    bool                               `json:"agent_upgrade_capable"`
	Uptime                 uint64                             `json:"uptime"`
	CPUPercent             float64                            `json:"cpu_percent"`
	CPUStealPercent        *float64                           `json:"cpu_steal_percent,omitempty"`
	CPUCores               uint32                             `json:"cpu_cores,omitempty"`
	Load1                  float64                            `json:"load1"`
	Load5                  float64                            `json:"load5"`
	Load15                 float64                            `json:"load15"`
	RAMUsed                uint64                             `json:"ram_used"`
	RAMTotal               uint64                             `json:"ram_total"`
	RAMPercent             float64                            `json:"ram_percent"`
	SwapUsed               uint64                             `json:"swap_used"`
	SwapTotal              uint64                             `json:"swap_total"`
	SwapPercent            float64                            `json:"swap_percent"`
	DiskUsed               uint64                             `json:"disk_used"`
	DiskTotal              uint64                             `json:"disk_total"`
	DiskPercent            float64                            `json:"disk_percent"`
	Disks                  []protocol.DiskUsage               `json:"-"`
	HardwareRequested      bool                               `json:"-"`
	BenchmarkEnabled       bool                               `json:"-"`
	BenchmarkRequest       *protocol.BenchmarkRequest         `json:"-"`
	SystemUpdate           SystemUpdateMetadata               `json:"-"`
	SystemUpdateRequest    *protocol.SystemUpdateRequest      `json:"-"`
	SystemUpdateChanged    bool                               `json:"-"`
	SystemUpdateAck        string                             `json:"-"`
	RebootRequest          *protocol.RebootRequest            `json:"-"`
	RebootChanged          bool                               `json:"-"`
	DiskReadRate           *float64                           `json:"disk_read_rate,omitempty"`
	DiskWriteRate          *float64                           `json:"disk_write_rate,omitempty"`
	DiskBusyPercent        *float64                           `json:"disk_busy_percent,omitempty"`
	CountryCode            string                             `json:"country_code,omitempty"`
	RXBytes                uint64                             `json:"raw_rx"`
	TXBytes                uint64                             `json:"raw_tx"`
	RateUnavailable        bool                               `json:"-"`
	QualityClockOffsetMS   *int64                             `json:"quality_clock_offset_ms"`
	RXRate                 float64                            `json:"rx_rate"`
	TXRate                 float64                            `json:"tx_rate"`
	RXTotal                uint64                             `json:"rx_total"`
	TXTotal                uint64                             `json:"tx_total"`
	CollectedAt            int64                              `json:"collected_at"`
	LastSeen               int64                              `json:"last_seen"`
	NetworkCountersVersion uint32                             `json:"-"`
	NetworkCounters        []protocol.NetworkInterfaceCounter `json:"-"`
	ContinuityPartial      bool                               `json:"-"`
	// Live observation only; deliberately not persisted or added to schema 35.
	AgentUpdaterHealth *protocol.UpdaterHealth `json:"agent_updater_health,omitempty"`

	// Set only on the accepted report that cleared the persistent alert.
	ClearedStartupDiskFailure bool `json:"-"`
}

type HistoryPoint struct {
	Timestamp       int64   `json:"timestamp"`
	CPU             float64 `json:"cpu"`
	RAMPercent      float64 `json:"ram_percent"`
	SwapPercent     float64 `json:"swap_percent"`
	DiskPercent     float64 `json:"disk_percent"`
	Load1           float64 `json:"load1"`
	Load5           float64 `json:"load5"`
	Load15          float64 `json:"load15"`
	RateUnavailable bool    `json:"-"`
	RXRate          float64 `json:"rx_rate"`
	TXRate          float64 `json:"tx_rate"`
	RXTotal         uint64  `json:"rx_total"`
	TXTotal         uint64  `json:"tx_total"`
}

type OutboundSnapshot struct {
	AgentID      string                      `json:"agent_id"`
	Available    bool                        `json:"available"`
	Status       protocol.OutboundStatus     `json:"status"`
	OrderSource  string                      `json:"order_source,omitempty"`
	Selectors    []protocol.OutboundSelector `json:"selectors"`
	CheckedAt    int64                       `json:"checked_at"`
	UpdatedAt    *int64                      `json:"updated_at"`
	Graph        *protocol.OutboundGraph     `json:"-"`
	GraphOmitted string                      `json:"-"`
}

type outboundSnapshotSelectors struct {
	OrderSource string                      `json:"order_source,omitempty"`
	Selectors   []protocol.OutboundSelector `json:"selectors"`
}

type outboundSnapshotPayload struct {
	outboundSnapshotSelectors
	Graph        *protocol.OutboundGraph `json:"graph,omitempty"`
	GraphOmitted string                  `json:"graph_omitted,omitempty"`
}

func Open(ctx context.Context, path string) (*Store, error) {
	return openDatabase(ctx, path, minimumUpgradeSchemaVersion)
}

// Migration-chain tests use a zero floor to exercise historical steps needed by fresh installs.
func openDatabase(ctx context.Context, path string, minimumSchema int) (*Store, error) {
	return openDatabaseMode(ctx, path, minimumSchema, false)
}

func openDatabaseMode(ctx context.Context, path string, minimumSchema int, ha bool) (_ *Store, resultErr error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	databasePath := sqliteDatabasePath(path)
	release, err := lockDatabaseWriter(databasePath, ha)
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			_ = release()
		}
	}()
	if minimumSchema > 0 {
		if err := checkExistingUpgradeSchemaReadOnly(ctx, path, minimumSchema); err != nil {
			return nil, err
		}
	}
	autoCheckpoint := sqliteWALAutoCheckpointPages
	if ha {
		autoCheckpoint = 0
	}
	db, err := sql.Open("sqlite", sqliteWriterDSN(path, autoCheckpoint))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, databasePath: databasePath, releaseWriter: release}
	if err := checkUpgradeSchemaVersion(ctx, db, minimumSchema, true); err != nil {
		db.Close()
		return nil, err
	}
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journalMode); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_mode=WAL: %w", err)
	}
	expectedJournalMode := "wal"
	if databasePath == "" {
		expectedJournalMode = "memory"
	}
	if !strings.EqualFold(journalMode, expectedJournalMode) {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_mode=WAL returned %q, want %q", journalMode, expectedJournalMode)
	}
	for _, pragma := range []string{
		"PRAGMA foreign_keys=ON",
		"PRAGMA busy_timeout=5000",
		fmt.Sprintf("PRAGMA wal_autocheckpoint=%d", autoCheckpoint),
		fmt.Sprintf("PRAGMA journal_size_limit=%d", sqliteJournalSizeLimitBytes),
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := s.PruneExpiredAgentRemovalReceipts(ctx, time.Now()); err != nil {
		db.Close()
		return nil, fmt.Errorf("prune expired Agent removal receipts: %w", err)
	}
	if databasePath != "" {
		readerPath, err := filepath.Abs(databasePath)
		if err != nil {
			db.Close()
			return nil, err
		}
		dsn := sqliteReadOnlyDSN(readerPath) + "&_pragma=busy_timeout%285000%29"
		reader, err := sql.Open("sqlite", dsn)
		if err != nil {
			db.Close()
			return nil, err
		}
		// A fleet read may scan several days of buckets. WAL readers must
		// not occupy the only connection that accepts Agent reports.
		reader.SetMaxOpenConns(1)
		s.networkStatusDB = reader
		// A cold traffic scan can read much of minute_metrics. Keep its
		// connection separate from the other network status reads.
		trafficReader, err := sql.Open("sqlite", dsn)
		if err != nil {
			reader.Close()
			db.Close()
			return nil, err
		}
		// The fleet read takes one connection per device it is reading at the moment.
		trafficReader.SetMaxOpenConns(trafficFleetReaders)
		// Keep them all: a reopened connection starts with an empty page cache.
		trafficReader.SetMaxIdleConns(trafficFleetReaders)
		s.trafficRangeDB = trafficReader
		// A month of curves for every device is read a few devices at a time.
		curveReader, err := sql.Open("sqlite", dsn)
		if err != nil {
			trafficReader.Close()
			reader.Close()
			db.Close()
			return nil, err
		}
		curveReader.SetMaxOpenConns(networkCurveReaders)
		curveReader.SetMaxIdleConns(networkCurveReaders)
		s.networkCurveDB = curveReader
	}
	return s, nil
}

func sqliteOpenDSN(path string) string {
	return sqliteWriterDSN(path, sqliteWALAutoCheckpointPages)
}

func sqliteWriterDSN(path string, autoCheckpoint int) string {
	// modernc.org/sqlite applies every _pragma value whenever database/sql
	// creates a physical connection. WAL is persistent, but foreign_keys and
	// busy_timeout, wal_autocheckpoint, and journal_size_limit are connection-
	// local and must survive pool replacement.
	if path == ":memory:" {
		return path
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	pragmas := fmt.Sprintf(
		"_pragma=busy_timeout%%285000%%29&_pragma=foreign_keys%%281%%29&_pragma=wal_autocheckpoint%%28%d%%29&_pragma=journal_size_limit%%28%d%%29",
		autoCheckpoint,
		sqliteJournalSizeLimitBytes,
	)
	return path + separator + pragmas
}

func (s *Store) Close() error {
	var readerErr error
	if s.networkStatusDB != nil {
		readerErr = s.networkStatusDB.Close()
	}
	if s.trafficRangeDB != nil {
		readerErr = errors.Join(readerErr, s.trafficRangeDB.Close())
	}
	if s.networkCurveDB != nil {
		readerErr = errors.Join(readerErr, s.networkCurveDB.Close())
	}
	dbErr := s.db.Close()
	if s.releaseWriter != nil {
		dbErr = errors.Join(dbErr, s.releaseWriter())
	}
	return errors.Join(readerErr, dbErr)
}

func sqliteReadOnlyDSN(abs string) string {
	return "file:" + (&url.URL{Path: filepath.ToSlash(abs)}).EscapedPath() + "?mode=ro"
}

// Inspect existing files without opening a writable connection: even closing a
// writable SQLite connection can checkpoint a WAL belonging to a rejected DB.
func checkExistingUpgradeSchemaReadOnly(ctx context.Context, path string, minimum int) error {
	diskPath := sqliteDatabasePath(path)
	if diskPath == "" { // An in-memory database has no existing file to protect.
		return nil
	}
	info, err := os.Stat(diskPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("database is not a regular file")
	}
	abs, err := filepath.Abs(diskPath)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(abs))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	return checkUpgradeSchemaVersion(ctx, db, minimum, true)
}

// VerifyReadOnly checks an existing database without running migrations or
// changing SQLite journal settings. It is safe to use against the live Server
// database after the service has started.
func VerifyReadOnly(ctx context.Context, path string) (DatabaseVerification, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return DatabaseVerification{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DatabaseVerification{}, err
	}
	if !info.Mode().IsRegular() {
		return DatabaseVerification{}, errors.New("database is not a regular file")
	}
	dsn := sqliteReadOnlyDSN(abs)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return DatabaseVerification{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := checkUpgradeSchemaVersion(ctx, db, minimumUpgradeSchemaVersion, false); err != nil {
		return DatabaseVerification{}, err
	}
	version, err := schemaVersion(ctx, db)
	if err != nil {
		return DatabaseVerification{}, err
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return DatabaseVerification{}, fmt.Errorf("integrity check: %w", err)
	}
	if integrity != "ok" {
		return DatabaseVerification{}, fmt.Errorf("integrity check returned %q", integrity)
	}
	return DatabaseVerification{SchemaVersion: version, Integrity: integrity, Mode: "read-only"}, nil
}

// MigrateCopy upgrades and verifies an operator-provided staging copy. Callers
// must never pass the live production database to this explicit command.
func MigrateCopy(ctx context.Context, path string) (DatabaseVerification, error) {
	return migrateAndVerify(ctx, path, "migrated-copy")
}

// MigrateProtected upgrades a stopped production database after the caller has
// completed and persisted a consistent backup.
func MigrateProtected(ctx context.Context, path string) (DatabaseVerification, error) {
	return migrateAndVerify(ctx, path, "migrated-protected")
}

func migrateAndVerify(ctx context.Context, path, mode string) (DatabaseVerification, error) {
	store, err := Open(ctx, path)
	if err != nil {
		return DatabaseVerification{}, err
	}
	defer store.Close()
	version, err := store.SchemaVersion(ctx)
	if err != nil {
		return DatabaseVerification{}, err
	}
	var integrity string
	if err := store.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return DatabaseVerification{}, fmt.Errorf("integrity check: %w", err)
	}
	if integrity != "ok" {
		return DatabaseVerification{}, fmt.Errorf("integrity check returned %q", integrity)
	}
	// Prepare derived fleet data while the protected installer still has the
	// Server stopped. Any remainder is repaired during service startup.
	refreshCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if _, err := store.RefreshNetworkFleet(refreshCtx); err != nil && refreshCtx.Err() == nil {
		slog.Warn("prepare network fleet rollups", "error", err)
	}
	return DatabaseVerification{SchemaVersion: version, Integrity: integrity, Mode: mode}, ctx.Err()
}

func schemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_master WHERE type='table' AND name='schema_migrations'
	)`).Scan(&exists); err != nil {
		return 0, fmt.Errorf("inspect schema version: %w", err)
	}
	if !exists {
		return 0, nil
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func (s *Store) migrate(ctx context.Context) error {
	if err := checkSupportedSchemaVersion(ctx, s.db); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("migration metadata: %w", err)
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > currentSchemaVersion {
		return unsupportedSchemaVersionError(version, currentSchemaVersion)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS agents (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash BLOB NOT NULL UNIQUE,
			revoked INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_agents_active_token_hash ON agents(token_hash) WHERE revoked=0`,
		`CREATE TABLE IF NOT EXISTS agent_sessions (
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
			session_id TEXT NOT NULL, started_at INTEGER NOT NULL, active INTEGER NOT NULL, first_seen INTEGER NOT NULL,
			PRIMARY KEY(agent_id, session_id)
		)`,
		`CREATE TABLE IF NOT EXISTS agent_state (
			agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
			session_id TEXT NOT NULL, session_started_at INTEGER NOT NULL, sequence INTEGER NOT NULL, boot_id TEXT NOT NULL,
			hostname TEXT NOT NULL, os TEXT NOT NULL, arch TEXT NOT NULL, uptime INTEGER NOT NULL,
			cpu REAL NOT NULL, load1 REAL NOT NULL, load5 REAL NOT NULL, load15 REAL NOT NULL,
			ram_used INTEGER NOT NULL, ram_total INTEGER NOT NULL, ram_percent REAL NOT NULL,
			swap_used INTEGER NOT NULL, swap_total INTEGER NOT NULL, swap_percent REAL NOT NULL,
			disk_used INTEGER NOT NULL, disk_total INTEGER NOT NULL, disk_percent REAL NOT NULL,
			raw_rx INTEGER NOT NULL, raw_tx INTEGER NOT NULL, rx_rate REAL NOT NULL, tx_rate REAL NOT NULL,
			rx_total INTEGER NOT NULL, tx_total INTEGER NOT NULL,
			collected_at INTEGER NOT NULL, last_seen INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS minute_metrics (
			agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE, bucket INTEGER NOT NULL,
			samples INTEGER NOT NULL, cpu_sum REAL NOT NULL, ram_sum REAL NOT NULL, swap_sum REAL NOT NULL,
			disk_sum REAL NOT NULL, load1_sum REAL NOT NULL, load5_sum REAL NOT NULL, load15_sum REAL NOT NULL,
			rx_rate_sum REAL NOT NULL, tx_rate_sum REAL NOT NULL, rx_total INTEGER NOT NULL, tx_total INTEGER NOT NULL,
			PRIMARY KEY(agent_id, bucket)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_minute_metrics_bucket ON minute_metrics(bucket)`,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, unixepoch())`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migration: %w", err)
		}
	}
	if version < 2 {
		for _, statement := range []string{
			`ALTER TABLE agent_sessions ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE agent_state ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(2, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 2: %w", err)
			}
		}
	}
	if version < 3 {
		for _, statement := range []string{
			`CREATE TABLE probe_schedules (
				id TEXT PRIMARY KEY,
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				probe_type TEXT NOT NULL,
				config_json TEXT NOT NULL,
				timeout_ms INTEGER NOT NULL CHECK(timeout_ms BETWEEN 100 AND 30000),
				interval_seconds INTEGER NOT NULL CHECK(interval_seconds BETWEEN 30 AND 604800),
				enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
				next_run_at INTEGER NOT NULL,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE probe_jobs (
				id TEXT PRIMARY KEY,
				schedule_id TEXT REFERENCES probe_schedules(id) ON DELETE SET NULL,
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				probe_type TEXT NOT NULL,
				config_json TEXT NOT NULL,
				timeout_ms INTEGER NOT NULL CHECK(timeout_ms BETWEEN 100 AND 30000),
				created_at INTEGER NOT NULL,
				scheduled_for INTEGER NOT NULL,
				not_before INTEGER NOT NULL,
				expires_at INTEGER NOT NULL,
				status TEXT NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','leased','finished','expired')),
				attempt INTEGER NOT NULL DEFAULT 0 CHECK(typeof(attempt) = 'integer' AND attempt >= 0),
				lease_token TEXT,
				lease_epoch INTEGER,
				lease_session_id TEXT,
				leased_at INTEGER,
				lease_until INTEGER,
				finished_at INTEGER,
				CHECK(expires_at > not_before)
			)`,
			`CREATE TABLE probe_results (
				job_id TEXT PRIMARY KEY REFERENCES probe_jobs(id) ON DELETE CASCADE,
				attempt INTEGER NOT NULL CHECK(typeof(attempt) = 'integer' AND attempt > 0),
				received_at INTEGER NOT NULL,
				agent_epoch INTEGER NOT NULL CHECK(agent_epoch >= 0),
				session_id TEXT NOT NULL,
				agent_started_at INTEGER NOT NULL,
				agent_finished_at INTEGER NOT NULL,
				duration_ms REAL NOT NULL CHECK(duration_ms >= 0),
				success INTEGER NOT NULL CHECK(success IN (0,1)),
				resolved_ip TEXT,
				error_category TEXT,
				error_message TEXT,
				payload_json TEXT NOT NULL,
				result_hash BLOB NOT NULL
			)`,
			`CREATE INDEX idx_probe_schedules_due ON probe_schedules(next_run_at) WHERE enabled=1`,
			`CREATE UNIQUE INDEX idx_probe_jobs_schedule_slot ON probe_jobs(schedule_id,scheduled_for) WHERE schedule_id IS NOT NULL`,
			`CREATE INDEX idx_probe_jobs_claim ON probe_jobs(agent_id,not_before,created_at) WHERE status='queued'`,
			`CREATE INDEX idx_probe_jobs_lease_expiry ON probe_jobs(agent_id,lease_until) WHERE status='leased'`,
			`CREATE UNIQUE INDEX idx_probe_jobs_one_active_lease ON probe_jobs(agent_id) WHERE status='leased'`,
			`CREATE INDEX idx_probe_jobs_expiry ON probe_jobs(expires_at) WHERE status IN ('queued','leased')`,
			`CREATE INDEX idx_probe_jobs_agent_finished ON probe_jobs(agent_id,finished_at DESC) WHERE status='finished'`,
			`CREATE INDEX idx_probe_jobs_schedule_finished ON probe_jobs(schedule_id,finished_at DESC) WHERE status='finished'`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(3, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 3: %w", err)
			}
		}
	}
	if version < 4 {
		for _, statement := range []string{
			`CREATE INDEX idx_agents_created_id ON agents(created_at DESC,id DESC)`,
			`CREATE INDEX idx_agents_revoked_created_id ON agents(revoked,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_schedules_created_id ON probe_schedules(created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_schedules_agent_created_id ON probe_schedules(agent_id,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_schedules_enabled_created_id ON probe_schedules(enabled,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_schedules_type_created_id ON probe_schedules(probe_type,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_jobs_created_id ON probe_jobs(created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_jobs_agent_created_id ON probe_jobs(agent_id,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_jobs_schedule_created_id ON probe_jobs(schedule_id,created_at DESC,id DESC) WHERE schedule_id IS NOT NULL`,
			`CREATE INDEX idx_probe_jobs_type_created_id ON probe_jobs(probe_type,created_at DESC,id DESC)`,
			`CREATE INDEX idx_probe_jobs_status_created_id ON probe_jobs(status,created_at DESC,id DESC)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(4, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 4: %w", err)
			}
		}
	}
	if version < 5 {
		for _, statement := range []string{
			`ALTER TABLE agents ADD COLUMN disabled_at INTEGER`,
			`CREATE INDEX idx_agents_disabled_created_id ON agents(disabled_at,created_at DESC,id DESC)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(5, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 5: %w", err)
			}
		}
	}
	if version < 6 {
		for _, statement := range []string{
			`CREATE TABLE agent_outbound_snapshots (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				available INTEGER NOT NULL CHECK(available IN (0,1)),
				payload_json TEXT NOT NULL,
				checked_at INTEGER NOT NULL,
				updated_at INTEGER
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(6, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 6: %w", err)
			}
		}
	}
	if version < 7 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN agent_version TEXT NOT NULL DEFAULT 'unknown'`,
			`ALTER TABLE agent_state ADD COLUMN agent_upgrade_capable INTEGER NOT NULL DEFAULT 0 CHECK(agent_upgrade_capable IN (0,1))`,
			`CREATE TABLE agent_upgrade_operations (
				operation_id TEXT PRIMARY KEY,
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				from_version TEXT NOT NULL,
				target_version TEXT NOT NULL,
				status TEXT NOT NULL CHECK(status IN ('requested','claimed','downloading','verifying','staging','installing','restarting','health_check','succeeded','failed','rolled_back')),
				failure_code TEXT,
				failure_message TEXT,
				created_at INTEGER NOT NULL,
				started_at INTEGER,
				finished_at INTEGER,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE UNIQUE INDEX idx_agent_upgrade_one_active ON agent_upgrade_operations(agent_id) WHERE status IN ('requested','claimed','downloading','verifying','staging','installing','restarting','health_check')`,
			`CREATE INDEX idx_agent_upgrade_agent_created ON agent_upgrade_operations(agent_id,created_at DESC)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(7, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 7: %w", err)
			}
		}
	}
	if version < 8 {
		for _, statement := range []string{
			`ALTER TABLE agent_outbound_snapshots ADD COLUMN status TEXT NOT NULL DEFAULT 'unavailable' CHECK(status IN ('connected','not_detected','auth_required','unavailable'))`,
			`UPDATE agent_outbound_snapshots SET status=CASE WHEN available=1 THEN 'connected' ELSE 'unavailable' END`,
			`DROP INDEX IF EXISTS idx_probe_jobs_one_active_lease`,
			`CREATE UNIQUE INDEX idx_probe_jobs_one_active_probe_lease ON probe_jobs(agent_id) WHERE status='leased' AND probe_type<>'singbox_selector_switch'`,
			`CREATE UNIQUE INDEX idx_probe_jobs_one_active_selector_lease ON probe_jobs(agent_id) WHERE status='leased' AND probe_type='singbox_selector_switch'`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(8, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 8: %w", err)
			}
		}
	}
	if version < 9 {
		for _, statement := range []string{
			`CREATE TABLE agent_google_status_capabilities (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				supported INTEGER NOT NULL CHECK(supported IN (0,1)),
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE agent_google_status (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				youtube_status TEXT NOT NULL CHECK(youtube_status IN ('unknown','cn','not_cn')),
				youtube_region TEXT,
				sent_to_china INTEGER CHECK(sent_to_china IN (0,1)),
				youtube_error TEXT,
				search_status TEXT NOT NULL CHECK(search_status IN ('unknown','ok','challenge','blocked')),
				search_error TEXT,
				signin_status TEXT NOT NULL CHECK(signin_status IN ('unknown','reachable','challenge','blocked')),
				signin_error TEXT,
				gemini_status TEXT NOT NULL CHECK(gemini_status IN ('unknown','available','blocked')),
				gemini_region TEXT,
				gemini_error TEXT,
				checked_at INTEGER NOT NULL,
				unknown_streak INTEGER NOT NULL,
				next_due_at INTEGER NOT NULL
			)`,
			`CREATE UNIQUE INDEX idx_probe_jobs_one_pending_google_status ON probe_jobs(agent_id)
				WHERE probe_type='google_status' AND status IN ('queued','leased')`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(9, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 9: %w", err)
			}
		}
	}
	if version < 10 {
		for _, statement := range []string{
			`CREATE TABLE agent_security_capabilities (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				supported INTEGER NOT NULL CHECK(supported IN (0,1)),
				status TEXT NOT NULL CHECK(status IN ('unavailable','no_data','complete','partial','failed')),
				reason TEXT,
				epoch INTEGER NOT NULL,
				session_id TEXT NOT NULL,
				current_batch_id TEXT,
				current_collected_at INTEGER NOT NULL DEFAULT 0,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE TABLE agent_security_batches (
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				batch_id TEXT NOT NULL,
				content_hash BLOB NOT NULL,
				epoch INTEGER NOT NULL,
				session_id TEXT NOT NULL,
				window_start INTEGER NOT NULL,
				window_end INTEGER NOT NULL,
				collected_at INTEGER NOT NULL,
				status TEXT NOT NULL CHECK(status IN ('complete','partial','failed')),
				reason TEXT,
				total_events INTEGER NOT NULL,
				source_count INTEGER NOT NULL,
				payload_json TEXT NOT NULL,
				received_at INTEGER NOT NULL,
				delivery_gap INTEGER NOT NULL DEFAULT 0 CHECK(delivery_gap IN (0,1)),
				previous_collected_at INTEGER NOT NULL DEFAULT 0 CHECK(previous_collected_at >= 0),
				PRIMARY KEY(agent_id,batch_id)
			)`,
			`CREATE INDEX idx_agent_security_history ON agent_security_batches(agent_id,collected_at DESC,batch_id DESC)`,
			`CREATE INDEX idx_agent_security_retention ON agent_security_batches(received_at)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(10, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 10: %w", err)
			}
		}
	}
	if version < 11 {
		for _, statement := range []string{
			`CREATE TABLE web_domain_policy (
				id INTEGER PRIMARY KEY CHECK(id=1),
				mode TEXT NOT NULL CHECK(mode IN ('exact','suffix')),
				revision INTEGER NOT NULL CHECK(revision>=0),
				updated_at INTEGER NOT NULL
			)`,
			`INSERT INTO web_domain_policy(id,mode,revision,updated_at) VALUES(1,'exact',0,unixepoch())`,
			`CREATE TABLE web_domain_suffixes (
				suffix TEXT PRIMARY KEY,
				created_at INTEGER NOT NULL
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(11, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 11: %w", err)
			}
		}
	}
	if version < 12 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN cpu_cores INTEGER NOT NULL DEFAULT 0 CHECK(cpu_cores BETWEEN 0 AND 4096)`,
			`CREATE TABLE agent_plans (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				traffic_mode TEXT CHECK(traffic_mode IN ('rx','tx','sum')),
				quota_value TEXT, quota_unit TEXT CHECK(quota_unit IN ('GB','TB','GiB','TiB')), quota_bytes INTEGER CHECK(quota_bytes >= 0),
				cycle_kind TEXT CHECK(cycle_kind IN ('monthly','yearly','days','none')),
				cycle_count INTEGER CHECK(cycle_count > 0), cycle_anchor TEXT, timezone TEXT,
				usage_bytes INTEGER NOT NULL DEFAULT 0 CHECK(usage_bytes >= 0),
				usage_status TEXT NOT NULL DEFAULT 'partial' CHECK(usage_status IN ('partial','calibrated')),
				cycle_start INTEGER, cycle_end INTEGER,
				bandwidth_value TEXT, bandwidth_unit TEXT CHECK(bandwidth_unit IN ('Mbps','Gbps')), bandwidth_bps INTEGER CHECK(bandwidth_bps >= 0),
				currency TEXT, purchase_price TEXT, purchase_price_period TEXT,
				renewal_price TEXT, renewal_price_period TEXT,
				purchase_date TEXT, renewal_date TEXT, expiry_date TEXT,
				updated_at INTEGER NOT NULL,
				observe_after INTEGER NOT NULL DEFAULT 0
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(12, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 12: %w", err)
			}
		}
	}
	if version < 13 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN cpu_steal REAL CHECK(cpu_steal BETWEEN 0 AND 100.01)`,
			`ALTER TABLE agent_state ADD COLUMN disk_read_rate REAL CHECK(disk_read_rate >= 0)`,
			`ALTER TABLE agent_state ADD COLUMN disk_write_rate REAL CHECK(disk_write_rate >= 0)`,
			`ALTER TABLE agent_state ADD COLUMN disk_busy REAL CHECK(disk_busy BETWEEN 0 AND 100.01)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(13, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 13: %w", err)
			}
		}
	}
	if version < 14 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN country_code TEXT CHECK(country_code IS NULL OR (length(country_code)=2 AND country_code=upper(country_code) AND country_code NOT GLOB '*[^A-Z]*'))`,
			`ALTER TABLE agent_plans ADD COLUMN country_code_override TEXT CHECK(country_code_override IS NULL OR (length(country_code_override)=2 AND country_code_override=upper(country_code_override) AND country_code_override NOT GLOB '*[^A-Z]*'))`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(14, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 14: %w", err)
			}
		}
	}
	if version < 15 {
		for _, statement := range []string{
			`CREATE TABLE agent_traffic_baselines (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				rx_total INTEGER NOT NULL CHECK(rx_total >= 0),
				tx_total INTEGER NOT NULL CHECK(tx_total >= 0),
				started_at INTEGER NOT NULL,
				request_id TEXT NOT NULL UNIQUE CHECK(length(request_id)=32 AND request_id NOT GLOB '*[^0-9a-f]*')
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(15, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 15: %w", err)
			}
		}
	}
	if version < 16 {
		for _, statement := range []string{
			`CREATE TABLE agent_traffic_reset_requests (
				request_id TEXT PRIMARY KEY CHECK(length(request_id)=32 AND request_id NOT GLOB '*[^0-9a-f]*'),
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				rx_total INTEGER NOT NULL CHECK(rx_total >= 0),
				tx_total INTEGER NOT NULL CHECK(tx_total >= 0),
				started_at INTEGER NOT NULL
			)`,
			`INSERT INTO agent_traffic_reset_requests(request_id,agent_id,rx_total,tx_total,started_at)
				SELECT request_id,agent_id,0,0,started_at FROM agent_traffic_baselines`,
			`CREATE INDEX idx_agent_traffic_reset_requests_agent ON agent_traffic_reset_requests(agent_id,started_at)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(16, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 16: %w", err)
			}
		}
	}
	if version < 17 {
		for _, statement := range []string{
			`CREATE TABLE agent_management_capabilities (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				remote_removal INTEGER NOT NULL CHECK(remote_removal IN (0,1)),
				country_code_lookup INTEGER NOT NULL CHECK(country_code_lookup IN (0,1)),
				epoch INTEGER NOT NULL CHECK(epoch > 0),
				session_id TEXT NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(17, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 17: %w", err)
			}
		}
	}
	if version < 18 {
		for _, statement := range []string{
			`CREATE TABLE agent_removal_operations (
				operation_id TEXT PRIMARY KEY CHECK(length(operation_id)=32 AND operation_id NOT GLOB '*[^0-9a-f]*'),
				agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
				status TEXT NOT NULL CHECK(status IN ('requested','delivered','uninstalling')),
				requested_epoch INTEGER NOT NULL CHECK(requested_epoch > 0),
				requested_session_id TEXT NOT NULL,
				active_epoch INTEGER NOT NULL CHECK(active_epoch > 0),
				active_session_id TEXT NOT NULL,
				receipt_token_hash BLOB CHECK(receipt_token_hash IS NULL OR length(receipt_token_hash)=32),
				receipt_expires_at INTEGER,
				delivery_count INTEGER NOT NULL DEFAULT 0 CHECK(delivery_count >= 0),
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				CHECK((receipt_token_hash IS NULL AND receipt_expires_at IS NULL) OR (receipt_token_hash IS NOT NULL AND receipt_expires_at IS NOT NULL))
			)`,
			`CREATE UNIQUE INDEX idx_agent_removal_one_active ON agent_removal_operations(agent_id)`,
			`CREATE TABLE agent_removal_receipts (
				operation_id TEXT PRIMARY KEY CHECK(length(operation_id)=32 AND operation_id NOT GLOB '*[^0-9a-f]*'),
				receipt_token_hash BLOB NOT NULL CHECK(length(receipt_token_hash)=32),
				receipt_expires_at INTEGER NOT NULL,
				receipt_kind TEXT NOT NULL CHECK(receipt_kind='agent_uninstalled'),
				completed_at INTEGER NOT NULL
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(18, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 18: %w", err)
			}
		}
	}
	if version < 19 {
		for _, statement := range []string{
			`ALTER TABLE agent_removal_receipts ADD COLUMN replay_expires_at INTEGER NOT NULL DEFAULT 0 CHECK(replay_expires_at >= 0)`,
			`UPDATE agent_removal_receipts SET replay_expires_at=receipt_expires_at+86400000 WHERE replay_expires_at=0`,
			`CREATE INDEX idx_agent_removal_receipts_replay_expiry ON agent_removal_receipts(replay_expires_at)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(19, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 19: %w", err)
			}
		}
	}
	if version < 20 {
		for _, statement := range []string{
			`CREATE TABLE agent_country_code_lookups (
				agent_id TEXT PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
				operation_id TEXT NOT NULL UNIQUE CHECK(length(operation_id)=32 AND operation_id NOT GLOB '*[^0-9a-f]*'),
				status TEXT NOT NULL CHECK(status IN ('requested','delivered','succeeded','failed')),
				requested_epoch INTEGER NOT NULL CHECK(requested_epoch > 0),
				requested_session_id TEXT NOT NULL,
				active_epoch INTEGER NOT NULL CHECK(active_epoch > 0),
				active_session_id TEXT NOT NULL,
				result_code TEXT CHECK(result_code IS NULL OR (length(result_code)=2 AND result_code=upper(result_code) AND result_code NOT GLOB '*[^A-Z]*')),
				error_code TEXT CHECK(error_code IS NULL OR error_code='lookup_failed'),
				last_country_code TEXT CHECK(last_country_code IS NULL OR (length(last_country_code)=2 AND last_country_code=upper(last_country_code) AND last_country_code NOT GLOB '*[^A-Z]*')),
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				CHECK((status='succeeded' AND result_code IS NOT NULL AND error_code IS NULL) OR
					(status='failed' AND result_code IS NULL AND error_code='lookup_failed') OR
					(status IN ('requested','delivered') AND result_code IS NULL AND error_code IS NULL))
			)`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(20, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 20: %w", err)
			}
		}
	}
	if version < 21 {
		for _, statement := range []string{
			`ALTER TABLE probe_jobs ADD COLUMN origin TEXT NOT NULL DEFAULT 'manual' CHECK(origin IN ('manual','scheduled'))`,
			`UPDATE probe_jobs SET origin='scheduled' WHERE schedule_id IS NOT NULL OR scheduled_for<>created_at`,
			`CREATE INDEX idx_probe_jobs_scheduled_finished_retention ON probe_jobs(finished_at,id)
				WHERE origin='scheduled' AND status='finished'`,
			`CREATE INDEX idx_probe_jobs_scheduled_expired_retention ON probe_jobs(expires_at,id)
				WHERE origin='scheduled' AND status='expired'`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(21, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 21: %w", err)
			}
		}
	}
	if version < 22 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN network_counters_version INTEGER NOT NULL DEFAULT 0 CHECK(network_counters_version IN (0,1))`,
			`ALTER TABLE agent_state ADD COLUMN network_counters_json TEXT NOT NULL DEFAULT ''`,
			`INSERT INTO schema_migrations(version, applied_at) VALUES(22, unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 22: %w", err)
			}
		}
	}
	if version < 23 {
		if err := migrateQualityTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 23: %w", err)
		}
	}
	if version < 24 {
		if err := migratePlanRenewalTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 24: %w", err)
		}
	}
	if version < 25 {
		for _, statement := range []string{
			`ALTER TABLE agent_state ADD COLUMN agent_upgrade_v2 INTEGER NOT NULL DEFAULT 0 CHECK(agent_upgrade_v2 IN (0,1))`,
			`ALTER TABLE agent_upgrade_operations ADD COLUMN channel TEXT NOT NULL DEFAULT 'stable' CHECK(channel IN ('stable','beta'))`,
			`ALTER TABLE agent_upgrade_operations ADD COLUMN required_protocol INTEGER NOT NULL DEFAULT 1 CHECK(required_protocol IN (1,2))`,
			`ALTER TABLE agent_upgrade_operations ADD COLUMN target_commit TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE agent_upgrade_operations ADD COLUMN server_version TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE agent_upgrade_operations ADD COLUMN beta_confirmed INTEGER NOT NULL DEFAULT 0 CHECK(beta_confirmed IN (0,1))`,
			`INSERT INTO schema_migrations(version,applied_at) VALUES(25,unixepoch())`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migration 25: %w", err)
			}
		}
	}
	if version < 26 {
		if err := migrateQualityV2Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 26: %w", err)
		}
	}
	if version < 27 {
		if err := migrateQualityRollupTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 27: %w", err)
		}
	}
	if version < 28 {
		if err := migratePublicEgressTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 28: %w", err)
		}
	}
	if version < 29 {
		if err := migrateTCPMiniTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 29: %w", err)
		}
	}
	if version < 30 {
		if err := migratePublicEgressControlTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 30: %w", err)
		}
	}
	if version < 31 {
		if err := migrateQualityManualRemovalTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 31: %w", err)
		}
	}
	if version < 32 {
		if err := migrateAgentEnrollmentTokensTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 32: %w", err)
		}
	}
	if version < 33 {
		if err := migrateGoogleStatusPremiumNoticeTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 33: %w", err)
		}
	}
	if version < 34 && !migration34Skip {
		if err := migrateQualityUserTargetsTx(ctx, tx); err != nil {
			return fmt.Errorf("migration 34: %w", err)
		}
	}
	if version < 35 && !migration34Skip {
		if err := migrateV107Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 35: %w", err)
		}
	}
	if version < 36 && !migration34Skip {
		if err := migrateOrganization36Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 36: %w", err)
		}
	}
	if version < 37 && !migration34Skip {
		if err := migrateHostHealth37Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 37: %w", err)
		}
	}
	if version < 38 && !migration34Skip {
		if err := migrateWebSettings38Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 38: %w", err)
		}
	}
	if version < 39 && !migration34Skip {
		if err := migrateAgentControls39Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 39: %w", err)
		}
	}
	if version < 40 && !migration34Skip {
		if err := migrateStartupDiskFailure40Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 40: %w", err)
		}
	}
	if version < 41 && !migration34Skip {
		if err := migrateSystemChecks41Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 41: %w", err)
		}
	}
	if version < 42 && !migration34Skip {
		if err := migrateNetworkStatus42Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 42: %w", err)
		}
	}
	if version < 43 && !migration34Skip {
		if err := migrateNetworkFleet43Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 43: %w", err)
		}
	}
	if version < 44 && !migration34Skip {
		if err := migrateQualityObjects44Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 44: %w", err)
		}
	}
	if version < 45 && !migration34Skip {
		if err := migrateBackup45(ctx, tx); err != nil {
			return fmt.Errorf("migration 45: %w", err)
		}
	}
	if version < 46 && !migration34Skip {
		if err := migrateNetworkTCPLoss46Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 46: %w", err)
		}
	}
	if version < 47 && !migration34Skip {
		if err := migrateSystemCheckIgnoresAndTagColors47Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 47: %w", err)
		}
	}
	if version < 48 && !migration34Skip {
		if err := migrateAgentDeletionAndDNS48Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 48: %w", err)
		}
	}
	if version < 49 && !migration34Skip {
		if err := migrateNetworkTargetsAndSkins49Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 49: %w", err)
		}
	}
	if version < 50 && !migration34Skip {
		if err := migrateRootInventories50Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 50: %w", err)
		}
	}
	if version < 51 && !migration34Skip {
		if err := migrateHardware51Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 51: %w", err)
		}
	}
	if version < 52 && !migration34Skip {
		if err := migrateV180Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 52: %w", err)
		}
	}
	if version < 53 && !migration34Skip {
		if err := migrateV181Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 53: %w", err)
		}
	}
	if version < 54 && !migration34Skip {
		if err := migrateV182Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 54: %w", err)
		}
	}
	if version < 55 && !migration34Skip {
		if err := migrateClock55Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 55: %w", err)
		}
	}
	if version < 56 && !migration34Skip {
		if err := migrateNetworkAlerts56Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 56: %w", err)
		}
	}
	if version < 57 && !migration34Skip {
		if err := migrateReboots57Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 57: %w", err)
		}
	}
	if version < 58 && !migration34Skip {
		if err := migrateOutages58Tx(ctx, tx); err != nil {
			return fmt.Errorf("migration 58: %w", err)
		}
	}
	if version < 59 && !migration34Skip {
		if err := migrateWebSessions59(ctx, tx); err != nil {
			return fmt.Errorf("migration 59: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) SaveOutboundSnapshot(ctx context.Context, agentID string, snapshot protocol.OutboundSnapshot, now time.Time) error {
	if err := snapshot.Validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var revoked int
	var disabledAt sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT revoked,disabled_at FROM agents WHERE id=?`, agentID).Scan(&revoked, &disabledAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthorized
		}
		return err
	}
	if revoked != 0 {
		return ErrAgentRevoked
	}
	if disabledAt.Valid {
		return ErrAgentDisabled
	}
	checkedAt := now.UnixMilli()
	status := snapshot.Status
	if status == "" {
		if snapshot.Available {
			status = protocol.OutboundStatusConnected
		} else {
			status = protocol.OutboundStatusUnavailable
		}
	}
	if snapshot.Available {
		payload, err := json.Marshal(outboundSnapshotPayload{
			outboundSnapshotSelectors: outboundSnapshotSelectors{OrderSource: snapshot.OrderSource, Selectors: snapshot.Selectors},
			Graph:                     snapshot.Graph, GraphOmitted: snapshot.GraphOmitted,
		})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_outbound_snapshots(agent_id,available,payload_json,checked_at,updated_at,status)
			VALUES(?,1,?,?,?,?) ON CONFLICT(agent_id) DO UPDATE SET available=1,payload_json=excluded.payload_json,checked_at=excluded.checked_at,updated_at=excluded.updated_at,status=excluded.status`,
			agentID, string(payload), checkedAt, checkedAt, status)
		if err != nil {
			return err
		}
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_outbound_snapshots(agent_id,available,payload_json,checked_at,updated_at,status)
			VALUES(?,0,'[]',?,NULL,?) ON CONFLICT(agent_id) DO UPDATE SET available=0,checked_at=excluded.checked_at,status=excluded.status`, agentID, checkedAt, status)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetOutboundSnapshot(ctx context.Context, agentID string) (OutboundSnapshot, bool, error) {
	return s.getOutboundSnapshot(ctx, agentID, false)
}

func (s *Store) GetOutboundGraphSnapshot(ctx context.Context, agentID string) (OutboundSnapshot, bool, error) {
	return s.getOutboundSnapshot(ctx, agentID, true)
}

func (s *Store) getOutboundSnapshot(ctx context.Context, agentID string, includeGraph bool) (OutboundSnapshot, bool, error) {
	return scanOutboundSnapshot(s.db.QueryRowContext(ctx, `SELECT agent_id,available,status,payload_json,checked_at,updated_at FROM agent_outbound_snapshots WHERE agent_id=?`, agentID), includeGraph)
}

func scanOutboundSnapshot(row dashboardScanner, includeGraph bool) (OutboundSnapshot, bool, error) {
	var result OutboundSnapshot
	var available int
	var payload string
	var updatedAt sql.NullInt64
	err := row.Scan(&result.AgentID, &available, &result.Status, &payload, &result.CheckedAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return OutboundSnapshot{}, false, nil
	}
	if err != nil {
		return OutboundSnapshot{}, false, err
	}
	result.Available = available != 0
	if updatedAt.Valid {
		result.UpdatedAt = &updatedAt.Int64
	}
	if strings.HasPrefix(strings.TrimSpace(payload), "[") {
		if err := json.Unmarshal([]byte(payload), &result.Selectors); err != nil {
			return OutboundSnapshot{}, false, fmt.Errorf("decode legacy outbound snapshot: %w", err)
		}
	} else {
		var document outboundSnapshotPayload
		var target any = &document.outboundSnapshotSelectors
		if includeGraph && result.Available {
			target = &document
		}
		if err := json.Unmarshal([]byte(payload), target); err != nil {
			return OutboundSnapshot{}, false, fmt.Errorf("decode outbound snapshot: %w", err)
		}
		result.OrderSource, result.Selectors = document.OrderSource, document.Selectors
		result.Graph, result.GraphOmitted = document.Graph, document.GraphOmitted
	}
	return result, true, nil
}

// Empty databases are permitted only on Open, so a fresh install still walks 1→37.
// The floor is checked before WAL mode or any migration can change the file.
func checkUpgradeSchemaVersion(ctx context.Context, db *sql.DB, minimum int, allowEmpty bool) error {
	if err := checkSupportedSchemaVersion(ctx, db); err != nil {
		return err
	}
	version, err := schemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if version >= minimum {
		return nil
	}
	if allowEmpty && version == 0 {
		var objects int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE substr(name,1,7) <> 'sqlite_'`).Scan(&objects); err != nil {
			return err
		}
		if objects == 0 {
			return nil
		}
	}
	return fmt.Errorf("%w (schema %d, minimum %d)", ErrSchemaTooOld, version, minimum)
}

func checkSupportedSchemaVersion(ctx context.Context, db *sql.DB) error {
	return checkSchemaVersionAtMost(ctx, db, currentSchemaVersion)
}

// checkSchemaVersionAtMost refuses a database newer than the given schema version.
func checkSchemaVersionAtMost(ctx context.Context, db *sql.DB, supported int) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_master WHERE type='table' AND name='schema_migrations'
	)`).Scan(&exists); err != nil {
		return fmt.Errorf("inspect schema version: %w", err)
	}
	if !exists {
		return nil
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > supported {
		return unsupportedSchemaVersionError(version, supported)
	}
	return nil
}

func unsupportedSchemaVersionError(version, supported int) error {
	return fmt.Errorf("%w: database is version %d, binary supports up to version %d", ErrUnsupportedSchemaVersion, version, supported)
}

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	return version, err
}

func (s *Store) AddAgent(ctx context.Context, id, name string, tokenHash []byte, now time.Time) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "" || len(tokenHash) == 0 {
		return errors.New("invalid agent")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agents(id,name,token_hash,created_at,updated_at) VALUES(?,?,?,?,?)`, id, name, tokenHash, now.UnixMilli(), now.UnixMilli())
	return err
}

func (s *Store) RenameAgent(ctx context.Context, id, name string, now time.Time) (Agent, error) {
	name = strings.TrimSpace(name)
	if !validStorageID(id, 128) || name == "" || len(name) > 100 || strings.ContainsAny(name, "\r\n\x00") {
		return Agent{}, errors.New("invalid agent name")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE agents SET name=?,updated_at=? WHERE id=? AND revoked=0`, name, now.UnixMilli(), id)
	if err != nil {
		return Agent{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Agent{}, err
	}
	if changed != 1 {
		return Agent{}, ErrAgentNotFound
	}
	var agent Agent
	var revoked int
	var disabled sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT id,name,revoked,disabled_at,created_at FROM agents WHERE id=?`, id).Scan(&agent.ID, &agent.Name, &revoked, &disabled, &agent.CreatedAt); err != nil {
		return Agent{}, err
	}
	agent.Revoked = revoked != 0
	if disabled.Valid {
		agent.DisabledAt = &disabled.Int64
	}
	return agent, nil
}

func (s *Store) ListAgents(ctx context.Context) ([]Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,revoked,disabled_at,created_at FROM visible_agents ORDER BY name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Agent
	for rows.Next() {
		var a Agent
		var revoked int
		var disabledAt sql.NullInt64
		if err := rows.Scan(&a.ID, &a.Name, &revoked, &disabledAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.Revoked = revoked != 0
		if disabledAt.Valid {
			a.DisabledAt = &disabledAt.Int64
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func (s *Store) RevokeAgent(ctx context.Context, id string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE agents SET revoked=1,updated_at=? WHERE id=? AND revoked=0`, now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_youtube_region_manual WHERE agent_id=?`, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE probe_jobs SET status='expired' WHERE agent_id=? AND probe_type=? AND status='queued'`, id, string(protocol.ProbeTypeSelectorSwitch)); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) DisableAgent(ctx context.Context, id string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var revoked int
	if err := tx.QueryRowContext(ctx, `SELECT revoked FROM agents WHERE id=?`, id).Scan(&revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrAgentNotFound
		}
		return false, err
	}
	if revoked != 0 {
		return false, ErrAgentRevoked
	}
	result, err := tx.ExecContext(ctx, `UPDATE agents SET disabled_at=?,updated_at=? WHERE id=? AND revoked=0 AND disabled_at IS NULL`, now.UnixMilli(), now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE probe_jobs SET status='expired' WHERE agent_id=? AND probe_type=? AND status='queued'`, id, string(protocol.ProbeTypeSelectorSwitch)); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) EnableAgent(ctx context.Context, id string, now time.Time) (bool, error) {
	var revoked int
	if err := s.db.QueryRowContext(ctx, `SELECT revoked FROM agents WHERE id=?`, id).Scan(&revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrAgentNotFound
		}
		return false, err
	}
	if revoked != 0 {
		return false, ErrAgentRevoked
	}
	result, err := s.db.ExecContext(ctx, `UPDATE agents SET disabled_at=NULL,paused_contact_at=0,updated_at=? WHERE id=? AND revoked=0 AND disabled_at IS NOT NULL`, now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

func (s *Store) Authenticate(ctx context.Context, token string) (string, error) {
	want := auth.Hash(token)
	var id, version string
	var revoked int
	var disabledAt sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT '',2+replaced,NULL,agent_version FROM deleted_agent_credentials WHERE token_hash=?
		UNION ALL SELECT a.id,CASE WHEN d.stage='waiting_agent' THEN 4 ELSE a.revoked END,a.disabled_at,''
		FROM agents a LEFT JOIN panel_agent_deletions d ON d.agent_id=a.id WHERE a.token_hash=? LIMIT 1`,
		want, want).Scan(&id, &revoked, &disabledAt, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnauthorized
	}
	if err == nil {
		switch revoked {
		case 2:
			return "", &RetiredAgentCredential{Cause: ErrAgentDeleted, Version: version}
		case 3:
			return "", &RetiredAgentCredential{Cause: ErrAgentReattached, Version: version}
		case 4:
			return id, ErrAgentDeletionWaiting
		}
	}
	if err == nil && revoked != 0 {
		return "", ErrAgentRevoked
	}
	if err == nil && disabledAt.Valid {
		return "", ErrAgentDisabled
	}
	return id, err
}

func (s *Store) ProcessReport(ctx context.Context, authenticatedID string, r protocol.Report, received time.Time) (State, bool, string, error) {
	return s.ProcessReportWithOfflineTimeout(ctx, authenticatedID, r, received, 30*time.Second)
}

func (s *Store) ProcessReportWithOfflineTimeout(ctx context.Context, authenticatedID string, r protocol.Report, received time.Time, offlineTimeout time.Duration) (State, bool, string, error) {
	if authenticatedID != r.AgentID {
		return State{}, false, "agent ID does not match token", ErrUnauthorized
	}
	if err := r.Validate(); err != nil {
		return State{}, false, "invalid report", err
	}
	if r.Epoch > math.MaxInt64 || r.Sequence > math.MaxInt64 || exceedsInt64(r) {
		return State{}, false, "counter is too large", errors.New("report value exceeds SQLite integer range")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, false, "", err
	}
	defer tx.Rollback()
	var name string
	var revoked int
	var disabledAt sql.NullInt64
	var benchmarkEnabled, systemUpdateAllowed bool
	var benchmarkNonce sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT a.name,a.revoked,a.disabled_at,a.benchmark_enabled,b.nonce,a.system_update_allowed
		FROM agents a LEFT JOIN agent_benchmark_requests b ON b.agent_id=a.id WHERE a.id=?`, authenticatedID).
		Scan(&name, &revoked, &disabledAt, &benchmarkEnabled, &benchmarkNonce, &systemUpdateAllowed); err != nil || revoked != 0 || disabledAt.Valid {
		if err == nil {
			if revoked != 0 {
				err = ErrAgentRevoked
			} else {
				err = ErrAgentDisabled
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrUnauthorized
		}
		return State{}, false, "unauthorized", err
	}
	previous, exists, err := readStateTx(ctx, tx, authenticatedID, name)
	if err != nil {
		return State{}, false, "", err
	}
	if exists {
		if r.Epoch < previous.Epoch {
			return previous, false, "stale epoch", nil
		}
		if r.Epoch == previous.Epoch {
			if r.SessionID != previous.SessionID {
				return previous, false, "session does not match epoch", nil
			}
			if r.Sequence <= previous.Sequence {
				return previous, false, "duplicate or stale sequence", nil
			}
		} else {
			if _, err = tx.ExecContext(ctx, `UPDATE agent_sessions SET active=0 WHERE agent_id=?`, authenticatedID); err != nil {
				return State{}, false, "", err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO agent_sessions(agent_id,session_id,started_at,active,first_seen,epoch) VALUES(?,?,?,1,?,?)`, authenticatedID, r.SessionID, r.CollectedAt, received.UnixMilli(), int64(r.Epoch)); err != nil {
				return State{}, false, "", err
			}
			if err = requeueSupersededSessionLeasesTx(ctx, tx, authenticatedID, r.Epoch, r.SessionID, received.UnixMilli()); err != nil {
				return State{}, false, "", err
			}
		}
	} else {
		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_sessions(agent_id,session_id,started_at,active,first_seen,epoch) VALUES(?,?,?,1,?,?)`, authenticatedID, r.SessionID, r.CollectedAt, received.UnixMilli(), int64(r.Epoch)); err != nil {
			return State{}, false, "", err
		}
	}
	state, err := calculateState(name, previous, exists, r, received)
	if err != nil {
		return State{}, false, "", err
	}
	if exists {
		state.PreviousCollectedAt = previous.CollectedAt
	}
	if !exists {
		if err := restoreReattachedTrafficTx(ctx, tx, &state); err != nil {
			return State{}, false, "", err
		}
	}
	if err := observeMachineIDTx(ctx, tx, authenticatedID, r.MachineIDHash, received.UnixMilli()); err != nil {
		return State{}, false, "", err
	}
	state.HardwareUsage = HardwareUsage{RAMAvailable: r.RAMAvailable, VolumeUsage: r.VolumeUsage}
	state.Disks, state.BenchmarkEnabled = r.Disks, benchmarkEnabled
	if benchmarkEnabled && benchmarkNonce.Valid && (r.Benchmark == nil || r.Benchmark.RunID != benchmarkNonce.String || r.Benchmark.Trigger != "manual") {
		state.BenchmarkRequest = &protocol.BenchmarkRequest{Nonce: benchmarkNonce.String}
	}
	r.SystemChecks = systemChecksAtReceipt(r.SystemChecks, received)
	state.SystemChecks = r.SystemChecks
	if exists {
		state.SystemUpdate.Packages = previous.SystemUpdate.Packages
	}
	if r.SystemUpdate != "" {
		state.SystemUpdate.Capability = r.SystemUpdate
	} else if exists && (r.AgentVersion == "" || previous.AgentVersion == "unknown" || r.AgentVersion == previous.AgentVersion) {
		state.SystemUpdate.Capability = previous.SystemUpdate.Capability
	}
	if r.SystemChecks != nil {
		state.SystemUpdate.Packages = newestPackageCheck(state.SystemUpdate.Packages, &r.SystemChecks.Packages, received)
	}
	if systemUpdateAllowed || r.SystemUpdateResult != nil {
		if err := updateSystemUpdateReport(ctx, tx, &state, r, received, systemUpdateAllowed); err != nil {
			return State{}, false, "", err
		}
	}
	if err := rebootReportTx(ctx, tx, &state, r, received); err != nil {
		return State{}, false, "", err
	}
	state.HardwareRequested, err = saveHardwareTx(ctx, tx, r, received)
	if err != nil {
		return State{}, false, "", err
	}
	if err := saveBenchmarkTx(ctx, tx, authenticatedID, r.Benchmark, received); err != nil {
		return State{}, false, "", err
	}
	// Public egress is opt-in per Agent. While it is off, whatever a v1.0.3 Agent still attaches is
	// dropped (neither stored nor shown) and stored job data is left as it is.
	egressEnabled, err := publicEgressEnabledTx(ctx, tx, authenticatedID)
	if err != nil {
		return State{}, false, "", err
	}
	if egressEnabled {
		state.PublicEgress = mergePublicEgress(previous, state, r, received)
		if err := writePublicEgressTx(ctx, tx, state); err != nil {
			return State{}, false, "", err
		}
	} else {
		state.PublicEgress = blankEgressState()
	}
	if r.Epoch == previous.Epoch && r.SessionID == previous.SessionID {
		state.QualityClockOffsetMS = previous.QualityClockOffsetMS
	}
	if err := writeStateTx(ctx, tx, state); err != nil {
		return State{}, false, "", err
	}
	if err := recordPresenceReportTx(ctx, tx, previous, state, r.PreviousExit, offlineTimeout); err != nil {
		return State{}, false, "", err
	}
	if err := saveAgentManagementCapabilitiesTx(ctx, tx, authenticatedID, r, received); err != nil {
		return State{}, false, "", err
	}
	if err := saveQualityCapabilityTx(ctx, tx, r); err != nil {
		return State{}, false, "", err
	}
	state.RootInventoryRequest, err = saveRootInventoriesTx(ctx, tx, r, received)
	if err != nil {
		return State{}, false, "", err
	}
	if err := accountPlanTrafficTx(ctx, tx, previous, state, exists, state.ContinuityPartial, received); err != nil {
		return State{}, false, "", err
	}
	// A new Agent process must negotiate Google Status again. Keep the last
	// measurement, but never inherit a prior session's supported capability.
	if !exists || r.Epoch != previous.Epoch {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_google_status_capabilities WHERE agent_id=?`, authenticatedID); err != nil {
			return State{}, false, "", err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_security_capabilities WHERE agent_id=?`, authenticatedID); err != nil {
			return State{}, false, "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_public_egress_control SET supported=0 WHERE agent_id=?`, authenticatedID); err != nil {
			return State{}, false, "", err
		}
	}
	if err := aggregateMinuteTx(ctx, tx, state); err != nil {
		return State{}, false, "", err
	}
	if r.HostHealth != nil || len(r.DiskStalls) > 0 {
		var before, after int64
		if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
			return State{}, false, "", err
		}
		if err := syncDiskEventsTx(ctx, tx, r, previous.HostHealth, state.HostHealth, received); err != nil {
			return State{}, false, "", err
		}
		if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
			return State{}, false, "", err
		}
		state.DiskEventsChanged = before != after
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_disk_events SET ended_at=MAX(started_at,?)
		WHERE agent_id=? AND startup_failure=1 AND ended_at IS NULL`, received.UnixMilli(), authenticatedID); err != nil {
		return State{}, false, "", err
	}
	cleared, err := tx.ExecContext(ctx, `DELETE FROM agent_startup_disk_failures WHERE agent_id=? AND received_at<=?`, authenticatedID, received.UnixMilli())
	if err != nil {
		return State{}, false, "", err
	}
	n, err := cleared.RowsAffected()
	if err != nil {
		return State{}, false, "", err
	}
	state.ClearedStartupDiskFailure = n == 1
	if err := tx.Commit(); err != nil {
		return State{}, false, "", err
	}
	return state, true, "", nil
}

func exceedsInt64(r protocol.Report) bool {
	max := uint64(math.MaxInt64)
	return r.Uptime > max || r.RAMUsed > max || r.RAMTotal > max || r.SwapUsed > max || r.SwapTotal > max || r.DiskUsed > max || r.DiskTotal > max || r.RXBytes > max || r.TXBytes > max
}

func calculateState(name string, old State, exists bool, r protocol.Report, received time.Time) (State, error) {
	rxTotal, txTotal := old.RXTotal, old.TXTotal
	var rxRate, txRate float64
	rateUnavailable := true
	rxDelta, txDelta, continuityPartial, counterVersion, counters := calculateTrafficDelta(old, exists, r)
	if exists {
		max := uint64(math.MaxInt64)
		if rxTotal > max || txTotal > max || rxDelta > max-rxTotal || txDelta > max-txTotal {
			return State{}, errors.New("permanent traffic counter exceeds SQLite integer range")
		}
		rxTotal += rxDelta
		txTotal += txDelta
		dt := float64(received.UnixMilli()-old.LastSeen) / 1000
		if dt > 0 && !continuityPartial && old.Epoch == r.Epoch && old.SessionID == r.SessionID {
			rateUnavailable = false
			rxRate = float64(rxDelta) / dt
			txRate = float64(txDelta) / dt
		}
	}
	agentVersion := r.AgentVersion
	if agentVersion == "" {
		agentVersion = "unknown"
	}
	osName := r.OS
	if osName == protocol.UnavailableSystemName || (r.HostHealth != nil && r.HostHealth.OSReadFailed) {
		osName = old.OS
	}
	var restartedAfter int64
	if exists && (r.Epoch != old.Epoch || r.BootID != old.BootID) {
		restartedAfter = old.LastSeen
	}
	return State{
		AgentID: r.AgentID, Name: name, Epoch: r.Epoch, SessionID: r.SessionID, Sequence: r.Sequence, BootID: r.BootID,
		Hostname: r.Hostname, OS: osName, Arch: r.Arch, AgentVersion: agentVersion, AgentUpgradeCapable: r.AgentUpgradeCapable, AgentUpgradeV2: r.AgentUpgradeV2, AgentUpdaterHealth: r.AgentUpdaterHealth, Uptime: r.Uptime, CPUPercent: r.CPUPercent, CPUStealPercent: r.CPUStealPercent, CPUCores: r.CPUCores,
		HostHealth: observeHostHealth(old.HostHealth, r.HostHealth, received.UnixMilli(), restartedAfter),
		Load1:      r.Load1, Load5: r.Load5, Load15: r.Load15, RAMUsed: r.RAMUsed, RAMTotal: r.RAMTotal, RAMPercent: r.RAMPercent,
		SwapUsed: r.SwapUsed, SwapTotal: r.SwapTotal, SwapPercent: r.SwapPercent, DiskUsed: r.DiskUsed, DiskTotal: r.DiskTotal, DiskPercent: r.DiskPercent,
		DiskReadRate: r.DiskReadRate, DiskWriteRate: r.DiskWriteRate, DiskBusyPercent: r.DiskBusyPercent, CountryCode: r.CountryCode,
		RXBytes: r.RXBytes, TXBytes: r.TXBytes, RXRate: rxRate, TXRate: txRate, RateUnavailable: rateUnavailable, RXTotal: rxTotal, TXTotal: txTotal,
		CollectedAt: r.CollectedAt, LastSeen: received.UnixMilli(), NetworkCountersVersion: counterVersion,
		NetworkCounters: counters, ContinuityPartial: continuityPartial,
	}, nil
}

func calculateTrafficDelta(old State, exists bool, report protocol.Report) (uint64, uint64, bool, uint32, []protocol.NetworkInterfaceCounter) {
	current := protocol.NewTrafficSample(report)
	if !exists {
		return 0, 0, false, current.Version, current.Interfaces
	}
	rx, tx, partial := protocol.TrafficDelta(protocol.TrafficSample{
		BootID: old.BootID, Version: old.NetworkCountersVersion, RXBytes: old.RXBytes, TXBytes: old.TXBytes, Interfaces: old.NetworkCounters,
	}, current)
	return rx, tx, partial, current.Version, current.Interfaces
}

func validateStoredNetworkCounters(version int64, raw string, rxBytes, txBytes uint64) (uint32, []protocol.NetworkInterfaceCounter, error) {
	switch version {
	case 0:
		if raw != "" {
			return 0, nil, errors.New("stored network counter version/snapshot mismatch")
		}
		return 0, nil, nil
	case 1:
		if raw == "" {
			return 0, nil, errors.New("stored network counter version/snapshot mismatch")
		}
		var counters []protocol.NetworkInterfaceCounter
		if err := json.Unmarshal([]byte(raw), &counters); err != nil || counters == nil {
			return 0, nil, errors.New("stored network counter snapshot is corrupt")
		}
		for i := 1; i < len(counters); i++ {
			if counters[i-1].Name >= counters[i].Name {
				return 0, nil, errors.New("stored network counter snapshot is not sorted and unique")
			}
		}
		set := protocol.NetworkCounterSet{Version: 1, Interfaces: counters}
		if err := set.Validate(rxBytes, txBytes); err != nil {
			return 0, nil, fmt.Errorf("stored network counter snapshot is invalid: %w", err)
		}
		canonical, err := json.Marshal(counters)
		if err != nil || string(canonical) != raw {
			return 0, nil, errors.New("stored network counter snapshot is not canonical")
		}
		return 1, counters, nil
	default:
		return 0, nil, errors.New("stored network counter version is unsupported")
	}
}

const stateColumns = `epoch,session_id,sequence,boot_id,hostname,os,arch,agent_version,agent_upgrade_capable,agent_upgrade_v2,uptime,cpu,cpu_cores,load1,load5,load15,ram_used,ram_total,ram_percent,swap_used,swap_total,swap_percent,disk_used,disk_total,disk_percent,raw_rx,raw_tx,observed_rx_rate,observed_tx_rate,rx_total,tx_total,collected_at,last_seen,cpu_steal,disk_read_rate,disk_write_rate,disk_busy,COALESCE(country_code,''),network_counters_version,network_counters_json,host_health_json,(
		SELECT received_at-sample_at FROM quality_clock_estimates q WHERE q.agent_id=agent_state.agent_id
		AND q.epoch=agent_state.epoch AND q.session_id=agent_state.session_id
	),disks_json,hardware_usage_json`

func readStateTx(ctx context.Context, tx *sql.Tx, id, name string) (State, bool, error) {
	s := State{AgentID: id, Name: name}
	var epoch, sequence, uptime, cpuCores, ramUsed, ramTotal, swapUsed, swapTotal, diskUsed, diskTotal, rawRX, rawTX, rxTotal, txTotal, networkCountersVersion int64
	var networkCountersJSON string
	var rawHealth, rawDisks, usage sql.NullString
	var upgradeCapable, upgradeV2 int
	var cpuSteal, diskReadRate, diskWriteRate, diskBusy, rxRate, txRate sql.NullFloat64
	var clockOffset sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT `+stateColumns+` FROM agent_state WHERE agent_id=?`, id).Scan(
		&epoch, &s.SessionID, &sequence, &s.BootID, &s.Hostname, &s.OS, &s.Arch, &s.AgentVersion, &upgradeCapable, &upgradeV2, &uptime, &s.CPUPercent, &cpuCores, &s.Load1, &s.Load5, &s.Load15, &ramUsed, &ramTotal, &s.RAMPercent, &swapUsed, &swapTotal, &s.SwapPercent, &diskUsed, &diskTotal, &s.DiskPercent, &rawRX, &rawTX, &rxRate, &txRate, &rxTotal, &txTotal, &s.CollectedAt, &s.LastSeen, &cpuSteal, &diskReadRate, &diskWriteRate, &diskBusy, &s.CountryCode, &networkCountersVersion, &networkCountersJSON, &rawHealth, &clockOffset, &rawDisks, &usage)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	assignUnsigned(&s, epoch, sequence, uptime, ramUsed, ramTotal, swapUsed, swapTotal, diskUsed, diskTotal, rawRX, rawTX, rxTotal, txTotal)
	s.NetworkCountersVersion, s.NetworkCounters, err = validateStoredNetworkCounters(networkCountersVersion, networkCountersJSON, s.RXBytes, s.TXBytes)
	if err != nil {
		return State{}, false, err
	}
	if err = decodeStoredHostState(rawHealth, &s); err != nil {
		return State{}, false, err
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
	if usage.Valid {
		if err := json.Unmarshal([]byte(usage.String), &s.HardwareUsage); err != nil {
			return State{}, false, err
		}
	}
	if rawDisks.Valid {
		if err := json.Unmarshal([]byte(rawDisks.String), &s.Disks); err != nil {
			return State{}, false, err
		}
	}
	s.PublicEgress, err = readPublicEgressTx(ctx, tx, id)
	if err != nil {
		return State{}, false, err
	}
	return s, true, nil
}

func nullableFloat(value sql.NullFloat64) *float64 {
	if !value.Valid {
		return nil
	}
	result := value.Float64
	return &result
}

func assignUnsigned(s *State, v ...int64) {
	s.Epoch = uint64(v[0])
	s.Sequence = uint64(v[1])
	s.Uptime = uint64(v[2])
	s.RAMUsed = uint64(v[3])
	s.RAMTotal = uint64(v[4])
	s.SwapUsed = uint64(v[5])
	s.SwapTotal = uint64(v[6])
	s.DiskUsed = uint64(v[7])
	s.DiskTotal = uint64(v[8])
	s.RXBytes = uint64(v[9])
	s.TXBytes = uint64(v[10])
	s.RXTotal = uint64(v[11])
	s.TXTotal = uint64(v[12])
}

func writeStateTx(ctx context.Context, tx *sql.Tx, s State) error {
	if err := validatePermanentTotals(s); err != nil {
		return err
	}
	var countersJSON string
	switch s.NetworkCountersVersion {
	case 0:
		if len(s.NetworkCounters) != 0 {
			return errors.New("stored network counter version/snapshot mismatch")
		}
	case 1:
		set := protocol.NetworkCounterSet{Version: 1, Interfaces: s.NetworkCounters}
		if err := set.Validate(s.RXBytes, s.TXBytes); err != nil {
			return fmt.Errorf("invalid network counter snapshot: %w", err)
		}
		for i := 1; i < len(s.NetworkCounters); i++ {
			if s.NetworkCounters[i-1].Name >= s.NetworkCounters[i].Name {
				return errors.New("network counter snapshot must be sorted and unique")
			}
		}
		encoded, err := json.Marshal(s.NetworkCounters)
		if err != nil {
			return err
		}
		countersJSON = string(encoded)
	default:
		return errors.New("network counter version is unsupported")
	}
	var disksJSON any
	if len(s.Disks) != 0 {
		encoded, err := json.Marshal(s.Disks)
		if err != nil {
			return err
		}
		disksJSON = string(encoded)
	}
	var healthJSON any
	if s.HostHealth != nil || s.SystemUpdate.Capability != "" || s.SystemUpdate.Packages != nil {
		encoded, err := json.Marshal(storedHostState{s.HostHealth, s.SystemUpdate})
		if err != nil {
			return err
		}
		healthJSON = string(encoded)
	}
	var usageJSON any
	if s.HardwareUsage.RAMAvailable != nil || len(s.HardwareUsage.VolumeUsage) != 0 {
		raw, err := json.Marshal(s.HardwareUsage)
		if err != nil {
			return err
		}
		usageJSON = string(raw)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_state(agent_id,session_id,session_started_at,sequence,boot_id,hostname,os,arch,agent_version,agent_upgrade_capable,agent_upgrade_v2,uptime,cpu,cpu_cores,load1,load5,load15,ram_used,ram_total,ram_percent,swap_used,swap_total,swap_percent,disk_used,disk_total,disk_percent,raw_rx,raw_tx,rx_rate,tx_rate,rx_total,tx_total,collected_at,last_seen,epoch,cpu_steal,disk_read_rate,disk_write_rate,disk_busy,country_code,network_counters_version,network_counters_json,host_health_json,observed_rx_rate,observed_tx_rate,disks_json,hardware_usage_json)
	VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(agent_id) DO UPDATE SET session_id=excluded.session_id,sequence=excluded.sequence,boot_id=excluded.boot_id,hostname=excluded.hostname,os=excluded.os,arch=excluded.arch,agent_version=excluded.agent_version,agent_upgrade_capable=excluded.agent_upgrade_capable,agent_upgrade_v2=excluded.agent_upgrade_v2,uptime=excluded.uptime,cpu=excluded.cpu,cpu_cores=excluded.cpu_cores,load1=excluded.load1,load5=excluded.load5,load15=excluded.load15,ram_used=excluded.ram_used,ram_total=excluded.ram_total,ram_percent=excluded.ram_percent,swap_used=excluded.swap_used,swap_total=excluded.swap_total,swap_percent=excluded.swap_percent,disk_used=excluded.disk_used,disk_total=excluded.disk_total,disk_percent=excluded.disk_percent,raw_rx=excluded.raw_rx,raw_tx=excluded.raw_tx,rx_rate=excluded.rx_rate,tx_rate=excluded.tx_rate,rx_total=excluded.rx_total,tx_total=excluded.tx_total,collected_at=excluded.collected_at,last_seen=excluded.last_seen,epoch=excluded.epoch,cpu_steal=excluded.cpu_steal,disk_read_rate=excluded.disk_read_rate,disk_write_rate=excluded.disk_write_rate,disk_busy=excluded.disk_busy,country_code=excluded.country_code,network_counters_version=excluded.network_counters_version,network_counters_json=excluded.network_counters_json,host_health_json=excluded.host_health_json,observed_rx_rate=excluded.observed_rx_rate,observed_tx_rate=excluded.observed_tx_rate,disks_json=excluded.disks_json,hardware_usage_json=excluded.hardware_usage_json`,
		s.AgentID, s.SessionID, s.CollectedAt, int64(s.Sequence), s.BootID, s.Hostname, s.OS, s.Arch, s.AgentVersion, boolInt(s.AgentUpgradeCapable), boolInt(s.AgentUpgradeV2), int64(s.Uptime), s.CPUPercent, int64(s.CPUCores), s.Load1, s.Load5, s.Load15, int64(s.RAMUsed), int64(s.RAMTotal), s.RAMPercent, int64(s.SwapUsed), int64(s.SwapTotal), s.SwapPercent, int64(s.DiskUsed), int64(s.DiskTotal), s.DiskPercent, int64(s.RXBytes), int64(s.TXBytes), s.RXRate, s.TXRate, int64(s.RXTotal), int64(s.TXTotal), s.CollectedAt, s.LastSeen, int64(s.Epoch), s.CPUStealPercent, s.DiskReadRate, s.DiskWriteRate, s.DiskBusyPercent, nullable(s.CountryCode), int64(s.NetworkCountersVersion), countersJSON, healthJSON, ObservedRate(s.RXRate, s.RateUnavailable), ObservedRate(s.TXRate, s.RateUnavailable), disksJSON, usageJSON)
	return err
}

// ObservedRate distinguishes a missing interval from an observed zero rate.
func ObservedRate(rate float64, unavailable bool) *float64 {
	if unavailable {
		return nil
	}
	return &rate
}

func aggregateMinuteTx(ctx context.Context, tx *sql.Tx, s State) error {
	if err := validatePermanentTotals(s); err != nil {
		return err
	}
	bucket := (s.LastSeen / 60000) * 60000
	var steal float64
	if s.CPUStealPercent != nil {
		steal = *s.CPUStealPercent
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO minute_metrics(agent_id,bucket,samples,cpu_sum,ram_sum,swap_sum,disk_sum,load1_sum,load5_sum,load15_sum,rx_rate_sum,tx_rate_sum,rx_total,tx_total,rate_samples,steal_sum,steal_samples) VALUES(?,?,1,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(agent_id,bucket) DO UPDATE SET samples=samples+1,cpu_sum=cpu_sum+excluded.cpu_sum,ram_sum=ram_sum+excluded.ram_sum,swap_sum=swap_sum+excluded.swap_sum,disk_sum=disk_sum+excluded.disk_sum,load1_sum=load1_sum+excluded.load1_sum,load5_sum=load5_sum+excluded.load5_sum,load15_sum=load15_sum+excluded.load15_sum,rx_rate_sum=rx_rate_sum+excluded.rx_rate_sum,tx_rate_sum=tx_rate_sum+excluded.tx_rate_sum,rate_samples=COALESCE(rate_samples,samples)+excluded.rate_samples,steal_sum=steal_sum+excluded.steal_sum,steal_samples=steal_samples+excluded.steal_samples,rx_total=excluded.rx_total,tx_total=excluded.tx_total`,
		s.AgentID, bucket, s.CPUPercent, s.RAMPercent, s.SwapPercent, s.DiskPercent, s.Load1, s.Load5, s.Load15, s.RXRate, s.TXRate, int64(s.RXTotal), int64(s.TXTotal), boolInt(!s.RateUnavailable), steal, boolInt(s.CPUStealPercent != nil))
	return err
}

func validatePermanentTotals(s State) error {
	max := uint64(math.MaxInt64)
	if s.RXTotal > max || s.TXTotal > max {
		return errors.New("permanent traffic counter exceeds SQLite integer range")
	}
	return nil
}

func (s *Store) ListStates(ctx context.Context) ([]State, error) {
	agents, err := s.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]State, 0, len(agents))
	for _, a := range agents {
		if a.Revoked {
			continue
		}
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		state, exists, readErr := readStateTx(ctx, tx, a.ID, a.Name)
		rollbackErr := tx.Rollback()
		if readErr != nil {
			return nil, readErr
		}
		if rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			return nil, rollbackErr
		}
		if exists {
			result = append(result, state)
		} else {
			result = append(result, State{AgentID: a.ID, Name: a.Name})
		}
	}
	return result, nil
}

func (s *Store) History(ctx context.Context, id string, since time.Time) ([]HistoryPoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT bucket,cpu_sum/samples,ram_sum/samples,swap_sum/samples,disk_sum/samples,load1_sum/samples,load5_sum/samples,load15_sum/samples,rx_rate_sum/NULLIF(COALESCE(rate_samples,samples),0),tx_rate_sum/NULLIF(COALESCE(rate_samples,samples),0),rx_total,tx_total FROM minute_metrics WHERE agent_id=? AND bucket>=? ORDER BY bucket`, id, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HistoryPoint
	for rows.Next() {
		p, err := scanHistoryPoint(rows)
		if err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	return points, rows.Err()
}

func (s *Store) CleanupHistory(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM minute_metrics WHERE bucket < ?`, before.UnixMilli())
	return err
}
