package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadYAMLAndEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("SONARR_URL: https://example.test/sonarr\nSONARR_API_KEY: fake-yaml-key\nOPENAI_MONTHLY_BUDGET_USD: '5.5'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, func(name string) (string, bool) {
		if name == "SONARR_API_KEY" {
			return "fake-env-key", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sonarr.URL != "https://example.test/sonarr" || cfg.Sonarr.APIKey != "fake-env-key" || cfg.OpenAIMonthlyBudgetUSD != 5.5 {
		t.Fatal("configuration or environment override not applied")
	}
}

func TestLoadSeriesAddPolicy(t *testing.T) {
	load := func(name, value string) (Config, error) {
		return Load("", func(key string) (string, bool) { return value, key == name })
	}
	cfg, err := load("MARMALADE_HOUSEHOLD_NAMES", " Alex, ,Mary Jo ,")
	if err != nil || strings.Join(cfg.HouseholdNames, "|") != "Alex|Mary Jo" {
		t.Fatalf("unexpected household names %q: %v", cfg.HouseholdNames, err)
	}
	cfg, err = load("MARMALADE_MIN_FREE_PERCENT", "7.5")
	if err != nil || cfg.MinFreePercent != 7.5 {
		t.Fatalf("unexpected threshold %v: %v", cfg.MinFreePercent, err)
	}
	for _, value := range []string{"0", "100", "-3", "NaN", "three"} {
		if _, err := load("MARMALADE_MIN_FREE_PERCENT", value); err == nil {
			t.Errorf("invalid threshold %q accepted", value)
		}
	}
}

func TestLoadRejectsUnknownAndInvalidBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("private-title-fake-secret: value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path, func(string) (string, bool) { return "", false })
	if err == nil || !strings.Contains(err.Error(), "unknown configuration variable") || strings.Contains(err.Error(), "private-title-fake-secret") {
		t.Fatal("unknown configuration was accepted")
	}
	for _, value := range []string{"-1", "NaN", "+Inf", "not-a-number"} {
		if _, err := Load("", func(name string) (string, bool) {
			return value, name == "OPENAI_MONTHLY_BUDGET_USD"
		}); err == nil {
			t.Fatalf("invalid budget %q accepted", value)
		}
	}
}

func TestLoadMissingConfigDoesNotExposePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-title-fake-secret", "config.yaml")
	_, err := Load(path, func(string) (string, bool) { return "", false })
	if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "private-title-fake-secret") {
		t.Fatalf("missing config error should preserve its category without exposing its path: %v", err)
	}
}

func TestSecretRedaction(t *testing.T) {
	secret := Secret("fake-private-value")
	encoded, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	logger.Info("test", "secret", secret)
	for _, output := range []string{fmt.Sprintf("%s %#v %q", secret, secret, secret), string(encoded), logs.String()} {
		if strings.Contains(output, string(secret)) || !strings.Contains(output, "[REDACTED]") {
			t.Fatal("secret was not redacted")
		}
	}
}

func TestServiceValidation(t *testing.T) {
	for _, url := range []string{"", "file:///test", "https://user:pass@example.test", "https://example.test/?key=secret"} {
		if err := (Service{URL: url, APIKey: "fake"}).Validate(false); err == nil {
			t.Fatalf("invalid URL accepted: %q", url)
		}
	}
	if err := (Service{URL: "https://example.test/qbit", Username: "fake", Password: "fake"}).Validate(true); err != nil {
		t.Fatal(err)
	}
}
