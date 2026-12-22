package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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
