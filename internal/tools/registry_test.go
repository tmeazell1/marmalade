package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func testRegistry(t *testing.T, handler http.HandlerFunc) *Registry {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	service := func(name string) config.Service {
		return config.Service{URL: server.URL + "/" + name, APIKey: config.Secret("fake-" + name + "-key"), Username: "fake-user", Password: "fake-pass"}
	}
	r, err := New(config.Config{
		Sonarr: service("sonarr"), Radarr: service("radarr"), Prowlarr: service("prowlarr"),
		Jellyfin: service("jellyfin"), SABnzbd: service("sabnzbd"), QBittorrent: service("qbittorrent"),
		OpenAIKey: "fake-openai-key",
	}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReadTools(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.URL.Path != "/qbittorrent/api/v2/auth/login" {
			t.Error("unexpected write request")
		}
		switch req.URL.Path {
		case "/sonarr/api/v3/health":
			_, _ = fmt.Fprint(w, `[{"source":"test","type":"warning","message":"fake-sonarr-key"}]`)
		case "/radarr/api/v3/health", "/prowlarr/api/v1/health":
			_, _ = fmt.Fprint(w, `[]`)
		case "/prowlarr/api/v1/indexer":
			_, _ = fmt.Fprint(w, `[{"id":9,"name":"Fake Indexer","enable":true}]`)
		case "/prowlarr/api/v1/indexerstatus":
			_, _ = fmt.Fprint(w, `[{"indexerId":9,"disabledTill":"2026-01-01T00:00:00Z"}]`)
		case "/jellyfin/System/Info":
			_, _ = fmt.Fprint(w, `{"Version":"1.2.3"}`)
		case "/qbittorrent/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fake-session", Path: "/qbittorrent/"})
			_, _ = fmt.Fprint(w, `Ok.`)
		case "/qbittorrent/api/v2/app/version":
			_, _ = fmt.Fprint(w, `v1.2.3`)
		case "/qbittorrent/api/v2/torrents/info":
			_, _ = fmt.Fprint(w, `[{"hash":"fake","name":"Fake Download","state":"error","progress":0.5}]`)
		case "/sonarr/api/v3/queue", "/radarr/api/v3/queue":
			_, _ = fmt.Fprint(w, `{"page":1,"pageSize":20,"totalRecords":1,"records":[{"id":7,"title":"Fake Download","trackedDownloadState":"importBlocked","statusMessages":[{"messages":["blocked","second","third","fourth"]}]}]}`)
		case "/sabnzbd/api":
			if req.URL.Query().Get("mode") == "history" {
				_, _ = fmt.Fprint(w, `{"history":{"noofslots":21,"slots":[{"name":"Fake Download","status":"Failed","fail_message":"fake failure"}]}}`)
			} else {
				_, _ = fmt.Fprint(w, `{"queue":{"status":"Downloading","noofslots_total":1,"slots":[{"filename":"Fake Download","status":"Downloading"}]}}`)
			}
		case "/sonarr/api/v3/wanted/missing":
			_, _ = fmt.Fprint(w, `{"page":1,"pageSize":20,"totalRecords":1,"records":[{"id":7,"seriesId":3,"episodeNumber":2,"title":"Fake Episode"}]}`)
		case "/sonarr/api/v3/diskspace", "/radarr/api/v3/diskspace":
			_, _ = fmt.Fprint(w, `[{"path":"/fake","freeSpace":9007199254740993,"totalSpace":9007199254740994}]`)
		case "/sonarr/api/v3/series":
			_, _ = fmt.Fprint(w, `[{"id":3,"title":"Fake Series","tvdbId":123,"statistics":{"episodeFileCount":2}}]`)
		case "/sonarr/api/v3/episode":
			_, _ = fmt.Fprint(w, `[{"id":7,"seriesId":3,"seasonNumber":1,"episodeNumber":2,"title":"Fake Episode","hasFile":true}]`)
		case "/radarr/api/v3/movie":
			_, _ = fmt.Fprint(w, `[{"id":4,"title":"Fake Movie","tmdbId":456,"hasFile":true}]`)
		case "/jellyfin/Items":
			_, _ = fmt.Fprint(w, `{"Items":[{"Id":"fake1","Name":"Fake Series","Type":"Series","ProviderIds":{"Tvdb":"123"}},{"Id":"fake2","Name":"Fake Movie","Type":"Movie","ProviderIds":{"Tmdb":"456"}}],"TotalRecordCount":2,"StartIndex":0}`)
		case "/jellyfin/Shows/fake1/Episodes":
			_, _ = fmt.Fprint(w, `{"Items":[{"Id":"fake3","Name":"Fake Episode","ParentIndexNumber":1,"IndexNumber":2}],"TotalRecordCount":1,"StartIndex":0}`)
		default:
			http.NotFound(w, req)
		}
	})
	cases := []struct{ name, args, expected string }{
		{"get_service_health", `{"service":"sonarr"}`, `"message":"[REDACTED]"`},
		{"get_service_health", `{"service":"radarr"}`, `"kind":"reported_health"`},
		{"get_service_health", `{"service":"prowlarr"}`, `"kind":"reported_health"`},
		{"get_service_health", `{"service":"jellyfin"}`, `"kind":"connectivity_only"`},
		{"get_service_health", `{"service":"qbittorrent"}`, `"kind":"connectivity_only"`},
		{"get_service_health", `{"service":"sabnzbd"}`, `"kind":"queue_status"`},
		{"get_download_queue", `{"service":"sonarr","page":1}`, `"messages_truncated":true`},
		{"get_download_queue", `{"service":"radarr","page":1}`, `"total":1`},
		{"get_download_queue", `{"service":"sabnzbd","page":1}`, `"status":"Downloading"`},
		{"get_download_queue", `{"service":"qbittorrent","page":1}`, `"progress":0.5`},
		{"get_failed_downloads", `{"service":"sabnzbd","page":1}`, `"failure":"fake failure"`},
		{"get_failed_downloads", `{"service":"qbittorrent","page":1}`, `"status":"error"`},
		{"get_missing_media", `{"page":1}`, `"series_id":3`},
		{"get_disk_status", `{"service":"sonarr"}`, `"free_bytes":9007199254740993`},
		{"get_disk_status", `{"service":"radarr"}`, `"total_bytes":9007199254740994`},
		{"compare_library_item", `{"media_type":"series","external_id":123}`, `"jellyfin_matches":1`},
		{"compare_library_item", `{"media_type":"movie","external_id":456}`, `"arr_matches":1`},
		{"get_indexer_status", `{"page":1}`, `"status_available":true`},
		{"get_series_episodes", `{"series_id":3,"page":1}`, `"has_file":true`},
		{"get_jellyfin_episodes", `{"series_id":"fake1","page":1}`, `"episode":2`},
	}
	if len(registry.Definitions(Admin)) != 12 {
		t.Fatal("expected twelve registered read-only tools")
	}
	for _, tc := range cases {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			result, err := registry.Execute(context.Background(), Admin, tc.name, json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(result), tc.expected) || !strings.Contains(string(result), `"observed_at":`) || strings.Contains(string(result), "fake-sonarr-key") {
				t.Fatalf("unexpected result: %s", result)
			}
		})
	}
}

func TestPolicyAndArgumentsFailBeforeRequests(t *testing.T) {
	var calls atomic.Int32
	registry := testRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	cases := []struct {
		role Role
		name string
		args string
	}{
		{"viewer", "get_service_health", `{"service":"sonarr"}`},
		{Admin, "delete_media", `{}`},
		{Admin, "get_service_health", `{"service":"sonarr","extra":1}`},
		{Admin, "get_download_queue", `{"service":"sonarr","page":0}`},
		{Admin, "get_download_queue", `{"service":"jellyfin","page":1}`},
		{Admin, "get_missing_media", `{"page":1} {}`},
		{Admin, "compare_library_item", `{"media_type":"movie","external_id":-1}`},
		{Admin, "get_missing_media", `{"page":` + strings.Repeat("1", 5000) + `}`},
	}

	for _, tc := range cases {
		if _, err := registry.Execute(context.Background(), tc.role, tc.name, json.RawMessage(tc.args)); err == nil {
			t.Errorf("accepted invalid %s request", tc.name)
		}
	}
	if calls.Load() != 0 || len(registry.Definitions("viewer")) != 0 {
		t.Fatal("invalid or unauthorized request reached service")
	}
}

func TestFamilyRoleUsesOnlyMinimalReadOnlyAllowlist(t *testing.T) {
	registry := testRegistry(t, func(http.ResponseWriter, *http.Request) {})
	if err := registry.add(TierRead, map[string]entry{
		"check_family_title": {
			definition: Definition{Name: "check_family_title"},
			run: func(context.Context, json.RawMessage) (any, error) {
				t.Error("family reached the admin registry")
				return nil, nil
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if definitions := registry.Definitions(Family); len(definitions) != 0 {
		t.Fatalf("admin registry exposed family tools: %+v", definitions)
	}
	if _, err := registry.Execute(WithFamilyUser(context.Background(), "alice"), Family, "check_family_title", json.RawMessage(`{"title":"x"}`)); err == nil {
		t.Fatal("family role executed a same-named tool from the admin registry")
	}
	for _, name := range []string{
		"get_service_health", "get_download_queue", "get_failed_downloads",
		"get_missing_media", "get_disk_status", "get_indexer_status",
		"get_series_episodes", "search_titles", "get_jellyfin_episodes",
		"get_season_episodes", "compare_library_item",
	} {
		if _, err := registry.Execute(context.Background(), Family, name, json.RawMessage(`{}`)); err == nil {
			t.Fatalf("family role executed excluded tool %q", name)
		}
	}
}

func TestComparisonDoesNotClaimIncompleteScanIsComplete(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/series":
			_, _ = fmt.Fprint(w, `[]`)
		case "/jellyfin/Items":
			start, _ := strconv.Atoi(req.URL.Query().Get("startIndex"))
			items := make([]map[string]any, 100)
			for i := range items {
				items[i] = map[string]any{"Id": "fake", "Type": "Series", "ProviderIds": map[string]string{}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": 501, "StartIndex": start})
		default:
			http.NotFound(w, req)
		}
	})
	result, err := registry.Execute(context.Background(), Admin, "compare_library_item", json.RawMessage(`{"media_type":"series","external_id":123}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(result), `"jellyfin_scan_complete":false`) || !strings.Contains(string(result), `"jellyfin_items_without_external_id":500`) {
		t.Fatalf("incomplete scan was not disclosed: %s", result)
	}
}
