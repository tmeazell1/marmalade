package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestServeHouseholdLoopbackUsesAccountsAndHidesAdmin(t *testing.T) {
	service := config.Service{URL: "http://127.0.0.1:1", APIKey: "media-api-key-sentinel", Username: "fake-user", Password: "fake-password"}
	cfg := config.Config{
		Sonarr: service, Radarr: service, Prowlarr: service, Jellyfin: service,
		SABnzbd: service, QBittorrent: service, OpenAIKey: "openai-api-key-sentinel", OpenAIMonthlyBudgetUSD: 1,
	}
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.sqlite")
	state, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	password := "household-test-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.CreateHouseholdAccount(context.Background(), "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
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
	done := make(chan int, 1)
	o := options{port: port, statePath: statePath, budgetPath: filepath.Join(dir, "budget.sqlite"), householdLoopback: true, disableLiveSeries: true}
	go func() {
		done <- runChat(ctx, "serve", cfg, httpclient.New(nil), o, strings.NewReader(""), io.Discard, io.Discard)
	}()
	defer func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("household server exited %d", code)
		}
	}()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	address := "http://127.0.0.1:" + strconv.Itoa(port)
	var page []byte
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		response, err := client.Get(address + "/family")
		if err == nil {
			page, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	matches := regexp.MustCompile(`const csrf=("[^"]+")`).FindSubmatch(page)
	if len(matches) != 2 {
		t.Fatalf("household sign-in page did not start: %s", page)
	}
	if strings.Contains(string(page), string(service.APIKey)) || strings.Contains(string(page), string(cfg.OpenAIKey)) {
		t.Fatal("household sign-in page exposed an upstream API key")
	}
	var token string
	if err := json.Unmarshal(matches[1], &token); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, address+"/family/api/login",
		strings.NewReader(`{"user_id":"Alice","password":"household-test-password"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", address)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Marmalade-Token", token)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("individual login failed: %d", response.StatusCode)
	}
	cookies := response.Cookies()
	if len(cookies) == 0 {
		t.Fatal("login did not issue a session cookie")
	}
	req, err = http.NewRequest(http.MethodGet, address+"/family", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	response, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	familyPage, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("authenticated family page failed: status=%d err=%v", response.StatusCode, err)
	}
	matches = regexp.MustCompile(`const csrf=("[^"]+")`).FindSubmatch(familyPage)
	if len(matches) != 2 {
		t.Fatalf("authenticated page did not expose a session CSRF token: %s", familyPage)
	}
	if err := json.Unmarshal(matches[1], &token); err != nil {
		t.Fatal(err)
	}
	req, err = http.NewRequest(http.MethodPost, address+"/family/api/series-confirm", strings.NewReader(`{"proposal_id":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", address)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Marmalade-Token", token)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	response, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only household allowed confirmation: %d", response.StatusCode)
	}
	response, err = client.Get(address + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatal("admin page was exposed on the household listener")
	}
}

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
