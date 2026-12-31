package main

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func TestServeEnablesDefaultSeriesAddsAndCanDisableThem(t *testing.T) {
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, WebPassword: "fake-password-123",
		OpenAIKey: "fake-key", OpenAIMonthlyBudgetUSD: 1,
	}
	dir := t.TempDir()
	statePath, budgetPath := filepath.Join(dir, "state.sqlite"), filepath.Join(dir, "budget.sqlite")
	for _, disable := range []bool{false, true} {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		o := options{port: port, statePath: statePath, budgetPath: budgetPath, disableLiveSeries: disable}
		go func() {
			done <- runChat(ctx, "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), io.Discard, io.Discard)
		}()
		client := &http.Client{Timeout: time.Second}
		address := "http://127.0.0.1:" + strconv.Itoa(port)
		ready := false
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			response, err := client.Get(address)
			if err == nil {
				_ = response.Body.Close()
				ready = true
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !ready {
			cancel()
			<-done
			t.Fatal("server did not start")
		}
		db, err := sql.Open("sqlite", statePath)
		if err != nil {
			cancel()
			<-done
			t.Fatal(err)
		}
		var enabled int
		err = db.QueryRow(`SELECT enabled FROM sonarr_series_add_defaults WHERE id = 1`).Scan(&enabled)
		_ = db.Close()
		cancel()
		if code := <-done; code != 0 {
			t.Fatalf("server exited %d", code)
		}
		if err != nil || enabled != map[bool]int{false: 1, true: 0}[disable] {
			t.Fatalf("disable=%v enabled=%d err=%v", disable, enabled, err)
		}
	}
}
