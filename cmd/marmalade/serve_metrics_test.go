package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type serveReadyWriter struct{ lines chan string }

func (w serveReadyWriter) Write(data []byte) (int, error) {
	w.lines <- strings.TrimSpace(string(data))
	return len(data), nil
}

func TestServeMetricsLoopbackAndOptIn(t *testing.T) {
	parsed, ok := parseOptions("serve", nil, io.Discard)
	if !ok || parsed.metricsAddr != "" {
		t.Fatal("metrics must be disabled by default")
	}
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, WebPassword: "fake-password-123",
		OpenAIKey: "fake-key", OpenAIMonthlyBudgetUSD: 1,
	}
	var errors strings.Builder
	o := options{port: 8787, metricsAddr: "0.0.0.0:0"}
	if code := runChat(context.Background(), "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), io.Discard, &errors); code != 2 {
		t.Fatalf("non-loopback metrics accepted: code=%d error=%s", code, errors.String())
	}
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lines := make(chan string, 4)
	done := make(chan int, 1)
	o = options{port: port, metricsAddr: "127.0.0.1:0", budgetPath: filepath.Join(t.TempDir(), "budget.sqlite"), statePath: filepath.Join(t.TempDir(), "state.sqlite")}
	go func() {
		done <- runChat(ctx, "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), serveReadyWriter{lines}, io.Discard)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exited %d", code)
			}
		case <-time.After(5 * time.Second):
			t.Error("serve did not stop")
		}
	})
	var endpoint string
	select {
	case line := <-lines:
		endpoint = strings.TrimPrefix(line, "Metrics endpoint: ")
		if endpoint == line {
			t.Fatalf("unexpected startup message %q", line)
		}
	case code := <-done:
		t.Fatalf("serve exited before starting metrics: %d", code)
	case <-time.After(5 * time.Second):
		t.Fatal("metrics listener did not start")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Get(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || strings.Contains(string(body), "marmalade_watch_") {
		t.Fatalf("unexpected metrics response: status=%d", resp.StatusCode)
	}
}
