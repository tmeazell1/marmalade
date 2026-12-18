package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/config"
)

const endpoint = "https://api.openai.com/v1/chat/completions"

// Budget must durably reserve the worst-case cost before a request is sent.
// Unsettled reservations must remain charged when a request's outcome is unknown.
type Budget interface {
	Reserve(ctx context.Context, model string, requestBytes, maxOutputTokens int) (Reservation, error)
}

type Reservation interface {
	Settle(ctx context.Context, usage Usage) error
}

type Usage struct {
	InputTokens  int
	OutputTokens int
}

type Client struct {
	key    config.Secret
	model  string
	http   *http.Client
	budget Budget
}

func New(key config.Secret, model string, budget Budget, client *http.Client) (*Client, error) {
	if key == "" || strings.TrimSpace(model) == "" || len(model) > 128 || budget == nil {
		return nil, fmt.Errorf("OpenAI key, model, and durable budget are required")
	}
	if client == nil {
		client = &http.Client{}
	}
	copy := *client
	copy.Timeout = 45 * time.Second
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{key: key, model: model, http: &copy, budget: budget}, nil
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type call struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

type message struct {
	Role       string  `json:"role"`
	Content    *string `json:"content"`
	ToolCallID string  `json:"tool_call_id,omitempty"`
	ToolCalls  []call  `json:"tool_calls,omitempty"`
}

func (c *Client) Complete(ctx context.Context, input agent.Request) (agent.Message, error) {
	if input.MaxOutputTokens < 1 || input.MaxOutputTokens > 4096 || len(input.Messages) == 0 || len(input.Tools) == 0 {
		return agent.Message{}, fmt.Errorf("invalid model request")
	}
	messages := make([]message, 0, len(input.Messages))
	for _, m := range input.Messages {
		msg := message{Role: m.Role, ToolCallID: m.ToolCallID}
		if m.Content != "" || len(m.ToolCalls) == 0 {
			msg.Content = &m.Content
		}
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, call{ID: tc.ID, Type: "function", Function: functionCall{Name: tc.Name, Arguments: string(tc.Arguments)}})
		}
		messages = append(messages, msg)
	}
	type tool struct {
		Type     string `json:"type"`
		Function any    `json:"function"`
	}
	toolList := make([]tool, 0, len(input.Tools))
	for _, def := range input.Tools {
		toolList = append(toolList, tool{Type: "function", Function: def})
	}
	payload, err := json.Marshal(struct {
		Model               string    `json:"model"`
		Messages            []message `json:"messages"`
		Tools               []tool    `json:"tools"`
		MaxCompletionTokens int       `json:"max_completion_tokens"`
		ReasoningEffort     string    `json:"reasoning_effort"`
	}{c.model, messages, toolList, input.MaxOutputTokens, "none"})
	if err != nil || len(payload) > 256*1024 {
		return agent.Message{}, fmt.Errorf("invalid or oversized model request")
	}
	reservation, err := c.budget.Reserve(ctx, c.model, len(payload), input.MaxOutputTokens)
	if err != nil {
		return agent.Message{}, fmt.Errorf("budget authorization failed: %w", err)
	}
	if reservation == nil {
		return agent.Message{}, fmt.Errorf("budget authorization returned no reservation")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return agent.Message{}, fmt.Errorf("could not create model request")
	}
	req.Header.Set("Authorization", "Bearer "+string(c.key))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return agent.Message{}, fmt.Errorf("model request failed or timed out")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return agent.Message{}, fmt.Errorf("model returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return agent.Message{}, fmt.Errorf("invalid model response size")
	}
	var response struct {
		Choices []struct {
			Message      message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     *int `json:"prompt_tokens"`
			CompletionTokens *int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &response) != nil || response.Usage == nil || response.Usage.PromptTokens == nil || response.Usage.CompletionTokens == nil || *response.Usage.PromptTokens < 1 || *response.Usage.CompletionTokens < 0 {
		return agent.Message{}, fmt.Errorf("invalid model response or usage")
	}
	usage := Usage{InputTokens: *response.Usage.PromptTokens, OutputTokens: *response.Usage.CompletionTokens}
	if err := reservation.Settle(ctx, usage); err != nil {
		return agent.Message{}, fmt.Errorf("budget settlement failed: %w", err)
	}
	if len(response.Choices) != 1 || (response.Choices[0].FinishReason != "stop" && response.Choices[0].FinishReason != "tool_calls") {
		return agent.Message{}, fmt.Errorf("model response was incomplete or invalid")
	}
	msg := response.Choices[0].Message
	result := agent.Message{Role: msg.Role}
	if msg.Content != nil {
		result.Content = *msg.Content
	}
	for _, tc := range msg.ToolCalls {
		if tc.Type != "function" {
			return agent.Message{}, fmt.Errorf("unsupported model tool call")
		}
		result.ToolCalls = append(result.ToolCalls, agent.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments)})
	}
	if (response.Choices[0].FinishReason == "tool_calls") != (len(result.ToolCalls) > 0) {
		return agent.Message{}, fmt.Errorf("inconsistent model response")
	}
	return result, nil
}
