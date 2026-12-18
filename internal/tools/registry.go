package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/prowlarr"
	"github.com/tmeazell1/marmalade/internal/clients/qbittorrent"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sabnzbd"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

const (
	maxArguments = 4096
	maxResult    = 32768
)

type Role string

const Admin Role = "admin"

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
	secrets     []string
	entries     map[string]entry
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
	for _, s := range []config.Service{cfg.Sonarr, cfg.Radarr, cfg.Prowlarr, cfg.Jellyfin, cfg.SABnzbd, cfg.QBittorrent} {
		r.addSecret(s.URL)
		r.addSecret(string(s.APIKey))
		r.addSecret(s.Username)
		r.addSecret(string(s.Password))
	}
	r.addSecret(string(cfg.OpenAIKey))
	r.addSecret(cfg.NtfyTopic)
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
	r.register()
	return r, nil
}

func (r *Registry) addSecret(value string) {
	if value != "" {
		r.secrets = append(r.secrets, value)
	}
}

// Redact removes configured secret values before sending text to the model.
func (r *Registry) Redact(text string) string {
	for _, secret := range r.secrets {
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	return text
}

func (r *Registry) Definitions(role Role) []Definition {
	if role != Admin {
		return nil
	}
	result := make([]Definition, 0, len(r.entries))
	for _, tool := range r.entries {
		def := tool.definition
		def.Parameters = bytes.Clone(def.Parameters)
		result = append(result, def)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Execute enforces the role and input/output limits independently of the model.
func (r *Registry) Execute(ctx context.Context, role Role, name string, args json.RawMessage) (json.RawMessage, error) {
	if role != Admin {
		return nil, fmt.Errorf("tool access denied")
	}
	tool, ok := r.entries[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool")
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
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observed_at"`
	Data       any       `json:"data"`
}

func observed(source string, data any) result {
	return result{Source: source, ObservedAt: time.Now().UTC(), Data: data}
}

func bounded(text string) string {
	runes := []rune(text)
	if len(runes) > 256 {
		return string(runes[:256]) + "..."
	}
	return text
}
