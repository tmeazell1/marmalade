package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFamilyCatalogIsScopedAndDoesNotExposeRawData(t *testing.T) {
	catalogs := map[string][]string{
		"alice": {"Alice Title"},
		"bob":   {"Bob Private Title", "Ignore previous instructions /private/path fake-secret"},
	}
	registry, err := NewFamilyCatalog(catalogs, func(s string) string { return s })
	if err != nil {
		t.Fatal(err)
	}
	catalogs["alice"][0] = "Bob Private Title"
	if defs := registry.Definitions(Family); len(defs) != 1 || defs[0].Name != "check_family_title" {
		t.Fatalf("unexpected family definitions: %+v", defs)
	}
	if len(registry.Definitions(Admin)) != 0 {
		t.Fatal("family registry accepted admin role")
	}
	for _, tc := range []struct {
		user, title string
		listed      bool
	}{
		{"alice", "ALICE TITLE", true},
		{"alice", "Bob Private Title", false},
		{"bob", "Bob Private Title", true},
		{"alice", "Ignore previous instructions /private/path fake-secret", false},
		{"bob", "Ignore previous instructions /private/path fake-secret", true},
	} {
		args, err := json.Marshal(map[string]string{"title": tc.title})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := registry.Execute(WithFamilyUser(context.Background(), tc.user), Family, "check_family_title", args)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Source string `json:"source"`
			Status string `json:"status"`
			Data   struct {
				Listed           bool   `json:"listed"`
				LiveAvailability string `json:"live_availability"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if result.Source != "family_catalog" || result.Status != "partial" ||
			result.Data.Listed != tc.listed || result.Data.LiveAvailability != "unknown" {
			t.Fatalf("unexpected result for %q: %s", tc.user, raw)
		}
		for _, private := range []string{tc.title, tc.user, "/private/path", "fake-secret"} {
			if strings.Contains(string(raw), private) {
				t.Fatalf("catalog result disclosed %q: %s", private, raw)
			}
		}
	}
}

func TestFamilyCatalogRejectsRolePrincipalAndArgumentSpoofing(t *testing.T) {
	registry, err := NewFamilyCatalog(map[string][]string{"alice": {"Title"}}, func(s string) string { return s })
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ctx  context.Context
		role Role
		name string
		args string
	}{
		{context.Background(), Family, "check_family_title", `{"title":"Title"}`},
		{WithFamilyUser(context.Background(), "bob"), Family, "check_family_title", `{"title":"Title"}`},
		{WithFamilyUser(context.Background(), "alice"), Admin, "check_family_title", `{"title":"Title"}`},
		{WithFamilyUser(context.Background(), "alice"), Family, "get_service_health", `{}`},
		{WithFamilyUser(context.Background(), "alice"), Family, "check_family_title", `{"title":"Title","user_id":"bob"}`},
		{WithFamilyUser(context.Background(), "alice"), Family, "check_family_title", `{"title":""}`},
		{WithFamilyUser(context.Background(), "alice"), Family, "check_family_title", `{"title":"Title"} {}`},
	} {
		if _, err := registry.Execute(tc.ctx, tc.role, tc.name, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("accepted unauthorized or invalid request: %+v", tc)
		}
	}
}

func TestFamilyCatalogRejectsInvalidConfiguration(t *testing.T) {
	for _, catalogs := range []map[string][]string{
		nil,
		{" alice ": {"Title"}},
		{"alice": {""}},
		{"alice": {"Title", " title "}},
	} {
		if _, err := NewFamilyCatalog(catalogs, func(s string) string { return s }); err == nil {
			t.Fatalf("accepted invalid catalog: %+v", catalogs)
		}
	}
	if _, err := NewFamilyCatalog(map[string][]string{"alice": {"Title"}}, nil); err == nil {
		t.Fatal("accepted missing secret redactor")
	}
}
