package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestShippedToolsDeclareTiersAndClosedSchemas(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	if len(registry.entries) == 0 {
		t.Fatal("no tools registered")
	}
	for name, tool := range registry.entries {
		want := TierRead
		if name == "add_series" {
			want = TierApprove
		}
		if tool.tier != want {
			t.Errorf("%s declares tier %v; expected %v", name, tool.tier, want)
		}
		var schema struct {
			Type                 string `json:"type"`
			AdditionalProperties *bool  `json:"additionalProperties"`
		}
		if err := json.Unmarshal(tool.definition.Parameters, &schema); err != nil || schema.Type != "object" ||
			schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Errorf("%s must declare a closed object schema", name)
		}
	}
}

func TestSeriesAddCapabilityIsRequestScoped(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	calls := 0
	ctx := WithSeriesAddRequest(context.Background(), func(_ context.Context, id int) (SeriesAddCandidate, error) {
		calls++
		if id != 123 {
			t.Fatal("wrong selection")
		}
		return SeriesAddCandidate{Title: "Example", Year: 2024}, nil
	})
	contains := func(defs []Definition) bool {
		for _, def := range defs {
			if def.Name == "add_series" {
				return true
			}
		}
		return false
	}
	if contains(registry.Definitions(Admin)) || contains(registry.DefinitionsForContext(context.Background(), Admin)) ||
		contains(registry.DefinitionsForContext(ctx, Family)) || !contains(registry.DefinitionsForContext(ctx, Admin)) {
		t.Fatal("series capability exposed to wrong role or context")
	}
	args := json.RawMessage(`{"tvdb_id":123}`)
	if _, err := registry.Execute(context.Background(), Admin, "add_series", args); err == nil {
		t.Fatal("capability-free call succeeded")
	}
	if _, err := registry.Execute(ctx, Family, "add_series", args); err == nil {
		t.Fatal("family call succeeded")
	}
	raw, err := registry.Execute(ctx, Admin, "add_series", args)
	if err != nil || calls != 1 || !strings.Contains(string(raw), "has not been added") {
		t.Fatalf("preparation failed: %s %v", raw, err)
	}
	delete(registry.entries, "add_series")
	if contains(registry.DefinitionsForContext(ctx, Admin)) {
		t.Fatal("missing tool was exposed")
	}
}

func TestNonReadTiersAreNeverListedOrExecuted(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	var ran atomic.Int32
	tool := func(name string) entry {
		return entry{
			definition: Definition{Name: name, Description: "synthetic", Parameters: json.RawMessage(`{"type":"object","additionalProperties":false}`)},
			run: func(context.Context, json.RawMessage) (any, error) {
				ran.Add(1)
				return map[string]string{"changed": "yes"}, nil
			},
		}
	}
	for tier, name := range map[Tier]string{
		TierAutoSafe: "refresh_library", TierApprove: "add_media", TierForbidden: "delete_media",
	} {
		if err := registry.add(tier, map[string]entry{name: tool(name)}); err != nil {
			t.Fatal(err)
		}
	}
	// Corrupt registrations, as a future bug might create them.
	registry.entries["no_tier"] = registered{entry: tool("no_tier")}
	registry.entries["huge_tier"] = registered{entry: tool("huge_tier"), tier: 99}

	for _, def := range registry.Definitions(Admin) {
		if registry.entries[def.Name].tier != TierRead {
			t.Errorf("non-read tool %s was offered to the model", def.Name)
		}
	}
	for _, name := range []string{"refresh_library", "add_media", "delete_media", "no_tier", "huge_tier"} {
		_, err := registry.Execute(context.Background(), Admin, name, json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "policy") {
			t.Errorf("%s was not rejected by policy: %v", name, err)
		}
	}
	if ran.Load() != 0 {
		t.Fatal("a non-read tool was partially executed")
	}
}

func TestRegistrationRejectsInvalidTiersNamesAndDuplicates(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	run := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	valid := entry{definition: Definition{Name: "new_tool"}, run: run}
	cases := map[string]struct {
		tier  Tier
		tools map[string]entry
	}{
		"zero tier":         {0, map[string]entry{"new_tool": valid}},
		"out of range tier": {Tier(7), map[string]entry{"new_tool": valid}},
		"name mismatch":     {TierRead, map[string]entry{"other": valid}},
		"missing run":       {TierRead, map[string]entry{"new_tool": {definition: Definition{Name: "new_tool"}}}},
		"duplicate":         {TierRead, map[string]entry{"get_service_health": {definition: Definition{Name: "get_service_health"}, run: run}}},
	}
	for name, tc := range cases {
		if err := registry.add(tc.tier, tc.tools); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, exists := registry.entries["new_tool"]; exists {
		t.Fatal("rejected tool was registered")
	}
}

func TestToolTierIsNotSentToTheModel(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	raw, err := json.Marshal(registry.Definitions(Admin))
	if err != nil || strings.Contains(strings.ToLower(string(raw)), "tier") {
		t.Fatalf("tier metadata leaked into tool definitions: %v", err)
	}
}
