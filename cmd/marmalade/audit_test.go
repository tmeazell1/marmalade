package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

// TestAuditAndWatchOnce runs both commands against one synthetic stack with a Sonarr series missing from Jellyfin.
func TestAuditAndWatchOnce(t *testing.T) {
	var failStatus atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failStatus.Load() && r.URL.Path == "/api/v3/system/status" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		body := `[]`
		switch path := r.URL.Path; {
		case path == "/api/v2/auth/login":
			body = "Ok."
		case path == "/api/v2/app/version":
			body = "v1"
		case path == "/api/v3/system/status" || path == "/System/Info":
			body = `{"version":"1","Version":"1"}`
		case path == "/api/v3/queue":
			body = `{"page":1,"pageSize":200,"totalRecords":0,"records":[]}`
		case path == "/api/v3/series":
			body = `[{"id":1,"tvdbId":7,"title":"Fixture Series","statistics":{"episodeFileCount":2}}]`
		case path == "/Items":
			body = `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`
		case path == "/api" && r.URL.Query().Get("mode") == "queue":
			body = `{"queue":{"noofslots_total":0,"slots":[]}}`
		case path == "/api" && r.URL.Query().Get("mode") == "history":
			body = `{"history":{"noofslots":1,"slots":[{"nzo_id":"x","name":"api-key-value","status":"Failed"}]}}`
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer server.Close()
	for _, name := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "JELLYFIN_URL", "SABNZBD_URL", "QBITORRENT_URL"} {
		t.Setenv(name, server.URL)
	}
	for _, name := range []string{"SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_API_KEY", "JELLYFIN_API_KEY", "SABNZBD_API_KEY"} {
		t.Setenv(name, "api-key-value")
	}
	t.Setenv("QBITORRENT_USER", "fake-user")
	t.Setenv("QBITORRENT_PASSWORD", "fake-password")
	for _, name := range []string{"OPENAI_API_KEY", "NTFY_TOPIC", "OPENAI_MONTHLY_BUDGET_USD", "MARMALADE_WEB_PASSWORD", "MARMALADE_WATCH_INTERVAL", "MARMALADE_HISTORY_DAYS", "ULTRA_API_URL", "ULTRA_API_TOKEN"} {
		t.Setenv(name, "")
	}

	var out, errOut strings.Builder
	if code := runIO(context.Background(), []string{"audit", "--json"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("audit exited %d: %s", code, errOut.String())
	}
	var report auditReport
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatal(err)
	}
	if report.Integrity == nil || report.Integrity.Total != 1 || len(report.Findings) != 2 || strings.Contains(out.String(), "api-key-value") {
		t.Fatalf("unexpected report: %s", out.String())
	}
	// The synthetic Sonarr/Radarr/Jellyfin stack answers every check, so the audit is complete.
	if report.Status != "complete" {
		t.Fatalf("audit status = %q", report.Status)
	}

	state := filepath.Join(t.TempDir(), "state.sqlite")
	for i, want := range []bool{true, false} {
		out.Reset()
		errOut.Reset()
		code := runIO(context.Background(), []string{"watch", "--once", "--state-db", state}, strings.NewReader(""), &out, &errOut)
		if code != 0 || strings.Contains(out.String(), "[NEW]") != want || strings.Contains(out.String(), "api-key-value") {
			t.Fatalf("watch run %d: code=%d out=%q err=%q", i, code, out.String(), errOut.String())
		}
	}

	failStatus.Store(true)
	out.Reset()
	errOut.Reset()
	if code := runIO(context.Background(), []string{"watch", "--once", "--state-db", state}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "monitor checks incomplete") {
		t.Fatalf("incomplete watch reported success: code=%d error=%q", code, errOut.String())
	}

	errOut.Reset()
	if code := runIO(context.Background(), []string{"watch", "--notify", "--state-db", state}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "NTFY_TOPIC") {
		t.Fatalf("watch --notify without a topic: code=%d err=%q", code, errOut.String())
	}
}

func TestWatchMetricsRequireLoopbackAndLongRunningWatcher(t *testing.T) {
	for _, args := range [][]string{
		{"--metrics", "--once"},
		{"--metrics", "--health-addr", ""},
		{"--metrics", "--health-addr", "0.0.0.0:8788"},
	} {
		var out, errOut strings.Builder
		options, ok := parseOptions("watch", args, &errOut)
		if !ok {
			t.Fatalf("parse %v: %s", args, errOut.String())
		}
		if code := runWatch(context.Background(), config.Config{WatchInterval: time.Minute}, httpclient.New(nil), options, &out, &errOut); code != 2 {
			t.Errorf("%v: code %d, error %s", args, code, errOut.String())
		}
	}
}
