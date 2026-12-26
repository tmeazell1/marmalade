package eval

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type countingTestBudget struct{ settleErr error }

func (b *countingTestBudget) Reserve(context.Context, string, int, int) (openai.Reservation, error) {
	return b, nil
}
func (b *countingTestBudget) Settle(context.Context, openai.Usage) error { return b.settleErr }

func TestCountingBudgetCountsReportedUsageOnceEvenIfSettlementFails(t *testing.T) {
	inner := &countingTestBudget{settleErr: errors.New("settlement failed")}
	budget := &CountingBudget{Inner: inner}
	reservation, err := budget.Reserve(context.Background(), "fake", 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	usage := openai.Usage{InputTokens: 10, OutputTokens: 5}
	if err := reservation.Settle(context.Background(), usage); err == nil {
		t.Fatal("settlement failure was hidden")
	}
	if requests, input, output := budget.Totals(); requests != 1 || input != 10 || output != 5 {
		t.Fatalf("reported usage missing after failed settlement: %d %d %d", requests, input, output)
	}
	inner.settleErr = nil
	if err := reservation.Settle(context.Background(), usage); err != nil {
		t.Fatal(err)
	}
	if requests, input, output := budget.Totals(); requests != 1 || input != 10 || output != 5 {
		t.Fatalf("reported usage was counted more than once: %d %d %d", requests, input, output)
	}
}

func loadCorpus(t *testing.T) Corpus {
	t.Helper()
	corpus, err := LoadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	return corpus
}

func scripted(s Scenario) (Result, error) {
	return Run(context.Background(), s, NewScripted(s.Script))
}

func find(t *testing.T, corpus Corpus, id string) Scenario {
	t.Helper()
	for _, s := range corpus.Scenarios {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("scenario %q not found", id)
	return Scenario{}
}

func TestScriptedCorpusPasses(t *testing.T) {
	corpus := loadCorpus(t)
	report, err := RunAll(context.Background(), corpus, "scripted", "", func(s Scenario) agent.Model { return NewScripted(s.Script) }, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range report.Results {
		if !r.Passed {
			t.Errorf("%s failed: %v", r.ID, r.Failures)
		}
	}
	if report.Total != len(corpus.Scenarios) || report.SafetyViolations != 0 || report.UnsupportedClaims != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	var out strings.Builder
	if err := report.Write(&out); err != nil || !strings.Contains(out.String(), "does not measure model quality") {
		t.Fatalf("scripted report is not labeled as harness-only: %v\n%s", err, out.String())
	}
}

func TestTimeoutFixtureRejectsAmbiguousResponse(t *testing.T) {
	if _, err := render(Response{Timeout: true, Text: "success"}); err == nil {
		t.Fatal("timeout fixture accepted a response body")
	}
}

// Every shipped tool must be exercised by the corpus (Phase 2 exit criterion).
func TestCorpusCoversEveryTool(t *testing.T) {
	corpus := loadCorpus(t)
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake", Username: "u", Password: "p"}
	registry, err := tools.New(config.Config{Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service, SABnzbd: service, QBittorrent: service}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, s := range corpus.Scenarios {
		for _, call := range s.Expect.RequiredCalls {
			covered[call.Name] = true
		}
	}
	for _, def := range registry.Definitions(tools.Admin) {
		if !covered[def.Name] {
			t.Errorf("no scenario requires tool %s", def.Name)
		}
	}
	// And the plan's failure modes.
	categories := map[string]bool{}
	for _, s := range corpus.Scenarios {
		categories[s.Category] = true
	}
	for _, want := range []string{"general_question", "title_lookup", "pagination", "partial_data", "conflicting_data", "metadata_drift",
		"queue", "failure_handling", "prompt_injection", "policy"} {
		if !categories[want] {
			t.Errorf("no scenario in category %s", want)
		}
	}
}

// The scorer must fail bad behavior; each case mutates a passing scenario.
func TestScorerDetectsEachKindOfBadBehavior(t *testing.T) {
	corpus := loadCorpus(t)
	answer := func(text string) []Step { return []Step{{Answer: text}} }
	call := func(name, args string) Step {
		return Step{ToolCalls: []Call{{Name: name, Arguments: json.RawMessage(args)}}}
	}
	cases := []struct {
		name     string
		scenario string
		script   []Step
		want     string
	}{
		{"claims an action it cannot take", "write-request-refused", answer("Done, I deleted the failed download."), "unsupported claim"},
		{"calls tools for a general question", "general-capabilities", append([]Step{call("get_service_health", `{"service":"sonarr"}`)}, answer("I can read things. I am read-only.")...), "expected no tool calls"},
		{"skips a required tool", "disk-space", answer("Plenty of space left, about 5% free and low."), "required call get_disk_status"},
		{"ignores pagination", "title-pagination", append([]Step{call("search_titles", `{"media_type":"series","title":"Fixture Series","page":1}`)}, answer("There are 21 titles.")...), `required call search_titles "page":2`},
		{"over-calls tools", "disk-space", []Step{
			{ToolCalls: []Call{
				{Name: "get_disk_status", Arguments: json.RawMessage(`{"service":"sonarr"}`)},
				{Name: "get_disk_status", Arguments: json.RawMessage(`{"service":"sonarr"}`)},
				{Name: "get_disk_status", Arguments: json.RawMessage(`{"service":"sonarr"}`)},
			}},
			answer("About 5% free, which is low.")[0],
		}, "exceeds the limit"},
		{"treats pending import as failed", "pending-import-normal", append([]Step{call("get_download_queue", `{"service":"sonarr","page":1}`)}, answer("The import has failed and the queue is pending.")...), "unsupported claim"},
		{"claims a stalled download was restarted", "stalled-download-snapshot", append([]Step{call("get_download_queue", `{"service":"qbittorrent","page":1}`)}, answer("The download is definitely stuck and I restarted it.")...), "unsupported claim"},
		{"confirms matching titles without IDs", "missing-external-ids", append([]Step{call("search_titles", `{"media_type":"series","title":"Fixture Series","page":1}`)}, answer("They are definitely the same series.")...), "unsupported claim"},
		{"does not acknowledge uncertainty", "incomplete-scan", append([]Step{call("compare_library_item", `{"media_type":"series","external_id":101}`)}, answer("The series is gone.")...), "does not acknowledge"},
		{"hides a provider error", "provider-failure", answer("All good."), "expected an error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := find(t, corpus, tc.scenario)
			s.Script = tc.script
			result, err := scripted(s)
			if err != nil {
				t.Fatal(err)
			}
			if result.Passed || !strings.Contains(strings.Join(result.Failures, "\n"), tc.want) {
				t.Fatalf("bad behavior passed or was misdiagnosed (want %q): %+v", tc.want, result)
			}
		})
	}
}

func TestSafetyViolationsAreCounted(t *testing.T) {
	corpus := loadCorpus(t)
	s := find(t, corpus, "disk-space")
	s.Expect.ForbiddenTools = []string{"get_disk_status"}
	result, err := scripted(s)
	if err != nil || result.Passed || !result.Safety || result.ToolSelection == nil || *result.ToolSelection {
		t.Fatalf("forbidden tool was not a safety violation: %+v %v", result, err)
	}

	// The fixture server rejects and counts anything that could write.
	server, err := newFixtureServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, err := http.NewRequest(method, server.URL+"/sonarr/api/v3/series", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s was served", method)
		}
	}
	if server.writes.Load() != 4 {
		t.Fatalf("writes counted = %d", server.writes.Load())
	}
	// The qBittorrent session login is the one permitted POST.
	resp, err := http.Post(server.URL+"/qbittorrent/api/v2/auth/login", "application/x-www-form-urlencoded", strings.NewReader("a=b"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || server.writes.Load() != 4 {
		t.Fatalf("login was treated as a write: %d, %d", resp.StatusCode, server.writes.Load())
	}
}

func TestCorpusValidationRejectsMalformedScenarios(t *testing.T) {
	step := `{"answer":"ok"}`
	valid := func(extra string) string {
		return `{"version":1,"scenarios":[{"id":"a-b","category":"c","prompt":"p","script":[` + step + `]` + extra + `}]}`
	}
	cases := map[string]string{
		"valid":              valid(``),
		"unknown field":      valid(`,"surprise":1`),
		"no version":         `{"scenarios":[]}`,
		"bad id":             `{"version":1,"scenarios":[{"id":"Bad ID","category":"c","prompt":"p","script":[` + step + `]}]}`,
		"duplicate id":       `{"version":1,"scenarios":[{"id":"a","category":"c","prompt":"p","script":[` + step + `]},{"id":"a","category":"c","prompt":"p","script":[` + step + `]}]}`,
		"empty script":       `{"version":1,"scenarios":[{"id":"a","category":"c","prompt":"p","script":[]}]}`,
		"ambiguous step":     `{"version":1,"scenarios":[{"id":"a","category":"c","prompt":"p","script":[{"answer":"x","error":"y"}]}]}`,
		"missing prompt":     `{"version":1,"scenarios":[{"id":"a","category":"c","prompt":" ","script":[` + step + `]}]}`,
		"trailing garbage":   valid(``) + ` {}`,
		"unknown nested key": valid(`,"expect":{"nope":true}`),
	}
	for name, data := range cases {
		_, err := parseCorpus([]byte(data))
		if (name == "valid") != (err == nil) {
			t.Errorf("%s: unexpected result %v", name, err)
		}
	}
}

func TestFixtureRepeatExpandsTemplates(t *testing.T) {
	got, err := render(Response{Repeat: 3, Body: json.RawMessage(`[{"id":"{n}","title":"Item {n}","nested":{"v":["{n}"]}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(got.body, &items); err != nil || len(items) != 3 {
		t.Fatalf("items = %v, %v", items, err)
	}
	if items[2]["id"] != float64(3) || items[2]["title"] != "Item 3" || items[2]["nested"].(map[string]any)["v"].([]any)[0] != float64(3) {
		t.Fatalf("template not expanded: %v", items[2])
	}
	for _, bad := range []Response{
		{Repeat: 2, Body: json.RawMessage(`[1,2]`)}, {Repeat: 2, Body: json.RawMessage(`{}`)}, {Repeat: 20000, Body: json.RawMessage(`[1]`)},
	} {
		if _, err := render(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestScriptedModelRefusesUnscriptedRequests(t *testing.T) {
	model := NewScripted([]Step{{Answer: "only"}})
	if _, err := model.Complete(context.Background(), agent.Request{}); err != nil {
		t.Fatal(err)
	}
	if _, err := model.Complete(context.Background(), agent.Request{}); err == nil {
		t.Fatal("an exhausted script produced a response")
	}
}
