package clients_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/prowlarr"
	"github.com/tmeazell1/marmalade/internal/clients/qbittorrent"
	"github.com/tmeazell1/marmalade/internal/clients/radarr"
	"github.com/tmeazell1/marmalade/internal/clients/sabnzbd"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func testServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, config.Service) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, config.Service{URL: server.URL + "/base", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
}

func TestSonarrAndRadarrEndpoints(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != "fake-key" {
			t.Error("incorrect request method or authentication")
		}
		switch r.URL.Path {
		case "/base/api/v3/system/status":
			_, _ = fmt.Fprint(w, `{"appName":"fake","version":"1.2.3"}`)
		case "/base/api/v3/health":
			_, _ = fmt.Fprint(w, `[{"source":"fake","type":"warning","message":"test"}]`)
		case "/base/api/v3/diskspace":
			_, _ = fmt.Fprint(w, `[{"path":"/fake","freeSpace":123,"totalSpace":456}]`)
		case "/base/api/v3/queue", "/base/api/v3/wanted/missing":
			if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("pageSize") != "5" {
				t.Error("incorrect pagination")
			}
			_, _ = fmt.Fprint(w, `{"page":2,"pageSize":5,"totalRecords":6,"records":[{"id":7,"title":"Fake","seriesId":42,"episodeNumber":3,"trackedDownloadState":"importBlocked","statusMessages":[{"title":"fake","messages":["blocked"]}]}]}`)
		case "/base/api/v3/series":
			_, _ = fmt.Fprint(w, `[{"id":42,"title":"Fake Series","tvdbId":123,"path":"/fake","seasons":[{"seasonNumber":1,"statistics":{"episodeFileCount":2}}]}]`)
		case "/base/api/v3/episode":
			if r.URL.Query().Get("seriesId") != "42" {
				t.Error("incorrect series ID")
			}
			_, _ = fmt.Fprint(w, `[{"id":7,"seriesId":42,"seasonNumber":1,"episodeNumber":3,"hasFile":true}]`)
		case "/base/api/v3/movie":
			_, _ = fmt.Fprint(w, `[{"id":9,"title":"Fake Movie","tmdbId":321,"hasFile":true}]`)
		default:
			http.NotFound(w, r)
		}
	})
	son, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	rad, err := radarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	status, err := son.SystemStatus(ctx)
	if err != nil || status.Version != "1.2.3" {
		t.Fatalf("Sonarr status: %+v %v", status, err)
	}
	if status, err := rad.SystemStatus(ctx); err != nil || status.Version != "1.2.3" {
		t.Fatalf("Radarr status: %+v %v", status, err)
	}
	if health, err := son.Health(ctx); err != nil || len(health) != 1 || health[0].Type != "warning" {
		t.Fatalf("Sonarr health: %+v %v", health, err)
	}
	if health, err := rad.Health(ctx); err != nil || len(health) != 1 {
		t.Fatalf("Radarr health: %+v %v", health, err)
	}
	if disk, err := son.DiskSpace(ctx); err != nil || len(disk) != 1 || disk[0].FreeSpace != 123 {
		t.Fatalf("Sonarr disk: %+v %v", disk, err)
	}
	if disk, err := rad.DiskSpace(ctx); err != nil || len(disk) != 1 {
		t.Fatalf("Radarr disk: %+v %v", disk, err)
	}
	if queue, err := son.Queue(ctx, 2, 5); err != nil || queue.TotalRecords != 6 || len(queue.Records) != 1 || queue.Records[0].TrackedDownloadState != "importBlocked" {
		t.Fatalf("Sonarr queue: %+v %v", queue, err)
	}
	if queue, err := rad.Queue(ctx, 2, 5); err != nil || len(queue.Records) != 1 || len(queue.Records[0].StatusMessages) != 1 || len(queue.Records[0].StatusMessages[0].Messages) != 1 || queue.Records[0].StatusMessages[0].Messages[0] != "blocked" {
		t.Fatalf("Radarr queue: %+v %v", queue, err)
	}
	if series, err := son.Series(ctx); err != nil || len(series) != 1 || series[0].TVDBID != 123 || len(series[0].Seasons) != 1 || series[0].Seasons[0].Statistics.EpisodeFileCount != 2 {
		t.Fatalf("series: %+v %v", series, err)
	}
	if episodes, err := son.Episodes(ctx, 42); err != nil || len(episodes) != 1 || !episodes[0].HasFile {
		t.Fatalf("episodes: %+v %v", episodes, err)
	}
	if missing, err := son.Missing(ctx, 2, 5); err != nil || missing.TotalRecords != 6 || len(missing.Records) != 1 || missing.Records[0].EpisodeNumber != 3 {
		t.Fatalf("missing: %+v %v", missing, err)
	}
	if movies, err := rad.Movies(ctx); err != nil || len(movies) != 1 || movies[0].TMDBID != 321 {
		t.Fatalf("movies: %+v %v", movies, err)
	}
	before := calls.Load()
	if _, err := son.Episodes(ctx, 0); err == nil {
		t.Error("invalid ID accepted")
	}
	if _, err := son.Queue(ctx, 0, 5); err == nil {
		t.Error("invalid page accepted")
	}
	if before != calls.Load() {
		t.Error("invalid inputs sent an HTTP request")
	}
}

func TestProwlarrEndpoints(t *testing.T) {
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != "fake-key" {
			t.Error("incorrect request method or authentication")
		}
		switch r.URL.Path {
		case "/base/api/v1/health":
			_, _ = fmt.Fprint(w, `[{"type":"warning"}]`)
		case "/base/api/v1/indexerstatus":
			_, _ = fmt.Fprint(w, `[{"indexerId":3,"disabledTill":"2026-01-01T00:00:00Z"}]`)
		case "/base/api/v1/indexer":
			_, _ = fmt.Fprint(w, `[{"id":3,"name":"fake","enable":true,"protocol":"torrent"}]`)
		default:
			http.NotFound(w, r)
		}
	})
	client, err := prowlarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if v, err := client.Health(ctx); err != nil || len(v) != 1 || v[0].Type != "warning" {
		t.Fatalf("health: %+v %v", v, err)
	}
	if v, err := client.IndexerStatuses(ctx); err != nil || len(v) != 1 || v[0].IndexerID != 3 || v[0].DisabledTill == "" {
		t.Fatalf("status: %+v %v", v, err)
	}
	if v, err := client.Indexers(ctx); err != nil || len(v) != 1 || !v[0].Enable {
		t.Fatalf("indexers: %+v %v", v, err)
	}
}

func TestJellyfinEndpointsAndPagination(t *testing.T) {
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != `MediaBrowser Token="fake-key"` {
			t.Error("incorrect request method or authentication")
		}
		switch r.URL.Path {
		case "/base/System/Info":
			_, _ = fmt.Fprint(w, `{"ServerName":"fake","Version":"1.2.3"}`)
		case "/base/Items", "/base/Shows/abc-123/Episodes":
			q := r.URL.Query()
			if q.Get("startIndex") != "2" || q.Get("limit") != "5" {
				t.Error("incorrect pagination")
			}
			if r.URL.Path == "/base/Items" && (q.Get("IncludeItemTypes") != "Series,Movie" || q.Get("Fields") != "ProviderIds,Path" || q.Get("Recursive") != "true") {
				t.Error("incorrect item filters")
			}
			_, _ = fmt.Fprint(w, `{"Items":[{"Id":"fake","ProviderIds":{"Tvdb":"123"},"ParentIndexNumber":1,"IndexNumber":2}],"TotalRecordCount":8,"StartIndex":2}`)
		default:
			http.NotFound(w, r)
		}
	})
	client, err := jellyfin.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if v, err := client.SystemInfo(ctx); err != nil || v.Version != "1.2.3" {
		t.Fatalf("system info: %+v %v", v, err)
	}
	if v, err := client.Items(ctx, 2, 5); err != nil || v.TotalRecordCount != 8 || len(v.Items) != 1 || v.Items[0].ProviderIDs["Tvdb"] != "123" {
		t.Fatalf("items: %+v %v", v, err)
	}
	if v, err := client.Episodes(ctx, "abc-123", 2, 5); err != nil || len(v.Items) != 1 || v.Items[0].EpisodeNumber == nil || *v.Items[0].EpisodeNumber != 2 {
		t.Fatalf("episodes: %+v %v", v, err)
	}
	if _, err := client.Episodes(ctx, "../other", 0, 5); err == nil {
		t.Fatal("invalid ID accepted")
	}
}

func TestJellyfinExactItemAndRefreshContract(t *testing.T) {
	const itemID = "12345678-1234-1234-1234-123456789abc"
	var refreshCalls int
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != `MediaBrowser Token="fake-key"` {
			t.Error("incorrect Jellyfin authentication")
		}
		switch r.URL.Path {
		case "/base/Items":
			if r.Method != http.MethodGet {
				t.Error("exact item lookup was not GET")
			}
			q := r.URL.Query()
			if q.Get("Ids") != itemID || q.Get("Recursive") != "true" || q.Get("Limit") != "2" || q.Has("Fields") {
				t.Errorf("incorrect exact-item query: %v", q)
			}
			_, _ = fmt.Fprintf(w, `{"Items":[{"Id":"%s","Name":"Synthetic","Type":"Episode","SeriesId":"abcdefab-abcd-abcd-abcd-abcdefabcdef","SeriesName":"Fixture Series","ParentIndexNumber":2,"IndexNumber":3}],"TotalRecordCount":1,"StartIndex":0}`, itemID)
		case "/base/Items/" + itemID + "/Refresh":
			refreshCalls++
			if r.Method != http.MethodPost {
				t.Error("refresh was not POST")
			}
			q := r.URL.Query()
			if q.Get("metadataRefreshMode") != "Default" ||
				q.Get("imageRefreshMode") != "None" ||
				q.Get("replaceAllMetadata") != "false" ||
				q.Get("replaceAllImages") != "false" ||
				q.Get("regenerateTrickplay") != "false" {
				t.Errorf("incorrect refresh query: %v", q)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	client, err := jellyfin.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	item, err := client.Item(context.Background(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	if item.Type != "Episode" || item.SeriesName != "Fixture Series" ||
		item.SeasonNumber == nil || *item.SeasonNumber != 2 ||
		item.EpisodeNumber == nil || *item.EpisodeNumber != 3 {
		t.Fatalf("unexpected exact item: %+v", item)
	}
	options := jellyfin.RefreshOptions{
		MetadataRefreshMode: "Default", ImageRefreshMode: "None",
	}
	if status, err := client.RefreshItem(context.Background(), itemID, options); err != nil || status != http.StatusNoContent {
		t.Fatal(err)
	}
	if refreshCalls != 1 {
		t.Fatalf("refresh calls = %d", refreshCalls)
	}
	if _, err := client.RefreshItem(context.Background(), itemID, jellyfin.RefreshOptions{
		MetadataRefreshMode: "Default", ImageRefreshMode: "All",
	}); err == nil {
		t.Fatal("unsupported refresh options were accepted")
	}
}

func TestJellyfinExactItemRejectsUnverifiedResults(t *testing.T) {
	const id = "12345678-1234-1234-1234-123456789abc"
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"equivalent ID", `{"Items":[{"Id":"12345678123412341234123456789ABC","Type":"Episode"}],"TotalRecordCount":1,"StartIndex":0}`, true},
		{"missing", `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`, false},
		{"wrong ID", `{"Items":[{"Id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Type":"Episode"}],"TotalRecordCount":1,"StartIndex":0}`, false},
		{"multiple", `{"Items":[{"Id":"12345678123412341234123456789abc","Type":"Episode"},{"Id":"12345678123412341234123456789abc","Type":"Episode"}],"TotalRecordCount":2,"StartIndex":0}`, false},
		{"mismatched total", `{"Items":[{"Id":"12345678123412341234123456789abc","Type":"Episode"}],"TotalRecordCount":2,"StartIndex":0}`, false},
		{"missing total", `{"Items":[{"Id":"12345678123412341234123456789abc","Type":"Episode"}]}`, false},
		{"wrong offset", `{"Items":[{"Id":"12345678123412341234123456789abc","Type":"Episode"}],"TotalRecordCount":1,"StartIndex":1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, service := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, tc.body)
			})
			client, err := jellyfin.New(service, httpclient.New(nil))
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Item(context.Background(), id)
			if (err == nil) != tc.ok {
				t.Fatalf("lookup error = %v, want success %t", err, tc.ok)
			}
		})
	}
}

func TestSABnzbdEndpointsAndErrors(t *testing.T) {
	var fail atomic.Bool
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/base/api" || q.Get("apikey") != "fake-key" || q.Get("output") != "json" || q.Get("start") != "4" || q.Get("limit") != "10" {
			t.Error("incorrect SABnzbd request")
		}
		if fail.Load() {
			_, _ = fmt.Fprint(w, `{"status":false,"error":"fake-key"}`)
		} else if q.Get("mode") == "queue" {
			_, _ = fmt.Fprint(w, `{"queue":{"status":"Downloading","noofslots_total":5,"slots":[{"nzo_id":"fake","status":"Downloading","percentage":"42"}]}}`)
		} else if q.Get("mode") == "history" {
			_, _ = fmt.Fprint(w, `{"history":{"noofslots":5,"slots":[{"nzo_id":"fake","status":"Failed","fail_message":"fake failure"}]}}`)
		} else {
			http.NotFound(w, r)
		}
	})
	client, err := sabnzbd.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := client.Queue(context.Background(), 4, 10); err != nil || v.TotalSlots != 5 || len(v.Slots) != 1 || v.Slots[0].Percentage != "42" {
		t.Fatalf("queue: %+v %v", v, err)
	}
	if v, err := client.History(context.Background(), 4, 10); err != nil || len(v.Slots) != 1 || v.Slots[0].Status != "Failed" {
		t.Fatalf("history: %+v %v", v, err)
	}
	fail.Store(true)
	if _, err := client.Queue(context.Background(), 4, 10); err == nil || strings.Contains(err.Error(), "fake-key") {
		t.Fatalf("SABnzbd error was ignored or leaked: %v", err)
	}
}

func TestQBittorrentSessionRenewal(t *testing.T) {
	var logins atomic.Int32
	var requests atomic.Int32
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base/api/v2/auth/login":
			logins.Add(1)
			if r.Method != http.MethodPost || r.FormValue("username") != "fake-user" || r.FormValue("password") != "fake-password" {
				t.Error("incorrect login")
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fake-session", Path: "/base/"})
			_, _ = fmt.Fprint(w, "Ok.")
		case "/base/api/v2/app/version", "/base/api/v2/torrents/info":
			if r.Method != http.MethodGet {
				t.Error("unexpected write request")
			}
			if _, err := r.Cookie("SID"); err != nil {
				t.Error("missing session cookie")
			}
			if requests.Add(1) == 2 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/version") {
				_, _ = fmt.Fprint(w, "v1.2.3")
			} else {
				_, _ = fmt.Fprint(w, `[{"hash":"fake","name":"Fake","state":"stalledDL","progress":0.5}]`)
			}
		default:
			http.NotFound(w, r)
		}
	})
	client, err := qbittorrent.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	if version, err := client.Version(context.Background()); err != nil || version != "v1.2.3" {
		t.Fatalf("version: %q %v", version, err)
	}
	if torrents, err := client.Torrents(context.Background()); err != nil || len(torrents) != 1 || torrents[0].State != "stalledDL" {
		t.Fatalf("torrents: %+v %v", torrents, err)
	}
	if logins.Load() != 2 || requests.Load() != 3 {
		t.Fatalf("unexpected login/retry counts: %d / %d", logins.Load(), requests.Load())
	}
}

func TestQBittorrentCancellationWhileWaiting(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			_, _ = fmt.Fprint(w, "Ok.")
			return
		}
		close(started)
		<-release
		_, _ = fmt.Fprint(w, "v1.2.3")
	})
	client, err := qbittorrent.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = client.Version(context.Background())
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Version(ctx)
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("request did not finish")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestInvalidResponsesAreNotSuccessful(t *testing.T) {
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"error":"fake-key"}`)
	})
	client, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Queue(context.Background(), 1, 10); err == nil || strings.Contains(err.Error(), "fake-key") {
		t.Fatalf("invalid response was accepted or leaked: %v", err)
	}
}

func TestPaginationRequiresTotal(t *testing.T) {
	_, service := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Items") {
			_, _ = fmt.Fprint(w, `{"Items":[]}`)
		} else {
			_, _ = fmt.Fprint(w, `{"page":1,"pageSize":10,"records":[]}`)
		}
	})
	son, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	jelly, err := jellyfin.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := son.Queue(context.Background(), 1, 10); err == nil {
		t.Fatal("queue without total was accepted")
	}
	if _, err := jelly.Items(context.Background(), 0, 10); err == nil {
		t.Fatal("items without total were accepted")
	}
}
