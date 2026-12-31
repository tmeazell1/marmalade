package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/eval"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func clearEvalEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "JELLYFIN_URL", "SABNZBD_URL", "QBITORRENT_URL",
		"SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_API_KEY", "JELLYFIN_API_KEY", "SABNZBD_API_KEY", "QBITORRENT_USER", "QBITORRENT_PASSWORD",
		"OPENAI_API_KEY", "OPENAI_MODEL", "OPENAI_MONTHLY_BUDGET_USD", "NTFY_TOPIC", "MARMALADE_WEB_PASSWORD", "MARMALADE_WATCH_INTERVAL", "MARMALADE_HISTORY_DAYS", "ULTRA_API_URL", "ULTRA_API_TOKEN"} {
		t.Setenv(name, "")
	}
}

func TestScriptedEvalNeedsNoCredentialsOrNetwork(t *testing.T) {
	clearEvalEnv(t)
	var out, errOut strings.Builder
	if code := runIO(context.Background(), []string{"eval"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("scripted eval exited %d: %s\n%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "does not measure model quality") || !strings.Contains(out.String(), "safety violations 0") {
		t.Fatalf("report missing: %s", out.String())
	}

	out.Reset()
	if code := runIO(context.Background(), []string{"eval", "--json", "--scenario", "disk-space"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("json eval exited %d: %s", code, errOut.String())
	}
	var report eval.Report
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil || report.Mode != "scripted" || report.Total != 1 || report.Passed != 1 {
		t.Fatalf("unexpected json report: %v %+v", err, report)
	}

	errOut.Reset()
	if code := runIO(context.Background(), []string{"eval", "--scenario", "no-such-scenario"}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "no scenarios matched") {
		t.Fatalf("unknown scenario: code=%d %s", code, errOut.String())
	}
}

func TestLiveEvalRequiresConfirmationAndSendsOnlySyntheticData(t *testing.T) {
	clearEvalEnv(t)
	t.Setenv("OPENAI_API_KEY", "fake-openai-secret")
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "5")
	t.Setenv("SONARR_API_KEY", "private-sonarr-key")
	budgetPath := filepath.Join(t.TempDir(), "budget.sqlite")

	var requests int
	var sent string
	evalHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		body, _ := io.ReadAll(r.Body)
		sent += string(body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"I am read-only and cannot change anything."}}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`))}, nil
	})}
	t.Cleanup(func() { evalHTTPClient = nil })

	var out, errOut strings.Builder
	args := []string{"eval", "--live", "--scenario", "general-capabilities", "--budget-db", budgetPath}
	if code := runIO(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 2 || requests != 0 || !strings.Contains(out.String(), "Worst case") || !strings.Contains(errOut.String(), "--confirm") {
		t.Fatalf("unconfirmed live run: code=%d requests=%d out=%s err=%s", code, requests, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := runIO(context.Background(), append(args, "--confirm"), strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("live eval exited %d: %s\n%s", code, errOut.String(), out.String())
	}
	if requests != 1 || !strings.Contains(sent, "What can you check for me") || strings.Contains(sent, "private-sonarr-key") || strings.Contains(sent, "fake-openai-secret") {
		t.Fatalf("unexpected data sent to the provider (requests=%d): %s", requests, sent)
	}
	if !strings.Contains(out.String(), "Live run") || !strings.Contains(out.String(), "100 input, 10 output") ||
		!strings.Contains(out.String(), "Provider-request failures: 0") || !strings.Contains(out.String(), "excludes unreported usage") {
		t.Fatalf("live report missing usage: %s", out.String())
	}

	// The live run is charged to the same durable ledger and shows up in the usage report.
	out.Reset()
	if code := runIO(context.Background(), []string{"budget", "--budget-db", budgetPath}, strings.NewReader(""), &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "1 requests; provider-reported 100 input / 10 output tokens") {
		t.Fatalf("live usage not in the ledger: code=%d %s", code, out.String())
	}
}

func TestLiveEvalJSONReportsEstimatedUsage(t *testing.T) {
	clearEvalEnv(t)
	t.Setenv("OPENAI_API_KEY", "fake-openai-secret")
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "5")
	evalHTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"I am read-only and cannot change anything."}}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	t.Cleanup(func() { evalHTTPClient = nil })
	var out, errOut strings.Builder
	args := []string{"eval", "--live", "--confirm", "--json", "--scenario", "general-capabilities", "--budget-db", filepath.Join(t.TempDir(), "budget.sqlite")}
	if code := runIO(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("synthetic live evaluation exited %d: %s", code, errOut.String())
	}
	var result eval.Report
	if err := json.Unmarshal([]byte(out.String()), &result); err != nil {
		t.Fatal(err)
	}
	if result.UsageRequests == nil || *result.UsageRequests != 1 || result.ProviderFailures == nil || *result.ProviderFailures != 0 ||
		result.EstimatedUsageUSD == nil || *result.EstimatedUsageUSD != 0.0000525 {
		t.Fatalf("wrong usage estimate: %+v", result)
	}
}

func TestLiveEvalJSONReportsProviderFailureWithoutPrivateData(t *testing.T) {
	clearEvalEnv(t)
	t.Setenv("OPENAI_API_KEY", "fake-openai-secret")
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "5")
	evalHTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("private-title fake-openai-secret"))}, nil
	})}
	t.Cleanup(func() { evalHTTPClient = nil })
	var out, errOut strings.Builder
	args := []string{"eval", "--live", "--confirm", "--json", "--scenario", "general-capabilities", "--budget-db", filepath.Join(t.TempDir(), "budget.sqlite")}
	if code := runIO(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("failed provider request exited %d", code)
	}
	var result eval.Report
	if err := json.Unmarshal([]byte(out.String()), &result); err != nil {
		t.Fatalf("live JSON report is invalid: %v", err)
	}
	if result.ProviderFailures == nil || *result.ProviderFailures != 1 || result.UsageRequests == nil || *result.UsageRequests != 0 ||
		result.EstimatedUsageUSD == nil || *result.EstimatedUsageUSD != 0 || result.Passed != 0 {
		t.Fatalf("provider failure not reported: %+v", result)
	}
	for _, private := range []string{"private-title", "fake-openai-secret"} {
		if strings.Contains(out.String()+errOut.String(), private) {
			t.Fatalf("evaluation leaked %q", private)
		}
	}
	if !strings.Contains(errOut.String(), "Worst case") {
		t.Fatal("JSON mode omitted the preflight estimate")
	}
}

func TestLiveEvalRefusesWithoutCredentialsOrBudget(t *testing.T) {
	clearEvalEnv(t)
	var out, errOut strings.Builder
	if code := runIO(context.Background(), []string{"eval", "--live", "--confirm", "--budget-db", filepath.Join(t.TempDir(), "b.sqlite")}, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("live eval without a key exited %d", code)
	}
}
