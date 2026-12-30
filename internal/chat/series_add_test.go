package chat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type seriesPreviewFixture struct {
	mu       sync.RWMutex
	profiles string
	roots    string
	managed  string
	lookup   string
	hook     func(*http.Request)
	writes   atomic.Int32
	reads    atomic.Int32
}

func newSeriesPreviewFixture(t *testing.T) (*Web, *seriesPreviewFixture) {
	t.Helper()
	fixture := &seriesPreviewFixture{
		profiles: `[{"id":3,"name":"HD fake-key"}]`,
		roots:    `[{"id":5,"path":"/private/media","accessible":true},{"id":6,"path":"/private/offline","accessible":false}]`,
		managed:  `[{"id":8,"title":"Other series","tvdbId":456}]`,
		lookup:   `[{"title":"Fixture Series","tvdbId":123,"year":2024,"seriesType":"standard","seasons":[{"seasonNumber":2},{"seasonNumber":0},{"seasonNumber":1}]}]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			fixture.writes.Add(1)
			http.Error(w, "unexpected write", http.StatusMethodNotAllowed)
			return
		}
		fixture.reads.Add(1)
		if req.Header.Get("X-Api-Key") != "fake-key" {
			t.Error("Sonarr request missing authentication")
		}
		fixture.mu.RLock()
		profiles, roots, managed, lookup, hook := fixture.profiles, fixture.roots, fixture.managed, fixture.lookup, fixture.hook
		fixture.mu.RUnlock()
		if hook != nil {
			hook(req)
		}
		switch req.URL.Path {
		case "/api/v3/qualityprofile":
			_, _ = fmt.Fprint(w, profiles)
		case "/api/v3/rootfolder":
			_, _ = fmt.Fprint(w, roots)
		case "/api/v3/series":
			_, _ = fmt.Fprint(w, managed)
		case "/api/v3/series/lookup":
			if req.URL.Query().Get("term") != "tvdb:123" || len(req.URL.Query()) != 1 {
				t.Error("preview did not perform an exact TVDB lookup")
			}
			_, _ = fmt.Fprint(w, lookup)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	service := config.Service{URL: server.URL, APIKey: "fake-key"}
	client, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	web := newTestWeb(t, &fakeSession{})
	web, err = NewWebWithSeriesAddPreview(web, client, (config.Config{Sonarr: service}).Redactor())
	if err != nil {
		t.Fatal(err)
	}
	return web, fixture
}

const seriesPreviewBody = `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","search_missing":true}`

func TestSeriesAddPreviewUsesFreshReadOnlyData(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	options := post(web, "/api/series-add/options", `{}`, cookie)
	if options.Code != http.StatusOK || !strings.Contains(options.Body.String(), `"label":"HD [REDACTED]"`) ||
		!strings.Contains(options.Body.String(), `"id":5`) || strings.Contains(options.Body.String(), `"id":6`) {
		t.Fatalf("unexpected options: %d %s", options.Code, options.Body.String())
	}
	preview := post(web, "/api/series-add/preview", seriesPreviewBody, cookie)
	body := preview.Body.String()
	for _, expected := range []string{`"preview_only":true`, `"tvdb_id":123`, `"known_seasons":[0,1,2]`,
		`"monitor":"all"`, `"search_missing":true`, `"id":3`, `"id":5`, "nothing was added or approved"} {
		if !strings.Contains(body, expected) {
			t.Errorf("preview missing %q: %s", expected, body)
		}
	}
	if preview.Code != http.StatusOK || strings.Contains(body, "/private/") || strings.Contains(body, "fake-key") {
		t.Fatalf("preview failed or leaked data: %d %s", preview.Code, body)
	}
	for _, path := range []string{"/api/series-add/dispatch", "/api/series-add/approve", "/api/series-add/add"} {
		if rec := post(web, path, seriesPreviewBody, cookie); rec.Code != http.StatusNotFound {
			t.Fatalf("unexpected series write endpoint %s: %d", path, rec.Code)
		}
	}
	if fixture.writes.Load() != 0 {
		t.Fatalf("sent %d service writes", fixture.writes.Load())
	}
}

func TestSeriesPreviewSupportsNoMonitoringAndNoSearch(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	body := `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"none","search_missing":false}`
	rec := post(web, "/api/series-add/preview", body, signIn(t, web))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"monitor":"none"`) ||
		!strings.Contains(rec.Body.String(), `"search_missing":false`) || fixture.writes.Load() != 0 {
		t.Fatalf("unexpected planning preview: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesAddPreviewRejectsUnsafeOrStaleInputs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		change     func(*seriesPreviewFixture)
		wantStatus int
		wantReads  int32
	}{
		{"missing setting", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all"}`, nil, 400, 0},
		{"invalid search", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"none","search_missing":true}`, nil, 400, 0},
		{"extra field", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","search_missing":false,"approved":true}`, nil, 400, 0},
		{"duplicate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.managed = `[{"id":1,"title":"Fixture Series","tvdbId":123}]`
		}, 409, 3},
		{"incomplete duplicate check", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.managed = `[{"id":1,"title":"Unknown"}]`
		}, 502, 3},
		{"stale destination", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.roots = `[{"id":5,"path":"/private/path","accessible":false}]`
		}, 502, 2},
		{"missing profile", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.profiles = `[{"id":9,"name":"Other"}]`
		}, 502, 2},
		{"ambiguous candidate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"One","tvdbId":123},{"title":"Two","tvdbId":123}]`
		}, 502, 4},
		{"missing seasons", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":123,"seriesType":"standard"}]`
		}, 502, 4},
		{"repeated season", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":123,"seriesType":"standard","seasons":[{"seasonNumber":1},{"seasonNumber":1}]}]`
		}, 502, 4},
		{"wrong candidate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":124,"seriesType":"standard","seasons":[]}]`
		}, 502, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web, fixture := newSeriesPreviewFixture(t)
			if tc.change != nil {
				fixture.mu.Lock()
				tc.change(fixture)
				fixture.mu.Unlock()
			}
			rec := post(web, "/api/series-add/preview", tc.body, signIn(t, web))
			if rec.Code != tc.wantStatus || fixture.reads.Load() != tc.wantReads || fixture.writes.Load() != 0 {
				t.Fatalf("status=%d reads=%d writes=%d body=%s", rec.Code, fixture.reads.Load(), fixture.writes.Load(), rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "/private/") || strings.Contains(rec.Body.String(), "fake-key") {
				t.Fatal("error disclosed private service data")
			}
		})
	}
}

func TestSeriesPreviewRechecksOptionsAfterTheyChange(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	if rec := post(web, "/api/series-add/options", `{}`, cookie); rec.Code != http.StatusOK {
		t.Fatalf("options failed: %d", rec.Code)
	}
	fixture.mu.Lock()
	fixture.roots = `[{"id":5,"path":"/private/media","accessible":false}]`
	fixture.mu.Unlock()
	if rec := post(web, "/api/series-add/preview", seriesPreviewBody, cookie); rec.Code != http.StatusBadGateway || fixture.writes.Load() != 0 {
		t.Fatalf("stale destination was accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesPreviewRequiresSessionAndRechecksAfterLogout(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	if rec := post(web, "/api/series-add/options", `{}`, nil); rec.Code != http.StatusUnauthorized || fixture.reads.Load() != 0 {
		t.Fatalf("unauthenticated options request: %d", rec.Code)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.hook = func(req *http.Request) {
		if req.URL.Path == "/api/v3/series/lookup" {
			close(entered)
			<-release
		}
	}
	fixture.mu.Unlock()
	cookie := signIn(t, web)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- post(web, "/api/series-add/preview", seriesPreviewBody, cookie) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("lookup did not start")
	}
	logout := post(web, "/api/logout", `{}`, cookie)
	close(release)
	if logout.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", logout.Code)
	}
	if rec := <-done; rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Fixture") || fixture.writes.Load() != 0 {
		t.Fatalf("revoked session received preview: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesPreviewRequiresLoopbackOriginAndToken(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/series-add/options", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Origin", "http://attacker.invalid")
	req.Header.Set("X-Marmalade-Token", web.token)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || fixture.reads.Load() != 0 {
		t.Fatalf("cross-origin preview reached service: %d", rec.Code)
	}
}
