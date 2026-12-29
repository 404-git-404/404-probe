package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	notices "404-probe"
	"404-probe/internal/auth"
	"404-probe/internal/backup"
	"404-probe/internal/buildinfo"
	"404-probe/internal/ha"
	"404-probe/internal/panelproto"
	"404-probe/internal/protocol"
	"404-probe/internal/releasemetadata"
	appserver "404-probe/internal/server"
	"404-probe/internal/storage"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		// HA setup commands are read by a person, and their advice spans lines;
		// a log record would escape it into one.
		if len(os.Args) > 2 && os.Args[1] == "ha" && os.Args[2] != "run" {
			fmt.Fprintln(os.Stderr, err)
		} else {
			slog.Error("server command failed", "error", err)
		}
		os.Exit(haExitStatus(err))
	}
}

func run(args []string) (err error) {
	if len(args) == 0 {
		return usageError()
	}
	defer func() {
		if args[0] != "serve" && errors.Is(err, storage.ErrDatabaseWriterBusy) {
			err = fmt.Errorf("主备模式下请在面板里操作: %w", err)
		}
	}()
	switch args[0] {
	case "licenses":
		if len(args) != 1 {
			return errors.New("usage: 404-probe-server licenses")
		}
		return notices.Write(os.Stdout)
	case "version":
		return versionCommand(args[1:])
	case "database":
		return databaseCommand(args[1:])
	case "web-domain":
		return webDomainCommand(args[1:])
	case "web-credential":
		return webCredentialCommand(args[1:])
	case "release":
		return releaseCommand(args[1:])
	case "serve":
		return serve(args[1:])
	case "panel":
		return panelCommand(args[1:])
	case "ha":
		return haCommand(args[1:], os.Stdout)
	case "agent":
		return agentCommand(args[1:])
	case "probe":
		return probeCommand(args[1:])
	case "schedule":
		return scheduleCommand(args[1:])
	case "remote":
		return remoteCommand(args[1:])
	case "web":
		return webCommand(args[1:])
	case "help", "-h", "--help":
		return usageError()
	default:
		return fmt.Errorf("unknown command %q\n%w", args[0], usageError())
	}
}

func usageError() error {
	return errors.New("usage: 404-probe-server licenses | version [--json] | release verify [flags] | database <verify|migrate-copy|migrate-protected> --db path | web-domain <list|add|remove|disable> --db path [--json] [suffix] | web-credential adopt --db path --hash-file path | serve [flags] | panel --config <file> | ha <run|status|takeover|auto|keygen|standby|panel-config> [flags] | agent add <name> [--db path] | agent list [--db path] | agent revoke <id> [--db path] | probe <run|get|list> [flags] | schedule <add|list|enable|disable|delete> [flags] | remote <agent|schedule|probe> <list|get> [flags] | web password-hash")
}

type webDomainCommandResult struct {
	Changed bool                    `json:"changed"`
	Policy  storage.WebDomainPolicy `json:"policy"`
}

func webDomainCommand(args []string) error {
	if len(args) == 0 || (args[0] != "list" && args[0] != "add" && args[0] != "remove" && args[0] != "disable") {
		return errors.New("usage: 404-probe-server web-domain <list|add|remove|disable> --db path [--json] [suffix]")
	}
	action := args[0]
	flags := flag.NewFlagSet("web-domain "+action, flag.ContinueOnError)
	dbPath := flags.String("db", "", "SQLite database path")
	jsonOutput := flags.Bool("json", false, "write JSON output")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	arguments := flags.Args()
	if strings.TrimSpace(*dbPath) == "" || ((action == "add" || action == "remove") && len(arguments) != 1) ||
		((action == "list" || action == "disable") && len(arguments) != 0) {
		return errors.New("usage: 404-probe-server web-domain <list|add|remove|disable> --db path [--json] [suffix]")
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	result := webDomainCommandResult{}
	switch action {
	case "list":
		result.Policy, err = store.GetWebDomainPolicy(context.Background())
	case "add":
		result.Changed, result.Policy, err = store.AddWebDomainSuffix(context.Background(), arguments[0], time.Now())
	case "remove":
		result.Changed, result.Policy, err = store.RemoveWebDomainSuffix(context.Background(), arguments[0], time.Now())
	case "disable":
		result.Changed, result.Policy, err = store.DisableWebDomainSuffixes(context.Background(), time.Now())
	}
	if err != nil {
		return err
	}
	if *jsonOutput {
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	fmt.Printf("Mode: %s\n", result.Policy.Mode)
	if len(result.Policy.Suffixes) == 0 {
		fmt.Println("Registered suffixes: (none)")
	} else {
		fmt.Println("Registered suffixes:")
		for _, item := range result.Policy.Suffixes {
			fmt.Printf("  %s\n", item.Suffix)
		}
	}
	switch action {
	case "add":
		if result.Changed {
			fmt.Println("Domain suffix added; suffix mode is active.")
		} else {
			fmt.Println("Domain suffix was already registered; no change.")
		}
	case "remove":
		if result.Changed {
			fmt.Println("Domain suffix removed.")
		} else {
			fmt.Println("Domain suffix was not registered; no change.")
		}
	case "disable":
		if result.Changed {
			fmt.Println("Suffix mode disabled; exact-origin mode is active.")
		} else {
			fmt.Println("Exact-origin mode was already active; no change.")
		}
	}
	return nil
}

func versionCommand(args []string) error {
	info := buildinfo.Current()
	if len(args) == 0 {
		fmt.Println(info.Version)
		return nil
	}
	if len(args) == 1 && args[0] == "--json" {
		return json.NewEncoder(os.Stdout).Encode(info)
	}
	if len(args) == 3 && args[0] == "inspect" && args[1] == "--json" {
		inspected, err := buildinfo.InspectExecutable(args[2])
		if err != nil {
			return fmt.Errorf("inspect executable: %w", err)
		}
		return json.NewEncoder(os.Stdout).Encode(inspected)
	}
	return errors.New("usage: 404-probe-server version [--json] | version inspect --json <executable>")
}

func databaseCommand(args []string) error {
	if len(args) != 0 && args[0] == "backup-now" {
		return backupNowCommand(args[1:], os.Stdout)
	}
	if len(args) != 0 && args[0] == "restore-backup" {
		return restoreBackupCommand(args[1:], os.Stdin, os.Stdout)
	}
	if len(args) != 0 && args[0] == "restore-staged" {
		return restoreStagedCommand(args[1:])
	}
	if len(args) == 0 || (args[0] != "verify" && args[0] != "migrate-copy" && args[0] != "migrate-protected") {
		return errors.New("usage: 404-probe-server database <verify|migrate-copy|migrate-protected> --db path | database restore-backup --help")
	}
	mode := args[0]
	flags := flag.NewFlagSet("database "+mode, flag.ContinueOnError)
	dbPath := flags.String("db", "", "SQLite database path")
	timeout := flags.Duration("timeout", 0, "time limit of the command (default: 1 second per MiB of database and WAL, at least 10 minutes, at most 2 hours)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*dbPath) == "" {
		return errors.New("usage: 404-probe-server database <verify|migrate-copy|migrate-protected> --db path [--timeout duration]")
	}
	limit, err := databaseTimeout(*dbPath, *timeout)
	if err != nil {
		return fmt.Errorf("database %s: %w", mode, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	var result storage.DatabaseVerification
	if mode == "verify" {
		result, err = storage.VerifyReadOnly(ctx, *dbPath)
	} else if mode == "migrate-copy" {
		result, err = storage.MigrateCopy(ctx, *dbPath)
	} else {
		result, err = storage.MigrateProtected(ctx, *dbPath)
	}
	if err != nil {
		return fmt.Errorf("database %s: %w", mode, err)
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

// The integrity check reads the whole database, so its time grows with the file: about 14 ms per MiB with
// the bundled SQLite on a fast disk, several times that on a small VPS with a cold cache. A fixed limit made
// the upgrade of a larger production database fail in its pre-check.
const (
	databaseTimeoutFloor   = 10 * time.Minute
	databaseTimeoutCeiling = 2 * time.Hour
	databaseTimeoutPerMiB  = time.Second
)

// databaseTimeoutForSize is 1 second per MiB of database plus WAL (a partial MiB counts as a whole one), at
// least 10 minutes and at most 2 hours.
func databaseTimeoutForSize(bytes int64) time.Duration {
	if bytes < 0 {
		bytes = 0
	}
	mebibytes := bytes / (1 << 20)
	if bytes%(1<<20) != 0 {
		mebibytes++
	}
	if mebibytes >= int64(databaseTimeoutCeiling/databaseTimeoutPerMiB) {
		return databaseTimeoutCeiling
	}
	limit := time.Duration(mebibytes) * databaseTimeoutPerMiB
	if limit < databaseTimeoutFloor {
		return databaseTimeoutFloor
	}
	return limit
}

// databaseFilesSize is the size of the database file and its WAL; a file that does not exist counts as empty.
func databaseFilesSize(path string) (int64, error) {
	var total int64
	for _, name := range []string{path, path + "-wal"} {
		info, err := os.Stat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total, nil
}

// databaseTimeout is the explicit --timeout when one is given, otherwise the size based default.
func databaseTimeout(path string, explicit time.Duration) (time.Duration, error) {
	if explicit < 0 {
		return 0, errors.New("--timeout must be positive")
	}
	if explicit > 0 {
		return explicit, nil
	}
	size, err := databaseFilesSize(path)
	if err != nil {
		return 0, err
	}
	return databaseTimeoutForSize(size), nil
}

func releaseCommand(args []string) error {
	if len(args) == 0 || args[0] != "verify" {
		return errors.New("usage: 404-probe-server release verify --version vX.Y.Z --metadata path --checksums path --asset path")
	}
	flags := flag.NewFlagSet("release verify", flag.ContinueOnError)
	target := flags.String("version", "", "canonical target release")
	metadataPath := flags.String("metadata", "", "release metadata path")
	checksumsPath := flags.String("checksums", "", "checksum manifest path")
	assetPath := flags.String("asset", "", "release asset path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || !buildinfo.IsReleaseVersion(*target) || *metadataPath == "" || *checksumsPath == "" || *assetPath == "" {
		return errors.New("usage: 404-probe-server release verify --version vX.Y.Z --metadata path --checksums path --asset path")
	}
	result, err := verifyReleaseAsset(*target, *metadataPath, *checksumsPath, *assetPath, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

type releaseVerification struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	SHA256  string `json:"sha256"`
}

func verifyReleaseAsset(target, metadataPath, checksumsPath, assetPath, goos, goarch string) (releaseVerification, error) {
	metadataBytes, err := os.ReadFile(metadataPath)
	if err != nil {
		return releaseVerification{}, err
	}
	document, err := releasemetadata.Decode(metadataBytes)
	if err != nil {
		return releaseVerification{}, err
	}
	name := filepath.Base(assetPath)
	selected, err := releasemetadata.Select(document, target, name, goos, goarch)
	if err != nil {
		return releaseVerification{}, err
	}
	assetBytes, err := os.ReadFile(assetPath)
	if err != nil {
		return releaseVerification{}, err
	}
	digestBytes := sha256.Sum256(assetBytes)
	digest := hex.EncodeToString(digestBytes[:])
	if digest != selected.SHA256 {
		return releaseVerification{}, errors.New("release metadata asset checksum mismatch")
	}
	manifest, err := os.ReadFile(checksumsPath)
	if err != nil {
		return releaseVerification{}, err
	}
	matchCount := 0
	for _, line := range strings.Split(strings.TrimSuffix(string(manifest), "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || len(fields[0]) != 64 {
			return releaseVerification{}, errors.New("checksum manifest is malformed")
		}
		decoded, decodeErr := hex.DecodeString(fields[0])
		if decodeErr != nil || hex.EncodeToString(decoded) != fields[0] {
			return releaseVerification{}, errors.New("checksum manifest digest is invalid")
		}
		if fields[1] == name {
			matchCount++
			if fields[0] != digest {
				return releaseVerification{}, errors.New("checksum manifest asset mismatch")
			}
		}
	}
	if matchCount != 1 {
		return releaseVerification{}, errors.New("checksum manifest must contain the asset exactly once")
	}
	return releaseVerification{Version: document.Version, Commit: document.Commit, SHA256: digest}, nil
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", ":8080", "listen address")
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	offline := flags.Duration("offline-timeout", 30*time.Second, "offline threshold")
	controlTokenFile := flags.String("control-token-file", "", "path to the control API token file")
	webPasswordHashFile := flags.String("web-password-hash-file", "", "path to the Web administrator Argon2id password hash file")
	webPublicOrigin := flags.String("web-public-origin", "", "public Web origin, normally HTTPS")
	webAllowInsecureHTTP := flags.Bool("web-allow-insecure-http", false, "allow Web login over plain HTTP only at a loopback public origin")
	haConfigPath := flags.String("ha-config", "", "path to primary HA configuration")
	panelConfigPath := flags.String("panel-config", "", "path to the nearby panel configuration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var appOptions []appserver.Option
	if *controlTokenFile != "" {
		hash, err := loadControlTokenHash(*controlTokenFile)
		if err != nil {
			return err
		}
		appOptions = append(appOptions, appserver.WithControlTokenHash(hash))
	}
	webConfigured := *webPasswordHashFile != "" || *webPublicOrigin != ""
	if (*webPasswordHashFile == "") != (*webPublicOrigin == "") {
		return errors.New("web-password-hash-file and web-public-origin must be configured together")
	}
	if *webAllowInsecureHTTP && !webConfigured {
		return errors.New("web-allow-insecure-http requires Web authentication configuration")
	}
	// The nearby panel's unit drop-in names the file here, so that it need not
	// repeat ExecStart.
	if *panelConfigPath == "" {
		*panelConfigPath = os.Getenv("PROBE_404_PANEL_CONFIG")
	}
	if *panelConfigPath != "" {
		// Without it there is no nearby access; Agents and HA go on as they are.
		panelConfig, err := panelproto.Load(*panelConfigPath)
		if err == nil && !webConfigured {
			err = errors.New("it needs Web authentication to be configured")
		}
		if err != nil {
			slog.Warn("nearby panel is off: its configuration cannot be used", "error", err)
		} else {
			appOptions = append(appOptions, appserver.WithPanel(panelConfig))
		}
	}
	if webConfigured {
		if _, err := readWebPasswordFile(*webPasswordHashFile); err != nil {
			return err
		}
	}
	// A HA Server answers SIGTERM from the start, to give up its lease in order.
	// A single one keeps the default until the database is open and migrated.
	ctx, stop := context.Background(), context.CancelFunc(func() {})
	if *haConfigPath != "" {
		ctx, stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	var config ha.Config
	var authority *ha.Authority
	if *haConfigPath != "" {
		var err error
		config, err = ha.LoadConfig(*haConfigPath)
		if err != nil {
			return err
		}
		authority, err = ha.StartAuthority(ctx, config, *dbPath, ha.RuntimeDirectory, buildinfo.Current().Version, storage.SupportedSchemaVersion())
		if err != nil {
			return err
		}
		defer authority.Close()
		config.Term = authority.Lease().Term
		appOptions = append(appOptions, appserver.WithHAAuthority(authority))
	}
	store, err := openStoreMode(*dbPath, *haConfigPath != "")
	if err != nil {
		return err
	}
	defer store.Close()
	if authority != nil {
		if err := authority.WatchDatabase(ctx, store.LatestAgentReport); err != nil {
			return err
		}
		defer authority.SaveAgentSeen() // runs before the database closes
	}
	var configPaths map[string]string
	if dir := store.StateDirectory(); dir != "" && (webConfigured || *haConfigPath != "") {
		configPaths = map[string]string{
			backup.ControlTokenName: *controlTokenFile,
			backup.PasswordHashName: *webPasswordHashFile,
			backup.UpdateCheckName:  filepath.Join(dir, backup.UpdateCheckName),
		}
		envDir := filepath.Dir(*webPasswordHashFile)
		if *webPasswordHashFile == "" && *haConfigPath != "" {
			envDir = filepath.Dir(*haConfigPath)
		}
		envPath := filepath.Join(envDir, backup.EnvironmentName)
		if _, err := os.Lstat(envPath); !errors.Is(err, os.ErrNotExist) || filepath.Dir(envPath) == "/etc/404-probe" {
			configPaths[backup.EnvironmentName] = envPath
		}
	}
	if webConfigured {
		passwordFile, err := reconcileWebPasswordFile(context.Background(), store, *webPasswordHashFile, time.Now())
		if err != nil {
			return err
		}
		appOptions = append(appOptions, appserver.WithWebAuthentication(appserver.WebAuthenticationConfig{
			PasswordHash: passwordFile.PasswordHash, PublicOrigin: *webPublicOrigin, AllowInsecureHTTP: *webAllowInsecureHTTP,
			PasswordFileSHA256: passwordFile.FileSHA256,
		}))
		if dir := store.StateDirectory(); dir != "" {
			manager, err := backup.NewManager(context.Background(), store, configPaths, slog.Default())
			if err != nil {
				slog.Warn("offsite backup settings unavailable")
			} else {
				if *haConfigPath == "" && filepath.Clean(*dbPath) == installedDatabase {
					manager.EnableInstalledRestore()
				}
				appOptions = append(appOptions, appserver.WithOffsiteBackup(manager))
			}
		}
	}
	if *haConfigPath != "" {
		primary, err := ha.StartPrimary(ctx, config, store, buildinfo.Current().Version, configPaths, slog.Default(), authority)
		if err != nil {
			return err
		}
		defer func() {
			if err := primary.Close(); err != nil {
				slog.Warn("HA final WAL capture failed", "error", err)
			}
		}()
		appOptions = append(appOptions, appserver.WithHAStatus(primary.Status))
		authority.SetSyncStatus(primary.Status)
		if err := authority.ListenSettings(ctx); err != nil {
			return err
		}
		go authority.RunHandoffs(ctx, primary, func(ctx context.Context) error { return ha.StopTunnel(ctx, ha.RuntimeDirectory) })
	}
	app, err := appserver.NewApp(store, *offline, slog.Default(), appOptions...)
	if err != nil {
		return err
	}
	if err := app.StartPresenceTracking(ctx); err != nil {
		slog.Error("record Server start", "error", err)
	}
	httpServer := &http.Server{Addr: *listen, Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	cleanupDone := make(chan struct{})
	schedulerDone := make(chan struct{})
	backupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		app.CleanupLoop()
	}()
	go func() {
		defer close(schedulerDone)
		app.SchedulerLoop()
	}()
	go func() {
		defer close(backupDone)
		app.BackupLoop()
	}()
	defer func() {
		app.Shutdown()
		<-cleanupDone
		<-schedulerDone
		<-backupDone
	}()
	errCh := make(chan error, 1)
	if authority == nil {
		ctx, stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	var fenced <-chan struct{}
	if authority != nil {
		fenced = authority.Done()
		httpServer.Handler = authority.Gate(httpServer.Handler)
		listener, err := net.Listen("tcp", *listen)
		if err != nil {
			return err
		}
		defer listener.Close()
		if err := authority.MarkServing(); err != nil {
			return err
		}
		if err := ha.NotifySystemd("READY=1"); err != nil {
			return err
		}
		go func() { errCh <- httpServer.Serve(listener) }()
	} else {
		go func() { errCh <- httpServer.ListenAndServe() }()
	}
	slog.Info("server listening", "address", *listen, "database", *dbPath)
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		finishPresenceOnContextDone(authority, app.FinishPresenceTracking)
		app.Shutdown()
		return shutdownHTTPServer(httpServer, 10*time.Second)
	case <-fenced:
		_ = time.AfterFunc(10*time.Second, func() { os.Exit(ha.ExitFenced) })
		_ = authority.PauseServing()
		app.Shutdown()
		_ = shutdownHTTPServer(httpServer, 9*time.Second)
		stop()
		return ha.ErrFenced
	}
}

type httpShutdownController interface {
	Shutdown(context.Context) error
	Close() error
}

type shutdownAuthority interface {
	Serving() bool
	Valid() bool
	PauseServing() error
}

func finishPresenceOnContextDone(authority shutdownAuthority, finish func()) {
	if authority == nil {
		finish()
		return
	}
	wasServing := authority.Serving()
	_ = authority.PauseServing()
	if wasServing && authority.Valid() {
		finish()
	}
}

func shutdownHTTPServer(server httpShutdownController, timeout time.Duration) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		shutdownErr := fmt.Errorf("graceful HTTP shutdown failed: %w", err)
		if closeErr := server.Close(); closeErr != nil {
			return errors.Join(shutdownErr, fmt.Errorf("force-closing HTTP connections failed: %w", closeErr))
		}
		return fmt.Errorf("graceful HTTP shutdown failed; active connections were force-closed: %w", err)
	}
	return nil
}

func agentCommand(args []string) error {
	if len(args) == 0 {
		return usageError()
	}
	sub := args[0]
	flags := flag.NewFlagSet("agent "+sub, flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	positional := args[1:]
	var value string
	if len(positional) > 0 && !startsFlag(positional[0]) {
		value = positional[0]
		positional = positional[1:]
	}
	if err := flags.Parse(positional); err != nil {
		return err
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx := context.Background()
	switch sub {
	case "add":
		if value == "" {
			return errors.New("agent name is required")
		}
		id, err := auth.NewID()
		if err != nil {
			return err
		}
		plain, hash, err := auth.NewToken()
		if err != nil {
			return err
		}
		if err = store.AddAgent(ctx, id, value, hash, time.Now()); err != nil {
			return err
		}
		fmt.Printf("Agent ID: %s\nToken: %s\n\nSave this token now; the server stores only its SHA-256 hash.\n", id, plain)
		return nil
	case "local-id":
		id, err := store.RegisteredServerLocalAgent(ctx)
		if err == nil {
			_, err = fmt.Fprintln(os.Stdout, id)
		}
		return err
	case "register-local":
		if value != "" || flags.NArg() != 0 {
			return errors.New("usage: 404-probe-server agent register-local --db path")
		}
		id, err := auth.NewID()
		if err != nil {
			return err
		}
		plain, hash, err := auth.NewToken()
		if err != nil {
			return err
		}
		id, epoch, err := store.RegisterServerLocalAgent(ctx, id, "Server", hash, time.Now())
		if err != nil {
			return err
		}
		_, err = fmt.Printf("PROBE_404_AGENT_ID=%s\nPROBE_404_TOKEN=%s\nPROBE_404_LOCAL_AGENT_EPOCH_FLOOR=%d\n", id, plain, epoch)
		return err
	case "enroll-token":
		// A one-click registration token (what the panel's install command carries), for test machines:
		// the installer's oneclick-token command stores it in a root-only file instead of printing it.
		return agentEnrollToken(ctx, store, value, time.Now(), os.Stdout)
	case "list":
		agents, err := store.ListAgents(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tREVOKED\tCREATED")
		for _, a := range agents {
			fmt.Fprintf(w, "%s\t%s\t%t\t%s\n", a.ID, a.Name, a.Revoked, time.UnixMilli(a.CreatedAt).Format(time.RFC3339))
		}
		return w.Flush()
	case "revoke":
		if value == "" {
			return errors.New("agent ID is required")
		}
		changed, err := store.RevokeAgent(ctx, value, time.Now())
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("agent not found or already revoked")
		}
		fmt.Printf("Revoked agent %s\n", value)
		return nil
	default:
		return usageError()
	}
}

func probeCommand(args []string) error {
	return runProbeCommand(args, time.Now, auth.NewID, os.Stdout)
}

func runProbeCommand(args []string, now func() time.Time, newID func() (string, error), output io.Writer) error {
	if len(args) == 0 {
		return usageError()
	}
	switch args[0] {
	case "run":
		return runProbeCreate(args[1:], now, newID, output)
	case "get":
		return runProbeGet(args[1:], now, output)
	case "list":
		return runProbeList(args[1:], now, output)
	default:
		return usageError()
	}
}

func runProbeCreate(args []string, now func() time.Time, newID func() (string, error), output io.Writer) error {
	flags := flag.NewFlagSet("probe run", flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	agentID := flags.String("agent-id", "", "target agent ID")
	probeTypeValue := flags.String("type", "", "probe type")
	timeout := flags.Duration("timeout", 5*time.Second, "probe timeout")
	expiresIn := flags.Duration("expires-in", 5*time.Minute, "job lifetime")
	target := flags.String("target", "", "ICMP target")
	count := flags.Int("count", 4, "ICMP packet count")
	host := flags.String("host", "", "TCP host")
	port := flags.Int("port", 0, "TCP port")
	urlValue := flags.String("url", "", "HTTP URL")
	method := flags.String("method", "GET", "HTTP method")
	expectedStatus := flags.Int("expected-status", 0, "optional expected HTTP status")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("probe run does not accept positional arguments")
	}
	probeType := protocol.ProbeType(*probeTypeValue)
	if err := probeType.Validate(); err != nil {
		return err
	}
	if !validCLIHexID(*agentID) {
		return errors.New("agent-id must be 32 lowercase hexadecimal characters")
	}
	setFlags := make(map[string]bool)
	flags.Visit(func(value *flag.Flag) { setFlags[value.Name] = true })
	allowed := map[string]bool{"db": true, "agent-id": true, "type": true, "timeout": true, "expires-in": true}
	var config protocol.ProbeConfig
	switch probeType {
	case protocol.ProbeTypeICMPPing:
		allowed["target"], allowed["count"] = true, true
		config.ICMPPing = &protocol.ICMPPingConfig{Target: *target, Count: *count}
	case protocol.ProbeTypeTCPConnect:
		allowed["host"], allowed["port"] = true, true
		config.TCPConnect = &protocol.TCPConnectConfig{Host: *host, Port: *port}
	case protocol.ProbeTypeHTTP:
		allowed["url"], allowed["method"], allowed["expected-status"] = true, true, true
		var expected *int
		if setFlags["expected-status"] {
			expected = expectedStatus
		}
		config.HTTP = &protocol.HTTPConfig{URL: *urlValue, Method: *method, ExpectedStatus: expected}
	}
	for name := range setFlags {
		if !allowed[name] {
			return fmt.Errorf("flag --%s is not valid for probe type %s", name, probeType)
		}
	}
	if err := config.Validate(probeType); err != nil {
		return err
	}
	timeoutMillis := timeout.Milliseconds()
	lifetimeMillis := expiresIn.Milliseconds()
	if *timeout <= 0 || time.Duration(timeoutMillis)*time.Millisecond != *timeout ||
		timeoutMillis < protocol.MinProbeTimeoutMS || timeoutMillis > protocol.MaxProbeTimeoutMS {
		return fmt.Errorf("timeout must be between %dms and %dms in whole milliseconds", protocol.MinProbeTimeoutMS, protocol.MaxProbeTimeoutMS)
	}
	if *expiresIn < time.Minute || *expiresIn > 24*time.Hour || time.Duration(lifetimeMillis)*time.Millisecond != *expiresIn {
		return errors.New("expires-in must be between 1m and 24h in whole milliseconds")
	}
	at := now()
	nowMillis := at.UnixMilli()
	if nowMillis <= 0 || lifetimeMillis > math.MaxInt64-nowMillis {
		return errors.New("job time is outside the supported range")
	}
	jobID, err := newID()
	if err != nil {
		return err
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	_, _, err = store.CreateOneShotJobIdempotent(context.Background(), storage.CreateOneShotJobParams{
		ID: jobID, AgentID: *agentID, ProbeType: probeType, Config: config, TimeoutMS: int(timeoutMillis),
		CreatedAt: nowMillis, NotBefore: nowMillis, ExpiresAt: nowMillis + lifetimeMillis,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Job ID: %s\n", jobID)
	return err
}

func runProbeGet(args []string, now func() time.Time, output io.Writer) error {
	if len(args) == 0 || startsFlag(args[0]) || !validCLIJobID(args[0]) {
		return errors.New("job ID must be 32 or 64 lowercase hexadecimal characters")
	}
	jobID := args[0]
	flags := flag.NewFlagSet("probe get", flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("probe get accepts exactly one job ID")
	}
	at := now()
	if at.UnixMilli() <= 0 {
		return errors.New("snapshot time is outside the supported range")
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	job, result, err := store.GetProbeJobSnapshot(context.Background(), jobID, at)
	if err != nil {
		return err
	}
	return writeProbeSnapshot(output, job, result)
}

func runProbeList(args []string, now func() time.Time, output io.Writer) error {
	flags := flag.NewFlagSet("probe list", flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	agentID := flags.String("agent-id", "", "Agent ID")
	limit := flags.Int("limit", 20, "maximum jobs to return")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("probe list does not accept positional arguments")
	}
	if !validCLIHexID(*agentID) {
		return errors.New("agent-id must be 32 lowercase hexadecimal characters")
	}
	if *limit <= 0 || *limit > storage.MaxProbeJobListLimit {
		return fmt.Errorf("limit must be between 1 and %d", storage.MaxProbeJobListLimit)
	}
	at := now()
	if at.UnixMilli() <= 0 {
		return errors.New("snapshot time is outside the supported range")
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	records, err := store.ListProbeJobs(context.Background(), *agentID, at, *limit)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tTYPE\tSTATUS\tATTEMPT\tCREATED\tSCHEDULE"); err != nil {
		return err
	}
	for _, record := range records {
		scheduleID := "-"
		if record.ScheduleID != "" {
			scheduleID = record.ScheduleID
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", record.ID, record.ProbeType, record.Status,
			record.Attempt, formatCLIUnixMilli(record.CreatedAt), scheduleID); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeProbeSnapshot(output io.Writer, job storage.ProbeJobRecord, result *storage.ProbeResultRecord) error {
	switch job.Status {
	case storage.JobStatusQueued, storage.JobStatusExpired:
	case storage.JobStatusLeased:
		if job.LeasedAt <= 0 || job.LeaseUntil <= job.LeasedAt {
			return fmt.Errorf("%w: leased job has invalid lease timestamps", storage.ErrCorruptProbeData)
		}
	case storage.JobStatusFinished:
		if job.FinishedAt <= 0 || result == nil || result.ReceivedAt != job.FinishedAt {
			return fmt.Errorf("%w: finished job is missing result data", storage.ErrCorruptProbeData)
		}
	default:
		return fmt.Errorf("%w: invalid job status", storage.ErrCorruptProbeData)
	}
	if job.Status != storage.JobStatusFinished && result != nil {
		return fmt.Errorf("%w: unfinished job has result data", storage.ErrCorruptProbeData)
	}
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	write := func(label, value string) error {
		_, err := fmt.Fprintf(w, "%s\t%s\n", label, value)
		return err
	}
	fields := [][2]string{
		{"JOB ID", job.ID},
		{"AGENT ID", job.AgentID},
		{"TYPE", string(job.ProbeType)},
		{"STATUS", string(job.Status)},
		{"ATTEMPT", fmt.Sprint(job.Attempt)},
		{"TIMEOUT", fmt.Sprintf("%dms", job.TimeoutMS)},
		{"CREATED", formatCLIUnixMilli(job.CreatedAt)},
		{"NOT BEFORE", formatCLIUnixMilli(job.NotBefore)},
		{"EXPIRES", formatCLIUnixMilli(job.ExpiresAt)},
	}
	if job.ScheduleID != "" {
		fields = append(fields, [2]string{"SCHEDULE ID", job.ScheduleID}, [2]string{"SCHEDULED FOR", formatCLIUnixMilli(job.ScheduledFor)})
	}
	if job.Status == storage.JobStatusLeased {
		fields = append(fields, [2]string{"LEASED AT", formatCLIUnixMilli(job.LeasedAt)}, [2]string{"LEASE UNTIL", formatCLIUnixMilli(job.LeaseUntil)})
	}
	if job.Status == storage.JobStatusFinished && result != nil {
		value := result.Result
		fields = append(fields,
			[2]string{"FINISHED", formatCLIUnixMilli(job.FinishedAt)},
			[2]string{"RESULT RECEIVED", formatCLIUnixMilli(result.ReceivedAt)},
			[2]string{"RESULT STARTED", formatCLIUnixMilli(value.StartedAt)},
			[2]string{"RESULT FINISHED", formatCLIUnixMilli(value.FinishedAt)},
			[2]string{"DURATION", fmt.Sprintf("%gms", value.DurationMS)},
			[2]string{"SUCCESS", fmt.Sprint(value.Success)},
		)
		if value.ResolvedIP != "" {
			fields = append(fields, [2]string{"RESOLVED IP", value.ResolvedIP})
		}
		if value.ErrorCategory != "" {
			fields = append(fields, [2]string{"ERROR CATEGORY", value.ErrorCategory})
		}
		switch job.ProbeType {
		case protocol.ProbeTypeICMPPing:
			measurement := value.Result.ICMPPing
			fields = append(fields,
				[2]string{"PACKETS", fmt.Sprintf("%d/%d", measurement.Received, measurement.Sent)},
				[2]string{"PACKET LOSS", fmt.Sprintf("%g%%", measurement.PacketLossPercent)},
				[2]string{"LATENCY AVG", fmt.Sprintf("%gms", measurement.LatencyAvgMS)},
			)
		case protocol.ProbeTypeTCPConnect:
			fields = append(fields, [2]string{"CONNECT", fmt.Sprintf("%gms", value.Result.TCPConnect.ConnectMS)})
		case protocol.ProbeTypeHTTP:
			fields = append(fields,
				[2]string{"HTTP STATUS", fmt.Sprint(value.Result.HTTP.StatusCode)},
				[2]string{"HTTP TOTAL", fmt.Sprintf("%gms", value.Result.HTTP.TotalMS)},
			)
		}
	}
	for _, field := range fields {
		if err := write(field[0], field[1]); err != nil {
			return err
		}
	}
	return w.Flush()
}

func formatCLIUnixMilli(value int64) string {
	return time.UnixMilli(value).UTC().Format(time.RFC3339Nano)
}

func validCLIJobID(value string) bool {
	return (len(value) == 32 || len(value) == 64) && validCLILowerHex(value)
}

func validCLIHexID(value string) bool {
	return len(value) == 32 && validCLILowerHex(value)
}

func validCLILowerHex(value string) bool {
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func scheduleCommand(args []string) error {
	return runScheduleCommand(args, time.Now, auth.NewID, os.Stdout)
}

func runScheduleCommand(args []string, now func() time.Time, newID func() (string, error), output io.Writer) error {
	if len(args) == 0 {
		return usageError()
	}
	switch args[0] {
	case "add":
		return runScheduleAdd(args[1:], now, newID, output)
	case "list":
		return runScheduleList(args[1:], output)
	case "enable", "disable", "delete":
		return runScheduleMutation(args[0], args[1:], now, output)
	default:
		return usageError()
	}
}

func runScheduleList(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("schedule list", flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	agentID := flags.String("agent-id", "", "Agent ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("schedule list does not accept positional arguments")
	}
	if !validCLIHexID(*agentID) {
		return errors.New("agent-id must be 32 lowercase hexadecimal characters")
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	records, err := store.ListProbeSchedules(context.Background(), *agentID)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tNAME\tTYPE\tENABLED\tINTERVAL\tNEXT RUN"); err != nil {
		return err
	}
	for _, record := range records {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%ds\t%s\n", record.ID, record.Name, record.ProbeType,
			record.Enabled, record.IntervalSeconds, time.UnixMilli(record.NextRunAt).UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return w.Flush()
}

func runScheduleAdd(args []string, now func() time.Time, newID func() (string, error), output io.Writer) error {
	flags := flag.NewFlagSet("schedule add", flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	agentID := flags.String("agent-id", "", "Agent ID")
	name := flags.String("name", "", "schedule name")
	probeTypeValue := flags.String("type", "", "probe type")
	timeout := flags.Duration("timeout", 5*time.Second, "probe timeout")
	interval := flags.Duration("interval", time.Minute, "fixed interval")
	enabled := flags.Bool("enabled", true, "enable schedule")
	target := flags.String("target", "", "ICMP target")
	count := flags.Int("count", 4, "ICMP packet count")
	host := flags.String("host", "", "TCP host")
	port := flags.Int("port", 0, "TCP port")
	urlValue := flags.String("url", "", "HTTP URL")
	method := flags.String("method", "GET", "HTTP method")
	expectedStatus := flags.Int("expected-status", 0, "optional expected HTTP status")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("schedule add does not accept positional arguments")
	}
	probeType := protocol.ProbeType(*probeTypeValue)
	if err := probeType.Validate(); err != nil {
		return err
	}
	if !validCLIHexID(*agentID) {
		return errors.New("agent-id must be 32 lowercase hexadecimal characters")
	}
	setFlags := make(map[string]bool)
	flags.Visit(func(value *flag.Flag) { setFlags[value.Name] = true })
	allowed := map[string]bool{"db": true, "agent-id": true, "name": true, "type": true, "timeout": true, "interval": true, "enabled": true}
	var config protocol.ProbeConfig
	switch probeType {
	case protocol.ProbeTypeICMPPing:
		allowed["target"], allowed["count"] = true, true
		config.ICMPPing = &protocol.ICMPPingConfig{Target: *target, Count: *count}
	case protocol.ProbeTypeTCPConnect:
		allowed["host"], allowed["port"] = true, true
		config.TCPConnect = &protocol.TCPConnectConfig{Host: *host, Port: *port}
	case protocol.ProbeTypeHTTP:
		allowed["url"], allowed["method"], allowed["expected-status"] = true, true, true
		var expected *int
		if setFlags["expected-status"] {
			expected = expectedStatus
		}
		config.HTTP = &protocol.HTTPConfig{URL: *urlValue, Method: *method, ExpectedStatus: expected}
	}
	for flagName := range setFlags {
		if !allowed[flagName] {
			return fmt.Errorf("flag --%s is not valid for probe type %s", flagName, probeType)
		}
	}
	if err := config.Validate(probeType); err != nil {
		return err
	}
	timeoutMillis := timeout.Milliseconds()
	intervalSeconds := int64(*interval / time.Second)
	if *timeout <= 0 || time.Duration(timeoutMillis)*time.Millisecond != *timeout || timeoutMillis < protocol.MinProbeTimeoutMS || timeoutMillis > protocol.MaxProbeTimeoutMS {
		return fmt.Errorf("timeout must be between %dms and %dms in whole milliseconds", protocol.MinProbeTimeoutMS, protocol.MaxProbeTimeoutMS)
	}
	if *interval < 30*time.Second || *interval > 7*24*time.Hour || time.Duration(intervalSeconds)*time.Second != *interval {
		return errors.New("interval must be between 30s and 168h in whole seconds")
	}
	at := now().UnixMilli()
	if at <= 0 {
		return errors.New("schedule time is outside the supported range")
	}
	scheduleID, err := newID()
	if err != nil {
		return err
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	_, _, err = store.PutProbeSchedule(context.Background(), storage.PutScheduleParams{
		ID: scheduleID, AgentID: *agentID, Name: *name, ProbeType: probeType, Config: config,
		TimeoutMS: int(timeoutMillis), IntervalSeconds: int(intervalSeconds), Enabled: *enabled, Now: at,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Schedule ID: %s\n", scheduleID)
	return err
}

func runScheduleMutation(command string, args []string, now func() time.Time, output io.Writer) error {
	if len(args) == 0 || startsFlag(args[0]) || !validCLIHexID(args[0]) {
		return errors.New("schedule ID must be 32 lowercase hexadecimal characters")
	}
	scheduleID := args[0]
	flags := flag.NewFlagSet("schedule "+command, flag.ContinueOnError)
	dbPath := flags.String("db", "404-probe.db", "SQLite database path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("schedule %s accepts exactly one schedule ID", command)
	}
	var at int64
	if command != "delete" {
		at = now().UnixMilli()
		if at <= 0 {
			return errors.New("schedule time is outside the supported range")
		}
	}
	store, err := openStore(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if command == "delete" {
		if err := store.DeleteProbeSchedule(context.Background(), scheduleID); err != nil {
			return err
		}
		_, err = fmt.Fprintf(output, "Deleted schedule %s\n", scheduleID)
		return err
	}
	record, err := store.GetProbeSchedule(context.Background(), scheduleID)
	if err != nil {
		return err
	}
	enabled := command == "enable"
	_, _, err = store.PutProbeSchedule(context.Background(), storage.PutScheduleParams{
		ID: record.ID, AgentID: record.AgentID, Name: record.Name, ProbeType: record.ProbeType, Config: record.Config,
		TimeoutMS: record.TimeoutMS, IntervalSeconds: record.IntervalSeconds, Enabled: enabled, Now: at,
	})
	if err != nil {
		return err
	}
	verb := "Disabled"
	if enabled {
		verb = "Enabled"
	}
	_, err = fmt.Fprintf(output, "%s schedule %s\n", verb, scheduleID)
	return err
}

func startsFlag(value string) bool { return len(value) > 0 && value[0] == '-' }

func webCommand(args []string) error {
	if len(args) != 1 || args[0] != "password-hash" {
		return usageError()
	}
	return webPasswordHash(os.Stdin, os.Stdout, os.Stderr, term.IsTerminal(int(os.Stdin.Fd())))
}

// webPasswordHash prints the Argon2id hash of a new Web password. On a terminal it asks twice
// without echo; otherwise it reads one line from stdin (the installer pipes a generated password
// in so it never appears in an argument list or the environment).
func webPasswordHash(stdin *os.File, stdout, stderr io.Writer, terminal bool) error {
	var password []byte
	if terminal {
		fmt.Fprint(stderr, "Password: ")
		first, err := term.ReadPassword(int(stdin.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			return errors.New("read password")
		}
		if err := auth.ValidateNewWebPassword(first, first, nil); err != nil {
			return err
		}
		fmt.Fprint(stderr, "Confirm password: ")
		confirmation, err := term.ReadPassword(int(stdin.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			return errors.New("read password confirmation")
		}
		if err := auth.ValidateNewWebPassword(first, confirmation, nil); err != nil {
			return err
		}
		password = first
	} else {
		line, err := io.ReadAll(io.LimitReader(stdin, auth.WebPasswordMaxBytes+3))
		if err != nil {
			return errors.New("read password")
		}
		password = line
		if bytes.HasSuffix(password, []byte{10}) {
			password = bytes.TrimSuffix(password[:len(password)-1], []byte{13})
		}
		if err := auth.ValidateNewWebPassword(password, password, nil); err != nil {
			return err
		}
	}
	encoded, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, encoded)
	return err
}

func loadControlTokenHash(path string) ([]byte, error) {
	token, err := loadControlToken(path)
	if err != nil {
		return nil, err
	}
	return auth.Hash(token), nil
}

func loadWebPasswordHash(path string) (string, error) {
	file, err := readWebPasswordFile(path)
	return file.PasswordHash, err
}

func readWebPasswordFile(path string) (storage.WebCredential, error) {
	var result storage.WebCredential
	file, err := os.Open(path)
	if err != nil {
		return result, fmt.Errorf("open Web password hash file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return result, fmt.Errorf("inspect Web password hash file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return result, errors.New("Web password hash file must be a regular file")
	}
	if info.Size() > 1024 {
		return result, errors.New("Web password hash file is too large")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return result, errors.New("Web password hash file permissions must not allow group or other access")
	}
	content, err := io.ReadAll(io.LimitReader(file, 1025))
	if err != nil {
		return result, errors.New("read Web password hash file")
	}
	if len(content) > 1024 {
		return result, errors.New("Web password hash file is too large")
	}
	encoded := string(content)
	if strings.HasSuffix(encoded, "\r\n") {
		encoded = strings.TrimSuffix(encoded, "\r\n")
	} else if strings.HasSuffix(encoded, "\n") {
		encoded = strings.TrimSuffix(encoded, "\n")
	}
	if err := auth.ParsePasswordHash(encoded); err != nil {
		return result, errors.New("Web password hash file contains an invalid password hash")
	}
	digest := sha256.Sum256(content)
	return storage.WebCredential{PasswordHash: encoded, FileSHA256: hex.EncodeToString(digest[:])}, nil
}

func loadControlToken(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open control token file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("inspect control token file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("control token file must be a regular file")
	}
	if info.Size() > 1024 {
		return "", errors.New("control token file is too large")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("control token file permissions must not allow group or other access")
	}
	content, err := io.ReadAll(io.LimitReader(file, 1025))
	if err != nil {
		return "", errors.New("read control token file")
	}
	if len(content) > 1024 {
		return "", errors.New("control token file is too large")
	}
	token := string(content)
	if strings.HasSuffix(token, "\r\n") {
		token = strings.TrimSuffix(token, "\r\n")
	} else if strings.HasSuffix(token, "\n") {
		token = strings.TrimSuffix(token, "\n")
	}
	if len(token) != 43 || strings.ContainsAny(token, "\r\n\t ") {
		return "", errors.New("control token file contains an invalid token")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != token {
		return "", errors.New("control token file contains an invalid token")
	}
	return token, nil
}

func openStore(path string) (*storage.Store, error) {
	return openStoreMode(path, false)
}

func openStoreMode(path string, haEnabled bool) (*storage.Store, error) {
	if path != ":memory:" {
		dir := filepath.Dir(path)
		if dir != "." {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
		}
	}
	open := storage.Open
	if haEnabled {
		open = storage.OpenHA
	}
	store, err := open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	if path != ":memory:" {
		if haEnabled {
			// A redundant chmod updates ctime on Linux. Preserve the journal's
			// database identity witness when restarting an already private DB.
			if info, err := os.Stat(path); err == nil && info.Mode().Perm() == 0600 {
				return store, nil
			}
		}
		if err := os.Chmod(path, 0600); err != nil {
			store.Close()
			return nil, err
		}
	}
	return store, nil
}

// agentEnrollToken creates a single-use 30-minute registration token bound to name, counted in the same
// limit as the panel's. It prints the token on stdout (the installer captures it and writes a file).
func agentEnrollToken(ctx context.Context, store *storage.Store, name string, now time.Time, output io.Writer) error {
	if name == "" || len(name) > 128 || !utf8.ValidString(name) || strings.TrimSpace(name) != name || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("Agent name must be 1-128 characters without control characters or surrounding spaces")
	}
	id, err := auth.NewID()
	if err != nil {
		return err
	}
	plain, hash, err := auth.NewToken()
	if err != nil {
		return err
	}
	expires, err := store.CreateAgentEnrollmentToken(ctx, id, name, hash, now)
	if errors.Is(err, storage.ErrEnrollmentLimit) {
		return fmt.Errorf("there are already %d unused install commands; use or revoke one, or wait for them to expire", storage.MaxPendingEnrollmentTokens)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Token: %s%cExpires: %s%cEnrollment ID: %s%c", plain, 10, expires.UTC().Format(time.RFC3339), 10, id, 10)
	return err
}
