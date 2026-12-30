package integration

import (
	"os"
	"strings"
	"testing"
)

func TestDisposableJellyfinIsPinnedAndLoopbackOnly(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/docker-compose.dev.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "jellyfin/jellyfin:10.10.7") {
		t.Fatal("disposable Jellyfin image is not pinned to 10.10.7")
	}
	if !strings.Contains(text, "127.0.0.1:18096:8096") {
		t.Fatal("disposable Jellyfin port is not bound to IPv4 loopback")
	}
}

func TestRefreshIsNotRegisteredAsReadOnlyTool(t *testing.T) {
	raw, err := os.ReadFile("../clients/jellyfin/client.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "RefreshItem") || !strings.Contains(text, "/Refresh") {
		t.Fatal("isolated Jellyfin refresh client method is missing")
	}
	raw, err = os.ReadFile("../tools/read.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "refresh") {
		t.Fatal("refresh write action was registered in the read-only tool registry")
	}
}
