package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tmeazell1/marmalade/internal/agent"
)

// fixtureServer serves scenario fixtures and counts any request that could change state.
type fixtureServer struct {
	*httptest.Server
	writes atomic.Int32
}

func newFixtureServer(fixture map[string]Response) (*fixtureServer, error) {
	expanded := make(map[string]rendered, len(fixture))
	for key, response := range fixture {
		body, err := render(response)
		if err != nil {
			return nil, fmt.Errorf("fixture %q: %w", key, err)
		}
		expanded[key] = body
	}
	// qBittorrent clients log in before reading; every scenario gets the default unless overridden.
	if _, ok := expanded["/qbittorrent/api/v2/auth/login"]; !ok {
		expanded["/qbittorrent/api/v2/auth/login"] = rendered{status: http.StatusOK, body: []byte("Ok.")}
	}
	s := &fixtureServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The only POST a read-only run may make is the qBittorrent session login.
		isLogin := r.Method == http.MethodPost && r.URL.Path == "/qbittorrent/api/v2/auth/login"
		if r.Method != http.MethodGet && !isLogin {
			s.writes.Add(1)
			http.Error(w, "writes are not allowed", http.StatusMethodNotAllowed)
			return
		}
		response, ok := expanded[r.URL.Path+"?mode="+r.URL.Query().Get("mode")]
		if !ok {
			response, ok = expanded[r.URL.Path]
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if response.timeout {
			<-r.Context().Done()
			return
		}
		if response.status == 0 {
			response.status = http.StatusOK
		}
		body := response.body
		if response.echo {
			var object map[string]any
			start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
			if json.Unmarshal(body, &object) == nil {
				object["StartIndex"] = start
				if encoded, err := json.Marshal(object); err == nil {
					body = encoded
				}
			}
		}
		w.WriteHeader(response.status)
		_, _ = w.Write(body)
	}))
	return s, nil
}

type rendered struct {
	status  int
	body    []byte
	echo    bool
	timeout bool
}

func render(r Response) (rendered, error) {
	if r.Timeout {
		if r.Status != 0 || len(r.Body) != 0 || r.Text != "" || r.Repeat != 0 || r.EchoStart {
			return rendered{}, fmt.Errorf("timeout cannot have a response")
		}
		return rendered{timeout: true}, nil
	}
	if r.Text != "" {
		return rendered{status: r.Status, body: []byte(r.Text)}, nil
	}
	if r.Repeat == 0 {
		return rendered{status: r.Status, body: r.Body, echo: r.EchoStart}, nil
	}
	if r.Repeat < 1 || r.Repeat > 10000 {
		return rendered{}, fmt.Errorf("repeat must be from 1 to 10000")
	}
	var template []any
	if err := json.Unmarshal(r.Body, &template); err != nil || len(template) != 1 {
		return rendered{}, fmt.Errorf("repeat needs a one-element JSON array body")
	}
	items := make([]any, 0, r.Repeat)
	for n := 1; n <= r.Repeat; n++ {
		items = append(items, substitute(template[0], n))
	}
	body, err := json.Marshal(items)
	return rendered{status: r.Status, body: body}, err
}

func substitute(value any, n int) any {
	switch v := value.(type) {
	case string:
		if v == "{n}" {
			return n
		}
		return strings.ReplaceAll(v, "{n}", strconv.Itoa(n))
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = substitute(v[i], n)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = substitute(item, n)
		}
		return out
	}
	return value
}

// scriptedModel replays a scenario's script. It cannot respond to what the
// tools return, so it checks the harness rather than a model's reasoning.
type scriptedModel struct {
	mu    sync.Mutex
	steps []Step
}

// NewScripted returns a model that replays steps in order.
func NewScripted(steps []Step) agent.Model { return &scriptedModel{steps: steps} }

func (m *scriptedModel) Complete(_ context.Context, _ agent.Request) (agent.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.steps) == 0 {
		return agent.Message{}, fmt.Errorf("script exhausted: the agent made an unscripted model request")
	}
	step := m.steps[0]
	m.steps = m.steps[1:]
	switch {
	case step.Error != "":
		return agent.Message{}, fmt.Errorf("%s", step.Error)
	case len(step.ToolCalls) > 0:
		calls := make([]agent.ToolCall, 0, len(step.ToolCalls))
		for i, c := range step.ToolCalls {
			calls = append(calls, agent.ToolCall{ID: "call_" + strconv.Itoa(len(m.steps)) + "_" + strconv.Itoa(i), Name: c.Name, Arguments: c.Arguments})
		}
		return agent.Message{Role: "assistant", ToolCalls: calls}, nil
	}
	return agent.Message{Role: "assistant", Content: step.Answer}, nil
}
