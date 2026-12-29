package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
	"github.com/tmeazell1/marmalade/internal/tracing"
)

type tracedRegistry struct{ url string }

func (tracedRegistry) Definitions(tools.Role) []tools.Definition {
	return []tools.Definition{{Name: "get_service_health", Parameters: json.RawMessage(`{"type":"object"}`)}}
}
func (r tracedRegistry) Execute(ctx context.Context, _ tools.Role, _ string, _ json.RawMessage) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url+"/private-path?key=fake-secret", nil)
	if err != nil {
		return nil, err
	}
	client := httpclient.New(nil)
	data, err := client.Do(req, "Sonarr")
	return json.RawMessage(data), err
}
func (tracedRegistry) Redact(s string) string { return s }

type failedTraceWriter struct{}

func (failedTraceWriter) Write([]byte) (int, error) { return 0, errors.New("private disk error") }

type successfulTraceModel struct{ calls int }

func (m *successfulTraceModel) Complete(context.Context, agent.Request) (agent.Message, error) {
	m.calls++
	return agent.Message{Role: "assistant", Content: "private-answer"}, nil
}

func TestTraceWriteFailureFailsTurnAndBlocksFurtherCalls(t *testing.T) {
	model := &successfulTraceModel{}
	assistant, err := agent.New(model, metricRegistry{}, agent.Limits{MaxToolRounds: 1, MaxCallsPerRound: 1, MaxOutputTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	recorder := tracing.New(failedTraceWriter{})
	ctx := tracing.With(context.Background(), recorder)
	answer, err := assistant.Run(ctx, tools.Admin, "private-prompt")
	if err == nil || answer != "" || strings.Contains(err.Error(), "private") {
		t.Fatalf("trace failure returned a successful or private answer: %q %v", answer, err)
	}
	if _, err := assistant.Run(ctx, tools.Admin, "second request"); err == nil || model.calls != 1 {
		t.Fatalf("new model call was not blocked after trace failure: calls=%d err=%v", model.calls, err)
	}
	_ = recorder.Close(context.Background())
}

func TestTraceConnectsSyntheticTurnWithoutPrivateData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"complete","data":{"title":"private-title"}}`)
	}))
	defer server.Close()
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "budget.sqlite"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	requests := 0
	model, err := openai.New("fake-secret", "gpt-6-luna", ledger, &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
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
	assistant, err := agent.New(model, tracedRegistry{server.URL}, agent.Limits{MaxToolRounds: 2, MaxCallsPerRound: 1, MaxOutputTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	var logs strings.Builder
	model.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	recorder := tracing.New(&output)
	ctx, command := tracing.Start(tracing.With(context.Background(), recorder), tracing.Command)
	tracing.Set(command, "command", "chat")
	_, traces, err := assistant.NewSession().AskWithTrace(ctx, tools.Admin, "private-prompt")
	if err != nil {
		t.Fatal(err)
	}
	tracing.Finish(command, "success")
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fake-secret", "private-path", "private-title", "private-answer", "private-prompt", server.URL} {
		if strings.Contains(output.String(), private) {
			t.Fatalf("trace leaked %q", private)
		}
	}
	type event struct {
		Name, TraceID, SpanID, ParentID string
		Attributes                      map[string]string
	}
	byName := map[string][]event{}
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		var raw struct {
			Name       string            `json:"name"`
			TraceID    string            `json:"trace_id"`
			SpanID     string            `json:"span_id"`
			ParentID   string            `json:"parent_span_id"`
			Attributes map[string]string `json:"attributes"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatal(err)
		}
		byName[raw.Name] = append(byName[raw.Name], event(raw))
	}
	for name, count := range map[string]int{"command": 1, "agent.turn": 1, "model.request": 2, "tool.call": 1, "service.request": 1} {
		if len(byName[name]) != count {
			t.Fatalf("%s spans = %d, want %d", name, len(byName[name]), count)
		}
	}
	root, turn, tool, service := byName["command"][0], byName["agent.turn"][0], byName["tool.call"][0], byName["service.request"][0]
	if root.ParentID != "" || turn.ParentID != root.SpanID || tool.ParentID != turn.SpanID || service.ParentID != tool.SpanID {
		t.Fatalf("incorrect hierarchy: %+v %+v %+v %+v", root, turn, tool, service)
	}
	for _, modelSpan := range byName["model.request"] {
		if modelSpan.ParentID != turn.SpanID || modelSpan.TraceID != root.TraceID {
			t.Fatalf("incorrect model parent: %+v", modelSpan)
		}
	}
	if service.TraceID != root.TraceID {
		t.Fatal("service span has a different trace ID")
	}
	if len(traces) != 1 || turn.Attributes["turn_id"] != traces[0].TurnID || tool.Attributes["tool_id"] != traces[0].ID {
		t.Fatal("turn and tool spans do not match tool trace IDs")
	}
	logIDs := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var log struct {
			ID string `json:"request_id"`
		}
		if err := json.Unmarshal([]byte(line), &log); err != nil {
			t.Fatal(err)
		}
		logIDs[log.ID] = true
	}
	for _, modelSpan := range byName["model.request"] {
		if id := modelSpan.Attributes["model_request_id"]; id == "" || !logIDs[id] {
			t.Fatal("model span does not match model request log")
		}
	}
}
