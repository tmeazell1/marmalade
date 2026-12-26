package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

type failingTraceWriter struct{}

func (failingTraceWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestChatStartsWithoutLiveRequests(t *testing.T) {
	for _, name := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "JELLYFIN_URL", "SABNZBD_URL", "QBITORRENT_URL"} {
		t.Setenv(name, "https://example.test/service")
	}
	for _, name := range []string{"SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_API_KEY", "JELLYFIN_API_KEY", "SABNZBD_API_KEY", "QBITORRENT_USER", "QBITORRENT_PASSWORD", "OPENAI_API_KEY"} {
		t.Setenv(name, "fake-value")
	}
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "1")
	t.Setenv("NTFY_TOPIC", "")
	t.Setenv("MARMALADE_HISTORY_DAYS", "")
	t.Setenv("MARMALADE_WATCH_INTERVAL", "")
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	state := filepath.Join(t.TempDir(), "state.sqlite")
	var out, errOut strings.Builder
	code := runIO(context.Background(), []string{"chat", "--budget-db", path, "--state-db", state}, strings.NewReader("/quit\n"), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "Read-only chat") {
		t.Fatalf("chat failed: code=%d error=%s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = runIO(context.Background(), []string{"budget", "--trace", "--budget-db", path}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(errOut.String(), `"name":"command"`) {
		t.Fatalf("opt-in command trace missing: code=%d error=%s", code, errOut.String())
	}
	code = runIO(context.Background(), []string{"budget", "--trace", "--budget-db", path}, strings.NewReader(""), &out, failingTraceWriter{})
	if code == 0 {
		t.Fatal("trace output failure reported success")
	}
	out.Reset()
	errOut.Reset()
	t.Setenv("MARMALADE_WEB_PASSWORD", "")
	code = runIO(context.Background(), []string{"serve", "--budget-db", path, "--state-db", state}, strings.NewReader(""), &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "MARMALADE_WEB_PASSWORD") {
		t.Fatalf("serve without a password was accepted: code=%d error=%s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = runIO(context.Background(), []string{"budget", "--budget-db", path}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "Monthly limit: $1.00") || !strings.Contains(out.String(), "No settled requests.") {
		t.Fatalf("budget failed: code=%d output=%s error=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = runIO(context.Background(), []string{"budget", "--budget-db", path, "--month", "2026-13"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "month") {
		t.Fatalf("invalid month was accepted: code=%d error=%s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = runIO(context.Background(), []string{"budget", "--budget-db", path, "--reconcile", "1", "--verified-cost", "0"}, strings.NewReader(""), &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--confirm") {
		t.Fatalf("reconciliation without confirmation was accepted: code=%d error=%s", code, errOut.String())
	}
}
