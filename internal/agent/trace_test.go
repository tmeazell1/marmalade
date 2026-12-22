package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/tools"
)

func TestToolTraceReportsOutcomeWithoutArgumentsOrResults(t *testing.T) {
	model := &fakeModel{responses: []Message{
		toolCall("one", "get_service_health", `{"service":"sonarr"}`),
		{Role: "assistant", Content: "A warning was reported."},
	}}
	a, err := New(model, &fakeRegistry{}, Limits{1, 1, 200})
	if err != nil {
		t.Fatal(err)
	}
	answer, traces, err := a.NewSession().AskWithTrace(context.Background(), tools.Admin, "Check")
	if err != nil || answer == "" || len(traces) != 1 || traces[0].Name != "get_service_health" || traces[0].Source != "sonarr" || traces[0].Status != "completed" {
		t.Fatalf("unexpected trace: %+v, %v", traces, err)
	}
	raw, err := json.Marshal(traces)
	if err != nil || strings.Contains(string(raw), "fake issue") || strings.Contains(string(raw), `"service"`) {
		t.Fatalf("trace exposed tool inputs or output: %s, %v", raw, err)
	}
}

func TestToolTraceSurvivesToolFailure(t *testing.T) {
	model := &fakeModel{responses: []Message{toolCall("one", "get_service_health", `{"service":"radarr"}`)}}
	a, err := New(model, &fakeRegistry{}, Limits{1, 1, 200})
	if err != nil {
		t.Fatal(err)
	}
	_, traces, err := a.NewSession().AskWithTrace(context.Background(), tools.Admin, "Check")
	if err == nil || len(traces) != 1 || traces[0].Status != "failed" || traces[0].Source != "radarr" {
		t.Fatalf("missing failure trace: %+v, %v", traces, err)
	}
}

func TestToolTraceOmitsUnknownSources(t *testing.T) {
	if got := traceSource("/private/title"); got != "" {
		t.Fatalf("unexpected private source %q", got)
	}
}

type idModel struct {
	responses []Message
	modelIDs  []string
	turnIDs   []string
}

func (m *idModel) Complete(ctx context.Context, _ Request) (Message, error) {
	m.modelIDs = append(m.modelIDs, obs.ID(ctx, obs.Model))
	m.turnIDs = append(m.turnIDs, obs.ID(ctx, obs.Turn))
	next := m.responses[0]
	m.responses = m.responses[1:]
	return next, nil
}

type idRegistry struct {
	fakeRegistry
	toolIDs []string
}

func (r *idRegistry) Execute(ctx context.Context, role tools.Role, name string, raw json.RawMessage) (json.RawMessage, error) {
	r.toolIDs = append(r.toolIDs, obs.ID(ctx, obs.Tool))
	return r.fakeRegistry.Execute(ctx, role, name, raw)
}

func TestCorrelationIDsLinkTurnsModelRequestsAndTools(t *testing.T) {
	call := func(id string) ToolCall {
		return ToolCall{ID: id, Name: "get_service_health", Arguments: json.RawMessage(`{"service":"sonarr"}`)}
	}
	model := &idModel{responses: []Message{
		{Role: "assistant", ToolCalls: []ToolCall{call("one"), call("two")}},
		{Role: "assistant", Content: "First answer."},
		{Role: "assistant", Content: "Second answer."},
	}}
	registry := &idRegistry{}
	a, err := New(model, registry, Limits{2, 2, 200})
	if err != nil {
		t.Fatal(err)
	}
	session := a.NewSession()
	_, first, err := session.AskWithTrace(context.Background(), tools.Admin, "Check")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.AskWithTrace(context.Background(), tools.Admin, "Again"); err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID == first[1].ID || first[0].TurnID == "" || first[0].TurnID != first[1].TurnID {
		t.Fatalf("tool traces are not correlated: %+v", first)
	}
	if registry.toolIDs[0] != first[0].ID || registry.toolIDs[1] != first[1].ID {
		t.Fatal("trace IDs differ from the IDs seen by the tool executor")
	}
	if model.turnIDs[0] != first[0].TurnID || model.turnIDs[1] != first[0].TurnID || model.turnIDs[2] == first[0].TurnID {
		t.Fatalf("turn IDs are not stable within a turn and unique across turns: %v", model.turnIDs)
	}
	if model.modelIDs[0] == "" || model.modelIDs[0] == model.modelIDs[1] || model.modelIDs[1] == model.modelIDs[2] {
		t.Fatalf("model request IDs are not unique: %v", model.modelIDs)
	}
}
