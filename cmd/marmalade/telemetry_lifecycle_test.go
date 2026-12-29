package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/tracing"
)

type failedListener struct{}

func (failedListener) Accept() (net.Conn, error) { return nil, errors.New("listener failed") }
func (failedListener) Close() error              { return nil }
func (failedListener) Addr() net.Addr            { return &net.TCPAddr{} }

type failedCommandLog struct{}

func (failedCommandLog) Write([]byte) (int, error) { return 0, errors.New("private path") }

type shortCommandLog struct{}

func (shortCommandLog) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestCommandLogCorrelatesWithSpanAndFailsOnWriteError(t *testing.T) {
	clearEvalEnv(t)
	var out, diagnostics strings.Builder
	if code := runIO(context.Background(), []string{"eval", "--scenario", "general-capabilities", "--trace"}, strings.NewReader(""), &out, &diagnostics); code != 0 {
		t.Fatalf("synthetic evaluation failed: %d", code)
	}
	var commandID, spanID string
	for _, line := range strings.Split(strings.TrimSpace(diagnostics.String()), "\n") {
		var event struct {
			Event      string            `json:"event"`
			Name       string            `json:"name"`
			CommandID  string            `json:"command_id"`
			Outcome    string            `json:"outcome"`
			Attributes map[string]string `json:"attributes"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Event == "command" && event.Outcome == "success" {
			commandID = event.CommandID
		}
		if event.Event == "span" && event.Name == "command" {
			spanID = event.Attributes["command_id"]
		}
	}
	if !obs.ValidID(commandID) || commandID != spanID {
		t.Fatal("command event and span did not correlate")
	}
	for _, writer := range []io.Writer{failedCommandLog{}, shortCommandLog{}} {
		if code := runIO(context.Background(), []string{"eval", "--scenario", "general-capabilities"}, strings.NewReader(""), io.Discard, writer); code != 1 {
			t.Fatalf("command log failure exited %d", code)
		}
	}
}

func TestConfigurationFailureDiagnosticsDoNotExposePath(t *testing.T) {
	clearEvalEnv(t)
	var out, diagnostics strings.Builder
	path := filepath.Join(t.TempDir(), "private-title-fake-secret", "config.yaml")
	code := runIO(context.Background(), []string{"eval", "--config", path, "--trace"}, strings.NewReader(""), &out, &diagnostics)
	if code != 1 || !strings.Contains(diagnostics.String(), "Configuration error: open config:") {
		t.Fatalf("configuration failure was not reported: code=%d", code)
	}
	if strings.Contains(out.String()+diagnostics.String(), "private-title-fake-secret") {
		t.Fatal("configuration failure leaked a private path")
	}
}

func TestBudgetFailureDiagnosticsDoNotExposePath(t *testing.T) {
	clearEvalEnv(t)
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "5")
	parent := filepath.Join(t.TempDir(), "private-title-fake-secret")
	if err := os.WriteFile(parent, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics strings.Builder
	code := runIO(context.Background(), []string{"budget", "--budget-db", filepath.Join(parent, "budget.sqlite")}, strings.NewReader(""), &out, &diagnostics)
	if code != 1 || !strings.Contains(diagnostics.String(), "Budget error: filesystem operation failed") {
		t.Fatalf("budget filesystem failure was not reported: code=%d", code)
	}
	if strings.Contains(out.String()+diagnostics.String(), "private-title-fake-secret") {
		t.Fatal("budget failure leaked a private path")
	}
}

func TestInvalidOptionsDoNotEchoValues(t *testing.T) {
	for _, args := range [][]string{
		{"--port", "private-title-fake-secret"},
		{"--private-title-fake-secret"},
	} {
		var diagnostics strings.Builder
		if _, ok := parseOptions("serve", args, &diagnostics); ok ||
			!strings.Contains(diagnostics.String(), "Invalid command option or value") ||
			strings.Contains(diagnostics.String(), "private-title-fake-secret") {
			t.Fatalf("invalid option was not reported safely: %q", diagnostics.String())
		}
	}
	var help strings.Builder
	if _, ok := parseOptions("serve", []string{"-h"}, &help); ok || !strings.Contains(help.String(), "-port") {
		t.Fatal("command help was not available")
	}
}

func TestSQLiteDiagnosticDoesNotEchoDatabaseText(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`SELECT * FROM "private-title-fake-secret"`)
	if err == nil || !strings.Contains(err.Error(), "private-title-fake-secret") {
		t.Fatal("fixture did not produce the expected untrusted database error")
	}
	var diagnostics strings.Builder
	report(&diagnostics, "Budget error:", fmt.Errorf("query failed: %w", err))
	if !strings.Contains(diagnostics.String(), "SQLite operation failed (code ") ||
		strings.Contains(diagnostics.String(), "private-title-fake-secret") {
		t.Fatal("SQLite diagnostic did not safely report its error code")
	}
}

func TestHealthListenerFailureStopsWatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := make(chan error, 1)
	go serveHealth(&http.Server{}, failedListener{}, cancel, failures)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("listener failure did not stop watcher")
	}

	select {
	case err := <-failures:
		if err == nil {
			t.Fatal("listener failure was not reported")
		}
	default:
		t.Fatal("listener failure was not delivered")
	}
}

func TestWebRequestInheritsCommandTrace(t *testing.T) {
	recorder := tracing.New(io.Discard)
	ctx, command := tracing.Start(tracing.With(context.Background(), recorder), tracing.Command)
	traceID := command.SpanContext().TraceID()
	result := make(chan bool, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, turn := tracing.Start(req.Context(), tracing.Turn)
		result <- tracing.From(req.Context()) == recorder && turn.SpanContext().TraceID() == traceID
		tracing.Finish(turn, "completed")
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config = newChatHTTPServer(ctx, handler)
	server.Start()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if !<-result {
		t.Error("web request did not inherit the command trace")
	}
	server.Close()
	tracing.Finish(command, "success")
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestChatShutdownWaitsForCanceledRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
		close(canceled)
		<-release
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config = newChatHTTPServer(ctx, handler)
	server.Start()
	defer server.Close()
	requestDone := make(chan struct{})
	go func() {
		resp, err := server.Client().Get(server.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		close(requestDone)
	}()
	<-started
	stopped := make(chan error, 1)
	go func() { stopped <- stopChatOnCancel(ctx, server.Config) }()
	cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("request did not receive cancellation")
	}
	select {
	case err := <-stopped:
		close(release)
		t.Fatalf("shutdown returned before request completed: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish")
	}
	<-requestDone
}
