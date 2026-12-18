package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/tools"
)

type fakeRegistry struct{ calls int }

func (*fakeRegistry) Definitions(role tools.Role) []tools.Definition {
	if role != tools.Admin {
		return nil
	}
	return []tools.Definition{{Name: "get_service_health", Parameters: json.RawMessage(`{"type":"object"}`)}}
}

func (r *fakeRegistry) Execute(_ context.Context, _ tools.Role, _ string, raw json.RawMessage) (json.RawMessage, error) {
	r.calls++
	if string(raw) != `{"service":"sonarr"}` {
		return nil, errors.New("invalid arguments")
	}
	return json.RawMessage(`{"source":"sonarr","data":{"warning":"fake issue"}}`), nil
}

func (*fakeRegistry) Redact(s string) string {
	return strings.ReplaceAll(s, "fake-secret", "[REDACTED]")
}

type fakeModel struct {
	responses []Message
	requests  []Request
	err       error
}

func (m *fakeModel) Complete(_ context.Context, request Request) (Message, error) {
	copy := request
	copy.Messages = append([]Message(nil), request.Messages...)
	m.requests = append(m.requests, copy)
	if m.err != nil {
		return Message{}, m.err
	}
	if len(m.responses) == 0 {
		return Message{}, errors.New("no fake response")
	}
	next := m.responses[0]
	m.responses = m.responses[1:]
	return next, nil
}

func toolCall(id, name, args string) Message {
	return Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: name, Arguments: json.RawMessage(args)}}}
}

func TestAgentUsesToolResultsAndRedacts(t *testing.T) {
	model := &fakeModel{responses: []Message{
		toolCall("call_1", "get_service_health", `{"service":"sonarr"}`),
		{Role: "assistant", Content: "Sonarr reported a fake issue; fake-secret is redacted."},
	}}
	registry := &fakeRegistry{}
	a, err := New(model, registry, Limits{MaxToolRounds: 2, MaxCallsPerRound: 2, MaxOutputTokens: 200})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := a.Run(context.Background(), tools.Admin, "Check Sonarr; fake-secret")
	if err != nil || strings.Contains(answer, "fake-secret") || registry.calls != 1 {
		t.Fatalf("answer=%q calls=%d err=%v", answer, registry.calls, err)
	}
	if len(model.requests) != 2 || strings.Contains(model.requests[0].Messages[1].Content, "fake-secret") {
		t.Fatal("secret was sent in user prompt")
	}
	messages := model.requests[1].Messages
	if len(messages) != 4 || messages[3].Role != "tool" || messages[3].ToolCallID != "call_1" || !strings.Contains(messages[3].Content, "fake issue") {
		t.Fatalf("tool evidence was not provided to model: %+v", messages)
	}
}

func TestAgentRejectsInvalidCallsAndUngroundedAnswers(t *testing.T) {
	cases := []struct {
		name     string
		role     tools.Role
		response Message
		want     string
	}{
		{"role", "viewer", Message{}, "access denied"},
		{"unknown", tools.Admin, toolCall("call_1", "delete_media", `{}`), "unauthorized"},
		{"id", tools.Admin, toolCall("../bad", "get_service_health", `{}`), "unauthorized"},
		{"secret", tools.Admin, toolCall("call_1", "get_service_health", `{"service":"fake-secret"}`), "unauthorized"},
		{"malformed", tools.Admin, toolCall("call_1", "get_service_health", `{`), "tool get_service_health failed"},
		{"no_evidence", tools.Admin, Message{Role: "assistant", Content: "Everything is healthy."}, "evidence-based"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registry := &fakeRegistry{}
			a, err := New(&fakeModel{responses: []Message{tc.response}}, registry, Limits{1, 1, 200})
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.Run(context.Background(), tc.role, "Check status")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
			if tc.name != "malformed" && registry.calls != 0 {
				t.Fatal("invalid request reached a tool")
			}
		})
	}
}

func TestAgentEnforcesRoundAndCallLimits(t *testing.T) {
	t.Run("rounds", func(t *testing.T) {
		registry := &fakeRegistry{}
		model := &fakeModel{responses: []Message{
			toolCall("one", "get_service_health", `{"service":"sonarr"}`),
			toolCall("two", "get_service_health", `{"service":"sonarr"}`),
		}}
		a, _ := New(model, registry, Limits{1, 1, 200})
		if _, err := a.Run(context.Background(), tools.Admin, "Check"); err == nil || !strings.Contains(err.Error(), "round limit") || registry.calls != 1 {
			t.Fatalf("round limit failed: %v, calls=%d", err, registry.calls)
		}
	})
	t.Run("batch", func(t *testing.T) {
		registry := &fakeRegistry{}
		call := ToolCall{ID: "one", Name: "get_service_health", Arguments: json.RawMessage(`{"service":"sonarr"}`)}
		a, _ := New(&fakeModel{responses: []Message{{Role: "assistant", ToolCalls: []ToolCall{call, call}}}}, registry, Limits{1, 1, 200})
		if _, err := a.Run(context.Background(), tools.Admin, "Check"); err == nil || !strings.Contains(err.Error(), "too many") || registry.calls != 0 {
			t.Fatalf("call limit failed: %v", err)
		}
	})
}

func TestAgentPropagatesProviderFailure(t *testing.T) {
	a, _ := New(&fakeModel{err: errors.New("rate limited")}, &fakeRegistry{}, Limits{1, 1, 200})
	if _, err := a.Run(context.Background(), tools.Admin, "Check"); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("provider failure lost: %v", err)
	}
}
