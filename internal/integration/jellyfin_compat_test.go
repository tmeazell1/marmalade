package integration

import (
	"context"
	"net"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func TestDisposableJellyfin101111Preview(t *testing.T) {
	if os.Getenv("MARMALADE_JELLYFIN_COMPAT_TEST") != "1" {
		t.Skip("set MARMALADE_JELLYFIN_COMPAT_TEST=1 for the disposable Jellyfin test")
	}
	address := os.Getenv("MARMALADE_JELLYFIN_COMPAT_URL")
	key := os.Getenv("MARMALADE_JELLYFIN_COMPAT_KEY")
	itemID := os.Getenv("MARMALADE_JELLYFIN_COMPAT_ITEM")
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() != "127.0.0.1" ||
		net.ParseIP(u.Hostname()) == nil || u.Port() == "" || u.Path != "" ||
		u.RawQuery != "" || u.Fragment != "" || key == "" || itemID == "" {
		t.Fatal("disposable test requires a loopback-only URL, API key, and item ID")
	}
	client, err := jellyfin.New(config.Service{URL: address, APIKey: config.Secret(key)}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	server, err := client.SystemInfo(ctx)
	if err != nil {
		t.Fatal("disposable server info lookup failed")
	}
	if server.Version != "10.11.11" {
		t.Fatalf("unexpected disposable server version: %s", server.Version)
	}
	item, err := client.Item(ctx, itemID)
	if err != nil || item.SeasonNumber == nil || item.EpisodeNumber == nil {
		t.Fatal("disposable episode lookup failed or lacked episode numbers")
	}
	preview, _, err := approval.BuildEpisodeRefreshPreview(
		approval.ServerIdentity{ID: server.ID, Name: server.ServerName, Version: server.Version},
		approval.EpisodeIdentity{ID: item.ID, Name: item.Name, Type: item.Type, SeriesID: item.SeriesID,
			SeasonNumber: *item.SeasonNumber, EpisodeNumber: *item.EpisodeNumber,
			PresentSeason: true, PresentEpisode: true},
	)
	if err != nil || preview.Server.Version != "10.11.11" {
		t.Fatalf("disposable preview failed: %v", err)
	}
}
