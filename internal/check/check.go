package check

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Result struct {
	Service string
	Version string
	Err     error
}

func Run(ctx context.Context, cfg config.Config, client *httpclient.Client) []Result {
	services := []struct {
		name, path string
		config     config.Service
	}{
		{"Sonarr", "/api/v3/system/status", cfg.Sonarr},
		{"Radarr", "/api/v3/system/status", cfg.Radarr},
		{"Prowlarr", "/api/v1/system/status", cfg.Prowlarr},
		{"Jellyfin", "/System/Info", cfg.Jellyfin},
		{"SABnzbd", "/api", cfg.SABnzbd},
		{"qBittorrent", "/api/v2/app/version", cfg.QBittorrent},
	}
	results := make([]Result, 0, len(services))
	for _, s := range services {
		version, err := checkService(ctx, s.name, s.path, s.config, client)
		results = append(results, Result{Service: s.name, Version: version, Err: err})
	}
	return results
}

func checkService(ctx context.Context, name, path string, service config.Service, client *httpclient.Client) (string, error) {
	qbit := name == "qBittorrent"
	if err := service.Validate(qbit); err != nil {
		return "", err
	}
	base := strings.TrimRight(service.URL, "/")
	if qbit {
		// Isolate authentication cookies from other services and subsequent checks.
		jar, err := cookiejar.New(nil)
		if err != nil {
			return "", fmt.Errorf("could not initialize authentication")
		}
		httpCopy := *client.HTTP
		httpCopy.Jar = jar
		clientCopy := *client
		clientCopy.HTTP = &httpCopy
		client = &clientCopy
		form := url.Values{"username": {service.Username}, "password": {string(service.Password)}}
		req, err := httpclient.NewRequest(ctx, http.MethodPost, base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		body, err := client.Do(req, name)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(body)) != "Ok." {
			return "", fmt.Errorf("authentication failed")
		}
	}
	target := base + path
	if name == "SABnzbd" {
		params := url.Values{"mode": {"version"}, "output": {"json"}, "apikey": {string(service.APIKey)}}
		target += "?" + params.Encode()
	}
	req, err := httpclient.NewRequest(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	switch name {
	case "Sonarr", "Radarr", "Prowlarr":
		req.Header.Set("X-Api-Key", string(service.APIKey))
	case "Jellyfin":
		req.Header.Set("Authorization", `MediaBrowser Token="`+string(service.APIKey)+`"`)
	}
	body, err := client.Do(req, name)
	if err != nil {
		return "", err
	}
	if qbit {
		version := strings.TrimSpace(string(body))
		if version == "" || strings.ContainsAny(version, "\r\n<>") || len(version) > 100 {
			return "", fmt.Errorf("invalid version response")
		}
		return version, nil
	}
	var response struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Version == "" || strings.ContainsAny(response.Version, "\r\n<>") || len(response.Version) > 100 {
		return "", fmt.Errorf("invalid version response")
	}
	return response.Version, nil
}
