package sonarr

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func testSeriesAddRequest() SeriesAddRequest {
	return SeriesAddRequest{
		Title: "Fixture Series", TVDBID: 123, QualityProfileID: 3,
		RootFolderPath: "/private/media", SeriesType: "standard",
		Monitored: false, MonitorNewItems: "none", Tags: []int{},
		AddOptions: SeriesAddRequestOptions{Monitor: "none"},
	}
}

func testSonarrClient(t *testing.T, url string, transport *httpclient.Client) *Client {
	t.Helper()
	client, err := New(config.Service{URL: url, APIKey: config.Secret("fake-key")}, transport)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const createdSeriesJSON = `{"id":42,"title":"Fixture Series","tvdbId":123,"qualityProfileId":3,"rootFolderPath":"/private/media","seriesType":"standard","seasonFolder":false,"monitored":false,"monitorNewItems":"none"}`

func TestAddSeriesClassifiesResponseConservatively(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"accepted", http.StatusCreated, createdSeriesJSON, true},
		{"wrong success status", http.StatusOK, createdSeriesJSON, false},
		{"rejected status", http.StatusBadRequest, "private response", false},
		{"server error", http.StatusInternalServerError, "private response", false},
		{"invalid JSON", http.StatusCreated, `{"id":`, false},
		{"null", http.StatusCreated, `null`, false},
		{"missing false field", http.StatusCreated, strings.Replace(createdSeriesJSON, `,"monitored":false`, "", 1), false},
		{"mismatched title", http.StatusCreated, strings.Replace(createdSeriesJSON, "Fixture Series", "Other Series", 1), false},
		{"mismatched target", http.StatusCreated, strings.Replace(createdSeriesJSON, `"tvdbId":123`, `"tvdbId":456`, 1), false},
		{"mismatched private path", http.StatusCreated, strings.Replace(createdSeriesJSON, "/private/media", "/private/other", 1), false},
		{"zero ID", http.StatusCreated, strings.Replace(createdSeriesJSON, `"id":42`, `"id":0`, 1), false},
		{"duplicate field", http.StatusCreated, strings.Replace(createdSeriesJSON, `"id":42`, `"ID":99,"id":42`, 1), false},
		{"trailing data", http.StatusCreated, createdSeriesJSON + `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v3/series" ||
					r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Api-Key") != "fake-key" {
					t.Error("unexpected request")
				}
				body, err := io.ReadAll(r.Body)
				want := `{"title":"Fixture Series","tvdbId":123,"qualityProfileId":3,"rootFolderPath":"/private/media","seriesType":"standard","seasonFolder":false,"monitored":false,"monitorNewItems":"none","tags":[],"addOptions":{"monitor":"none","searchForMissingEpisodes":false,"searchForCutoffUnmetEpisodes":false}}`
				if err != nil || string(body) != want {
					t.Error("request did not match the reviewed draft")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := testSonarrClient(t, server.URL, httpclient.New(nil))
			id, err := client.AddSeries(context.Background(), testSeriesAddRequest())
			if tc.ok {
				if err != nil || id != 42 {
					t.Fatalf("valid response was not accepted: id=%d err=%v", id, err)
				}
			} else if !errors.Is(err, errSeriesAddOutcomeUnknown) || id != 0 {
				t.Fatalf("ambiguous response was not classified unknown: id=%d err=%v", id, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("unexpected request count: %d", calls.Load())
			}
			if err != nil && (strings.Contains(err.Error(), "/private/") || strings.Contains(err.Error(), "fake-key") || strings.Contains(err.Error(), "Fixture")) {
				t.Fatal("error disclosed private request or response data")
			}
		})
	}
}

func TestAddSeriesRequiresTheRequestedTagInTheResponse(t *testing.T) {
	for tags, ok := range map[string]bool{`,"tags":[7]`: true, `,"tags":[8]`: false, `,"tags":[]`: false, ``: false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.TrimSuffix(createdSeriesJSON, "}")+tags+"}")
		}))
		draft := testSeriesAddRequest()
		draft.Tags = []int{7}
		_, err := testSonarrClient(t, server.URL, httpclient.New(nil)).AddSeries(context.Background(), draft)
		server.Close()
		if (err == nil) != ok {
			t.Errorf("response %q: %v", tags, err)
		}
	}
}

func TestAddSeriesRejectsUnsupportedDraftBeforeSending(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	client := testSonarrClient(t, server.URL, httpclient.New(nil))
	for _, tc := range []struct {
		name   string
		mutate func(*SeriesAddRequest)
	}{
		{"empty title", func(r *SeriesAddRequest) { r.Title = "" }},
		{"control in title", func(r *SeriesAddRequest) { r.Title = "bad\nname" }},
		{"invalid TVDB ID", func(r *SeriesAddRequest) { r.TVDBID = 0 }},
		{"invalid profile", func(r *SeriesAddRequest) { r.QualityProfileID = 0 }},
		{"invalid path", func(r *SeriesAddRequest) { r.RootFolderPath = "/private/\nmedia" }},
		{"unknown series type", func(r *SeriesAddRequest) { r.SeriesType = "other" }},
		{"unknown new-season monitoring", func(r *SeriesAddRequest) { r.MonitorNewItems = "future" }},
		{"unknown monitor", func(r *SeriesAddRequest) { r.AddOptions.Monitor = "future" }},
		{"inconsistent monitoring", func(r *SeriesAddRequest) { r.Monitored = true }},
		{"nil tags", func(r *SeriesAddRequest) { r.Tags = nil }},
		{"two tags", func(r *SeriesAddRequest) { r.Tags = []int{1, 2} }},
		{"zero tag", func(r *SeriesAddRequest) { r.Tags = []int{0} }},
		{"search missing", func(r *SeriesAddRequest) { r.AddOptions.SearchForMissingEpisodes = true }},
		{"search cutoff", func(r *SeriesAddRequest) { r.AddOptions.SearchForCutoffUnmetEpisodes = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := testSeriesAddRequest()
			tc.mutate(&request)
			if id, err := client.AddSeries(context.Background(), request); !errors.Is(err, errInvalidSeriesAddRequest) || id != 0 {
				t.Fatalf("invalid draft not rejected: id=%d err=%v", id, err)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid drafts sent %d requests", calls.Load())
	}
}

func TestAddSeriesAllowsMonitoredWithoutSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		response := strings.Replace(createdSeriesJSON, `"seasonFolder":false`, `"seasonFolder":true`, 1)
		response = strings.Replace(response, `"monitored":false`, `"monitored":true`, 1)
		response = strings.Replace(response, `"monitorNewItems":"none"`, `"monitorNewItems":"all"`, 1)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, response)
	}))
	defer server.Close()
	request := testSeriesAddRequest()
	request.SeasonFolder, request.Monitored = true, true
	request.MonitorNewItems, request.AddOptions.Monitor = "all", "all"
	client := testSonarrClient(t, server.URL, httpclient.New(nil))
	if id, err := client.AddSeries(context.Background(), request); err != nil || id != 42 {
		t.Fatalf("monitored no-search request was rejected: id=%d err=%v", id, err)
	}
}

func TestAddSeriesAllowsConfirmedMissingEpisodeSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var draft SeriesAddRequest
		if err := json.NewDecoder(r.Body).Decode(&draft); err != nil ||
			!draft.AddOptions.SearchForMissingEpisodes || draft.AddOptions.SearchForCutoffUnmetEpisodes {
			t.Error("missing-episode search was not sent correctly")
		}
		response := strings.Replace(createdSeriesJSON, `"monitored":false`, `"monitored":true`, 1)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, response)
	}))
	defer server.Close()
	request := testSeriesAddRequest()
	request.Monitored = true
	request.AddOptions.Monitor = "all"
	request.AddOptions.SearchForMissingEpisodes = true
	client := testSonarrClient(t, server.URL, httpclient.New(nil))
	if id, err := client.AddSeries(context.Background(), request); err != nil || id != 42 {
		t.Fatalf("confirmed search request failed: id=%d err=%v", id, err)
	}
}

func TestAddSeriesDoesNotRetryAfterConnectionOrBodyFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func(http.ResponseWriter)
	}{
		{"connection closed", func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}},
		{"partial body", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, "{")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				tc.handler(w)
			}))
			defer server.Close()
			client := testSonarrClient(t, server.URL, httpclient.New(nil))
			id, err := client.AddSeries(context.Background(), testSeriesAddRequest())
			if !errors.Is(err, errSeriesAddOutcomeUnknown) || id != 0 || calls.Load() != 1 {
				t.Fatalf("failed response did not remain unknown and single-attempt: id=%d calls=%d err=%v", id, calls.Load(), err)
			}
		})
	}
}

func TestAddSeriesFailureDoesNotLogPrivateData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "Fixture Series /private/media fake-key")
	}))
	defer server.Close()
	var logs strings.Builder
	transport := httpclient.New(slog.New(slog.NewTextHandler(&logs, nil)))
	client := testSonarrClient(t, server.URL, transport)
	if _, err := client.AddSeries(context.Background(), testSeriesAddRequest()); !errors.Is(err, errSeriesAddOutcomeUnknown) {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, private := range []string{"Fixture Series", "/private/media", "fake-key", server.URL} {
		if strings.Contains(logs.String(), private) {
			t.Fatalf("request log disclosed %q", private)
		}
	}
}

func TestLiveSeriesEndpointRequiresSecureTransport(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		http *httpclient.Client
		ok   bool
	}{
		{"loopback", "http://127.0.0.1:8989", httpclient.New(nil), true},
		{"IPv6 loopback", "http://[::1]:8989", httpclient.New(nil), true},
		{"HTTPS", "https://sonarr.example.test", httpclient.New(nil), true},
		{"remote plaintext", "http://192.0.2.1:8989", httpclient.New(nil), false},
		{"hostname plaintext", "http://localhost:8989", httpclient.New(nil), false},
		{"unverified TLS", "https://sonarr.example.test", &httpclient.Client{HTTP: &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		}}, false},
		{"different TLS hostname", "https://sonarr.example.test", &httpclient.Client{HTTP: &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: "other.example.test"}},
		}}, false},
		{"custom dialer", "http://127.0.0.1:8989", &httpclient.Client{HTTP: &http.Client{
			Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("test") }},
		}}, false},
		{"loopback proxy", "http://127.0.0.1:8989", &httpclient.Client{HTTP: &http.Client{
			Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:8000"})},
		}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testSonarrClient(t, tc.url, tc.http)
			ref, err := client.LiveSeriesEndpointReference()
			if (err == nil) != tc.ok || (tc.ok && len(ref) != 64) || (!tc.ok && ref != "") {
				t.Fatalf("unexpected endpoint decision: ref=%q err=%v", ref, err)
			}
		})
	}
}
