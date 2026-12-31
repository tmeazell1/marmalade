package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Secret redacts its value when formatted or logged.
type Secret string

func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[REDACTED]") }
func (s Secret) LogValue() slog.Value       { return slog.StringValue("[REDACTED]") }
func (s Secret) MarshalJSON() ([]byte, error) {
	return []byte(`"[REDACTED]"`), nil
}

type Service struct {
	URL      string
	APIKey   Secret
	Username string
	Password Secret
}

type Config struct {
	Sonarr, Radarr, Prowlarr, Jellyfin, SABnzbd, QBittorrent Service
	Ultra                                                    Service // optional account quota endpoint
	OpenAIKey                                                Secret
	OpenAIModel                                              string
	OpenAIMonthlyBudgetUSD                                   float64
	NtfyTopic                                                string
	WebPassword                                              Secret
	WatchInterval                                            time.Duration
	HistoryDays                                              int
	MinFreePercent                                           float64 // zero means the default
	HouseholdNames                                           []string
}

// Redactor returns a function that removes configured secrets and service URLs from text.
func (c Config) Redactor() func(string) string {
	var secrets []string
	add := func(value string) {
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	for _, s := range []Service{c.Sonarr, c.Radarr, c.Prowlarr, c.Jellyfin, c.SABnzbd, c.QBittorrent, c.Ultra} {
		add(s.URL)
		add(string(s.APIKey))
		add(s.Username)
		add(string(s.Password))
	}
	add(string(c.OpenAIKey))
	add(c.NtfyTopic)
	add(string(c.WebPassword))
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return func(text string) string {
		for _, secret := range secrets {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
		return text
	}
}

var names = map[string]bool{
	"SONARR_URL": true, "RADARR_URL": true, "PROWLARR_URL": true,
	"JELLYFIN_URL": true, "QBITORRENT_URL": true, "SABNZBD_URL": true,
	"OPENAI_API_KEY": true, "OPENAI_MODEL": true, "SONARR_API_KEY": true, "RADARR_API_KEY": true,
	"PROWLARR_API_KEY": true, "JELLYFIN_API_KEY": true, "SABNZBD_API_KEY": true,
	"QBITORRENT_USER": true, "QBITORRENT_PASSWORD": true,
	"NTFY_TOPIC": true, "OPENAI_MONTHLY_BUDGET_USD": true,
	"MARMALADE_WEB_PASSWORD": true, "MARMALADE_WATCH_INTERVAL": true, "MARMALADE_HISTORY_DAYS": true,
	"MARMALADE_MIN_FREE_PERCENT": true, "MARMALADE_HOUSEHOLD_NAMES": true,
	"ULTRA_API_URL": true, "ULTRA_API_TOKEN": true,
}

// Load reads an optional YAML mapping and overlays process environment variables.
// It never loads an environment file.
func Load(path string, lookup func(string) (string, bool)) (Config, error) {
	values := make(map[string]string)
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			switch {
			case errors.Is(err, os.ErrNotExist):
				return Config{}, fmt.Errorf("open config: %w", os.ErrNotExist)
			case errors.Is(err, os.ErrPermission):
				return Config{}, fmt.Errorf("open config: %w", os.ErrPermission)
			default:
				return Config{}, errors.New("open config: filesystem operation failed")
			}
		}
		defer func() { _ = f.Close() }()
		if err := yaml.NewDecoder(f).Decode(&values); err != nil {
			// YAML parse errors can include the contents of a secret-bearing file.
			return Config{}, fmt.Errorf("invalid YAML configuration")
		}
		for name := range values {
			if !names[name] {
				return Config{}, errors.New("unknown configuration variable; check the supported variable names")
			}
		}
	}
	for name := range names {
		if value, ok := lookup(name); ok {
			values[name] = value
		}
	}
	var budget float64
	if value := values["OPENAI_MONTHLY_BUDGET_USD"]; value != "" {
		var err error
		budget, err = strconv.ParseFloat(value, 64)
		if err != nil || budget <= 0 || budget != budget || budget > 1e9 {
			return Config{}, fmt.Errorf("OPENAI_MONTHLY_BUDGET_USD must be a positive finite number")
		}
	}
	interval := 5 * time.Minute
	if value := values["MARMALADE_WATCH_INTERVAL"]; value != "" {
		var err error
		interval, err = time.ParseDuration(value)
		if err != nil || interval < time.Minute || interval > 24*time.Hour {
			return Config{}, fmt.Errorf("MARMALADE_WATCH_INTERVAL must be a duration from 1m to 24h")
		}
	}
	historyDays := 30
	if value := values["MARMALADE_HISTORY_DAYS"]; value != "" {
		var err error
		historyDays, err = strconv.Atoi(value)
		if err != nil || historyDays < 0 || historyDays > 3650 {
			return Config{}, fmt.Errorf("MARMALADE_HISTORY_DAYS must be a whole number from 0 to 3650")
		}
	}
	var minFree float64
	if value := values["MARMALADE_MIN_FREE_PERCENT"]; value != "" {
		var err error
		minFree, err = strconv.ParseFloat(value, 64)
		if err != nil || !(minFree > 0 && minFree < 100) {
			return Config{}, fmt.Errorf("MARMALADE_MIN_FREE_PERCENT must be a number above 0 and below 100")
		}
	}
	var household []string
	for _, name := range strings.Split(values["MARMALADE_HOUSEHOLD_NAMES"], ",") {
		if name = strings.TrimSpace(name); name != "" {
			household = append(household, name)
		}
	}
	return Config{
		MinFreePercent: minFree, HouseholdNames: household,
		Ultra:       Service{URL: values["ULTRA_API_URL"], APIKey: Secret(values["ULTRA_API_TOKEN"])},
		Sonarr:      Service{URL: values["SONARR_URL"], APIKey: Secret(values["SONARR_API_KEY"])},
		Radarr:      Service{URL: values["RADARR_URL"], APIKey: Secret(values["RADARR_API_KEY"])},
		Prowlarr:    Service{URL: values["PROWLARR_URL"], APIKey: Secret(values["PROWLARR_API_KEY"])},
		Jellyfin:    Service{URL: values["JELLYFIN_URL"], APIKey: Secret(values["JELLYFIN_API_KEY"])},
		SABnzbd:     Service{URL: values["SABNZBD_URL"], APIKey: Secret(values["SABNZBD_API_KEY"])},
		QBittorrent: Service{URL: values["QBITORRENT_URL"], Username: values["QBITORRENT_USER"], Password: Secret(values["QBITORRENT_PASSWORD"])},
		OpenAIKey:   Secret(values["OPENAI_API_KEY"]), OpenAIMonthlyBudgetUSD: budget,
		OpenAIModel:   values["OPENAI_MODEL"],
		NtfyTopic:     values["NTFY_TOPIC"],
		WebPassword:   Secret(values["MARMALADE_WEB_PASSWORD"]),
		WatchInterval: interval,
		HistoryDays:   historyDays,
	}, nil
}

func (s Service) Validate(passwordAuth bool) error {
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid or missing service URL (expected HTTP(S) base URL without credentials, query, or fragment)")
	}
	if passwordAuth {
		if strings.TrimSpace(s.Username) == "" || s.Password == "" {
			return fmt.Errorf("missing username or password")
		}
	} else if s.APIKey == "" {
		return fmt.Errorf("missing API key")
	}
	return nil
}
