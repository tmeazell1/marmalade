package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/chat"
	"github.com/tmeazell1/marmalade/internal/check"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(runIO(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string) int {
	return runIO(context.Background(), args, os.Stdin, os.Stdout, os.Stderr)
}

type budgetOptions struct {
	id      int64
	cost    string
	confirm bool
}

func runIO(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 || (args[0] != "check" && args[0] != "chat" && args[0] != "serve" && args[0] != "budget") {
		report(errOut, "Usage: marmalade check|chat|serve|budget [options]")
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(errOut)
	path := flags.String("config", "", "optional YAML configuration path")
	budgetPath := flags.String("budget-db", "", "budget database path (default: user configuration directory)")
	port := flags.Int("port", 8787, "loopback web chat port")
	var options budgetOptions
	if args[0] == "budget" {
		flags.Int64Var(&options.id, "reconcile", 0, "ID of a reservation to reconcile")
		flags.StringVar(&options.cost, "verified-cost", "", "verified USD cost for reconciliation")
		flags.BoolVar(&options.confirm, "confirm", false, "confirm the amount was verified")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		report(errOut, "Unexpected arguments")
		return 2
	}
	cfg, err := config.Load(*path, os.LookupEnv)
	if err != nil {
		report(errOut, "Configuration error:", err)
		return 1
	}
	client := httpclient.New(slog.New(slog.NewTextHandler(errOut, nil)))
	if args[0] != "check" {
		return runChat(ctx, args[0], cfg, client, *budgetPath, *port, options, in, out, errOut)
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

func runChat(ctx context.Context, command string, cfg config.Config, httpClient *httpclient.Client, path string, port int, options budgetOptions, in io.Reader, out, errOut io.Writer) int {
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			report(errOut, "Cannot locate budget directory:", err)
			return 1
		}
		path = filepath.Join(dir, "marmalade", "budget.sqlite")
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
	if command == "budget" {
		if options.id != 0 || options.cost != "" || options.confirm {
			if options.id < 1 || options.cost == "" || !options.confirm {
				report(errOut, "Reconciliation requires --reconcile, --verified-cost, and --confirm.")
				return 2
			}
			cost, err := strconv.ParseFloat(options.cost, 64)
			if err != nil {
				report(errOut, "Invalid verified cost.")
				return 2
			}
			if err := ledger.Reconcile(ctx, options.id, cost); err != nil {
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
			if _, err := fmt.Fprintf(out, "Pending ID %d: %s, reserved $%.6f\n", reservation.ID, reservation.CreatedAt, reservation.AmountUSD); err != nil {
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
		return 0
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
	assistant, err := agent.New(modelClient, registry, agent.Limits{MaxToolRounds: 3, MaxCallsPerRound: 3, MaxOutputTokens: 1024})
	if err != nil {
		report(errOut, "Agent configuration error:", err)
		return 1
	}
	session := assistant.NewSession()
	if command == "chat" {
		if err := chat.CLI(ctx, session, in, out); err != nil && ctx.Err() == nil {
			report(errOut, "Chat error:", err)
			return 1
		}
		return 0
	}
	if port < 1 || port > 65535 {
		report(errOut, "Port must be between 1 and 65535.")
		return 2
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		report(errOut, "Could not start web chat:", err)
		return 1
	}
	defer func() { _ = listener.Close() }()
	handler, err := chat.NewWeb(session, listener.Addr())
	if err != nil {
		report(errOut, "Could not initialize web chat:", err)
		return 1
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			if err := server.Close(); err != nil {
				report(errOut, "Could not stop web chat:", err)
			}
		case <-done:
		}
	}()
	if _, err := fmt.Fprintf(out, "Local-only admin chat: http://%s (press Ctrl+C to stop)\n", listener.Addr()); err != nil {
		report(errOut, "Could not write chat address:", err)
		return 1
	}
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		report(errOut, "Web chat error:", err)
		return 1
	}
	return 0
}

func report(w io.Writer, values ...any) {
	_, _ = fmt.Fprintln(w, values...)
}
