package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/tools"
)

func TestSessionFollowupAndReset(t *testing.T) {
	model := &fakeModel{responses: []Message{
		toolCall("one", "get_service_health", `{"service":"sonarr"}`),
		{Role: "assistant", Content: "Sonarr reported a fake issue."},
		toolCall("two", "get_service_health", `{"service":"sonarr"}`),
		{Role: "assistant", Content: "The fake issue remains."},
		toolCall("three", "get_service_health", `{"service":"sonarr"}`),
		{Role: "assistant", Content: "Sonarr reported a fake issue."},
	}}
	a, err := New(model, &fakeRegistry{}, Limits{2, 2, 200})
	if err != nil {
		t.Fatal(err)
	}

	session := a.NewSession()
	ctx := context.Background()
	if _, err := session.Ask(ctx, tools.Admin, "Check Sonarr"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Ask(ctx, tools.Admin, "Is it still there?"); err != nil {
		t.Fatal(err)
	}
	prior := model.requests[2].Messages
	if len(prior) != 6 || !strings.Contains(prior[4].Content, "fake issue") || prior[5].Content != "Is it still there?" {
		t.Fatalf("follow-up did not include previous turn: %+v", prior)
	}
	if err := session.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Ask(ctx, tools.Admin, "Check again"); err != nil {
		t.Fatal(err)
	}
	if len(model.requests[4].Messages) != 2 {
		t.Fatal("reset retained previous conversation")
	}
}

func TestSessionAllowsAnswersWithoutToolCalls(t *testing.T) {
	model := &fakeModel{responses: []Message{
		{Role: "assistant", Content: "I can check service health. fake-secret"},
		{Role: "assistant", Content: "Check the service settings manually."},
	}}
	registry := &fakeRegistry{}
	a, err := New(model, registry, Limits{2, 2, 200})
	if err != nil {
		t.Fatal(err)
	}
	session := a.NewSession()
	answer, err := session.Ask(context.Background(), tools.Admin, "What tools do you have?")
	if err != nil || answer != "I can check service health. [REDACTED]" || registry.calls != 0 {
		t.Fatalf("direct answer=%q calls=%d err=%v", answer, registry.calls, err)
	}
	if _, err := session.Ask(context.Background(), tools.Admin, "How can I fix it manually?"); err != nil {
		t.Fatal(err)
	}
	messages := model.requests[1].Messages
	if len(messages) != 4 || messages[2].Content != answer || messages[3].Content != "How can I fix it manually?" {
		t.Fatalf("direct answer not retained for follow-up: %+v", messages)
	}
	if len(model.requests[0].Tools) != 1 || model.requests[0].Tools[0].Name != "get_service_health" {
		t.Fatal("tool definitions not provided for direct answer")
	}
}
