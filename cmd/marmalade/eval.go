package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/budget"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/eval"
)

// evalHTTPClient lets tests replace the network; nil uses the default client.
var evalHTTPClient *http.Client

const evalTimeout = 20 * time.Minute

func runEval(ctx context.Context, cfg config.Config, o options, out, errOut io.Writer) int {
	corpus, err := eval.LoadCorpus()
	if err != nil {
		report(errOut, "Evaluation corpus error:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, evalTimeout)
	defer cancel()

	var (
		result   eval.Report
		counting *eval.CountingBudget
	)
	if !o.live {
		result, err = eval.RunAll(ctx, corpus, "scripted", "", func(s eval.Scenario) agent.Model { return eval.NewScripted(s.Script) }, o.scenario)
	} else {
		model := cfg.OpenAIModel
		if model == "" {
			model = "gpt-6-luna"
		}
		if cfg.OpenAIKey == "" || !budget.SupportsModel(model) {
			report(errOut, "A live run needs OPENAI_API_KEY, OPENAI_MONTHLY_BUDGET_USD, and a model with a budget pricing profile.")
			return 1
		}
		count := 0
		for _, s := range corpus.Scenarios {
			if !s.ScriptedOnly && (o.scenario == "" || o.scenario == s.ID) {
				count++
			}
		}
		maxRequests := count * (eval.Limits.MaxToolRounds + 1)
		perRequest := budget.MaxReservationUSD(eval.Limits.MaxOutputTokens)
		preflight := out
		if o.jsonOutput {
			preflight = errOut
		}
		report(preflight, fmt.Sprintf("Live evaluation: %d scenario(s) with %s. Only synthetic prompts and fixture data are sent to OpenAI.", count, model))
		report(preflight, fmt.Sprintf("Worst case %d model requests, each reserving up to $%.3f against your monthly budget; actual cost is usually far lower.", maxRequests, perRequest))
		if !o.confirm {
			report(errOut, "Add --confirm to run it.")
			return 2
		}
		path, pathErr := dataPath(o.budgetPath, "budget.sqlite")
		if pathErr != nil {
			report(errOut, "Budget error:", pathErr)
			return 1
		}
		ledger, openErr := budget.Open(path, cfg.OpenAIMonthlyBudgetUSD)
		if openErr != nil {
			report(errOut, "Budget error:", openErr)
			return 1
		}
		defer func() {
			if err := ledger.Close(); err != nil {
				report(errOut, "Could not close budget database:", err)
			}
		}()
		counting = &eval.CountingBudget{Inner: ledger}
		client, clientErr := openai.New(cfg.OpenAIKey, model, counting, evalHTTPClient)
		if clientErr != nil {
			report(errOut, "Model configuration error:", clientErr)
			return 1
		}
		client.Logger = slog.New(slog.NewJSONHandler(errOut, nil))
		outcomes := &eval.ModelOutcomes{}
		client.Metrics = outcomes
		result, err = eval.RunAll(ctx, corpus, "live", model, func(eval.Scenario) agent.Model { return client }, o.scenario)
		requests, input, output := counting.Totals()
		failures := outcomes.ProviderFailures()
		estimate, estimateErr := budget.EstimateReportedUsageUSD(input, output)
		if estimateErr != nil {
			report(errOut, "Evaluation usage error:", estimateErr)
			return 1
		}
		result.InputTokens, result.OutputTokens = input, output
		result.UsageRequests, result.ProviderFailures, result.EstimatedUsageUSD = &requests, &failures, &estimate
	}
	if err != nil {
		report(errOut, "Evaluation error:", err)
		return 1
	}

	if o.jsonOutput {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(result)
	} else {
		err = result.Write(out)
	}
	if err != nil {
		report(errOut, "Could not write report:", err)
		return 1
	}
	if result.Passed != result.Total {
		return 1
	}
	return 0
}
