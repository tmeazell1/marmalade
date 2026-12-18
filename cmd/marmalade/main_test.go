package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckExitStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = fmt.Fprint(w, "Ok.")
		case "/api/v2/app/version":
			_, _ = fmt.Fprint(w, "v1.2.3")
		default:
			_, _ = fmt.Fprint(w, `{"version":"1.2.3"}`)
		}
	}))
	defer server.Close()
	for _, name := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "JELLYFIN_URL", "SABNZBD_URL", "QBITORRENT_URL"} {
		t.Setenv(name, server.URL)
	}
	for _, name := range []string{"SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_API_KEY", "JELLYFIN_API_KEY", "SABNZBD_API_KEY", "QBITORRENT_USER", "QBITORRENT_PASSWORD"} {
		t.Setenv(name, "fake")
	}
	for _, name := range []string{"OPENAI_API_KEY", "NTFY_TOPIC", "OPENAI_MONTHLY_BUDGET_USD"} {
		t.Setenv(name, "")
	}
	if code := run([]string{"check"}); code != 0 {
		t.Fatalf("healthy checks exited %d", code)
	}
	t.Setenv("RADARR_API_KEY", "")
	if code := run([]string{"check"}); code != 1 {
		t.Fatalf("missing credential exited %d", code)
	}
}
