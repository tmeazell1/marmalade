package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type watchReadyWriter struct{ addresses chan string }

func (w watchReadyWriter) Write(data []byte) (int, error) {
	line := strings.TrimSpace(string(data))
	if strings.HasPrefix(line, "Health endpoint: http://") {
		address := strings.TrimSuffix(strings.TrimPrefix(line, "Health endpoint: "), "/healthz")
		select {
		case w.addresses <- address:
		default:
		}
	}
	return len(data), nil
}

func TestWatchMetricsEndpointIsOptIn(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `[]`
		switch {
		case r.URL.Path == "/api/v2/auth/login":
			body = "Ok."
		case r.URL.Path == "/api/v2/app/version":
			body = "v1"
		case r.URL.Path == "/api/v3/system/status" || r.URL.Path == "/System/Info":
			body = `{"version":"1"}`
		case r.URL.Path == "/api/v3/queue":
			body = `{"page":1,"pageSize":200,"totalRecords":0,"records":[]}`
		case r.URL.Path == "/api" && r.URL.Query().Get("mode") == "queue":
			body = `{"queue":{"noofslots_total":0,"slots":[]}}`
		case r.URL.Path == "/api" && r.URL.Query().Get("mode") == "history":
			body = `{"history":{"noofslots":0,"slots":[]}}`
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer fixture.Close()
	service := config.Service{URL: fixture.URL, APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, WatchInterval: time.Minute,
	}
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			ready := make(chan string, 1)
			done := make(chan int, 1)
			client := httpclient.New(nil)
			client.Retries = 0
			o := options{
				statePath:  filepath.Join(t.TempDir(), "state.sqlite"),
				stallAfter: time.Minute, healthAddr: "127.0.0.1:0", metrics: enabled,
			}
			go func() { done <- runWatch(ctx, cfg, client, o, watchReadyWriter{ready}, io.Discard) }()
			t.Cleanup(func() {
				cancel()
				select {
				case code := <-done:
					if code != 0 {
						t.Errorf("watch exited %d", code)
					}
				case <-time.After(5 * time.Second):
					t.Error("watch did not stop")
				}
			})
			var address string
			select {
			case address = <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("watch health listener did not start")
			}
			httpClient := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
			defer httpClient.CloseIdleConnections()
			resp, err := httpClient.Get(address + "/metrics")
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			want := http.StatusNotFound
			if enabled {
				want = http.StatusOK
			}
			if resp.StatusCode != want {
				t.Fatalf("metrics status = %d, want %d", resp.StatusCode, want)
			}
			if enabled && !strings.Contains(string(body), "marmalade_watch_findings_snapshot_timestamp_seconds") {
				t.Fatal("metrics endpoint did not expose watch metrics")
			}
		})
	}
}
