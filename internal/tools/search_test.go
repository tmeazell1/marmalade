package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/obs"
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
		Status obs.Status `json:"status"`
		Data   searchData `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	first, second := envelope.Data.Sources[0], envelope.Data.Sources[1]
	if envelope.Status != obs.Partial || first.Status != "error" || first.Outcome != obs.Failed || first.Error == "" || first.Total != nil || second.Status != "ok" || second.Outcome != obs.Partial || second.HasMore == nil || !*second.HasMore || second.Total == nil || *second.Total != 21 || len(second.Items) != 20 {
		t.Fatalf("failure or pagination not disclosed: %s", raw)
	}
	raw, err = registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"fake","page":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Status != obs.Partial || envelope.Data.Sources[1].Outcome != obs.Partial || envelope.Data.Sources[1].HasMore == nil || *envelope.Data.Sources[1].HasMore || len(envelope.Data.Sources[1].Items) != 1 {
		t.Fatalf("last page incorrect: %s", raw)
	}
	if _, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"!!!","page":1}`)); err == nil {
		t.Fatal("empty normalized title was accepted")
	}
}

func TestSearchOutcomesDistinguishEmptyAndFailedSources(t *testing.T) {
	for _, tc := range []struct {
		name               string
		arrCode, jellyCode int
		want, arr, jelly   obs.Status
	}{
		{"empty", 200, 200, obs.Complete, obs.Complete, obs.Complete},
		{"one_failed", 503, 200, obs.Partial, obs.Failed, obs.Complete},
		{"one_unsupported", 200, 501, obs.Partial, obs.Complete, obs.Unsupported},
		{"both_failed", 503, 503, obs.Failed, obs.Failed, obs.Failed},
		{"both_unsupported", 501, 501, obs.Unsupported, obs.Unsupported, obs.Unsupported},
		{"mixed_failures", 501, 503, obs.Failed, obs.Unsupported, obs.Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sonarr/api/v3/series":
					w.WriteHeader(tc.arrCode)
					_, _ = fmt.Fprint(w, `[]`)
				case "/jellyfin/Items":
					w.WriteHeader(tc.jellyCode)
					_, _ = fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`)
				default:
					http.NotFound(w, req)
				}
			})
			raw, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"fake","page":1}`))
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Status obs.Status `json:"status"`
				Data   searchData `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Status != tc.want || len(envelope.Data.Sources) != 2 || envelope.Data.Sources[0].Outcome != tc.arr || envelope.Data.Sources[1].Outcome != tc.jelly {
				t.Fatalf("unexpected search outcome: %s", raw)
			}
		})
	}
}

type timeoutTransport struct{}

func (timeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestSearchPreservesSourceTimeout(t *testing.T) {
	for _, both := range []bool{false, true} {
		t.Run(strconv.FormatBool(both), func(t *testing.T) {
			registry := testRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`)
			})
			client := httpclient.New(nil)
			client.Retries = 0
			client.HTTP.Transport = timeoutTransport{}
			service := config.Service{URL: "http://127.0.0.1:1", APIKey: "synthetic"}
			var err error
			registry.sonarr, err = sonarr.New(service, client)
			if err != nil {
				t.Fatal(err)
			}
			if both {
				registry.jellyfin, err = jellyfin.New(service, client)
				if err != nil {
					t.Fatal(err)
				}
			}
			raw, err := registry.Execute(context.Background(), Admin, "search_titles", json.RawMessage(`{"media_type":"series","title":"fake","page":1}`))
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Status obs.Status `json:"status"`
				Data   searchData `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			want := obs.Partial
			if both {
				want = obs.Timeout
			}
			if envelope.Status != want || len(envelope.Data.Sources) != 2 || envelope.Data.Sources[0].Outcome != obs.Timeout ||
				(both && envelope.Data.Sources[1].Outcome != obs.Timeout) {
				t.Fatalf("timeout was not preserved: %s", raw)
			}
		})
	}
}

func TestReadOutcomesReflectTruncation(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sonarr/api/v3/health":
			_ = json.NewEncoder(w).Encode(make([]map[string]any, 21))
		case "/sonarr/api/v3/diskspace":
			_ = json.NewEncoder(w).Encode(make([]map[string]any, 21))
		case "/sonarr/api/v3/queue":
			_, _ = fmt.Fprint(w, `{"page":1,"pageSize":20,"totalRecords":1,"records":[{"id":1,"statusMessages":[{"messages":["a","b","c","d"]}]}]}`)
		default:
			http.NotFound(w, req)
		}
	})
	for _, name := range []string{"get_service_health", "get_disk_status", "get_download_queue"} {
		args := `{"service":"sonarr"}`
		if name == "get_download_queue" {
			args = `{"service":"sonarr","page":1}`
		}
		raw, err := registry.Execute(context.Background(), Admin, name, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			Status obs.Status `json:"status"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Status != obs.Partial {
			t.Fatalf("%s hid truncation: %s %v", name, raw, err)
		}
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
	for _, tc := range []struct{ args, want, status string }{
		{`{"service":"sonarr","series_id":"3","season":5,"page":1}`, `"episodes_with_files":20,"has_more":true`, "partial"},
		{`{"service":"sonarr","series_id":"3","season":5,"page":2}`, `"episode":21`, "partial"},
		{`{"service":"jellyfin","series_id":"series1","season":5,"page":1}`, `"id":"ep5"`, "complete"},
	} {
		raw, err := registry.Execute(context.Background(), Admin, "get_season_episodes", json.RawMessage(tc.args))
		if err != nil || !strings.Contains(string(raw), tc.want) || !strings.Contains(string(raw), `"status":"`+tc.status+`"`) {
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

func TestComparisonOutcomesReflectEvidenceLimits(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		arrCount, jellyCount, total int
		missingID                   bool
		want                        obs.Status
	}{
		{"empty", 0, 0, 0, false, obs.Complete},
		{"complete", 1, 1, 1, false, obs.Complete},
		{"unidentified", 0, 1, 1, true, obs.Partial},
		{"arr_matches_truncated", 21, 0, 0, false, obs.Partial},
		{"jelly_matches_truncated", 0, 21, 21, false, obs.Partial},
		{"scan_limit", 0, 501, 501, false, obs.Partial},
		{"empty_page_before_end", 0, 0, 1, false, obs.Partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := testRegistry(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/sonarr/api/v3/series":
					items := make([]map[string]any, 0, tc.arrCount)
					for i := 0; i < tc.arrCount; i++ {
						items = append(items, map[string]any{"id": i + 1, "title": "Fake", "tvdbId": 123})
					}
					_ = json.NewEncoder(w).Encode(items)
				case "/jellyfin/Items":
					start, _ := strconv.Atoi(req.URL.Query().Get("startIndex"))
					items := make([]map[string]any, 0)
					for i := start; i < tc.jellyCount && len(items) < 100; i++ {
						providers := map[string]string{"Tvdb": "123"}
						if tc.missingID {
							providers = map[string]string{}
						}
						items = append(items, map[string]any{"Id": strconv.Itoa(i + 1), "Name": "Fake", "Type": "Series", "ProviderIds": providers})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"Items": items, "TotalRecordCount": tc.total, "StartIndex": start})
				default:
					http.NotFound(w, req)
				}
			})
			raw, err := registry.Execute(context.Background(), Admin, "compare_library_item", json.RawMessage(`{"media_type":"series","external_id":123}`))
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Status obs.Status `json:"status"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Status != tc.want {
				t.Fatalf("comparison outcome: %s, %v", raw, err)
			}
		})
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
