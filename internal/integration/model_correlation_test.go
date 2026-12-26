package integration

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type modelTransport func(*http.Request) (*http.Response, error)

func (t modelTransport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }

func TestModelLogCorrelatesWithRetainedReservation(t *testing.T) {
	ledger, err := budget.Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	client, err := openai.New("fake-key", "gpt-6-luna", ledger, &http.Client{Transport: modelTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private-title fake-key")
	})})
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	client.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	_, err = client.Complete(context.Background(), agent.Request{
		Messages:        []agent.Message{{Role: "user", Content: "private-prompt"}},
		Tools:           []tools.Definition{{Name: "get_service_health", Parameters: json.RawMessage(`{"type":"object"}`)}},
		MaxOutputTokens: 100,
	})
	if err == nil {
		t.Fatal("transport failure was not reported")
	}
	pending, err := ledger.Pending(context.Background())
	if err != nil || len(pending) != 1 || pending[0].RequestID == "" {
		t.Fatalf("reservation not retained: %+v %v", pending, err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(logs.String()), &event); err != nil {
		t.Fatal(err)
	}
	if event["request_id"] != pending[0].RequestID || event["outcome"] != "request_failed" {
		t.Fatalf("log and reservation do not correlate: %v %+v", event, pending)
	}
	for _, private := range []string{"fake-key", "private-title", "private-prompt"} {
		if strings.Contains(logs.String(), private) {
			t.Fatalf("model log leaked %q", private)
		}
	}
}
