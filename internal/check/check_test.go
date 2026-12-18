package check

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func TestRunAuthenticatesAndChecksAllServices(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sonarr/api/v3/system/status", "/radarr/api/v3/system/status", "/prowlarr/api/v1/system/status":
			if r.Header.Get("X-Api-Key") != "fake-key" {
				t.Error("missing arr API key")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		case "/jellyfin/System/Info":
			if r.Header.Get("Authorization") != `MediaBrowser Token="fake-key"` {
				t.Error("missing Jellyfin token")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		case "/sabnzbd/api":
			if r.URL.Query().Get("apikey") != "fake-key" || r.URL.Query().Get("mode") != "version" {
				t.Error("incorrect SABnzbd parameters")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		case "/qbit/api/v2/auth/login":
			if r.Method != http.MethodPost || r.FormValue("username") != "fake user" || r.FormValue("password") != "fake&password" {
				t.Error("incorrect qBittorrent login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fake-cookie", Path: "/qbit/"})
			_, _ = fmt.Fprint(w, "Ok.")
			return
		case "/qbit/api/v2/app/version":
			if cookie, err := r.Cookie("SID"); err != nil || cookie.Value != "fake-cookie" {
				t.Error("missing qBittorrent session")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, "v1.2.3")
			return
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"version":"1.2.3"}`)
	}))
	defer server.Close()
	service := func(path string) config.Service {
		return config.Service{URL: server.URL + path, APIKey: "fake-key"}
	}
	cfg := config.Config{
		Sonarr: service("/sonarr"), Radarr: service("/radarr"), Prowlarr: service("/prowlarr"),
		Jellyfin: service("/jellyfin"), SABnzbd: service("/sabnzbd"),
		QBittorrent: config.Service{URL: server.URL + "/qbit", Username: "fake user", Password: "fake&password"},
	}
	results := Run(context.Background(), cfg, httpclient.New(nil))
	if len(results) != 6 {
		t.Fatalf("got %d results", len(results))
	}
	for _, result := range results {
		if result.Err != nil || !strings.Contains(result.Version, "1.2.3") {
			t.Errorf("%s: version=%s err=%v", result.Service, result.Version, result.Err)
		}
	}
}

func TestRejectsFailedLoginAndInvalidVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			_, _ = fmt.Fprint(w, "Fails.")
			return
		}
		_, _ = fmt.Fprint(w, "<html>login required</html>")
	}))
	defer server.Close()
	client := httpclient.New(nil)
	_, err := checkService(context.Background(), "qBittorrent", "/api/v2/app/version", config.Service{URL: server.URL, Username: "fake", Password: "fake"}, client)
	if err == nil || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("expected login failure, got %v", err)
	}
	_, err = checkService(context.Background(), "Sonarr", "/api/v3/system/status", config.Service{URL: server.URL, APIKey: "fake"}, client)
	if err == nil || !strings.Contains(err.Error(), "invalid version") {
		t.Fatalf("expected invalid version, got %v", err)
	}
}
