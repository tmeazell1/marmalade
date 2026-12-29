package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type auditTransport func(*http.Request) (*http.Response, error)

func (f auditTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type auditTimeoutError struct{}

func (auditTimeoutError) Error() string   { return "private timeout details" }
func (auditTimeoutError) Timeout() bool   { return true }
func (auditTimeoutError) Temporary() bool { return true }

type auditTimeoutBody struct{}

func (auditTimeoutBody) Read([]byte) (int, error) { return 0, auditTimeoutError{} }
func (auditTimeoutBody) Close() error             { return nil }

func TestAuditSummaryIncludesCountsRetriesAndTimeouts(t *testing.T) {
	for _, mode := range []string{"clean", "retry", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			var sonarrAttempts, qbAttempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/sonarr/api/v3/system/status" {
					attempt := sonarrAttempts.Add(1)
					if mode == "incomplete" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}

					if mode == "retry" && attempt == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
				body := `[]`
				switch {
				case strings.HasSuffix(r.URL.Path, "/api/v2/auth/login"):
					body = "Ok."
				case strings.HasSuffix(r.URL.Path, "/api/v2/app/version"):
					body = "v1"
				case strings.HasSuffix(r.URL.Path, "/api/v3/system/status"), strings.HasSuffix(r.URL.Path, "/System/Info"):
					body = `{"version":"1"}`
				case strings.HasSuffix(r.URL.Path, "/api/v3/queue"):
					body = `{"page":1,"pageSize":200,"totalRecords":0,"records":[]}`
				case strings.HasSuffix(r.URL.Path, "/Items"):
					body = `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`
				case strings.HasSuffix(r.URL.Path, "/api") && r.URL.Query().Get("mode") == "queue":
					body = `{"queue":{"noofslots_total":0,"slots":[]}}`
				case strings.HasSuffix(r.URL.Path, "/api") && r.URL.Query().Get("mode") == "history":
					body = `{"history":{"noofslots":0,"slots":[]}}`
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer server.Close()
			service := func(name string) config.Service {
				return config.Service{URL: server.URL + "/" + name, APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
			}
			cfg := config.Config{
				Sonarr: service("sonarr"), Radarr: service("radarr"), Prowlarr: service("prowlarr"),
				Jellyfin: service("jellyfin"), SABnzbd: service("sabnzbd"), QBittorrent: service("qbittorrent"),
			}
			client := httpclient.New(nil)
			client.Retries, client.Backoff = 1, 0
			transport := &http.Transport{Proxy: nil}
			defer transport.CloseIdleConnections()
			client.HTTP.Transport = auditTransport(func(req *http.Request) (*http.Response, error) {
				if mode == "retry" && strings.HasSuffix(req.URL.Path, "/qbittorrent/api/v2/app/version") && qbAttempts.Add(1) == 1 {
					return nil, auditTimeoutError{}
				}
				return transport.RoundTrip(req)
			})

			var text strings.Builder
			wantCode, wantFindings, wantIncomplete := 0, 0, 0
			if mode == "incomplete" {
				wantCode, wantFindings, wantIncomplete = 1, 1, 1
			}
			if code := runAudit(context.Background(), cfg, client, options{}, &text, io.Discard); code != wantCode {
				t.Fatalf("audit exit = %d, want %d", code, wantCode)
			}
			for _, want := range []string{fmt.Sprintf("Findings: %d", wantFindings), fmt.Sprintf("Incomplete check reports: %d", wantIncomplete)} {
				if !strings.Contains(text.String(), want) {
					t.Errorf("missing %q in %s", want, text.String())
				}
			}
			retries, timeouts := "none observed", "none observed"
			if mode == "retry" {
				retries, timeouts = "Sonarr, qBittorrent", "qBittorrent"
			}
			for _, want := range []string{"Services retried: " + retries, "Services with timeouts: " + timeouts} {
				if !strings.Contains(text.String(), want) {
					t.Errorf("missing %q in %s", want, text.String())
				}
			}
			if strings.Contains(text.String(), "private timeout details") || strings.Contains(text.String(), "fake-key") {
				t.Fatal("summary leaked private input")
			}

			sonarrAttempts.Store(0)
			qbAttempts.Store(0)
			var output strings.Builder
			if code := runAudit(context.Background(), cfg, client, options{jsonOutput: true}, &output, io.Discard); code != wantCode {
				t.Fatalf("JSON audit exit = %d, want %d", code, wantCode)
			}
			var result auditReport
			if err := json.Unmarshal([]byte(output.String()), &result); err != nil {
				t.Fatal(err)
			}
			if result.FindingCount != len(result.Findings) || result.FindingCount != wantFindings ||
				result.IncompleteCheckReports != len(result.Errors) || result.IncompleteCheckReports != wantIncomplete ||
				result.RetriedServices == nil || result.TimedOutServices == nil {
				t.Fatalf("incorrect JSON summary: %+v", result)
			}
			if mode == "retry" && (strings.Join(result.RetriedServices, ", ") != retries || strings.Join(result.TimedOutServices, ", ") != timeouts) {
				t.Fatalf("incorrect retry/timeout services: %+v", result)
			}
		})
	}
}

func TestAuditSummaryRecordsBackoffTimeoutWithoutInventingRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	attempts := &auditAttempts{retried: make(map[string]bool), timedOut: make(map[string]bool)}
	client := httpclient.New(nil)
	client.Observer = attempts
	client.Retries, client.Backoff = 1, time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req, "private-service"); err == nil {
		t.Fatal("deadline did not fail the request")
	}
	retried, timedOut := attempts.services()
	if len(retried) != 0 || len(timedOut) != 1 || timedOut[0] != "other" {
		t.Fatalf("incorrect backoff observations: retried=%v timedOut=%v", retried, timedOut)
	}
}

func TestAuditSummaryRecordsTimeoutReadingHTTPError(t *testing.T) {
	attempts := &auditAttempts{retried: make(map[string]bool), timedOut: make(map[string]bool)}
	client := httpclient.New(nil)
	client.Observer = attempts
	client.Retries = 0
	client.HTTP.Transport = auditTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: auditTimeoutBody{}}, nil
	})
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req, "Sonarr"); err == nil {
		t.Fatal("HTTP error was not reported")
	}
	_, timedOut := attempts.services()
	if len(timedOut) != 1 || timedOut[0] != "Sonarr" {
		t.Fatalf("body timeout was not recorded: %v", timedOut)
	}
}
