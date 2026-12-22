package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func localStackServices(t *testing.T) (config.Service, config.Service) {
	t.Helper()
	if os.Getenv("MARMALADE_DEVSTACK") != "1" {
		t.Skip("set MARMALADE_DEVSTACK=1 to test the isolated local container stack")
	}
	sonarrKey := os.Getenv("MARMALADE_DEVSTACK_SONARR_KEY")
	jellyfinKey := os.Getenv("MARMALADE_DEVSTACK_JELLYFIN_KEY")
	if sonarrKey == "" || jellyfinKey == "" {
		t.Fatal("both isolated-stack API keys are required")
	}
	return config.Service{URL: "http://127.0.0.1:18989", APIKey: config.Secret(sonarrKey)},
		config.Service{URL: "http://127.0.0.1:18096", APIKey: config.Secret(jellyfinKey)}
}

func TestLocalContainerStack(t *testing.T) {
	sonarrService, jellyfinService := localStackServices(t)
	client := httpclient.New(nil)
	sonarrClient, err := sonarr.New(sonarrService, client)
	if err != nil {
		t.Fatal(err)
	}
	jellyfinClient, err := jellyfin.New(jellyfinService, client)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	status, err := sonarrClient.SystemStatus(ctx)
	if err != nil || status.Version == "" {
		t.Fatalf("isolated Sonarr status failed: %v", err)
	}
	info, err := jellyfinClient.SystemInfo(ctx)
	if err != nil || info.Version == "" {
		t.Fatalf("isolated Jellyfin status failed: %v", err)
	}
}
