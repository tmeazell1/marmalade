package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/telemetry"
	"github.com/tmeazell1/marmalade/internal/tools"
	"github.com/tmeazell1/marmalade/internal/tracing"
)

type metricRegistry struct{}

func (metricRegistry) Definitions(tools.Role) []tools.Definition {
	return []tools.Definition{{Name: "get_service_health", Parameters: json.RawMessage(`{"type":"object"}`)}}
}

type failingMetricRegistry struct{}

func (failingMetricRegistry) Definitions(tools.Role) []tools.Definition {
	return []tools.Definition{{Name: "private-title", Parameters: json.RawMessage(`{"type":"object"}`)}}
}
func (failingMetricRegistry) Execute(context.Context, tools.Role, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("private-error /private-path")
}
func (failingMetricRegistry) Redact(s string) string { return s }

type oneCallModel struct{}

func (oneCallModel) Complete(context.Context, agent.Request) (agent.Message, error) {
	return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: "call", Name: "private-title", Arguments: json.RawMessage(`{"title":"private-title"}`)}}}, nil
}

func TestFailureMetricsAndLogsAreBounded(t *testing.T) {
	metrics := telemetry.NewChat()
	var logs strings.Builder
	assistant, err := agent.New(oneCallModel{}, failingMetricRegistry{}, agent.Limits{MaxToolRounds: 1, MaxCallsPerRound: 1, MaxOutputTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	assistant.Metrics = metrics
	assistant.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if _, err := assistant.Run(context.Background(), tools.Admin, "private-prompt"); err == nil {
		t.Fatal("failed tool reported success")
	}
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "budget.sqlite"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	ledger.Metrics = metrics
	model, err := openai.New("fake-key", "gpt-6-luna", ledger, &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private-error fake-key")
	})})
	if err != nil {
		t.Fatal(err)
	}
	model.Metrics = metrics
	model.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	_, err = model.Complete(context.Background(), agent.Request{
		Messages: []agent.Message{{Role: "user", Content: "private-prompt"}},
		Tools:    []tools.Definition{{Name: "get_service_health", Parameters: json.RawMessage(`{"type":"object"}`)}}, MaxOutputTokens: 10,
	})
	if err == nil {
		t.Fatal("failed model request reported success")
	}
	pending, err := ledger.Pending(context.Background())
	if err != nil || len(pending) != 1 {
		t.Fatalf("failed model reservation not retained: %+v %v", pending, err)
	}
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	output := rec.Body.String() + logs.String()
	for _, private := range []string{"private-title", "private-error", "/private-path", "private-prompt", "fake-key"} {
		if strings.Contains(output, private) {
			t.Fatalf("telemetry leaked %q", private)
		}
	}
	for _, want := range []string{
		`marmalade_tool_calls_total{outcome="failed",tool="other"} 1`,
		`marmalade_model_requests_total{outcome="request_failed"} 1`,
		`"tool":"other"`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("missing failure telemetry %q", want)
		}
	}
	if strings.Contains(output, "marmalade_model_estimated_ledger_charge_usd_total") {
		t.Fatal("unsettled reservation recorded a charge")
	}
}
func (metricRegistry) Execute(context.Context, tools.Role, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"source":"sonarr","status":"complete","data":"private-title /private-path"}`), nil
}
func (metricRegistry) Redact(s string) string { return s }

type outcomeMetricRegistry struct {
	metricRegistry
	result json.RawMessage
	err    error
}

func (r outcomeMetricRegistry) Execute(context.Context, tools.Role, string, json.RawMessage) (json.RawMessage, error) {
	return r.result, r.err
}

type outcomeMetricModel struct{ calls int }

func (m *outcomeMetricModel) Complete(context.Context, agent.Request) (agent.Message, error) {
	m.calls++
	if m.calls == 1 {
		return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: "call", Name: "get_service_health", Arguments: json.RawMessage(`{"service":"sonarr"}`)}}}, nil
	}
	return agent.Message{Role: "assistant", Content: "Answer"}, nil
}

func TestToolOutcomeTelemetryIsBounded(t *testing.T) {
	metrics := telemetry.NewChat()
	var logs, spans strings.Builder
	recorder := tracing.New(&spans)
	ctx := tracing.With(context.Background(), recorder)
	for _, tc := range []struct {
		outcome string
		err     error
	}{
		{"complete", nil},
		{"partial", nil},
		{"unsupported", nil},
		{"timeout", nil},
		{"failed", nil},
		{"", &httpclient.TimeoutError{}},
	} {
		registry := outcomeMetricRegistry{
			result: json.RawMessage(`{"source":"sonarr","status":"` + tc.outcome + `","data":"private-title /private-path"}`),
			err:    tc.err,
		}
		assistant, err := agent.New(&outcomeMetricModel{}, registry, agent.Limits{MaxToolRounds: 1, MaxCallsPerRound: 1, MaxOutputTokens: 10})
		if err != nil {
			t.Fatal(err)
		}
		assistant.Metrics = metrics
		assistant.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		_, _, err = assistant.NewSession().AskWithTrace(ctx, tools.Admin, "private-prompt")
		if (err != nil) != (tc.err != nil) {
			t.Fatalf("unexpected tool error: %v", err)
		}
	}
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	metrics.ObserveTool("private-title", "private-error", 0)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	output := rec.Body.String() + logs.String() + spans.String()
	for _, private := range []string{"private-title", "/private-path", "private-prompt", "private-error"} {
		if strings.Contains(output, private) {
			t.Fatalf("telemetry leaked %q", private)
		}
	}
	for _, outcome := range []string{"completed", "partial", "unsupported", "timeout", "failed"} {
		if !strings.Contains(rec.Body.String(), `marmalade_tool_calls_total{outcome="`+outcome+`",tool="get_service_health"}`) ||
			!strings.Contains(logs.String(), `"outcome":"`+outcome+`"`) ||
			!strings.Contains(spans.String(), `"outcome":"`+outcome+`"`) {
			t.Errorf("missing %s telemetry", outcome)
		}
	}
	if !strings.Contains(rec.Body.String(), `marmalade_tool_calls_total{outcome="failed",tool="other"} 1`) {
		t.Fatal("unknown metric labels were not bounded")
	}
}

func TestAgentMetricsRecordSyntheticModelAndToolActivity(t *testing.T) {
	metrics := telemetry.New()
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "budget.sqlite"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	ledger.Metrics = metrics
	requests := 0
	client, err := openai.New("fake-key", "gpt-6-luna", ledger, &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
		requests++
		body := `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_service_health","arguments":"{}"}}]}}],"usage":{"prompt_tokens":12,"completion_tokens":2}}`
		if requests == 2 {
			body = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"private-answer"}}],"usage":{"prompt_tokens":20,"completion_tokens":5}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	client.Metrics = metrics
	assistant, err := agent.New(client, metricRegistry{}, agent.Limits{MaxToolRounds: 2, MaxCallsPerRound: 1, MaxOutputTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	assistant.Metrics = metrics
	if _, err := assistant.Run(context.Background(), tools.Admin, "private-prompt"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, private := range []string{"fake-key", "private-title", "/private-path", "private-prompt", "private-answer"} {
		if strings.Contains(body, private) {
			t.Fatalf("metrics leaked %q", private)
		}
	}
	for _, want := range []string{
		`marmalade_tool_calls_total{outcome="completed",tool="get_service_health"} 1`,
		`marmalade_model_requests_total{outcome="success"} 2`,
		`marmalade_model_provider_tokens_total{direction="input"} 32`,
		`marmalade_model_provider_tokens_total{direction="output"} 7`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing metric %q", want)
		}
	}
	families, err := (&expfmt.TextParser{}).TextToMetricFamilies(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	charges := families["marmalade_model_estimated_ledger_charge_usd_total"]
	if charges == nil || len(charges.Metric) != 1 {
		t.Fatalf("missing settled charge: %v", charges)
	}
	if got, want := charges.Metric[0].GetCounter().GetValue(), float64(32*450+7*750)/1e9; math.Abs(got-want) > 1e-12 {
		t.Fatalf("ledger charge = %g, want %g", got, want)
	}
}
