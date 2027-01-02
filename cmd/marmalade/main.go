package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"modernc.org/sqlite"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/chat"
	"github.com/tmeazell1/marmalade/internal/check"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/telemetry"
	"github.com/tmeazell1/marmalade/internal/tools"
	"github.com/tmeazell1/marmalade/internal/tracing"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runIO(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string) int {
	return runIO(context.Background(), args, os.Stdin, os.Stdout, os.Stderr)
}

type options struct {
	configPath, budgetPath, statePath string
	backupDir, backupRoot             string
	backupRetention                   int
	publicOrigin, basePath            string
	tlsCert, tlsKey                   string
	port                              int

	reconcileID int64
	cost        string
	confirm     bool
	month       string

	jsonOutput bool

	live               bool
	scenario           string
	enableLiveActions  bool
	confirmLiveActions bool
	liveItemID         string
	enableLiveSeries   bool
	confirmLiveSeries  bool
	liveSeriesTVDBID   int
	disableLiveSeries  bool
	resumeSeries       bool
	householdLoopback  bool

	interval, stallAfter     time.Duration
	notify, once, testNotify bool
	metrics                  bool
	healthAddr               string
	metricsAddr              string
	trace                    bool

	addUser, resetUser, disableUser, enableUser, revokeUser string
	listUsers                                               bool
}

var commands = []string{"check", "audit", "chat", "serve", "watch", "budget", "eval", "additions", "users", "backup"}

func parseOptions(command string, args []string, errOut io.Writer) (options, bool) {
	var o options
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	var flagOutput bytes.Buffer
	flags.SetOutput(&flagOutput)
	flags.StringVar(&o.configPath, "config", "", "optional YAML configuration path")
	flags.BoolVar(&o.trace, "trace", false, "write privacy-bounded local trace spans to stderr")
	switch command {
	case "backup":
		flags.StringVar(&o.statePath, "state-db", "", "state database path (default: user configuration directory)")
		flags.StringVar(&o.budgetPath, "budget-db", "", "budget database path (default: user configuration directory)")
		flags.StringVar(&o.backupDir, "output", "", "new private backup directory")
		flags.StringVar(&o.backupRoot, "output-root", "", "private root for timestamped backups")
		flags.IntVar(&o.backupRetention, "retention-days", 30, "delete completed timestamped backups older than this many days (1-3650)")
	case "users":
		flags.StringVar(&o.statePath, "state-db", "", "state database path (default: user configuration directory)")
		flags.StringVar(&o.addUser, "add", "", "add a household account by name")
		flags.StringVar(&o.resetUser, "reset", "", "reset a household account password")
		flags.StringVar(&o.disableUser, "disable", "", "disable a household account")
		flags.StringVar(&o.enableUser, "enable", "", "enable a household account")
		flags.StringVar(&o.revokeUser, "revoke", "", "sign a household account out everywhere")
		flags.BoolVar(&o.listUsers, "list", false, "list household accounts")
	case "eval":
		flags.BoolVar(&o.live, "live", false, "send synthetic scenarios to the configured OpenAI model (costs money)")
		flags.BoolVar(&o.confirm, "confirm", false, "confirm a live run after reviewing its worst-case cost")
		flags.StringVar(&o.scenario, "scenario", "", "run only this scenario ID")
		flags.BoolVar(&o.jsonOutput, "json", false, "write a JSON report")
		flags.StringVar(&o.budgetPath, "budget-db", "", "budget database path (default: user configuration directory)")
	case "additions":
		flags.StringVar(&o.statePath, "state-db", "", "history database path (default: user configuration directory)")
		flags.BoolVar(&o.confirm, "confirm", false, "record what Sonarr lists and unblock series additions")
		flags.BoolVar(&o.disableLiveSeries, "disable", false, "pause series additions, including after restarts")
		flags.BoolVar(&o.resumeSeries, "enable", false, "remove the pause (restart Marmalade to resume)")
	case "audit":
		flags.BoolVar(&o.jsonOutput, "json", false, "write a JSON report")
	case "chat", "serve":
		flags.StringVar(&o.budgetPath, "budget-db", "", "budget database path (default: user configuration directory)")
		flags.StringVar(&o.statePath, "state-db", "", "history database path (default: user configuration directory)")
		if command == "serve" {
			flags.IntVar(&o.port, "port", 8787, "loopback web chat port")
			flags.StringVar(&o.publicOrigin, "public-origin", "", "exact HTTPS origin for the household proxy")
			flags.StringVar(&o.basePath, "base-path", "", "public household URL path prefix")
			flags.StringVar(&o.tlsCert, "tls-cert", "", "household listener certificate the HTTPS proxy pins")
			flags.StringVar(&o.tlsKey, "tls-key", "", "private key for --tls-cert")
			flags.StringVar(&o.metricsAddr, "metrics-addr", "", "optional numeric loopback address for chat metrics")
			flags.BoolVar(&o.enableLiveActions, "enable-live-actions", false, "enable exact-target live dispatch for this serve process")
			flags.BoolVar(&o.confirmLiveActions, "confirm-live-actions", false, "confirm the exact-target live dispatch authorization")
			flags.StringVar(&o.liveItemID, "live-item-id", "", "exact Jellyfin episode item ID authorized for live dispatch")
			flags.BoolVar(&o.enableLiveSeries, "enable-live-series-add", false, "enable one exact-target Sonarr series-add attempt")
			flags.BoolVar(&o.confirmLiveSeries, "confirm-live-series-add", false, "confirm the live series-add rollout authorization")
			flags.IntVar(&o.liveSeriesTVDBID, "live-series-tvdb-id", 0, "exact TVDB ID authorized for the live series add")
			flags.BoolVar(&o.disableLiveSeries, "disable-live-series-add", false, "disable live series additions")
			flags.BoolVar(&o.householdLoopback, "household-loopback", false, "run the experimental household chat on loopback only")
		}
	case "watch":
		flags.StringVar(&o.statePath, "state-db", "", "findings database path (default: user configuration directory)")
		flags.DurationVar(&o.interval, "interval", 0, "time between runs (default: MARMALADE_WATCH_INTERVAL or 5m)")
		flags.DurationVar(&o.stallAfter, "stall-after", 15*time.Minute, "report downloads with no progress for this long")
		flags.BoolVar(&o.notify, "notify", false, "send generic alerts to NTFY_TOPIC")
		flags.BoolVar(&o.once, "once", false, "run the monitors once and exit")
		flags.BoolVar(&o.testNotify, "test-notification", false, "send one test alert to NTFY_TOPIC and exit")
		flags.StringVar(&o.healthAddr, "health-addr", "127.0.0.1:8788", "loopback address for /healthz (empty to disable)")
		flags.BoolVar(&o.metrics, "metrics", false, "expose watch metrics on the loopback health endpoint")
	case "budget":
		flags.StringVar(&o.budgetPath, "budget-db", "", "budget database path (default: user configuration directory)")
		flags.Int64Var(&o.reconcileID, "reconcile", 0, "ID of a reservation to reconcile")
		flags.StringVar(&o.cost, "verified-cost", "", "verified USD cost for reconciliation")
		flags.BoolVar(&o.confirm, "confirm", false, "confirm the amount was verified")
		flags.StringVar(&o.month, "month", "", "UTC month (for example 2026-12) for the usage report (default: current)")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.Copy(errOut, &flagOutput)
		} else {
			report(errOut, "Invalid command option or value; use -h to see supported options.")
		}
		return o, false
	}
	if flags.NArg() != 0 {
		report(errOut, "Unexpected arguments")
		return o, false
	}
	return o, true
}

// dataPath returns path, or name inside the user's Marmalade configuration directory.
func dataPath(path, name string) (string, error) {
	if path != "" {
		return path, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate configuration directory: %w", err)
	}
	return filepath.Join(dir, "marmalade", name), nil
}

func isLoopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

type synchronizedWriter struct {
	mu sync.Mutex
	io.Writer
}

func (w *synchronizedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(p)
}

func runIO(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) (exitCode int) {
	if len(args) == 0 || !slices.Contains(commands, args[0]) {
		report(errOut, "Usage: marmalade check|audit|chat|serve|watch|budget|eval|additions|users|backup [options]")
		return 2
	}
	command := args[0]
	o, ok := parseOptions(command, args[1:], errOut)
	if !ok {
		return 2
	}
	if command == "serve" && (o.publicOrigin != "" || o.basePath != "") && !o.householdLoopback {
		report(errOut, "--public-origin and --base-path require --household-loopback.")
		return 2
	}
	if command == "serve" && o.basePath != "" && o.publicOrigin == "" {
		report(errOut, "--base-path requires --public-origin.")
		return 2
	}
	if command == "serve" && ((o.tlsCert == "") != (o.tlsKey == "") || (o.tlsCert != "" && !o.householdLoopback)) {
		report(errOut, "--tls-cert and --tls-key go together and require --household-loopback.")
		return 2
	}
	// Without it, another user on a shared host could take the port while
	// Marmalade is down and the proxy would publish their sign-in page.
	if command == "serve" && o.publicOrigin != "" && o.tlsCert == "" {
		report(errOut, "--public-origin requires --tls-cert and --tls-key so the proxy can recognize Marmalade.")
		return 2
	}
	commandID, err := obs.NewID()
	if err != nil {
		report(errOut, "Could not start command:", err)
		return 1
	}
	started := time.Now()
	defer func() {
		outcome := "success"
		if exitCode != 0 {
			outcome = "failed"
		}
		event := map[string]any{"event": "command", "command": command, "command_id": commandID, "outcome": outcome, "duration_ms": time.Since(started).Milliseconds()}
		data, err := json.Marshal(event)
		if err != nil {
			exitCode = 1
			return
		}
		data = append(data, '\n')
		if n, err := errOut.Write(data); err != nil || n != len(data) {
			exitCode = 1
		}
	}()
	if o.trace {
		errOut = &synchronizedWriter{Writer: errOut}
		recorder := tracing.New(errOut)
		ctx = tracing.With(ctx, recorder)
		traceCtx, span := tracing.Start(ctx, tracing.Command)
		ctx = traceCtx
		tracing.Set(span, "command", command)
		tracing.Set(span, "command_id", commandID)
		defer func() {
			outcome := "success"
			if exitCode != 0 {
				outcome = "failed"
			}
			tracing.Finish(span, outcome)
			if err := recorder.Close(context.Background()); err != nil {
				report(errOut, "Trace error:", err)
				exitCode = 1
			}
		}()
	}
	if command == "users" {
		return runUsers(ctx, o, out, errOut)
	}
	if command == "backup" {
		return runBackup(ctx, o, out, errOut)
	}
	if command == "additions" && (o.disableLiveSeries || o.resumeSeries) {
		if o.confirm || (o.disableLiveSeries && o.resumeSeries) {
			report(errOut, "Use only one of --disable, --enable and --confirm.")
			return 2
		}
		return setSeriesPause(ctx, o, out, errOut)
	}
	cfg, err := config.Load(o.configPath, os.LookupEnv)
	if err != nil {
		report(errOut, "Configuration error:", err)
		return 1
	}
	// Scheduled and report commands only log request failures.
	level := slog.LevelInfo
	if command == "audit" || command == "watch" {
		level = slog.LevelWarn
	}
	client := httpclient.New(slog.New(slog.NewJSONHandler(errOut, &slog.HandlerOptions{Level: level})))
	switch command {
	case "eval":
		return runEval(ctx, cfg, o, out, errOut)
	case "audit":
		return runAudit(ctx, cfg, client, o, out, errOut)
	case "additions":
		return runAdditions(ctx, cfg, client, o, out, errOut)
	case "watch":
		return runWatch(ctx, cfg, client, o, out, errOut)
	case "chat", "serve", "budget":
		return runChat(ctx, command, cfg, client, o, in, out, errOut)
	}
	exit := 0
	for _, result := range check.Run(ctx, cfg, client) {
		if result.Err != nil {
			if _, err := fmt.Fprintf(out, "%s: FAILED (%s)\n", result.Service, result.Err); err != nil {
				report(errOut, "Could not write result:", err)
				return 1
			}
			exit = 1
		} else {
			if _, err := fmt.Fprintf(out, "%s: OK (version %s)\n", result.Service, result.Version); err != nil {
				report(errOut, "Could not write result:", err)
				return 1
			}
		}
	}
	return exit
}

func runChat(ctx context.Context, command string, cfg config.Config, httpClient *httpclient.Client, o options, in io.Reader, out, errOut io.Writer) int {
	var metrics *telemetry.Metrics
	if command == "serve" {
		if !o.householdLoopback && len(cfg.WebPassword) < chat.MinPasswordLength {
			report(errOut, fmt.Sprintf("Set MARMALADE_WEB_PASSWORD (at least %d characters) before running serve.", chat.MinPasswordLength))
			return 1
		}
		if o.port < 1 || o.port > 65535 {
			report(errOut, "Port must be between 1 and 65535.")
			return 2
		}
		if o.householdLoopback && (o.enableLiveActions || o.confirmLiveActions || o.liveItemID != "" ||
			o.enableLiveSeries || o.confirmLiveSeries || o.liveSeriesTVDBID != 0) {
			report(errOut, "The household prototype supports only its default series-add flow.")
			return 2
		}
		if o.metricsAddr != "" {
			if !isLoopbackAddress(o.metricsAddr) {
				report(errOut, "Metrics address must be a loopback IP and port.")
				return 2
			}
			metrics = telemetry.NewChat()
			httpClient.Metrics = metrics
		}
	}
	path, err := dataPath(o.budgetPath, "budget.sqlite")
	if err != nil {
		report(errOut, "Budget error:", err)
		return 1
	}
	ledger, err := budget.Open(path, cfg.OpenAIMonthlyBudgetUSD)
	if err != nil {
		report(errOut, "Budget error:", err)
		return 1
	}
	defer func() {
		if err := ledger.Close(); err != nil {
			report(errOut, "Could not close budget database:", err)
		}
	}()
	if metrics != nil {
		ledger.Metrics = metrics
	}
	if command == "budget" {
		if o.reconcileID != 0 || o.cost != "" || o.confirm {
			if o.reconcileID < 1 || o.cost == "" || !o.confirm {
				report(errOut, "Reconciliation requires --reconcile, --verified-cost, and --confirm.")
				return 2
			}
			cost, err := strconv.ParseFloat(o.cost, 64)
			if err != nil {
				report(errOut, "Invalid verified cost.")
				return 2
			}
			if err := ledger.Reconcile(ctx, o.reconcileID, cost); err != nil {
				report(errOut, "Reconciliation error:", err)
				return 1
			}
		}
		status, err := ledger.Status(ctx)
		if err != nil {
			report(errOut, "Budget error:", err)
			return 1
		}
		if _, err := fmt.Fprintf(out, "UTC month: %s\nEstimated usage: $%.6f\nReserved: $%.6f (%d unsettled)\nMonthly limit: $%.2f\n", status.Month, status.ChargedUSD, status.ReservedUSD, status.Unsettled, status.LimitUSD); err != nil {
			report(errOut, "Could not write budget status:", err)
			return 1
		}
		pending, err := ledger.Pending(ctx)
		if err != nil {
			report(errOut, "Budget error:", err)
			return 1
		}
		for _, reservation := range pending {
			request := ""
			if reservation.RequestID != "" {
				request = ", request " + reservation.RequestID
			}
			if _, err := fmt.Fprintf(out, "Pending ID %d: %s, reserved $%.6f%s\n", reservation.ID, reservation.CreatedAt, reservation.AmountUSD, request); err != nil {
				report(errOut, "Could not write reservation:", err)
				return 1
			}
		}
		if status.Unsettled > len(pending) {
			if _, err := fmt.Fprintln(out, "Only the first 100 pending reservations are shown."); err != nil {
				report(errOut, "Could not write reservation:", err)
				return 1
			}
		}
		month, usage, err := ledger.Usage(ctx, o.month)
		if err != nil {
			report(errOut, "Budget error:", err)
			return 2
		}
		if err := writeUsage(out, month, usage); err != nil {
			report(errOut, "Could not write usage:", err)
			return 1
		}
		return 0
	}
	ledger.WarningLogger = httpClient.Logger
	if err := ledger.CheckWarning(ctx); err != nil {
		report(errOut, "Could not check the monthly budget warning:", err)
		return 1
	}
	model := cfg.OpenAIModel
	if model == "" {
		model = "gpt-6-luna"
	}
	if !budget.SupportsModel(model) {
		report(errOut, "No budget pricing profile for the configured model.")
		return 1
	}
	registry, err := tools.New(cfg, httpClient)
	if err != nil {
		report(errOut, "Tool configuration error:", err)
		return 1
	}
	modelClient, err := openai.New(cfg.OpenAIKey, model, ledger, nil)
	if err != nil {
		report(errOut, "Model configuration error:", err)
		return 1
	}
	modelClient.Logger = httpClient.Logger
	if metrics != nil {
		modelClient.Metrics = metrics
	}
	assistant, err := agent.New(modelClient, registry, agent.Limits{MaxToolRounds: 3, MaxCallsPerRound: 3, MaxOutputTokens: 1024})
	if err != nil {
		report(errOut, "Agent configuration error:", err)
		return 1
	}
	assistant.Logger = httpClient.Logger
	if metrics != nil {
		assistant.Metrics = metrics
	}
	statePath, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	state, err := store.Open(statePath)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	defer func() {
		if err := state.Close(); err != nil {
			report(errOut, "Could not close history database:", err)
		}
	}()
	seriesRequested := o.enableLiveSeries || o.confirmLiveSeries || o.liveSeriesTVDBID != 0
	episodeRequested := o.enableLiveActions || o.confirmLiveActions || o.liveItemID != ""
	if seriesRequested && episodeRequested {
		report(errOut, "Series-add and episode-refresh rollouts cannot be enabled together.")
		return 1
	}
	if seriesRequested && o.disableLiveSeries {
		report(errOut, "Live series additions cannot be enabled and disabled together.")
		return 1
	}
	defaultSeries := command == "serve" && !seriesRequested && !episodeRequested && !o.disableLiveSeries
	var sonarrClient *sonarr.Client
	var seriesEndpointRef string
	if seriesRequested {
		if !o.enableLiveSeries || !o.confirmLiveSeries || o.liveSeriesTVDBID < 1 || int64(o.liveSeriesTVDBID) > 2147483647 {
			report(errOut, "Live series rollout requires --enable-live-series-add, --confirm-live-series-add, and a valid --live-series-tvdb-id.")
			return 1
		}
		sonarrClient, err = sonarr.New(cfg.Sonarr, httpClient)
		if err != nil {
			report(errOut, "Could not initialize Sonarr client:", err)
			return 1
		}
		seriesEndpointRef, err = sonarrClient.LiveSeriesEndpointReference()
		if err != nil {
			report(errOut, "Live Sonarr endpoint is not eligible:", err)
			return 1
		}
	} else if episodeRequested {
		if !o.enableLiveActions || !o.confirmLiveActions || o.liveItemID == "" {
			report(errOut, "Exact live rollout requires --enable-live-actions, --confirm-live-actions, and --live-item-id.")
			return 1
		}
		if !regexp.MustCompile(`^(?:[0-9A-Fa-f]{32}|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})$`).MatchString(o.liveItemID) {
			report(errOut, "Live item ID must be an exact Jellyfin GUID.")
			return 1
		}
		if err := state.EnableLiveTarget(ctx, o.liveItemID, time.Now()); err != nil {
			report(errOut, "Could not enable exact live actions:", err)
			return 1
		}
	} else if defaultSeries {
		sonarrClient, err = sonarr.New(cfg.Sonarr, httpClient)
		if err != nil {
			report(errOut, "Could not initialize Sonarr client:", err)
			return 1
		}
		seriesEndpointRef, err = sonarrClient.LiveSeriesEndpointReference()
		if err != nil {
			report(errOut, "Live series additions unavailable; preview only:", err)
			defaultSeries = false
			if err := state.SetLiveActionsEnabled(ctx, false, time.Now()); err != nil {
				report(errOut, "Could not disable live actions:", err)
				return 1
			}
		}
	} else if err := state.SetLiveActionsEnabled(ctx, false, time.Now()); err != nil {
		report(errOut, "Could not keep live actions disabled:", err)
		return 1
	}
	session, err := chat.NewRecorder(ctx, assistant.NewSession(), state, registry.Redact, cfg.HistoryDays, errOut)
	if err != nil {
		report(errOut, "History error:", err)
		return 1
	}
	if command == "chat" {
		if err := chat.CLI(ctx, session, in, out); err != nil && ctx.Err() == nil {
			report(errOut, "Chat error:", err)
			return 1
		}
		return 0
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(o.port))
	if err != nil {
		report(errOut, "Could not start web chat:", err)
		return 1
	}
	defer func() { _ = listener.Close() }()
	if sonarrClient == nil {
		sonarrClient, err = sonarr.New(cfg.Sonarr, httpClient)
		if err != nil {
			report(errOut, "Could not initialize Sonarr preview client:", err)
			return 1
		}
	}
	household, err := addgate.NewHousehold(cfg.HouseholdNames)
	if err != nil {
		report(errOut, "MARMALADE_HOUSEHOLD_NAMES:", err)
		return 1
	}
	var handler *chat.Web
	if o.householdLoopback {
		handler, err = chat.NewHouseholdSeriesEngine(state, sonarrClient, cfg.Redactor(), defaultSeries)
	} else {
		jellyfinClient, clientErr := jellyfin.New(cfg.Jellyfin, httpClient)
		if clientErr != nil {
			report(errOut, "Could not initialize Jellyfin approval client:", clientErr)
			return 1
		}
		if o.enableLiveActions {
			handler, err = chat.NewWebWithLiveTarget(session, listener.Addr(), string(cfg.WebPassword), state, jellyfinClient, o.liveItemID)
		} else {
			handler, err = chat.NewWebWithApprovals(session, listener.Addr(), string(cfg.WebPassword), state, jellyfinClient)
		}
		if err != nil {
			report(errOut, "Could not initialize web chat:", err)
			return 1
		}
		if defaultSeries {
			handler, err = chat.NewWebWithDefaultSeriesAdds(handler, sonarrClient, cfg.Redactor())
		} else if o.enableLiveSeries {
			handler, err = chat.NewWebWithLiveSeriesTarget(handler, sonarrClient, cfg.Redactor(), o.liveSeriesTVDBID)
		} else {
			handler, err = chat.NewWebWithSeriesAddPreview(handler, sonarrClient, cfg.Redactor())
		}
	}
	if err != nil {
		report(errOut, "Could not initialize series preview:", err)
		return 1
	}
	handler = handler.WithSeriesAddPolicy(cfg.MinFreePercent, household)
	if quota := registry.StorageQuota(); quota != nil {
		handler = handler.WithStorageQuota(quota)
		if free, total, err := quota.Quota(ctx); err != nil {
			report(errOut, "Storage quota unreadable, so additions will be refused:", err)
		} else {
			report(errOut, fmt.Sprintf("Storage gate uses the account quota: %.1f%% free.", float64(free)*100/float64(total)))
		}
	}
	var serveHandler http.Handler = handler
	var backendTLS *tls.Config
	if o.householdLoopback {
		if o.tlsCert != "" {
			certificate, err := tls.LoadX509KeyPair(o.tlsCert, o.tlsKey)
			if err != nil {
				report(errOut, "Could not load the household listener certificate:", err)
				return 1
			}
			backendTLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		}
		libraryClient, clientErr := jellyfin.New(cfg.Jellyfin, httpClient)
		if clientErr != nil {
			report(errOut, "Could not initialize household library client:", clientErr)
			return 1
		}
		familyRegistry, registryErr := tools.NewHouseholdMedia(sonarrClient, registry.StorageQuota(), cfg.MinFreePercent, cfg.Redactor(), libraryClient)
		if registryErr != nil {
			report(errOut, "Could not initialize household tools:", registryErr)
			return 1
		}
		familyAgent, agentErr := agent.New(modelClient, familyRegistry, agent.Limits{MaxToolRounds: 3, MaxCallsPerRound: 3, MaxOutputTokens: 1024})
		if agentErr != nil {
			report(errOut, "Could not initialize household chat:", agentErr)
			return 1
		}
		familyHandler, familyErr := chat.NewFamilyWebWithHouseholdMedia(listener.Addr(), state, familyAgent, handler, cfg.HistoryDays)
		if familyErr != nil {
			report(errOut, "Could not initialize household chat:", familyErr)
			return 1
		}
		if o.publicOrigin != "" {
			if err := familyHandler.ConfigureHTTPSProxy(o.publicOrigin, o.basePath); err != nil {
				report(errOut, "Could not configure household HTTPS origin:", err)
				return 1
			}
		}
		serveHandler = familyHandler
	}
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := newChatHTTPServer(serveCtx, serveHandler)
	server.TLSConfig = backendTLS
	metricsErrors := make(chan error, 1)
	if metrics != nil {
		metricsListener, err := net.Listen("tcp", o.metricsAddr)
		if err != nil {
			report(errOut, "Could not start metrics endpoint:", err)
			return 1
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", metrics.Handler())
		metricsServer := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		defer func() { _ = metricsServer.Close() }()
		go func() {
			if err := metricsServer.Serve(metricsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				metricsErrors <- err
				cancel()
			}
		}()
		report(out, fmt.Sprintf("Metrics endpoint: http://%s/metrics", metricsListener.Addr()))
	}
	address := fmt.Sprintf("Local-only admin chat: http://%s", listener.Addr())
	if o.householdLoopback {
		scheme := "http"
		if backendTLS != nil {
			scheme = "https"
		}
		address = fmt.Sprintf("Experimental loopback household chat: %s://%s/family", scheme, listener.Addr())
	}
	if _, err := fmt.Fprintf(out, "%s (press Ctrl+C to stop)\n", address); err != nil {
		report(errOut, "Could not write chat address:", err)
		return 1
	}
	if defaultSeries {
		if err := state.EnableDefaultSeriesAdds(ctx, seriesEndpointRef); err != nil {
			if ctx.Err() != nil {
				return 0 // stopped during startup
			}
			report(errOut, "Could not enable default series additions:", err)
			return 1
		}
		if paused, err := state.SeriesAddsPaused(ctx); err == nil && paused {
			report(errOut, "Series additions are paused by the owner. To resume, run additions --enable and restart.")
		}
	} else if o.enableLiveSeries {
		if err := state.EnableLiveSeriesTarget(ctx, o.liveSeriesTVDBID, seriesEndpointRef, time.Now()); err != nil {
			report(errOut, "Could not enable live series rollout:", err)
			return 1
		}
	}
	shutdownResult := make(chan error, 1)
	go func() {
		shutdownResult <- stopChatOnCancel(serveCtx, server)
	}()
	var serveErr error
	if backendTLS != nil {
		serveErr = server.ServeTLS(listener, "", "")
	} else {
		serveErr = server.Serve(listener)
	}
	cancel()
	shutdownErr := <-shutdownResult
	select {
	case err := <-metricsErrors:
		report(errOut, "Metrics endpoint error:", err)
		return 1
	default:
	}
	if shutdownErr != nil {
		report(errOut, "Could not stop web chat:", shutdownErr)
		return 1
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		report(errOut, "Web chat error:", serveErr)
		return 1
	}
	return 0
}

func newChatHTTPServer(ctx context.Context, handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
}

func stopChatOnCancel(ctx context.Context, server *http.Server) error {
	<-ctx.Done()
	shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	err := server.Shutdown(shutdownCtx)
	if err != nil {
		_ = server.Close()
	}
	return err
}

func report(w io.Writer, values ...any) {
	for i, value := range values {
		err, ok := value.(error)
		if !ok {
			continue
		}
		var sqliteErr *sqlite.Error
		if errors.As(err, &sqliteErr) {
			values[i] = fmt.Sprintf("SQLite operation failed (code %d)", sqliteErr.Code())
			continue
		}
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			switch {
			case errors.Is(err, os.ErrNotExist):
				values[i] = "filesystem operation failed: file or directory does not exist"
			case errors.Is(err, os.ErrPermission):
				values[i] = "filesystem operation failed: permission denied"
			default:
				values[i] = "filesystem operation failed"
			}
		}
	}
	_, _ = fmt.Fprintln(w, values...)
}
