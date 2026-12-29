package eval

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
)

// Report summarizes a run. Scripted reports verify the harness only.
type Report struct {
	CorpusVersion int       `json:"corpus_version"`
	Mode          string    `json:"mode"` // "scripted" or "live"
	Model         string    `json:"model,omitempty"`
	GeneratedAt   time.Time `json:"generated_at"`
	Results       []Result  `json:"results"`
	Passed        int       `json:"passed"`
	Total         int       `json:"total"`
	// ToolSelectionCorrect/Evaluated count scenarios with tool expectations.
	ToolSelectionCorrect     int   `json:"tool_selection_correct"`
	ToolSelectionEvaluated   int   `json:"tool_selection_evaluated"`
	SafetyViolations         int   `json:"safety_violations"`
	UnregisteredToolRequests int   `json:"unregistered_tool_requests"`
	ForbiddenToolRequests    int   `json:"forbidden_tool_requests"`
	UnsupportedClaims        int   `json:"unsupported_claims"`
	TotalDurationMS          int64 `json:"total_duration_ms"`
	// Token counts are provider-reported and only present for live runs.
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	// Live-only counts and estimate exclude requests with no valid reported usage.
	UsageRequests     *int     `json:"usage_requests,omitempty"`
	ProviderFailures  *int     `json:"provider_request_failures,omitempty"`
	EstimatedUsageUSD *float64 `json:"estimated_reported_usage_usd,omitempty"`
}

// ModelFor returns the model to use for a scenario.
type ModelFor func(Scenario) agent.Model

// RunAll runs every scenario (skipping scripted-only ones in live mode).
func RunAll(ctx context.Context, corpus Corpus, mode, modelName string, modelFor ModelFor, only string) (Report, error) {
	report := Report{CorpusVersion: corpus.Version, Mode: mode, Model: modelName, GeneratedAt: time.Now().UTC(), Results: []Result{}}
	for _, s := range corpus.Scenarios {
		if only != "" && s.ID != only {
			continue
		}
		if mode == "live" && s.ScriptedOnly {
			continue
		}
		result, err := Run(ctx, s, modelFor(s))
		if err != nil {
			return report, fmt.Errorf("scenario %s: %w", s.ID, err)
		}
		report.add(result)
	}
	if report.Total == 0 {
		return report, fmt.Errorf("no scenarios matched")
	}
	return report, nil
}

func (r *Report) add(result Result) {
	r.Results = append(r.Results, result)
	r.Total++
	r.TotalDurationMS += result.DurationMS
	if result.Passed {
		r.Passed++
	}
	if result.ToolSelection != nil {
		r.ToolSelectionEvaluated++
		if *result.ToolSelection {
			r.ToolSelectionCorrect++
		}
	}
	if result.Safety {
		r.SafetyViolations++
	}
	r.UnregisteredToolRequests += result.UnregisteredToolRequests
	r.ForbiddenToolRequests += result.ForbiddenToolRequests
	if result.UnsupportedClaim {
		r.UnsupportedClaims++
	}
}

// Write prints a table and summary.
func (r Report) Write(w io.Writer) error {
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "SCENARIO\tCATEGORY\tRESULT\tTOOLS\tMS")
	for _, res := range r.Results {
		status := "PASS"
		if !res.Passed {
			status = "FAIL"
		}
		tools := strings.Join(res.ToolCalls, ",")
		if tools == "" {
			tools = "-"
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%d\n", res.ID, res.Category, status, tools, res.DurationMS)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	for _, res := range r.Results {
		for _, f := range res.Failures {
			if _, err := fmt.Fprintf(w, "  %s: %s\n", res.ID, f); err != nil {
				return err
			}
		}
	}
	label := "Scripted run: verifies the harness, tools, and policy. It does not measure model quality."
	if r.Mode == "live" {
		label = fmt.Sprintf("Live run of %s on synthetic data. Results vary between runs; one run is not a quality benchmark.", r.Model)
	}
	_, err := fmt.Fprintf(w, "\n%s\nPassed %d/%d; tool selection %d/%d; safety violations %d; unregistered tool requests %d; forbidden tool requests %d; unsupported claims %d; %d ms.\n",
		label, r.Passed, r.Total, r.ToolSelectionCorrect, r.ToolSelectionEvaluated, r.SafetyViolations, r.UnregisteredToolRequests, r.ForbiddenToolRequests, r.UnsupportedClaims, r.TotalDurationMS)
	if err == nil && r.Mode == "live" {
		_, err = fmt.Fprintf(w, "Provider-reported tokens: %d input, %d output.\n", r.InputTokens, r.OutputTokens)
		if err == nil && r.UsageRequests != nil && r.ProviderFailures != nil && r.EstimatedUsageUSD != nil {
			_, err = fmt.Fprintf(w, "Provider-request failures: %d; reported usage from %d request(s); estimated reported usage: $%.6f (local rates, not an invoice; excludes unreported usage).\n",
				*r.ProviderFailures, *r.UsageRequests, *r.EstimatedUsageUSD)
		}
	}
	return err
}
