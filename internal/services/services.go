// Package services constructs the read-only clients used by deterministic checks.
package services

import (
	"fmt"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/prowlarr"
	"github.com/tmeazell1/marmalade/internal/clients/qbittorrent"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sabnzbd"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Clients struct {
	Sonarr      *sonarr.Client
	Radarr      *radarr.Client
	Prowlarr    *prowlarr.Client
	Jellyfin    *jellyfin.Client
	SABnzbd     *sabnzbd.Client
	QBittorrent *qbittorrent.Client
}

// New requires valid configuration for each supported service.
func New(cfg config.Config, http *httpclient.Client) (Clients, error) {
	var c Clients
	var err error
	if c.Sonarr, err = sonarr.New(cfg.Sonarr, http); err != nil {
		return c, fmt.Errorf("sonarr configuration: %w", err)
	}
	if c.Radarr, err = radarr.New(cfg.Radarr, http); err != nil {
		return c, fmt.Errorf("radarr configuration: %w", err)
	}
	if c.Prowlarr, err = prowlarr.New(cfg.Prowlarr, http); err != nil {
		return c, fmt.Errorf("prowlarr configuration: %w", err)
	}
	if c.Jellyfin, err = jellyfin.New(cfg.Jellyfin, http); err != nil {
		return c, fmt.Errorf("jellyfin configuration: %w", err)
	}
	if c.SABnzbd, err = sabnzbd.New(cfg.SABnzbd, http); err != nil {
		return c, fmt.Errorf("sabnzbd configuration: %w", err)
	}
	if c.QBittorrent, err = qbittorrent.New(cfg.QBittorrent, http); err != nil {
		return c, fmt.Errorf("qBittorrent configuration: %w", err)
	}
	return c, nil
}
