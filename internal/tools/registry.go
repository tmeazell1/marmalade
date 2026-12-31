package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/prowlarr"
	"github.com/tmeazell1/marmalade/internal/clients/qbittorrent"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sabnzbd"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/clients/ultra"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/obs"
)

const (
	maxArguments = 4096
	maxResult    = 32768
)

type Role string

const (
	Admin  Role = "admin"
	Family Role = "family"
)

var familyAllowlist = map[string]bool{
	"check_family_title":       true,
	"get_storage_space":        true,
	"lookup_series_candidates": true,
	"search_titles":            true,
	"get_season_episodes":      true,
	"get_download_queue":       true,
	"add_series":               true,
}

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type entry struct {
	definition Definition
	run        func(context.Context, json.RawMessage) (any, error)
}

type Registry struct {
	sonarr      *sonarr.Client
	radarr      *radarr.Client
	prowlarr    *prowlarr.Client
	jellyfin    *jellyfin.Client
	sabnzbd     *sabnzbd.Client
	qbittorrent *qbittorrent.Client
	redact      func(string) string
	quota       addgate.QuotaReader
	entries     map[string]registered
	// minFreePercent is the floor below which series additions are refused.
	minFreePercent float64
	familyOnly     bool
	householdMedia bool
	familyUsers    map[string]bool
	// ceiling is the highest permission tier that may be listed or executed.
	ceiling Tier
}

// New requires valid configuration for each supported service.
func New(cfg config.Config, http *httpclient.Client) (*Registry, error) {
	r := &Registry{}
	var err error
	if r.sonarr, err = sonarr.New(cfg.Sonarr, http); err != nil {
		return nil, fmt.Errorf("sonarr configuration: %w", err)
	}
	if r.radarr, err = radarr.New(cfg.Radarr, http); err != nil {
		return nil, fmt.Errorf("radarr configuration: %w", err)
	}
	if r.prowlarr, err = prowlarr.New(cfg.Prowlarr, http); err != nil {
		return nil, fmt.Errorf("prowlarr configuration: %w", err)
	}
	if r.jellyfin, err = jellyfin.New(cfg.Jellyfin, http); err != nil {
		return nil, fmt.Errorf("jellyfin configuration: %w", err)
	}
	if r.sabnzbd, err = sabnzbd.New(cfg.SABnzbd, http); err != nil {
		return nil, fmt.Errorf("sabnzbd configuration: %w", err)
	}
	if r.qbittorrent, err = qbittorrent.New(cfg.QBittorrent, http); err != nil {
		return nil, fmt.Errorf("qBittorrent configuration: %w", err)
	}
	if cfg.Ultra.URL != "" || cfg.Ultra.APIKey != "" {
		quota, err := ultra.New(cfg.Ultra, http)
		if err != nil {
			return nil, fmt.Errorf("ULTRA_API_URL / ULTRA_API_TOKEN: %w", err)
		}
		r.quota = quota
	}
	if r.minFreePercent = cfg.MinFreePercent; r.minFreePercent == 0 {
		r.minFreePercent = addgate.DefaultMinFreePercent
	}
	r.redact = cfg.Redactor()
	r.ceiling = TierRead
	r.entries = map[string]registered{}
	if err := r.register(); err != nil {
		return nil, fmt.Errorf("tool registration: %w", err)
	}
	if err := r.add(TierApprove, map[string]entry{
		"add_series": {Definition{"add_series", "Request a series addition using a TVDB ID from lookup_series_candidates. The user must confirm before anything is added.", json.RawMessage(`{"type":"object","properties":{"tvdb_id":{"type":"integer","minimum":1,"maximum":2147483647}},"required":["tvdb_id"],"additionalProperties":false}`)}, r.prepareSeriesAdd},
	}); err != nil {
		return nil, fmt.Errorf("tool registration: %w", err)
	}
	return r, nil
}

// Redact removes configured secret values before sending text to the model.
func (r *Registry) Redact(text string) string { return r.redact(text) }

// IsFamilyCatalog reports whether the registry is restricted to curated family data.
func (r *Registry) IsFamilyCatalog() bool { return r.familyOnly && !r.householdMedia }

// IsHouseholdMedia reports whether the registry uses the household media boundary.
func (r *Registry) IsHouseholdMedia() bool { return r.familyOnly && r.householdMedia }

// HasFamilyUser reports whether a family identity has an explicit catalog.
func (r *Registry) HasFamilyUser(userID string) bool {
	return r.IsFamilyCatalog() && r.familyUsers[userID]
}

func (r *Registry) Definitions(role Role) []Definition {
	if (role != Admin && role != Family) || (role == Family) != r.familyOnly {
		return nil
	}
	result := make([]Definition, 0, len(r.entries))
	for _, tool := range r.entries {
		if !r.permitted(tool) {
			continue
		}
		if role == Family && !familyAllowlist[tool.definition.Name] {
			continue
		}
		def := tool.definition
		def.Parameters = bytes.Clone(def.Parameters)
		result = append(result, def)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// DefinitionsForContext exposes the add request only to an authorized web turn.
func (r *Registry) DefinitionsForContext(ctx context.Context, role Role) []Definition {
	if role == Family && r.householdMedia && familyUser(ctx) == "" {
		return nil
	}
	result := r.Definitions(role)
	if (role == Admin && !r.familyOnly && seriesAddRequest(ctx) != nil) ||
		(role == Family && r.householdMedia && familyUser(ctx) != "" && householdSeriesRequest(ctx) != nil) {
		if tool, ok := r.entries["add_series"]; ok && tool.tier == TierApprove && !r.permitted(tool) {
			def := tool.definition
			def.Parameters = bytes.Clone(def.Parameters)
			result = append(result, def)
			sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
		}
	}
	return result
}

// Execute enforces the role and input/output limits independently of the model.
func (r *Registry) Execute(ctx context.Context, role Role, name string, args json.RawMessage) (json.RawMessage, error) {
	if (role != Admin && role != Family) || (role == Family) != r.familyOnly {
		return nil, fmt.Errorf("tool access denied")
	}
	if role == Family && !familyAllowlist[name] {
		return nil, fmt.Errorf("tool access denied")
	}
	if role == Family && r.householdMedia && familyUser(ctx) == "" {
		return nil, fmt.Errorf("tool access denied")
	}
	tool, ok := r.entries[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool")
	}
	if !r.permitted(tool) && !(role == Admin && name == "add_series" && tool.tier == TierApprove && seriesAddRequest(ctx) != nil) &&
		!(role == Family && r.householdMedia && name == "add_series" && tool.tier == TierApprove && householdSeriesRequest(ctx) != nil) {
		return nil, fmt.Errorf("tool not permitted by policy")
	}
	if len(args) == 0 || len(args) > maxArguments {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	result, err := tool.run(ctx, args)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("could not encode tool result")
	}
	var data any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil {
		return nil, fmt.Errorf("could not sanitize tool result")
	}
	safe, err := json.Marshal(r.sanitize(data))
	if err != nil {
		return nil, fmt.Errorf("could not encode sanitized tool result")
	}
	if len(safe) > maxResult {
		return nil, fmt.Errorf("tool result exceeds size limit")
	}
	return safe, nil
}

func (r *Registry) sanitize(value any) any {
	switch v := value.(type) {
	case string:
		return r.Redact(v)
	case json.Number:
		if r.Redact(string(v)) != string(v) {
			return "[REDACTED]"
		}
	case []any:
		for i := range v {
			v[i] = r.sanitize(v[i])
		}
	case map[string]any:
		for key, item := range v {
			v[key] = r.sanitize(item)
		}
	}
	return value
}

func decode[T any](raw json.RawMessage) (T, error) {
	var value T
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return value, fmt.Errorf("invalid tool arguments")
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return value, fmt.Errorf("invalid tool arguments")
	}
	return value, nil
}

type result struct {
	Source     string     `json:"source"`
	ObservedAt time.Time  `json:"observed_at"`
	Status     obs.Status `json:"status"`
	Data       any        `json:"data"`
}

func observedStatus(source string, data any, status obs.Status) result {
	return result{Source: source, ObservedAt: time.Now().UTC(), Status: status, Data: data}
}

func observedPage(source string, data any, page int, hasMore, truncated bool) result {
	status := obs.Complete
	if page != 1 || hasMore || truncated {
		status = obs.Partial
	}
	return observedStatus(source, data, status)
}

func bounded(text string) string {
	runes := []rune(text)
	if len(runes) > 256 {
		return string(runes[:256]) + "..."
	}
	return text
}
