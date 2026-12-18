package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestSearchTitlesAcrossServices(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/series":
			_, _ = fmt.Fprint(w, `[{"id":3,"title":"Fake: Series","year":2020,"tvdbId":123,"alternateTitles":[{"title":"Another Name"}]},{"id":4,"title":"Fake Series","year":2024,"tvdbId":456}]`)
		case "/radarr/api/v3/movie":
			_, _ = fmt.Fprint(w, `[{"id":5,"title":"Fake Movie","year":2022,"tmdbId":789,"hasFile":true}]`)
		case "/jellyfin/Items":
			q := req.URL.Query()
			if q.Get("SearchTerm") == "" || q.Get("Fields") != "ProviderIds" || q.Get("Recursive") != "true" || q.Get("limit") != "20" {
				t.Error("missing Jellyfin title search filters")
			}
			if q.Get("IncludeItemTypes") == "Movie" {
				_, _ = fmt.Fprint(w, `{"Items":[{"Id":"movie1","Name":"Fake Movie","Type":"Movie","ProductionYear":2022,"ProviderIds":{"Tmdb":"789"}}],"TotalRecordCount":1,"StartIndex":0}`)
			} else {
				_, _ = fmt.Fprint(w, `{"Items":[{"Id":"series1","Name":"Fake Series","Type":"Series","ProductionYear":2020,"ProviderIds":{}}],"TotalRecordCount":1,"StartIndex":0}`)
			}
		default:
			http.NotFound(w, req)
		}
	})
	for _, tc := range []struct {
		name, args string
		check      func(t *testing.T, data searchData)
	}{
		{"ambiguous_series", `{"media_type":"series","title":"fake series","page":1}`, func(t *testing.T, data searchData) {
			sonarr, jellyfin := data.Sources[0], data.Sources[1]
			if sonarr.Total == nil || *sonarr.Total != 2 || len(sonarr.Items) != 2 || sonarr.Items[0].Match != "exact" || sonarr.Items[0].ExternalID == sonarr.Items[1].ExternalID {
				t.Fatalf("ambiguous candidates not preserved: %+v", sonarr)
			}
			if jellyfin.Total == nil || *jellyfin.Total != 1 || len(jellyfin.Items) != 1 || jellyfin.Items[0].ExternalID != "" || jellyfin.Items[0].ID != "series1" {
				t.Fatalf("missing external ID not preserved: %+v", jellyfin)
			}
		}},
		{"alternate_title", `{"media_type":"series","title":"Another Name","page":1}`, func(t *testing.T, data searchData) {
			if len(data.Sources[0].Items) != 1 || data.Sources[0].Items[0].Match != "alternate_exact" || data.Sources[0].Items[0].ID != "3" {
				t.Fatalf("alternate title not found: %+v", data.Sources[0])
			}
		}},
		{"movie", `{"media_type":"movie","title":"Fake Movie","page":1}`, func(t *testing.T, data searchData) {
			radarr, jellyfin := data.Sources[0], data.Sources[1]
			if radarr.Source != "radarr" || len(radarr.Items) != 1 || radarr.Items[0].HasFile == nil || !*radarr.Items[0].HasFile || radarr.Items[0].ExternalID != "789" || jellyfin.Items[0].ExternalID != "789" {
				t.Fatalf("movie result incorrect: %+v", data)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Data searchData `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			tc.check(t, envelope.Data)
		})
	}
}

type searchData struct {
	Sources []searchResult `json:"sources"`
}

func TestSearchTitlesReportsPartialPagesAndServiceErrors(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/series":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/jellyfin/Items":
			start, _ := strconv.Atoi(req.URL.Query().Get("startIndex"))
			items := make([]map[string]any, 0)
			for i := start; i < 21 && len(items) < 20; i++ {
				items = append(items, map[string]any{"Id": strconv.Itoa(i + 1), "Name": "Fake Series", "Type": "Series"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": 21, "StartIndex": start})
		default:
			http.NotFound(w, req)
		}
	})
	raw, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"fake","page":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data searchData `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	first, second := envelope.Data.Sources[0], envelope.Data.Sources[1]
	if first.Status != "error" || first.Error == "" || first.Total != nil || second.Status != "ok" || second.HasMore == nil || !*second.HasMore || second.Total == nil || *second.Total != 21 || len(second.Items) != 20 {
		t.Fatalf("failure or pagination not disclosed: %s", raw)
	}
	raw, err = registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"fake","page":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Sources[1].HasMore == nil || *envelope.Data.Sources[1].HasMore || len(envelope.Data.Sources[1].Items) != 1 {
		t.Fatalf("last page incorrect: %s", raw)
	}
	if _, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"!!!","page":1}`)); err == nil {
		t.Fatal("empty normalized title was accepted")
	}
}

func TestSeasonEpisodesFilterAndPagination(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/episode":
			episodes := make([]map[string]any, 0, 46)
			for i := 1; i <= 25; i++ {
				episodes = append(episodes, map[string]any{"id": i, "seasonNumber": 1, "episodeNumber": i, "hasFile": true})
			}

			for i := 1; i <= 21; i++ {
				episodes = append(episodes, map[string]any{"id": i + 25, "seasonNumber": 5, "episodeNumber": i, "hasFile": i != 21})
			}
			_ = json.NewEncoder(w).Encode(episodes)
		case "/jellyfin/Shows/series1/Episodes":
			if req.URL.Query().Get("season") != "5" || req.URL.Query().Get("isMissing") != "false" {
				t.Error("Jellyfin season or presence filter missing")
			}
			_, _ = fmt.Fprint(w, `{"Items":[{"Id":"ep5","Name":"Fake Episode","ParentIndexNumber":5,"IndexNumber":1}],"TotalRecordCount":1,"StartIndex":0}`)
		default:
			http.NotFound(w, req)
		}
	})
	for _, tc := range []struct{ args, want string }{
		{`{"service":"sonarr","series_id":"3","season":5,"page":1}`, `"episodes_with_files":20,"has_more":true`},
		{`{"service":"sonarr","series_id":"3","season":5,"page":2}`, `"episode":21`},
		{`{"service":"jellyfin","series_id":"series1","season":5,"page":1}`, `"id":"ep5"`},
	} {
		raw, err := registry.Execute(context.Background(), Admin, "get_season_episodes", json.RawMessage(tc.args))
		if err != nil || !strings.Contains(string(raw), tc.want) {
			t.Fatalf("unexpected season response: %s %v", raw, err)
		}
	}
	for _, args := range []string{
		`{"service":"sonarr","series_id":"3","page":1}`,
		`{"service":"sonarr","series_id":"invalid","season":5,"page":1}`,
		`{"service":"jellyfin","series_id":"../bad","season":5,"page":1}`,
	} {
		if _, err := registry.Execute(context.Background(), Admin, "get_season_episodes", json.RawMessage(args)); err == nil {
			t.Fatalf("accepted invalid request %s", args)
		}
	}
}

func TestSearchAndSeasonRejectInconsistentJellyfinResults(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/series":
			_, _ = fmt.Fprint(w, `[]`)
		case "/jellyfin/Items":
			_, _ = fmt.Fprint(w, `{"Items":[],"TotalRecordCount":1,"StartIndex":0}`)
		case "/jellyfin/Shows/series1/Episodes":
			_, _ = fmt.Fprint(w, `{"Items":[{"Id":"wrong","ParentIndexNumber":4,"IndexNumber":1}],"TotalRecordCount":1,"StartIndex":0}`)
		default:
			http.NotFound(w, req)
		}
	})
	raw, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"Fake","page":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data searchData `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Sources[1].Status != "error" || envelope.Data.Sources[1].Total != nil {
		t.Fatalf("inconsistent page was presented as a completed search: %s", raw)
	}
	if _, err := registry.Execute(context.Background(), Admin, "get_season_episodes", json.RawMessage(`{"service":"jellyfin","series_id":"series1","season":5,"page":1}`)); err == nil {
		t.Fatal("episode from a different season was accepted")
	}
}
