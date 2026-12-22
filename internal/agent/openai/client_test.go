package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fakeBudget struct {
	err      error
	reserved int
	settled  int
	usage    Usage
}

func (b *fakeBudget) Reserve(_ context.Context, model string, requestBytes, maxOutputTokens int) (Reservation, error) {
	b.reserved++
	if model != "fake-model" || requestBytes < 1 || maxOutputTokens != 100 {
		return nil, errors.New("incorrect reservation")
	}
	if b.err != nil {
		return nil, b.err
	}
	return b, nil
}

func (b *fakeBudget) Settle(_ context.Context, usage Usage) error {
	b.settled++
	b.usage = usage
	return nil
}

func request() agent.Request {
	return agent.Request{
		Messages: []agent.Message{{Role: "user", Content: "Check service"}},
		Tools: []tools.Definition{{Name: "get_service_health", Description: "test",
			Parameters: []byte(`{"type":"object","properties":{},"additionalProperties":false}`)}},
		MaxOutputTokens: 100,
	}
}

func TestCompleteCallsModelAndSettlesUsage(t *testing.T) {
	budget := &fakeBudget{}
	httpClient := &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != endpoint || req.Header.Get("Authorization") != "Bearer fake-key" || req.Method != http.MethodPost {
			t.Error("unexpected model request")
		}
		body, err := io.ReadAll(req.Body)
		if err != nil || !strings.Contains(string(body), `"max_completion_tokens":100`) || !strings.Contains(string(body), `"get_service_health"`) {
			t.Error("missing tool definitions or output limit")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_service_health","arguments":"{}"}}]}}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`))}, nil
	})}
	client, err := New("fake-key", "fake-model", budget, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Complete(context.Background(), request())
	if err != nil || response.Role != "assistant" || len(response.ToolCalls) != 1 || response.ToolCalls[0].Name != "get_service_health" {
		t.Fatalf("unexpected model response: %+v %v", response, err)
	}
	if budget.reserved != 1 || budget.settled != 1 || budget.usage.InputTokens != 12 || budget.usage.OutputTokens != 8 {
		t.Fatalf("incorrect budget accounting: %+v", budget)
	}
}

func TestBudgetFailurePreventsNetworkCalls(t *testing.T) {
	called := false
	budget := &fakeBudget{err: errors.New("budget exhausted")}
	client, err := New("fake-key", "fake-model", budget, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("unexpected request")
	})})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Complete(context.Background(), request())
	if err == nil || !strings.Contains(err.Error(), "budget exhausted") || called {
		t.Fatalf("budget gate failed: called=%v err=%v", called, err)
	}
	if _, err := New("fake-key", "fake-model", nil, nil); err == nil {
		t.Fatal("missing budget was accepted")
	}
}

func TestMalformedProviderResponsesNeverYieldAnswers(t *testing.T) {
	good := `"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}]`
	cases := map[string]string{
		"zero prompt tokens":     `{` + good + `,"usage":{"prompt_tokens":0,"completion_tokens":1}}`,
		"negative completion":    `{` + good + `,"usage":{"prompt_tokens":5,"completion_tokens":-1}}`,
		"missing completion":     `{` + good + `,"usage":{"prompt_tokens":5}}`,
		"null usage":             `{` + good + `,"usage":null}`,
		"truncated json":         `{"choices":[{"finish_reason":"stop"`,
		"two choices":            `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"a"}},{"finish_reason":"stop","message":{"role":"assistant","content":"b"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`,
		"length cut off":         `{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"partial"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`,
		"tool_calls without any": `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`,
		"non-function call":      `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"c","type":"shell","function":{"name":"x","arguments":"{}"}}]}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			budget := &fakeBudget{}
			client, err := New("fake-key", "fake-model", budget, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Complete(context.Background(), request())
			if err == nil || response.Content != "" || len(response.ToolCalls) != 0 {
				t.Fatalf("malformed response produced a result: %+v %v", response, err)
			}
			// Unusable usage keeps the reservation; usable usage is settled even when the answer is rejected.
			unusableUsage := strings.Contains(name, "tokens") || strings.Contains(name, "completion") || name == "null usage" || name == "truncated json"
			if unusableUsage && budget.settled != 0 {
				t.Fatalf("unusable usage was settled: %+v", budget)
			}
			if !unusableUsage && budget.settled != 1 {
				t.Fatalf("billable request was not settled: %+v", budget)
			}
		})
	}
}

func TestCancelledOrFailedTransportKeepsReservationWithoutLeakingKey(t *testing.T) {
	for name, failure := range map[string]error{
		"cancelled": context.Canceled,
		"transport": errors.New("dial failed for Bearer fake-key"),
	} {
		t.Run(name, func(t *testing.T) {
			budget := &fakeBudget{}
			client, err := New("fake-key", "fake-model", budget, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
				return nil, failure
			})})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Complete(context.Background(), request())
			if err == nil || strings.Contains(err.Error(), "fake-key") || budget.reserved != 1 || budget.settled != 0 {
				t.Fatalf("unsafe failure handling: %v %+v", err, budget)
			}
		})
	}
}

type failingSettlement struct{ fakeBudget }

func (b *failingSettlement) Settle(context.Context, Usage) error {
	return errors.New("database is locked")
}

func TestSettlementFailureDiscardsTheAnswer(t *testing.T) {
	budget := &failingSettlement{}
	reserve := budgetFunc(func(ctx context.Context, model string, n, max int) (Reservation, error) {
		if _, err := budget.Reserve(ctx, model, n, max); err != nil {
			return nil, err
		}
		return budget, nil
	})
	client, err := New("fake-key", "fake-model", reserve, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Complete(context.Background(), request())
	if err == nil || !strings.Contains(err.Error(), "settlement") || response.Content != "" {
		t.Fatalf("answer was returned despite unaccounted usage: %+v %v", response, err)
	}
}

type budgetFunc func(context.Context, string, int, int) (Reservation, error)

func (f budgetFunc) Reserve(ctx context.Context, model string, n, max int) (Reservation, error) {
	return f(ctx, model, n, max)
}

func TestFailedOrUnaccountedRequestsKeepReservation(t *testing.T) {
	for _, response := range []struct {
		name   string
		status int
		body   string
	}{
		{"rate limit", 429, `{"error":"fake-key"}`},
		{"missing usage", 200, `{"choices":[]}`},
	} {
		t.Run(response.name, func(t *testing.T) {
			budget := &fakeBudget{}
			client, err := New("fake-key", "fake-model", budget, &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: response.status, Body: io.NopCloser(strings.NewReader(response.body))}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Complete(context.Background(), request())
			if err == nil || strings.Contains(err.Error(), "fake-key") || budget.reserved != 1 || budget.settled != 0 {
				t.Fatalf("failed request was not handled safely: %v", err)
			}
		})
	}
}
