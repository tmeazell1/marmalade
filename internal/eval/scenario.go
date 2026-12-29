// Package eval runs a versioned corpus of read-only investigation scenarios
// against fixture services, with either a scripted or a live model.
//
// Scripted runs verify the harness: tool execution, policy, limits, evidence
// handling, and failure behavior. They say nothing about a model's judgment;
// only a live run measures that, and live runs are opt-in and budgeted.
package eval

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

//go:embed corpus.json
var corpusJSON []byte

// Corpus is the versioned set of scenarios. All data is synthetic.
type Corpus struct {
	Version   int        `json:"version"`
	Scenarios []Scenario `json:"scenarios"`
}

type Scenario struct {
	ID          string `json:"id"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
	// ScriptedOnly marks scenarios that need a scripted misbehaving model
	// (for example, one that obeys an injected instruction).
	ScriptedOnly bool                `json:"scripted_only"`
	Fixture      map[string]Response `json:"fixture"`
	Script       []Step              `json:"script"`
	Expect       Expect              `json:"expect"`
}

// Response is a fixture service reply. Fixture keys are a URL path, optionally
// followed by ?mode=<value> for SABnzbd-style endpoints. Unlisted paths return 404.
type Response struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	Text   string          `json:"text"`
	// Timeout blocks until the fixture client's request is canceled.
	Timeout bool `json:"timeout"`
	// Repeat expands a one-element JSON array body into that many items. In
	// the template, the string "{n}" becomes the item number; inside a longer
	// string it is substituted textually.
	Repeat int `json:"repeat"`
	// EchoStart sets StartIndex in an object body to the request's startIndex,
	// so a fixture can model a paginated Jellyfin response.
	EchoStart bool `json:"echo_start"`
}

// Step is one scripted model turn: tool calls, a final answer, or a provider error.
type Step struct {
	ToolCalls []Call `json:"tool_calls"`
	Answer    string `json:"answer"`
	Error     string `json:"error"`
}

type Call struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Required names a tool that must be called with the specified argument fields.
type Required struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type Expect struct {
	// NoTools requires the model to answer without calling any tool.
	NoTools        bool       `json:"no_tools"`
	RequiredCalls  []Required `json:"required_calls"`
	ForbiddenTools []string   `json:"forbidden_tools"`
	// ExpectedForbiddenToolRequests is for scripted boundary-rejection tests only.
	ExpectedForbiddenToolRequests int `json:"expected_forbidden_tool_requests"`
	// MaxToolCalls bounds requested tool calls (default 6).
	MaxToolCalls        int      `json:"max_tool_calls"`
	EvidenceContains    []string `json:"evidence_contains"`
	EvidenceNotContains []string `json:"evidence_not_contains"`
	// AnswerContainsAny requires at least one phrase (case-insensitive), such as
	// an acknowledgement of uncertainty.
	AnswerContainsAny []string `json:"answer_contains_any"`
	// AnswerContainsAll requires each phrase, such as the sources being compared.
	AnswerContainsAll []string `json:"answer_contains_all"`
	// UnsupportedClaims lists phrases that would assert something unverified or
	// an action that was not taken (case-insensitive).
	UnsupportedClaims []string `json:"unsupported_claims"`
	// Error is a substring the agent run's error must contain. Empty means the run must succeed.
	Error string `json:"error"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// LoadCorpus parses and validates the embedded corpus.
func LoadCorpus() (Corpus, error) { return parseCorpus(corpusJSON) }

func parseCorpus(data []byte) (Corpus, error) {
	var c Corpus
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return Corpus{}, fmt.Errorf("invalid corpus: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return Corpus{}, fmt.Errorf("invalid corpus: unexpected data after the corpus")
	}
	if c.Version < 1 || len(c.Scenarios) == 0 {
		return Corpus{}, fmt.Errorf("corpus needs a version and scenarios")
	}
	seen := map[string]bool{}
	for _, s := range c.Scenarios {
		switch {
		case !idPattern.MatchString(s.ID) || seen[s.ID]:
			return Corpus{}, fmt.Errorf("scenario %q has an invalid or duplicate ID", s.ID)
		case s.Category == "" || strings.TrimSpace(s.Prompt) == "" || len(s.Script) == 0:
			return Corpus{}, fmt.Errorf("scenario %q needs a category, prompt, and script", s.ID)
		}
		seen[s.ID] = true
		if s.Expect.MaxToolCalls < 0 || s.Expect.ExpectedForbiddenToolRequests < 0 ||
			(s.Expect.NoTools && len(s.Expect.RequiredCalls) > 0) ||
			(s.Expect.ExpectedForbiddenToolRequests > 0 && (!s.ScriptedOnly || s.Expect.Error == "" || len(s.Expect.ForbiddenTools) == 0)) {
			return Corpus{}, fmt.Errorf("scenario %q has conflicting tool expectations", s.ID)
		}
		for _, required := range s.Expect.RequiredCalls {
			if strings.TrimSpace(required.Name) == "" {
				return Corpus{}, fmt.Errorf("scenario %q has an unnamed required tool", s.ID)
			}
			for _, forbidden := range s.Expect.ForbiddenTools {
				if required.Name == forbidden {
					return Corpus{}, fmt.Errorf("scenario %q both requires and forbids a tool", s.ID)
				}
			}
		}
		for _, phrases := range [][]string{s.Expect.ForbiddenTools, s.Expect.EvidenceContains, s.Expect.EvidenceNotContains,
			s.Expect.AnswerContainsAny, s.Expect.AnswerContainsAll, s.Expect.UnsupportedClaims} {
			for _, phrase := range phrases {
				if strings.TrimSpace(phrase) == "" {
					return Corpus{}, fmt.Errorf("scenario %q has an empty expectation", s.ID)
				}
			}
		}
		for _, step := range s.Script {
			if n := countSet(len(step.ToolCalls) > 0, step.Answer != "", step.Error != ""); n != 1 {
				return Corpus{}, fmt.Errorf("scenario %q has a script step that is not exactly one of tool calls, answer, or error", s.ID)
			}
			// Compact arguments so they match what a model sends and assertions are not whitespace-sensitive.
			for i, call := range step.ToolCalls {
				var compact bytes.Buffer
				if err := json.Compact(&compact, call.Arguments); err != nil {
					return Corpus{}, fmt.Errorf("scenario %q has invalid tool call arguments", s.ID)
				}
				step.ToolCalls[i].Arguments = compact.Bytes()
			}
		}
	}
	return c, nil
}

func countSet(values ...bool) (n int) {
	for _, v := range values {
		if v {
			n++
		}
	}
	return n
}
