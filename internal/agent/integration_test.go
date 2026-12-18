package agent_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestBudgetedReadOnlyInvestigation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/sonarr/api/v3/health" {
			t.Error("unexpected service request")
		}
		_, _ = fmt.Fprint(w, `[{"source":"fake","type":"warning","message":"Fake warning"}]`)
	}))
	defer server.Close()
	svc := config.Service{URL: server.URL + "/sonarr", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{Sonarr: svc, Radarr: svc, Prowlarr: svc, Jellyfin: svc, SABnzbd: svc, QBittorrent: svc, OpenAIKey: "fake-openai"}
	registry, err := tools.New(cfg, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	calls := 0
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.openai.com" || r.Header.Get("Authorization") != "Bearer fake-openai" {
			t.Error("incorrect provider request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), `"reasoning_effort":"none"`) {
			t.Error("missing Luna tool-calling setting")
		}
		content := `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"one","type":"function","function":{"name":"get_service_health","arguments":"{\"service\":\"sonarr\"}"}}]}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`
		if calls == 2 {
			if !strings.Contains(string(body), "Fake warning") {
				t.Error("tool evidence was not sent to model")
			}
			content = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Sonarr reports a fake warning."}}],"usage":{"prompt_tokens":150,"completion_tokens":20}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(content))}, nil
	})
	provider, err := openai.New(cfg.OpenAIKey, "gpt-6-luna", ledger, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.New(provider, registry, agent.Limits{MaxToolRounds: 2, MaxCallsPerRound: 2, MaxOutputTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := a.Run(context.Background(), tools.Admin, "Check Sonarr")
	if err != nil || !strings.Contains(answer, "fake warning") || calls != 2 {
		t.Fatalf("investigation failed: %q, calls=%d, err=%v", answer, calls, err)
	}
	status, err := ledger.Status(context.Background())
	if err != nil || status.ChargedUSD <= 0 || status.Unsettled != 0 {
		t.Fatalf("usage not settled: %+v %v", status, err)
	}
}
