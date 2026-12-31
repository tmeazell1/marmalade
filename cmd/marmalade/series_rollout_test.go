package main

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestLiveSeriesRolloutRequiresExactFlagsAndReadyListener(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, WebPassword: "fake-password-123",
		OpenAIKey: "fake-key", OpenAIMonthlyBudgetUSD: 1,
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing confirmation", []string{"--enable-live-series-add", "--live-series-tvdb-id", "123"}, "requires"},
		{"missing target", []string{"--enable-live-series-add", "--confirm-live-series-add"}, "requires"},
		{"conflicting rollout", []string{"--enable-live-series-add", "--confirm-live-series-add", "--live-series-tvdb-id", "123", "--enable-live-actions"}, "cannot be enabled together"},
		{"listener unavailable", []string{"--enable-live-series-add", "--confirm-live-series-add", "--live-series-tvdb-id", "123"}, "Could not start web chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, ok := parseOptions("serve", tc.args, io.Discard)
			if !ok {
				t.Fatal("could not parse flags")
			}
			dir := t.TempDir()
			o.port = port
			o.statePath = filepath.Join(dir, "state.sqlite")
			o.budgetPath = filepath.Join(dir, "budget.sqlite")
			var diagnostics strings.Builder
			if code := runChat(context.Background(), "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), io.Discard, &diagnostics); code == 0 || !strings.Contains(diagnostics.String(), tc.want) {
				t.Fatalf("unexpected startup result: %d %s", code, diagnostics.String())
			}
			state, err := store.Open(o.statePath)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			enabled, err := state.LiveActionsEnabled(context.Background())
			if err != nil || enabled {
				t.Fatalf("failed startup enabled live actions: enabled=%v err=%v", enabled, err)
			}
		})
	}
}
