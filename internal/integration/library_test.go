package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type librarySearch struct {
	Data struct {
		Sources []struct {
			Source string `json:"source"`
			Status string `json:"status"`
			Error  string `json:"error"`
			Total  *int   `json:"total"`
			Items  []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"items"`
		} `json:"sources"`
	} `json:"data"`
}

func TestLocalContainerLibrary(t *testing.T) {
	sonarr, jellyfin := localStackServices(t)
	unused := config.Service{URL: "http://127.0.0.1:1", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	registry, err := tools.New(config.Config{
		Sonarr: sonarr, Jellyfin: jellyfin, Radarr: unused, Prowlarr: unused, SABnzbd: unused, QBittorrent: unused,
	}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	search := func(query string) librarySearch {
		t.Helper()
		args, err := json.Marshal(struct {
			MediaType string `json:"media_type"`
			Title     string `json:"title"`
			Page      int    `json:"page"`
		}{"series", query, 1})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := registry.Execute(ctx, tools.Admin, "search_titles", args)
		if err != nil {
			t.Fatalf("title search failed: %v", err)
		}
		var result librarySearch
		if err := json.Unmarshal(raw, &result); err != nil || len(result.Data.Sources) != 2 {
			t.Fatalf("invalid title search result: %v", err)
		}
		for _, source := range result.Data.Sources {
			if source.Status != "ok" || source.Total == nil {
				t.Fatalf("%s title search failed: %s", source.Source, source.Error)
			}
		}
		return result
	}
	result := search("Fixture Series")
	var seriesID string
	for _, source := range result.Data.Sources {
		if source.Source != "jellyfin" {
			continue
		}
		for _, item := range source.Items {
			if item.Title == "Fixture Series" {
				if seriesID != "" {
					t.Fatal("multiple Jellyfin fixture series found")
				}
				seriesID = item.ID
			}
		}
	}
	if seriesID == "" {
		t.Fatal("Jellyfin fixture not found; configure a TV library at /media and wait for its scan")
	}
	args, err := json.Marshal(struct {
		Service  string `json:"service"`
		SeriesID string `json:"series_id"`
		Season   int    `json:"season"`
		Page     int    `json:"page"`
	}{"jellyfin", seriesID, 5, 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := registry.Execute(ctx, tools.Admin, "get_season_episodes", args)
	if err != nil {
		t.Fatalf("season lookup failed: %v", err)
	}
	var season struct {
		Data struct {
			Season  int  `json:"season"`
			Total   int  `json:"total"`
			HasMore bool `json:"has_more"`
			Items   []struct {
				Number *int `json:"episode"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &season); err != nil {
		t.Fatalf("invalid season result: %v", err)
	}
	if season.Data.Season != 5 || season.Data.Total != 1 || season.Data.HasMore ||
		len(season.Data.Items) != 1 || season.Data.Items[0].Number == nil || *season.Data.Items[0].Number != 1 {
		t.Fatal("Jellyfin did not report the expected S05E01 fixture; check the library scan")
	}
	notFound := search("Marmalade Nonexistent Fixture Title 841902")
	for _, source := range notFound.Data.Sources {
		if *source.Total != 0 {
			t.Fatalf("%s unexpectedly matched the nonexistent fixture", source.Source)
		}
	}
}
